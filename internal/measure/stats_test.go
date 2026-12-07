package measure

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
		lo, hi := wilson(c.k, c.n)
		if math.Abs(lo-c.lo) > 0.0005 || math.Abs(hi-c.hi) > 0.0005 {
			t.Errorf("wilson(%d, %d) = [%.4f, %.4f], want [%.4f, %.4f]", c.k, c.n, lo, hi, c.lo, c.hi)
		}
	}
	if r := rateOf(3, 4); !r.TooFew || r.Rate != 0.75 {
		t.Errorf("rateOf(3, 4) = %+v", r)
	}
	if r := rateOf(3, 5); r.TooFew {
		t.Errorf("5 runs are enough to say: %+v", r)
	}
	if got := rateText(rateOf(2, 3)); got != "2/3" { // the group's header says too few, once
		t.Errorf("rateText: %q", got)
	}
}

func TestSummarize(t *testing.T) {
	s := summarize([]float64{4, 1, 3, 2})
	if s.N != 4 || s.Mean != 2.5 || s.Median != 2.5 || s.Min != 1 || s.Max != 4 {
		t.Errorf("%+v", s)
	}
	if s := summarize([]float64{5, 1, 3}); s.Median != 3 {
		t.Errorf("odd median %+v", s)
	}
	if s := summarize(nil); s.N != 0 {
		t.Errorf("%+v", s)
	}
}
