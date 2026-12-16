//go:build integration

package redisstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

var ctx = context.Background()

func client(t *testing.T) *redis.Client {
	addr := os.Getenv("INFRAPILOT_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("INFRAPILOT_TEST_REDIS_ADDR not set; run scripts/redis-test.sh")
	}
	c := redis.NewClient(&redis.Options{Addr: addr})
	if err := c.FlushAll(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestLuaLimiterBurstThenDeny(t *testing.T) {
	c := client(t)
	rl := ratelimit.NewRedis(Evaler{c}, 1, 5)
	for i := 0; i < 5; i++ {
		if ok, err := rl.Allow(ctx, "a", 1); err != nil || !ok {
			t.Fatalf("request %d within burst: ok=%v err=%v", i, ok, err)
		}
	}
	if ok, _ := rl.Allow(ctx, "a", 1); ok {
		t.Fatal("6th request should be denied")
	}
	if ok, _ := rl.Allow(ctx, "other", 1); !ok {
		t.Fatal("a different key has its own bucket")
	}
}

// Fractional refill must survive being stored in Redis: 2 tokens/s for 0.7s is
// 1.4 tokens, so exactly one request is allowed.
func TestLuaLimiterFractionalRefill(t *testing.T) {
	c := client(t)
	rl := ratelimit.NewRedis(Evaler{c}, 2, 1)
	if ok, _ := rl.Allow(ctx, "f", 1); !ok {
		t.Fatal("first")
	}
	if ok, _ := rl.Allow(ctx, "f", 1); ok {
		t.Fatal("bucket should be empty")
	}
	time.Sleep(700 * time.Millisecond)
	if ok, _ := rl.Allow(ctx, "f", 1); !ok {
		t.Fatal("should have refilled to one token")
	}
	if ok, _ := rl.Allow(ctx, "f", 1); ok {
		t.Fatal("only one token should have refilled")
	}
}

// The script is atomic: 100 concurrent callers against a burst of 10 and a
// negligible refill rate get exactly 10 successes.
func TestLuaLimiterIsAtomicUnderConcurrency(t *testing.T) {
	c := client(t)
	rl := ratelimit.NewRedis(Evaler{c}, 0.001, 10)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a, err := rl.Allow(ctx, "shared", 1); err == nil && a {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("allowed %d, want exactly 10", ok.Load())
	}
}

func TestLuaLimiterBucketsExpire(t *testing.T) {
	c := client(t)
	rl := ratelimit.NewRedis(Evaler{c}, 10, 10)
	rl.Allow(ctx, "e", 1)
	ttl, err := c.PTTL(ctx, "ph:rl:e").Result()
	if err != nil || ttl <= 0 || ttl > 3*time.Second {
		t.Fatalf("idle buckets must expire so memory is bounded: ttl=%v err=%v", ttl, err)
	}
}

func redisSpec(name string) policy.Request {
	return policy.Request{Type: policy.Redis, Tenant: "acme", Tier: "B", Env: policy.Dev, Name: "acme:" + name,
		MaxMemoryGB: 2, EvictionPolicy: "allkeys-lru"}
}

func TestBackendApplyIsIdempotentAndRecordsLimits(t *testing.T) {
	c := client(t)
	b := New(c)
	d := reconciler.Desired{ID: "req-1", Spec: redisSpec("sessions")}
	if has, _ := b.Has(ctx, d); has {
		t.Fatal("should not exist yet")
	}
	for i := 0; i < 3; i++ {
		if err := b.Apply(ctx, 1, d); err != nil {
			t.Fatal(err)
		}
	}
	if has, _ := b.Has(ctx, d); !has {
		t.Fatal("should exist")
	}
	h, _ := c.HGetAll(ctx, "ph:ns:acme:acme:sessions").Result()
	if h["request_id"] != "req-1" || h["max_memory_gb"] != "2" || h["eviction"] != "allkeys-lru" {
		t.Fatalf("stored: %v", h)
	}
	if n, _ := c.DBSize(ctx).Result(); n != 2 { // fence + namespace
		t.Errorf("unexpected key count %d", n)
	}
}

func TestBackendRejectsOtherTypes(t *testing.T) {
	b := New(client(t))
	if err := b.Apply(ctx, 1, reconciler.Desired{ID: "x", Spec: policy.Request{Type: policy.Kafka}}); err == nil {
		t.Fatal("redis backend must not apply a kafka spec")
	}
}

// A stale instance is rejected by the atomic fence, with nothing written.
func TestBackendFencingRejectsStaleToken(t *testing.T) {
	c := client(t)
	b := New(c)
	if err := b.Apply(ctx, 5, reconciler.Desired{ID: "new", Spec: redisSpec("a")}); err != nil {
		t.Fatal(err)
	}
	err := b.Apply(ctx, 3, reconciler.Desired{ID: "old", Spec: redisSpec("b")})
	if !errors.Is(err, reconciler.ErrStaleToken) {
		t.Fatalf("err=%v", err)
	}
	if ex, _ := c.Exists(ctx, "ph:ns:acme:acme:b").Result(); ex != 0 {
		t.Fatal("stale write leaked into Redis")
	}
}

// Two instances race with different tokens. Whatever the interleaving, the
// fence ends at the higher token and no write is accepted below it afterwards.
func TestBackendFencingUnderRace(t *testing.T) {
	for round := 0; round < 20; round++ {
		c := client(t)
		b := New(c)
		var wg sync.WaitGroup
		for tok := uint64(1); tok <= 2; tok++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 10; i++ {
					_ = b.Apply(ctx, tok, reconciler.Desired{ID: fmt.Sprintf("t%d-%d", tok, i), Spec: redisSpec(fmt.Sprintf("n%d-%d", tok, i))})
				}
			}()
		}
		wg.Wait()
		if f, _ := c.Get(ctx, fenceKey).Result(); f != "2" {
			t.Fatalf("fence=%s, want 2", f)
		}
		if err := b.Apply(ctx, 1, reconciler.Desired{ID: "late", Spec: redisSpec("late")}); !errors.Is(err, reconciler.ErrStaleToken) {
			t.Fatalf("late stale write accepted: %v", err)
		}
	}
}

