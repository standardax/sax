// runSuiteCase and runOptions: one run of a case, from its options to its record and verdict.

package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/measure"
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// RunOptions configures runSuiteCase. The judge's defaults are judge's and resolveJudge's:
// JudgeModel is sax.lock's, else the suite's, else the provider's (DefaultJudgeModel for
// Anthropic); JudgeKeyEnv is HarnessKeyEnv for an Anthropic judge of a Claude Code run, else the
// provider's variable.
type RunOptions struct {
	Case, RunDir, Wording, Model, Image, HarnessKeyEnv, SuiteDir string
	// ProviderURL is the base URL of an OpenAI- or Anthropic-compatible model API, for an
	// openai-compatible/ or anthropic-compatible/ model on OpenCode or Pi (-provider-url).
	ProviderURL             string
	JudgeModel, JudgeKeyEnv string
	// JudgeStrip, in a fix's runs, removes the candidate's words from a deliverable judge's
	// evidence (bundle.Strip), both arms alike; nil: nothing.
	JudgeStrip *bundle.Strip

	// Harness is the agent: "claude-code" (the default), "codex", "agy", "opencode", "pi",
	// "cursor" or "chat".
	Harness string

	// Reference plays each turn with the case's Reference scripts instead of an agent, for
	// validate -live: no harness and no model spend, the same world and checks.
	Reference bool
	// Noop, with Reference, runs the no-op agent in place of the case's scripts (calibration).
	Noop bool
	// Calibrate, with validate -live, also runs the no-op agent on each case and writes
	// calibration.json (ValidateLiveV).
	Calibrate bool

	// PricesFile is a JSON price table laid over the built-in one, for harnesses that report
	// tokens, not dollars (Codex, agy, OpenCode, Pi, Cursor, chat), and the judge: model -> {"input", "cached_input",
	// "output"} in US dollars per million tokens, and "web_search" per 1,000 searches (an entry
	// without it keeps the built-in model's). Without the run's model in either, its cost is
	// $0 (the notes say so), and a run with a spend cap is refused. Prices, when set, is the table
	// already read and confirmed (pinPrices), used in its place.
	PricesFile string
	Prices     *pricing.Custom

	// RunIndex is the run's index among runs of the same case in one invocation (measure's
	// RunReq.Index): with no Wording, the wording is RunIndex mod the count.
	RunIndex int
	// BudgetLeft, when budgetSet, is what's left of the suite's Budget for this run (measure's
	// share of the caps it counts toward).
	BudgetLeft float64
	BudgetSet  bool
	// VendorLeft, when vendorSet, is what's left of the vendor budgets across runs (the case's
	// CaseVendorUSD, the suite's VendorBudget) for this run (measure's share, from the ledger).
	VendorLeft float64
	VendorSet  bool
	// NoWebSearch turns the harness's own web search off where it can (a pick study's plain mode).
	NoWebSearch bool
	// Unpriced, when set, receives the model a turn of the run had no price for ("" when every
	// turn was priced): the run's spend is unknown.
	Unpriced *string
	// JudgeSel is the judge's provider and escalation, from flags.
	JudgeSel JudgeChoice
	// Sandbox is the Sandbox backend, from -Sandbox ("": sax.lock's, the suite's, docker).
	Sandbox string
	// Resources cap the agent's container, from -agent-Resources (zero: the defaults).
	Resources sandbox.Resources
	// Inbox is the Inbox provider, from -Inbox ("": sax.lock's, the suite's, mailpit).
	Inbox string
	// Store is the run storage, from -Store ("" or local: the run folder is where it's kept).
	Store string
	// Locks is where Exclusive's Locks are held, from -Locks ("" or local: this machine).
	Locks string
	// Locker is locks opened once for every case of a command (lockerOpen), so a lease's bucket
	// isn't opened again per case; without it each case opens locks itself.
	Locker lock.Locker
	// preflight checks the test accounts once, before the invocation's first run (sax-check
	// suite's); nil for none.
	preflight *preflightGate
	// TestKeys asks, once per invocation, about class: test keys that look live (TestKeys.Check),
	// before the preflight sends anything; nil: each run checks its own case afresh.
	TestKeys   *TestKeys
	LockerOpen bool
	// Live, from -allow-live (run, fix, validate -live), allows cases with Live credentials (real
	// money or real data).
	Live bool
	// Keyless, from run -Keyless, gives the agent the credentials as placeholders the proxy never
	// swaps, keylessCap requests to each one's scope (0: proxy.DefaultKeylessCap; tests set it).
	Keyless    bool
	KeylessCap int
	// NoReadyJudge (-no-ready-judge) leaves a keyless attempt's readiness to the facts: the
	// readiness judge isn't called, so no attempt is ready up to auth (a caller that judges
	// readiness itself, such as a hosted service, passes it).
	NoReadyJudge bool
	// Launcher, in tests, stands in for Docker.
	Launcher *runner.Launcher
	// Replay is sax fix's arm (fix.go): the cassette, and the candidate's pages and shims; or a
	// run's candidates (run -pages...), with no cassette.
	Replay *runner.Replay
	// Candidates are the candidate inputs the record lists (Candidates.go).
	Candidates []rec.Candidate
	// Revs gives the suite's revision the run records (nil: read for this run alone).
	Revs *srcscan.Revs
}

// Judge is the run's Judge options: an Anthropic Judge of a run whose harness's models are
// Anthropic's (Claude Code's) defaults to the harness's key variable; any other to its provider's
// variable.
func (o RunOptions) Judge(s *suite.Suite) JudgeOptions {
	jo := JudgeOptions{Model: o.JudgeModel, KeyEnv: o.JudgeKeyEnv, SuiteDir: o.SuiteDir, Choice: o.JudgeSel}
	if jo.KeyEnv == "" && harness.Of(cmp.Or(o.Harness, harness.Default)).ModelProvider == llm.Anthropic &&
		jo.Resolved(s).Provider == llm.Anthropic {
		jo.KeyEnv = o.HarnessKeyEnv
	}
	return jo
}

// RunSuiteCase runs one case end to end and judges it. The record and verdict are also written to
// the run folder as record.json and verdict.json.
func RunSuiteCase(ctx context.Context, s *suite.Suite, o RunOptions) (verdict.Run, *rec.Record, error) {
	if s.Case(o.Case) == nil {
		return verdict.Run{}, nil, fmt.Errorf("no case %q", o.Case)
	}
	return runCase(ctx, s, suite.CaseRef{ID: o.Case}, o)
}

// runCase runs the case ref names, which may be one the suite doesn't list (a pick study's run):
// it refuses what this build can't run, then hands internal/runner the case as the engine lowers
// it, plain data and its functions as hooks.
func runCase(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o RunOptions) (verdict.Run, *rec.Record, error) {
	id, skip := ref.ID, ""
	if ref.Pick != nil {
		id = ref.Pick.ID
	} else if c := s.Case(id); c != nil {
		skip = c.Skip
	}
	if o.RunDir == "" {
		return verdict.Run{}, nil, errors.New("a run folder is required")
	}
	if err := ctx.Err(); err != nil {
		return verdict.Run{}, nil, fmt.Errorf("case %s: not started: %w", id, err)
	}
	if err := s.Formats.Validate(); err != nil {
		return verdict.Run{}, nil, fmt.Errorf("case %s: not started: %w", id, err)
	}
	runDir, err := filepath.Abs(o.RunDir)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	o = o.WithHarnessDefaults()
	if _, ok := harness.CLI(o.Harness); !ok {
		return verdict.Run{}, nil, fmt.Errorf("unknown harness %q: %s", o.Harness, harness.AgentList())
	}
	if err := harness.CheckModel(o.Harness, o.Model); err != nil {
		return verdict.Run{}, nil, err
	}
	if err := harness.CheckProviderURL(o.Harness, o.Model, o.ProviderURL); err != nil {
		return verdict.Run{}, nil, err
	}
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	if skip != "" {
		return verdict.Run{}, nil, fmt.Errorf("case %s is skipped: %s", id, skip)
	}
	lock, err := saxlock.Read(o.SuiteDir)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	backendName := resolveSandbox(s, o.SuiteDir, o.Sandbox)
	backend, err := sandbox.Lookup(backendName)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	inboxSpec := ResolveInbox(s, o.SuiteDir, o.Inbox)
	if err := s.Engine.Refusals(ref, suite.RefusalInput{SuiteDir: o.SuiteDir, Harness: o.Harness, Live: o.Live, Backend: backend, Inbox: inboxSpec}); err != nil {
		return verdict.Run{}, nil, err
	}
	locker := o.Locker
	if !o.LockerOpen {
		if locker, err = openLocks(o.Locks); err != nil {
			return verdict.Run{}, nil, err
		}
	}
	if o.Replay.NeedsMounts() && !backend.Capabilities().ProxyMounts {
		return verdict.Run{}, nil, fmt.Errorf("case %s: the %s sandbox backend has no proxy mounts, which fix's cassette and -pages need", id, backend.Name())
	}
	jc := o.Judge(s).Resolved(s)
	judge, err := jc.Engine(runDir) // also for Drive, which may branch on a judged assertion
	if err != nil {
		return verdict.Run{}, nil, err
	}
	judge.Ready = readyJudgeFor(o.NoReadyJudge, false, "")
	prices, err := o.Prices.TableOr(o.PricesFile) // the judge's: the built-in table with -prices over it
	if err != nil {
		return verdict.Run{}, nil, err
	}
	judgeStart := judge.Usage()
	judged, err := judgeReady(s, ref, o.SuiteDir, id, judge)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	if !o.BudgetSet && s.Budget > 0 {
		o.BudgetLeft, o.BudgetSet = s.Budget, true
	}
	var jm *JudgeChoice
	if judged {
		jm = &jc
	}
	if o.Revs == nil {
		o.Revs = srcscan.NewRevs(o.SuiteDir)
	}
	base := runner.Spec{
		RunDir: runDir, SuiteDir: o.SuiteDir, SuiteRev: CaseRev(s, o.Revs, ref, o.SuiteDir),
		Harness: o.Harness, Model: o.Model, Image: o.Image, KeyEnv: o.HarnessKeyEnv, NoWebSearch: o.NoWebSearch, ProviderURL: o.ProviderURL,
		Formats: s.Formats, VendorLeft: o.VendorLeft, VendorLeftSet: o.VendorSet,
		Budget: s.Budget, BudgetLeft: o.BudgetLeft, BudgetSet: o.BudgetSet,
		InboxProvider: inboxSpec, Reference: o.Reference, Noop: o.Noop, PricesFile: o.PricesFile, Prices: o.Prices, Sandbox: backendName, Resources: o.Resources, Locks: locker,
		PostSessionNotes: func(r *rec.Record) []string {
			notes := LockNotes(lock, r, jm, o.Reference)
			if n := o.Revs.Note(id); n != "" {
				notes = append(notes, n)
			}
			return notes
		},
		Launcher: o.standIn(), Replay: o.Replay, Candidates: o.Candidates, Keyless: o.Keyless, KeylessCap: o.KeylessCap,
	}
	spec, hooks, err := s.Engine.RunSpec(ref, base, suite.RunInput{Ctx: ctx, Judge: judge, Wording: o.Wording, RunIndex: o.RunIndex})
	if err != nil {
		return verdict.Run{}, nil, err
	}
	if err := refuseUnpricedJudge(id, (judged || readyJudges(o.Keyless, judge)) && !o.Reference && (spec.USD > 0 || spec.BudgetSet), jc, prices); err != nil {
		return verdict.Run{}, nil, err
	}
	spec.Persona = jc.Persona(judge)
	hooks.Judge = func(ctx context.Context, rc *rec.Record, jh runner.JudgeHandle) verdict.Run {
		before := judge.Usage()
		v := s.Engine.Judge(ctx, ref, rc, suite.JudgeEnv{SuiteDir: o.SuiteDir, RunDir: jh.RunDir(), Secrets: jh.Secrets(), Redactor: jh.Redactor(), Judge: judge, Exec: jh.OfflineExec, Strip: o.JudgeStrip})
		if n := judgeNote(judge, before); n != "" {
			v.Notes = append(v.Notes, n)
		}
		return v
	}
	// Judging from Drive on (a persona's replies, Drive's conditions) is paid whether or not the
	// run is judged after: it's priced and added to the run's cost on every run, interrupted ones
	// too.
	hooks.Finalize = func(rc *rec.Record) []string {
		var notes []string
		if n := judgeSaveNote(judge); n != "" {
			notes = append(notes, n)
		}
		if u := judge.Usage().Since(judgeStart); u.Calls > 0 {
			rc.JudgeUSD, rc.JudgeUnpriced = JudgeSpend(u, prices)
			runner.AddCustomPrices(rc, o.Prices, usageModels(u)...)
			rc.CostUSD = rc.AgentUSD + rc.JudgeUSD
			notes = append(notes, judgeSpendNote(rc.JudgeUSD, rc.JudgeUnpriced))
		}
		return notes
	}
	if ref.Pick == nil { // a pick study's run holds no credential
		if err := o.keysThenPreflight(ctx, s, id); err != nil {
			return verdict.Run{}, nil, err
		}
	}
	res, err := runner.Run(ctx, spec, hooks)
	if err == nil {
		if res.Record != nil {
			warnRecord(os.Stderr, o.RunDir, res.Record)
		}
		err = putRun(ctx, o.Store, o.RunDir, runDir, res.Unredacted)
	}
	var refused *runner.Refusal
	if !errors.As(err, &refused) {
		err = measure.Failed(err) // the run started and couldn't be made or saved: exit 1
	}
	if o.Unpriced != nil {
		*o.Unpriced = res.Unpriced
	}
	return res.Verdict, res.Record, err
}

