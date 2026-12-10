package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/inbox"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/lock"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/redact"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/suite"
)

// defaultThreshold is an escalation's threshold when none is given.
const defaultThreshold = saxlock.DefaultThreshold

// JudgeChoice is a judge's provider, model and key reference, and an escalation's fast judge:
// from flags, sax.lock, the suite's options and the defaults, in that order.
type JudgeChoice struct {
	Provider, Model, KeyRef     string
	Fast, FastModel, FastKeyRef string
	Threshold                   float64
	OnFail                      bool
	// NoEscalate is -judge-escalate none: no escalation, whatever sax.lock or the suite says.
	NoEscalate bool

	Endpoint, FastEndpoint string // tests: stand-ins for the providers' APIs
}

// escalateSpec is -judge-escalate's value: provider[:model][,threshold=<above 0, at most 1>][,on-fail].
type escalateSpec struct {
	none            bool // "none": no escalation
	provider, model string
	threshold       float64 // 0: the default
	onFail          bool
}

// parseEscalate reads -judge-escalate. A model id may hold a colon (only the first separates
// provider and model). The key is -judge-escalate-key-env's, never part of the spec, so a refused
// value (which the flag package prints) can't hold a secret.
func parseEscalate(v string) (escalateSpec, error) {
	var e escalateSpec
	if v == "none" {
		e.none = true
		return e, nil
	}
	parts := strings.Split(v, ",")
	var hasModel bool
	e.provider, e.model, hasModel = strings.Cut(parts[0], ":")
	switch {
	case e.provider == "":
		return e, errors.New("give the fast judge's provider: provider[:model][,threshold=0.9][,on-fail]")
	case hasModel && e.model == "":
		return e, errors.New("an empty model after the colon")
	}
	seen := map[string]bool{}
	for _, opt := range parts[1:] {
		k, val, hasVal := strings.Cut(opt, "=")
		if seen[k] {
			return e, fmt.Errorf("%s given twice", k)
		}
		seen[k] = true
		switch {
		case k == "on-fail" && !hasVal:
			e.onFail = true
		case k == "threshold" && hasVal:
			t, err := strconv.ParseFloat(val, 64)
			if err != nil || !(t > 0 && t <= 1) {
				return e, fmt.Errorf("threshold=%s: want a number above 0, at most 1", val)
			}
			e.threshold = t
		default:
			return e, fmt.Errorf("unknown option %q: provider[:model][,threshold=0.9][,on-fail]", opt)
		}
	}
	return e, nil
}

// ResolveJudge fills a judge choice from flags (given), sax.lock and the suite's options, in that
// order; a model given without a provider is the chosen provider's. A lock's or suite's model
// counts only for its own provider.
func ResolveJudge(s *suite.Suite, suiteDir string, given JudgeChoice) JudgeChoice {
	c := given
	l, _ := saxlock.Read(suiteDir)
	var lj saxlock.Judge
	if l != nil {
		lj = l.Judge
	}
	var sj JudgeChoice
	if s != nil {
		j := s.Options.Judge
		sj = JudgeChoice{Provider: j.Provider, Model: j.Model, Fast: j.Fast, FastModel: j.FastModel, Threshold: j.Threshold, OnFail: j.OnFail}
	}
	c.Provider = firstNonEmpty(c.Provider, lj.Provider, sj.Provider, llm.Anthropic)
	if c.Model == "" {
		switch {
		case lj.Model != "" && firstNonEmpty(lj.Provider, llm.Anthropic) == c.Provider:
			c.Model = lj.Model
		case sj.Model != "" && firstNonEmpty(sj.Provider, llm.Anthropic) == c.Provider:
			c.Model = sj.Model
		case c.Provider == llm.Anthropic:
			c.Model = llm.DefaultJudgeModel
		default:
			c.Model = llm.DefaultModel(c.Provider)
		}
	}
	// -judge-escalate replaces the whole escalation (none: no escalation); without it, sax.lock's,
	// else the suite's.
	if c.Fast == "" && !c.NoEscalate {
		switch {
		case lj.Escalate != nil:
			c.Fast, c.FastModel, c.Threshold, c.OnFail = lj.Escalate.Provider, lj.Escalate.Model, lj.Escalate.Threshold, lj.Escalate.OnFail
		case sj.Fast != "":
			c.Fast, c.FastModel, c.Threshold, c.OnFail = sj.Fast, sj.FastModel, sj.Threshold, sj.OnFail
		}
	}
	if c.Fast != "" {
		c.FastModel = firstNonEmpty(c.FastModel, llm.DefaultModel(c.Fast))
		if c.Threshold == 0 {
			c.Threshold = defaultThreshold
		}
	}
	return c
}

