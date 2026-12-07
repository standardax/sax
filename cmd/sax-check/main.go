// Command sax-check runs sax's check pack on a vendor's product from a vendor.json, with no Go to
// write: a static probe of its public surfaces (docs, robots.txt, the API's unauthenticated
// answers, its OpenAPI spec and MCP server), then keyless agent runs of its tasks and its pick
// study through sax's own run and pick machinery, and a report by stage (Find, Choose, Sign up,
// Connect, Run) whose every row has a status and its evidence (docs/check/README.md).
//
//	sax-check -config vendor.json [-static-only] [-with-peers] [-keyed] [-model m] [-json] [-v] [-run-dir dir]
//
// Exit codes: 0 done (findings are results, not failures); 2 a bad config or flag; 3 refused
// because the estimate is over -max-usd (pass -yes or raise it), or a step refused for cost; 1
// anything else: env-precheck failed, a step failed or was interrupted, every run of a step ended
// incomplete, or the probe couldn't reach the network.
package main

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
	// vendor.json's Secret is a variable name, op:// or gcpsm:// (config.go): sax-check links
	// the integrations those references need.
	_ "github.com/standardax/sax/integrations/gcp"
	_ "github.com/standardax/sax/integrations/onepassword"
	"github.com/standardax/sax/internal/checkcatalog"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/probe"
	"github.com/standardax/sax/internal/sandbox"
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
	models                           map[string]string // harness -> -model's
	judgeModel                       string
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
	var c *Config
	var err error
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
	model := fs.String("model", "", "the agents' model: one (with one -harness), or harness=model,... (default: sax.lock's, else each harness's own)")
	fs.StringVar(&o.judgeModel, "judge-model", "", "the pick classifier's model (default: sax.lock's judge model, else "+llm.DefaultJudgeModel+")")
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
	if o.models, err = checkModels(*model, o.harness, o.judgeModel); err != nil {
		fmt.Fprintln(stderr, err)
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
	c, err = LoadConfig(o.config)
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
		pc := probe.New(probeOptions)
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
		b.noAgents(checkcatalog.AgentRuns, "-static-only", "-static-only: no agent ran")
	}
	rep := b.finish()
	if !writeReports(o, rep, stdout, stderr) {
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

// writeReports writes report.json, report.txt and report-v.txt into the run folder and prints the
// report (JSON, or text: -v's when asked); false when one couldn't be written (said on stderr).
func writeReports(o options, rep *Report, stdout, stderr io.Writer) bool {
	if err := writeJSON(filepath.Join(o.runDir, "report.json"), rep); err != nil {
		fmt.Fprintln(stderr, err)
		return false
	}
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
	// The module the runs build their proxy from, then the gate builds the proxy itself.
	bctx, bcancel := context.WithTimeout(ctx, proxyTimeout)
	buildDir, buildErr := buildModule(bctx, o.runDir, o.saxDir, cfgDir)
	bcancel()
	proxy := func(ctx context.Context) error {
		if buildErr != nil {
			return buildErr
		}
		return gateProxy(ctx, buildDir)
	}
	gate := envPrecheck(ctx, c, gateOptions{harnesses: harnesses, mode: mode, suiteDir: cfgDir, pick: pick,
		docker: gateDocker, getenv: os.Getenv, accountless: o.accountless, keys: o.harnessKeys, judgeKey: o.judgeKeyEnv,
		models: o.models, judgeModel: o.judgeModel, proxy: proxy})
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
		// -max-usd 0: nothing paid may run, -yes or not.
		msg := "-max-usd 0: nothing paid may run, so no agent ran"
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
		b.noAgents(checkcatalog.AgentRuns, "-max-usd 0", msg)
		b.refused = true
		return 0
	}
	// What runs already in -run-dir spent (a folder used before) isn't this invocation's, but what
	// they cost a run is the estimate's history.
	prior, walkErr := walkRuns(o.runDir)
	before, err := spentOf(prior)
	if walkErr != nil || err != nil {
		b.failed = true
		msg := fmt.Sprintf("can't read what the runs already in %s spent (%v): no agent ran", o.runDir, cmp.Or(walkErr, err))
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
		b.noAgents(checkcatalog.AgentRuns, "spend of earlier runs unreadable", msg)
		return 0
	}
	est := c.estimate(harnesses, o.n, modes, pick, historyOf(prior), classifierRunUSD(c, readLock(cfgDir), o.judgeModel))
	fmt.Fprintf(stderr, "sax-check: estimate about $%.2f (%s; cap $%.2f)\n", est.total(), est.parts(), o.maxUSD)
	if est.total() > o.maxUSD && !o.yes {
		fmt.Fprintf(stderr, "refused: the estimate ($%.2f) is over -max-usd ($%.2f). Lower -n, run fewer tasks or harnesses, or pass -yes (each step stays capped at what's left of -max-usd).\n", est.total(), o.maxUSD)
		return 3
	}
	exe, err := childExe()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	seen := map[string]bool{}
	for _, r := range prior {
		seen[r.Dir] = true
	}
	spent := 0.0
	stopped := false // a step failed in a way that makes what's spent unknown, or ctx ended
	warn := func(msg string) {
		fmt.Fprintln(stderr, "sax-check: "+msg)
		b.rep.Warnings = append(b.rep.Warnings, msg)
	}
	// child runs one step; label names it in warnings ("keyless claude-code", "pick").
	child := func(m, label string, args ...string) {
		if ctx.Err() != nil && !stopped {
			stopped, b.failed = true, true
			warn("interrupted: no later step ran; the report covers what ran")
		}
		if stopped {
			fmt.Fprintf(stderr, "sax-check: %s not run\n", label)
			return
		}
		left := o.maxUSD - spent
		left = math.Floor(left*100) / 100 // whole cents, never rounded up past -max-usd
		if left <= 0 {
			warn(fmt.Sprintf("-max-usd reached ($%.2f spent): %s not run", spent, label))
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
		rs, werr := walkRuns(o.runDir)
		s, serr := spentOf(rs)
		if werr == nil {
			werr = serr
		}
		if werr != nil {
			// What's spent is unknown: running on could spend past -max-usd.
			stopped, b.failed = true, true
			warn(fmt.Sprintf("can't read what the runs spent (%v): no later step ran", werr))
		} else {
			spent = s - before
		}
		if ctx.Err() == nil {
			// Runs that all ended incomplete are a failure, not a result (a proxy that didn't build).
			for _, msg := range allIncomplete(rs, seen, label, m == modePick) {
				warn(msg)
				b.failed = true
			}
		}
		for _, r := range rs {
			seen[r.Dir] = true
		}
		if ctx.Err() == nil {
			msg, refused, failed, stop := stepExit(err, label, left)
			if msg != "" {
				warn(msg)
			}
			b.refused, b.failed, stopped = b.refused || refused, b.failed || failed, stopped || stop
		}
	}
	for _, m := range modes {
		for _, h := range harnesses {
			child(m, m+" "+h, runStepArgs(o, m, h)...)
		}
	}
	if pick {
		child(modePick, modePick, pickStepArgs(o, harnesses)...)
	}
	if ctx.Err() != nil && !stopped {
		b.failed = true
		warn("interrupted: the report covers what ran")
	}
	return 0
}

// stepExit reads a step's exit (its context not ended: the next step reports an interruption):
// the warning, and whether the step was refused (exit 3 once the report is written), failed (exit
// 1), or stops the steps after it.
func stepExit(err error, label string, left float64) (msg string, refused, failed, stop bool) {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "", false, false, false
	case errors.As(err, &ee) && ee.ExitCode() == 2:
		// Refused before any run started (sax said why above): nothing was spent.
		return fmt.Sprintf("%s runs refused before running (see above); the report covers what ran", label), true, false, false
	case errors.As(err, &ee) && ee.ExitCode() == 3:
		return fmt.Sprintf("%s runs refused: their estimate was over what was left of -max-usd ($%.2f); the report covers what ran", label, left), true, false, false
	case errors.As(err, &ee) && ee.ExitCode() == 1:
		// A run not made, or a cap that stopped runs (failed runs exit 0): each folder is saved.
		return fmt.Sprintf("%s runs failed (%v); the report covers what ran", label, err), false, true, false
	}
	// Killed, crashed or never started: runs in flight saved nothing, so what they spent is
	// unknown and running on could spend past -max-usd.
	return fmt.Sprintf("%s runs ended abnormally (%v): what runs in flight spent is unknown, so no later step ran; the report covers what ran", label, err), false, true, true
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
	}
	if m == modeKeyed && o.live {
		args = append(args, "-allow-live")
	}
	return args
}

