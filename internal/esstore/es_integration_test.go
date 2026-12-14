//go:build integration

package esstore

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// The decisive check: an index created AFTER the template inherits the approved
// settings from it. That is the whole point of using templates.
func TestRealElasticsearchTemplateAppliesToNewIndices(t *testing.T) {
	url := os.Getenv("INFRAPILOT_TEST_ES_URL")
	if url == "" {
		t.Skip("INFRAPILOT_TEST_ES_URL not set")
	}
	b := New(url, "", &fence{})
	d := reconciler.Desired{ID: "r9", Spec: esSpec("acme-logs")}
	// no ILM policy named logs-30d exists on a fresh cluster; drop it for the test
	d.Spec.ILMPolicy = ""

	if has, err := b.Has(ctx, d); err != nil || has {
		t.Fatalf("before: %v %v", has, err)
	}
	for i := 0; i < 2; i++ {
		if err := b.Apply(ctx, 1, d); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if has, err := b.Has(ctx, d); err != nil || !has {
		t.Fatalf("after: %v %v", has, err)
	}

	idx := "acme-logs-" + time.Now().Format("150405") // a rollover-style name: only the "-*" pattern covers it
	if code, body, err := b.do(ctx, http.MethodPut, "/"+idx, nil); err != nil || code != 200 {
		t.Fatalf("create index: %d %s %v", code, body, err)
	}
	code, body, err := b.do(ctx, http.MethodGet, "/"+idx+"/_settings", nil)
	if err != nil || code != 200 {
		t.Fatalf("get settings: %d %v", code, err)
	}
	s := string(body)
	if !strings.Contains(s, `"number_of_shards":"4"`) || !strings.Contains(s, `"number_of_replicas":"1"`) {
		t.Fatalf("new index did not inherit approved settings: %s", s)
	}
	_, _, _ = b.do(ctx, http.MethodDelete, "/"+idx, nil)
	// Drift against a real cluster, whose response shape differs from the fake.
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("fresh template drifted on a real cluster: %v %v", diffs, err)
	}
	d2 := d
	d2.Spec.Replicas = 2 // pretend the approval said 2 while the cluster has 1
	if diffs, err := b.Drift(ctx, d2); err != nil || len(diffs) != 1 || !strings.Contains(diffs[0], "number_of_replicas") {
		t.Fatalf("expected one replicas drift, got %v (%v)", diffs, err)
	}
}
