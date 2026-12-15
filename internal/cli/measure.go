package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// This file translates between sax and internal/measure, which never imports sax: the suite's
// metadata and pick studies as plain data, and the runs measurement asks for as runSuiteCase calls.

// Measured is what measurement knows of the suite.
func Measured(s *suite.Suite) measure.Suite {
	ms := measure.Suite{Budget: s.Budget, VendorBudget: s.VendorBudget, Docs: s.Docs, PageSources: s.PageSources,
		Formats: s.Formats, Product: s.Product, Studies: s.Picks}
	for _, c := range s.Cases {
		ms.Cases = append(ms.Cases, c.CaseMeta)
	}
	return ms
}

// MeasuredIn is measured with the suite's package directory, which the cases' Sources are
// relative to.
func MeasuredIn(s *suite.Suite, suiteDir string) measure.Suite {
	ms := Measured(s)
	ms.Dir = suiteDir
	ms.Revision = revsByID(s, srcscan.NewRevs(suiteDir), suiteDir)
	return ms
}

// CaseRev is a case's revision as a run records it: the suite's commit and the case's hash (the
// engine's CaseHash), from revs, which reads the suite's source and git revision once.
func CaseRev(s *suite.Suite, revs *srcscan.Revs, ref suite.CaseRef, suiteDir string) *rec.SuiteRev {
	id := ref.ID
	if ref.Pick != nil {
		id = ref.Pick.ID
	}
	return revs.Of(id, func(src *srcscan.Pkg) (string, error) {
		h, _, err := s.Engine.CaseHash(ref, suiteDir, src)
		return h, err
	})
}

// revsByID is the revision of the suite's case id, for measurement (nil for a case it doesn't
// have).
func revsByID(s *suite.Suite, revs *srcscan.Revs, suiteDir string) func(id string) *rec.SuiteRev {
	return func(id string) *rec.SuiteRev {
		if s.Case(id) == nil {
			return nil
		}
		return CaseRev(s, revs, suite.CaseRef{ID: id}, suiteDir)
	}
}

// selectCases returns the selected cases that run and those skipped (Case.Skip), in suite order.
func selectCases(s *suite.Suite, sel measure.Selection, suiteDir string) (run, skipped []suite.CaseInfo, err error) {
	ri, si, err := MeasuredIn(s, suiteDir).Select(sel)
	if err != nil {
		return nil, nil, err
	}
	return casesAt(s, ri), casesAt(s, si), nil
}

func casesAt(s *suite.Suite, at []int) []suite.CaseInfo {
	var out []suite.CaseInfo
	for _, i := range at {
		out = append(out, s.Cases[i])
	}
	return out
}

type runFunc func(context.Context, *suite.Suite, RunOptions) (verdict.Run, *rec.Record, error)

// CaseRuns makes measurement's case runs with run (runSuiteCase, or a test's stand-in): o, with the
// run's case, folder, index and budget share and, for repeats, its harness, model, image and key
// variable.
func CaseRuns(s *suite.Suite, o RunOptions, run runFunc) measure.RunFunc {
	if o.Revs == nil {
		o.Revs = srcscan.NewRevs(o.SuiteDir)
	}
	return func(ctx context.Context, q measure.RunReq) (measure.Result, error) {
		co := o
		co.Case, co.RunDir, co.RunIndex = q.Case, q.RunDir, q.Index
		co.BudgetLeft, co.BudgetSet = q.BudgetLeft, q.BudgetSet
		co.VendorLeft, co.VendorSet = q.VendorLeft, q.VendorSet
		if q.Harness != "" {
			co.Harness, co.Model, co.Image, co.HarnessKeyEnv = q.Harness, q.Model, q.Image, q.KeyEnv
		}
		model := ""
		co.Unpriced = &model
		v, r, err := run(ctx, s, co)
		return measure.Result{Verdict: v, Record: r, Unpriced: model}, err
	}
}

