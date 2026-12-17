package service

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// specSeq gives every test request its own resource name: one open request per
// resource is the rule, and most tests need many requests, not the rule.
var specSeq atomic.Int64

func kafkaSpec(tenant string, mbps float64) policy.Request {
	return policy.Request{Type: policy.Kafka, Tenant: tenant, Env: policy.Prod, Name: fmt.Sprintf("%s.orders.events%d", tenant, specSeq.Add(1)),
		Partitions: 6, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete", ExpectedMBps: mbps}
}

func devOf(tenant string) rbac.Principal {
	return rbac.Principal{Subject: "dev-" + tenant, Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: tenant, Envs: rbac.AllEnvs}
}

// 0.1 MBps x 86400 s x 7 days / 1024 x RF 3 = ~177 GB.
func TestPlanReportsCostAndCapacity(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000, KafkaUsedGB: 300})
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.1))
	if err != nil || !pl.Decision.Allowed {
		t.Fatalf("%+v %v", pl, err)
	}
	if pl.Capacity == nil || pl.Capacity.RequestGB < 176 || pl.Capacity.RequestGB > 178 {
		t.Fatalf("request GB: %+v", pl.Capacity)
	}
	if pl.Capacity.AfterPct < 47 || pl.Capacity.AfterPct > 48 { // (300+177)/1000
		t.Errorf("after pct %v", pl.Capacity.AfterPct)
	}
	if pl.Cost == nil || pl.Cost.Total <= 0 {
		t.Errorf("cost missing: %+v", pl.Cost)
	}
}

func TestMissingThroughputIsFlaggedNotSilent(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	pl, _ := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0))
	if len(pl.Notes) == 0 {
		t.Error("a spec without expected_mbps must say its estimate excludes data volume")
	}
}

func TestCapacityExceededDeniesWithFairShare(t *testing.T) {
	s := New(map[string]string{"acme": "A", "globex": "B"}, time.Hour).
		WithCluster(ClusterState{KafkaGB: 1000, KafkaUsedGB: 400}) // headroom to 85%: 450 GB
	// globex (tier B) reserves 177 GB first.
	if _, err := s.Submit(bg, devOf("globex"), kafkaSpec("globex", 0.1)); err != nil {
		t.Fatal(err)
	}
	// acme (tier A) now asks for ~590 GB, which cannot fit.
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.33))
	if err != nil {
		t.Fatal(err)
	}
	if pl.Decision.Allowed {
		t.Fatal("over-capacity request allowed")
	}
	found := false
	for _, v := range pl.Decision.Violations {
		if v.Code == "capacity_exceeded" {
			found = true
		}
	}
	if !found {
		t.Fatalf("violations: %+v", pl.Decision.Violations)
	}
	// Weighted max-min: headroom 450 GB, acme weight 2 (tier A), globex weight 1
	// (tier B). Both demands exceed their weighted share (300 and 150), so
	// acme gets exactly 2/3 of the headroom.
	if g := pl.Capacity.FairShareGB; g < 299 || g > 301 {
		t.Errorf("acme fair share %v, want 300", g)
	}
}

func TestQuotaPerTenant(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)               // tier B Kafka quota: 1000 GB
	pl, _ := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.6)) // ~1063 GB
	if pl.Decision.Allowed {
		t.Fatal("request over the tenant quota allowed")
	}
	if pl.Decision.Violations[0].Code != "quota_exceeded" {
		t.Errorf("%+v", pl.Decision.Violations)
	}
}

func TestSubmitBlockedByCapacityAndPendingCountsAsReservation(t *testing.T) {
	s := New(map[string]string{"acme": "A"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
	if _, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.3)); err != nil { // ~532 GB of 850
		t.Fatal(err)
	}
	_, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.3)) // pending one is a reservation
	if _, ok := err.(*PolicyError); !ok {
		t.Fatalf("second submit should be refused by capacity, got %v", err)
	}
}

// Two requests that each fit alone must never both be accepted when together
// they exceed the watermark, even when submitted at the same instant.
func TestConcurrentSubmitsCannotOverbook(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(2, 12).Draw(t, "n")
		s := New(map[string]string{"acme": "A"}, time.Hour).WithCluster(ClusterState{KafkaGB: 1000})
		done := make(chan bool, n)
		for i := 0; i < n; i++ {
			go func() { _, err := s.Submit(bg, devOf("acme"), kafkaSpec("acme", 0.3)); done <- err == nil }()
		}
		ok := 0
		for i := 0; i < n; i++ {
			if <-done {
				ok++
			}
		}
		rs, _ := s.store.ListRequestsFor(bg, "", 0)
		var total float64
		for _, r := range rs {
			_, g, _ := footprint(r.Spec)
			total += g
		}
		if len(rs) != ok || total > 850+1e-6 {
			t.Fatalf("accepted %d, stored %d, reserved %.0f GB over the 850 GB limit", ok, len(rs), total)
		}
	})
}

func TestRedisAndESFootprints(t *testing.T) {
	_, gb, _ := footprint(policy.Request{Type: policy.Redis, Env: policy.Prod, MaxMemoryGB: 4})
	if gb != 8 {
		t.Errorf("prod redis includes a replica: %v", gb)
	}
	_, gb, _ = footprint(policy.Request{Type: policy.ES, ExpectedStorageGB: 100, Replicas: 1})
	if gb != 200 {
		t.Errorf("es with one replica: %v", gb)
	}
}

