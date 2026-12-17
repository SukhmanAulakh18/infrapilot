package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// A denial copies client text into an append-only log; it must stay small.
func TestAuditTextFromClientsIsClipped(t *testing.T) {
	s := New(map[string]string{"acme": "B", "globex": "B"}, 3600e9)
	long := strings.Repeat("é", 100000) // multi-byte: a byte cut must not split a rune
	_, _ = s.Status(bg, devOf("acme"), long)
	_, _ = s.PlanRequest(bg, devOf("acme"), policy.Request{Tenant: "globex", Name: long})
	es, _ := s.store.ListAuditAfter(bg, 0, 0)
	if len(es) < 2 {
		t.Fatalf("expected denials in the log, got %d", len(es))
	}
	for _, e := range es {
		for _, f := range []string{e.Target, e.RequestID, e.Detail, e.Actor} {
			if len(f) > maxAuditText+40 || !utf8.ValidString(f) {
				t.Fatalf("%s: field of %d bytes, valid=%v", e.Action, len(f), utf8.ValidString(f))
			}
		}
	}
	if got := clip("short"); got != "short" {
		t.Fatalf("short text changed: %q", got)
	}
}

// slowActive widens the gap between "read open repairs" and "create one".
type slowActive struct{ Store }

func (w slowActive) ListActive(ctx context.Context) ([]Request, error) {
	rs, err := w.Store.ListActive(ctx)
	time.Sleep(20 * time.Millisecond)
	return rs, err
}

func TestConcurrentRepairsOpenOnlyOne(t *testing.T) {
	s, orig := approvedProd(t)
	s.store = slowActive{s.store}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.RequestRepair(bg, dev, orig.ID); err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d repairs opened for one resource", ok.Load())
	}
}

func TestListIsBoundedAndCountsComeFromActiveRequests(t *testing.T) {
	s := seeded(t) // 5 requests for acme, 5 for globex
	rs, truncated, err := s.List(bg, devOf("acme"), 3)
	if err != nil || len(rs) != 3 || !truncated {
		t.Fatalf("len=%d truncated=%v err=%v", len(rs), truncated, err)
	}
	rs, truncated, _ = s.List(bg, devOf("acme"), 50)
	if len(rs) != 5 || truncated {
		t.Fatalf("len=%d truncated=%v", len(rs), truncated)
	}
	pending, approved, err := s.ActiveCounts(bg, "acme")
	if err != nil || pending != 5 || approved != 0 {
		t.Fatalf("pending=%d approved=%d err=%v", pending, approved, err)
	}
}

// A tenant row from before the ID rule must not keep working: "acme-eu" next to
// "acme" is the overlap the rule exists to prevent.
func TestTenantWithAnOverlappingIDIsRefused(t *testing.T) {
	s := New(map[string]string{"acme-eu": "B"}, 3600e9)
	spec := goodSpec(policy.Dev)
	spec.Tenant, spec.Name = "acme-eu", "acme-eu-orders"
	if _, err := s.Submit(bg, devOf("acme-eu"), spec); !errors.Is(err, ErrUnknownTen) {
		t.Fatalf("want ErrUnknownTen, got %v", err)
	}
}

// A second open request for the same resource would never be applied and would
// count against the quota twice.
func TestSecondOpenRequestForTheSameResourceIsRefused(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, 3600e9)
	sp := goodSpec(policy.Dev)
	first, err := s.Submit(bg, devOf("acme"), sp)
	if err != nil {
		t.Fatal(err)
	}
	sp.Partitions += 2
	if _, err := s.Submit(bg, devOf("acme"), sp); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), first.ID) {
		t.Fatalf("want conflict naming %s, got %v", first.ID, err)
	}
	other := goodSpec(policy.Dev)
	other.Name = "acme.orders.other"
	if _, err := s.Submit(bg, devOf("acme"), other); err != nil {
		t.Fatalf("a different resource must still be accepted: %v", err)
	}
}