type fixedSrc []reconciler.Desired

func (f fixedSrc) Approved(context.Context) ([]reconciler.Desired, error) { return f, nil }

// The whole reconciler against real Redis, including a "crash" (new instance,
// no memory) mid-way: it converges and creates nothing twice.
func TestReconcilerConvergesAgainstRealRedis(t *testing.T) {
	c := client(t)
	var ds fixedSrc
	for i := 0; i < 8; i++ {
		ds = append(ds, reconciler.Desired{ID: fmt.Sprintf("r%d", i), Spec: redisSpec(fmt.Sprintf("ns%d", i))})
	}
	r1 := reconciler.New(ds[:4], New(c), 1, 3) // first instance only sees half, then dies
	if res, _ := r1.Pass(ctx); len(res.Applied) != 4 {
		t.Fatalf("%+v", res)
	}
	r2 := reconciler.New(ds, New(c), 2, 3) // restarted with a higher token
	res, _ := r2.Pass(ctx)
	if len(res.Applied) != 4 || res.Existing != 4 {
		t.Fatalf("restart should apply only the 4 missing: %+v", res)
	}
	if res, _ := r2.Pass(ctx); len(res.Applied) != 0 || res.Existing != 8 {
		t.Fatalf("steady state: %+v", res)
	}
	if res, _ := r1.Pass(ctx); !res.Fenced && len(res.Applied) != 0 {
		t.Fatalf("old instance must not write: %+v", res)
	}
}

func TestDriftIsReportedForEditedNamespaceAndNotRepaired(t *testing.T) {
	c := client(t)
	b := New(c)
	d := reconciler.Desired{ID: "req-1", Spec: redisSpec("drift")}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("fresh namespace drifted: %v %v", diffs, err)
	}
	k := "ph:ns:acme:acme:drift"
	c.HSet(ctx, k, "max_memory_gb", "64", "eviction", "noeviction")
	c.HDel(ctx, k, "env")
	diffs, err := b.Drift(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	j := strings.Join(diffs, "|")
	for _, w := range []string{"memory limit", "eviction policy", "environment"} {
		if !strings.Contains(j, w) {
			t.Errorf("missing %q in %v", w, diffs)
		}
	}
	if len(diffs) != 3 {
		t.Errorf("want 3 diffs, got %v", diffs)
	}
	if v, _ := c.HGet(ctx, k, "max_memory_gb").Result(); v != "64" {
		t.Fatal("detection must not repair")
	}
	if err := b.Apply(ctx, 1, d); err != nil { // re-apply is a no-op: existence is convergence
		t.Fatal(err)
	}
	if v, _ := c.HGet(ctx, k, "max_memory_gb").Result(); v != "64" {
		t.Fatal("apply must not silently overwrite an edited namespace")
	}
}

func TestDriftTreatsEquivalentNumbersAsEqual(t *testing.T) {
	c := client(t)
	b := New(c)
	d := reconciler.Desired{ID: "req-1", Spec: redisSpec("num")}
	_ = b.Apply(ctx, 1, d)
	c.HSet(ctx, "ph:ns:acme:acme:num", "max_memory_gb", "2.0")
	if diffs, _ := b.Drift(ctx, d); len(diffs) != 0 {
		t.Fatalf("2 and 2.0 are the same limit: %v", diffs)
	}
}

