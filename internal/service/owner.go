package service

import (
	"context"

	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// OwnerStore is an optional capability of a Store: a durable record of which requests InfraPilot
// itself set out to create. Without it a resource that merely has the approved name looks the same as
// one InfraPilot made, and a later repair would rewrite it and a retirement would delete it, though
// a person made it first. A store without this capability treats every approved request as owned.
type OwnerStore interface {
	// MarkOwned records that InfraPilot is about to create the resource for this request. Idempotent.
	MarkOwned(ctx context.Context, id string) error
	// Owned lists the active requests (pending or approved) InfraPilot created, or is known to have created.
	Owned(ctx context.Context) (map[string]bool, error)
}

// ownedSet is the owned request ids, or nil when the store keeps no record (then everything is owned).
func (s *Service) ownedSet(ctx context.Context) (map[string]bool, error) {
	os, ok := s.store.(OwnerStore)
	if !ok {
		return nil, nil
	}
	return os.Owned(ctx)
}

func isOwned(set map[string]bool, id string) bool { return set == nil || set[id] }

// Own implements reconciler.OwnerRecorder.
func (a ApprovedSource) Own(ctx context.Context, id string) error {
	if os, ok := a.s.store.(OwnerStore); ok {
		return os.MarkOwned(ctx, id)
	}
	return nil
}

var _ reconciler.OwnerRecorder = ApprovedSource{}

func (m *MemStore) MarkOwned(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.owned == nil {
		m.owned = map[string]bool{}
	}
	m.owned[id] = true
	return nil
}

func (m *MemStore) Owned(context.Context) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]bool, len(m.owned))
	for k := range m.owned {
		out[k] = true
	}
	return out, nil
}

func (s *PGStore) MarkOwned(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO resource_owner(request_id) VALUES ($1) ON CONFLICT DO NOTHING`, id)
	return err
}

func (s *PGStore) Owned(ctx context.Context) (map[string]bool, error) {
	// Only requests that can still be acted on: the table keeps a row for every request ever made,
	// and the reconciler reads it several times a pass, so reading all of it would grow without bound.
	rows, err := s.pool.Query(ctx, `SELECT o.request_id FROM resource_owner o JOIN requests r ON r.id = o.request_id WHERE r.status IN ('pending_approval','approved')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
