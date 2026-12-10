package measure

import (
	"math"
	"sort"

	"github.com/standardax/sax/internal/runfiles"
)

// z95 is the normal quantile for a two-sided 95% interval.
const z95 = 1.959963984540054

// tooFewRuns is the number of runs below which a rate is reported as "too few runs to say".
const tooFewRuns = 5

// wilson is the Wilson score 95% interval for k successes in n trials: (0, 1) when n is 0.
func wilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	p := float64(k) / float64(n)
	nf := float64(n)
	z2 := z95 * z95
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := z95 * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	lo, hi = math.Max(0, center-half), math.Min(1, center+half)
	// Rounding can leave the bounds a hair off at the edges.
	if k == 0 {
		lo = 0
	}
	if k == n {
		hi = 1
	}
	return lo, hi
}

// rate is a proportion with its Wilson interval, numStats a summary of numbers (runfiles').
type (
	rate     = runfiles.Proportion
	numStats = runfiles.NumStats
)

func rateOf(k, n int) rate {
	r := rate{K: k, N: n, TooFew: n < tooFewRuns}
	if n > 0 {
		r.Rate = float64(k) / float64(n)
	}
	r.Lo, r.Hi = wilson(k, n)
	return r
}

func summarize(xs []float64) numStats {
	if len(xs) == 0 {
		return numStats{}
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	sum := 0.0
	for _, x := range s {
		sum += x
	}
	med := s[len(s)/2]
	if len(s)%2 == 0 {
		med = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return numStats{N: len(s), Mean: sum / float64(len(s)), Median: med, Min: s[0], Max: s[len(s)-1]}
}