// PickOptions configures sax pick.
type PickOptions struct {
	RunDir, SuiteDir string
	Study            string   // "" for every study
	Modes            []string // -mode: the modes to run (measure.PickModes); nil for every mode the studies enable
	Harnesses        []string // default claude-code
	// Per harness: the model, image and harness key variable (defaults as for run).
	Models, Images, KeyEnvs map[string]string
	// Runners are -runners' harness and model pairs (each Runner's Model alone set), in place of
	// Harnesses and Models: each pair's runs at its model, whatever sax.lock's; its image and key
	// variable as its harness's (Images, KeyEnvs, sax.lock's image, the built-ins).
	Runners []measure.Runner
	// The classifier: its provider, model and key (ResolveClassifier: flags, sax.lock's classifier,
	// the default; never the judge's). The key defaults to the provider's variable.
	ClassifierProvider, ClassifierModel, ClassifierKeyEnv string
	PricesFile                                            string        // as run's -prices; also prices memory-baseline calls
	Prices                                                *price.Custom // as run's: PricesFile read and confirmed, used in its place
	Parallel                                              int

	Sandbox    string            // -sandbox: the agent runs' backend
	Resources  sandbox.Resources // -agent-resources: the agent's container's limits
	History    []string          // -history: folders of saved runs, for the cost estimate
	Cost       measure.CostCheck // -max-usd and -yes: the refusal past a spending cap
	Reclassify string            // with -reclassify, -run-dir: the pick run folder whose saved answers are classified again

	// tests
	Classify measure.Classifier
	Agent    func(ctx context.Context, s *suite.Suite, ref suite.CaseRef, o RunOptions) (verdict.Run, *rec.Record, error)
	Memory   measure.MemoryCaller
}

// RunPicks runs a suite's pick studies (all, or o.Study) and writes pick.json and the runs'
// folders under o.RunDir: <study>/<prompt>/<harness>/<mode>/<i>/. Each harness's model, image and
// key variable are resolved here, as for run.
func RunPicks(ctx context.Context, w io.Writer, s *suite.Suite, o PickOptions) (measure.PickResult, error) {
	o = o.withTestHooks()
	if !o.Cost.EstimateOnly { // an estimate runs nothing, so there's nothing to sweep for
		if err := SweepStale(os.Stderr, o.RunDir); err != nil { // diagnostics: stderr
			return measure.PickResult{}, err
		}
	}
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	harnesses := o.Harnesses
	if len(harnesses) == 0 && o.Runners == nil {
		harnesses = []string{harness.Default}
	}
	defaults := map[string]measure.HarnessDefaults{}
	for _, h := range harnesses {
		defaults[h] = harnessDefaults(h, pickRunOptions(o, h))
	}
	var runners []measure.Runner
	if o.Runners != nil {
		runners = []measure.Runner{}
		for _, r := range o.Runners {
			runners = append(runners, measure.Runner{Harness: r.Harness, HarnessDefaults: harnessDefaults(r.Harness, pairRunOptions(o, r.Harness, r.Model))})
		}
	}
	agent := o.Agent
	if agent == nil {
		agent = runCase
	}
	cc, err := pickClassifier(o)
	if err != nil {
		return measure.PickResult{}, err
	}
	return measure.RunPicks(ctx, w, measure.PickConfig{
		RunDir: o.RunDir, Study: o.Study, Modes: o.Modes, Harnesses: harnesses, Agents: harness.Agents(), Defaults: defaults, Runners: runners,
		ClassifierProvider: cc.Provider, ClassifierModel: cc.Model, ClassifierKeyEnv: o.ClassifierKeyEnv,
		PricesFile: o.PricesFile, Prices: o.Prices, Parallel: o.Parallel, WebSearch: harness.WebSearch,
		Product: s.Product, Studies: s.Picks, Budget: s.Budget, Formats: s.Formats,
		Agent: PickAgent(s, o, agent), Classify: o.Classify, Memory: o.Memory, History: o.History, Cost: o.Cost,
		LockDir: lockPickDir,
	})
}

// pickRunOptions are harness h's pick runs' model, image and key variable: each as o gives it, else
// sax.lock's, else the harness's built-in one; the model, with none given, the harness's pick model
// (harness.PickModel) before its built-in one.
func pickRunOptions(o PickOptions, h string) RunOptions {
	ro := RunOptions{Harness: h, SuiteDir: o.SuiteDir, Model: o.Models[h], Image: o.Images[h], HarnessKeyEnv: o.KeyEnvs[h]}.ApplyLock()
	ro.Model = harness.PickModel(h, ro.Model)
	return ro.BuiltinDefaults()
}

// pairRunOptions are a -runners pair's options: its model, whatever sax.lock's, and its harness's
// image and key variable as pickRunOptions gives them (the key variable the pair's model's, unless
// -harness-key-env names one).
func pairRunOptions(o PickOptions, h, model string) RunOptions {
	return RunOptions{Harness: h, SuiteDir: o.SuiteDir, Model: model, Image: o.Images[h], HarnessKeyEnv: o.KeyEnvs[h]}.ApplyLock().BuiltinDefaults()
}

