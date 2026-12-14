package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func buildChain(n int) []AuditEntry {
	m := NewMemStore(nil)
	for i := 0; i < n; i++ {
		_ = m.AppendAudit(bg, AuditEntry{TS: time.Unix(int64(1000+i), 123456789), Actor: fmt.Sprintf("a%d", i),
			Action: "submit", Target: "acme.orders.events", Outcome: "allow", RequestID: fmt.Sprintf("req-%04d", i)})
	}
	es, _ := m.ListAuditAfter(bg, 0, 0)
	return es
}

func TestChainVerifiesWhenIntact(t *testing.T) {
	es := buildChain(20)
	r := VerifyChain(es)
	if !r.OK || r.Count != 20 || r.Head != es[19].Hash || r.Head == "" {
		t.Fatalf("%+v", r)
	}
	if r := VerifyChain(nil); !r.OK || r.Count != 0 {
		t.Errorf("empty chain: %+v", r)
	}
}

func TestChainDetectsEveryKindOfTampering(t *testing.T) {
	cases := map[string]func([]AuditEntry) []AuditEntry{
		"edit actor":     func(e []AuditEntry) []AuditEntry { e[7].Actor = "mallory"; return e },
		"edit outcome":   func(e []AuditEntry) []AuditEntry { e[7].Outcome = "allow"; e[7].Detail = "x"; return e },
		"edit timestamp": func(e []AuditEntry) []AuditEntry { e[3].TS = e[3].TS.Add(time.Hour); return e },
		"delete middle":  func(e []AuditEntry) []AuditEntry { return append(e[:5:5], e[6:]...) },
		"delete first":   func(e []AuditEntry) []AuditEntry { return e[1:] },
		"swap two":       func(e []AuditEntry) []AuditEntry { e[4], e[5] = e[5], e[4]; return e },
		"insert forged": func(e []AuditEntry) []AuditEntry {
			f := e[2]
			f.Actor = "x"
			return append(e[:3:3], append([]AuditEntry{f}, e[3:]...)...)
		},
		"rewrite a hash": func(e []AuditEntry) []AuditEntry { e[9].Hash = ChainHash("", e[9]); return e },
		"edit and rehash": func(e []AuditEntry) []AuditEntry {
			e[6].Actor = "m"
			e[6].Hash = ChainHash(e[6].PrevHash, e[6])
			return e
		},
	}
	for name, mutate := range cases {
		r := VerifyChain(mutate(buildChain(12)))
		if r.OK {
			t.Errorf("%s: tampering not detected", name)
		}
	}
}

// The one thing a hash chain alone cannot see: dropping the newest entries
// leaves a valid, shorter chain. The head hash is what you anchor externally,
// and this test documents the limit so nobody over-claims.
func TestTruncationOfNewestEntriesNeedsAnExternalAnchor(t *testing.T) {
	es := buildChain(10)
	anchoredHead := VerifyChain(es).Head
	short := VerifyChain(es[:8])
	if !short.OK {
		t.Fatal("a prefix of a valid chain is itself valid")
	}
	if short.Head == anchoredHead {
		t.Fatal("anchored head must differ after truncation: that is how it is detected")
	}
}

// Property: for any chain, changing any single field of any single entry is
// detected.
func TestAnyFieldChangeIsDetected(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 25).Draw(t, "n")
		es := buildChain(n)
		i := rapid.IntRange(0, n-1).Draw(t, "index")
		switch rapid.IntRange(0, 5).Draw(t, "field") {
		case 0:
			es[i].Actor += "x"
		case 1:
			es[i].Action += "x"
		case 2:
			es[i].Target += "x"
		case 3:
			es[i].RequestID += "x"
		case 4:
			es[i].Detail += "x"
		case 5:
			es[i].TS = es[i].TS.Add(time.Microsecond)
		}
		if r := VerifyChain(es); r.OK {
			t.Fatalf("undetected change at entry %d of %d", i, n)
		}
	})
}

func TestServiceVerifyAudit(t *testing.T) {
	m := NewMemStore(map[string]string{"acme": "B"})
	s := NewWithStore(m, time.Hour)
	s.Submit(bg, dev, goodSpec(policy.Dev))
	s.Submit(bg, dev, goodSpec(policy.Prod))
	aud := rbac.Principal{Subject: "ada", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.Auditor}, Envs: rbac.AllEnvs}

	if _, err := s.VerifyAudit(bg, dev); !errors.Is(err, rbac.ErrDenied) {
		t.Errorf("developer verified audit: %v", err)
	}
	res, err := s.VerifyAudit(bg, aud)
	if err != nil || !res.OK || res.Count < 2 {
		t.Fatalf("intact: %+v %v", res, err)
	}

	// someone with database access edits history
	m.mu.Lock()
	m.audit[0].Actor = "mallory"
	m.mu.Unlock()
	res, err = s.VerifyAudit(bg, aud)
	if err != nil || res.OK || res.FirstBad != 0 {
		t.Fatalf("tampered chain passed: %+v %v", res, err)
	}
	// ... and the failed verification was itself recorded as a security event
	m.mu.Lock()
	last := m.audit[len(m.audit)-1]
	m.mu.Unlock()
	if last.Action != "audit.verify" || last.Outcome != "deny" {
		t.Errorf("broken chain not logged: %+v", last)
	}
}

