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
}

// Source lists requests that are approved and should exist. Implementations
// MUST set Spec.Tier from the server-side tenant lookup: Tier is never
// serialized (a client must not choose it), so a spec reloaded from storage
// has none and would fail the policy re-check.
type Source interface {
	Approved(ctx context.Context) ([]Desired, error)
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

// Drifted names an approved resource whose live settings differ from approval.
type Drifted struct {
	ID    string
	Diffs []string
}

type Result struct {
	Applied  []string
	Existing int
	Drifted  []Drifted
	Failed   []string
	Dead     []Dead
	Fenced   bool // this instance was superseded and stopped
}

type Reconciler struct {
	Src         Source
	Be          Backend
	Token       uint64 // fencing token of this instance (from the lock)
	MaxAttempts int

	attempts map[string]int
	dead     map[string]bool
}

func New(src Source, be Backend, token uint64, maxAttempts int) *Reconciler {
	return &Reconciler{Src: src, Be: be, Token: token, MaxAttempts: maxAttempts,
		attempts: map[string]int{}, dead: map[string]bool{}}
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
	for _, d := range want {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if r.dead[d.ID] {
			continue
		}
		has, err := r.Be.Has(ctx, d)
		if err != nil {
			res.Failed = append(res.Failed, d.ID)
			continue
		}
		if has {
			res.Existing++
			if dd, ok := r.Be.(DriftDetector); ok {
				if diffs, err := dd.Drift(ctx, d); err == nil && len(diffs) > 0 {
					res.Drifted = append(res.Drifted, Drifted{ID: d.ID, Diffs: diffs})
				}
			}
			continue
		}
		if dec := policy.Evaluate(d.Spec); !dec.Allowed {
			r.kill(&res, d.ID, "policy re-check failed: "+dec.Violations[0].Code)
			continue
		}
		switch err := r.Be.Apply(ctx, r.Token, d); {
		case err == nil:
			res.Applied = append(res.Applied, d.ID)
			delete(r.attempts, d.ID)
		case errors.Is(err, ErrStaleToken):
			res.Fenced = true
			return res, nil // a newer instance owns this; do nothing more
		default:
			res.Failed = append(res.Failed, d.ID)
			if r.attempts[d.ID]++; r.attempts[d.ID] >= r.MaxAttempts {
				r.kill(&res, d.ID, fmt.Sprintf("gave up after %d attempts: %v", r.MaxAttempts, err))
			}
		}
	}
	return res, nil
}

func (r *Reconciler) kill(res *Result, id, reason string) {
	r.dead[id] = true
	res.Dead = append(res.Dead, Dead{ID: id, Reason: reason})
}
