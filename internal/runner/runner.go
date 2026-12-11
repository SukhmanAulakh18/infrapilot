// Package runner drives the reconciler only while this process is the leader.
// Each time the lock changes hands the fencing token changes, and a fresh
// Reconciler is built for the new term so stale retry counters and dead-letter
// state never carry across leaderships.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Locker is satisfied by lock.Lock.
type Locker interface {
	Acquire(ctx context.Context) (uint64, error)
	Release(ctx context.Context) error
}

// Run loops until ctx is cancelled. build creates a reconciler for a token.
func Run(ctx context.Context, l Locker, build func(token uint64) *reconciler.Reconciler, interval time.Duration, log *slog.Logger) {
	var cur *reconciler.Reconciler
	var curTok uint64
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		tok, err := l.Acquire(ctx)
		switch {
		case errors.Is(err, lock.ErrNotHeld):
			cur = nil // follower: do nothing
		case err != nil:
			log.Error("lock error; not reconciling", "err", err)
			cur = nil // cannot prove leadership: fail safe
		default:
			if cur == nil || tok != curTok {
				cur, curTok = build(tok), tok
				log.Info("became leader", "fencing_token", tok)
			}
			res, err := cur.Pass(ctx)
			if err != nil {
				log.Error("pass failed", "err", err)
			}
			for _, d := range res.Dead {
				log.Error("DEAD LETTER: needs a human", "request", d.ID, "reason", d.Reason)
			}
			for _, dr := range res.Drifted {
				log.Warn("DRIFT: live settings differ from what was approved (not auto-repaired)", "request", dr.ID, "diffs", dr.Diffs)
			}
			if res.Fenced {
				log.Warn("fenced by a newer leader; standing down")
				cur = nil
			}
			if n := len(res.Repaired); n > 0 {
				log.Info("repaired to approved settings", "count", n, "ids", res.Repaired)
			}
			if n := len(res.Applied); n > 0 {
				log.Info("applied", "count", n, "ids", res.Applied)
			}
		}
		select {
		case <-ctx.Done():
			rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = l.Release(rctx)
			cancel()
			return
		case <-t.C:
		}
	}
}
