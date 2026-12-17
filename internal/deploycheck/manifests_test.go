// Package deploycheck turns the security posture of deploy/k8s into tests, so
// loosening a manifest fails CI instead of passing review by accident.
package deploycheck

import (
	"bytes"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type doc = map[string]any

func load(t *testing.T, dir string) []doc {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if len(files) == 0 {
		t.Fatalf("no manifests in %s", dir)
	}
	var out []doc
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d := yaml.NewDecoder(bytes.NewReader(b))
		for {
			var x doc
			if err := d.Decode(&x); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if x != nil {
				out = append(out, x)
			}
		}
	}
	return out
}

// dig walks nested maps by key.
func dig(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// problems returns every hardening violation found in the manifests.
func problems(docs []doc) []string {
	var ps []string
	add := func(s string) { ps = append(ps, s) }
	var haveDefaultDeny, haveNS, haveSA, havePDB bool
	for _, d := range docs {
		switch d["kind"] {
		case "Namespace":
			haveNS = true
			if dig(d, "metadata", "labels", "pod-security.kubernetes.io/enforce") != "restricted" {
				add("namespace does not enforce the restricted Pod Security profile")
			}
		case "ServiceAccount":
			haveSA = true
			if d["automountServiceAccountToken"] != false {
				add("service account automounts a token")
			}
		case "PodDisruptionBudget":
			havePDB = true
		case "NetworkPolicy":
			sel := dig(d, "spec", "podSelector")
			types, _ := dig(d, "spec", "policyTypes").([]any)
			if m, ok := sel.(map[string]any); ok && len(m) == 0 && len(types) == 2 && dig(d, "spec", "ingress") == nil && dig(d, "spec", "egress") == nil {
				haveDefaultDeny = true
			}
			for _, dir := range []string{"ingress", "egress"} {
				rules, _ := dig(d, "spec", dir).([]any)
				for _, r := range rules {
					if dig(r, "from") == nil && dig(r, "to") == nil && dig(r, "ports") == nil {
						add("network policy has an allow-all " + dir + " rule")
					}
					for _, peer := range append(asList(dig(r, "from")), asList(dig(r, "to"))...) {
						if m, _ := dig(peer, "ipBlock", "cidr").(string); m == "0.0.0.0/0" {
							add("network policy opens " + dir + " to 0.0.0.0/0")
						}
					}
				}
			}
		case "Deployment":
			pod := dig(d, "spec", "template", "spec")
			if dig(pod, "automountServiceAccountToken") != false {
				add("pod automounts a service account token")
			}
			if dig(pod, "securityContext", "runAsNonRoot") != true {
				add("pod does not set runAsNonRoot")
			}
			if dig(pod, "securityContext", "seccompProfile", "type") != "RuntimeDefault" {
				add("pod does not use the RuntimeDefault seccomp profile")
			}
			for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
				if dig(pod, k) == true {
					add("pod sets " + k)
				}
			}
			for _, c := range asList(dig(pod, "containers")) {
				n, _ := dig(c, "name").(string)
				if dig(c, "securityContext", "allowPrivilegeEscalation") != false {
					add(n + ": allows privilege escalation")
				}
				if dig(c, "securityContext", "readOnlyRootFilesystem") != true {
					add(n + ": root filesystem is writable")
				}
				// A tag can be moved to different content; a digest cannot. Only an
				// immutable reference can be tied to the signature and provenance.
				if img, _ := dig(c, "image").(string); !pinnedImage.MatchString(img) {
					add(n + ": image is not pinned by digest (" + img + ")")
				}
				if dig(c, "securityContext", "privileged") == true {
					add(n + ": privileged")
				}
				drop := asList(dig(c, "securityContext", "capabilities", "drop"))
				if len(drop) != 1 || drop[0] != "ALL" {
					add(n + ": does not drop ALL capabilities")
				}
				for _, k := range []string{"requests", "limits"} {
					for _, r := range []string{"cpu", "memory"} {
						if dig(c, "resources", k, r) == nil {
							add(n + ": missing " + k + "." + r)
						}
					}
				}
				if dig(c, "readinessProbe") == nil || dig(c, "livenessProbe") == nil {
					add(n + ": missing health probes")
				}
				for _, e := range asList(dig(c, "env")) {
					name, _ := dig(e, "name").(string)
					if v, ok := dig(e, "value").(string); ok && (strings.Contains(name, "SECRET") || strings.Contains(name, "PASSWORD") || strings.Contains(name, "DATABASE_URL")) && v != "" {
						add(n + ": secret " + name + " set as a literal, not a secretKeyRef")
					}
				}
			}
		}
	}
	for ok, msg := range map[*bool]string{&haveNS: "no Namespace", &haveSA: "no ServiceAccount", &havePDB: "no PodDisruptionBudget", &haveDefaultDeny: "no default-deny NetworkPolicy"} {
		if !*ok {
			add(msg)
		}
	}
	return ps
}

