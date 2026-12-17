package service

import (
	"context"
	"errors"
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
	hashes, err := a.s.appliedHashes(ctx)
	if err != nil {
		return nil, err
	}
	owned, err := a.s.ownedSet(ctx)
	if err != nil {
		return nil, err
	}
	var out []reconciler.Desired
	for _, r := range desiredOf(rs) { // repairs and retirements are actions, not desired state
		spec := r.Spec
		if tier, ok, err := tiers.of(ctx, r.Tenant); err != nil {
			return nil, err
		} else if ok {
			spec.Tier = tier
		}
		out = append(out, reconciler.Desired{ID: r.ID, Spec: spec, Access: hashes[r.ID], Owned: isOwned(owned, r.ID)})
	}
	return out, nil
}

// DeadLetter records in the audit log that the reconciler gave up on a request.
// DeadLetter moves an approved request the reconciler gave up on to apply_failed, in
// one transaction with its audit entry. Before, the request stayed approved: it kept
// its quota for ever, looked fine to the requester, and was retried (and recorded
// again) by every new leader or restart. Only an approved, non-repair request moves,
// so a second call changes nothing and writes nothing.
func (a ApprovedSource) DeadLetter(ctx context.Context, id, reason string) error {
	moved := false
	_, err := a.s.store.UpdateRequest(ctx, id, func(w *Request) error {
		if w.Status == Approved && !w.oneShot() {
			w.Status, moved = ApplyFailed, true
		}
		return nil
	}, func(u Request) *AuditEntry {
		if !moved {
			return nil
		}
		e := a.s.entry("system:reconciler", "dead_letter", u.Spec.Name, "deny", id, reason)
		return &e
	})
	if errors.Is(err, ErrNotFound) {
		return nil // nothing to record against
	}
	return err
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
	hashes, err := a.s.appliedHashes(ctx)
	if err != nil {
		return nil, err
	}
	owned, err := a.s.ownedSet(ctx)
	if err != nil {
		return nil, err
	}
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
		out = append(out, reconciler.Desired{ID: r.ID, Spec: spec, Origin: r.RepairOf, Adopt: r.Adopt, Access: hashes[r.RepairOf], Owned: isOwned(owned, r.RepairOf)})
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
		done, failed := Repaired, RepairFailed
		if w.Adopt {
			done, failed = Adopted, AdoptFailed
		}
		w.Status = done
		if !ok {
			w.Status = failed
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
