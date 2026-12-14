package service

import (
	"sync"
	"time"
)

// Refused lookups of a request id (wrong id, someone else's id) are audited,
// but a person probing ids must not be able to grow the permanent log without
// limit. Per subject and minute, the first few are logged in full, the next
// one is a single notice, and the rest are dropped. Refused writes (approve,
// submit, repair) are never capped. The counts are per process: with several
// API replicas a prober gets that many rows per replica, which is still bounded.
const (
	denyFull   = 5
	denyWindow = time.Minute
)

type denyDecision int

const (
	denyLog denyDecision = iota
	denyNotice
	denyDrop
)

type denyWin struct {
	start time.Time
	n     int
}

type denyGate struct {
	mu sync.Mutex
	m  map[string]*denyWin
}

func (g *denyGate) decide(subject string, now time.Time) denyDecision {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*denyWin{}
	}
	if len(g.m) > 1000 { // forget finished windows so the map cannot grow without bound
		for k, w := range g.m {
			if now.Sub(w.start) >= denyWindow {
				delete(g.m, k)
			}
		}
	}
	w := g.m[subject]
	if w == nil || now.Sub(w.start) >= denyWindow {
		w = &denyWin{start: now}
		g.m[subject] = w
	}
	w.n++
	switch {
	case w.n <= denyFull:
		return denyLog
	case w.n == denyFull+1:
		return denyNotice
	}
	return denyDrop
}
