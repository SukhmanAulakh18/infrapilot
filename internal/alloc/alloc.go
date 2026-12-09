// Package alloc implements weighted max-min fair allocation by
// water-filling (spec 4.1) and Jain's fairness index.
package alloc

import (
	"math"
	"sort"
)

// Tenant is one claimant. Weight is the tier weight (> 0).
type Tenant struct {
	ID     string
	Demand float64
	Weight float64
}

// Allocate shares capacity among tenants. Properties (property-tested):
//  1. 0 <= grant <= demand
//  2. sum(grants) <= capacity (and == min(capacity, sum(demand)))
//  3. max-min: a tenant below its demand never gets less per unit weight
//     than any other tenant.
//
// Invalid tenants (weight <= 0, negative demand) get 0.
func Allocate(capacity float64, tenants []Tenant) map[string]float64 {
	grants := make(map[string]float64, len(tenants))
	var active []Tenant
	for _, t := range tenants {
		grants[t.ID] = 0
		if t.Weight > 0 && t.Demand > 0 {
			active = append(active, t)
		}
	}
	if capacity <= 0 {
		return grants
	}
	// Smallest demand-per-weight first: they saturate first.
	sort.Slice(active, func(i, j int) bool {
		return active[i].Demand/active[i].Weight < active[j].Demand/active[j].Weight
	})
	remaining := capacity
	for len(active) > 0 {
		var wsum float64
		for _, t := range active {
			wsum += t.Weight
		}
		level := remaining / wsum // fair share per unit weight
		first := active[0]
		if first.Demand/first.Weight <= level {
			grants[first.ID] = first.Demand
			remaining -= first.Demand
			active = active[1:]
			continue
		}
		for _, t := range active {
			grants[t.ID] = level * t.Weight
		}
		break
	}
	return grants
}

// FirstComeFirstServed is the naive baseline used to show the fairness gain.
func FirstComeFirstServed(capacity float64, tenants []Tenant) map[string]float64 {
	grants := make(map[string]float64, len(tenants))
	for _, t := range tenants {
		g := math.Min(math.Max(t.Demand, 0), math.Max(capacity, 0))
		grants[t.ID] = g
		capacity -= g
	}
	return grants
}

// Jain returns Jain's fairness index of grant/demand ratios, in (0,1];
// 1 means every tenant got the same fraction of what it asked for.
func Jain(tenants []Tenant, grants map[string]float64) float64 {
	var sum, sumSq float64
	n := 0
	for _, t := range tenants {
		if t.Demand <= 0 {
			continue
		}
		x := grants[t.ID] / t.Demand
		sum += x
		sumSq += x * x
		n++
	}
	if n == 0 || sumSq == 0 {
		return 1
	}
	return sum * sum / (float64(n) * sumSq)
}
