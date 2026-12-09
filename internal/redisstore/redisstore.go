// Package redisstore holds the real-Redis adapters: the rate limiter's Evaler
// and the reconciler backend for Redis namespaces.
package redisstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Evaler adapts go-redis to ratelimit.Evaler.
type Evaler struct{ C redis.Scripter }

func (e Evaler) Eval(ctx context.Context, script string, keys []string, args ...any) (int64, error) {
	return e.C.Eval(ctx, script, keys, args...).Int64()
}

// Backend registers approved Redis namespaces in a shared Redis. Each becomes a
// hash at ph:ns:<tenant>:<name> holding its approved limits (the policy the
// platform will enforce); a fence key rejects writes from stale instances.
type Backend struct {
	C redis.Scripter
	R redis.Cmdable
}

func New(c *redis.Client) *Backend { return &Backend{C: c, R: c} }

const fenceKey = "ph:fence:redis"

// KEYS[1]=fence, KEYS[2]=namespace hash. ARGV[1]=token, then field/value pairs.
// Returns -1 if the token is stale, 1 if created, 0 if it already existed.
// The fence and the write happen in one atomic script, so a stale instance
// cannot slip a write between the check and the set.
const applyScript = `
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
local tok = tonumber(ARGV[1])
if tok < cur then return -1 end
redis.call('SET', KEYS[1], tok)
if redis.call('EXISTS', KEYS[2]) == 1 then return 0 end
for i = 2, #ARGV, 2 do redis.call('HSET', KEYS[2], ARGV[i], ARGV[i+1]) end
return 1
`

func key(d reconciler.Desired) string { return "ph:ns:" + d.Spec.Tenant + ":" + d.Spec.Name }

func (b *Backend) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	n, err := b.R.Exists(ctx, key(d)).Result()
	return n == 1, err
}

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Redis {
		return fmt.Errorf("redis backend cannot apply %q", d.Spec.Type)
	}
	args := []any{token,
		"request_id", d.ID, "tenant", d.Spec.Tenant, "env", string(d.Spec.Env),
		"max_memory_gb", d.Spec.MaxMemoryGB, "eviction", d.Spec.EvictionPolicy,
	}
	res, err := b.C.Eval(ctx, applyScript, []string{fenceKey, key(d)}, args...).Int64()
	if err != nil {
		return err
	}
	switch res {
	case -1:
		return reconciler.ErrStaleToken
	case 0, 1:
		return nil
	}
	return errors.New("unexpected script result")
}

var _ reconciler.Backend = (*Backend)(nil)

// Fence is the shared, atomic fencing store used by every backend.
type Fence struct {
	C    redis.Scripter
	Name string
}

const fenceScript = `
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
local tok = tonumber(ARGV[1])
if tok < cur then return -1 end
redis.call('SET', KEYS[1], tok)
return 1
`

func (f Fence) Advance(ctx context.Context, token uint64) error {
	r, err := f.C.Eval(ctx, fenceScript, []string{"ph:fence:" + f.Name}, token).Int64()
	if err != nil {
		return err
	}
	if r == -1 {
		return reconciler.ErrStaleToken
	}
	return nil
}

var _ reconciler.Fence = Fence{}
