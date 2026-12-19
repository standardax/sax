package clicontract

import (
	"math"

	"github.com/standardax/sax/internal/stats"
)

// The methods an interval names.
const (
	MethodWilson   = "Wilson"
	MethodNewcombe = "Newcombe-Wilson"
)

// The readings of a compare's interval.
const (
	ReadingUp            = "up"
	ReadingDown          = "down"
	ReadingNoClearChange = "no_clear_change"
)

// round4 is x to four decimals: what the envelope carries of an interval.
func round4(x float64) float64 { return math.Round(x*1e4) / 1e4 }

// NewShare is k of n with its Wilson 95% interval (stats.Wilson).
func NewShare(k, n int) *Share {
	lo, hi := stats.Wilson(k, n)
	return &Share{K: k, N: n, CI95: [2]float64{round4(lo), round4(hi)}, Method: MethodWilson}
}

// NewInterval is newer minus older with its Newcombe-Wilson 95% interval (stats.Newcombe) and its
// reading: up or down only when the interval excludes 0.
func NewInterval(olderK, olderN, newerK, newerN int) *Interval {
	d, lo, hi := stats.Newcombe(newerK, newerN, olderK, olderN)
	lo, hi = round4(lo), round4(hi) // the reading is the printed interval's
	reading := ReadingNoClearChange
	switch {
	case lo > 0:
		reading = ReadingUp
	case hi < 0:
		reading = ReadingDown
	}
	return &Interval{Older: KN{olderK, olderN}, Newer: KN{newerK, newerN}, Difference: round4(d),
		CI95: [2]float64{lo, hi}, Method: MethodNewcombe, Reading: reading}
}
