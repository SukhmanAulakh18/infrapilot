// Package httpapi is the REST surface: bearer-JWT auth, per-identity rate
// limiting, strict JSON decoding, size limits and structured errors that
// never leak internals.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/SukhmanAulakh18/infrapilot/internal/assistant"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

const maxBody = 64 << 10 // 64 KiB

type API struct {
	svc *service.Service
	ver *auth.Verifier
	rl  ratelimit.Limiter
	rev *revoke.Cache // nil: no revocation list (tests, single-user dev)
	// asst is nil when ANTHROPIC_API_KEY is not set: the assistant is then off. Each call
	// costs money, so it has its own, tighter limit per person on top of the general one.
	asst   *assistant.Assistant
	asstRL ratelimit.Limiter
}

func New(svc *service.Service, v *auth.Verifier, rl ratelimit.Limiter) http.Handler {
	return NewWithRevocations(svc, v, rl, nil)
}

// NewWithRevocations is New plus a revocation list checked on every request.
func NewWithRevocations(svc *service.Service, v *auth.Verifier, rl ratelimit.Limiter, rev *revoke.Cache) http.Handler {
	return NewFull(svc, v, rl, rev, nil)
}

// NewFull is NewWithRevocations plus the optional assistant (nil leaves it off).
func NewFull(svc *service.Service, v *auth.Verifier, rl ratelimit.Limiter, rev *revoke.Cache, asst *assistant.Assistant) http.Handler {
	a := &API{svc: svc, ver: v, rl: rl, rev: rev, asst: asst, asstRL: ratelimit.NewMemory(0.2, 5)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		// Public and carries no data, so any site may read it: the project page uses
		// it to show whether the hosted sandbox is up.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := a.svc.Ready(ctx); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/assistant", a.authed(a.assist))
	mux.HandleFunc("POST /v1/assistant/triage", a.authed(a.triage))
	mux.HandleFunc("GET /v1/ops", a.authed(a.ops))
	mux.HandleFunc("POST /v1/plan", a.authed(a.plan))
	mux.HandleFunc("GET /v1/me", a.authed(a.me))
	mux.HandleFunc("GET /v1/quota", a.authed(a.quota))
	mux.HandleFunc("GET /v1/backend", a.authed(a.backend))
	mux.HandleFunc("GET /v1/requests", a.authed(a.list))
	mux.HandleFunc("POST /v1/requests", a.authed(a.submit))
	mux.HandleFunc("GET /v1/requests/{id}", a.authed(a.status))
	mux.HandleFunc("GET /v1/requests/{id}/history", a.authed(a.history))
	mux.HandleFunc("GET /v1/requests/{id}/brief", a.authed(a.brief))
	mux.HandleFunc("POST /v1/requests/{id}/approve", a.authed(a.approve))
	mux.HandleFunc("POST /v1/requests/{id}/decline", a.authed(a.decline))
	mux.HandleFunc("POST /v1/requests/{id}/repair", a.authed(a.repair))
	mux.HandleFunc("POST /v1/requests/{id}/adopt", a.authed(a.adopt))
	mux.HandleFunc("GET /v1/requests/{id}/access", a.authed(a.accessInfo))
	mux.HandleFunc("POST /v1/requests/{id}/access", a.authed(a.accessIssue))
	mux.HandleFunc("GET /v1/requests/{id}/retire-plan", a.authed(a.retirePlan))
	mux.HandleFunc("POST /v1/requests/{id}/retire", a.authed(a.retire))
	mux.HandleFunc("POST /v1/tokens/revoke", a.authed(a.revoke))
	mux.HandleFunc("GET /v1/audit", a.authed(a.audit))
	mux.HandleFunc("GET /v1/audit/verify", a.authed(a.auditVerify))
	return secure(mux)
}

func secure(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		h.ServeHTTP(w, r)
	})
}

type handler func(w http.ResponseWriter, r *http.Request, p rbac.Principal)

func (a *API) authed(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "missing bearer token")
			return
		}
		p, meta, err := a.ver.VerifyMeta(tok)
		// A revoked token is indistinguishable from an invalid one to the caller.
		if err != nil || (a.rev != nil && a.rev.Revoked(meta.Jti, p.Subject, meta.Iat)) {
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "invalid token")
			return
		}
		allowed, err := a.rl.Allow(r.Context(), "sub:"+p.Subject, 1)
		if err != nil { // fail closed: no limiter, no service
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "rate limiter unavailable")
			return
		}
		if !allowed {
			w.Header().Set("Retry-After", "1")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		h(w, r, p)
	}
}

