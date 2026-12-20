package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/spendplan"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// A plan's spend cap (-plan, created with -plan-usd; package spendplan): run, fix and pick under
// one number a person set for several commands. Under a plan a command is capped at what's left
// of it (or its -max-usd, the lower), never asks on a terminal and takes no -yes, and is refused
// when what the plan was approved for changed: the config, the price table, a harness's model, the
// judge or the classifier; or when the plan's spend is unknown, or its money spent.

// PlanFlags are -plan and -plan-usd.
type PlanFlags struct {
	Path string
	USD  float64
}

// Flags registers -plan and -plan-usd.
func (p *PlanFlags) Flags(fs *flag.FlagSet) {
	fs.StringVar(&p.Path, "plan", "", "a plan file: one spend cap for several commands, set by the person (created with -plan-usd); the command is capped at what's left of it, and refused when the plan's config, price table, models, judge or classifier differ from this command's, or its money is spent")
	fs.Func("plan-usd", "with -plan, create the plan with this many US dollars: the person's number for every command under it", func(v string) error {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f > 0) || math.IsInf(f, 0) {
			return fmt.Errorf("-plan-usd %q: want a number of US dollars over 0", v)
		}
		p.USD = f
		return nil
	})
}

// configID is the identity of what s runs, for a plan: the suite's ConfigID when its program set
// one, else a hash of its cases (each one's CaseHash), its pick studies and budgets, and sax.lock.
func configID(s *suite.Suite, suiteDir string) (string, error) {
	if s.ConfigID != "" {
		return s.ConfigID, nil
	}
	h := sha256.New()
	fmt.Fprintf(h, "go-suite\n%v %v\n", s.Budget, s.VendorBudget)
	revs := srcscan.NewRevs(suiteDir)
	for _, c := range s.Cases {
		r := CaseRev(s, revs, suite.CaseRef{ID: c.ID}, suiteDir)
		if r == nil || r.CaseHash == "" {
			return "", fmt.Errorf("-plan: case %s's revision can't be read, so a change to it couldn't be told", c.ID)
		}
		fmt.Fprintf(h, "case %q %s\n", c.ID, r.CaseHash)
	}
	picks, err := json.Marshal(s.Picks)
	if err != nil {
		return "", err
	}
	h.Write(picks)
	lock, err := os.ReadFile(filepath.Join(suiteDir, saxlock.Name))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	h.Write([]byte("\nsax.lock\n"))
	h.Write(lock)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// FileHash is the hash of a file's bytes, "" for no file: the -prices table a plan was approved
// with.
func FileHash(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// JudgeIdentity is a judge's or classifier's flags as given, for a plan: "" for the defaults.
func JudgeIdentity(parts ...string) string {
	return strings.TrimRight(strings.Join(parts, "/"), "/") // "anthropic/m" whether or not an empty escalation follows
}

// flagValue is the value fs's flag name was given, "" when it wasn't.
func flagValue(fs *flag.FlagSet, name string) string {
	v := ""
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			v = f.Value.String()
		}
	})
	return v
}

// judgeID is a command's judge flags as given (JudgeIdentity).
func judgeID(fs *flag.FlagSet) string {
	return JudgeIdentity(flagValue(fs, "judge-provider"), flagValue(fs, "judge-model"), flagValue(fs, "judge-escalate"))
}

// planRun is a command under a plan: its cap, its hold once its runs start, and what they spent.
type planRun struct {
	req     spendplan.Request
	capUSD  float64
	hold    *spendplan.Hold
	mu      sync.Mutex
	spent   float64
	unknown string
}

// startPlan checks a command against its plan (-plan) before anything else runs, and puts the
// plan's cap in cost: -max-usd at most what's left, no -yes, no question on a terminal. nil, nil
// without -plan. live is -allow-live: a live key never runs under a plan.
func startPlan(ctx context.Context, w io.Writer, pf PlanFlags, cost *CostFlags, id spendplan.Identity, pricesFile, summary string, live bool) (*planRun, error) {
	if pf.Path == "" {
		if pf.USD > 0 {
			return nil, errors.New("-plan-usd goes with -plan, the plan file it creates")
		}
		return nil, nil
	}
	if err := unpricedAgents(id.Agents, pricesFile); err != nil {
		return nil, err
	}
	switch {
	case cost.Yes:
		return nil, &spendplan.Refused{Msg: "-yes under a plan: a command over what's left of the plan, or partly unknown, goes back to the person"}
	case live:
		return nil, &spendplan.Refused{Msg: "-allow-live under a plan: a live key is the person's to allow for each command, with its own cap, outside a plan"}
	case cost.MaxSet && cost.MaxUSD <= 0:
		return nil, errors.New("-max-usd 0 under a plan lets nothing run: leave -max-usd out to use what's left of the plan")
	}
	req := spendplan.Request{Path: pf.Path, Create: pf.USD, ID: id, Summary: summary}
	if cost.MaxSet {
		req.MaxUSD = cost.MaxUSD
	}
	capUSD, line, err := spendplan.Peek(ctx, req)
	if line != "" {
		fmt.Fprintln(w, line)
	}
	if err != nil {
		return nil, err
	}
	cost.MaxUSD, cost.MaxSet, cost.NoConfirm = capUSD, true, true
	p := &planRun{req: req, capUSD: capUSD}
	cost.reserve = func(est float64) error { return p.reserve(ctx, est) }
	return p, nil
}

