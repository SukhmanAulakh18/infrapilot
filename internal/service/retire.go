package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Retiring is the reverse of applying, and it goes through the same gate: a request that
// names an approved resource, one human in dev and two different humans in production
// (never the requester), an audit entry at each step, and the reconciler as the only thing
// that deletes. The client names the resource and types its name to confirm; the spec is
// copied from the original, so a retirement can never be used to delete anything else.
//
// The order of the final step matters because there is no transaction across two requests:
// the original is marked retired first, then the retirement. A crash between the two leaves
// the retirement approved, and running it again is safe because every backend treats a
// resource that is already gone as retired. The other order could recreate a deleted resource.

// oneShot reports whether the request is an action on an existing resource (a repair or a
// retirement) rather than a resource that should exist. One-shot requests hold no quota.
func (r Request) oneShot() bool { return r.RepairOf != "" || r.RetireOf != "" }

// RetirePlan is the dry run of a retirement: what it deletes, what it frees, and what it
// leaves behind. Nothing is changed by asking for it.
type RetirePlan struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Type              string  `json:"type"`
	Env               string  `json:"env"`
	Effect            string  `json:"effect"`
	Irreversible      bool    `json:"irreversible"`
	LeavesBehind      string  `json:"leaves_behind,omitempty"`
	FreesGB           float64 `json:"frees_gb"`
	FreesPool         string  `json:"frees_pool,omitempty"`
	SavesMonthly      float64 `json:"saves_monthly_showback"`
	RequiredApprovals int     `json:"required_approvals"`
	// Blocked is why a retirement cannot be requested right now; empty when it can.
	Blocked string   `json:"blocked,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

func retireEffect(sp policy.Request) (effect, leaves string, irreversible bool) {
	switch sp.Type {
	case policy.Kafka:
		return fmt.Sprintf("Deletes the Kafka topic %q and every message in it.", sp.Name), "", true
	case policy.ES:
		return fmt.Sprintf("Removes the Elasticsearch index template for %q, so no new index follows it.", sp.Name),
			"Indices that already exist, and the data in them, are NOT deleted. The team must remove them itself.", false
	case policy.Redis:
		return fmt.Sprintf("Removes the registration of the Redis namespace %q and the team's password user for it.", sp.Name),
			"Keys the team stored under that prefix are NOT deleted. The team must clear them itself.", false
	case policy.Kubernetes:
		return fmt.Sprintf("Deletes the Kubernetes namespace %q and everything running in it: workloads, services, config and secrets.", sp.Name),
			"The platform refuses while the namespace still holds persistent volume claims, so stored data is never deleted by a retirement. The team removes those first.", true
	}
	return "Removes the resource.", "", true
}

// PlanRetire explains a retirement before anyone asks for one.
func (s *Service) PlanRetire(ctx context.Context, p rbac.Principal, id string) (*RetirePlan, error) {
	orig, err := s.Status(ctx, p, id)
	if err != nil {
		return nil, err
	}
	sp := orig.Spec
	eff, leaves, irr := retireEffect(sp)
	kind, gb, _ := footprint(sp)
	pl := &RetirePlan{ID: orig.ID, Name: sp.Name, Type: string(sp.Type), Env: string(sp.Env), Effect: eff, LeavesBehind: leaves, Irreversible: irr,
		FreesGB: round1(gb), FreesPool: poolName(string(kind)), RequiredApprovals: needed(sp.Env), Notes: []string{}}
	pl.SavesMonthly = costFor(sp, kind, gb, s.lim.CostPrices()).Total
	if orig.oneShot() || orig.Status != Approved {
		pl.Blocked = fmt.Sprintf("only an approved resource can be retired (this request is %s)", orig.Status)
		return pl, nil
	}
	all, err := s.activeFor(ctx, orig.Tenant)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.RetireOf == orig.ID && (r.Status == PendingApproval || r.Status == Approved) {
			pl.Blocked = fmt.Sprintf("retirement %s is already open for this resource", r.ID)
			break
		}
	}
	if irr {
		pl.Notes = append(pl.Notes, "This cannot be undone. Anything still reading or writing the resource will start to fail.")
	}
	pl.Notes = append(pl.Notes, "Once it is retired its quota is freed and the name can be requested again.")
	return pl, nil
}

// RequestRetire opens a retirement for an approved resource. confirmName must equal the
// resource's name exactly, so a wrong id (or a model's guess) cannot retire the wrong thing.
func (s *Service) RequestRetire(ctx context.Context, p rbac.Principal, originalID, confirmName string) (*Request, error) {
	orig, err := s.get(ctx, p, originalID)
	if err != nil {
		if lerr := s.log(ctx, p.Subject, "retire", originalID, "deny", originalID, err.Error()); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	spec, err := s.check(ctx, p, "retire", orig.Spec)
	if err != nil {
		return nil, err
	}
	deny := func(detail string, err error) (*Request, error) {
		if lerr := s.log(ctx, p.Subject, "retire", spec.Name, "deny", originalID, detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	if orig.oneShot() || orig.Status != Approved {
		return deny("not an approved resource", fmt.Errorf("%w: only an approved resource can be retired (request is %s)", ErrConflict, orig.Status))
	}
	if confirmName != orig.Spec.Name {
		return deny("name not confirmed", fmt.Errorf("%w: to retire this resource, confirm its exact name %q", ErrConflict, orig.Spec.Name))
	}
	unlock, err := s.exclusive(ctx) // "none already open" and the insert must be one step
	if err != nil {
		return nil, err
	}
	defer unlock()
	all, err := s.active(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.RetireOf == originalID && (r.Status == PendingApproval || r.Status == Approved) {
			return deny("retirement already open", fmt.Errorf("%w: retirement %s is already open for this resource", ErrConflict, r.ID))
		}
	}
	r := &Request{
		Tenant: orig.Tenant, Requester: p.Subject, Spec: orig.Spec, Status: PendingApproval, RetireOf: originalID,
		Needed: needed(orig.Spec.Env), Created: s.now(), Expires: s.now().Add(s.ttl),
	}
	if err := s.store.CreateRequest(ctx, r, func(c Request) AuditEntry {
		return s.entry(p.Subject, "retire.request", spec.Name, "allow", c.ID, "retire of "+originalID)
	}); err != nil {
		return nil, err
	}
	return r, nil
}

// RetireSource adapts approved retirements to reconciler.RetireSource.
type RetireSource struct{ s *Service }

func (s *Service) RetireSource() reconciler.RetireSource { return RetireSource{s} }

// Retirements lists approved retirements that have not been carried out.
func (a RetireSource) Retirements(ctx context.Context) ([]reconciler.Desired, error) {
	rs, err := a.s.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	owned, err := a.s.ownedSet(ctx)
	if err != nil {
		return nil, err
	}
	var out []reconciler.Desired
	for _, r := range rs {
		if r.Status == Approved && r.RetireOf != "" {
			out = append(out, reconciler.Desired{ID: r.ID, Spec: r.Spec, Origin: r.RetireOf, Owned: isOwned(owned, r.RetireOf)})
		}
	}
	return out, nil
}

// Complete closes a retirement so it is never executed twice. On success the original is
// marked retired first (see the note at the top), which frees its quota; each change is
// committed with its own audit entry.
func (a RetireSource) Complete(ctx context.Context, id string, ok bool, detail string) error {
	r, found, err := a.s.store.GetRequest(ctx, id)
	if err != nil {
		return err
	}
	if !found || r.RetireOf == "" || r.Status != Approved {
		return fmt.Errorf("%w: %s is not an open retirement", ErrConflict, id)
	}
	if ok {
		_, err := a.s.store.UpdateRequest(ctx, r.RetireOf, func(w *Request) error {
			if w.Status == Retired {
				return nil // a repeated run: already done
			}
			if w.Status != Approved {
				return fmt.Errorf("%w: %s is %s, not approved", ErrConflict, w.ID, w.Status)
			}
			w.Status = Retired
			return nil
		}, func(u Request) *AuditEntry {
			e := a.s.entry("system:reconciler", "retire.execute", u.Spec.Name, "allow", u.ID, "retired by "+id+": "+detail)
			return &e
		})
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	_, err = a.s.store.UpdateRequest(ctx, id, func(w *Request) error {
		if w.Status != Approved || w.RetireOf == "" {
			return fmt.Errorf("%w: %s is not an open retirement", ErrConflict, id)
		}
		w.Status = Retired
		if !ok {
			w.Status = RetireFailed
		}
		return nil
	}, func(u Request) *AuditEntry {
		e := a.s.entry("system:reconciler", "retire.execute", u.Spec.Name, "allow", id, string(u.Status)+": "+detail)
		if !ok {
			e.Outcome = "deny"
		}
		return &e
	})
	return err
}
