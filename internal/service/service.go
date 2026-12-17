// Package service is the request workflow: plan, submit, approve, with
// RBAC, policy, separation of duties, the two-person prod rule, expiring
// approvals and an audit entry for every allow and deny (spec 6.3, 8).
// Persistence is behind the Store interface (memory or Postgres).
package service

import (
	"context"
	"errors"
	"fmt"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SukhmanAulakh18/infrapilot/internal/cost"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
)

type Status string

const (
	PendingApproval Status = "pending_approval"
	Approved        Status = "approved"
	Expired         Status = "expired"
	// Declined: an approver said no, or the requester withdrew it. It holds no quota
	// and is never applied.
	Declined Status = "declined"
	// ApplyFailed: approved, but the reconciler gave up creating it (the backend rejected
	// the spec, or is not configured). Nothing was created; it holds no quota and is not
	// retried, so the requester sees the failure and can submit a corrected request.
	ApplyFailed Status = "apply_failed"
	// Repair requests only: Repaired once the reconciler has corrected the live
	// resource, RepairFailed if it could not (the reason is in the audit log).
	Repaired     Status = "repaired"
	RepairFailed Status = "repair_failed"
	// Adoption requests only: Adopted once InfraPilot manages the existing resource, AdoptFailed if not.
	Adopted     Status = "adopted"
	AdoptFailed Status = "adopt_failed"
	// Retired: the resource was deleted from the platform and its quota freed. On the
	// original request it is the end of its life; on a retirement request it is the outcome.
	// RetireFailed (retirement requests only): the reconciler could not delete it, so the
	// original stays approved and a person must ask again.
	Retired      Status = "retired"
	RetireFailed Status = "retire_failed"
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
	// RepairOf is set when this request asks to bring an already approved
	// resource's live settings back to what was approved. The spec is copied
	// server-side from that request; a client can never supply it.
	RepairOf string `json:"repair_of,omitempty"`
	// RetireOf is set when this request asks to delete an already approved resource. As with
	// RepairOf, the spec is copied server-side from that request.
	RetireOf string `json:"retire_of,omitempty"`
	// Adopt marks a RepairOf request that does not change the resource at all: it only records that
	// InfraPilot now manages a resource someone else made. The approvers are agreeing to that, nothing more.
	Adopt bool `json:"adopt,omitempty"`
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
	PrevHash  string    `json:"prev_hash"`
	Hash      string    `json:"hash"`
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
	// Present when the spec passed policy: what it would cost (showback, not
	// billing), what it does to cluster capacity, and any caveats.
	Cost     *cost.Line      `json:"monthly_cost_showback,omitempty"`
	Capacity *CapacityReport `json:"capacity,omitempty"`
	Notes    []string        `json:"notes,omitempty"`
}

type Service struct {
	store   Store
	readyMu sync.Mutex // guards the cached readiness answer

	verifyMu  sync.Mutex // one audit walk at a time; guards the cached result
	verifyOK  bool
	verifyAt  time.Time
	verifyRes VerifyResult
	readyAt   time.Time
	readyErr  error
	now       func() time.Time
	ttl       time.Duration
	cluster   ClusterState
	lim       limits.Config // tier caps, quotas, weights, prices
	// submitMu makes "check capacity, then reserve" atomic within one process.
	// Across several API replicas a database-level lock would be needed
	// (documented as a known limit in SECURITY.md).
	submitMu sync.Mutex
	revCache *revoke.Cache
	readDeny denyGate // caps audit rows for refused lookups
}

// WithRevocationCache lets Revoke take effect on this replica immediately
// instead of at the next periodic refresh.
func (s *Service) WithRevocationCache(c *revoke.Cache) *Service { s.revCache = c; return s }

// RevocationLoader is what a revoke.Cache refreshes from.
func (s *Service) RevocationLoader() func(context.Context) ([]revoke.Entry, error) {
	return s.store.ListRevocations
}

// WithCluster sets the capacity the planner checks requests against.
func (s *Service) WithCluster(c ClusterState) *Service { s.cluster = c; return s }

