// Package service is the request workflow: plan, submit, approve, with
// RBAC, policy, separation of duties, the two-person prod rule, expiring
// approvals and an audit entry for every allow and deny (spec 6.3, 8).
package service

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/SukhmanAulakh18/platformhub/internal/policy"
	"github.com/SukhmanAulakh18/platformhub/internal/rbac"
)

type Status string

const (
	PendingApproval Status = "pending_approval"
	Approved        Status = "approved"
	Expired         Status = "expired"
)

type Request struct {
	ID        string         `json:"id"`
	Tenant    string         `json:"tenant"`
	Requester string         `json:"requester"`
	Spec      policy.Request `json:"spec"`
	Status    Status         `json:"status"`
	Approvers []string       `json:"approvers"`
	Needed    int            `json:"approvals_needed"`
	Created   time.Time      `json:"created"`
	Expires   time.Time      `json:"expires"`
}

type AuditEntry struct {
	ID        int       `json:"id"`
	TS        time.Time `json:"ts"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Outcome   string    `json:"outcome"` // allow | deny
	RequestID string    `json:"request_id,omitempty"`
	Detail    string    `json:"detail,omitempty"`
}

var (
	ErrNotFound   = rbac.ErrNotFound
	ErrDenied     = rbac.ErrDenied
	ErrConflict   = errors.New("conflict")
	ErrUnknownTen = errors.New("unknown tenant")
)

// PolicyError carries the machine-readable policy decision.
type PolicyError struct{ Decision policy.Decision }

func (e *PolicyError) Error() string { return "request violates policy" }

type Plan struct {
	Decision          policy.Decision `json:"decision"`
	RequiredApprovals int             `json:"required_approvals"`
}

type Service struct {
	mu      sync.Mutex
	tiers   map[string]string // tenant -> tier (server-side truth)
	reqs    map[string]*Request
	audit   []AuditEntry
	now     func() time.Time
	ttl     time.Duration
	nextReq int
}

func New(tenantTiers map[string]string, approvalTTL time.Duration) *Service {
	return &Service{tiers: tenantTiers, reqs: map[string]*Request{}, now: time.Now, ttl: approvalTTL}
}

func (s *Service) log(actor, action, target, outcome, reqID, detail string) {
	s.audit = append(s.audit, AuditEntry{ID: len(s.audit) + 1, TS: s.now(), Actor: actor, Action: action, Target: target, Outcome: outcome, RequestID: reqID, Detail: detail})
}

func renv(e policy.Env) rbac.Env { return rbac.Env(e) }

func needed(env policy.Env) int {
	if env == policy.Prod {
		return 2
	}
	return 1
}

// check authorizes and normalises a spec. Caller holds s.mu.
func (s *Service) check(p rbac.Principal, action string, spec policy.Request) (policy.Request, error) {
	if err := rbac.Authorize(p, rbac.CreateRequest, spec.Tenant, renv(spec.Env)); err != nil {
		s.log(p.Subject, action, spec.Name, "deny", "", err.Error())
		return spec, err
	}
	tier, ok := s.tiers[spec.Tenant]
	if !ok {
		s.log(p.Subject, action, spec.Name, "deny", "", "unknown tenant")
		return spec, ErrUnknownTen
	}
	spec.Tier = tier // never trust the client's tier
	return spec, nil
}

// PlanRequest is the dry run: nothing is created.
func (s *Service) PlanRequest(p rbac.Principal, spec policy.Request) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, err := s.check(p, "plan", spec)
	if err != nil {
		return Plan{}, err
	}
	d := policy.Evaluate(spec)
	out := "allow"
	if !d.Allowed {
		out = "deny"
	}
	s.log(p.Subject, "plan", spec.Name, out, "", "")
	return Plan{Decision: d, RequiredApprovals: needed(spec.Env)}, nil
}

func (s *Service) Submit(p rbac.Principal, spec policy.Request) (*Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	spec, err := s.check(p, "submit", spec)
	if err != nil {
		return nil, err
	}
	if d := policy.Evaluate(spec); !d.Allowed {
		s.log(p.Subject, "submit", spec.Name, "deny", "", "policy")
		return nil, &PolicyError{d}
	}
	s.nextReq++
	r := &Request{
		ID: fmt.Sprintf("req-%04d", s.nextReq), Tenant: spec.Tenant, Requester: p.Subject, Spec: spec,
		Status: PendingApproval, Needed: needed(spec.Env), Created: s.now(), Expires: s.now().Add(s.ttl),
	}
	s.reqs[r.ID] = r
	s.log(p.Subject, "submit", spec.Name, "allow", r.ID, "")
	cp := *r
	return &cp, nil
}

// get returns a request the principal may see; cross-tenant looks like not found.
func (s *Service) get(p rbac.Principal, id string) (*Request, error) {
	r, ok := s.reqs[id]
	if !ok {
		return nil, ErrNotFound
	}
	if err := rbac.Authorize(p, rbac.ReadResources, r.Tenant, ""); err != nil {
		if errors.Is(err, rbac.ErrDenied) {
			return nil, err
		}
		return nil, ErrNotFound
	}
	if r.Status == PendingApproval && !s.now().Before(r.Expires) {
		r.Status = Expired
		s.log("system", "expire", r.Spec.Name, "allow", r.ID, "approval window elapsed")
	}
	return r, nil
}

func (s *Service) Status(p rbac.Principal, id string) (*Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.get(p, id)
	if err != nil {
		s.log(p.Subject, "status", id, "deny", id, err.Error())
		return nil, err
	}
	cp := *r
	return &cp, nil
}

func (s *Service) Approve(p rbac.Principal, id string) (*Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.get(p, id)
	if err != nil {
		s.log(p.Subject, "approve", id, "deny", id, err.Error())
		return nil, err
	}
	if err := rbac.CanApprove(p, r.Requester, r.Tenant, renv(r.Spec.Env)); err != nil {
		s.log(p.Subject, "approve", r.Spec.Name, "deny", id, err.Error())
		return nil, err
	}
	if r.Status != PendingApproval {
		s.log(p.Subject, "approve", r.Spec.Name, "deny", id, "status "+string(r.Status))
		return nil, fmt.Errorf("%w: request is %s", ErrConflict, r.Status)
	}
	for _, a := range r.Approvers {
		if a == p.Subject {
			s.log(p.Subject, "approve", r.Spec.Name, "deny", id, "duplicate approval")
			return nil, fmt.Errorf("%w: already approved by %s", ErrConflict, a)
		}
	}
	r.Approvers = append(r.Approvers, p.Subject)
	if r.Spec.Env != policy.Prod || rbac.ProdQuorum(r.Requester, r.Approvers) {
		r.Status = Approved
	}
	s.log(p.Subject, "approve", r.Spec.Name, "allow", id, string(r.Status))
	cp := *r
	return &cp, nil
}

func (s *Service) Audit(p rbac.Principal) ([]AuditEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := rbac.Authorize(p, rbac.ReadAudit, "", ""); err != nil {
		s.log(p.Subject, "audit.read", "audit", "deny", "", err.Error())
		return nil, err
	}
	s.log(p.Subject, "audit.read", "audit", "allow", "", "")
	return append([]AuditEntry(nil), s.audit...), nil
}

// List returns requests the principal may read (tenant-filtered), oldest first.
func (s *Service) List(p rbac.Principal) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Request
	for i := 1; i <= s.nextReq; i++ {
		r := s.reqs[fmt.Sprintf("req-%04d", i)]
		if r != nil && rbac.Authorize(p, rbac.ReadResources, r.Tenant, "") == nil {
			out = append(out, *r)
		}
	}
	s.log(p.Subject, "list", "requests", "allow", "", "")
	return out
}

// Record writes an audit entry on behalf of another component (e.g. MCP).
func (s *Service) Record(actor, action, target, outcome, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log(actor, action, target, outcome, "", detail)
}

// TierOf returns a tenant's tier.
func (s *Service) TierOf(tenant string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tiers[tenant]
	return t, ok
}
