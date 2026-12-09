package cost

import "testing"

func TestShowback(t *testing.T) {
	l := Showback(Usage{StorageGB: 500, ThroughputMBps: 10, MemoryGB: 4}, DefaultPrices)
	want := Line{Storage: 50, Throughput: 80, Memory: 24, Total: 154}
	if l != want {
		t.Errorf("got %+v want %+v", l, want)
	}
	if z := Showback(Usage{}, DefaultPrices); z.Total != 0 {
		t.Errorf("zero usage costs %v", z.Total)
	}
}