// The numbers in force must be the operator's, not the built-ins.
func TestOperatorLimitsReplaceBuiltInQuotaAndPrices(t *testing.T) {
	lc := limits.Default()
	tr := lc.Tiers["B"]
	tr.Quota.KafkaGB = 50 // far below the built-in 1000
	lc.Tiers["B"] = tr
	lc.Prices.StorageGBMonth = 1.0 // 10x the built-in
	s := New(map[string]string{"acme": "B"}, time.Hour).WithLimits(lc)
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.1)) // ~177 GB
	if err != nil {
		t.Fatal(err)
	}
	var q bool
	for _, v := range pl.Decision.Violations {
		q = q || v.Code == "quota_exceeded"
	}
	if !q {
		t.Fatalf("the operator's 50 GB quota must reject ~177 GB, got %+v", pl.Decision)
	}
	// 177 GB at $1/GB-month would be ~$177; the built-in $0.10 would give ~$18.
	if pl.Cost == nil || pl.Cost.Storage < 100 {
		t.Fatalf("operator prices not applied: %+v", pl.Cost)
	}
}

func TestOperatorTierTableDrivesPolicy(t *testing.T) {
	lc := limits.Default()
	tr := lc.Tiers["B"]
	tr.MaxPartitions = 2
	lc.Tiers["B"] = tr
	r := kafkaSpec("acme", 0)
	r.Tier = "B"
	if d := policy.EvaluateWith(r, lc.PolicyTiers()); d.Allowed {
		t.Fatal("6 partitions must exceed the operator's cap of 2")
	}
	r.Tier = "Z"
	if d := policy.EvaluateWith(r, lc.PolicyTiers()); d.Allowed || d.Violations[0].Code != "unknown_tier" {
		t.Fatal("a tier missing from the operator's table must be unknown")
	}
}

// Through the service, not just the policy function: a tier cap in the
// operator's file must actually deny a submission.
func TestServiceEnforcesOperatorTierCaps(t *testing.T) {
	lc := limits.Default()
	tr := lc.Tiers["B"]
	tr.MaxPartitions = 2
	lc.Tiers["B"] = tr
	s := New(map[string]string{"acme": "B"}, time.Hour).WithLimits(lc)
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0)) // 6 partitions
	if err != nil {
		t.Fatal(err)
	}
	if pl.Decision.Allowed {
		t.Fatal("6 partitions must be denied under the operator's cap of 2")
	}
	if d := New(map[string]string{"acme": "B"}, time.Hour); d != nil {
		if pl2, _ := d.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0)); !pl2.Decision.Allowed {
			t.Fatalf("control: the same request is fine under the built-in cap: %+v", pl2.Decision)
		}
	}
}

func TestOperatorWatermarkAndCapacityReachTheService(t *testing.T) {
	lc := limits.Default()
	lc.Watermark = 0.10 // 100 GB usable of 1000; the request is ~177 GB
	lc.Cluster.Kafka = limits.Pool{CapacityGB: 1000}
	s := New(map[string]string{"acme": "B"}, time.Hour).WithLimits(lc)
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.1))
	if err != nil {
		t.Fatal(err)
	}
	var c bool
	for _, v := range pl.Decision.Violations {
		c = c || v.Code == "capacity_exceeded"
	}
	if !c {
		t.Fatalf("a 10%% watermark must refuse 177 GB of 1000: %+v", pl.Decision)
	}
}

func nsSpec(name string, mem float64) policy.Request {
	return policy.Request{Type: policy.Kubernetes, Tenant: "acme", Env: policy.Dev, Name: name, CPUCores: 2, MemoryGB: mem, MaxPods: 20}
}

// A namespace reserves the memory it may use, is priced as memory, and counts against the team's quota and the cluster.
func TestAKubernetesNamespaceReservesItsMemoryAgainstQuotaAndCluster(t *testing.T) {
	lim := limits.Default() // tier B: 64 GB of namespace memory, 32 GB per namespace
	s := New(map[string]string{"acme": "B"}, time.Hour).WithLimits(lim).WithCluster(ClusterState{K8sGB: 100, K8sUsedGB: 10, Watermark: 0.85})
	pl, err := s.PlanRequest(bg, devOf("acme"), nsSpec("acme-a", 16))
	if err != nil || !pl.Decision.Allowed || pl.Capacity == nil || pl.Capacity.Resource != "k8s_gb" || pl.Capacity.RequestGB != 16 {
		t.Fatalf("%+v %v", pl, err)
	}
	if pl.Cost == nil || pl.Cost.Memory <= 0 {
		t.Fatalf("a namespace is priced by its memory: %+v", pl.Cost)
	}
	for _, n := range []string{"acme-a", "acme-b", "acme-c"} { // 3 x 16 = 48 of the 64 GB quota
		if _, err := s.Submit(bg, devOf("acme"), nsSpec(n, 16)); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
	}
	if _, err := s.Submit(bg, devOf("acme"), nsSpec("acme-d", 17)); err == nil {
		t.Fatal("48 + 17 GB is past the tier's 64 GB quota and must be refused")
	}
	lines, _ := s.QuotaUsage(bg, devOf("acme"))
	var got float64
	for _, l := range lines {
		if l.Resource == "k8s_gb" {
			got = l.UsedGB
		}
	}
	if got != 48 {
		t.Fatalf("the quota page counts the namespaces: %v", got)
	}
}
