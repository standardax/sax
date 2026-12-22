// Main: the suite's command, its subcommands and their flags.

// Package cli is the suite's command, sax.Main: its commands (list, validate, report, pick,
// judge, run, fix, mcp-auth, manifest, pin, accept), their flags, and the orchestration around
// the engine package sax lowers a suite to (internal/suite). It never imports sax.
package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/optin"
	"github.com/standardax/sax/internal/outrec"
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/suite"
)

// command is one of Main's commands.
type command struct {
	name string
	run  func(ctx context.Context, s *suite.Suite, args []string) int
}

// commands are Main's commands.
var commands = []command{
	{"list", listMain},
	{"validate", validateMain},
	{"report", reportMain},
	{"pick", pickMain},
	{"judge", judgeMain},
	{"run", runMain},
	{"fix", func(ctx context.Context, s *suite.Suite, args []string) int { return fixMain(ctx, os.Stdout, s, args) }},
	{"mcp-auth", func(ctx context.Context, _ *suite.Suite, args []string) int {
		return McpAuthMain(ctx, os.Stdout, os.Stderr, args, McpAuthDeps{})
	}},
	{"manifest", manifestMain},
	{"pin", pinMain},
	{"accept", acceptMain},
}

// suiteUsage is the usage line of a suite's binary (SuiteMain); mainUsage is Main's, which takes
// the commands by name.
const (
	suiteUsage = "usage: <suite> test|test pick|fix|validate|list|judge|report|manifest|pin|accept|mcp-auth [flags] (<suite> <command> -h lists a command's flags; test runs cases, as test use does; <suite> -version prints sax's version)"
	mainUsage  = "usage: <suite> run|pick|fix|validate|list|judge|report|manifest|pin|accept|mcp-auth [flags] (<suite> <command> -h lists a command's flags; <suite> -version prints sax's version)"
)

// suiteWordsKey marks a command's context as a suite's binary's (SuiteMain): run's and pick's -h
// name them by the words it takes (CommandWords).
type suiteWordsKey struct{}

// flagSetName is command name's flag set's name: its words under SuiteMain, else name.
func flagSetName(ctx context.Context, name string) string {
	if on, _ := ctx.Value(suiteWordsKey{}).(bool); on {
		return CommandWords(name)
	}
	return name
}

// ResolveCommand reads the command at the front of args, as Main does: test and test use are run,
// test pick is pick, and any other word after test is refused; every other name is itself (run and
// pick among them, their earlier forms). It returns the command's name (as Commands lists it) and
// its own arguments. A caller that decides by a command's name (sax's guards and caps) decides by
// this one.
func ResolveCommand(args []string) (name string, rest []string, err error) {
	if len(args) == 0 {
		return "", nil, nil
	}
	if args[0] != "test" {
		return args[0], args[1:], nil
	}
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		switch args[1] {
		case "use":
			return "run", args[2:], nil
		case "pick":
			return "pick", args[2:], nil
		}
		return "", nil, fmt.Errorf("test %s: test takes use or pick (test and test use run cases, test pick runs the pick studies)", args[1])
	}
	return "run", args[1:], nil
}

// CommandWords are the words that run command name (as Commands lists it): test for run, test
// pick for pick, else name itself. Its -h's usage line names them.
func CommandWords(name string) string {
	switch name {
	case "run":
		return "test"
	case "pick":
		return "test pick"
	}
	return name
}

// SuiteMain is Main as a suite's own binary runs it (sax.Main): it resolves test, test use and
// test pick (ResolveCommand), refusing another word after test (exit 2), and run and pick, test's
// earlier forms, each print one note on stderr naming the new form first. sax's own calls go to
// Main, which takes commands by their names (run, pick) and prints no note.
func SuiteMain(args []string, s *suite.Suite) int {
	name, rest, err := ResolveCommand(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		fmt.Fprintln(os.Stderr, suiteUsage)
		return 2
	}
	if len(args) > 0 && (args[0] == "run" || args[0] == "pick") && !helpAsked(rest) {
		fmt.Fprintf(os.Stderr, "note: `<suite> %s` is now `<suite> %s`; the old form is removed in the next minor release\n", args[0], CommandWords(args[0]))
	}
	if len(args) == 0 {
		return mainOf(args, s, true)
	}
	return mainOf(append([]string{name}, rest...), s, true)
}

