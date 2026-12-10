package cli

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/suite"
)

// CLI edge cases: conflicting report modes, validate -live with an unknown case or with
// -judges, and run -case with an unknown case are usage errors (2), and the last touches no run
// folder; a panic exits 1, not Go's 2.
func TestCLIEdgeCases(t *testing.T) {
	s := &suite.Suite{}
	dir := t.TempDir()
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"report", "-compare", "-failures", "a", "b"}, 2},
		{[]string{"report", "-failures", "-runs", "-", "a"}, 2},
		{[]string{"validate", "-live", "-run-dir", dir, "-case", "nope"}, 2},
		{[]string{"validate", "-live", "-judges", "-run-dir", dir}, 2},
		{[]string{"run", "-case", "nope", "-run-dir", filepath.Join(dir, "run")}, 2},
	} {
		if got := Main(c.args, s); got != c.code {
			t.Errorf("%v: exit %d, want %d", c.args, got, c.code)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "run")); err == nil {
		t.Error("run -case for an unknown case made its run folder")
	}
	boom := command{"boom", func(context.Context, *suite.Suite, []string) int { panic("boom") }}
	if got := runCommand(boom, s, nil); got != 1 {
		t.Errorf("a panic exited %d", got)
	}
}

// A negative or non-finite cap is no cap to the scheduler: run, fix and pick refuse it before
// anything runs (exit 2).
func TestInvalidLimitsRefused(t *testing.T) {
	for _, s := range []*suite.Suite{{Budget: -1}, {Budget: math.NaN()}, {VendorBudget: math.Inf(1)},
		{Picks: []measure.Study{{ID: "s", MaxUSD: math.NaN()}}}, {Cases: []suite.CaseInfo{{CaseMeta: measure.CaseMeta{ID: "c", LimitUSD: -2}}}}} {
		if len(s.LimitErrors()) == 0 {
			t.Errorf("%+v: no limit error", s)
		}
		for _, cmd := range []string{"run", "fix", "pick"} {
			if code := Main([]string{cmd}, s); code != 2 {
				t.Errorf("%s with %+v: exit %d, want 2", cmd, s, code)
			}
		}
	}
	// The exemption reads the parsed flags: a flag's value that spells help or -estimate-only
	// doesn't skip the check, and a later -estimate-only=false undoes an earlier one.
	bad := &suite.Suite{Budget: -1}
	const refusal = "a spend limit is zero"
	for _, args := range [][]string{{"run", "-wording", "help"}, {"run", "-wording", "h"}, {"fix", "-wording", "estimate-only"},
		{"pick", "-mode", "help"}, {"run", "help"}, {"pick", "help"}, {"pick", "-estimate-only", "-estimate-only=false"}, {"run", "-estimate-only", "-estimate-only=false"}} {
		if code, _, stderr := captured(t, func() int { return Main(args, bad) }); code != 2 || !strings.Contains(stderr, refusal) {
			t.Errorf("%v: exit %d, stderr %q: want the limit refused", args, code, stderr)
		}
	}
	for _, args := range [][]string{{"run", "-estimate-only=1"}, {"fix", "-estimate-only"}, {"pick", "-h"}} {
		if _, _, stderr := captured(t, func() int { return Main(args, bad) }); strings.Contains(stderr, refusal) {
			t.Errorf("%v: refused for the limit, though nothing paid runs: %q", args, stderr)
		}
	}
	if errs := (&suite.Suite{Budget: 0, Picks: []measure.Study{{ID: "s", MaxUSD: 3}}}).LimitErrors(); len(errs) != 0 {
		t.Errorf("valid limits refused: %v", errs)
	}
}
