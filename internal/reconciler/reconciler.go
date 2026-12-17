// Package reconciler applies approved requests to the real platforms.
//
// Design rules, each enforced by a test:
//   - Level-triggered: every pass compares desired state (approved requests)
//     with actual state (the backend) and acts only on the difference. It never
//     trusts its own memory of what it did, so a crash and restart converges.
//   - Idempotent: applying the same request twice leaves one resource.
//   - Fenced: every write carries a monotonically increasing token; the backend
//     rejects a token lower than one it has seen, so a paused or partitioned
//     old instance cannot overwrite a newer leader's work.
//   - Defence in depth: policy is re-evaluated immediately before applying.
//   - Bounded retries: after MaxAttempts a request goes to a dead-letter list
//     for a human instead of retrying forever.
package reconciler

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

// Desired is one approved request.
type Desired struct {
	ID   string
	Spec policy.Request
	// Origin is the approved request a repair or retirement acts on; empty for the request itself.
	Origin string
	// Access is the hash of the password applied to this resource, empty if none was issued.
	Access string
	// Owned says InfraPilot created this resource (or was about to when it last tried). A resource
	// that exists without it was made by someone else: it is reported, never repaired or deleted.
	// Only checked when the Source is an OwnerRecorder; any other Source's resources are all owned.
	Owned bool
	// Adopt marks a repair that must not change the resource: it only records that InfraPilot now owns it.
	Adopt bool
}

// OwnerRecorder is an optional capability of a Source: durably record, before the first create,
// that InfraPilot made this resource. Recording first (not after) means a crash between the two
// leaves a record for something that does not exist yet, which is harmless, and never the reverse.
type OwnerRecorder interface {
	Own(ctx context.Context, id string) error
}

// Resource is the request that was approved for this resource: the one a repair or retirement acts on.
func (d Desired) Resource() string {
	if d.Origin != "" {
		return d.Origin
	}
	return d.ID
}

// Source lists requests that are approved and should exist. Implementations
// MUST set Spec.Tier from the server-side tenant lookup: Tier is never
// serialized (a client must not choose it), so a spec reloaded from storage
// has none and would fail the policy re-check.
type Source interface {
	Approved(ctx context.Context) ([]Desired, error)
}

// ErrUnrepairable means the live resource differs from what was approved in a
// way that cannot be corrected automatically and safely (for example Kafka
// cannot shrink partitions or change replication without a reassignment). The
// backend must have changed nothing when it returns this.
var ErrUnrepairable = errors.New("unrepairable automatically")

// Repairer is an optional Backend capability: bring an existing resource back to
// the approved spec. Idempotent, fenced like Apply, and only ever called for a
// repair that humans approved.
type Repairer interface {
	Repair(ctx context.Context, token uint64, d Desired) error
}

// RepairSource lists approved repairs and closes them once executed.
type RepairSource interface {
	Repairs(ctx context.Context) ([]Desired, error)
	Complete(ctx context.Context, id string, ok bool, detail string) error
}

// Retirer is an optional Backend capability: delete a resource whose retirement
// humans approved. It must be idempotent (a resource that is already gone counts
// as retired), fenced like Apply, and touch only the one resource the request names.
type Retirer interface {
	Retire(ctx context.Context, token uint64, d Desired) error
}

// RetireSource lists approved retirements and closes them once executed.
type RetireSource interface {
	Retirements(ctx context.Context) ([]Desired, error)
	Complete(ctx context.Context, id string, ok bool, detail string) error
}

// DeadLetterRecorder is an optional capability of a Source: durably record that
// a request was given up on (policy re-check failed, or retries ran out).
type DeadLetterRecorder interface {
	DeadLetter(ctx context.Context, id, reason string) error
}

// SourceFunc adapts a function to Source.
type SourceFunc func(context.Context) ([]Desired, error)

func (f SourceFunc) Approved(ctx context.Context) ([]Desired, error) { return f(ctx) }

// ErrStaleToken is returned by a backend that has seen a newer token.
var ErrStaleToken = errors.New("stale fencing token")

// Backend is the platform being managed (Kafka, Elasticsearch, Redis).
type Backend interface {
	// Has reports whether the resource for this request already exists, by
	// asking the platform itself (not by consulting our own records).
	Has(ctx context.Context, d Desired) (bool, error)
	// Apply creates the resource. It must be idempotent per ID and must reject
	// a token lower than the highest it has seen with ErrStaleToken.
	Apply(ctx context.Context, token uint64, d Desired) error
}

