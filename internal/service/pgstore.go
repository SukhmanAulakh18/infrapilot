package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema is applied idempotently by Migrate. The audit table is append-only:
// a trigger rejects UPDATE, DELETE and TRUNCATE, so even a compromised
// application role cannot rewrite history (a superuser still can: see
// SECURITY.md). Production should additionally REVOKE UPDATE, DELETE.
const Schema = `
CREATE TABLE IF NOT EXISTS tenants (
  id   text PRIMARY KEY,
  tier text NOT NULL
);
CREATE SEQUENCE IF NOT EXISTS request_seq;
CREATE TABLE IF NOT EXISTS requests (
  id        text PRIMARY KEY,
  tenant    text NOT NULL REFERENCES tenants(id),
  requester text NOT NULL,
  spec      jsonb NOT NULL,
  status    text NOT NULL,
  approvers text[] NOT NULL DEFAULT '{}',
  needed    int NOT NULL,
  created   timestamptz NOT NULL,
  expires   timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS requests_tenant_idx ON requests(tenant);
CREATE INDEX IF NOT EXISTS requests_active_idx ON requests(created, id) WHERE status IN ('pending_approval','approved');
CREATE TABLE IF NOT EXISTS audit (
  id         bigserial PRIMARY KEY,
  ts         timestamptz NOT NULL,
  actor      text NOT NULL,
  action     text NOT NULL,
  target     text NOT NULL,
  outcome    text NOT NULL CHECK (outcome IN ('allow','deny')),
  request_id text NOT NULL DEFAULT '',
  detail     text NOT NULL DEFAULT '',
  prev_hash  text NOT NULL DEFAULT '',
  hash       text NOT NULL DEFAULT ''
);
DROP INDEX IF EXISTS audit_request_idx;
CREATE INDEX IF NOT EXISTS audit_request_id_idx ON audit(request_id, id);
CREATE TABLE IF NOT EXISTS revocations (
  id      bigserial PRIMARY KEY,
  kind    text NOT NULL CHECK (kind IN ('jti','subject')),
  key     text NOT NULL,
  cutoff  timestamptz,
  expires timestamptz NOT NULL,
  by      text NOT NULL,
  reason  text NOT NULL DEFAULT '',
  at      timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS revocations_expires_idx ON revocations(expires);
CREATE TABLE IF NOT EXISTS backend_state (
  request_id text PRIMARY KEY,
  state      text NOT NULL,
  diffs      text[] NOT NULL DEFAULT '{}',
  checked    timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS request_access (
  request_id text PRIMARY KEY,
  hash       text NOT NULL,
  issued_by  text NOT NULL,
  issued     timestamptz NOT NULL,
  applied    timestamptz
);
DO $$
BEGIN
  IF to_regclass('resource_owner') IS NULL THEN
    CREATE TABLE resource_owner (request_id text PRIMARY KEY, marked timestamptz NOT NULL DEFAULT now());
    -- Everything approved before this record existed was made by InfraPilot, as far as anyone knows.
    INSERT INTO resource_owner(request_id) SELECT id FROM requests WHERE status NOT IN ('pending_approval','declined','expired');
  END IF;
END $$;
ALTER TABLE requests ADD COLUMN IF NOT EXISTS repair_of text NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN IF NOT EXISTS retire_of text NOT NULL DEFAULT '';
ALTER TABLE requests ADD COLUMN IF NOT EXISTS adopt boolean NOT NULL DEFAULT false;
ALTER TABLE audit ADD COLUMN IF NOT EXISTS prev_hash text NOT NULL DEFAULT '';
ALTER TABLE audit ADD COLUMN IF NOT EXISTS hash text NOT NULL DEFAULT '';
CREATE OR REPLACE FUNCTION audit_append_only() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'audit is append-only';
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS audit_no_update ON audit;
CREATE TRIGGER audit_no_update BEFORE UPDATE OR DELETE ON audit
  FOR EACH ROW EXECUTE FUNCTION audit_append_only();
DROP TRIGGER IF EXISTS audit_no_truncate ON audit;
CREATE TRIGGER audit_no_truncate BEFORE TRUNCATE ON audit
  FOR EACH STATEMENT EXECUTE FUNCTION audit_append_only();
`

