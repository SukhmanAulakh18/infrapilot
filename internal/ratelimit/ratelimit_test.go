package ratelimit

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBurstThenRefill(t *testing.T) {
	clock := time.Unix(1000, 0)
	m := NewMemory(2, 5) // 2 tokens/s, burst 5
	m.now = func() time.Time { return clock }
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		if ok, _ := m.Allow(ctx, "a", 1); !ok {
			t.Fatalf("burst request %d denied", i)
		}
	}
	if ok, _ := m.Allow(ctx, "a", 1); ok {
		t.Fatal("6th request should be denied")
	}
	clock = clock.Add(1 * time.Second) // +2 tokens
	for i := 0; i < 2; i++ {
		if ok, _ := m.Allow(ctx, "a", 1); !ok {
			t.Fatalf("refilled request %d denied", i)
		}
	}
	if ok, _ := m.Allow(ctx, "a", 1); ok {
		t.Fatal("refill over-granted")
	}
	clock = clock.Add(time.Hour) // never exceeds burst
	if ok, _ := m.Allow(ctx, "a", 6); ok {
		t.Fatal("cost above burst granted")
	}
}

// One tenant's storm must not starve another (spec 4.5).
func TestKeysAreIsolated(t *testing.T) {
	m := NewMemory(1, 3)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		m.Allow(ctx, "noisy", 1)
	}
	if ok, _ := m.Allow(ctx, "quiet", 1); !ok {
		t.Fatal("quiet tenant was starved by noisy one")
	}
}

type fakeRedis struct {
	script string
	keys   []string
	args   []any
	ret    int64
	err    error
}

func (f *fakeRedis) Eval(_ context.Context, s string, k []string, a ...any) (int64, error) {
	f.script, f.keys, f.args = s, k, a
	return f.ret, f.err
}

func TestRedisAdapter(t *testing.T) {
	f := &fakeRedis{ret: 1}
	r := NewRedis(f, 10, 20)
	ok, err := r.Allow(context.Background(), "tenant:acme", 2)
	if err != nil || !ok {
		t.Fatalf("got %v %v", ok, err)
	}
	if f.keys[0] != "ph:rl:tenant:acme" || len(f.args) != 4 || f.script != Script {
		t.Errorf("bad call: keys=%v args=%v", f.keys, f.args)
	}
	f.ret = 0
	if ok, _ := r.Allow(context.Background(), "x", 1); ok {
		t.Error("script returned 0 but allowed")
	}
	f.err = errors.New("down")
	if ok, err := r.Allow(context.Background(), "x", 1); ok || err == nil {
		t.Error("redis error must surface and not allow")
	}
}

func TestScriptIsAtomicSingleEval(t *testing.T) {
	// Guard against someone splitting read and write into separate round trips.
	if strings.Count(Script, "redis.call('HSET'") != 1 || !strings.Contains(Script, "HMGET") {
		t.Error("script shape changed; re-verify atomicity")
	}
}