// Fence rejects writers holding a stale token. Advance atomically records the
// highest token seen and returns ErrStaleToken if the caller's is lower.
type Fence interface {
	Advance(ctx context.Context, token uint64) error
}

type Dead struct {
	ID     string
	Reason string
}

// DriftDetector is an optional Backend capability: report how an existing
// resource differs from what was approved. Detection only. Repair is deliberately
// not automatic: Kafka cannot shrink partitions, changing replication needs a
// partition reassignment, and silently overwriting a setting someone changed
// during an incident would be worse than reporting it.
type DriftDetector interface {
	Drift(ctx context.Context, d Desired) ([]string, error)
}

// Differs words one drifted setting the same way for every backend: what was approved
// and what is live, with an empty live value read as "not set".
func Differs(setting, approved, live string) string {
	if live == "" {
		live = "not set"
	}
	return setting + ": approved " + approved + ", live " + live
}

// Drifted names an approved resource whose live settings differ from approval.
type Drifted struct {
	ID    string
	Diffs []string
}

// What a pass saw of one approved resource on the platform itself.
const (
	InSync       = "in_sync"   // exists and matches what was approved
	DriftedState = "drifted"   // exists but its live settings differ
	Missing      = "missing"   // approved but not on the platform (and could not be created this pass)
	Unknown      = "unknown"   // the check itself failed, so nothing is known
	Unmanaged    = "unmanaged" // exists, but InfraPilot did not create it, so it is not touched
)

// Observation is the live state of one approved resource at the end of a pass.
type Observation struct {
	ID    string
	State string
	Diffs []string
}

// ViewSink records what passes observed so people can see it. prune is true on a
// full pass: every approved resource was looked at, so any record not in obs is
// stale (retired, dead-lettered) and must go.
type ViewSink interface {
	Record(ctx context.Context, obs []Observation, prune bool) error
}

type Result struct {
	Applied  []string
	Existing int
	Drifted  []Drifted
	Repaired []string
	Retired  []string
	// Unmanaged names approved requests whose resource already existed and was not made by InfraPilot.
	Unmanaged []string
	Granted   []string // passwords put on the platform this pass
	// Failed names the requests this pass could not check, apply or repair (backend
	// unreachable, a broken drift check). The runner logs them and the reconciler
	// exports their count; nothing here is fatal to the pass.
	Failed []string
	Dead   []Dead
	Fenced bool // this instance was superseded and stopped
	Full   bool // every resource was checked this pass, so Drifted is the complete list
	// Observed is what this pass saw of each resource it touched. A full pass touches all of them.
	Observed []Observation
}

type Reconciler struct {
	Src         Source
	Be          Backend
	Token       uint64 // fencing token of this instance (from the lock)
	MaxAttempts int
	Repairs     RepairSource // optional: approved repairs to execute
	Retires     RetireSource // optional: approved retirements to execute
	View        ViewSink     // optional: where to record what each pass saw on the platform
	Access      AccessSource // optional: passwords people asked for, to put on the platform
	// Tiers is the tier table the policy re-check uses. It must be the one the API
	// approved requests under; nil means the built-in tiers.
	Tiers map[string]policy.Tier
	// FullEvery is how often a pass looks at every resource: whether it still
	// exists and whether it drifted. Passes in between only handle resources not
	// yet confirmed to exist, so steady-state load on the platform is one full
	// sweep per FullEvery passes, not per pass. 0 or 1 means every pass is full.
	// The first pass of a new leader is always full.
	FullEvery int

	attempts map[string]int
	dead     map[string]bool
	known    map[string]bool // confirmed to exist since the last full pass
	passes   int
}

// enforceOwner is true when the source keeps an ownership record. Without one (a plain test source)
// every resource counts as owned, as before.
func (r *Reconciler) enforceOwner() bool { _, ok := r.Src.(OwnerRecorder); return ok }

func New(src Source, be Backend, token uint64, maxAttempts int) *Reconciler {
	return &Reconciler{Src: src, Be: be, Token: token, MaxAttempts: maxAttempts,
		attempts: map[string]int{}, dead: map[string]bool{}, known: map[string]bool{}}
}

