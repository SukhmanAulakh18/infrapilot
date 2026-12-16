package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func TestAPasswordIsShownOnceStoredOnlyAsAHashAndAppliedByTheReconciler(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	r := approved(t, s, policy.Dev, "acme:sessions", 1)

	c, err := s.IssueAccess(ctx, briefDev, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Password) < 40 || c.Username != "ph-"+r.ID || c.KeyPattern != "acme:sessions*" || !c.Pending {
		t.Fatalf("%+v", c)
	}
	stored, _, _ := s.store.(AccessStore).GetAccess(ctx, r.ID)
	sum := sha256.Sum256([]byte(c.Password))
	if stored.Hash != hex.EncodeToString(sum[:]) || strings.Contains(stored.Hash, c.Password) {
		t.Fatalf("only the hash of the password may be kept: %+v", stored)
	}
	everything := ""
	entries, _ := s.store.ListAuditNewest(ctx, 100)
	for _, e := range entries {
		everything += e.Actor + e.Action + e.Target + e.Detail + "|"
	}
	if strings.Contains(everything, c.Password) || !strings.Contains(everything, "access.issue") {
		t.Fatalf("the audit log must say who asked and never hold the password: %s", everything)
	}

	if info, _ := s.AccessInfo(ctx, briefDev, r.ID); info.State != "pending" || info.IssuedBy != "dana" {
		t.Fatalf("%+v", info)
	}
	pend, err := s.AccessSource().Pending(ctx)
	if err != nil || len(pend) != 1 || pend[0].ID != r.ID || pend[0].Hash != stored.Hash || pend[0].Spec.Tier == "" {
		t.Fatalf("the reconciler must be told what to apply, with the tier re-attached: %+v %v", pend, err)
	}
	if ds, _ := s.ApprovedSource().Approved(ctx); ds[0].Access != "" {
		t.Fatal("until it is applied the hash is not part of what the platform should show")
	}

	if err := s.AccessSource().Granted(ctx, r.ID, stored.Hash); err != nil {
		t.Fatal(err)
	}
	if info, _ := s.AccessInfo(ctx, briefDev, r.ID); info.State != "ready" {
		t.Fatalf("%+v", info)
	}
	if pend, _ = s.AccessSource().Pending(ctx); len(pend) != 0 {
		t.Fatalf("nothing is pending once applied: %+v", pend)
	}
	if ds, _ := s.ApprovedSource().Approved(ctx); ds[0].Access != stored.Hash {
		t.Fatalf("once applied the hash is part of the desired state, so drift can be seen: %+v", ds)
	}

	// Asking again replaces the password and makes it pending until the reconciler applies the new one.
	c2, err := s.IssueAccess(ctx, briefDev, r.ID)
	if err != nil || c2.Password == c.Password {
		t.Fatalf("a new password every time: %v", err)
	}
	if info, _ := s.AccessInfo(ctx, briefDev, r.ID); info.State != "pending" {
		t.Fatalf("%+v", info)
	}
	if err := s.AccessSource().Granted(ctx, r.ID, stored.Hash); err != nil { // the old hash arriving late
		t.Fatal(err)
	}
	if info, _ := s.AccessInfo(ctx, briefDev, r.ID); info.State != "pending" {
		t.Fatal("applying the old hash must not mark the new password applied")
	}
}

func TestOnlyAPersonOnTheOwningTeamCanAskForAccessToAnApprovedRedisNamespace(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	r := approved(t, s, policy.Dev, "acme:sessions", 1)

	agent := briefDev
	agent.Kind = rbac.KindAgent
	if _, err := s.IssueAccess(ctx, agent, r.ID); !errors.Is(err, rbac.ErrDenied) {
		t.Fatalf("an agent may propose but never receive a credential: %v", err)
	}
	gia := rbac.Principal{Subject: "gia", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "globex", Envs: rbac.AllEnvs}
	if _, err := s.IssueAccess(ctx, gia, r.ID); err == nil {
		t.Fatal("another team must not get it")
	}
	if _, err := s.IssueAccess(ctx, briefApprover, r.ID); !errors.Is(err, rbac.ErrDenied) {
		t.Fatalf("a platform role is not on the team: %v", err)
	}
	viewer := rbac.Principal{Subject: "vic", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantViewer}, TenantID: "acme", Envs: rbac.AllEnvs}
	if _, err := s.IssueAccess(ctx, viewer, r.ID); !errors.Is(err, rbac.ErrDenied) {
		t.Fatalf("a viewer may read, not receive: %v", err)
	}
	waiting, err := s.Submit(ctx, briefDev, redisSpec(policy.Dev, "acme:waiting", 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueAccess(ctx, briefDev, waiting.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a request nobody approved has nothing to access: %v", err)
	}
	if _, err := s.IssueAccess(ctx, briefDev, "req-9999"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if pend, _ := s.AccessSource().Pending(ctx); len(pend) != 0 {
		t.Fatalf("every refusal must have left nothing to apply: %+v", pend)
	}
	denied := 0
	entries, _ := s.store.ListAuditNewest(ctx, 100)
	for _, e := range entries {
		if e.Action == "access.issue" && e.Outcome == "deny" {
			denied++
		}
	}
	if denied < 4 {
		t.Fatalf("refusals are audited: %d", denied)
	}
}

func TestARepairAndARetirementKnowWhichResourceTheyActOn(t *testing.T) {
	ctx := context.Background()
	s := briefSvc(t)
	r := approved(t, s, policy.Dev, "acme:sessions", 1)
	if _, err := s.IssueAccess(ctx, briefDev, r.ID); err != nil {
		t.Fatal(err)
	}
	a, _, _ := s.store.(AccessStore).GetAccess(ctx, r.ID)
	if err := s.AccessSource().Granted(ctx, r.ID, a.Hash); err != nil {
		t.Fatal(err)
	}
	rep, err := s.RequestRepair(ctx, briefDev, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, briefApprover, rep.ID); err != nil {
		t.Fatal(err)
	}
	ds, err := s.RepairSource().Repairs(ctx)
	if err != nil || len(ds) != 1 || ds[0].ID != rep.ID || ds[0].Origin != r.ID || ds[0].Access != a.Hash || ds[0].Resource() != r.ID {
		t.Fatalf("a repair must carry the original's id and its applied access, so the right user is restored: %+v %v", ds, err)
	}
	if _, err := s.IssueAccess(ctx, briefDev, rep.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a repair is an action, not a namespace: %v", err)
	}
	_ = reconciler.AccessUser
}
