package service

import (
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func seeded(t *testing.T) *Service {
	t.Helper()
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	for i := 0; i < 5; i++ {
		for _, tn := range []string{"acme", "globex"} {
			if _, err := s.Submit(bg, devOf(tn), kafkaSpec(tn, 0.01)); err != nil {
				t.Fatalf("submit %s: %v", tn, err)
			}
		}
	}
	return s
}

func auditLen(t *testing.T, s *Service) int {
	t.Helper()
	a, err := s.store.ListAuditAfter(bg, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(a)
}

// The console polls this; a read must never extend the audit chain.
func TestListRecentWritesNoAuditEntry(t *testing.T) {
	s := seeded(t)
	before := auditLen(t, s)
	for i := 0; i < 3; i++ {
		if _, _, err := s.ListRecent(bg, devOf("acme"), 50); err != nil {
			t.Fatal(err)
		}
	}
	if after := auditLen(t, s); after != before {
		t.Fatalf("polling wrote %d audit entries", after-before)
	}
	// List (used by agents over MCP) is still audited.
	if _, _, err := s.List(bg, devOf("acme"), 100); err != nil {
		t.Fatal(err)
	}
	if auditLen(t, s) != before+1 {
		t.Fatal("List must stay audited")
	}
}

func TestListRecentScopesTenantAndCaps(t *testing.T) {
	s := seeded(t)
	mine, trunc, err := s.ListRecent(bg, devOf("acme"), 50)
	if err != nil || trunc || len(mine) != 5 {
		t.Fatalf("tenant: %d truncated=%v err=%v", len(mine), trunc, err)
	}
	for _, r := range mine {
		if r.Tenant != "acme" {
			t.Fatalf("leaked %s's request %s", r.Tenant, r.ID)
		}
	}
	// all-tenant role sees both tenants
	all, _, _ := s.ListRecent(bg, actor("pat", rbac.KindHuman, "", rbac.PlatformApprover), 50)
	if len(all) != 10 {
		t.Fatalf("all-tenant role sees %d, want 10", len(all))
	}
	// cap: newest 3 of a tenant's 5, oldest first, and truncated is reported
	capped, trunc, _ := s.ListRecent(bg, devOf("acme"), 3)
	if !trunc || len(capped) != 3 {
		t.Fatalf("cap: %d truncated=%v", len(capped), trunc)
	}
	if capped[0].ID >= capped[2].ID || capped[2].ID != mine[4].ID {
		t.Fatalf("cap must keep the NEWEST requests: got %v..%v, newest is %s", capped[0].ID, capped[2].ID, mine[4].ID)
	}
	// exactly at the limit is not truncated
	if _, trunc, _ := s.ListRecent(bg, devOf("acme"), 5); trunc {
		t.Fatal("5 of 5 is not truncated")
	}
}