// standIn is the launcher standing in for Docker: the options' (a test's), else testHooks', else
// none.
func (o RunOptions) standIn() *runner.Launcher {
	if o.Launcher != nil {
		return o.Launcher
	}
	return TestHooks.Launcher
}

// WithHarnessDefaults fills the harness's defaults: its image and model (sax.lock's in the suite
// directory, else the built-in ones), its key variable, and the judge's model from sax.lock.
func (o RunOptions) WithHarnessDefaults() RunOptions {
	if o.Harness == "" {
		o.Harness = harness.Default
	}
	return o.ApplyLock().BuiltinDefaults()
}

// BuiltinDefaults fills the harness's built-in image, model and key variable.
func (o RunOptions) BuiltinDefaults() RunOptions {
	if o.Harness == "" {
		o.Harness = harness.Default
	}
	d := harness.DefaultsOf(o.Harness)
	o.Image = firstNonEmpty(o.Image, d.Image)
	o.Model = firstNonEmpty(o.Model, d.Model)
	o.HarnessKeyEnv = firstNonEmpty(o.HarnessKeyEnv, harness.KeyEnv(o.Harness, o.Model))
	return o
}

// SweepStale removes what runs that ended without their teardown (an older sax's, or one killed
// outright) left holding real values, noting each on w: their containers and networks on the
// daemon the docker CLI reaches, whoever started them (sandbox.SweepContainers, which never
// touches a live run's), and the proxy and MCP relay configs in the run folders under the
// command's -run-dir no run holds (runner.SweepStale). run, pick, fix and validate -live call it
// before they start. A daemon it can't reach is only noted; a file it couldn't remove stops the
// command.
func SweepStale(w io.Writer, runDir string) error {
	if _, err := exec.LookPath("docker"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		gone, err := SweepContainers(ctx)
		cancel()
		for _, n := range gone {
			fmt.Fprintf(w, "sax: removed %s: a container or network of a run that ended without its teardown\n", n)
		}
		if err != nil {
			fmt.Fprintf(w, "sax: checking Docker for a dead run's containers: %v\n", err)
		}
	}
	if runDir == "" {
		return nil
	}
	swept, err := runner.SweepStale(runDir)
	for _, f := range swept {
		fmt.Fprintf(w, "sax: removed %s: real values a run that ended without its teardown left\n", f)
	}
	if err != nil {
		return fmt.Errorf("checking -run-dir for stale proxy files (real values): %w", err)
	}
	return nil
}