// pickStepArgs are the pick step's arguments: every harness, their keys' variables and models as
// harness=value lists, and the classifier's.
func pickStepArgs(o options, harnesses []string) []string {
	args := []string{"pick", "-harness", o.harness, "-run-dir", filepath.Join(o.runDir, modePick), "-parallel", strconv.Itoa(max(o.parallel, 1))}
	var hk, hm []string
	for _, h := range harnesses {
		if v := o.harnessKeys[h]; v != "" {
			hk = append(hk, h+"="+v)
		}
		if v := o.models[h]; v != "" {
			hm = append(hm, h+"="+v)
		}
	}
	if len(hk) > 0 {
		args = append(args, "-harness-key-env", strings.Join(hk, ","))
	}
	if len(hm) > 0 {
		args = append(args, "-model", strings.Join(hm, ","))
	}
	if o.judgeKeyEnv != "" {
		args = append(args, "-judge-key-env", o.judgeKeyEnv)
	}
	if o.judgeModel != "" {
		args = append(args, "-judge-model", o.judgeModel)
	}
	return args
}

// allIncomplete says, for a step's runs (those under runs not in seen), each harness whose every
// run ended incomplete: none of them has a result. A task step is one harness; the pick step's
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
		case pick && r.Classification != nil:
			h, why = r.Classification.Harness, r.Classification.Incomplete
		case !pick && r.Record != nil && r.Classification == nil:
			why = r.Record.Incomplete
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
	if err := checkSaxDir(o.saxDir); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if o.judgeModel != "" && c.Pick != nil && !o.noPick {
		// sax.lock's judge provider (else Anthropic) is the classifier's: -judge-model can't name
		// another provider's model.
		provider, _ := classifier(readLock(filepath.Dir(o.config)), "")
		if p, _ := llm.ProviderOf(o.judgeModel); p != "" && p != provider {
			fmt.Fprintf(stderr, "-judge-model %s is a %s model, but the pick classifier's provider is %s (sax.lock's judge.provider, else anthropic)\n", o.judgeModel, p, provider)
			return 2
		}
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

// probeOptions are the static probe's: the envelope's defaults (tests shorten its pacing).
var probeOptions = probe.Options{}

// childExe is the program each step runs: this sax-check, as a child under sax.Main (tests
// replace it).
var childExe = os.Executable

// gateDocker runs env-precheck's toolchain script (tests replace it).
var gateDocker = dockerRun

// estimate is what the agent runs are expected to spend, by part; -max-usd, not the estimate, is
// the ceiling.
type estimate struct {
	tasks, pickAgents, pickClassifier, pickHistory float64
	taskRuns, pickRuns, fromHistory                int // fromHistory: runs priced from earlier runs' spend
}

func (e estimate) total() float64 { return e.tasks + e.pickAgents + e.pickClassifier + e.pickHistory }

// parts is the estimate's breakdown, for the line sax-check prints.
func (e estimate) parts() string {
	var ps []string
	if e.taskRuns > 0 {
		ps = append(ps, fmt.Sprintf("%s $%.2f", plural(e.taskRuns, "task run"), e.tasks))
	}
	if e.pickRuns > 0 {
		p := fmt.Sprintf("%s $%.2f", plural(e.pickRuns, "pick run"), e.pickAgents+e.pickClassifier+e.pickHistory)
		if e.pickAgents+e.pickClassifier > 0 {
			p += fmt.Sprintf(" (agents $%.2f, classifier $%.2f", e.pickAgents, e.pickClassifier)
			if e.pickHistory > 0 {
				p += fmt.Sprintf(", $%.2f from earlier runs' cost", e.pickHistory)
			}
			p += ")"
		}
		ps = append(ps, p)
	}
	if e.fromHistory > 0 {
		ps = append(ps, fmt.Sprintf("%s priced from what the runs already in -run-dir spent", plural(e.fromHistory, "run")))
	}
	if len(ps) == 0 {
		return "nothing to run"
	}
	return strings.Join(ps, "; ")
}

// history is what the runs already in -run-dir spent a run: task runs by mode and harness, pick
// runs (agent and classifier) by harness.
type history struct {
	task map[string][]float64 // mode + "|" + harness
	pick map[string][]float64 // harness
}

// historyOf reads runs' spend a run. Runs with unknown spend, or that spent nothing (refused
// before they ran), aren't history.
func historyOf(runs []results.Run) history {
	h := history{task: map[string][]float64{}, pick: map[string][]float64{}}
	for _, r := range runs {
		switch {
		case r.Classification != nil:
			c := r.Classification
			if c.Mode == "memory" || c.Unpriced || c.JudgeUnpriced != "" || c.CostUSD <= 0 {
				continue
			}
			h.pick[c.Harness] = append(h.pick[c.Harness], c.CostUSD)
		case r.Record != nil:
			rc := r.Record
			if rc.AgentUnpriced != "" || rc.JudgeUnpriced != "" || rc.AgentUSD+rc.JudgeUSD <= 0 {
				continue
			}
			m := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(r.Dir)))) // <run-dir>/<mode>/<case>/<harness>/<i>
			h.task[m+"|"+rc.Harness.Name] = append(h.task[m+"|"+rc.Harness.Name], rc.AgentUSD+rc.JudgeUSD)
		}
	}
	return h
}

