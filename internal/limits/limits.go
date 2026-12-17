// Package limits loads the numbers an operator must own: tier caps, per-tenant
// quotas, fair-share weights, cluster capacity, the capacity watermark and unit
// prices. They were hard-coded placeholders; now they come from a file that is
// parsed strictly and validated, and the server refuses to start on a bad one.
package limits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"

	"github.com/SukhmanAulakh18/infrapilot/internal/cost"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

type Quota struct {
	KafkaGB float64 `json:"kafka_gb"`
	RedisGB float64 `json:"redis_gb"`
	ESGB    float64 `json:"es_gb"`
	K8sGB   float64 `json:"k8s_gb"` // memory quota across a team's namespaces; 0 = unlimited
}

type Tier struct {
	MaxPartitions    int     `json:"max_partitions"`
	MaxRetentionDays int     `json:"max_retention_days"`
	MaxRedisMemoryGB float64 `json:"max_redis_memory_gb"`
	// Per-namespace Kubernetes caps. All three zero (or left out) means the tier gets no namespaces.
	MaxK8sCPU      float64 `json:"max_k8s_cpu,omitempty"`
	MaxK8sMemoryGB float64 `json:"max_k8s_memory_gb,omitempty"`
	MaxK8sPods     int     `json:"max_k8s_pods,omitempty"`
	Weight         float64 `json:"weight"` // fair-share weight under contention
	Quota          Quota   `json:"quota"`  // per-tenant total footprint; 0 = unlimited
}

// Pool is one backend's capacity. Zero capacity means "not tracked": requests
// to that backend are not capacity-checked (and the server says so at startup).
type Pool struct {
	CapacityGB float64 `json:"capacity_gb"`
	UsedGB     float64 `json:"used_gb"` // static until live metrics exist
}

type Cluster struct {
	Kafka Pool `json:"kafka"`
	Redis Pool `json:"redis"`
	ES    Pool `json:"elasticsearch"`
	K8s   Pool `json:"kubernetes"` // capacity_gb is the cluster's schedulable memory
}

type Prices struct {
	StorageGBMonth float64 `json:"storage_gb_month"`
	ThroughputMBps float64 `json:"throughput_mbps_month"`
	MemoryGBMonth  float64 `json:"memory_gb_month"`
}

type Config struct {
	Watermark float64         `json:"watermark"` // refuse to plan past this utilization, (0,1]
	Cluster   Cluster         `json:"cluster"`
	Tiers     map[string]Tier `json:"tiers"`
	Prices    Prices          `json:"prices"`
	// Illustrative marks numbers nobody measured (the shipped examples and the
	// built-in defaults). Remove it from the file once the numbers are yours.
	Illustrative bool `json:"illustrative,omitempty"`
}

// Default reproduces the old built-in values so existing deployments and tests
// behave identically until an operator supplies a file. The server logs a
// warning when it runs on these.
func Default() Config {
	return Config{
		Watermark: 0.85, Illustrative: true,
		Tiers: map[string]Tier{
			"A": {MaxPartitions: 48, MaxRetentionDays: 90, MaxRedisMemoryGB: 32, MaxK8sCPU: 32, MaxK8sMemoryGB: 128, MaxK8sPods: 200, Weight: 2, Quota: Quota{KafkaGB: 4000, RedisGB: 128, ESGB: 4000, K8sGB: 512}},
			"B": {MaxPartitions: 12, MaxRetentionDays: 30, MaxRedisMemoryGB: 8, MaxK8sCPU: 8, MaxK8sMemoryGB: 32, MaxK8sPods: 50, Weight: 1, Quota: Quota{KafkaGB: 1000, RedisGB: 32, ESGB: 1000, K8sGB: 64}},
		},
		Prices: Prices{StorageGBMonth: cost.DefaultPrices.StorageGBMonth, ThroughputMBps: cost.DefaultPrices.ThroughputMBps, MemoryGBMonth: cost.DefaultPrices.MemoryGBMonth},
	}
}

// Parse reads JSON strictly: unknown fields, trailing data and missing
// sections are errors, because a typo such as "watermrk" would otherwise
// silently fall back to a default.
func Parse(b []byte) (Config, error) {
	var c Config
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("limits: %w", err)
	}
	if dec.More() {
		return Config{}, errors.New("limits: trailing data after the JSON document")
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("limits: %w", err)
	}
	return Parse(b)
}

func bad(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) || v < 0 }