// SweepContainers is sandbox.SweepContainers (tests replace it: they never touch a daemon).
var SweepContainers = sandbox.SweepContainers

// resourcesFlag is -agent-resources, the agent's container's limits.
func resourcesFlag(fs *flag.FlagSet, r *sandbox.Resources) {
	d := sandbox.DefaultResources
	fs.Func("agent-resources", fmt.Sprintf("raise or lift the agent's container's limits: memory=16g,pids=8192,cpus=8,disk=64g, any of them, \"none\" for no limit (default: memory=%dg,pids=%d,cpus=%g,disk=%dg, disk where the sandbox can cap it; a heavy build may need more)",
		d.Memory>>30, d.PIDs, d.CPUs, d.Disk>>30), func(s string) error {
		v, err := sandbox.ParseResources(s)
		*r = v
		return err
	})
}

// warnRecord says on w what a run's record holds that a person should see: values that looked
// like unregistered secrets (warnUnregistered), and the proxy's blocks of the harness's own
// traffic (measure.WarnHarnessBlocked).
func warnRecord(w io.Writer, dir string, r *rec.Record) {
	warnUnregistered(w, dir, r.UnrecognizedSecrets)
	measure.WarnHarnessBlocked(w, dir, r)
}

// keysThenPreflight asks about case id's class: test keys that look live (TestKeys: the
// invocation's, else afresh), then runs the preflight, before a run's first request.
func (o RunOptions) keysThenPreflight(ctx context.Context, s *suite.Suite, id string) error {
	tk := o.TestKeys
	if tk == nil {
		tk = NewTestKeys()
	}
	if err := tk.Check(ctx, s, []string{id}, o.Keyless); err != nil {
		return err
	}
	return o.preflight.check(ctx)
}