// canAssist: the assistant drafts requests for the caller's own team, so the caller needs one
// and the right to request. Platform-wide roles have no team and use the New request page.
func canAssist(p rbac.Principal) bool {
	return p.TenantID != "" && rbac.Authorize(p, rbac.CreateRequest, p.TenantID, "") == nil
}

// assist answers one turn of a conversation. The model is called by the server with the
// operator's key; the browser never sees it. Nothing here creates a request: the reply may
// carry proposals, and the person submits one through the normal, audited path.
func (a *API) assist(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	if a.asst == nil {
		writeErr(w, http.StatusServiceUnavailable, "assistant_disabled", "the assistant is not set up on this server")
		return
	}
	if !canAssist(p) {
		writeErr(w, http.StatusForbidden, "forbidden", "the assistant drafts requests for a team and needs you to belong to one; use the New request page")
		return
	}
	if ok, err := a.asstRL.Allow(r.Context(), "assistant:"+p.Subject, 1); err != nil || !ok {
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusTooManyRequests, "rate_limited", "the assistant is limited to a few questions per minute; try again shortly")
		return
	}
	var in struct {
		Messages []assistant.Message `json:"messages"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := assistant.Validate(in.Messages); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", assistant.Reason(err))
		return
	}
	// A turn can take several model calls: lift the server's write deadline for this reply only.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(95 * time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	reply, err := a.asst.Chat(ctx, p, in.Messages)
	switch {
	case errors.Is(err, assistant.ErrBudget):
		w.Header().Set("Retry-After", "3600")
		writeErr(w, http.StatusTooManyRequests, "assistant_budget", "the assistant has reached its daily limit; use the New request page, or ask the platform team to raise it")
	case errors.Is(err, assistant.ErrBadInput):
		writeErr(w, http.StatusBadRequest, "bad_request", assistant.Reason(err))
	case err != nil:
		writeErr(w, http.StatusBadGateway, "assistant_unavailable", "the assistant could not reach its model service; use the New request page meanwhile")
	default:
		writeJSON(w, http.StatusOK, reply)
	}
}

// triage says what is wrong on the caller's team's platforms and what to do first. It creates
// nothing: a recommended repair is a button the person presses, as themselves.
func (a *API) triage(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	if a.asst == nil {
		writeErr(w, http.StatusServiceUnavailable, "assistant_disabled", "the assistant is not set up on this server")
		return
	}
	if !canAssist(p) {
		writeErr(w, http.StatusForbidden, "forbidden", "triage looks at a team's resources and needs you to belong to one")
		return
	}
	if ok, err := a.asstRL.Allow(r.Context(), "assistant:"+p.Subject, 1); err != nil || !ok {
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusTooManyRequests, "rate_limited", "the assistant is limited to a few questions per minute; try again shortly")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(65 * time.Second))
	out, err := a.asst.Triage(ctx, p)
	switch {
	case errors.Is(err, assistant.ErrBudget):
		w.Header().Set("Retry-After", "3600")
		writeErr(w, http.StatusTooManyRequests, "assistant_budget", "the assistant has reached its daily limit; the table above is complete without it")
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", "could not read the team's resources")
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
		} else {
			writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		}
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "bad_request", "unexpected trailing data")
		return false
	}
	return true
}

func (a *API) plan(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	var spec policy.Request
	if !decode(w, r, &spec) {
		return
	}
	pl, err := a.svc.PlanRequest(r.Context(), p, spec)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, planView{Plan: pl, Flow: service.PlanFlow(pl)})
}

func (a *API) submit(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	var spec policy.Request
	if !decode(w, r, &spec) {
		return
	}
	req, err := a.svc.Submit(r.Context(), p, spec)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

// requestView is a request plus its derived journey; the embedded fields stay flat in JSON.
type requestView struct {
	service.Request
	Flow []service.Stage `json:"flow"`
}

func viewOf(r service.Request) requestView {
	return requestView{Request: r, Flow: service.RequestFlow(r)}
}

type planView struct {
	service.Plan
	Flow []service.Stage `json:"flow"`
}

type meOut struct {
	Subject      string   `json:"subject"`
	Kind         string   `json:"kind"`
	Roles        []string `json:"roles"`
	Tenant       string   `json:"tenant,omitempty"`
	Envs         []string `json:"envs,omitempty"`
	CanReadAudit bool     `json:"can_read_audit"`
	CanViewOps   bool     `json:"can_view_ops"`
	CanRevoke    bool     `json:"can_revoke_tokens"`
	Assistant    bool     `json:"assistant"` // the assistant is configured and this person may request resources
	Summaries    bool     `json:"summaries"` // the assistant is configured and this person may ask for a written brief
}

// me describes the caller. The capability flags only hint at what a UI should
// offer: every action is still authorised by the server when it is attempted.
func (a *API) me(w http.ResponseWriter, _ *http.Request, p rbac.Principal) {
	o := meOut{Subject: p.Subject, Kind: string(p.Kind), Tenant: p.TenantID,
		CanReadAudit: rbac.Authorize(p, rbac.ReadAudit, "", "") == nil,
		CanViewOps:   rbac.Authorize(p, rbac.ViewCapacity, "", "") == nil,
		CanRevoke:    rbac.Authorize(p, rbac.RevokeTokens, "", "") == nil,
		Assistant:    a.asst != nil && canAssist(p),
		Summaries:    a.asst != nil && p.Kind == rbac.KindHuman}
	for _, r := range p.Roles {
		o.Roles = append(o.Roles, string(r))
	}
	for _, e := range p.Envs {
		o.Envs = append(o.Envs, string(e))
	}
	writeJSON(w, http.StatusOK, o)
}

const (
	defaultListLimit = 200
	maxListLimit     = 1000
)

// limitParam reads ?limit= (default 200, 1 to 1000) or answers 400.
func limitParam(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return defaultListLimit, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxListLimit {
		writeErr(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 1000")
		return 0, false
	}
	return n, true
}

// list returns the newest requests the caller may read (their tenant's, or all
// for roles with all-tenant read), newest first, at most ?limit= (default 200).
// It is not audited: the console polls it.
func (a *API) list(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	limit, ok := limitParam(w, r)
	if !ok {
		return
	}
	rs, truncated, err := a.svc.ListRecent(r.Context(), p, limit)
	if err != nil {
		fail(w, err)
		return
	}
	if truncated {
		w.Header().Set("X-Truncated", "true") // older requests exist beyond the limit
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Created.After(rs[j].Created) })
	out := make([]requestView, 0, len(rs))
	for _, r := range rs {
		out = append(out, viewOf(r))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) status(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.Status(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, viewOf(*req))
}

// quota is how much of its tier's quota the caller's team has reserved.
func (a *API) quota(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	q, err := a.svc.QuotaUsage(r.Context(), p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

// backend sets what was approved against what the reconciler last found on the platforms.
func (a *API) backend(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	v, err := a.svc.BackendView(r.Context(), p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// ops is the operator's at-a-glance view: queue and pool health.
func (a *API) ops(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	o, err := a.svc.Operations(r.Context(), p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

type historyView struct {
	ID      int       `json:"id"`
	TS      time.Time `json:"ts"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Outcome string    `json:"outcome"`
	Detail  string    `json:"detail,omitempty"`
}

