package runner

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHeartbeatGoesUnhealthyWhenTheLoopStopsMakingProgress(t *testing.T) {
	hb := &Heartbeat{}
	started := time.Now().Add(-time.Hour) // process has been up a long time
	if hb.Healthy(started, time.Minute) {
		t.Fatal("a loop that never completed an iteration for an hour must be unhealthy")
	}
	hb.Beat()
	if !hb.Healthy(started, time.Minute) {
		t.Fatal("a fresh beat must be healthy")
	}
	hb.last.Store(time.Now().Add(-2 * time.Minute).UnixNano())
	if hb.Healthy(started, time.Minute) {
		t.Fatal("a stale beat must be unhealthy")
	}
	if !(&Heartbeat{}).Healthy(time.Now(), time.Minute) {
		t.Fatal("a process that just started must not be killed before its first iteration")
	}
	var nilHB *Heartbeat
	nilHB.Beat() // Run without a heartbeat must not crash
}

func TestHealthzReflectsTheHeartbeat(t *testing.T) {
	hb := &Heartbeat{}
	srv := httptest.NewServer(hb.Handler(50 * time.Millisecond))
	defer srv.Close()
	get := func() int {
		r, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	hb.Beat()
	if get() != 200 {
		t.Fatal("expected healthy right after a beat")
	}
	time.Sleep(120 * time.Millisecond)
	if get() != 503 {
		t.Fatal("expected unhealthy once the loop stalled")
	}
	hb.Beat()
	if get() != 200 {
		t.Fatal("expected recovery after the loop moves again")
	}
}
