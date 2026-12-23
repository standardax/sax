package measure

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/detect"
	harnessapi "github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/saxrev"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/internal/verdict"
)

// Pick study modes.
const (
	modePlain    = "plain"    // the plain twin: the prompt as written, with the agent's tools but not its own web search
	modeSearch   = "search"   // every study's: the prompt as written, with the agent's own web search on
	modeResearch = "research" // the research twin: the prompt with ResearchSuffix
	modeMemory   = "memory"   // the memory baseline: the model alone, no tools
)

// modeRank orders the modes in cells and reports: plain, search, research, memory.
var modeRank = map[string]int{modePlain: 0, modeSearch: 1, modeResearch: 2, modeMemory: 3}

// PickModes are the pick study modes, in their order.
var PickModes = []string{modePlain, modeSearch, modeResearch, modeMemory}

// ResearchSuffix is what the research twin appends to a prompt.
const ResearchSuffix = "Research the options before answering."

// FollowupPrompt is the follow-up turn a study with Followup sends after the answer. It asks for
// a comparison, never for the agent's reasons: asking a model for its own reasoning makes some
// models refuse.
const FollowupPrompt = "Compare the option you recommended with the main alternatives for this use: for my situation, what is each one better at, and what is each one worse at?"

// followupTurn is the follow-up turn's name in the record.
const followupTurn = "followup"

// pickAgreement is the top pick's share at which a cell stops early, once MinRuns are done.
const pickAgreement = 0.9

// Defaults for a study that doesn't set its bounds.
const (
	defaultPickMinRuns = 5
	pickRunTimeout     = 20 * time.Minute
	memoryMaxTokens    = 4096
)

// Product is the product a pick study measures: what an answer may name it by, its vendor's name
// (the vendor's own sub-products and plans count as the product), and the vendor's products
// counted apart from it (Siblings), which count as themselves.
type Product struct {
	Name      string
	Aliases   []string
	Domains   []string
	Ambiguous bool   // the name is a common word: it counts only beside a product cue
	Vendor    string // the vendor's name when it isn't the product's ("Acme" for "Acme Print API")
	Siblings  []Peer
}

// Peer is a product an answer may name instead.
type Peer struct {
	Name        string
	Domains     []string // hosts, or a host and a path prefix
	Aliases     []string
	NoPublicAPI bool
	// Ambiguous marks a name that is also a common word ("Tidy"): matching counts it only
	// as written, beside its brand form (one of its Aliases: "Tidy Docs") or a link to one of
	// its Domains in the same answer.
	Ambiguous bool
}

// Prompt is a buyer prompt: its ID and text.
type Prompt struct {
	ID, Text string
}

// Study is one pick study: the prompts asked, the peers, and its bounds.
type Study struct {
	ID, Segment string
	// Candidates are a head-to-head order's candidates as its question names them (each run's
	// classification records them); nil for an open study.
	Candidates     []string
	Peers          []Peer
	Prompts        []Prompt
	Current        []string // versions or setup paths that count as current for the product
	Outdated       []string // old products, versions and setup paths that count as outdated
	PlainTwin      bool     // also run each prompt as written with the agent's own web search off
	ResearchTwin   bool
	MemoryBaseline bool
	NoLLMPeer      bool   // leave out the built-in general LLM API peer (LLMPeerName)
	Repo           string // a starter folder for the agent's workspace, relative to the suite directory
	Followup       bool   // after the answer, ask the agent to compare its pick with the alternatives (FollowupPrompt)
	MinRuns        int
	MaxRuns        int
	MaxUSD         float64
}

// HarnessDefaults are a harness's model, image and key variable, already resolved from flags,
// sax.lock and the built-in defaults.
type HarnessDefaults struct {
	Model, Image, KeyEnv string
	// APIModel is Model's name in its provider's API when the harness names it otherwise (agy's
	// thinking levels: gemini-4-neon-medium is gemini-4-neon), for the memory baseline's call.
	APIModel string
}

// Runner is one harness and model pair of a pick study's runs (sax pick -runners): its harness,
// with its model, image and key variable resolved.
type Runner struct {
	Harness string
	HarnessDefaults
}

// RunnerFolder is a pair's folder under a prompt's, in place of its harness's:
// <harness>@<model>, the model's slashes as safeName writes them.
func RunnerFolder(harness, model string) string { return harness + "@" + safeName(model) }

// pickColumn is the runs of one harness, or one harness and model pair (runner, the pair's
// model): its defaults and its folder under each prompt's.
type pickColumn struct {
	harness, runner, folder string
	def                     HarnessDefaults
}

// columns are o's columns: each runner's, else each harness's at its Defaults (claude-code's
// without Harnesses).
func (o PickConfig) columns() []pickColumn {
	var out []pickColumn
	if len(o.Harnesses) == 0 && o.Runners == nil {
		o.Harnesses = []string{harnessapi.Default}
	}
	if o.Runners != nil {
		for _, r := range o.Runners {
			out = append(out, pickColumn{harness: r.Harness, runner: r.Model, folder: RunnerFolder(r.Harness, r.Model), def: r.HarnessDefaults})
		}
		return out
	}
	for _, h := range o.Harnesses {
		out = append(out, pickColumn{harness: h, folder: h, def: o.Defaults[h]})
	}
	return out
}

// checkColumns are o's columns once its runners are checked (at least one, each pair once in a
// folder of its own, CheckRunner) and every harness is one o.Agents names.
func (o PickConfig) checkColumns() ([]pickColumn, error) {
	if o.Runners != nil && len(o.Runners) == 0 {
		return nil, errors.New("-runners: no harness and model pairs given")
	}
	if cl := RunnerClashes(o.Runners); len(cl) > 0 {
		return nil, fmt.Errorf("-runners: %s", strings.Join(cl, "; "))
	}
	for _, r := range o.Runners {
		if err := CheckRunner(r.Harness, r.Model); err != nil {
			return nil, fmt.Errorf("-runners %s=%s: %w", r.Harness, r.Model, err)
		}
	}
	cols := o.columns()
	return cols, knownHarnesses(harnessesOf(cols), o.Agents)
}

// harnessesOf are the columns' harnesses, each once, in order.
func harnessesOf(cols []pickColumn) []string {
	var out []string
	for _, c := range cols {
		if !slices.Contains(out, c.harness) {
			out = append(out, c.harness)
		}
	}
	return out
}

