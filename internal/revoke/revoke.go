// Package revoke holds the token revocation list and the cache every request
// consults. A token can be revoked individually (by its jti) or a subject can be
// cut off wholesale: every token issued to them up to a moment in time stops
// working, and tokens issued afterwards are fine, so access can be restored by
// issuing a new one.
//
// Entries only need to live as long as a token could: once Retention has
// passed, any token the entry could have covered has expired by itself, so the
// list stays small.
package revoke

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// Retention is how long an entry is kept. It must be at least the longest token
// lifetime plus clock skew (a test pins this against auth.MaxTTL).
const Retention = 24*time.Hour + 5*time.Minute

const (
	KindJTI     = "jti"
	KindSubject = "subject"
)

// Entry is one revocation.
type Entry struct {
	Kind    string    `json:"kind"`             // jti | subject
	Key     string    `json:"key"`              // the token id or the subject
	Cutoff  time.Time `json:"cutoff,omitempty"` // subject: tokens issued at or before this are revoked
	Expires time.Time `json:"expires"`
	By      string    `json:"by"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

type snapshot struct {
	jti map[string]bool
	sub map[string]time.Time // subject -> latest cutoff
}

// Cache is the in-memory view checked on every request, refreshed from the
// shared store. Checking never touches the network.
type Cache struct {
	load   func(ctx context.Context) ([]Entry, error)
	now    func() time.Time
	snap   atomic.Pointer[snapshot]
	lastOK atomic.Int64 // unix nanos of the last successful refresh
}

func NewCache(load func(ctx context.Context) ([]Entry, error)) *Cache {
	c := &Cache{load: load, now: time.Now}
	c.snap.Store(&snapshot{jti: map[string]bool{}, sub: map[string]time.Time{}})
	return c
}

// Revoked reports whether a token with this id, subject and issue time is
// revoked. Issue time is compared in whole seconds, as tokens carry it.
func (c *Cache) Revoked(jti, sub string, iat time.Time) bool {
	s := c.snap.Load()
	if s.jti[jti] {
		return true
	}
	if cut, ok := s.sub[sub]; ok && iat.Unix() <= cut.Unix() {
		return true
	}
	return false
}

// Refresh replaces the snapshot from the store. On error the previous snapshot
// stays in force: a database blip must not un-revoke anyone.
func (c *Cache) Refresh(ctx context.Context) error {
	es, err := c.load(ctx)
	if err != nil {
		return err
	}
	s := &snapshot{jti: map[string]bool{}, sub: map[string]time.Time{}}
	now := c.now()
	for _, e := range es {
		if !e.Expires.After(now) {
			continue
		}
		switch e.Kind {
		case KindJTI:
			s.jti[e.Key] = true
		case KindSubject:
			if e.Cutoff.After(s.sub[e.Key]) {
				s.sub[e.Key] = e.Cutoff
			}
		}
	}
	c.snap.Store(s)
	c.lastOK.Store(now.UnixNano())
	return nil
}

// LastRefresh is when the cache last matched the store (zero if never).
func (c *Cache) LastRefresh() time.Time {
	n := c.lastOK.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// Watch refreshes every interval until ctx ends and reports each outcome, so a
// stale cache can be alerted on (a revocation made on another replica takes up
// to one interval to arrive, and longer while the store is unreachable).
func (c *Cache) Watch(ctx context.Context, every time.Duration, log *slog.Logger, report func(ok bool)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := c.Refresh(ctx)
		if err != nil {
			log.Error("revocation refresh failed; keeping previous list", "err", err)
		}
		if report != nil {
			report(err == nil)
		}
	}
}
