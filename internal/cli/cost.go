package cli

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/spendplan"
	"github.com/standardax/sax/internal/suite"
)

// The spending confirmation run, fix and pick share: each prints its estimate (what its runs are
// expected to cost), and refuses to start (exit 3) when it's over -max-usd (default: the suite's
// Budget), which also caps the runs' spend as they run (Capped), or when
// part of it is unknown and a cap is in force, unless -yes; on a terminal it asks instead, and
// without one it never waits for an answer. -max-usd 0 lets nothing paid run, -yes or not. -estimate-only
// prints the estimate and exits 0 without running.

// exitCostRefused is the exit code of a command refused for its estimated cost.
const exitCostRefused = 3

// UndecidedExitEnv, set to "4" in a command's environment, makes run exit 4 in place of 1 when
// the only runs not made were undecided, registry faults or model providers' limits
// (measure.Undecided, measure.Continuable: each saved, every spend known; its verdict alone
// incomplete, a package registry alone failed its pre-flight, or a model provider alone refused a
// turn for a rate limit or quota). sax-check sets it for its steps, so such a step doesn't stop the steps after it.
// Unset, run's exit codes are Main's.
const UndecidedExitEnv = "SAX_UNDECIDED_EXIT"

// ExitUndecided is run's exit for undecided runs, registry faults and providers' limits under
// UndecidedExitEnv.
const ExitUndecided = 4

// undecidedCode is the exit for undecided runs: 4 when UndecidedExitEnv asks for it, else 1.
func undecidedCode() int {
	if os.Getenv(UndecidedExitEnv) == strconv.Itoa(ExitUndecided) {
		return ExitUndecided
	}
	return 1
}

// CostFlags are -max-usd, -yes and -estimate-only.
type CostFlags struct {
	MaxUSD       float64
	MaxSet       bool // -max-usd was given (0 then means nothing paid may run)
	Yes          bool
	EstimateOnly bool
	// Confirm, in tests, stands in for the terminal's question (nil: asked on a terminal only).
	Confirm func(string) bool
	// reserve is a spend plan's hold, taken once the estimate is allowed (planRun.reserve).
	reserve func(float64) error
	// NoConfirm never asks, on a terminal either (under a plan: a refusal goes back to the person,
	// never to whatever answers the terminal).
	NoConfirm bool
}

// Flags registers -max-usd, -yes and -estimate-only.
func (c *CostFlags) Flags(fs *flag.FlagSet) {
	fs.Func("max-usd", "the most the runs may spend, in US dollars: they stop once they've spent it (each run after the turn that passes its share), and the command refuses to start when the estimate (what the runs are expected to cost) is over it, or part of it is unknown, unless -yes (exit 3; on a terminal, asks); 0: nothing paid may run, -yes or not; default: the suite's Budget, and no cap without one. It counts the harness's model calls as the proxy meters them (from any process in the sandbox) or as the harness reports them, whichever is more (Cursor's as Cursor reports them after each turn); calls in flight when it's reached can pass it: set a spend limit with the provider too", func(v string) error {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("-max-usd %q: want a number of US dollars, 0 or more", v)
		}
		c.MaxUSD, c.MaxSet = f, true
		return nil
	})
	fs.BoolVar(&c.Yes, "yes", false, "start even when the estimate is over -max-usd or partly unknown (never under -max-usd 0); the runs still stop at -max-usd")
	fs.BoolVar(&c.EstimateOnly, "estimate-only", false, "print the estimate and exit without running anything")
}

// Check is the refusal for a suite whose Budget is budget: against the lower of -max-usd and the
// Budget (-max-usd 0 stays 0: nothing paid runs).
func (c CostFlags) Check(budget float64) measure.CostCheck {
	cc := measure.CostCheck{MaxUSD: c.MaxUSD, Capped: c.MaxSet, Yes: c.Yes, EstimateOnly: c.EstimateOnly, Confirm: c.Confirm, Reserve: c.reserve}
	if budget > 0 && (!c.MaxSet || c.MaxUSD > budget) {
		// The suite's Budget is the cap when it's lower than -max-usd (Capped keeps it), so the
		// estimate is checked against what will stop the runs.
		cc.MaxUSD, cc.Capped = budget, true
	}
	// A cap at the Budget, -max-usd's or not, isn't raised by a higher -max-usd.
	cc.BudgetCap = budget > 0 && cc.MaxUSD >= budget
	if cc.Confirm == nil && !c.NoConfirm && interactive() {
		cc.Confirm = askTerminal
	}
	return cc
}

