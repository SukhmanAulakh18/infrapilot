// Package k8sstore is the Kubernetes reconciler backend. An approved k8s_namespace request
// becomes one namespace, set up so a team can use it at once and cannot hurt its neighbours:
//
//   - a ResourceQuota, the ceiling on CPU, memory and pods (the approved numbers);
//   - a LimitRange, so a pod that names no size still starts under that quota;
//   - two NetworkPolicies: nothing may reach the namespace except its own pods;
//   - a RoleBinding that gives the team's group the built-in "edit" role in this namespace only;
//   - Pod Security labels: "baseline" in dev, "restricted" in prod.
//
// It speaks to the Kubernetes API with net/http only, so there is no client library to download.
// Every write is a server-side apply with force: it is idempotent, it changes only the fields
// InfraPilot owns, and a hand-made change to one of those fields is put back by a repair.
//
// What it will not do: touch a namespace it did not make. A namespace is "ours" only if it carries
// the managed-by label and the id of the request that was approved for it. And a retirement
// refuses while the namespace still holds PersistentVolumeClaims, so stored data is never
// deleted by a button press.
package k8sstore

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

const (
	managedBy  = "app.kubernetes.io/managed-by"
	manager    = "infrapilot"
	labTenant  = "infrapilot.io/tenant"
	labEnv     = "infrapilot.io/env"
	labRequest = "infrapilot.io/request"
	labPSA     = "pod-security.kubernetes.io/enforce"

	quotaName  = "infrapilot-quota"
	limitName  = "infrapilot-defaults"
	denyName   = "default-deny-ingress"
	sameName   = "allow-same-namespace"
	bindName   = "infrapilot-team"
	editRole   = "edit"
	fieldOwner = "infrapilot"
)

// Backend talks to one Kubernetes API server.
type Backend struct {
	BaseURL   string // e.g. https://kubernetes.default.svc
	TokenFile string // re-read on every call, because the cluster rotates it
	HTTP      *http.Client
	Fence     reconciler.Fence
}

// New builds a backend for baseURL. caFile may be empty only for a plain-http test server.
// serverName overrides the name the certificate is checked against (for reaching a cluster
// through an address its certificate does not list).
func New(baseURL, tokenFile, caFile, serverName string, f reconciler.Fence) (*Backend, error) {
	if err := checkTransport(baseURL); err != nil {
		return nil, err
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("kubernetes CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("kubernetes CA: no certificate found in the file")
		}
		tc.RootCAs = pool
	}
	return &Backend{BaseURL: strings.TrimRight(baseURL, "/"), TokenFile: tokenFile, Fence: f,
		HTTP: &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}}}, nil
}

// checkTransport refuses to send the cluster token anywhere in the clear. Plain http is allowed only to
// this machine (a local proxy such as `kubectl proxy`), never across a network.
func checkTransport(baseURL string) error {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return fmt.Errorf("kubernetes API address %q is not a URL", baseURL)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("kubernetes API address %q: the reconciler's token must travel over https (plain http is accepted only to localhost)", baseURL)
}

// FromEnv enables the backend when K8S_API_URL is set, or when running inside a cluster.
// It returns nil, nil when neither is true.
func FromEnv(getenv func(string) string, f reconciler.Fence) (*Backend, error) {
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount/"
	base := getenv("K8S_API_URL")
	token, ca := getenv("K8S_TOKEN_FILE"), getenv("K8S_CA_FILE")
	if base == "" {
		host, port := getenv("KUBERNETES_SERVICE_HOST"), getenv("KUBERNETES_SERVICE_PORT")
		if host == "" || getenv("K8S_BACKEND") != "1" {
			return nil, nil // in a cluster, the backend is opt-in: K8S_BACKEND=1
		}
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		base = "https://" + host + ":" + port
	}
	if token == "" {
		token = sa + "token"
	}
	if ca == "" {
		ca = sa + "ca.crt"
	}
	return New(base, token, ca, getenv("K8S_TLS_SERVER_NAME"), f)
}

