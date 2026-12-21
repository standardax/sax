package saxconfig

import (
	"math"
	"slices"
)

// The work budget bounds how much one load expands: every step set a step list uses and every
// step it collects, every pattern a named pattern copies or a pattern object derives, every define
// each time it's compiled, every word a guard reads through named patterns, and every node a
// follow-up's condition is first compared through. Each is charged by the cost model (weight): a
// unit a value, and a unit per bytesPerUnit bytes of its text. Step sets, named patterns and
// defines may use each other, so a short config could otherwise ask for an exponential amount of
// work (a step set using the one before it twice, twenty deep, is a million steps) before any
// count is checked. A load may spend max(minWork, workPerNode x the document's weight): linear in
// the document, so a large ordinary config fits and a doubling one trips within a few levels. Once
// it trips, the load stops at once (load). The advisory lint walks have the same limit apart, and
// stop quietly at it.
const (
	minWork     = 2_000_000
	workPerNode = 64
)

// maxNesting is how deep defines, and step sets, may name each other.
const maxNesting = 32

// workBudget is a load's expansion spent so far, shared by the outcome checks the load compiles.
type workBudget struct {
	spent, lint, limit int
	over               bool     // tripped: expansion stops, and no other problem is reported
	problem            *Problem // the problem, which problems() puts first
}

func newWorkBudget(w int) *workBudget { return &workBudget{limit: workLimit(w)} }

// workLimit is the most a load of a document of weight w may spend.
func workLimit(w int) int {
	if w > satMax/workPerNode {
		return satMax
	}
	return max(minWork, workPerNode*w)
}

// workProblem is the problem a load past its budget reports, first of its problems.
func workProblem(limit int) string {
	return "the config expands past its limit (" + itoa(limit) + " units of steps, patterns, defines and their text): step sets, named patterns or defines use each other too many times over"
}

// spend charges n units of expansion at path. It reports false once the load is past its limit,
// recording the problem the first time (result puts it first; no problem is reported after it:
// what's left unexpanded would only report its own consequences); the caller then stops.
func (l *loader) spend(path string, n int) bool {
	b := l.work
	if b.over {
		l.faults++ // what the caller stops reading is a fault too (faulted)
		return false
	}
	if n < 0 || n > b.limit-b.spent {
		l.faults++
		b.over = true
		b.problem = &Problem{Path: path, Message: workProblem(b.limit)}
		return false
	}
	b.spent += n
	return true
}

// result is the load's problems, the budget's first when it tripped. The budget's problem is kept
// apart from l.problems while loading, so code that takes back the problems it caused (a test
// record's proof) never takes it.
func (l *loader) result() Problems {
	out := l.problems
	if l.dropped > 0 {
		out = append(slices.Clip(out), Problem{Message: itoa(l.dropped) + " more problems weren't listed (at most " + itoa(maxProblems) + " a load): fix the ones above and check again"})
	}
	if p := l.work.problem; p != nil {
		return append(Problems{*p}, out...)
	}
	return out
}

// overWork reports whether the load has tripped its budget.
func (l *loader) overWork() bool { return l.work.over }

// lintStep charges one node of an advisory lint walk; false once the walks are past the limit
// (they then stop, warning about nothing more), or the load is.
func (l *loader) lintStep() bool {
	b := l.work
	if b.over || b.lint >= b.limit {
		return false
	}
	b.lint++
	return true
}

// The cost model: a value costs one unit, and its text (a string's, a number's, an object's keys)
// one more unit per bytesPerUnit bytes, so copying a long literal many times is charged for its
// bytes, not as one value (one 60 KiB string doubled through defines). The same weight
// sets the document's own limit, so a config of long strings used once fits.
const bytesPerUnit = 4

// weight is n's cost: its values, itself included, and its text's bytes over bytesPerUnit.
func weight(n *node) int {
	if n == nil {
		return 0
	}
	w := 1 + (len(n.str)+len(n.num))/bytesPerUnit
	for _, k := range n.keys {
		w = satAdd(w, len(k)/bytesPerUnit)
	}
	for _, c := range n.obj {
		w = satAdd(w, weight(c))
	}
	for _, c := range n.arr {
		w = satAdd(w, weight(c))
	}
	return w
}

// textCost is what a copy of a literal of n bytes costs: one unit, and one per bytesPerUnit bytes.
func textCost(n int) int { return 1 + n/bytesPerUnit }

// defSize is define n's weight, worked out once per define.
func (l *loader) defSize(n *node) int {
	if s, ok := l.defSizes[n]; ok {
		return s
	}
	s := weight(n)
	if l.defSizes == nil {
		l.defSizes = map[*node]int{}
	}
	l.defSizes[n] = s
	return s
}

// satAdd and satMul add and multiply non-negative counts (each at most satMax), saturating at
// satMax, well past any budget: a quarter of the largest int, so a+b never overflows, on 32-bit
// platforms too.
const satMax = math.MaxInt / 4

func satAdd(a, b int) int { return min(a+b, satMax) }

func satMul(a, b int) int {
	if a == 0 || b == 0 {
		return 0
	}
	if a > satMax/b {
		return satMax
	}
	return a * b
}