// Capped is s with -max-usd as its Budget when -max-usd is set above 0 and lower than the
// suite's own Budget (or the suite has none): the cap then stops the runs as they spend, as the
// suite's Budget does (no run starts once the spend reaches it; each run stops after the turn that
// passes its share), not only the estimate. s itself is never changed: a lowered Budget is on a
// copy. Take the cost check (Check) from the suite's own Budget first: what -max-usd lowers isn't
// a bound that makes an unknown estimate known.
func (c CostFlags) Capped(s *suite.Suite) *suite.Suite {
	if !c.MaxSet || !(c.MaxUSD > 0) || s.Budget > 0 && s.Budget <= c.MaxUSD {
		return s
	}
	cp := *s
	cp.Budget = c.MaxUSD
	return &cp
}

// NonInteractiveEnv, set to 1, says no person can answer a prompt (sax-check's --non-interactive,
// or an agent detected): every question is the refusal that names the flag answering it (-yes).
const NonInteractiveEnv = "SAX_NON_INTERACTIVE"

// StderrTerminalEnv, set to 1 by a command that captures its own stderr while showing it, as it
// runs, on a terminal a person watches (the output contract's new forms, in text), says that
// stderr is that terminal: a question asked on it is read.
const StderrTerminalEnv = "SAX_STDERR_TERMINAL"

// interactive says whether stdin and stderr are terminals (stderr: or StderrTerminalEnv says it is
// shown on one) and no one said otherwise: a person can answer.
func interactive() bool {
	return os.Getenv(NonInteractiveEnv) != "1" &&
		(Terminals(os.Stdin, os.Stderr) || os.Getenv(StderrTerminalEnv) == "1" && Terminals(os.Stdin, os.Stdin))
}

// Terminals says whether in and out are Terminals: character devices, and in isn't /dev/null
// (also a character device: a child process given none, such as sax-check's, would be asked and
// read nothing).
func Terminals(in, out *os.File) bool {
	for _, f := range []*os.File{in, out} {
		fi, err := f.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	fi, err := in.Stat()
	if null, nerr := os.Stat(os.DevNull); err == nil && nerr == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}

// askTerminal asks question on stderr and reads a yes from stdin.
func askTerminal(question string) bool {
	fmt.Fprint(os.Stderr, question)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes"
}

// ExitCode is a command's exit code for err (Main's contract): 0 after -estimate-only, 3 when it
// was refused for its cost or a spend cap alone stopped its runs short (measure.CapStopped), 2 for a refusal before anything ran (measure.Refused, runner.Refusal),
// 1 when runs couldn't be made, saved or finished once started (measure.RunFailed; 4 in place of
// 1 for undecided runs, registry faults and providers' limits alone under UndecidedExitEnv), else 2 (a usage error).
func ExitCode(err error) int {
	if errors.Is(err, measure.ErrEstimateOnly) {
		return 0
	}
	var pb *suite.PreflightBlocked
	if errors.As(err, &pb) {
		return 1 // a setup failure: no run started
	}
	var cr *measure.CostRefused
	var cs *measure.CapStopped
	if errors.As(err, &cr) || errors.As(err, &cs) {
		return exitCostRefused
	}
	var mr *measure.Refused
	var rr *runner.Refusal
	var pr *spendplan.Refused
	if errors.As(err, &pr) {
		return planCode(err)
	}
	if errors.As(err, &mr) || errors.As(err, &rr) {
		return 2
	}
	if measure.Undecided(err) {
		return undecidedCode()
	}
	var rf *measure.RunFailed
	if errors.As(err, &rf) {
		return 1
	}
	return 2
}

// exitOf is ExitCode's code for the error a command ends with, the record of a hard cap's stop
// written first (noteCap).
func exitOf(err error) int {
	noteCap(err)
	return ExitCode(err)
}

// planExitOf is planCode's code for a plan's refusal, the record of its money's written first
// (noteCap).
func planExitOf(err error) int {
	noteCap(err)
	return planCode(err)
}

// noteCap writes the refusal record (refusal.KindCap, only when SAX_REFUSAL_FILE is set) of a hard
// cap that ended the command with err: a spend cap that stopped its runs short
// (measure.CapStopped), or a spend plan's money (spendplan.Refused's Cap). A cost refusal's
// record was written where it refused (measure.CostCheck.Allow).
func noteCap(err error) {
	var cr *measure.CostRefused
	var cs *measure.CapStopped
	var pr *spendplan.Refused
	switch {
	case err == nil, errors.As(err, &cr):
	case errors.As(err, &cs):
		measure.WriteRefusal(capRecord(cs.Error()))
	case errors.As(err, &pr) && pr.Cap:
		measure.WriteRefusal(capRecord(pr.Error()))
	}
}

// capRecord is a hard cap's refusal record, its notice what sax said.
func capRecord(notice string) refusal.Record {
	return refusal.Record{Kind: refusal.KindCap, Code: "R-CAP", Notice: notice}
}
