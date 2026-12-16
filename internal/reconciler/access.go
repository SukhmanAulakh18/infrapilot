package reconciler

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Access: a person with a team may ask for a password to an approved Redis namespace. The
// password is made where the person asks, shown to them once and never stored; only its SHA-256
// hash is kept. The reconciler turns that hash into a real Redis ACL user limited to the
// namespace's key prefix and the approved commands.

// AccessUser is the Redis ACL user for the namespace approved in request id.
func AccessUser(id string) string { return "ph-" + id }

// KeyPattern is the keys that user may touch: the approved prefix, nothing else.
func KeyPattern(name string) string { return strings.TrimSuffix(name, "*") + "*" }

// Grant is one issued password waiting to be put on the platform.
type Grant struct {
	Desired
	Hash string // SHA-256 of the password, lower-case hex
}

// AccessSource lists passwords issued but not yet applied, and records that one was.
type AccessSource interface {
	Pending(ctx context.Context) ([]Grant, error)
	// Granted records that hash is now live for request id. It does nothing if the person has
	// since asked for a newer password, which is then still pending.
	Granted(ctx context.Context, id, hash string) error
}

// Granter is an optional Backend capability: make the access for an approved resource real.
// Idempotent, fenced like Apply, and it touches only the one user the request names.
type Granter interface {
	Grant(ctx context.Context, token uint64, d Desired, hash string) error
}

// grants puts each newly issued password on the platform. A failure leaves the grant pending
// to be tried again next pass: it never gives up, because the person already has the password.
func (r *Reconciler) grants(ctx context.Context, res *Result) {
	list, err := r.Access.Pending(ctx)
	if err != nil {
		res.Failed = append(res.Failed, "access: "+err.Error())
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	g, ok := r.Be.(Granter)
	for _, gr := range list {
		if ctx.Err() != nil || res.Fenced {
			return
		}
		if !ok {
			continue // this backend has no access to give (Kafka, Elasticsearch)
		}
		if dec := r.evaluate(gr.Spec); !dec.Allowed {
			res.Failed = append(res.Failed, gr.ID)
			continue
		}
		switch err := g.Grant(ctx, r.Token, gr.Desired, gr.Hash); {
		case err == nil:
			if err := r.Access.Granted(ctx, gr.ID, gr.Hash); err != nil {
				res.Failed = append(res.Failed, gr.ID)
				continue
			}
			res.Granted = append(res.Granted, gr.ID)
		case errors.Is(err, ErrStaleToken):
			res.Fenced = true
		default:
			res.Failed = append(res.Failed, fmt.Sprintf("%s: %v", gr.ID, err))
		}
	}
}
