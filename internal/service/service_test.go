package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func goodSpec(env policy.Env) policy.Request {
	return policy.Request{Type: policy.Kafka, Tenant: "acme", Env: env, Name: fmt.Sprintf("acme.orders.events%d", specSeq.Add(1)),
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete"}
}

var bg = context.Background()

var (
	dev  = rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme"}
	tadm = rbac.Principal{Subject: "tom", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.TenantAdmin}, TenantID: "acme"}
	pa1  = rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.PlatformApprover}}
)

func TestApprovalExpires(t *testing.T) {
	clock := time.Unix(1000, 0)
	s := New(map[string]string{"acme": "B"}, time.Hour)
	s.now = func() time.Time { return clock }

	r, err := s.Submit(bg, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Hour)
	if _, err := s.Approve(bg, tadm, r.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("expired request approved: %v", err)
	}
	got, _ := s.Status(bg, dev, r.ID)
	if got.Status != Expired {
		t.Errorf("status %s, want expired", got.Status)
	}
}

func TestNonProdNeedsOneApproval(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	r, _ := s.Submit(bg, dev, goodSpec(policy.Dev))
	if r.Needed != 1 {
		t.Fatalf("needed %d", r.Needed)
	}
	got, err := s.Approve(bg, tadm, r.ID)
	if err != nil || got.Status != Approved {
		t.Fatalf("%v %v", got, err)
	}
	// approving again after approval is a conflict, not a silent success
	if _, err := s.Approve(bg, pa1, r.ID); !errors.Is(err, ErrConflict) {
		t.Errorf("re-approve: %v", err)
	}
}

func TestUnknownTenantIsNotFound(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	ghost := rbac.Principal{Subject: "ops", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.PlatformOperator}}
	spec := goodSpec(policy.Dev)
	spec.Tenant = "nobody"
	if _, err := s.Submit(bg, ghost, spec); !errors.Is(err, ErrUnknownTen) {
		t.Errorf("got %v", err)
	}
}

func TestAuditRecordsEveryDecision(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	bad := goodSpec(policy.Prod)
	bad.ReplicationFactor = 1
	s.Submit(bg, dev, bad)                   // policy deny
	s.Submit(bg, dev, goodSpec(policy.Prod)) // allow
	s.Approve(bg, tadm, "req-0001")          // tenant admin on prod: deny
	aud := rbac.Principal{Subject: "ada", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Auditor}}
	entries, _, err := s.Audit(bg, aud, 1000)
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
	if _, _, err := s.Audit(bg, dev, 1000); !errors.Is(err, rbac.ErrDenied) {
		t.Errorf("developer read audit: %v", err)
	}
}

// 30 platform approvers race to approve one non-prod request. Exactly one
// may win; the rest must see a conflict. Run with -race.
func TestConcurrentApprovalsExactlyOneWins(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	r, err := s.Submit(bg, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	const n = 30
	results := make(chan error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			p := rbac.Principal{Subject: fmt.Sprintf("pa%02d", i), Kind: rbac.KindHuman,
				Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
			_, err := s.Approve(bg, p, r.ID)
			results <- err
		}(i)
	}
	wins, conflicts := 0, 0
	for i := 0; i < n; i++ {
		switch err := <-results; {
		case err == nil:
			wins++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if wins != 1 || conflicts != n-1 {
		t.Fatalf("wins=%d conflicts=%d, want 1 and %d", wins, conflicts, n-1)
	}
	got, _ := s.Status(bg, dev, r.ID)
	if len(got.Approvers) != 1 || got.Status != Approved {
		t.Errorf("final state: %+v", got)
	}
}
