package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// The audit log is a hash chain: each entry commits to the previous entry's
// hash, so editing, deleting or reordering any past entry breaks every hash
// after it. This makes tampering DETECTABLE even by someone with database
// access. It does not make tampering impossible, and it cannot detect
// truncation of the newest entries by itself: publish the head hash somewhere
// the database owner cannot write (see SECURITY.md) to close that gap.

// NormalizeTS is applied before hashing and storing so a value survives a
// Postgres round trip (microsecond precision, UTC) with the same hash.
func NormalizeTS(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

type chainBody struct {
	Prev      string `json:"prev"`
	TS        string `json:"ts"`
	Actor     string `json:"actor"`
	Action    string `json:"action"`
	Target    string `json:"target"`
	Outcome   string `json:"outcome"`
	RequestID string `json:"request_id"`
	Detail    string `json:"detail"`
}

// ChainHash returns hex SHA-256 over a canonical encoding of prev and the entry.
func ChainHash(prev string, e AuditEntry) string {
	b, _ := json.Marshal(chainBody{prev, NormalizeTS(e.TS).Format(time.RFC3339Nano), e.Actor, e.Action, e.Target, e.Outcome, e.RequestID, e.Detail})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// VerifyResult describes the outcome of walking the chain.
type VerifyResult struct {
	OK       bool   `json:"ok"`
	Count    int    `json:"count"`
	Head     string `json:"head_hash"` // anchor this externally
	FirstBad int    `json:"first_bad_index,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// chainWalker verifies a chain fed to it in batches, oldest first, so a long log
// never has to be in memory at once. Anchors are checked as their position goes by.
type chainWalker struct {
	prev    string
	n       int
	bad     *VerifyResult // the first chain break, if any
	anchors []Anchor
	hashAt  map[int]string // hash of entry (count-1) for each anchored count
}

func newChainWalker(anchors []Anchor) *chainWalker {
	w := &chainWalker{anchors: anchors, hashAt: map[int]string{}}
	for _, a := range anchors {
		if a.Count > 0 {
			w.hashAt[a.Count] = ""
		}
	}
	return w
}

func (w *chainWalker) feed(entries []AuditEntry) {
	for _, e := range entries {
		if w.bad != nil {
			return
		}
		i := w.n
		if e.PrevHash != w.prev {
			w.bad = &VerifyResult{FirstBad: i, Reason: fmt.Sprintf("entry %d does not link to the previous entry (deleted, reordered or inserted)", i)}
			return
		}
		if want := ChainHash(w.prev, e); e.Hash != want {
			w.bad = &VerifyResult{FirstBad: i, Reason: fmt.Sprintf("entry %d content does not match its hash (edited)", i)}
			return
		}
		w.prev = e.Hash
		w.n++
		if _, ok := w.hashAt[w.n]; ok {
			w.hashAt[w.n] = e.Hash
		}
	}
}

// result reports the chain first (as VerifyChain always did), then each anchor in order.
func (w *chainWalker) result() VerifyResult {
	if w.bad != nil {
		r := *w.bad
		r.Count = w.n // entries read up to and including the bad one's position
		return r
	}
	for _, a := range w.anchors {
		if a.Count > w.n {
			return VerifyResult{Count: w.n, FirstBad: w.n, Reason: fmt.Sprintf("chain has %d entries but an anchor from %s recorded %d: newest entries were deleted", w.n, a.At.Format(time.RFC3339), a.Count)}
		}
		if a.Count > 0 && w.hashAt[a.Count] != a.Head {
			return VerifyResult{Count: w.n, FirstBad: a.Count - 1, Reason: fmt.Sprintf("entry %d no longer matches the hash anchored on %s: history was rewritten", a.Count-1, a.At.Format(time.RFC3339))}
		}
	}
	return VerifyResult{OK: true, Count: w.n, Head: w.prev}
}

// VerifyChain walks entries (oldest first) and recomputes every hash.
func VerifyChain(entries []AuditEntry) VerifyResult { return CheckAnchors(entries, nil) }