// WithLimits replaces the built-in defaults with an operator's validated limits.
func (s *Service) WithLimits(c limits.Config) *Service {
	s.lim = c
	s.cluster = ClusterState{
		KafkaGB: c.Cluster.Kafka.CapacityGB, KafkaUsedGB: c.Cluster.Kafka.UsedGB,
		RedisGB: c.Cluster.Redis.CapacityGB, RedisUsedGB: c.Cluster.Redis.UsedGB,
		ESGB: c.Cluster.ES.CapacityGB, ESUsedGB: c.Cluster.ES.UsedGB,
		K8sGB: c.Cluster.K8s.CapacityGB, K8sUsedGB: c.Cluster.K8s.UsedGB,
		Watermark: c.Watermark,
	}
	return s
}

// Limits returns the limits in force (for read-only display).
func (s *Service) Limits() limits.Config { return s.lim }

// New builds a service over an in-memory store (tests, dev).
func New(tenantTiers map[string]string, approvalTTL time.Duration) *Service {
	return NewWithStore(NewMemStore(tenantTiers), approvalTTL)
}

func NewWithStore(st Store, approvalTTL time.Duration) *Service {
	return &Service{store: st, now: time.Now, ttl: approvalTTL, lim: limits.Default()}
}

// log writes an audit entry and returns the write error: callers that change
// state must not report success if the audit write failed.
func (s *Service) entry(actor, action, target, outcome, reqID, detail string) AuditEntry {
	return AuditEntry{TS: NormalizeTS(s.now()), Actor: clip(actor), Action: action, Target: clip(target), Outcome: outcome, RequestID: clip(reqID), Detail: clip(detail)}
}

// maxAuditText bounds each client-influenced audit field. The log is append-only
// and read in full by the verifier, so one oversized denial would stay forever.
const maxAuditText = 256

// clip shortens s to maxAuditText bytes on a rune boundary and says how much it
// dropped, so the entry stays honest about being cut.
func clip(s string) string {
	if len(s) <= maxAuditText {
		return s
	}
	cut := maxAuditText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s...(+%d bytes)", s[:cut], len(s)-cut)
}

// log records an audit entry that is not tied to a state change (denials, reads).
func (s *Service) log(ctx context.Context, actor, action, target, outcome, reqID, detail string) error {
	return s.store.AppendAudit(ctx, s.entry(actor, action, target, outcome, reqID, detail))
}

func renv(e policy.Env) rbac.Env { return rbac.Env(e) }

func needed(env policy.Env) int {
	if env == policy.Prod {
		return 2
	}
	return 1
}

// check authorizes and normalises a spec.
func (s *Service) check(ctx context.Context, p rbac.Principal, action string, spec policy.Request) (policy.Request, error) {
	if err := rbac.Authorize(p, rbac.CreateRequest, spec.Tenant, renv(spec.Env)); err != nil {
		if lerr := s.log(ctx, p.Subject, action, spec.Name, "deny", "", err.Error()); lerr != nil {
			return spec, lerr
		}
		return spec, err
	}
	tier, ok, err := s.store.TierOf(ctx, spec.Tenant)
	if err != nil {
		return spec, err
	}
	// A tenant row from before the ID rule (say "acme-eu") is refused too: its
	// names could overlap another tenant's.
	if ok && policy.ValidTenantID(spec.Tenant) != nil {
		ok = false
	}
	if !ok {
		if lerr := s.log(ctx, p.Subject, action, spec.Name, "deny", "", "unknown tenant"); lerr != nil {
			return spec, lerr
		}
		return spec, ErrUnknownTen
	}
	spec.Tier = tier // never trust the client's tier
	return spec, nil
}

// PlanRequest is the dry run: nothing is created.
func (s *Service) PlanRequest(ctx context.Context, p rbac.Principal, spec policy.Request) (Plan, error) {
	spec, err := s.check(ctx, p, "plan", spec)
	if err != nil {
		return Plan{}, err
	}
	pl, err := s.evaluate(ctx, spec)
	if err != nil {
		return Plan{}, err
	}
	out := "allow"
	if !pl.Decision.Allowed {
		out = "deny"
	}
	if err := s.log(ctx, p.Subject, "plan", spec.Name, out, "", ""); err != nil {
		return Plan{}, err
	}
	return pl, nil
}

