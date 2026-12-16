package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Access to a Redis namespace.
//
// A person on the owning team asks for a password in the console. The password is made here from
// 32 random bytes, handed back once, and never written anywhere: only its SHA-256 hash is stored.
// That is safe to keep and to put on Redis, because the password is random and long, so the hash
// cannot be reversed. The reconciler turns the hash into a Redis ACL user that can touch only the
// approved key prefix with the approved commands. Asking again replaces the password: the old one
// stops working when the reconciler next runs.
//
// Only a person can ask. An agent may propose a request, never receive a credential.

// Access is the password hash issued for one approved resource.
type Access struct {
	RequestID string
	Hash      string // SHA-256 of the password, lower-case hex
	IssuedBy  string
	Issued    time.Time
	// Applied is when the reconciler put this exact hash on the platform; nil while it is pending.
	Applied *time.Time
}

// AccessStore is an optional capability of a Store. A store without it cannot issue access.
type AccessStore interface {
	// PutAccess stores a (replacing any earlier one, which makes it pending again) and writes
	// the audit entry in the same transaction.
	PutAccess(ctx context.Context, a Access, audit AuditEntry) error
	GetAccess(ctx context.Context, requestID string) (Access, bool, error)
	ListAccess(ctx context.Context) (map[string]Access, error)
	// MarkAccessApplied records that hash is live. It changes nothing if a newer password was
	// issued meanwhile (the hash no longer matches).
	MarkAccessApplied(ctx context.Context, requestID, hash string, at time.Time) error
}

var errNoAccessStore = errors.New("access: this store cannot hold credentials")

// Credential is what the person is shown, once. Password is not stored anywhere.
type Credential struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	KeyPattern string `json:"key_pattern"`
	Pending    bool   `json:"pending"` // the platform applies it within a pass or two
}

// AccessInfo says where a namespace's access stands, without any secret.
type AccessInfo struct {
	State      string     `json:"state"` // none, pending or ready
	Username   string     `json:"username"`
	KeyPattern string     `json:"key_pattern"`
	IssuedBy   string     `json:"issued_by,omitempty"`
	Issued     *time.Time `json:"issued_at,omitempty"`
}

// accessible checks that the caller may deal with access to this request: a human on the owning team,
// and an approved Redis namespace that is not itself a repair or retirement.
func (s *Service) accessible(ctx context.Context, p rbac.Principal, id, action string) (*Request, AccessStore, error) {
	if p.Kind != rbac.KindHuman {
		if err := s.log(ctx, p.Subject, action, id, "deny", id, "not a person"); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("%w: only a person can ask for a password; an agent may propose, never receive a credential", rbac.ErrDenied)
	}
	orig, err := s.get(ctx, p, id)
	if err != nil {
		return nil, nil, err
	}
	deny := func(detail string, err error) (*Request, AccessStore, error) {
		if lerr := s.log(ctx, p.Subject, action, orig.Spec.Name, "deny", id, detail); lerr != nil {
			return nil, nil, lerr
		}
		return nil, nil, err
	}
	if p.TenantID != orig.Tenant || rbac.Authorize(p, rbac.CreateRequest, orig.Tenant, renv(orig.Spec.Env)) != nil {
		return deny("not on the owning team", fmt.Errorf("%w: only the team that owns this namespace can ask for access to it", rbac.ErrDenied))
	}
	if orig.Spec.Type != policy.Redis || orig.oneShot() || orig.Status != Approved {
		return deny("not an approved redis namespace", fmt.Errorf("%w: access is for an approved Redis namespace (this request is %s %s)", ErrConflict, orig.Spec.Type, orig.Status))
	}
	as, ok := s.store.(AccessStore)
	if !ok {
		return nil, nil, errNoAccessStore
	}
	return orig, as, nil
}

// IssueAccess makes a new password for the namespace and returns it. This is the only time it exists in
// the clear on the server; nothing logs it, and the audit entry names the user, never the password.
func (s *Service) IssueAccess(ctx context.Context, p rbac.Principal, id string) (*Credential, error) {
	orig, as, err := s.accessible(ctx, p, id, "access.issue")
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	password := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(password))
	user := reconciler.AccessUser(id)
	detail := "password for " + user
	if _, had, err := as.GetAccess(ctx, id); err != nil {
		return nil, err
	} else if had {
		detail += " (replaces the earlier one)"
	}
	if err := as.PutAccess(ctx, Access{RequestID: id, Hash: hex.EncodeToString(sum[:]), IssuedBy: p.Subject, Issued: s.now()},
		s.entry(p.Subject, "access.issue", orig.Spec.Name, "allow", id, detail)); err != nil {
		return nil, err
	}
	return &Credential{Username: user, Password: password, KeyPattern: reconciler.KeyPattern(orig.Spec.Name), Pending: true}, nil
}

