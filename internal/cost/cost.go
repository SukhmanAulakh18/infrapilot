// Package cost computes per-tenant monthly SHOWBACK (not billing). Unit
// prices are configuration, with illustrative defaults.
package cost

import "math"

type Prices struct {
	StorageGBMonth float64 // $/GB-month
	ThroughputMBps float64 // $/MBps-month
	MemoryGBMonth  float64 // $/GB-month
}

// Illustrative prices; replace with your own via config.
var DefaultPrices = Prices{StorageGBMonth: 0.10, ThroughputMBps: 8.0, MemoryGBMonth: 6.0}

type Usage struct {
	StorageGB      float64
	ThroughputMBps float64
	MemoryGB       float64
}

type Line struct {
	Storage, Throughput, Memory, Total float64
}

func Showback(u Usage, p Prices) Line {
	l := Line{
		Storage:    round2(u.StorageGB * p.StorageGBMonth),
		Throughput: round2(u.ThroughputMBps * p.ThroughputMBps),
		Memory:     round2(u.MemoryGB * p.MemoryGBMonth),
	}
	l.Total = round2(l.Storage + l.Throughput + l.Memory)
	return l
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }
