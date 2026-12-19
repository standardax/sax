// Package stats holds the interval arithmetic sax's reports share: the Wilson score interval for
// one proportion and the Newcombe-Wilson interval for a difference of two. A standard-library
// leaf, so the measurement engine (internal/measure) and the command line's output contract
// (internal/clicontract) compute the same numbers without importing each other.
package stats

import "math"

// Z95 is the normal quantile for a two-sided 95% interval.
const Z95 = 1.959963984540054

// Wilson is the Wilson score 95% interval for k successes in n trials: (0, 1) when n is 0. The
// bounds are clamped to [0, 1], and pinned to 0 when k is 0 and to 1 when k is n.
func Wilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	p := float64(k) / float64(n)
	nf := float64(n)
	z2 := Z95 * Z95
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := Z95 * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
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

// Newcombe is the Newcombe-Wilson (hybrid score, method 10) 95% interval for p1 - p2, where p1 is
// k1/n1 and p2 is k2/n2: the estimate d and its bounds, clamped to [-1, 1]. With either n 0 it is
// 0 in (-1, 1). A caller comparing an older run with a newer one passes the newer side first.
func Newcombe(k1, n1, k2, n2 int) (d, lo, hi float64) {
	if n1 == 0 || n2 == 0 {
		return 0, -1, 1
	}
	p1, p2 := float64(k1)/float64(n1), float64(k2)/float64(n2)
	l1, u1 := Wilson(k1, n1)
	l2, u2 := Wilson(k2, n2)
	d = p1 - p2
	// sq converts each square, so it isn't fused with the sum (see price.Cost), and the interval
	// is the same on every platform.
	sq := func(x float64) float64 { return float64(x * x) }
	return d, math.Max(-1, d-math.Sqrt(sq(p1-l1)+sq(u2-p2))), math.Min(1, d+math.Sqrt(sq(u1-p1)+sq(p2-l2)))
}
