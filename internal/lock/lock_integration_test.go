//go:build integration

package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

func client(t *testing.T) *redis.Client {
	addr := os.Getenv("INFRAPILOT_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("INFRAPILOT_TEST_REDIS_ADDR not set; run scripts/redis-test.sh")
	}
	c := redis.NewClient(&redis.Options{Addr: addr})
	c.FlushAll(ctx)
	t.Cleanup(func() { c.Close() })
	return c
}

func mk(c *redis.Client, owner string, ttl time.Duration) Lock {
	return Lock{C: c, Name: "reconciler", Owner: owner, TTL: ttl}
}

func TestExclusiveAndRenewKeepsToken(t *testing.T) {
	c := client(t)
	a, b := mk(c, "a", time.Minute), mk(c, "b", time.Minute)
	t1, err := a.Acquire(ctx)
	if err != nil || t1 != 1 {
		t.Fatalf("%d %v", t1, err)
	}
	if _, err := b.Acquire(ctx); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("second owner got the lock: %v", err)
	}
	if t2, err := a.Acquire(ctx); err != nil || t2 != t1 {
		t.Fatalf("renew must keep the token: %d %v", t2, err)
	}
}

func TestTokenIncreasesWhenLockChangesHands(t *testing.T) {
	c := client(t)
	a, b := mk(c, "a", 150*time.Millisecond), mk(c, "b", time.Minute)
	t1, _ := a.Acquire(ctx)
	time.Sleep(250 * time.Millisecond) // a's lease expires (a is "paused")
	t2, err := b.Acquire(ctx)
	if err != nil || t2 <= t1 {
		t.Fatalf("new holder token %d must exceed old %d (%v)", t2, t1, err)
	}
	// the paused leader wakes up: it cannot silently take it back
	if _, err := a.Acquire(ctx); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("old leader reacquired: %v", err)
	}
}

func TestOnlyOwnerCanRelease(t *testing.T) {
	c := client(t)
	a, b := mk(c, "a", time.Minute), mk(c, "b", time.Minute)
	a.Acquire(ctx)
	b.Release(ctx) // must be a no-op
	if _, err := b.Acquire(ctx); !errors.Is(err, ErrNotHeld) {
		t.Fatal("non-owner release freed the lock")
	}
	a.Release(ctx)
	if tok, err := b.Acquire(ctx); err != nil || tok != 2 {
		t.Fatalf("after release: %d %v", tok, err)
	}
}

func TestExactlyOneOfManyContendersWins(t *testing.T) {
	c := client(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := mk(c, fmt.Sprintf("o%d", i), time.Minute).Acquire(ctx); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
}
