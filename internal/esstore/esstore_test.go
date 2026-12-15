package esstore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

var ctx = context.Background()

type fence struct{ max uint64 }

func (f *fence) Advance(_ context.Context, t uint64) error {
	if t < f.max {
		return reconciler.ErrStaleToken
	}
	f.max = t
	return nil
}

// fakeES records what it was sent and stores templates in memory.
type fakeES struct {
	mu        sync.Mutex
	templates map[string]map[string]any
	writes    int
	auth      string
	failPut   bool
	paths     []string // every method and path the backend was sent, to prove what it never touches
}

func (f *fakeES) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = r.Header.Get("Authorization")
		name := strings.TrimPrefix(r.URL.Path, "/_index_template/")
		f.paths = append(f.paths, r.Method+" "+r.URL.Path)
		switch r.Method {
		case "DELETE":
			if _, ok := f.templates[name]; !ok {
				w.WriteHeader(404)
				return
			}
			delete(f.templates, name)
			w.Write([]byte(`{"acknowledged":true}`))
		case "GET":
			if _, ok := f.templates[name]; !ok {
				w.WriteHeader(404)
				return
			}
			// same envelope as a real cluster: {"index_templates":[{"name","index_template"}]}
			json.NewEncoder(w).Encode(map[string]any{"index_templates": []any{map[string]any{"name": name, "index_template": f.templates[name]}}})
		case "PUT":
			if f.failPut {
				w.WriteHeader(500)
				w.Write([]byte(`{"error":"boom"}`))
				return
			}
			var b map[string]any
			json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&b)
			f.templates[name] = b
			f.writes++
			w.Write([]byte(`{"acknowledged":true}`))
		}
	})
}

func esSpec(name string) policy.Request {
	return policy.Request{Type: policy.ES, Tenant: "acme", Tier: "B", Env: policy.Prod, Name: name,
		ShardSizeGB: 30, Replicas: 1, ILMPolicy: "logs-30d", ExpectedStorageGB: 100}
}

func setup(t *testing.T) (*Backend, *fakeES, *fence) {
	f := &fakeES{templates: map[string]map[string]any{}}
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	fn := &fence{}
	return New(srv.URL, "k3y", fn), f, fn
}

func TestApplyCreatesTemplateWithApprovedSettings(t *testing.T) {
	b, f, _ := setup(t)
	d := reconciler.Desired{ID: "req-7", Spec: esSpec("acme-logs")}
	if has, err := b.Has(ctx, d); err != nil || has {
		t.Fatalf("before: %v %v", has, err)
	}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	if has, _ := b.Has(ctx, d); !has {
		t.Fatal("after apply must exist")
	}
	tpl := f.templates["ip-acme-logs"]
	s := tpl["template"].(map[string]any)["settings"].(map[string]any)
	// 100 GB / 30 GB per shard = 4 shards
	if s["number_of_shards"] != float64(4) || s["number_of_replicas"] != float64(1) || s["index.lifecycle.name"] != "logs-30d" {
		t.Fatalf("settings: %v", s)
	}
	if got := fmt.Sprint(tpl["index_patterns"]); got != "[acme-logs acme-logs-*]" {
		t.Fatalf("patterns: %v", got)
	}
	if f.auth != "ApiKey k3y" {
		t.Errorf("auth header %q", f.auth)
	}
}

