// Package runner drives the reconciler only while this process is the leader.
// Each time the lock changes hands the fencing token changes, and a fresh
// Reconciler is built for the new term so stale retry counters and dead-letter
// state never carry across leaderships.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Locker is satisfied by lock.Lock.
type Locker interface {
	Acquire(ctx context.Context) (uint64, error)
	Release(ctx context.Context) error
}

// Heartbeat records that the loop is making progress, so a liveness probe can
// tell a working process (leader or follower) from one stuck inside a call.
type Heartbeat struct{ last atomic.Int64 }

// Beat marks one completed iteration.
func (h *Heartbeat) Beat() {
	if h != nil {
		h.last.Store(time.Now().UnixNano())
	}
}

// Healthy reports whether an iteration completed within maxAge. Before the
// first one it is healthy for maxAge after start, so slow startup is not killed.
func (h *Heartbeat) Healthy(started time.Time, maxAge time.Duration) bool {
	last := h.last.Load()
	ref := started
	if last != 0 {
		ref = time.Unix(0, last)
	}
	return time.Since(ref) <= maxAge
}

// Handler serves /healthz from a heartbeat.
func (h *Heartbeat) Handler(maxAge time.Duration) http.Handler {
	started := time.Now()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if h.Healthy(started, maxAge) {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "reconcile loop made no progress", http.StatusServiceUnavailable)
	})
	return mux
}

// Observer receives what each iteration did, so metrics can be derived without
// the runner depending on a metrics package. Either field may be nil.
type Observer struct {
	Role func(leader bool)
	Pass func(res reconciler.Result, err error)
}

func (o *Observer) role(l bool) {
	if o != nil && o.Role != nil {
		o.Role(l)
	}
}

func (o *Observer) pass(r reconciler.Result, err error) {
	if o != nil && o.Pass != nil {
		o.Pass(r, err)
	}
}

// Run loops until ctx is cancelled. build creates a reconciler for a token.
func Run(ctx context.Context, l Locker, build func(token uint64) *reconciler.Reconciler, interval time.Duration, log *slog.Logger) {
	RunWithHeartbeat(ctx, l, build, interval, log, nil, nil)
}

// RunWithHeartbeat is Run that also beats hb after every iteration.
func RunWithHeartbeat(ctx context.Context, l Locker, build func(token uint64) *reconciler.Reconciler, interval time.Duration, log *slog.Logger, hb *Heartbeat, obs *Observer) {
	var cur *reconciler.Reconciler
	var curTok uint64
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		tok, err := l.Acquire(ctx)
		switch {
		case errors.Is(err, lock.ErrNotHeld):
			cur = nil // follower: do nothing
			obs.role(false)
		case err != nil:
			log.Error("lock error; not reconciling", "err", err)
			cur = nil // cannot prove leadership: fail safe
			obs.role(false)
		default:
			if cur == nil || tok != curTok {
				cur, curTok = build(tok), tok
				log.Info("became leader", "fencing_token", tok)
			}
			obs.role(true)
			res, err := cur.Pass(ctx)
			obs.pass(res, err)
			if err != nil {
				log.Error("pass failed", "err", err)
			}
			if n := len(res.Failed); n > 0 {
				ids := res.Failed
				if len(ids) > 10 {
					ids = ids[:10]
				}
				log.Warn("could not reconcile some requests; will retry next pass", "count", n, "first", ids)
			}
			for _, d := range res.Dead {
				log.Error("DEAD LETTER: needs a human", "request", d.ID, "reason", d.Reason)
			}
			for _, dr := range res.Drifted {
				log.Warn("DRIFT: live settings differ from what was approved (not auto-repaired)", "request", dr.ID, "diffs", dr.Diffs)
			}
			for _, id := range res.Unmanaged {
				log.Warn("UNMANAGED: a resource with the approved name already exists and InfraPilot did not create it; it will not be repaired or deleted", "request", id)
			}
			if res.Fenced {
				log.Warn("fenced by a newer leader; standing down")
				cur = nil
				obs.role(false)
			}
			if n := len(res.Repaired); n > 0 {
				log.Info("repaired to approved settings", "count", n, "ids", res.Repaired)
			}
			if n := len(res.Applied); n > 0 {
				log.Info("applied", "count", n, "ids", res.Applied)
			}
		}
		hb.Beat()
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