// helpAsked reports whether args ask for help where a flag goes, before "--".
func helpAsked(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// Commands are Main's commands' names, sorted: the generated flag reference runs each with -h.
func Commands() []string {
	var out []string
	for _, c := range commands {
		out = append(out, c.name)
	}
	sort.Strings(out)
	return out
}

// Main runs the command args name, by its name as Commands lists it (run, pick: sax's own calls;
// a suite's binary goes through SuiteMain, which takes test and test pick), on the suite s and
// returns the exit code (docs/run/README.md, "Exit codes"):
//
//   - 0: the command did its job. A failed run, a failed verdict, a run a case limit stopped: results.
//   - 1: a run couldn't be made, saved or finished once runs had started, or a budget stopped
//     runs with a spend unknown (measure.Made, measure.RunFailed); validate: a finding or a failed
//     -live reference; a panic.
//   - 2: a usage error, or a refusal before anything ran (measure.Refused, runner.Refusal).
//   - 3: runs refused for their estimated cost (-max-usd), or stopped by a spend cap alone, every
//     spend known.
//
// -h prints to stdout and returns 0; so does -version, the sax version and commit the suite's
// binary was built with (saxrev.Version). Its context is cancelled on SIGINT and SIGTERM, so runs in
// flight tear down.
func Main(args []string, s *suite.Suite) int { return mainOf(args, s, false) }

// mainOf is Main; suiteWords: as a suite's binary (SuiteMain) takes the commands, in its usage
// line and run's and pick's -h.
func mainOf(args []string, s *suite.Suite, suiteWords bool) int {
	usage := mainUsage
	if suiteWords {
		usage = suiteUsage
	}
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	if slices.Contains([]string{"-h", "-help", "--help", "help"}, args[0]) {
		fmt.Println(usage)
		return 0
	}
	if slices.Contains([]string{"-version", "--version"}, args[0]) {
		if len(args) > 1 {
			fmt.Fprintln(os.Stderr, "-version takes no other flags or arguments")
			return 2
		}
		fmt.Println(saxrev.Version().Line("sax"))
		return 0
	}
	for _, c := range commands {
		if c.name == args[0] {
			return runCommandAs(c, s, args[1:], suiteWords)
		}
	}
	fmt.Fprintln(os.Stderr, "unknown command", args[0])
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

// runCommand runs c. A panic is a run that couldn't be made, said with its stack on stderr: exit
// 1, where Go's own exit for one (2) would read as a usage error.
func runCommand(c command, s *suite.Suite, args []string) int {
	return runCommandAs(c, s, args, false)
}

// runCommandAs is runCommand; suiteWords marks the context as SuiteMain's (flagSetName).
func runCommandAs(c command, s *suite.Suite, args []string, suiteWords bool) (code int) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(os.Stderr, "sax: %s panicked: %v\n%s", c.name, p, debug.Stack())
			code = 1
		}
	}()
	return c.run(context.WithValue(Interruptible(), suiteWordsKey{}, suiteWords), s, args)
}

// limitsRefused refuses a command that can spend (run, fix, pick) when a suite's spend limit is
// invalid, right after its flags are parsed and before anything else: a negative or non-finite cap
// would be no cap. -estimate-only (as parsed: its last value) runs nothing paid, so it isn't
// refused; -h ends in parseFlags first.
func limitsRefused(s *suite.Suite, estimateOnly bool) bool {
	if estimateOnly {
		return false
	}
	errs := s.LimitErrors()
	for _, e := range errs {
		fmt.Fprintln(os.Stderr, "sax:", e)
	}
	return len(errs) > 0
}

// parseFlags parses a command's flags (a flag set made with flag.ContinueOnError): ok, or the
// command's exit code: 0 after -h, its flags printed to stdout; 2 for a flag it doesn't take, why
// and the flags printed to stderr.
func parseFlags(fs *flag.FlagSet, args []string) (code int, ok bool) {
	return parseFlagsTo(fs, args, os.Stdout, os.Stderr)
}

// parseFlagsTo is parseFlags printing to w (-h) and ew (a bad flag). What the flag package prints
// while parsing (its message and fs.Usage, which must write to fs.Output()) is held until it's
// known which of the two it goes to; the flag set's output is restored after.
func parseFlagsTo(fs *flag.FlagSet, args []string, w, ew io.Writer) (code int, ok bool) {
	var b bytes.Buffer
	prev := fs.Output()
	fs.SetOutput(&b)
	err := fs.Parse(args)
	fs.SetOutput(prev)
	switch {
	case err == nil:
		if err := unlinkedFlags(fs); err != nil {
			fmt.Fprintln(ew, "sax:", err)
			return 2, false
		}
		return 0, true
	case errors.Is(err, flag.ErrHelp):
		w.Write(b.Bytes())
		return 0, false
	}
	ew.Write(b.Bytes()) // the flag package said why
	return 2, false
}

// unlinkedFlags refuses a -store, -locks, -judge-provider, -classifier-provider, -judge-escalate or -inbox that names
// what only an unlinked integration provides (gs://, jev, mailtrap), with the import line that
// links it.
func unlinkedFlags(fs *flag.FlagSet) error {
	var errs []error
	fs.Visit(func(f *flag.Flag) {
		v := f.Value.String()
		var err error
		switch f.Name {
		case "store":
			_, err = store.Open(v)
		case "locks":
			_, err = lock.Open(v)
		case "judge-provider", "classifier-provider":
			if v != "" {
				err = llm.CheckProvider(v)
			}
		case "judge-escalate":
			if e, perr := parseEscalate(v); perr == nil && !e.none {
				err = llm.CheckProvider(e.provider)
			}
		case "inbox":
			_, _, err = inbox.Lookup(v)
		}
		if errors.Is(err, optin.ErrUnlinked) {
			errs = append(errs, fmt.Errorf("-%s: %w", f.Name, err))
		}
	})
	return errors.Join(errs...)
}

