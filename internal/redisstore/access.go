package redisstore

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// What a team's Redis user may do. Everything is derived from the approved request:
//   - it logs in with the issued password only (stored in Redis as a SHA-256 hash);
//   - it sees only keys under the approved prefix (the name always starts with the team's own);
//   - it runs the approved commands, or read and write commands when none were named, and never
//     anything in @dangerous (FLUSHALL, KEYS, CONFIG, DEBUG, SHUTDOWN and the like);
//   - no pub/sub channels.
// What it does not do: a Redis user cannot be given a memory cap. The approved limit is a record and
// a drift check, not a quota Redis enforces.

var (
	hashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	cmdRe  = regexp.MustCompile(`^[+-]@?[a-z0-9_|-]+$`)
)

// reserved are rule words of Redis itself. Redis would refuse them after a +, but a command list is
// not the place for them at all.
var reserved = map[string]bool{"nopass": true, "allkeys": true, "allchannels": true, "allcommands": true, "reset": true,
	"on": true, "off": true, "resetkeys": true, "resetchannels": true, "resetpass": true, "nocommands": true, "clearselectors": true}

// defaultRules are used when the request names no commands.
var defaultRules = []string{"+@read", "+@write", "+ping"}

// aclRules is the rule list for SETUSER, after the user name. It refuses anything that is not a plain
// hash, key pattern or command word, so no value from a request can add a rule of its own.
func aclRules(d reconciler.Desired, hash string) ([]string, error) {
	if !hashRe.MatchString(hash) {
		return nil, errors.New("access hash is not a SHA-256 digest")
	}
	pattern := reconciler.KeyPattern(d.Spec.Name)
	if !strings.HasPrefix(pattern, d.Spec.Tenant+":") || strings.ContainsAny(pattern, " \t\r\n~&%") {
		return nil, fmt.Errorf("key prefix %q is not inside the team's own", pattern)
	}
	rules := []string{"reset", "on", "#" + hash, "~" + pattern}
	cmds := d.Spec.Commands
	if len(cmds) == 0 {
		cmds = defaultRules
	}
	for _, c := range cmds {
		c = strings.ToLower(strings.TrimSpace(c))
		if c != "" && c[0] != '+' && c[0] != '-' {
			c = "+" + c
		}
		if !cmdRe.MatchString(c) || reserved[c[1:]] {
			return nil, fmt.Errorf("command %q cannot be turned into an access rule", c)
		}
		rules = append(rules, c)
	}
	return append(rules, "-@dangerous"), nil
}

// Grant creates or replaces the team's user. The fence and the change are one transaction, so an
// instance that was superseded cannot slip a change in between the check and the write.
func (b *Backend) Grant(ctx context.Context, token uint64, d reconciler.Desired, hash string) error {
	if d.Spec.Type != policy.Redis {
		return fmt.Errorf("redis backend cannot grant access to %q", d.Spec.Type)
	}
	rules, err := aclRules(d, hash)
	if err != nil {
		return err
	}
	if b.W == nil {
		return errors.New("redis backend has no transaction client for access")
	}
	user := reconciler.AccessUser(d.Resource())
	for try := 0; try < 3; try++ {
		err = b.W.Watch(ctx, func(tx *redis.Tx) error {
			cur, gerr := tx.Get(ctx, fenceKey).Uint64()
			if gerr != nil && !errors.Is(gerr, redis.Nil) {
				return gerr
			}
			if token < cur {
				return reconciler.ErrStaleToken
			}
			_, perr := tx.TxPipelined(ctx, func(p redis.Pipeliner) error {
				p.Set(ctx, fenceKey, token, 0)
				p.ACLSetUser(ctx, user, rules...)
				return nil
			})
			return perr
		}, fenceKey)
		if !errors.Is(err, redis.TxFailedErr) { // the fence moved under us: look again
			return err
		}
	}
	return err
}

// accessDrift says how the live user differs from the one that should exist, in plain words.
func (b *Backend) accessDrift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	user := reconciler.AccessUser(d.Resource())
	lines, err := b.R.ACLList(ctx).Result()
	if err != nil {
		return nil, err
	}
	var rule []string
	for _, l := range lines {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "user" && f[1] == user {
			rule = f[2:]
			break
		}
	}
	if rule == nil {
		return []string{reconciler.Differs("access user", user, "")}, nil
	}
	var out []string
	var on bool
	var hashes, keys []string
	for _, f := range rule {
		switch {
		case f == "on":
			on = true
		case strings.HasPrefix(f, "#"):
			hashes = append(hashes, f[1:])
		case strings.HasPrefix(f, "~"):
			keys = append(keys, f[1:])
		}
	}
	if !on {
		out = append(out, reconciler.Differs("access user", "enabled", "disabled"))
	}
	if len(hashes) != 1 || hashes[0] != d.Access {
		out = append(out, reconciler.Differs("access password", "the one issued", "a different one"))
	}
	if want := reconciler.KeyPattern(d.Spec.Name); len(keys) != 1 || keys[0] != want {
		out = append(out, reconciler.Differs("access keys", want, strings.Join(keys, " ")))
	}
	return out, nil
}

var _ reconciler.Granter = (*Backend)(nil)
