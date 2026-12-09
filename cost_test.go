package sax

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// run refuses before anything runs when its estimate is over -max-usd: it exits 3, says what to
// do, makes no run folder and waits for no answer without a terminal. A cap the estimate is under
// lets it on to the run (which fails here without Docker, exiting 2, not 3).
func TestRunRefusedForCost(t *testing.T) {
	if os.Getenv("SAX_COST_CHILD") != "" {
		return
	}
	for _, tc := range []struct {
		args []string
		exit int
		say  string
	}{
		{[]string{"-max-usd", "0.50"}, 3, "is over -max-usd $0.50; nothing was run. Pass -yes"},
		{[]string{"-max-usd", "0.50", "-n", "3"}, 3, "up to $6.00"},
		{[]string{"-max-usd", "0.50", "-yes", "-sandbox", "nope"}, 2, "starting (-yes)"},
		{[]string{"-max-usd", "0"}, 3, "-max-usd 0 lets nothing paid run"},
		{[]string{"-max-usd", "0", "-yes", "-sandbox", "nope"}, 3, "-max-usd 0 lets nothing paid run, -yes or not"},
		{[]string{"-estimate-only"}, 0, "estimate only: nothing was run"},
		{[]string{"-estimate-only", "-max-usd", "0.50"}, 0, "estimate only: nothing was run"},
		{[]string{"-case", "use/unpriced", "-max-usd", "5"}, 3, "part of the estimate is unknown"},
		// A suite Budget (as sax-check's steps set) bounds the unknown part: under -max-usd it runs
		// (and fails here without Docker, exiting 2, not 3).
		{[]string{"-case", "use/unpriced", "-max-usd", "5", "-sandbox", "nope", "budget=4"}, 2, ""},
		{[]string{"-max-usd", "-1"}, 2, "want a number of US dollars, 0 or more"},
	} {
		dir := filepath.Join(t.TempDir(), "run")
		c := exec.Command(os.Args[0], "-test.run=^TestRunCostChild$")
		c.Env = append(os.Environ(), "SAX_COST_CHILD=1", "SAX_COST_ARGS="+strings.Join(append([]string{"-case", "use/paid", "-run-dir", dir}, tc.args...), "\x1f"))
		c.Stdin = nil
		out, err := c.CombinedOutput()
		var ee *exec.ExitError
		code := 0
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		if code != tc.exit || !strings.Contains(string(out), tc.say) {
			t.Errorf("run %v: exit %d, want %d; output lacks %q:\n%s", tc.args, code, tc.exit, tc.say, out)
		}
		if tc.exit != 2 {
			if _, err := os.Stat(dir); err == nil {
				t.Errorf("run %v: the run folder was made", tc.args)
			}
		}
	}
}

// TestRunCostChild runs Main's run with SAX_COST_ARGS, on a suite whose one case costs at most $2.
func TestRunCostChild(t *testing.T) {
	if os.Getenv("SAX_COST_CHILD") == "" {
		t.Skip("run by TestRunRefusedForCost")
	}
	args := strings.Split(os.Getenv("SAX_COST_ARGS"), "\x1f")
	var opts []Option
	if n := len(args); args[n-1] == "budget=4" { // the suite's Budget, not a flag
		args, opts = args[:n-1], []Option{Budget(4)}
	}
	os.Args = append([]string{"sax", "run"}, args...)
	c := Case{ID: "use/paid", Summary: "s", Wordings: []Wording{{ID: "w", Text: "go"}}, Limits: Limits{USD: 2},
		Drive: func(d *Driver) { d.Start() }, Check: func(t *T, r *Record) {}}
	unpriced := c
	unpriced.ID, unpriced.Limits = "use/unpriced", Limits{}
	os.Exit(Main(NewSuite(Product{Name: "P"}, append(opts, Cases(c, unpriced))...)))
}

