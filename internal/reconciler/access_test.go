package reconciler

import (
	"context"
	"errors"
	"testing"
)

// grantFake is a backend that can also give access, and records what it was asked to do.
type grantFake struct {
	*fake
	granted map[string]string // request id -> hash now live
	err     error
	calls   int
}

func (g *grantFake) Grant(_ context.Context, tok uint64, d Desired, hash string) error {
	g.calls++
	if g.err != nil {
		return g.err
	}
	g.granted[d.ID] = hash
	return nil
}

type accessSrc struct {
	pending []Grant
	done    map[string]string
}

func (a *accessSrc) Pending(context.Context) ([]Grant, error) {
	var out []Grant
	for _, g := range a.pending {
		if a.done[g.ID] != g.Hash {
			out = append(out, g)
		}
	}
	return out, nil
}
func (a *accessSrc) Granted(_ context.Context, id, hash string) error { a.done[id] = hash; return nil }

func TestAnIssuedPasswordIsAppliedOnceAndAFailureIsRetriedNotDropped(t *testing.T) {
	d := Desired{ID: "r1", Spec: good("acme.a.events")}
	be := &grantFake{fake: newFake(), granted: map[string]string{}}
	as := &accessSrc{pending: []Grant{{Desired: d, Hash: "h1"}}, done: map[string]string{}}
	r := New(&src{ds: []Desired{d}}, be, 1, 3)
	r.Access = as

	be.err = errors.New("redis unreachable")
	res, _ := r.Pass(ctx)
	if len(res.Granted) != 0 || len(res.Failed) != 1 || as.done["r1"] != "" {
		t.Fatalf("a failed grant must stay pending: %+v", res)
	}
	be.err = nil
	for i := 0; i < 5; i++ { // many failures never dead-letter it: the person already holds the password
		be.err = errors.New("still down")
		r.Pass(ctx)
	}
	be.err = nil
	res, _ = r.Pass(ctx)
	if len(res.Granted) != 1 || be.granted["r1"] != "h1" || as.done["r1"] != "h1" || len(res.Dead) != 0 {
		t.Fatalf("%+v", res)
	}
	before := be.calls
	r.Pass(ctx)
	if be.calls != before {
		t.Fatal("an applied password must not be applied again")
	}
}

func TestAReplacedPasswordIsAppliedAndAStaleInstanceChangesNothing(t *testing.T) {
	d := Desired{ID: "r1", Spec: good("acme.a.events")}
	be := &grantFake{fake: newFake(), granted: map[string]string{}}
	as := &accessSrc{pending: []Grant{{Desired: d, Hash: "h1"}}, done: map[string]string{}}
	r := New(&src{ds: []Desired{d}}, be, 1, 3)
	r.Access = as
	r.Pass(ctx)
	as.pending = []Grant{{Desired: d, Hash: "h2"}} // the person asked again
	r.Pass(ctx)
	if be.granted["r1"] != "h2" {
		t.Fatalf("the newer password must replace the older: %v", be.granted)
	}

	be.err = ErrStaleToken
	as.pending = []Grant{{Desired: d, Hash: "h3"}}
	res, _ := r.Pass(ctx)
	if !res.Fenced || as.done["r1"] == "h3" {
		t.Fatalf("a superseded instance must stop and record nothing: %+v", res)
	}
}

func TestABackendWithoutAccessIsLeftAlone(t *testing.T) {
	d := Desired{ID: "r1", Spec: good("acme.a.events")}
	as := &accessSrc{pending: []Grant{{Desired: d, Hash: "h1"}}, done: map[string]string{}}
	r := New(&src{ds: []Desired{d}}, newFake(), 1, 3) // fake has no Grant: like Kafka or Elasticsearch
	r.Access = as
	res, err := r.Pass(ctx)
	if err != nil || len(res.Granted) != 0 || len(res.Failed) != 0 || as.done["r1"] != "" {
		t.Fatalf("%+v %v", res, err)
	}
}