func mean(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t / float64(len(xs))
}

// estimate is what the agent runs are expected to spend. A task run is priced at the mean of
// what earlier runs of its mode and harness in -run-dir spent, never more than its cap
// (limits.usd), else at its cap. A pick run is priced at the mean of what its harness's earlier
// pick runs spent (agent and classifier), else at pickAgentUSD plus classifyUSD (a typical
// classification at the classifier's price).
func (c *Config) estimate(harnesses []string, n int, modes []string, pick bool, h history, classifyUSD float64) estimate {
	var e estimate
	limit := c.limits().USD
	for _, m := range modes {
		tasks := 0
		for _, t := range c.Tasks {
			if runnable(t, m) {
				tasks++
			}
		}
		for _, hn := range harnesses {
			runs := tasks * n
			per := limit
			if xs := h.task[m+"|"+hn]; len(xs) > 0 && runs > 0 {
				per = min(mean(xs), limit)
				e.fromHistory += runs
			}
			e.taskRuns += runs
			e.tasks += float64(runs) * per
		}
	}
	if pick {
		runs := max(c.Pick.Runs, 5)
		twins := 1
		if c.Pick.Research {
			twins = 2
		}
		for _, hn := range harnesses {
			k := len(c.Pick.Prompts) * runs * twins
			e.pickRuns += k
			if xs := h.pick[hn]; len(xs) > 0 {
				e.pickHistory += float64(k) * mean(xs)
				e.fromHistory += k
				continue
			}
			e.pickAgents += float64(k) * pickAgentUSD
			e.pickClassifier += float64(k) * classifyUSD
		}
	}
	return e
}