func asList(v any) []any { l, _ := v.([]any); return l }

func TestShippedManifestsAreHardened(t *testing.T) {
	if ps := problems(load(t, "../../deploy/k8s")); len(ps) > 0 {
		t.Fatalf("hardening violations:\n - %s", strings.Join(ps, "\n - "))
	}
}

// The checker must actually be able to fail: weaken one thing at a time and
// confirm each weakening is reported.
var pinnedImage = regexp.MustCompile(`^[a-z0-9./_-]+@sha256:[0-9a-f]{64}$`)

func TestCheckerCatchesWeakenedManifests(t *testing.T) {
	weaken := map[string]func([]doc){
		"root":        func(ds []doc) { setPod(ds, "securityContext", "runAsNonRoot", false) },
		"writable fs": func(ds []doc) { setCtr(ds, "readOnlyRootFilesystem", false) },
		"priv esc":    func(ds []doc) { setCtr(ds, "allowPrivilegeEscalation", true) },
		"mutable tag": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "Deployment" {
					for _, c := range asList(dig(d, "spec", "template", "spec", "containers")) {
						c.(map[string]any)["image"] = "ghcr.io/sukhmanaulakh18/infrapilot:0.1.0"
					}
				}
			}
		},
		"token":     func(ds []doc) { setPod(ds, "", "automountServiceAccountToken", true) },
		"drop caps": func(ds []doc) { setCtr(ds, "capabilities", map[string]any{"drop": []any{"NET_RAW"}}) },
		"no deny": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "NetworkPolicy" && dig(d, "metadata", "name") == "default-deny-all" {
					d["kind"] = "ConfigMap"
				}
			}
		},
		"literal secret": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "Deployment" {
					c := asList(dig(d, "spec", "template", "spec", "containers"))[0].(map[string]any)
					c["env"] = append(asList(c["env"]), map[string]any{"name": "INFRAPILOT_SECRET", "value": "hunter2"})
				}
			}
		},
	}
	for name, f := range weaken {
		ds := load(t, "../../deploy/k8s")
		f(ds)
		if len(problems(ds)) == 0 {
			t.Errorf("%s: weakened manifest passed the checker", name)
		}
	}
}

func setPod(ds []doc, sub, key string, val any) {
	for _, d := range ds {
		if d["kind"] != "Deployment" {
			continue
		}
		pod := dig(d, "spec", "template", "spec").(map[string]any)
		if sub == "" {
			pod[key] = val
		} else {
			pod[sub].(map[string]any)[key] = val
		}
	}
}

func setCtr(ds []doc, key string, val any) {
	for _, d := range ds {
		if d["kind"] != "Deployment" {
			continue
		}
		for _, c := range asList(dig(d, "spec", "template", "spec", "containers")) {
			c.(map[string]any)["securityContext"].(map[string]any)[key] = val
		}
	}
}

// Config consistency: a Deployment with more than one replica must be wired to
// the shared Redis limiter, and the network policy must let it reach Redis.
// (Docs say the in-memory limiter is per process; this keeps manifests honest.)
func TestMultiReplicaDeploymentUsesSharedLimiterAndCanReachIt(t *testing.T) {
	docs := load(t, "../../deploy/k8s")
	replicas, hasRedisEnv, redisEgress := 0, false, false
	for _, d := range docs {
		switch d["kind"] {
		case "Deployment":
			replicas, _ = dig(d, "spec", "replicas").(int)
			for _, c := range asList(dig(d, "spec", "template", "spec", "containers")) {
				for _, e := range asList(dig(c, "env")) {
					if dig(e, "name") == "REDIS_ADDR" {
						hasRedisEnv = true
					}
				}
			}
		case "NetworkPolicy":
			for _, r := range asList(dig(d, "spec", "egress")) {
				for _, p := range asList(dig(r, "ports")) {
					if dig(p, "port") == 6379 {
						redisEgress = true
					}
				}
			}
		}
	}
	if replicas > 1 && !hasRedisEnv {
		t.Error("multiple replicas but no REDIS_ADDR: the rate limiter would be per process")
	}
	if hasRedisEnv && !redisEgress {
		t.Error("REDIS_ADDR is set but no network policy allows egress to Redis")
	}
}

