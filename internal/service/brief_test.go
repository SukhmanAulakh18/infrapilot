package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func briefSvc(t *testing.T) *Service {
	lim, err := limits.Load("../../deploy/examples/limits.json")
	if err != nil {
		t.Fatal(err)
	}
	return New(map[string]string{"acme": "B", "globex": "B"}, time.Hour).WithLimits(lim)
}

var (
	briefDev      = rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme", Envs: rbac.AllEnvs}
	briefApprover = rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
)

// A request that is waiting must be judged as if it were not yet reserved. Otherwise it counts
// twice: it would look as if it broke its own team quota, and the approver would be misled.
func TestTheBriefDoesNotCountARequestAgainstItself(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	spec := policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Dev, Name: "acme:cache", MaxMemoryGB: 8, EvictionPolicy: "allkeys-lru"}
	before, err := s.PlanRequest(ctx, briefDev, spec)
	if err != nil || !before.Decision.Allowed || before.Capacity == nil {
		t.Fatalf("setup: %+v %v", before, err)
	}
	r, err := s.Submit(ctx, briefDev, spec)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Brief(ctx, briefApprover, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Plan == nil || b.Plan.Capacity == nil || !b.Plan.Decision.Allowed {
		t.Fatalf("a waiting request must carry a verdict that still passes: %+v", b.Plan)
	}
	got, want := b.Plan.Capacity, before.Capacity
	if got.TenantUsedGB != want.TenantUsedGB || got.AfterPct != want.AfterPct || got.ReservedGB != want.ReservedGB {
		t.Errorf("the brief counted the request twice: brief %+v, dry run before submitting %+v", got, want)
	}
	if !strings.Contains(b.Headline, "acme:cache") || !strings.Contains(b.Headline, "dana") {
		t.Errorf("headline: %q", b.Headline)
	}
	if len(b.Facts) < 3 {
		t.Errorf("facts: %v", b.Facts)
	}
}

func TestTheBriefFlagsProductionAndABigShareOfTheQuota(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	q := s.Limits().Tiers["B"].Quota.RedisGB
	// the tier B cap per namespace is 8 GB, which is a quarter of its 32 GB quota
	big := policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Prod, Name: "acme:big", MaxMemoryGB: q * 0.25, EvictionPolicy: "allkeys-lru"}
	r, err := s.Submit(ctx, briefDev, big)
	if err != nil {
		t.Fatalf("setup (quota %v): %v", q, err)
	}
	b, err := s.Brief(ctx, briefApprover, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(b.Flags, " | ")
	for _, want := range []string{"Production: two different people", "% of the team's whole quota"} {
		if !strings.Contains(all, want) {
			t.Errorf("flags lack %q: %s", want, all)
		}
	}
}

func TestTheBriefOfAFinishedRequestHasNoVerdictAndOtherTeamsSeeNothing(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	spec := policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Dev, Name: "acme:old", MaxMemoryGB: 1, EvictionPolicy: "allkeys-lru"}
	r, err := s.Submit(ctx, briefDev, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decline(ctx, briefApprover, r.ID, "not needed"); err != nil {
		t.Fatal(err)
	}
	b, err := s.Brief(ctx, briefDev, r.ID)
	if err != nil || b.Plan != nil || !strings.Contains(strings.Join(b.Facts, " "), "nothing is waiting") {
		t.Fatalf("a declined request: %+v %v", b, err)
	}
	other := rbac.Principal{Subject: "eve", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "globex", Envs: rbac.AllEnvs}
	if _, err := s.Brief(ctx, other, r.ID); err == nil {
		t.Fatal("another team must not get a brief")
	}
}
