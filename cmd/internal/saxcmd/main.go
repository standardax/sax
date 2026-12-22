// Package saxcmd is the sax command (cmd/sax, and cmd/sax-check under its old name). It runs
// sax's check pack on a vendor's product from a vendor.json, with no Go to write: a static probe
// of its public surfaces (docs, robots.txt, the API's unauthenticated answers, its OpenAPI spec and
// MCP server), then keyless agent runs of its tasks and its pick study through sax's own run and
// pick machinery, and a report by stage (Find, Choose, Sign up, Connect, Run) whose every row has a
// status and its evidence (docs/check/README.md).
//
//	sax-check -config vendor.json [-static-only] [-with-peers] [-keyed] [-model m] [-json] [-v] [-run-dir dir]
//
// Exit codes: 0 done (findings are results, not failures); 2 a bad config or flag, sax-check's own
// or a step's (a step refused its flags, a key or its configuration before running: the steps
// after it still run); 3 refused because the estimate is over -max-usd (pass -yes or raise it), or
// a step refused or stopped short for cost (what was left of -max-usd ran out); 1 anything else:
// env-precheck failed, a step failed or was interrupted (no later step runs then: what it spent may
// not all be saved), a step's runs ended incomplete with only their verdict undecided, for a
// package registry that didn't answer their pre-flight, or for a model provider that refused a
// turn for a rate limit or quota (each saved, its spend known: the steps after it still run, unless
// registryDownMin runs in a row failed the pre-flight), every run of a step
// ended incomplete, the probe couldn't reach the network, or its deadline left a hard check Not
// tested.
// When several apply, 1 wins over 2, and 2 over 3. Under --fail-on (docs/check/commands.md): 4 a
// threshold broke; 5 one couldn't be judged (too little graded, or the plan unknown); the
// command's own 1, 2 or 3 wins over both, and 5 over 4.
package saxcmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax"
	"github.com/standardax/sax/checkconfig"

	// vendor.json's Secret is a variable name, op:// or gcpsm:// (config.go): sax-check links
	// the integrations those references need, and the jev judge and Mailtrap inbox, which a suite
	// sax-check runs may name and its user can't link without Go.
	_ "github.com/standardax/sax/integrations/gcp"
	_ "github.com/standardax/sax/integrations/jev"
	_ "github.com/standardax/sax/integrations/mailtrap"
	_ "github.com/standardax/sax/integrations/onepassword"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/clicontract"
	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/nocall"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/refusal"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// suiteArg is the first argument of sax-check's own child processes: the suite vendor.json
// describes, for one mode, run through sax.Main (sax's run and pick commands, unchanged).
const suiteArg = "_suite"

// invokedAs is the name the command was run as: "sax", or "sax-check", its old name, kept for one
// release (cmd/sax-check). Main sets it; tests run as sax.
var invokedAs = "sax"

// oldName is sax's old binary name: run as it, a command line says its new name (binaryNote).
const oldName = "sax-check"

