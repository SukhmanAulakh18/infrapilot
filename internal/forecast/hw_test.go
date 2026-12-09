package forecast

import (
	"math"
	"math/rand"
	"testing"
)

// synth builds a deterministic SYNTHETIC daily disk-usage series (GB):
// linear growth + weekly seasonality + gaussian noise, fixed seed.
func synth(n int, noise float64) []float64 {
	r := rand.New(rand.NewSource(42))
	weekly := []float64{0, 4, 6, 5, 3, -8, -10}
	y := make([]float64, n)
	for t := range y {
		y[t] = 500 + 2.0*float64(t) + weekly[t%7] + r.NormFloat64()*noise
	}
	return y
}

func TestNoiselessSeriesIsRecovered(t *testing.T) {
	y := synth(120, 0)
	m, err := Fit(y, 7)
	if err != nil {
		t.Fatal(err)
	}
	for h := 1; h <= 14; h++ {
		want := 500 + 2.0*float64(len(y)+h-1) + []float64{0, 4, 6, 5, 3, -8, -10}[(len(y)+h-1)%7]
		if got := m.Point(h); math.Abs(got-want) > 0.5 {
			t.Errorf("h=%d got %.2f want %.2f", h, got, want)
		}
	}
}

func TestTooShort(t *testing.T) {
	if _, err := Fit(make([]float64, 10), 7); err != ErrTooShort {
		t.Errorf("got %v", err)
	}
}

func TestIntervalWidensWithHorizon(t *testing.T) {
	m, _ := Fit(synth(150, 3), 7)
	var prev float64
	for h := 1; h <= 30; h++ {
		lo, _, hi := m.Interval(h, 1.96)
		if hi-lo < prev-1e-9 {
			t.Fatalf("interval narrowed at h=%d", h)
		}
		prev = hi - lo
	}
}

func TestTimeToExhaustion(t *testing.T) {
	y := synth(140, 2) // ends near 500+2*140 = 780 GB, growing 2 GB/day
	m, _ := Fit(y, 7)
	e := m.TimeToExhaustion(1000, 365)
	t.Logf("capacity 1000 GB: P50=%d days, P95(pessimistic)=%d days", e.P50, e.P95)
	// true crossing: (1000-780)/2 = ~110 days
	if e.P50 < 95 || e.P50 > 125 {
		t.Errorf("P50 %d days far from the true ~110", e.P50)
	}
	if e.P95 < 0 || e.P95 > e.P50 {
		t.Errorf("P95 %d must be <= P50 %d", e.P95, e.P50)
	}
	if got := m.TimeToExhaustion(1e9, 30); got.P50 != -1 || got.P95 != -1 {
		t.Errorf("unreachable capacity: %+v", got)
	}
}

// Reported in the README as SYNTHETIC data results.
func TestBacktestSynthetic(t *testing.T) {
	y := synth(300, 3)
	r, err := Backtest(y, 7, 100, 7, 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("synthetic backtest: origins=%d MAPE=%.3f%% coverage95=%.1f%%", r.Origins, 100*r.MAPE, 100*r.Coverage)
	if r.MAPE > 0.02 {
		t.Errorf("MAPE %.3f too high", r.MAPE)
	}
	if r.Coverage < 0.85 {
		t.Errorf("95%% interval coverage only %.2f", r.Coverage)
	}
}
