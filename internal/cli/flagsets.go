package cli

// Each command's flags, registered by a pure function: the command parses them, and a wrapper
// (sax-check) reads the same definitions without running the command (CommandFlagSet), so it
// parses a forwarded command line exactly as the command will. Registering a flag opens nothing,
// reads nothing and starts nothing; what a flag's value names is checked only by the command,
// after its parse (unlinkedFlags).

import (
	"flag"
	"strings"
	"time"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/mcpauth"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
)

// CommandFlagSet is the flag set of Main's command name (as Commands lists it: run, not test),
// as the command defines it, with nothing run: ok false for a name that isn't a command. Its
// values go nowhere a command reads; it's for reading a command line as the command will.
func CommandFlagSet(name string) (*flag.FlagSet, bool) {
	reg, ok := flagRegistrars[name]
	if !ok {
		return nil, false
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	reg(fs)
	return fs, true
}

// flagRegistrars register each command's flags on a flag set of its own.
var flagRegistrars = map[string]func(*flag.FlagSet){
	"list":     func(fs *flag.FlagSet) { new(listFlags).register(fs) },
	"validate": func(fs *flag.FlagSet) { new(validateFlags).register(fs) },
	"report":   func(fs *flag.FlagSet) { new(reportFlags).register(fs) },
	"pick":     func(fs *flag.FlagSet) { new(pickFlags).register(fs) },
	"judge":    func(fs *flag.FlagSet) { new(judgeCmdFlags).register(fs) },
	"run":      func(fs *flag.FlagSet) { new(runCmdFlags).register(fs) },
	"fix":      func(fs *flag.FlagSet) { new(fixFlags).register(fs) },
	"mcp-auth": func(fs *flag.FlagSet) { new(mcpAuthFlags).register(fs) },
	"manifest": func(fs *flag.FlagSet) { new(manifestFlags).register(fs) },
	"pin":      func(fs *flag.FlagSet) { new(pinFlags).register(fs) },
	"accept":   func(fs *flag.FlagSet) { new(acceptFlags).register(fs) },
}

// listFlags are list's flags.
type listFlags struct {
	sel      measure.Selection
	suiteDir *string
}

func (f *listFlags) register(fs *flag.FlagSet) {
	f.sel.Flags(fs)
	f.suiteDir = fs.String("suite-dir", ".", "the suite's package directory (the cases' Sources are relative to it)")
}

// validateFlags are validate's flags.
type validateFlags struct {
	judges, live, verbose, allowLive, calibrate                                 *bool
	model, keyEnv, runDir, caseID, suiteDir, image, sandbox, inbox, harnessList *string
	jsel                                                                        *judgeFlagSet
}

func (f *validateFlags) register(fs *flag.FlagSet) {
	f.judges = fs.Bool("judges", false, "also grade judged assertions on the empty record and their Examples (a small model spend)")
	f.model = fs.String("judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	f.keyEnv = fs.String("judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	f.jsel = judgeFlags(fs)
	f.live = fs.Bool("live", false, "also run each case's Reference against the real product, in place of an agent, and require it to pass")
	f.runDir = fs.String("run-dir", "", "with -live: a folder for the reference runs (one subfolder per case)")
	f.caseID = fs.String("case", "", "with -live: only this case")
	f.suiteDir = fs.String("suite-dir", ".", "the suite's package directory")
	f.image = fs.String("image", "", "with -live: the image the reference scripts run in (default: sax.lock's Claude Code image, else the built-in one)")
	f.verbose = fs.Bool("v", false, "with -live: print every case's checklist, with every judge reason and requirement description")
	f.allowLive = fs.Bool("allow-live", false, "with -live: also run cases whose credentials are Live (real money or real data); refused otherwise")
	f.calibrate = fs.Bool("calibrate", false, "with -live: also run the no-op agent on each case (it answers and does nothing; no proving check may hold for it), and write calibration.json in -run-dir and the suite's folder: calibrated when every case's no-op run proves nothing and its reference passes")
	f.sandbox = fs.String("sandbox", "", "the sandbox backend to check the cases against: "+strings.Join(sandbox.Backends(), ", ")+" (default: sax.lock's, else the suite's, else docker)")
	f.inbox = fs.String("inbox", "", inboxFlagUsage("the inbox provider to check the cases against"))
	f.harnessList = fs.String("harness", "", "the harnesses to check the cases against, comma-separated: "+harness.AgentList()+" (default: the ones sax.lock pins)")
}

// reportFlags are report's flags.
type reportFlags struct {
	o                 measure.ReportOptions
	suiteDir          *string
	failures, compare *bool
	storeSpec         string
}

func (f *reportFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.o.GroupBy, "group", "case", "group runs by case, harness, model, wording or any case label")
	fs.BoolVar(&f.o.JSON, "json", false, "print JSON")
	fs.BoolVar(&f.o.Verbose, "v", false, "print the checklist in detail: each assertion's kind, source and full description, assertions that never applied, each metric's mean, median and range, and each harness's cost and tokens")
	fs.StringVar(&f.o.Runs, "runs", "", "write each case run's values as JSON Lines to this file (- for stdout, in place of the report): case, harness, model, wording, folder, suite revision, outcome, cost, and assertions and metrics by name")
	f.suiteDir = fs.String("suite-dir", ".", "the suite's package directory, where calibration.json is read from (sax validate -live -calibrate writes it)")
	f.failures = fs.Bool("failures", false, "print the evidence behind failed requirements and checks in place of the report: per case, a table of what failed per harness, then each failing assertion with up to 5 sample runs: what it matched or the run's last failed requests and commands, a grading command's outcome, the judge's reason, the reply and the run's files; at most 32 KiB, redacted (-v adds each row's description; -json for JSON)")
	f.compare = fs.Bool("compare", false, "compare two run folders, <base> <candidate>: per case and harness, each assertion's passes in both (k/n) and whether it went up or down: Fisher's exact test, Holm-adjusted over every row compared (-json for JSON, with each row's interval and adjusted p-value)")
	storeFlag(fs, &f.storeSpec, "where the runs are kept")
}

// pickFlags are pick's flags.
type pickFlags struct {
	o                                               PickOptions
	modes, harnesses, model, runners, image, keyEnv *string
	cf                                              ClassifierFlags
	confirmPrices                                   *string
	history                                         StringList
	reclassify                                      *bool
	cost                                            CostFlags
	pf                                              PlanFlags
}

func (f *pickFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.o.Study, "study", "", "only this pick study")
	f.modes = fs.String("mode", "", "only these modes, comma-separated: "+strings.Join(measure.PickModes, ", ")+" (default: every mode each study enables)")
	fs.StringVar(&f.o.RunDir, "run-dir", "", "folder for the runs and pick.json")
	fs.StringVar(&f.o.SuiteDir, "suite-dir", ".", "the suite's package directory")
	f.harnesses = fs.String("harness", harness.Default, "the agents, comma-separated: "+harness.AgentList())
	f.model = fs.String("model", "", "the model, or harness=model,... (default: sax.lock's, else the harness's: agy's pick runs use gemini-helium-medium)")
	f.runners = fs.String("runners", "", "harness and model pairs, harness=model,..., in place of -harness and -model: each pair runs at its model, whatever sax.lock's, a harness with several models in cells of their own")
	f.image = fs.String("image", "", "the agent image, or harness=image,...")
	f.keyEnv = fs.String("harness-key-env", "", "the harness key variable, or harness=variable,... (also the memory baseline's key)")
	f.cf.Register(fs, "the classifier's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	f.confirmPrices = pricesFlags(fs, &f.o.PricesFile, "a JSON price table (USD per million tokens) laid over the built-in one, for "+joinAnd(tokenPricedTitles())+" runs, memory-baseline calls and the classifier")
	fs.IntVar(&f.o.Parallel, "parallel", 1, "runs at once")
	sandboxFlag(fs, &f.o.Sandbox)
	resourcesFlag(fs, &f.o.Resources)
	fs.Var(&f.history, "history", "a folder of saved pick runs, for the cost estimate (repeatable)")
	f.reclassify = fs.Bool("reclassify", false, "classify -run-dir's saved answers again with the suite's current studies (no agent runs) and rewrite its pick.json")
	f.cost.Flags(fs)
	f.pf.Flags(fs)
}

// judgeCmdFlags are judge's flags.
type judgeCmdFlags struct {
	caseID, runDir *string
	o              JudgeOptions
	jsel           *judgeFlagSet
}

func (f *judgeCmdFlags) register(fs *flag.FlagSet) {
	f.caseID = fs.String("case", "", "the run's case (default: record.json's; given, it must match)")
	f.runDir = fs.String("run-dir", "", "a run folder holding record.json")
	fs.StringVar(&f.o.Model, "judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&f.o.KeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	f.jsel = judgeFlags(fs)
	fs.StringVar(&f.o.SuiteDir, "suite-dir", ".", "the suite's package directory (for Grading and ReferenceLib)")
	fs.StringVar(&f.o.Image, "image", "", "the image Record.Exec runs in (default: the one the run used)")
	fs.BoolVar(&f.o.ReuseJudged, "reuse-judged", false, "grade judged assertions with the answers the run folder's earlier verdict.json recorded for the same rubric (no model call for those; a rubric with no recorded answer is undecided); a case's criteria are judged again, a model call with the judge's key, and a case with criteria is refused without it or a provider that judges evidence")
	fs.BoolVar(&f.o.NoReadyJudge, "no-ready-judge", false, noReadyJudgeUsage)
	storeFlag(fs, &f.o.Store, "where the run is kept: it's fetched into -run-dir, and the new verdict.json and judgments.json written back")
}

// runCmdFlags are run's flags.
type runCmdFlags struct {
	o             RunOptions
	sel           measure.Selection
	group         *string
	jsel          *judgeFlagSet
	confirmPrices *string
	plan          measure.Plan
	history       StringList
	cand          CandidateArgs
	cost          CostFlags
	pf            PlanFlags
}

func (f *runCmdFlags) register(fs *flag.FlagSet) {
	f.sel.Flags(fs)
	f.sel.AllFlag(fs)
	f.group = fs.String("group", "", "with a selection or repeats: group the checklist's blocks by this case label (report's -group)")
	fs.StringVar(&f.o.Case, "case", "", "case ID")
	fs.StringVar(&f.o.RunDir, "run-dir", "", "directory for this run (created); with a selection, a folder per case inside it")
	fs.StringVar(&f.o.Wording, "wording", "", "wording ID (default: the first; rotated by run index when a case is run several times)")
	fs.StringVar(&f.o.Harness, "harness", harness.Default, "the agent: "+harness.AgentList())
	fs.StringVar(&f.o.Model, "model", "", modelHelp())
	fs.StringVar(&f.o.Image, "image", "", "the agent image (default: sax.lock's, else the harness's built-in image)")
	fs.StringVar(&f.o.HarnessKeyEnv, "harness-key-env", "", "variable holding the harness's API key (default: "+keyEnvDefaults()+")")
	fs.StringVar(&f.o.ProviderURL, "provider-url", "", providerURLHelp())
	fs.StringVar(&f.o.JudgeModel, "judge-model", "", "the judge's model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&f.o.JudgeKeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: -harness-key-env for an anthropic judge of Claude Code, else the provider's variable)")
	f.jsel = judgeFlags(fs)
	fs.StringVar(&f.o.SuiteDir, "suite-dir", ".", "the suite's package directory (paths in cases are relative to it)")
	f.confirmPrices = pricesFlags(fs, &f.o.PricesFile, "a JSON price table laid over the built-in one, for harnesses that report tokens ("+strings.Join(tokenPricedTitles(), ", ")+") and the judge's model: model -> input, cached_input, output in USD per million tokens, web_search per 1,000 searches")
	runFlags(fs, &f.o)
	storeFlag(fs, &f.o.Store, "where finished runs are kept, uploaded once redacted (-run-dir is then the run's relative name)")
	fs.BoolVar(&f.o.NoReadyJudge, "no-ready-judge", false, noReadyJudgeUsage)
	fs.BoolVar(&f.o.Keyless, "keyless", false, "give the agent every credential as a placeholder the proxy never swaps, so the vendor answers unauthenticated with its own 401 or 403; 5 requests to each credential's scope per run, later ones refused and recorded (docs/author/keyless.md)")
	fs.IntVar(&f.plan.N, "n", 1, "run each case this many times per harness, rotating wordings, in <run-dir>/<case>/<harness>/<i> (given at all, even -n 1)")
	fs.IntVar(&f.plan.Parallel, "parallel", 1, "runs at once (each is a sandbox: two containers)")
	fs.Var(&f.history, "history", "a folder of saved runs, for the cost estimate (repeatable)")
	f.cand.Flags(fs, "in this run (one case; the run is recorded as a candidate's)")
	f.cost.Flags(fs)
	f.pf.Flags(fs)
}

// fixFlags are fix's flags.
type fixFlags struct {
	a             FixArgs
	jsel          *judgeFlagSet
	confirmPrices *string
}

func (f *fixFlags) register(fs *flag.FlagSet) {
	a := &f.a
	fs.StringVar(&a.O.Case, "case", "", "case ID")
	fs.StringVar(&a.O.RunDir, "run-dir", "", "the case's fix folder (created): record/0, baseline/<i>, candidate/<i>, the cassette and fix.json")
	a.Cand.Flags(fs, "in the candidate arm")
	a.Cost.Flags(fs)
	a.Plan.Flags(fs)
	fs.IntVar(&a.N, "n", 20, "the most runs per arm")
	fs.Var(&a.History, "history", "a folder of saved runs, for the cost estimate (repeatable)")
	fs.BoolVar(&a.Strict, "strict-replay", false, "after the recording run, answer reads the cassette doesn't have with 504 rather than fetch them live")
	fs.Var(&a.LivePackages, "live-package", "the live runs' version of a -package, npm:<name>@<version> or pip:<name>@<version>, in place of the registry's latest release (a backport line, a private registry; repeatable)")
	fs.BoolVar(&a.NoLivePackage, "no-live-package", false, "start the live runs without the -package packages, for a case that tests whether agents find the package at all; the result warns that a better result may only mean the package was installed for your change (default: each is installed in the live runs at its released version)")
	fs.BoolVar(&a.SerialPairs, "serial-pairs", false, "run each pair's live and candidate runs one after the other, in a random order, not at once (a product whose test account or key can't take two runs at once)")
	fs.StringVar(&a.Cassette, "cassette", "", "the cassette's folder (default <run-dir>/cassette; another fix's to share its recording)")
	fs.StringVar(&a.Base, "base", "", "the revision branch changes are counted from, for the refusal when both the suite and -pages changed (default main, else master)")
	fs.StringVar(&a.O.Wording, "wording", "", "the wording every run uses (default: rotated by the pair's index)")
	fs.StringVar(&a.O.Harness, "harness", harness.Default, "the agent: "+harness.AgentList())
	fs.StringVar(&a.O.Model, "model", "", "the harness's model, bare or harness=model (default: sax.lock's, else the harness's)")
	fs.StringVar(&a.O.Image, "image", "", "the agent image, bare or harness=image (default: sax.lock's, else the harness's built-in image)")
	fs.StringVar(&a.O.HarnessKeyEnv, "harness-key-env", "", "variable holding the harness's API key, bare or harness=var (default: the harness's: "+keyEnvDefaults()+")")
	fs.StringVar(&a.O.JudgeModel, "judge-model", "", "the judge's model (default: sax.lock's, else the provider's)")
	fs.StringVar(&a.O.JudgeKeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference")
	f.jsel = judgeFlags(fs)
	fs.StringVar(&a.O.SuiteDir, "suite-dir", ".", "the suite's package directory (paths in cases are relative to it)")
	f.confirmPrices = pricesFlags(fs, &a.O.PricesFile, "a JSON price table laid over the built-in one, for harnesses that report tokens ("+strings.Join(tokenPricedTitles(), ", ")+") and the judge's model")
	runFlags(fs, &a.O)
}

// mcpAuthFlags are mcp-auth's flags.
type mcpAuthFlags struct {
	out, scope, clientID, secretRef *string
	noBrowser                       *bool
	timeout                         *time.Duration
}

func (f *mcpAuthFlags) register(fs *flag.FlagSet) {
	f.out = fs.String("out", "", "where to store the token (required): op://vault/item/field, gcpsm://project/name, or a file outside every git repository (an absolute path or file:///path, written 0600)")
	f.scope = fs.String("scope", "", "the OAuth scope to ask for (default: the scopes the server's metadata lists)")
	f.clientID = fs.String("client-id", "", "a client the server knows: its ID, or the https URL of a client ID metadata document you host (redirect_uris http://127.0.0.1/callback); default: register one (dynamic client registration)")
	f.secretRef = fs.String("client-secret-env", "", "with -client-id, the registered client's secret: a variable or a secret reference, never the value")
	f.noBrowser = fs.Bool("no-browser", false, "print the authorization URL without opening the browser")
	f.timeout = fs.Duration("timeout", mcpauth.DefaultTimeout, "how long to wait for the browser to come back")
}

// manifestFlags are manifest's flags.
type manifestFlags struct {
	sel    measure.Selection
	caseID *string
	o      manifest.Options
}

func (f *manifestFlags) register(fs *flag.FlagSet) {
	f.sel.Flags(fs)
	f.caseID = fs.String("case", "", "only this case")
	fs.StringVar(&f.o.SuiteDir, "suite-dir", ".", "the suite's package directory (its source, Repo directories and sax.lock)")
	fs.StringVar(&f.o.ReferenceRun, "reference-run", "", "a saved run folder, or a validate -live run folder, whose turns stand for Drive's")
	fs.BoolVar(&f.o.JSON, "json", false, "print JSON")
	fs.BoolVar(&f.o.Verbose, "v", false, "print the full text: every field, each check's matcher text, Drive's turns and line numbers")
	fs.StringVar(&f.o.Diff, "diff", "", "print what changed since an accepted version: accepted (sax.manifest.json), a manifest -json file, or a git revision")
}

// pinFlags are pin's flags.
type pinFlags struct {
	o                                saxlock.PinOptions
	harnesses, image, model, version *string
	jsel                             *judgeFlagSet
}

func (f *pinFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.o.SuiteDir, "suite-dir", ".", "the suite's package directory, where sax.lock is written")
	f.harnesses = fs.String("harness", "", "the harnesses to pin, comma-separated (default: the ones sax.lock pins, else claude-code)")
	f.image = fs.String("image", "", "the image, or harness=image,... (default: sax.lock's, else the built-in one)")
	f.model = fs.String("model", "", "the model, or harness=model,... (default: sax.lock's, else the built-in one)")
	f.version = fs.String("version", "", "the harness CLI's version as it prints it, or harness=version,...: pinned without running the image, so without Docker (default: sax.lock's for an image it already pins, else read from the image)")
	fs.StringVar(&f.o.JudgeModel, "judge-model", "", "the judge model (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	f.jsel = judgeFlags(fs)
	fs.StringVar(&f.o.Sandbox, "sandbox", "", "the sandbox backend to pin: "+strings.Join(sandbox.Backends(), ", "))
	fs.StringVar(&f.o.Inbox, "inbox", "", inboxFlagUsage("the inbox provider to pin"))
}

// acceptFlags are accept's flags.
type acceptFlags struct {
	caseID, runDir, suiteDir *string
	o                        JudgeOptions
	jsel                     *judgeFlagSet
}

func (f *acceptFlags) register(fs *flag.FlagSet) {
	f.caseID = fs.String("case", "", "the run's case (default: record.json's; given, it must match)")
	f.runDir = fs.String("run-dir", "", "the reviewed run's folder (record.json and verdict.json)")
	f.suiteDir = fs.String("suite-dir", ".", "the suite's package directory, where sax.lock is")
	fs.StringVar(&f.o.Model, "judge-model", "", "the judge's model for judging the run again (default: sax.lock's, else the provider's: "+llm.DefaultJudgeModel+" for anthropic)")
	fs.StringVar(&f.o.KeyEnv, "judge-key-env", "", "the judge's key: a variable or a secret reference (default: the provider's variable, ANTHROPIC_API_KEY for anthropic)")
	f.jsel = judgeFlags(fs)
}

// noReadyJudgeUsage is -no-ready-judge's help.
const noReadyJudgeUsage = "don't call the readiness judge on keyless use attempts: their readiness up to auth comes from the facts alone, so none is ready (for a caller that judges readiness itself)"