// listMain lists the cases a selection chooses, and those it skips, with why.
func listMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	var f listFlags
	f.register(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	cases, skipped, err := selectCases(s, f.sel, *f.suiteDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	for _, c := range cases {
		fmt.Printf("%s\t%s\n", c.ID, c.Summary)
	}
	for _, c := range skipped {
		fmt.Printf("%s\t%s\t(skipped: %s)\n", c.ID, c.Summary, c.Skip)
	}
	return 0
}

// validateMain checks the suite offline (with -judges, also its judged assertions; with -live, each case's Reference against the real product).
func validateMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	var f validateFlags
	f.register(fs)
	judges, model, keyEnv, jsel, live, runDir, caseID := f.judges, f.model, f.keyEnv, f.jsel, f.live, f.runDir, f.caseID
	suiteDir, image, verbose, allowLive, calibrateFlag := f.suiteDir, f.image, f.verbose, f.allowLive, f.calibrate
	sandboxName, inboxName, harnessList := f.sandbox, f.inbox, f.harnessList
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *calibrateFlag && !*live {
		fmt.Fprintln(os.Stderr, "sax: -calibrate goes with -live")
		return 2
	}
	if *live {
		switch {
		case *runDir == "":
			fmt.Fprintln(os.Stderr, "sax: validate -live needs -run-dir")
			return 2
		case *judges:
			fmt.Fprintln(os.Stderr, "sax: -judges and -live are two validations: run validate -judges, then validate -live")
			return 2
		case *caseID != "" && s.Case(*caseID) == nil:
			fmt.Fprintf(os.Stderr, "sax: no case %q\n", *caseID)
			return 2
		}
		lo := RunOptions{RunDir: *runDir, SuiteDir: *suiteDir, Image: *image,
			Case: *caseID, JudgeModel: *model, JudgeKeyEnv: *keyEnv, JudgeSel: jsel.choice(), Sandbox: *sandboxName, Inbox: *inboxName,
			Live: *allowLive, Calibrate: *calibrateFlag}
		// The References about to run: their keys are asked about before the first one runs.
		var refs []string
		for _, c := range s.Cases {
			if (*caseID == "" || c.ID == *caseID) && c.Reference != "" {
				refs = append(refs, c.ID)
			}
		}
		if code := testKeysRefused(ctx, s, &lo, refs, nil); code != 0 {
			return code
		}
		failed := ValidateLiveV(ctx, os.Stdout, s, lo, *verbose)
		if failed {
			return 1
		}
		return 0
	}
	var eng *llm.Engine
	if *judges {
		if _, err := saxlock.Read(*suiteDir); err != nil {
			fmt.Fprintln(os.Stderr, "sax:", err) // its judge would silently fall back to the default
			return 2
		}
		c := jsel.choice()
		c.Model, c.KeyRef = *model, *keyEnv
		var err error
		if eng, err = ResolveJudge(s, *suiteDir, c).Engine(""); err != nil {
			fmt.Fprintln(os.Stderr, "sax:", err)
			return 2
		}
		if err := eng.AuthError(); err != nil {
			var ns *llm.KeyNotSetError
			if errors.As(err, &ns) {
				fmt.Fprintf(os.Stderr, "sax: -judges needs a key in %s\n", secrets.Shown(ns.Ref))
			} else {
				fmt.Fprintf(os.Stderr, "sax: -judges: the judge can't be called: %v\n", err)
			}
			return 2
		}
	}
	backend := resolveSandbox(s, *suiteDir, *sandboxName)
	hs, err := ValidateHarnesses(*harnessList, *suiteDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	v := s.Engine.Validate(suite.ValidateInput{SuiteDir: *suiteDir, Judge: eng, Backend: backend,
		Inbox: ResolveInbox(s, *suiteDir, *inboxName), Harnesses: hs})
	for _, n := range v.Needs {
		fmt.Println("needs -judges:", n)
		writeFinding("needs", n)
	}
	for _, w := range v.Warnings {
		fmt.Println("warning:", w)
		writeFinding("warning", w)
	}
	for _, f := range v.Findings {
		fmt.Println(f)
		writeFinding("error", f)
	}
	if eng != nil {
		u := eng.Usage()
		fmt.Printf("judge: %s, %d calls, %d input and %d output tokens\n", eng.Model(), u.Calls, u.InputTokens, u.OutputTokens)
	}
	if len(v.Findings) > 0 {
		return 1
	}
	fmt.Println("no findings")
	return 0
}

// writeFinding records one of validate's lines for the new forms' output (outrec.KindFinding, only
// when SAX_OUTPUT_RECORDS is set): its state (error, warning, needs) and the line as printed.
func writeFinding(state, msg string) {
	measure.WriteRecord(outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: state, Message: msg}})
}