// Main runs sax as the command name (cmd/sax, or cmd/sax-check under its old name) and exits.
func Main(name string) {
	invokedAs = name
	if len(os.Args) >= 4 && os.Args[1] == suiteArg {
		runSuite(os.Args[2], os.Args[3], os.Args[4:])
		return
	}
	// The first Ctrl-C or SIGTERM cancels ctx: a child sax in flight gets SIGTERM and tears its
	// runs down (childCommand), and no later child starts. A second signal kills sax-check as
	// usual; the child, in its own process group, still finishes its teardown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	os.Exit(entry(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// entry is run with the old forms' note: an old documented form (modernize) says its new form
// once on stderr, then runs as it always did.
func entry(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	defer enterEntry()() // a quick run's marker is this command's alone; a nested entry is counted
	// The real stdout, read before --format json captures os.Stdout: a new form's text style.
	entryTerm = stdoutTerm(stdout, os.Getenv)
	// The line is lowered once (its config's kind read once): the note, --quick, --fail-on and
	// the run all use this operation.
	low := defaultLowering
	low.kindOf = memoKind(kindOfFile)
	k := leadingGlobals(args)
	typed := args[k:]
	verb := isVerbLine(typed)
	var t translation
	var terr error
	verbose := false
	if verb {
		// A new form becomes its internal form first, so the global flags, --fail-on and the
		// operation read what its old form gave them. A -v before it is the contract's (an old
		// form's own -v is never read here).
		var lead []string
		verbose, lead, terr = takeContractVerbose(args[:k])
		if terr == nil {
			t, terr = low.translate(typed)
		}
		if terr == nil {
			args = append(lead, t.args...)
			verbose = verbose || t.verbose
			if verbose && t.contract == "" {
				terr = fmt.Errorf("-v (--verbose) goes with %s (not -o): this command line has no -v view yet", contractCommandNames())
			}
		}
	}
	g, args, err := takeGlobalFlags(args)
	if err == nil {
		g.failOn, args, err = takeFailOn(args)
	}
	if err == nil {
		err = terr
	}
	notes := append([]string{}, t.notes...)
	if verb && err == nil {
		g.shown, g.typedQuick = withoutGlobals(typed), g.quick && quickOn(typed) // a new form's JSON names it as typed, never its internal form
	}
	given := args
	var deprecated []string
	isOld := false
	if !verb {
		deprecated, isOld = modernize(args, low.kindOf)
	}
	// A new form that prints the output contract (contractdispatch.go): one whose output carries
	// --quick and --fail-on (gated) takes them too.
	cc, isContract := contractCommands[t.contract]
	dispatch := isContract && verb && (cc.gated || (!g.quick || t.contract == contractPlan) && len(g.failOn.thresholds) == 0)
	defer takeJSONFile(g.jsonFile, dispatch, verb, typed, &err, stderr)()
	o, oerr := lowerChecked(args, low, t.estimateOnly)
	if err == nil && !(dispatch && cc.direct) { // a report the contract builds reads the folder as it is
		o, err = withQuick(o, oerr, g.quick || t.quickReport, &notes) // the quick plan first: said before anything runs
	}
	if isOld && err == nil {
		notes = append(notes, deprecationNote(given, fromPillar(deprecated)))
	} else if err == nil && invokedAs == oldName && !noBinaryNote(typed) {
		notes = append(notes, binaryNote)
	}
	if err == nil && t.find != nil && g.format == "json" && !dispatch {
		notes = append(notes, "note: find runs on its own under --format json: sax test find")
		t.find = nil
	}
	if err == nil && g.quick && len(g.failOn.thresholds) > 0 {
		notes = append(notes, "warning: --fail-on judges a quick run: a sample of the cases, one run each")
	}
	if err == nil && len(g.failOn.thresholds) > 0 {
		var said bytes.Buffer // its notes go with the others: in JSON, warnings
		g.failOp, g.failDir, err = failOnTarget(o, oerr, g.failOn, &said)
		for _, l := range strings.Split(strings.TrimSpace(said.String()), "\n") {
			if l != "" {
				notes = append(notes, l)
			}
		}
		forgetReport(filepath.Join(g.failDir, "report.json")) // --fail-on judges only one this command writes
	}
	if err != nil {
		if g.format == "json" && refusesAsContract(verb, typed) {
			return emitContract(contractPreflight(withoutGlobals(typed), contractUsage(err), clicontract.Header{}, nil, nil),
				"json", false, entryTerm, os.Getenv, stdout, stderr)
		}
		if g.format == "json" {
			return runJSONError(err, stdout, stderr)
		}
		return refuseText(verb, typed, err, stderr)
	}
	if g.nonInteractive || agentDetected(os.Getenv, stderrIsTerminal()) {
		setNonInteractive()
	} else if verb && (g.format == "json" || !cli.Terminals(os.Stdin, os.Stderr)) {
		// A new form never waits on stdin that no person answers: every question is its refusal
		// (exit 2 and the approval). Put back after, for whatever runs entry next in this process.
		old, had := os.LookupEnv(cli.NonInteractiveEnv)
		setNonInteractive()
		defer func() {
			if had {
				os.Setenv(cli.NonInteractiveEnv, old)
			} else {
				os.Unsetenv(cli.NonInteractiveEnv)
			}
		}()
	}
	if verb && invokedAs != oldName && g.format == "json" && len(typed) > 0 && typed[0] == "version" && slices.Equal(args, []string{"-version"}) {
		// sax version --format json: the version and commit (sax.version.v1).
		return emitContract(versionOutput(g.shown), "json", false, entryTerm, os.Getenv, stdout, stderr)
	}
	if verb && invokedAs != oldName && g.format == "json" && len(typed) > 0 && typed[0] == "help" && slices.Equal(args, []string{"help"}) {
		// sax help --format json: the commands (sax.help.v1). sax help <topic> keeps its document.
		return emitContract(helpOutput(g.shown), "json", false, entryTerm, os.Getenv, stdout, stderr)
	}
	if dispatch {
		return dispatchContract(ctx, cc, t, g, verbose, low, o, oerr, notes, stdout, stderr)
	}
	if verbose {
		// --quick and --fail-on keep the form's earlier output until their builders land: its -v is
		// the check's own, as before.
		if oerr != nil || o.Handler != opCheck {
			return refuseLine(fmt.Errorf("-v (--verbose) goes with %s, not with --quick or --fail-on yet", contractCommandNames()), g.format, stdout, stderr)
		}
		o.Args = append(o.Args, "-v")
	}
	rest := func(stdout, stderr io.Writer) int {
		if g.format == "json" && (len(args) == 0 || !slices.Contains(ownFormat, args[0])) {
			return runJSON(ctx, args, o, oerr, notes, g, stdout, stderr)
		}
		if g.format == "json" {
			return runOwnJSON(ctx, args, g.shown, notes, stdout, stderr)
		}
		for _, n := range notes {
			fmt.Fprintln(stderr, n)
		}
		findCode := 0
		if t.find != nil {
			// A config's bare sax test: find's free probe, printed, before use runs.
			fo, ferr := lowerOp(append([]string{printWord}, t.find...), low)
			if findCode = runLowered(ctx, fo, ferr, stdout, stderr); findCode == 2 {
				return 2 // find refused the config: use would too
			}
		}
		return worstExit(findCode, g.failOn.apply(g.failOp, g.failDir, runLowered(ctx, o, oerr, stdout, stderr), stderr))
	}
	if verb {
		// A new form without its own output yet still ends a refusal a person could answer with
		// exit 2 and the approval (contractconsent.go); anything else prints as it always did.
		return runApprovable(contractLine{shown: g.shown, quick: g.typedQuick, verbose: verbose, subject: t.subject}, g.format, rest, stdout, stderr)
	}
	return rest(stdout, stderr)
}

// refusesAsContract reports whether a line refused before it ran refuses under --format json as
// the contract does (one sax.error.v1 on stderr, stdout empty): a new form the contract prints,
// with --quick and --fail-on only on a command whose output carries them (the others keep their
// earlier output).
func refusesAsContract(verb bool, typed []string) bool {
	key := contractLineKey(typed)
	return verb && key != "" && (key == contractVersion || contractCommands[key].gated || !lineHas(typed, "quick", "fail-on", "min-graded"))
}

// dispatchContract runs a new form that prints the output contract (contractdispatch.go): its
// line with --fail-on's thresholds, and a config's bare sax test's find, lowered.
func dispatchContract(ctx context.Context, cc contractCommand, t translation, g globalFlags, verbose bool, low lowering, o op, oerr error,
	notes []string, stdout, stderr io.Writer) int {
	line := contractLine{shown: g.shown, quick: g.typedQuick, verbose: verbose, subject: t.subject, folder: t.folder, reportCase: t.reportCase, reportPair: t.reportPair, older: t.older}
	if t.capEstimate != nil && oerr == nil {
		eo, eerr := lowerOp(withoutGlobals(t.capEstimate), low)
		if eerr != nil {
			oerr = eerr
		}
		line.capEstimate = &eo
		if eerr == nil {
			return fixNeedsCap(ctx, line, eo, notes, g.format, stdout, stderr)
		}
	}
	if len(g.failOn.thresholds) > 0 {
		line.fail = &failOnRun{f: g.failOn, o: g.failOp, dir: g.failDir}
	}
	if t.find != nil && oerr == nil {
		fo, ferr := lowerOp(append([]string{printWord}, t.find...), low)
		if ferr != nil {
			oerr = ferr
		}
		line.find = &fo
	}
	return runContract(ctx, cc, line, o, oerr, notes, g.format, stdout, stderr)
}

// refuseLine refuses a command line before anything ran, as entry refuses one: exit 2.
func refuseLine(err error, format string, stdout, stderr io.Writer) int {
	if format == "json" {
		return runJSONError(err, stdout, stderr)
	}
	fmt.Fprintln(stderr, err)
	return 2
}

// worstExit is two steps' exit as the check's steps combine theirs: 1 over 2, 2 over 3, then the
// second step's (its own codes, --fail-on's 4 and 5 among them).
func worstExit(first, second int) int {
	for _, c := range []int{1, 2, 3} {
		if first == c || second == c {
			return c
		}
	}
	return second
}

// leadingGlobals is how many of args are global flags before the command (--format json test).
// A -v (--verbose) among them counts only before a new form (sax -v test find): an old form's
// line is read as it always was.
func leadingGlobals(args []string) int {
	if k := leadingFlags(args, true); isVerbLine(args[k:]) {
		return k
	}
	return leadingFlags(args, false)
}

// leadingFlags is how many of args are global flags before the command, the contract's -v
// (--verbose) among them when verbose.
func leadingFlags(args []string, verbose bool) int {
	i := 0
	for i < len(args) {
		n, _, hasV, ok := flagName(args[i])
		switch {
		case ok && slices.Contains(globalValued, n):
			if !hasV {
				i++
			}
		case ok && slices.Contains(globalBools, n):
		case ok && verbose && slices.Contains(contractVerbose, n):
		default:
			return i
		}
		i++
	}
	return min(i, len(args))
}

// memoKind is kindOf read once per path: a command line's config is read for its kind once.
func memoKind(kindOf func(string) (string, error)) func(string) (string, error) {
	type res struct {
		kind string
		err  error
	}
	seen := map[string]res{}
	return func(path string) (string, error) {
		if r, ok := seen[path]; ok {
			return r.kind, r.err
		}
		k, err := kindOf(path)
		seen[path] = res{k, err}
		return k, err
	}
}

// runLowered runs a lowered operation: a lowering's error is a usage error.
func runLowered(ctx context.Context, o op, oerr error, stdout, stderr io.Writer) int {
	if oerr != nil {
		fmt.Fprintln(stderr, oerr)
		return 2
	}
	return execOp(ctx, o, stdout, stderr)
}

// execOp runs entry's operation once every guard passed: runOp; tests stand in for it, to see
// what a command line runs and how entry passes its output and exit code on.
var execOp = runOp

// withQuick is o made quick (quickOp, the plan a note) under --quick, and refuses, either way, a
// report that mixes quick and full run folders and a full run into a quick run's folder. oerr is
// o's lowering's error: the command says it, unless --quick needs o.
func withQuick(o op, oerr error, quick bool, notes *[]string) (op, error) {
	if oerr != nil {
		if quick {
			return o, oerr
		}
		return o, nil // the command says its own error
	}
	if err := quickRunGuard(o, quick); err != nil {
		return o, err
	}
	if err := quickReportGuard(o, quick); err != nil || !quick || len(reportDirs(o)) > 0 {
		return o, err
	}
	var plan strings.Builder
	qo, err := quickOp(o, &plan)
	if err != nil {
		return o, err
	}
	*notes = append(*notes, strings.TrimSpace(plan.String()))
	return qo, nil
}

// opEstimateOnly reports whether o runs only its estimate, as its own parse reads -estimate-only
// (-estimate-only=false runs); known is false for an operation that isn't a check or a suite
// command, or whose flags don't parse (its parse refuses it before anything runs).
func opEstimateOnly(o op) (est, known bool) {
	switch o.Handler {
	case opCheck, opFind:
		p, ok := parsedCheck(o.Args)
		return p.estimateOnly, ok
	case opSuite:
		l := suiteLineOf(o)
		return l.cmd.on("estimate-only"), l.own.err == nil && l.cmd.err == nil && l.cmd.known && !l.cmd.help
	}
	return false, false
}

// lowerChecked is lowerOp, with checkDryRun's refusal as its error for a --dry-run line
// (estimateOnly).
func lowerChecked(args []string, l lowering, estimateOnly bool) (op, error) {
	o, err := lowerOp(args, l)
	if err == nil && estimateOnly {
		err = checkDryRun(o)
	}
	return o, err
}

// checkDryRun refuses a --dry-run line whose operation would run more than its estimate: a
// malformed line (a flag that took the -estimate-only the lowering appended as its value) never
// becomes a paid run.
func checkDryRun(o op) error {
	if est, known := opEstimateOnly(o); known && !est {
		return errors.New("--dry-run runs nothing, and this line would run: check that every flag before it has its value")
	}
	return nil
}

// failOnTarget is the operation --fail-on judges and its run folder: a check (with its report),
// a run of cases or tasks, or a pick study. Anything else is refused before it runs.
func failOnTarget(o op, oerr error, f failOn, stderr io.Writer) (op, string, error) {
	if oerr != nil {
		return o, "", oerr
	}
	c := suiteCommand(o)
	if o.Handler != opCheck && c != "run" && c != "pick" {
		return o, "", errors.New("--fail-on goes with a run: sax test, sax test find --out <dir>, sax report <folder> --rebuild, sax test use or sax test pick")
	}
	// -estimate-only as each parse reads it: -estimate-only=false runs.
	if est, _ := opEstimateOnly(o); est {
		return o, "", errors.New("--fail-on judges a run's results: -estimate-only runs nothing")
	}
	if err := f.fits(o); err != nil {
		return o, "", err
	}
	dir, err := failOnDir(o)
	if err != nil {
		return o, "", err
	}
	// A run folder gathers every invocation's runs, and a check's report counts them all: --fail-on
	// judges this run alone, so its folder must be new or empty (a run's quick marker, or the
	// inventory a crawl left for the check, aside). A report rebuild reads the folder as it is,
	// and its gates need the plan the earlier report recorded.
	if c != "" || !reportOp(o) {
		allowed := []string{quickFile}
		if c == "" {
			allowed = []string{"inventory.json", "crawl.json"}
		}
		if ents, err := os.ReadDir(dir); err == nil && slices.ContainsFunc(ents, func(e os.DirEntry) bool { return !slices.Contains(allowed, e.Name()) }) {
			return o, "", fmt.Errorf("--fail-on judges this run alone: %s already holds runs or a report; give a new -run-dir", dir)
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return o, "", fmt.Errorf("--fail-on: %v", err)
		}
	}
	// A suite's undecided runs exit 4 under SAX_UNDECIDED_EXIT; here 4 is a broken threshold.
	if os.Getenv(cli.UndecidedExitEnv) != "" {
		fmt.Fprintf(stderr, "note: %s is ignored under --fail-on, where exit 4 is a broken threshold\n", cli.UndecidedExitEnv)
		os.Unsetenv(cli.UndecidedExitEnv)
	}
	return o, dir, nil
}

// reportOp reports whether o is a check that only writes its report again: -report as the check
// parses it (-report, --report, -report=true; never a flag's value).
func reportOp(o op) bool {
	if o.Handler != opCheck {
		return false
	}
	p, _ := parsedCheck(o.Args)
	return p.reportOnly
}

// stderrIsTerminal reports whether stderr is a terminal (a person watching).
func stderrIsTerminal() bool {
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// stepBuildDir is the argument that, right after a child's mode, names the folder its proxy is
// built in (the module buildModule writes): the step's -suite-dir stays vendor.json's folder,
// which its task and pick repos are relative to and the runner reads them from.
const stepBuildDir = "-sax-check-build-dir"

// runSuite is a child process: vendor.json's suite for mode, under sax.Main.
func runSuite(configPath, mode string, args []string) {
	os.Exit(suiteStep(configPath, mode, args, os.Stderr))
}

// stepHead is the start of a full check's step: the child, vendor.json, the mode, and the module
// runGate wrote, where the step builds its proxy (stepBuildDir). The step's -suite-dir is
// vendor.json's folder, never the module: its task and pick repos are relative to that folder.
func stepHead(config, mode, buildDir string) []string {
	return []string{suiteArg, config, mode, stepBuildDir, buildDir}
}

// suiteStep is runSuite's work: the exit code of the step args name.
func suiteStep(configPath, mode string, args []string, stderr io.Writer) int {
	if len(args) >= 2 && args[0] == stepBuildDir {
		defer sandbox.BuildFrom(args[1])()
		args = args[2:]
	}
	args, err := canonicalCommand(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := stepGuardsLeft(c, args); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if id, set := os.LookupEnv(identityVar); set {
		if err := identityHolds(c, configPath, id); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	c.DropExpired(time.Now())
	var line cmdLine
	if len(args) > 0 {
		if line = parseCommand(args[0], args[1:]); line.known && line.err != nil {
			return refuseUnparsed(line, stderr)
		}
	}
	suiteDir, opts, err := stepOptions(line)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	shas, set := os.LookupEnv(checkedTextsVar)
	if err := checkedTextsHold(c, mode, shas, set); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	s := buildSuite(c, filepath.Dir(configPath), suiteDir, mode, opts...)
	if len(args) > 0 && mode == modeKeyed {
		// A step's -allow-live needs its notice's code too: sax-check passes it; nothing else should.
		rest, code := suiteLive(s, line, true, stderr)
		if code != 0 {
			return code
		}
		args = append([]string{line.name}, rest...)
	}
	os.Args = append([]string{"sax-check " + mode}, args...)
	// sax.Main is cli.Main over the suite lowered: lowered here, so a keyed suite's runs also list
	// the mcp server's tools (keyedlist.go).
	return cli.Main(os.Args[1:], withKeyedToolsList(c, mode, saxhook.Suite(s)))
}

// canonicalCommand is a child's arguments with its command by its canonical name
// (cli.ResolveCommand): test and test use are run, test pick is pick, and every gate decides by
// the command's own name, as sax-check suite's do. The child runs cli.Main, never sax.Main, so
// run and pick print no note.
func canonicalCommand(args []string) ([]string, error) {
	if len(args) == 0 {
		return args, nil
	}
	name, rest, err := cli.ResolveCommand(args)
	if err != nil {
		return nil, err
	}
	return append([]string{name}, rest...), nil
}

// stepGuardsLeft refuses a step that runs agents (run, fix, pick) when vendor.json's guards are in
// the config-suite form: the guards sax-check's own form leaves out would be missing from every run.
func stepGuardsLeft(c *Config, args []string) error {
	if c.guardsLeft != nil && len(args) > 0 && slices.Contains([]string{"run", "fix", "pick"}, args[0]) {
		return c.guardsLeft
	}
	return nil
}

// stepOptions reads a step's line (as its command parses it) for what sax-check itself adds to
// the suite: its folder (-suite-dir), and what's left of sax-check's -max-usd as the suite's
// Budget, so it caps what the step's runs spend rather than only gating their estimate. Each is
// given once.
func stepOptions(l cmdLine) (suiteDir string, opts []sax.Option, err error) {
	suiteDir = "."
	if d, ok, err := l.single("suite-dir"); err != nil {
		return "", nil, err
	} else if ok {
		suiteDir = d
	}
	raw, ok, err := l.single("max-usd")
	if err != nil {
		return "", nil, err
	}
	if ok {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(v > 0) || math.IsInf(v, 1) {
			return "", nil, fmt.Errorf("-max-usd %q: a step needs a positive cap", raw)
		}
		opts = append(opts, sax.Budget(v))
	}
	return suiteDir, opts, nil
}

// options are sax-check's flags.
type options struct {
	config, runDir, harness                     string
	staticOnly, estimateOnly, withPeers, barred bool
	keyed, live                                 bool
	liveNotice                                  string // -live-notice
	liveNoticeSet                               bool   // -live-notice was given (even empty)
	accountless, noPick, yes, asJSON            bool
	reportOnly, rejudge, verbose                bool
	harnessSet                                  bool // -harness was given: exactly those run
	n, parallel                                 int
	maxUSD                                      float64
	maxUSDSet                                   bool              // -max-usd was given
	plan                                        string            // -plan: a plan file
	planUSD                                     float64           // -plan-usd: its number, to create it
	harnessKeys                                 map[string]string // harness -> its key's variable
	classifierKeyEnv, saxDir                    string
	locks                                       string            // -locks: where tasks' exclusive names are locked
	models                                      map[string]string // harness -> -model's
	classifierProvider, classifierModel         string
	judgeProvider, judgeModel, judgeKeyEnv      string // the judge of tasks' judged outcome checks and of keyless runs' readiness
	noReadyJudge                                bool   // -no-ready-judge: keyless runs' readiness from the facts alone
	standards                                   standardsFlag
	probeTimeout                                time.Duration    // each probe run's deadline (the vendor's, each peer's)
	pickChecks                                  *pickChecks      // the pick prompts' neutrality checks, when the pick study may run
	inventory                                   string           // -inventory
	inv                                         *crawl.Inventory // -inventory, read
	// identity is a v2 config's identity (configIdentity) as loaded, before anything is
	// estimated or approved: each step checks it (identityVar). "" for a v1 config.
	identity string
}

// parseFlags parses sax-check's flags: ok, or the exit code: 0 after -h, the flags printed to
// stdout; 2 for a flag it doesn't take, why and the flags printed to stderr (as sax.Main's
// commands do: internal/cli's parseFlagsTo).
func parseFlags(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (code int, ok bool) {
	var b bytes.Buffer
	prev := fs.Output()
	fs.SetOutput(&b)
	err := fs.Parse(args)
	fs.SetOutput(prev)
	switch {
	case err == nil:
		return 0, true
	case errors.Is(err, flag.ErrHelp):
		stdout.Write(b.Bytes())
		return 0, false
	}
	stderr.Write(b.Bytes())
	return 2, false
}

// checkFlagVals are the default check's flags that aren't options fields: what parseOptions
// reads after parsing.
type checkFlagVals struct {
	keys, model *string
	version     *bool
	pf          cli.PlanFlags
	cf          cli.ClassifierFlags
}

// checkFlagSet is the default check's flag set, its flags writing to o.
func checkFlagSet(o *options) (*flag.FlagSet, *checkFlagVals) {
	fs := flag.NewFlagSet("sax-check", flag.ContinueOnError)
	v := &checkFlagVals{}
	fs.StringVar(&o.config, "config", "", "vendor.json (docs/check/config.md)")
	fs.StringVar(&o.runDir, "run-dir", "", "folder for the probe's evidence, the runs and the report (default sax-check-<product>-<date>)")
	fs.StringVar(&o.inventory, "inventory", "", "a site inventory (sax config crawl's inventory.json) crawled for vendor.json's scope: copied into -run-dir, read by the pick prompts' echo check and the report (default: -run-dir's own)")
	fs.BoolVar(&o.staticOnly, "static-only", false, "only the static probe: no agent runs, no model spend")
	fs.BoolVar(&o.estimateOnly, "estimate-only", false, "validate config and print the cost estimate without running probe, Docker or agents (exit 0; 1 when -harness isn't given and no default harness has its key)")
	fs.BoolVar(&o.withPeers, "with-peers", false, "also read each peer's public pages with the static probe (read-only; never an agent run against a peer)")
	fs.DurationVar(&o.probeTimeout, "probe-timeout", defaultProbeTimeout, "the static probe's deadline, for the vendor and again for each peer: what's still pending then is canceled and its checks are Not tested (exit 1 when one of the vendor's is a hard check)")
	fs.BoolVar(&o.barred, "allow-barred-peers", false, "with -with-peers, also probe peers whose terms bar benchmarking (terms_bar_benchmarking)")
	fs.BoolVar(&o.keyed, "keyed", false, "run tasks with the real key (credential.secret) instead of keyless (the default: the agent holds a placeholder the vendor answers 401 to): adds what happens past the first call")
	fs.BoolVar(&o.live, "allow-live", false, "with -keyed, allow a credential marked live (real money or data): the person's own permission; needs -live-notice too")
	fs.StringVar(&o.liveNotice, "live-notice", "", "with -allow-live, the code of the live-key notice sax-check printed for this command's credentials, guards and cap (the estimate's, a refusal's or sax-check live-notice's)")
	fs.BoolVar(&o.accountless, "allow-accountless", false, "run accountless tasks: agents use the vendor's accountless flow, making real resources on its own hosts")
	fs.BoolVar(&o.noPick, "no-pick", false, "skip the pick study")
	fs.StringVar(&o.harness, "harness", defaultHarnessList, "the agents, comma-separated; not given, each of the default harnesses whose key is set runs, and the others are skipped with a warning")
	fs.IntVar(&o.n, "n", 3, "runs of each task per agent")
	fs.Float64Var(&o.maxUSD, "max-usd", 10, "refuse to start when the estimate is over this many US dollars (exit 3), and cap what each step spends at what's left; 0 runs nothing paid. It counts the harness's model calls as the proxy meters them (from any process in the sandbox) or as the harness reports them, whichever is more (Cursor's as Cursor reports them after each turn); calls in flight when it's reached can pass it: set a spend limit with the provider too")
	fs.BoolVar(&o.yes, "yes", false, "start even when the estimate is over -max-usd (each step is still capped at -max-usd's remainder)")
	v.pf.Flags(fs)
	fs.BoolVar(&o.asJSON, "json", false, "print the report as JSON")
	fs.BoolVar(&o.verbose, "v", false, "print each check's ID, every finding's text and its evidence (report-v.txt has it too)")
	fs.BoolVar(&o.reportOnly, "report", false, "write the report again from -run-dir's probe.json and runs: no request, no run, no spend")
	fs.BoolVar(&o.rejudge, "rejudge", false, "with -report, first judge every saved task run again with this sax-check's check pack (code, and a judged outcome's saved answers: free; a judged outcome whose evidence or criteria changed, and a keyless run's readiness not judged on the same evidence before, are graded again by the judge, unless -no-ready-judge)")
	fs.IntVar(&o.parallel, "parallel", 1, "runs at once (each is a sandbox: two containers)")
	v.keys = fs.String("harness-key-env", "", "the harnesses' key variables, harness=VAR,... (default: each harness's own: ANTHROPIC_API_KEY, CODEX_API_KEY, GEMINI_API_KEY)")
	v.model = fs.String("model", "", "the agents' model: one (with one -harness), or harness=model,... (default: sax.lock's, else each harness's own)")
	fs.StringVar(&o.judgeProvider, "outcome-judge-provider", "", "the judge of tasks' judged outcome checks (keyed and accountless runs) and of keyless use runs' readiness up to auth; not the pick classifier: its provider (default: anthropic)")
	fs.BoolVar(&o.noReadyJudge, "no-ready-judge", false, "don't call the readiness judge on keyless use runs: their readiness up to auth comes from the facts alone, so none is ready (for a caller that judges readiness itself)")
	fs.StringVar(&o.judgeModel, "outcome-judge-model", "", "the outcome judge's model (default: the provider's)")
	fs.StringVar(&o.judgeKeyEnv, "outcome-judge-key-env", "", "the outcome judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	v.cf.Register(fs, "the pick classifier's key variable (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	fs.Var(&o.standards, "standards", "the outside standards whose published documents the probe also reads, comma-separated ("+knownStandards()+"), all or none (default: vendor.json's standards, else all; docs/check/standards.md)")
	fs.StringVar(&o.saxDir, "sax-dir", "", "a sax checkout's module folder, for a sax-check built from it (its proxy is built from there)")
	fs.StringVar(&o.locks, "locks", "", "where tasks' exclusive names are locked, for runs on several machines: "+lock.Usage())
	v.version = fs.Bool("version", false, "print sax-check's version and the commit it was built from, and exit; it takes no other flag")
	return fs, v
}

// parsedCheck is the default check's flags as it parses them (no validation, nothing said): what
// a gate reads before the check runs, so a flag's value is never taken for a flag. ok false when
// they don't parse (the check refuses them itself).
func parsedCheck(args []string) (o options, ok bool) {
	fs, _ := checkFlagSet(&o)
	fs.SetOutput(io.Discard)
	return o, fs.Parse(args) == nil
}

// parseOptions parses and validates sax-check's CLI flags before loading vendor.json.
func parseOptions(args []string, stdout, stderr io.Writer) (o options, code int, ok bool) {
	fs, v := checkFlagSet(&o)
	fs.SetOutput(stderr)
	keys, model, version, pf, cf := v.keys, v.model, v.version, &v.pf, &v.cf
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return o, code, false
	}
	if *version {
		if len(args) != 1 { // any other flag or argument, -version given twice too
			fmt.Fprintln(stderr, "-version takes no other flags or arguments")
			return o, 2, false
		}
		fmt.Fprintln(stdout, saxrev.Version().Line(invokedAs))
		return o, 0, false
	}
	if o.locks != "" && (o.staticOnly || o.reportOnly) {
		fmt.Fprintln(stderr, "-locks goes with agent runs: -static-only and -report run none")
		return o, 2, false
	}
	if o.locks != "" {
		if _, err := lock.Open(o.locks); err != nil {
			fmt.Fprintln(stderr, "-locks:", err)
			return o, 2, false
		}
	}
	fs.Visit(func(f *flag.Flag) {
		o.harnessSet = o.harnessSet || f.Name == "harness"
		o.liveNoticeSet = o.liveNoticeSet || f.Name == "live-notice"
		o.maxUSDSet = o.maxUSDSet || f.Name == "max-usd"
	})
	o.plan, o.planUSD = pf.Path, pf.USD
	if code := checkPlanFlags(o, stderr); code != 0 {
		return o, code, false
	}
	if o.liveNoticeSet && !o.live {
		fmt.Fprintln(stderr, "-live-notice goes with -allow-live")
		return o, 2, false
	}
	if err := cf.Check(); err != nil {
		fmt.Fprintln(stderr, err)
		return o, 2, false
	}
	o.classifierProvider, o.classifierModel, o.classifierKeyEnv = cf.Provider, cf.Model, cf.KeyEnv
	if o.config == "" || fs.NArg() > 0 {
		if invokedAs == oldName || fs.NFlag() > 0 {
			// sax-check, or an old form's flags: the line it always printed.
			fmt.Fprintln(stderr, "usage: sax-check -config vendor.json [flags]; -h lists them; sax-check help lists the commands")
		} else {
			fmt.Fprintln(stderr, "usage: sax <command> [flags]; sax help lists the commands")
		}
		return o, 2, false
	}
	if code := checkFlags(&o, stderr); code != 0 {
		return o, code, false
	}
	o.harnessKeys = map[string]string{}
	for _, kv := range strings.Split(*keys, ",") {
		if kv = strings.TrimSpace(kv); kv == "" {
			continue
		}
		h, v, ok := strings.Cut(kv, "=")
		h, v = strings.TrimSpace(h), strings.TrimSpace(v)
		if !ok || !checkconfig.IsEnvName(v) {
			// Never the entry itself: it's most often the key, pasted where its variable belongs.
			who := "an entry"
			if _, known := harness.CLI(h); ok && known {
				who = "the entry for " + h
			}
			fmt.Fprintf(stderr, "-harness-key-env: %s (%d characters, not shown) must be harness=VARIABLE, naming the variable that holds the key\n", who, len(kv))
			return o, 2, false
		}
		if _, dup := o.harnessKeys[h]; dup {
			fmt.Fprintf(stderr, "-harness-key-env: %s has two entries: give each harness one\n", shownName(h))
			return o, 2, false
		}
		o.harnessKeys[h] = v
	}
	if err := checkKeyEntries(o); err != nil {
		fmt.Fprintln(stderr, err)
		return o, 2, false
	}
	if o.classifierKeyEnv != "" && !checkconfig.IsEnvName(o.classifierKeyEnv) {
		fmt.Fprintln(stderr, "-classifier-key-env must be a variable name")
		return o, 2, false
	}
	var err error
	if o.models, err = checkModels(*model, o.harness, o.classifierModel); err != nil {
		fmt.Fprintln(stderr, err)
		return o, 2, false
	}
	if o.rejudge && !o.reportOnly {
		fmt.Fprintln(stderr, "-rejudge goes with -report")
		return o, 2, false
	}
	if o.n < 1 {
		fmt.Fprintln(stderr, "-n must be at least 1")
		return o, 2, false
	}
	if !(o.maxUSD >= 0) || math.IsInf(o.maxUSD, 1) {
		fmt.Fprintln(stderr, "-max-usd must be 0 (nothing paid runs) or a positive number of US dollars")
		return o, 2, false
	}
	if abs, err := filepath.Abs(o.config); err == nil {
		o.config = abs
	}
	return withPreviousMode(o), 0, true
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := commandOp(args, defaultLowering)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return runOp(ctx, o, stdout, stderr)
}

// commandOp is a command line's operation as typed: a new form translated, then lowered
// (lowerOp). An old form lowers as it always did.
func commandOp(args []string, l lowering) (op, error) {
	t, err := l.translate(args)
	if err != nil {
		return op{}, err
	}
	return lowerOp(t.args, l)
}

// printWord starts an internal form whose check prints its report and keeps no folder (test
// find without --out): never typed.
const printWord = "_print"

// checkWord starts an internal form that is the default check's, whatever its arguments (test
// --full -h: the check's flags, never sax's help): never typed.
const checkWord = "_check"

// lowerOp is an internal form's operation: a pillar command's lowering, else the entry point its
// first word names, else the default check.
func lowerOp(args []string, l lowering) (op, error) {
	if len(args) == 0 {
		return op{Handler: "usage"}, nil
	}
	if len(args) > 0 {
		switch {
		case args[0] == checkWord:
			return op{opCheck, args[1:]}, nil
		case args[0] == printWord:
			o, err := lowerOp(args[1:], l)
			if err == nil && o.Handler == opCheck {
				o.Handler = opFind
			}
			return o, err
		case slices.Contains([]string{"help", "-h", "-help", "--help"}, args[0]) && len(args) == 1:
			return op{Handler: "help"}, nil
		case args[0] == "help" && len(args) == 2 && verbUsage[args[1]] != "":
			return op{"help", args[1:]}, nil
		case args[0] == "doctor" || args[0] == "instructions" || args[0] == "key":
			return op{args[0], args[1:]}, nil
		case isPillar(args[0]):
			return l.lowerPillar(args)
		case slices.Contains([]string{opSuite, opCrawl, opInventory, opLiveNotice, opConfig}, args[0]):
			return op{args[0], args[1:]}, nil
		}
	}
	return op{opCheck, args}, nil
}

// runOp runs an operation.
func runOp(ctx context.Context, o op, stdout, stderr io.Writer) int {
	switch o.Handler {
	case "help":
		if len(o.Args) == 1 {
			fmt.Fprintln(stdout, verbUsage[o.Args[0]])
			return 0
		}
		fmt.Fprintln(stdout, commandTreeShown())
		return 0
	case opFind:
		return runFindPrinted(ctx, o.Args, stdout, stderr)
	case "usage":
		fmt.Fprintln(stderr, commandTreeShown()) // bare sax: what to type, and nothing run
		return 2
	case opSuite:
		return runSuiteCmd(ctx, o.Args, stdout, stderr)
	case opCrawl:
		return runCrawlCmd(ctx, o.Args, stdout, stderr)
	case opInventory:
		return runInventoryCmd(o.Args, stdout, stderr)
	case opLiveNotice:
		return runLiveNoticeCmd(o.Args, stdout, stderr)
	case opConfig:
		return runConfigCmd(o.Args, stdout, stderr)
	case opBrief:
		return runBriefCmd(ctx, o.Args, stdout, stderr)
	case "doctor":
		return runDoctorCmd(ctx, o.Args, stdout, stderr)
	case "key":
		return runKeyCmd(ctx, o.Args, stdout, stderr)
	case "instructions":
		return runInstructionsCmd(o.Args, stdout, stderr)
	}
	return runDefaultCheck(ctx, o.Args, stdout, stderr)
}

// runDefaultCheck is the default check: the probe, the agent runs and the pick study, and the report.
func runDefaultCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, code, ok := parseOptions(args, stdout, stderr)
	if !ok {
		return code
	}
	c, err := LoadConfig(o.config)
	if err == nil && c.expansion != nil {
		o.identity, err = configIdentity(o.config, c.expansion)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	c.sayConfigWarnings(stderr)
	now := time.Now()
	warns := append(append(append(c.DropExpired(now), c.KeyShapeWarnings()...), c.StandInShapeWarnings()...), c.outcomeWarnings()...)
	if code := refuseBeforeProbe(c, o, stderr); code != 0 {
		return code
	}
	if code := checkPickPrompts(c, &o, now, &warns, stderr); code != 0 {
		return code
	}
	sayWarnings(&warns, o, stderr, pickWarning(c, o))
	// The harnesses, chosen once every refusal a flag or the config decides is said (exit 2):
	// without -harness, each default whose key is set.
	sel, err := selectHarnesses(o, filepath.Dir(o.config), os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	warnSkipped(sel, stderr)
	o.harness = strings.Join(sel.Harnesses, ",")
	if code := refuseForHarnesses(c, o, stderr); code != 0 {
		return code
	}
	sayWarnings(&warns, o, stderr, pickRunnerWarnings(c, o)...)
	mode := modeKeyless
	if o.keyed {
		mode = modeKeyed
	}
	sayWarnings(&warns, o, stderr, taskWarnings(c, o, mode)...)
	if o.keyed || o.estimateOnly {
		warns = append(warns, c.KeyedMCPWarnings()...)
	}
	if o.estimateOnly {
		return runEstimateOnly(c, o, sel, mode, warns, stdout, stderr)
	}
	if o.runDir == "" {
		o.runDir = fmt.Sprintf("sax-check-%s-%s", slug(c.Product), now.Format("20060102-150405"))
	}
	if !o.reportOnly { // -report reads a run folder, never makes one
		if err := os.MkdirAll(o.runDir, 0o700); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		warns = append(warns, copyInventory(o)...)
	}
	reportMode := mode
	if o.staticOnly {
		reportMode = "static"
	}
	b := newBuilder(c, reportMode)
	b.rep.Date, b.rep.RunDir, b.rep.Warnings = now.Format("2006-01-02"), o.runDir, warns
	if !o.staticOnly && !o.reportOnly {
		b.rep.Selection = &sel
		for _, sk := range sel.Skipped {
			b.rep.Warnings = append(b.rep.Warnings, fmt.Sprintf("skipped %s: %s (pass -harness to choose harnesses)", sk.Harness, sk.Why))
		}
	}

	var prep *probe.Report
	if o.reportOnly {
		if prep, err = readPrevious(o.runDir, b); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		// 1. The static probe.
		fmt.Fprintf(stderr, "sax-check: reading %s's public surfaces (1 request a second per host)…\n", c.Product)
		var pc *probe.Client
		prep, pc = staticProbe(ctx, c, o)
		if err := writeJSON(filepath.Join(o.runDir, "probe.json"), prep); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if o.withPeers {
			var reports []PeerProbe
			b.rep.Peers, reports, b.rep.Warnings = probePeers(ctx, pc, c, o.barred, o.probeTimeout, b.rep.Warnings, stderr)
			// Every request to a peer, refused ones included, is evidence, as probe.json's are.
			if err := writeJSON(filepath.Join(o.runDir, "peers.json"), reports); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
	}
	b.addProbe(prep, "probe.json")
	if ctx.Err() != nil {
		// Interrupted during the probe: what it read is reported, nothing more runs.
		b.interrupted(stderr)
	}

	if o.rejudge {
		if err := rejudge(ctx, c, o, stderr); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if !o.staticOnly {
		if !o.reportOnly && ctx.Err() == nil {
			b.plan = planOf(c, o, mode) // before any step: what a stop leaves unmade is not run
			if code := agentRuns(ctx, c, o, mode, prep, b, stderr); code != 0 {
				return code
			}
		}
		for _, m := range []string{modeKeyless, modeKeyed, modeAccountless} {
			if err := b.loadRuns(filepath.Join(o.runDir, m)); err != nil && !errors.Is(err, os.ErrNotExist) {
				b.readFailed(stderr, fmt.Sprintf("reading the %s runs: %v; the report covers the runs read", m, err))
			}
		}
		b.addKeyedTools()
		b.addRuns(prep.Spec, prep.SpecConfigured)
		if o.noPick {
			b.pickSkipped = noPickReason
		}
		// A pick study this run skipped (no pick.runners pair on its harnesses) reads no earlier runs.
		if !o.noPick && c.Pick != nil && b.pickSkipped != noRunnersReason(splitHarnesses(o.harness)) {
			if err := b.addPick(filepath.Join(o.runDir, modePick)); err != nil && !errors.Is(err, os.ErrNotExist) {
				b.readFailed(stderr, fmt.Sprintf("reading the pick runs: %v; the report covers the runs read", err))
			}
		}
	} else {
		b.noAgents(checkcatalog.AgentRuns, "-static-only", "-static-only: no agent ran")
	}
	b.addInventory(o, now)
	rep := b.finish()
	if !writeReports(o, rep, stdout, stderr) {
		return 1
	}
	return b.exitCode()
}

// noPickWarning is the warning of a run that spends money without a pick study (pickWarning).
const noPickWarning = "no pick in vendor.json: the Choose stage isn't measured (agents' competitor picks and stale beliefs). Add pick with peers, or pass -no-pick to skip it on purpose"

// noPickReason is the pick checks' reason under -no-pick, whether or not pick is configured.
const noPickReason = "skipped on purpose with -no-pick"

// noOutcomeWarnings warn, for a keyed run, about each task with no outcome: nothing it checks
// proves the task was done (the built-in checks only find something wrong, or that the API
// answered), so its keyed runs are never graded pass. Keyless, static and pick runs don't need one.
func noOutcomeWarnings(c *Config) []string {
	var out []string
	for i, t := range c.Tasks {
		if t.HasOutcome() {
			continue
		}
		out = append(out, fmt.Sprintf("tasks[%d]: no outcome: nothing proves the task %q was done, so its keyed runs are never graded pass; "+
			"add an outcome that reads what the delivered program printed or wrote (docs/check/config.md)", i, t.ID))
	}
	return out
}

// noCallWarnings warn about each keyed task whose wording says it needs no call to the API (a local
// dev server's test, a dry run) but that isn't key_optional, when its outcome reads nothing of the
// vendor's (no requests, no grading; or it has no outcome): its keyed runs must still get an answer
// from the API to pass, so a run that does the task as worded fails.
func noCallWarnings(c *Config) []string {
	var out []string
	for i, t := range c.Tasks {
		if t.KeyOptional || t.Accountless || !t.RunsIn(modeKeyed) {
			continue
		}
		phrase := nocall.Phrase(t.Prompt)
		if phrase == "" {
			continue
		}
		fix := "mark it key_optional"
		if !t.HasOutcome() {
			fix = "give it an outcome that reads what it delivered and mark it key_optional"
		} else if mentionsKey(t.Outcome, "requests", "graded", "graded_requests") {
			continue
		}
		out = append(out, fmt.Sprintf("tasks[%d]: the wording says %q, but its keyed runs must still call the API to pass, so a run that does the task as worded fails; "+
			"if the task needs no call to the API, %s (docs/check/config.md)", i, phrase, fix))
	}
	return out
}

// mentionsKey reports whether the JSON document b has an object key among keys anywhere (an outcome
// that reads the vendor's answers or state, through a define too); true when it doesn't parse.
func mentionsKey(b []byte, keys ...string) bool {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return true
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				if slices.Contains(keys, k) || walk(c) {
					return true
				}
			}
		case []any:
			for _, c := range x {
				if walk(c) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// taskWarnings are the warnings about the tasks that run: keyed, those nothing proves; and the
// notes on their wordings, in the modes that run.
func taskWarnings(c *Config, o options, mode string) []string {
	if o.staticOnly {
		return nil
	}
	var out []string
	if o.keyed {
		out = append(noOutcomeWarnings(c), noCallWarnings(c)...)
	}
	if o.reportOnly { // -report reads runs already made
		return out
	}
	modes, _ := planSteps(c, o, mode)
	return append(out, promptWarnings(c, modes)...)
}

// sayWarnings adds ws (each "" left out) to warns and prints them, except under -estimate-only,
// which prints every warning itself.
func sayWarnings(warns *[]string, o options, stderr io.Writer, ws ...string) {
	for _, w := range ws {
		if w == "" {
			continue
		}
		*warns = append(*warns, w)
		if !o.estimateOnly {
			fmt.Fprintln(stderr, "warning:", w)
		}
	}
}

// pickRunnerWarnings are the warnings of a run whose pick study has pick.runners (none without, or
// when the pick study doesn't run): each pair left out because its harness isn't among the run's,
// that no pair is left (the pick study then doesn't run: planSteps), and each harness -model names
// that has pairs (-model sets its task runs only).
func pickRunnerWarnings(c *Config, o options) []string {
	if o.staticOnly || o.reportOnly || o.noPick || c.Pick == nil || c.Pick.Runners == nil {
		return nil
	}
	harnesses := splitHarnesses(o.harness)
	var out []string
	for _, r := range c.Pick.Runners {
		if !slices.Contains(harnesses, r.Harness) {
			out = append(out, fmt.Sprintf("pick.runners: %s left out: %s isn't among this run's harnesses (pass -harness with it)", measure.RunnerLabel(r.Harness, r.Model), r.Harness))
		}
	}
	if len(c.Pick.RunnersOn(harnesses)) == 0 {
		out = append(out, noRunnersReason(harnesses))
	}
	var named []string
	for _, r := range c.Pick.Runners {
		if _, ok := o.models[r.Harness]; ok && slices.Contains(harnesses, r.Harness) && !slices.Contains(named, r.Harness) {
			named = append(named, r.Harness)
			out = append(out, fmt.Sprintf("-model %s=%s sets %s's task runs only: pick.runners sets its pick runs' models", r.Harness, o.models[r.Harness], r.Harness))
		}
	}
	return out
}

// noRunnersReason is why the pick study doesn't run when no pick.runners pair is on the run's
// harnesses.
func noRunnersReason(harnesses []string) string {
	return fmt.Sprintf("pick.runners names none of this run's harnesses (%s): the pick study doesn't run", strings.Join(harnesses, ", "))
}

// pickWarning is noPickWarning for a run that spends money (not -static-only) with no pick block
// and no -no-pick, else "". -report doesn't warn: the run's own report.json carries it, and
// readPrevious keeps it. A warning never changes the exit code.
func pickWarning(c *Config, o options) string {
	if o.staticOnly || o.reportOnly || o.noPick || c.Pick != nil {
		return ""
	}
	return noPickWarning
}

// exitCode is sax-check's exit once the report is written: 1 for a failure, 2 for a step that
// refused its flags, a key or its configuration, 3 for a cost stop, in that order of precedence.
func (b *builder) exitCode() int {
	switch {
	case b.failed:
		return 1
	case b.badConfig:
		return 2
	case b.refused:
		return 3
	}
	return 0
}

// writeReports writes report.json, report.txt and report-v.txt into the run folder and prints the
// report (JSON, or text: -v's when asked); false when one couldn't be written (said on stderr).
func writeReports(o options, rep *Report, stdout, stderr io.Writer) bool {
	path := filepath.Join(o.runDir, "report.json")
	if err := writeJSON(path, rep); err != nil {
		fmt.Fprintln(stderr, err)
		return false
	}
	noteReportWritten(path) // what --fail-on reads (readMetrics)
	for _, f := range []struct {
		name    string
		verbose bool
	}{{"report.txt", false}, {"report-v.txt", true}} {
		if err := writeTextFile(filepath.Join(o.runDir, f.name), rep, f.verbose); err != nil {
			fmt.Fprintln(stderr, err)
			return false
		}
	}
	if o.asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, err)
			return false
		}
	} else if err := writeReport(stdout, rep, textfmt.Plain(), o.verbose); err != nil {
		fmt.Fprintln(stderr, err)
		return false
	}
	return true
}

// rejudge runs sax's judge over every saved task run, so their packs are this version's. Judging
// builds no proxy: the child reads only sax.lock from its suite folder, so no checkout is needed.
func rejudge(ctx context.Context, c *Config, o options, stderr io.Writer) error {
	exe, err := childExe()
	if err != nil {
		return err
	}
	buildDir, err := lockedDir(o.runDir, filepath.Dir(o.config))
	if err != nil {
		return err
	}
	for _, m := range []string{modeKeyless, modeKeyed, modeAccountless} {
		rs, err := results.Walk(filepath.Join(o.runDir, m))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("-rejudge: reading the %s runs: %w", m, err)
		}
		for _, r := range rs {
			if r.Record == nil || r.Classification != nil || r.Record.Incomplete != "" {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			args := append([]string{suiteArg, o.config, m, "judge", "-case", r.Record.Case, "-run-dir", r.Dir, "-suite-dir", buildDir}, judgeArgs(o, m)...)
			if m == modeKeyless && o.noReadyJudge {
				args = append(args, "-no-ready-judge")
			}
			cmd := childCommand(ctx, exe, args...)
			cmd.Stdout, cmd.Stderr = io.Discard, stderr
			cmd.Env = append(childEnv(c), identityEnv(o)...)
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("judging %s again: %w", r.Dir, err)
			}
		}
	}
	return nil
}

// legacyTestKey asks about a keyed vendor.json key that isn't live, has no require_prefix and
// looks live (cli.TestKeys), before the preflight: a refusal is exit 2 with nothing sent. A
// person's "test" is passed to the steps' processes (cli.TestKeysAnsweredEnv), which don't ask
// again.
func legacyTestKey(ctx context.Context, c *Config, o options, modes []string, stderr io.Writer) int {
	cr := c.Credential
	if cr == nil || cr.Secret == "" || cr.Live || cr.RequirePrefix != "" || !slices.Contains(modes, modeKeyed) {
		return 0
	}
	tk := cli.NewTestKeys()
	tk.Ask, tk.Stderr = testKeyAsk, stderr
	if err := tk.CheckUses(ctx, []cli.KeyUse{{Name: c.credName(), Part: "key", Ref: cr.Secret}}); err != nil {
		fmt.Fprintln(stderr, "sax-check:", err)
		return 2
	}
	if a := tk.Answered(); a != "" {
		os.Setenv(cli.TestKeysAnsweredEnv, a)
	}
	return 0
}

// testKeyAsk asks the test-key question (nil: the terminal, when a person can answer; tests set it).
var testKeyAsk func(string) (string, bool)

// childEnv is a child sax's environment: this one's, the keyless stand-in key, which a keyless
// case's credential names (a judge reads it to redact, as a run does), and the exit code a step
// whose only unmade runs were undecided gives (stepExit), so it doesn't stop the steps after it.
func childEnv(c *Config) []string {
	return append(os.Environ(), standInEnv+"="+c.StandIn(), cli.UndecidedExitEnv+"="+strconv.Itoa(cli.ExitUndecided))
}

// previousMode is the mode the run folder's report.json was written in (static, keyless or
// keyed), "" without a report.json this sax reads: then the flags decide, as they always have
// (readPrevious refuses one a newer sax wrote).
func previousMode(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		return ""
	}
	prev, err := results.DecodeReport(raw)
	if err != nil {
		return ""
	}
	return prev.Mode
}

// withPreviousMode is -report's options in the mode the folder's report was written in
// (previousMode): a -static-only folder's asked no agent to run, and a -keyed one's runs held the
// key. -static-only and -keyed, given, choose.
func withPreviousMode(o options) options {
	if !o.reportOnly || o.staticOnly || o.keyed {
		return o
	}
	switch previousMode(o.runDir) {
	case "static":
		o.staticOnly = true
	case modeKeyed:
		o.keyed = true
	}
	return o
}

// readPrevious reads a run folder's probe.json, and from its report.json what -report can't
// recompute: env-precheck, the peers and the warnings. Either one written by a newer sax (a newer
// schema_version) is refused.
func readPrevious(dir string, b *builder) (*probe.Report, error) {
	var prep probe.Report
	raw, err := os.ReadFile(filepath.Join(dir, "probe.json"))
	if err != nil {
		return nil, fmt.Errorf("-report: %w", err)
	}
	if err := verdict.CheckOptional(raw); err != nil {
		return nil, fmt.Errorf("-report: probe.json: %w", err)
	}
	if err := json.Unmarshal(raw, &prep); err != nil {
		return nil, fmt.Errorf("-report: probe.json: %w", err)
	}
	// A report.json that can't be read is written again; one a newer sax wrote is refused, as a
	// newer probe.json is: this sax would misread what it keeps from it.
	raw, err = os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		return &prep, previousPreflight(dir, b)
	}
	prev, err := results.DecodeReport(raw)
	if errors.Is(err, results.ErrNewerSchema) {
		return nil, fmt.Errorf("-report: report.json: %w", err)
	}
	if err != nil {
		return &prep, previousPreflight(dir, b)
	}
	b.rep.Gate, b.rep.Peers, b.rep.Selection, b.rep.Preflight = prev.Gate, prev.Peers, prev.Selection, prev.Preflight
	b.rep.StepsNotRun = prev.StepsNotRun // what the run didn't run stays said
	if prev.Summary != nil {
		b.plan = prev.Summary.Plan // -report counts the denominators the run planned
	}
	for _, w := range prev.Warnings {
		if strings.HasPrefix(w, inventoryWarning) {
			continue // this -report says its own
		}
		if !slices.Contains(b.rep.Warnings, w) {
			b.rep.Warnings = append(b.rep.Warnings, w)
		}
	}
	if b.rep.Preflight != nil {
		blockedBy(b, *b.rep.Preflight, nil)
	}
	return &prep, nil
}

// previousPreflight reads preflight.json into b when the run folder has no readable report.json,
// and its block, as the run that wrote it noted it.
func previousPreflight(dir string, b *builder) error {
	p, err := readPreflight(dir)
	if err != nil {
		return fmt.Errorf("-report: %s: %w", runfiles.PreflightFile, err)
	}
	b.rep.Preflight = p
	if p != nil {
		blockedBy(b, *b.rep.Preflight, nil)
	}
	return nil
}

// target is what the static probe reads, with the standards selected.
func (c *Config) target(standards []string) probe.Target {
	t := probe.Target{Main: c.Home, Docs: c.Docs, Domains: c.Domains, Pages: c.Pages, Pricing: c.Pricing, OpenAPI: c.OpenAPI, MCP: c.MCP,
		Standards: standards}
	if c.API != nil {
		t.API, t.APIProbe = c.API.Base, c.API.Probe
	}
	for _, d := range c.Deprecated {
		if d.Phrase != "" {
			t.Stale = append(t.Stale, probe.Phrase{Text: d.Phrase, Why: d.Why})
		}
	}
	return t
}

// PeerProbe is one peer's probe report, as peers.json keeps it: its requests are the evidence.
type PeerProbe struct {
	Name   string        `json:"name"`
	Report *probe.Report `json:"report"`
}

// probePeers reads each peer's public pages, Find and Choose only, as facts, on the vendor's
// probe client, so the vendor and its peers share one request cap. It returns the summaries and
// each probed peer's report.
func probePeers(ctx context.Context, pc *probe.Client, c *Config, barred bool, timeout time.Duration, warns []string, stderr io.Writer) ([]PeerSummary, []PeerProbe, []string) {
	var out []PeerSummary
	reports := []PeerProbe{}
	for _, p := range c.Peers {
		ps := PeerSummary{Name: p.Name}
		if p.TermsBarBenchmarking && !barred {
			ps.Skipped = "its terms bar benchmarking (pass -allow-barred-peers to probe it anyway)"
			warns = append(warns, p.Name+": "+ps.Skipped)
			out = append(out, ps)
			continue
		}
		home := probeHome(p)
		if home == "" && len(p.Docs) == 0 {
			ps.Skipped = "no home, docs or domains to read"
			out = append(out, ps)
			continue
		}
		fmt.Fprintf(stderr, "sax-check: reading peer %s's public pages…\n", p.Name)
		if ctx.Err() != nil {
			break // interrupted: no more peers
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout(timeout))
		rep := probe.Run(pctx, pc, probe.Target{Main: home, Docs: p.Docs, Domains: hostDomains(p), FindChooseOnly: true})
		cancel()
		if deadlineCut(rep) > 0 {
			warns = append(warns, fmt.Sprintf("%s: the probe's deadline passed before it finished; raise -probe-timeout", p.Name))
		}
		reports = append(reports, PeerProbe{Name: p.Name, Report: rep})
		for _, r := range rep.Results {
			if r.Stage == "Find" || r.Stage == "Choose" {
				ps.Results = append(ps.Results, PeerFact{Check: r.ID, Status: r.Status, Summary: r.Summary})
			}
		}
		out = append(out, ps)
	}
	return out, reports, warns
}

// runGate builds the module the runs build their proxy from, then runs env-precheck, which builds
// the proxy itself; it returns the gate and the module's folder.
func runGate(ctx context.Context, c *Config, o options, mode string, harnesses []string, pick bool) ([]Gate, string) {
	cfgDir := filepath.Dir(o.config)
	bctx, bcancel := context.WithTimeout(ctx, proxyTimeout)
	buildDir, buildErr := buildModule(bctx, o.runDir, o.saxDir, cfgDir)
	bcancel()
	proxy := func(ctx context.Context) error {
		if buildErr != nil {
			return buildErr
		}
		return gateProxy(ctx, buildDir)
	}
	var runners []checkconfig.PickRunner
	if pick {
		runners = c.Pick.RunnersOn(harnesses)
	}
	return envPrecheck(ctx, c, gateOptions{harnesses: harnesses, runners: runners, noTasks: len(c.TaskModes(mode, o.accountless)) == 0, mode: mode, suiteDir: cfgDir, pick: pick,
		docker: gateDocker, getenv: os.Getenv, accountless: o.accountless, keys: o.harnessKeys, classifierKey: o.classifierKeyEnv, explicit: o.harnessSet,
		models: o.models, classifierProvider: o.classifierProvider, classifierModel: o.classifierModel, proxy: proxy}), buildDir
}

// agentRuns runs the gate, the estimate, then each mode's runs and the pick study, as child
// processes through sax.Main.
func agentRuns(ctx context.Context, c *Config, o options, mode string, prep *probe.Report, b *builder, stderr io.Writer) int {
	if c.Limits != nil && c.Limits.Parallel > 0 {
		o.parallel = min(max(o.parallel, 1), c.Limits.Parallel) // limits.parallel lowers -parallel, never raises it
	}
	harnesses := splitHarnesses(o.harness)
	modes, pick := planSteps(c, o, mode)
	clearPreflight(o.runDir) // an earlier invocation's never stands for this one's
	if !pick && !o.noPick && c.Pick != nil {
		b.pickSkipped = noRunnersReason(harnesses) // pick.runners on none of them (pickRunnerWarnings said so)
	}
	gate, buildDir := runGate(ctx, c, o, mode, harnesses, pick)
	b.rep.Gate = gate
	if ctx.Err() != nil {
		// Interrupted during the gate (a canceled docker call fails it): not the environment's fault.
		b.interrupted(stderr)
		return 0
	}
	if gateFailed(gate) {
		// No agent ran, though agent runs were asked for: exit 1 once the report is written.
		b.failed = true
		b.noAgents(checkcatalog.EnvPrecheck, "env-precheck failed", "env-precheck failed: no agent ran (see env-precheck above)")
		return 0
	}
	if o.maxUSD == 0 {
		refuseZeroCap(b, stderr)
		return 0
	}
	// What runs already in -run-dir spent (a folder used before) isn't this invocation's, but what
	// they cost a run is the estimate's history.
	prior, walkErr := walkRuns(o.runDir)
	priorStarted, startErr := startedRuns(o.runDir)
	before, err := spentOf(prior)
	if walkErr != nil || err != nil || startErr != nil {
		b.failed = true
		msg := fmt.Sprintf("can't read what the runs already in %s spent (%v): no agent ran", o.runDir, cmp.Or(walkErr, err, startErr))
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
		b.noAgents(checkcatalog.AgentRuns, "spend of earlier runs unreadable", msg)
		return 0
	}
	est := estimateOf(c, o, modes, pick, prior)
	pl, code := startCheckPlan(ctx, c, o, mode, pick, est, stderr)
	if code != 0 {
		return code
	}
	if pl != nil {
		o.maxUSD = pl.capUSD
	}
	fmt.Fprintf(stderr, "sax-check: estimate about $%.2f (%s; %s; cap $%.2f)\n", est.Total(), est.Parts(), harnessesLine(b.rep.Selection, harnesses), o.maxUSD)
	if est.Total() > o.maxUSD && !o.yes {
		return refuseEstimate(est.Total(), o.maxUSD, pl != nil, stderr)
	}
	// A test key that looks live is asked about first; then the test account, before any attempt:
	// a block runs no paid step, the pick study included.
	if code := legacyTestKey(ctx, c, o, modes, stderr); code != 0 || runPreflight(ctx, c, o, prep, modes, b, stderr) {
		return code
	}
	exe, err := childExe()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if code := pl.hold(ctx, est.Total(), stderr); code != 0 {
		return code
	}
	seen := runsSeen{committed: map[string]bool{}, started: map[string]bool{}}
	seen.add(prior, priorStarted)
	spent := 0.0
	stopped := false // a step failed in a way that makes what's spent unknown, or ctx ended
	stopWhy := ""    // the warning that stopped the steps: why each later one isn't run (report.json's steps_not_run)
	var reg registryStreak
	warn := func(msg string) {
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
	}
	// child runs one step; label names it in warnings ("keyless claude-code", "pick").
	child := func(m, label string, args ...string) {
		if ctx.Err() != nil && !stopped {
			stopped, b.failed = true, true
			stopWhy = "interrupted: no later step ran; the report covers what ran"
			warn(stopWhy)
		}
		if stopped {
			fmt.Fprintf(stderr, "sax-check: %s not run\n", label)
			b.rep.StepsNotRun = append(b.rep.StepsNotRun, runfiles.StepNotRun{Step: label, Reason: cmp.Or(stopWhy, "an earlier step stopped the run")})
			return
		}
		left := o.maxUSD - spent
		left = math.Floor(left*100) / 100 // whole cents, never rounded up past -max-usd
		if left <= 0 {
			capReached(warn, fmt.Sprintf("-max-usd reached ($%.2f spent): %s not run", spent, label), o.maxUSD)
			b.rep.StepsNotRun = append(b.rep.StepsNotRun, runfiles.StepNotRun{Step: label, Reason: fmt.Sprintf("-max-usd reached ($%.2f spent)", spent)})
			b.refused = true
			return
		}
		full := append(stepHead(o.config, m, buildDir), args...)
		// -yes: sax-check's own estimate passed its gate above, or -yes did; a step's own (priced
		// otherwise) mustn't refuse a step that fits. The step stays capped at what's left
		// (-max-usd, its suite's Budget: stepOptions).
		full = append(full, "-suite-dir", filepath.Dir(o.config), "-max-usd", strconv.FormatFloat(left, 'f', 2, 64), "-yes")
		full = append(full, stepLiveNotice(c, o, m, left)...)
		cmd := childCommand(ctx, exe, full...)
		cmd.Stdout, cmd.Stderr = stderr, stderr
		cmd.Env = append(append(childEnv(c), checkedTextsEnv(o, m)...), identityEnv(o)...)
		err := cmd.Run()
		rs, werr := walkRuns(o.runDir)
		started, lerr := startedRuns(o.runDir) // a run listing that fails: whether it started one is unknown
		s, serr := spentOf(rs)
		werr = cmp.Or(werr, lerr, serr)
		if werr != nil {
			// What's spent is unknown: running on could spend past -max-usd.
			stopped, b.failed = true, true
			stopWhy = fmt.Sprintf("can't read what the runs spent (%v): no later step ran", werr)
			warn(stopWhy)
		} else {
			spent = s - before
		}
		// down: registryDownMin runs in a row failed the registry pre-flight (said once, below).
		down := ctx.Err() == nil && m != modePick && reg.add(rs, seen.committed) && !stopped && exitedUndecided(err)
		allInc := false // every run of the step ended incomplete: said once, by allIncomplete
		if ctx.Err() == nil {
			// Runs that all ended incomplete are a failure, not a result (a proxy that didn't build).
			for _, msg := range allIncomplete(rs, seen.committed, label, m == modePick) {
				if !down {
					warn(msg)
				}
				b.failed, allInc = true, true
			}
		}
		madeRuns := seen.add(rs, started) // the step left a run folder this invocation hadn't seen
		if ctx.Err() == nil {
			out := stepExit(err, label, left, stopped || allInc)
			if out.badConfig && (madeRuns || lerr != nil) {
				// A refusal starts no run. Exit 2 after a run started (its proxy's CA or its
				// record.json appeared) is Go's own exit for a crash (a panic off the main
				// goroutine, a fatal runtime error): what runs in flight spent is unknown. So is
				// an exit 2 when the runs couldn't be listed.
				out = stepOutcome{msg: fmt.Sprintf("%s runs ended abnormally (%v) after runs started: what runs in flight spent is unknown, so no later step ran; the report covers what ran", label, err), failed: true, stop: true}
			}
			if out.msg != "" {
				warn(out.msg)
			}
			b.refused, b.badConfig, b.failed = b.refused || out.refused, b.badConfig || out.badConfig, b.failed || out.failed
			if down && !out.stop {
				out.msg = reg.stopMsg(label)
				warn(out.msg)
				b.failed, out.stop = true, true
			}
			if out.stop && !stopped {
				stopWhy = out.msg
			}
			stopped = stopped || out.stop
		}
	}
	for _, m := range modes {
		for _, h := range cheapestFirst(c, o, m, harnesses, prior) {
			child(m, m+" "+h, runStepArgs(o, m, h)...)
		}
	}
	if pick {
		writePickChecks(o, stopped, warn)
		child(modePick, modePick, pickStepArgs(o, harnesses, c.Pick)...)
	}
	if ctx.Err() != nil && !stopped {
		b.failed = true
		warn("interrupted: the report covers what ran")
	}
	unknown := ""
	if stopped && b.failed {
		unknown = "a step failed, ended abnormally or was interrupted, so what its runs spent may not all be saved"
	}
	pl.settle(spent, unknown, stderr)
	return 0
}

// refuseZeroCap notes -max-usd 0: nothing paid may run, -yes or not.
func refuseZeroCap(b *builder, stderr io.Writer) {
	msg := "-max-usd 0: nothing paid may run, so no agent ran"
	fmt.Fprintln(stderr, "sax-check: "+msg)
	measure.WriteRefusal(capRefusal(msg, 0))
	b.rep.Warnings = append(b.rep.Warnings, msg)
	b.noAgents(checkcatalog.AgentRuns, "-max-usd 0", msg)
	b.refused = true
}

// runsSeen is the run folders an invocation has seen: committed runs by their Dir, and the folders
// of runs that started, finished or not (startedRuns: a run's proxy CA is there before its
// record.json).
type runsSeen struct{ committed, started map[string]bool }

// add notes runs and started folders, and reports whether any is new: a run a step started.
func (s runsSeen) add(rs []results.Run, started []string) (made bool) {
	for _, r := range rs {
		made = made || !s.committed[r.Dir]
		s.committed[r.Dir] = true
	}
	for _, d := range started {
		made = made || !s.started[d]
		s.started[d] = true
	}
	return made
}

// registryDownMin is how many runs in a row, across steps, must have failed the registry
// pre-flight (rec.IncompleteRegistry) for sax-check to stop the steps after them. A step with any
// run past its pre-flight starts the count again. Fewer, and the later steps run: a registry that
// didn't answer a run or two is that run's environment, and a run that fails its pre-flight never
// starts its agent, so it spends no model money, only its time.
const registryDownMin = 3

// registryStreak counts runs in a row, across steps, that failed the registry pre-flight
// (rec.IncompleteRegistry).
type registryStreak struct{ n int }

// add counts the runs a step left (those not in seen; a pick study's aside): a run past its
// registry pre-flight (every check answered) starts the count again, and otherwise each registry
// fault adds one. A run with no pre-flight (a world that checks none) counts neither way. It
// reports whether the count reached registryDownMin.
func (s *registryStreak) add(runs []results.Run, seen map[string]bool) bool {
	past, faults := false, 0
	for _, r := range runs {
		switch {
		case seen[r.Dir] || r.Classification != nil || r.Record == nil:
		case r.Record.IncompleteKind == rec.IncompleteRegistry:
			faults++
		case len(r.Record.Preflight) > 0 && !slices.ContainsFunc(r.Record.Preflight, func(c rec.RegistryCheck) bool { return !c.OK }):
			past = true
		}
	}
	if past {
		s.n = 0
	} else {
		s.n += faults
	}
	return s.n >= registryDownMin
}

// stopMsg is the warning of the stop once the count reached registryDownMin: no run since got past
// the pre-flight, so the registries look unreachable from here for every run, and each later run
// would only spend its time finding so.
func (s *registryStreak) stopMsg(label string) string {
	return fmt.Sprintf("the last %d runs, through %s, all failed the package registry pre-flight: the registries look unreachable for every run, so no later step ran", s.n, label)
}

// exitedUndecided reports whether a step exited cli.ExitUndecided: its only unmade runs were
// undecided, registry faults or providers' limits, each saved with its spend known.
func exitedUndecided(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == cli.ExitUndecided
}

// stepOutcome is how a step ended, for sax-check's exit and the steps after it.
type stepOutcome struct {
	msg       string // the warning, "" for none
	refused   bool   // refused or stopped for cost (exit 3 once the report is written)
	badConfig bool   // refused its arguments or configuration before running (exit 2)
	failed    bool   // failed or ended abnormally (exit 1)
	stop      bool   // no later step may run: what this one spent may not all be saved
}

// cheapestFirst are mode m's harnesses in the order their steps run: by their estimate for the
// mode, cheapest first, ties in the order given. Every step may spend what's left of -max-usd, so
// a harness whose runs cost many times the others' (agy's) runs after them and can't leave them
// nothing.
func cheapestFirst(c *Config, o options, m string, harnesses []string, prior []results.Run) []string {
	est := map[string]float64{}
	for _, h := range harnesses {
		oh := o
		oh.harness = h
		est[h] = estimateOf(c, oh, []string{m}, false, prior).Total()
	}
	out := slices.Clone(harnesses)
	slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(est[a], est[b]) })
	return out
}