// AccessInfo is the state of a namespace's access: whether a password was issued, and whether it is live.
func (s *Service) AccessInfo(ctx context.Context, p rbac.Principal, id string) (AccessInfo, error) {
	r, err := s.get(ctx, p, id)
	if err != nil {
		return AccessInfo{}, err
	}
	out := AccessInfo{State: "none", Username: reconciler.AccessUser(id), KeyPattern: reconciler.KeyPattern(r.Spec.Name)}
	as, ok := s.store.(AccessStore)
	if !ok {
		return out, nil
	}
	a, had, err := as.GetAccess(ctx, id)
	if err != nil || !had {
		return out, err
	}
	out.State, out.IssuedBy = "pending", a.IssuedBy
	issued := a.Issued
	out.Issued = &issued
	if a.Applied != nil {
		out.State = "ready"
	}
	return out, nil
}

// AccessSource adapts issued passwords to reconciler.AccessSource.
type AccessSource struct{ s *Service }

func (s *Service) AccessSource() reconciler.AccessSource { return AccessSource{s} }

// Pending lists passwords issued for live approved namespaces and not yet applied.
func (a AccessSource) Pending(ctx context.Context) ([]reconciler.Grant, error) {
	as, ok := a.s.store.(AccessStore)
	if !ok {
		return nil, nil
	}
	issued, err := as.ListAccess(ctx)
	if err != nil {
		return nil, err
	}
	rs, err := a.s.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	tiers := newTierCache(a.s.store)
	var out []reconciler.Grant
	for _, r := range desiredOf(rs) {
		acc, has := issued[r.ID]
		if !has || acc.Applied != nil || r.Spec.Type != policy.Redis {
			continue
		}
		spec := r.Spec
		if tier, ok, err := tiers.of(ctx, r.Tenant); err != nil {
			return nil, err
		} else if ok {
			spec.Tier = tier
		}
		out = append(out, reconciler.Grant{Desired: reconciler.Desired{ID: r.ID, Spec: spec}, Hash: acc.Hash})
	}
	return out, nil
}

// Granted records that the reconciler applied the hash.
func (a AccessSource) Granted(ctx context.Context, id, hash string) error {
	as, ok := a.s.store.(AccessStore)
	if !ok {
		return errNoAccessStore
	}
	return as.MarkAccessApplied(ctx, id, hash, a.s.now())
}

// appliedHashes is the hash of each applied password by request id, for resources whose state includes access.
func (s *Service) appliedHashes(ctx context.Context) (map[string]string, error) {
	as, ok := s.store.(AccessStore)
	if !ok {
		return nil, nil
	}
	all, err := as.ListAccess(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(all))
	for id, a := range all {
		if a.Applied != nil {
			out[id] = a.Hash
		}
	}
	return out, nil
}

// ---- stores ----------------------------------------------------------------------

func (m *MemStore) PutAccess(_ context.Context, a Access, audit AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.appendLocked(audit); err != nil {
		return err
	}
	if m.access == nil {
		m.access = map[string]Access{}
	}
	a.Applied = nil
	m.access[a.RequestID] = a
	return nil
}

func (m *MemStore) GetAccess(_ context.Context, id string) (Access, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.access[id]
	return a, ok, nil
}

func (m *MemStore) ListAccess(context.Context) (map[string]Access, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]Access, len(m.access))
	for k, v := range m.access {
		out[k] = v
	}
	return out, nil
}

func (m *MemStore) MarkAccessApplied(_ context.Context, id, hash string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.access[id]; ok && a.Hash == hash {
		a.Applied = &at
		m.access[id] = a
	}
	return nil
}

func (s *PGStore) PutAccess(ctx context.Context, a Access, audit AuditEntry) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `INSERT INTO request_access(request_id, hash, issued_by, issued, applied) VALUES ($1,$2,$3,$4,NULL)
		ON CONFLICT (request_id) DO UPDATE SET hash=EXCLUDED.hash, issued_by=EXCLUDED.issued_by, issued=EXCLUDED.issued, applied=NULL`,
		a.RequestID, a.Hash, a.IssuedBy, a.Issued); err != nil {
		return err
	}
	if err := appendAuditTx(ctx, tx, audit); err != nil {
		return err // the password record rolls back with it
	}
	return tx.Commit(ctx)
}

func (s *PGStore) GetAccess(ctx context.Context, id string) (Access, bool, error) {
	var a Access
	err := s.pool.QueryRow(ctx, `SELECT request_id, hash, issued_by, issued, applied FROM request_access WHERE request_id=$1`, id).
		Scan(&a.RequestID, &a.Hash, &a.IssuedBy, &a.Issued, &a.Applied)
	if errors.Is(err, pgx.ErrNoRows) {
		return Access{}, false, nil
	}
	return a, err == nil, err
}

func (s *PGStore) ListAccess(ctx context.Context) (map[string]Access, error) {
	rows, err := s.pool.Query(ctx, `SELECT request_id, hash, issued_by, issued, applied FROM request_access`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Access{}
	for rows.Next() {
		var a Access
		if err := rows.Scan(&a.RequestID, &a.Hash, &a.IssuedBy, &a.Issued, &a.Applied); err != nil {
			return nil, err
		}
		out[a.RequestID] = a
	}
	return out, rows.Err()
}

func (s *PGStore) MarkAccessApplied(ctx context.Context, id, hash string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE request_access SET applied=$3 WHERE request_id=$1 AND hash=$2`, id, hash, at)
	return err
}
