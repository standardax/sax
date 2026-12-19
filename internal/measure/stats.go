package measure

import (
	"sort"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/stats"
)

// tooFewRuns is the number of runs below which a rate is reported as "too few runs to say".
const tooFewRuns = 5

// wilson is the Wilson score 95% interval for k successes in n trials: (0, 1) when n is 0
// (stats.Wilson).
func wilson(k, n int) (lo, hi float64) { return stats.Wilson(k, n) }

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
