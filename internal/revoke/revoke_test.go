package revoke

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
)

var t0 = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func cacheOf(es ...Entry) *Cache {
	c := NewCache(func(context.Context) ([]Entry, error) { return es, nil })
	c.now = func() time.Time { return t0 }
	_ = c.Refresh(context.Background())
	return c
}

func TestRetentionOutlivesAnyToken(t *testing.T) {
	if Retention < auth.MaxTTL+time.Minute {
		t.Fatalf("an entry could expire while a token it covers is still valid: %v < %v", Retention, auth.MaxTTL)
	}
}

func TestJTIRevocationHitsOnlyThatToken(t *testing.T) {
	c := cacheOf(Entry{Kind: KindJTI, Key: "tok-1", Expires: t0.Add(time.Hour)})
	if !c.Revoked("tok-1", "dana", t0) {
		t.Fatal("revoked token accepted")
	}
	if c.Revoked("tok-2", "dana", t0) {
		t.Fatal("another token of the same subject was revoked")
	}
}

func TestSubjectCutoffCoversEarlierTokensNotLaterOnes(t *testing.T) {
	cut := t0
	c := cacheOf(Entry{Kind: KindSubject, Key: "dana", Cutoff: cut, Expires: t0.Add(time.Hour)})
	for name, iat := range map[string]time.Time{
		"long before":       cut.Add(-time.Hour),
		"same second":       cut,
		"same second, late": cut.Add(900 * time.Millisecond),
	} {
		if !c.Revoked("x", "dana", iat) {
			t.Errorf("%s: not revoked", name)
		}
	}
	if c.Revoked("x", "dana", cut.Add(time.Second)) {
		t.Error("a token issued after the cutoff must work (that is how access is restored)")
	}
	if c.Revoked("x", "someone-else", cut.Add(-time.Hour)) {
		t.Error("another subject was affected")
	}
}

func TestLatestCutoffWinsAndExpiredEntriesAreDropped(t *testing.T) {
	c := cacheOf(
		Entry{Kind: KindSubject, Key: "dana", Cutoff: t0.Add(-2 * time.Hour), Expires: t0.Add(time.Hour)},
		Entry{Kind: KindSubject, Key: "dana", Cutoff: t0.Add(-time.Hour), Expires: t0.Add(time.Hour)},
		Entry{Kind: KindJTI, Key: "old", Expires: t0.Add(-time.Second)}, // already expired
	)
	if !c.Revoked("x", "dana", t0.Add(-90*time.Minute)) {
		t.Error("the later cutoff must cover tokens between the two cutoffs")
	}
	if c.Revoked("old", "z", t0) {
		t.Error("an expired entry is still enforced")
	}
}

func TestFailedRefreshKeepsThePreviousList(t *testing.T) {
	fail := false
	c := NewCache(func(context.Context) ([]Entry, error) {
		if fail {
			return nil, errors.New("database down")
		}
		return []Entry{{Kind: KindJTI, Key: "tok", Expires: time.Now().Add(time.Hour)}}, nil
	})
	if err := c.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := c.Refresh(context.Background()); err == nil {
		t.Fatal("expected the refresh error")
	}
	if !c.Revoked("tok", "s", time.Now()) {
		t.Fatal("a database blip un-revoked a token")
	}
}

func TestNewCacheStartsEmptyAndLastRefreshTracksSuccess(t *testing.T) {
	c := NewCache(func(context.Context) ([]Entry, error) { return nil, nil })
	if c.Revoked("a", "b", time.Now()) || !c.LastRefresh().IsZero() {
		t.Fatal("fresh cache")
	}
	_ = c.Refresh(context.Background())
	if c.LastRefresh().IsZero() {
		t.Fatal("refresh time not recorded")
	}
}