// Expiry is only written when someone looks at a request. Until then an
// abandoned request must not hold quota or block the same request being sent again.
func TestAbandonedPendingRequestStopsCountingAfterItsWindow(t *testing.T) {
	clock := time.Unix(1000, 0)
	s := New(map[string]string{"acme": "B"}, time.Hour)
	s.now = func() time.Time { return clock }
	sp := goodSpec(policy.Dev)
	first, err := s.Submit(bg, devOf("acme"), sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(bg, devOf("acme"), sp); !errors.Is(err, ErrConflict) {
		t.Fatalf("inside the window a duplicate must conflict: %v", err)
	}
	clock = clock.Add(2 * time.Hour)
	if p, a, _ := s.ActiveCounts(bg, "acme"); p != 0 || a != 0 {
		t.Fatalf("expired request still counted: pending=%d approved=%d", p, a)
	}
	rs, _, _ := s.ListRecent(bg, devOf("acme"), 10)
	if len(rs) != 1 || rs[0].ID != first.ID || rs[0].Status != Expired {
		t.Fatalf("list should show it as expired: %+v", rs)
	}
	if _, err := s.Submit(bg, devOf("acme"), sp); err != nil {
		t.Fatalf("resubmitting after expiry: %v", err)
	}
}

// A refusal must not reveal that another tenant has a request, or its ID.
func TestDuplicateCheckNeverCrossesTenants(t *testing.T) {
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	if _, err := s.Submit(bg, devOf("acme"), goodSpec(policy.Dev)); err != nil {
		t.Fatal(err)
	}
	probe := goodSpec(policy.Dev)
	probe.Tenant = "globex"
	probe.Name = "acme.orders.events1" // acme's resource name, sent by globex
	_, err := s.Submit(bg, devOf("globex"), probe)
	if err == nil || errors.Is(err, ErrConflict) || strings.Contains(err.Error(), "req-") {
		t.Fatalf("globex learned about acme's request: %v", err)
	}
}

// A negative size would subtract from the capacity and quota totals that every
// later request is judged against.
func TestNegativeFootprintCannotMakeRoomForOthers(t *testing.T) {
	s := New(map[string]string{"acme": "A", "globex": "A"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	if _, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", -5)); err == nil {
		t.Fatal("negative throughput accepted")
	}
	// Without the fix that request would have reserved about -8,860 GB, and this one would fit.
	big := kafkaSpec("globex", 2)
	if _, err := s.Submit(bg, devOf("globex"), big); err == nil {
		t.Fatal("a request far beyond the cluster was accepted")
	}
}

func TestApprovalAfterTheWindowClosedIsRefusedEvenIfGetWasEarlier(t *testing.T) {
	t0 := time.Unix(1000, 0)
	clock, calls := t0, 0
	s := New(map[string]string{"acme": "B"}, time.Hour)
	s.now = func() time.Time {
		if calls > 0 { // armed: the first look says "still open", every later one says "closed"
			calls++
			if calls > 2 {
				return t0.Add(2 * time.Hour)
			}
			return t0.Add(30 * time.Minute)
		}
		return clock
	}
	r, err := s.Submit(bg, devOf("acme"), goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	calls = 1
	approver := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if _, err := s.Approve(bg, approver, r.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "window") {
		t.Fatalf("approved after the window closed: %v", err)
	}
}

func TestRequestHistoryTellsTheStoryWithoutLeakingProbes(t *testing.T) {
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	r, err := s.Submit(bg, devOf("acme"), goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	approver := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if _, err := s.Approve(bg, approver, r.ID); err != nil {
		t.Fatal(err)
	}
	_, _ = s.Status(bg, devOf("globex"), r.ID) // another tenant probes the id: logged as a denial
	hs, err := s.RequestHistory(bg, devOf("acme"), r.ID)
	if err != nil || len(hs) != 2 || hs[0].Action != "submit" || hs[1].Action != "approve" {
		t.Fatalf("history: %+v err %v", hs, err)
	}
	for _, h := range hs {
		if h.Hash != "" || h.PrevHash != "" || strings.Contains(h.Actor, "globex") {
			t.Fatalf("leaked: %+v", h)
		}
	}
	if _, err := s.RequestHistory(bg, devOf("globex"), r.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another tenant must see not found: %v", err)
	}
}

func TestQuotaUsageCountsOnlyTheCallersOpenRequests(t *testing.T) {
	s := New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	mine, theirs := kafkaSpec("acme", 0.5), kafkaSpec("globex", 0.5)
	for _, sp := range []policy.Request{mine, theirs} {
		if _, err := s.Submit(bg, devOf(sp.Tenant), sp); err != nil {
			t.Fatal(err)
		}
	}
	_, want, _ := footprint(mine)
	lines, err := s.QuotaUsage(bg, devOf("acme"))
	if err != nil || len(lines) != 4 || lines[0].Resource != "kafka_gb" {
		t.Fatalf("lines %+v err %v", lines, err)
	}
	if lines[0].UsedGB != round1(want) || lines[0].QuotaGB <= 0 || lines[1].UsedGB != 0 {
		t.Fatalf("kafka used %v quota %v, want used %v (globex's request must not count)", lines[0].UsedGB, lines[0].QuotaGB, round1(want))
	}
	approver := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if l, err := s.QuotaUsage(bg, approver); err != nil || len(l) != 0 {
		t.Fatalf("a caller without a team gets an empty list: %v %v", l, err)
	}
}

func TestAlertLevelsAtTheEdges(t *testing.T) {
	for _, c := range []struct {
		used, limit float64
		want        string
	}{{79, 100, LevelOK}, {80, 100, LevelWarning}, {89.9, 100, LevelWarning}, {90, 100, LevelCritical}, {100, 100, LevelCritical}, {100.1, 100, LevelOver}, {5, 0, LevelOK}} {
		if got := levelFor(c.used, c.limit); got != c.want {
			t.Errorf("levelFor(%v,%v) = %s, want %s", c.used, c.limit, got, c.want)
		}
	}
}

func TestOperationsShowsQueueAndPoolsToOperatorsOnly(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour).WithCluster(ClusterState{KafkaGB: 100, KafkaUsedGB: 70})
	if _, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.0002)); err != nil { // about 0.5 GB x3
		t.Fatal(err)
	}
	op := rbac.Principal{Subject: "ops", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformOperator}, Envs: rbac.AllEnvs}
	o, err := s.Operations(bg, op)
	if err != nil || o.Pending != 1 || len(o.Pools) != 1 || o.Pools[0].Resource != "kafka_gb" || o.Pools[0].UsedGB != 70 || o.Pools[0].Pct < 70 {
		t.Fatalf("ops %+v err %v", o, err)
	}
	if _, err := s.Operations(bg, devOf("acme")); err == nil {
		t.Fatal("a tenant developer must not see platform operations")
	}
	if err := s.Ready(bg); err != nil {
		t.Fatalf("memory store is always ready: %v", err)
	}
}

