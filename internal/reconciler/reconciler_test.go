package reconciler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

var ctx = context.Background()

func good(name string) policy.Request {
	return policy.Request{Type: policy.Kafka, Tenant: "acme", Tier: "B", Env: policy.Dev, Name: name,
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete"}
}

type src struct {
	mu sync.Mutex
	ds []Desired
}

func (s *src) Approved(context.Context) ([]Desired, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Desired(nil), s.ds...), nil
}

// fake is a backend that can fail on demand and enforces fencing.
type fake struct {
	mu      sync.Mutex
	res     map[string]bool
	creates map[string]int // times a resource was actually created
	applies int
	maxTok  uint64
	failing func(id string) error
	staleWr int // writes accepted with a token lower than a previously seen one
}

func newFake() *fake { return &fake{res: map[string]bool{}, creates: map[string]int{}} }

func (f *fake) Has(_ context.Context, d Desired) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.res[d.ID], nil
}

func (f *fake) Apply(_ context.Context, tok uint64, d Desired) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies++
	if tok < f.maxTok {
		return ErrStaleToken
	}
	f.maxTok = tok
	if f.failing != nil {
		if err := f.failing(d.ID); err != nil {
			return err
		}
	}
	if !f.res[d.ID] { // idempotent: re-apply of an existing resource is a no-op
		f.res[d.ID] = true
		f.creates[d.ID]++
	}
	return nil
}

func TestAppliesApprovedAndIsIdempotent(t *testing.T) {
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}, {ID: "r2", Spec: good("acme.b.events")}}}
	be := newFake()
	r := New(s, be, 1, 3)
	res, _ := r.Pass(ctx)
	if len(res.Applied) != 2 {
		t.Fatalf("%+v", res)
	}
	res, _ = r.Pass(ctx)
	if len(res.Applied) != 0 || res.Existing != 2 || be.applies != 2 {
		t.Fatalf("second pass must do nothing: %+v applies=%d", res, be.applies)
	}
}

func TestPolicyIsRecheckedBeforeApply(t *testing.T) {
	bad := good("acme.bad.events")
	bad.Env, bad.ReplicationFactor, bad.MinISR = policy.Prod, 1, 1 // violates prod policy
	be := newFake()
	res, _ := New(&src{ds: []Desired{{ID: "r1", Spec: bad}}}, be, 1, 3).Pass(ctx)
	if len(res.Dead) != 1 || be.applies != 0 {
		t.Fatalf("invalid spec reached the backend: %+v applies=%d", res, be.applies)
	}
}

func TestFencedInstanceStopsAndWritesNothing(t *testing.T) {
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}}}
	be := newFake()
	be.maxTok = 5                        // a newer leader (token 5) has already written
	res, _ := New(s, be, 3, 3).Pass(ctx) // we are token 3: stale
	if !res.Fenced || len(be.res) != 0 {
		t.Fatalf("stale instance wrote: %+v", res)
	}
}

func TestPersistentFailureGoesToDeadLetterAfterMaxAttempts(t *testing.T) {
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}, {ID: "r2", Spec: good("acme.b.events")}}}
	be := newFake()
	be.failing = func(id string) error {
		if id == "r1" {
			return errors.New("broker unreachable")
		}
		return nil
	}
	r := New(s, be, 1, 3)
	var dead []Dead
	for i := 0; i < 6; i++ {
		res, _ := r.Pass(ctx)
		dead = append(dead, res.Dead...)
	}
	if len(dead) != 1 || dead[0].ID != "r1" {
		t.Fatalf("dead: %+v", dead)
	}
	if !be.res["r2"] {
		t.Error("one poison request blocked the healthy one")
	}
	if be.applies > 3+1 { // r1 tried 3 times, r2 once
		t.Errorf("kept retrying a dead request: %d applies", be.applies)
	}
}

// Core property: whatever mix of backend failures, crashes (a brand-new
// reconciler with no memory) and stale instances occurs, once the backend
// recovers the reconciler converges to exactly the approved set, each
// resource created exactly once, and no stale write is ever accepted.
func TestConvergesUnderFailuresCrashesAndStaleInstances(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 12).Draw(t, "n")
		s := &src{}
		for i := 0; i < n; i++ {
			s.ds = append(s.ds, Desired{ID: fmt.Sprintf("r%02d", i), Spec: good(fmt.Sprintf("acme.t%02d.events", i))})
		}
		be := newFake()
		flaky := true
		be.failing = func(id string) error {
			if flaky && rapid.IntRange(0, 2).Draw(t, "fail "+id) == 0 {
				return errors.New("transient")
			}
			return nil
		}
		token := uint64(1)
		rec := New(s, be, token, 1000) // retries effectively unbounded here
		var stale *Reconciler
		for step := 0; step < 30; step++ {
			switch rapid.IntRange(0, 3).Draw(t, "action") {
			case 0:
				_, _ = rec.Pass(ctx)
			case 1: // crash: lose all in-memory state, new leader with higher token
				stale = rec
				token++
				rec = New(s, be, token, 1000)
			case 2: // the old instance wakes up and tries to write
				if stale != nil {
					before := len(be.res)
					res, _ := stale.Pass(ctx)
					if !res.Fenced && stale.Token < be.maxTok && len(be.res) != before {
						t.Fatalf("stale instance (token %d < %d) changed state", stale.Token, be.maxTok)
					}
				}
			case 3: // a request is approved later
				i := len(s.ds)
				s.mu.Lock()
				s.ds = append(s.ds, Desired{ID: fmt.Sprintf("r%02d", i+100), Spec: good(fmt.Sprintf("acme.late%02d.events", i))})
				s.mu.Unlock()
			}
		}
		flaky = false // the platform recovers
		for i := 0; i < 3; i++ {
			_, _ = rec.Pass(ctx)
		}
		want, _ := s.Approved(ctx)
		if len(be.res) != len(want) {
			t.Fatalf("converged to %d resources, want %d", len(be.res), len(want))
		}
		for _, d := range want {
			if !be.res[d.ID] {
				t.Fatalf("%s never applied", d.ID)
			}
		}
		for id, c := range be.creates {
			if c != 1 {
				t.Fatalf("%s created %d times", id, c)
			}
		}
	})
}