// The reconciler writes to production Kafka, Elasticsearch and Redis, so its
// manifest gets its own checks on top of the shared hardening rules.
func reconcilerObjects(ds []doc) (dep doc, sa bool, egress map[int]bool, ingressToIt bool) {
	egress = map[int]bool{}
	for _, d := range ds {
		name, _ := dig(d, "metadata", "name").(string)
		switch d["kind"] {
		case "Deployment":
			if name == "infrapilot-reconciler" {
				dep = d
			}
		case "ServiceAccount":
			if name == "infrapilot-reconciler" && dig(d, "automountServiceAccountToken") == false {
				sa = true
			}
		case "NetworkPolicy":
			if dig(d, "spec", "podSelector", "matchLabels", "app") != "infrapilot-reconciler" {
				continue
			}
			// ingress is allowed from the monitoring namespace to the health/metrics port, and nothing else
			for _, r := range asList(dig(d, "spec", "ingress")) {
				okFrom := len(asList(dig(r, "from"))) > 0
				for _, f := range asList(dig(r, "from")) {
					if dig(f, "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "monitoring" {
						okFrom = false
					}
				}
				okPorts := len(asList(dig(r, "ports"))) > 0
				for _, p := range asList(dig(r, "ports")) {
					if dig(p, "port") != 8081 {
						okPorts = false
					}
				}
				if !okFrom || !okPorts {
					ingressToIt = true
				}
			}
			for _, r := range asList(dig(d, "spec", "egress")) {
				for _, p := range asList(dig(r, "ports")) {
					if n, ok := dig(p, "port").(int); ok {
						egress[n] = true
					}
				}
			}
		}
	}
	return
}

func reconcilerProblems(ds []doc) []string {
	var ps []string
	dep, sa, egress, ingress := reconcilerObjects(ds)
	if dep == nil {
		return []string{"no infrapilot-reconciler Deployment"}
	}
	if !sa {
		ps = append(ps, "reconciler has no dedicated ServiceAccount with the token disabled")
	}
	if ingress {
		ps = append(ps, "a NetworkPolicy allows reconciler ingress from anywhere but monitoring, or to any port but 8081")
	}
	for port, what := range map[int]string{53: "DNS", 5432: "Postgres", 6379: "Redis (leader lock and fencing)"} {
		if !egress[port] {
			ps = append(ps, "no egress to "+what)
		}
	}
	c, _ := asList(dig(dep, "spec", "template", "spec", "containers"))[0].(map[string]any)
	env := map[string]any{}
	for _, e := range asList(dig(c, "env")) {
		n, _ := dig(e, "name").(string)
		env[n] = e
	}
	for _, need := range []string{"DATABASE_URL", "REDIS_ADDR"} {
		if env[need] == nil {
			ps = append(ps, "missing required env "+need)
		}
	}
	if e := env["DATABASE_URL"]; e != nil && dig(e, "valueFrom", "secretKeyRef") == nil {
		ps = append(ps, "DATABASE_URL is not read from a Secret")
	}
	if e := env["ES_API_KEY"]; e != nil && dig(e, "valueFrom", "secretKeyRef") == nil {
		ps = append(ps, "ES_API_KEY is not read from a Secret")
	}
	// the probe must hit the port the binary actually serves on
	if env["HEALTH_ADDR"] == nil {
		ps = append(ps, "HEALTH_ADDR not set, so the probes cannot be tied to the served port")
	}
	if n, _ := dig(asList(dig(c, "ports"))[0], "containerPort").(int); n != 8081 {
		ps = append(ps, "health container port is not 8081")
	}
	return ps
}

func TestReconcilerManifestIsCompleteAndLeastPrivilege(t *testing.T) {
	if ps := reconcilerProblems(load(t, "../../deploy/k8s")); len(ps) > 0 {
		t.Fatalf("reconciler manifest problems:\n - %s", strings.Join(ps, "\n - "))
	}
}

