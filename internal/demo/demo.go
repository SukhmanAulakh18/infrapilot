// Package demo is a sandbox mode for showing InfraPilot to someone who has no
// token: the server makes its own throwaway signing key, fills an in-memory store
// with sample requests, and lets a visitor sign in as one of a few made-up people.
//
// It exists so the real rules (RBAC, two approvers in production, quotas, the
// audit log) can be tried in a browser with no set-up. It is safe to expose only
// because it refuses to start next to real data or real keys, and because it
// never reaches a Kafka, Elasticsearch or Redis: approved requests stay approved.
package demo

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

//go:embed limits.json
var limitsJSON []byte

// Limits is the example capacity file, so the sandbox shows real-looking pool
// fullness and cost. A test keeps it identical to deploy/examples/limits.json.
func Limits() (limits.Config, error) { return limits.Parse(limitsJSON) }

// Enabled reports whether DEMO_MODE asks for the sandbox.
func Enabled(getenv func(string) string) bool { return getenv("DEMO_MODE") == "1" }

// Guard refuses to run the sandbox next to anything real. A public demo that
// could mint tokens for a real database or accept a real key would be a hole.
func Guard(getenv func(string) string) error {
	for _, k := range []string{"DATABASE_URL", "REDIS_ADDR", "INFRAPILOT_PUBLIC_KEY", "INFRAPILOT_JWKS", "INFRAPILOT_SECRET", "INFRAPILOT_OIDC_JWKS", "INFRAPILOT_PRIVATE_KEY"} {
		if getenv(k) != "" {
			return errors.New("DEMO_MODE=1 is a sandbox and will not start while " + k + " is set; unset it, or unset DEMO_MODE")
		}
	}
	return nil
}

// Persona is one made-up person a visitor can sign in as.
type Persona struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Role   string      `json:"role"`
	Blurb  string      `json:"blurb"`
	Try    string      `json:"try"`
	roles  []rbac.Role `json:"-"`
	tenant string
	kind   rbac.Kind
}

// Personas lists them in the order a first visit should meet them.
func Personas() []Persona {
	return []Persona{
		{ID: "dana", Name: "Dana", Role: "Developer, team acme", Blurb: "Asks for Kafka, Elasticsearch, Redis and Kubernetes for her team.", Try: "Check a request, submit it, then watch it wait for approval. On an approved one, open Retire this resource.",
			roles: []rbac.Role{rbac.TenantDeveloper}, tenant: "acme", kind: rbac.KindHuman},
		{ID: "pat", Name: "Pat", Role: "Approver", Blurb: "Decides requests. Production needs two different people.", Try: "Open the waiting request, read its brief, approve it. Then switch to Paul.",
			roles: []rbac.Role{rbac.PlatformApprover}, kind: rbac.KindHuman},
		{ID: "paul", Name: "Paul", Role: "Second approver", Blurb: "The second person production needs.", Try: "Approve what Pat approved and see it become approved.",
			roles: []rbac.Role{rbac.PlatformApprover}, kind: rbac.KindHuman},
		{ID: "olga", Name: "Olga", Role: "Platform operator", Blurb: "Watches queue health and how full each shared pool is.", Try: "Open Operations.",
			roles: []rbac.Role{rbac.PlatformOperator}, kind: rbac.KindHuman},
		{ID: "ada", Name: "Ada", Role: "Auditor", Blurb: "Reads the audit log and proves nobody changed it.", Try: "Open Audit and verify the chain.",
			roles: []rbac.Role{rbac.Auditor}, kind: rbac.KindHuman},
		{ID: "gia", Name: "Gia", Role: "Developer, team globex", Blurb: "A different team, to show one team cannot see another's work.", Try: "Notice she sees none of acme's requests.",
			roles: []rbac.Role{rbac.TenantDeveloper}, tenant: "globex", kind: rbac.KindHuman},
	}
}

func (p Persona) principal() rbac.Principal {
	return rbac.Principal{Subject: p.ID, Kind: p.kind, Roles: p.roles, TenantID: p.tenant, Envs: []rbac.Env{rbac.EnvDev, rbac.EnvProd}}
}

// NewIssuer makes a verifier with a throwaway key that lives only in this process.
func NewIssuer(iss, aud string) (*auth.Verifier, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return auth.NewEdIssuer(priv, iss, aud)
}

const tokenTTL = 2 * time.Hour