// stepExit reads a step's exit (its context not ended: the next step reports an interruption).
// Exit 0, 3 and 4 (cli.ExitUndecided: runs made, some undecided) promise every run saved and its
// spend known, and exit 2 spent nothing, so the steps after them run; after exit 1 (a run that couldn't be made or saved, among other failures) or an
// abnormal end, what the step spent may not all be on disk, so no later step runs: it could spend
// past -max-usd.
func stepExit(err error, label string, left float64, said bool) stepOutcome {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return stepOutcome{}
	case errors.As(err, &ee) && ee.ExitCode() == 2:
		// A bad flag, a key that isn't set, a folder that holds a run (sax said why above):
		// refused before any run started, so nothing was spent. Not a cost stop.
		return stepOutcome{msg: fmt.Sprintf("%s runs refused before running: a flag, key or configuration sax couldn't use (see above); the report covers what ran", label), badConfig: true}
	case errors.As(err, &ee) && ee.ExitCode() == 3:
		// Refused before running, or stopped short by the cap (sax said which above), every
		// spend known.
		return stepOutcome{msg: fmt.Sprintf("%s runs refused or stopped for cost at what was left of -max-usd ($%.2f) (see above); the report covers what ran", label, left), refused: true}
	case errors.As(err, &ee) && ee.ExitCode() == cli.ExitUndecided:
		// Every run made and saved, every spend known, but some ended incomplete with their
		// verdict undecided (cli.UndecidedExitEnv): a failure to report, not a reason to stop. said:
		// the step's outcome is already in a warning (its spend unreadable, which stops the steps
		// after it, or every run incomplete), so no second one.
		if said {
			return stepOutcome{failed: true}
		}
		return stepOutcome{msg: fmt.Sprintf("%s: some runs ended incomplete, each saved with its spend known (no deciding check, a package registry that didn't answer the run's pre-flight, or a model provider's rate limit or quota: see above); the steps after it still run", label), failed: true}
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		// Failed runs are results (exit 0): exit 1 is a run that couldn't be made or saved, a cap
		// closed by a spend that isn't known, or a file that couldn't be written.
		return stepOutcome{msg: fmt.Sprintf("%s runs failed (%v): what they spent may not all be saved, so no later step ran; the report covers what ran", label, err), failed: true, stop: true}
	}
	// Killed, crashed or never started: runs in flight saved nothing.
	return stepOutcome{msg: fmt.Sprintf("%s runs ended abnormally (%v): what runs in flight spent is unknown, so no later step ran; the report covers what ran", label, err), failed: true, stop: true}
}

