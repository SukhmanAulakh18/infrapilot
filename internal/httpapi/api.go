// Package httpapi is the REST surface: bearer-JWT auth, per-identity rate
// limiting, strict JSON decoding, size limits and structured errors that
// never leak internals.
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

const maxBody = 64 << 10 // 64 KiB

type API struct {
	svc *service.Service
	ver *auth.Verifier
	rl  ratelimit.Limiter
}

func New(svc *service.Service, v *auth.Verifier, rl ratelimit.Limiter) http.Handler {
	a := &API{svc: svc, ver: v, rl: rl}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /v1/plan", a.authed(a.plan))
	mux.HandleFunc("POST /v1/requests", a.authed(a.submit))
	mux.HandleFunc("GET /v1/requests/{id}", a.authed(a.status))
	mux.HandleFunc("POST /v1/requests/{id}/approve", a.authed(a.approve))
	mux.HandleFunc("POST /v1/requests/{id}/repair", a.authed(a.repair))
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
		p, err := a.ver.Verify(tok)
		if err != nil {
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
	writeJSON(w, http.StatusOK, pl)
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

func (a *API) status(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.Status(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

func (a *API) approve(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	req, err := a.svc.Approve(r.Context(), p, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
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

func (a *API) audit(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	entries, err := a.svc.Audit(r.Context(), p)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

func (a *API) auditVerify(w http.ResponseWriter, r *http.Request, p rbac.Principal) {
	res, err := a.svc.VerifyAudit(r.Context(), p)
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
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
