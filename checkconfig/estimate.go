package checkconfig

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/results"
)

// The task modes: how a task's key is given.
const (
	ModeKeyless     = "keyless"     // the key as a placeholder the proxy never swaps
	ModeKeyed       = "keyed"       // the real key, swapped by the proxy
	ModeAccountless = "accountless" // no key: the vendor's accountless flow
)

// The estimate lines' kinds.
const (
	LineHarness    = "harness"    // a harness's agent runs, task and pick (task only with pick.runners)
	LinePick       = "pick"       // a pick.runners pair's pick runs
	LineClassifier = "classifier" // the pick study's classifying
)

// Price is a model's price, per million tokens and per 1,000 web searches: sax's price table's
// entry, its fields only.
type Price price.Price

// DefaultPrices is sax's built-in price table (a fresh copy each call).
func DefaultPrices() map[string]Price {
	out := map[string]Price{}
	for m, p := range price.Default() {
		out[m] = Price(p)
	}
	return out
}

// internalPrices is a price table as sax's pricing reads it: nil for the built-in one.
func internalPrices(t map[string]Price) map[string]price.Price {
	if t == nil {
		return price.Default()
	}
	out := make(map[string]price.Price, len(t))
	for m, p := range t {
		out[m] = price.Price(p)
	}
	return out
}

// RunsIn reports whether task t runs in mode: an accountless task only in ModeAccountless, any
// other in ModeKeyless and ModeKeyed.
func (t Task) RunsIn(mode string) bool {
	if t.Accountless {
		return mode == ModeAccountless
	}
	return mode == ModeKeyless || mode == ModeKeyed
}

// TaskModes are the modes a run in mode (ModeKeyless or ModeKeyed) covers: mode for the tasks with
// a key, and ModeAccountless for the accountless ones when accountless (-allow-accountless).
func (c *Config) TaskModes(mode string, accountless bool) []string {
	var modes []string
	for _, t := range c.Tasks {
		m := mode
		if t.Accountless {
			if !accountless {
				continue
			}
			m = ModeAccountless
		}
		if t.RunsIn(m) && !slices.Contains(modes, m) {
			modes = append(modes, m)
		}
	}
	return modes
}

// RunLimits are limits with their defaults filled: $1.50, 2 turns, 12 minutes and 200 requests
// with the key a task run.
func (c *Config) RunLimits() LimitsConf {
	l := LimitsConf{USD: 1.5, Turns: 2, TimeoutMinutes: 12, MaxRequests: MaxRequestsDefault}
	if c.Limits != nil {
		if c.Limits.USD > 0 && !math.IsInf(c.Limits.USD, 1) {
			l.USD = c.Limits.USD
		}
		if c.Limits.Turns > 0 {
			l.Turns = c.Limits.Turns
		}
		if c.Limits.TimeoutMinutes > 0 {
			l.TimeoutMinutes = c.Limits.TimeoutMinutes
		}
		l.Parallel = max(c.Limits.Parallel, 0)
		if c.Limits.MaxRequests > 0 {
			l.MaxRequests = c.Limits.MaxRequests
		}
	}
	return l
}

// Classifier is the pick study's classifier, as resolved: its provider ("" for the model's own) and
// model, a bare model ID ("claude-opus-5-5").
type Classifier struct{ Provider, Model string }

// EstimateInput is what an estimate is made for, every part given.
type EstimateInput struct {
	Harnesses []string          // the harnesses that run (names HarnessRefusals accepts)
	Models    map[string]string // harness to the model its runs ask for; absent or "": its default
	Runs      int               // each task's runs per harness and mode (-n)
	Modes     []string          // the task modes that run (TaskModes)
	Pick      bool              // whether the pick study runs (when vendor.json has one)
	// Classifier is the pick study's classifier; with no model, its classifying is priced at 0.
	Classifier Classifier
	// Prices is the price table: nil for DefaultPrices, an empty one prices nothing. A pick run's
	// flat figure, for a model with no price, stays calibrated on the built-in table.
	Prices map[string]Price
	// History is what earlier runs spent (HistoryOf); the zero value has none: a cold estimate.
	History History
	// ReadyJudge is the readiness judge's model ("" when keyless runs aren't judged for readiness:
	// -no-ready-judge, or no judge): each keyless run of a task that needs the key adds its 3
	// calls (ReadyJudgeRunUSD), unless earlier runs price it (their judging is in their spend).
	ReadyJudge string
}

