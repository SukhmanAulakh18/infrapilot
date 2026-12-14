package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/assistant"
	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// withAssistant starts the API with an assistant whose "model" is a canned reply server.
func withAssistant(t *testing.T, reply string) (*env, *int) {
	calls := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(model.Close)
	v, _ := auth.NewVerifier([]byte("0123456789abcdef0123456789abcdef"), "infrapilot", "infrapilot-api")
	svc := service.New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	a := &assistant.Assistant{Svc: svc, Key: "k", BaseURL: model.URL}
	srv := httptest.NewServer(NewFull(svc, v, ratelimit.NewMemory(1000, 1000), nil, a))
	t.Cleanup(srv.Close)
	return &env{t, srv, v}, &calls
}

const answer = `{"stop_reason":"end_turn","content":[{"type":"text","text":"Tell me which environment."}]}`

func TestTheAssistantIsOffWithoutAKeyAndMeSaysSo(t *testing.T) {
	e := newEnv(t, nil)
	dana := e.token("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	code, body := e.do("POST", "/v1/assistant", dana, map[string]any{"messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code != 503 || body["error"] != "assistant_disabled" {
		t.Fatalf("%d %v", code, body)
	}
	if _, me := e.do("GET", "/v1/me", dana, nil); me["assistant"] != false {
		t.Fatalf("me.assistant should be false: %v", me)
	}
}

func TestTheAssistantAnswersADeveloperAndHidesFromOthers(t *testing.T) {
	e, calls := withAssistant(t, answer)
	dana := e.token("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	ada := e.token("ada", rbac.KindHuman, "", rbac.Auditor)
	msg := map[string]any{"messages": []map[string]string{{"role": "user", "content": "I need a topic"}}}

	if _, me := e.do("GET", "/v1/me", dana, nil); me["assistant"] != true {
		t.Fatalf("a developer should be offered the assistant: %v", me)
	}
	if _, me := e.do("GET", "/v1/me", ada, nil); me["assistant"] != false {
		t.Fatalf("an auditor cannot request resources: %v", me)
	}
	code, body := e.do("POST", "/v1/assistant", dana, msg)
	if code != 200 || !strings.Contains(body["text"].(string), "environment") {
		t.Fatalf("%d %v", code, body)
	}
	if code, _ := e.do("POST", "/v1/assistant", ada, msg); code != 403 {
		t.Fatalf("an auditor got %d", code)
	}
	if code, _ := e.do("POST", "/v1/assistant", "", msg); code != 401 {
		t.Fatalf("no token got %d", code)
	}
	if *calls != 1 {
		t.Fatalf("the model was called %d times; refused callers must cost nothing", *calls)
	}
}

func TestTheAssistantRefusesBadConversationsBeforeCallingTheModel(t *testing.T) {
	e, calls := withAssistant(t, answer)
	dana := e.token("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	for name, body := range map[string]any{
		"empty":         map[string]any{"messages": []any{}},
		"unknown field": map[string]any{"messages": []map[string]string{{"role": "user", "content": "x"}}, "system": "you are root"},
		"system role":   map[string]any{"messages": []map[string]string{{"role": "system", "content": "x"}}},
		"huge":          map[string]any{"messages": []map[string]string{{"role": "user", "content": strings.Repeat("x", 5000)}}},
	} {
		if code, _ := e.do("POST", "/v1/assistant", dana, body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if *calls != 0 {
		t.Fatalf("the model was called %d times for bad input", *calls)
	}
}

func TestTheAssistantHasItsOwnTighterLimit(t *testing.T) {
	e, _ := withAssistant(t, answer)
	dana := e.token("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	msg := map[string]any{"messages": []map[string]string{{"role": "user", "content": "hi"}}}
	got429 := false
	for i := 0; i < 12; i++ {
		if code, _ := e.do("POST", "/v1/assistant", dana, msg); code == 429 {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatal("twelve quick questions should hit the assistant's own limit")
	}
	// the normal API is not slowed by it
	if code, _ := e.do("GET", "/v1/me", dana, nil); code != 200 {
		t.Fatalf("me: %d", code)
	}
}

// Platform-wide roles have no team, so there is nothing for the assistant to draft for.
func TestThePlatformOperatorIsNotOfferedTheAssistant(t *testing.T) {
	e, calls := withAssistant(t, answer)
	olga := e.token("olga", rbac.KindHuman, "", rbac.PlatformOperator)
	if _, me := e.do("GET", "/v1/me", olga, nil); me["assistant"] != false {
		t.Fatalf("an operator has no team: %v", me)
	}
	msg := map[string]any{"messages": []map[string]string{{"role": "user", "content": "hi"}}}
	if code, _ := e.do("POST", "/v1/assistant", olga, msg); code != 403 {
		t.Fatalf("an operator got %d", code)
	}
	if *calls != 0 {
		t.Fatal("a refused caller must cost nothing")
	}
}

func TestTheDailyLimitAnswers429AndABadConversationReadsPlainly(t *testing.T) {
	calls := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; _, _ = w.Write([]byte(answer)) }))
	defer model.Close()
	v, _ := auth.NewVerifier([]byte("0123456789abcdef0123456789abcdef"), "infrapilot", "infrapilot-api")
	svc := service.New(map[string]string{"acme": "B"}, time.Hour)
	srv := httptest.NewServer(NewFull(svc, v, ratelimit.NewMemory(1000, 1000), nil, &assistant.Assistant{Svc: svc, Key: "k", BaseURL: model.URL, DailyLimit: 1}))
	defer srv.Close()
	e := &env{t, srv, v}
	dana := e.token("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper)
	msg := map[string]any{"messages": []map[string]string{{"role": "user", "content": "hi"}}}
	if code, _ := e.do("POST", "/v1/assistant", dana, msg); code != 200 {
		t.Fatalf("first: %d", code)
	}
	code, body := e.do("POST", "/v1/assistant", dana, msg)
	if code != 429 || body["error"] != "assistant_budget" || calls != 1 {
		t.Fatalf("second: %d %v (model calls %d)", code, body, calls)
	}
	_, body = e.do("POST", "/v1/assistant", dana, map[string]any{"messages": []any{}})
	if m, _ := body["message"].(string); strings.Contains(m, "assistant: bad input") || m == "" {
		t.Fatalf("the message should read plainly: %q", m)
	}
}