func TestApplyIsIdempotent(t *testing.T) {
	b, f, _ := setup(t)
	d := reconciler.Desired{ID: "req-7", Spec: esSpec("acme-logs")}
	for i := 0; i < 3; i++ {
		if err := b.Apply(ctx, 1, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.templates) != 1 {
		t.Fatalf("repeat applies must leave one template, got %d", len(f.templates))
	}
}

func TestStaleTokenWritesNothing(t *testing.T) {
	b, f, fn := setup(t)
	fn.max = 9
	err := b.Apply(ctx, 4, reconciler.Desired{ID: "x", Spec: esSpec("acme-a-*")})
	if err != reconciler.ErrStaleToken || f.writes != 0 {
		t.Fatalf("err=%v writes=%d", err, f.writes)
	}
}

func TestWrongTypeAndServerErrors(t *testing.T) {
	b, f, _ := setup(t)
	if err := b.Apply(ctx, 1, reconciler.Desired{ID: "x", Spec: policy.Request{Type: policy.Kafka}}); err == nil {
		t.Fatal("must refuse a kafka spec")
	}
	f.failPut = true
	if err := b.Apply(ctx, 1, reconciler.Desired{ID: "x", Spec: esSpec("acme-a-*")}); err == nil {
		t.Fatal("a 500 must surface as an error so the reconciler retries")
	}
}

func TestTemplateNameIsSafeAndDeterministic(t *testing.T) {
	for in, want := range map[string]string{
		"acme-logs-*":    "ip-acme-logs",
		"ACME-Logs-*":    "ip-acme-logs",
		"acme-a/b?c":     "ip-acme-a-b-c",
		"../../_cluster": "ip-..-..-_cluster",
	} {
		got := TemplateName(in)
		if got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
		if strings.ContainsAny(got, "/?#* ,") || !strings.HasPrefix(got, "ip-") {
			t.Errorf("%q is not a safe path segment", got)
		}
	}
}

func TestDriftNoneWhenFreshThenReportedPerSetting(t *testing.T) {
	b, f, _ := setup(t)
	d := reconciler.Desired{ID: "req-7", Spec: esSpec("acme-logs")}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("fresh template drifted: %v %v", diffs, err)
	}
	tpl := f.templates["ip-acme-logs"]
	st := tpl["template"].(map[string]any)["settings"].(map[string]any)
	st["number_of_replicas"], st["index.lifecycle.name"] = float64(0), "keep-forever"
	tpl["index_patterns"] = []any{"*"} // someone widened the pattern
	diffs, err := b.Drift(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(diffs, "|")
	for _, w := range []string{"index patterns", "replicas: approved 1, live 0", "lifecycle policy: approved logs-30d, live keep-forever"} {
		if !strings.Contains(j, w) {
			t.Errorf("missing %q in %v", w, diffs)
		}
	}
	if len(diffs) != 3 {
		t.Errorf("want exactly 3 diffs, got %v", diffs)
	}
}

// Real clusters return settings nested under "index" with string values.
func TestFlattenHandlesNestedStringSettingsFromARealCluster(t *testing.T) {
	var m map[string]any
	_ = json.Unmarshal([]byte(`{"index":{"number_of_shards":"4","number_of_replicas":"1","lifecycle":{"name":"logs-30d"}}}`), &m)
	got := flatten("", m)
	if got["index.number_of_shards"] != "4" || got["index.lifecycle.name"] != "logs-30d" || got["index.number_of_replicas"] != "1" {
		t.Fatalf("%v", got)
	}
}

func TestDriftReportsATemplateHandedToAnotherRequestOrTenant(t *testing.T) {
	b, f, _ := setup(t)
	d := reconciler.Desired{ID: "req-9", Spec: esSpec("acme-logs")}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	f.templates["ip-acme-logs"]["_meta"] = map[string]any{"managed_by": "infrapilot", "request_id": "req-1", "tenant": "globex"}
	diffs, err := b.Drift(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if j := strings.Join(diffs, "|"); !strings.Contains(j, "tag request_id: approved req-9, live req-1") || !strings.Contains(j, "tag tenant: approved acme, live globex") || len(diffs) != 2 {
		t.Fatalf("want request_id and tenant drift, got %v", diffs)
	}
}

func TestDriftOnMissingTemplateIsAnErrorNotACleanBill(t *testing.T) {
	b, _, _ := setup(t)
	if diffs, err := b.Drift(ctx, reconciler.Desired{ID: "x", Spec: esSpec("nope-*")}); err == nil {
		t.Fatalf("a missing template must not report 'no drift': %v", diffs)
	}
}

func TestRepairRestoresTheApprovedTemplateAndIsFenced(t *testing.T) {
	b, f, fn := setup(t)
	d := reconciler.Desired{ID: "req-7", Spec: esSpec("acme-logs")}
	_ = b.Apply(ctx, 1, d)
	tpl := f.templates["ip-acme-logs"]
	tpl["template"].(map[string]any)["settings"].(map[string]any)["number_of_replicas"] = float64(0)
	tpl["index_patterns"] = []any{"*"}
	if diffs, _ := b.Drift(ctx, d); len(diffs) == 0 {
		t.Fatal("premise: drifted")
	}
	if err := b.Repair(ctx, 2, d); err != nil {
		t.Fatal(err)
	}
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("after repair: %v %v", diffs, err)
	}
	fn.max = 50
	f.templates["ip-acme-logs"]["index_patterns"] = []any{"*"}
	if err := b.Repair(ctx, 3, d); err == nil {
		t.Fatal("stale token repaired")
	}
	if f.templates["ip-acme-logs"]["index_patterns"].([]any)[0] != "*" {
		t.Fatal("a stale writer changed the template")
	}
}

// The names a request can really have contain no "*", so the template must add the
// wildcard itself or rollover indices (acme-logs-000001) are never covered.
func TestTemplateCoversRolloverIndicesAndLongerNamesWin(t *testing.T) {
	if got := Patterns("acme-logs"); got[0] != "acme-logs" || got[1] != "acme-logs-*" {
		t.Fatalf("%v", got)
	}
	if Priority("acme-logs-eu") <= Priority("acme-logs") {
		t.Fatal("a longer name must outrank the shorter one it overlaps")
	}
	b, f, _ := setup(t)
	for i, n := range []string{"acme-logs", "acme-logs-eu"} {
		if err := b.Apply(ctx, uint64(i+1), reconciler.Desired{ID: "r" + n, Spec: esSpec(n)}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.templates) != 2 {
		t.Fatalf("two requests of one tenant must be two templates, got %v", f.templates)
	}
	if f.templates["ip-acme-logs"]["priority"] == f.templates["ip-acme-logs-eu"]["priority"] {
		t.Fatal("overlapping templates need different priorities")
	}
}

func TestRetireRemovesOnlyTheTemplateNeverAnIndexAndIsRepeatable(t *testing.T) {
	b, f, fn := setup(t)
	d := reconciler.Desired{ID: "req-7", Spec: esSpec("acme-logs")}
	_ = b.Apply(ctx, 1, d)
	f.paths = nil
	if err := b.Retire(ctx, 2, d); err != nil {
		t.Fatal(err)
	}
	if has, _ := b.Has(ctx, d); has {
		t.Fatal("the template should be gone")
	}
	if err := b.Retire(ctx, 2, d); err != nil { // already gone: still success
		t.Fatalf("a second retire must be a no-op: %v", err)
	}
	for _, p := range f.paths {
		if p != "DELETE /_index_template/ip-acme-logs" && !strings.HasPrefix(p, "GET ") {
			t.Errorf("a retire may only delete the one template, it sent %q", p)
		}
	}
	fn.max = 50
	_ = b.Apply(ctx, 50, d)
	if err := b.Retire(ctx, 3, d); err == nil {
		t.Fatal("a stale token retired a template")
	}
	if has, _ := b.Has(ctx, d); !has {
		t.Fatal("a stale writer deleted the template")
	}
	if err := b.Retire(ctx, 60, reconciler.Desired{Spec: policy.Request{Type: policy.Kafka, Name: "x"}}); err == nil {
		t.Fatal("the wrong type must be refused")
	}
}