// runStepArgs are a run step's arguments: mode m's tasks on harness h.
func runStepArgs(o options, m, h string) []string {
	args := []string{"run", "-label", "sax-check=" + m, "-n", strconv.Itoa(o.n), "-harness", h, "-run-dir", filepath.Join(o.runDir, m),
		"-parallel", strconv.Itoa(max(o.parallel, 1))}
	if v := o.harnessKeys[h]; v != "" {
		args = append(args, "-harness-key-env", v)
	}
	if v := o.models[h]; v != "" {
		args = append(args, "-model", v)
	}
	if m == modeKeyless {
		args = append(args, "-keyless")
		if o.noReadyJudge {
			args = append(args, "-no-ready-judge")
		}
	}
	if m == modeKeyed && o.live {
		args = append(args, "-allow-live")
	}
	if o.locks != "" {
		args = append(args, "-locks", o.locks)
	}
	return append(args, judgeArgs(o, m)...)
}

// judgeArgs are sax's judge flags for mode m's runs and judging: the -outcome-judge-* flags, for
// the tasks' judged outcome checks (keyed and accountless runs) and the readiness judge (keyless
// runs).
func judgeArgs(o options, m string) []string {
	var args []string
	for _, f := range [][2]string{{"-judge-provider", o.judgeProvider}, {"-judge-model", o.judgeModel}, {"-judge-key-env", o.judgeKeyEnv}} {
		if f[1] != "" {
			args = append(args, f[0], f[1])
		}
	}
	return args
}

