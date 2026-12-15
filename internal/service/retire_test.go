package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

var retirePaul = rbac.Principal{Subject: "paul", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}

func redisSpec(env policy.Env, name string, gb float64) policy.Request {
	return policy.Request{Type: policy.Redis, Tenant: "acme", Env: env, Name: name, MaxMemoryGB: gb, EvictionPolicy: "allkeys-lru"}
}

// approved submits and approves a resource the way a team would, and returns it.
func approved(t *testing.T, s *Service, env policy.Env, name string, gb float64) *Request {
	t.Helper()
	ctx := context.Background()
	r, err := s.Submit(ctx, briefDev, redisSpec(env, name, gb))
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.Approve(ctx, briefApprover, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if env == policy.Prod {
		if r, err = s.Approve(ctx, retirePaul, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if r.Status != Approved {
		t.Fatalf("setup: %s", r.Status)
	}
	return r
}

func quotaUsed(t *testing.T, s *Service) float64 {
	t.Helper()
	q, err := s.QuotaUsage(context.Background(), briefDev)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range q {
		if l.Resource == "redis" || l.Resource == "redis_gb" {
			return l.UsedGB
		}
	}
	t.Fatalf("no redis line in %+v", q)
	return 0
}

func TestRetiringNeedsTheSameApprovalsAsTheResourceAndFreesQuotaOnlyOnceDeleted(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Prod, "acme:cache", 4) // prod: 4 GB x2 replica = 8 GB
	if got := quotaUsed(t, s); got != 8 {
		t.Fatalf("premise: %v GB used", got)
	}
	// the name must be typed exactly
	if _, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:other"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a wrong confirmation must be refused: %v", err)
	}
	ret, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:cache")
	if err != nil {
		t.Fatal(err)
	}
	if ret.RetireOf != orig.ID || ret.Needed != 2 || ret.Status != PendingApproval || ret.Spec.Name != "acme:cache" {
		t.Fatalf("a prod retirement needs two approvals and copies the spec: %+v", ret)
	}
	if got := quotaUsed(t, s); got != 8 {
		t.Errorf("asking must not free quota (the resource still exists): %v", got)
	}
	if _, err := s.Approve(ctx, briefDev, ret.ID); err == nil {
		t.Error("the requester must not approve their own retirement")
	}
	if ret, err = s.Approve(ctx, briefApprover, ret.ID); err != nil || ret.Status != PendingApproval {
		t.Fatalf("one approval is not enough in production: %v %v", ret, err)
	}
	if ret, err = s.Approve(ctx, retirePaul, ret.ID); err != nil || ret.Status != Approved {
		t.Fatalf("two approvals approve it: %v %v", ret, err)
	}

	// Approved for deletion: the resource is no longer desired state, so this pass cannot recreate it.
	want, err := s.ApprovedSource().Approved(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range want {
		if d.ID == orig.ID || d.ID == ret.ID {
			t.Errorf("%s must not be in the desired state once its retirement is approved", d.ID)
		}
	}
	if got := quotaUsed(t, s); got != 8 {
		t.Errorf("quota is freed when it is deleted, not when it is approved: %v", got)
	}
	list, _ := s.RetireSource().Retirements(ctx)
	if len(list) != 1 || list[0].ID != ret.ID || list[0].Spec.Name != "acme:cache" {
		t.Fatalf("the reconciler's list: %+v", list)
	}

	if err := s.RetireSource().Complete(ctx, ret.ID, true, "deleted from the platform"); err != nil {
		t.Fatal(err)
	}
	o, _ := s.Status(ctx, briefApprover, orig.ID)
	r2, _ := s.Status(ctx, briefApprover, ret.ID)
	if o.Status != Retired || r2.Status != Retired {
		t.Fatalf("both end retired: %s, %s", o.Status, r2.Status)
	}
	if got := quotaUsed(t, s); got != 0 {
		t.Errorf("deleting must free the quota: %v", got)
	}
	// closing it twice is refused, so it can never be executed twice
	if err := s.RetireSource().Complete(ctx, ret.ID, true, "again"); err == nil {
		t.Error("a closed retirement must not close again")
	}
	// the name is free again
	if _, err := s.Submit(ctx, briefDev, redisSpec(policy.Prod, "acme:cache", 4)); err != nil {
		t.Errorf("a retired name can be requested again: %v", err)
	}
	// each step is in the audit log, by the right actor
	h, err := s.RequestHistory(ctx, briefApprover, ret.ID)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range h {
		seen = append(seen, e.Actor+":"+e.Action)
	}
	if got := strings.Join(seen, " "); !strings.Contains(got, "dana:retire.request") || !strings.Contains(got, "system:reconciler:retire.execute") {
		t.Errorf("history: %s", got)
	}
}

func TestADevRetirementNeedsOneApprovalAndOnlyAnApprovedResourceCanBeRetired(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	waiting, _ := s.Submit(ctx, briefDev, redisSpec(policy.Dev, "acme:a", 1))
	if _, err := s.RequestRetire(ctx, briefDev, waiting.ID, "acme:a"); !errors.Is(err, ErrConflict) {
		t.Errorf("a request that is not approved cannot be retired: %v", err)
	}
	orig := approved(t, s, policy.Dev, "acme:b", 1)
	ret, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:b")
	if err != nil || ret.Needed != 1 {
		t.Fatalf("%+v %v", ret, err)
	}
	if _, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:b"); !errors.Is(err, ErrConflict) {
		t.Errorf("a second open retirement for the same resource must be refused: %v", err)
	}
	if _, err := s.RequestRetire(ctx, briefDev, ret.ID, "acme:b"); !errors.Is(err, ErrConflict) {
		t.Errorf("a retirement cannot itself be retired: %v", err)
	}
	if ret, err = s.Approve(ctx, briefApprover, ret.ID); err != nil || ret.Status != Approved {
		t.Fatalf("%v %v", ret, err)
	}
}

