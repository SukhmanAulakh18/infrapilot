package service

import (
	"errors"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

var (
	pa2   = rbac.Principal{Subject: "pia", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.PlatformApprover}}
	agent = rbac.Principal{Subject: "bot", Kind: rbac.KindAgent, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme"}
	other = rbac.Principal{Subject: "olga", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantAdmin}, TenantID: "globex"}
)

func approvedProd(t *testing.T) (*Service, *Request) {
	t.Helper()
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	r, err := s.Submit(bg, dev, goodSpec(policy.Prod))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []rbac.Principal{pa1, pa2} {
		if r, err = s.Approve(bg, a, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if r.Status != Approved {
		t.Fatalf("setup: %s", r.Status)
	}
	return s, r
}

func TestRepairIsAnApprovalGatedRequestWithTheSameQuorum(t *testing.T) {
	s, orig := approvedProd(t)
	rep, err := s.RequestRepair(bg, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != PendingApproval || rep.RepairOf != orig.ID || rep.Needed != 2 || rep.Spec.Name != orig.Spec.Name {
		t.Fatalf("%+v", rep)
	}
	if src, _ := s.RepairSource().Repairs(bg); len(src) != 0 {
		t.Fatal("an unapproved repair must never be executable")
	}
	if _, err := s.Approve(bg, dev, rep.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("requester must not approve their own repair: %v", err)
	}
	if _, err := s.Approve(bg, agent, rep.ID); !errors.Is(err, ErrDenied) {
		t.Fatalf("an agent must not approve: %v", err)
	}
	if r, _ := s.Approve(bg, pa1, rep.ID); r.Status != PendingApproval {
		t.Fatal("one approver is not enough in prod")
	}
	if src, _ := s.RepairSource().Repairs(bg); len(src) != 0 {
		t.Fatal("a repair with one of two approvals must not be executable")
	}
	if r, err := s.Approve(bg, pa2, rep.ID); err != nil || r.Status != Approved {
		t.Fatalf("%v %v", r, err)
	}
	got, _ := s.RepairSource().Repairs(bg)
	if len(got) != 1 || got[0].ID != rep.ID || got[0].Spec.Name != orig.Spec.Name || got[0].Spec.Tier != "B" {
		t.Fatalf("%+v", got)
	}
}

func TestRepairCannotChangeWhatWasApproved(t *testing.T) {
	s, orig := approvedProd(t)
	rep, _ := s.RequestRepair(bg, dev, orig.ID)
	// The only input is the original's id. Even tampering with the stored
	// original afterwards cannot leak into a repair already created.
	if rep.Spec.Partitions != orig.Spec.Partitions || rep.Spec.ReplicationFactor != 3 {
		t.Fatalf("spec was not copied from the approved original: %+v", rep.Spec)
	}
}

func TestRepairIsNotDesiredStateAndUsesNoCapacity(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	sp := goodSpec(policy.Prod)
	sp.ExpectedMBps = 0.05 // gives the topic a real storage footprint
	orig, err := s.Submit(bg, dev, sp)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []rbac.Principal{pa1, pa2} {
		_, _ = s.Approve(bg, a, orig.ID)
	}
	before, _ := s.PlanRequest(bg, dev, sp)
	if before.Capacity == nil || before.Capacity.ReservedGB == 0 {
		t.Fatalf("premise: the approved topic must hold capacity: %+v", before.Capacity)
	}
	rep, err := s.RequestRepair(bg, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []rbac.Principal{pa1, pa2} {
		_, _ = s.Approve(bg, a, rep.ID)
	}
	want, _ := s.ApprovedSource().Approved(bg)
	if len(want) != 1 || want[0].ID != orig.ID {
		t.Fatalf("a repair must not appear as a resource that should exist: %+v", want)
	}
	after, _ := s.PlanRequest(bg, dev, sp)
	if before.Capacity.ReservedGB != after.Capacity.ReservedGB || before.Capacity.TenantUsedGB != after.Capacity.TenantUsedGB {
		t.Fatalf("repair consumed capacity: %+v -> %+v", before.Capacity, after.Capacity)
	}
}

func TestRepairPreconditions(t *testing.T) {
	s, orig := approvedProd(t)
	pending, _ := s.Submit(bg, dev, goodSpec(policy.Dev))
	if _, err := s.RequestRepair(bg, dev, pending.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("repairing a request that was never approved: %v", err)
	}
	if _, err := s.RequestRepair(bg, other, orig.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another tenant must see not found: %v", err)
	}
	if _, err := s.RequestRepair(bg, dev, "req-9999"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
	viewer := rbac.Principal{Subject: "vic", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantViewer}, TenantID: "acme"}
	if _, err := s.RequestRepair(bg, viewer, orig.ID); !errors.Is(err, ErrDenied) {
		t.Errorf("a viewer must not open repairs: %v", err)
	}
	first, err := s.RequestRepair(bg, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestRepair(bg, dev, orig.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("a second open repair for the same resource: %v", err)
	}
	if _, err := s.RequestRepair(bg, dev, first.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("repairing a repair: %v", err)
	}
}

func TestRepairCompletionIsOneShotAndAudited(t *testing.T) {
	s, orig := approvedProd(t)
	rep, _ := s.RequestRepair(bg, dev, orig.ID)
	for _, a := range []rbac.Principal{pa1, pa2} {
		_, _ = s.Approve(bg, a, rep.ID)
	}
	src := s.RepairSource()
	if err := src.Complete(bg, rep.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	if got, _ := src.Repairs(bg); len(got) != 0 {
		t.Fatal("a completed repair must not run again")
	}
	if err := src.Complete(bg, rep.ID, true, "again"); !errors.Is(err, ErrConflict) {
		t.Fatalf("completing twice: %v", err)
	}
	if err := src.Complete(bg, orig.ID, true, "x"); !errors.Is(err, ErrConflict) {
		t.Fatalf("an ordinary approved request is not a repair: %v", err)
	}
	if got, _, _ := s.store.GetRequest(bg, rep.ID); got.Status != Repaired {
		t.Fatalf("%s", got.Status)
	}
	// the original resource is still approved and repairable again later
	if _, err := s.RequestRepair(bg, dev, orig.ID); err != nil {
		t.Fatalf("a second repair after the first finished: %v", err)
	}
	es, _ := s.store.ListAuditAfter(bg, 0, 0)
	seen := map[string]bool{}
	for _, e := range es {
		seen[e.Action] = true
	}
	if !seen["repair.request"] || !seen["repair.execute"] {
		t.Fatalf("repair request and execution must both be audited: %v", seen)
	}
	if r := VerifyChain(es); !r.OK {
		t.Fatalf("%+v", r)
	}
}

func TestFailedRepairIsRecordedAsFailed(t *testing.T) {
	s, orig := approvedProd(t)
	rep, _ := s.RequestRepair(bg, dev, orig.ID)
	for _, a := range []rbac.Principal{pa1, pa2} {
		_, _ = s.Approve(bg, a, rep.ID)
	}
	if err := s.RepairSource().Complete(bg, rep.ID, false, "replication factor differs"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.store.GetRequest(bg, rep.ID); got.Status != RepairFailed {
		t.Fatalf("%s", got.Status)
	}
}