// runEstimate prints the cost estimate of cfg's runs and checks it against the cost flags (cc):
// stop is true when the command ends here, with code (0 for -estimate-only).
func runEstimate(ms measure.Suite, cfg measure.RunEstimateConfig, cc measure.CostCheck) (code int, stop bool) {
	_, code, stop = runEstimated(ms, cfg, cc)
	return code, stop
}

// runEstimated is runEstimate, with the estimate it printed (its expected cost a run, for the
// runs' admission under the cap).
func runEstimated(ms measure.Suite, cfg measure.RunEstimateConfig, cc measure.CostCheck) (e measure.RunEstimated, code int, stop bool) {
	e = measure.RunEstimate(os.Stdout, ms, cfg)
	if err := cc.Allow(os.Stdout, e.USD, e.Unknown); err != nil {
		if code := exitOf(err); code != 0 {
			fmt.Fprintln(os.Stderr, "sax:", err)
			return e, code, true
		}
		return e, 0, true // -estimate-only
	}
	return e, 0, false
}

// oneRunEach is the estimate of one run of each case on o's harness, with the model it uses (an
// empty one would match every model's history).
func (o RunOptions) oneRunEach(cases []int, history []string, prices map[string]pricing.Price) measure.RunEstimateConfig {
	d := o.WithHarnessDefaults()
	return measure.RunEstimateConfig{Cases: cases, Harnesses: []string{d.Harness},
		Models: map[string]string{d.Harness: d.Model}, RunsEach: 1, History: history, Prices: prices, Keyless: o.Keyless}
}

// estimateInputs are run's estimate's price table (the built-in one with -prices over it) and
// history (withRunDirHistory).
func estimateInputs(o RunOptions, history []string) (map[string]pricing.Price, []string, error) {
	prices, err := pricing.Table(o.PricesFile)
	return prices, withRunDirHistory(history, o), err
}

// withRunDirHistory adds run's own folder to the estimate's history (-history): the runs an
// earlier run left there say what the next ones cost. Not a store's name (-store: -run-dir is then
// no local folder), nor a folder that isn't there yet or is already given.
func withRunDirHistory(history []string, o RunOptions) []string {
	if o.Store != "" || o.RunDir == "" || slices.Contains(history, o.RunDir) {
		return history
	}
	if fi, err := os.Stat(o.RunDir); err != nil || !fi.IsDir() {
		return history
	}
	return append(slices.Clone(history), o.RunDir)
}

