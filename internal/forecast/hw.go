// Package forecast implements additive Holt-Winters (level + trend + seasonal)
// with prediction intervals, time-to-exhaustion and a rolling-origin
// backtest (spec 4.3).
package forecast

import (
	"errors"
	"math"
)

type Params struct{ Alpha, Beta, Gamma float64 }

// Model is a fitted additive Holt-Winters model positioned at the end of the
// training series.
type Model struct {
	P        Params
	M        int // season length
	level    float64
	trend    float64
	season   []float64 // season[i] applies to step t where t mod M == i (relative to series start)
	n        int
	Sigma    float64 // std dev of one-step in-sample residuals
	SSE      float64
	residual int
}

var ErrTooShort = errors.New("need at least two full seasons of data")

// Fit grid-searches smoothing parameters to minimise one-step SSE.
func Fit(y []float64, m int) (*Model, error) {
	if m < 2 || len(y) < 2*m {
		return nil, ErrTooShort
	}
	var best *Model
	for _, a := range []float64{0.05, 0.1, 0.2, 0.3, 0.5, 0.7, 0.9} {
		for _, b := range []float64{0.01, 0.05, 0.1, 0.2} {
			for _, g := range []float64{0.05, 0.1, 0.2, 0.3, 0.5} {
				mod := run(y, m, Params{a, b, g})
				if best == nil || mod.SSE < best.SSE {
					best = mod
				}
			}
		}
	}
	return best, nil
}

func run(y []float64, m int, p Params) *Model {
	var s1, s2 float64
	for i := 0; i < m; i++ {
		s1 += y[i]
		s2 += y[m+i]
	}
	s1 /= float64(m)
	s2 /= float64(m)
	level := s1
	trend := (s2 - s1) / float64(m)
	season := make([]float64, m)
	for i := 0; i < m; i++ {
		season[i] = y[i] - s1
	}
	var sse float64
	cnt := 0
	for t := 0; t < len(y); t++ {
		si := t % m
		pred := level + trend + season[si]
		if t >= m { // first season only initialises
			e := y[t] - pred
			sse += e * e
			cnt++
		}
		newLevel := p.Alpha*(y[t]-season[si]) + (1-p.Alpha)*(level+trend)
		trend = p.Beta*(newLevel-level) + (1-p.Beta)*trend
		season[si] = p.Gamma*(y[t]-newLevel) + (1-p.Gamma)*season[si]
		level = newLevel
	}
	sigma := 0.0
	if cnt > 0 {
		sigma = math.Sqrt(sse / float64(cnt))
	}
	return &Model{P: p, M: m, level: level, trend: trend, season: season, n: len(y), Sigma: sigma, SSE: sse, residual: cnt}
}

// Point returns the h-step-ahead point forecast (h >= 1).
func (m *Model) Point(h int) float64 {
	return m.level + float64(h)*m.trend + m.season[(m.n+h-1)%m.M]
}

// Interval returns the point forecast and a two-sided interval using the
// additive Holt-Winters forecast variance (Hyndman et al.):
// var_h = sigma^2 * (1 + sum_{j=1}^{h-1} c_j^2),
// c_j = alpha*(1+j*beta) + gamma*(1-alpha)*[j mod m == 0].
// z=1.96 gives ~95% two-sided.
func (m *Model) Interval(h int, z float64) (lo, pt, hi float64) {
	pt = m.Point(h)
	v := 1.0
	for j := 1; j < h; j++ {
		c := m.P.Alpha * (1 + float64(j)*m.P.Beta)
		if j%m.M == 0 {
			c += m.P.Gamma * (1 - m.P.Alpha)
		}
		v += c * c
	}
	w := z * m.Sigma * math.Sqrt(v)
	return pt - w, pt, pt + w
}

// Exhaustion says how many steps until a resource reaches capacity.
type Exhaustion struct {
	P50, P95 int // steps ahead; -1 = not within the horizon
}

// TimeToExhaustion scans up to `horizon` steps. P50 is when the point
// forecast first reaches capacity. P95 is the pessimistic case: when the
// one-sided 95% upper bound (z=1.645) first reaches capacity, so P95 <= P50.
func (m *Model) TimeToExhaustion(capacity float64, horizon int) Exhaustion {
	e := Exhaustion{-1, -1}
	for h := 1; h <= horizon; h++ {
		_, pt, hi := m.Interval(h, 1.645)
		if e.P95 < 0 && hi >= capacity {
			e.P95 = h
		}
		if e.P50 < 0 && pt >= capacity {
			e.P50 = h
		}
		if e.P50 >= 0 && e.P95 >= 0 {
			break
		}
	}
	return e
}

type BacktestResult struct {
	MAPE     float64 // mean absolute percentage error, as a fraction
	Coverage float64 // fraction of actuals inside the 95% interval
	Origins  int
}

// Backtest is a rolling-origin evaluation: refit at each origin (every
// `step` points after `minTrain`), forecast `h` ahead, compare with actuals.
func Backtest(y []float64, m, minTrain, h, step int) (BacktestResult, error) {
	var ape, inside float64
	n := 0
	for origin := minTrain; origin+h <= len(y); origin += step {
		mod, err := Fit(y[:origin], m)
		if err != nil {
			return BacktestResult{}, err
		}
		lo, pt, hi := mod.Interval(h, 1.96)
		actual := y[origin+h-1]
		if actual != 0 {
			ape += math.Abs(actual-pt) / math.Abs(actual)
		}
		if actual >= lo && actual <= hi {
			inside++
		}
		n++
	}
	if n == 0 {
		return BacktestResult{}, ErrTooShort
	}
	return BacktestResult{MAPE: ape / float64(n), Coverage: inside / float64(n), Origins: n}, nil
}
