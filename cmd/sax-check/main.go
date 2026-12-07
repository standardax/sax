// Command sax-check runs sax's check pack on a vendor's product from a vendor.json, with no Go to
// write: a static probe of its public surfaces (docs, robots.txt, the API's unauthenticated
// answers, its OpenAPI spec and MCP server), then keyless agent runs of its tasks and its pick
// study through sax's own run and pick machinery, and a report by stage (Find, Choose, Sign up,
// Connect, Run) whose every row has a status and its evidence (docs/check/README.md).
//
//	sax-check -config vendor.json [-static-only] [-with-peers] [-keyed] [-json] [-v] [-run-dir dir]
//
// Exit codes: 0 done (findings are results, not failures); 2 a bad config or flag; 3 refused
// because the estimate is over -max-usd (pass -yes or raise it); 1 anything else, a step that
// failed or was interrupted included.
package main

import (
	"bytes"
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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/standardax/sax"
	// vendor.json's Secret is a variable name, op:// or gcpsm:// (config.go): sax-check links
	// the integrations those references need.
	_ "github.com/standardax/sax/integrations/gcp"
	_ "github.com/standardax/sax/integrations/onepassword"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/results"
)

// suiteArg is the first argument of sax-check's own child processes: the suite vendor.json
// describes, for one mode, run through sax.Main (sax's run and pick commands, unchanged).
const suiteArg = "_suite"

func main() {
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
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// runSuite is a child process: vendor.json's suite for mode, under sax.Main.
func runSuite(configPath, mode string, args []string) {
	c, err := LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	c.DropExpired(time.Now())
	suiteDir, opts, err := stepOptions(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Args = append([]string{"sax-check " + mode}, args...)
	os.Exit(sax.Main(buildSuite(c, filepath.Dir(configPath), suiteDir, mode, opts...)))
}

// stepOptions reads a step's arguments for what sax-check itself adds to the suite: its folder
// (-suite-dir), and what's left of sax-check's -max-usd as the suite's Budget, so it caps what the
// step's runs spend rather than only gating their estimate.
func stepOptions(args []string) (suiteDir string, opts []sax.Option, err error) {
	suiteDir = "."
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-suite-dir", "--suite-dir":
			suiteDir = args[i+1]
		case "-max-usd", "--max-usd":
			v, err := strconv.ParseFloat(args[i+1], 64)
			if err != nil || !(v > 0) || math.IsInf(v, 1) {
				return "", nil, fmt.Errorf("-max-usd %q: a step needs a positive cap", args[i+1])
			}
			opts = append(opts, sax.Budget(v))
		}
	}
	return suiteDir, opts, nil
}

