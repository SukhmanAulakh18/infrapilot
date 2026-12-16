// Package redisstore holds the real-Redis adapters: the rate limiter's Evaler
// and the reconciler backend for Redis namespaces.
package redisstore

import (
	"context"
	"errors"
	"fmt"
	"strconv"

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
// hash at ph:ns:<tenant>:<name> holding its approved limits; a fence key rejects
// writes from stale instances. The record itself enforces nothing; a team's real
// access is its ACL user (see access.go), created when someone asks for a password.
// Memory limits are recorded and drift-checked, not enforced (see docs/APPLIED.md).
type Backend struct {
	C redis.Scripter
	R redis.Cmdable
	// W runs the fenced access change as one transaction (ACL commands cannot run inside a Lua
	// script). New sets it; without it access cannot be granted.
	W interface {
		Watch(ctx context.Context, fn func(*redis.Tx) error, keys ...string) error
	}
}

func New(c *redis.Client) *Backend { return &Backend{C: c, R: c, W: c} }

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

// repairScript is applyScript without the "already exists" short-circuit: it
// fences, then rewrites every approved field. Fields not in the approved set are
// left alone.
const repairScript = `
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
local tok = tonumber(ARGV[1])
if tok < cur then return -1 end
redis.call('SET', KEYS[1], tok)
for i = 2, #ARGV, 2 do redis.call('HSET', KEYS[2], ARGV[i], ARGV[i+1]) end
return 1
`

// retireScript fences, then removes the namespace record. KEYS[1]=fence, KEYS[2]=record.
// It deletes exactly one key (no pattern), and a record that is already gone is fine.
const retireScript = `
local cur = tonumber(redis.call('GET', KEYS[1]) or '0')
local tok = tonumber(ARGV[1])
if tok < cur then return -1 end
redis.call('SET', KEYS[1], tok)
redis.call('DEL', KEYS[2])
return 1
`

// Retire removes the namespace's registration and its access user. It deletes no keys under the prefix:
// whatever the team stored is theirs to clear.
func (b *Backend) Retire(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Redis {
		return fmt.Errorf("redis backend cannot retire %q", d.Spec.Type)
	}
	res, err := b.C.Eval(ctx, retireScript, []string{fenceKey, key(d)}, token).Int64()
	if err != nil {
		return err
	}
	if res == -1 {
		return reconciler.ErrStaleToken
	}
	// ACL DELUSER of a user that does not exist is not an error: it reports 0 users deleted.
	return b.R.ACLDelUser(ctx, reconciler.AccessUser(d.Resource())).Err()
}

// Repair restores the approved limits on an existing namespace.
func (b *Backend) Repair(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Redis {
		return fmt.Errorf("redis backend cannot repair %q", d.Spec.Type)
	}
	res, err := b.C.Eval(ctx, repairScript, []string{fenceKey, key(d)}, nsArgs(token, d)...).Int64()
	if err != nil {
		return err
	}
	if res == -1 {
		return reconciler.ErrStaleToken
	}
	if d.Access != "" { // a password was issued: put its user back as approved too
		return b.Grant(ctx, token, d, d.Access)
	}
	return nil
}

func nsArgs(token uint64, d reconciler.Desired) []any {
	return []any{token,
		"request_id", d.ID, "tenant", d.Spec.Tenant, "env", string(d.Spec.Env),
		"max_memory_gb", d.Spec.MaxMemoryGB, "eviction", d.Spec.EvictionPolicy,
	}
}

func key(d reconciler.Desired) string { return "ph:ns:" + d.Spec.Tenant + ":" + d.Spec.Name }

func (b *Backend) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	n, err := b.R.Exists(ctx, key(d)).Result()
	return n == 1, err
}

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Redis {
		return fmt.Errorf("redis backend cannot apply %q", d.Spec.Type)
	}
	res, err := b.C.Eval(ctx, applyScript, []string{fenceKey, key(d)}, nsArgs(token, d)...).Int64()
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

// Drift lists how a live namespace hash differs from the approved limits. A
// missing field counts as drift. Detection only.
func (b *Backend) Drift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	live, err := b.R.HGetAll(ctx, key(d)).Result()
	if err != nil {
		return nil, err
	}
	var out []string
	check := func(field, label, want string) {
		if got, ok := live[field]; !ok || got != want {
			out = append(out, reconciler.Differs(label, want, got))
		}
	}
	check("tenant", "team", d.Spec.Tenant)
	check("env", "environment", string(d.Spec.Env))
	check("eviction", "eviction policy", d.Spec.EvictionPolicy)
	// memory is compared numerically: "4" and "4.0" are the same limit
	got, perr := strconv.ParseFloat(live["max_memory_gb"], 64)
	if perr != nil || got != d.Spec.MaxMemoryGB {
		out = append(out, reconciler.Differs("memory limit", fmt.Sprintf("%v GB", d.Spec.MaxMemoryGB), withGB(live["max_memory_gb"])))
	}
	if d.Access != "" { // a password was issued and applied: its user is part of what was approved
		ad, err := b.accessDrift(ctx, d)
		if err != nil {
			return nil, err
		}
		out = append(out, ad...)
	}
	return out, nil
}

func withGB(v string) string {
	if v == "" {
		return ""
	}
	return v + " GB"
}

var (
	_ reconciler.Backend       = (*Backend)(nil)
	_ reconciler.DriftDetector = (*Backend)(nil)
	_ reconciler.Repairer      = (*Backend)(nil)
	_ reconciler.Retirer       = (*Backend)(nil)
)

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
