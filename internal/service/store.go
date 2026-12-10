package service

import (
	"context"
	"fmt"
	"sync"
)

// Store is the persistence boundary. UpdateRequest must be an atomic
// read-modify-write so concurrent approvals (even across API replicas)
// cannot both pass a check against stale state.
type Store interface {
	// CreateRequest assigns r.ID and stores r.
	CreateRequest(ctx context.Context, r *Request) error
	GetRequest(ctx context.Context, id string) (Request, bool, error)
	// UpdateRequest runs fn on the current row under a lock; if fn returns
	// an error nothing is written and the error is returned unchanged.
	UpdateRequest(ctx context.Context, id string, fn func(*Request) error) (Request, error)
	ListRequests(ctx context.Context) ([]Request, error)
	AppendAudit(ctx context.Context, e AuditEntry) error
	ListAudit(ctx context.Context) ([]AuditEntry, error)
	TierOf(ctx context.Context, tenant string) (string, bool, error)
}

// SubmitLocker is an optional Store capability: a lock shared by every API
// replica that serializes "check capacity, then reserve". Without it, two
// replicas could each see room for a request that together overflow the cluster.
type SubmitLocker interface {
	LockSubmit(ctx context.Context) (unlock func(), err error)
}

// MemStore is the in-memory Store used by tests and single-process dev.
type MemStore struct {
	mu    sync.Mutex
	tiers map[string]string
	reqs  map[string]*Request
	next  int
	audit []AuditEntry
}

func NewMemStore(tenantTiers map[string]string) *MemStore {
	return &MemStore{tiers: tenantTiers, reqs: map[string]*Request{}}
}

func (m *MemStore) CreateRequest(_ context.Context, r *Request) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	r.ID = fmt.Sprintf("req-%04d", m.next)
	cp := *r
	m.reqs[r.ID] = &cp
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

func (m *MemStore) UpdateRequest(_ context.Context, id string, fn func(*Request) error) (Request, error) {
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
	m.reqs[id] = &work
	return clone(work), nil
}

func (m *MemStore) ListRequests(_ context.Context) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Request, 0, len(m.reqs))
	for i := 1; i <= m.next; i++ {
		if r, ok := m.reqs[fmt.Sprintf("req-%04d", i)]; ok {
			out = append(out, clone(*r))
		}
	}
	return out, nil
}

func (m *MemStore) AppendAudit(_ context.Context, e AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e.ID = len(m.audit) + 1
	e.TS = NormalizeTS(e.TS)
	if n := len(m.audit); n > 0 {
		e.PrevHash = m.audit[n-1].Hash
	}
	e.Hash = ChainHash(e.PrevHash, e)
	m.audit = append(m.audit, e)
	return nil
}

func (m *MemStore) ListAudit(_ context.Context) ([]AuditEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]AuditEntry(nil), m.audit...), nil
}

func (m *MemStore) TierOf(_ context.Context, tenant string) (string, bool, error) {
	t, ok := m.tiers[tenant]
	return t, ok, nil
}

func clone(r Request) Request {
	r.Approvers = append([]string(nil), r.Approvers...)
	return r
}