func TestRepairRestoresApprovedLimitsAndIsFenced(t *testing.T) {
	c := client(t)
	b := New(c)
	d := reconciler.Desired{ID: "req-1", Spec: redisSpec("fix")}
	_ = b.Apply(ctx, 5, d)
	k := "ph:ns:acme:acme:fix"
	c.HSet(ctx, k, "max_memory_gb", "64", "eviction", "noeviction", "extra", "keep-me")
	c.HDel(ctx, k, "env")
	if err := b.Repair(ctx, 5, d); err != nil {
		t.Fatal(err)
	}
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("after repair: %v %v", diffs, err)
	}
	if v, _ := c.HGet(ctx, k, "extra").Result(); v != "keep-me" {
		t.Fatal("repair must not delete fields it does not manage")
	}
	c.HSet(ctx, k, "max_memory_gb", "64")
	if err := b.Repair(ctx, 4, d); !errors.Is(err, reconciler.ErrStaleToken) {
		t.Fatalf("stale token: %v", err)
	}
	if v, _ := c.HGet(ctx, k, "max_memory_gb").Result(); v != "64" {
		t.Fatal("a stale writer repaired the namespace")
	}
}

// A team's password becomes a real Redis user that can reach only its own prefix, and nothing dangerous.
func TestAnIssuedPasswordIsARealUserLimitedToItsPrefix(t *testing.T) {
	c := client(t)
	b := New(c)
	d := reconciler.Desired{ID: "req-0007", Spec: policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Dev, Name: "acme:sessions", MaxMemoryGB: 1, EvictionPolicy: "allkeys-lru"}}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	password := hex.EncodeToString(raw) // made per run, so no secret-looking literal sits in the source
	hash := fmt.Sprintf("%x", sha256sum(password))
	if err := b.Grant(ctx, 2, d, hash); err != nil {
		t.Fatalf("a user cannot be created with ACL SETUSER inside the fenced transaction: %v", err)
	}

	team := redis.NewClient(&redis.Options{Addr: os.Getenv("INFRAPILOT_TEST_REDIS_ADDR"), Username: reconciler.AccessUser("req-0007"), Password: password})
	defer team.Close()
	if err := team.Set(ctx, "acme:sessions:42", "x", 0).Err(); err != nil {
		t.Fatalf("the team must reach its own prefix: %v", err)
	}
	if v, err := team.Get(ctx, "acme:sessions:42").Result(); err != nil || v != "x" {
		t.Fatalf("%q %v", v, err)
	}
	for name, err := range map[string]error{
		"another team's key": team.Set(ctx, "globex:sessions:1", "x", 0).Err(),
		"a key outside":      team.Get(ctx, "ph:ns:acme:acme:sessions").Err(),
		"FLUSHALL":           team.FlushAll(ctx).Err(),
		"KEYS":               team.Keys(ctx, "*").Err(),
		"CONFIG":             team.ConfigGet(ctx, "*").Err(),
		"PUBLISH":            team.Publish(ctx, "acme:chan", "x").Err(),
		"ACL":                team.ACLList(ctx).Err(),
	} {
		if err == nil || !strings.Contains(err.Error(), "NOPERM") {
			t.Errorf("%s must be refused with NOPERM, got %v", name, err)
		}
	}
	wrong := redis.NewClient(&redis.Options{Addr: os.Getenv("INFRAPILOT_TEST_REDIS_ADDR"), Username: reconciler.AccessUser("req-0007"), Password: "wrong"})
	defer wrong.Close()
	if err := wrong.Ping(ctx).Err(); err == nil {
		t.Fatal("a wrong password must not log in")
	}

	// no drift while the user is as issued; changing it by hand is seen and named
	d.Access = hash
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("%v %v", diffs, err)
	}
	if err := c.ACLSetUser(ctx, reconciler.AccessUser("req-0007"), "allkeys").Err(); err != nil {
		t.Fatal(err)
	}
	diffs, _ := b.Drift(ctx, d)
	if len(diffs) != 1 || !strings.Contains(diffs[0], "access keys") {
		t.Fatalf("widening the user's keys must show as drift: %v", diffs)
	}
	repair := d
	repair.ID, repair.Origin = "req-0009", "req-0007" // a repair names the resource it acts on
	if err := b.Repair(ctx, 3, repair); err != nil {
		t.Fatal(err)
	}
	if diffs, _ := b.Drift(ctx, d); len(diffs) != 0 {
		t.Fatalf("a repair restores the user: %v", diffs)
	}
	if err := team.Get(ctx, "globex:sessions:1").Err(); err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("restored to its own prefix again: %v", err)
	}

	// an instance that was superseded must change nothing
	if err := b.Grant(ctx, 1, d, strings.Repeat("a", 64)); !errors.Is(err, reconciler.ErrStaleToken) {
		t.Fatalf("a stale token must be refused: %v", err)
	}
	if diffs, _ := b.Drift(ctx, d); len(diffs) != 0 {
		t.Fatalf("and leave the user alone: %v", diffs)
	}

	retire := d
	retire.ID, retire.Origin = "req-0010", "req-0007"
	if err := b.Retire(ctx, 4, retire); err != nil {
		t.Fatal(err)
	}
	if err := team.Ping(ctx).Err(); err == nil {
		t.Fatal("a retired namespace's user must be gone")
	}
}

func sha256sum(s string) [32]byte { return sha256.Sum256([]byte(s)) }
