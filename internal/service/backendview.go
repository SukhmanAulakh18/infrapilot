package service

import (
	"context"
	"sort"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// NotChecked is the state of an approved resource the reconciler has not looked at yet.
const NotChecked = "not_checked"

// Observed is what the reconciler last saw of one resource on the platform itself.
type Observed struct {
	State   string
	Diffs   []string
	Checked time.Time
}

// ViewStore is an optional Store capability: keep what the reconciler observed.
// Without it the backend view still works and says nothing has been checked.
type ViewStore interface {
	// SaveObserved upserts obs. With prune it also deletes every record not in obs.
	SaveObserved(ctx context.Context, obs []reconciler.Observation, at time.Time, prune bool) error
	ListObserved(ctx context.Context) (map[string]Observed, error)
}

// ViewSource adapts the service to reconciler.ViewSink.
type ViewSource struct{ s *Service }

func (s *Service) ViewSource() reconciler.ViewSink { return ViewSource{s} }

func (v ViewSource) Record(ctx context.Context, obs []reconciler.Observation, prune bool) error {
	vs, ok := v.s.store.(ViewStore)
	if !ok {
		return nil
	}
	return vs.SaveObserved(ctx, obs, v.s.now(), prune)
}

// BackendLine is one approved resource set against what is on the platform.
type BackendLine struct {
	RequestID string     `json:"request_id"`
	Tenant    string     `json:"tenant"`
	Name      string     `json:"name"`
	Type      string     `json:"type"`
	Env       string     `json:"env"`
	State     string     `json:"state"`           // in_sync, drifted, missing, unmanaged, unknown or not_checked
	Diffs     []string   `json:"diffs,omitempty"` // what differs, when drifted
	Checked   *time.Time `json:"checked_at,omitempty"`
}

// BackendView is approved state against live state, for the resources the caller may read.
type BackendView struct {
	Lines  []BackendLine  `json:"resources"`
	Counts map[string]int `json:"counts"`
	// Stale is set when the newest observation is old. A dead reconciler would otherwise
	// leave the last good picture on screen for ever.
	Stale bool `json:"stale"`
}

// staleAfter is how old the newest observation may be before the view says so: well
// past one full sweep at the default settings (20 passes of 15 s).
const staleAfter = 15 * time.Minute

// desiredOf is the requests that should exist on the platform: approved, not a repair
// or retirement itself, and not approved for deletion.
func desiredOf(rs []Request) []Request {
	retiring := map[string]bool{}
	for _, r := range rs {
		if r.Status == Approved && r.RetireOf != "" {
			retiring[r.RetireOf] = true
		}
	}
	var out []Request
	for _, r := range rs {
		if r.Status == Approved && !r.oneShot() && !retiring[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// BackendView compares what was approved with what the reconciler last found on Kafka,
// Elasticsearch and Redis. It writes no audit entry: the console polls it.
func (s *Service) BackendView(ctx context.Context, p rbac.Principal) (BackendView, error) {
	tenant := p.TenantID
	if rbac.Authorize(p, rbac.ReadResources, "", "") == nil {
		tenant = "" // an all-tenant role
	} else if p.TenantID == "" {
		return BackendView{Lines: []BackendLine{}, Counts: map[string]int{}}, nil
	}
	var rs []Request
	var err error
	if tenant == "" {
		rs, err = s.store.ListActive(ctx)
	} else {
		rs, err = s.store.ListActiveFor(ctx, tenant)
	}
	if err != nil {
		return BackendView{}, err
	}
	var seen map[string]Observed
	if vs, ok := s.store.(ViewStore); ok {
		if seen, err = vs.ListObserved(ctx); err != nil {
			return BackendView{}, err
		}
	}
	v := BackendView{Lines: []BackendLine{}, Counts: map[string]int{}}
	var newest time.Time
	for _, r := range desiredOf(rs) {
		if rbac.Authorize(p, rbac.ReadResources, r.Tenant, "") != nil {
			continue
		}
		l := BackendLine{RequestID: r.ID, Tenant: r.Tenant, Name: r.Spec.Name, Type: string(r.Spec.Type), Env: string(r.Spec.Env), State: NotChecked}
		if o, ok := seen[r.ID]; ok {
			c := o.Checked
			l.State, l.Diffs, l.Checked = o.State, o.Diffs, &c
			if c.After(newest) {
				newest = c
			}
		}
		v.Counts[l.State]++
		v.Lines = append(v.Lines, l)
	}
	// Worst first: what needs a person leads the list.
	rank := map[string]int{reconciler.DriftedState: 0, reconciler.Missing: 1, reconciler.Unknown: 2, NotChecked: 3, reconciler.InSync: 4}
	sort.SliceStable(v.Lines, func(i, j int) bool { return rank[v.Lines[i].State] < rank[v.Lines[j].State] })
	v.Stale = len(v.Lines) > 0 && (newest.IsZero() || s.now().Sub(newest) > staleAfter)
	return v, nil
}

// SaveObserved implements ViewStore.
func (m *MemStore) SaveObserved(_ context.Context, obs []reconciler.Observation, at time.Time, prune bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string]Observed{}
	}
	keep := map[string]bool{}
	for _, o := range obs {
		keep[o.ID] = true
		m.seen[o.ID] = Observed{State: o.State, Diffs: append([]string(nil), o.Diffs...), Checked: at}
	}
	if prune {
		for id := range m.seen {
			if !keep[id] {
				delete(m.seen, id)
			}
		}
	}
	return nil
}

// ListObserved implements ViewStore.
func (m *MemStore) ListObserved(context.Context) (map[string]Observed, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]Observed, len(m.seen))
	for id, o := range m.seen {
		out[id] = o
	}
	return out, nil
}

// SaveObserved implements ViewStore.
func (s *PGStore) SaveObserved(ctx context.Context, obs []reconciler.Observation, at time.Time, prune bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // a no-op after Commit
	ids := make([]string, 0, len(obs))
	for _, o := range obs {
		ids = append(ids, o.ID)
		diffs := o.Diffs
		if diffs == nil {
			diffs = []string{}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO backend_state (request_id, state, diffs, checked) VALUES ($1,$2,$3,$4)
			ON CONFLICT (request_id) DO UPDATE SET state = EXCLUDED.state, diffs = EXCLUDED.diffs, checked = EXCLUDED.checked`,
			o.ID, o.State, diffs, at); err != nil {
			return err
		}
	}
	if prune {
		if _, err := tx.Exec(ctx, `DELETE FROM backend_state WHERE NOT (request_id = ANY($1))`, ids); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ListObserved implements ViewStore.
func (s *PGStore) ListObserved(ctx context.Context) (map[string]Observed, error) {
	rows, err := s.pool.Query(ctx, `SELECT request_id, state, diffs, checked FROM backend_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Observed{}
	for rows.Next() {
		var id string
		var o Observed
		if err := rows.Scan(&id, &o.State, &o.Diffs, &o.Checked); err != nil {
			return nil, err
		}
		out[id] = o
	}
	return out, rows.Err()
}
