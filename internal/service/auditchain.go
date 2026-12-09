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

// VerifyChain walks entries (oldest first) and recomputes every hash.
func VerifyChain(entries []AuditEntry) VerifyResult {
	prev := ""
	for i, e := range entries {
		if e.PrevHash != prev {
			return VerifyResult{Count: len(entries), FirstBad: i, Reason: fmt.Sprintf("entry %d does not link to the previous entry (deleted, reordered or inserted)", i)}
		}
		if want := ChainHash(prev, e); e.Hash != want {
			return VerifyResult{Count: len(entries), FirstBad: i, Reason: fmt.Sprintf("entry %d content does not match its hash (edited)", i)}
		}
		prev = e.Hash
	}
	return VerifyResult{OK: true, Count: len(entries), Head: prev}
}
