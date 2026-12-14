package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

type countingPinger struct {
	*MemStore
	n   int
	err error
}

func (c *countingPinger) Ping(context.Context) error { c.n++; return c.err }

func TestReadyReusesItsAnswerForASecond(t *testing.T) {
	st := &countingPinger{MemStore: NewMemStore(nil)}
	s := NewWithStore(st, time.Hour)
	now := time.Now()
	s.now = func() time.Time { return now }
	for i := 0; i < 100; i++ {
		if err := s.Ready(bg); err != nil {
			t.Fatal(err)
		}
	}
	if st.n != 1 {
		t.Fatalf("100 calls in one second pinged the database %d times, want 1", st.n)
	}
	st.err = errors.New("down")
	now = now.Add(1100 * time.Millisecond)
	if err := s.Ready(bg); err == nil || st.n != 2 {
		t.Fatalf("after a second the database must be asked again and its failure reported: %v, %d pings", err, st.n)
	}
}
