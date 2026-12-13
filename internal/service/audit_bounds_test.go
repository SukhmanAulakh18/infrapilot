package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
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
