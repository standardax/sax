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
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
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

// commandAliases are the pillar names of Main's commands (sax-check's Experience and Preference):
// each runs its command, and none is listed by Commands.
var commandAliases = map[string]string{"experience": "run", "preference": "pick"}

// CommandName is the command name stands for: run for experience, pick for preference, else
// name itself. A caller that decides by a command's name (sax-check's guards and caps) decides by
// this one.
func CommandName(name string) string {
	if n, ok := commandAliases[name]; ok {
		return n
	}
	return name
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

// Main is sax.Main: it runs the command args name (os.Args[1:]) on the suite s and returns the
// exit code (docs/run/README.md, "Exit codes"):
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
func Main(args []string, s *suite.Suite) int {
	const usage = "usage: <suite> run|validate|list|judge|report|pick|fix|manifest|pin|accept|mcp-auth [flags] (<suite> <command> -h lists a command's flags; experience is run and preference is pick; <suite> -version prints sax's version)"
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
	name := CommandName(args[0])
	for _, c := range commands {
		if c.name == name {
			return runCommand(c, s, args[1:])
		}
	}
	fmt.Fprintln(os.Stderr, "unknown command", args[0])
	fmt.Fprintln(os.Stderr, usage)
	return 2
}

// runCommand runs c. A panic is a run that couldn't be made, said with its stack on stderr: exit
// 1, where Go's own exit for one (2) would read as a usage error.
func runCommand(c command, s *suite.Suite, args []string) (code int) {
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(os.Stderr, "sax: %s panicked: %v\n%s", c.name, p, debug.Stack())
			code = 1
		}
	}()
	return c.run(Interruptible(), s, args)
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
	var sel measure.Selection
	sel.Flags(fs)
	suiteDir := fs.String("suite-dir", ".", "the suite's package directory (the cases' Sources are relative to it)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	cases, skipped, err := selectCases(s, sel, *suiteDir)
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
	judges := fs.Bool("judges", false, "also grade judged assertions on the empty record and their Examples (a small model spend)")
	model := fs.String("judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	keyEnv := fs.String("judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	jsel := judgeFlags(fs)
	live := fs.Bool("live", false, "also run each case's Reference against the real product, in place of an agent, and require it to pass")
	runDir := fs.String("run-dir", "", "with -live: a folder for the reference runs (one subfolder per case)")
	caseID := fs.String("case", "", "with -live: only this case")
	suiteDir := fs.String("suite-dir", ".", "the suite's package directory")
	image := fs.String("image", "", "with -live: the image the reference scripts run in (default: sax.lock's Claude Code image, else the built-in one)")
	verbose := fs.Bool("v", false, "with -live: print every case's checklist, with every judge reason and requirement description")
	allowLive := fs.Bool("allow-live", false, "with -live: also run cases whose credentials are Live (real money or real data); refused otherwise")
	calibrateFlag := fs.Bool("calibrate", false, "with -live: also run the no-op agent on each case (it answers and does nothing; no proving check may hold for it), and write calibration.json in -run-dir and the suite's folder: calibrated when every case's no-op run proves nothing and its reference passes")
	sandboxName := fs.String("sandbox", "", "the sandbox backend to check the cases against: "+strings.Join(sandbox.Backends(), ", ")+" (default: sax.lock's, else the suite's, else docker)")
	inboxName := fs.String("inbox", "", inboxFlagUsage("the inbox provider to check the cases against"))
	harnessList := fs.String("harness", "", "the harnesses to check the cases against, comma-separated: "+harness.AgentList()+" (default: the ones sax.lock pins)")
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
		failed := ValidateLiveV(ctx, os.Stdout, s, RunOptions{RunDir: *runDir, SuiteDir: *suiteDir, Image: *image,
			Case: *caseID, JudgeModel: *model, JudgeKeyEnv: *keyEnv, JudgeSel: jsel.choice(), Sandbox: *sandboxName, Inbox: *inboxName,
			Live: *allowLive, Calibrate: *calibrateFlag}, *verbose)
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
	}
	for _, w := range v.Warnings {
		fmt.Println("warning:", w)
	}
	for _, f := range v.Findings {
		fmt.Println(f)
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
		if code := ExitCode(err); code != 0 {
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
	var o measure.ReportOptions
	fs.StringVar(&o.GroupBy, "group", "case", "group runs by case, harness, model, wording or any case label")
	fs.BoolVar(&o.JSON, "json", false, "print JSON")
	fs.BoolVar(&o.Verbose, "v", false, "print the checklist in detail: each assertion's kind, source and full description, assertions that never applied, each metric's mean, median and range, and each harness's cost and tokens")
	fs.StringVar(&o.Runs, "runs", "", "write each case run's values as JSON Lines to this file (- for stdout, in place of the report): case, harness, model, wording, folder, suite revision, outcome, cost, and assertions and metrics by name")
	reportSuiteDir := fs.String("suite-dir", ".", "the suite's package directory, where calibration.json is read from (sax validate -live -calibrate writes it)")
	failures := fs.Bool("failures", false, "print the evidence behind failed requirements and checks in place of the report: per case, a table of what failed per harness, then each failing assertion with up to 5 sample runs: what it matched or the run's last failed requests and commands, a grading command's outcome, the judge's reason, the reply and the run's files; at most 32 KiB, redacted (-v adds each row's description; -json for JSON)")
	compare := fs.Bool("compare", false, "compare two run folders, <base> <candidate>: per case and harness, each assertion's passes in both (k/n) and whether it went up or down, from the difference's 95% interval (-json for JSON, with the interval)")
	var storeSpec string
	storeFlag(fs, &storeSpec, "where the runs are kept")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
	fs := flag.NewFlagSet("pick", flag.ContinueOnError)
	var o PickOptions
	fs.StringVar(&o.Study, "study", "", "only this pick study")
	modes := fs.String("mode", "", "only these modes, comma-separated: "+strings.Join(measure.PickModes, ", ")+" (default: every mode each study enables)")
	fs.StringVar(&o.RunDir, "run-dir", "", "folder for the runs and pick.json")
	fs.StringVar(&o.SuiteDir, "suite-dir", ".", "the suite's package directory")
	harnesses := fs.String("harness", harness.Default, "the agents, comma-separated: "+harness.AgentList())
	model := fs.String("model", "", "the model, or harness=model,... (default: sax.lock's, else the harness's: agy's pick runs use gemini-4-hydrogen-medium)")
	runners := fs.String("runners", "", "harness and model pairs, harness=model,..., in place of -harness and -model: each pair runs at its model, whatever sax.lock's, a harness with several models in cells of their own")
	image := fs.String("image", "", "the agent image, or harness=image,...")
	keyEnv := fs.String("harness-key-env", "", "the harness key variable, or harness=variable,... (also the memory baseline's key)")
	var cf ClassifierFlags
	cf.Register(fs, "the classifier's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	confirmPrices := pricesFlags(fs, &o.PricesFile, "a JSON price table (USD per million tokens) laid over the built-in one, for "+joinAnd(tokenPricedTitles())+" runs, memory-baseline calls and the classifier")
	fs.IntVar(&o.Parallel, "parallel", 1, "runs at once")
	sandboxFlag(fs, &o.Sandbox)
	resourcesFlag(fs, &o.Resources)
	var history StringList
	fs.Var(&history, "history", "a folder of saved pick runs, for the cost estimate (repeatable)")
	reclassify := fs.Bool("reclassify", false, "classify -run-dir's saved answers again with the suite's current studies (no agent runs) and rewrite its pick.json")
	var cost CostFlags
	cost.Flags(fs)
	var pf PlanFlags
	pf.Flags(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
		return planCode(err)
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
		code := ExitCode(err)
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
	caseID := fs.String("case", "", "the run's case (default: record.json's; given, it must match)")
	runDir := fs.String("run-dir", "", "a run folder holding record.json")
	var o JudgeOptions
	fs.StringVar(&o.Model, "judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&o.KeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	jsel := judgeFlags(fs)
	fs.StringVar(&o.SuiteDir, "suite-dir", ".", "the suite's package directory (for Grading and ReferenceLib)")
	fs.StringVar(&o.Image, "image", "", "the image Record.Exec runs in (default: the one the run used)")
	fs.BoolVar(&o.ReuseJudged, "reuse-judged", false, "grade judged assertions with the answers the run folder's earlier verdict.json recorded for the same rubric: no model call, no key; a rubric with no recorded answer is undecided")
	storeFlag(fs, &o.Store, "where the run is kept: it's fetched into -run-dir, and the new verdict.json and judgments.json written back")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var o RunOptions
	var sel measure.Selection
	sel.Flags(fs)
	sel.AllFlag(fs)
	group := fs.String("group", "", "with a selection or repeats: group the checklist's blocks by this case label (report's -group)")
	fs.StringVar(&o.Case, "case", "", "case ID")
	fs.StringVar(&o.RunDir, "run-dir", "", "directory for this run (created); with a selection, a folder per case inside it")
	fs.StringVar(&o.Wording, "wording", "", "wording ID (default: the first; rotated by run index when a case is run several times)")
	fs.StringVar(&o.Harness, "harness", harness.Default, "the agent: "+harness.AgentList())
	fs.StringVar(&o.Model, "model", "", modelHelp())
	fs.StringVar(&o.Image, "image", "", "the agent image (default: sax.lock's, else the harness's built-in image)")
	fs.StringVar(&o.HarnessKeyEnv, "harness-key-env", "", "variable holding the harness's API key (default: "+keyEnvDefaults()+")")
	fs.StringVar(&o.ProviderURL, "provider-url", "", providerURLHelp())
	fs.StringVar(&o.JudgeModel, "judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&o.JudgeKeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: -harness-key-env for an anthropic judge of Claude Code, else the provider's variable)")
	jsel := judgeFlags(fs)
	fs.StringVar(&o.SuiteDir, "suite-dir", ".", "the suite's package directory (paths in cases are relative to it)")
	confirmPrices := pricesFlags(fs, &o.PricesFile, "a JSON price table laid over the built-in one, for harnesses that report tokens ("+strings.Join(tokenPricedTitles(), ", ")+") and the judge's model: model -> input, cached_input, output in USD per million tokens, web_search per 1,000 searches")
	runFlags(fs, &o)
	storeFlag(fs, &o.Store, "where finished runs are kept, uploaded once redacted (-run-dir is then the run's relative name)")
	fs.BoolVar(&o.Keyless, "keyless", false, "give the agent every credential as a placeholder the proxy never swaps, so the vendor answers unauthenticated with its own 401 or 403; 5 requests to each credential's scope per run, later ones refused and recorded (docs/author/keyless.md)")
	var plan measure.Plan
	fs.IntVar(&plan.N, "n", 1, "run each case this many times per harness, rotating wordings, in <run-dir>/<case>/<harness>/<i> (given at all, even -n 1)")
	fs.IntVar(&plan.Parallel, "parallel", 1, "runs at once (each is a sandbox: two containers)")
	var history StringList
	fs.Var(&history, "history", "a folder of saved runs, for the cost estimate (repeatable)")
	var cand CandidateArgs
	cand.Flags(fs, "in this run (one case; the run is recorded as a candidate's)")
	var cost CostFlags
	cost.Flags(fs)
	var pf PlanFlags
	pf.Flags(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
	if o.Case != "" && sel.All() {
		fmt.Fprintln(os.Stderr, "sax: -all selects every case: give -case or -all, not both")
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
		return ExitCode(err)
	}
	if !putSelection(ctx, o.Store, o.RunDir) {
		return 1
	}
	if err != nil {
		return ExitCode(err) // 1, or 3 for a cap's stop alone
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
		return ExitCode(err)
	}
	if r == nil { // as a selection treats it: nothing to report, a run not made
		fmt.Fprintf(os.Stderr, "sax: case %s: the run returned no record\n", o.Case)
		return 1
	}
	measure.PrintRun(os.Stdout, r, v)
	switch {
	case !saved:
		return 1
	case measure.StoppedByCap(r.Stopped, r.AgentUnpriced, r.JudgeUnpriced):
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
	var sel measure.Selection
	sel.Flags(fs)
	caseID := fs.String("case", "", "only this case")
	var o manifest.Options
	fs.StringVar(&o.SuiteDir, "suite-dir", ".", "the suite's package directory (its source, Repo directories and sax.lock)")
	fs.StringVar(&o.ReferenceRun, "reference-run", "", "a saved run folder, or a validate -live run folder, whose turns stand for Drive's")
	fs.BoolVar(&o.JSON, "json", false, "print JSON")
	fs.BoolVar(&o.Verbose, "v", false, "print the full text: every field, each check's matcher text, Drive's turns and line numbers")
	fs.StringVar(&o.Diff, "diff", "", "print what changed since an accepted version: accepted (sax.manifest.json), a manifest -json file, or a git revision")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
	var o saxlock.PinOptions
	fs.StringVar(&o.SuiteDir, "suite-dir", ".", "the suite's package directory, where sax.lock is written")
	harnesses := fs.String("harness", "", "the harnesses to pin, comma-separated (default: the ones sax.lock pins, else claude-code)")
	image := fs.String("image", "", "the image, or harness=image,... (default: sax.lock's, else the built-in one)")
	model := fs.String("model", "", "the model, or harness=model,... (default: sax.lock's, else the built-in one)")
	version := fs.String("version", "", "the harness CLI's version as it prints it, or harness=version,...: pinned without running the image, so without Docker (default: sax.lock's for an image it already pins, else read from the image)")
	fs.StringVar(&o.JudgeModel, "judge-model", "", "the judge model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	jsel := judgeFlags(fs)
	fs.StringVar(&o.Sandbox, "sandbox", "", "the sandbox backend to pin: "+strings.Join(sandbox.Backends(), ", "))
	fs.StringVar(&o.Inbox, "inbox", "", inboxFlagUsage("the inbox provider to pin"))
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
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
	caseID := fs.String("case", "", "the run's case (default: record.json's; given, it must match)")
	runDir := fs.String("run-dir", "", "the reviewed run's folder (record.json and verdict.json)")
	suiteDir := fs.String("suite-dir", ".", "the suite's package directory, where sax.lock is")
	var o JudgeOptions // the run is judged again with the current Check, as sax judge does
	fs.StringVar(&o.Model, "judge-model", "", "the judge's model for judging the run again (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&o.KeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	jsel := judgeFlags(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *runDir == "" {
		fmt.Fprintln(os.Stderr, "sax: accept needs -run-dir (-case is optional: record.json names the run's case)")
		return 2
	}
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