// pickAgentUSD is a first pick study's estimate of one agent run (its classifier apart): Claude
// Code pick runs on Sonnet 5.5 spent about $0.04 an agent run in a 30-run measurement, $0.054
// with an Opus 5.5 classifier; this leaves headroom for longer research runs. Runs on a larger
// model spend more (Opus 5.5 agents about $0.22): once -run-dir holds pick runs, their own cost
// is the estimate, and -max-usd caps the spend whatever the estimate.
const pickAgentUSD = 0.07

// classifierRunUSD is a typical classification's cost at the pick classifier's price (the prompts'
// mean length), 0 without a pick study or a price for its model (env-precheck refuses that).
func classifierRunUSD(c *Config, lock lockFile, judgeModel string) float64 {
	if c.Pick == nil || len(c.Pick.Prompts) == 0 {
		return 0
	}
	_, model := classifier(lock, judgeModel)
	p, ok := price.Default()[model]
	if !ok {
		return 0
	}
	t := 0.0
	for _, pr := range c.Pick.Prompts {
		t += measure.ClassifierTypicalUSD(p, pr.Text)
	}
	return t / float64(len(c.Pick.Prompts))
}

// walkRuns reads every run under dir (none when there's no dir).
func walkRuns(dir string) ([]results.Run, error) {
	rs, err := results.Walk(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return rs, err
}

// spentOf is what runs spent, agents and judges. A run whose agent, judge or classifier had no
// price, or whose agent had a turn that didn't report its spend, is an error: what it spent is
// unknown (its spend is left at $0 in its files).
func spentOf(rs []results.Run) (float64, error) {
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

// modelRE is a model name -model and -judge-model take: no space, comma, "=" or ":" (a provider
// prefix the price table wouldn't find), and no leading "-" (a flag to the step it's passed to).
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@-]*$`)

// checkModels reads -model for harnesses (-harness, checked) and checks it and -judge-model: a
// flag error (exit 2) for a bad name or one the harness can't use.
func checkModels(v, harnesses, judgeModel string) (map[string]string, error) {
	models, err := measure.PerHarness("model", v, splitHarnesses(harnesses))
	if err != nil {
		return nil, fmt.Errorf("-model: %w (sax-check runs claude-code,codex unless -harness says otherwise)", err)
	}
	for h, m := range models {
		if !modelRE.MatchString(m) {
			return nil, fmt.Errorf("-model: %q isn't a model name", m)
		}
		if err := harness.CheckModel(h, m); err != nil {
			return nil, fmt.Errorf("-model: %w", err)
		}
	}
	if judgeModel != "" && !modelRE.MatchString(judgeModel) {
		return nil, fmt.Errorf("-judge-model: %q isn't a model name", judgeModel)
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
