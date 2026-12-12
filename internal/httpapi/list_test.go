package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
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
