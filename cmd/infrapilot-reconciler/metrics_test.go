package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/metrics"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func scrape(t *testing.T, reg *metrics.Registry) string {
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec.Body.String()
}

// A pass that completes but could not reach the backend is the case no other
// metric shows; the gauge must follow it up and back down.
func TestFailedRequestsGaugeFollowsEachPass(t *testing.T) {
	reg := metrics.New()
	recordPass(reg, reconciler.Result{Failed: []string{"a", "b"}}, nil)
	if out := scrape(t, reg); !strings.Contains(out, "infrapilot_reconciler_failed_requests 2") {
		t.Fatalf("want 2 failed:\n%s", out)
	}
	recordPass(reg, reconciler.Result{}, nil)
	if out := scrape(t, reg); !strings.Contains(out, "infrapilot_reconciler_failed_requests 0") {
		t.Fatalf("want it back at 0:\n%s", out)
	}
}