// reportMain aggregates saved runs, compares two run folders (-compare) or prints failing assertions' evidence (-failures).
func reportMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	var f reportFlags
	f.register(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o, reportSuiteDir, failures, compare, storeSpec := f.o, f.suiteDir, f.failures, f.compare, f.storeSpec
	st, err := CheckStore(storeSpec, fs.Args()...)
	o.ASCII = measure.PlainTerminal()
	if err == nil {
		o.Calibration, err = runfiles.ReadCalibration(*reportSuiteDir)
	}
	switch {
	case err != nil:
	case *compare && *failures:
		err = errors.New("-compare and -failures are two reports: give one")
	case o.Runs != "" && (*compare || *failures):
		err = errors.New("-runs writes the runs' values, which -compare and -failures don't print: give it without them")
	case *compare && len(fs.Args()) != 2:
		err = errors.New("report -compare takes two run folders: <base> <candidate>")
	case *compare:
		err = measure.RunCompare(ctx, os.Stdout, Measured(s), st, fs.Arg(0), fs.Arg(1), o)
	case *failures:
		err = measure.RunFailures(ctx, os.Stdout, Measured(s), st, fs.Args(), o)
	default:
		err = measure.RunReportFrom(ctx, os.Stdout, Measured(s), st, fs.Args(), o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	return 0
}

// pickMain runs the pick studies.
func pickMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet(flagSetName(ctx, "pick"), flag.ContinueOnError)
	var f pickFlags
	f.register(fs)
	modes, harnesses, model, runners, image, keyEnv := f.modes, f.harnesses, f.model, f.runners, f.image, f.keyEnv
	confirmPrices, reclassify := f.confirmPrices, f.reclassify
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o, cf, history, cost, pf := f.o, f.cf, f.history, f.cost, f.pf
	if err := cf.Check(); err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	o.ClassifierProvider, o.ClassifierModel, o.ClassifierKeyEnv = cf.Provider, cf.Model, cf.KeyEnv
	if limitsRefused(s, cost.EstimateOnly) {
		return 2
	}
	if code := usePrices(&o.Prices, o.PricesFile, *confirmPrices, cost.EstimateOnly, os.Stderr); code != 0 {
		return code
	}
	o.History = history
	unplanned := s
	o.Cost = cost.Check(s.Budget)
	s = cost.Capped(s) // -max-usd stops the runs, not only the estimate
	if *modes != "" {
		o.Modes = strings.Split(*modes, ",")
		for i := range o.Modes {
			o.Modes[i] = strings.TrimSpace(o.Modes[i])
		}
	}
	if *reclassify {
		if *modes != "" {
			fmt.Fprintln(os.Stderr, "sax: pick -reclassify classifies every saved answer: it takes no -mode")
			return 2
		}
		if o.RunDir == "" {
			fmt.Fprintln(os.Stderr, "sax: pick -reclassify needs -run-dir: the pick run folder to classify again")
			return 2
		}
		o.Reclassify = o.RunDir
	}
	o.Harnesses = measure.SplitList(*harnesses)
	var err error
	if *runners != "" {
		given := false
		fs.Visit(func(f *flag.Flag) { given = given || f.Name == "harness" || f.Name == "model" })
		switch {
		case given:
			fmt.Fprintln(os.Stderr, "sax: -runners names the harnesses and their models: give it without -harness and -model")
			return 2
		case *reclassify:
			fmt.Fprintln(os.Stderr, "sax: pick -reclassify classifies the saved answers: it takes no -runners")
			return 2
		}
		if o.Runners, err = measure.ParseRunners(*runners); err != nil {
			fmt.Fprintln(os.Stderr, "sax:", err)
			return 2
		}
		o.Harnesses = nil
		for _, r := range o.Runners {
			if !slices.Contains(o.Harnesses, r.Harness) {
				o.Harnesses = append(o.Harnesses, r.Harness)
			}
		}
	}
	if o.Models, err = measure.PerHarness("model", *model, o.Harnesses); err == nil {
		if o.Images, err = measure.PerHarness("image", *image, o.Harnesses); err == nil {
			o.KeyEnvs, err = measure.PerHarness("harness-key-env", *keyEnv, o.Harnesses)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	pr, err := pickPlan(ctx, unplanned, o, pf, &cost)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return planExitOf(err)
	}
	if pr != nil { // the plan's cap, in place of -max-usd's
		o.Cost, s = cost.Check(unplanned.Budget), cost.Capped(unplanned)
	}
	defer pr.settleOnPanic()
	var out measure.PickResult
	if o.Reclassify != "" {
		out, err = ReclassifyPicks(ctx, os.Stdout, s, o)
	} else {
		out, err = RunPicks(ctx, os.Stdout, s, o)
		pr.add(out.SpentUSD, out.SpendUnknown())
		pr.settle(os.Stdout, err)
	}
	if out.Written() {
		// pick.json was written: its report is printed whether or not a run failed or a cap
		// stopped the study (pick then exits 1, or 3 for a cap's stop alone, below, after the report).
		fmt.Println()
		measure.PrintPicks(os.Stdout, out.Cells)
		for _, n := range out.Notes {
			fmt.Println(n)
		}
		fmt.Printf("spent $%.2f; wrote %s\n", out.SpentUSD, filepath.Join(o.RunDir, "pick.json"))
	}
	if err != nil {
		code := exitOf(err)
		if code != 0 {
			fmt.Fprintln(os.Stderr, "sax:", err)
		}
		return code
	}
	return 0
}

// judgeMain runs Check again over a saved run.
func judgeMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("judge", flag.ContinueOnError)
	var f judgeCmdFlags
	f.register(fs)
	caseID, runDir, jsel := f.caseID, f.runDir, f.jsel
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o := f.o
	o.Choice, o.Ctx = jsel.choice(), ctx
	v, r, err := JudgeRun(s, *caseID, *runDir, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	measure.PrintRun(os.Stdout, r, v) // a failed or incomplete verdict is a result: exit 0
	return 0
}

// runMain runs one case, a selection, or repeats across harnesses, and judges each run.
func runMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet(flagSetName(ctx, "run"), flag.ContinueOnError)
	var f runCmdFlags
	f.register(fs)
	group, jsel, confirmPrices := f.group, f.jsel, f.confirmPrices
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o, sel, plan, history, cand, cost, pf := f.o, f.sel, f.plan, f.history, f.cand, f.cost, f.pf
	if limitsRefused(s, cost.EstimateOnly) {
		return 2
	}
	if code := usePrices(&o.Prices, o.PricesFile, *confirmPrices, cost.EstimateOnly, os.Stderr); code != 0 {
		return code
	}
	pr, code := runPlan(ctx, s, o, fs, pf, &cost)
	if code != 0 {
		return code
	}
	defer pr.settleOnPanic()
	run := pr.meter(RunSuiteCase)
	if err := measure.CaseWithSelection(o.Case, sel); err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	plan.Nest = ExplicitN(fs)
	o.JudgeSel = jsel.choice()
	_, err := CheckStore(o.Store, o.RunDir)
	if err == nil {
		// Opened once, here, where a bad -locks is a usage error; every case uses it.
		o.Locker, err = openLocks(o.Locks)
		o.LockerOpen = err == nil
	}
	if err == nil {
		o, err = WithCandidates(ctx, s, o, cand, measure.SplitList(o.Harness))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	cc := cost.Check(s.Budget)
	s = cost.Capped(s) // -max-usd stops the runs, not only the estimate
	prices, history, err := estimateInputs(o, history)
	if err == nil && !cost.EstimateOnly { // an estimate runs nothing, so there's nothing to sweep for
		err = SweepStale(os.Stderr, o.RunDir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	plan.Harnesses, plan.Agents = measure.SplitList(o.Harness), harness.Agents()
	if err := checkRunArgs(s, &o, *group, plan); err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	if plan.Repeats() {
		ms := MeasuredIn(s, o.SuiteDir)
		chosen, err := ms.ChosenFor(o.Case, sel)
		if err == nil {
			err = plan.Check()
		}
		if err == nil {
			plan.Models, err = measure.PerHarness("model", o.Model, plan.Harnesses)
		}
		if err == nil {
			plan.Images, err = measure.PerHarness("image", o.Image, plan.Harnesses)
		}
		if err == nil {
			plan.KeyEnvs, err = measure.PerHarness("harness-key-env", o.HarnessKeyEnv, plan.Harnesses)
		}
		if err == nil && o.RunDir == "" && !cost.EstimateOnly { // an estimate alone needs no folder
			err = errors.New("a run folder is required")
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "sax:", err)
			return 2
		}
		est, code, stop := runEstimated(ms, measure.RunEstimateConfig{Cases: chosen.Run, Harnesses: plan.Harnesses,
			Models: runModels(plan, o.SuiteDir), RunsEach: plan.N, History: history, Prices: prices, Keyless: o.Keyless}, cc)
		if plan.Expect = est.PerRun; stop {
			return code
		}
		if code := testKeysRefused(ctx, s, &o, caseIDs(ms, chosen.Run), pr); code != 0 {
			return code
		}
		o.preflight = newPreflightGate(s, o.RunDir, caseIDs(ms, chosen.Run), o, cost.EstimateOnly)
		err = measure.RunRepeatsChosen(ctx, os.Stdout, ms, chosen, o.RunDir, plan, *group, CaseRuns(s, o, run))
		pr.settle(os.Stdout, err)
		return runsCode(ctx, o, err)
	}
	if o.Case == "" {
		if sel.Empty() {
			fmt.Fprintln(os.Stderr, "sax: "+measure.NoSelection)
			return 2
		}
		if o.RunDir == "" && !cost.EstimateOnly {
			fmt.Fprintln(os.Stderr, "sax: a run folder is required (-run-dir)")
			return 2
		}
		ms := MeasuredIn(s, o.SuiteDir)
		ch, err := ms.Choose(sel)
		if err != nil {
			fmt.Fprintln(os.Stderr, "sax:", err)
			return 2
		}
		if len(ch.Run) > 0 {
			if code, stop := runEstimate(ms, o.oneRunEach(ch.Run, history, prices), cc); stop {
				return code
			}
		}
		if cost.EstimateOnly {
			fmt.Println("estimate only: nothing was run")
			return 0
		}
		if code := testKeysRefused(ctx, s, &o, caseIDs(ms, ch.Run), nil); code != 0 { // before the plan holds anything
			return code
		}
		if code := pr.held(ctx, 0); code != 0 { // no estimate ran: hold the cap all the same
			return code
		}
		o.preflight = newPreflightGate(s, o.RunDir, caseIDs(ms, ch.Run), o, false)
		err = measure.RunChosen(ctx, os.Stdout, ms, ch, o.RunDir, o.WithHarnessDefaults().Harness, *group, CaseRuns(s, o, run))
		pr.settle(os.Stdout, err)
		return runsCode(ctx, o, err)
	}
	if ms := MeasuredIn(s, o.SuiteDir); o.RunDir != "" || cost.EstimateOnly {
		if idx, err := ms.CasesFor(o.Case, measure.Selection{}); err == nil {
			if code, stop := runEstimate(ms, o.oneRunEach(idx, history, prices), cc); stop {
				return code
			}
		}
	}
	if cost.EstimateOnly {
		fmt.Fprintf(os.Stderr, "sax: -estimate-only: no case %q to estimate\n", o.Case)
		return 2
	}
	if code := testKeysRefused(ctx, s, &o, []string{o.Case}, nil); code != 0 { // before the plan holds anything
		return code
	}
	if code := pr.held(ctx, 0); code != 0 {
		return code
	}
	defer pr.settle(os.Stdout, nil) // a run without its record is unknown (meter)
	return runOne(ctx, s, o, run)
}

// checkRunArgs validates -n, -parallel, -group, and (for non-repeating single-harness runs)
// -model, -image and -harness-key-env.
func checkRunArgs(s *suite.Suite, o *RunOptions, group string, plan measure.Plan) error {
	if plan.N < 1 || plan.Parallel < 1 {
		return errors.New("-n and -parallel must be at least 1")
	}
	if err := checkRunGroup(s, *o, group, plan.Repeats()); err != nil {
		return err
	}
	if !plan.Repeats() {
		return resolveSingleHarnessFlags(o)
	}
	return nil
}

// runModels are each of plan's harnesses' models as its runs use them (an empty one matches every
// model's history).
func runModels(plan measure.Plan, suiteDir string) map[string]string {
	models := map[string]string{}
	for _, h := range plan.Harnesses {
		models[h] = RunOptions{Harness: h, SuiteDir: suiteDir, Model: plan.Models[h]}.WithHarnessDefaults().Model
	}
	return models
}

// testKeysRefused asks about the invocation's class: test keys that look live (TestKeys.Check),
// once, before its preflight and its first run: a refusal is said (the plan's hold settled with
// nothing spent) and is exit 2, with no run started. o keeps the answers for its runs.
func testKeysRefused(ctx context.Context, s *suite.Suite, o *RunOptions, ids []string, pr *planRun) int {
	if o.TestKeys == nil {
		o.TestKeys = NewTestKeys()
	}
	if err := o.TestKeys.Check(ctx, s, ids, o.Keyless); err != nil {
		pr.settle(os.Stdout, err)
		fmt.Fprintln(os.Stderr, "sax:", err)
		return ExitCode(err)
	}
	return 0
}

// runsCode is the exit code of a selection's or repeats' runs: ExitCode's for a refusal before
// anything ran (said on stderr; nothing to store), else 1 when a run wasn't made or the selection
// couldn't be stored, 3 when a spend cap alone stopped the runs short (measure.CapStopped), 0
// when every run was made.
func runsCode(ctx context.Context, o RunOptions, err error) int {
	if b := o.preflight.blocked(); b != nil {
		// No run started: each case's run met the same block, said once here.
		fmt.Fprintln(os.Stderr, "sax:", b)
		putSelection(ctx, o.Store, o.RunDir)
		return 1
	}
	var rf *measure.RunFailed
	var cs *measure.CapStopped
	if err != nil && !errors.As(err, &rf) && !errors.As(err, &cs) {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return exitOf(err)
	}
	if !putSelection(ctx, o.Store, o.RunDir) {
		return 1
	}
	if err != nil {
		return exitOf(err) // 1, or 3 for a cap's stop alone
	}
	return 0
}

// caseIDs are the IDs of ms's cases at idx.
func caseIDs(ms measure.Suite, idx []int) []string {
	var out []string
	for _, i := range idx {
		out = append(out, ms.Cases[i].ID)
	}
	return out
}

// checkRunGroup refuses run's -group when it names nothing to group by (measure.Suite.CheckGroup),
// or with -case and no repeats, where run prints one run and there's no checklist to group.
func checkRunGroup(s *suite.Suite, o RunOptions, group string, repeats bool) error {
	if group == "" {
		return nil
	}
	if !repeats && o.Case != "" {
		return errors.New("-group groups a selection's or repeats' checklist; run -case prints one run")
	}
	return MeasuredIn(s, o.SuiteDir).CheckGroup(group)
}

// runOne runs `run -case`'s one case, writes its selection.json and prints the run; its exit code:
// 0 for a run made (a failed run, or one a case limit stopped, is a result), 3 for a run a budget
// stopped with its spend known, 1 for one that couldn't be observed or saved, ExitCode's for an
// error.
func runOne(ctx context.Context, s *suite.Suite, o RunOptions, run runFunc) int {
	if s.Case(o.Case) == nil { // before the run folder is touched
		fmt.Fprintf(os.Stderr, "sax: no case %q\n", o.Case)
		return 2
	}
	unpriced := ""
	o.Unpriced = &unpriced
	o.preflight = newPreflightGate(s, o.RunDir, []string{o.Case}, o, false)
	v, r, err := run(ctx, s, o)
	saved := true // selection.json written and stored
	if o.RunDir != "" {
		f := measure.NewSingleSelection(MeasuredIn(s, o.SuiteDir), o.Case, o.WithHarnessDefaults().Harness, o.RunDir,
			measure.Result{Verdict: v, Record: r, Unpriced: unpriced}, err)
		werr := measure.WriteSelection(o.RunDir, f)
		if werr != nil {
			fmt.Fprintln(os.Stderr, "sax:", werr)
		}
		if werr != nil || !putSelection(ctx, o.Store, o.RunDir) {
			saved = false
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return exitOf(err)
	}
	if r == nil { // as a selection treats it: nothing to report, a run not made
		fmt.Fprintf(os.Stderr, "sax: case %s: the run returned no record\n", o.Case)
		return 1
	}
	measure.PrintRun(os.Stdout, r, v)
	switch {
	case !saved:
		return 1
	case measure.StoppedByCap(r):
		measure.WriteRefusal(capRecord(fmt.Sprintf("case %s: the %s stopped the run, its spend known", o.Case, r.Stopped)))
		return 3 // the suite's or the vendor's budget stopped it, its spend known
	case measure.Continuable(measure.Result{Verdict: v, Record: r, Unpriced: unpriced}, nil):
		return undecidedCode() // saved, its spend known, undecided or a registry's or a provider's fault alone
	case !measure.Made(r.Stopped, measure.Incomplete(r, &v), nil):
		return 1
	}
	return 0
}

// manifestMain prints the suite in plain words for a person to approve.
func manifestMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	var f manifestFlags
	f.register(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o, sel, caseID := f.o, f.sel, f.caseID
	o.ASCII = measure.PlainTerminal()
	ids, err := manifestIDs(s, *caseID, sel, o.SuiteDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	o.CasesOnly = *caseID != "" || !sel.Empty()
	m, err := s.Engine.Manifest(ids, suite.ManifestInput{SuiteDir: o.SuiteDir, ReferenceRun: o.ReferenceRun, CasesOnly: o.CasesOnly})
	if err == nil {
		err = manifest.Render(os.Stdout, m, o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	return 0
}

// manifestIDs are the cases a manifest shows: the one -case names, else the selection's
// (skipped ones included: they're still validated), else all (nil).
func manifestIDs(s *suite.Suite, id string, sel measure.Selection, suiteDir string) ([]string, error) {
	if id != "" {
		if s.Case(id) == nil {
			return nil, fmt.Errorf("no case %q", id)
		}
		return []string{id}, nil
	}
	if sel.Empty() {
		return nil, nil
	}
	run, skipped, err := selectCases(s, sel, suiteDir)
	if err != nil {
		return nil, err
	}
	var ids []string // a selection of none shows every case, as it always has
	for _, c := range append(run, skipped...) {
		ids = append(ids, c.ID)
	}
	return ids, nil
}

// pinMain writes the harnesses' images, versions and models, and the judge's model, to sax.lock.
func pinMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("pin", flag.ContinueOnError)
	var f pinFlags
	f.register(fs)
	harnesses, image, model, version, jsel := f.harnesses, f.image, f.model, f.version, f.jsel
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	o := f.o
	o.Judge = jsel.choice().InUse()
	o.ClearEscalate = jsel.escalate.none
	o.Harnesses = measure.SplitList(*harnesses)
	if len(o.Harnesses) == 0 {
		if l, err := saxlock.Read(o.SuiteDir); err == nil && l != nil {
			for n := range l.Harnesses {
				o.Harnesses = append(o.Harnesses, n)
			}
			sort.Strings(o.Harnesses)
		}
	}
	if len(o.Harnesses) == 0 {
		o.Harnesses = []string{harness.Default}
	}
	var err error
	if o.Images, err = measure.PerHarness("image", *image, o.Harnesses); err == nil {
		o.Models, err = measure.PerHarness("model", *model, o.Harnesses)
	}
	if err == nil {
		o.Versions, err = measure.PerHarness("version", *version, o.Harnesses)
	}
	if err == nil {
		err = saxlock.Pin(ctx, os.Stdout, o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	return 0
}

// acceptMain accepts a reviewed run in sax.lock.
func acceptMain(ctx context.Context, s *suite.Suite, args []string) int {
	fs := flag.NewFlagSet("accept", flag.ContinueOnError)
	var f acceptFlags
	f.register(fs)
	caseID, runDir, suiteDir, jsel := f.caseID, f.runDir, f.suiteDir, f.jsel
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *runDir == "" {
		fmt.Fprintln(os.Stderr, "sax: accept needs -run-dir (-case is optional: record.json names the run's case)")
		return 2
	}
	o := f.o
	o.Choice, o.Ctx = jsel.choice(), ctx
	if err := Accept(os.Stdout, s, *caseID, *runDir, *suiteDir, time.Now(), o); err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return 2
	}
	return 0
}

// ExplicitN reports whether run's -n was given at all: an explicit -n, even -n 1, asks for
// repeats' layout (<run-dir>/<case>/<harness>/<i>, with the vendor budgets' ledger). A plain run
// keeps writing into -run-dir itself, as scripts expect.
func ExplicitN(fs *flag.FlagSet) bool {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == "n" })
	return given
}

// TestHooks are stand-ins a test installs for what the commands reach outside the process: Docker
// (the launcher), and the pick classifier's and memory baseline's model APIs. Nil fields use the
// real thing. TestCLIGolden's child sets them to run the commands offline.
var TestHooks struct {
	Launcher *runner.Launcher
	Classify measure.Classifier
	Memory   measure.MemoryCaller
}

// Interruptible is Main's context: Ctrl-C or SIGTERM cancels the runs in flight, and each stops
// its agent, removes its sandbox and the files holding real values, and redacts what it keeps;
// then the command exits 1 or 2. A second signal, once the context is done, kills the process as
// usual.
func Interruptible() context.Context {
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stopSignals()
	}()
	return ctx
}
