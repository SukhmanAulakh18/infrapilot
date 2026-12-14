package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/metrics"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

type failingStore struct {
	*service.MemStore
	fail bool
}

func (f *failingStore) ListActive(ctx context.Context) ([]service.Request, error) {
	if f.fail {
		return nil, errors.New("database down")
	}
	return f.MemStore.ListActive(ctx)
}

func scrape(reg *metrics.Registry) string {
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}

// When the snapshot cannot be read, the gauges must not keep showing the last
// healthy numbers without saying so.
func TestOpsGaugeSaysWhenTheSnapshotFails(t *testing.T) {
	st := &failingStore{MemStore: service.NewMemStore(map[string]string{"acme": "B"})}
	svc := service.NewWithStore(st, time.Hour)
	reg := metrics.New()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	publishOps(context.Background(), svc, reg, log)
	if out := scrape(reg); !strings.Contains(out, "infrapilot_ops_snapshot_ok 1") || !strings.Contains(out, "infrapilot_requests_pending 0") {
		t.Fatalf("healthy snapshot not published:\n%s", out)
	}
	st.fail = true
	publishOps(context.Background(), svc, reg, log)
	if out := scrape(reg); !strings.Contains(out, "infrapilot_ops_snapshot_ok 0") {
		t.Fatalf("a failed snapshot must set infrapilot_ops_snapshot_ok to 0:\n%s", out)
	}
}
