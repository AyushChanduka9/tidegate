// Package judge compares servers on the new config with servers on the old
// one. The statistics in this file are pure functions; queries live in prom.go.
package judge

import (
	"math"
	"sort"

	"tidegate/internal/rollout"
)

// Counts are requests seen by one group during the bake.
type Counts struct {
	Bad   float64 `json:"bad"`
	Total float64 `json:"total"`
}

func (c Counts) Rate() float64 {
	if c.Total == 0 {
		return 0
	}
	return c.Bad / c.Total
}

type RatioLimits struct {
	MinRequests    float64
	MaxAbsIncrease float64
	Alpha          float64
}

type RatioResult struct {
	Result  rollout.VerdictResult
	Canary  Counts
	Control Counts
	P       float64 // chance of a canary this bad if the config made no difference
}

// Ratio compares two error rates. A FAIL needs a difference that is unlikely
// to be luck and also large enough to matter: with enough traffic any tiny
// difference becomes significant.
func Ratio(canary, control Counts, l RatioLimits) RatioResult {
	r := RatioResult{Canary: canary, Control: control, P: 1}
	if canary.Total < l.MinRequests || control.Total < l.MinRequests {
		r.Result = rollout.Inconclusive
		return r
	}
	r.P = FisherP(canary, control)
	r.Result = rollout.Pass
	if canary.Rate()-control.Rate() > l.MaxAbsIncrease && r.P < l.Alpha {
		r.Result = rollout.Fail
	}
	return r
}

// FisherP is the one-sided p-value of Fisher's exact test: given all errors of
// both groups, the chance that at least this many land in the canary. A z-test
// is not good enough here. It assumes large counts, and a small canary often
// expects less than one error, where two unlucky requests look like an outage.
func FisherP(canary, control Counts) float64 {
	// Prometheus extrapolates, so counts arrive as fractions.
	x, n1, n2 := math.Round(canary.Bad), math.Round(canary.Total), math.Round(control.Total)
	bad := x + math.Round(control.Bad)
	n1, n2 = max(n1, x), max(n2, bad-x)
	choose := func(n, k float64) float64 { // natural logarithm of "n choose k"
		a, _ := math.Lgamma(n + 1)
		b, _ := math.Lgamma(k + 1)
		c, _ := math.Lgamma(n - k + 1)
		return a - b - c
	}
	if x <= max(0, bad-n2) {
		return 1 // every possible outcome is at least this bad
	}
	term := math.Exp(choose(n1, x) + choose(n2, bad-x) - choose(n1+n2, bad))
	p := term
	for k := x; k < min(n1, bad); k++ {
		term *= (n1 - k) / (k + 1) * (bad - k) / (n2 - bad + k + 1)
		p += term
	}
	return min(p, 1)
}

// Buckets maps a histogram's upper bound to its cumulative count.
type Buckets map[float64]float64

func (b Buckets) Total() float64 { return b[math.Inf(1)] }

// Quantile interpolates inside the bucket that holds the quantile, the way
// Prometheus does. Returns NaN when there is no data.
func (b Buckets) Quantile(q float64) float64 {
	total := b.Total()
	if total == 0 {
		return math.NaN()
	}
	bounds := make([]float64, 0, len(b))
	for le := range b {
		bounds = append(bounds, le)
	}
	sort.Float64s(bounds)
	rank := q * total
	prevLe, prevCount := 0.0, 0.0
	for _, le := range bounds {
		if b[le] >= rank {
			if math.IsInf(le, 1) {
				return prevLe // beyond the largest finite bucket
			}
			if b[le] == prevCount {
				return le
			}
			return prevLe + (le-prevLe)*(rank-prevCount)/(b[le]-prevCount)
		}
		prevLe, prevCount = le, b[le]
	}
	return prevLe
}
