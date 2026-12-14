package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func TestDeclineAndWithdrawFreeTheReservation(t *testing.T) {
	s := New(map[string]string{"acme": "A"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	dana := actor("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	pat := actor("pat", rbac.KindHuman, "", rbac.PlatformApprover)
	first, err := s.Submit(bg, dana, kafkaSpec("acme", 0.3)) // ~532 GB of 850
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(bg, dana, kafkaSpec("acme", 0.3)); err == nil {
		t.Fatal("setup: the second request should not fit beside the first")
	}
	// the requester withdraws; the space is free again
	got, err := s.Decline(bg, dana, first.ID, "wrong size")
	if err != nil || got.Status != Declined {
		t.Fatalf("withdraw: %+v %v", got, err)
	}
	second, err := s.Submit(bg, dana, kafkaSpec("acme", 0.3))
	if err != nil {
		t.Fatalf("after a withdrawal the capacity must be free: %v", err)
	}
	// an approver declines the other one
	if got, err := s.Decline(bg, pat, second.ID, "not this quarter"); err != nil || got.Status != Declined {
		t.Fatalf("decline: %+v %v", got, err)
	}
	// both are on the audit log with who did it and why
	es, _, _ := s.Audit(bg, actor("ann", rbac.KindHuman, "", rbac.Auditor), 50)
	var w, d bool
	for _, e := range es {
		w = w || (e.Action == "withdraw" && e.Actor == "dana" && e.Detail == "wrong size")
		d = d || (e.Action == "decline" && e.Actor == "pat" && e.Detail == "not this quarter")
	}
	if !w || !d {
		t.Fatalf("audit lacks the withdraw/decline entries: %+v", es)
	}
	// a declined request cannot be approved or declined again
	if _, err := s.Approve(bg, pat, second.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("approving a declined request: %v", err)
	}
	if _, err := s.Decline(bg, pat, second.ID, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("declining twice: %v", err)
	}
}

func TestOnlyTheRequesterOrAnApproverMayDecline(t *testing.T) {
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	dana := actor("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	r, err := s.Submit(bg, dana, kafkaSpec("acme", 0.01))
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]rbac.Principal{
		"another developer of the team": actor("dev2", rbac.KindHuman, "acme", rbac.TenantDeveloper),
		"another team":                  actor("gus", rbac.KindHuman, "globex", rbac.TenantAdmin),
		"an agent claiming approver":    actor("rogue-agent", rbac.KindAgent, "acme", rbac.PlatformApprover, rbac.Admin),
	} {
		if _, err := s.Decline(bg, p, r.ID, ""); err == nil {
			t.Errorf("%s must not be able to decline", name)
		}
	}
	if got, _ := s.Status(bg, dana, r.ID); got.Status != PendingApproval {
		t.Fatalf("still pending expected, got %s", got.Status)
	}
	if _, err := s.Decline(bg, dana, r.ID, strings.Repeat("x", 201)); !errors.Is(err, ErrConflict) {
		t.Fatalf("an over-long reason: %v", err)
	}
	// an approved request is already with the reconciler
	pat, paul := actor("pat", rbac.KindHuman, "", rbac.PlatformApprover), actor("paul", rbac.KindHuman, "", rbac.PlatformApprover)
	_, _ = s.Approve(bg, pat, r.ID)
	_, _ = s.Approve(bg, paul, r.ID)
	if _, err := s.Decline(bg, dana, r.ID, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("an approved request cannot be withdrawn: %v", err)
	}
}

func TestApprovalWindowFromEnv(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	for in, want := range map[string]time.Duration{"": time.Hour, "24h": 24 * time.Hour, "90m": 90 * time.Minute, "168h": 7 * 24 * time.Hour} {
		if got, err := ApprovalWindowFromEnv(env(in)); err != nil || got != want {
			t.Errorf("%q -> %v %v, want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"soon", "1m", "169h", "-1h", "0", "24"} {
		if _, err := ApprovalWindowFromEnv(env(bad)); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestTheConfiguredWindowIsUsedForExpiry(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, 24*time.Hour)
	r, err := s.Submit(bg, actor("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper), kafkaSpec("acme", 0.01))
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Expires.Sub(r.Created); d < 24*time.Hour || d > 24*time.Hour+time.Second {
		t.Fatalf("window %v, want 24h", d)
	}
}
