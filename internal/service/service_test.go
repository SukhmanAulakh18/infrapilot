package service

import (
	"errors"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/platformhub/internal/policy"
	"github.com/SukhmanAulakh18/platformhub/internal/rbac"
)

func goodSpec(env policy.Env) policy.Request {
	return policy.Request{Type: policy.Kafka, Tenant: "acme", Env: env, Name: "acme.orders.events",
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete"}
}

var (
	dev  = rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme"}
	tadm = rbac.Principal{Subject: "tom", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantAdmin}, TenantID: "acme"}
	pa1  = rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.PlatformApprover}}
)

func TestApprovalExpires(t *testing.T) {
	clock := time.Unix(1000, 0)
	s := New(map[string]string{"acme": "B"}, time.Hour)
	s.now = func() time.Time { return clock }

	r, err := s.Submit(dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Hour)
	if _, err := s.Approve(tadm, r.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("expired request approved: %v", err)
	}
	got, _ := s.Status(dev, r.ID)
	if got.Status != Expired {
		t.Errorf("status %s, want expired", got.Status)
	}
}

func TestNonProdNeedsOneApproval(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	r, _ := s.Submit(dev, goodSpec(policy.Dev))
	if r.Needed != 1 {
		t.Fatalf("needed %d", r.Needed)
	}
	got, err := s.Approve(tadm, r.ID)
	if err != nil || got.Status != Approved {
		t.Fatalf("%v %v", got, err)
	}
	// approving again after approval is a conflict, not a silent success
	if _, err := s.Approve(pa1, r.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("re-approve: %v", err)
	}
}

func TestUnknownTenantIsNotFound(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	ghost := rbac.Principal{Subject: "ops", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.PlatformOperator}}
	spec := goodSpec(policy.Dev)
	spec.Tenant = "nobody"
	if _, err := s.Submit(ghost, spec); !errors.Is(err, ErrUnknownTen) {
		t.Errorf("got %v", err)
	}
}

func TestAuditRecordsEveryDecision(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	bad := goodSpec(policy.Prod)
	bad.ReplicationFactor = 1
	s.Submit(dev, bad)                   // policy deny
	s.Submit(dev, goodSpec(policy.Prod)) // allow
	s.Approve(tadm, "req-0001")          // tenant admin on prod: deny
	aud := rbac.Principal{Subject: "ada", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Auditor}}
	entries, err := s.Audit(aud)
	// 3 decisions above, plus the audit read itself (reading audit is audited).
	if err != nil || len(entries) != 4 {
		t.Fatalf("entries=%d err=%v", len(entries), err)
	}
	want := []string{"deny", "allow", "deny", "allow"}
	for i, e := range entries {
		if e.Outcome != want[i] || e.Actor == "" {
			t.Errorf("entry %d: %+v", i, e)
		}
	}
	if _, err := s.Audit(dev); !errors.Is(err, rbac.ErrDenied) {
		t.Errorf("developer read audit: %v", err)
	}
}
