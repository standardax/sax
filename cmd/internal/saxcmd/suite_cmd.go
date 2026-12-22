package saxcmd

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/sandbox"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// suiteDefaultBudgetUSD is the default suite budget for sax-check suite when the forwarded
// command is run, fix or pick without -max-usd, matching sax-check's default cap.
const suiteDefaultBudgetUSD = 10

// testHelp prints the config suite's test command's help: true.
func testHelp(stdout io.Writer) bool {
	fmt.Fprintln(stdout, "usage: sax-check test [-config F] [-sax-dir dir]: the config's own tests and guard tests, offline")
	return true
}

// runSuiteCmd runs sax.Main in-process on the suite vendor.json describes:
//
//	sax-check suite -config vendor.json [-mode keyed] [-assert id] [-sax-dir dir] [-inventory file] -- <cmd> [args...]
func runSuiteCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var own suiteOwn
	fs := flag.NewFlagSet("sax-check suite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	own.register(fs)
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	configPath, mode, assertID, saxDir, inventory, statusOnly := own.config, own.mode, own.assert, own.saxDir, own.inventory, own.statusOnly
	subArgs := fs.Args()
	// The command's line, read once as its parse will, by the command's name (run, pick...): every
	// guard and cap below decides from it.
	var line cmdLine
	if len(subArgs) > 0 {
		line = parseCommand(subArgs[0], subArgs[1:])
		subArgs = append([]string{line.name}, subArgs[1:]...)
	}
	if mode == modeCases && len(subArgs) == 1 && subArgs[0] == "schema" {
		stdout.Write(saxconfig.Schema())
		return 0
	}
	// A command's help needs no config: the config suite's own commands print theirs with a config or without.
	if len(subArgs) > 0 && line.help && (casesHelp(line.name, stdout) || configPath == "" && subArgs[0] == "test" && testHelp(stdout)) {
		return 0
	}
	if configPath == "" && len(subArgs) > 0 && line.help { // its flags are the same for every suite
		return cli.Main([]string{subArgs[0], "-h"}, saxhook.Suite(&sax.Suite{}))
	}
	if configPath == "" || len(subArgs) == 0 {
		fmt.Fprintln(stderr, "usage: sax-check suite -config vendor.json [-mode keyed] [-assert id] [-sax-dir dir] [-inventory file] -- <sax command> [args...]")
		return 2
	}
	if !slices.Contains([]string{modeKeyed, modeKeyless, modeAccountless, modePick, modeCases}, mode) {
		fmt.Fprintf(stderr, "-mode: %q must be keyed, keyless, accountless, pick or cases\n", mode)
		return 2
	}
	if abs, err := filepath.Abs(configPath); err == nil {
		configPath = abs
	}
	if line.known && line.err != nil {
		return refuseUnparsed(line, stderr)
	}
	if code := suitePlanRefused(line, stderr); code != 0 {
		return code
	}
	if mode == modeCases {
		if assertID != "" || statusOnly {
			fmt.Fprintln(stderr, "-assert and -status-only go with -mode keyed or accountless: a config's cases decide by their own checks")
			return 2
		}
		return runCasesCmd(ctx, casesFlags{saxDir: saxDir, inventory: inventory}, configPath, line, stdout, stderr)
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	c.sayConfigWarnings(stderr)
	if c.guardsLeft != nil {
		fmt.Fprintln(stderr, c.guardsLeft)
		return 2
	}
	for _, w := range c.DropExpired(time.Now()) {
		fmt.Fprintln(stderr, "warning:", w)
	}
	cmdName, cfgDir := line.name, filepath.Dir(configPath)
	if code := suiteEcho(c, mode, cmdName, inventory, stderr); code != 0 {
		return code
	}
	if code := validateSuiteRequest(c, mode, assertID, cmdName, stderr); code != 0 {
		return code
	}
	assertID = defaultAssert(c, mode, assertID)
	if code := c.checkStatusOnly(mode, line, assertID, statusOnly, stderr); code != 0 {
		return code
	}
	plan, err := prepareSuiteCommand(c, mode, line, cfgDir, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// Before the prices and the live notice: a -sax-dir the run refuses is refused by its estimate
	// too, so a line that estimates cleanly doesn't fail when it runs.
	if err := plan.checkSaxDir(saxDir); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if code := suitePrices(line, stderr); code != 0 {
		return code
	}
	if mode == modeKeyed {
		// vendor.json's credential: every case uses it, so a live one runs only with -allow-live
		// and the notice's code.
		var code int
		if plan.cmdArgs, code = suiteLive(keyedSuite(c, configPath), line, true, stderr); code != 0 {
			return code
		}
	}
	suiteDir := plan.suiteDir
	if plan.needBuild {
		if err := checkBuildIgnored(cfgDir); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		// The module is where the proxy is built (sandbox.BuildFrom), never the suite's folder:
		// the suite stays vendor.json's folder, which its task and pick repos are relative to
		// and the runner reads them from, as a config suite's runs do (runCasesCmd).
		buildDir, err := buildModule(ctx, filepath.Join(cfgDir, "runs"), saxDir, cfgDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer sandbox.BuildFrom(buildDir)()
	} else {
		// No module: a build any other command starts (validate -live) happens in an empty
		// folder, where it fails, never in vendor.json's folder, as with a config suite.
		tmp, err := os.MkdirTemp("", "sax-check-build-")
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer os.RemoveAll(tmp)
		defer sandbox.BuildFrom(tmp)()
	}
	forwarded := plan.forwarded(suiteDir)
	if mode == modeKeyless {
		defer withStandInEnv(c.StandIn())()
	}
	s := saxhook.Suite(buildSuiteWithAssert(c, cfgDir, suiteDir, mode, assertID, plan.opts...))
	if mode == modeKeyed {
		s.Preflight = keyedSuitePreflight(c, stderr) // once per run or fix, before its first run
	}
	if s.ConfigID, err = configIdentity(configPath, c.expansion); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if cmdName == "fix" {
		s.FixNotes = append(s.FixNotes, c.fixNote(mode, assertID, fixTask(c, line)))
		s.FixStatusOnly = statusOnly
	}
	if cmdName == "manifest" && mode != modePick && !line.help && !machineManifest(line) {
		// The manifest shows each wording whole; this says which sentences are sax-check's own.
		printPrompts(stdout, promptsIn(c, []string{mode}), c)
		fmt.Fprintln(stdout)
	}
	return cli.Main(forwarded, s)
}

// machineManifest is whether manifest's line asks for JSON or a diff, whose output is read as it
// is.
func machineManifest(l cmdLine) bool {
	return l.on("json") || l.given("diff")
}

// statusOnlyNote is what fix on vendor.json's tasks says about how its runs are decided: by the
// deciding check (decide, defaultAssert's), never by the program's outcome, which tasks don't check.
func statusOnlyNote(decide string) string {
	const outcome = "; no outcome check decides, so a run whose program printed a wrong answer can pass"
	switch decide {
	case checkcatalog.APICallsSucceed:
		return "this fix compares HTTP statuses only: a run passes when it called the API and every endpoint's last call ended as the task expects (api-calls-succeed)" + outcome
	case checkcatalog.KeyedExecutionFriction:
		return "this fix compares keyed-execution-friction only: whether a run reached a 2xx call with no error before it, no repeated failing call and no re-sent write" + outcome
	case checkcatalog.Agent404s:
		return "this fix compares agent-404s only: whether a run reached the API and got no 404 or 410 on the vendor's hosts" + outcome
	}
	return "this fix compares " + decide + " only: what the agent's requests to the API sent" + outcome
}

// fixNote is what fix on vendor.json's tasks says about how its runs are decided in mode: by each
// task's outcome check where it has one and decide is task-outcome, the others by decide's check
// (statusOnlyNote). With the fixed task (fixTask), only it.
func (c *Config) fixNote(mode, decide string, only *Task) string {
	if decide != checkcatalog.TaskOutcome {
		return statusOnlyNote(decide)
	}
	var with, without []string
	for _, t := range c.Tasks {
		if !t.RunsIn(mode) || only != nil && t.ID != only.ID {
			continue
		}
		if t.HasOutcome() {
			with = append(with, "use/"+t.ID)
		} else {
			without = append(without, "use/"+t.ID)
		}
	}
	if len(with) == 0 { // a task without one decides by api-calls-succeed
		return statusOnlyNote(checkcatalog.APICallsSucceed)
	}
	note := "this fix compares outcome checks (what the delivered program printed or wrote) for " + strings.Join(with, ", ")
	if len(without) > 0 {
		note += "; " + strings.Join(without, ", ") + " have no outcome check, so it compares HTTP statuses only for them, and a run whose program printed a wrong answer can pass"
	}
	return note
}

// fixTask is the task fix's -case names (use/<id>), nil when it names none of c's (fix then says
// so itself).
func fixTask(c *Config, l cmdLine) *Task {
	id, ok, err := l.single("case")
	if !ok || err != nil {
		return nil
	}
	for i, t := range c.Tasks {
		if "use/"+t.ID == id {
			return &c.Tasks[i]
		}
	}
	return nil
}

// checkStatusOnly refuses -status-only where it means nothing (not fix, or a task its outcome
// check decides), and fix on a task its outcome check doesn't decide without it: a status-only
// comparison is the person's choice, said in fix.json and its report. fix without its -case (or
// with -h) is left to fix to answer.
func (c *Config) checkStatusOnly(mode string, l cmdLine, decide string, statusOnly bool, stderr io.Writer) int {
	if l.name != "fix" {
		if statusOnly {
			fmt.Fprintln(stderr, "-status-only goes with fix")
			return 2
		}
		return 0
	}
	t := fixTask(c, l)
	if t == nil || l.help {
		return 0
	}
	id := "use/" + t.ID
	switch decided := c.outcomeDecides(*t, mode, decide); {
	case decided && statusOnly:
		fmt.Fprintf(stderr, "-status-only: %s is decided by its outcome check (task-outcome); drop -status-only, or pass -assert api-calls-succeed -status-only to compare statuses instead\n", id)
		return 2
	case decided || statusOnly:
		return 0
	case t.HasOutcome():
		fmt.Fprintf(stderr, "fix on %s with -assert %s compares %s only, not the task's outcome check: drop -assert so task-outcome decides, or pass -status-only to compare it anyway\n", id, decide, decide)
	default:
		if decide == checkcatalog.TaskOutcome { // a task without one decides by api-calls-succeed
			decide = checkcatalog.APICallsSucceed
		}
		fmt.Fprintf(stderr, "fix on %s would compare %s only (%s): a run whose program prints a wrong answer can pass. Give the task an outcome check (docs/check/config.md#outcome-checks), or pass -status-only to compare it anyway\n",
			id, decide, statusWhat(decide))
	}
	return 2
}

// statusWhat is what decide compares, in a few words.
func statusWhat(decide string) string {
	switch decide {
	case checkcatalog.APICallsSucceed:
		return "HTTP statuses"
	case checkcatalog.KeyedExecutionFriction:
		return "retries and errors before the first success"
	case checkcatalog.Agent404s:
		return "404s on the vendor's hosts"
	}
	return "what the agent's requests sent"
}

type suitePlan struct {
	cmdName        string
	cmdArgs        []string
	opts           []sax.Option
	suiteDir       string
	injectSuiteDir bool
	injectKeyless  bool
	injectRunners  string // -runners from vendor.json's pick.runners ("" for none)
	needBuild      bool
	checkDir       bool // -sax-dir is checked: a command that builds the proxy when it runs, its estimate too
}

// checkSaxDir is the plan's -sax-dir check: none for a command that never builds the proxy.
func (p suitePlan) checkSaxDir(saxDir string) error {
	if !p.checkDir {
		return nil
	}
	return checkSaxDirFor(saxDir, !p.needBuild)
}

func (p suitePlan) forwarded(suiteDir string) []string {
	out := []string{p.cmdName}
	if p.injectSuiteDir {
		out = append(out, "-suite-dir", suiteDir)
	}
	if p.injectKeyless {
		out = append(out, "-keyless")
	}
	if p.injectRunners != "" {
		out = append(out, "-runners", p.injectRunners)
	}
	return append(out, p.cmdArgs...)
}

// prepareSuiteCommand validates forwarded flags (rejecting duplicates and mode contradictions),
// checks the frozen-cases rule for fix, and resolves the effective suite directory before any
// .build directory is created.
func prepareSuiteCommand(c *Config, mode string, l cmdLine, cfgDir string, stderr io.Writer) (suitePlan, error) {
	cmdName := l.name
	p := suitePlan{cmdName: cmdName, cmdArgs: l.args, suiteDir: cfgDir}
	opts, err := suiteBudgetOption(l)
	if err != nil {
		return p, err
	}
	p.opts = opts
	keylessVal, keylessSet, err := l.boolean("keyless")
	if err != nil {
		return p, err
	}
	switch {
	case mode == modeKeyless && cmdName == "run":
		if keylessSet && !keylessVal {
			return p, fmt.Errorf("-mode keyless cannot be combined with -keyless=false")
		}
		// Always, ahead of the command's own flags: no later -keyless can turn it off.
		p.injectKeyless = true
	case mode != modeKeyless && keylessSet && keylessVal:
		return p, fmt.Errorf("-keyless can only be used with -mode keyless")
	}
	baseVal, _, err := l.single("base")
	if err != nil {
		return p, err
	}
	if cmdName == "fix" {
		if err := checkFrozenVendor(c, cfgDir, baseVal, stderr); err != nil {
			return p, err
		}
	}
	if p.injectRunners, err = suiteRunners(c, mode, l); err != nil {
		return p, err
	}
	explicitDir, hasDir, err := l.single("suite-dir")
	if err != nil {
		return p, err
	}
	if hasDir && c.expansion != nil && !sameDir(cfgDir, explicitDir) {
		return p, errV2SuiteDir
	}
	if !takesSuiteDir(cmdName) {
		return p, nil
	}
	if hasDir {
		if abs, err := filepath.Abs(explicitDir); err == nil {
			p.suiteDir = abs
		} else {
			p.suiteDir = explicitDir
		}
		return p, v1ReposWithin(c, cfgDir, p.suiteDir)
	}
	p.injectSuiteDir = true
	// An estimate or the flags' help starts no sandbox: no build module, and no checkout needed;
	// an estimate still refuses a -sax-dir its run would refuse (checkDir).
	estimate, _, err := l.boolean("estimate-only") // its value: -estimate-only=false runs
	if err != nil {
		return p, err
	}
	p.needBuild = needsBuildModule(cmdName) && !estimate && !l.help
	p.checkDir = needsBuildModule(cmdName) && !l.help
	return p, nil
}

// suiteRunners is the -runners suite -mode pick passes the pick command from vendor.json's
// pick.runners, as harness=model pairs: "" without pick.runners, or when the command's own flags
// choose the harnesses or models (-harness, -model, -runners) or classify saved answers
// (-reclassify, as its value reads: -reclassify=false runs the configured runners).
func suiteRunners(c *Config, mode string, l cmdLine) (string, error) {
	if mode != modePick || l.name != "pick" || c.Pick == nil || c.Pick.Runners == nil || l.help {
		return "", nil
	}
	for _, f := range []string{"harness", "model", "runners"} {
		if _, has, err := l.single(f); err != nil || has {
			return "", err
		}
	}
	if re, _, err := l.boolean("reclassify"); err != nil || re {
		return "", err
	}
	var pairs []string
	for _, r := range c.Pick.Runners {
		pairs = append(pairs, r.Harness+"="+r.Model)
	}
	return strings.Join(pairs, ","), nil
}

// defaultAssert is the assertion that decides a sax-check suite run: -assert's, else task-outcome
// when a task of the mode has an outcome check, else api-calls-succeed (keyed, when the config's
// API is read, and accountless), else keyed's first.
func defaultAssert(c *Config, mode, assertID string) string {
	switch {
	case assertID != "":
		return assertID
	case mode == modeAccountless && c.anyOutcome(modeAccountless):
		return checkcatalog.TaskOutcome
	case mode == modeAccountless:
		return checkcatalog.APICallsSucceed
	case mode == modeKeyed:
		return c.keyedAssertIDs()[0]
	}
	return ""
}

func validateSuiteRequest(c *Config, mode, assertID, cmdName string, stderr io.Writer) int {
	if cmdName == "validate" {
		fmt.Fprintln(stderr, "sax-check suite: validate checks Go suite source; validate vendor.json with sax-check -config <file> -estimate-only")
		return 2
	}
	if mode == modeKeyless && cmdName == "fix" {
		fmt.Fprintln(stderr, "sax-check suite: -mode keyless cannot run fix (keyless runs cannot use replay or candidates; use -mode keyed)")
		return 2
	}
	if assertID != "" {
		if mode != modeKeyed {
			fmt.Fprintln(stderr, "-assert applies only with -mode keyed")
			return 2
		}
		valid := c.keyedAssertIDs()
		if !slices.Contains(valid, assertID) {
			fmt.Fprintf(stderr, "-assert: %q isn't a keyed assertion for this config (%s)\n", assertID, strings.Join(valid, ", "))
			return 2
		}
	}
	if mode == modePick {
		if c.Pick == nil {
			fmt.Fprintln(stderr, "-mode pick requires a pick section in vendor.json")
			return 2
		}
		return 0
	}
	return 0
}

func withStandInEnv(val string) func() {
	prev, had := os.LookupEnv(standInEnv)
	os.Setenv(standInEnv, val)
	return func() {
		if had {
			os.Setenv(standInEnv, prev)
		} else {
			os.Unsetenv(standInEnv)
		}
	}
}

func takesSuiteDir(cmd string) bool {
	return !slices.Contains([]string{"report", "mcp-auth", "-h", "-help", "--help", "help", "-version", "--version"}, cmd)
}

// needsBuildModule reports whether cmd starts sandboxes and therefore needs the generated
// runs/.build module (holding go.mod for the proxy build). Commands like pin, accept, list,
// manifest and judge use vendor.json's own folder so sax.lock updates persist beside vendor.json.
func needsBuildModule(cmd string) bool {
	return slices.Contains([]string{"run", "fix", "pick", "record"}, cmd)
}

// checkFrozenVendor enforces the frozen-cases rule on vendor.json's folder and every task Repo
// before sax fix runs, before runs/.build is written: sax's own check looks only at -suite-dir
// (vendor.json's folder), and only when the candidate changed too, while a task's repo may be a
// git repository of its own.
func checkFrozenVendor(c *Config, cfgDir, base string, stderr io.Writer) error {
	if base == "HEAD" {
		return fmt.Errorf("refused: -base HEAD hides every change and defeats the frozen-cases rule; commit vendor.json clean and pass that commit as -base")
	}
	dirs := []string{cfgDir}
	for _, t := range c.Tasks {
		if t.Repo == "" {
			continue
		}
		d := filepath.Clean(filepath.Join(cfgDir, t.Repo))
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	for _, d := range dirs {
		changes, inGit, err := measure.DirChanges(d, base)
		if err != nil {
			return err
		}
		if !inGit {
			fmt.Fprintf(stderr, "warning: the frozen-cases check was skipped: %s isn't in a git repository\n", d)
			continue
		}
		if len(changes) > 0 {
			return fmt.Errorf("refused: git shows changes in %s (%s); keep vendor.json in its own folder, commit it clean before running fix, and pass that commit as -base (never -base HEAD)", d, changes[0])
		}
	}
	return nil
}

// checkBuildIgnored refuses to put .build inside cfgDir/runs when cfgDir is in git and
// runs/.build/ isn't gitignored, so the generated build module never dirties the repository.
func checkBuildIgnored(cfgDir string) error {
	if err := exec.Command("git", "-C", cfgDir, "rev-parse", "--show-toplevel").Run(); err != nil {
		return nil // outside git
	}
	target := filepath.Join("runs", ".build") + string(filepath.Separator)
	if err := exec.Command("git", "-C", cfgDir, "check-ignore", "-q", target).Run(); err != nil {
		return fmt.Errorf("refused: %s isn't gitignored; add runs/ to .gitignore before running sax-check suite", filepath.Join(cfgDir, "runs", ".build"))
	}
	return nil
}

// suiteBudgetOption sets sax.Budget to suiteDefaultBudgetUSD for paid commands (run, fix, pick)
// when no -max-usd was passed, so those never run uncapped (judge takes no budget). A -max-usd given
// sets no Budget: it is forwarded, and the command caps the runs at it (cli.CostFlags.Capped) as a
// cap -max-usd set, so a spend refusal offers a higher --max-usd as an answer, not -yes alone (a
// Budget is a cap -max-usd doesn't raise). It is still checked here.
func suiteBudgetOption(l cmdLine) ([]sax.Option, error) {
	cmd := l.name
	raw, present, err := l.single("max-usd")
	if err != nil {
		return nil, err
	}
	if plan, planned, _ := l.single("plan"); !present && planned && plan != "" { // -plan= is no plan
		return nil, nil // the plan caps the command: what's left of it
	}
	if !present {
		if slices.Contains([]string{"run", "fix", "pick"}, cmd) {
			return []sax.Option{sax.Budget(suiteDefaultBudgetUSD)}, nil
		}
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 || math.IsInf(v, 1) || math.IsNaN(v) {
		return nil, fmt.Errorf("-max-usd %q: want 0 or a positive number of US dollars", raw)
	}
	return nil, nil // -max-usd caps the command itself (0: sax.Main refuses anything paid)
}

// suitePrices refuses, before the suite is built or a live-key notice stated, a run, fix or pick
// whose -prices the command itself would refuse (cli.CheckPrices: custom prices without the
// -confirm-prices of their notice). A table it can't read here is left to the command.
func suitePrices(l cmdLine, stderr io.Writer) int {
	if l.name != "run" && l.name != "fix" && l.name != "pick" {
		return 0
	}
	file, _, err := l.single("prices")
	if err == nil && file != "" {
		if _, serr := os.Stat(file); serr != nil {
			return 0
		}
	}
	confirm, _, cerr := l.single("confirm-prices")
	estimate, _, eerr := l.boolean("estimate-only")
	if err := errors.Join(err, cerr, eerr); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	var out bytes.Buffer
	if code, ok := cli.CheckPrices(file, confirm, estimate, &out); !ok {
		_, _ = stderr.Write(out.Bytes())
		return code
	}
	return 0
}

// suiteEcho runs the pick prompts' echo check for suite -mode pick -- pick: against -inventory,
// with a note for each prompt that shares wording with a page, or a note that it didn't run.
// -inventory with another mode, or a file that can't be read or declares another scope, is refused
// (exit 2); shared wording never is. A suite's -run-dir is its pick folder, so only -inventory names an inventory.
func suiteEcho(c *Config, mode, cmdName, inventory string, stderr io.Writer) int {
	if inventory != "" && (mode != modePick || cmdName != "pick") {
		fmt.Fprintln(stderr, "-inventory goes with -mode pick and the pick command")
		return 2
	}
	if mode != modePick || cmdName != "pick" || c.Pick == nil {
		return 0
	}
	if inventory == "" {
		fmt.Fprintln(stderr, "note: no -inventory: the pick prompts' echo check didn't run")
		return 0
	}
	inv, err := crawl.Read(inventory)
	if err != nil {
		fmt.Fprintf(stderr, "-inventory: %v\n", err)
		return 2
	}
	if inv.ContentHash != contentHash(c) {
		fmt.Fprintf(stderr, "-inventory: %s declares another scope than vendor.json's now (its content_hash differs): crawl again (sax config crawl)\n", inventory)
		return 2
	}
	if w := staleWarning(c, inv, inventory, time.Now()); w != "" {
		fmt.Fprintln(stderr, "warning:", w)
	}
	for _, n := range sharedNotes(echoCheck(c, inv, "")) {
		fmt.Fprintln(stderr, "note:", n)
	}
	return 0
}

// modeCases is sax-check suite's mode for a config suite: vendor.json's own cases, checks and
// steps, loaded by package saxconfig (docs/check/config-suites.md).
const modeCases = "cases"

// casesFlags are sax-check suite's own flags that cases mode uses.
type casesFlags struct {
	saxDir    string // a sax checkout, for a checkout's build to build its proxy from
	inventory string // a crawl's inventory.json, for the pick prompts' echo check
}

// runCasesCmd runs a sax command on the config suite at configPath, or one of the config's own:
// test (its tests and guard tests), plan (each case's setup, verify and cleanup steps in words), samples
// (import a recorded run), outcomes (a run folder's case outcomes and their judges' calibration)
// and schema (the JSON Schema). It loads no hook: sax-check runs no suite
// code.
func runCasesCmd(ctx context.Context, f casesFlags, configPath string, l cmdLine, stdout, stderr io.Writer) int {
	if l.name == "schema" {
		stdout.Write(saxconfig.Schema())
		return 0
	}
	c, err := saxconfig.Open(configPath, nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	for _, w := range c.Warnings {
		fmt.Fprintf(stderr, "warning: %s: %s\n", w.Path, w.Message)
	}
	switch l.name {
	case "test":
		return runConfigTests(c, stdout)
	case "samples":
		return runSamplesCmd(c, l.args, stdout, stderr)
	case "outcomes":
		return runOutcomesCmd(l.args, stdout, stderr)
	case "plan":
		ids := slices.Sorted(maps.Keys(c.Steps))
		for _, id := range ids {
			fmt.Fprintln(stdout, id)
			for _, s := range c.Steps[id] {
				fmt.Fprintln(stdout, "  "+s)
			}
		}
		if len(ids) == 0 {
			fmt.Fprintln(stdout, "no setup, verify or cleanup steps")
		}
		return 0
	}
	if l.known && l.err != nil {
		return refuseUnparsed(l, stderr)
	}
	if code := casesCheckSaxDir(f.saxDir, l, stderr); code != 0 {
		return code
	}
	rf, rcode := recordGate(c, l, stdout, stderr)
	if rcode != 0 {
		return max(rcode, 0) // -1: help printed
	}
	cmdName := l.name
	cfgDir := filepath.Dir(configPath)
	help := l.help
	l, requireSamples, live, code := casesValidateFlags(l, stderr)
	if code != 0 {
		return code
	}
	if f.inventory != "" && cmdName != "pick" {
		fmt.Fprintln(stderr, "-inventory goes with the pick command")
		return 2
	}
	if cmdName == "pick" && !help {
		if code := casesEcho(c, f.inventory, stderr); code != 0 {
			return code
		}
	}
	if cmdName == "fix" {
		base, _, err := l.single("base")
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if base == "HEAD" || base != "" && sameCommit(cfgDir, base, "HEAD") {
			fmt.Fprintln(stderr, "refused: a -base that is HEAD's commit hides every change and defeats the frozen-cases rule; commit vendor.json clean and pass an earlier commit as -base")
			return 2
		}
	}
	fwd, err := casesForward(c, l, cfgDir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fwd = append(fwd, configParallel(c, l)...)
	if err := capCases(c, l); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// A case with a live credential runs only with -allow-live and the notice's code; without
	// -allow-live, sax.Main refuses those cases and runs the others.
	cmdArgs, liveCode := suiteLive(c.Suite, l, false, stderr)
	if liveCode != 0 {
		return liveCode
	}
	// A command that starts sandboxes needs the proxy: a build carrying it needs nothing more; a
	// checkout's build builds it from a module in a folder of its own, since vendor.json's folder
	// is no Go module and stays the suite's folder (its references, grading, repos and sax.lock).
	// Every build happens away from vendor.json's folder, which a config's author controls (a
	// go.mod or go.work there would choose what the proxy is built from): in a module of sax's
	// own when the command starts sandboxes, else in an empty folder, where a build fails.
	tmp, err := os.MkdirTemp("", "sax-check-build-")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer os.RemoveAll(tmp)
	buildDir := tmp
	if (needsBuildModule(cmdName) || live) && !l.on("estimate-only") && !help {
		// -sax-dir was checked before the approval (casesCheckSaxDir).
		if buildDir, err = buildModule(ctx, tmp, f.saxDir, cfgDir); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	defer sandbox.BuildFrom(buildDir)()
	unsampled := 0
	if cmdName == "validate" && !help && !live {
		// The config's test records prove its checks only when their tests pass.
		results := c.RunTests()
		c.ProveWithPassingTests(results)
		// What a run needs beside vendor.json (a grading folder, its files) fails validate, not
		// loading: test, manifest and plan work before the files exist.
		printFileFindings(stdout, c.Findings)
		unsampled = printSamples(stdout, c.Samples(results), c.Expansion != nil)
		printGenerated(stdout, c, results)
	}
	cs := saxhook.Suite(c.Suite)
	cs.Preflight = casesPreflight(cs, cfgDir, saxhook.ConfigPreflight(c), stderr) // once per run or fix, before its first run
	if cs.ConfigID, err = configIdentity(configPath, c.Expansion); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if rf != nil {
		return runRecord(ctx, c, cs, cfgDir, rf, stdout, stderr)
	}
	done, ok := quickMark(l, stderr)
	if !ok {
		return 1
	}
	defer done()
	code = cli.Main(append(fwd, cmdArgs...), cs)
	afterManifest(c, l, cmdName == "manifest" && !help && code == 0, stdout)
	if cmdName == "validate" && !help && !live && len(c.Findings) > 0 {
		fmt.Fprintf(stdout, "%d findings in the files beside vendor.json (listed first)\n", len(c.Findings))
		if code == 0 {
			return 1
		}
	}
	if requireSamples && unsampled > 0 {
		sayUnsampled(stdout, unsampled)
		if code == 0 {
			return 1
		}
	}
	return code
}

// printFileFindings prints validate's findings in the files beside vendor.json, one a line (the
// new forms' output reads them from config check's diagnostics, V-FOLDER).
func printFileFindings(stdout io.Writer, fs saxconfig.Problems) {
	for _, f := range fs {
		fmt.Fprintf(stdout, "%s: %s\n", f.Path, f.Message)
	}
}

// sayUnsampled is -require-samples' refusal: its line, and the same as an error finding for the
// new forms' output.
func sayUnsampled(stdout io.Writer, unsampled int) {
	msg := fmt.Sprintf("-require-samples: %d cases have no recorded sample", unsampled)
	fmt.Fprintln(stdout, msg)
	measure.WriteRecord(outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: "error", Message: msg}})
}

// casesCheckSaxDir refuses, before the approval and the live notice, the -sax-dir of a config
// suite's command that builds the proxy (record, run, fix, pick, validate -live) as its run would
// refuse it, an estimate's too (checkSaxDirGiven): a line that estimates cleanly or passes the
// approval doesn't fail on the flag afterwards. 0 to go on.
func casesCheckSaxDir(saxDir string, l cmdLine, stderr io.Writer) int {
	if l.help {
		return 0
	}
	live, _, _ := l.boolean("live") // a malformed -live is refused later, as before
	if !needsBuildModule(l.name) && !(l.name == "validate" && live) {
		return 0
	}
	if err := checkSaxDirFor(saxDir, l.on("estimate-only")); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

// casesValidateFlags takes validate's -require-samples (sax-check's own: the command never sees
// it) out of l, and reads -live: validate -live with -require-samples is refused (exit 2).
func casesValidateFlags(l cmdLine, stderr io.Writer) (cmdLine, bool, bool, int) {
	requireSamples, _, err := l.boolean("require-samples")
	if err != nil {
		fmt.Fprintln(stderr, "-require-samples goes with validate, once")
		return l, false, false, 2
	}
	l = parseCommand(l.name, l.without("require-samples"))
	live, _, err := l.boolean("live")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return l, false, false, 2
	}
	live = live && l.name == "validate"
	if requireSamples && live {
		fmt.Fprintln(stderr, "-require-samples checks the recorded samples offline: run it apart from validate -live")
		return l, false, false, 2
	}
	return l, requireSamples, live, 0
}

// casesForward is the command and the -suite-dir a config suite's command gets: its folder, unless
// the command was given one; a v2 config refuses any but its own folder (its files, repo and
// setup_files, were confined to it when it loaded: a run must read them from there).
func casesForward(c *saxconfig.Config, l cmdLine, cfgDir string) ([]string, error) {
	cmdName := l.name
	dir, has, err := l.single("suite-dir")
	switch {
	case err != nil:
		return nil, err
	case takesSuiteDir(cmdName) && !has:
		return []string{cmdName, "-suite-dir", cfgDir}, nil
	case has && c.Expansion != nil && !sameDir(cfgDir, dir):
		return nil, errV2SuiteDir
	}
	return []string{cmdName}, nil
}

// configParallel is the -parallel a config's limits.parallel gives run when the command
// gives none (an explicit -parallel stands as given), and for fix, -serial-pairs when it's 1 (a
// pair's two runs would be two at once); nothing otherwise.
func configParallel(c *saxconfig.Config, l cmdLine) []string {
	if c.Vendor == nil || c.Vendor.Limits == nil || c.Vendor.Limits.Parallel <= 0 {
		return nil
	}
	if l.name == "fix" {
		if c.Vendor.Limits.Parallel == 1 && !l.given("serial-pairs") {
			return []string{"-serial-pairs"}
		}
		return nil
	}
	if l.name != "run" {
		return nil
	}
	if l.given("parallel") {
		return nil
	}
	return []string{"-parallel", strconv.Itoa(c.Vendor.Limits.Parallel)}
}

// v1ReposWithin refuses, before anything runs, a vendor.json run whose explicit -suite-dir doesn't
// hold a task's or the pick study's starting repo (each beside vendor.json): the runner copies a
// repo only from inside the suite's folder, so such a run would end incomplete at its first copy.
// v1 keeps -suite-dir's meaning otherwise: a folder that holds vendor.json's folder works.
func v1ReposWithin(c *Config, cfgDir, suiteDir string) error {
	if c == nil || c.expansion != nil || sameDir(cfgDir, suiteDir) {
		return nil
	}
	var repos []string
	for _, t := range c.Tasks {
		if t.Repo != "" {
			repos = append(repos, t.Repo)
		}
	}
	if c.Pick != nil && c.Pick.Repo != "" {
		repos = append(repos, c.Pick.Repo)
	}
	for _, r := range repos {
		rel := relToSuite(filepath.Join(cfgDir, r), suiteDir)
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("-suite-dir: the starting repo %q (beside the config) isn't inside %s, and a run copies a repo only from inside its suite's folder: leave -suite-dir out, or give the config's folder or one that holds it", r, suiteDir)
		}
	}
	return nil
}

// errV2SuiteDir refuses a v2 config's -suite-dir that isn't its own folder: its expansion's
// digest covers the files, repos and setup_files in that folder, and a run reads them (and
// sax.lock) from its -suite-dir.
var errV2SuiteDir = errors.New("-suite-dir: a v2 config's runs read its files from its own folder: leave -suite-dir out (or give that folder)")

// sameDir reports whether dir is base itself (both made absolute, links followed; a dir that
// doesn't exist isn't): a folder inside base isn't.
func sameDir(base, dir string) bool {
	b, err1 := filepath.Abs(base)
	d, err2 := filepath.Abs(dir)
	if err1 != nil || err2 != nil {
		return false
	}
	// Both sides alike: a base whose links can't be followed (it doesn't exist) is no folder dir
	// can be, as a dir that doesn't exist isn't.
	rb, errb := filepath.EvalSymlinks(b)
	rd, errd := filepath.EvalSymlinks(d)
	if errb != nil || errd != nil {
		return false
	}
	return rb == rd
}

// runConfigTests runs a config's tests and guard tests, a line each: exit 1 when one fails.
func runConfigTests(c *saxconfig.Config, stdout io.Writer) int {
	failed := 0
	results := append(c.RunTests(), c.RunGuardTests()...)
	for _, r := range results {
		mark := "ok  "
		if len(r.Failures) > 0 {
			mark = "FAIL"
			failed++
		}
		fmt.Fprintf(stdout, "%s %s (%s)\n", mark, r.Name, r.Path)
		for _, f := range r.Failures {
			fmt.Fprintf(stdout, "     %s\n", f)
		}
	}
	fmt.Fprintf(stdout, "%d tests, %d failed\n", len(results), failed)
	if failed > 0 {
		return 1
	}
	return 0
}

// casesEcho runs the pick prompts' echo check over every pick study of a config suite, against
// -inventory, as -mode pick does for sax-check's pick (suiteEcho): a note when there's none.
func casesEcho(c *saxconfig.Config, inventory string, stderr io.Writer) int {
	vc := &Config{Config: *c.Vendor}
	vc.Pick = &checkconfig.Pick{}
	for _, st := range saxhook.Suite(c.Suite).Picks {
		for _, p := range st.Prompts {
			vc.Pick.Prompts = append(vc.Pick.Prompts, checkconfig.PromptID{ID: st.ID + "/" + p.ID, Text: p.Text})
		}
	}
	if len(vc.Pick.Prompts) == 0 {
		return 0
	}
	return suiteEcho(vc, modePick, "pick", inventory, stderr)
}

// capCases caps a paid command on a config suite as sax-check's other suite modes do: with no
// -max-usd, at the lower of the config's budget and sax-check's default (suiteBudgetOption); a
// -max-usd caps it itself, under the config's own budget when that is lower.
func capCases(c *saxconfig.Config, l cmdLine) error {
	opts, err := suiteBudgetOption(l)
	if err != nil || len(opts) == 0 {
		return err
	}
	// The config's own budget can only lower the cap -max-usd or the default sets.
	own := saxhook.Suite(c.Suite).Budget
	probe := sax.NewSuite(sax.Product{}, opts...)
	if limit := saxhook.Suite(probe).Budget; own == 0 || own > limit {
		for _, o := range opts {
			o(c.Suite)
		}
	}
	return nil
}

// sameCommit is whether two revisions name one commit in dir's repository (false outside git or
// when either doesn't resolve).
func sameCommit(dir, a, b string) bool {
	rev := func(r string) string {
		out, err := exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", r+"^{commit}").Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	x, y := rev(a), rev(b)
	return x != "" && x == y
}

// passExpect is the expect a test of a good recorded run writes: a version-2 suite (every v2
// config) expects its settled state, a v1 one that it passed.
func passExpect(v2 bool) string {
	if v2 {
		return `"expect": {"state": "pass"}`
	}
	return `"expect": {"passed": true}`
}

// printSamples says, per case, whether a recorded run grounds it (saxconfig.Config.Samples), and
// how to get one; it returns how many cases have none. v2 says the config is a v2 one.
func printSamples(w io.Writer, byCase map[string]int, v2 bool) int {
	none := 0
	for _, id := range slices.Sorted(maps.Keys(byCase)) {
		switch n := byCase[id]; n {
		case 0:
			none++
			measure.WriteRecord(outrec.Record{Kind: outrec.KindFinding, Item: &outrec.Item{State: "warning", Where: id,
				Message: "no recorded sample: its checks have met only hand-written records"}})
			fmt.Fprintf(w, "%s: no recorded sample: its checks have met only hand-written records. Record a good run "+
				"(validate -live -case %s -run-dir runs/ref), import it (samples import runs/ref/<case>/record.json -o "+
				"samples/<case>.json) and add a test with that record_file and %s\n", id, id, passExpect(v2))
		case 1:
			fmt.Fprintf(w, "%s: 1 recorded sample\n", id)
		default:
			fmt.Fprintf(w, "%s: %d recorded samples\n", id, n)
		}
	}
	return none
}

// runSamplesCmd is `samples import <record.json> [-credential recorded=config]... [-o file]`: a
// recorded run (validate -live's record.json for a case's reference scripts) as a test record for
// record_file, scrubbed (saxconfig.ImportRecord). It writes to -o, or prints.
func runSamplesCmd(c *saxconfig.Config, args []string, stdout, stderr io.Writer) int {
	usage := "usage: sax-check suite -mode cases -config vendor.json -- samples import <record.json> [-credential recorded=config]... [-redact regexp]... [-o samples/case.json]"
	if len(args) < 2 || args[0] != "import" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	recPath, rest := args[1], args[2:]
	rename := map[string]string{}
	var redact []string
	out := ""
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "-credential", "-o", "-redact":
			if i+1 >= len(rest) {
				fmt.Fprintln(stderr, usage)
				return 2
			}
			if rest[i] == "-o" {
				out = rest[i+1]
			} else if rest[i] == "-redact" {
				redact = append(redact, rest[i+1])
			} else {
				from, to, ok := strings.Cut(rest[i+1], "=")
				if !ok || from == "" || to == "" {
					fmt.Fprintln(stderr, "-credential: want recorded=config (a credential's name in the record, then in vendor.json)")
					return 2
				}
				rename[from] = to
			}
			i++
		default:
			fmt.Fprintln(stderr, usage)
			return 2
		}
	}
	b, err := os.ReadFile(recPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// The run's folder holds its workspace snapshots, beside record.json.
	res, err := saxconfig.ImportRecord(b, c, saxconfig.ImportOptions{Rename: rename, RunDir: filepath.Dir(recPath), Redact: redact})
	if err != nil {
		fmt.Fprintln(stderr, recPath+": "+err.Error())
		return 1
	}
	if out == "" {
		stdout.Write(res)
		return 0
	}
	// Samples go inside the config's folder, written through a root there, so no symlink in it
	// sends the file elsewhere.
	rel := out
	if filepath.IsAbs(out) {
		var err error
		if rel, err = filepath.Rel(filepath.Dir(c.Path), out); err != nil {
			rel = ".."
		}
	}
	rel = filepath.Clean(rel)
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		fmt.Fprintf(stderr, "-o %s: a path inside the config's folder (samples/case.json)\n", out)
		return 2
	}
	root, err := os.OpenRoot(filepath.Dir(c.Path))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	perm := os.FileMode(0o644)
	if fi, err := root.Lstat(rel); err == nil {
		perm &= fi.Mode().Perm() | 0o600 // no more readable than the sample it replaces
		if !fi.Mode().IsRegular() {
			fmt.Fprintf(stderr, "-o %s: not a regular file (a symlink is refused)\n", out)
			return 2
		}
		if configFileAt(c, root, fi) {
			fmt.Fprintf(stderr, "-o %s: one of the config's own files (the config or an include): name a sample file\n", out)
			return 2
		}
	}
	if err := stageInto(root, rel, res, perm); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s: add a test with \"record_file\": %q and %s\n", out, out, passExpect(c.Expansion != nil))
	return 0
}

// configFileAt reports whether fi, a file in the config's folder (root), is one of the config's
// own files, by identity (a hard link under another name too): the config, or a v2 config's
// include.
func configFileAt(c *saxconfig.Config, root *os.Root, fi os.FileInfo) bool {
	if own, err := os.Stat(c.Path); err == nil && os.SameFile(own, fi) {
		return true
	}
	if c.Expansion == nil || c.Expansion.Source == nil {
		return false
	}
	for _, f := range c.Expansion.Source.Files {
		if own, err := root.Stat(filepath.FromSlash(f.Name)); err == nil && os.SameFile(own, fi) {
			return true
		}
	}
	return false
}

// stageInto writes b as the file rel inside root: to a new file of a random name beside it
// first (synced and closed), then renamed over rel, so a file already there is replaced, never
// written through (another hard link to it keeps what it held).
func stageInto(root *os.Root, rel string, b []byte, perm os.FileMode) error {
	tmp := filepath.Join(filepath.Dir(rel), "."+filepath.Base(rel)+".sax-sample-"+randomTag())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	serr := f.Sync()
	if err := errors.Join(werr, serr, f.Close()); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, rel); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

// suitePlanRefused refuses, before anything else runs or prints a live-key notice, a sax command
// given -plan with -allow-live: a live key is never under a plan.
func suitePlanRefused(l cmdLine, stderr io.Writer) int {
	if l.given("plan") && l.on("allow-live") {
		fmt.Fprintln(stderr, "refused: -allow-live under a plan: a live key is the person's to allow for each command, with its own cap, outside a plan")
		return 2
	}
	return 0
}
