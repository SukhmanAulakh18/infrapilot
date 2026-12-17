// Package ratelimit provides a per-key token bucket (spec 4.5). The Redis
// implementation runs the whole refill-and-take step in one Lua script so it
// is atomic across API replicas. The in-memory implementation has identical
// semantics and is used in tests and single-node dev.
package ratelimit

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type Limiter interface {
	// Allow takes `cost` tokens from key's bucket. It reports whether the
	// request may proceed.
	Allow(ctx context.Context, key string, cost int) (bool, error)
}

// ---- in-memory ---------------------------------------------------------

type bucket struct {
	tokens float64
	last   time.Time
}

type Memory struct {
	rate  float64 // tokens per second
	burst float64
	now   func() time.Time
	mu    sync.Mutex
	b     map[string]*bucket
	swept time.Time
}

// sweepAbove is how many buckets may pile up before idle ones are dropped.
const sweepAbove = 1024

func NewMemory(ratePerSec, burst float64) *Memory {
	return &Memory{rate: ratePerSec, burst: burst, now: time.Now, b: map[string]*bucket{}}
}

func (m *Memory) Allow(_ context.Context, key string, cost int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	b, ok := m.b[key]
	if !ok {
		b = &bucket{tokens: m.burst, last: now}
		m.b[key] = b
	}
	b.tokens = min(m.burst, b.tokens+now.Sub(b.last).Seconds()*m.rate)
	b.last = now
	if b.tokens < float64(cost) {
		return false, nil
	}
	b.tokens -= float64(cost)
	return true, nil
}

// sweep drops buckets that have refilled completely: a fresh bucket is the same thing,
// so nothing is lost, and the map no longer grows with every key ever seen. It runs
// at most once a minute and only when there are many buckets.
func (m *Memory) sweep(now time.Time) {
	if len(m.b) < sweepAbove || now.Sub(m.swept) < time.Minute {
		return
	}
	m.swept = now
	for k, b := range m.b {
		if b.tokens+now.Sub(b.last).Seconds()*m.rate >= m.burst {
			delete(m.b, k)
		}
	}
}

// ---- Redis -------------------------------------------------------------

// Script is the atomic token bucket. KEYS[1]=bucket key.
// ARGV: rate (tokens/s), burst, cost. Returns 1 if allowed, else 0.
// The clock is Redis's own (TIME), not the calling pod's: a pod whose clock runs ahead would otherwise
// write a timestamp in the future and stop everyone else's bucket from refilling until it caught up.
// Exercised against a real Redis by internal/redisstore/redis_integration_test.go.
const Script = `
local rate  = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local cost  = tonumber(ARGV[3])
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local d = redis.call('HMGET', KEYS[1], 't', 'ts')
local tokens = tonumber(d[1])
local ts = tonumber(d[2])
if tokens == nil then tokens = burst; ts = now end
tokens = math.min(burst, tokens + math.max(0, now - ts) / 1000 * rate)
local ok = 0
if tokens >= cost then tokens = tokens - cost; ok = 1 end
redis.call('HSET', KEYS[1], 't', tokens, 'ts', now)
redis.call('PEXPIRE', KEYS[1], math.ceil(burst / rate * 1000) * 2)
return ok
`

// Evaler is the one Redis call we need; adapt go-redis's Eval to it.
type Evaler interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) (int64, error)
}

type Redis struct {
	c     Evaler
	rate  float64
	burst float64
	pfx   string
}

func NewRedis(c Evaler, ratePerSec, burst float64) *Redis {
	return &Redis{c: c, rate: ratePerSec, burst: burst, pfx: "ph:rl:"}
}

func (r *Redis) Allow(ctx context.Context, key string, cost int) (bool, error) {
	res, err := r.c.Eval(ctx, Script, []string{r.pfx + key}, r.rate, r.burst, cost)
	if err != nil {
		return false, fmt.Errorf("rate limit eval: %w", err) // caller decides fail-open/closed
	}
	return res == 1, nil
}
