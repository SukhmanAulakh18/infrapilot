package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func TestHeartbeatGoesUnhealthyWhenTheLoopStopsMakingProgress(t *testing.T) {
	hb := &Heartbeat{}
	started := time.Now().Add(-time.Hour) // process has been up a long time
	if hb.Healthy(started, time.Minute) {
		t.Fatal("a loop that never completed an iteration for an hour must be unhealthy")
	}
	hb.Beat()
	if !hb.Healthy(started, time.Minute) {
		t.Fatal("a fresh beat must be healthy")
	}
	hb.last.Store(time.Now().Add(-2 * time.Minute).UnixNano())
	if hb.Healthy(started, time.Minute) {
		t.Fatal("a stale beat must be unhealthy")
	}
	if !(&Heartbeat{}).Healthy(time.Now(), time.Minute) {
		t.Fatal("a process that just started must not be killed before its first iteration")
	}
	var nilHB *Heartbeat
	nilHB.Beat() // Run without a heartbeat must not crash
}

func TestHealthzReflectsTheHeartbeat(t *testing.T) {
	hb := &Heartbeat{}
	srv := httptest.NewServer(hb.Handler(50 * time.Millisecond))
	defer srv.Close()
	get := func() int {
		r, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	hb.Beat()
	if get() != 200 {
		t.Fatal("expected healthy right after a beat")
	}
	time.Sleep(120 * time.Millisecond)
	if get() != 503 {
		t.Fatal("expected unhealthy once the loop stalled")
	}
	hb.Beat()
	if get() != 200 {
		t.Fatal("expected recovery after the loop moves again")
	}
}

type obsLock struct {
	tok uint64
	err error
}

func (f obsLock) Acquire(context.Context) (uint64, error) { return f.tok, f.err }
func (f obsLock) Release(context.Context) error           { return nil }

type okSrc struct{}

func (okSrc) Approved(context.Context) ([]reconciler.Desired, error) { return nil, nil }

// A follower must report "not leader" and never a pass; a leader must report
// both. This is what the leader and pass metrics are derived from.
func TestObserverSeesRoleAndPasses(t *testing.T) {
	run := func(l obsLock) (roles []bool, passes int) {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		obs := &Observer{Role: func(b bool) { roles = append(roles, b) }, Pass: func(reconciler.Result, error) { passes++ }}
		RunWithHeartbeat(ctx, l, func(tok uint64) *reconciler.Reconciler {
			return reconciler.New(okSrc{}, nil, tok, 3)
		}, 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, obs)
		return
	}
	roles, passes := run(obsLock{err: lock.ErrNotHeld})
	if passes != 0 || len(roles) == 0 || roles[0] {
		t.Fatalf("follower: roles=%v passes=%d", roles, passes)
	}
	roles, passes = run(obsLock{err: errors.New("redis down")})
	if passes != 0 || len(roles) == 0 || roles[0] {
		t.Fatalf("a lock error must read as not-leader: roles=%v passes=%d", roles, passes)
	}
	roles, passes = run(obsLock{tok: 7})
	if passes == 0 || len(roles) == 0 || !roles[0] {
		t.Fatalf("leader: roles=%v passes=%d", roles, passes)
	}
}