// reserve records the command's cap as held in the plan before its runs start; est is its
// estimate, refused when another command took what it needed meanwhile.
func (p *planRun) reserve(ctx context.Context, est float64) error {
	if p == nil || p.hold != nil {
		return nil
	}
	h, err := spendplan.Reserve(ctx, p.req, p.capUSD, est)
	p.hold = h
	return err
}

// add counts a run's spend toward the plan; unknown says why part of it is unknown.
func (p *planRun) add(usd float64, unknown string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.spent += usd
	if p.unknown == "" {
		p.unknown = unknown
	}
}

// meter wraps run so each run's spend counts toward the plan: its agent's and its judges'; a run
// whose spend is unknown, or that ended after it started without its record, makes the plan's
// unknown.
func (p *planRun) meter(run runFunc) runFunc {
	if p == nil {
		return run
	}
	return func(ctx context.Context, s *suite.Suite, o RunOptions) (verdict.Run, *rec.Record, error) {
		model := ""
		if o.Unpriced == nil {
			o.Unpriced = &model
		}
		v, r, err := run(ctx, s, o)
		unknown := ""
		switch {
		case r != nil && (r.AgentSpendUnknown() || r.JudgeUnpriced != "" || *o.Unpriced != ""):
			unknown = "case " + o.Case + ": a model with no price, a turn that didn't report its spend, or a model call the proxy couldn't meter"
		case r == nil && err != nil && !refusedBefore(err):
			unknown = "case " + o.Case + ": a run ended without its record, so its spend wasn't saved"
		}
		if r != nil {
			p.add(r.AgentUSD+r.JudgeUSD, unknown)
		} else {
			p.add(0, unknown)
		}
		return v, r, err
	}
}

// refusedBefore says err refused a run before it started, nothing spent: a refusal, or a usage
// error (Main's exit 2; a run that started and couldn't finish or be saved is a RunFailed, 1).
func refusedBefore(err error) bool {
	var mr *measure.Refused
	var rr *runner.Refusal
	return errors.As(err, &mr) || errors.As(err, &rr) || ExitCode(err) == 2
}

// settle records what the command spent in the plan, and prints the plan's line. A command that
// failed after its runs started (err not a refusal or a cap's stop) or panicked is settled as
// unknown.
func (p *planRun) settle(w io.Writer, err error) {
	if p == nil || p.hold == nil {
		return
	}
	p.mu.Lock()
	spent, unknown := p.spent, p.unknown
	p.mu.Unlock()
	var cs *measure.CapStopped
	if unknown == "" && err != nil && !refusedBefore(err) && !errors.As(err, &cs) && ExitCode(err) == 1 {
		unknown = "the command failed after its runs started: " + err.Error()
	}
	line, serr := p.hold.Settle(spent, unknown)
	if serr != nil {
		fmt.Fprintln(os.Stderr, "sax:", serr)
		return
	}
	fmt.Fprintln(w, line)
}

// settleOnPanic settles a command that panicked as unknown, then panics on.
func (p *planRun) settleOnPanic() {
	if r := recover(); r != nil {
		if p != nil && p.hold != nil {
			p.add(0, fmt.Sprintf("the command ended abnormally: %v", r))
			p.settle(os.Stderr, nil)
		}
		panic(r)
	}
}

// planCode is the exit code of a plan's refusal: 3 for its money (a cap's), 2 for a hard stop.
func planCode(err error) int {
	var r *spendplan.Refused
	if errors.As(err, &r) && r.Cap {
		return exitCostRefused
	}
	return 2
}

