//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/platformhub/internal/policy"
	"github.com/SukhmanAulakh18/platformhub/internal/rbac"
)

func pg(t *testing.T) *PGStore {
	t.Helper()
	dsn := os.Getenv("PLATFORMHUB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("PLATFORMHUB_TEST_PG_DSN not set; run scripts/pg-test.sh")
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
	if err != nil || again.Status != Approved || again.Spec.Name != "acme.orders.events" {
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
	if es, err := st.ListAudit(ctx); err != nil || len(es) == 0 {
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
	if _, err := st.UpdateRequest(ctx, "req-9999999", func(*Request) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing: %v", err)
	}
}