// ClassifierFlags are the pick classifier's flags, -classifier-provider, -classifier-model and
// -classifier-key-env, and their deprecated names -judge-provider, -judge-model and
// -judge-key-env, kept for one release (they only ever chose the classifier where they stand
// beside these).
type ClassifierFlags struct {
	Provider, Model, KeyEnv string
	old                     [3]string
}

// Register adds the flags to fs; keyHelp is -classifier-key-env's help.
func (c *ClassifierFlags) Register(fs *flag.FlagSet, keyHelp string) {
	fs.StringVar(&c.Provider, "classifier-provider", "", "the pick classifier's model provider, one that writes text: "+strings.Join(TextProviders(), ", ")+" (default: sax.lock's classifier provider, else anthropic; never the judge's)")
	fs.StringVar(&c.Model, "classifier-model", "", "the pick classifier's model (default: sax.lock's classifier model, else the provider's: "+llm.DefaultClassifierModel+" for anthropic; never the judge's)")
	fs.StringVar(&c.KeyEnv, "classifier-key-env", "", keyHelp)
	for i, n := range classifierAliases {
		fs.StringVar(&c.old[i], n[0], "", "deprecated: -"+n[1])
	}
}

// classifierAliases are the deprecated flags and the flags they stand for, in
// ClassifierFlags.old's order.
var classifierAliases = [3][2]string{{"judge-provider", "classifier-provider"}, {"judge-model", "classifier-model"}, {"judge-key-env", "classifier-key-env"}}

// Resolve folds the deprecated flags given into the new ones, with a notice on w for each: an
// error when both names are given with different values.
func (c *ClassifierFlags) Resolve(fs *flag.FlagSet, w io.Writer) error {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	cur := [3]*string{&c.Provider, &c.Model, &c.KeyEnv}
	for i, n := range classifierAliases {
		if !set[n[0]] {
			continue
		}
		if set[n[1]] && *cur[i] != c.old[i] {
			return fmt.Errorf("-%s and -%s are the same flag (the first is its deprecated name): give one", n[0], n[1])
		}
		fmt.Fprintf(w, "-%s is deprecated and goes in the next release: use -%s (it chooses the pick classifier, not a judge)\n", n[0], n[1])
		*cur[i] = c.old[i]
	}
	if redact.KeyShapedRE.MatchString(c.Model) {
		// Never echoed: it's most often a key pasted where the model belongs.
		return fmt.Errorf("-classifier-model (%d characters, not shown) is shaped like a key, not a model name", len(c.Model))
	}
	return nil
}

// ClassifierChoice is the pick study's classifier: a text model's provider and model.
type ClassifierChoice struct{ Provider, Model string }

// ResolveClassifier fills the pick classifier from flags (given), then sax.lock's classifier
// entry, then the default: the provider is the flag's, else the lock's, else anthropic; the model
// the flag's, else the lock's when its provider is the chosen one, else llm.DefaultClassifier's
// ("" for a provider without a default). The judge's provider and model, sax.lock's or the
// suite's, never stand in for it.
func ResolveClassifier(suiteDir string, given ClassifierChoice) ClassifierChoice {
	c := given
	var lc saxlock.Classifier
	if l, _ := saxlock.Read(suiteDir); l != nil && l.Classifier != nil {
		lc = *l.Classifier
	}
	c.Provider = firstNonEmpty(c.Provider, lc.Provider, llm.Anthropic)
	if c.Model == "" {
		if lc.Model != "" && firstNonEmpty(lc.Provider, llm.Anthropic) == c.Provider {
			c.Model = lc.Model
		} else {
			c.Model = llm.DefaultClassifier(c.Provider)
		}
	}
	return c
}

