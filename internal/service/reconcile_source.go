package service

import (
	"context"

	"github.com/SukhmanAulakh18/platformhub/internal/reconciler"
)

// ApprovedSource adapts the service's store to reconciler.Source. It re-attaches
// the tenant tier from the authoritative lookup, because Tier is not persisted
// with the spec (see policy.Request).
type ApprovedSource struct{ s *Service }

func (s *Service) ApprovedSource() reconciler.Source { return ApprovedSource{s} }

func (a ApprovedSource) Approved(ctx context.Context) ([]reconciler.Desired, error) {
	rs, err := a.s.store.ListRequests(ctx)
	if err != nil {
		return nil, err
	}
	var out []reconciler.Desired
	for _, r := range rs {
		if r.Status != Approved {
			continue
		}
		spec := r.Spec
		if tier, ok, err := a.s.store.TierOf(ctx, r.Tenant); err != nil {
			return nil, err
		} else if ok {
			spec.Tier = tier
		}
		out = append(out, reconciler.Desired{ID: r.ID, Spec: spec})
	}
	return out, nil
}