// Pass runs one reconciliation. Failures of individual requests do not stop
// the pass; being fenced does.
func (r *Reconciler) Pass(ctx context.Context) (Result, error) {
	var res Result
	want, err := r.Src.Approved(ctx)
	if err != nil {
		return res, fmt.Errorf("list approved: %w", err)
	}
	sort.Slice(want, func(i, j int) bool { return want[i].ID < want[j].ID })
	full := r.FullEvery <= 1 || r.passes%r.FullEvery == 0
	r.passes++
	if full {
		clear(r.known)
	}
	res.Full = full
	for _, d := range want {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if r.dead[d.ID] {
			continue
		}
		if r.known[d.ID] {
			continue
		}
		has, err := r.Be.Has(ctx, d)
		if err != nil {
			res.Failed = append(res.Failed, d.ID)
			res.Observed = append(res.Observed, Observation{ID: d.ID, State: Unknown})
			continue
		}
		if has && r.enforceOwner() && !d.Owned {
			// Same name, made by someone else. Adopting it would let a repair rewrite it and a
			// retirement delete it, so it is only reported until a person removes or renames one.
			r.known[d.ID] = true
			res.Unmanaged = append(res.Unmanaged, d.ID)
			res.Observed = append(res.Observed, Observation{ID: d.ID, State: Unmanaged})
			continue
		}
		if has {
			r.known[d.ID] = true
			res.Existing++
			ob := Observation{ID: d.ID, State: InSync}
			if dd, ok := r.Be.(DriftDetector); ok {
				diffs, err := dd.Drift(ctx, d)
				switch {
				case err != nil: // not "no drift": the check itself is broken, and that must show
					res.Failed = append(res.Failed, d.ID)
					ob.State = Unknown
				case len(diffs) > 0:
					res.Drifted = append(res.Drifted, Drifted{ID: d.ID, Diffs: diffs})
					ob.State, ob.Diffs = DriftedState, diffs
				}
			}
			res.Observed = append(res.Observed, ob)
			continue
		}
		if dec := r.evaluate(d.Spec); !dec.Allowed {
			r.kill(ctx, &res, d.ID, "policy re-check failed: "+dec.Violations[0].Code)
			continue
		}
		if or, ok := r.Src.(OwnerRecorder); ok {
			if err := or.Own(ctx, d.ID); err != nil {
				res.Failed = append(res.Failed, d.ID)
				continue
			}
		}
		switch err := r.Be.Apply(ctx, r.Token, d); {
		case err == nil:
			res.Applied = append(res.Applied, d.ID)
			res.Observed = append(res.Observed, Observation{ID: d.ID, State: InSync})
			r.known[d.ID] = true
			delete(r.attempts, d.ID)
		case errors.Is(err, ErrStaleToken):
			res.Fenced = true
			return res, nil // a newer instance owns this; do nothing more
		default:
			res.Failed = append(res.Failed, d.ID)
			res.Observed = append(res.Observed, Observation{ID: d.ID, State: Missing})
			if r.attempts[d.ID]++; r.attempts[d.ID] >= r.MaxAttempts {
				r.kill(ctx, &res, d.ID, fmt.Sprintf("gave up after %d attempts: %v", r.MaxAttempts, err))
			}
		}
	}
	if r.View != nil && !res.Fenced && (full || len(res.Observed) > 0) {
		// Before repairs and retirements, so what is shown is what this pass found.
		if err := r.View.Record(ctx, res.Observed, full); err != nil {
			res.Failed = append(res.Failed, "backend view: "+err.Error())
		}
	}
	if r.Repairs != nil && !res.Fenced {
		r.repairs(ctx, &res)
	}
	if r.Access != nil && !res.Fenced {
		r.grants(ctx, &res)
	}
	if r.Retires != nil && !res.Fenced {
		r.retirements(ctx, &res)
	}
	return res, nil
}

