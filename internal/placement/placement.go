// Package placement packs Kafka partition replicas onto brokers (rack-aware
// First-Fit-Decreasing), Elasticsearch shards onto nodes (disk watermark),
// and sizes Redis memory (spec 4.2).
package placement

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

// Partition is one Kafka partition; every replica occupies SizeGB on a broker.
type Partition struct {
	ID     string
	SizeGB float64
	RF     int
}

type Broker struct {
	ID       int
	Rack     int
	UsedGB   float64
	Replicas []string // "partitionID/replicaIndex"
}

type KafkaPlan struct {
	Brokers []*Broker
	// Assign maps partition ID to the broker IDs holding its replicas.
	Assign map[string][]int
}

var ErrInfeasible = errors.New("placement infeasible")

// KafkaFFD places replicas with First-Fit-Decreasing. Brokers are opened on
// demand, spread over `racks` racks. Replicas of one partition always land on
// different brokers and different racks. Requires racks >= RF.
func KafkaFFD(parts []Partition, brokerCapGB float64, racks int) (*KafkaPlan, error) {
	ps := append([]Partition(nil), parts...)
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].SizeGB > ps[j].SizeGB })

	plan := &KafkaPlan{Assign: map[string][]int{}}
	nextRack := 0
	for _, p := range ps {
		if p.RF < 1 || p.RF > racks {
			return nil, fmt.Errorf("%w: partition %s RF %d needs at least that many racks (have %d)", ErrInfeasible, p.ID, p.RF, racks)
		}
		if p.SizeGB <= 0 || p.SizeGB > brokerCapGB {
			return nil, fmt.Errorf("%w: partition %s size %.1f GB does not fit a %.1f GB broker", ErrInfeasible, p.ID, p.SizeGB, brokerCapGB)
		}
		usedRacks := map[int]bool{}
		for r := 0; r < p.RF; r++ {
			var chosen *Broker
			for _, b := range plan.Brokers { // first fit
				if !usedRacks[b.Rack] && b.UsedGB+p.SizeGB <= brokerCapGB+1e-9 {
					chosen = b
					break
				}
			}
			if chosen == nil { // open a new broker on a rack this partition has not used
				rack := nextRack % racks
				for usedRacks[rack] {
					rack = (rack + 1) % racks
				}
				nextRack = rack + 1
				chosen = &Broker{ID: len(plan.Brokers), Rack: rack}
				plan.Brokers = append(plan.Brokers, chosen)
			}
			chosen.UsedGB += p.SizeGB
			chosen.Replicas = append(chosen.Replicas, fmt.Sprintf("%s/%d", p.ID, r))
			usedRacks[chosen.Rack] = true
			plan.Assign[p.ID] = append(plan.Assign[p.ID], chosen.ID)
		}
	}
	return plan, nil
}

// LowerBound is ceil(total replica volume / broker capacity): no placement
// can use fewer brokers.
func LowerBound(parts []Partition, brokerCapGB float64) int {
	var total float64
	for _, p := range parts {
		total += p.SizeGB * float64(p.RF)
	}
	return int(math.Ceil(total/brokerCapGB - 1e-9))
}

// RoundRobinBrokers is the naive baseline: replicas dealt round-robin over n
// brokers (rack = id mod racks). It returns the smallest n for which every
// broker stays within capacity and replicas stay on distinct racks.
func RoundRobinBrokers(parts []Partition, brokerCapGB float64, racks int) int {
	for n := max(LowerBound(parts, brokerCapGB), racks); ; n++ {
		if n > 100000 {
			return -1
		}
		used := make([]float64, n)
		next, ok := 0, true
		for _, p := range parts {
			seenRack := map[int]bool{}
			for r := 0; r < p.RF && ok; r++ {
				placed := false
				for try := 0; try < n; try++ {
					b := (next + try) % n
					if !seenRack[b%racks] && used[b]+p.SizeGB <= brokerCapGB+1e-9 {
						used[b] += p.SizeGB
						seenRack[b%racks] = true
						next = b + 1
						placed = true
						break
					}
				}
				ok = placed
			}
			if !ok {
				break
			}
		}
		if ok {
			return n
		}
	}
}

// ---- Elasticsearch -----------------------------------------------------

type Node struct {
	ID     int
	DiskGB float64
	Used   float64
}

const DiskWatermark = 0.85

// ESBalance assigns shards (sizes in GB) to nodes, largest first onto the
// emptiest node, never exceeding the 85% disk watermark. It returns the node
// index per shard (input order).
func ESBalance(shards []float64, nodes []Node) ([]int, error) {
	idx := make([]int, len(shards))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return shards[idx[a]] > shards[idx[b]] })
	out := make([]int, len(shards))
	for _, i := range idx {
		best := -1
		for n := range nodes {
			if nodes[n].Used+shards[i] > nodes[n].DiskGB*DiskWatermark {
				continue
			}
			if best == -1 || nodes[n].Used < nodes[best].Used {
				best = n
			}
		}
		if best == -1 {
			return nil, fmt.Errorf("%w: shard of %.1f GB fits no node under the %.0f%% watermark", ErrInfeasible, shards[i], DiskWatermark*100)
		}
		nodes[best].Used += shards[i]
		out[i] = best
	}
	return out, nil
}

// ---- Redis -------------------------------------------------------------

// RedisSizeGB estimates maxmemory: keys x average value size x per-key
// overhead, plus fragmentation headroom and replication buffer headroom.
func RedisSizeGB(keys int64, avgBytes float64, overhead, fragmentation, replBuffer float64) float64 {
	raw := float64(keys) * avgBytes * overhead
	return raw * (1 + fragmentation + replBuffer) / (1 << 30)
}
