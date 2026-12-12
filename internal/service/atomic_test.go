package service

import (
	"errors"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

// A state change and its audit entry must stand or fall together. The audit
// entry here is deliberately invalid (the database and MemStore both reject an
// outcome other than allow/deny), so the whole operation must roll back.
func TestStateChangeRollsBackWhenItsAuditEntryFails(t *testing.T) {
	m := NewMemStore(map[string]string{"acme": "B"})
	bad := func(Request) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "x", Action: "submit", Target: "t", Outcome: "bogus"}
	}

	r := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1}
	if err := m.CreateRequest(bg, r, bad); err == nil {
		t.Fatal("create succeeded although its audit entry was invalid")
	}
	if rs, _ := m.ListRequestsFor(bg, "", 0); len(rs) != 0 {
		t.Fatalf("request persisted without its audit entry: %d stored", len(rs))
	}

	good := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1}
	if err := m.CreateRequest(bg, good, func(r Request) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "dana", Action: "submit", Target: r.Spec.Name, Outcome: "allow", RequestID: r.ID}
	}); err != nil {
		t.Fatal(err)
	}
	_, err := m.UpdateRequest(bg, good.ID, func(w *Request) error { w.Status = Approved; return nil },
		func(Request) *AuditEntry {
			return &AuditEntry{TS: time.Now(), Actor: "pat", Action: "approve", Target: "t", Outcome: "bogus"}
		})
	if err == nil {
		t.Fatal("update succeeded although its audit entry was invalid")
	}
	if got, _, _ := m.GetRequest(bg, good.ID); got.Status != PendingApproval {
		t.Fatalf("status changed to %s without its audit entry", got.Status)
	}
	if es, _ := m.ListAuditAfter(bg, 0, 0); len(es) != 1 {
		t.Fatalf("expected exactly the one valid audit entry, got %d", len(es))
	}
}

func TestAuditBuilderReturningNilWritesNothingButStillUpdates(t *testing.T) {
	m := NewMemStore(map[string]string{"acme": "B"})
	r := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1}
	if err := m.CreateRequest(bg, r, func(Request) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "dana", Action: "submit", Target: "t", Outcome: "allow"}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UpdateRequest(bg, r.ID, func(w *Request) error { return nil }, func(Request) *AuditEntry { return nil }); err != nil {
		t.Fatal(err)
	}
	if es, _ := m.ListAuditAfter(bg, 0, 0); len(es) != 1 {
		t.Fatalf("nil builder must add no entry, have %d", len(es))
	}
	if _, err := m.UpdateRequest(bg, "req-404", func(*Request) error { return nil }, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}
