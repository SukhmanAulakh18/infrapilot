package reconciler

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type repairSrc struct {
	mu     sync.Mutex
	open   []Desired
	closed map[string]string // id -> "ok:" / "fail:" + detail
}

func newRepairSrc(ds ...Desired) *repairSrc { return &repairSrc{open: ds, closed: map[string]string{}} }

func (r *repairSrc) Repairs(context.Context) ([]Desired, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Desired(nil), r.open...), nil
}
func (r *repairSrc) Complete(_ context.Context, id string, ok bool, detail string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	tag := "fail:"
	if ok {
		tag = "ok:"
	}
	r.closed[id] = tag + detail
	var rest []Desired
	for _, d := range r.open {
		if d.ID != id {
			rest = append(rest, d)
		}
	}
	r.open = rest
	return nil
}

// repairBackend is the fake plus a Repair that records what it did.
type repairBackend struct {
	*fake
	repairs int
	err     error
}

func (b *repairBackend) Repair(_ context.Context, tok uint64, d Desired) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if tok < b.maxTok {
		return ErrStaleToken
	}
	b.maxTok = tok
	b.repairs++
	return b.err
}

func setupRepair(t *testing.T) (*Reconciler, *repairBackend, *repairSrc) {
	t.Helper()
	be := &repairBackend{fake: newFake()}
	be.res["orig"] = true
	rs := newRepairSrc(Desired{ID: "rep-1", Spec: good("acme.a.events")})
	// rep-1 repairs the resource that exists under id "rep-1"
	be.res["rep-1"] = true
	r := New(&src{}, be, 5, 3)
	r.Repairs = rs
	return r, be, rs
}

func TestApprovedRepairRunsExactlyOnce(t *testing.T) {
	r, be, rs := setupRepair(t)
	for i := 0; i < 3; i++ {
		res, err := r.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(res.Repaired) != 1 || res.Repaired[0] != "rep-1") {
			t.Fatalf("%+v", res)
		}
	}
	if be.repairs != 1 || rs.closed["rep-1"][:3] != "ok:" {
		t.Fatalf("repairs=%d closed=%v", be.repairs, rs.closed)
	}
}

func TestRepairWithoutRepairerOrWithPolicyViolationIsClosedFailedNotRun(t *testing.T) {
	// backend without the Repairer capability
	be := newFake()
	be.res["rep-1"] = true
	rs := newRepairSrc(Desired{ID: "rep-1", Spec: good("acme.a.events")})
	r := New(&src{}, be, 1, 3)
	r.Repairs = rs
	res, _ := r.Pass(ctx)
	if rs.closed["rep-1"][:5] != "fail:" || len(res.Dead) != 1 {
		t.Fatalf("%v %+v", rs.closed, res)
	}
	// a spec that no longer passes policy is never executed
	bad := good("acme.a.events")
	bad.ReplicationFactor = 1
	bad.Env = "prod"
	rb := &repairBackend{fake: newFake()}
	rb.res["rep-2"] = true
	rs2 := newRepairSrc(Desired{ID: "rep-2", Spec: bad})
	r2 := New(&src{}, rb, 1, 3)
	r2.Repairs = rs2
	_, _ = r2.Pass(ctx)
	if rb.repairs != 0 || rs2.closed["rep-2"][:5] != "fail:" {
		t.Fatalf("repairs=%d closed=%v", rb.repairs, rs2.closed)
	}
}

func TestUnrepairableIsClosedFailedAndStaleTokenStopsTheLoop(t *testing.T) {
	r, be, rs := setupRepair(t)
	be.err = errors.Join(ErrUnrepairable, errors.New("partitions cannot shrink"))
	_, _ = r.Pass(ctx)
	if rs.closed["rep-1"][:5] != "fail:" {
		t.Fatalf("%v", rs.closed)
	}

	r, be, rs = setupRepair(t)
	be.maxTok = 99 // a newer leader exists
	res, _ := r.Pass(ctx)
	if !res.Fenced || be.repairs != 0 || len(rs.closed) != 0 {
		t.Fatalf("a fenced instance must do nothing and leave the repair open: %+v %v", res, rs.closed)
	}
}

func TestTransientRepairFailureRetriesThenGivesUp(t *testing.T) {
	r, be, rs := setupRepair(t)
	be.err = errors.New("broker unavailable")
	for i := 0; i < 2; i++ {
		_, _ = r.Pass(ctx)
		if len(rs.closed) != 0 {
			t.Fatal("must keep the repair open while retries remain")
		}
	}
	_, _ = r.Pass(ctx) // MaxAttempts = 3
	if rs.closed["rep-1"][:5] != "fail:" {
		t.Fatalf("%v", rs.closed)
	}
}

func TestRepairOfAMissingResourceDoesNotInvokeRepair(t *testing.T) {
	r, be, rs := setupRepair(t)
	delete(be.res, "rep-1")
	_, _ = r.Pass(ctx)
	if be.repairs != 0 || rs.closed["rep-1"][:3] != "ok:" {
		t.Fatalf("repairs=%d %v", be.repairs, rs.closed)
	}
}