func TestApprovedSourceOnlyReturnsApprovedAndReattachesTier(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	pending, _ := s.Submit(bg, dev, goodSpec(policy.Prod))
	done, _ := s.Submit(bg, dev, goodSpec(policy.Dev))
	approver := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if _, err := s.Approve(bg, approver, done.ID); err != nil {
		t.Fatal(err)
	}
	// simulate a store that does not persist Tier (Postgres JSON drops it)
	s.store.(*MemStore).mu.Lock()
	for id, r := range s.store.(*MemStore).reqs {
		r.Spec.Tier = ""
		s.store.(*MemStore).reqs[id] = r
	}
	s.store.(*MemStore).mu.Unlock()

	got, err := s.ApprovedSource().Approved(bg)
	if err != nil || len(got) != 1 || got[0].ID != done.ID {
		t.Fatalf("%+v %v (pending was %s)", got, err, pending.ID)
	}
	if got[0].Spec.Tier != "B" {
		t.Errorf("tier not re-attached: %q", got[0].Spec.Tier)
	}
}

func TestAuditWatcherIsQuietAndIncremental(t *testing.T) {
	m := NewMemStore(map[string]string{"acme": "B"})
	s := NewWithStore(m, time.Hour)
	add := func() {
		t.Helper()
		if err := m.AppendAudit(bg, AuditEntry{Actor: "a", Action: "x", Target: "t", Outcome: "allow"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		add()
	}
	w := s.NewAuditWatcher()
	res, err := w.Check(bg, nil, true)
	if err != nil || !res.OK || res.Count != 4 {
		t.Fatalf("%+v %v", res, err)
	}
	if res, _ = w.Check(bg, nil, false); !res.OK || res.Count != 4 || auditLen(t, s) != 4 {
		t.Fatalf("a good check must not write to the log: %+v, %d entries", res, auditLen(t, s))
	}
	add()
	if res, _ = w.Check(bg, nil, false); !res.OK || res.Count != 5 {
		t.Fatalf("incremental check missed the new entry: %+v", res)
	}
	// An edit to an old entry is found by the next full check, not the incremental one.
	m.mu.Lock()
	m.audit[1].Actor = "mallory"
	m.mu.Unlock()
	if res, _ = w.Check(bg, nil, false); !res.OK {
		t.Fatalf("incremental check should not re-read old entries: %+v", res)
	}
	res, _ = w.Check(bg, nil, true)
	if res.OK || res.FirstBad != 1 {
		t.Fatalf("full check missed the edit: %+v", res)
	}
	if last := m.audit[len(m.audit)-1]; last.Action != "audit.verify" || last.Outcome != "deny" {
		t.Errorf("broken chain not recorded: %+v", last)
	}
}

func TestADeadLetterFailsTheRequestAndIsRecordedOnce(t *testing.T) {
	s := New(map[string]string{"acme": "A"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	dana := actor("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	pat := actor("pat", rbac.KindHuman, "", rbac.PlatformApprover)
	sp := kafkaSpec("acme", 0.3) // ~532 GB of the 850 GB that fit
	sp.Env = policy.Dev
	r, err := s.Submit(bg, dana, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(bg, pat, r.ID); err != nil {
		t.Fatal(err)
	}
	rec, ok := s.ApprovedSource().(interface {
		DeadLetter(context.Context, string, string) error
	})
	if !ok {
		t.Fatal("ApprovedSource must record dead letters")
	}
	for i := 0; i < 3; i++ { // a new leader reports it again: nothing more may change or be written
		if err := rec.DeadLetter(bg, r.ID, "gave up after 5 attempts: broker unreachable"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.Status(bg, dana, r.ID); got.Status != ApplyFailed {
		t.Fatalf("status %s, want apply_failed", got.Status)
	}
	if ds, _ := s.ApprovedSource().Approved(bg); len(ds) != 0 {
		t.Fatalf("a failed request must not be handed to the reconciler again: %+v", ds)
	}
	es, _ := s.store.ListAuditAfter(bg, 0, 0)
	n := 0
	for _, e := range es {
		if e.Action == "dead_letter" {
			n++
			if e.RequestID != r.ID || e.Outcome != "deny" || e.Actor != "system:reconciler" {
				t.Fatalf("%+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d dead_letter entries, want exactly 1", n)
	}
	// the 532 GB it held is free again, and the very same name may be asked for again
	if _, err := s.Submit(bg, dana, sp); err != nil {
		t.Fatalf("a failed request must release its capacity and its name: %v", err)
	}
	// an unknown id is not an error for the reconciler
	if err := rec.DeadLetter(bg, "req-9999", "x"); err != nil {
		t.Fatal(err)
	}
}