// history is the story of one request: who did what to it, oldest first.
func (a *API) history(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	es, err := a.svc.RequestHistory(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]historyView, 0, len(es))
	for _, e := range es {
		out = append(out, historyView{e.ID, e.TS, e.Actor, e.Action, e.Outcome, e.Detail})
	}
	writeJSON(w, http.StatusOK, out)
}

// briefOut is the platform's brief, plus, only when asked for and available, a model's plain-words
// write-up of exactly that brief. The write-up never replaces the facts.
type briefOut struct {
	*service.Brief
	Summary     string `json:"summary,omitempty"`
	SummaryNote string `json:"summary_note,omitempty"`
}

// brief is what an approver reads before deciding: always the platform's own facts and flags;
// with ?summary=1 also a short model-written summary of them (humans only, off without a key).
func (a *API) brief(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	b, err := a.svc.Brief(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	out := briefOut{Brief: b}
	if r.URL.Query().Get("summary") == "1" {
		switch {
		case a.asst == nil:
			out.SummaryNote = "The assistant is not set up on this server, so there is no written summary. The facts above are complete."
		case p.Kind != rbac.KindHuman:
			out.SummaryNote = "Written summaries are for people."
		default:
			if ok, err := a.asstRL.Allow(r.Context(), "assistant:"+p.Subject, 1); err != nil || !ok {
				out.SummaryNote = "Too many assistant requests just now; try again in a few seconds."
				break
			}
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(65 * time.Second))
			ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
			defer cancel()
			text, nerr := a.asst.Narrate(ctx, b)
			switch {
			case errors.Is(nerr, assistant.ErrBudget):
				out.SummaryNote = "The assistant has reached its daily limit. The facts above are complete."
			case nerr != nil || text == "":
				out.SummaryNote = "The assistant could not write a summary just now. The facts above are complete."
			default:
				out.Summary = text
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) approve(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.Approve(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

// decline closes a pending request: an approver says no, or the requester withdraws
// it. The body is optional: {"reason": "..."}.
func (a *API) decline(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	var b struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 && !decode(w, r, &b) {
		return
	}
	req, err := a.svc.Decline(r.Context(), p, r.PathValue("id"), b.Reason)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

type revokeBody struct {
	JTI     string `json:"jti"`
	Subject string `json:"subject"`
	Token   string `json:"token"` // alternative to jti: the leaked token itself
	Reason  string `json:"reason"`
}

// revoke cuts off one token (by jti, or by presenting the token) or every token
// of a subject. Admin humans only.
func (a *API) revoke(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	var b revokeBody
	if !decode(w, r, &b) {
		return
	}
	if b.Token != "" {
		if b.JTI != "" {
			writeErr(w, http.StatusBadRequest, "bad_request", "give exactly one of jti, token or subject")
			return
		}
		_, m, err := a.ver.VerifyMeta(b.Token)
		if err != nil { // an invalid or expired token is already dead
			writeErr(w, http.StatusBadRequest, "bad_request", "token is not a currently valid token")
			return
		}
		b.JTI = m.Jti
	}
	e, err := a.svc.Revoke(r.Context(), p, service.RevokeInput{JTI: b.JTI, Subject: b.Subject, Reason: b.Reason})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

// accessInfo says whether a Redis namespace has a password and whether it is live. No secret.
func (a *API) accessInfo(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	info, err := a.svc.AccessInfo(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

// accessIssue makes a new password for an approved Redis namespace and returns it, once. It is not
// kept, so the reply is marked not to be cached and nothing else can read it back.
func (a *API) accessIssue(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	c, err := a.svc.IssueAccess(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, c)
}

// repair opens an approval-gated request to restore a drifted resource. The
// body is ignored: the spec comes from the original request.
func (a *API) repair(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.RequestRepair(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

// adopt opens an approval-gated request to take over an existing resource InfraPilot did not create.
// Approving it changes nothing on the platform; it only records that InfraPilot now manages it.
func (a *API) adopt(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.RequestAdopt(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

// retirePlan is the dry run of retiring an approved resource: what it deletes, what it
// frees and what it leaves behind. It changes nothing.
func (a *API) retirePlan(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	pl, err := a.svc.PlanRetire(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pl)
}

// retire opens an approval-gated request to delete an approved resource. The caller must
// type the resource's exact name; the spec itself comes from the original request.
func (a *API) retire(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	var b struct {
		ConfirmName string `json:"confirm_name"`
	}
	if !decode(w, r, &b) {
		return
	}
	req, err := a.svc.RequestRetire(r.Context(), p, r.PathValue("id"), b.ConfirmName)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, req)
}

func (a *API) audit(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	limit, ok := limitParam(w, r)
	if !ok {
		return
	}
	entries, truncated, err := a.svc.Audit(r.Context(), p, limit)
	if err != nil {
		fail(w, err)
		return
	}
	if truncated {
		w.Header().Set("X-Truncated", "true")
	}
	writeJSON(w, http.StatusOK, entries)
}

func (a *API) auditVerify(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	res, err := a.svc.VerifyAuditCached(r.Context(), p, 30*time.Second)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func fail(w http.ResponseWriter, err error) {
	var pe *service.PolicyError
	switch {
	case errors.As(err, &pe):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "policy_denied", "decision": pe.Decision})
	case errors.Is(err, rbac.ErrNotFound), errors.Is(err, service.ErrUnknownTen):
		writeErr(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, rbac.ErrDenied):
		writeErr(w, http.StatusForbidden, "forbidden", "permission denied")
	case errors.Is(err, service.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	writeJSON(w, code, map[string]string{"error": kind, "message": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	// Encode first: once the status line is sent a failure can no longer be reported.
	b, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal","message":"the reply could not be encoded"}` + "\n"))
		return
	}
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}