// harnessDefaults are ro's model, image and key variable for measurement.
func harnessDefaults(h string, ro RunOptions) measure.HarnessDefaults {
	d := measure.HarnessDefaults{Model: ro.Model, Image: ro.Image, KeyEnv: ro.HarnessKeyEnv}
	d.APIModel = harness.APIModel(h, ro.Model) // agy's: the memory baseline calls the Gemini API by its name
	return d
}

// ReclassifyPicks classifies the saved answers in o.reclassify again with the suite's current
// studies and the judge's model, and rewrites its pick.json: no agent runs.
func ReclassifyPicks(ctx context.Context, w io.Writer, s *suite.Suite, o PickOptions) (measure.PickResult, error) {
	o = o.withTestHooks()
	if o.SuiteDir == "" {
		o.SuiteDir = "."
	}
	cc, err := pickClassifier(o)
	if err != nil {
		return measure.PickResult{}, err
	}
	return measure.Reclassify(ctx, w, measure.PickConfig{
		RunDir: o.Reclassify, Study: o.Study, ClassifierProvider: cc.Provider, ClassifierModel: cc.Model, ClassifierKeyEnv: o.ClassifierKeyEnv,
		PricesFile: o.PricesFile, Prices: o.Prices, Product: s.Product, Studies: s.Picks, Budget: s.Budget, Formats: s.Formats,
		Classify: o.Classify, Cost: o.Cost, LockDir: lockPickDir,
	})
}

// pickClassifier is the classifier a pick or -reclassify uses (ResolveClassifier): sax.lock must
// read (its classifier would silently fall back to the default), and the provider must write text.
func pickClassifier(o PickOptions) (ClassifierChoice, error) {
	if _, err := saxlock.Read(o.SuiteDir); err != nil {
		return ClassifierChoice{}, err
	}
	cc := ResolveClassifier(o.SuiteDir, ClassifierChoice{Provider: o.ClassifierProvider, Model: o.ClassifierModel})
	if l, _ := saxlock.Read(o.SuiteDir); o.ClassifierProvider == "" && o.ClassifierModel == "" && l != nil && l.Classifier == nil &&
		(l.Judge.Provider != "" || l.Judge.Model != "" && l.Judge.Model != cc.Model) {
		// Before the classifier had its own setting, sax.lock's judge chose it.
		fmt.Fprintf(os.Stderr, "sax: the pick classifier is %s/%s, not sax.lock's judge (its own setting now: -classifier-model, or sax.lock's \"classifier\")\n", cc.Provider, cc.Model)
	}
	if o.Classify == nil && llm.DecisionOnly(cc.Provider) {
		return cc, fmt.Errorf("the pick classifier writes text, which the %s provider doesn't: choose -classifier-provider %s", cc.Provider, strings.Join(TextProviders(), ", "))
	}
	return cc, nil
}

// lockPickDir claims a pick run folder for one pick or -reclassify, as a run claims its folder
// (runner.LockRunDir): a second one on it is refused. create makes it first.
func lockPickDir(dir string, create bool) (func(), error) {
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	return runner.LockRunDir(dir)
}

// withTestHooks fills the classifier and memory baseline the options leave nil from testHooks.
func (o PickOptions) withTestHooks() PickOptions {
	if o.Classify == nil {
		o.Classify = TestHooks.Classify
	}
	if o.Memory == nil {
		o.Memory = TestHooks.Memory
	}
	return o
}

// PickAgent runs a pick study's agent run as a case the suite doesn't list: the prompt as its one
// wording, one turn, an empty workspace, no credentials and no checks.
func PickAgent(s *suite.Suite, o PickOptions, run func(context.Context, *suite.Suite, suite.CaseRef, RunOptions) (verdict.Run, *rec.Record, error)) measure.AgentRunFunc {
	return func(ctx context.Context, q measure.AgentReq) (measure.Result, error) {
		ro := RunOptions{Case: q.ID, RunDir: q.RunDir, Harness: q.Harness, SuiteDir: o.SuiteDir, PricesFile: o.PricesFile, Prices: o.Prices,
			Model: q.Model, Image: q.Image, HarnessKeyEnv: q.KeyEnv}.WithHarnessDefaults()
		ro.Sandbox, ro.Resources = o.Sandbox, o.Resources
		ro.BudgetLeft, ro.BudgetSet = q.BudgetLeft, q.BudgetSet
		ro.NoWebSearch = q.NoWebSearch
		unpriced := ""
		ro.Unpriced = &unpriced
		v, r, err := run(ctx, s, suite.CaseRef{Pick: &q}, ro)
		return measure.Result{Verdict: v, Record: r, Unpriced: unpriced}, err
	}
}