// provider makes the chosen judge: the provider, or an escalation from the fast one to it.
func (c JudgeChoice) judgeProvider() (llm.JudgeProvider, error) {
	p, err := llm.NewJudge(llm.Config{Provider: c.Provider, Model: c.Model, KeyRef: c.KeyRef, Endpoint: c.Endpoint})
	if err != nil {
		return nil, err
	}
	if c.Fast == "" {
		return p, nil
	}
	if why := saxlock.ThresholdProblem(c.Threshold); why != "" {
		// From the suite's EscalateJudge or a hand-written sax.lock (the flag is checked as
		// it's read).
		return nil, fmt.Errorf("the fast judge: %s", why)
	}
	f, err := llm.NewJudge(llm.Config{Provider: c.Fast, Model: c.FastModel, KeyRef: c.FastKeyRef, Endpoint: c.FastEndpoint})
	if err != nil {
		return nil, fmt.Errorf("the fast judge: %w", err)
	}
	return &llm.Escalating{Fast: f, Fallback: p, Threshold: c.Threshold, OnFail: c.OnFail}, nil
}

// Persona is Session.PersonaReply's model: the chosen judge's provider and model (an escalation's
// fallback) as a text model, made at its first call, its spend counted as judge's.
func (c JudgeChoice) Persona(judge *llm.Engine) func(ctx context.Context, system, user string, maxTokens int) (string, error) {
	var tm llm.TextModel
	var err error
	made := false
	return func(ctx context.Context, system, user string, maxTokens int) (string, error) {
		if !made {
			made = true
			tm, err = llm.NewText(llm.Config{Provider: c.Provider, Model: c.Model, KeyRef: c.KeyRef, Endpoint: c.Endpoint})
			if err == nil {
				err = tm.CheckAuth()
			}
		}
		if err != nil {
			return "", fmt.Errorf("the judge's model can't write the persona: %w", err)
		}
		out, _, cerr := tm.Complete(judge.Counting(ctx), system, user, maxTokens)
		return out, cerr
	}
}

// Engine is the chosen judge, cached in runDir's judgments.json ("" keeps it in memory).
func (c JudgeChoice) Engine(runDir string) (*llm.Engine, error) {
	p, err := c.judgeProvider()
	if err != nil {
		return nil, err
	}
	return llm.NewRunEngine(p, runDir), nil
}

// KeyRefs are the chosen judges' key references (the provider's default when none is given),
// for what a saved run redacts.
func (c JudgeChoice) KeyRefs() []string {
	out := []string{firstNonEmpty(c.KeyRef, llm.DefaultKeyEnv(c.Provider))}
	if c.Fast != "" {
		out = append(out, firstNonEmpty(c.FastKeyRef, llm.DefaultKeyEnv(c.Fast)))
	}
	return out
}

// Label is how notes name the judge: the model for Anthropic, else provider/model, and both
// sides of an escalation.
func (c JudgeChoice) Label() string {
	l := c.Model
	if c.Provider != llm.Anthropic {
		l = c.Provider + "/" + c.Model
	}
	if c.Fast != "" {
		l = c.Fast + "/" + c.FastModel + " → " + l
	}
	return l
}

// judgeKeyError is why a case with deciding judged assertions can't run: the judge's key isn't
// set, or the judge can't be called.
func judgeKeyError(caseID string, err error) error {
	var ns *llm.KeyNotSetError
	if errors.As(err, &ns) {
		return fmt.Errorf("case %s has deciding judged assertions and the judge's key variable %s is not set", caseID, secrets.Shown(ns.Ref))
	}
	return fmt.Errorf("case %s has deciding judged assertions and the judge can't be called: %w", caseID, err)
}

// TextProviders are the registered providers that write text (not decision-only): the ones pick's
// classifier can use.
func TextProviders() []string {
	var out []string
	for _, p := range llm.Providers() {
		if !llm.DecisionOnly(p) {
			out = append(out, p)
		}
	}
	return out
}

// judgeFlagSet holds a command's judge-provider flags.
type judgeFlagSet struct {
	provider, escalateKey string
	escalate              escalateSpec
}

