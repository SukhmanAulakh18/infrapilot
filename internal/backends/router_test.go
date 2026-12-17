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

// The reconciler looks for drift detection, repair and retirement on the backend it was
// given. Before the router forwarded them, in the real reconciler drift was never
// detected and every repair failed, with every unit test still green, because the unit
// tests used the backends directly. This runs a real pass through the router.
type capable struct {
	rec
	drift    []string
	repaired int
	retired  int
}

func (c *capable) Has(context.Context, reconciler.Desired) (bool, error) { return true, nil }
func (c *capable) Drift(context.Context, reconciler.Desired) ([]string, error) {
	return c.drift, nil
}
func (c *capable) Repair(context.Context, uint64, reconciler.Desired) error { c.repaired++; return nil }
func (c *capable) Retire(context.Context, uint64, reconciler.Desired) error { c.retired++; return nil }

func TestARealPassThroughTheRouterSeesDriftAndCanRepairAndRetire(t *testing.T) {
	k := &capable{drift: []string{"partitions: approved 6, live 3"}}
	r := Router{Kafka: k}
	d := reconciler.Desired{ID: "req-1", Spec: policy.Request{Type: policy.Kafka, Tenant: "acme", Tier: "B", Env: policy.Dev, Name: "acme.a.events",
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete"}}
	rc := reconciler.New(reconciler.SourceFunc(func(context.Context) ([]reconciler.Desired, error) { return []reconciler.Desired{d}, nil }), r, 1, 3)
	res, err := rc.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Drifted) != 1 || res.Drifted[0].ID != "req-1" {
		t.Fatalf("drift on a Kafka topic must reach the reconciler through the router: %+v", res)
	}
	if err := r.Repair(context.Background(), 1, d); err != nil || k.repaired != 1 {
		t.Errorf("repair must be forwarded: %v %d", err, k.repaired)
	}
	if err := r.Retire(context.Background(), 1, d); err != nil || k.retired != 1 {
		t.Errorf("retire must be forwarded: %v %d", err, k.retired)
	}
	// a backend with no such capability is an error for repair and retire, and "no drift" for drift
	plain := Router{ES: &rec{}}
	es := reconciler.Desired{Spec: policy.Request{Type: policy.ES}}
	if err := plain.Retire(context.Background(), 1, es); err == nil {
		t.Error("a backend that cannot retire must say so, not pretend")
	}
	if err := plain.Repair(context.Background(), 1, es); err == nil {
		t.Error("a backend that cannot repair must say so")
	}
	if diffs, err := plain.Drift(context.Background(), es); err != nil || diffs != nil {
		t.Errorf("no drift check means none reported: %v %v", diffs, err)
	}
}

type grantable struct {
	rec
	got map[string]string
}

func (g *grantable) Grant(_ context.Context, _ uint64, d reconciler.Desired, hash string) error {
	g.got[d.ID] = hash
	return nil
}

type oneGrant struct{ grants []reconciler.Grant }

func (o *oneGrant) Pending(context.Context) ([]reconciler.Grant, error) { return o.grants, nil }
func (o *oneGrant) Granted(context.Context, string, string) error       { o.grants = nil; return nil }

// Same trap as drift and repair: a real pass looks for the access grant on the backend it was
// given, which is the router, so the router must forward it or no password is ever applied.
func TestARealPassThroughTheRouterAppliesAnIssuedPassword(t *testing.T) {
	red := &grantable{got: map[string]string{}}
	r := Router{Redis: red, Kafka: &rec{}}
	d := reconciler.Desired{ID: "req-1", Spec: policy.Request{Type: policy.Redis, Tenant: "acme", Tier: "B", Env: policy.Dev, Name: "acme:s", MaxMemoryGB: 1, EvictionPolicy: "allkeys-lru"}}
	rc := reconciler.New(reconciler.SourceFunc(func(context.Context) ([]reconciler.Desired, error) { return []reconciler.Desired{d}, nil }), r, 1, 3)
	rc.Access = &oneGrant{grants: []reconciler.Grant{{Desired: d, Hash: "h"}}}
	res, err := rc.Pass(context.Background())
	if err != nil || len(res.Granted) != 1 || red.got["req-1"] != "h" {
		t.Fatalf("the password must reach the Redis backend through the router: %+v %v %v", res, err, red.got)
	}
	if err := (Router{Kafka: &rec{}}).Grant(context.Background(), 1, reconciler.Desired{Spec: policy.Request{Type: policy.Kafka}}, "h"); err == nil {
		t.Error("a backend that cannot give access must say so")
	}
}

// A Kubernetes namespace goes to the Kubernetes backend, with drift, repair and retirement forwarded.
func TestKubernetesRequestsReachTheKubernetesBackendThroughTheRouter(t *testing.T) {
	k := &capable{drift: []string{"cpu quota: approved 2 cores, live 8 cores"}}
	r := Router{Kubernetes: k}
	ctx := context.Background()
	d := reconciler.Desired{ID: "req-1", Spec: policy.Request{Type: policy.Kubernetes, Name: "acme-app"}}
	if err := r.Apply(ctx, 1, d); err != nil || len(k.applied) != 1 {
		t.Fatalf("apply: %v %v", err, k.applied)
	}
	if got, err := r.Drift(ctx, d); err != nil || len(got) != 1 {
		t.Fatalf("drift must be forwarded: %v %v", got, err)
	}
	if err := r.Repair(ctx, 1, d); err != nil || k.repaired != 1 {
		t.Fatalf("repair must be forwarded: %v %d", err, k.repaired)
	}
	if err := r.Retire(ctx, 1, d); err != nil || k.retired != 1 {
		t.Fatalf("retire must be forwarded: %v %d", err, k.retired)
	}
	if err := (Router{}).Apply(ctx, 1, d); err == nil {
		t.Fatal("an unconfigured Kubernetes backend is an error, not a silent skip")
	}
}