type PGStore struct{ pool *pgxpool.Pool }

// NewPGStore connects and applies the schema.
func NewPGStore(ctx context.Context, dsn string) (*PGStore, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	if err := migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &PGStore{pool}, nil
}

// schemaID identifies this exact Schema text. It is stored once the schema is applied,
// so it changes (and the schema is applied again) whenever Schema is edited, with no
// version number to forget to bump.
func schemaID() string {
	h := sha256.Sum256([]byte(Schema))
	return hex.EncodeToString(h[:])
}

// migrate brings the database to Schema, and does nothing at all when it already is.
//
// Every process runs this at start. Even a no-op ALTER TABLE takes the strongest
// table lock before it looks, queueing every other query behind any open transaction
// on the table, so a rolling deploy could stall all users. A database already at this
// schema is therefore found by a plain read and left alone. When a change is needed
// it runs under a transaction-level advisory lock (replicas that boot together on a
// fresh database would otherwise race inside CREATE TABLE IF NOT EXISTS) and under a
// lock_timeout: a migration that cannot get its locks fails and the process restarts,
// rather than silently blocking the database.
func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	id := schemaID()
	if current(ctx, pool) == id {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7000)`); err != nil {
		return err
	}
	if current(ctx, tx) == id { // another replica finished while we waited for the lock
		return nil
	}
	if _, err := tx.Exec(ctx, Schema); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_version (id int PRIMARY KEY CHECK (id = 1), schema text NOT NULL)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_version (id, schema) VALUES (1, $1) ON CONFLICT (id) DO UPDATE SET schema = EXCLUDED.schema`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// current is the schema id recorded in the database, or "" if there is none yet.
func current(ctx context.Context, q queryer) string {
	// Ask whether the table exists first: selecting from a missing table would abort
	// the surrounding transaction.
	var has bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('schema_version') IS NOT NULL`).Scan(&has); err != nil || !has {
		return ""
	}
	var id string
	if err := q.QueryRow(ctx, `SELECT schema FROM schema_version WHERE id = 1`).Scan(&id); err != nil {
		return ""
	}
	return id
}

// LockSubmit takes a Postgres advisory lock on a dedicated connection. It is a
// session lock, so if this process dies the database releases it by itself.
func (s *PGStore) LockSubmit(ctx context.Context) (func(), error) {
	c, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, `SELECT pg_advisory_lock(7002)`); err != nil {
		c.Release()
		return nil, err
	}
	return func() {
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := c.Exec(uctx, `SELECT pg_advisory_unlock(7002)`); err != nil {
			c.Conn().Close(uctx) // closing the session releases the lock
		}
		c.Release()
	}, nil
}

func (s *PGStore) Close() { s.pool.Close() }

// UpsertTenant seeds or changes a tenant's tier (an operator action).
func (s *PGStore) UpsertTenant(ctx context.Context, id, tier string) error {
	if err := policy.ValidTenantID(id); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO tenants(id,tier) VALUES($1,$2)
		ON CONFLICT (id) DO UPDATE SET tier=EXCLUDED.tier`, id, tier)
	return err
}