// judgeFlags adds -judge-provider, -judge-escalate and -judge-escalate-key-env to fs.
func judgeFlags(fs *flag.FlagSet) *judgeFlagSet {
	j := &judgeFlagSet{}
	fs.StringVar(&j.provider, "judge-provider", "", "the judge's model provider: "+llm.ProvidersUsage(nil)+" (default: sax.lock's, else the suite's, else anthropic)")
	fs.Var(&escalateFlag{spec: &j.escalate}, "judge-escalate", fmt.Sprintf("a fast judge in front of the judge, provider[:model][,threshold=<above 0, at most 1>][,on-fail] (e.g. openai-decisions,threshold=0.95): its answers at least threshold confident (default %g) stand, the rest go to the judge; on-fail: a fast answer failing a deciding assertion always goes to the judge. Replaces sax.lock's and the suite's escalation; none: no escalation", defaultThreshold))
	fs.StringVar(&j.escalateKey, "judge-escalate-key-env", "", "the fast judge's key: a variable or a secret reference (default: its provider's variable)")
	return j
}

// escalateFlag is -judge-escalate: parsed into spec as it's set, and its String the value given,
// so unlinkedFlags can check its provider.
type escalateFlag struct {
	raw  string
	spec *escalateSpec
}

func (f *escalateFlag) String() string {
	if f == nil {
		return ""
	}
	return f.raw
}

func (f *escalateFlag) Set(v string) error {
	e, err := parseEscalate(v)
	*f.spec, f.raw = e, v
	return err
}

// choice is the flags as a judge choice (before sax.lock and the suite's options).
func (j *judgeFlagSet) choice() JudgeChoice {
	e := j.escalate
	return JudgeChoice{Provider: j.provider, FastKeyRef: j.escalateKey, Fast: e.provider, FastModel: e.model, Threshold: e.threshold, OnFail: e.onFail, NoEscalate: e.none}
}

// resolveSandbox is the sandbox backend: the flag's (given), else sax.lock's, else the suite's,
// else docker.
func resolveSandbox(s *suite.Suite, suiteDir, given string) string {
	if given != "" {
		return given
	}
	if l, _ := saxlock.Read(suiteDir); l != nil && l.Sandbox != "" {
		return l.Sandbox
	}
	if s != nil && s.Options.Sandbox != "" {
		return s.Options.Sandbox
	}
	return sandbox.DefaultBackend
}

// OpenStore opens run storage (tests replace it with a stand-in's).
var OpenStore = store.Open

// sandboxFlag is -sandbox, the backend a command's runs use.
func sandboxFlag(fs *flag.FlagSet, p *string) {
	fs.StringVar(p, "sandbox", "", "the sandbox backend: "+strings.Join(sandbox.Backends(), ", ")+" (default: sax.lock's, else the suite's, else docker)")
}

// runFlags are what every command that runs cases takes besides the case: -sandbox, -inbox,
// -locks and -allow-live (run and fix; pick takes -sandbox and -agent-resources).
func runFlags(fs *flag.FlagSet, o *RunOptions) {
	sandboxFlag(fs, &o.Sandbox)
	resourcesFlag(fs, &o.Resources)
	fs.StringVar(&o.Inbox, "inbox", "", inboxFlagUsage("the inbox provider for World.Inboxes"))
	fs.StringVar(&o.Locks, "locks", "", "where Case.Exclusive's locks are held: "+lock.Usage())
	fs.BoolVar(&o.Live, "allow-live", false, "allow cases whose credentials are Live (real money or real data); refused otherwise")
}

// storeFlag adds -store to fs.
func storeFlag(fs *flag.FlagSet, p *string, what string) {
	fs.StringVar(p, "store", "", what+": "+store.Usage())
}

// CheckStore opens a -store and checks the run folders it names: a remote store's run folders
// are relative paths, their names in the bucket.
func CheckStore(spec string, dirs ...string) (store.Store, error) {
	st, err := OpenStore(spec)
	if err != nil {
		return nil, err
	}
	if st.Name() == "local" {
		return st, nil
	}
	for _, d := range dirs {
		if err := store.CheckRunID(d); err != nil {
			return nil, fmt.Errorf("with -store %s: %w", st.Name(), err)
		}
	}
	return st, nil
}