// ReadyJudgeRunUSD is what the readiness judge typically spends on one keyless use run at price p:
// 3 samples, each a call reading a pack of about 7,000 tokens with the instructions and answering
// in about 700.
func ReadyJudgeRunUSD(p Price) float64 {
	return 3 * (7000*p.Input + 700*p.Output) / 1e6
}

// Estimate is what the agent runs are expected to spend, by part, by harness and for the
// classifier: an expected figure, not a bound (sax-check's -max-usd is the bound).
type Estimate struct {
	// Tasks are the task runs' figure, TaskCap what they'd spend each at limits.usd: their worst
	// case, for a caller that reserves money (-estimate-only -json's task_cap_usd), never the
	// estimate.
	Tasks, TaskCap float64
	// PickAgents are the pick runs' agents priced from their model, PickHistory those priced from
	// earlier runs, PickClassifier their classifying.
	PickAgents, PickHistory, PickClassifier float64
	// ReadyJudge is the readiness judge's part of Tasks: keyless use runs priced cold.
	ReadyJudge         float64
	TaskRuns, PickRuns int // the runs counted
	FromHistory        int // the runs priced from earlier runs' spend
	// Flat are the harnesses (a pick.runners pair as "harness (model)") whose pick runs are priced
	// at the flat figure: no price for their model.
	Flat []string
	// Lines are one per harness, in EstimateInput.Harnesses' order, then, with pick.runners, one
	// per pair that runs (LinePick, in pick.runners' order), then the classifier's when pick runs
	// run. Their USD add up to Total.
	Lines []EstimateLine

	pickRepo bool // the pick study has a starter repository (its flat search figure)
}

// EstimateLine is one harness's part of an estimate, or the classifier's.
type EstimateLine struct {
	Kind    string `json:"kind"` // LineHarness, LinePick or LineClassifier
	Harness string `json:"harness,omitempty"`
	// Model is the model the runs use: the harness's, as asked for or its default; a pick.runners
	// pair's; the classifier's.
	Model string `json:"model"`
	// PickModel is the model the harness's pick runs use when it isn't Model: a harness whose pick
	// runs default to a cheaper model (agy's), with none asked for.
	PickModel string `json:"pick_model,omitempty"`
	// Provider is the provider whose API bills the line (anthropic, openai, gemini), "" when it
	// can't be told: a caller splitting a reservation by provider handles "" (an unknown harness,
	// a model it can't place) itself.
	Provider string `json:"provider"`
	TaskRuns int    `json:"task_runs"`
	// PickRuns are the harness's pick runs; on the classifier's line, every pick run it classifies.
	PickRuns int `json:"pick_runs"`
	// USD is the line's figure, expected, not a bound: a harness's task runs (a typical agent run;
	// priced from earlier runs, their judging too) and its pick runs' agents; the classifier's
	// classifying. A harness's runs can spend up to limits.usd each whatever the figure.
	USD float64 `json:"usd"`
	// Priced reports whether the price table has the model (and PickModel, for a line with pick runs). Without it a task run counts at its cap
	// and a pick run at the flat figure, unless earlier runs price it; an unpriced classifier's
	// line is 0 (sax-check refuses to run one under a cap).
	Priced bool `json:"priced"`
}

// Total is the estimate's figure.
func (e Estimate) Total() float64 { return e.Tasks + e.PickAgents + e.PickClassifier + e.PickHistory }

// Parts is the estimate's breakdown, for the line sax-check prints.
func (e Estimate) Parts() string {
	var ps []string
	if e.TaskRuns > 0 {
		p := fmt.Sprintf("%s $%.2f", textfmt.Plural(e.TaskRuns, "task run"), e.Tasks)
		if e.ReadyJudge > 0 {
			p += fmt.Sprintf(" (the readiness judge $%.2f of it)", e.ReadyJudge)
		}
		ps = append(ps, p)
	}
	if e.PickRuns > 0 {
		p := fmt.Sprintf("%s $%.2f", textfmt.Plural(e.PickRuns, "pick run"), e.PickAgents+e.PickClassifier+e.PickHistory)
		if e.PickAgents+e.PickHistory+e.PickClassifier > 0 {
			p += fmt.Sprintf(" (agents $%.2f, classifier $%.2f", e.PickAgents+e.PickHistory, e.PickClassifier)
			if e.PickHistory > 0 {
				p += fmt.Sprintf("; agents $%.2f of it from earlier runs' cost", e.PickHistory)
			}
			p += ")"
		}
		ps = append(ps, p)
	}
	if e.FromHistory > 0 {
		ps = append(ps, fmt.Sprintf("%s priced from what the runs already in -run-dir spent", textfmt.Plural(e.FromHistory, "run")))
	}
	if len(e.Flat) > 0 {
		ps = append(ps, fmt.Sprintf("%s pick runs at a flat figure an agent run (search $%.2f, plain $%.2f; no price for the model)", strings.Join(e.Flat, ", "), FlatPickRunUSD("search", e.pickRepo), FlatPickRunUSD("plain", e.pickRepo)))
	}
	if len(ps) == 0 {
		return "nothing to run"
	}
	return strings.Join(ps, "; ")
}