// Validate reports every problem at once so an operator fixes the file in one pass.
func (c Config) Validate() error {
	var ps []string
	add := func(f string, a ...any) { ps = append(ps, fmt.Sprintf(f, a...)) }
	if !(c.Watermark > 0 && c.Watermark <= 1) {
		add("watermark must be in (0, 1], got %v", c.Watermark)
	}
	for name, p := range map[string]Pool{"kafka": c.Cluster.Kafka, "redis": c.Cluster.Redis, "elasticsearch": c.Cluster.ES, "kubernetes": c.Cluster.K8s} {
		switch {
		case bad(p.CapacityGB) || bad(p.UsedGB):
			add("cluster.%s: capacity_gb and used_gb must be finite and non-negative", name)
		case p.CapacityGB == 0 && p.UsedGB > 0:
			add("cluster.%s: used_gb is set but capacity_gb is 0", name)
		case p.UsedGB > p.CapacityGB:
			add("cluster.%s: used_gb %.0f exceeds capacity_gb %.0f", name, p.UsedGB, p.CapacityGB)
		}
	}
	if len(c.Tiers) == 0 {
		add("tiers: at least one tier is required")
	}
	for name, t := range c.Tiers {
		if name == "" {
			add("tiers: a tier needs a name")
		}
		if t.MaxPartitions <= 0 || t.MaxRetentionDays <= 0 || !(t.MaxRedisMemoryGB > 0) || math.IsInf(t.MaxRedisMemoryGB, 0) {
			add("tier %s: max_partitions, max_retention_days and max_redis_memory_gb must be positive", name)
		}
		if !(t.Weight > 0) || math.IsInf(t.Weight, 0) {
			add("tier %s: weight must be positive (a zero weight would starve the tier under contention)", name)
		}
		if bad(t.MaxK8sCPU) || bad(t.MaxK8sMemoryGB) || t.MaxK8sPods < 0 || math.IsInf(t.MaxK8sCPU, 0) || math.IsInf(t.MaxK8sMemoryGB, 0) {
			add("tier %s: max_k8s_cpu, max_k8s_memory_gb and max_k8s_pods must be finite and not negative", name)
		}
		if bad(t.Quota.KafkaGB) || bad(t.Quota.RedisGB) || bad(t.Quota.ESGB) || bad(t.Quota.K8sGB) {
			add("tier %s: quotas must be finite and non-negative", name)
		}
	}
	if bad(c.Prices.StorageGBMonth) || bad(c.Prices.ThroughputMBps) || bad(c.Prices.MemoryGBMonth) {
		add("prices must be finite and non-negative")
	}
	if len(ps) == 0 {
		return nil
	}
	sort.Strings(ps)
	return fmt.Errorf("limits: %d problem(s):\n - %s", len(ps), join(ps))
}

func join(ps []string) string {
	out := ps[0]
	for _, p := range ps[1:] {
		out += "\n - " + p
	}
	return out
}

// Warnings lists legal but suspicious settings, for the startup log.
func (c Config) Warnings() []string {
	var w []string
	for name, p := range map[string]Pool{"kafka": c.Cluster.Kafka, "redis": c.Cluster.Redis, "elasticsearch": c.Cluster.ES, "kubernetes": c.Cluster.K8s} {
		if p.CapacityGB == 0 {
			w = append(w, "cluster."+name+" has no capacity_gb: requests to it are not capacity-checked")
		}
	}
	for name, t := range c.Tiers {
		for k, pair := range map[string][2]float64{"kafka": {t.Quota.KafkaGB, c.Cluster.Kafka.CapacityGB}, "redis": {t.Quota.RedisGB, c.Cluster.Redis.CapacityGB}, "elasticsearch": {t.Quota.ESGB, c.Cluster.ES.CapacityGB}, "kubernetes": {t.Quota.K8sGB, c.Cluster.K8s.CapacityGB}} {
			if pair[1] > 0 && pair[0] > pair[1] {
				w = append(w, fmt.Sprintf("tier %s %s quota %.0f GB exceeds the whole cluster (%.0f GB): the quota can never bind", name, k, pair[0], pair[1]))
			}
		}
	}
	sort.Strings(w)
	return w
}

// PolicyTiers is the shape the policy engine consumes.
func (c Config) PolicyTiers() map[string]policy.Tier {
	m := make(map[string]policy.Tier, len(c.Tiers))
	for n, t := range c.Tiers {
		m[n] = policy.Tier{Name: n, MaxPartitions: t.MaxPartitions, MaxRetentionDays: t.MaxRetentionDays, MaxRedisMemoryGB: t.MaxRedisMemoryGB,
			MaxK8sCPU: t.MaxK8sCPU, MaxK8sMemoryGB: t.MaxK8sMemoryGB, MaxK8sPods: t.MaxK8sPods}
	}
	return m
}

func (c Config) CostPrices() cost.Prices {
	return cost.Prices{StorageGBMonth: c.Prices.StorageGBMonth, ThroughputMBps: c.Prices.ThroughputMBps, MemoryGBMonth: c.Prices.MemoryGBMonth}
}
