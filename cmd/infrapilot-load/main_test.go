package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPercentilesUseTheNearestRank(t *testing.T) {
	var d []time.Duration
	for i := 1; i <= 100; i++ {
		d = append(d, time.Duration(i)*time.Millisecond)
	}
	for p, want := range map[float64]time.Duration{50: 50 * time.Millisecond, 95: 95 * time.Millisecond, 99: 99 * time.Millisecond, 100: 100 * time.Millisecond} {
		if got := percentile(d, p); got != want {
			t.Errorf("p%v = %v, want %v", p, got, want)
		}
	}
	// nearest rank rounds UP: 10 samples, p95 is the 10th, not the 9th
	ten := d[:10]
	if got := percentile(ten, 95); got != 10*time.Millisecond {
		t.Errorf("p95 of ten = %v", got)
	}
	if percentile(nil, 50) != 0 || percentile(d[:1], 99) != time.Millisecond {
		t.Fatal("empty and single-element input must not panic")
	}
}

func tokensFile(t *testing.T, lines ...string) string {
	f := filepath.Join(t.TempDir(), "t.txt")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// Every status is counted, a 429 is reported (never hidden or counted as a success), and each
// token is used.
func TestTheSummaryCountsEveryStatusAndSeparatesRateLimits(t *testing.T) {
	var n atomic.Int64
	seen := make(chan string, 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case seen <- r.Header.Get("Authorization"):
		default:
		}
		if n.Add(1)%4 == 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	code := run([]string{"-base", srv.URL, "-tokens", tokensFile(t, "alpha", "beta"), "-mode", "me", "-workers", "2", "-duration", "300ms"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	s := out.String()
	for _, want := range []string{"mode=me workers=2 tokens=2", "200=", "429=", "p95="} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	got := map[string]bool{}
	close(seen)
	for h := range seen {
		got[h] = true
	}
	if !got["Bearer alpha"] || !got["Bearer beta"] || len(got) != 2 {
		t.Errorf("calls must be spread over every token: %v", got)
	}
}

func TestSubmitSendsAUniqueNamePerCallAndAFailedRequestIsCounted(t *testing.T) {
	// A slice behind a lock, not a fixed-size channel: on a fast machine three workers can send more
	// than any channel size in 200ms, a full channel blocks the handler, and srv.Close() then waits for ever.
	var mu sync.Mutex
	var names []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		mu.Lock()
		names = append(names, b.String())
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	}))
	var out, errb bytes.Buffer
	if run([]string{"-base", srv.URL, "-tokens", tokensFile(t, "a"), "-mode", "submit", "-workers", "3", "-duration", "200ms"}, &out, &errb) != 0 {
		t.Fatal(errb.String())
	}
	srv.Close()
	seen := map[string]bool{}
	for _, b := range names {
		if seen[b] {
			t.Fatalf("a body was sent twice, so a submit would be refused as a duplicate:\n%s", b)
		}
		seen[b] = true
	}
	if len(seen) < 3 {
		t.Fatalf("only %d submits", len(seen))
	}
	out.Reset()
	if run([]string{"-base", "http://127.0.0.1:1", "-tokens", tokensFile(t, "a"), "-workers", "1", "-duration", "100ms"}, &out, &errb) != 0 || !strings.Contains(out.String(), "failed=") {
		t.Fatalf("a refused connection must show as failed:\n%s", out.String())
	}
}

func TestBadInputIsRefusedClearly(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{{}, {"-tokens", "/nonexistent"}, {"-tokens", tokensFile(t, "a"), "-mode", "nope"}, {"-tokens", tokensFile(t, "a"), "-workers", "0"}} {
		if run(args, &out, &errb) == 0 {
			t.Errorf("%v should fail", args)
		}
	}
}