// Handler serves GET /demo/personas and POST /demo/login.
func Handler(v *auth.Verifier) http.Handler {
	lim := ratelimit.NewMemory(2, 30) // a sandbox needs no more sign-ins than this, from everyone together
	byID := map[string]Persona{}
	for _, p := range Personas() {
		byID[p.ID] = p
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /demo/personas", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(Personas())
	})
	mux.HandleFunc("POST /demo/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if ok, _ := lim.Allow(r.Context(), "demo-login", 1); !ok {
			http.Error(w, `{"error":"rate_limited"}`, http.StatusTooManyRequests)
			return
		}
		var in struct {
			Persona string `json:"persona"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
			http.Error(w, `{"error":"bad_request"}`, http.StatusBadRequest)
			return
		}
		p, ok := byID[in.Persona]
		if !ok {
			http.Error(w, `{"error":"unknown_persona"}`, http.StatusNotFound)
			return
		}
		pr := p.principal()
		tok, err := v.Issue(auth.Claims{Sub: pr.Subject, Kind: pr.Kind, Roles: pr.Roles, Tenant: pr.TenantID, Envs: pr.Envs}, tokenTTL)
		if err != nil {
			http.Error(w, `{"error":"internal"}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": tok, "expires_in": int(tokenTTL.Seconds())})
	})
	return mux
}

// Seed fills the store with a story: a production topic with both approvals, an
// approved index, two Kubernetes namespaces and a Redis namespace waiting for a second approver, a large
// production Redis request that earns "look twice" flags, one an AI agent
// proposed, and one that was declined.
func Seed(ctx context.Context, svc *service.Service) error {
	P := map[string]rbac.Principal{}
	for _, p := range Personas() {
		P[p.ID] = p.principal()
	}
	agent := rbac.Principal{Subject: "orders-agent", Kind: rbac.KindAgent, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme", Envs: []rbac.Env{rbac.EnvDev, rbac.EnvProd}}
	submit := func(who rbac.Principal, spec policy.Request) (string, error) {
		r, err := svc.Submit(ctx, who, spec)
		if err != nil {
			msg := err.Error()
			var pe *service.PolicyError
			if errors.As(err, &pe) {
				for _, v := range pe.Decision.Violations {
					msg += " [" + v.Code + "]"
				}
			}
			return "", errors.New(spec.Name + ": " + msg)
		}
		return r.ID, nil
	}
	topic, err := submit(P["dana"], policy.Request{Type: "kafka_topic", Tenant: "acme", Env: "prod", Name: "acme.orders.events", Partitions: 12, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete", ExpectedMBps: 0.05})
	if err != nil {
		return err
	}
	index, err := submit(P["dana"], policy.Request{Type: "es_index", Tenant: "acme", Env: "dev", Name: "acme-audit", ShardSizeGB: 30, Replicas: 1, ILMPolicy: "audit-90d", ExpectedStorageGB: 100, AccessRoles: []string{"acme-*"}})
	if err != nil {
		return err
	}
	if _, err = submit(P["dana"], policy.Request{Type: "redis_namespace", Tenant: "acme", Env: "dev", Name: "acme:sessions", MaxMemoryGB: 2, EvictionPolicy: "allkeys-lru", Commands: []string{"+get", "+set"}}); err != nil {
		return err
	}
	if _, err = submit(P["dana"], policy.Request{Type: "redis_namespace", Tenant: "acme", Env: "prod", Name: "acme:cache", MaxMemoryGB: 6, EvictionPolicy: "allkeys-lru", Commands: []string{"+get", "+set"}}); err != nil {
		return err
	}
	if _, err = submit(agent, policy.Request{Type: "kafka_topic", Tenant: "acme", Env: "dev", Name: "acme.clicks.raw", Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 3, CleanupPolicy: "delete", ExpectedMBps: 0.02}); err != nil {
		return err
	}
	nope, err := submit(P["dana"], policy.Request{Type: "es_index", Tenant: "acme", Env: "dev", Name: "acme-scratch", ShardSizeGB: 30, Replicas: 1, ILMPolicy: "audit-90d", ExpectedStorageGB: 50, AccessRoles: []string{"acme-*"}})
	if err != nil {
		return err
	}
	for _, k := range []policy.Request{
		{Type: "k8s_namespace", Tenant: "acme", Env: "dev", Name: "acme-sandbox", CPUCores: 2, MemoryGB: 4, MaxPods: 20},
		{Type: "k8s_namespace", Tenant: "acme", Env: "dev", Name: "acme-batch", CPUCores: 1, MemoryGB: 2, MaxPods: 10},
	} {
		if _, err = submit(P["dana"], k); err != nil {
			return err
		}
	}
	for _, step := range []struct{ who, id string }{{"pat", topic}, {"paul", topic}, {"pat", index}} {
		if _, err := svc.Approve(ctx, P[step.who], step.id); err != nil {
			return err
		}
	}
	_, err = svc.Decline(ctx, P["pat"], nope, "Not needed: use acme-audit, it already covers this")
	return err
}