// The re-check must use the operator's tiers, not the built-ins: a request
// approved under a tier that allows 20 partitions must be created.
func TestPolicyRecheckUsesTheOperatorsTiers(t *testing.T) {
	sp := good("acme.big.events")
	sp.Partitions = 20 // built-in tier B allows 12
	custom := map[string]policy.Tier{"B": {Name: "B", MaxPartitions: 24, MaxRetentionDays: 30, MaxRedisMemoryGB: 8}}

	be := newFake()
	r := New(&src{ds: []Desired{{ID: "r1", Spec: sp}}}, be, 1, 3)
	r.Tiers = custom
	if res, _ := r.Pass(ctx); len(res.Applied) != 1 || len(res.Dead) != 0 {
		t.Fatalf("operator tier ignored: %+v", res)
	}

	be = newFake()
	res, _ := New(&src{ds: []Desired{{ID: "r1", Spec: sp}}}, be, 1, 3).Pass(ctx) // built-ins still apply when unset
	if len(res.Dead) != 1 {
		t.Fatalf("built-in tiers not used by default: %+v", res)
	}
}

type countingBackend struct {
	*fake
	has int
}

func (c *countingBackend) Has(ctx context.Context, d Desired) (bool, error) {
	c.has++
	return c.fake.Has(ctx, d)
}

// Between full sweeps a confirmed resource costs the platform nothing; a new
// one is still created at once; a resource deleted by hand comes back at the
// next full sweep.
func TestOnlyEveryNthPassChecksResourcesAlreadyConfirmed(t *testing.T) {
	be := &countingBackend{fake: newFake()}
	s := &src{ds: []Desired{{ID: "a", Spec: good("acme.orders.a")}, {ID: "b", Spec: good("acme.orders.b")}}}
	r := New(s, be, 1, 3)
	r.FullEvery = 3
	pass := func() Result {
		t.Helper()
		res, err := r.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := pass(); !res.Full || len(res.Applied) != 2 || be.has != 2 {
		t.Fatalf("pass 1: full=%v applied=%v has=%d", res.Full, res.Applied, be.has)
	}
	if res := pass(); res.Full || be.has != 2 {
		t.Fatalf("pass 2 must not ask the platform about confirmed resources: full=%v has=%d", res.Full, be.has)
	}
	s.ds = append(s.ds, Desired{ID: "c", Spec: good("acme.orders.c")})
	if res := pass(); res.Full || len(res.Applied) != 1 || be.has != 3 {
		t.Fatalf("pass 3: a new resource is created at once: full=%v applied=%v has=%d", res.Full, res.Applied, be.has)
	}
	delete(be.fake.res, "a") // deleted by hand
	if res := pass(); !res.Full || len(res.Applied) != 1 || res.Applied[0] != "a" {
		t.Fatalf("pass 4 (full) must notice and recreate a: %+v", res)
	}
}

type recordingSrc struct {
	*src
	dead []string
}

func (r *recordingSrc) DeadLetter(_ context.Context, id, reason string) error {
	r.dead = append(r.dead, id+": "+reason)
	return nil
}

func TestDeadLetterIsRecordedOnceThroughTheSource(t *testing.T) {
	s := &recordingSrc{src: &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}}}}
	be := newFake()
	be.failing = func(string) error { return errors.New("broker unreachable") }
	r := New(s, be, 1, 3)
	for i := 0; i < 6; i++ {
		_, _ = r.Pass(ctx)
	}
	if len(s.dead) != 1 || !strings.HasPrefix(s.dead[0], "r1: gave up after 3 attempts") {
		t.Fatalf("recorded: %v", s.dead)
	}
}

// A backend that cannot be reached must show up in the pass result, so the runner
// can log it and the reconciler can export it. Before, it left no trace at all.
type unreachable struct{ *fake }

func (unreachable) Has(context.Context, Desired) (bool, error) {
	return false, errors.New("brokers unreachable")
}

func TestUnreachableBackendIsReportedAsFailed(t *testing.T) {
	s := &src{ds: []Desired{{ID: "a", Spec: good("acme.orders.a")}, {ID: "b", Spec: good("acme.orders.b")}}}
	r := New(s, unreachable{newFake()}, 1, 3)
	res, err := r.Pass(ctx)
	if err != nil || len(res.Failed) != 2 {
		t.Fatalf("both requests must be reported as failed, got %+v %v", res.Failed, err)
	}
}

type brokenDrift struct{ *fake }

func (brokenDrift) Drift(context.Context, Desired) ([]string, error) {
	return nil, errors.New("unexpected template response")
}

func TestABrokenDriftCheckIsReportedNotSilentlyIgnored(t *testing.T) {
	be := brokenDrift{newFake()}
	be.res["a"] = true
	s := &src{ds: []Desired{{ID: "a", Spec: good("acme.orders.a")}}}
	res, _ := New(s, be, 1, 3).Pass(ctx)
	if len(res.Failed) != 1 || len(res.Drifted) != 0 {
		t.Fatalf("a drift check that errors must count as failed: failed %v drifted %v", res.Failed, res.Drifted)
	}
}
