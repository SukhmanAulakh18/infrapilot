package ratelimit

import (
	"context"
	"errors"
	"fmt"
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
	if f.keys[0] != "ph:rl:tenant:acme" || len(f.args) != 3 || f.script != Script {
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

// The clock must come from Redis, never from the pod, or one pod with a fast clock starves the rest.
func TestTheScriptUsesRedisTimeNotThePodClock(t *testing.T) {
	if !strings.Contains(Script, "redis.call('TIME')") || strings.Contains(Script, "ARGV[4]") {
		t.Error("the script must read the clock from Redis")
	}
}

func TestScriptIsAtomicSingleEval(t *testing.T) {
	// Guard against someone splitting read and write into separate round trips.
	if strings.Count(Script, "redis.call('HSET'") != 1 || !strings.Contains(Script, "HMGET") {
		t.Error("script shape changed; re-verify atomicity")
	}
}

// Keys come from people, so the bucket list must not grow with every key ever seen:
// buckets that have refilled completely are the same as new ones and are dropped.
func TestIdleBucketsAreDropped(t *testing.T) {
	ctx := context.Background()
	m := NewMemory(10, 20)
	clock := time.Unix(1000, 0)
	m.now = func() time.Time { return clock }
	for i := 0; i < 3000; i++ {
		if ok, _ := m.Allow(ctx, fmt.Sprintf("sub:user%d", i), 1); !ok {
			t.Fatal("first request of a key must pass")
		}
	}
	if len(m.b) != 3000 {
		t.Fatalf("setup: %d buckets", len(m.b))
	}
	clock = clock.Add(2 * time.Minute) // every bucket has refilled (1 token at 10/s takes 0.1s), and the sweep is due
	if ok, _ := m.Allow(ctx, "sub:newcomer", 1); !ok {
		t.Fatal("must still allow")
	}
	if len(m.b) > 2 {
		t.Fatalf("%d buckets left after they all refilled", len(m.b))
	}
	// a key that is still being limited keeps its state
	for i := 0; i < 20; i++ {
		m.Allow(ctx, "sub:busy", 1)
	}
	if ok, _ := m.Allow(ctx, "sub:busy", 1); ok {
		t.Fatal("the burst is spent; busy must be limited")
	}
}