func (s *PGStore) TierOf(ctx context.Context, tenant string) (string, bool, error) {
	var tier string
	err := s.pool.QueryRow(ctx, `SELECT tier FROM tenants WHERE id=$1`, tenant).Scan(&tier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return tier, err == nil, err
}

const cols = `id, tenant, requester, spec, status, approvers, needed, created, expires, repair_of, retire_of, adopt`

type scanner interface{ Scan(dest ...any) error }

func scan(row scanner) (Request, error) {
	var r Request
	var spec []byte
	var status string
	if err := row.Scan(&r.ID, &r.Tenant, &r.Requester, &spec, &status, &r.Approvers, &r.Needed, &r.Created, &r.Expires, &r.RepairOf, &r.RetireOf, &r.Adopt); err != nil {
		return Request{}, err
	}
	r.Status = Status(status)
	if err := json.Unmarshal(spec, &r.Spec); err != nil {
		return Request{}, fmt.Errorf("decode spec: %w", err)
	}
	if r.Approvers == nil {
		r.Approvers = []string{}
	}
	return r, nil
}

func (s *PGStore) CreateRequest(ctx context.Context, r *Request, audit func(Request) AuditEntry) error {
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT nextval('request_seq')`).Scan(&n); err != nil {
		return err
	}
	r.ID = fmt.Sprintf("req-%04d", n)
	spec, err := json.Marshal(r.Spec)
	if err != nil {
		return err
	}
	if r.Approvers == nil {
		r.Approvers = []string{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err = tx.Exec(ctx, `INSERT INTO requests(`+cols+`) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		r.ID, r.Tenant, r.Requester, spec, string(r.Status), r.Approvers, r.Needed, r.Created, r.Expires, r.RepairOf, r.RetireOf, r.Adopt); err != nil {
		return err
	}
	if audit != nil {
		if err := appendAuditTx(ctx, tx, audit(*r)); err != nil {
			return err // the INSERT rolls back with the transaction
		}
	}
	return tx.Commit(ctx)
}

func (s *PGStore) GetRequest(ctx context.Context, id string) (Request, bool, error) {
	r, err := scan(s.pool.QueryRow(ctx, `SELECT `+cols+` FROM requests WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, false, nil
	}
	return r, err == nil, err
}

// UpdateRequest locks the row (SELECT ... FOR UPDATE) for the duration of fn,
// so concurrent approvals serialize even across API replicas.
func (s *PGStore) UpdateRequest(ctx context.Context, id string, fn func(*Request) error, audit func(Request) *AuditEntry) (Request, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Request{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	r, err := scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM requests WHERE id=$1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, err
	}
	if err := fn(&r); err != nil {
		return Request{}, err
	}
	spec, err := json.Marshal(r.Spec)
	if err != nil {
		return Request{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE requests SET spec=$2, status=$3, approvers=$4 WHERE id=$1`,
		id, spec, string(r.Status), r.Approvers); err != nil {
		return Request{}, err
	}
	if audit != nil {
		if e := audit(r); e != nil {
			if err := appendAuditTx(ctx, tx, *e); err != nil {
				return Request{}, err // the UPDATE rolls back with the transaction
			}
		}
	}
	return r, tx.Commit(ctx)
}

func collectRequests(rows pgx.Rows) ([]Request, error) {
	defer rows.Close()
	var out []Request
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) ListRequestsFor(ctx context.Context, tenant string, limit int) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cols+` FROM (
		SELECT `+cols+` FROM requests WHERE ($1 = '' OR tenant = $1)
		ORDER BY created DESC, id DESC LIMIT CASE WHEN $2 > 0 THEN $2 END) newest
		ORDER BY created, id`, tenant, limit)
	if err != nil {
		return nil, err
	}
	return collectRequests(rows)
}

func (s *PGStore) ListActive(ctx context.Context) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cols+` FROM requests WHERE status IN ('pending_approval','approved') ORDER BY created, id`)
	if err != nil {
		return nil, err
	}
	return collectRequests(rows)
}

func (s *PGStore) ListActiveFor(ctx context.Context, tenant string) ([]Request, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+cols+` FROM requests WHERE tenant = $1 AND status IN ('pending_approval','approved') ORDER BY created, id`, tenant)
	if err != nil {
		return nil, err
	}
	return collectRequests(rows)
}

