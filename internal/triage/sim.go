// Package triage is the consumer-lag incident slice: a deterministic simulator
// of a Kafka consumer group, read-only metric tools, a rule-based diagnosis
// that produces an evidence-backed scaling proposal, and an executor that
// refuses to act without human approval and hard bounds. Everything decisive is
// plain code; a language model may later be asked only to phrase the
// explanation, never to decide or to act.
package triage

// Sim models one consumer group on a topic. One tick is one minute.
type Sim struct {
	Partitions      int
	Replicas        int
	PerConsumerRate float64 // messages/second one consumer can process
	Arrival         float64 // messages/second produced
	Lag             float64
	History         []float64 // lag after each tick
	Logs            []string
}

const tickSeconds = 60

// Step advances one minute.
func (s *Sim) Step() {
	cap := s.capacity()
	s.Lag += (s.Arrival - cap) * tickSeconds
	if s.Lag < 0 {
		s.Lag = 0
	}
	s.History = append(s.History, s.Lag)
}

// A consumer group cannot use more consumers than partitions.
func (s *Sim) effective() int { return min(s.Replicas, s.Partitions) }

func (s *Sim) capacity() float64 { return float64(s.effective()) * s.PerConsumerRate }

// Metrics is the read-only surface the triage logic is allowed to see.
type Metrics interface {
	LagSeries() []float64
	CPU() float64 // 0..1 average consumer utilization
	ArrivalRate() float64
	Replicas() int
	Partitions() int
	PerConsumerRate() float64
	RecentLogs() []string
}

// View adapts a Sim to the read-only Metrics interface.
func (s *Sim) View() Metrics { return simView{s} }

type simView struct{ s *Sim }

func (v simView) LagSeries() []float64     { return append([]float64(nil), v.s.History...) }
func (v simView) ArrivalRate() float64     { return v.s.Arrival }
func (v simView) Replicas() int            { return v.s.Replicas }
func (v simView) Partitions() int          { return v.s.Partitions }
func (v simView) PerConsumerRate() float64 { return v.s.PerConsumerRate }
func (v simView) RecentLogs() []string     { return append([]string(nil), v.s.Logs...) }
func (v simView) CPU() float64 {
	c := v.s.capacity()
	if c <= 0 {
		return 1
	}
	if v.s.Lag > 0 {
		return 1 // backlog keeps every consumer busy
	}
	return min(1, v.s.Arrival/c)
}