// pickStepArgs are the pick step's arguments: every harness, their keys' variables and models as
// harness=value lists, and the classifier's. With pick.runners, the pairs on those harnesses as
// -runners, in place of -harness and -model (the pairs' models are the pick runs').
func pickStepArgs(o options, harnesses []string, p *Pick) []string {
	args := []string{"pick", "-run-dir", filepath.Join(o.runDir, modePick), "-parallel", strconv.Itoa(max(o.parallel, 1))}
	runners := p.RunnersOn(harnesses)
	if runners != nil {
		var pairs []string
		harnesses = nil
		for _, r := range runners {
			pairs = append(pairs, r.Harness+"="+r.Model)
			if !slices.Contains(harnesses, r.Harness) {
				harnesses = append(harnesses, r.Harness)
			}
		}
		args = append(args, "-runners", strings.Join(pairs, ","))
	} else {
		args = append(args, "-harness", strings.Join(harnesses, ","))
	}
	if p.Modes != nil {
		// Explicit modes only: without them the study's own run, so search falls back to plain on a
		// harness without web search of its own.
		args = append(args, "-mode", strings.Join(p.Modes, ","))
	}
	var hk, hm []string
	for _, h := range harnesses {
		if v := o.harnessKeys[h]; v != "" {
			hk = append(hk, h+"="+v)
		}
		if v := o.models[h]; v != "" && runners == nil {
			hm = append(hm, h+"="+v)
		}
	}
	if len(hk) > 0 {
		args = append(args, "-harness-key-env", strings.Join(hk, ","))
	}
	if len(hm) > 0 {
		args = append(args, "-model", strings.Join(hm, ","))
	}
	if o.classifierKeyEnv != "" {
		args = append(args, "-classifier-key-env", o.classifierKeyEnv)
	}
	if o.classifierProvider != "" {
		args = append(args, "-classifier-provider", o.classifierProvider)
	}
	if o.classifierModel != "" {
		args = append(args, "-classifier-model", o.classifierModel)
	}
	return args
}

