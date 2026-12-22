package clicontract

import (
	"fmt"
	"math"
	"strings"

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
// reading as a family of one: Fisher's exact test alone (settle). A compare reads every row with
// SettleReadings, which adjusts each for the others.
func NewInterval(olderK, olderN, newerK, newerN int) *Interval {
	d, lo, hi := stats.Newcombe(newerK, newerN, olderK, olderN)
	iv := &Interval{Older: KN{olderK, olderN}, Newer: KN{newerK, newerN}, Difference: round4(d),
		CI95: [2]float64{round4(lo), round4(hi)}, Method: MethodNewcombe, Reading: ReadingNoClearChange}
	if compared(iv) {
		iv.settle(fisherP(iv))
	}
	return iv
}

// compared reports whether an interval has runs on both sides: a test Holm's adjustment counts.
func compared(iv *Interval) bool { return iv != nil && iv.Older.N > 0 && iv.Newer.N > 0 }

func fisherP(iv *Interval) float64 {
	return stats.FisherP(iv.Newer.K, iv.Newer.N, iv.Older.K, iv.Older.N)
}

// settle reads iv at adjusted p-value p: up or down at 5% by the counts' sign (exact, not the
// rounded difference), else no clear change; p is kept to 6 decimals, decided before rounding.
func (iv *Interval) settle(p float64) {
	newer, older := int64(iv.Newer.K)*int64(iv.Older.N), int64(iv.Older.K)*int64(iv.Newer.N)
	iv.Reading = ReadingNoClearChange
	switch {
	case p <= 0.05 && newer > older:
		iv.Reading = ReadingUp
	case p <= 0.05 && newer < older:
		iv.Reading = ReadingDown
	}
	r := math.Round(p*1e6) / 1e6
	iv.PAdjusted = &r
}

// readingSuffixes are a stage row's tested text endings that name its interval's reading.
var readingSuffixes = []string{" · " + ReadingUp, " · " + ReadingDown, " · no clear change"}

// ReadingWords is a reading as the text says it.
func ReadingWords(r string) string { return strings.ReplaceAll(r, "_", " ") }

// SettleReadings reads every row of a compare's d with an interval: Fisher's exact test of each
// row with runs on both sides, Holm-adjusted over all of them (stats.Holm), so a chance difference
// among many rows isn't called up or down. The family is the stage rows' (named, share, through
// Sub) and the case rows' and their harness rows', across every stage; a harness row that is its
// case's only one, with the same counts, is the same test and takes its case's reading. Rows with
// a side of no runs read no clear change, with no p. A case row's change follows its reading, and
// a stage row's tested text its new reading. It returns how many rows it compared.
func SettleReadings(d *Data) int {
	var fam []*Interval
	var stageRows []*StageRow
	var walk func(rs []StageRow)
	walk = func(rs []StageRow) {
		for i := range rs {
			r := &rs[i]
			if r.Interval != nil {
				stageRows = append(stageRows, r)
				fam = add(fam, r.Interval)
			}
			walk(r.Sub)
		}
	}
	walk(d.Stages)
	type twin struct{ h, c *CaseRow }
	var twins []twin
	for i := range d.Cases {
		c := &d.Cases[i]
		if c.Interval == nil {
			continue // find's checks: deterministic, no interval
		}
		fam = add(fam, c.Interval)
		for j := range c.Harnesses {
			h := &c.Harnesses[j]
			switch {
			case h.Interval == nil:
			case len(c.Harnesses) == 1 && h.Interval.Older == c.Interval.Older && h.Interval.Newer == c.Interval.Newer:
				twins = append(twins, twin{h, c})
			default:
				fam = add(fam, h.Interval)
			}
		}
	}
	ps := make([]float64, len(fam))
	for i, iv := range fam {
		ps[i] = fisherP(iv)
	}
	for i, p := range stats.Holm(ps) {
		fam[i].settle(p)
	}
	for _, t := range twins {
		cp := *t.c.Interval
		*t.h.Interval = cp
	}
	for i := range d.Cases {
		c := &d.Cases[i]
		if c.Interval != nil {
			c.Change = c.Interval.Reading
			for j := range c.Harnesses {
				if h := &c.Harnesses[j]; h.Interval != nil {
					h.Change = h.Interval.Reading
				}
			}
		}
	}
	for _, r := range stageRows {
		for _, s := range readingSuffixes {
			if strings.HasSuffix(r.Tested, s) {
				r.Tested = strings.TrimSuffix(r.Tested, s) + " · " + ReadingWords(r.Interval.Reading)
				break
			}
		}
	}
	return len(fam)
}

// add appends iv to the family when it was compared, else reads it no clear change with no p.
func add(fam []*Interval, iv *Interval) []*Interval {
	if compared(iv) {
		return append(fam, iv)
	}
	iv.Reading, iv.PAdjusted = ReadingNoClearChange, nil
	return fam
}

// ComparedWords is how many rows a compare's readings were adjusted over, for its result lines:
// "Fisher's exact test, Holm-adjusted over all 12 rows compared".
func ComparedWords(n int) string {
	switch n {
	case 0:
		return "no row had graded runs on both sides"
	case 1:
		return "Fisher's exact test, over the 1 row compared"
	}
	return fmt.Sprintf("Fisher's exact test, Holm-adjusted over all %d rows compared", n)
}
