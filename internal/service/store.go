package service

import (
	"time"

	"context"
	"errors"
	"fmt"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
	"sync"
)

// Store is the persistence boundary. UpdateRequest must be an atomic
// read-modify-write so concurrent approvals (even across API replicas)
// cannot both pass a check against stale state.
type Store interface {
	// CreateRequest assigns r.ID, stores r, and writes the audit entry built by
	// audit(r) in the SAME transaction: either both persist or neither does.
	CreateRequest(ctx context.Context, r *Request, audit func(Request) AuditEntry) error
	GetRequest(ctx context.Context, id string) (Request, bool, error)
	// UpdateRequest runs fn on the current row under a lock; if fn returns
	// an error nothing is written and the error is returned unchanged. If audit
	// is non-nil and returns an entry for the updated request, that entry is
	// written in the same transaction as the update; if the entry cannot be
	// written the update is rolled back. A nil audit or nil entry writes none.
	UpdateRequest(ctx context.Context, id string, fn func(*Request) error, audit func(Request) *AuditEntry) (Request, error)
	// ListActive returns every pending or approved request (all tenants, oldest
	// first): the only ones that hold capacity or describe desired state. Finished
	// requests (expired, repaired, failed) are not read.
	ListActive(ctx context.Context) ([]Request, error)
	// ListActiveFor is ListActive limited to one tenant, for per-tenant views that must not read everyone's rows.
	ListActiveFor(ctx context.Context, tenant string) ([]Request, error)
	// ListRequestsFor returns the newest `limit` requests (oldest first) of one tenant,
	// or of every tenant when tenant is "". A limit of 0 or less means no limit.
	ListRequestsFor(ctx context.Context, tenant string, limit int) ([]Request, error)
	AppendAudit(ctx context.Context, e AuditEntry) error
	// ListAuditAfter returns up to limit entries with id > afterID, oldest first
	// (limit <= 0: no limit). Walking the chain in batches keeps memory flat.
	ListAuditAfter(ctx context.Context, afterID, limit int) ([]AuditEntry, error)
	// ListAuditForRequest returns the newest `limit` entries about one request, oldest first.
	ListAuditForRequest(ctx context.Context, requestID string, limit int) ([]AuditEntry, error)
	// ListAuditNewest returns the newest `limit` entries, oldest first.
	ListAuditNewest(ctx context.Context, limit int) ([]AuditEntry, error)
	TierOf(ctx context.Context, tenant string) (string, bool, error)
	// AddRevocation stores e and writes its audit entry in one transaction.
	AddRevocation(ctx context.Context, e revoke.Entry, audit AuditEntry) error
	// ListRevocations returns revocations that have not yet expired.
	ListRevocations(ctx context.Context) ([]revoke.Entry, error)
}

// SubmitLocker is an optional Store capability: a lock shared by every API
// replica that serializes "check capacity, then reserve". Without it, two
// replicas could each see room for a request that together overflow the cluster.
type SubmitLocker interface {
	LockSubmit(ctx context.Context) (unlock func(), err error)
}

// MemStore is the in-memory Store used by tests and single-process dev.
type MemStore struct {
	mu     sync.Mutex
	tiers  map[string]string
	reqs   map[string]*Request
	next   int
	audit  []AuditEntry
	revs   []revoke.Entry
	seen   map[string]Observed
	access map[string]Access
	owned  map[string]bool
}

func NewMemStore(tenantTiers map[string]string) *MemStore {
	return &MemStore{tiers: tenantTiers, reqs: map[string]*Request{}}
}

// ErrAuditWrite means the audit entry could not be written, so the state change
// it belonged to was rolled back. It is an infrastructure failure, not a denial.
var ErrAuditWrite = errors.New("audit write failed; change rolled back")

func validOutcome(o string) bool { return o == "allow" || o == "deny" }

