package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutesAreBoundedAndCounted(t *testing.T) {
	reg := New()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/requests/{id}", func(w http.ResponseWriter, _ *http.Request) {})
	mux.HandleFunc("POST /boom", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	h := reg.Middleware(mux)
	for _, p := range []string{"/v1/requests/req-1", "/v1/requests/req-2", "/nope/a", "/nope/b"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", p, nil))
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/boom", nil))

	rr := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	out := rr.Body.String()
	for _, want := range []string{
		`infrapilot_http_requests_total{route="GET /v1/requests/{id}",class="2xx"} 2`,
		`infrapilot_http_requests_total{route="unmatched",class="4xx"} 2`,
		`infrapilot_http_requests_total{route="POST /boom",class="5xx"} 1`,
		`infrapilot_http_request_duration_seconds_count{route="GET /v1/requests/{id}"} 2`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "req-1") || strings.Contains(out, "/nope/a") {
		t.Error("raw paths leaked into labels (cardinality risk)")
	}
}

func TestCountersAreExposedAndSeededAtZero(t *testing.T) {
	r := New()
	r.Seed("x_total")
	r.Add("y_total", 2)
	r.Add("y_total", 3)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	b := rec.Body.String()
	for _, want := range []string{"# TYPE x_total counter\nx_total 0\n", "# TYPE y_total counter\ny_total 5\n"} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %q in:\n%s", want, b)
		}
	}
	r.Seed("y_total") // seeding must not reset an existing counter
	rec = httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "y_total 5\n") {
		t.Fatal("Seed reset a live counter")
	}
}
