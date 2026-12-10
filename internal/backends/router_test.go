package backends

import (
	"context"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

type rec struct{ applied []string }

func (r *rec) Has(context.Context, reconciler.Desired) (bool, error) { return false, nil }
func (r *rec) Apply(_ context.Context, _ uint64, d reconciler.Desired) error {
	r.applied = append(r.applied, d.ID)
	return nil
}

func TestRoutesByTypeAndRefusesUnconfigured(t *testing.T) {
	k, e := &rec{}, &rec{}
	r := Router{Kafka: k, ES: e}
	ctx := context.Background()
	if err := r.Apply(ctx, 1, reconciler.Desired{ID: "k", Spec: policy.Request{Type: policy.Kafka}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Apply(ctx, 1, reconciler.Desired{ID: "e", Spec: policy.Request{Type: policy.ES}}); err != nil {
		t.Fatal(err)
	}
	if len(k.applied) != 1 || k.applied[0] != "k" || len(e.applied) != 1 || e.applied[0] != "e" {
		t.Fatalf("kafka=%v es=%v", k.applied, e.applied)
	}
	if err := r.Apply(ctx, 1, reconciler.Desired{ID: "r", Spec: policy.Request{Type: policy.Redis}}); err == nil {
		t.Fatal("unconfigured redis backend must be an error, not a silent skip")
	}
	if _, err := r.Has(ctx, reconciler.Desired{Spec: policy.Request{Type: "bogus"}}); err == nil {
		t.Fatal("unknown type must be an error")
	}
}