// exitCode is 3 for a cost refusal, wrapped or not, and 2 for anything else.
func TestExitCode(t *testing.T) {
	if exitCode(&measure.CostRefused{EstimateUSD: 3, MaxUSD: 1}) != 3 || exitCode(errors.New("x")) != 2 {
		t.Error("exit codes")
	}
	if exitCode(errors.Join(errors.New("ctx"), &measure.CostRefused{})) != 3 {
		t.Error("a wrapped refusal")
	}
	// Main's contract: runs that couldn't be made once started exit 1; a refusal before anything
	// ran exits 2, even when wrapped in a RunFailed.
	if c := exitCode(measure.Failed(errors.New("docker died"))); c != 1 {
		t.Errorf("a run that couldn't be made: %d, want 1", c)
	}
	if c := exitCode(fmt.Errorf("case x: %w", measure.Failed(errors.New("saving record.json")))); c != 1 {
		t.Errorf("a wrapped RunFailed: %d, want 1", c)
	}
	if c := exitCode(&runner.Refusal{Err: errors.New("the harness key K is not set")}); c != 2 {
		t.Errorf("a runner refusal: %d, want 2", c)
	}
	if c := exitCode(measure.Failed(&measure.Refused{Err: errors.New("unsupported")})); c != 2 {
		t.Errorf("a refusal inside a RunFailed: %d, want 2", c)
	}
	// The suite's Budget is the default cap; -max-usd overrides it.
	if c := (costFlags{}).Check(7); c.MaxUSD != 7 {
		t.Errorf("default cap %v", c.MaxUSD)
	}
	if c := (costFlags{MaxUSD: 2, MaxSet: true}).Check(7); c.MaxUSD != 2 || !c.Capped {
		t.Errorf("-max-usd %v", c.MaxUSD)
	}
	// -max-usd 0 is a cap of nothing, not the Budget and not "no cap".
	if c := (costFlags{MaxSet: true}).Check(7); c.MaxUSD != 0 || !c.Capped {
		t.Errorf("-max-usd 0: %+v", c)
	}
	if c := (costFlags{}).Check(0); c.Capped {
		t.Errorf("no -max-usd and no Budget capped: %+v", c)
	}
	if exitCode(measure.ErrEstimateOnly) != 0 {
		t.Error("-estimate-only's exit")
	}
}

// -estimate-only sweeps nothing (it runs nothing), and a selection that can't be made is an error
// (exit 2), not "nothing was run".
func TestEstimateOnlyNeitherSweepsNorHidesErrors(t *testing.T) {
	swept := 0
	old := cli.SweepContainers
	cli.SweepContainers = func(context.Context) ([]string, error) { swept++; return nil, nil }
	t.Cleanup(func() { cli.SweepContainers = old })
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	t.Chdir(t.TempDir()) // not a git repository: -changed can't be read
	c := Case{ID: "use/x", Summary: "s", Wordings: []Wording{{ID: "w", Text: "go"}}, Check: func(t *T, r *Record) {}}
	os.Args = []string{"suite", "run", "-changed", "no-such-ref", "-estimate-only", "-run-dir", t.TempDir()}
	if code := Main(NewSuite(Product{Name: "P"}, Cases(c))); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if swept != 0 {
		t.Errorf("swept %d times under -estimate-only", swept)
	}
}

// /dev/null is a character device, but nobody answers on it: it isn't a terminal.
func TestDevNullIsNoTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if terminals(null, null) {
		t.Error("/dev/null reads as a terminal")
	}
}

// pick passes -agent-resources to its agent runs, as run and fix do.
func TestPickAgentResources(t *testing.T) {
	var got sandbox.Resources
	o := pickOptions{SuiteDir: t.TempDir(), Resources: sandbox.Resources{Memory: 1 << 30}}
	run := pickAgent(NewSuite(Product{Name: "P"}).lower(), o, func(_ context.Context, _ *suite.Suite, ref suite.CaseRef, ro runOptions) (verdict.Run, *rec.Record, error) {
		got = ro.Resources
		return verdict.Run{}, &rec.Record{}, nil
	})
	if _, err := run(context.Background(), measure.AgentReq{ID: "p/x", Harness: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	if got.Memory != 1<<30 {
		t.Errorf("resources %+v", got)
	}
}
