package alloc

import (
	"fmt"
	"math"
	"testing"

	"pgregory.net/rapid"
)

const eps = 1e-6

func genTenants(t *rapid.T) []Tenant {
	n := rapid.IntRange(1, 12).Draw(t, "n")
	ts := make([]Tenant, n)
	for i := range ts {
		ts[i] = Tenant{
			ID:     fmt.Sprintf("t%d", i),
			Demand: rapid.Float64Range(0, 1000).Draw(t, "demand"),
			Weight: rapid.Float64Range(0.1, 10).Draw(t, "weight"),
		}
	}
	return ts
}

func TestProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ts := genTenants(t)
		capacity := rapid.Float64Range(0, 5000).Draw(t, "capacity")
		g := Allocate(capacity, ts)

		var sum, demand float64
		for _, x := range ts {
			got := g[x.ID]
			if got < -eps || got > x.Demand+eps {
				t.Fatalf("%s grant %v outside [0, %v]", x.ID, got, x.Demand)
			}
			sum += got
			demand += x.Demand
		}
		if sum > capacity+eps {
			t.Fatalf("sum %v > capacity %v", sum, capacity)
		}
		// Work-conserving: hands out min(capacity, total demand).
		if math.Abs(sum-math.Min(capacity, demand)) > 1e-4 {
			t.Fatalf("sum %v want %v", sum, math.Min(capacity, demand))
		}
		// Max-min: an unsatisfied tenant never gets less per weight
		// than anyone else.
		for _, a := range ts {
			if g[a.ID] >= a.Demand-eps {
				continue
			}
			for _, b := range ts {
				if g[a.ID]/a.Weight < g[b.ID]/b.Weight-1e-6 {
					t.Fatalf("%s (unsatisfied, %v/w) below %s (%v/w)", a.ID, g[a.ID]/a.Weight, b.ID, g[b.ID]/b.Weight)
				}
			}
		}
	})
}

// Max-min is leximin-optimal: the worst-off tenant (per weight, capped at
// its demand) is never worse off than under first-come-first-served.
// (Jain's index on grant/demand ratios is NOT guaranteed to improve; a
// first draft of this test asserted that and rapid disproved it.)
func TestWorstOffNeverWorseThanFCFS(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ts := genTenants(t)
		capacity := rapid.Float64Range(1, 3000).Draw(t, "capacity")
		worst := func(g map[string]float64) float64 {
			m := math.Inf(1)
			for _, x := range ts {
				if x.Demand <= 0 {
					continue
				}
				m = math.Min(m, math.Min(g[x.ID], x.Demand)/x.Weight)
			}
			return m
		}
		fair := worst(Allocate(capacity, ts))
		naive := worst(FirstComeFirstServed(capacity, ts))
		if fair < naive-1e-9 {
			t.Fatalf("fair worst-off %v < fcfs %v", fair, naive)
		}
	})
}

func TestJainBounds(t *testing.T) {
	ts := []Tenant{{"a", 10, 1}, {"b", 10, 1}}
	if j := Jain(ts, map[string]float64{"a": 5, "b": 5}); math.Abs(j-1) > eps {
		t.Errorf("equal ratios: %v", j)
	}
	if j := Jain(ts, map[string]float64{"a": 10, "b": 0}); math.Abs(j-0.5) > eps {
		t.Errorf("one starved: %v", j)
	}
}

func TestKnownCase(t *testing.T) {
	ts := []Tenant{{"a", 2, 1}, {"b", 4, 1}, {"c", 10, 1}, {"d", 10, 1}}
	g := Allocate(20, ts)
	want := map[string]float64{"a": 2, "b": 4, "c": 7, "d": 7}
	for k, v := range want {
		if math.Abs(g[k]-v) > eps {
			t.Errorf("%s: got %v want %v", k, g[k], v)
		}
	}
	// Weighted: tier-2 tenant gets double the share under contention.
	g = Allocate(30, []Tenant{{"x", 100, 2}, {"y", 100, 1}})
	if math.Abs(g["x"]-20) > eps || math.Abs(g["y"]-10) > eps {
		t.Errorf("weighted: %v", g)
	}
}

func TestEdgeCases(t *testing.T) {
	if g := Allocate(0, []Tenant{{"a", 5, 1}}); g["a"] != 0 {
		t.Error("zero capacity")
	}
	if g := Allocate(10, []Tenant{{"a", 5, 0}, {"b", -1, 1}}); g["a"] != 0 || g["b"] != 0 {
		t.Error("invalid tenants must get nothing")
	}
	if g := Allocate(100, nil); len(g) != 0 {
		t.Error("nil tenants")
	}
}
