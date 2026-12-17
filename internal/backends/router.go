// Package backends routes each approved request to the backend for its
// resource type. A type with no configured backend is an error, so the
// reconciler retries and eventually dead-letters it where a human will see it,
// rather than silently ignoring an approved request.
package backends

import (
	"context"
	"fmt"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

type Router struct {
	Kafka, ES, Redis, Kubernetes reconciler.Backend // any may be nil
}

func (r Router) pick(t policy.ResourceType) (reconciler.Backend, error) {
	var b reconciler.Backend
	switch t {
	case policy.Kafka:
		b = r.Kafka
	case policy.ES:
		b = r.ES
	case policy.Redis:
		b = r.Redis
	case policy.Kubernetes:
		b = r.Kubernetes
	default:
		return nil, fmt.Errorf("no backend for resource type %q", t)
	}
	if b == nil {
		return nil, fmt.Errorf("backend for %q is not configured", t)
	}
	return b, nil
}

func (r Router) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return false, err
	}
	return b.Has(ctx, d)
}

func (r Router) Apply(ctx context.Context, tok uint64, d reconciler.Desired) error {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return err
	}
	return b.Apply(ctx, tok, d)
}

// The optional capabilities are forwarded, or the reconciler (which looks for them on
// whatever backend it was given) would never see them: without these, drift was never
// detected and repairs always failed in the real reconciler.

// Drift forwards to the backend's drift check; a backend without one reports none.
func (r Router) Drift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return nil, err
	}
	if dd, ok := b.(reconciler.DriftDetector); ok {
		return dd.Drift(ctx, d)
	}
	return nil, nil
}

// Repair forwards to the backend's repair, which must exist to repair anything.
func (r Router) Repair(ctx context.Context, tok uint64, d reconciler.Desired) error {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return err
	}
	if rp, ok := b.(reconciler.Repairer); ok {
		return rp.Repair(ctx, tok, d)
	}
	return fmt.Errorf("the %s backend cannot repair", d.Spec.Type)
}

// Retire forwards to the backend's retire, which must exist to delete anything.
func (r Router) Retire(ctx context.Context, tok uint64, d reconciler.Desired) error {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return err
	}
	if rt, ok := b.(reconciler.Retirer); ok {
		return rt.Retire(ctx, tok, d)
	}
	return fmt.Errorf("the %s backend cannot retire", d.Spec.Type)
}

// Grant forwards to the backend's access grant, which must exist to give anyone access.
func (r Router) Grant(ctx context.Context, tok uint64, d reconciler.Desired, hash string) error {
	b, err := r.pick(d.Spec.Type)
	if err != nil {
		return err
	}
	if g, ok := b.(reconciler.Granter); ok {
		return g.Grant(ctx, tok, d, hash)
	}
	return fmt.Errorf("the %s backend cannot give access", d.Spec.Type)
}

var (
	_ reconciler.Granter       = Router{}
	_ reconciler.Backend       = Router{}
	_ reconciler.DriftDetector = Router{}
	_ reconciler.Repairer      = Router{}
	_ reconciler.Retirer       = Router{}
)