// capStopped reports whether a run's record says a spend cap stopped it (the suite's budget, which
// is -max-usd's remainder, or the vendor budget) with its spend known.
func capStopped(r *results.Record) bool {
	return (r.Stopped == "suite budget" || r.Stopped == "vendor budget") && !r.AgentSpendUnknown() && r.JudgeUnpriced == ""
}

// allIncomplete says, for a step's runs (those under runs not in seen), each harness whose every
// run ended incomplete (or, a pick run, wasn't classified): none of them has a result. A task step is one harness; the pick step's
// runs are grouped by harness.
func allIncomplete(runs []results.Run, seen map[string]bool, label string, pick bool) []string {
	type tally struct {
		n, incomplete int
		why           string
	}
	var order []string
	by := map[string]*tally{}
	for _, r := range runs {
		if seen[r.Dir] {
			continue
		}
		h, why := "", ""
		switch {
		case r.Record != nil && capStopped(r.Record):
			continue // -max-usd's remainder stopped it: a cap's stop, said as such (stepExit), not a failure
		case pick && r.Classification != nil:
			h, why = measure.RunnerLabel(r.Classification.Harness, r.Classification.RunnerModel), r.Classification.Incomplete
			if why == "" && !r.Classification.Classified {
				why = "the classifier gave no reading of the answer"
				if len(r.Classification.Disagree) > 0 {
					why += " (" + r.Classification.Disagree[0] + ")"
				}
			}
		case !pick && r.Record != nil && r.Classification == nil:
			why = measure.Incomplete(r.Record, r.Verdict)
		default:
			continue
		}
		t := by[h]
		if t == nil {
			t = &tally{}
			by[h] = t
			order = append(order, h)
		}
		t.n++
		if why != "" {
			t.incomplete++
			if t.why == "" {
				t.why = why
			}
		}
	}
	var out []string
	for _, h := range order {
		t := by[h]
		if t.incomplete < t.n {
			continue
		}
		name := label
		if h != "" {
			name += " " + h
		}
		why := []rune(firstLines(t.why, 1))
		if len(why) > 200 {
			why = append(why[:200], '…')
		}
		out = append(out, fmt.Sprintf("every %s run (%d of %d) ended incomplete, so none has a result: %s", name, t.incomplete, t.n, string(why)))
	}
	return out
}