func TestReconcilerChecksCanFail(t *testing.T) {
	weaken := map[string]func([]doc){
		"no database url": func(ds []doc) { dropEnv(ds, "DATABASE_URL") },
		"no redis":        func(ds []doc) { dropEnv(ds, "REDIS_ADDR") },
		"literal db url": func(ds []doc) {
			dep, _, _, _ := reconcilerObjects(ds)
			c := asList(dig(dep, "spec", "template", "spec", "containers"))[0].(map[string]any)
			var out []any
			for _, e := range asList(c["env"]) {
				if dig(e, "name") == "DATABASE_URL" {
					e = map[string]any{"name": "DATABASE_URL", "value": "postgres://u:p@h/db"}
				}
				out = append(out, e)
			}
			c["env"] = out
		},
		"no redis egress":    func(ds []doc) { dropEgressPort(ds, 6379) },
		"no postgres egress": func(ds []doc) { dropEgressPort(ds, 5432) },
		"ingress allowed": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "NetworkPolicy" && dig(d, "spec", "podSelector", "matchLabels", "app") == "infrapilot-reconciler" {
					dig(d, "spec").(map[string]any)["ingress"] = []any{map[string]any{"from": []any{}}}
				}
			}
		},
		"shared service account": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "ServiceAccount" && dig(d, "metadata", "name") == "infrapilot-reconciler" {
					d["kind"] = "ConfigMap"
				}
			}
		},
	}
	for name, f := range weaken {
		ds := load(t, "../../deploy/k8s")
		f(ds)
		if len(reconcilerProblems(ds)) == 0 {
			t.Errorf("%s: weakened reconciler manifest passed", name)
		}
	}
}

func dropEnv(ds []doc, name string) {
	dep, _, _, _ := reconcilerObjects(ds)
	c := asList(dig(dep, "spec", "template", "spec", "containers"))[0].(map[string]any)
	var out []any
	for _, e := range asList(c["env"]) {
		if dig(e, "name") != name {
			out = append(out, e)
		}
	}
	c["env"] = out
}

func dropEgressPort(ds []doc, port int) {
	for _, d := range ds {
		if d["kind"] != "NetworkPolicy" || dig(d, "spec", "podSelector", "matchLabels", "app") != "infrapilot-reconciler" {
			continue
		}
		spec := dig(d, "spec").(map[string]any)
		var rules []any
		for _, r := range asList(spec["egress"]) {
			keep := true
			for _, p := range asList(dig(r, "ports")) {
				if dig(p, "port") == port {
					keep = false
				}
			}
			if keep {
				rules = append(rules, r)
			}
		}
		spec["egress"] = rules
	}
}

// Both binaries read LIMITS_FILE, so the ConfigMap must hold a file the real
// parser accepts, and each Deployment must mount it where LIMITS_FILE points.
func limitsProblems(ds []doc) []string {
	var ps []string
	cmName := ""
	for _, d := range ds {
		if d["kind"] != "ConfigMap" || dig(d, "metadata", "name") != "infrapilot-limits" {
			continue
		}
		cmName = "infrapilot-limits"
		raw, _ := dig(d, "data", "limits.json").(string)
		if _, err := limits.Parse([]byte(raw)); err != nil {
			ps = append(ps, "ConfigMap limits.json does not parse: "+err.Error())
		}
	}
	if cmName == "" {
		return append(ps, "no infrapilot-limits ConfigMap")
	}
	for _, d := range ds {
		if d["kind"] != "Deployment" {
			continue
		}
		name, _ := dig(d, "metadata", "name").(string)
		pod := dig(d, "spec", "template", "spec")
		vol := ""
		for _, v := range asList(dig(pod, "volumes")) {
			if dig(v, "configMap", "name") == cmName {
				vol, _ = dig(v, "name").(string)
			}
		}
		c, _ := asList(dig(pod, "containers"))[0].(map[string]any)
		path := ""
		for _, e := range asList(dig(c, "env")) {
			if dig(e, "name") == "LIMITS_FILE" {
				path, _ = dig(e, "value").(string)
			}
		}
		mounted := false
		for _, m := range asList(dig(c, "volumeMounts")) {
			dir, _ := dig(m, "mountPath").(string)
			if vol != "" && dig(m, "name") == vol && dig(m, "readOnly") == true && path == dir+"/limits.json" {
				mounted = true
			}
		}
		if !mounted {
			ps = append(ps, name+": LIMITS_FILE is not backed by a read-only mount of the infrapilot-limits ConfigMap")
		}
	}
	return ps
}

func TestLimitsFileIsMountedWhereBothBinariesReadIt(t *testing.T) {
	if ps := limitsProblems(load(t, "../../deploy/k8s")); len(ps) > 0 {
		t.Fatalf("limits problems:\n - %s", strings.Join(ps, "\n - "))
	}
}