// History is what earlier runs spent a run, with the model each ran: task runs by mode and
// harness (agent and judge), pick runs' agents by harness, mode and follow-up (pickKey).
type History struct {
	task map[string][]spent // mode + "|" + harness
	pick map[string][]spent // pickKey
}

// pickKey is a pick run's history key: its harness and mode, and "|followup" when it had one.
func pickKey(harness, mode string, followup bool) string {
	if followup {
		return harness + "|" + mode + "|followup"
	}
	return harness + "|" + mode
}

// spent is one earlier run's spend and the model it ran.
type spent struct {
	model string
	usd   float64
}

// of is the spends in xs of runs of the model harness h's runs of model use (measure.SameModel).
func of(xs []spent, h, model string) []float64 {
	var out []float64
	for _, x := range xs {
		if measure.SameModel(h, model, x.model) {
			out = append(out, x.usd)
		}
	}
	return out
}

// HistoryOf reads runs' spend a run: a pick run's agent only (its classifying is priced at the
// classifier the next runs use). Runs with unknown spend, or that spent nothing (refused before
// they ran), aren't history. A task run's Dir ends in <mode>/<case>/<harness>/<i>, as results.Walk
// gives it.
func HistoryOf(runs []results.Run) History {
	h := History{task: map[string][]spent{}, pick: map[string][]spent{}}
	for _, r := range runs {
		switch {
		case r.Classification != nil:
			c := r.Classification
			if c.Mode == "memory" || c.Unpriced || c.Estimated || c.AgentUSD <= 0 {
				continue
			}
			k := pickKey(c.Harness, c.Mode, strings.TrimSpace(c.Followup) != "" || c.FollowupUSD > 0)
			h.pick[k] = append(h.pick[k], spent{c.Model, c.AgentUSD})
		case r.Record != nil:
			rc := r.Record
			// A run cut short by its environment or its provider (IncompleteKind) isn't a typical run's spend.
			// So is one whose spend was counted from what streamed or at its cap (SpendEstimated).
			if rc.AgentSpendUnknown() || rc.JudgeUnpriced != "" || rc.AgentUSD+rc.JudgeUSD <= 0 || rc.IncompleteKind != "" || rc.SpendEstimated() {
				continue
			}
			m := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Clean(r.Dir))))) // <run-dir>/<mode>/<case>/<harness>/<i>
			h.task[m+"|"+rc.Harness.Name] = append(h.task[m+"|"+rc.Harness.Name], spent{rc.Harness.Model, rc.AgentUSD + rc.JudgeUSD})
		}
	}
	return h
}

// mulSat and addSat are a*b and a+b for counts (never negative), at most math.MaxInt: a huge -n
// or pick.runs can't wrap a count negative.
func mulSat(a, b int) int {
	if a > 0 && b > math.MaxInt/a {
		return math.MaxInt
	}
	return a * b
}

