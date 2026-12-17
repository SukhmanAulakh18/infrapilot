package service

import (
	"context"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// Alert levels for a pool or a quota: how close it is to full.
const (
	LevelOK       = "ok"
	LevelWarning  = "warning"  // 80% or more
	LevelCritical = "critical" // 90% or more
	LevelOver     = "over"     // above 100%
)

// levelFor maps a used/limit pair to an alert level. A zero limit means "not
// tracked" and is always ok.
func levelFor(used, limit float64) string {
	if limit <= 0 {
		return LevelOK
	}
	switch r := used / limit; {
	case r > 1+1e-9:
		return LevelOver
	case r >= 0.9:
		return LevelCritical
	case r >= 0.8:
		return LevelWarning
	}
	return LevelOK
}

// Pinger is an optional Store capability: a cheap round trip to the database.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Ready reports whether the service can do its job now: the store answers.
// The answer is reused for a second, so a flood of /readyz calls (it needs no
// login) costs the database at most one ping a second per process.
func (s *Service) Ready(ctx context.Context) error {
	p, ok := s.store.(Pinger)
	if !ok {
		return nil
	}
	s.readyMu.Lock()
	defer s.readyMu.Unlock()
	if now := s.now(); !s.readyAt.IsZero() && now.Sub(s.readyAt) >= 0 && now.Sub(s.readyAt) < time.Second {
		return s.readyErr
	}
	s.readyErr, s.readyAt = p.Ping(ctx), s.now()
	return s.readyErr
}

// PoolLine is one shared pool's use against its capacity.
type PoolLine struct {
	Resource   string  `json:"resource"`
	CapacityGB float64 `json:"capacity_gb"`
	UsedGB     float64 `json:"used_gb"`
	ReservedGB float64 `json:"reserved_gb"` // held by open requests (pending and approved), as planning counts it
	Pct        float64 `json:"utilization_pct"`
	Level      string  `json:"level"`
}

// Ops is what an operator needs at a glance, taken from the same data the
// checks use. It holds no tenant detail beyond counts.
type Ops struct {
	Pending              int        `json:"pending_requests"`
	Approved             int        `json:"approved_requests"`
	OldestPendingSeconds float64    `json:"oldest_pending_seconds"`
	Pools                []PoolLine `json:"pools"`
	WatermarkPct         float64    `json:"watermark_pct"`
	IllustrativeLimits   bool       `json:"illustrative_limits"` // the numbers above were not measured
}

// OpsSnapshot computes Ops without an authorization check (for metrics).
func (s *Service) OpsSnapshot(ctx context.Context) (Ops, error) {
	all, err := s.active(ctx)
	if err != nil {
		return Ops{}, err
	}
	now := s.now()
	o := Ops{Pools: []PoolLine{}, WatermarkPct: round1(s.cluster.watermark() * 100), IllustrativeLimits: s.lim.Illustrative}
	reserved := map[resKind]float64{}
	for _, r := range all {
		if r.RepairOf != "" {
			continue
		}
		retiring := r.RetireOf != "" // a person still has to decide it, but it reserves nothing
		switch r.Status {
		case PendingApproval:
			o.Pending++
			if age := now.Sub(r.Created).Seconds(); age > o.OldestPendingSeconds {
				o.OldestPendingSeconds = age
			}
		case Approved:
			o.Approved++
		default:
			continue
		}
		if retiring {
			continue
		}
		if k, g, _ := footprint(r.Spec); k != "" { // the same rule PlanRequest uses
			reserved[k] += g
		}
	}
	o.OldestPendingSeconds = float64(int64(o.OldestPendingSeconds))
	for _, k := range []resKind{kafkaRes, esRes, redisRes, k8sRes} {
		capGB, usedGB := s.cluster.pool(k)
		if capGB <= 0 {
			continue
		}
		after := usedGB + reserved[k]
		o.Pools = append(o.Pools, PoolLine{Resource: string(k), CapacityGB: capGB, UsedGB: round1(usedGB), ReservedGB: round1(reserved[k]),
			Pct: round1(100 * after / capGB), Level: levelFor(after, capGB)})
	}
	return o, nil
}

// Operations is OpsSnapshot for a person who may view capacity.
func (s *Service) Operations(ctx context.Context, p rbac.Principal) (Ops, error) {
	if err := rbac.Authorize(p, rbac.ViewCapacity, "", ""); err != nil {
		return Ops{}, err
	}
	return s.OpsSnapshot(ctx)
}
