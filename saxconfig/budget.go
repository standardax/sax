package saxconfig

import "fmt"

// maxWork bounds how much one load expands: every step set a step list uses, every step it
// collects, every pattern a named pattern copies or a pattern object derives, and every define
// compiled cost one unit. Step sets, named patterns and defines may use each other, so a short
// config could otherwise ask for an exponential amount of work (a step set using the one before
// it twice, twenty deep, is a million steps) before any count is checked. Real configs use a few
// thousand units at most.
const maxWork = 200_000

// workBudget is a load's expansion spent so far (maxWork). The zero value is ready.
type workBudget struct {
	spent int
	over  bool // tripped: the problem is reported once, and expansion stops
}

// spend charges n units of expansion at path. It reports false once the load is past maxWork,
// reporting the problem the first time: the caller then stops expanding.
func (l *loader) spend(path string, n int) bool {
	b := &l.work
	if b.over {
		return false
	}
	if n < 0 || n > maxWork-b.spent {
		b.over = true
		l.bad(path, "%s", workProblem())
		return false
	}
	b.spent += n
	return true
}

// overWork reports whether the load has tripped maxWork.
func (l *loader) overWork() bool { return l.work.over }

func workProblem() string {
	return fmt.Sprintf("the config expands past %d steps, patterns and defines: step sets, named patterns or defines use each other too many times over", maxWork)
}
