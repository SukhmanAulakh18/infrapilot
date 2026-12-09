package triage

import (
	"context"
	"errors"
	"fmt"

	"github.com/SukhmanAulakh18/platformhub/internal/mcpserver"
	"github.com/SukhmanAulakh18/platformhub/internal/rbac"
	"github.com/SukhmanAulakh18/platformhub/internal/sizing"
)

type Cause string

const (
	Healthy              Cause = "healthy"
	ProcessingBottleneck Cause = "processing_bottleneck"
	ConsumersStalled     Cause = "consumers_stalled"
)

// Proposal is a suggested scale-up. It carries the evidence behind it and has
// no effect until Execute is called with human approval.
type Proposal struct {
	Agent      string // identity that raised it; may never approve it
	Deployment string
	Env        rbac.Env
	From, To   int
	Partitions int
	Capped     bool // wanted more consumers than partitions allow
}

type Report struct {
	Cause    Cause                 `json:"cause"`
	Summary  string                `json:"summary"`
	Evidence []string              `json:"evidence"`
	Logs     []mcpserver.Untrusted `json:"logs"` // untrusted text, sanitized, flagged if suspicious
	Proposal *Proposal             `json:"proposal,omitempty"`
	Verify   string                `json:"verification_plan,omitempty"`
}

const (
	targetUtil   = 0.7
	cpuSaturated = 0.85
	cpuIdle      = 0.5
)

// Investigate is read-only and deterministic: the same metrics always give the
// same report. Log lines are included as sanitized evidence but never influence
// the decision.
func Investigate(agent, deployment string, env rbac.Env, m Metrics) Report {
	r := Report{}
	for _, l := range m.RecentLogs() {
		r.Logs = append(r.Logs, mcpserver.Sanitize(l))
	}
	lag := m.LagSeries()
	if len(lag) < 3 {
		r.Cause, r.Summary = Healthy, "not enough data to judge (need at least 3 samples)"
		return r
	}
	first, last := lag[0], lag[len(lag)-1]
	r.Evidence = append(r.Evidence,
		fmt.Sprintf("consumer lag moved from %.0f to %.0f messages over %d minutes", first, last, len(lag)),
		fmt.Sprintf("consumer CPU %.0f%%, %d replicas, %d partitions, arrival %.0f msg/s, per-consumer rate %.0f msg/s",
			m.CPU()*100, m.Replicas(), m.Partitions(), m.ArrivalRate(), m.PerConsumerRate()))
	growing := last > first*1.5 && last-first > 100
	if !growing {
		r.Cause, r.Summary = Healthy, "lag is stable or draining; no action needed"
		return r
	}
	if m.CPU() < cpuIdle {
		r.Cause = ConsumersStalled
		r.Summary = "lag is growing while consumers are mostly idle: adding replicas will not help"
		r.Evidence = append(r.Evidence, "low CPU with rising lag points to stuck consumers, a rebalance loop, or a poison message")
		r.Verify = "inspect consumer group state and the oldest unconsumed offset before changing replicas"
		return r
	}
	if m.CPU() < cpuSaturated {
		r.Cause, r.Summary = Healthy, "lag is rising but consumers are not saturated; watch for another few minutes"
		return r
	}
	r.Cause = ProcessingBottleneck
	need, fix, err := sizing.Check(m.Partitions(), m.ArrivalRate(), 1/m.PerConsumerRate(), targetUtil)
	if err != nil {
		r.Cause, r.Summary = Healthy, "cannot size consumers from these metrics: "+err.Error()
		return r
	}
	to := need
	capped := false
	if to > m.Partitions() {
		to, capped = m.Partitions(), true
		r.Evidence = append(r.Evidence, "partition limit: "+fix)
	}
	if to <= m.Replicas() {
		r.Summary = "consumers are saturated but already at the most this partition count allows; increase partitions (needs approval)"
		return r
	}
	r.Summary = fmt.Sprintf("arrival exceeds consumer capacity; scale from %d to %d consumers", m.Replicas(), to)
	r.Proposal = &Proposal{Agent: agent, Deployment: deployment, Env: env, From: m.Replicas(), To: to, Partitions: m.Partitions(), Capped: capped}
	r.Verify = "lag should start falling within a few minutes and CPU return below 85%; roll back if not"
	return r
}

var (
	ErrBounds   = errors.New("scale target outside allowed bounds")
	ErrApproval = errors.New("approval requirements not met")
)

// Scaler changes replicas. The only thing the triage code can ever ask of it.
type Scaler interface {
	Scale(ctx context.Context, deployment string, replicas int) error
}

// Execute applies an approved proposal. Hard bounds are enforced here, in
// code, whatever the proposal or its approvers say: only scale-ups, never above
// the partition count. Approval follows the platform rule: humans only, not the
// requesting agent, and prod needs two distinct approvers.
func Execute(ctx context.Context, p Proposal, approvers []rbac.Principal, sc Scaler) error {
	if p.To <= p.From || p.To < 1 || p.To > p.Partitions {
		return fmt.Errorf("%w: %d -> %d with %d partitions", ErrBounds, p.From, p.To, p.Partitions)
	}
	var subs []string
	for _, a := range approvers {
		if a.Kind != rbac.KindHuman {
			return fmt.Errorf("%w: %s is not a human", ErrApproval, a.Subject)
		}
		if err := rbac.CanApprove(a, p.Agent, "", p.Env); err != nil {
			return fmt.Errorf("%w: %v", ErrApproval, err)
		}
		subs = append(subs, a.Subject)
	}
	need := 1
	if p.Env == rbac.EnvProd {
		need = 2
	}
	if len(distinct(subs, p.Agent)) < need {
		return fmt.Errorf("%w: need %d distinct approvers", ErrApproval, need)
	}
	return sc.Scale(ctx, p.Deployment, p.To)
}

func distinct(subs []string, exclude string) map[string]bool {
	m := map[string]bool{}
	for _, s := range subs {
		if s != "" && s != exclude {
			m[s] = true
		}
	}
	return m
}

// Verified reports whether lag is falling over the last n samples after a change.
func Verified(m Metrics, n int) bool {
	l := m.LagSeries()
	if len(l) < n+1 {
		return false
	}
	return l[len(l)-1] < l[len(l)-1-n] || l[len(l)-1] == 0
}
