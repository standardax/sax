// Package stats holds the arithmetic sax's reports share: the Wilson score interval for
// one proportion, the Newcombe-Wilson interval for a difference of two, Fisher's exact test and
// Holm's adjustment for many such tests. A standard-library
// leaf, so the measurement engine (internal/measure) and the command line's output contract
// (internal/clicontract) compute the same numbers without importing each other.
package stats

import (
	"math"
	"sort"
)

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

// FisherP is the two-sided p-value of Fisher's exact test that k1 of n1 and k2 of n2 come from one
// rate: the probability, given both totals, of a table no likelier than the one seen. It is exact
// at any n, so it never understates p for a few runs (an interval inverted to a p-value can). 1
// when either n is 0 or nobody (or everybody) passed.
func FisherP(k1, n1, k2, n2 int) float64 {
	if n1 <= 0 || n2 <= 0 {
		return 1
	}
	k, n := k1+k2, n1+n2
	if k == 0 || k == n {
		return 1
	}
	lg := func(x int) float64 { v, _ := math.Lgamma(float64(x + 1)); return v }
	// logp is the hypergeometric log probability of a of the k passes falling in the first n1 runs.
	logp := func(a int) float64 {
		return float64(lg(n1)-lg(a)-lg(n1-a)) + float64(lg(n2)-lg(k-a)-lg(n2-k+a)) - float64(lg(n)-lg(k)-lg(n-k))
	}
	seen := logp(k1)
	p := 0.0
	for a := max(0, k-n2); a <= min(k, n1); a++ {
		// A relative tolerance keeps tables as likely as the one seen from dropping out on rounding.
		if l := logp(a); l <= seen+1e-7 {
			p += math.Exp(l)
		}
	}
	return math.Min(1, p)
}

// Holm is Holm's step-down adjustment of ps, in their order: each p-value's smallest family-wise
// level at which it holds among len(ps) tests, so that a row is settled at 5% when its adjusted
// value is at most 0.05 and the chance of any false call stays under 5%. Ties keep their order.
func Holm(ps []float64) []float64 {
	m := len(ps)
	idx := make([]int, m)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return ps[idx[a]] < ps[idx[b]] })
	out := make([]float64, m)
	run := 0.0
	for r, i := range idx {
		run = math.Max(run, math.Min(1, float64(m-r)*ps[i]))
		out[i] = run
	}
	return out
}