func TestAFailedRetirementLeavesTheResourceApprovedAndHoldingItsQuota(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Dev, "acme:c", 2)
	ret, _ := s.RequestRetire(ctx, briefDev, orig.ID, "acme:c")
	if _, err := s.Approve(ctx, briefApprover, ret.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireSource().Complete(ctx, ret.ID, false, "broker unreachable"); err != nil {
		t.Fatal(err)
	}
	o, _ := s.Status(ctx, briefApprover, orig.ID)
	r2, _ := s.Status(ctx, briefApprover, ret.ID)
	if o.Status != Approved || r2.Status != RetireFailed {
		t.Fatalf("original %s, retirement %s", o.Status, r2.Status)
	}
	if got := quotaUsed(t, s); got != 2 {
		t.Errorf("a failed deletion must not free quota: %v", got)
	}
	want, _ := s.ApprovedSource().Approved(ctx)
	found := false
	for _, d := range want {
		found = found || d.ID == orig.ID
	}
	if !found {
		t.Error("after a failed retirement the resource is desired state again")
	}
	// and a person can ask again
	if _, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:c"); err != nil {
		t.Errorf("asking again after a failure: %v", err)
	}
}

// A retirement of an approved resource must never reserve capacity of its own or look like a
// second copy of the resource.
func TestAPendingRetirementHoldsNoQuotaOfItsOwn(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Dev, "acme:d", 3)
	probe := redisSpec(policy.Dev, "acme:probe", 1)
	before, _ := s.PlanRequest(ctx, briefDev, probe)
	if _, err := s.RequestRetire(ctx, briefDev, orig.ID, "acme:d"); err != nil {
		t.Fatal(err)
	}
	after, _ := s.PlanRequest(ctx, briefDev, probe)
	if after.Capacity.TenantUsedGB != before.Capacity.TenantUsedGB || after.Capacity.ReservedGB != before.Capacity.ReservedGB {
		t.Errorf("a pending retirement must not change what a new request is judged against: before %+v after %+v", before.Capacity, after.Capacity)
	}
	if got := quotaUsed(t, s); got != 3 {
		t.Errorf("one resource, one reservation: %v", got)
	}
	ops, err := s.OpsSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ops.Pending != 1 {
		t.Errorf("the retirement waits for a person, so it counts as pending: %d", ops.Pending)
	}
}

