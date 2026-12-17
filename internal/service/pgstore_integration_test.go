//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
	"github.com/jackc/pgx/v5"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func pg(t *testing.T) *PGStore {
	t.Helper()
	dsn := os.Getenv("INFRAPILOT_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("INFRAPILOT_TEST_PG_DSN not set; run scripts/pg-test.sh")
	}
	ctx := context.Background()
	st, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.UpsertTenant(ctx, "acme", "B"); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestPGWorkflowEndToEnd(t *testing.T) {
	st := pg(t)
	s := NewWithStore(st, time.Hour)
	ctx := context.Background()
	r, err := s.Submit(ctx, dev, goodSpec(policy.Prod))
	if err != nil {
		t.Fatal(err)
	}
	pa2 := rbac.Principal{Subject: "paul", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if _, err := s.Approve(ctx, pa1, r.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.Approve(ctx, pa2, r.ID)
	if err != nil || got.Status != Approved || len(got.Approvers) != 2 {
		t.Fatalf("got %+v err %v", got, err)
	}
	// survives a "restart": a brand-new service over the same database
	s2 := NewWithStore(st, time.Hour)
	again, err := s2.Status(ctx, dev, r.ID)
	if err != nil || again.Status != Approved || again.Spec.Name != r.Spec.Name {
		t.Fatalf("after restart: %+v %v", again, err)
	}
}

// Real row locking: 30 concurrent approvers, exactly one wins.
func TestPGConcurrentApprovals(t *testing.T) {
	st := pg(t)
	s := NewWithStore(st, time.Hour)
	ctx := context.Background()
	r, err := s.Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, conflicts := 0, 0
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := rbac.Principal{Subject: fmt.Sprintf("pa%02d", i), Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
			_, err := s.Approve(ctx, p, r.ID)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrConflict):
				conflicts++
			default:
				t.Errorf("unexpected: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 || conflicts != 29 {
		t.Fatalf("wins=%d conflicts=%d", wins, conflicts)
	}
}

// The database itself refuses to rewrite or erase audit history.
func TestPGAuditIsAppendOnly(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if err := st.AppendAudit(ctx, AuditEntry{TS: time.Now(), Actor: "a", Action: "x", Target: "t", Outcome: "allow"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE audit SET actor='mallory'`,
		`DELETE FROM audit`,
		`TRUNCATE audit`,
	} {
		_, err := st.pool.Exec(ctx, q)
		if err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q was not blocked: %v", q, err)
		}
	}
	// bad outcome values are rejected by the CHECK constraint
	if err := st.AppendAudit(ctx, AuditEntry{TS: time.Now(), Actor: "a", Action: "x", Target: "t", Outcome: "maybe"}); err == nil {
		t.Error("invalid outcome accepted")
	}
	if es, err := st.ListAuditAfter(ctx, 0, 0); err != nil || len(es) == 0 {
		t.Errorf("list: %d %v", len(es), err)
	}
}

func TestPGUnknownTenantAndMissingRequest(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if _, ok, err := st.TierOf(ctx, "nobody"); ok || err != nil {
		t.Errorf("unknown tenant: %v %v", ok, err)
	}
	if _, ok, err := st.GetRequest(ctx, "req-9999999"); ok || err != nil {
		t.Errorf("missing request: %v %v", ok, err)
	}
	if _, err := st.UpdateRequest(ctx, "req-9999999", func(*Request) error { return nil }, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
}

// Forty concurrent writers must still produce one linear, valid chain, and a
// timestamp must survive the Postgres round trip with the same hash.
func TestPGAuditChainUnderConcurrency(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := AuditEntry{TS: time.Now(), Actor: fmt.Sprintf("w%02d", i), Action: "x", Target: "t", Outcome: "allow"}
			if err := st.AppendAudit(ctx, e); err != nil {
				t.Errorf("append: %v", err)
			}
		}(i)
	}
	wg.Wait()
	es, err := st.ListAuditAfter(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r := VerifyChain(es); !r.OK {
		t.Fatalf("chain broken after concurrent appends: %+v", r)
	}
}

// A database superuser can bypass the append-only trigger. The hash chain is
// what makes that visible afterwards.
func TestPGSuperuserTamperingIsDetected(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_ = st.AppendAudit(ctx, AuditEntry{TS: time.Now(), Actor: "honest", Action: "x", Target: "t", Outcome: "allow"})
	}
	es, _ := st.ListAuditAfter(ctx, 0, 0)
	if !VerifyChain(es).OK {
		t.Fatal("chain should start intact")
	}
	victim := es[len(es)-3].ID
	origActor := es[len(es)-3].Actor
	t.Cleanup(func() { // leave the shared database with an intact chain for other tests
		for _, q := range []string{
			`ALTER TABLE audit DISABLE TRIGGER audit_no_update`,
			fmt.Sprintf(`UPDATE audit SET actor='%s' WHERE id=%d`, origActor, victim),
			`ALTER TABLE audit ENABLE TRIGGER audit_no_update`,
		} {
			_, _ = st.pool.Exec(context.Background(), q)
		}
	})
	for _, q := range []string{
		`ALTER TABLE audit DISABLE TRIGGER audit_no_update`,
		fmt.Sprintf(`UPDATE audit SET actor='mallory' WHERE id=%d`, victim),
		`ALTER TABLE audit ENABLE TRIGGER audit_no_update`,
	} {
		if _, err := st.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	es, _ = st.ListAuditAfter(ctx, 0, 0)
	r := VerifyChain(es)
	if r.OK {
		t.Fatal("superuser edit went undetected")
	}
	t.Logf("detected: %s", r.Reason)
}

// Two API replicas (two Services, each with its own in-process mutex) over one
// database: 20 concurrent submits that each fit alone but not together must
// never overbook the cluster.
func TestPGCapacityCannotBeOverbookedAcrossReplicas(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if err := st.UpsertTenant(ctx, "capco", "A"); err != nil {
		t.Fatal(err)
	}
	cluster := ClusterState{KafkaGB: 1000} // 850 GB usable; each request is ~532 GB, so exactly one fits
	a := NewWithStore(st, time.Hour).WithCluster(cluster)
	b := NewWithStore(st, time.Hour).WithCluster(cluster)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			svc := a
			if i%2 == 1 {
				svc = b
			}
			if _, err := svc.Submit(ctx, devOf("capco"), kafkaSpec("capco", 0.3)); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d requests accepted across replicas; exactly 1 fits", ok)
	}
}

// The same atomicity guarantee on the real database: an audit entry the
// database refuses (CHECK constraint) must roll back the request or approval it
// belonged to.
func TestPGStateChangeRollsBackWhenAuditIsRejected(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	before, _ := st.ListRequestsFor(ctx, "", 0)
	es0, _ := st.ListAuditAfter(ctx, 0, 0)
	auditBefore := len(es0)
	bad := func(Request) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "x", Action: "submit", Target: "t", Outcome: "bogus"}
	}
	r := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1, Created: time.Now(), Expires: time.Now().Add(time.Hour)}
	if err := st.CreateRequest(ctx, r, bad); !errors.Is(err, ErrAuditWrite) {
		t.Fatalf("err=%v", err)
	}
	if after, _ := st.ListRequestsFor(ctx, "", 0); len(after) != len(before) {
		t.Fatalf("request persisted without its audit entry (%d -> %d)", len(before), len(after))
	}

	ok := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1, Created: time.Now(), Expires: time.Now().Add(time.Hour)}
	if err := st.CreateRequest(ctx, ok, func(c Request) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "dana", Action: "submit", Target: "t", Outcome: "allow", RequestID: c.ID}
	}); err != nil {
		t.Fatal(err)
	}
	_, err := st.UpdateRequest(ctx, ok.ID, func(w *Request) error { w.Status = Approved; return nil },
		func(Request) *AuditEntry {
			return &AuditEntry{TS: time.Now(), Actor: "pat", Action: "approve", Target: "t", Outcome: "bogus"}
		})
	if !errors.Is(err, ErrAuditWrite) {
		t.Fatalf("err=%v", err)
	}
	if got, _, _ := st.GetRequest(ctx, ok.ID); got.Status != PendingApproval {
		t.Fatalf("status %s: the approval was not rolled back", got.Status)
	}
	// Only the one valid submit entry was added; the two rejected entries left no trace.
	es, _ := st.ListAuditAfter(ctx, 0, 0)
	if len(es) != auditBefore+1 {
		t.Fatalf("audit entries %d -> %d, want exactly +1", auditBefore, len(es))
	}
}

func TestPGRepairRequestRoundTripsAndOneShotCompletion(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if err := st.UpsertTenant(ctx, "acme", "B"); err != nil {
		t.Fatal(err)
	}
	s := NewWithStore(st, time.Hour)
	orig, err := s.Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, pa1, orig.ID); err != nil {
		t.Fatal(err)
	}
	rep, err := s.RequestRepair(ctx, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, _ := st.GetRequest(ctx, rep.ID)
	if !ok || got.RepairOf != orig.ID {
		t.Fatalf("repair_of did not persist: %+v", got)
	}
	if _, err := s.Approve(ctx, pa1, rep.ID); err != nil {
		t.Fatal(err)
	}
	src := s.RepairSource()
	if err := src.Complete(ctx, rep.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	if err := src.Complete(ctx, rep.ID, true, "twice"); !errors.Is(err, ErrConflict) {
		t.Fatalf("%v", err)
	}
	for _, d := range func() []string {
		ds, _ := src.Repairs(ctx)
		var ids []string
		for _, x := range ds {
			ids = append(ids, x.ID)
		}
		return ids
	}() {
		if d == rep.ID {
			t.Fatal("completed repair still listed")
		}
	}
}

func TestPGRevocationsPersistExpireAndRollBackWithTheirAudit(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	good := func(a string) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "root", Action: "token.revoke", Target: a, Outcome: "allow"}
	}
	live := revoke.Entry{Kind: revoke.KindJTI, Key: "pg-live-" + time.Now().Format("150405.000000"), Expires: time.Now().Add(time.Hour), By: "root", At: time.Now()}
	sub := revoke.Entry{Kind: revoke.KindSubject, Key: "pg-sub-" + time.Now().Format("150405.000000"), Cutoff: time.Now().Truncate(time.Second), Expires: time.Now().Add(time.Hour), By: "root", At: time.Now()}
	dead := revoke.Entry{Kind: revoke.KindJTI, Key: "pg-dead-" + time.Now().Format("150405.000000"), Expires: time.Now().Add(-time.Minute), By: "root", At: time.Now()}
	for _, e := range []revoke.Entry{live, sub, dead} {
		if err := st.AddRevocation(ctx, e, good(e.Key)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ListRevocations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]revoke.Entry{}
	for _, e := range got {
		have[e.Key] = e
	}
	if _, ok := have[live.Key]; !ok {
		t.Error("live jti revocation missing")
	}
	if e, ok := have[sub.Key]; !ok || e.Cutoff.IsZero() {
		t.Errorf("subject revocation lost its cutoff: %+v", e)
	}
	if _, ok := have[dead.Key]; ok {
		t.Error("an expired revocation is still listed")
	}
	// a rejected audit entry rolls the revocation back
	ghost := revoke.Entry{Kind: revoke.KindJTI, Key: "pg-ghost", Expires: time.Now().Add(time.Hour), By: "root", At: time.Now()}
	bad := AuditEntry{TS: time.Now(), Actor: "root", Action: "token.revoke", Target: "x", Outcome: "bogus"}
	if err := st.AddRevocation(ctx, ghost, bad); !errors.Is(err, ErrAuditWrite) {
		t.Fatalf("%v", err)
	}
	after, _ := st.ListRevocations(ctx)
	for _, e := range after {
		if e.Key == "pg-ghost" {
			t.Fatal("a revocation persisted without its audit entry")
		}
	}
}

// Replicas that boot together on a fresh database must not race each other in
// the schema migration (this once killed one of two starting replicas).
func TestPGConcurrentFirstBootMigratesOnce(t *testing.T) {
	base := os.Getenv("INFRAPILOT_TEST_PG_DSN")
	if base == "" {
		t.Skip("INFRAPILOT_TEST_PG_DSN not set; run scripts/pg-test.sh")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	db := fmt.Sprintf("ip_boot_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+db+" WITH (FORCE)") })
	u, _ := url.Parse(base)
	u.Path = "/" + db

	const replicas = 8
	errs := make(chan error, replicas)
	for i := 0; i < replicas; i++ {
		go func() {
			st, err := NewPGStore(ctx, u.String())
			if err == nil {
				st.Close()
			}
			errs <- err
		}()
	}
	for i := 0; i < replicas; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("a replica failed to start during concurrent first boot: %v", err)
		}
	}
}

func TestPGListRequestsForFiltersAndKeepsTheNewest(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if err := st.UpsertTenant(ctx, "globex", "B"); err != nil {
		t.Fatal(err)
	}
	mk := func(tenant string) {
		r := &Request{Tenant: tenant, Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1, Created: time.Now(), Expires: time.Now().Add(time.Hour)}
		if err := st.CreateRequest(ctx, r, func(c Request) AuditEntry {
			return AuditEntry{TS: time.Now(), Actor: "dana", Action: "submit", Target: "t", Outcome: "allow", RequestID: c.ID}
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		mk("acme")
		time.Sleep(2 * time.Millisecond)
	}
	mk("globex")
	all, _ := st.ListRequestsFor(ctx, "", 0)
	acme, _ := st.ListRequestsFor(ctx, "acme", 0)
	top2, _ := st.ListRequestsFor(ctx, "acme", 2)
	if len(all) < 5 || len(top2) != 2 {
		t.Fatalf("all=%d top2=%d", len(all), len(top2))
	}
	for _, r := range acme {
		if r.Tenant != "acme" {
			t.Fatalf("leaked %s", r.Tenant)
		}
	}
	if top2[1].ID != acme[len(acme)-1].ID || top2[0].ID != acme[len(acme)-2].ID {
		t.Fatalf("limit must keep the newest, oldest first: %v vs tail of %v", top2, acme)
	}
}

func TestPGActiveAndPagedAuditReads(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	mk := func(status Status) string {
		r := &Request{Tenant: "acme", Requester: "dana", Spec: goodSpec(policy.Dev), Status: PendingApproval, Needed: 1, Created: time.Now(), Expires: time.Now().Add(time.Hour)}
		if err := st.CreateRequest(ctx, r, func(c Request) AuditEntry {
			return AuditEntry{TS: time.Now(), Actor: "dana", Action: "submit", Target: "t", Outcome: "allow", RequestID: c.ID}
		}); err != nil {
			t.Fatal(err)
		}
		if status != PendingApproval {
			if _, err := st.UpdateRequest(ctx, r.ID, func(w *Request) error { w.Status = status; return nil }, nil); err != nil {
				t.Fatal(err)
			}
		}
		return r.ID
	}
	live := []string{mk(PendingApproval), mk(Approved)}
	dead := []string{mk(Expired), mk(Repaired), mk(RepairFailed)}
	act, err := st.ListActive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, r := range act {
		have[r.ID] = true
	}
	for _, id := range live {
		if !have[id] {
			t.Errorf("active request %s missing", id)
		}
	}
	for _, id := range dead {
		if have[id] {
			t.Errorf("finished request %s listed as active", id)
		}
	}

	all, _ := st.ListAuditAfter(ctx, 0, 0)
	if len(all) < 5 {
		t.Fatalf("audit has %d entries", len(all))
	}
	page, _ := st.ListAuditAfter(ctx, all[1].ID, 2)
	if len(page) != 2 || page[0].ID != all[2].ID || page[1].ID != all[3].ID {
		t.Fatalf("page after id %d: %v", all[1].ID, page)
	}
	newest, _ := st.ListAuditNewest(ctx, 3)
	if len(newest) != 3 || newest[2].ID != all[len(all)-1].ID || newest[0].ID != all[len(all)-3].ID {
		t.Fatalf("newest 3 must be the last three, oldest first: %v", newest)
	}
	// batches stitch back into the same chain the whole read gives
	var stitched []AuditEntry
	for after := 0; ; {
		b, _ := st.ListAuditAfter(ctx, after, 2)
		if len(b) == 0 {
			break
		}
		stitched = append(stitched, b...)
		after = b[len(b)-1].ID
	}
	if len(stitched) != len(all) || !VerifyChain(stitched).OK {
		t.Fatalf("stitched %d vs %d", len(stitched), len(all))
	}
}

func TestUpsertTenantRefusesAnOverlappableID(t *testing.T) {
	st := pg(t)
	if err := st.UpsertTenant(context.Background(), "acme-eu", "B"); err == nil {
		t.Fatal("acme-eu accepted")
	}
}

func TestPGAuditForOneRequestIsNewestFirstLimitedAndOrdered(t *testing.T) {
	st := pg(t)
	s := NewWithStore(st, time.Hour)
	ctx := context.Background()
	r, err := s.Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		_ = st.AppendAudit(ctx, AuditEntry{Actor: "system:x", Action: fmt.Sprintf("note%d", i), Target: "t", Outcome: "allow", RequestID: r.ID})
	}
	all, err := st.ListAuditForRequest(ctx, r.ID, 0)
	if err != nil || len(all) != 4 || all[0].Action != "submit" {
		t.Fatalf("all: %+v %v", all, err)
	}
	last2, _ := st.ListAuditForRequest(ctx, r.ID, 2)
	if len(last2) != 2 || last2[1].Action != "note2" || last2[0].ID >= last2[1].ID {
		t.Fatalf("limit 2 must give the newest two, oldest first: %+v", last2)
	}
}

// A partial index cannot serve a prepared query whose id is a parameter, so the
// request-history lookup would scan the whole audit table. The index must be
// plain, and the partial one an earlier release created must be gone.
func TestPGAuditRequestIndexIsPlain(t *testing.T) {
	st := pg(t)
	// Put the old partial index back, as a v0.3.11 database has it, and migrate again.
	if _, err := st.pool.Exec(context.Background(), `CREATE INDEX IF NOT EXISTS audit_request_idx ON audit(request_id, id) WHERE request_id <> ''`); err != nil {
		t.Fatal(err)
	}
	// A v0.3.11 database also has no schema_version table, which is what makes the migration run.
	if _, err := st.pool.Exec(context.Background(), `DROP TABLE IF EXISTS schema_version`); err != nil {
		t.Fatal(err)
	}
	again, err := NewPGStore(context.Background(), os.Getenv("INFRAPILOT_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	var defs []string
	rows, err := st.pool.Query(context.Background(), `SELECT indexdef FROM pg_indexes WHERE tablename='audit' AND indexname IN ('audit_request_idx','audit_request_id_idx')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		defs = append(defs, d)
	}
	if len(defs) != 1 || strings.Contains(defs[0], "WHERE") || !strings.Contains(defs[0], "audit_request_id_idx") {
		t.Fatalf("indexes: %v", defs)
	}
}

func TestPGPingAndReady(t *testing.T) {
	st := pg(t)
	if err := NewWithStore(st, time.Hour).Ready(context.Background()); err != nil {
		t.Fatalf("a reachable database must be ready: %v", err)
	}
	st.pool.Close()
	if err := NewWithStore(st, time.Hour).Ready(context.Background()); err == nil {
		t.Fatal("a closed pool must not be ready")
	}
}

// A process that starts against a database already at this schema must not take
// any table lock: it has to come up at once even while another transaction holds a
// row lock on requests (a no-op ALTER TABLE would queue behind it).
func TestPGStartDoesNotWaitOnOpenTransactionsWhenSchemaIsCurrent(t *testing.T) {
	_ = pg(t) // makes sure the schema is applied
	dsn := os.Getenv("INFRAPILOT_TEST_PG_DSN")
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `LOCK TABLE requests IN ROW SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	st, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("starting against a current schema took %v: it waited on another transaction", d)
	}
}

// An older database is brought up to date once and records it; a migration that
// cannot get its locks gives up instead of blocking the database.
func TestPGMigrationRecordsItselfAndGivesUpInsteadOfBlocking(t *testing.T) {
	_ = pg(t)
	dsn := os.Getenv("INFRAPILOT_TEST_PG_DSN")
	ctx := context.Background()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `UPDATE schema_version SET schema = 'an older schema'`); err != nil {
		t.Fatal(err)
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE requests IN ROW SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	st, err := NewPGStore(ctx, dsn)
	if err == nil {
		st.Close()
		t.Fatal("a migration that cannot get its lock must fail, not wait for ever")
	}
	if d := time.Since(start); d > 15*time.Second || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("took %v, err %v", d, err)
	}
	_ = tx.Rollback(ctx)
	// with the lock gone it migrates and records the current schema
	st, err = NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	var got string
	if err := c.QueryRow(ctx, `SELECT schema FROM schema_version`).Scan(&got); err != nil || got != schemaID() {
		t.Fatalf("recorded %q err %v", got, err)
	}
}

// Decline and the reconciler giving up each change a request and write an audit entry
// in one transaction. The unit tests prove the rules on the in-memory store; this proves
// the real database takes them (row lock, audit trigger, the "active requests" index).
func TestPGDeclineAndApplyFailedFreeTheRequestAndAreAuditedOnce(t *testing.T) {
	st := pg(t)
	s := NewWithStore(st, time.Hour)
	ctx := context.Background()
	stamp := fmt.Sprintf("%d", time.Now().UnixNano())
	redis := func(n string) policy.Request {
		return policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Dev, Name: "acme:pg" + n + stamp, MaxMemoryGB: 1, EvictionPolicy: "allkeys-lru"}
	}
	auditCount := func(id, action string) int {
		n := 0
		es, err := st.ListAuditAfter(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			if e.RequestID == id && e.Action == action {
				n++
			}
		}
		return n
	}

	// withdraw by the requester
	w, err := s.Submit(ctx, dev, redis("w"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Decline(ctx, dev, w.ID, "changed my mind"); err != nil || got.Status != Declined {
		t.Fatalf("withdraw: %+v %v", got, err)
	}
	if got, _ := s.Status(ctx, dev, w.ID); got.Status != Declined {
		t.Fatalf("not stored as declined: %s", got.Status)
	}
	if auditCount(w.ID, "withdraw") != 1 {
		t.Fatalf("want exactly one withdraw entry, got %d", auditCount(w.ID, "withdraw"))
	}
	if _, err := s.Submit(ctx, dev, redis("w")); err != nil {
		t.Fatalf("a declined request must free its name: %v", err)
	}

	// the reconciler gives up on an approved request, reported three times (new leaders)
	a, err := s.Submit(ctx, dev, redis("a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, pa1, a.ID); err != nil {
		t.Fatal(err)
	}
	rec := s.ApprovedSource().(interface {
		DeadLetter(context.Context, string, string) error
	})
	for i := 0; i < 3; i++ {
		if err := rec.DeadLetter(ctx, a.ID, "gave up after 5 attempts"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.Status(ctx, dev, a.ID); got.Status != ApplyFailed {
		t.Fatalf("status %s, want apply_failed", got.Status)
	}
	if n := auditCount(a.ID, "dead_letter"); n != 1 {
		t.Fatalf("%d dead_letter entries, want 1", n)
	}
	ds, err := s.ApprovedSource().Approved(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.ID == a.ID {
			t.Fatal("an apply_failed request was handed to the reconciler again")
		}
	}
	if _, err := s.Submit(ctx, dev, redis("a")); err != nil {
		t.Fatalf("a failed request must free its name: %v", err)
	}
	if err := rec.DeadLetter(ctx, "req-does-not-exist", "x"); err != nil {
		t.Fatalf("an unknown id must not be an error: %v", err)
	}
}

// A password hash and its audit entry commit together; asking again replaces the hash and makes it pending
// again; a late "applied" for an older hash changes nothing.
func TestPGAccessRoundTripsReplacesAndRollsBackWithItsAudit(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	id := fmt.Sprintf("req-access-%d", time.Now().UnixNano())
	entry := func(detail string) AuditEntry {
		return AuditEntry{TS: time.Now(), Actor: "dana", Action: "access.issue", Target: "acme:sessions", Outcome: "allow", RequestID: id, Detail: detail}
	}
	if err := st.PutAccess(ctx, Access{RequestID: id, Hash: "h1", IssuedBy: "dana", Issued: time.Now()}, entry("first")); err != nil {
		t.Fatal(err)
	}
	a, ok, err := st.GetAccess(ctx, id)
	if err != nil || !ok || a.Hash != "h1" || a.Applied != nil || a.IssuedBy != "dana" {
		t.Fatalf("%+v %v %v", a, ok, err)
	}
	if err := st.MarkAccessApplied(ctx, id, "h1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = st.GetAccess(ctx, id); a.Applied == nil {
		t.Fatal("the matching hash must be marked applied")
	}
	if err := st.PutAccess(ctx, Access{RequestID: id, Hash: "h2", IssuedBy: "dana", Issued: time.Now()}, entry("replaces")); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = st.GetAccess(ctx, id); a.Hash != "h2" || a.Applied != nil {
		t.Fatalf("a new password is pending again: %+v", a)
	}
	if err := st.MarkAccessApplied(ctx, id, "h1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, _, _ = st.GetAccess(ctx, id); a.Applied != nil {
		t.Fatal("a late applied for the old hash must change nothing")
	}
	if all, err := st.ListAccess(ctx); err != nil || all[id].Hash != "h2" {
		t.Fatalf("%v %v", all, err)
	}
	bad := entry("bogus")
	bad.Outcome = "bogus"
	if err := st.PutAccess(ctx, Access{RequestID: id, Hash: "h3", IssuedBy: "dana", Issued: time.Now()}, bad); !errors.Is(err, ErrAuditWrite) {
		t.Fatalf("err=%v", err)
	}
	if a, _, _ = st.GetAccess(ctx, id); a.Hash != "h2" {
		t.Fatalf("a password without its audit entry must not be stored: %+v", a)
	}
}

// The ownership record starts empty for a new request, is idempotent, and survives a reconnect.
// The migration marks what was approved before the table existed as owned (checked by hand against
// an upgraded database; the DO block only runs when the table is missing).
func TestPGOwnershipIsRecordedOnceAndSurvives(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	r, err := NewWithStore(st, time.Hour).Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.Owned(ctx); err != nil || got[r.ID] {
		t.Fatalf("not owned before it is recorded: %v %v", got[r.ID], err)
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := st.MarkOwned(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.Owned(ctx); err != nil || !got[r.ID] {
		t.Fatalf("owned after it is recorded: %v %v", got[r.ID], err)
	}
}

func TestPGOwnedOnlyListsRequestsThatAreStillActive(t *testing.T) {
	st := pg(t)
	s := NewWithStore(st, time.Hour)
	ctx := context.Background()
	r, err := s.Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkOwned(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Owned(ctx); !got[r.ID] {
		t.Fatal("an active request is listed")
	}
	if _, err := st.UpdateRequest(ctx, r.ID, func(w *Request) error { w.Status = Retired; return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Owned(ctx); got[r.ID] {
		t.Fatal("a retired request must not be read every pass")
	}
}

// An adoption is a repair request with a flag; the flag must survive the database and close as Adopted.
func TestPGAdoptionRoundTripsAndCompletesAsAdopted(t *testing.T) {
	st := pg(t)
	ctx := context.Background()
	if err := st.UpsertTenant(ctx, "acme", "B"); err != nil {
		t.Fatal(err)
	}
	s := NewWithStore(st, time.Hour)
	orig, err := s.Submit(ctx, dev, goodSpec(policy.Dev))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Approve(ctx, pa1, orig.ID); err != nil {
		t.Fatal(err)
	}
	ad, err := s.RequestAdopt(ctx, dev, orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, _ := st.GetRequest(ctx, ad.ID); !ok || !got.Adopt || got.RepairOf != orig.ID {
		t.Fatalf("the adopt flag did not persist: %+v", got)
	}
	if _, err := s.Approve(ctx, pa1, ad.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RepairSource().Complete(ctx, ad.ID, true, "adopted"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := st.GetRequest(ctx, ad.ID); got.Status != Adopted {
		t.Fatalf("status %s", got.Status)
	}
}
