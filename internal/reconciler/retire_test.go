package reconciler

import (
	"context"
	"errors"
	"testing"
)

type retireBackend struct {
	*fake
	retired []string
	err     error
}

func (b *retireBackend) Retire(_ context.Context, tok uint64, d Desired) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if tok < b.maxTok {
		return ErrStaleToken
	}
	b.maxTok = tok
	if b.err != nil {
		return b.err
	}
	b.retired = append(b.retired, d.Spec.Name)
	delete(b.res, d.ID)
	return nil
}

// A retirement source whose desired list drops the resource the moment its retirement is
// approved, as the real one does.
type retireSrc struct {
	*repairSrc
	want *src
}

func setupRetire() (*Reconciler, *retireBackend, *retireSrc) {
	be := &retireBackend{fake: newFake()}
	want := &src{ds: []Desired{{ID: "keep", Spec: good("acme.keep.events")}}}
	rs := &retireSrc{repairSrc: newRepairSrc(Desired{ID: "ret-1", Spec: good("acme.old.events")}), want: want}
	r := New(want, be, 5, 3)
	r.Retires = retireAdapter{rs}
	return r, be, rs
}

type retireAdapter struct{ *retireSrc }

func (a retireAdapter) Retirements(ctx context.Context) ([]Desired, error) { return a.Repairs(ctx) }

func TestAnApprovedRetirementDeletesTheResourceOnceAndTouchesNothingElse(t *testing.T) {
	r, be, rs := setupRetire()
	be.res["ret-1"] = true
	for i := 0; i < 3; i++ {
		res, err := r.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && (len(res.Retired) != 1 || res.Retired[0] != "ret-1") {
			t.Fatalf("first pass should retire it: %+v", res)
		}
		if i > 0 && len(res.Retired) != 0 {
			t.Fatalf("pass %d retired it again: %+v", i, res)
		}
	}
	if len(be.retired) != 1 || be.retired[0] != "acme.old.events" {
		t.Fatalf("exactly the approved resource: %v", be.retired)
	}
	if !be.res["keep"] || be.creates["keep"] != 1 {
		t.Errorf("an unrelated approved resource must be left alone (and still created once): %v %v", be.res, be.creates)
	}
	if got := rs.closed["ret-1"]; got == "" || got[:3] != "ok:" {
		t.Errorf("the retirement must be closed as done, got %q", got)
	}
}

func TestARetirementFailsClosedAfterTheAttemptLimitAndLeavesTheResource(t *testing.T) {
	r, be, rs := setupRetire()
	be.res["ret-1"] = true
	be.err = errors.New("broker unreachable")
	var res Result
	for i := 0; i < 3; i++ {
		res, _ = r.Pass(ctx)
	}
	if got := rs.closed["ret-1"]; got == "" || got[:5] != "fail:" {
		t.Fatalf("after the limit it must be closed as failed, got %q", got)
	}
	if len(res.Dead) != 1 || !be.res["ret-1"] {
		t.Errorf("a failed retirement is dead-lettered and the resource stays: dead=%v exists=%v", res.Dead, be.res["ret-1"])
	}
}

func TestAStaleLeaderCannotRetire(t *testing.T) {
	r, be, rs := setupRetire()
	be.res["ret-1"] = true
	be.maxTok = 9 // a newer leader exists; this reconciler holds token 5
	res, _ := r.Pass(ctx)
	if !res.Fenced || len(be.retired) != 0 {
		t.Fatalf("a fenced pass must retire nothing: fenced=%v retired=%v", res.Fenced, be.retired)
	}
	if _, closed := rs.closed["ret-1"]; closed {
		t.Error("a fenced pass must not close the retirement; the new leader will do it")
	}
}

// If the backend has no way to delete, the retirement is closed as failed, not left to loop.
func TestABackendThatCannotRetireClosesTheRetirementAsFailed(t *testing.T) {
	be := newFake()
	rs := &retireSrc{repairSrc: newRepairSrc(Desired{ID: "ret-1", Spec: good("acme.old.events")}), want: &src{}}
	r := New(rs.want, be, 5, 3)
	r.Retires = retireAdapter{rs}
	r.Pass(ctx) //nolint:errcheck
	if got := rs.closed["ret-1"]; got == "" || got[:5] != "fail:" {
		t.Fatalf("got %q", got)
	}
}