func TestQuotaLineCarriesALevel(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	lines, err := s.QuotaUsage(bg, devOf("acme"))
	if err != nil || lines[0].Level != LevelOK || lines[0].Pct != 0 {
		t.Fatalf("%+v %v", lines, err)
	}
}

func TestProbingRequestIdsCannotGrowTheAuditLogWithoutLimit(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	before, _ := s.store.ListAuditNewest(bg, 1000)
	for i := 0; i < 50; i++ {
		_, _ = s.Status(bg, devOf("acme"), fmt.Sprintf("no-such-%d", i))
	}
	after, _ := s.store.ListAuditNewest(bg, 1000)
	if got := len(after) - len(before); got != denyFull+1 {
		t.Fatalf("50 refused lookups wrote %d rows, want %d (full rows plus one notice)", got, denyFull+1)
	}
	// A refused write is never capped.
	n := len(after)
	for i := 0; i < 10; i++ {
		_, _ = s.Approve(bg, devOf("acme"), "no-such")
	}
	more, _ := s.store.ListAuditNewest(bg, 1000)
	if len(more)-n != 10 {
		t.Fatalf("refused approvals must all be logged, got %d of 10", len(more)-n)
	}
	// Another person, and a later minute, start fresh.
	_, _ = s.Status(bg, devOf("globex"), "x")
	s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	_, _ = s.Status(bg, devOf("acme"), "y")
	last, _ := s.store.ListAuditNewest(bg, 1000)
	if len(last)-len(more) != 2 {
		t.Fatalf("a new person and a new minute should each log again, got %d", len(last)-len(more))
	}
}

