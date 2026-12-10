package service

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// An Anchor records "the chain had Count entries and entry Count's hash was
// Head" at a moment in time. Stored where the database owner cannot rewrite it
// (a write-once bucket, a separate system's log), anchors let a verifier detect
// what the chain alone cannot: deletion of the NEWEST entries, or rewriting the
// whole chain consistently from some point.
type Anchor struct {
	Count int       `json:"count"`
	Head  string    `json:"head"`
	At    time.Time `json:"at"`
}

// CheckAnchors verifies the chain itself, then that every anchor still holds:
// the chain is at least as long as the anchor says and the entry at that
// position has the anchored hash.
func CheckAnchors(entries []AuditEntry, anchors []Anchor) VerifyResult {
	res := VerifyChain(entries)
	if !res.OK {
		return res
	}
	for _, a := range anchors {
		if a.Count > len(entries) {
			return VerifyResult{Count: len(entries), FirstBad: len(entries), Reason: fmt.Sprintf("chain has %d entries but an anchor from %s recorded %d: newest entries were deleted", len(entries), a.At.Format(time.RFC3339), a.Count)}
		}
		if a.Count > 0 && entries[a.Count-1].Hash != a.Head {
			return VerifyResult{Count: len(entries), FirstBad: a.Count - 1, Reason: fmt.Sprintf("entry %d no longer matches the hash anchored on %s: history was rewritten", a.Count-1, a.At.Format(time.RFC3339))}
		}
	}
	return res
}

// AnchorFile is an append-only JSON-lines file of anchors. The file is only a
// local stand-in: its value comes from living somewhere the database owner
// cannot write. In production point it at a write-once volume or ship it to
// separate storage.
type AnchorFile struct{ Path string }

// Load returns every anchor in the file (none if it does not exist yet).
func (f AnchorFile) Load() ([]Anchor, error) {
	fh, err := os.Open(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var out []Anchor
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		var a Anchor
		if err := json.Unmarshal(sc.Bytes(), &a); err != nil {
			return nil, fmt.Errorf("anchor file is corrupt: %w", err)
		}
		out = append(out, a)
	}
	return out, sc.Err()
}

// Append adds an anchor. O_APPEND means existing lines are never rewritten.
func (f AnchorFile) Append(a Anchor) error {
	fh, err := os.OpenFile(f.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer fh.Close()
	b, _ := json.Marshal(a)
	_, err = fh.Write(append(b, '\n'))
	return err
}
