package service

import (
	"context"
	"fmt"

	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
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
		if r.Status != Approved || r.RepairOf != "" { // repairs are one-shot actions, not desired state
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

// RepairSource adapts approved repair requests to reconciler.RepairSource.
type RepairSource struct{ s *Service }

func (s *Service) RepairSource() reconciler.RepairSource { return RepairSource{s} }

// Repairs lists approved, not yet executed repair requests.
func (a RepairSource) Repairs(ctx context.Context) ([]reconciler.Desired, error) {
	rs, err := a.s.store.ListRequests(ctx)
	if err != nil {
		return nil, err
	}
	var out []reconciler.Desired
	for _, r := range rs {
		if r.Status != Approved || r.RepairOf == "" {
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

// Complete closes a repair so it is never executed twice. The outcome and its
// audit entry commit together.
func (a RepairSource) Complete(ctx context.Context, id string, ok bool, detail string) error {
	_, err := a.s.store.UpdateRequest(ctx, id, func(w *Request) error {
		if w.Status != Approved || w.RepairOf == "" {
			return fmt.Errorf("%w: %s is not an open repair", ErrConflict, id)
		}
		w.Status = Repaired
		if !ok {
			w.Status = RepairFailed
		}
		return nil
	}, func(u Request) *AuditEntry {
		e := a.s.entry("system:reconciler", "repair.execute", u.Spec.Name, "allow", id, string(u.Status)+": "+detail)
		return &e
	})
	return err
}