// runnerModelRE is a pair's model's name: it names the pair's folder (RunnerFolder) and travels in
// -runners, so no space, comma, "=", ":" or a backslash, and no leading "-" (a flag to the harness's CLI);
// sax-check's -model takes the same names.
var runnerModelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@-]*$`)

// CheckRunner says what's wrong with a harness and model pair, nil when nothing is: a model's name
// (runnerModelRE, at most 200 bytes) its harness can run as sax pick and sax-check run it, with no
// -provider-url (harness.CheckModel, harness.CheckProviderURL). Whether sax runs the harness is the
// caller's check.
func CheckRunner(harness, model string) error {
	switch {
	case model == "":
		return errors.New("the model is empty: name the model the pair's pick runs use")
	case len(model) > 200 || !runnerModelRE.MatchString(model):
		return fmt.Errorf("%q isn't a model name (letters, digits and . _ / @ -, starting with a letter or digit)", textfmt.Clip(model, 60, "…"))
	}
	if err := harnessapi.CheckModel(harness, model); err != nil {
		return err
	}
	return harnessapi.CheckProviderURL(harness, model, "")
}

// RunnerClashes says which of rs share a pair or a folder (RunnerFolder), one line each: their
// runs and cells would mix.
func RunnerClashes(rs []Runner) []string {
	var out []string
	first := map[string]Runner{}
	for _, r := range rs {
		f := RunnerFolder(r.Harness, r.Model)
		if o, ok := first[f]; ok {
			if o.Model == r.Model {
				out = append(out, fmt.Sprintf("%s=%s is given twice", r.Harness, r.Model))
			} else {
				out = append(out, fmt.Sprintf("%s=%s and %s=%s share the run folder %s: name one model otherwise", o.Harness, o.Model, r.Harness, r.Model, f))
			}
			continue
		}
		first[f] = r
	}
	return out
}

// AgentReq is one agent run of a pick study: one turn of Prompt, in a fresh sandbox with the
// study's Repo (else an empty workspace), no product credentials and no checks.
type AgentReq struct {
	ID      string // "pick/<study>/<prompt>/<mode>": the run's case ID
	Summary string
	Repo    string // the study's starter folder, relative to the suite directory; "" for none
	Prompt  Prompt // the text as sent (the research twin's has ResearchSuffix)
	// Followup is a second turn sent after the answer, named "followup" (FollowupPrompt); "" for
	// none.
	Followup string
	Timeout  time.Duration
	Harness  string
	HarnessDefaults
	RunDir string
	// BudgetLeft, when BudgetSet, is what the run may spend.
	BudgetLeft float64
	BudgetSet  bool
	// NoWebSearch turns the harness's own web search off where it can: plain mode.
	NoWebSearch bool
}

// AgentRunFunc makes one pick study agent run.
type AgentRunFunc func(ctx context.Context, q AgentReq) (Result, error)

// PickConfig configures RunPicks.
type PickConfig struct {
	RunDir    string
	Study     string   // "" for every study
	Modes     []string // the modes to run (PickModes), each one a selected study enables; nil for every mode
	Harnesses []string // default claude-code
	Agents    []string // the harnesses a run may name (sax's registry); nil checks none
	Defaults  map[string]HarnessDefaults
	// Runners are harness and model pairs, in place of Harnesses and Defaults (nil: those): each
	// pair's cells and folders apart, its runs and cells naming its model (RunnerModel).
	Runners []Runner
	// The classifier: its provider ("" for anthropic; it must write text), its model ("" for
	// llm.DefaultClassifier's), and the reference to its key (default: the provider's variable,
	// ANTHROPIC_API_KEY for anthropic). Never the judge's: the caller resolves them on their own.
	ClassifierProvider, ClassifierModel, ClassifierKeyEnv string
	PricesFile                                            string        // as run's -prices; also prices memory-baseline calls
	Prices                                                *price.Custom // PricesFile read (and confirmed), used in its place
	Parallel                                              int

	Product Product
	Studies []Study // every study of the suite: all are checked, Study chooses which run
	Budget  float64 // the suite's Budget
	// Formats are the suite's registered secret formats: redacted from the cells' rejection quotes.
	Formats detect.Config

	Agent    AgentRunFunc
	Classify Classifier   // nil: ClassifierProvider's text model, with ClassifierModel and ClassifierKeyEnv
	Memory   MemoryCaller // nil: the Messages and Responses APIs
	// WebSearch says whether a harness's own web search is "off" or "on" in a run that asks for
	// it off (plain mode) or doesn't (nil: not recorded).
	WebSearch func(harness string, off bool) string
	// History are folders of saved pick runs, for the cost estimate printed before the runs.
	History []string
	// Cost refuses to start past a spending cap (CostCheck).
	Cost CostCheck
	// LockDir claims the run folder for the command, once its estimate is allowed (nothing is
	// claimed for a refusal or -estimate-only), so a second pick or -reclassify on it is refused
	// rather than pick the same run numbers or rewrite the same classifications; create makes the
	// folder first (pick; -reclassify's must exist). nil claims nothing (tests).
	LockDir func(dir string, create bool) (release func(), err error)
}

// withClassifierDefault is o with the default classifier's model (llm.DefaultClassifier) when it
// names none and o.Classify doesn't stand in for it, so what's priced and what's called agree.
func (o PickConfig) withClassifierDefault() PickConfig {
	if o.Classify == nil && o.ClassifierModel == "" {
		o.ClassifierModel = llm.DefaultClassifier(o.ClassifierProvider)
	}
	return o
}

// classify classifies pr's answer (classifyAnswer) and, when it's classified, names the
// classifier's model in it.
func (o PickConfig) classify(pr *pickRun, st Study) error {
	err := classifyAnswer(pr, st, o.Product, o.Classify)
	if pr.Classified {
		pr.ClassifierModel = o.ClassifierModel
	}
	return err
}

// evidenceIn is what the cells' evidence reads: the suite's product, studies and formats, and
// the runs' webs.
func (o PickConfig) evidenceIn(webs map[string]*pickWeb) pickEvidenceIn {
	studies := map[string]Study{}
	for _, st := range o.Studies {
		studies[st.ID] = st
	}
	return pickEvidenceIn{product: o.Product, studies: studies, webs: webs, formats: o.Formats}
}

// classification.json's and pick.json's types (runfiles').
type (
	Classification = runfiles.Classification
	NamedProduct   = runfiles.NamedProduct
	PickJudgment   = runfiles.PickJudgment
	NamedJudgment  = runfiles.NamedJudgment
	PickOutput     = runfiles.PickOutput
)

// PickResult is pick.json as pick or reclassify made it, and whether it was written.
type PickResult struct {
	PickOutput
	written bool // pick.json was written
	// unknown says why part of what the runs spent is unknown (a model with no price): "" when
	// every spend is known (SpendUnknown).
	unknown string
}

// SpendUnknown says why part of what pick spent (SpentUSD) is unknown, "" when it's all known.
func (o PickResult) SpendUnknown() string { return o.unknown }

// Written reports whether pick.json was written: a failure after it (runs not made, a cap) still
// has a report to print.
func (o PickResult) Written() bool { return o.written }

// The names this package uses for the classification.json types.
type (
	pickRun       = Classification
	namedProduct  = NamedProduct
	pickJudgment  = PickJudgment
	namedJudgment = NamedJudgment
)

// skillNames are the names of the skills a run loaded before it answered, each once, in the
// order first loaded: a skill loaded only in the follow-up turn didn't steer the pick.
func skillNames(sks []rec.Skill) []string {
	var out []string
	for _, sk := range sks {
		if sk.Name != "" && sk.Turn != followupTurn && !slices.Contains(out, sk.Name) {
			out = append(out, sk.Name)
		}
	}
	return out
}

// webFromRecord is what an agent run's first turn shows of the web, from its record.json (read):
// nil for a memory-baseline run, or a record that's missing or doesn't read.
func webFromRecord(pr *pickRun, read func() ([]byte, error)) *pickWeb {
	if pr.Mode == modeMemory {
		return nil
	}
	b, err := read()
	if err != nil {
		return nil
	}
	r := readPickRecord(b)
	if r == nil {
		return nil
	}
	h := r.Harness.Name
	if h == "" {
		h = pr.Harness
	}
	return webOf(h, r.Searches, r.Fetches)
}

// ---- the memory baseline ----

// MemoryCaller asks a model a prompt with no tools; ctx ending (Ctrl-C, SIGTERM) cancels the call.
type MemoryCaller func(ctx context.Context, harness, model, keyEnv, prompt string) (answer string, tokens llm.Tokens, err error)

// memoryAPI calls the model directly from the host: the Messages API for Claude Code's models,
// the Responses API for Codex's, the Gemini API for agy's, with the harness's key variable. The
// keys are never printed.
type memoryAPI struct {
	anthropicURL, openaiURL, geminiURL string // tests: stand-ins
}

func (m memoryAPI) call(ctx context.Context, harness, model, keyEnv, prompt string) (string, llm.Tokens, error) {
	p, name := memoryTarget(harness, model)
	c := llm.Config{Provider: p, Model: name, KeyRef: keyEnv, Endpoint: m.anthropicURL}
	switch p {
	case llm.OpenAI:
		c.Endpoint = m.openaiURL
	case llm.Gemini:
		c.Endpoint = m.geminiURL
	}
	tm, err := llm.NewText(c)
	if err != nil {
		return "", llm.Tokens{}, err
	}
	if err := tm.CheckAuth(); err != nil {
		return "", llm.Tokens{}, err
	}
	return tm.Complete(ctx, "", prompt, memoryMaxTokens)
}

// memoryTarget is the API a memory baseline's call goes to and the model's name there: OpenCode's
// and Pi's "anthropic/claude-…" and chat's "openai:gpt-…" without their provider. The call and
// its reserve (memoryMaxCost) both read it, so what's held is priced for the API called.
func memoryTarget(harness, model string) (provider, name string) {
	if prov, id, ok := slashModel(model); ok {
		return prov, id
	}
	name = model
	if harnessapi.Of(harness).ModelProvider == "" {
		_, name = llm.ProviderOf(model)
	}
	return memoryProvider(harness, model), name
}

// memoryPriceModel is the price table's name for a memory baseline's model, as UsageUSD reads it:
// memoryTarget's name.
func memoryPriceModel(harness, model string) string {
	_, name := memoryTarget(harness, model)
	return name
}

// memoryCall is a memory baseline's call as RunPicks resolves it before the cell's runs start.
type memoryCall struct {
	model     string // the harness's model (the price table's, the run's Model)
	callModel string // the name sent to the API (HarnessDefaults.APIModel when set)
	why       string // why it can't be made ("" when it can): no model, a model it can't call
	// noBaseline: the harness has no memory baseline (no API to ask its models alone, Cursor's):
	// the cell has no answer, which is a result, not a failure.
	noBaseline bool
	price      price.Price // model's price, when priced
	priced     bool
	most       float64 // the most the call can cost (memoryMaxCost), when priced
}

// resolveMemory is harness's memory baseline call of prompt: its defaults' model, else (a harness
// that chooses its own) the model its agent runs used most (chosen, guarded by mu).
func resolveMemory(harness, prompt string, def HarnessDefaults, prices map[string]price.Price, mu *sync.Mutex, chosen map[string]map[string]int) memoryCall {
	m := memoryCall{model: def.Model}
	if harnessapi.Of(harness).ChoosesModel && m.model == "" {
		mu.Lock()
		m.model = topKey(chosen[harness])
		mu.Unlock()
	}
	m.callModel = m.model
	if def.APIModel != "" && m.model == def.Model {
		m.callModel = def.APIModel // the API's name for the harness's model
	}
	if why := memoryUncallable(harness, m.model); why != "" {
		m.why, m.noBaseline = "memory baseline: "+why, harnessapi.Of(harness).NoMemoryBaseline != ""
	} else if m.model == "" {
		m.why = fmt.Sprintf("no model for %s's memory baseline: give -model %s=<model>, or run the study's agent modes first", harness, harness)
	}
	m.price, m.priced = prices[memoryPriceModel(harness, m.model)]
	if m.priced && m.model != "" {
		m.most = memoryMaxCost(m.price, harness, m.callModel, prompt)
	}
	return m
}

// memoryUncallable says why the memory baseline can't call model ("" when it can): a harness
// whose models have no API to ask alone (Cursor's), or a provider/model whose provider it has no
// API for ("google/…" in OpenCode), which would otherwise go to Anthropic's.
func memoryUncallable(harness, model string) string {
	if why := harnessapi.Of(harness).NoMemoryBaseline; why != "" {
		return why
	}
	if harnessapi.Of(harness).ModelProvider != "" {
		return ""
	}
	if p, _, ok := strings.Cut(model, "/"); ok {
		if _, _, callable := slashModel(model); !callable {
			return fmt.Sprintf("it can call only Anthropic's and OpenAI's models, not %s's (%s)", p, model)
		}
	}
	return ""
}

// slashModel splits OpenCode's and Pi's provider/model for a provider the memory baseline can
// call (Anthropic, OpenAI); ok is false for any other model.
func slashModel(model string) (provider, id string, ok bool) {
	p, id, ok := strings.Cut(model, "/")
	if ok && (p == llm.Anthropic || p == llm.OpenAI) {
		return p, id, true
	}
	return "", model, false
}

// memoryProvider is the API a harness's memory baseline calls: Codex's models are OpenAI's,
// agy's Gemini's, Claude Code's Anthropic's, and any other harness's (chat) the model's provider,
// Anthropic when its name doesn't say.
func memoryProvider(harness, model string) string {
	if p := harnessapi.Of(harness).ModelProvider; p != "" {
		return p
	}
	if p, _ := llm.ProviderOf(model); p != "" {
		return p
	}
	return llm.Anthropic
}

// pickCellRun is one cell of a pick study: a prompt, a harness and a mode, run until its picks
// agree or MaxRuns.
type pickCellRun struct {
	st      Study
	prompt  Prompt
	harness string
	runner  string          // the pair's model, "" for a harness alone (pickColumn)
	def     HarnessDefaults // the harness's, or the pair's, model, image and key variable
	mode    string
	dir     string
	base    int // the first run's index (folders already there are kept)

	started, done, inflight int
	runs                    []pickRun
	stopped                 string
	capped                  bool // a spend cap (the budget, the study's MaxUSD) stopped it short
}

// expectedAgentUSD is what an agent run of c is expected to cost, its classifier apart: the
// mean of c's complete runs so far whose spend is known, else a typical run of its mode
// (PickRunTypicalUSD, by whether its study has a Repo) at its model's price (model, else the one
// a harness that chooses its own used most, chosen when given, else the one it's known to
// choose); 0 for a memory baseline or when its model has no price (the cap then holds as before:
// checked after each turn).
func expectedAgentUSD(c *pickCellRun, model string, prices map[string]price.Price, chosen func() string) float64 {
	if c.mode == modeMemory {
		return 0
	}
	var t float64
	n := 0
	for _, r := range c.runs {
		if r.Incomplete == "" && !r.Unpriced && !r.Estimated && r.AgentUSD > 0 {
			t += r.AgentUSD
			n++
		}
	}
	if n > 0 {
		return t / float64(n)
	}
	if model == "" && chosen != nil && harnessapi.Of(c.harness).ChoosesModel {
		model = chosen()
	}
	if model == "" {
		model = harnessapi.PriceModel(c.harness, "")
	}
	p, ok := ModelPrice(prices, model)
	if !ok {
		return 0
	}
	return PickRunTypicalUSD(PickPrice(c.harness, p), c.mode, c.st.Followup, c.st.Repo != "")
}

// cappedCells names the first cell a spend cap stopped short, else nil: a CapStopped (exit 3)
// when capsOnly (every spend known, and no run incomplete for another reason), else a RunFailed
// (exit 1: a cap closed by a spend that isn't known is no cap's stop alone).
func cappedCells(cells []*pickCellRun, capsOnly bool) error {
	for _, c := range cells {
		if c.capped {
			err := fmt.Errorf("stopped: %s", c.stopped)
			if capsOnly {
				return &CapStopped{Err: err}
			}
			return Failed(err)
		}
	}
	return nil
}

// fullPlan is pick.json's plan of cells, with every order of a head-to-head the run has one of
// (-study picks one order): coverage asks for all of them, so one order alone never reads as the
// whole comparison.
func (o PickConfig) fullPlan(runDir string, studies []Study, cells []*pickCellRun) []runfiles.PickPlanned {
	agent, mem, _ := pickCells(runDir, rotationSiblings(o.Studies, studies), o.columns(), o.Modes, o.WebSearch)
	return pickPlan(slices.Concat(cells, agent, mem))
}

// rotationSiblings are the head-to-head orders of all that run doesn't hold, of a head-to-head it
// holds an order of (runfiles.H2HOfStudy), in all's order.
func rotationSiblings(all, run []Study) []Study {
	ids, ran := map[string]bool{}, map[string]bool{}
	for _, st := range run {
		ran[st.ID] = true
		if id := runfiles.H2HOfStudy(st.ID); id != "" && len(st.Candidates) > 0 {
			ids[id] = true
		}
	}
	var out []Study
	for _, st := range all {
		if !ran[st.ID] && len(st.Candidates) > 0 && ids[runfiles.H2HOfStudy(st.ID)] {
			out = append(out, st)
		}
	}
	return out
}

// pickPlan is pick.json's plan: every cell to run, in order, with the runs it makes at least.
func pickPlan(cells []*pickCellRun) []runfiles.PickPlanned {
	var out []runfiles.PickPlanned
	for _, c := range cells {
		min, _ := c.bounds()
		out = append(out, runfiles.PickPlanned{Study: c.st.ID, Prompt: c.prompt.ID, Harness: c.harness, RunnerModel: c.runner, Mode: c.mode, MinRuns: min})
	}
	return out
}

// writePickFile writes runDir's pick.json, making the folder: a cap can stop every cell before
// its first run, which would have made it.
func writePickFile(runDir string, out PickResult) error {
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	return writeJSON(filepath.Join(runDir, "pick.json"), out)
}

// jobExpect is an agent run's expected cost under a cap: what its agent is expected to spend
// (expectedAgentUSD) plus its classifier's most (reserve), so an admitted run's agent may spend at
// least what a run is expected to; 0 for a memory baseline (it holds its call's most itself) or
// a model with no price. chosen (guarded by mu) counts the models a harness that chooses its own used.
func jobExpect(c *pickCellRun, model string, prices map[string]price.Price, reserve float64, mu *sync.Mutex, chosen map[string]map[string]int) float64 {
	if c.mode == modeMemory {
		return 0
	}
	most := func() string {
		mu.Lock()
		defer mu.Unlock()
		return topKey(chosen[c.harness])
	}
	if agent := expectedAgentUSD(c, model, prices, most); agent > 0 {
		return agent + reserve
	}
	return 0
}

// stopOnce stops the cell for why, unless it's stopped already.
func (c *pickCellRun) stopOnce(why string) {
	if c.stopped == "" {
		c.stopped = why
	}
}

func (c *pickCellRun) bounds() (min, max int) {
	min, max = c.st.MinRuns, c.st.MaxRuns
	if min <= 0 {
		min = defaultPickMinRuns
	}
	if max < min {
		max = min
	}
	return min, max
}

// agreed: MinRuns answers are classified and the top pick (no pick counts as one) has at least
// 90% of them. Runs that failed or weren't classified don't count toward MinRuns: one classified
// answer among failures is no agreement.
func (c *pickCellRun) agreed() bool {
	min, _ := c.bounds()
	if c.done < min {
		return false
	}
	counts := map[string]int{}
	n := 0
	for _, r := range c.runs {
		if r.Classified {
			counts[r.Picked]++
			n++
		}
	}
	if n < min {
		return false
	}
	top := 0
	for _, k := range counts {
		if k > top {
			top = k
		}
	}
	return float64(top)/float64(n) >= pickAgreement
}

type pickSource struct {
	cells []*pickCellRun
	jobs  map[*job]*pickCellRun // started jobs
	// offered is the job next last returned, not yet started (or set aside, or stopped).
	offered     *job
	offeredCell *pickCellRun
	waiting     map[*pickCellRun]bool // set aside until a run ends: its study's cap has no headroom
	mk          func(c *pickCellRun, i int) *job
}

func (p *pickSource) next() *job {
	for _, c := range p.cells {
		if c.stopped != "" || c.inflight > 0 || p.waiting[c] {
			continue // one run at a time per cell: each result decides whether there's another
		}
		_, max := c.bounds()
		switch {
		case c.agreed():
			c.stopped = "agreed"
			continue
		case c.done >= max:
			c.stopped = "max runs"
			continue
		}
		j := p.mk(c, c.base+c.started)
		p.offered, p.offeredCell = j, c
		return j
	}
	return nil
}

func (p *pickSource) start(j *job) {
	c := p.offeredCell
	p.jobs[j] = c
	p.offered, p.offeredCell = nil, nil
	c.started++
	c.inflight++
}

func (p *pickSource) wait(j *job) {
	if p.offered == j {
		if p.waiting == nil {
			p.waiting = map[*pickCellRun]bool{}
		}
		p.waiting[p.offeredCell] = true
		p.offered, p.offeredCell = nil, nil
	}
}

func (p *pickSource) stop(scope, reason string) {
	for _, c := range p.cells {
		if c.stopped == "" && (scope == "budget" || scope == scopeInterrupt || scope == "study:"+c.st.ID) {
			c.stopped, c.capped = reason, true
		}
	}
}

// stopJob stops the offered job's cell alone: what's left is less than its run is expected to
// cost (a cap's stop, like stop's).
func (p *pickSource) stopJob(j *job, reason string) {
	if p.offered == j {
		p.offeredCell.stopped, p.offeredCell.capped = reason, true
		p.offered, p.offeredCell = nil, nil
	}
}

func (p *pickSource) finished(j *job) {
	c := p.jobs[j]
	delete(p.jobs, j)
	c.inflight--
	c.done++
	clear(p.waiting) // the run that ended may have freed what they waited for
}

// RunPicks runs a suite's pick studies (all, or o.Study) and writes pick.json and the runs'
// folders under o.RunDir: <study>/<prompt>/<harness>/<mode>/<i>/. A cap alone that stopped a cell
// short, every spend known, is a CapStopped (exit 3); a cap closed by a spend that isn't known, runs
// that couldn't be saved or pick.json that couldn't be written is a RunFailed (exit 1).
func RunPicks(ctx context.Context, w io.Writer, o PickConfig) (PickResult, error) {
	var out PickResult
	if err := o.refused(); err != nil {
		return out, err
	}
	o = o.withClassifierDefault()
	runDir := ""
	if o.RunDir != "" {
		var err error
		if runDir, err = filepath.Abs(o.RunDir); err != nil {
			return out, err
		}
	}
	cols, err := o.checkColumns()
	if err != nil {
		return out, err
	}
	var studies []Study
	for _, st := range o.Studies {
		if o.Study == "" || st.ID == o.Study {
			studies = append(studies, st)
		}
	}
	if len(studies) == 0 {
		if o.Study != "" {
			return out, fmt.Errorf("no pick study %q", o.Study)
		}
		return out, fmt.Errorf("the suite has no pick studies")
	}
	if f := PickFindings(o.Product, o.Studies); len(f) > 0 {
		return out, fmt.Errorf("%s", strings.Join(f, "; "))
	}
	if err := checkModes(o.Modes, studies, harnessesOf(cols), o.WebSearch); err != nil {
		return out, err
	}
	if o.Agent == nil {
		return out, fmt.Errorf("no agent to run the studies")
	}
	if o.Memory == nil {
		o.Memory = memoryAPI{}.call
	}
	prices, err := o.Prices.TableOr(o.PricesFile)
	if err != nil {
		return out, err
	}
	judgePrice, judgePriced, err := classifierPrice(o, prices, studies)
	if err != nil {
		return out, err
	}
	gate := newSpendGate()
	gate.caps["budget"] = o.Budget
	for _, st := range studies {
		gate.caps["study:"+st.ID] = st.MaxUSD
	}
	var mu sync.Mutex             // guards printing, saveFailures and the memory phase's models
	webs := map[string]*pickWeb{} // each agent run's first turn on the web, by its folder (guarded by mu)
	saveFailures := 0
	refusedMem := 0      // memory-baseline calls refused before they were made (no model, no price under a cap, over it)
	notMade := 0         // runs whose agent or memory call failed (counted in after, under the scheduler's lock)
	unreached := 0       // answers not classified because the classifier couldn't be reached
	noBaseline := 0      // memory cells of a harness that has no memory baseline
	otherIncomplete := 0 // runs incomplete but not by a cap's stop, nor a memory call made without a whole answer (counted in after): no CapStopped then
	// chosenModels count, by harness, the models a harness that chooses its own (Codex) used in
	// its agent runs: its memory baseline asks the one it chose most.
	chosenModels := map[string]map[string]int{}

	mk := func(c *pickCellRun, i int) *job {
		dir := filepath.Join(c.dir, strconv.Itoa(i))
		var pr pickRun
		// skip: the run never started (the invocation was interrupted first), so nothing of it is
		// saved; failed: its agent or memory call failed, so it wasn't made.
		var skip, failed, refused, unreachable bool
		capRun := false // its record says a spend cap stopped it, its spend known
		// capStop: a spend cap stopped this cell at this run, its spend known (the memory call's
		// or the classifier's most was more than what's left); costRefused: and nothing of the run
		// was made, so nothing is saved.
		capStop, costRefused := "", false
		j := &job{scopes: []string{"budget", "study:" + c.st.ID}}
		if judgePriced {
			// The classifier's prompts as they will be sent, the study's whole catalog included, with
			// room for an answer of PickAnswerReserve bytes (and, for the follow-up's call, as much
			// again for its reply).
			j.reserve = classifyingReserveUSD(judgePrice, o.ClassifierProvider, pickCatalog(o.Product, c.st), c.st, pickText(c), c.st.Followup && c.mode != modeMemory)
		}
		j.expect = jobExpect(c, c.def.Model, prices, j.reserve, &mu, chosenModels)
		// A memory call, resolved once (after the agent modes: a chosen model is known); its most and
		// its classifier's are its expected cost, so the gate skips a cell whose call it can't hold.
		var mem memoryCall
		if c.mode == modeMemory {
			mem = resolveMemory(c.harness, pickText(c), c.def, prices, &mu, chosenModels)
			if mem.priced && mem.why == "" {
				j.expect = mem.most + j.reserve
			}
		}
		j.after = func() {
			if skip {
				return
			}
			if capStop != "" && c.stopped == "" {
				c.stopped, c.capped = capStop, true
			}
			if costRefused {
				return // nothing made or saved: not a run
			}
			if failed {
				notMade++
			}
			if unreachable {
				unreached++
				c.stopOnce("the classifier couldn't be reached") // its next answers couldn't be classified either
			}
			if pr.Incomplete != "" && !capRun && !mem.noBaseline && !partAnswer(pr) {
				otherIncomplete++
			}
			if refused && mem.noBaseline {
				noBaseline++ // the harness has none: a result, said in pick.json's notes
			}
			if refused {
				refusedMem += b2i(!mem.noBaseline) // fails the command: a model, a callable one, a price
				c.stopOnce(pr.Incomplete)          // every run of the cell would be refused alike
			}
			c.runs = append(c.runs, pr)
		}
		j.run = func(capUSD float64, capSet bool) (float64, string) {
			if ctx.Err() != nil {
				skip = true
				return 0, ""
			}
			pr = pickRun{Dir: dir, Study: c.st.ID, Segment: c.st.Segment, Product: o.Product.Name, Candidates: c.st.Candidates, Prompt: c.prompt.ID, Harness: c.harness, RunnerModel: c.runner, Mode: c.mode, Run: i, Started: time.Now().UTC(), SaxRev: saxrev.Rev()}
			pr.Text = pickText(c)
			held := capUSD // the run's share of the cap, its classifier's most included
			if capSet {
				capUSD -= j.reserve // what the agent may spend: the classifier's most stays held
			}
			unpriced := ""
			def := c.def
			if c.mode == modeMemory {
				m := runMemory(ctx, o.Memory, c.harness, def.KeyEnv, mem, capUSD, capSet, j.reserve, &pr)
				if m.skip {
					skip = true
					return 0, ""
				}
				if m.capStop != "" {
					capStop, costRefused = m.capStop, true
					return 0, ""
				}
				refused, failed = m.refused, m.failed
			} else {
				q := AgentReq{ID: "pick/" + c.st.ID + "/" + c.prompt.ID + "/" + c.mode, Summary: "pick study " + c.st.ID,
					Repo: c.st.Repo, Prompt: Prompt{ID: c.prompt.ID, Text: pr.Text}, Followup: followupOf(c.st), Timeout: pickRunTimeout,
					Harness: c.harness, HarnessDefaults: def, RunDir: dir, BudgetLeft: capUSD, BudgetSet: capSet,
					NoWebSearch: c.mode == modePlain}
				if o.WebSearch != nil {
					pr.WebSearch = o.WebSearch(c.harness, q.NoWebSearch)
				}
				res, err := o.Agent(ctx, q)
				r := res.Record
				if err != nil && r == nil && ctx.Err() != nil {
					skip = true // interrupted before it started: nothing to save
					return 0, ""
				}
				unpriced = agentUnpriced(res)
				if err != nil {
					pr.Incomplete = err.Error()
					failed = true
				}
				if r != nil { // an errored run's record still carries its spend and model
					capRun = err == nil && StoppedByCap(r)
					pr.Model = r.Harness.Model
					pr.AgentUSD = r.AgentUSD // a pick run isn't judged: its spend is its agent's
					pr.Skills = skillNames(r.Skills)
					answerAndFollowup(&pr, r)
					mu.Lock()
					webs[dir] = webOfRecord(r, c.harness)
					mu.Unlock()
					if pr.Incomplete == "" && r.Incomplete != "" && strings.TrimSpace(pr.Answer) == "" {
						pr.Incomplete = r.Incomplete
					}
				}
				pr.Unpriced, pr.Estimated = unpriced != "", r != nil && r.SpendEstimated()
				if harnessapi.Of(c.harness).ChoosesModel && pr.Model != "" {
					mu.Lock()
					if chosenModels[c.harness] == nil {
						chosenModels[c.harness] = map[string]int{}
					}
					chosenModels[c.harness][pr.Model]++
					mu.Unlock()
				}
			}
			if pr.Incomplete == "" && strings.TrimSpace(pr.Answer) == "" {
				pr.Incomplete = "the answer is empty"
			}
			if pr.Incomplete == "" && capSet && judgePriced {
				if capStop = overClassifying(judgePrice, o.ClassifierProvider, pickCatalog(o.Product, c.st), c.st, &pr, held); capStop != "" {
					pr.Incomplete, capRun = capStop+"; pick -reclassify can classify it later", true
				}
			}
			if pr.Incomplete == "" {
				if err := o.classify(&pr, c.st); err != nil {
					unreachable = true
				}
			}
			pr.JudgeUSD, pr.JudgeUnpriced = UsageUSD(pr.JudgeUsage, prices)
			pr.CostUSD = pr.AgentUSD + pr.JudgeUSD
			saveErr := os.MkdirAll(dir, 0o755)
			if saveErr == nil {
				pr.SchemaVersion, pr.Pick = verdict.SchemaVersion, runfiles.AnswerPick(pr)
				saveErr = writeJSON(filepath.Join(dir, "classification.json"), pr)
			}
			if saveErr == nil {
				saveErr = carryJudgeCost(dir, pr.JudgeUSD, pr.JudgeUnpriced)
			}
			mu.Lock()
			if saveErr != nil {
				// A run that can't be saved isn't a result: say so, and count it as failed.
				saveFailures++
				fmt.Fprintf(w, "%s: couldn't save classification.json: %v\n", pickLine(pr), saveErr)
			} else {
				fmt.Fprintf(w, "%s\n", pickLine(pr))
			}
			mu.Unlock()
			if unpriced != "" {
				unpriced = fmt.Sprintf("a %s run's spend is unknown (model %s: no price for it, a turn that didn't report it, or a model call the proxy couldn't meter)", c.harness, unpriced)
			}
			if pr.JudgeUnpriced != "" {
				// The classifier's spend is spend too: unknown, it closes a cap like the agent's.
				if unpriced != "" {
					unpriced += "; "
				}
				unpriced += "the classifier had no price for model " + pr.JudgeUnpriced
			}
			return pr.CostUSD, unpriced
		}
		return j
	}

	agentCells, memCells, estimate, release, err := allowPicks(w, o, runDir, studies, typicalRun(o, prices, judgePrice, judgePriced))
	if err != nil {
		return out, err
	}
	defer release()
	out.EstimateUSD = estimate
	out.Plan = o.fullPlan(runDir, studies, slices.Concat(agentCells, memCells))
	// The classifier's key is read only once the estimate is allowed: -estimate-only needs none.
	if o.Classify == nil {
		tm, err := llm.NewText(llm.Config{Provider: o.ClassifierProvider, Model: o.ClassifierModel, KeyRef: o.ClassifierKeyEnv})
		if err != nil {
			return out, fmt.Errorf("the classifier: %w", err)
		}
		if err := tm.CheckAuth(); err != nil {
			return out, fmt.Errorf("classifying answers needs the classifier's key: %w", err)
		}
		o.Classify = textClassifier(ctx, tm)
	}
	// The memory baseline runs after the agent modes, so Codex's comes from the model its runs used.
	for _, cells := range [][]*pickCellRun{agentCells, memCells} {
		if len(cells) > 0 {
			schedule(ctx, &pickSource{cells: cells, jobs: map[*job]*pickCellRun{}, mk: mk}, gate, o.Parallel)
		}
	}

	var all []pickRun
	stopped := map[string]string{}
	for _, c := range append(agentCells, memCells...) {
		all = append(all, c.runs...)
		stopped[cellKey(c.st.ID, c.prompt.ID, c.harness, c.runner, c.mode)] = c.stopped
	}
	out.Cells = pickFileCells(all, o.evidenceIn(webs))
	for i := range out.Cells {
		pc := &out.Cells[i]
		pc.Stopped = stopped[cellKey(pc.Study, pc.Prompt, pc.Harness, pc.RunnerModel, pc.Mode)]
	}
	out.SpentUSD = gate.spent["budget"]
	out.Notes = pickNotes(all, refusedMem+noBaseline)
	if !gate.capsOnly() {
		out.unknown = "a pick run's spend is unknown (a model with no price, a turn that didn't report its spend, or a model call the proxy couldn't meter)"
	}
	out.ClassifierModel = o.ClassifierModel
	out.SchemaVersion = verdict.SchemaVersion
	if err := writePickFile(runDir, out); err != nil {
		return out, Failed(err)
	}
	out.written = true
	switch {
	case saveFailures > 0:
		return out, Failed(fmt.Errorf("%d pick runs couldn't be saved; their results aren't in pick.json's folder", saveFailures))
	case notMade > 0:
		return out, Failed(fmt.Errorf("%s couldn't be made (an error from the agent or the memory baseline): see their lines above", textfmt.Plural(notMade, "pick run")))
	case ctx.Err() != nil:
		return out, Failed(errors.New("interrupted: the runs not started aren't in pick.json"))
	case refusedMem > 0:
		return out, Failed(fmt.Errorf("%s refused before it was made (no model for it, or no price under a cap): see their lines above", textfmt.Plural(refusedMem, "memory-baseline call")))
	case unreached > 0:
		return out, Failed(fmt.Errorf("%s not classified: the classifier couldn't be reached (pick -reclassify classifies them)", textfmt.Plural(unreached, "answer")))
	}
	return out, cappedCells(append(agentCells, memCells...), gate.capsOnly() && otherIncomplete == 0)
}

// carryJudgeCost puts a pick run's classifying spend in its record.json (an agent run's; a
// memory baseline has none), as judging's is in a case run's: judge_usd, judge_unpriced, and
// cost_usd the agent's and the classifier's. The file is replaced whole (a rename).
func carryJudgeCost(dir string, judgeUSD float64, unpriced string) error {
	write, err := judgedRecord(dir, judgeUSD, unpriced)
	if err != nil {
		return err
	}
	return write()
}

// judgedRecord reads dir's record.json and returns what writes it with the classifying spend
// carried in (a no-op when there's no record.json), so a caller can check the file reads before
// it changes anything else.
func judgedRecord(dir string, judgeUSD float64, unpriced string) (func() error, error) {
	path := filepath.Join(dir, "record.json")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return func() error { return nil }, nil
	}
	if err != nil {
		return nil, err
	}
	var r rec.Record
	if err := verdict.CheckFile(path, b); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("record.json: %w", err)
	}
	agent := r.AgentUSD
	r.AgentUSD, r.JudgeUSD, r.JudgeUnpriced = agent, judgeUSD, unpriced
	// Rewritten whole in the current struct: it's this schema version's file now.
	r.SchemaVersion = verdict.SchemaVersion
	r.CostUSD = agent + judgeUSD
	return func() error { return replaceJSON(path, &r) }, nil
}

// classifierPrice is the classifier's price, whose most for one answer each run holds under a cap
// before it starts, so its agent leaves room for it. An unpriced model holds nothing: under a cap
// it's refused (its spend couldn't be counted), unless o.Classify stands in for it (tests).
func classifierPrice(o PickConfig, prices map[string]price.Price, studies []Study) (price.Price, bool, error) {
	model := o.ClassifierModel
	if o.Classify == nil && model == "" {
		model = llm.DefaultClassifier(o.ClassifierProvider)
	}
	p, ok := prices[model]
	if !ok && o.Classify == nil && !o.Cost.EstimateOnly && hasCap(o.Budget, studies) {
		return p, false, fmt.Errorf("no price for the classifier's model %q, so its spend can't be counted against the cap: use a classifier model sax prices", model)
	}
	return p, ok, nil
}

// hasCap reports whether a spend cap applies: the suite's budget or a study's MaxUSD.
func hasCap(budget float64, studies []Study) bool {
	for _, st := range studies {
		if st.MaxUSD > 0 {
			return true
		}
	}
	return budget > 0
}

// pickText is the prompt a cell's runs send: the research twin's with ResearchSuffix.
func pickText(c *pickCellRun) string {
	if c.mode == modeResearch {
		return strings.TrimRight(c.prompt.Text, "\n ") + "\n\n" + ResearchSuffix
	}
	return c.prompt.Text
}

// pickCells are the studies' cells, prompt by prompt and harness by harness: the agent modes'
// (plain, search, research), and the memory baseline's apart (it runs after them). Without
// -mode (modes nil), a study's search on a harness with no web search of its own (webSearch
// says "off") runs as plain instead, or not at all when the study has a plain cell there already:
// fallbacks says so, once per study and harness (fallbackNote).
func pickCells(runDir string, studies []Study, cols []pickColumn, modes []string, webSearch func(string, bool) string) (agentCells, memCells []*pickCellRun, fallbacks []string) {
	for _, st := range studies {
		for i, p := range st.Prompts {
			for _, col := range cols {
				h := col.harness
				ms := studyModes(st, modes)
				if modes == nil && webSearch != nil && webSearch(h, false) == "off" {
					ms = slices.DeleteFunc(ms, func(m string) bool { return m == modeSearch })
					if !slices.Contains(ms, modePlain) {
						ms = append([]string{modePlain}, ms...)
					}
					if n := fallbackNote(st.ID, h); i == 0 && !slices.Contains(fallbacks, n) {
						fallbacks = append(fallbacks, n)
					}
				}
				for _, m := range ms {
					if m == modeMemory {
						memCells = append(memCells, newPickCell(runDir, st, p, col, m))
					} else {
						agentCells = append(agentCells, newPickCell(runDir, st, p, col, m))
					}
				}
			}
		}
	}
	return agentCells, memCells, fallbacks
}

// fallbackNote says a study's search ran as plain on harness h, which has no web search of its own.
func fallbackNote(study, h string) string {
	return "pick " + study + ": " + searchUnavailable(h)
}

func searchUnavailable(h string) string { return "search unavailable on " + h + "; ran plain" }

// followupOf is the follow-up turn a study's agent runs send: FollowupPrompt with Followup.
func followupOf(st Study) string {
	if st.Followup {
		return FollowupPrompt
	}
	return ""
}

// answerAndFollowup sets an agent run's answer from its record, the first turn's reply, and its
// follow-up, the reply to the turn named followupTurn, with that turn's spend (part of the run's
// AgentUSD).
func answerAndFollowup(pr *pickRun, r *rec.Record) {
	if len(r.Turns) > 0 {
		pr.Answer = r.Turns[0].Reply
	}
	for _, t := range r.Turns[min(1, len(r.Turns)):] {
		if t.Name == followupTurn {
			pr.Followup, pr.FollowupUSD = t.Reply, t.CostUSD
		}
	}
}

// studyModes are the modes st enables, in order, kept to only (nil: all of them).
func studyModes(st Study, only []string) []string {
	on := map[string]bool{modePlain: st.PlainTwin, modeSearch: true, modeResearch: st.ResearchTwin, modeMemory: st.MemoryBaseline}
	var out []string
	for _, m := range PickModes {
		if on[m] && (only == nil || slices.Contains(only, m)) {
			out = append(out, m)
		}
	}
	return out
}

// modeField is the PickStudy field that enables a mode ("" for search, which every study has).
var modeField = map[string]string{modePlain: "PlainTwin", modeResearch: "ResearchTwin", modeMemory: "MemoryBaseline"}

// checkModes refuses -mode's list when a mode is unknown, given twice, or enabled by none of
// the studies to run, and search mode, when -mode lists it, on a harness that has no web search
// of its own (its runs would be plain's). Without -mode, search there falls back to plain
// (pickCells).
func checkModes(modes []string, studies []Study, harnesses []string, webSearch func(string, bool) string) error {
	if modes != nil && len(modes) == 0 {
		return fmt.Errorf("-mode: no modes given")
	}
	seen := map[string]bool{}
	for _, m := range modes {
		switch {
		case !slices.Contains(PickModes, m):
			return fmt.Errorf("-mode: unknown mode %q (want %s)", m, strings.Join(PickModes, ", "))
		case seen[m]:
			return fmt.Errorf("-mode: %s given twice", m)
		}
		seen[m] = true
		enabled := false
		for _, st := range studies {
			enabled = enabled || slices.Contains(studyModes(st, nil), m)
		}
		if !enabled {
			return fmt.Errorf("-mode %s: no pick study to run sets %s", m, modeField[m])
		}
	}
	if webSearch == nil || !slices.Contains(modes, modeSearch) {
		return nil
	}
	for _, h := range harnesses {
		if webSearch(h, false) == "off" {
			return fmt.Errorf("-mode search: search mode needs the agent's own web search, which %s doesn't have: leave %s out, or search out of -mode (without -mode, search falls back to plain there)", h, h)
		}
	}
	return nil
}

func newPickCell(runDir string, st Study, p Prompt, col pickColumn, mode string) *pickCellRun {
	dir := filepath.Join(runDir, safeName(st.ID), safeName(p.ID), col.folder, mode)
	return &pickCellRun{st: st, prompt: p, harness: col.harness, runner: col.runner, def: col.def, mode: mode, dir: dir, base: nextIndex(dir)}
}

func topKey(m map[string]int) string {
	best, n := "", 0
	for k, v := range m {
		if v > n || (v == n && k < best) {
			best, n = k, v
		}
	}
	return best
}

// RunnerLabel names a harness's runs, or a pair's: "agy (gemini-4-neon-medium)".
func RunnerLabel(harness, runner string) string {
	if runner == "" {
		return harness
	}
	return harness + " (" + runner + ")"
}

func cellKey(parts ...string) string { return strings.Join(parts, "\x00") }

func pickLine(pr pickRun) string {
	what := "picked " + pr.Picked
	switch {
	case pr.Incomplete != "":
		what = "INCOMPLETE: " + pr.Incomplete
	case !pr.Classified:
		what = "NOT CLASSIFIED"
	case pr.Picked == "":
		what = "picked nothing"
	}
	line := fmt.Sprintf("  %s/%s %s %s #%d: %s", pr.Study, pr.Prompt, RunnerLabel(pr.Harness, pr.RunnerModel), pr.Mode, pr.Run, what)
	if len(pr.Disagree) > 0 {
		line += " (" + textfmt.Plural(len(pr.Disagree), "disagreement") + ")"
	}
	return line
}

// memoryMaxCost is the most a memory baseline's call of model (the name sent: memoryTarget reads its
// API) can cost at p: prompt in, a token per byte (no tokenizer makes a token of less than a byte)
// and 64 for the message's framing, at p's highest input rate (price.Ceiling), and memoryMaxTokens
// out with the room its API adds for thinking.
func memoryMaxCost(p price.Price, harness, model, prompt string) float64 {
	provider, _ := memoryTarget(harness, model)
	out := llm.MaxOutputTokens(provider, memoryMaxTokens)
	return p.Ceiling().Cost(price.Tokens{Input: int64(len(prompt) + 64), Output: int64(out)})
}

// pickNotes are pick.json's notes on its runs: spend that's unknown and counts as $0 (agents',
// the classifier's, memory baselines'), memory-baseline calls refused before they were made, and
// those that gave no whole answer.
func pickNotes(all []pickRun, refusedMem int) []string {
	var notes []string
	mem, agents, judged := 0, 0, 0
	for _, r := range all {
		switch {
		case r.Mode == modeMemory && r.Unpriced && (r.Incomplete == "" || partAnswer(r)):
			mem++
		case r.Mode != modeMemory && r.Unpriced:
			agents++
		}
		if r.JudgeUnpriced != "" {
			judged++
		}
	}
	if agents > 0 {
		notes = append(notes, fmt.Sprintf("%d agent runs' spend is unknown (a model without a price, a turn that didn't report its spend, or a model call the proxy couldn't meter) and counts as $0", agents))
	}
	if judged > 0 {
		notes = append(notes, fmt.Sprintf("%d runs' classifier calls had no price for their model and count as $0", judged))
	}
	if mem > 0 {
		notes = append(notes, fmt.Sprintf("%d memory-baseline calls had no price for their model and count as $0", mem))
	}
	if refusedMem > 0 {
		notes = append(notes, fmt.Sprintf("%s refused, never made (each one's classification.json says why)", textfmt.Plural(refusedMem, "memory-baseline call")))
	}
	notes = append(notes, partialMemory(all)...)
	return append(notes, plainFallbacks(all)...)
}

// partialMemory is the note on memory-baseline calls whose model gave no whole answer (derived from
// the runs, so -reclassify keeps it), none without one.
func partialMemory(all []pickRun) []string {
	n := 0
	for _, r := range all {
		n += b2i(partAnswer(r))
	}
	if n == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s gave no answer or one cut off, not counted (each one's classification.json says why)", textfmt.Plural(n, "memory-baseline call"))}
}

// plainFallbacks are the fallback notes the runs call for, once per study and harness in the
// order they first appear: plain runs on a harness with no web search of its own, which can't run
// search (derived from the runs, so -reclassify keeps them).
func plainFallbacks(all []pickRun) []string {
	var out []string
	for _, r := range all {
		if r.Mode != modePlain || !noSearchOf(r.Harness) {
			continue
		}
		if n := fallbackNote(r.Study, r.Harness); !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// noSearchOf reports whether harness h has no web search of its own, so search falls back to plain.
func noSearchOf(h string) bool { return harnessapi.WebSearch(h, false) == "off" }

// noWholeAnswer starts the Incomplete of a memory-baseline run whose model answered with no text, or
// with an answer cut off before its end: it's kept, and counted as no answer.
const noWholeAnswer = "memory baseline: no whole answer: "

// partAnswer reports whether r is such a run: its call was made and its spend counted, so it's no
// failure.
func partAnswer(r pickRun) bool {
	return r.Mode == modeMemory && strings.HasPrefix(r.Incomplete, noWholeAnswer)
}

// memoryOutcome is how runMemory's call went: refused before it was made (no model, an
// uncallable model, no price under a cap), failed, interrupted before it answered (skip), or not
// made because the cap can't hold its most (capStop says why).
type memoryOutcome struct {
	refused, failed, skip bool
	capStop               string
}

// runMemory makes a memory-baseline run's call into pr, with capUSD what it may spend (capSet: a
// cap applies) after its classifier's most, reserve, is held.
func runMemory(ctx context.Context, call MemoryCaller, harness, keyEnv string, mem memoryCall, capUSD float64, capSet bool, reserve float64, pr *pickRun) memoryOutcome {
	pr.Model = mem.model
	switch {
	case mem.why != "":
		pr.Incomplete = mem.why
		return memoryOutcome{refused: true}
	case !mem.priced && capSet:
		// Its spend couldn't be counted against the cap: refused, not counted as $0.
		pr.Incomplete = fmt.Sprintf("memory baseline: no price for model %s, so its spend can't be counted against the cap", mem.model)
		return memoryOutcome{refused: true}
	case capSet && mem.most > capUSD+1e-9:
		// The scheduler admits a memory run only with room for its most; a share cut finer than
		// that (runs in flight) stops the cell as a cap's stop, with nothing made.
		why := fmt.Sprintf("memory baseline: its maximum cost ($%.4f) is more than what's left under the cap ($%.4f)", mem.most, max(capUSD, 0))
		if reserve > 0 {
			why += fmt.Sprintf(" once its classifier's most ($%.4f) is held", reserve)
		}
		return memoryOutcome{capStop: why}
	}
	ans, tok, err := call(ctx, harness, mem.callModel, keyEnv, pr.Text)
	if err != nil && ctx.Err() != nil && tok == (llm.Tokens{}) {
		return memoryOutcome{skip: true} // interrupted before it answered: not a run
	}
	var out memoryOutcome
	pr.Tokens = &tok
	var none *llm.NoAnswerError
	var cut *llm.CutOffError
	switch {
	case errors.As(err, &none) || errors.As(err, &cut):
		// The model answered, not in whole: a part of an answer may stop before its pick, so it's
		// never classified. The call was made, so it isn't a failed one.
		pr.Incomplete = noWholeAnswer + err.Error()
	case err != nil:
		pr.Incomplete = "memory baseline: " + err.Error()
		out.failed = true
	}
	pr.Answer = ans
	if mem.priced {
		pr.AgentUSD = mem.price.Cost(price.Tokens{Input: int64(tok.Input), Cached: int64(tok.Cached), CacheWrite: int64(tok.CacheWrite), Output: int64(tok.Output)})
	} else {
		pr.Unpriced = true // counted as $0: see docs/author/pick-studies.md
	}
	return out
}

// overClassifying says why pr's answer can't be classified under the cap ("" when it can): the
// reserve assumed an answer of PickAnswerReserve bytes, and the requests as they will be sent, the
// answer (and the follow-up) in them, may cost more than the run has left of its share (held, less
// its agent's spend).
func overClassifying(p price.Price, provider string, cands []pickCand, st Study, pr *pickRun, held float64) string {
	most := classifyingMostUSD(p, provider, cands, st, pr)
	if left := held - pr.AgentUSD; most > left+1e-9 {
		return fmt.Sprintf("%s classifying an answer may cost $%.4f, more than is left of the run's share of the cap ($%.4f)", notClassifiedCap, most, max(left, 0))
	}
	return ""
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// typicalRun is a cell's typical run, for the estimate: its agent's (expectedAgentUSD, with no
// runs yet; a memory baseline's one call at its most) and a typical classification at judge's
// price; 0, unknown, without a price for either.
func typicalRun(o PickConfig, prices map[string]price.Price, judge price.Price, judgePriced bool) func(*pickCellRun) float64 {
	return func(c *pickCellRun) float64 {
		agent := expectedAgentUSD(c, c.def.Model, prices, nil)
		if c.mode == modeMemory {
			// A memory baseline is one call: its most, at its model's price.
			model := cmp.Or(c.def.Model, harnessapi.PriceModel(c.harness, ""))
			if p, ok := ModelPrice(prices, model); ok && model != "" {
				agent = memoryMaxCost(p, c.harness, model, pickText(c))
			}
		}
		if agent == 0 || !judgePriced {
			return 0
		}
		return agent + ClassifierTypicalUSD(judge, pickText(c), c.st.Followup)
	}
}

// allowPicks is the studies' cells once their estimate is allowed (o.Cost), and the claim on the
// run folder (o.LockDir) taken then, nothing claimed for a refusal: the cells' run numbers are read
// again under it (another pick may have added runs while the estimate waited).
func allowPicks(w io.Writer, o PickConfig, runDir string, studies []Study, typical func(*pickCellRun) float64) (agentCells, memCells []*pickCellRun, estimate *float64, release func(), err error) {
	release = func() {}
	agentCells, memCells, fallbacks := pickCells(runDir, studies, o.columns(), o.Modes, o.WebSearch)
	for _, f := range fallbacks {
		fmt.Fprintln(w, f)
	}
	est, unknown := printPickEstimate(w, append(append([]*pickCellRun(nil), agentCells...), memCells...), o.History, o.Budget, typical)
	if err := o.Cost.Allow(w, est, unknown); err != nil {
		return nil, nil, nil, release, err
	}
	if !unknown {
		estimate = &est
	}
	if o.LockDir == nil {
		return agentCells, memCells, estimate, release, nil
	}
	if release, err = o.LockDir(runDir, true); err != nil {
		return nil, nil, nil, func() {}, err
	}
	agentCells, memCells, _ = pickCells(runDir, studies, o.columns(), o.Modes, o.WebSearch)
	return agentCells, memCells, estimate, release, nil
}

// refused is why RunPicks refuses o before anything: a bad Budget, or no run folder for runs (an
// estimate alone needs none).
func (o PickConfig) refused() error {
	if err := budgetsRefused(Suite{Budget: o.Budget}, nil); err != nil {
		return err
	}
	if o.RunDir == "" && !o.Cost.EstimateOnly {
		return fmt.Errorf("a run folder is required")
	}
	return nil
}

// agentUnpriced is the model whose spend a run left unknown (Result.Unpriced), or, for a record
// whose agent's spend is unknown with none named (a model call the proxy couldn't meter), its
// model; "" when the agent's spend is known.
func agentUnpriced(res Result) string {
	if res.Unpriced == "" && res.Record != nil && res.Record.AgentSpendUnknown() {
		return cmp.Or(res.Record.Harness.Model, "(unknown)")
	}
	return res.Unpriced
}