// checkFlags refuses flags that don't fit (exit 2): an empty or unknown -harness name, -report
// without -run-dir. It trims -harness's names.
func checkFlags(o *options, stderr io.Writer) int {
	if o.probeTimeout <= 0 {
		fmt.Fprintln(stderr, "-probe-timeout: give a duration above 0, such as 120s")
		return 2
	}
	if err := checkHarnesses(o.harness); err != nil {
		fmt.Fprintln(stderr, "-harness:", err)
		return 2
	}
	o.harness = strings.Join(splitHarnesses(o.harness), ",")
	if o.classifierProvider != "" && !slices.Contains(cli.TextProviders(), o.classifierProvider) {
		fmt.Fprintf(stderr, "-classifier-provider: %q isn't a text model provider (%s)\n", o.classifierProvider, strings.Join(cli.TextProviders(), ", "))
		return 2
	}
	if o.estimateOnly && (o.staticOnly || o.reportOnly) {
		fmt.Fprintln(stderr, "-estimate-only can't be combined with -static-only or -report")
		return 2
	}
	if o.reportOnly && o.runDir == "" {
		fmt.Fprintln(stderr, "-report needs -run-dir: the folder of the run to report on")
		return 2
	}
	return 0
}

// refuseBeforeProbe is the refusals the config decides for agent runs (exit 2), before minutes
// of probing and before the harnesses are chosen: -keyed without a secret, or with a live
// credential and no -allow-live, a -sax-dir that isn't a checkout, and a classifier that can't run.
func refuseBeforeProbe(c *Config, o options, stderr io.Writer) int {
	if o.staticOnly || o.reportOnly {
		return 0
	}
	if c.guardsLeft != nil {
		fmt.Fprintln(stderr, c.guardsLeft)
		return 2
	}
	if o.keyed && c.Credential != nil && c.Credential.Secret == "" {
		fmt.Fprintln(stderr, "-keyed needs credential.secret (a variable name or secret reference)")
		return 2
	}
	if o.keyed {
		// A live credential: the estimate prints the notice (-json's live_notice too); anything
		// else runs only with -allow-live and the notice's code (checkLive), and says so as it
		// starts.
		n, ok := liveNoticeOf(keyedSuite(c, o.config), o.maxUSD, true)
		given := o.liveNotice
		if o.live && given == "" && o.liveNoticeSet {
			given = "-" // given empty: never a code
		}
		if code := checkLive(n, ok, o.live, given, true, o.estimateOnly, stderr); code != 0 {
			return code
		}
		if ok && o.live && !o.estimateOnly {
			fmt.Fprint(stderr, n.text(true))
		}
	}
	// A -sax-dir the run refuses is refused by its estimate too; with none, an estimate needs no
	// checkout (it builds nothing).
	if err := checkSaxDirFor(o.saxDir, o.estimateOnly); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if c.Pick != nil && !o.noPick {
		provider, model, err := validateClassifier(filepath.Dir(o.config), o.classifierProvider, o.classifierModel)
		// Under -max-usd 0 no classifier runs, so only a provider/model mismatch is refused: an
		// unpriced or defaultless classifier still gets the free static report.
		if p, _ := llm.ProviderOf(model); err != nil && (o.maxUSD > 0 || o.estimateOnly || (p != "" && p != provider)) {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	return 0
}

// refuseForHarnesses is the refusals that depend on the harnesses chosen (exit 2): a pick study
// whose pick.modes lists search, on a harness without web search (the default's search runs plain
// there, and the pick step says so). It says up front when -max-usd 0 lets no agent run.
func refuseForHarnesses(c *Config, o options, stderr io.Writer) int {
	if o.staticOnly || o.reportOnly {
		return 0
	}
	if !o.noPick {
		// -harness's names were checked already (checkHarnesses): every refusal is the pick study's.
		if ps := c.HarnessRefusals(splitHarnesses(o.harness)); len(ps) > 0 {
			fmt.Fprintln(stderr, ps[0].Message+" (leave it out of -harness, or search out of pick.modes)")
			return 2
		}
	}
	if o.maxUSD == 0 && !o.estimateOnly {
		fmt.Fprintln(stderr, "sax-check: -max-usd 0: no agent will run; the static probe (free) runs")
	}
	return 0
}

// splitHarnesses is -harness's names, trimmed.
func splitHarnesses(v string) []string {
	var out []string
	for _, h := range strings.Split(v, ",") {
		out = append(out, strings.TrimSpace(h))
	}
	return out
}

// checkHarnesses refuses a -harness with an empty name ("a,,b") or one that isn't a harness sax
// runs: a flag error (2), not a gate that fails after the probe.
func checkHarnesses(v string) error {
	for _, h := range splitHarnesses(v) {
		if h == "" {
			return fmt.Errorf("a name is empty (%d names given)", len(splitHarnesses(v)))
		}
		if _, ok := harness.CLI(h); !ok {
			return fmt.Errorf("%s isn't an agent harness sax runs: %s", shownName(h), harness.AgentList())
		}
	}
	return nil
}

// harnessNameRE is what a misspelled harness name looks like: short, lower case.
var harnessNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)

// shownName is how a message names an unknown -harness entry: quoted when it reads as a misspelled
// harness name, else its length alone (it may be a key, pasted where a name belongs).
func shownName(h string) string {
	if harnessNameRE.MatchString(h) && !redact.KeyShapedRE.MatchString(h) {
		return strconv.Quote(h)
	}
	return fmt.Sprintf("an entry (%d characters, not shown)", len(h))
}

// staticProbe runs the static probe on vendor.json's public surfaces, and returns its client for
// the peers. It takes nothing from the mode: under -keyed too it holds no credential (probe.Request
// has no field for one, and neither Options nor Target carries one).
func staticProbe(ctx context.Context, c *Config, o options) (*probe.Report, *probe.Client) {
	// One client for the vendor and its peers: one request cap (300) over the whole probe.
	pc := probe.New(sandboxProbeOptions(probeOptions, os.Getenv, os.ReadFile))
	// The probe's own deadline: what's pending then is canceled and Not tested, and the report
	// is still written. ctx itself (Ctrl-C) is left as it is, so a deadline isn't an interruption.
	pctx, cancel := context.WithTimeout(ctx, probeTimeout(o.probeTimeout))
	defer cancel()
	return probe.Run(pctx, pc, c.target(selectedStandards(o.standards, c))), pc
}

// defaultProbeTimeout is -probe-timeout's default.
const defaultProbeTimeout = 120 * time.Second

// probeTimeout is d, or the default when unset (callers that don't parse flags).
func probeTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultProbeTimeout
	}
	return d
}

