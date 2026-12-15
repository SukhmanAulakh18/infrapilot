package demo

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/httpapi"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestTheSandboxRefusesToRunNextToAnythingReal(t *testing.T) {
	if err := Guard(env(nil)); err != nil {
		t.Fatalf("a bare environment must be allowed: %v", err)
	}
	for _, k := range []string{"DATABASE_URL", "REDIS_ADDR", "INFRAPILOT_PUBLIC_KEY", "INFRAPILOT_JWKS", "INFRAPILOT_SECRET", "INFRAPILOT_OIDC_JWKS", "INFRAPILOT_PRIVATE_KEY"} {
		err := Guard(env(map[string]string{k: "x"}))
		if err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("%s set: want a refusal that names it, got %v", k, err)
		}
	}
	if Enabled(env(map[string]string{"DEMO_MODE": "true"})) || !Enabled(env(map[string]string{"DEMO_MODE": "1"})) {
		t.Error("only DEMO_MODE=1 turns the sandbox on")
	}
}

// A visitor signs in with no token, and what they can do is what their role allows:
// the real rules, not a pretend UI.
func TestAVisitorCanSignInAsAPersonAndOnlyDoesWhatThatPersonMay(t *testing.T) {
	svc := service.New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	lc, _ := Limits()
	svc.WithLimits(lc)
	if err := Seed(context.Background(), svc); err != nil {
		t.Fatal(err)
	}
	v, err := NewIssuer("infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", httpapi.NewFull(svc, v, ratelimit.NewMemory(1000, 1000), nil, nil))
	mux.Handle("/demo/", Handler(v))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	login := func(persona string) (string, int) {
		res, err := http.Post(srv.URL+"/demo/login", "application/json", strings.NewReader(`{"persona":"`+persona+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b struct{ Token string }
		_ = json.NewDecoder(res.Body).Decode(&b)
		return b.Token, res.StatusCode
	}
	call := func(method, path, tok string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	if _, code := login("nobody"); code != http.StatusNotFound {
		t.Errorf("an unknown persona must be refused, got %d", code)
	}
	dana, code := login("dana")
	if code != 200 || dana == "" {
		t.Fatalf("login as dana: %d", code)
	}
	if c, body := call("GET", "/v1/requests", dana); c != 200 || !strings.Contains(body, "acme.orders.events") {
		t.Errorf("dana should see her team's seeded requests: %d %.200s", c, body)
	}
	gia, _ := login("gia")
	if c, body := call("GET", "/v1/requests", gia); c != 200 || strings.Contains(body, "acme") {
		t.Errorf("another team must see none of acme's requests: %d %.200s", c, body)
	}
	pat, _ := login("pat")
	// req-0003 is dana's own waiting dev request: she may not decide it, an approver may.
	if c, _ := call("POST", "/v1/requests/req-0003/approve", dana); c != http.StatusForbidden {
		t.Errorf("a developer approving: want 403, got %d", c)
	}
	if c, _ := call("POST", "/v1/requests/req-0003/approve", pat); c != 200 {
		t.Errorf("an approver approving a dev request: want 200, got %d", c)
	}
	// The seeded story: the production topic is fully approved, the agent's proposal still waits for a person.
	if c, body := call("GET", "/v1/requests/req-0001", pat); c != 200 || !strings.Contains(body, `"status":"approved"`) {
		t.Errorf("seeded production topic should be approved: %d %.300s", c, body)
	}
	if c, body := call("GET", "/v1/requests/req-0005", pat); c != 200 || !strings.Contains(body, "pending_approval") || !strings.Contains(body, "orders-agent") {
		t.Errorf("the agent's proposal should be waiting for a person: %d %.300s", c, body)
	}
}

func TestSigningInIsRateLimitedForEveryoneTogether(t *testing.T) {
	v, _ := NewIssuer("infrapilot", "infrapilot-api")
	h := Handler(v)
	limited := false
	for i := 0; i < 60 && !limited; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/demo/login", strings.NewReader(`{"persona":"dana"}`)))
		limited = rec.Code == http.StatusTooManyRequests
	}
	if !limited {
		t.Error("a public sandbox must not let one visitor mint tokens without limit")
	}
}

func TestTheEmbeddedCapacityFileIsTheExampleFile(t *testing.T) {
	want, err := os.ReadFile("../../deploy/examples/limits.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(limitsJSON) {
		t.Error("internal/demo/limits.json must equal deploy/examples/limits.json; copy it over")
	}
	if _, err := Limits(); err != nil {
		t.Error(err)
	}
}
