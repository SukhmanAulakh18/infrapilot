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
	rs, err := a.s.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	tiers := newTierCache(a.s.store)
	var out []reconciler.Desired
	for _, r := range rs {
		if r.Status != Approved || r.RepairOf != "" { // repairs are one-shot actions, not desired state
			continue
		}
		spec := r.Spec
		if tier, ok, err := tiers.of(ctx, r.Tenant); err != nil {
			return nil, err
		} else if ok {
			spec.Tier = tier
		}
		out = append(out, reconciler.Desired{ID: r.ID, Spec: spec})
	}
	return out, nil
}

// DeadLetter records in the audit log that the reconciler gave up on a request.
func (a ApprovedSource) DeadLetter(ctx context.Context, id, reason string) error {
	return a.s.log(ctx, "system:reconciler", "dead_letter", id, "deny", id, reason)
}

// RepairSource adapts approved repair requests to reconciler.RepairSource.
type RepairSource struct{ s *Service }

func (s *Service) RepairSource() reconciler.RepairSource { return RepairSource{s} }

// Repairs lists approved, not yet executed repair requests.
func (a RepairSource) Repairs(ctx context.Context) ([]reconciler.Desired, error) {
	rs, err := a.s.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	tiers := newTierCache(a.s.store)
	var out []reconciler.Desired
	for _, r := range rs {
		if r.Status != Approved || r.RepairOf == "" {
			continue
		}
		spec := r.Spec
		if tier, ok, err := tiers.of(ctx, r.Tenant); err != nil {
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

// tierCache looks each tenant's tier up once per pass instead of once per request.
type tierCache struct {
	st Store
	m  map[string]tierHit
}

type tierHit struct {
	tier string
	ok   bool
}

func newTierCache(st Store) *tierCache { return &tierCache{st: st, m: map[string]tierHit{}} }

func (c *tierCache) of(ctx context.Context, tenant string) (string, bool, error) {
	if h, seen := c.m[tenant]; seen {
		return h.tier, h.ok, nil
	}
	t, ok, err := c.st.TierOf(ctx, tenant)
	if err != nil {
		return "", false, err
	}
	c.m[tenant] = tierHit{t, ok}
	return t, ok, nil
}