func addSat(a, b int) int {
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func mean(xs []float64) float64 {
	t := 0.0
	for _, x := range xs {
		t += x
	}
	return t / float64(len(xs))
}

// Estimate is what the agent runs are expected to spend. A task run is priced at the mean of
// what earlier runs of its mode, harness and model (measure.SameModel) spent, else at a typical
// run on its harness at its model's price (measure.TaskRunHarnessUSD: a harness whose measured
// runs need more tokens counts more, its searches at measure.PickPrice's fee), never more than its
// cap (limits.usd), and at its cap when the model has
// no price. A pick run's agent is priced at the mean of what its harness's earlier pick runs of its
// mode and model, with the follow-up as configured, spent on the agent, else at a typical run of its
// mode at its harness's pick model's price (measure.PickRunTypicalUSD; harness.PickModel: in.Models[h],
// else the harness's pick model, else its default), or pickAgentUSD when the model has no price; its classifying always at a typical
// classification at the classifier's price (the follow-up's call included), whatever the history.
// With pick.runners, the pick runs are those of the pairs on in.Harnesses (Pick.RunnersOn), each at
// its own model, whatever in.Models, on a line of its own.
func (c *Config) Estimate(in EstimateInput) Estimate {
	var e Estimate
	prices := internalPrices(in.Prices)
	h, n := in.History, max(in.Runs, 0)
	limit := c.RunLimits().USD
	lines := make([]EstimateLine, len(in.Harnesses))
	for i, hn := range in.Harnesses {
		model := measure.RunModel(hn, in.Models[hn])
		_, priced := measure.ModelPrice(prices, model)
		lines[i] = EstimateLine{Kind: LineHarness, Harness: hn, Model: model, Provider: harnessProvider(hn, model), Priced: priced}
	}
	readyUSD := 0.0
	if p, ok := prices[in.ReadyJudge]; ok && in.ReadyJudge != "" {
		readyUSD = ReadyJudgeRunUSD(Price(p))
	}
	for _, m := range in.Modes {
		tasks, keyed := 0, 0
		for _, t := range c.Tasks {
			if t.RunsIn(m) {
				tasks++
				if m == ModeKeyless && !t.KeyOptional && c.Credential != nil {
					keyed++
				}
			}
		}
		for i, hn := range in.Harnesses {
			runs := mulSat(tasks, n)
			per := limit
			if xs := of(h.task[m+"|"+hn], hn, in.Models[hn]); len(xs) > 0 && runs > 0 {
				per = min(mean(xs), limit)
				e.FromHistory = addSat(e.FromHistory, runs)
			} else {
				if p, ok := agentPrice(prices, hn, in.Models[hn]); ok {
					per = min(measure.TaskRunHarnessUSD(hn, p), limit)
				}
				// The readiness judge, on the keyless runs of tasks that need the key: beside the run's cap.
				ready := float64(mulSat(keyed, n)) * readyUSD
				e.ReadyJudge += ready
				e.Tasks += ready
				lines[i].USD += ready
			}
			e.TaskRuns = addSat(e.TaskRuns, runs)
			e.TaskCap += float64(runs) * limit
			e.Tasks += float64(runs) * per
			lines[i].TaskRuns = addSat(lines[i].TaskRuns, runs)
			lines[i].USD += float64(runs) * per
		}
	}
	if in.Pick && c.Pick != nil && len(c.Pick.Prompts)+len(c.Pick.HeadToHead) > 0 {
		classifyUSD := c.classifierRunUSD(prices, in.Classifier.Model)
		e.pickRepo = c.Pick.Repo != ""
		k := addSat(mulSat(len(c.Pick.Prompts), max(c.Pick.Runs, 5)), c.h2hRuns()) // runs per harness and mode
		// pickRuns adds a pick column's runs to the estimate and to line l: harness hn at model.
		pickRuns := func(l *EstimateLine, hn, model, flat string) {
			p, priced := agentPrice(prices, hn, model)
			if modes := c.Pick.ModesOn(hn); len(modes) > 0 && l.TaskRuns == 0 {
				l.Priced = priced // a pick-only line: its pick model's
			} else if len(modes) > 0 {
				l.Priced = l.Priced && priced
			}
			for _, pm := range c.Pick.ModesOn(hn) {
				e.PickRuns = addSat(e.PickRuns, k)
				e.PickClassifier += float64(k) * classifyUSD
				l.PickRuns = addSat(l.PickRuns, k)
				if xs := of(h.pick[pickKey(hn, pm, c.Pick.Followup)], hn, model); len(xs) > 0 {
					e.PickHistory += float64(k) * mean(xs)
					e.FromHistory = addSat(e.FromHistory, k)
					l.USD += float64(k) * mean(xs)
					continue
				}
				agent := FlatPickRunUSD(pm, e.pickRepo)
				if c.Pick.Followup {
					agent = 2 * agent
				}
				if priced {
					agent = measure.PickRunTypicalUSD(measure.PickPrice(hn, p), pm, c.Pick.Followup, e.pickRepo)
				} else if !slices.Contains(e.Flat, flat) {
					e.Flat = append(e.Flat, flat)
				}
				e.PickAgents += float64(k) * agent
				l.USD += float64(k) * agent
			}
		}
		if rs := c.Pick.RunnersOn(in.Harnesses); rs != nil {
			for _, r := range rs {
				l := EstimateLine{Kind: LinePick, Harness: r.Harness, Model: measure.RunModel(r.Harness, r.Model), Provider: harnessProvider(r.Harness, r.Model)}
				pickRuns(&l, r.Harness, r.Model, measure.RunnerLabel(r.Harness, r.Model))
				lines = append(lines, l)
			}
		} else {
			for i, hn := range in.Harnesses {
				model := harness.PickModel(hn, in.Models[hn]) // -model's or sax.lock's, else the harness's pick model
				if m := measure.RunModel(hn, model); m != lines[i].Model && len(c.Pick.ModesOn(hn)) > 0 {
					lines[i].PickModel = m
				}
				pickRuns(&lines[i], hn, model, hn)
			}
		}
		if e.PickRuns > 0 {
			_, priced := prices[in.Classifier.Model]
			provider := in.Classifier.Provider
			if provider == "" {
				provider, _ = llm.ProviderOf(in.Classifier.Model)
			}
			lines = append(lines, EstimateLine{Kind: LineClassifier, Model: in.Classifier.Model, Provider: provider,
				PickRuns: e.PickRuns, USD: e.PickClassifier, Priced: priced && in.Classifier.Model != ""})
		}
	}
	e.Lines = lines
	return e
}

// harnessProvider is the provider whose API bills harness h's runs of model: the harness's own
// (Claude Code's Anthropic, Codex's OpenAI), else, for a harness that runs several providers', the
// model's ("claude-…", "openai:…", "anthropic/…"); "" when neither tells.
func harnessProvider(h, model string) string {
	if p := harness.Of(h).ModelProvider; p != "" {
		return p
	}
	if p, _ := llm.ProviderOf(model); p != "" {
		return p
	}
	p, _ := llm.ProviderOf(harness.ModelID(model))
	return p
}

// agentPrice is the price of the model harness h's runs use (measure.RunModel), as the price table
// names it.
func agentPrice(prices map[string]price.Price, h, model string) (price.Price, bool) {
	return measure.ModelPrice(prices, measure.RunModel(h, model))
}

// FlatPickRunUSD is a pick agent run's estimate in mode when its model has no price: the default harness's
// plain pick runs on Sonnet 5.5 spent about $0.04 an agent run in a 30-run measurement, so plain's
// is $0.07, leaving headroom for longer runs; another mode's is plain's scaled by its typical run
// against plain's at the default model's price (the built-in table's), searches included (search about
// five and a half times plain with a starter repository, repo, and about three and a third
// without). -max-usd caps the spend whatever the estimate.
func FlatPickRunUSD(mode string, repo bool) float64 {
	const plain = 0.07
	p := price.Default()[harness.DefaultsOf(harness.Default).Model]
	base := measure.PickRunTypicalUSD(p, "plain", false, repo)
	if base == 0 {
		return plain
	}
	return plain * measure.PickRunTypicalUSD(p, mode, false, repo) / base
}

// classifierRunUSD is a typical classification's cost at the pick classifier's price (the prompts'
// mean length; with pick.followup, the follow-up's own call too), 0 without a pick study or a
// price for its model (sax-check refuses that before the probe and in its precheck).
func (c *Config) classifierRunUSD(prices map[string]price.Price, model string) float64 {
	if c.Pick == nil || len(c.Pick.Prompts)+len(c.Pick.HeadToHead) == 0 || model == "" {
		return 0
	}
	p, ok := prices[model]
	if !ok {
		return 0
	}
	// The mean over the runs: each open prompt's max(runs, 5), each head-to-head's own runs.
	t, n := 0.0, 0
	per := max(c.Pick.Runs, 5)
	for _, pr := range c.Pick.Prompts {
		t += float64(per) * measure.ClassifierTypicalUSD(p, pr.Text, c.Pick.Followup)
		n += per
	}
	for _, h := range c.Pick.HeadToHead {
		t += float64(h.H2HRuns()) * measure.ClassifierTypicalUSD(p, h.Rendered(h.Candidates), c.Pick.Followup)
		n += h.H2HRuns()
	}
	return t / float64(n)
}