// evaluate runs policy, and for policy-valid specs also cost, capacity,
// quota and fair share. Any capacity or quota problem is a denial too.
func (s *Service) evaluate(ctx context.Context, spec policy.Request) (Plan, error) {
	return s.evaluateExcluding(ctx, spec, "")
}

// evaluateExcluding is evaluate for a request that is already stored: skipID is left out of the
// reservations, otherwise the request would be counted twice and look as if it broke its own quota.
func (s *Service) evaluateExcluding(ctx context.Context, spec policy.Request, skipID string) (Plan, error) {
	d := policy.EvaluateWith(spec, s.lim.PolicyTiers())
	pl := Plan{Decision: d, RequiredApprovals: needed(spec.Env)}
	if !d.Allowed {
		return pl, nil
	}
	rep, line, notes, vs, err := s.assess(ctx, spec, skipID)
	if err != nil {
		return Plan{}, err
	}
	pl.Cost, pl.Capacity, pl.Notes = &line, rep, notes
	if len(vs) > 0 {
		pl.Decision = policy.Decision{Violations: vs}
	}
	return pl, nil
}

// active lists the requests that still count: pending ones whose approval window
// has not elapsed, and approved ones. Expiry is otherwise only recorded when
// someone looks at a request, so without this an abandoned request would hold
// quota and capacity, and block a resubmission, for good.
func (s *Service) active(ctx context.Context) ([]Request, error) {
	all, err := s.store.ListActive(ctx)
	return s.dropExpired(all, err)
}

// activeFor is active for one tenant: the database reads only that tenant's rows.
func (s *Service) activeFor(ctx context.Context, tenant string) ([]Request, error) {
	all, err := s.store.ListActiveFor(ctx, tenant)
	return s.dropExpired(all, err)
}