// putRun uploads a finished run folder to its store (nothing for the local disk): only after the
// run wrote it redacted, and never the files that may still hold a real value. A run whose vendor API sent a secret
// of an unknown format (withheld: rec.UnrecognizedMessage) isn't uploaded at all, as its folder may hold an echo of
// it no slot covered: stderr says so.
func putRun(ctx context.Context, spec, runDir, localDir string, unsafe []string, withheld string) error {
	if spec == "" || spec == "local" {
		return nil
	}
	if withheld != "" {
		fmt.Fprintf(os.Stderr, "sax: %s: not uploaded to -store: %s\n", runDir, withheld)
		return nil
	}
	st, err := CheckStore(spec, runDir)
	if err != nil {
		return err
	}
	if err := st.PutRun(ctx, store.RunID(runDir), localDir, unsafe); err != nil {
		return fmt.Errorf("storing the run in %s: %w", st.Name(), err)
	}
	return nil
}

// putSelection uploads runDir's selection.json to run storage, when -store names one; false (and a
// line on stderr) when it couldn't be read or stored.
func putSelection(ctx context.Context, spec, runDir string) bool {
	if spec == "" || spec == "local" {
		return true
	}
	b, err := os.ReadFile(filepath.Join(runDir, measure.SelectionFileName))
	if err == nil {
		var st store.Store
		if st, err = CheckStore(spec, runDir); err == nil {
			err = st.PutFile(ctx, store.RunID(runDir), measure.SelectionFileName, b)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "sax: storing %s: %v\n", measure.SelectionFileName, err)
		return false
	}
	return true
}

// OpenLocker opens Exclusive's locker (tests replace it with a stand-in's).
var OpenLocker = lock.Open

// openLocks is the locker for -locks: this machine's file locks, which say on stderr when a run
// waits for another's Exclusive name (localWaiting), or a registered scheme's. A lease that's taken
// over while held says so on stderr, and the runner stops the run holding it.
func openLocks(spec string) (lock.Locker, error) {
	if spec == "" || spec == "local" {
		return lock.Local{Waiting: func(name string, pid int) { fmt.Fprintln(os.Stderr, localWaiting(name, pid)) }}, nil
	}
	l, err := OpenLocker(spec)
	if err != nil {
		return nil, err
	}
	if lr, ok := l.(lock.LossReporter); ok {
		lr.SetOnLost(func(name string) {
			fmt.Fprintf(os.Stderr, "sax: the Exclusive lease %q was taken over by another host (this one stalled past its TTL): its run is stopped\n", name)
		})
	}
	return l, nil
}

// localWaiting is the line a run prints when it waits for an Exclusive name another run holds.
func localWaiting(name string, pid int) string {
	switch {
	case pid == os.Getpid():
		return fmt.Sprintf("sax: waiting for Exclusive %q, held by another run in this process", name)
	case pid > 0:
		return fmt.Sprintf("sax: waiting for Exclusive %q, held by another sax process (pid %d)", name, pid)
	}
	return fmt.Sprintf("sax: waiting for Exclusive %q, held by another sax process", name)
}

func inboxFlagUsage(what string) string {
	return what + ": " + inbox.Usage() + ", with settings after ? (default: sax.lock's, else the suite's, else " + inbox.Default + ")"
}

// ResolveInbox is the inbox provider spec: the flag's (given), else sax.lock's, else the
// suite's; "" for the default.
func ResolveInbox(s *suite.Suite, suiteDir, given string) string {
	if given != "" {
		return given
	}
	if l, _ := saxlock.Read(suiteDir); l != nil && l.Inbox != "" {
		return l.Inbox
	}
	if s != nil {
		return s.Options.Inbox
	}
	return ""
}

// ValidateHarnesses are the harnesses validate checks the cases against: -harness's, else the
// ones sax.lock pins.
func ValidateHarnesses(flag, suiteDir string) ([]string, error) {
	if flag != "" {
		var out []string
		for _, h := range strings.Split(flag, ",") {
			if h = strings.TrimSpace(h); h == "" {
				continue
			}
			if _, ok := harness.CLI(h); !ok {
				return nil, fmt.Errorf("unknown harness %q: %s", h, harness.AgentList())
			}
			out = append(out, h)
		}
		return out, nil
	}
	l, err := saxlock.Read(suiteDir)
	if err != nil || l == nil {
		return nil, nil // a lock that doesn't parse is lockFindings'
	}
	var out []string
	for _, h := range harness.Agents() {
		if _, ok := l.Harnesses[h]; ok {
			out = append(out, h)
		}
	}
	return out, nil
}
