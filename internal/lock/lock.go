// Package lock is a Redis leader lock that also issues fencing tokens.
//
// The token comes from a counter that only ever increases, and it is handed out
// only when the lock changes hands. Renewing keeps the same token. Every backend
// write carries the token, and backends reject a token lower than one already
// seen, so a leader that was paused past its lease cannot damage the new
// leader's work even though it still believes it holds the lock.
//
// Limit: this is a single-Redis lock. It is not safe against Redis failover
// losing the key (use Redlock-style or a consensus store if that matters); the
// fencing token is what keeps that failure from corrupting platform state.
package lock

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

var ErrNotHeld = errors.New("lock held by another owner")

const acquireScript = `
local cur = redis.call('HGET', KEYS[1], 'owner')
if cur == false then
  local tok = redis.call('INCR', KEYS[2])
  redis.call('HSET', KEYS[1], 'owner', ARGV[1], 'token', tok)
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
  return tok
elseif cur == ARGV[1] then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
  return tonumber(redis.call('HGET', KEYS[1], 'token'))
end
return 0
`

const releaseScript = `
if redis.call('HGET', KEYS[1], 'owner') == ARGV[1] then return redis.call('DEL', KEYS[1]) end
return 0
`

type Lock struct {
	C     redis.Scripter
	Name  string
	Owner string
	TTL   time.Duration
}

func (l Lock) keys() []string { return []string{"ph:lock:" + l.Name, "ph:lock:" + l.Name + ":token"} }

// Acquire takes the lock or renews it if we already hold it, returning the
// fencing token. It returns ErrNotHeld if someone else holds it.
func (l Lock) Acquire(ctx context.Context) (uint64, error) {
	n, err := l.C.Eval(ctx, acquireScript, l.keys(), l.Owner, l.TTL.Milliseconds()).Int64()
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, ErrNotHeld
	}
	return uint64(n), nil
}

// Release gives the lock up only if we still own it.
func (l Lock) Release(ctx context.Context) error {
	return l.C.Eval(ctx, releaseScript, l.keys()[:1], l.Owner).Err()
}