// appendAuditTx extends the hash chain inside tx. An advisory transaction lock
// serializes appenders so two replicas cannot both link to the same previous
// entry; it is held until the surrounding transaction ends.
func appendAuditTx(ctx context.Context, tx pgx.Tx, e AuditEntry) error {
	if !validOutcome(e.Outcome) {
		return fmt.Errorf("%w: invalid audit outcome %q", ErrAuditWrite, e.Outcome)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(7001)`); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	var prev string
	err := tx.QueryRow(ctx, `SELECT hash FROM audit ORDER BY id DESC LIMIT 1`).Scan(&prev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	e.TS = NormalizeTS(e.TS)
	e.PrevHash = prev
	e.Hash = ChainHash(prev, e)
	if _, err := tx.Exec(ctx, `INSERT INTO audit(ts,actor,action,target,outcome,request_id,detail,prev_hash,hash)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, e.TS, e.Actor, e.Action, e.Target, e.Outcome, e.RequestID, e.Detail, e.PrevHash, e.Hash); err != nil {
		return fmt.Errorf("%w: %v", ErrAuditWrite, err)
	}
	return nil
}

// AppendAudit writes a standalone audit entry (denials, reads) in its own transaction.
func (s *PGStore) AppendAudit(ctx context.Context, e AuditEntry) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if err := appendAuditTx(ctx, tx, e); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const auditCols = `id,ts,actor,action,target,outcome,request_id,detail,prev_hash,hash`

func collectAudit(rows pgx.Rows) ([]AuditEntry, error) {
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.TS, &e.Actor, &e.Action, &e.Target, &e.Outcome, &e.RequestID, &e.Detail, &e.PrevHash, &e.Hash); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PGStore) ListAuditAfter(ctx context.Context, afterID, limit int) ([]AuditEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+auditCols+` FROM audit WHERE id > $1 ORDER BY id LIMIT CASE WHEN $2 > 0 THEN $2 END`, afterID, limit)
	if err != nil {
		return nil, err
	}
	return collectAudit(rows)
}

func (s *PGStore) ListAuditForRequest(ctx context.Context, id string, limit int) ([]AuditEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+auditCols+` FROM (SELECT `+auditCols+` FROM audit WHERE request_id=$1 ORDER BY id DESC LIMIT CASE WHEN $2 > 0 THEN $2 END) newest ORDER BY id`, id, limit)
	if err != nil {
		return nil, err
	}
	return collectAudit(rows)
}

func (s *PGStore) ListAuditNewest(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+auditCols+` FROM (SELECT `+auditCols+` FROM audit ORDER BY id DESC LIMIT CASE WHEN $1 > 0 THEN $1 END) newest ORDER BY id`, limit)
	if err != nil {
		return nil, err
	}
	return collectAudit(rows)
}

func (s *PGStore) AddRevocation(ctx context.Context, e revoke.Entry, audit AuditEntry) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	var cutoff *time.Time
	if e.Kind == revoke.KindSubject {
		cutoff = &e.Cutoff
	}
	if _, err := tx.Exec(ctx, `INSERT INTO revocations(kind,key,cutoff,expires,by,reason,at) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		e.Kind, e.Key, cutoff, e.Expires, e.By, e.Reason, e.At); err != nil {
		return err
	}
	if err := appendAuditTx(ctx, tx, audit); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) ListRevocations(ctx context.Context) ([]revoke.Entry, error) {
	rows, err := s.pool.Query(ctx, `SELECT kind,key,cutoff,expires,by,reason,at FROM revocations WHERE expires > now() ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []revoke.Entry
	for rows.Next() {
		var e revoke.Entry
		var cutoff *time.Time
		if err := rows.Scan(&e.Kind, &e.Key, &cutoff, &e.Expires, &e.By, &e.Reason, &e.At); err != nil {
			return nil, err
		}
		if cutoff != nil {
			e.Cutoff = *cutoff
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Ping checks that the database answers.
func (s *PGStore) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }
