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
	Kafka, ES, Redis reconciler.Backend // any may be nil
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

var _ reconciler.Backend = Router{}
