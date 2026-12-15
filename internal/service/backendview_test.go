package service

import (
	"context"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func TestTheBackendViewSetsApprovedAgainstWhatWasFoundAndShowsTroubleFirst(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	a := approved(t, s, policy.Dev, "acme:a", 1)
	b := approved(t, s, policy.Dev, "acme:b", 1)
	c := approved(t, s, policy.Dev, "acme:c", 1)
	pending, err := s.Submit(ctx, briefDev, redisSpec(policy.Dev, "acme:waiting", 1))
	if err != nil {
		t.Fatal(err)
	}

	v, err := s.BackendView(ctx, briefDev)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Lines) != 3 || v.Counts[NotChecked] != 3 || !v.Stale {
		t.Fatalf("nothing has been checked yet, and the view must say so rather than imply all is well: %+v", v)
	}

	if err := s.ViewSource().(ViewSource).Record(ctx, []reconciler.Observation{
		{ID: a.ID, State: reconciler.InSync},
		{ID: b.ID, State: reconciler.DriftedState, Diffs: []string{"retention: approved 7 days, live 30 days"}},
		{ID: pending.ID, State: reconciler.InSync}, // never shown: a pending request is not approved state
	}, false); err != nil {
		t.Fatal(err)
	}
	v, _ = s.BackendView(ctx, briefDev)
	if len(v.Lines) != 3 || v.Stale {
		t.Fatalf("%+v", v)
	}
	if v.Lines[0].RequestID != b.ID || v.Lines[0].State != reconciler.DriftedState || len(v.Lines[0].Diffs) != 1 {
		t.Fatalf("the drifted resource must lead, with what differs: %+v", v.Lines)
	}
	if v.Lines[1].RequestID != c.ID || v.Lines[1].State != NotChecked || v.Lines[2].RequestID != a.ID {
		t.Fatalf("then unchecked, then healthy: %+v", v.Lines)
	}
	if v.Counts[reconciler.DriftedState] != 1 || v.Counts[reconciler.InSync] != 1 || v.Counts[NotChecked] != 1 {
		t.Fatalf("%v", v.Counts)
	}
}

func TestTheBackendViewIsScopedToTheTeamAndWholeForAnOperator(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	mine := approved(t, s, policy.Dev, "acme:mine", 1)
	globex := rbac.Principal{Subject: "gia", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "globex", Envs: rbac.AllEnvs}
	spec := redisSpec(policy.Dev, "globex:theirs", 1)
	spec.Tenant = "globex"
	r, err := s.Submit(ctx, globex, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, briefApprover, r.ID); err != nil {
		t.Fatal(err)
	}

	v, err := s.BackendView(ctx, briefDev)
	if err != nil || len(v.Lines) != 1 || v.Lines[0].RequestID != mine.ID {
		t.Fatalf("a team must see only its own resources: %+v %v", v, err)
	}
	nobody := rbac.Principal{Subject: "x", Kind: rbac.KindHuman, Envs: rbac.AllEnvs}
	if v, _ := s.BackendView(ctx, nobody); len(v.Lines) != 0 {
		t.Fatalf("a caller with no team and no platform role sees nothing: %+v", v)
	}
	if v, _ = s.BackendView(ctx, briefApprover); len(v.Lines) != 2 {
		t.Fatalf("a platform role sees every team: %+v", v)
	}
}

func TestARetiredResourceLeavesTheViewAndAPruningWriteDropsItsRecord(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Dev, "acme:gone", 1)
	keep := approved(t, s, policy.Dev, "acme:keep", 1)
	sink := s.ViewSource().(ViewSource)
	_ = sink.Record(ctx, []reconciler.Observation{{ID: orig.ID, State: reconciler.InSync}, {ID: keep.ID, State: reconciler.InSync}}, true)

	ret, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:gone")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, briefApprover, ret.ID); err != nil {
		t.Fatal(err)
	}
	v, _ := s.BackendView(ctx, briefDev)
	if len(v.Lines) != 1 || v.Lines[0].RequestID != keep.ID {
		t.Fatalf("a resource approved for deletion is no longer expected on the platform: %+v", v.Lines)
	}

	_ = sink.Record(ctx, []reconciler.Observation{{ID: keep.ID, State: reconciler.InSync}}, true)
	got, _ := s.store.(ViewStore).ListObserved(ctx)
	if _, ok := got[orig.ID]; ok || len(got) != 1 {
		t.Fatalf("a pruning write must drop records that are no longer desired: %v", got)
	}
}

func TestTheViewGoesStaleWhenTheReconcilerStopsReporting(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	r := approved(t, s, policy.Dev, "acme:a", 1)
	now := time.Now()
	s.now = func() time.Time { return now }
	_ = s.ViewSource().(ViewSource).Record(ctx, []reconciler.Observation{{ID: r.ID, State: reconciler.InSync}}, true)
	if v, _ := s.BackendView(ctx, briefDev); v.Stale {
		t.Fatal("just checked")
	}
	now = now.Add(staleAfter + time.Minute)
	if v, _ := s.BackendView(ctx, briefDev); !v.Stale {
		t.Fatal("a view whose last check is old must say so, or a dead reconciler leaves a green picture up for ever")
	}
}