// agentsOf are the "harness=model" pairs a command runs, each model as its runs resolve it
// (-model, else sax.lock's, else the harness's default).
func agentsOf(suiteDir string, harnesses []string, models map[string]string) []string {
	var out []string
	for _, h := range harnesses {
		m := RunOptions{Harness: h, SuiteDir: suiteDir, Model: models[h]}.WithHarnessDefaults().Model
		out = append(out, h+"="+measure.RunModel(h, m))
	}
	return out
}

// planIdentity is a run's or fix's identity for its plan.
func planIdentity(s *suite.Suite, o RunOptions, judge string, harnesses []string, models map[string]string) (spendplan.Identity, error) {
	cfg, err := configID(s, o.SuiteDir)
	if err != nil {
		return spendplan.Identity{}, err
	}
	prices, err := FileHash(o.PricesFile)
	if err != nil {
		return spendplan.Identity{}, err
	}
	return spendplan.Identity{Config: cfg, Prices: prices, Agents: agentsOf(o.SuiteDir, harnesses, models), Judge: &judge}, nil
}

// held reserves the command's cap in its plan before its runs start, when its estimate's check
// (CostCheck.Reserve) didn't, saying why on stderr when it can't: its exit code, 0 when its runs
// may start (or there's no plan).
func (p *planRun) held(ctx context.Context, est float64) int {
	if p == nil {
		return 0
	}
	if err := p.reserve(ctx, est); err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return planExitOf(err)
	}
	return 0
}

// runPlan starts run's plan (startPlan) from its flags: its harnesses and models, judge flags and
// -allow-live. nil without -plan; a non-zero exit code when refused.
func runPlan(ctx context.Context, s *suite.Suite, o RunOptions, fs *flag.FlagSet, pf PlanFlags, cost *CostFlags) (*planRun, int) {
	if pf.Path == "" && pf.USD == 0 {
		return nil, 0
	}
	hs := measure.SplitList(cmp.Or(o.Harness, harness.Default))
	models, err := measure.PerHarness("model", o.Model, hs)
	var id spendplan.Identity
	if err == nil {
		id, err = planIdentity(s, o, judgeID(fs), hs, models)
	}
	var pr *planRun
	if err == nil {
		pr, err = startPlan(ctx, os.Stdout, pf, cost, id, o.PricesFile, fs.Name(), o.Live)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax:", err)
		return nil, planExitOf(err)
	}
	return pr, 0
}

// pickPlan starts pick's plan (startPlan): its harnesses and models (-runners' pairs, else
// -harness and -model) and its classifier flags. nil without -plan; -reclassify takes none.
func pickPlan(ctx context.Context, s *suite.Suite, o PickOptions, pf PlanFlags, cost *CostFlags) (*planRun, error) {
	if pf.Path == "" && pf.USD == 0 {
		return nil, nil
	}
	if o.Reclassify != "" {
		return nil, errors.New("pick -reclassify takes no -plan: give it its own -max-usd")
	}
	cfg, err := configID(s, o.SuiteDir)
	if err != nil {
		return nil, err
	}
	prices, err := FileHash(o.PricesFile)
	if err != nil {
		return nil, err
	}
	agents := agentsOf(o.SuiteDir, o.Harnesses, o.Models)
	if o.Runners != nil {
		agents = nil
		for _, r := range o.Runners {
			agents = append(agents, r.Harness+"="+measure.RunModel(r.Harness, r.Model))
		}
	}
	classifier := JudgeIdentity(o.ClassifierProvider, o.ClassifierModel)
	return startPlan(ctx, os.Stdout, pf, cost, spendplan.Identity{Config: cfg, Prices: prices, Agents: agents, Classifier: &classifier}, o.PricesFile, "pick", false)
}

// unpricedAgents refuses, under a plan, a harness and model ("harness=model") whose spend sax can't
// price (the built-in table with pricesFile over it): which model to run is the person's to decide.
// A harness that reports its own dollars (Claude Code) needs no price.
func unpricedAgents(agents []string, pricesFile string) error {
	prices, err := pricing.Table(pricesFile)
	if err != nil {
		return err
	}
	for _, a := range agents {
		h, m, _ := strings.Cut(a, "=")
		if d, _ := harness.Lookup(h); d.SelfPriced {
			continue
		}
		if _, ok := measure.ModelPrice(prices, m); !ok || m == "" {
			return &spendplan.Refused{Msg: fmt.Sprintf("under a plan, sax prices every model, and %s's model %q has no price: which model to run is the person's to decide", h, m)}
		}
	}
	return nil
}
