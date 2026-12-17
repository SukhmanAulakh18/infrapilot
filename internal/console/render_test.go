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
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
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
	// req-0001 is fully approved; req-0002 is still waiting
	for _, a := range []string{"pat", "paul"} {
		if _, err := svc.Approve(t.Context(), rbac.Principal{Subject: a, Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}, "req-0001"); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.ViewSource().(service.ViewSource).Record(t.Context(), []reconciler.Observation{{ID: "req-0001", State: reconciler.DriftedState,
		Diffs: []string{"retention: approved 7 days, live 30 days"}}}, true); err != nil {
		t.Fatal(err)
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
	danaFix := fetch(auth.Claims{Sub: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme", Envs: rbac.AllEnvs}, "/v1/me", "/v1/requests", "/v1/quota", "/v1/backend")
	detailFix := fetch(auth.Claims{Sub: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme", Envs: rbac.AllEnvs}, "/v1/me", "/v1/requests", "/v1/quota", "/v1/requests/req-0001", "/v1/requests/req-0002")
	patFix := fetch(auth.Claims{Sub: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}, "/v1/me", "/v1/requests", "/v1/requests/req-0001", "/v1/requests/req-0002")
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
	// Retiring is offered to the team on an approved resource only: not on one still waiting, and
	// not to an approver, who is not on that team.
	if text, _ = run(detailFix, "requests?id=req-0001"); !strings.Contains(text, "Retire this resource") {
		t.Errorf("the team should be offered Retire on an approved resource:\n%s", text)
	}
	if text, _ = run(detailFix, "requests?id=req-0002"); strings.Contains(text, "Retire this resource") {
		t.Errorf("a request that is still waiting cannot be retired:\n%s", text)
	}
	if text, _ = run(patFix, "requests?id=req-0001"); strings.Contains(text, "Retire this resource") {
		t.Errorf("an approver is not on the team and is not offered Retire:\n%s", text)
	}
	// The live view: what was approved set against what the reconciler found there, trouble counted.
	text, nav := run(danaFix, "live")
	for _, want := range []string{"On the platforms", "acme.orders.events", "Kafka topic", "Drifted", "retention: approved 7 days, live 30 days", "Open to repair", "1need a person", "Anything created on the platform by hand"} {
		if !strings.Contains(text, want) {
			t.Errorf("live page lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(nav, "On the platforms") {
		t.Errorf("the live view must be in the navigation: %q", nav)
	}
	text, _ = run(danaFix, "help")
	for _, want := range []string{"What “applied” means", "your team can ask for a password for it", "Kafka and Elasticsearch credentials are not created yet"} {
		if !strings.Contains(text, want) {
			t.Errorf("help page lacks %q:\n%s", want, text)
		}
	}
	// The tour offers each person only what their role can do, and prints no stray "null".
	text, nav = run(danaFix, "tour")
	for _, want := range []string{"Take the tour", "Check a request before you send it", "Try a Redis sample", "Try a Kubernetes sample", "Follow a request"} {
		if !strings.Contains(text, want) {
			t.Errorf("developer tour lacks %q:\n%s", want, text)
		}
	}
	for _, not := range []string{"Watch the platform", "Check the record", "Decide"} {
		if strings.Contains(text, not) {
			t.Errorf("a developer's tour must not offer %q:\n%s", not, text)
		}
	}
	if !strings.Contains(nav, "Take the tour") {
		t.Errorf("the tour must be in the navigation: %q", nav)
	}
	text, _ = run(olgaFix, "tour")
	if !strings.Contains(text, "Watch the platform") || strings.Contains(text, "Try a Redis sample") || strings.Contains(text, "Try a Kubernetes sample") {
		t.Errorf("an operator's tour:\n%s", text)
	}
	text, nav = run(olgaFix, "ops")
	if !strings.Contains(nav, "Operations") {
		t.Errorf("an operator must see the Operations link: %q", nav)
	}
	for _, want := range []string{"1waiting for approval", "1approved, open", "85%watermark", "Shared pools", "GB (", "example numbers, not measurements"} {
		if !strings.Contains(text, want) {
			t.Errorf("ops page lacks %q:\n%s", want, text)
		}
	}

	// The assistant keeps its conversation in page memory. It must survive leaving the tab,
	// and it must be gone when someone else signs in on the same tab.
	asst := map[string]json.RawMessage{}
	for k, v := range danaFix {
		asst[k] = v
	}
	var me map[string]any
	_ = json.Unmarshal(danaFix["/v1/me"], &me)
	me["assistant"] = true
	asst["/v1/me"], _ = json.Marshal(me)
	asst["/v1/assistant"] = json.RawMessage(`{"text":"Here is a draft for you.","proposals":[{"spec":{"type":"redis_namespace","tenant":"acme","env":"dev","name":"acme:cache"},"plan":{"decision":{"allowed":true},"required_approvals":1}}]}`)
	// Access to a Redis namespace is offered to a person on the team, on an approved Redis request only.
	redisFix := map[string]json.RawMessage{}
	for k, v := range detailFix {
		redisFix[k] = v
	}
	var rq map[string]any
	_ = json.Unmarshal(detailFix["/v1/requests/req-0001"], &rq)
	rq["spec"].(map[string]any)["type"], rq["spec"].(map[string]any)["name"] = "redis_namespace", "acme:sessions"
	redisFix["/v1/requests/req-0001"], _ = json.Marshal(rq)
	var list []map[string]any
	_ = json.Unmarshal(detailFix["/v1/requests"], &list)
	for _, it := range list {
		if it["id"] == "req-0001" {
			it["spec"].(map[string]any)["type"], it["spec"].(map[string]any)["name"] = "redis_namespace", "acme:sessions"
		}
	}
	redisFix["/v1/requests"], _ = json.Marshal(list)
	redisFix["/v1/requests/req-0001/access"] = json.RawMessage(`{"state":"none","username":"ph-req-0001","key_pattern":"acme:sessions*"}`)
	if text, _ = run(redisFix, "requests?id=req-0001"); !strings.Contains(text, "Connect to this namespace") {
		t.Errorf("the team should be offered a password for an approved Redis namespace:\n%s", text)
	}
	if text, _ = run(detailFix, "requests?id=req-0001"); strings.Contains(text, "Connect to this namespace") {
		t.Errorf("a Kafka topic has no password to issue:\n%s", text)
	}
	if text, _ = run(patFix, "requests?id=req-0001"); strings.Contains(text, "Connect to this namespace") {
		t.Errorf("an approver is not on the team and is offered no password:\n%s", text)
	}

	// "What to do first" is offered only when the assistant is on and something needs a person.
	if plain, _ := run(danaFix, "live"); strings.Contains(plain, "What to do first") {
		t.Errorf("without an assistant the live page must not offer triage")
	}
	liveText, _ := run(asst, "live")
	for _, want := range []string{"What to do first", "Ask the assistant what to do first", "It does not change anything"} {
		if !strings.Contains(liveText, want) {
			t.Errorf("with the assistant on and a drifted resource the live page lacks %q:\n%s", want, liveText)
		}
	}
	f := filepath.Join(t.TempDir(), "fix.json")
	b, _ := json.Marshal(asst)
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "testdata/render.js", f, "assistant-signout").CombinedOutput()
	if err != nil {
		t.Fatalf("assistant scenario: %v\n%s", err, out)
	}
	var sc struct{ Text, Mid, Back, Nav string }
	if err := json.Unmarshal(out, &sc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"SECRET-QUESTION-FROM-DANA", "Here is a draft for you.", "Passes policy. 1 human approval(s) needed."} {
		if !strings.Contains(sc.Mid, want) {
			t.Errorf("right after asking, the page lacks %q:\n%s", want, sc.Mid)
		}
		if !strings.Contains(sc.Back, want) {
			t.Errorf("after leaving the tab and coming back, the page lost %q:\n%s", want, sc.Back)
		}
	}
	for _, leaked := range []string{"SECRET-QUESTION-FROM-DANA", "Here is a draft for you.", "Passes policy"} {
		if strings.Contains(sc.Text, leaked) {
			t.Errorf("the next person to sign in sees the previous conversation (%q):\n%s", leaked, sc.Text)
		}
	}
	if !strings.Contains(sc.Text, "What do you need?") {
		t.Errorf("the assistant page did not render after signing in again:\n%s", sc.Text)
	}
}