// options are sax-check's flags.
type options struct {
	config, runDir, harness          string
	staticOnly, withPeers, barred    bool
	keyed, live                      bool
	accountless, noPick, yes, asJSON bool
	reportOnly, rejudge, verbose     bool
	n, parallel                      int
	maxUSD                           float64
	harnessKeys                      map[string]string // harness -> its key's variable
	judgeKeyEnv, saxDir              string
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

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var o options
	fs := flag.NewFlagSet("sax-check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.config, "config", "", "vendor.json (docs/check/config.md)")
	fs.StringVar(&o.runDir, "run-dir", "", "folder for the probe's evidence, the runs and the report (default sax-check-<product>-<date>)")
	fs.BoolVar(&o.staticOnly, "static-only", false, "only the static probe: no agent runs, no model spend")
	fs.BoolVar(&o.withPeers, "with-peers", false, "also read each peer's public pages with the static probe (read-only; never an agent run against a peer)")
	fs.BoolVar(&o.barred, "allow-barred-peers", false, "with -with-peers, also probe peers whose terms bar benchmarking (terms_bar_benchmarking)")
	fs.BoolVar(&o.keyed, "keyed", false, "run tasks with the real key (credential.secret) instead of keyless (the default: the agent holds a placeholder the vendor answers 401 to): adds what happens past the first call")
	fs.BoolVar(&o.live, "allow-live", false, "with -keyed, allow a credential marked live (real money or data)")
	fs.BoolVar(&o.accountless, "allow-accountless", false, "run accountless tasks: agents use the vendor's accountless flow, making real resources on its own hosts")
	fs.BoolVar(&o.noPick, "no-pick", false, "skip the pick study")
	fs.StringVar(&o.harness, "harness", "claude-code,codex", "the agents, comma-separated")
	fs.IntVar(&o.n, "n", 3, "runs of each task per agent")
	fs.Float64Var(&o.maxUSD, "max-usd", 10, "refuse to start when the estimate's most is over this many US dollars (exit 3), and cap what each step spends at what's left; 0 runs nothing paid")
	fs.BoolVar(&o.yes, "yes", false, "start even when the estimate is over -max-usd (each step is still capped at -max-usd's remainder)")
	fs.BoolVar(&o.asJSON, "json", false, "print the report as JSON")
	fs.BoolVar(&o.verbose, "v", false, "print each check's ID, every finding's text and its evidence (report-v.txt has it too)")
	fs.BoolVar(&o.reportOnly, "report", false, "write the report again from -run-dir's probe.json and runs: no request, no run, no spend")
	fs.BoolVar(&o.rejudge, "rejudge", false, "with -report, first judge every saved task run again with this sax-check's check pack (code only: free)")
	fs.IntVar(&o.parallel, "parallel", 1, "runs at once (each is a sandbox: two containers)")
	keys := fs.String("harness-key-env", "", "the harnesses' key variables, harness=VAR,... (default: each harness's own: ANTHROPIC_API_KEY, CODEX_API_KEY)")
	fs.StringVar(&o.judgeKeyEnv, "judge-key-env", "", "the pick classifier's key variable (default ANTHROPIC_API_KEY)")
	fs.StringVar(&o.saxDir, "sax-dir", "", "a sax checkout's module folder, for a sax-check built from it (its proxy is built from there)")
	if code, ok := parseFlags(fs, args, stdout, stderr); !ok {
		return code
	}
	if o.config == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: sax-check -config vendor.json [flags]; -h lists them")
		return 2
	}
	if code := checkFlags(&o, stderr); code != 0 {
		return code
	}
	o.harnessKeys = map[string]string{}
	for _, kv := range strings.Split(*keys, ",") {
		if kv == "" {
			continue
		}
		h, v, ok := strings.Cut(kv, "=")
		if !ok || !envRE.MatchString(v) {
			fmt.Fprintf(stderr, "-harness-key-env: %q must be harness=VARIABLE\n", kv)
			return 2
		}
		o.harnessKeys[h] = v
	}
	if o.judgeKeyEnv != "" && !envRE.MatchString(o.judgeKeyEnv) {
		fmt.Fprintln(stderr, "-judge-key-env must be a variable name")
		return 2
	}
	if o.rejudge && !o.reportOnly {
		fmt.Fprintln(stderr, "-rejudge goes with -report")
		return 2
	}
	if o.n < 1 {
		fmt.Fprintln(stderr, "-n must be at least 1")
		return 2
	}
	if !(o.maxUSD >= 0) || math.IsInf(o.maxUSD, 1) {
		fmt.Fprintln(stderr, "-max-usd must be 0 (nothing paid runs) or a positive number of US dollars")
		return 2
	}
	if abs, err := filepath.Abs(o.config); err == nil {
		o.config = abs
	}
	c, err := LoadConfig(o.config)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	now := time.Now()
	warns := c.DropExpired(now)
	if o.runDir == "" {
		o.runDir = fmt.Sprintf("sax-check-%s-%s", slug(c.Product), now.Format("20060102-150405"))
	}
	if !o.reportOnly { // -report reads a run folder, never makes one
		if err := os.MkdirAll(o.runDir, 0o700); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if code := refuseBeforeProbe(c, o, stderr); code != 0 {
		return code
	}
	mode := modeKeyless
	if o.keyed {
		mode = modeKeyed
	}
	reportMode := mode
	if o.staticOnly {
		reportMode = "static"
	}
	b := newBuilder(c, reportMode)
	b.rep.Date, b.rep.RunDir, b.rep.Warnings = now.Format("2006-01-02"), o.runDir, warns

	var prep *probe.Report
	if o.reportOnly {
		if prep, err = readPrevious(o.runDir, b); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	} else {
		// 1. The static probe.
		fmt.Fprintf(stderr, "sax-check: reading %s's public surfaces (1 request a second per host)…\n", c.Product)
		// One client for the vendor and its peers: one request cap (300) over the whole probe.
		pc := probe.New(probe.Options{})
		prep = probe.Run(ctx, pc, c.target())
		if err := writeJSON(filepath.Join(o.runDir, "probe.json"), prep); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if o.withPeers {
			var reports []PeerProbe
			b.rep.Peers, reports, b.rep.Warnings = probePeers(ctx, pc, c, o.barred, b.rep.Warnings, stderr)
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
			if code := agentRuns(ctx, c, o, mode, b, stderr); code != 0 {
				return code
			}
		}
		for _, m := range []string{modeKeyless, modeKeyed, modeAccountless} {
			if err := b.loadRuns(filepath.Join(o.runDir, m)); err != nil && !errors.Is(err, os.ErrNotExist) {
				b.readFailed(stderr, fmt.Sprintf("reading the %s runs: %v; the report covers the runs read", m, err))
			}
		}
		b.addRuns(prep.Spec, prep.SpecConfigured)
		if o.noPick {
			b.pickSkipped = "-no-pick"
		}
		if !o.noPick && c.Pick != nil {
			if err := b.addPick(filepath.Join(o.runDir, modePick)); err != nil && !errors.Is(err, os.ErrNotExist) {
				b.readFailed(stderr, fmt.Sprintf("reading the pick runs: %v; the report covers the runs read", err))
			}
		}
	} else {
		b.skip("-static-only")
		b.add(Finding{Stage: checkcatalog.StageGate, Check: checkcatalog.AgentRuns, Status: stUntested, Source: checkcatalog.SourceGate, Text: "-static-only: no agent ran"})
	}
	rep := b.finish()
	if err := writeJSON(filepath.Join(o.runDir, "report.json"), rep); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, f := range []struct {
		name    string
		verbose bool
	}{{"report.txt", false}, {"report-v.txt", true}} {
		if err := writeTextFile(filepath.Join(o.runDir, f.name), rep, f.verbose); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	if o.asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	} else if err := writeReport(stdout, rep, textfmt.Plain(), o.verbose); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if b.failed {
		return 1
	}
	if b.refused {
		return 3
	}
	return 0
}

// rejudge runs sax's judge over every saved task run, so their packs are this version's.
func rejudge(ctx context.Context, c *Config, o options, stderr io.Writer) error {
	exe, err := childExe()
	if err != nil {
		return err
	}
	buildDir, err := buildModule(ctx, o.runDir, o.saxDir, filepath.Dir(o.config))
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
			cmd := childCommand(ctx, exe, suiteArg, o.config, m, "judge", "-case", r.Record.Case, "-run-dir", r.Dir, "-suite-dir", buildDir)
			cmd.Stdout, cmd.Stderr = io.Discard, stderr
			cmd.Env = childEnv(c)
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("judging %s again: %w", r.Dir, err)
			}
		}
	}
	return nil
}

