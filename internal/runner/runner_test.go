package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

type fakeLock struct {
	mu       sync.Mutex
	tok      uint64
	err      error
	released bool
}

func (f *fakeLock) Acquire(context.Context) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tok, f.err
}
func (f *fakeLock) Release(context.Context) error {
	f.mu.Lock()
	f.released = true
	f.mu.Unlock()
	return nil
}
func (f *fakeLock) set(tok uint64, err error) { f.mu.Lock(); f.tok, f.err = tok, err; f.mu.Unlock() }

type src struct{}

func (src) Approved(context.Context) ([]reconciler.Desired, error) {
	return []reconciler.Desired{{ID: "r1", Spec: policy.Request{Type: policy.Redis, Tenant: "acme", Tier: "B", Env: policy.Dev,
		Name: "acme:x", MaxMemoryGB: 1, EvictionPolicy: "allkeys-lru"}}}, nil
}

type be struct {
	mu     sync.Mutex
	tokens []uint64
}

func (b *be) Has(context.Context, reconciler.Desired) (bool, error) { return false, nil }
func (b *be) Apply(_ context.Context, tok uint64, _ reconciler.Desired) error {
	b.mu.Lock()
	b.tokens = append(b.tokens, tok)
	b.mu.Unlock()
	return nil
}
func (b *be) seen() []uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]uint64(nil), b.tokens...)
}

func start(l Locker, b *be) (cancel func(), done chan struct{}) {
	ctx, c := context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, l, func(tok uint64) *reconciler.Reconciler { return reconciler.New(src{}, b, tok, 3) },
			10*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	return c, done
}

func TestFollowerNeverWrites(t *testing.T) {
	l, b := &fakeLock{err: lock.ErrNotHeld}, &be{}
	cancel, done := start(l, b)
	time.Sleep(80 * time.Millisecond)
	cancel()
	<-done
	if len(b.seen()) != 0 {
		t.Fatalf("follower wrote: %v", b.seen())
	}
}

func TestUnknownLockStateFailsSafe(t *testing.T) {
	l, b := &fakeLock{err: errors.New("redis down")}, &be{}
	cancel, done := start(l, b)
	time.Sleep(80 * time.Millisecond)
	cancel()
	<-done
	if len(b.seen()) != 0 {
		t.Fatal("must not reconcile when leadership cannot be proven")
	}
}

func TestLeaderWritesWithItsTokenAndReleasesOnShutdown(t *testing.T) {
	l, b := &fakeLock{tok: 7}, &be{}
	cancel, done := start(l, b)
	time.Sleep(80 * time.Millisecond)
	cancel()
	<-done
	got := b.seen()
	if len(got) == 0 || got[0] != 7 {
		t.Fatalf("tokens %v", got)
	}
	if !l.released {
		t.Error("lock not released on shutdown, followers would wait for the TTL")
	}
}

func TestLosingTheLockStopsWrites(t *testing.T) {
	l, b := &fakeLock{tok: 3}, &be{}
	cancel, done := start(l, b)
	time.Sleep(60 * time.Millisecond)
	l.set(0, lock.ErrNotHeld)
	time.Sleep(40 * time.Millisecond)
	n := len(b.seen())
	time.Sleep(80 * time.Millisecond)
	cancel()
	<-done
	if len(b.seen()) != n {
		t.Fatal("kept writing after losing the lock")
	}
}
