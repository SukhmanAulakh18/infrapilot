package main

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/metrics"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// End to end: anchors are recorded as the chain grows, and a store that later
// returns a shorter history is flagged even though its chain is internally valid.
func TestVerifyOnceRecordsAnchorsAndFlagsTruncation(t *testing.T) {
	ctx := context.Background()
	st := service.NewMemStore(map[string]string{"acme": "B"})
	svc := service.NewWithStore(st, time.Hour)
	for i := 0; i < 6; i++ {
		if err := st.AppendAudit(ctx, service.AuditEntry{Actor: "a", Action: "x", Target: "t", Outcome: "allow"}); err != nil {
			t.Fatal(err)
		}
	}
	af := service.AnchorFile{Path: filepath.Join(t.TempDir(), "a.jsonl")}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := metrics.New()

	w := svc.NewAuditWatcher()
	verifyOnce(ctx, w, af, true, true, reg, log)
	as, _ := af.Load()
	if len(as) != 1 || as[0].Count < 6 {
		t.Fatalf("expected one anchor covering the chain, got %+v", as)
	}
	if err := st.AppendAudit(ctx, service.AuditEntry{Actor: "a", Action: "x", Target: "t", Outcome: "allow"}); err != nil {
		t.Fatal(err)
	}
	verifyOnce(ctx, w, af, true, false, reg, log) // an incremental check sees the new entry
	if as2, _ := af.Load(); len(as2) != 2 || as2[1].Count <= as2[0].Count {
		t.Fatalf("anchors must grow with the chain: %+v", as2)
	}

	// a fresh store holding only a prefix stands in for deleted newest rows
	short := service.NewMemStore(map[string]string{"acme": "B"})
	for i := 0; i < 3; i++ {
		_ = short.AppendAudit(ctx, service.AuditEntry{Actor: "a", Action: "x", Target: "t", Outcome: "allow"})
	}
	verifyOnce(ctx, service.NewWithStore(short, time.Hour).NewAuditWatcher(), af, true, true, reg, log)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "infrapilot_audit_chain_ok 0") {
		t.Fatalf("truncated history was not flagged:\n%s", rec.Body.String())
	}
}
