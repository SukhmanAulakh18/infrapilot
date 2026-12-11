// Package deploycheck turns the security posture of deploy/k8s into tests, so
// loosening a manifest fails CI instead of passing review by accident.
package deploycheck

import (
	"bytes"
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
