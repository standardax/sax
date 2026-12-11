package main

import (
	"context"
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

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/crawl"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/saxconfig"
)

// suiteDefaultBudgetUSD is the default suite budget for sax-check suite when the forwarded
// command is run, fix or pick without -max-usd, matching sax-check's default cap.
const suiteDefaultBudgetUSD = 10

// runSuiteCmd runs sax.Main in-process on the suite vendor.json describes:
//
//	sax-check suite -config vendor.json [-mode keyed] [-assert id] [-sax-dir dir] [-inventory file] -- <cmd> [args...]
func runSuiteCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var configPath, mode, assertID, saxDir, inventory string
	fs := flag.NewFlagSet("sax-check suite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&configPath, "config", "", "vendor.json (docs/check/config.md)")
	fs.StringVar(&mode, "mode", modeKeyed, "suite mode: keyed (default), keyless, accountless or pick; cases runs vendor.json's own cases (docs/check/config-suites.md)")
	fs.StringVar(&assertID, "assert", "", "with -mode keyed, the assertion that decides pass/fail (default api-calls-succeed); others advise")
	fs.StringVar(&saxDir, "sax-dir", "", "a sax checkout's module folder, for a sax-check built from it")
	fs.StringVar(&inventory, "inventory", "", "with -mode pick, an inventory.json (sax-check crawl's) to check the pick prompts against: none of them may lift six words in a row of the vendor's pages")
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	subArgs := fs.Args()
	if mode == modeCases && len(subArgs) == 1 && subArgs[0] == "schema" {
		stdout.Write(saxconfig.Schema())
		return 0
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
	if mode == modeCases {
		return runCasesCmd(configPath, subArgs, stdout, stderr)
	}
	c, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	for _, w := range c.DropExpired(time.Now()) {
		fmt.Fprintln(stderr, "warning:", w)
	}
	cmdName, cmdArgs, cfgDir := subArgs[0], subArgs[1:], filepath.Dir(configPath)
	if code := suiteEcho(c, mode, cmdName, inventory, stderr); code != 0 {
		return code
	}
	if code := validateSuiteRequest(c, mode, assertID, cmdName, stderr); code != 0 {
		return code
	}
	assertID = defaultAssert(c, mode, assertID)
	plan, err := prepareSuiteCommand(c, mode, cmdName, cmdArgs, cfgDir, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	suiteDir := plan.suiteDir
	if plan.needBuild {
		if err := checkSaxDir(saxDir); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if err := checkBuildIgnored(cfgDir); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		suiteDir, err = buildModule(ctx, filepath.Join(cfgDir, "runs"), saxDir, cfgDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	forwarded := plan.forwarded(suiteDir)
	if mode == modeKeyless {
		defer withStandInEnv(c.StandIn())()
	}
	return cli.Main(forwarded, saxhook.Suite(buildSuiteWithAssert(c, cfgDir, suiteDir, mode, assertID, plan.opts...)))
}

type suitePlan struct {
	cmdName        string
	cmdArgs        []string
	opts           []sax.Option
	suiteDir       string
	injectSuiteDir bool
	injectKeyless  bool
	needBuild      bool
}

func (p suitePlan) forwarded(suiteDir string) []string {
	out := []string{p.cmdName}
	if p.injectSuiteDir {
		out = append(out, "-suite-dir", suiteDir)
	}
	if p.injectKeyless {
		out = append(out, "-keyless")
	}
	return append(out, p.cmdArgs...)
}

// prepareSuiteCommand validates forwarded flags (rejecting duplicates and mode contradictions),
// checks the frozen-cases rule for fix, and resolves the effective suite directory before any
// .build directory is created.
func prepareSuiteCommand(c *Config, mode, cmdName string, cmdArgs []string, cfgDir string, stderr io.Writer) (suitePlan, error) {
	p := suitePlan{cmdName: cmdName, cmdArgs: cmdArgs, suiteDir: cfgDir}
	opts, err := suiteBudgetOption(cmdName, cmdArgs)
	if err != nil {
		return p, err
	}
	p.opts = opts
	keylessVal, keylessSet, err := singleBoolFlag(cmdArgs, "keyless")
	if err != nil {
		return p, err
	}
	switch {
	case mode == modeKeyless && cmdName == "run":
		if keylessSet && !keylessVal {
			return p, fmt.Errorf("-mode keyless cannot be combined with -keyless=false")
		}
		if !keylessSet {
			p.injectKeyless = true
		}
	case mode != modeKeyless && keylessSet && keylessVal:
		return p, fmt.Errorf("-keyless can only be used with -mode keyless")
	}
	baseVal, _, err := singleFlagValue(cmdArgs, "base")
	if err != nil {
		return p, err
	}
	if cmdName == "fix" {
		if err := checkFrozenVendor(c, cfgDir, baseVal, stderr); err != nil {
			return p, err
		}
	}
	explicitDir, hasDir, err := singleFlagValue(cmdArgs, "suite-dir")
	if err != nil {
		return p, err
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
		return p, nil
	}
	p.injectSuiteDir = true
	// An estimate or the flags' help starts no sandbox: no build module, no -sax-dir.
	_, estimate, err := singleBoolFlag(cmdArgs, "estimate-only")
	if err != nil {
		return p, err
	}
	p.needBuild = needsBuildModule(cmdName) && !estimate && !helpAsked(cmdArgs)
	return p, nil
}

// helpAsked is whether args ask the forwarded command for its flags' help.
func helpAsked(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if slices.Contains([]string{"-h", "-help", "--help", "--h"}, a) {
			return true
		}
	}
	return false
}

// defaultAssert is the assertion that decides a sax-check suite run: -assert's, else
// api-calls-succeed (keyed, when the config's API is read, and accountless), else keyed's first.
func defaultAssert(c *Config, mode, assertID string) string {
	switch {
	case assertID != "":
		return assertID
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
	return !slices.Contains([]string{"report", "mcp-auth", "-h", "-help", "--help", "help"}, cmd)
}

// needsBuildModule reports whether cmd starts sandboxes and therefore needs the generated
// runs/.build module (holding go.mod for the proxy build). Commands like pin, accept, list,
// manifest and judge use vendor.json's own folder so sax.lock updates persist beside vendor.json.
func needsBuildModule(cmd string) bool {
	return slices.Contains([]string{"run", "fix", "pick"}, cmd)
}

// checkFrozenVendor enforces the frozen-cases rule on vendor.json's folder and every task Repo
// before sax fix runs: because sax's own check looks at -suite-dir (.build), which is gitignored,
// vendor.json changes would otherwise go unchecked.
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

// suiteBudgetOption sets sax.Budget from -max-usd (if positive), or suiteDefaultBudgetUSD for paid
// commands (run, fix, pick) when no -max-usd was passed, so those never run uncapped (judge takes no
// budget).
func suiteBudgetOption(cmd string, args []string) ([]sax.Option, error) {
	raw, present, err := singleFlagValue(args, "max-usd")
	if err != nil {
		return nil, err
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
	if v == 0 {
		return nil, nil // let sax.Main refuse -max-usd 0 itself
	}
	return []sax.Option{sax.Budget(v)}, nil
}

// singleFlagValue scans args before "--" for -name v, --name v, -name=v or --name=v and rejects
// missing values or duplicate occurrences so wrapper checks and cli.Main always see the same value.
func singleFlagValue(args []string, name string) (string, bool, error) {
	var val string
	found := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		switch {
		case a == "-"+name || a == "--"+name:
			if i+1 >= len(args) {
				return "", false, fmt.Errorf("-%s needs a value", name)
			}
			if found {
				return "", false, fmt.Errorf("-%s specified more than once", name)
			}
			val = args[i+1]
			found = true
			i++
		case strings.HasPrefix(a, "-"+name+"="):
			if found {
				return "", false, fmt.Errorf("-%s specified more than once", name)
			}
			val = strings.TrimPrefix(a, "-"+name+"=")
			found = true
		case strings.HasPrefix(a, "--"+name+"="):
			if found {
				return "", false, fmt.Errorf("-%s specified more than once", name)
			}
			val = strings.TrimPrefix(a, "--"+name+"=")
			found = true
		}
	}
	return val, found, nil
}

// singleBoolFlag scans args before "--" for a boolean flag (-name, --name, -name=v, --name=v) and
// rejects invalid values or duplicate occurrences.
func singleBoolFlag(args []string, name string) (bool, bool, error) {
	var val bool
	found := false
	for _, a := range args {
		if a == "--" {
			break
		}
		var raw string
		matched := false
		switch {
		case a == "-"+name || a == "--"+name:
			raw = "true"
			matched = true
		case strings.HasPrefix(a, "-"+name+"="):
			raw = strings.TrimPrefix(a, "-"+name+"=")
			matched = true
		case strings.HasPrefix(a, "--"+name+"="):
			raw = strings.TrimPrefix(a, "--"+name+"=")
			matched = true
		}
		if !matched {
			continue
		}
		if found {
			return false, false, fmt.Errorf("-%s specified more than once", name)
		}
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return false, false, fmt.Errorf("-%s %q: want true or false", name, raw)
		}
		val, found = b, true
	}
	return val, found, nil
}

// suiteEcho runs the pick prompts' echo check for suite -mode pick -- pick: against -inventory, or
// a note that it didn't run. -inventory with another mode, or a file that can't be read, is refused
// (exit 2). A suite's -run-dir is its pick folder, so only -inventory names an inventory.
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
		fmt.Fprintf(stderr, "-inventory: %s declares another scope than vendor.json's now (its content_hash differs): crawl again (sax-check crawl)\n", inventory)
		return 2
	}
	if w := staleWarning(c, inv, inventory, time.Now()); w != "" {
		fmt.Fprintln(stderr, "warning:", w)
	}
	if _, err := echoCheck(c, inv, ""); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

// modeCases is sax-check suite's mode for a config suite: vendor.json's own cases, checks and
// steps, loaded by package saxconfig (docs/check/config-suites.md).
const modeCases = "cases"

// runCasesCmd runs a sax command on the config suite at configPath, or one of the config's own:
// test (its tests and guard tests), plan (each case's setup and cleanup steps in words) and
// schema (the JSON Schema). It loads no hook: sax-check runs no suite code.
func runCasesCmd(configPath string, args []string, stdout, stderr io.Writer) int {
	if args[0] == "schema" {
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
	switch args[0] {
	case "test":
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
	case "samples":
		return runSamplesCmd(c, args[1:], stdout, stderr)
	case "plan":
		ids := slices.Sorted(maps.Keys(c.Steps))
		for _, id := range ids {
			fmt.Fprintln(stdout, id)
			for _, s := range c.Steps[id] {
				fmt.Fprintln(stdout, "  "+s)
			}
		}
		if len(ids) == 0 {
			fmt.Fprintln(stdout, "no setup or cleanup steps")
		}
		return 0
	}
	fwd := []string{args[0]}
	if !slices.ContainsFunc(args[1:], func(a string) bool { return a == "-suite-dir" || strings.HasPrefix(a, "-suite-dir=") }) {
		fwd = append(fwd, "-suite-dir", filepath.Dir(configPath))
	}
	if args[0] == "validate" {
		// The config's test records prove its checks only when their tests pass.
		c.ProveWithPassingTests(c.RunTests())
		// What a run needs beside vendor.json (a grading folder, its files) fails validate, not
		// loading: test, manifest and plan work before the files exist.
		for _, f := range c.Findings {
			fmt.Fprintf(stdout, "%s: %s\n", f.Path, f.Message)
		}
	}
	code := cli.Main(append(fwd, args[1:]...), saxhook.Suite(c.Suite))
	if args[0] == "validate" && len(c.Findings) > 0 {
		fmt.Fprintf(stdout, "%d findings in the files beside vendor.json (listed first)\n", len(c.Findings))
		if code == 0 {
			return 1
		}
	}
	return code
}

// runSamplesCmd is `samples import <record.json> [-credential recorded=config]... [-o file]`: a
// recorded run (validate -live's record.json for a case's reference scripts) as a test record for
// record_file, scrubbed (saxconfig.ImportRecord). It writes to -o, or prints.
func runSamplesCmd(c *saxconfig.Config, args []string, stdout, stderr io.Writer) int {
	usage := "usage: sax-check suite -mode cases -config vendor.json -- samples import <record.json> [-credential recorded=config]... [-o samples/case.json]"
	if len(args) < 2 || args[0] != "import" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	recPath, rest := args[1], args[2:]
	rename := map[string]string{}
	out := ""
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "-credential", "-o":
			if i+1 >= len(rest) {
				fmt.Fprintln(stderr, usage)
				return 2
			}
			if rest[i] == "-o" {
				out = rest[i+1]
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
	res, err := saxconfig.ImportRecord(b, c, rename)
	if err != nil {
		fmt.Fprintln(stderr, recPath+": "+err.Error())
		return 1
	}
	if out == "" {
		stdout.Write(res)
		return 0
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := os.WriteFile(out, res, 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s: add a test with \"record_file\": %q and \"expect\": {\"passed\": true}\n", out, out)
	return 0
}
