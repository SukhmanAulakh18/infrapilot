package console_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/httpapi"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// The page code is run against a fake DOM with replies captured from the real API,
// so a renamed or missing JSON field shows up as "undefined" or a missing number
// instead of passing a test that only looks for words in the source.
func TestPagesRenderTheRealAPIReplies(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	lim, err := limits.Load("../../deploy/examples/limits.json")
	if err != nil {
		t.Fatal(err)
	}
	svc := service.New(map[string]string{"acme": "B"}, time.Hour).WithLimits(lim)
	dana := rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme", Envs: rbac.AllEnvs}
	for _, name := range []string{"acme.orders.events", "acme.billing.events"} {
		if _, err := svc.Submit(t.Context(), dana, policy.Request{Type: policy.Kafka, Tenant: "acme", Env: policy.Prod, Name: name,
			Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete", ExpectedMBps: 0.1}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := auth.NewVerifier([]byte("0123456789abcdef0123456789abcdef"), "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(httpapi.New(svc, v, ratelimit.NewMemory(1000, 1000)))
	defer srv.Close()

	fetch := func(who auth.Claims, paths ...string) map[string]json.RawMessage {
		tok, err := v.Issue(who, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]json.RawMessage{}
		for _, p := range paths {
			req, _ := http.NewRequest("GET", srv.URL+p, nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != 200 {
				t.Fatalf("%s: %d %s", p, res.StatusCode, b)
			}
			out[p] = b
		}
		return out
	}
	danaFix := fetch(auth.Claims{Sub: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme", Envs: rbac.AllEnvs}, "/v1/me", "/v1/requests", "/v1/quota")
	olgaFix := fetch(auth.Claims{Sub: "olga", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformOperator}, Envs: rbac.AllEnvs}, "/v1/me", "/v1/requests", "/v1/ops")

	run := func(fix map[string]json.RawMessage, page string) (string, string) {
		f := filepath.Join(t.TempDir(), "fix.json")
		b, _ := json.Marshal(fix)
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(node, "testdata/render.js", f, page).CombinedOutput()
		if err != nil {
			t.Fatalf("render %s: %v\n%s", page, err, out)
		}
		var r struct{ Text, Nav string }
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatalf("%s: %v\n%s", page, err, out)
		}
		for _, bad := range []string{"undefined", "NaN", "[object", "null"} {
			if strings.Contains(r.Text, bad) {
				t.Errorf("%s page shows %q:\n%s", page, bad, r.Text)
			}
		}
		return r.Text, r.Nav
	}

	text, _ := run(danaFix, "requests")
	for _, want := range []string{"acme.orders.events", "acme.billing.events", "Kafka"} {
		if !strings.Contains(text, want) {
			t.Errorf("requests page lacks %q:\n%s", want, text)
		}
	}
	text, _ = run(danaFix, "help")
	for _, want := range []string{"What “applied” means", "only registered", "does not create credentials for any resource"} {
		if !strings.Contains(text, want) {
			t.Errorf("help page lacks %q:\n%s", want, text)
		}
	}
	text, nav := run(olgaFix, "ops")
	if !strings.Contains(nav, "Operations") {
		t.Errorf("an operator must see the Operations link: %q", nav)
	}
	for _, want := range []string{"2waiting for approval", "0approved, open", "85%watermark", "Shared pools", "GB (", "example numbers, not measurements"} {
		if !strings.Contains(text, want) {
			t.Errorf("ops page lacks %q:\n%s", want, text)
		}
	}
}
