package k8sstore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// fakeAPI is a small stand-in for the Kubernetes API: it stores what is applied, hands it back,
// and writes quantities the way the real server does ("4096Mi" comes back as "4Gi").
type fakeAPI struct {
	mu      sync.Mutex
	objs    map[string]map[string]any
	pvcs    map[string]int // namespace -> claims
	calls   []string
	badAuth bool
	// deleteUIDs records the UID precondition of each DELETE; beforeDelete lets a test change the
	// namespace between the backend's check and its delete, the race the precondition closes.
	deleteUIDs   []string
	beforeDelete func()
}

func (f *fakeAPI) serve(t *testing.T) *Backend {
	f.objs, f.pvcs = map[string]map[string]any{}, map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			f.badAuth = true
			http.Error(w, "no", 401)
			return
		}
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		path := r.URL.Path
		switch r.Method {
		case http.MethodPatch:
			if r.Header.Get("Content-Type") != "application/apply-patch+yaml" || r.URL.Query().Get("fieldManager") != "infrapilot" || r.URL.Query().Get("force") != "true" {
				http.Error(w, "not a forced server-side apply", 415)
				return
			}
			b, _ := io.ReadAll(r.Body)
			var o map[string]any
			_ = json.Unmarshal(b, &o)
			canon(o)
			_, existed := f.objs[path]
			if md, ok := o["metadata"].(map[string]any); ok && o["kind"] == "Namespace" {
				if _, has := md["uid"]; !has {
					md["uid"] = "uid-1"
				}
			}
			f.objs[path] = o
			if existed {
				w.WriteHeader(200)
			} else {
				w.WriteHeader(201)
			}
			_, _ = w.Write(b)
		case http.MethodGet:
			if strings.HasSuffix(path, "/persistentvolumeclaims") {
				ns := strings.Split(path, "/")[4]
				items := []any{}
				for i := 0; i < f.pvcs[ns]; i++ {
					items = append(items, map[string]any{})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
				return
			}
			o, ok := f.objs[path]
			if !ok {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(o)
		case http.MethodDelete:
			if f.beforeDelete != nil {
				f.beforeDelete()
			}
			o, ok := f.objs[path]
			if !ok {
				w.WriteHeader(404)
				return
			}
			var opts struct {
				Preconditions struct {
					UID string `json:"uid"`
				} `json:"preconditions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&opts)
			f.deleteUIDs = append(f.deleteUIDs, opts.Preconditions.UID)
			if uid, _ := o["metadata"].(map[string]any)["uid"].(string); opts.Preconditions.UID != uid {
				w.WriteHeader(409) // what a real server says when the precondition fails
				return
			}
			for p := range f.objs {
				if p == path || strings.HasPrefix(p, path+"/") || strings.Contains(p, "/namespaces/"+filepath.Base(path)+"/") {
					delete(f.objs, p)
				}
			}
			w.WriteHeader(200)
		}
	}))
	t.Cleanup(srv.Close)
	tok := filepath.Join(t.TempDir(), "token")
	_ = os.WriteFile(tok, []byte("tok-123\n"), 0o600)
	b, err := New(srv.URL, tok, "", "", fence{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func canon(o map[string]any) {
	spec, _ := o["spec"].(map[string]any)
	hard, _ := spec["hard"].(map[string]any)
	for k, v := range hard {
		s, _ := v.(string)
		switch {
		case strings.HasSuffix(s, "Mi") && atoi(strings.TrimSuffix(s, "Mi"))%1024 == 0:
			hard[k] = itoa(atoi(strings.TrimSuffix(s, "Mi"))/1024) + "Gi"
		case strings.HasSuffix(s, "m") && atoi(strings.TrimSuffix(s, "m"))%1000 == 0:
			hard[k] = itoa(atoi(strings.TrimSuffix(s, "m")) / 1000)
		}
	}
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
func itoa(n int) string { return strconv.Itoa(n) }

type fence struct{ err error }

func (f fence) Advance(context.Context, uint64) error { return f.err }

func want(id, name string) reconciler.Desired {
	return reconciler.Desired{ID: id, Spec: policy.Request{Type: policy.Kubernetes, Tenant: "acme", Env: policy.Dev, Name: name, CPUCores: 2, MemoryGB: 4, MaxPods: 20}}
}

func TestApplyBuildsEverythingATeamNeedsAndIsRepeatable(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	d := want("req-1", "acme-payments")
	if has, err := b.Has(context.Background(), d); err != nil || has {
		t.Fatalf("nothing exists yet: %v %v", has, err)
	}
	for i := 0; i < 2; i++ { // twice: the second changes nothing
		if err := b.Apply(context.Background(), 1, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.objs) != 6 {
		t.Fatalf("a namespace, quota, defaults, two policies and a role binding: got %d objects", len(f.objs))
	}
	ns := f.objs["/api/v1/namespaces/acme-payments"]["metadata"].(map[string]any)["labels"].(map[string]any)
	if ns[labPSA] != "baseline" || ns[labRequest] != "req-1" || ns[managedBy] != "infrapilot" {
		t.Fatalf("labels: %v", ns)
	}
	if has, err := b.Has(context.Background(), d); err != nil || !has {
		t.Fatalf("it exists now: %v %v", has, err)
	}
	if drift, err := b.Drift(context.Background(), d); err != nil || len(drift) != 0 {
		t.Fatalf("a freshly applied namespace has not drifted, even though the server rewrites 4096Mi as 4Gi: %v %v", drift, err)
	}
	prod := want("req-2", "acme-orders")
	prod.Spec.Env = policy.Prod
	if err := b.Apply(context.Background(), 1, prod); err != nil {
		t.Fatal(err)
	}
	if l := f.objs["/api/v1/namespaces/acme-orders"]["metadata"].(map[string]any)["labels"].(map[string]any); l[labPSA] != "restricted" {
		t.Fatalf("production namespaces enforce the restricted pod security level: %v", l)
	}
	if f.badAuth {
		t.Fatal("every call must carry the token")
	}
}

func TestItNeverTouchesANamespaceItDidNotMake(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	f.objs["/api/v1/namespaces/acme-theirs"] = map[string]any{"metadata": map[string]any{"labels": map[string]any{}}}
	f.objs["/api/v1/namespaces/acme-other"] = map[string]any{"metadata": map[string]any{"labels": map[string]any{managedBy: "infrapilot", labRequest: "req-9"}}}
	for _, name := range []string{"acme-theirs", "acme-other"} {
		d := want("req-1", name)
		for step, err := range map[string]error{
			"apply":  b.Apply(context.Background(), 1, d),
			"retire": b.Retire(context.Background(), 1, d),
			"repair": b.Repair(context.Background(), 1, d),
		} {
			if err == nil || !strings.Contains(err.Error(), "refusing to touch") {
				t.Errorf("%s %s: must refuse, got %v", name, step, err)
			}
		}
		if _, err := b.Has(context.Background(), d); err == nil {
			t.Errorf("%s: Has must say why it is not ours", name)
		}
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "PATCH") || strings.HasPrefix(c, "DELETE") {
			t.Fatalf("a refused request must not write or delete: %s", c)
		}
	}
}

func TestAStaleLeaderIsStoppedBeforeItWrites(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	b.Fence = fence{err: errors.New("stale token")}
	d := want("req-1", "acme-payments")
	if err := b.Apply(context.Background(), 1, d); err == nil {
		t.Fatal("stale token must stop apply")
	}
	if err := b.Retire(context.Background(), 1, d); err == nil {
		t.Fatal("stale token must stop retire")
	}
	if len(f.calls) != 0 {
		t.Fatalf("a fenced-off leader makes no calls: %v", f.calls)
	}
}

func TestDriftNamesEachHandMadeChange(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	d := want("req-1", "acme-payments")
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	q := f.objs["/api/v1/namespaces/acme-payments/resourcequotas/infrapilot-quota"]["spec"].(map[string]any)["hard"].(map[string]any)
	q["requests.cpu"], q["pods"], q["requests.memory"], q["count/secrets"] = "8", "200", "64Gi", "10"
	delete(f.objs, "/apis/networking.k8s.io/v1/namespaces/acme-payments/networkpolicies/default-deny-ingress")
	f.objs["/api/v1/namespaces/acme-payments"]["metadata"].(map[string]any)["labels"].(map[string]any)[labPSA] = "privileged"
	rb := f.objs["/apis/rbac.authorization.k8s.io/v1/namespaces/acme-payments/rolebindings/infrapilot-team"]
	rb["subjects"] = []any{map[string]any{"kind": "Group", "name": "system:authenticated"}}

	got, err := b.Drift(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(got, " | ")
	for _, w := range []string{
		"cpu quota: approved 2 cores, live 8 cores",
		"pod quota: approved 20, live 200",
		"memory quota: approved 4 GB, live 64 GB",
		"extra quota count/secrets: approved not set, live 10",
		"deny-all ingress policy: approved present, live missing",
		"pod security level: approved baseline, live privileged",
		"team role binding subjects: approved Group infrapilot:acme, live Group system:authenticated",
	} {
		if !strings.Contains(all, w) {
			t.Errorf("drift must say %q\n got: %s", w, all)
		}
	}
	if err := b.Repair(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	if again, err := b.Drift(context.Background(), d); err != nil || len(again) != 0 {
		t.Fatalf("a repair puts everything back, even what was deleted: %v %v", again, err)
	}
}

func TestMissingNamespaceIsDriftNotAnError(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	got, err := b.Drift(context.Background(), want("req-1", "acme-gone"))
	if err != nil || len(got) != 1 || !strings.Contains(got[0], "namespace: approved acme-gone, live missing") {
		t.Fatalf("%v %v", got, err)
	}
}

func TestRetireDeletesTheNamespaceButNeverATeamsStoredData(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	d := want("req-1", "acme-payments")
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	f.pvcs["acme-payments"] = 2
	err := b.Retire(context.Background(), 1, d)
	if err == nil || !strings.Contains(err.Error(), "persistent volume claims") {
		t.Fatalf("stored data blocks a retirement: %v", err)
	}
	if _, still := f.objs["/api/v1/namespaces/acme-payments"]; !still {
		t.Fatal("nothing may be deleted while claims remain")
	}
	f.pvcs["acme-payments"] = 0
	if err := b.Retire(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	if len(f.objs) != 0 {
		t.Fatalf("the namespace and everything in it is gone: %v", f.objs)
	}
	if err := b.Retire(context.Background(), 1, d); err != nil {
		t.Fatalf("retiring what is already gone is fine: %v", err)
	}
}

func TestQuantitiesAreReadTheWayTheServerWritesThem(t *testing.T) {
	for in, want := range map[string]float64{"2": 2, "500m": 0.5, "1500m": 1.5} {
		if got, ok := parseCPU(in); !ok || got != want {
			t.Errorf("cpu %s: %v %v", in, got, ok)
		}
	}
	for in, want := range map[string]float64{"4Gi": 4 * gib, "512Mi": 512 << 20, "1073741824": gib, "1G": 1e9, "": 0} {
		if got, ok := parseBytes(in); (in != "") != ok || got != want {
			t.Errorf("bytes %q: %v %v", in, got, ok)
		}
	}
	if _, ok := parseBytes("lots"); ok {
		t.Error("nonsense is not a quantity")
	}
}

func TestTheLimitRangeNeverDefaultsAboveTheQuota(t *testing.T) {
	d := want("req-1", "acme-tiny")
	d.Spec.CPUCores, d.Spec.MemoryGB = 0.25, 0.125
	for _, o := range Objects(d) {
		if strings.Contains(o.path, "limitranges") {
			def := o.body["spec"].(map[string]any)["limits"].([]any)[0].(map[string]any)["default"].(map[string]any)
			if def["cpu"] != "250m" || def["memory"] != "128Mi" {
				t.Fatalf("a default larger than the whole quota would reject every pod: %v", def)
			}
			return
		}
	}
	t.Fatal("no limit range")
}

func TestFromEnvIsOffUnlessAskedFor(t *testing.T) {
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if b, err := FromEnv(get(nil), fence{}); b != nil || err != nil {
		t.Fatalf("no settings, no backend: %v %v", b, err)
	}
	if b, _ := FromEnv(get(map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1", "KUBERNETES_SERVICE_PORT": "443"}), fence{}); b != nil {
		t.Fatal("running in a cluster alone must not switch it on")
	}
}

// An Apply that stopped halfway leaves a namespace and a quota. That must not read as "applied",
// or the missing network policy and role binding would never be created.
func TestAHalfFinishedApplyIsNotCountedAsApplied(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	d := want("req-1", "acme-payments")
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	if has, err := b.Has(context.Background(), d); err != nil || !has {
		t.Fatalf("a complete apply is present: %v %v", has, err)
	}
	delete(f.objs, "/apis/rbac.authorization.k8s.io/v1/namespaces/acme-payments/rolebindings/infrapilot-team")
	delete(f.objs, "/apis/networking.k8s.io/v1/namespaces/acme-payments/networkpolicies/allow-same-namespace")
	if has, _ := b.Has(context.Background(), d); has {
		t.Fatal("namespace and quota without the policy and role binding is not applied")
	}
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	if has, _ := b.Has(context.Background(), d); !has || len(f.objs) != 6 {
		t.Fatalf("the next Apply finishes the job: has=%v objects=%d", has, len(f.objs))
	}
}

// A namespace deleted and recreated under the same name between the backend's checks and its delete
// must not be deleted: the delete names the UID it inspected.
func TestRetireDeletesOnlyTheNamespaceItInspected(t *testing.T) {
	f := &fakeAPI{}
	b := f.serve(t)
	d := want("req-1", "acme-payments")
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	f.beforeDelete = func() {
		f.objs["/api/v1/namespaces/acme-payments"]["metadata"].(map[string]any)["uid"] = "someone-elses"
	}
	err := b.Retire(context.Background(), 1, d)
	if err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("a namespace replaced mid-retirement must not be deleted: %v", err)
	}
	if _, still := f.objs["/api/v1/namespaces/acme-payments"]; !still {
		t.Fatal("the replacement namespace was deleted")
	}
	if len(f.deleteUIDs) != 1 || f.deleteUIDs[0] != "uid-1" {
		t.Fatalf("the delete must carry the UID it inspected: %v", f.deleteUIDs)
	}
}

// The token is a cluster credential: it must not cross a network in the clear.
func TestTheTokenOnlyTravelsOverHTTPSOrToThisMachine(t *testing.T) {
	for _, c := range []struct {
		url string
		ok  bool
	}{
		{"https://kubernetes.example:6443", true},
		{"https://10.0.0.5:6443", true},
		{"http://127.0.0.1:8001", true}, // kubectl proxy
		{"http://localhost:8001", true},
		{"http://[::1]:8001", true},
		{"http://10.0.0.5:8080", false},
		{"http://kubernetes.example", false},
		{"http://host.docker.internal:8001", false},
		{"http://127.0.0.1.evil.example", false},
		{"ftp://127.0.0.1", false},
		{"kubernetes.example:6443", false},
		{"", false},
	} {
		_, err := New(c.url, "token", "", "", fence{})
		if (err == nil) != c.ok {
			t.Errorf("%q: want ok=%v, got %v", c.url, c.ok, err)
		}
	}
}
