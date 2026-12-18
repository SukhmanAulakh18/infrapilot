package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func (e *env) raw(method, path, tok string) (int, []byte) {
	req, _ := http.NewRequest(method, e.srv.URL+path, nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestListAndMeRequireAuthentication(t *testing.T) {
	e := newEnv(t, nil)
	for _, p := range []string{"/v1/me", "/v1/requests"} {
		if code, _ := e.raw("GET", p, ""); code != 401 {
			t.Errorf("%s without a token: %d", p, code)
		}
		if code, _ := e.raw("GET", p, "not-a-token"); code != 401 {
			t.Errorf("%s with a bad token: %d", p, code)
		}
	}
}

// The console lists what the caller may read. A tenant must never see another
// tenant's requests, and an empty list is [] (not null) so a UI can iterate it.
func TestListIsTenantScopedAndNeverNull(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	globex := e.token("dev-globex", rbac.KindHuman, "globex", rbac.TenantDeveloper)

	code, b := e.raw("GET", "/v1/requests", acme)
	if code != 200 || string(b) != "[]\n" {
		t.Fatalf("empty list: %d %q", code, b)
	}
	if code, _ := e.do("POST", "/v1/requests", acme, topic(3)); code != 201 {
		t.Fatalf("submit: %d", code)
	}
	var mine, theirs []map[string]any
	_, b = e.raw("GET", "/v1/requests", acme)
	_ = json.Unmarshal(b, &mine)
	_, b = e.raw("GET", "/v1/requests", globex)
	_ = json.Unmarshal(b, &theirs)
	if len(mine) != 1 || len(theirs) != 0 {
		t.Fatalf("tenant isolation: acme sees %d, globex sees %d", len(mine), len(theirs))
	}
}

func TestMeReportsIdentityAndCapabilities(t *testing.T) {
	e := newEnv(t, nil)
	var got struct {
		Subject      string   `json:"subject"`
		Kind         string   `json:"kind"`
		Roles        []string `json:"roles"`
		Tenant       string   `json:"tenant"`
		CanReadAudit bool     `json:"can_read_audit"`
		CanRevoke    bool     `json:"can_revoke_tokens"`
	}
	read := func(tok string) {
		got = struct {
			Subject      string   `json:"subject"`
			Kind         string   `json:"kind"`
			Roles        []string `json:"roles"`
			Tenant       string   `json:"tenant"`
			CanReadAudit bool     `json:"can_read_audit"`
			CanRevoke    bool     `json:"can_revoke_tokens"`
		}{}
		code, b := e.raw("GET", "/v1/me", tok)
		if code != 200 || json.Unmarshal(b, &got) != nil {
			t.Fatalf("me: %d %s", code, b)
		}
	}
	read(e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper))
	if got.Subject != "dev-acme" || got.Tenant != "acme" || got.CanReadAudit || got.CanRevoke {
		t.Fatalf("developer: %+v", got)
	}
	read(e.token("aud", rbac.KindHuman, "", rbac.Auditor))
	if !got.CanReadAudit || got.CanRevoke {
		t.Fatalf("auditor: %+v", got)
	}
	read(e.token("root", rbac.KindHuman, "", rbac.Admin))
	if !got.CanRevoke {
		t.Fatalf("admin: %+v", got)
	}
}

// The console draws exactly what the server derives, so each read path must carry it.
func TestFlowIsServedOnPlanListAndStatus(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	stateOf := func(flow any, id string) string {
		for _, s := range flow.([]any) {
			m := s.(map[string]any)
			if m["id"] == id {
				return m["state"].(string)
			}
		}
		return "missing"
	}
	code, plan := e.do("POST", "/v1/plan", acme, topic(3))
	if code != 200 || stateOf(plan["flow"], "policy") != "done" || stateOf(plan["flow"], "approvals") != "current" {
		t.Fatalf("plan flow: %d %v", code, plan["flow"])
	}
	_, bad := e.do("POST", "/v1/plan", acme, topic(2)) // RF 2 violates policy
	if stateOf(bad["flow"], "policy") != "blocked" || stateOf(bad["flow"], "quota") != "todo" {
		t.Fatalf("a policy failure must block policy and leave later checks unreached: %v", bad["flow"])
	}
	code, req := e.do("POST", "/v1/requests", acme, topic(3))
	if code != 201 {
		t.Fatalf("submit: %d", code)
	}
	id := req["id"].(string)
	_, st := e.do("GET", "/v1/requests/"+id, acme, nil)
	if stateOf(st["flow"], "approvals") != "current" || st["id"] != id {
		t.Fatalf("status flow (and the request fields must stay flat): %v", st)
	}
	_, b := e.raw("GET", "/v1/requests", acme)
	var list []map[string]any
	_ = json.Unmarshal(b, &list)
	if len(list) != 1 || stateOf(list[0]["flow"], "reconciler") != "todo" {
		t.Fatalf("list flow: %v", list)
	}
}

func TestListLimitIsValidatedAndTruncationIsReported(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	for i := 0; i < 3; i++ {
		if code, _ := e.do("POST", "/v1/requests", acme, topic(3)); code != 201 {
			t.Fatalf("submit: %d", code)
		}
	}
	for _, bad := range []string{"0", "-1", "abc", "1001"} {
		if code, _ := e.raw("GET", "/v1/requests?limit="+bad, acme); code != 400 {
			t.Errorf("limit=%s: %d, want 400", bad, code)
		}
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/v1/requests?limit=2", nil)
	req.Header.Set("Authorization", "Bearer "+acme)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got []map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&got)
	if len(got) != 2 || resp.Header.Get("X-Truncated") != "true" {
		t.Fatalf("limit=2 of 3: %d rows, X-Truncated=%q", len(got), resp.Header.Get("X-Truncated"))
	}
	if got[0]["id"].(string) < got[1]["id"].(string) {
		t.Fatal("must be newest first")
	}
}

// Polling must not grow the audit log.
func TestPollingTheListDoesNotAudit(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	aud := e.token("audrey", rbac.KindHuman, "", rbac.Auditor)
	count := func() int {
		code, b := e.raw("GET", "/v1/audit", aud)
		if code != 200 {
			t.Fatalf("audit: %d %s", code, b)
		}
		var es []any
		_ = json.Unmarshal(b, &es)
		return len(es)
	}
	count() // reading the audit log is itself audited, so measure that step first
	before := count()
	for i := 0; i < 3; i++ {
		if code, _ := e.raw("GET", "/v1/requests", acme); code != 200 {
			t.Fatal("list failed")
		}
	}
	// one audit read adds exactly one entry; anything more came from the polls
	if after := count(); after != before+1 {
		t.Fatalf("3 polls added %d audit entries", after-before-1)
	}
}

func TestAuditReadIsBoundedAndValidated(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	aud := e.token("audrey", rbac.KindHuman, "", rbac.Auditor)
	for i := 0; i < 4; i++ { // each submit writes an audit entry
		e.do("POST", "/v1/requests", acme, topic(3))
	}
	for _, bad := range []string{"0", "-5", "x", "1001"} {
		if code, _ := e.raw("GET", "/v1/audit?limit="+bad, aud); code != 400 {
			t.Errorf("audit limit=%s: %d, want 400", bad, code)
		}
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/v1/audit?limit=2", nil)
	req.Header.Set("Authorization", "Bearer "+aud)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var es []map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&es)
	if len(es) != 2 || resp.Header.Get("X-Truncated") != "true" {
		t.Fatalf("limit=2: %d entries, X-Truncated=%q", len(es), resp.Header.Get("X-Truncated"))
	}
	if es[0]["id"].(float64) >= es[1]["id"].(float64) {
		t.Fatal("entries must stay oldest first")
	}
}

func TestHistoryEndpointAndRequestIDs(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	globex := e.token("dev-globex", rbac.KindHuman, "globex", rbac.TenantDeveloper)
	code, body := e.do("POST", "/v1/requests", acme, topic(3))
	if code != 201 {
		t.Fatalf("submit: %d %v", code, body)
	}
	id := body["id"].(string)
	c, b := e.raw("GET", "/v1/requests/"+id+"/history", acme)
	var h []map[string]any
	_ = json.Unmarshal(b, &h)
	if c != 200 || len(h) != 1 || h[0]["action"] != "submit" || h[0]["actor"] != "dev-acme" {
		t.Fatalf("history: %d %s", c, b)
	}
	if c, _ := e.raw("GET", "/v1/requests/"+id+"/history", globex); c != 404 {
		t.Fatalf("another tenant: %d, want 404", c)
	}
	if c, _ := e.raw("GET", "/v1/requests/"+id+"/history", ""); c != 401 {
		t.Fatalf("no token: %d", c)
	}
}

func TestAccessLogKeepsGoodIDsReplacesBadOnesAndLogsNoSecrets(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	h := AccessLog(log, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	do := func(id string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/me?token=sekrit", nil)
		req.Header.Set("Authorization", "Bearer sekrit-token")
		if id != "" {
			req.Header.Set("X-Request-Id", id)
		}
		h.ServeHTTP(rr, req)
		return rr
	}
	if got := do("trace-123").Header().Get("X-Request-Id"); got != "trace-123" {
		t.Errorf("good id replaced: %q", got)
	}
	for _, bad := range []string{"", "has space", "line\nbreak", strings.Repeat("a", 65)} {
		if got := do(bad).Header().Get("X-Request-Id"); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(got) {
			t.Errorf("bad id %q gave %q", bad, got)
		}
	}
	if out := buf.String(); strings.Contains(out, "sekrit") || !strings.Contains(out, `"status":204`) || !strings.Contains(out, `"id":"trace-123"`) {
		t.Errorf("log line: %s", out)
	}
}

func TestQuotaEndpointShowsTheTeamsOwnUsage(t *testing.T) {
	e := newEnv(t, nil)
	acme := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	spec := topic(3)
	spec["expected_mbps"] = 0.5
	if code, body := e.do("POST", "/v1/requests", acme, spec); code != 201 {
		t.Fatalf("submit: %d %v", code, body)
	}
	c, b := e.raw("GET", "/v1/quota", acme)
	var q []map[string]any
	_ = json.Unmarshal(b, &q)
	if c != 200 || len(q) != 4 || q[0]["resource"] != "kafka_gb" || q[0]["used_gb"].(float64) <= 0 {
		t.Fatalf("quota: %d %s", c, b)
	}
	if c, _ := e.raw("GET", "/v1/quota", ""); c != 401 {
		t.Fatalf("no token: %d", c)
	}
}

func TestReadyzCanBeReadFromAnotherSite(t *testing.T) {
	e := newEnv(t, nil)
	resp, err := http.Get(e.srv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("the project page reads /readyz from another origin; Access-Control-Allow-Origin = %q", got)
	}
}

func TestReadyzAndOpsEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if c, _ := e.raw("GET", "/readyz", ""); c != 200 {
		t.Fatalf("readyz: %d", c)
	}
	dev := e.token("dev-acme", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	if c, _ := e.raw("GET", "/v1/ops", dev); c != 403 && c != 404 {
		t.Fatalf("a developer must not read ops: %d", c)
	}
	opTok := e.token("ops", rbac.KindHuman, "", rbac.PlatformOperator)
	c, b := e.raw("GET", "/v1/ops", opTok)
	if c != 200 || !strings.Contains(string(b), "oldest_pending_seconds") {
		t.Fatalf("ops: %d %s", c, b)
	}
	if c, _ := e.raw("GET", "/v1/ops", ""); c != 401 {
		t.Fatalf("no token: %d", c)
	}
}