// childEnv is a child sax's environment: this one's, and the keyless stand-in key, which a
// keyless case's credential names (a judge reads it to redact, as a run does).
func childEnv(c *Config) []string {
	return append(os.Environ(), standInEnv+"="+c.standIn())
}

// readPrevious reads a run folder's probe.json, and from its report.json what -report can't
// recompute: env-precheck, the peers and the warnings.
func readPrevious(dir string, b *builder) (*probe.Report, error) {
	var prep probe.Report
	raw, err := os.ReadFile(filepath.Join(dir, "probe.json"))
	if err != nil {
		return nil, fmt.Errorf("-report: %w", err)
	}
	if err := json.Unmarshal(raw, &prep); err != nil {
		return nil, fmt.Errorf("-report: probe.json: %w", err)
	}
	var prev Report
	if raw, err := os.ReadFile(filepath.Join(dir, "report.json")); err == nil && json.Unmarshal(raw, &prev) == nil {
		b.rep.Gate, b.rep.Peers = prev.Gate, prev.Peers
		for _, w := range prev.Warnings {
			if !slices.Contains(b.rep.Warnings, w) {
				b.rep.Warnings = append(b.rep.Warnings, w)
			}
		}
	}
	return &prep, nil
}

// target is what the static probe reads.
func (c *Config) target() probe.Target {
	t := probe.Target{Main: c.Home, Docs: c.Docs, Pages: c.Pages, Pricing: c.Pricing, OpenAPI: c.OpenAPI, MCP: c.MCP}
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
func probePeers(ctx context.Context, pc *probe.Client, c *Config, barred bool, warns []string, stderr io.Writer) ([]PeerSummary, []PeerProbe, []string) {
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
		home := p.Home
		if home == "" {
			home = "https://" + p.Domains[0] + "/"
		}
		fmt.Fprintf(stderr, "sax-check: reading peer %s's public pages…\n", p.Name)
		rep := probe.Run(ctx, pc, probe.Target{Main: home, Docs: p.Docs, FindChooseOnly: true})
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

// agentRuns runs the gate, the estimate, then each mode's runs and the pick study, as child
// processes through sax.Main.
func agentRuns(ctx context.Context, c *Config, o options, mode string, b *builder, stderr io.Writer) int {
	harnesses := splitHarnesses(o.harness)
	cfgDir := filepath.Dir(o.config)
	modes := []string{}
	for _, t := range c.Tasks {
		m := mode
		if t.Accountless {
			if !o.accountless {
				continue
			}
			m = modeAccountless
		}
		if !slices.Contains(modes, m) {
			modes = append(modes, m)
		}
	}
	pick := !o.noPick && c.Pick != nil
	gate := envPrecheck(ctx, c, gateOptions{harnesses: harnesses, mode: mode, suiteDir: cfgDir, pick: pick,
		docker: gateDocker, getenv: os.Getenv, accountless: o.accountless, keys: o.harnessKeys, judgeKey: o.judgeKeyEnv})
	b.rep.Gate = gate
	if ctx.Err() != nil {
		// Interrupted during the gate (a canceled docker call fails it): not the environment's fault.
		b.interrupted(stderr)
		return 0
	}
	if gateFailed(gate) {
		b.skip("env-precheck failed")
		b.add(Finding{Stage: checkcatalog.StageGate, Check: checkcatalog.EnvPrecheck, Status: stUntested, Source: checkcatalog.SourceGate, Text: "env-precheck failed: no agent ran (see env-precheck above)"})
		return 0
	}
	if o.maxUSD == 0 {
		// -max-usd 0: nothing paid may run, -yes or not.
		msg := "-max-usd 0: nothing paid may run, so no agent ran"
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
		b.skip("-max-usd 0")
		b.add(Finding{Stage: checkcatalog.StageGate, Check: checkcatalog.AgentRuns, Status: stUntested, Source: checkcatalog.SourceGate, Text: msg})
		b.refused = true
		return 0
	}
	est := c.estimate(harnesses, o.n, modes, pick)
	fmt.Fprintf(stderr, "sax-check: estimate at most $%.2f (cap $%.2f)\n", est, o.maxUSD)
	if est > o.maxUSD && !o.yes {
		fmt.Fprintf(stderr, "refused: the estimate's most ($%.2f) is over -max-usd ($%.2f). Lower -n, run fewer tasks or harnesses, or pass -yes (each step stays capped at what's left of -max-usd).\n", est, o.maxUSD)
		return 3
	}
	exe, err := childExe()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	buildDir, err := buildModule(ctx, o.runDir, o.saxDir, filepath.Dir(o.config))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// What runs already in -run-dir spent (a folder used before) isn't this invocation's.
	before, err := spentIn(o.runDir)
	if err != nil {
		b.failed = true
		msg := fmt.Sprintf("can't read what the runs already in %s spent (%v): no agent ran", o.runDir, err)
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
		b.skip("spend of earlier runs unreadable")
		b.add(Finding{Stage: checkcatalog.StageGate, Check: checkcatalog.AgentRuns, Status: stUntested, Source: checkcatalog.SourceGate, Text: msg})
		return 0
	}
	spent := 0.0
	stopped := false // a step failed in a way that makes what's spent unknown, or ctx ended
	warn := func(msg string) {
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
	}
	child := func(m string, args ...string) {
		if ctx.Err() != nil && !stopped {
			stopped, b.failed = true, true
			warn("interrupted: no later step ran; the report covers what ran")
		}
		if stopped {
			fmt.Fprintf(stderr, "sax-check: %s not run\n", m)
			return
		}
		left := o.maxUSD - spent
		left = math.Floor(left*100) / 100 // whole cents, never rounded up past -max-usd
		if left <= 0 {
			warn(fmt.Sprintf("-max-usd reached ($%.2f spent): %s not run", spent, m))
			b.refused = true
			return
		}
		full := append([]string{suiteArg, o.config, m}, args...)
		full = append(full, "-suite-dir", buildDir, "-max-usd", strconv.FormatFloat(left, 'f', 2, 64))
		if o.yes {
			full = append(full, "-yes")
		}
		cmd := childCommand(ctx, exe, full...)
		cmd.Stdout, cmd.Stderr = stderr, stderr
		cmd.Env = childEnv(c)
		err := cmd.Run()
		if s, werr := spentIn(o.runDir); werr != nil {
			// What's spent is unknown: running on could spend past -max-usd.
			stopped, b.failed = true, true
			warn(fmt.Sprintf("can't read what the runs spent (%v): no later step ran", werr))
		} else {
			spent = s - before
		}
		var ee *exec.ExitError
		switch {
		case err == nil:
		case ctx.Err() != nil:
			// The next step reports the interruption.
		case errors.As(err, &ee) && ee.ExitCode() == 2:
			// Refused before any run started (sax said why above): nothing was spent.
			warn(fmt.Sprintf("%s runs refused before running (see above); the report covers what ran", m))
			b.refused = true
		case errors.As(err, &ee) && ee.ExitCode() == 3:
			warn(fmt.Sprintf("%s runs refused: their estimate was over what was left of -max-usd ($%.2f); the report covers what ran", m, left))
			b.refused = true
		case errors.As(err, &ee) && ee.ExitCode() == 1:
			// A run not made, or a cap that stopped runs (failed runs exit 0): each folder is saved.
			warn(fmt.Sprintf("%s runs failed (%v); the report covers what ran", m, err))
			b.failed = true
		default:
			// Killed, crashed or never started: runs in flight saved nothing, so what they spent
			// is unknown and running on could spend past -max-usd.
			stopped, b.failed = true, true
			warn(fmt.Sprintf("%s runs ended abnormally (%v): what runs in flight spent is unknown, so no later step ran; the report covers what ran", m, err))
		}
	}
	for _, m := range modes {
		for _, h := range harnesses {
			args := []string{"run", "-label", "sax-check=" + m, "-n", strconv.Itoa(o.n), "-harness", h, "-run-dir", filepath.Join(o.runDir, m),
				"-parallel", strconv.Itoa(max(o.parallel, 1))}
			if v := o.harnessKeys[h]; v != "" {
				args = append(args, "-harness-key-env", v)
			}
			if m == modeKeyless {
				args = append(args, "-keyless")
			}
			if m == modeKeyed && o.live {
				args = append(args, "-allow-live")
			}
			child(m, args...)
		}
	}
	if pick {
		args := []string{"pick", "-harness", o.harness, "-run-dir", filepath.Join(o.runDir, modePick), "-parallel", strconv.Itoa(max(o.parallel, 1))}
		var hk []string
		for _, h := range harnesses {
			if v := o.harnessKeys[h]; v != "" {
				hk = append(hk, h+"="+v)
			}
		}
		if len(hk) > 0 {
			args = append(args, "-harness-key-env", strings.Join(hk, ","))
		}
		if o.judgeKeyEnv != "" {
			args = append(args, "-judge-key-env", o.judgeKeyEnv)
		}
		child(modePick, args...)
	}
	if ctx.Err() != nil && !stopped {
		b.failed = true
		warn("interrupted: the report covers what ran")
	}
	return 0
}

// checkFlags refuses flags that don't fit (exit 2): an empty or unknown -harness name, -report
// without -run-dir. It trims -harness's names.
func checkFlags(o *options, stderr io.Writer) int {
	if err := checkHarnesses(o.harness); err != nil {
		fmt.Fprintln(stderr, "-harness:", err)
		return 2
	}
	o.harness = strings.Join(splitHarnesses(o.harness), ",")
	if o.reportOnly && o.runDir == "" {
		fmt.Fprintln(stderr, "-report needs -run-dir: the folder of the run to report on")
		return 2
	}
	return 0
}

// refuseBeforeProbe is the refusals the config decides for agent runs (exit 2), before minutes
// of probing: -keyed with a live credential and no -allow-live, a task the mode can't word. It
// says up front when -max-usd 0 lets no agent run.
func refuseBeforeProbe(c *Config, o options, stderr io.Writer) int {
	if o.staticOnly || o.reportOnly {
		return 0
	}
	if o.keyed && c.Credential != nil && c.Credential.Live && !o.live {
		fmt.Fprintln(stderr, "the credential is marked live: -keyed needs -allow-live too")
		return 2
	}
	if o.maxUSD == 0 {
		fmt.Fprintln(stderr, "sax-check: -max-usd 0: no agent will run; the static probe (free) runs")
	}
	mode := modeKeyless
	if o.keyed {
		mode = modeKeyed
	}
	if p := c.promptProblems(mode); len(p) > 0 {
		fmt.Fprintln(stderr, strings.Join(p, "\n"))
		return 2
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
			return fmt.Errorf("%q has an empty name", v)
		}
		if _, ok := harness.CLI(h); !ok {
			return fmt.Errorf("%q isn't an agent harness sax runs: %s", h, harness.AgentList())
		}
	}
	return nil
}

// childExe is the program each step runs: this sax-check, as a child under sax.Main (tests
// replace it).
var childExe = os.Executable

// gateDocker runs env-precheck's toolchain script (tests replace it).
var gateDocker = dockerRun

// estimate is the most the agent runs may spend: each run at its cap, and each pick run at
// pickRunUSD.
func (c *Config) estimate(harnesses []string, n int, modes []string, pick bool) float64 {
	tasks := 0
	for _, t := range c.Tasks {
		for _, m := range modes {
			if runnable(t, m) {
				tasks++
			}
		}
	}
	est := float64(tasks*len(harnesses)*n) * c.limits().USD
	if pick {
		runs := max(c.Pick.Runs, 5)
		twins := 1
		if c.Pick.Research {
			twins = 2
		}
		est += float64(len(c.Pick.Prompts)*len(harnesses)*runs*twins) * pickRunUSD
	}
	return est
}

// pickRunUSD bounds one pick run (an answer and its classification): measured runs spent $0.05
// to $0.15.
const pickRunUSD = 0.30

// spentIn is what the runs under dir spent, agents and judges. An unreadable run is an error:
// what it spent is unknown; so is a run whose agent, judge or classifier had no price, or whose
// agent had a turn that didn't report its spend (its spend is left at $0 in its files).
func spentIn(dir string) (float64, error) {
	rs, err := results.Walk(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	total := 0.0
	for _, r := range rs {
		switch {
		case r.Classification != nil:
			c := r.Classification
			if c.Unpriced || c.JudgeUnpriced != "" {
				return 0, fmt.Errorf("%s: a model it used has no price, so what it spent is unknown", r.Dir)
			}
			total += c.CostUSD
		case r.Record != nil:
			if r.Record.AgentUnpriced != "" || r.Record.JudgeUnpriced != "" {
				return 0, fmt.Errorf("%s: what it spent is unknown (a model without a price, or a turn that didn't report its spend)", r.Dir)
			}
			total += r.Record.AgentUSD + r.Record.JudgeUSD
		}
	}
	return total, nil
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