func (s *Service) dropExpired(all []Request, err error) ([]Request, error) {
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := all[:0:0]
	for _, r := range all {
		if r.Status == PendingApproval && !now.Before(r.Expires) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// exclusive serialises check-then-write sequences: in this process with a mutex,
// across replicas with the store's lock when it has one.
func (s *Service) exclusive(ctx context.Context) (func(), error) {
	s.submitMu.Lock()
	sl, ok := s.store.(SubmitLocker)
	if !ok {
		return s.submitMu.Unlock, nil
	}
	unlock, err := sl.LockSubmit(ctx)
	if err != nil {
		s.submitMu.Unlock()
		return nil, err
	}
	return func() { unlock(); s.submitMu.Unlock() }, nil
}

func (s *Service) Submit(ctx context.Context, p rbac.Principal, spec policy.Request) (*Request, error) {
	spec, err := s.check(ctx, p, "submit", spec)
	if err != nil {
		return nil, err
	}
	// Check-then-reserve must be atomic, or two requests that each fit could
	// together overflow the cluster.
	unlock, err := s.exclusive(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// One open request per resource: a second would never be applied (the
	// resource exists), would count against quota twice, and would show as drift.
	open, err := s.active(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range open { // same tenant only: another tenant's request must stay invisible
		if o.Tenant == spec.Tenant && o.RepairOf == "" && o.Spec.Type == spec.Type && o.Spec.Name == spec.Name {
			if lerr := s.log(ctx, p.Subject, "submit", spec.Name, "deny", "", "duplicate of "+o.ID); lerr != nil {
				return nil, lerr
			}
			return nil, fmt.Errorf("%w: request %s already covers %s %q", ErrConflict, o.ID, spec.Type, spec.Name)
		}
	}
	pl, err := s.evaluate(ctx, spec)
	if err != nil {
		return nil, err
	}
	if !pl.Decision.Allowed {
		if err := s.log(ctx, p.Subject, "submit", spec.Name, "deny", "", "policy"); err != nil {
			return nil, err
		}
		return nil, &PolicyError{pl.Decision}
	}
	r := &Request{
		Tenant: spec.Tenant, Requester: p.Subject, Spec: spec, Status: PendingApproval,
		Needed: needed(spec.Env), Created: s.now(), Expires: s.now().Add(s.ttl),
	}
	// The audit entry is written in the same transaction as the request.
	if err := s.store.CreateRequest(ctx, r, func(c Request) AuditEntry {
		return s.entry(p.Subject, "submit", spec.Name, "allow", c.ID, "")
	}); err != nil {
		return nil, err
	}
	return r, nil
}

// get returns a request the principal may see; cross-tenant looks like not
// found. A pending request past its expiry is moved to Expired here.
func (s *Service) get(ctx context.Context, p rbac.Principal, id string) (*Request, error) {
	r, ok, err := s.store.GetRequest(ctx, id)
	if err != nil {
		return nil, err
	}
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
		expired := false // only the call that performs the transition is audited
		upd, err := s.store.UpdateRequest(ctx, id, func(w *Request) error {
			if w.Status == PendingApproval {
				w.Status, expired = Expired, true
			}
			return nil
		}, func(u Request) *AuditEntry {
			if !expired {
				return nil
			}
			e := s.entry("system", "expire", u.Spec.Name, "allow", u.ID, "approval window elapsed")
			return &e
		})
		if err != nil {
			return nil, err
		}
		r = upd
	}
	return &r, nil
}

func (s *Service) Status(ctx context.Context, p rbac.Principal, id string) (*Request, error) {
	r, err := s.get(ctx, p, id)
	if err != nil {
		detail := err.Error()
		switch s.readDeny.decide(p.Subject, s.now()) {
		case denyDrop:
			return nil, err
		case denyNotice:
			detail = "further refused lookups by this subject are not logged for a minute"
		}
		if lerr := s.log(ctx, p.Subject, "status", id, "deny", id, detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	return r, nil
}

// historyLimit bounds what one request's history returns.
const historyLimit = 200

// RequestHistory is what happened to one request, oldest first. The caller needs
// the same access as for Status. Only things that happened are shown, plus what
// the platform itself recorded: refusals of other people probing the id are not
// part of the request's story and must not reveal who they were.
func (s *Service) RequestHistory(ctx context.Context, p rbac.Principal, id string) ([]AuditEntry, error) {
	if _, err := s.Status(ctx, p, id); err != nil {
		return nil, err
	}
	all, err := s.store.ListAuditForRequest(ctx, id, historyLimit)
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, e := range all {
		if e.Outcome == "allow" || strings.HasPrefix(e.Actor, "system:") {
			e.PrevHash, e.Hash = "", "" // the chain is for auditors; this is a story for the requester
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *Service) Approve(ctx context.Context, p rbac.Principal, id string) (*Request, error) {
	deny := func(target, detail string, err error) (*Request, error) {
		if lerr := s.log(ctx, p.Subject, "approve", target, "deny", id, detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	r, err := s.get(ctx, p, id)
	if err != nil {
		return deny(id, err.Error(), err)
	}
	if err := rbac.CanApprove(p, r.Requester, r.Tenant, renv(r.Spec.Env)); err != nil {
		return deny(r.Spec.Name, err.Error(), err)
	}
	// The final checks run under the store's lock so two concurrent approvals
	// cannot both act on stale state.
	upd, err := s.store.UpdateRequest(ctx, id, func(w *Request) error {
		if w.Status != PendingApproval {
			return fmt.Errorf("%w: request is %s", ErrConflict, w.Status)
		}
		if !s.now().Before(w.Expires) { // the window may have closed since get
			return fmt.Errorf("%w: the approval window has elapsed", ErrConflict)
		}
		for _, a := range w.Approvers {
			if a == p.Subject {
				return fmt.Errorf("%w: already approved by %s", ErrConflict, a)
			}
		}
		w.Approvers = append(w.Approvers, p.Subject)
		if w.Spec.Env != policy.Prod || rbac.ProdQuorum(w.Requester, w.Approvers) {
			w.Status = Approved
		}
		return nil
	}, func(u Request) *AuditEntry {
		e := s.entry(p.Subject, "approve", u.Spec.Name, "allow", id, string(u.Status))
		return &e
	})
	if errors.Is(err, ErrAuditWrite) {
		return nil, err // not a policy denial: the approval was rolled back
	}
	if err != nil {
		return deny(r.Spec.Name, err.Error(), err)
	}
	return &upd, nil
}

// Decline closes a pending request without applying it: the requester withdraws
// their own, or a human who could approve it says no. Either way it is audited with
// the reason, and the quota and capacity it reserved are released at once. An
// approved request cannot be declined; it is already handed to the reconciler.
func (s *Service) Decline(ctx context.Context, p rbac.Principal, id, reason string) (*Request, error) {
	deny := func(target, detail string, err error) (*Request, error) {
		if lerr := s.log(ctx, p.Subject, "decline", target, "deny", id, detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	if len(reason) > 200 {
		return deny(id, "reason too long", fmt.Errorf("%w: reason must be at most 200 characters", ErrConflict))
	}
	r, err := s.get(ctx, p, id)
	if err != nil {
		return deny(id, err.Error(), err)
	}
	action := "decline"
	if p.Subject == r.Requester {
		action = "withdraw"
	} else if err := rbac.CanApprove(p, r.Requester, r.Tenant, renv(r.Spec.Env)); err != nil {
		return deny(r.Spec.Name, err.Error(), err)
	}
	upd, err := s.store.UpdateRequest(ctx, id, func(w *Request) error {
		if w.Status != PendingApproval {
			return fmt.Errorf("%w: request is %s, only a pending request can be declined", ErrConflict, w.Status)
		}
		w.Status = Declined
		return nil
	}, func(u Request) *AuditEntry {
		e := s.entry(p.Subject, action, u.Spec.Name, "allow", id, reason)
		return &e
	})
	if errors.Is(err, ErrAuditWrite) {
		return nil, err
	}
	if err != nil {
		return deny(r.Spec.Name, err.Error(), err)
	}
	return &upd, nil
}

// Audit returns the newest `limit` audit entries, oldest first, and whether
// older ones were left out. The log only grows, so it is never returned whole.
func (s *Service) Audit(ctx context.Context, p rbac.Principal, limit int) ([]AuditEntry, bool, error) {
	if err := rbac.Authorize(p, rbac.ReadAudit, "", ""); err != nil {
		if lerr := s.log(ctx, p.Subject, "audit.read", "audit", "deny", "", err.Error()); lerr != nil {
			return nil, false, lerr
		}
		return nil, false, err
	}
	if err := s.log(ctx, p.Subject, "audit.read", "audit", "allow", "", ""); err != nil {
		return nil, false, err
	}
	es, err := s.store.ListAuditNewest(ctx, limit+1)
	if err != nil {
		return nil, false, err
	}
	if len(es) > limit {
		return es[len(es)-limit:], true, nil
	}
	return es, false, nil
}

// VerifyAudit walks the audit hash chain and reports whether history is intact.
func (s *Service) VerifyAudit(ctx context.Context, p rbac.Principal) (VerifyResult, error) {
	return s.VerifyAuditAnchored(ctx, p, nil)
}

// auditBatch is how many entries a verification holds in memory at once.
const auditBatch = 2000

// VerifyAuditAnchored walks the chain in batches (memory stays flat however long
// the log is) and also checks every anchor still holds.
func (s *Service) VerifyAuditAnchored(ctx context.Context, p rbac.Principal, anchors []Anchor) (VerifyResult, error) {
	if err := rbac.Authorize(p, rbac.ReadAudit, "", ""); err != nil {
		if lerr := s.log(ctx, p.Subject, "audit.verify", "audit", "deny", "", err.Error()); lerr != nil {
			return VerifyResult{}, lerr
		}
		return VerifyResult{}, err
	}
	w := newChainWalker(anchors)
	for after := 0; ; {
		es, err := s.store.ListAuditAfter(ctx, after, auditBatch)
		if err != nil {
			return VerifyResult{}, err
		}
		if len(es) == 0 {
			break
		}
		w.feed(es)
		after = es[len(es)-1].ID
	}
	res := w.result()
	out := "allow"
	if !res.OK {
		out = "deny" // a broken chain is itself a security event
	}
	if err := s.log(ctx, p.Subject, "audit.verify", "audit", out, "", res.Reason); err != nil {
		return VerifyResult{}, err
	}
	return res, nil
}

// List returns the newest `limit` requests the principal may read (tenant-filtered),
// oldest first, and whether older ones were left out. It is audited: agents use it.
func (s *Service) List(ctx context.Context, p rbac.Principal, limit int) ([]Request, bool, error) {
	out, truncated, err := s.ListRecent(ctx, p, limit)
	if err != nil {
		return nil, false, err
	}
	if err := s.log(ctx, p.Subject, "list", "requests", "allow", "", ""); err != nil {
		return nil, false, err
	}
	return out, truncated, nil
}

// ActiveCounts counts a tenant's pending and approved requests without loading
// its whole history. The caller must already have authorised reading the tenant.
func (s *Service) ActiveCounts(ctx context.Context, tenant string) (pending, approved int, err error) {
	all, err := s.activeFor(ctx, tenant)
	if err != nil {
		return 0, 0, err
	}
	for _, r := range all {
		switch r.Status {
		case PendingApproval:
			pending++
		case Approved:
			approved++
		}
	}
	return pending, approved, nil
}

// readable returns the newest `limit` requests the caller may read (0: all),
// filtered by tenant in the store, oldest first.
func (s *Service) readable(ctx context.Context, p rbac.Principal, limit int) ([]Request, error) {
	tenant := p.TenantID
	if rbac.Authorize(p, rbac.ReadResources, "", "") == nil {
		tenant = "" // an all-tenant role
	}
	all, err := s.store.ListRequestsFor(ctx, tenant, limit)
	if err != nil {
		return nil, err
	}
	var out []Request
	now := s.now()
	for _, r := range all {
		if rbac.Authorize(p, rbac.ReadResources, r.Tenant, "") == nil {
			if r.Status == PendingApproval && !now.Before(r.Expires) {
				r.Status = Expired // shown as it is; the stored status is updated when someone acts on it
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// ListRecent is the read the web console polls: the newest `limit` requests the
// caller may read, filtered in the store rather than in memory. Unlike List it
// writes no audit entry: a page that refreshes every few seconds would otherwise
// add thousands of entries a day to the hash chain and queue behind its lock.
// It reports whether older requests were left out.
func (s *Service) ListRecent(ctx context.Context, p rbac.Principal, limit int) (out []Request, truncated bool, err error) {
	out, err = s.readable(ctx, p, limit+1)
	if err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		out, truncated = out[len(out)-limit:], true
	}
	return out, truncated, nil
}

// Record writes an audit entry on behalf of another component (e.g. MCP).
func (s *Service) Record(ctx context.Context, actor, action, target, outcome, detail string) error {
	return s.log(ctx, actor, action, target, outcome, "", detail)
}

// TierOf returns a tenant's tier.
func (s *Service) TierOf(ctx context.Context, tenant string) (string, bool, error) {
	return s.store.TierOf(ctx, tenant)
}

// RequestRepair proposes bringing an approved resource's live settings back to
// what was approved. It needs the same approvals as the original (two distinct
// humans in prod), and the requester cannot approve their own. The client names
// only the original request: the spec is copied from it, so a repair can never
// be used to change what was approved. Agents may propose; only humans approve.
func (s *Service) RequestRepair(ctx context.Context, p rbac.Principal, originalID string) (*Request, error) {
	return s.requestFollowUp(ctx, p, originalID, false)
}

// RequestAdopt proposes taking over a resource that already existed when the request was approved, so
// InfraPilot did not create it and refuses to touch it. Approving it changes nothing on the platform: it only
// records that InfraPilot now manages the resource, after which drift is reported and a repair or a retirement
// can be requested like for any other. It needs the same approvals as the original (two humans in prod).
func (s *Service) RequestAdopt(ctx context.Context, p rbac.Principal, originalID string) (*Request, error) {
	return s.requestFollowUp(ctx, p, originalID, true)
}

func (s *Service) requestFollowUp(ctx context.Context, p rbac.Principal, originalID string, adopt bool) (*Request, error) {
	kind := "repair"
	if adopt {
		kind = "adopt"
	}
	orig, err := s.get(ctx, p, originalID)
	if err != nil {
		if lerr := s.log(ctx, p.Subject, kind, originalID, "deny", originalID, err.Error()); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	spec, err := s.check(ctx, p, kind, orig.Spec)
	if err != nil {
		return nil, err
	}
	deny := func(detail string, err error) (*Request, error) {
		if lerr := s.log(ctx, p.Subject, kind, spec.Name, "deny", originalID, detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	if orig.RepairOf != "" || orig.Status != Approved {
		return deny("not an approved resource", fmt.Errorf("%w: only an approved resource can be changed this way (request is %s)", ErrConflict, orig.Status))
	}
	if d := policy.EvaluateWith(spec, s.lim.PolicyTiers()); !d.Allowed { // policy may have tightened since approval
		return deny("policy", &PolicyError{d})
	}
	unlock, err := s.exclusive(ctx) // the "already open" check and the insert must be one step
	if err != nil {
		return nil, err
	}
	defer unlock()
	all, err := s.active(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.RepairOf == originalID && (r.Status == PendingApproval || r.Status == Approved) {
			return deny("repair already open", fmt.Errorf("%w: repair or adoption %s is already open for this resource", ErrConflict, r.ID))
		}
	}
	r := &Request{
		Tenant: orig.Tenant, Requester: p.Subject, Spec: orig.Spec, Status: PendingApproval, RepairOf: originalID, Adopt: adopt,
		Needed: needed(orig.Spec.Env), Created: s.now(), Expires: s.now().Add(s.ttl),
	}
	if err := s.store.CreateRequest(ctx, r, func(c Request) AuditEntry {
		return s.entry(p.Subject, kind+".request", spec.Name, "allow", c.ID, kind+" of "+originalID)
	}); err != nil {
		return nil, err
	}
	return r, nil
}

// RevokeInput names what to revoke: exactly one of JTI (one token) or Subject
// (every token issued to that subject up to now).
type RevokeInput struct {
	JTI     string `json:"jti,omitempty"`
	Subject string `json:"subject,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Revoke cuts off a token or a subject. Only a human with the revoke permission
// may do it, the entry and its audit record commit together, and it is expired
// automatically once no covered token could still be alive.
func (s *Service) Revoke(ctx context.Context, p rbac.Principal, in RevokeInput) (*revoke.Entry, error) {
	target := in.JTI
	if in.Subject != "" {
		target = "subject:" + in.Subject
	}
	deny := func(detail string, err error) (*revoke.Entry, error) {
		if lerr := s.log(ctx, p.Subject, "token.revoke", target, "deny", "", detail); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	if p.Kind != rbac.KindHuman {
		return deny("only humans may revoke", fmt.Errorf("%w: only humans may revoke tokens (token kind %q)", ErrDenied, p.Kind))
	}
	if err := rbac.Authorize(p, rbac.RevokeTokens, "", ""); err != nil {
		return deny(err.Error(), err)
	}
	if (in.JTI == "") == (in.Subject == "") {
		return deny("exactly one of jti or subject", fmt.Errorf("%w: give exactly one of jti or subject", ErrConflict))
	}
	if len(in.JTI) > 64 || len(in.Subject) > 128 || len(in.Reason) > 500 {
		return deny("field too long", fmt.Errorf("%w: field too long", ErrConflict))
	}
	now := s.now()
	e := revoke.Entry{Kind: revoke.KindJTI, Key: in.JTI, Expires: now.Add(revoke.Retention), By: p.Subject, Reason: in.Reason, At: now.UTC()}
	if in.Subject != "" {
		e.Kind, e.Key, e.Cutoff = revoke.KindSubject, in.Subject, now.UTC()
	}
	audit := s.entry(p.Subject, "token.revoke", target, "allow", "", in.Reason)
	if err := s.store.AddRevocation(ctx, e, audit); err != nil {
		return nil, err
	}
	if s.revCache != nil {
		_ = s.revCache.Refresh(ctx) // best effort: the periodic refresh also picks it up
	}
	return &e, nil
}
