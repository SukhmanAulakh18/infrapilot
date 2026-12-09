package placement

import (
	"errors"
	"fmt"
	"math"
	"testing"

	"pgregory.net/rapid"
)

func genParts(t *rapid.T, capGB float64, racks int) []Partition {
	n := rapid.IntRange(1, 60).Draw(t, "n")
	ps := make([]Partition, n)
	for i := range ps {
		ps[i] = Partition{
			ID:     fmt.Sprintf("p%d", i),
			SizeGB: rapid.Float64Range(0.5, capGB).Draw(t, "size"),
			RF:     rapid.IntRange(1, racks).Draw(t, "rf"),
		}
	}
	return ps
}

// Validity: nothing over capacity, every replica placed, replicas of a
// partition on distinct brokers AND distinct racks, never below the bound.
func TestKafkaFFDValid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		capGB := rapid.Float64Range(10, 500).Draw(t, "cap")
		racks := rapid.IntRange(1, 4).Draw(t, "racks")
		ps := genParts(t, capGB, racks)
		plan, err := KafkaFFD(ps, capGB, racks)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range plan.Brokers {
			if b.UsedGB > capGB+1e-6 {
				t.Fatalf("broker %d over capacity: %v > %v", b.ID, b.UsedGB, capGB)
			}
		}
		for _, p := range ps {
			ids := plan.Assign[p.ID]
			if len(ids) != p.RF {
				t.Fatalf("%s: %d replicas placed, want %d", p.ID, len(ids), p.RF)
			}
			seenB, seenR := map[int]bool{}, map[int]bool{}
			for _, id := range ids {
				r := plan.Brokers[id].Rack
				if seenB[id] || seenR[r] {
					t.Fatalf("%s: replicas share a broker or rack", p.ID)
				}
				seenB[id], seenR[r] = true, true
			}
		}
		if lb := LowerBound(ps, capGB); len(plan.Brokers) < lb {
			t.Fatalf("used %d brokers, below lower bound %d", len(plan.Brokers), lb)
		}
	})
}

func TestKafkaInfeasible(t *testing.T) {
	if _, err := KafkaFFD([]Partition{{"a", 10, 3}}, 100, 2); !errors.Is(err, ErrInfeasible) {
		t.Errorf("RF > racks: %v", err)
	}
	if _, err := KafkaFFD([]Partition{{"a", 200, 1}}, 100, 3); !errors.Is(err, ErrInfeasible) {
		t.Errorf("oversize: %v", err)
	}
}

// Reproducible benchmark: FFD vs round-robin vs lower bound on a fixed
// synthetic workload (deterministic sizes, not real traffic).
func TestFFDBeatsRoundRobinSynthetic(t *testing.T) {
	var ps []Partition
	for i := 0; i < 200; i++ {
		size := 5 + float64((i*37)%90) // 5..94 GB, deterministic
		ps = append(ps, Partition{fmt.Sprintf("p%d", i), size, 3})
	}
	plan, err := KafkaFFD(ps, 1000, 3)
	if err != nil {
		t.Fatal(err)
	}
	lb, rr := LowerBound(ps, 1000), RoundRobinBrokers(ps, 1000, 3)
	t.Logf("synthetic: lower bound=%d FFD=%d round-robin=%d efficiency=%.1f%%", lb, len(plan.Brokers), rr, 100*float64(lb)/float64(len(plan.Brokers)))
	if len(plan.Brokers) > rr {
		t.Errorf("FFD (%d) used more brokers than round-robin (%d)", len(plan.Brokers), rr)
	}
}

func TestESBalanceWatermark(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(t, "nodes")
		nodes := make([]Node, n)
		for i := range nodes {
			nodes[i] = Node{ID: i, DiskGB: 1000}
		}
		shards := rapid.SliceOfN(rapid.Float64Range(1, 50), 0, 60).Draw(t, "shards")
		got, err := ESBalance(shards, nodes)
		if err != nil {
			if !errors.Is(err, ErrInfeasible) {
				t.Fatal(err)
			}
			return
		}
		used := make([]float64, n)
		for i, nd := range got {
			used[nd] += shards[i]
		}
		for i, u := range used {
			if u > 1000*DiskWatermark+1e-6 {
				t.Fatalf("node %d at %.1f GB breaches the watermark", i, u)
			}
		}
	})
}

func TestESInfeasible(t *testing.T) {
	if _, err := ESBalance([]float64{900}, []Node{{ID: 0, DiskGB: 1000}}); !errors.Is(err, ErrInfeasible) {
		t.Error("shard over watermark accepted")
	}
}

func TestRedisSize(t *testing.T) {
	// 10M keys x 200 B x 1.5 overhead, +20% fragmentation +10% replication buffer
	got := RedisSizeGB(10_000_000, 200, 1.5, 0.2, 0.1)
	want := 10_000_000.0 * 200 * 1.5 * 1.3 / (1 << 30)
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("got %v want %v", got, want)
	}
}