func TestOnlyThatTeamCanSeeOrRetireItsResources(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Dev, "acme:e", 1)
	other := rbac.Principal{Subject: "gia", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "globex", Envs: rbac.AllEnvs}
	if _, err := s.RequestRetire(ctx, other, orig.ID, "acme:e"); !errors.Is(err, ErrNotFound) {
		t.Errorf("another team's resource must look like it does not exist: %v", err)
	}
	if _, err := s.PlanRetire(ctx, other, orig.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("and so must its plan: %v", err)
	}
	viewer := rbac.Principal{Subject: "vic", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantViewer}, TenantID: "acme", Envs: rbac.AllEnvs}
	if _, err := s.RequestRetire(ctx, viewer, orig.ID, "acme:e"); !errors.Is(err, ErrDenied) {
		t.Errorf("a viewer may not ask to delete: %v", err)
	}
}

func TestThePlanSaysWhatIsDeletedWhatIsLeftBehindAndWhatIsFreed(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	kafka, err := s.Submit(ctx, briefDev, policy.Request{Type: policy.Kafka, Tenant: "acme", Env: policy.Dev, Name: "acme.orders.events",
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete", ExpectedMBps: 0.05})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, briefApprover, kafka.ID); err != nil {
		t.Fatal(err)
	}
	pl, err := s.PlanRetire(ctx, briefDev, kafka.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !pl.Irreversible || !strings.Contains(pl.Effect, "every message") || pl.FreesGB <= 0 || pl.Blocked != "" || pl.RequiredApprovals != 1 {
		t.Errorf("a Kafka retirement deletes data and says so: %+v", pl)
	}
	es, _ := s.Submit(ctx, briefDev, policy.Request{Type: policy.ES, Tenant: "acme", Env: policy.Dev, Name: "acme-audit", ShardSizeGB: 30, Replicas: 1, ILMPolicy: "audit-90d", ExpectedStorageGB: 100, AccessRoles: []string{"acme-*"}})
	if _, err = s.Approve(ctx, briefApprover, es.ID); err != nil {
		t.Fatal(err)
	}
	pe, _ := s.PlanRetire(ctx, briefDev, es.ID)
	if pe.Irreversible || !strings.Contains(pe.LeavesBehind, "NOT deleted") {
		t.Errorf("an Elasticsearch retirement leaves the indices and says so: %+v", pe)
	}
	// no change from planning
	if _, err := s.RequestRetire(ctx, briefDev, es.ID, "acme-audit"); err != nil {
		t.Fatal(err)
	}
	if pe, _ = s.PlanRetire(ctx, briefDev, es.ID); !strings.Contains(pe.Blocked, "already open") {
		t.Errorf("an open retirement blocks another: %+v", pe)
	}
}

func TestTheBriefForARetirementSaysItDeletesAndWhatItFrees(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	orig := approved(t, s, policy.Prod, "acme:f", 4)
	ret, _ := s.RequestRetire(ctx, briefDev, orig.ID, "acme:f")
	b, err := s.Brief(ctx, briefApprover, ret.ID)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(append(append([]string{b.Headline}, b.Facts...), b.Flags...), " | ")
	for _, want := range []string{"RETIRE", "acme:f", "Frees", "Production: two different people"} {
		if !strings.Contains(all, want) {
			t.Errorf("brief lacks %q: %s", want, all)
		}
	}
	if b.Plan != nil {
		t.Error("a retirement is not judged against quota as if it were a new resource")
	}
}
