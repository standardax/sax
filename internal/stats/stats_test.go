package stats

import (
	"math"
	"testing"
)

func TestWilson(t *testing.T) {
	for _, c := range []struct {
		k, n   int
		lo, hi float64
	}{
		{0, 10, 0, 0.2775},
		{5, 10, 0.2366, 0.7634},
		{10, 10, 0.7225, 1},
		{1, 1, 0.2065, 1},
		{81, 100, 0.7222, 0.8749},
		{0, 0, 0, 1},
	} {
		lo, hi := Wilson(c.k, c.n)
		if math.Abs(lo-c.lo) > 0.0005 || math.Abs(hi-c.hi) > 0.0005 {
			t.Errorf("Wilson(%d, %d) = [%.4f, %.4f], want [%.4f, %.4f]", c.k, c.n, lo, hi, c.lo, c.hi)
		}
	}
}

// Newcombe's (1998) worked example: 56/70 against 48/80 is a difference of 0.200 with the
// hybrid score interval [0.0524, 0.3339].
func TestNewcombe(t *testing.T) {
	d, lo, hi := Newcombe(56, 70, 48, 80)
	if math.Abs(d-0.2) > 1e-9 || math.Abs(lo-0.0524) > 5e-4 || math.Abs(hi-0.3339) > 5e-4 {
		t.Fatalf("Newcombe = %v [%v, %v]", d, lo, hi)
	}
	if d, lo, hi := Newcombe(1, 0, 3, 4); d != 0 || lo != -1 || hi != 1 {
		t.Fatalf("an empty side: %v [%v, %v]", d, lo, hi)
	}
}

// refWilson and refNewcombe are the functions as internal/measure had them before they moved
// here, kept verbatim: the moved ones give the same bits for every k and n a report holds.
func refWilson(k, n int) (lo, hi float64) {
	if n <= 0 {
		return 0, 1
	}
	p := float64(k) / float64(n)
	nf := float64(n)
	z2 := 1.959963984540054 * 1.959963984540054
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := 1.959963984540054 * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	lo, hi = math.Max(0, center-half), math.Min(1, center+half)
	if k == 0 {
		lo = 0
	}
	if k == n {
		hi = 1
	}
	return lo, hi
}

func refNewcombe(k1, n1, k2, n2 int) (d, lo, hi float64) {
	if n1 == 0 || n2 == 0 {
		return 0, -1, 1
	}
	p1, p2 := float64(k1)/float64(n1), float64(k2)/float64(n2)
	l1, u1 := refWilson(k1, n1)
	l2, u2 := refWilson(k2, n2)
	d = p1 - p2
	sq := func(x float64) float64 { return float64(x * x) }
	return d, math.Max(-1, d-math.Sqrt(sq(p1-l1)+sq(u2-p2))), math.Min(1, d+math.Sqrt(sq(u1-p1)+sq(p2-l2)))
}

func TestSameBitsAsBefore(t *testing.T) {
	same := func(a, b float64) bool { return math.Float64bits(a) == math.Float64bits(b) }
	for n := 0; n <= 60; n++ {
		for k := 0; k <= n; k++ {
			lo, hi := Wilson(k, n)
			rlo, rhi := refWilson(k, n)
			if !same(lo, rlo) || !same(hi, rhi) {
				t.Fatalf("Wilson(%d, %d) moved", k, n)
			}
		}
	}
	for n1 := 0; n1 <= 24; n1++ {
		for k1 := 0; k1 <= n1; k1++ {
			for n2 := 0; n2 <= 24; n2++ {
				for k2 := 0; k2 <= n2; k2++ {
					d, lo, hi := Newcombe(k1, n1, k2, n2)
					rd, rlo, rhi := refNewcombe(k1, n1, k2, n2)
					if !same(d, rd) || !same(lo, rlo) || !same(hi, rhi) {
						t.Fatalf("Newcombe(%d, %d, %d, %d) moved", k1, n1, k2, n2)
					}
				}
			}
		}
	}
}
