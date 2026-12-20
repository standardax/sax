package saxconfig

import "math"

// minWork bounds how much one load expands: every step set a step list uses, every step it
// collects, every pattern a named pattern copies or a pattern object derives (except patterns
// counted node by node), every node of a define each time it's compiled, and every node a
// follow-up's condition is compared through cost one unit. Step sets, named patterns and defines
// may use each other, so a short config could otherwise ask for an exponential amount of work
// (a step set using the one before it twice, twenty deep, is a million steps) before any count is
// checked. A load may spend max(minWork, workPerNode x the document's nodes): linear in the
// document, so a large ordinary config fits and a doubling one trips within a few levels.
const (
	minWork     = 200_000
	workPerNode = 16
)

// workBudget is a load's expansion spent so far. The zero value is ready; limit 0 is minWork.
type workBudget struct {
	spent, limit int
	over         bool // tripped: the problem is reported once, and expansion stops
	sizes        map[*node]int
}

// workLimit is the most a load of a document with nodes values may spend.
func workLimit(nodes int) int {
	if nodes > satMax/workPerNode {
		return satMax
	}
	return max(minWork, workPerNode*nodes)
}

// spend charges n units of expansion at path. It reports false once the load is past its limit,
// reporting the problem the first time (and no other problem after it: what's left unexpanded
// would only report its own consequences); the caller then stops expanding.
func (l *loader) spend(path string, n int) bool {
	b := &l.work
	if b.over {
		return false
	}
	if b.limit == 0 {
		b.limit = minWork
	}
	if n < 0 || n > b.limit-b.spent {
		l.bad(path, "the config expands past %d steps, patterns and defines: step sets, named patterns or defines use each other too many times over", b.limit)
		b.over = true
		return false
	}
	b.spent += n
	return true
}

// overWork reports whether the load has tripped its budget.
func (l *loader) overWork() bool { return l.work.over }

// size is how many values n holds, itself included (counted once per node).
func (l *loader) size(n *node) int {
	if n == nil {
		return 0
	}
	if s, ok := l.work.sizes[n]; ok {
		return s
	}
	s := 1
	for _, c := range n.obj {
		s = satAdd(s, l.size(c))
	}
	for _, c := range n.arr {
		s = satAdd(s, l.size(c))
	}
	if l.work.sizes == nil {
		l.work.sizes = map[*node]int{}
	}
	l.work.sizes[n] = s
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