func TestLimitsChecksCanFail(t *testing.T) {
	weaken := map[string]func([]doc){
		"unparseable limits": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "ConfigMap" {
					dig(d, "data").(map[string]any)["limits.json"] = `{"watermark": 2}`
				}
			}
		},
		"LIMITS_FILE points elsewhere": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "Deployment" {
					c := asList(dig(d, "spec", "template", "spec", "containers"))[0].(map[string]any)
					for _, e := range asList(c["env"]) {
						if dig(e, "name") == "LIMITS_FILE" {
							e.(map[string]any)["value"] = "/nope/limits.json"
						}
					}
				}
			}
		},
		"mount not read-only": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "Deployment" {
					c := asList(dig(d, "spec", "template", "spec", "containers"))[0].(map[string]any)
					for _, m := range asList(c["volumeMounts"]) {
						m.(map[string]any)["readOnly"] = false
					}
				}
			}
		},
		"no volume": func(ds []doc) {
			for _, d := range ds {
				if d["kind"] == "Deployment" {
					dig(d, "spec", "template", "spec").(map[string]any)["volumes"] = nil
				}
			}
		},
	}
	for name, f := range weaken {
		ds := load(t, "../../deploy/k8s")
		f(ds)
		if len(limitsProblems(ds)) == 0 {
			t.Errorf("%s: weakened manifest passed", name)
		}
	}
}

// The opt-in Kubernetes backend asks the cluster for real power. Pin what it asks for.
func TestTheKubernetesBackendRoleIsNarrow(t *testing.T) {
	b, err := os.ReadFile("../../deploy/kubernetes-backend/clusterrole.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Rules []struct {
			APIGroups     []string `yaml:"apiGroups"`
			Resources     []string `yaml:"resources"`
			Verbs         []string `yaml:"verbs"`
			ResourceNames []string `yaml:"resourceNames"`
		} `yaml:"rules"`
	}
	if err := yaml.Unmarshal(b, &role); err != nil {
		t.Fatal(err)
	}
	if len(role.Rules) == 0 {
		t.Fatal("no rules")
	}
	for _, r := range role.Rules {
		for _, x := range append(append(append([]string{}, r.APIGroups...), r.Resources...), r.Verbs...) {
			if x == "*" {
				t.Errorf("no wildcards in the role: %+v", r)
			}
		}
		for _, res := range r.Resources {
			switch res {
			case "secrets", "pods", "nodes", "serviceaccounts", "configmaps", "clusterrolebindings":
				t.Errorf("the role must not reach %s", res)
			}
		}
		for _, v := range r.Verbs {
			if v == "escalate" || v == "impersonate" {
				t.Errorf("verb %s lets the reconciler grow its own power", v)
			}
			if v == "bind" && (len(r.ResourceNames) != 1 || r.ResourceNames[0] != "edit") {
				t.Errorf("bind must be limited to the built-in edit role: %+v", r)
			}
		}
	}
}

// The role alone can delete any namespace; the admission policy is what narrows it. Losing the
// binding, or turning it from Deny to a warning, would quietly give that power back.
func TestTheKubernetesBackendAdmissionPolicyIsEnforcedAndShipped(t *testing.T) {
	b, err := os.ReadFile("../../deploy/kubernetes-backend/admission-policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var sawPolicy, sawBinding bool
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var d doc
		if err := dec.Decode(&d); err != nil {
			break
		}
		spec, _ := d["spec"].(doc)
		switch d["kind"] {
		case "ValidatingAdmissionPolicy":
			sawPolicy = true
			if spec["failurePolicy"] != "Fail" {
				t.Errorf("the policy must fail closed: %v", spec["failurePolicy"])
			}
			if !strings.Contains(string(b), "infrapilot-reconciler'") || !strings.Contains(string(b), "managed-by") {
				t.Error("the policy must target the reconciler's service account and check the managed-by label")
			}
		case "ValidatingAdmissionPolicyBinding":
			sawBinding = true
			acts, _ := spec["validationActions"].([]any)
			if len(acts) != 1 || acts[0] != "Deny" {
				t.Errorf("the binding must Deny, not Warn or Audit: %v", acts)
			}
		}
	}
	if !sawPolicy || !sawBinding {
		t.Fatalf("policy=%v binding=%v: both are needed", sawPolicy, sawBinding)
	}
	k, _ := os.ReadFile("../../deploy/kubernetes-backend/kustomization.yaml")
	if !strings.Contains(string(k), "admission-policy.yaml") {
		t.Error("the opt-in overlay must include the admission policy, or the role is broader than documented")
	}
}