// ---- the objects

func quantityCPU(cores float64) string { return strconv.Itoa(int(math.Round(cores*1000))) + "m" }
func quantityMem(gb float64) string    { return strconv.Itoa(int(math.Round(gb*1024))) + "Mi" }

func labels(d reconciler.Desired) map[string]string {
	psa := "baseline"
	if d.Spec.Env == policy.Prod {
		psa = "restricted"
	}
	return map[string]string{managedBy: manager, labTenant: d.Spec.Tenant, labEnv: string(d.Spec.Env), labRequest: d.Resource(), labPSA: psa}
}

func meta(name, ns string, l map[string]string) map[string]any {
	m := map[string]any{"name": name}
	if ns != "" {
		m["namespace"] = ns
	}
	if l != nil {
		m["labels"] = l
	}
	return m
}

// Object is one thing to apply: where it goes and what it says.
type Object struct {
	path string
	body map[string]any
}

// Objects is everything one request creates, in the order it is applied. Exported so tests
// and docs can show it.
func Objects(d reconciler.Desired) []Object {
	sp, n := d.Spec, d.Spec.Name
	l := labels(d)
	cpu, mem := quantityCPU(sp.CPUCores), quantityMem(sp.MemoryGB)
	ownerLabel := map[string]string{managedBy: manager}
	return []Object{
		{"/api/v1/namespaces/" + n, map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": meta(n, "", l)}},
		{"/api/v1/namespaces/" + n + "/resourcequotas/" + quotaName, map[string]any{
			"apiVersion": "v1", "kind": "ResourceQuota", "metadata": meta(quotaName, n, ownerLabel),
			"spec": map[string]any{"hard": map[string]any{
				"requests.cpu": cpu, "limits.cpu": cpu, "requests.memory": mem, "limits.memory": mem,
				"pods": strconv.Itoa(sp.MaxPods)}}}},
		{"/api/v1/namespaces/" + n + "/limitranges/" + limitName, map[string]any{
			"apiVersion": "v1", "kind": "LimitRange", "metadata": meta(limitName, n, ownerLabel),
			"spec": map[string]any{"limits": []any{map[string]any{"type": "Container",
				"defaultRequest": map[string]any{"cpu": "50m", "memory": "64Mi"},
				"default":        map[string]any{"cpu": minCPU(sp.CPUCores, 500), "memory": minMem(sp.MemoryGB, 256)}}}}}},
		{"/apis/networking.k8s.io/v1/namespaces/" + n + "/networkpolicies/" + denyName, map[string]any{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(denyName, n, ownerLabel),
			"spec": map[string]any{"podSelector": map[string]any{}, "policyTypes": []any{"Ingress"}}}},
		{"/apis/networking.k8s.io/v1/namespaces/" + n + "/networkpolicies/" + sameName, map[string]any{
			"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(sameName, n, ownerLabel),
			"spec": map[string]any{"podSelector": map[string]any{}, "policyTypes": []any{"Ingress"},
				"ingress": []any{map[string]any{"from": []any{map[string]any{"podSelector": map[string]any{}}}}}}}},
		{"/apis/rbac.authorization.k8s.io/v1/namespaces/" + n + "/rolebindings/" + bindName, map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": meta(bindName, n, ownerLabel),
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": editRole},
			"subjects": []any{map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Group", "name": Group(sp.Tenant)}}}},
	}
}

// Group is the identity group the cluster's login must give each member of a team.
func Group(tenant string) string { return "infrapilot:" + tenant }

func minCPU(cores float64, milli int) string {
	return strconv.Itoa(min(milli, int(math.Round(cores*1000)))) + "m"
}
func minMem(gb float64, mi int) string {
	return strconv.Itoa(min(mi, int(math.Round(gb*1024)))) + "Mi"
}

// ---- talking to the API

func (b *Backend) do(ctx context.Context, method, path, ctype string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		j, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.BaseURL+path, r)
	if err != nil {
		return 0, nil, err
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("Accept", "application/json")
	if b.TokenFile != "" {
		t, err := os.ReadFile(b.TokenFile)
		if err != nil {
			return 0, nil, fmt.Errorf("kubernetes token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(t)))
	}
	resp, err := b.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, out, nil
}

func (b *Backend) get(ctx context.Context, path string, into any) (found bool, err error) {
	code, body, err := b.do(ctx, http.MethodGet, path, "", nil)
	switch {
	case err != nil:
		return false, err
	case code == http.StatusNotFound:
		return false, nil
	case code != http.StatusOK:
		return false, fmt.Errorf("kubernetes GET %s: status %d: %.200s", path, code, body)
	}
	if into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			return false, fmt.Errorf("kubernetes GET %s: unreadable reply: %w", path, err)
		}
	}
	return true, nil
}

type nsDoc struct {
	Metadata struct {
		Labels            map[string]string `json:"labels"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
		UID               string            `json:"uid"`
	} `json:"metadata"`
}

// owned says whether a namespace that exists may be touched for this request.
func owned(ns nsDoc, d reconciler.Desired) error {
	l := ns.Metadata.Labels
	if l[managedBy] != manager {
		return fmt.Errorf("namespace %q already exists and was not made by InfraPilot: refusing to touch it", d.Spec.Name)
	}
	if l[labRequest] != d.Resource() {
		return fmt.Errorf("namespace %q belongs to request %s, not %s: refusing to touch it", d.Spec.Name, l[labRequest], d.Resource())
	}
	return nil
}

func (b *Backend) namespace(ctx context.Context, d reconciler.Desired) (nsDoc, bool, error) {
	var ns nsDoc
	found, err := b.get(ctx, "/api/v1/namespaces/"+url.PathEscape(d.Spec.Name), &ns)
	return ns, found, err
}

func (b *Backend) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	ns, found, err := b.namespace(ctx, d)
	if err != nil || !found {
		return false, err
	}
	if err := owned(ns, d); err != nil {
		return false, err
	}
	if ns.Metadata.DeletionTimestamp != "" {
		return false, nil // on its way out; Apply will wait for it by failing until it is gone
	}
	// Every object, not just the quota: if an earlier Apply stopped halfway (a network policy or the
	// role binding failed), the namespace exists but is not what was approved, so it must not
	// count as applied or the missing pieces would only ever show up as drift.
	for _, o := range Objects(d)[1:] { // the namespace itself was checked above
		if found, err := b.get(ctx, o.path, nil); err != nil || !found {
			return false, err
		}
	}
	return true, nil
}

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kubernetes {
		return fmt.Errorf("kubernetes backend cannot apply %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	ns, found, err := b.namespace(ctx, d)
	if err != nil {
		return err
	}
	if found {
		if err := owned(ns, d); err != nil {
			return err
		}
		if ns.Metadata.DeletionTimestamp != "" {
			return fmt.Errorf("namespace %q is still being deleted: trying again next pass", d.Spec.Name)
		}
	}
	for _, o := range Objects(d) {
		code, body, err := b.do(ctx, http.MethodPatch, o.path+"?fieldManager="+fieldOwner+"&force=true", "application/apply-patch+yaml", o.body)
		if err != nil {
			return err
		}
		if code != http.StatusOK && code != http.StatusCreated {
			return fmt.Errorf("kubernetes apply %s: status %d: %.200s", o.path, code, body)
		}
	}
	return nil
}

// Repair applies the approved objects again: a server-side apply with force puts back every
// field InfraPilot owns, and recreates anything that was deleted.
func (b *Backend) Repair(ctx context.Context, token uint64, d reconciler.Desired) error {
	return b.Apply(ctx, token, d)
}

// Retire deletes the namespace, and with it everything in it. It refuses while the namespace
// holds PersistentVolumeClaims: those are a team's stored data, and removing a team's data is
// never something a retirement does on its own.
func (b *Backend) Retire(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kubernetes {
		return fmt.Errorf("kubernetes backend cannot retire %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	ns, found, err := b.namespace(ctx, d)
	if err != nil {
		return err
	}
	if !found || ns.Metadata.DeletionTimestamp != "" {
		return nil // already gone, or going
	}
	if err := owned(ns, d); err != nil {
		return err
	}
	var pvcs struct {
		Items []struct{} `json:"items"`
	}
	if _, err := b.get(ctx, "/api/v1/namespaces/"+d.Spec.Name+"/persistentvolumeclaims?limit=1", &pvcs); err != nil {
		return err
	}
	if len(pvcs.Items) > 0 {
		return fmt.Errorf("namespace %q still holds persistent volume claims: the team must remove its stored data first", d.Spec.Name)
	}
	// Delete exactly the namespace that was just inspected. Without the UID precondition, a namespace
	// deleted and recreated under the same name between the check above and this call (by anyone with
	// the rights) would be deleted instead, with its data, though InfraPilot never made it.
	var opts any
	if ns.Metadata.UID != "" {
		opts = map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": ns.Metadata.UID}}
	}
	code, body, err := b.do(ctx, http.MethodDelete, "/api/v1/namespaces/"+url.PathEscape(d.Spec.Name), "application/json", opts)
	if err != nil {
		return err
	}
	if code == http.StatusConflict {
		return fmt.Errorf("namespace %q changed while it was being retired: trying again next pass", d.Spec.Name)
	}
	if code != http.StatusOK && code != http.StatusAccepted && code != http.StatusNotFound {
		return fmt.Errorf("kubernetes DELETE namespace: status %d: %.200s", code, body)
	}
	return nil
}

// ---- drift

type quotaDoc struct {
	Spec struct {
		Hard map[string]string `json:"hard"`
	} `json:"spec"`
}

// Drift lists how the live namespace differs from the approved one. Detection only.
func (b *Backend) Drift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	ns, found, err := b.namespace(ctx, d)
	if err != nil {
		return nil, err
	}
	if !found {
		return []string{reconciler.Differs("namespace", d.Spec.Name, "missing")}, nil
	}
	if err := owned(ns, d); err != nil {
		return nil, err
	}
	var out []string
	want := labels(d)
	for _, k := range []string{labTenant, labEnv, labPSA} {
		if got := ns.Metadata.Labels[k]; got != want[k] {
			out = append(out, reconciler.Differs(labelWords[k], want[k], got))
		}
	}

	var q quotaDoc
	switch ok, err := b.get(ctx, "/api/v1/namespaces/"+d.Spec.Name+"/resourcequotas/"+quotaName, &q); {
	case err != nil:
		return nil, err
	case !ok:
		out = append(out, reconciler.Differs("resource quota", "present", "missing"))
	default:
		sp := d.Spec
		for _, c := range []struct {
			key, word string
			want      float64
			show      string
			parse     func(string) (float64, bool)
		}{
			{"requests.cpu", "cpu quota", sp.CPUCores, fmt.Sprintf("%g cores", sp.CPUCores), parseCPU},
			{"limits.cpu", "cpu limit quota", sp.CPUCores, fmt.Sprintf("%g cores", sp.CPUCores), parseCPU},
			{"requests.memory", "memory quota", sp.MemoryGB * gib, fmt.Sprintf("%g GB", sp.MemoryGB), parseBytes},
			{"limits.memory", "memory limit quota", sp.MemoryGB * gib, fmt.Sprintf("%g GB", sp.MemoryGB), parseBytes},
			{"pods", "pod quota", float64(sp.MaxPods), strconv.Itoa(sp.MaxPods), parseCPU},
		} {
			raw, has := q.Spec.Hard[c.key]
			v, ok := c.parse(raw)
			if !has || !ok || math.Abs(v-c.want) > 1e-6*math.Max(1, c.want) {
				out = append(out, reconciler.Differs(c.word, c.show, liveWords(c.key, raw)))
			}
		}
		for k := range q.Spec.Hard { // a limit someone added is also a change
			if _, known := approvedKeys[k]; !known {
				out = append(out, reconciler.Differs("extra quota "+k, "not set", q.Spec.Hard[k]))
			}
		}
	}

	for _, p := range []struct{ word, path string }{
		{"default limits", "/api/v1/namespaces/" + d.Spec.Name + "/limitranges/" + limitName},
		{"deny-all ingress policy", "/apis/networking.k8s.io/v1/namespaces/" + d.Spec.Name + "/networkpolicies/" + denyName},
		{"same-namespace ingress policy", "/apis/networking.k8s.io/v1/namespaces/" + d.Spec.Name + "/networkpolicies/" + sameName},
	} {
		if ok, err := b.get(ctx, p.path, nil); err != nil {
			return nil, err
		} else if !ok {
			out = append(out, reconciler.Differs(p.word, "present", "missing"))
		}
	}

	var rb struct {
		RoleRef  struct{ Name string } `json:"roleRef"`
		Subjects []struct {
			Kind, Name string
		} `json:"subjects"`
	}
	switch ok, err := b.get(ctx, "/apis/rbac.authorization.k8s.io/v1/namespaces/"+d.Spec.Name+"/rolebindings/"+bindName, &rb); {
	case err != nil:
		return nil, err
	case !ok:
		out = append(out, reconciler.Differs("team role binding", "present", "missing"))
	default:
		var who []string
		for _, s := range rb.Subjects {
			who = append(who, s.Kind+" "+s.Name)
		}
		sort.Strings(who)
		if got, want := strings.Join(who, ", "), "Group "+Group(d.Spec.Tenant); got != want {
			out = append(out, reconciler.Differs("team role binding subjects", want, got))
		}
		if rb.RoleRef.Name != editRole {
			out = append(out, reconciler.Differs("team role", editRole, rb.RoleRef.Name))
		}
	}
	return out, nil
}

var approvedKeys = map[string]bool{"requests.cpu": true, "limits.cpu": true, "requests.memory": true, "limits.memory": true, "pods": true}

var labelWords = map[string]string{labTenant: "tenant label", labEnv: "environment label", labPSA: "pod security level"}

// liveWords shows a live quota value in the unit the approval used.
func liveWords(key, raw string) string {
	if raw == "" {
		return ""
	}
	switch key {
	case "requests.cpu", "limits.cpu":
		if v, ok := parseCPU(raw); ok {
			return fmt.Sprintf("%g cores", v)
		}
	case "requests.memory", "limits.memory":
		if v, ok := parseBytes(raw); ok {
			return fmt.Sprintf("%g GB", math.Round(v/gib*100)/100)
		}
	}
	return raw
}

const gib = 1 << 30

// parseCPU reads "2", "500m" or "1.5" into a number of cores (or a plain count, for pods).
func parseCPU(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	if strings.HasSuffix(s, "m") {
		v, err := strconv.ParseFloat(strings.TrimSuffix(s, "m"), 64)
		return v / 1000, err == nil
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

var byteSuffix = map[string]float64{
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40,
	"k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12,
}

// parseBytes reads a Kubernetes quantity such as "4Gi", "512Mi", "4096M" or "1073741824".
func parseBytes(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	for _, suf := range []string{"Ki", "Mi", "Gi", "Ti", "k", "K", "M", "G", "T"} {
		if strings.HasSuffix(s, suf) {
			v, err := strconv.ParseFloat(strings.TrimSuffix(s, suf), 64)
			return v * byteSuffix[suf], err == nil
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

var (
	_ reconciler.Backend = (*Backend)(nil)
)
