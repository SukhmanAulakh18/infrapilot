package reconciler

import (
	"context"
	"sync"
	"testing"
)

// ownedSrc is a source that keeps an ownership record, like the real one.
type ownedSrc struct {
	mu    sync.Mutex
	ds    []Desired
	owned map[string]bool
	order []string // "own:<id>" as it happens, to check it comes before the create
}

func (s *ownedSrc) Approved(context.Context) ([]Desired, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Desired(nil), s.ds...)
	for i := range out {
		out[i].Owned = s.owned[out[i].ID]
	}
	return out, nil
}
func (s *ownedSrc) Own(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owned[id] = true
	s.order = append(s.order, "own:"+id)
	return nil
}

type orderBackend struct {
	*retireBackend
	src *ownedSrc
}

func (b *orderBackend) Apply(ctx context.Context, tok uint64, d Desired) error {
	b.src.mu.Lock()
	b.src.order = append(b.src.order, "apply:"+d.ID)
	b.src.mu.Unlock()
	return b.retireBackend.Apply(ctx, tok, d)
}

// A resource with the approved name that someone else made must not be adopted: adopting it would let
// an approved repair rewrite it and an approved retirement delete it, with its data.
func TestAResourceThatWasAlreadyThereIsReportedAndNeverAdopted(t *testing.T) {
	s := &ownedSrc{ds: []Desired{{ID: "r1", Spec: good("acme.theirs.events")}}, owned: map[string]bool{}}
	be := &retireBackend{fake: newFake()}
	be.res["r1"] = true // made by hand before the request
	be.res["ret-1"] = true
	r := New(s, be, 5, 3)
	res, err := r.Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Unmanaged) != 1 || res.Unmanaged[0] != "r1" || len(res.Applied) != 0 || be.applies != 0 {
		t.Fatalf("it is reported as unmanaged and nothing is written: %+v applies=%d", res, be.applies)
	}
	if len(res.Observed) != 1 || res.Observed[0].State != Unmanaged {
		t.Fatalf("the view must say so: %+v", res.Observed)
	}
	if s.owned["r1"] {
		t.Fatal("looking at it must not claim it")
	}

	// A retirement approved for it closes the request (so its quota is freed) and deletes nothing.
	rs := newRepairSrc(Desired{ID: "ret-1", Origin: "r1", Spec: good("acme.theirs.events")})
	r.Retires = retireAdapter{&retireSrc{repairSrc: rs, want: &src{}}}
	if _, err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(be.retired) != 0 || !be.res["r1"] || !be.res["ret-1"] {
		t.Fatalf("the resource must survive: retired=%v", be.retired)
	}
	if got := rs.closed["ret-1"]; got == "" || got[:3] != "ok:" {
		t.Fatalf("the retirement must close the request, or it holds its quota for ever: %q", got)
	}
}

// What InfraPilot creates is recorded as its own before the create, so it can be repaired and retired.
func TestWhatItCreatesIsRecordedFirstAndCanBeRetired(t *testing.T) {
	s := &ownedSrc{ds: []Desired{{ID: "r1", Spec: good("acme.mine.events")}}, owned: map[string]bool{}}
	be := &orderBackend{retireBackend: &retireBackend{fake: newFake()}, src: s}
	r := New(s, be, 5, 3)
	res, err := r.Pass(ctx)
	if err != nil || len(res.Applied) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if len(s.order) != 2 || s.order[0] != "own:r1" || s.order[1] != "apply:r1" {
		t.Fatalf("ownership is recorded before the create: %v", s.order)
	}
	if res, _ = r.Pass(ctx); len(res.Unmanaged) != 0 {
		t.Fatalf("its own resource is never unmanaged: %+v", res)
	}
	rs := newRepairSrc(Desired{ID: "ret-1", Origin: "r1", Spec: good("acme.mine.events"), Owned: true})
	r.Retires = retireAdapter{&retireSrc{repairSrc: rs, want: &src{}}}
	if _, err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(be.retired) != 1 {
		t.Fatalf("what it made can be retired: %v", be.retired)
	}
}

// A crash after the record and before the create leaves a record for a resource that does not exist,
// which the next pass simply creates.
func TestACrashBetweenTheRecordAndTheCreateIsHarmless(t *testing.T) {
	s := &ownedSrc{ds: []Desired{{ID: "r1", Spec: good("acme.mine.events")}}, owned: map[string]bool{"r1": true}}
	be := &retireBackend{fake: newFake()}
	r := New(s, be, 5, 3)
	res, _ := r.Pass(ctx)
	if len(res.Applied) != 1 || len(res.Unmanaged) != 0 {
		t.Fatalf("%+v", res)
	}
}

// An approved repair for a resource someone else made must not rewrite it.
func TestARepairIsRefusedForAResourceItDidNotCreate(t *testing.T) {
	s := &ownedSrc{ds: []Desired{{ID: "r1", Spec: good("acme.theirs.events")}}, owned: map[string]bool{}}
	be := &repairBackend{fake: newFake()}
	be.res["fix-1"] = true // the fake keys resources by the id it is handed
	r := New(s, be, 5, 3)
	rs := newRepairSrc(Desired{ID: "fix-1", Origin: "r1", Spec: good("acme.theirs.events")})
	r.Repairs = rs
	if _, err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if be.repairs != 0 {
		t.Fatalf("the resource was rewritten %d times", be.repairs)
	}
	if got := rs.closed["fix-1"]; got == "" || got[:5] != "fail:" {
		t.Fatalf("the repair is closed as refused: %q", got)
	}
}