func TestOperationsCountsApprovedRequestsAsReservedLikePlanning(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	sp := kafkaSpec("acme", 0.1)
	r, err := s.Submit(bg, devOf("acme"), sp)
	if err != nil {
		t.Fatal(err)
	}
	pat := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	pat2 := rbac.Principal{Subject: "paul", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	for _, a := range []rbac.Principal{pat, pat2} {
		if _, err := s.Approve(bg, a, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	o, _ := s.OpsSnapshot(bg)
	_, want, _ := footprint(sp)
	if o.Approved != 1 || len(o.Pools) != 1 || o.Pools[0].ReservedGB != round1(want) || o.Pools[0].ReservedGB == 0 {
		t.Fatalf("approved request must count as reserved: %+v want %.1f", o, want)
	}
}

// bigReadStore fails the test if the all-tenants read is used.
type bigReadStore struct {
	*MemStore
	t *testing.T
}

func (b bigReadStore) ListActive(ctx context.Context) ([]Request, error) {
	b.t.Error("QuotaUsage read every tenant's active requests")
	return b.MemStore.ListActive(ctx)
}

func TestQuotaUsageReadsOnlyTheCallersTenantFromTheStore(t *testing.T) {
	mem := NewMemStore(map[string]string{"acme": "B", "globex": "B"})
	s := NewWithStore(mem, time.Hour)
	for _, sp := range []policy.Request{kafkaSpec("acme", 0.5), kafkaSpec("globex", 0.5)} {
		if _, err := s.Submit(bg, devOf(sp.Tenant), sp); err != nil {
			t.Fatal(err)
		}
	}
	// Submit may read all rows (capacity needs the whole cluster); only the quota page must not.
	s.store = bigReadStore{mem, t}
	lines, err := s.QuotaUsage(bg, devOf("acme"))
	if err != nil || lines[0].UsedGB <= 0 {
		t.Fatalf("lines %+v err %v", lines, err)
	}
}

func TestActiveCountsReadsOnlyTheCallersTenantFromTheStore(t *testing.T) {
	mem := NewMemStore(map[string]string{"acme": "B", "globex": "B"})
	s := NewWithStore(mem, time.Hour)
	if _, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.5)); err != nil {
		t.Fatal(err)
	}
	s.store = bigReadStore{mem, t}
	if p, _, err := s.ActiveCounts(bg, "acme"); err != nil || p != 1 {
		t.Fatalf("pending %d err %v", p, err)
	}
}

type countingWalkStore struct {
	Store
	walks *int
}

func (c countingWalkStore) ListAuditAfter(ctx context.Context, after, n int) ([]AuditEntry, error) {
	if after == 0 {
		*c.walks++
	}
	return c.Store.ListAuditAfter(ctx, after, n)
}

func TestVerifyAuditCachedWalksTheLogOncePerWindow(t *testing.T) {
	var walks int
	s := NewWithStore(NewMemStore(map[string]string{"acme": "B"}), time.Hour)
	s.store = countingWalkStore{s.store, &walks}
	clock := time.Now()
	s.now = func() time.Time { return clock }
	aud := rbac.Principal{Subject: "ann", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.Auditor}}
	for i := 0; i < 5; i++ {
		if res, err := s.VerifyAuditCached(bg, aud, 30*time.Second); err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
	}
	if walks != 1 {
		t.Fatalf("5 checks inside the window walked the log %d times, want 1", walks)
	}
	// someone without the audit permission is refused even while a result is cached
	if _, err := s.VerifyAuditCached(bg, devOf("acme"), 30*time.Second); !errors.Is(err, rbac.ErrDenied) {
		t.Fatalf("a developer must be denied, got %v", err)
	}
	clock = clock.Add(31 * time.Second)
	if _, err := s.VerifyAuditCached(bg, aud, 30*time.Second); err != nil || walks != 2 {
		t.Fatalf("after the window the log is walked again: walks %d err %v", walks, err)
	}
}