// retirements deletes approved-for-retirement resources. It runs last, after the
// create and repair work, and the source has already taken these resources out of
// the desired state, so this pass cannot recreate one it is about to delete. Each
// retirement is closed when done and closed as failed when the backend cannot do
// it or keeps failing; a human must then ask again.
func (r *Reconciler) retirements(ctx context.Context, res *Result) {
	list, err := r.Retires.Retirements(ctx)
	if err != nil {
		res.Failed = append(res.Failed, "retirements: "+err.Error())
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	for _, d := range list {
		if ctx.Err() != nil || res.Fenced {
			return
		}
		finish := func(ok bool, detail string) {
			if err := r.Retires.Complete(ctx, d.ID, ok, detail); err != nil {
				res.Failed = append(res.Failed, d.ID)
				return
			}
			if ok {
				res.Retired = append(res.Retired, d.ID)
			} else {
				res.Dead = append(res.Dead, Dead{ID: d.ID, Reason: detail})
			}
		}
		if r.enforceOwner() && !d.Owned {
			// Close the request and free its quota, but delete nothing: the resource is not ours.
			// Refusing instead would leave the request approved for ever, holding quota nobody can release.
			finish(true, "request closed; the resource was not deleted because InfraPilot did not create it")
			continue
		}
		rt, ok := r.Be.(Retirer)
		if !ok {
			finish(false, "backend cannot retire this resource type")
			continue
		}
		switch err := rt.Retire(ctx, r.Token, d); {
		case err == nil:
			delete(r.attempts, d.ID)
			delete(r.known, d.ID)
			finish(true, "deleted from the platform")
		case errors.Is(err, ErrStaleToken):
			res.Fenced = true
		default:
			res.Failed = append(res.Failed, d.ID)
			if r.attempts[d.ID]++; r.attempts[d.ID] >= r.MaxAttempts {
				finish(false, fmt.Sprintf("gave up after %d attempts: %v", r.MaxAttempts, err))
			}
		}
	}
}

// repairs executes approved repairs. Each runs at most once to completion: it
// is closed on success, and closed as failed when it cannot be done safely or
// keeps failing, so a human must request a new one.
func (r *Reconciler) repairs(ctx context.Context, res *Result) {
	list, err := r.Repairs.Repairs(ctx)
	if err != nil {
		res.Failed = append(res.Failed, "repairs: "+err.Error())
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	for _, d := range list {
		if ctx.Err() != nil || res.Fenced {
			return
		}
		finish := func(ok bool, detail string) {
			if err := r.Repairs.Complete(ctx, d.ID, ok, detail); err != nil {
				res.Failed = append(res.Failed, d.ID)
				return
			}
			if ok {
				res.Repaired = append(res.Repaired, d.ID)
			} else {
				res.Dead = append(res.Dead, Dead{ID: d.ID, Reason: detail})
			}
		}
		rep, ok := r.Be.(Repairer)
		if !ok {
			finish(false, "backend cannot repair this resource type")
			continue
		}
		if dec := r.evaluate(d.Spec); !dec.Allowed {
			finish(false, "policy re-check failed: "+dec.Violations[0].Code)
			continue
		}
		has, err := r.Be.Has(ctx, d)
		if err != nil {
			res.Failed = append(res.Failed, d.ID)
			continue
		}
		if d.Adopt {
			// Taking over an existing resource: approved by people, and it changes nothing on the platform.
			oo, can := r.Src.(OwnerRecorder)
			switch {
			case !has:
				finish(false, "nothing to adopt: the resource does not exist")
			case !can || d.Owned:
				finish(false, "nothing to adopt: InfraPilot already manages this resource")
			default:
				if err := oo.Own(ctx, d.Resource()); err != nil {
					res.Failed = append(res.Failed, d.ID)
					break
				}
				finish(true, "adopted: InfraPilot now manages this resource; it was not changed")
			}
			continue
		}
		if has && r.enforceOwner() && !d.Owned {
			finish(false, "refused: InfraPilot did not create this resource, so it will not change it")
			continue
		}
		if !has { // nothing to correct; the normal pass creates it
			finish(true, "resource does not exist; nothing to repair")
			continue
		}
		switch err := rep.Repair(ctx, r.Token, d); {
		case err == nil:
			delete(r.attempts, d.ID)
			finish(true, "live settings restored to the approved spec")
		case errors.Is(err, ErrStaleToken):
			res.Fenced = true
		case errors.Is(err, ErrUnrepairable):
			finish(false, err.Error())
		default:
			res.Failed = append(res.Failed, d.ID)
			if r.attempts[d.ID]++; r.attempts[d.ID] >= r.MaxAttempts {
				finish(false, fmt.Sprintf("gave up after %d attempts: %v", r.MaxAttempts, err))
			}
		}
	}
}

func (r *Reconciler) evaluate(sp policy.Request) policy.Decision {
	if r.Tiers == nil {
		return policy.Evaluate(sp)
	}
	return policy.EvaluateWith(sp, r.Tiers)
}

func (r *Reconciler) kill(ctx context.Context, res *Result, id, reason string) {
	r.dead[id] = true
	res.Dead = append(res.Dead, Dead{ID: id, Reason: reason})
	// A log line and a metric are all a restart would leave of this. When the
	// source can, also put it where the requester and an auditor can see it.
	if rec, ok := r.Src.(DeadLetterRecorder); ok {
		if err := rec.DeadLetter(ctx, id, reason); err != nil {
			res.Failed = append(res.Failed, "dead-letter record for "+id+": "+err.Error())
		}
	}
}
