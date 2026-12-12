package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

var auditor = actor("audrey", rbac.KindHuman, "", rbac.Auditor)

// grown returns a service whose audit log is longer than two verification batches.
func grown(t *testing.T) (*Service, *MemStore, int) {
	t.Helper()
	s := New(map[string]string{"acme": "B"}, time.Hour)
	for i := 0; i < 2*auditBatch+5; i++ {
		if err := s.Record(bg, "dana", "noop", "x", "allow", ""); err != nil {
			t.Fatal(err)
		}
	}
	m := s.store.(*MemStore)
	return s, m, len(m.audit)
}

// Batching must not change the verdict: same results as walking the slice.
func TestBatchedVerifyAgreesWithTheWholeSliceWalk(t *testing.T) {
	s, m, n := grown(t)
	res, err := s.VerifyAudit(bg, auditor)
	if err != nil || !res.OK || res.Count != n || res.Head != m.audit[n-1].Hash {
		t.Fatalf("intact: %+v err=%v (want %d entries)", res, err, n)
	}
	if whole := VerifyChain(m.audit[:n]); whole.Head != res.Head {
		t.Fatal("batched and whole-slice heads differ")
	}
}

func TestBatchedVerifyCatchesTamperingAcrossBatchBoundaries(t *testing.T) {
	for _, at := range []int{0, auditBatch - 1, auditBatch, auditBatch + 1, 2*auditBatch + 3} {
		s, m, _ := grown(t)
		m.audit[at].Detail = "edited"
		res, err := s.VerifyAudit(bg, auditor)
		if err != nil || res.OK || res.FirstBad != at || !strings.Contains(res.Reason, "edited") {
			t.Fatalf("edit at %d: %+v err=%v", at, res, err)
		}
	}
	s, m, _ := grown(t)
	m.audit = append(m.audit[:auditBatch+10], m.audit[auditBatch+11:]...) // delete one entry mid-chain
	if res, _ := s.VerifyAudit(bg, auditor); res.OK {
		t.Fatal("a deleted entry went unnoticed")
	}
}

func TestBatchedVerifyChecksAnchorsAcrossBatches(t *testing.T) {
	s, m, n := grown(t)
	good := Anchor{Count: auditBatch + 7, Head: m.audit[auditBatch+6].Hash}
	if res, _ := s.VerifyAuditAnchored(bg, auditor, []Anchor{good}); !res.OK {
		t.Fatalf("a true anchor was rejected: %+v", res)
	}
	rewritten := Anchor{Count: auditBatch + 7, Head: "deadbeef"}
	if res, _ := s.VerifyAuditAnchored(bg, auditor, []Anchor{good, rewritten}); res.OK || !strings.Contains(res.Reason, "rewritten") {
		t.Fatalf("a wrong anchored hash was accepted: %+v", res)
	}
	future := Anchor{Count: n + 50, Head: "x"}
	if res, _ := s.VerifyAuditAnchored(bg, auditor, []Anchor{future}); res.OK || !strings.Contains(res.Reason, "deleted") {
		t.Fatalf("truncation went unnoticed: %+v", res)
	}
}

func TestAuditReadIsBoundedAndKeepsTheNewest(t *testing.T) {
	s, m, n := grown(t)
	es, trunc, err := s.Audit(bg, auditor, 10)
	if err != nil || !trunc || len(es) != 10 {
		t.Fatalf("got %d truncated=%v err=%v", len(es), trunc, err)
	}
	// the audit.read entry for this very call is written first, so the newest entry is that one
	if es[9].ID != m.audit[len(m.audit)-1].ID || es[0].ID >= es[9].ID {
		t.Fatalf("must be the newest 10, oldest first: ids %d..%d of %d", es[0].ID, es[9].ID, n+1)
	}
	if all, trunc, _ := s.Audit(bg, auditor, 100000); trunc || len(all) != len(m.audit) {
		t.Fatalf("a limit above the log size must return it all untruncated: %d vs %d", len(all), len(m.audit))
	}
}

// countingStore records how the reconciler's sources read the store.
type countingStore struct {
	Store
	tierCalls, activeCalls int
}

func (c *countingStore) TierOf(ctx context.Context, tn string) (string, bool, error) {
	c.tierCalls++
	return c.Store.TierOf(ctx, tn)
}
func (c *countingStore) ListActive(ctx context.Context) ([]Request, error) {
	c.activeCalls++
	return c.Store.ListActive(ctx)
}

func TestReconcilerSourceLooksUpEachTenantOnceAndSkipsFinishedRequests(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	approvers := []rbac.Principal{actor("pat", rbac.KindHuman, "", rbac.PlatformApprover), actor("pam", rbac.KindHuman, "", rbac.PlatformApprover)}
	for i := 0; i < 6; i++ {
		r, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.01))
		if err != nil {
			t.Fatal(err)
		}
		if i < 4 { // four approved, two left pending
			for _, a := range approvers { // prod needs two distinct humans
				if _, err := s.Approve(bg, a, r.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	cs := &countingStore{Store: s.store}
	s.store = cs
	got, err := s.ApprovedSource().Approved(bg)
	if err != nil || len(got) != 4 {
		t.Fatalf("approved: %d err=%v", len(got), err)
	}
	if cs.tierCalls != 1 {
		t.Fatalf("4 approved requests of one tenant made %d tier lookups, want 1", cs.tierCalls)
	}
	if cs.activeCalls != 1 {
		t.Fatalf("%d store scans", cs.activeCalls)
	}
}

func TestListActiveSkipsFinishedRequests(t *testing.T) {
	s := seeded(t)
	m := s.store.(*MemStore)
	m.reqs["req-0001"].Status = Expired
	m.reqs["req-0002"].Status = Repaired
	act, _ := m.ListActive(bg)
	if len(act) != 8 {
		t.Fatalf("active=%d, want 8 of 10", len(act))
	}
	for _, r := range act {
		if r.Status != PendingApproval && r.Status != Approved {
			t.Fatalf("finished request %s (%s) listed as active", r.ID, r.Status)
		}
	}
}
