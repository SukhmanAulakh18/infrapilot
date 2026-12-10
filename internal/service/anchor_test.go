package service

import (
	"path/filepath"
	"testing"
	"time"
)

func chainOf(n int) []AuditEntry {
	var es []AuditEntry
	prev := ""
	for i := 0; i < n; i++ {
		e := AuditEntry{ID: i + 1, TS: time.Unix(int64(1000+i), 0), Actor: "a", Action: "x", Target: "t", Outcome: "allow", PrevHash: prev}
		e.Hash = ChainHash(prev, e)
		prev = e.Hash
		es = append(es, e)
	}
	return es
}

func TestAnchorsCatchTruncationWhichTheChainAloneCannot(t *testing.T) {
	es := chainOf(10)
	anchor := Anchor{Count: 10, Head: es[9].Hash, At: time.Now()}
	if r := CheckAnchors(es, []Anchor{anchor}); !r.OK {
		t.Fatalf("%+v", r)
	}
	cut := es[:7] // delete the newest three entries
	if r := VerifyChain(cut); !r.OK {
		t.Fatal("premise: a truncated chain is internally valid")
	}
	if r := CheckAnchors(cut, []Anchor{anchor}); r.OK {
		t.Fatal("truncation not detected despite the anchor")
	}
}

func TestAnchorsCatchAConsistentRewrite(t *testing.T) {
	es := chainOf(10)
	anchor := Anchor{Count: 5, Head: es[4].Hash, At: time.Now()}
	// attacker edits entry 3 and recomputes every later hash so the chain verifies
	alt := chainOf(10)
	alt[2].Actor = "someone-else"
	prev := alt[1].Hash
	for i := 2; i < len(alt); i++ {
		alt[i].PrevHash = prev
		alt[i].Hash = ChainHash(prev, alt[i])
		prev = alt[i].Hash
	}
	if r := VerifyChain(alt); !r.OK {
		t.Fatal("premise: the rewritten chain is internally valid")
	}
	if r := CheckAnchors(alt, []Anchor{anchor}); r.OK {
		t.Fatal("consistent rewrite not detected")
	}
}

func TestAnchorsAllowGrowth(t *testing.T) {
	es := chainOf(10)
	a := Anchor{Count: 4, Head: es[3].Hash}
	if r := CheckAnchors(es, []Anchor{a}); !r.OK {
		t.Fatalf("a longer chain extending the anchor must pass: %+v", r)
	}
}

func TestAnchorFileAppendOnlyRoundTrip(t *testing.T) {
	f := AnchorFile{Path: filepath.Join(t.TempDir(), "anchors.jsonl")}
	if as, err := f.Load(); err != nil || len(as) != 0 {
		t.Fatalf("%v %v", as, err)
	}
	for i := 1; i <= 3; i++ {
		if err := f.Append(Anchor{Count: i, Head: "h", At: time.Unix(int64(i), 0).UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	as, err := f.Load()
	if err != nil || len(as) != 3 || as[2].Count != 3 {
		t.Fatalf("%+v %v", as, err)
	}
}
