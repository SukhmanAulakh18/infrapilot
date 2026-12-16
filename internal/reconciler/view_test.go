package reconciler

import (
	"context"
	"errors"
	"testing"
)

type sink struct {
	calls [][]Observation
	prune []bool
	err   error
}

func (s *sink) Record(_ context.Context, obs []Observation, prune bool) error {
	s.calls = append(s.calls, append([]Observation(nil), obs...))
	s.prune = append(s.prune, prune)
	return s.err
}

// blind cannot ask the platform about one resource.
type blind struct {
	*fake
	id string
}

func (b blind) Has(c context.Context, d Desired) (bool, error) {
	if d.ID == b.id {
		return false, errors.New("broker unreachable")
	}
	return b.fake.Has(c, d)
}

func states(obs []Observation) map[string]string {
	m := map[string]string{}
	for _, o := range obs {
		m[o.ID] = o.State
	}
	return m
}

func TestAPassReportsWhatItActuallyFoundOnThePlatform(t *testing.T) {
	be := newFake()
	be.failing = func(id string) error {
		if id == "r2" {
			return errors.New("create refused")
		}
		return nil
	}
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}, {ID: "r2", Spec: good("acme.b.events")}}}
	v := &sink{}
	r := New(s, blind{be, "r3"}, 1, 5)
	r.View = v
	s.ds = append(s.ds, Desired{ID: "r3", Spec: good("acme.c.events")})
	if _, err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got := states(v.calls[0])
	if got["r1"] != InSync || got["r2"] != Missing || got["r3"] != Unknown {
		t.Fatalf("created, refused and unreachable must be three different answers: %v", got)
	}
	if !v.prune[0] {
		t.Fatal("the first pass is a full one and must prune")
	}
}

func TestOnlyAFullPassPrunesAndAQuietPassWritesNothing(t *testing.T) {
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}}}
	v := &sink{}
	r := New(s, newFake(), 1, 5)
	r.FullEvery, r.View = 3, v
	for i := 0; i < 3; i++ {
		if _, err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// pass 1 full (creates), pass 2 quiet (r1 known, nothing touched), pass 3 quiet.
	if len(v.calls) != 1 || !v.prune[0] {
		t.Fatalf("quiet passes must not write: calls=%d prune=%v", len(v.calls), v.prune)
	}
	s.ds = append(s.ds, Desired{ID: "r2", Spec: good("acme.b.events")})
	if _, err := r.Pass(ctx); err != nil { // the fourth pass is a full one again
		t.Fatal(err)
	}
	last := len(v.calls) - 1
	if !v.prune[last] || states(v.calls[last])["r2"] != InSync {
		t.Fatalf("%v %v", v.prune, v.calls)
	}
	s.ds = s.ds[:1]
	r.FullEvery = 1
	if _, err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	last = len(v.calls) - 1
	if _, still := states(v.calls[last])["r2"]; still || !v.prune[last] {
		t.Fatal("a resource that is no longer desired must be left out of a pruning write")
	}
}

func TestAFencedInstanceRecordsNothingAndASinkFailureIsReportedNotFatal(t *testing.T) {
	s := &src{ds: []Desired{{ID: "r1", Spec: good("acme.a.events")}}}
	be := newFake()
	be.maxTok = 9
	v := &sink{}
	r := New(s, be, 1, 5)
	r.View = v
	if res, _ := r.Pass(ctx); !res.Fenced || len(v.calls) != 0 {
		t.Fatalf("a superseded instance must not write the view: %+v", v.calls)
	}
	v2 := &sink{err: errors.New("db down")}
	r2 := New(s, newFake(), 20, 5)
	r2.View = v2
	res, err := r2.Pass(ctx)
	if err != nil || len(res.Applied) != 1 || len(res.Failed) != 1 {
		t.Fatalf("the work still happens and the failure shows: %+v %v", res, err)
	}
}
