package cli

import (
	"os"
	"testing"

	"github.com/standardax/sax/internal/suite"
)

// -max-usd is the runs' cap, not only the estimate's: Capped lowers the suite's Budget to it on a
// copy (the caller's suite unchanged), never raises it, and leaves -max-usd 0 to the estimate's
// refusal. Check compares the estimate with the lower of the two.
func TestMaxUSDCapsTheRuns(t *testing.T) {
	for _, c := range []struct {
		budget, maxUSD float64
		set            bool
		want, check    float64
	}{
		{0, 5, true, 5, 5},  // no Budget: -max-usd is the cap
		{10, 5, true, 5, 5}, // a higher Budget: lowered
		{2, 5, true, 2, 2},  // a lower Budget stays, and the estimate is checked against it
		{2, 0, false, 2, 2}, // no -max-usd: the Budget
		{0, 0, true, 0, 0},  // -max-usd 0: nothing paid runs (Allow refuses)
	} {
		s := &suite.Suite{Budget: c.budget}
		f := CostFlags{MaxUSD: c.maxUSD, MaxSet: c.set}
		cc := f.Check(s.Budget)
		got := f.Capped(s)
		if got.Budget != c.want || s.Budget != c.budget || cc.MaxUSD != c.check || !cc.Capped {
			t.Errorf("%+v: budget %v (the caller's now %v), check %v capped %v", c, got.Budget, s.Budget, cc.MaxUSD, cc.Capped)
		}
	}
}

// StderrTerminalEnv says a captured stderr is shown on a terminal; a question is still asked only
// when stdin is a terminal too, and never under SAX_NON_INTERACTIVE=1.
func TestStderrTerminalEnv(t *testing.T) {
	t.Setenv(StderrTerminalEnv, "1")
	t.Setenv(NonInteractiveEnv, "")
	if !Terminals(os.Stdin, os.Stdin) && interactive() {
		t.Error("asked with stdin not a terminal")
	}
	t.Setenv(NonInteractiveEnv, "1")
	if interactive() {
		t.Error("asked under SAX_NON_INTERACTIVE=1")
	}
}