// probeOptions are the static probe's: the envelope's defaults (tests shorten its pacing).
var probeOptions = probe.Options{}

// sandboxProbeOptions is o for this environment: inside sax's own sandbox the probe goes through
// its proxy (probe.DetectSandboxProxy); elsewhere it connects directly, noting a proxy variable
// set (probe.ProxyVar) for the report. Options a test set (a proxy, loopback) are kept as they are.
func sandboxProbeOptions(o probe.Options, getenv func(string) string, readFile func(string) ([]byte, error)) probe.Options {
	if o.Proxy != nil || o.AllowLoopback {
		return o
	}
	if o.Proxy = probe.DetectSandboxProxy(getenv, readFile); o.Proxy == nil {
		o.ProxyEnv = probe.ProxyVar(getenv)
	}
	return o
}

// childExe is the program each step runs: this sax-check, as a child under sax.Main (tests
// replace it).
var childExe = os.Executable

// gateDocker runs env-precheck's toolchain script (tests replace it).
var gateDocker = dockerRun

// walkRuns reads every run under dir (none when there's no dir).
func walkRuns(dir string) ([]results.Run, error) {
	rs, err := results.Walk(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return rs, err
}

// startedRuns lists the folders of the runs that started under dir, committed or not
// (runfiles.LocalStartedRuns): none when there's no dir.
func startedRuns(dir string) ([]string, error) {
	ds, err := runfiles.LocalStartedRuns(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return ds, err
}

// spentOf is what runs spent, agents and judges. A run whose agent, judge or classifier had no
// price, or whose agent had a turn that didn't report its spend, is an error: what it spent is
// unknown (its spend is left at $0 in its files).
func spentOf(rs []results.Run) (float64, error) {
	total := 0.0
	for _, r := range rs {
		s, ok := results.SpendOf(r)
		switch {
		case !ok:
			continue
		case !s.Known() && r.Classification != nil:
			return 0, fmt.Errorf("%s: a model it used has no price, or a model call the proxy couldn't meter, so what it spent is unknown", r.Dir)
		case !s.Known():
			return 0, fmt.Errorf("%s: what it spent is unknown (a model without a price, a turn that didn't report its spend, or a model call the proxy couldn't meter)", r.Dir)
		}
		total += s.USD
	}
	return total, nil
}

// modelRE is a model name -model and -classifier-model take: no space, comma, "=" or ":" (a provider
// prefix the price table wouldn't find), and no leading "-" (a flag to the step it's passed to).
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@-]*$`)

// checkModels reads -model for harnesses (-harness, checked) and checks it and -classifier-model: a
// flag error (exit 2) for a bad name or one the harness can't use.
func checkModels(v, harnesses, classifierModel string) (map[string]string, error) {
	models, err := measure.PerHarness("model", v, splitHarnesses(harnesses))
	if err != nil {
		return nil, fmt.Errorf("-model: %w (without -harness, sax-check runs each of claude-code,codex,agy whose key is set)", err)
	}
	for h, m := range models {
		if !modelRE.MatchString(m) {
			return nil, fmt.Errorf("-model: %q isn't a model name", m)
		}
		if err := harness.CheckModel(h, m); err != nil {
			return nil, fmt.Errorf("-model: %w", err)
		}
	}
	if classifierModel != "" && (!modelRE.MatchString(classifierModel) || strings.Contains(classifierModel, "/")) {
		return nil, fmt.Errorf("-classifier-model: %q isn't a model name", classifierModel)
	}
	return models, nil
}

// gateProxy builds the proxy in dir as a run builds it (tests replace it).
var gateProxy = func(ctx context.Context, dir string) error {
	_, err := sandbox.BuildLinux(ctx, dir, "sax-proxy")
	return err
}

// writeTextFile writes report.txt (or with verbose, report-v.txt), owner-only, saying when it
// couldn't.
func writeTextFile(path string, rep *Report, verbose bool) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	werr := writeReport(f, rep, false, verbose)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("writing %s: %w", path, werr)
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// withoutGlobals is args with the global flags taken out (as takeGlobalFlags and takeFailOn take
// them), or args itself when they can't be.
func withoutGlobals(args []string) []string {
	_, rest, err := takeGlobalFlags(args)
	if err == nil {
		_, rest, err = takeFailOn(rest)
	}
	if err != nil {
		return args
	}
	return rest
}

// refuseEstimate refuses sax-check's runs for an estimate over its cap (exit 3), its record written
// (estimateRefusal).
func refuseEstimate(est, capUSD float64, planned bool, stderr io.Writer) int {
	said := fmt.Sprintf("refused: the estimate ($%.2f) is over -max-usd ($%.2f). Lower -n, run fewer tasks or harnesses, or pass -yes (each step stays capped at what's left of -max-usd).\n", est, capUSD)
	fmt.Fprint(stderr, said)
	measure.WriteRefusal(estimateRefusal(said, est, capUSD, planned))
	return 3
}

// capReached says (warn) that -max-usd was reached before a step, its record written.
func capReached(warn func(string), msg string, capUSD float64) {
	warn(msg)
	measure.WriteRefusal(capRefusal(msg, capUSD))
}

// estimateRefusal is the record of sax-check's own refusal of an estimate over its cap: the spend
// question (refusal.KindSpend: -yes answers it, or a cap of at least the estimate), its notice what
// sax-check printed; under a plan (planned) a hard cap no flag answers (refusal.KindCap).
func estimateRefusal(said string, est, capUSD float64, planned bool) refusal.Record {
	r := refusal.Record{Kind: refusal.KindSpend, Code: "R-APPROVAL", Notice: said, RequiredFlags: []string{"-yes", clicontract.CapFlag},
		Est: &refusal.Cost{Kind: "est", USD: &est}, CapUSD: &capUSD}
	if planned {
		r.Kind, r.Code, r.RequiredFlags = refusal.KindCap, "R-CAP", nil
	}
	return r
}

// capRefusal is the record of a hard cap's stop (refusal.KindCap), its notice what sax-check said.
func capRefusal(msg string, capUSD float64) refusal.Record {
	return refusal.Record{Kind: refusal.KindCap, Code: "R-CAP", Notice: msg, CapUSD: &capUSD}
}
