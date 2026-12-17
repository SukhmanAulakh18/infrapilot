package service

import (
	"context"
	"fmt"
	"math"

	"github.com/SukhmanAulakh18/infrapilot/internal/alloc"
	"github.com/SukhmanAulakh18/infrapilot/internal/cost"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// ClusterState is what the platform currently has and uses, in GB. A zero
// capacity means "not tracked": that resource is not capacity-checked.
// The numbers come from the limits file; reading live metrics is on docs/ROADMAP.md.
type ClusterState struct {
	KafkaGB, KafkaUsedGB float64
	RedisGB, RedisUsedGB float64
	ESGB, ESUsedGB       float64
	K8sGB, K8sUsedGB     float64 // memory the cluster can schedule, and what is promised
	Watermark            float64 // refuse to plan past this utilization; default 0.85
}

type resKind string

const (
	kafkaRes resKind = "kafka_gb"
	redisRes resKind = "redis_gb"
	esRes    resKind = "es_gb"
	k8sRes   resKind = "k8s_gb"
)

// footprint estimates how many GB a spec reserves, and which pool it uses.
func footprint(sp policy.Request) (resKind, float64, string) {
	switch sp.Type {
	case policy.Kafka:
		gb := sp.ExpectedMBps * 86400 * float64(sp.RetentionDays) / 1024 * float64(max(sp.ReplicationFactor, 1))
		note := ""
		if sp.ExpectedMBps == 0 {
			note = "no expected_mbps given: storage and cost exclude the topic's data volume"
		}
		return kafkaRes, gb, note
	case policy.ES:
		gb := sp.ExpectedStorageGB * float64(1+max(sp.Replicas, 0))
		note := ""
		if sp.ExpectedStorageGB == 0 {
			note = "no expected_storage_gb given: storage and cost estimate is zero"
		}
		return esRes, gb, note
	case policy.Redis:
		gb := sp.MaxMemoryGB
		if sp.Env == policy.Prod {
			gb *= 2 // primary + one replica
		}
		return redisRes, gb, ""
	case policy.Kubernetes:
		// The memory quota is the most the namespace may use, so it is what the cluster promises.
		return k8sRes, sp.MemoryGB, ""
	}
	return "", 0, ""
}

type CapacityReport struct {
	Resource      string  `json:"resource"`
	CapacityGB    float64 `json:"capacity_gb"`
	UsedGB        float64 `json:"used_gb"`
	ReservedGB    float64 `json:"reserved_gb"`
	RequestGB     float64 `json:"request_gb"`
	AfterPct      float64 `json:"utilization_after_pct"`
	WithinLimit   bool    `json:"within_watermark"`
	FairShareGB   float64 `json:"fair_share_gb,omitempty"`
	QuotaGB       float64 `json:"tenant_quota_gb"`
	TenantUsedGB  float64 `json:"tenant_used_gb"`
	QuotaWithinOK bool    `json:"within_quota"`
}

// assess computes capacity, quota and fair-share for a (policy-valid) spec
// against requests already pending or approved, which count as reservations.
func (s *Service) assess(ctx context.Context, spec policy.Request, skipID string) (*CapacityReport, cost.Line, []string, []policy.Violation, error) {
	kind, gb, note := footprint(spec)
	var notes []string
	if note != "" {
		notes = append(notes, note)
	}
	line := costFor(spec, kind, gb, s.lim.CostPrices())
	if kind == "" {
		return nil, line, notes, nil, nil
	}
	all, err := s.active(ctx)
	if err != nil {
		return nil, line, notes, nil, err
	}
	demand := map[string]float64{} // tenant -> outstanding GB in this pool, incl. this request
	var reserved float64
	for _, r := range all {
		if r.ID == skipID { // a request being reviewed is judged as if it were not yet counted
			continue
		}
		if r.oneShot() || (r.Status != PendingApproval && r.Status != Approved) {
			continue
		}
		k, g, _ := footprint(r.Spec)
		if k != kind {
			continue
		}
		reserved += g
		demand[r.Tenant] += g
	}
	demand[spec.Tenant] += gb

	cl, tier := s.cluster, spec.Tier
	capGB, usedGB := cl.pool(kind)
	rep := &CapacityReport{Resource: string(kind), CapacityGB: capGB, UsedGB: usedGB, ReservedGB: reserved,
		RequestGB: round1(gb), WithinLimit: true, QuotaWithinOK: true}

	var vs []policy.Violation
	q := quotaOf(s.lim.Tiers[tier].Quota, kind)
	rep.QuotaGB, rep.TenantUsedGB = q, round1(demand[spec.Tenant]-gb)
	if q > 0 && demand[spec.Tenant] > q+1e-9 {
		rep.QuotaWithinOK = false
		vs = append(vs, policy.Violation{Code: "quota_exceeded",
			Message: fmt.Sprintf("tenant %s would hold %.0f GB of %s against its tier %s quota of %.0f GB", spec.Tenant, demand[spec.Tenant], kind, tier, q),
			Fix:     fmt.Sprintf("reduce this request to at most %.0f GB, decline or withdraw one of your pending requests, or ask for a higher tier", math.Max(q-(demand[spec.Tenant]-gb), 0))})
	}
	if capGB > 0 {
		limit := capGB * cl.watermark()
		after := usedGB + reserved + gb
		rep.AfterPct = round1(100 * after / capGB)
		if after > limit+1e-9 {
			rep.WithinLimit = false
			// What would max-min fair sharing give this tenant out of the headroom?
			headroom := math.Max(limit-usedGB, 0)
			var ts []alloc.Tenant
			for tn, d := range demand {
				w := 1.0
				if tr, ok, _ := s.store.TierOf(ctx, tn); ok {
					if t, ok := s.lim.Tiers[tr]; ok && t.Weight > 0 {
						w = t.Weight
					}
				}
				ts = append(ts, alloc.Tenant{ID: tn, Demand: d, Weight: w})
			}
			rep.FairShareGB = round1(alloc.Allocate(headroom, ts)[spec.Tenant])
			vs = append(vs, policy.Violation{Code: "capacity_exceeded",
				Message: fmt.Sprintf("%s would reach %.1f%% of capacity, above the %.0f%% limit", kind, rep.AfterPct, cl.watermark()*100),
				Fix:     fmt.Sprintf("under contention the fair share for tenant %s is %.0f GB in total; reduce the request or wait for capacity", spec.Tenant, rep.FairShareGB)})
		}
	}
	return rep, line, notes, vs, nil
}

func (c ClusterState) watermark() float64 {
	if c.Watermark <= 0 {
		return 0.85
	}
	return c.Watermark
}

func (c ClusterState) pool(k resKind) (capGB, usedGB float64) {
	switch k {
	case kafkaRes:
		return c.KafkaGB, c.KafkaUsedGB
	case redisRes:
		return c.RedisGB, c.RedisUsedGB
	case esRes:
		return c.ESGB, c.ESUsedGB
	case k8sRes:
		return c.K8sGB, c.K8sUsedGB
	}
	return 0, 0
}

func quotaOf(q limits.Quota, k resKind) float64 {
	switch k {
	case kafkaRes:
		return q.KafkaGB
	case redisRes:
		return q.RedisGB
	case esRes:
		return q.ESGB
	case k8sRes:
		return q.K8sGB
	}
	return 0
}

func costFor(sp policy.Request, kind resKind, gb float64, p cost.Prices) cost.Line {
	u := cost.Usage{}
	switch kind {
	case kafkaRes:
		u.StorageGB, u.ThroughputMBps = gb, sp.ExpectedMBps
	case esRes:
		u.StorageGB = gb
	case redisRes, k8sRes:
		u.MemoryGB = gb
	}
	return cost.Showback(u, p)
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }

// QuotaLine is how much of one pool a team holds against its tier's quota.
type QuotaLine struct {
	Resource string  `json:"resource"`
	QuotaGB  float64 `json:"quota_gb"`
	UsedGB   float64 `json:"used_gb"`
	Pct      float64 `json:"used_pct"`
	Level    string  `json:"level"`
}

// QuotaUsage is the caller's team's reserved storage in each pool (pending and
// approved requests count, as in plan and submit) next to its tier's quota. A
// caller without a team, such as an approver, gets an empty list.
func (s *Service) QuotaUsage(ctx context.Context, p rbac.Principal) ([]QuotaLine, error) {
	if p.TenantID == "" {
		return []QuotaLine{}, nil
	}
	if err := rbac.Authorize(p, rbac.ReadResources, p.TenantID, ""); err != nil {
		return nil, err
	}
	tier, ok, err := s.store.TierOf(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	all, err := s.activeFor(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	used := map[resKind]float64{}
	for _, r := range all {
		if r.Tenant != p.TenantID || r.oneShot() || (r.Status != PendingApproval && r.Status != Approved) {
			continue
		}
		if k, g, _ := footprint(r.Spec); k != "" {
			used[k] += g
		}
	}
	q := s.lim.Tiers[tier].Quota
	out := []QuotaLine{}
	for _, k := range []resKind{kafkaRes, esRes, redisRes, k8sRes} {
		qg := quotaOf(q, k)
		l := QuotaLine{Resource: string(k), QuotaGB: qg, UsedGB: round1(used[k]), Level: levelFor(used[k], qg)}
		if qg > 0 {
			l.Pct = round1(100 * used[k] / qg)
		}
		out = append(out, l)
	}
	return out, nil
}