// appendLocked extends the hash chain; the caller holds m.mu. The outcome check
// mirrors the database CHECK constraint so both stores reject the same input.
func (m *MemStore) appendLocked(e AuditEntry) error {
	if !validOutcome(e.Outcome) {
		return fmt.Errorf("%w: invalid audit outcome %q", ErrAuditWrite, e.Outcome)
	}
	e.ID = len(m.audit) + 1
	e.TS = NormalizeTS(e.TS)
	if n := len(m.audit); n > 0 {
		e.PrevHash = m.audit[n-1].Hash
	}
	e.Hash = ChainHash(e.PrevHash, e)
	m.audit = append(m.audit, e)
	return nil
}

func (m *MemStore) CreateRequest(_ context.Context, r *Request, audit func(Request) AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := fmt.Sprintf("req-%04d", m.next+1)
	cp := *r
	cp.ID = id
	if audit != nil {
		if err := m.appendLocked(audit(cp)); err != nil {
			return err // nothing was stored
		}
	}
	m.next++
	r.ID = id
	m.reqs[id] = &cp
	return nil
}

func (m *MemStore) GetRequest(_ context.Context, id string) (Request, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.reqs[id]
	if !ok {
		return Request{}, false, nil
	}
	return clone(*r), true, nil
}

func (m *MemStore) UpdateRequest(_ context.Context, id string, fn func(*Request) error, audit func(Request) *AuditEntry) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.reqs[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	work := clone(*cur)
	if err := fn(&work); err != nil {
		return Request{}, err
	}
	if audit != nil {
		if e := audit(clone(work)); e != nil {
			if err := m.appendLocked(*e); err != nil {
				return Request{}, err // the update is not applied
			}
		}
	}
	m.reqs[id] = &work
	return clone(work), nil
}

// ordered returns the requests in creation order; the caller holds the lock.
func (m *MemStore) ordered(keep func(*Request) bool) []Request {
	out := make([]Request, 0, len(m.reqs))
	for i := 1; i <= m.next; i++ {
		if r, ok := m.reqs[fmt.Sprintf("req-%04d", i)]; ok && keep(r) {
			out = append(out, clone(*r))
		}
	}
	return out
}

func (m *MemStore) ListRequestsFor(_ context.Context, tenant string, limit int) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.ordered(func(r *Request) bool { return tenant == "" || r.Tenant == tenant })
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *MemStore) ListActive(_ context.Context) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ordered(func(r *Request) bool { return r.Status == PendingApproval || r.Status == Approved }), nil
}

func (m *MemStore) ListActiveFor(_ context.Context, tenant string) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ordered(func(r *Request) bool {
		return r.Tenant == tenant && (r.Status == PendingApproval || r.Status == Approved)
	}), nil
}

func (m *MemStore) AppendAudit(_ context.Context, e AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appendLocked(e)
}

func (m *MemStore) ListAuditAfter(_ context.Context, afterID, limit int) ([]AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AuditEntry
	for _, e := range m.audit {
		if e.ID > afterID {
			out = append(out, e)
			if limit > 0 && len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemStore) ListAuditForRequest(_ context.Context, id string, limit int) ([]AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []AuditEntry
	for _, e := range m.audit {
		if e.RequestID == id {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *MemStore) ListAuditNewest(_ context.Context, limit int) ([]AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	from := 0
	if limit > 0 && len(m.audit) > limit {
		from = len(m.audit) - limit
	}
	return append([]AuditEntry(nil), m.audit[from:]...), nil
}

func (m *MemStore) TierOf(_ context.Context, tenant string) (string, bool, error) {
	t, ok := m.tiers[tenant]
	return t, ok, nil
}

func clone(r Request) Request {
	r.Approvers = append([]string(nil), r.Approvers...)
	return r
}

func (m *MemStore) AddRevocation(_ context.Context, e revoke.Entry, audit AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.appendLocked(audit); err != nil {
		return err
	}
	m.revs = append(m.revs, e)
	return nil
}

func (m *MemStore) ListRevocations(_ context.Context) ([]revoke.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []revoke.Entry
	for _, e := range m.revs {
		if e.Expires.After(time.Now()) {
			out = append(out, e)
		}
	}
	return out, nil
}
