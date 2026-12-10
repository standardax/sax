package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/standardax/sax/internal/harness"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/results"
)

// estimate is what the agent runs are expected to spend, by part; -max-usd, not the estimate, is
// the ceiling.
type estimate struct {
	tasks, pickAgents, pickClassifier, pickHistory float64
	taskCap                                        float64  // the task runs at their cap (limits.usd): the most they spend
	taskRuns, pickRuns, fromHistory                int      // fromHistory: runs priced from earlier runs' spend
	flat                                           []string // harnesses whose pick runs are priced flat: no price for their model
	pickRepo                                       bool     // the pick study has a starter repository (its flat search figure)
}

func (e estimate) total() float64 { return e.tasks + e.pickAgents + e.pickClassifier + e.pickHistory }

// parts is the estimate's breakdown, for the line sax-check prints.
func (e estimate) parts() string {
	var ps []string
	if e.taskRuns > 0 {
		p := fmt.Sprintf("%s $%.2f", textfmt.Plural(e.taskRuns, "task run"), e.tasks)
		if e.tasks < e.taskCap-1e-9 {
			p += fmt.Sprintf(" (at most $%.2f at limits.usd)", e.taskCap)
		}
		ps = append(ps, p)
	}
	if e.pickRuns > 0 {
		p := fmt.Sprintf("%s $%.2f", textfmt.Plural(e.pickRuns, "pick run"), e.pickAgents+e.pickClassifier+e.pickHistory)
		if e.pickAgents+e.pickHistory+e.pickClassifier > 0 {
			p += fmt.Sprintf(" (agents $%.2f, classifier $%.2f", e.pickAgents+e.pickHistory, e.pickClassifier)
			if e.pickHistory > 0 {
				p += fmt.Sprintf("; agents $%.2f of it from earlier runs' cost", e.pickHistory)
			}
			p += ")"
		}
		ps = append(ps, p)
	}
	if e.fromHistory > 0 {
		ps = append(ps, fmt.Sprintf("%s priced from what the runs already in -run-dir spent", textfmt.Plural(e.fromHistory, "run")))
	}
	if len(e.flat) > 0 {
		ps = append(ps, fmt.Sprintf("%s pick runs at a flat figure an agent run (search $%.2f, plain $%.2f; no price for the model)", strings.Join(e.flat, ", "), pickAgentUSD("search", e.pickRepo), pickAgentUSD("plain", e.pickRepo)))
	}
	if len(ps) == 0 {
		return "nothing to run"
	}
	return strings.Join(ps, "; ")
}

// history is what the runs already in -run-dir spent a run, with the model each ran: task runs by
// mode and harness (agent and judge), pick runs' agents by harness, mode and follow-up (pickKey).
type history struct {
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

// historyOf reads runs' spend a run: a pick run's agent only (its classifying is priced at the
// classifier the next runs use). Runs with unknown spend, or that spent nothing (refused before
// they ran), aren't history.
func historyOf(runs []results.Run) history {
	h := history{task: map[string][]spent{}, pick: map[string][]spent{}}
	for _, r := range runs {
		switch {
		case r.Classification != nil:
			c := r.Classification
			if c.Mode == "memory" || c.Unpriced || c.AgentUSD <= 0 {
				continue
			}
			k := pickKey(c.Harness, c.Mode, strings.TrimSpace(c.Followup) != "" || c.FollowupUSD > 0)
			h.pick[k] = append(h.pick[k], spent{c.Model, c.AgentUSD})
		case r.Record != nil:
			rc := r.Record
			if rc.AgentUnpriced != "" || rc.JudgeUnpriced != "" || rc.AgentUSD+rc.JudgeUSD <= 0 {
				continue
			}
			m := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(r.Dir)))) // <run-dir>/<mode>/<case>/<harness>/<i>
			h.task[m+"|"+rc.Harness.Name] = append(h.task[m+"|"+rc.Harness.Name], spent{rc.Harness.Model, rc.AgentUSD + rc.JudgeUSD})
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
// what earlier runs of its mode, harness and model (measure.SameModel) in -run-dir spent, else at a
// typical run at its harness's model's price (measure.TaskRunTypicalUSD, its searches at
// measure.PickPrice's fee), never more than its cap (limits.usd), and at its cap when the model has
// no price. A pick run's agent is priced at the mean of what its harness's earlier pick runs of its
// mode and model, with the follow-up as configured, spent on the agent, else at a typical run of its
// mode at its harness's model's price (measure.PickRunTypicalUSD; models[h], else the harness's
// default), or pickAgentUSD when the model has no price; its classifying always at classifyUSD (a
// typical classification at the classifier's price, the follow-up's call included:
// classifierRunUSD), whatever the history.
func (c *Config) estimate(harnesses []string, n int, modes []string, pick bool, h history, classifyUSD float64, models map[string]string) estimate {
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
			if xs := of(h.task[m+"|"+hn], hn, models[hn]); len(xs) > 0 && runs > 0 {
				per = min(mean(xs), limit)
				e.fromHistory += runs
			} else if p, ok := agentPrice(hn, models[hn]); ok {
				per = min(measure.TaskRunTypicalUSD(measure.PickPrice(hn, p)), limit)
			}
			e.taskRuns += runs
			e.taskCap += float64(runs) * limit
			e.tasks += float64(runs) * per
		}
	}
	if pick {
		e.pickRepo = c.Pick.Repo != ""
		k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5) // runs per harness and mode
		for _, hn := range harnesses {
			p, priced := agentPrice(hn, models[hn])
			for _, pm := range c.Pick.ModesOn(hn) {
				e.pickRuns += k
				e.pickClassifier += float64(k) * classifyUSD
				if xs := of(h.pick[pickKey(hn, pm, c.Pick.Followup)], hn, models[hn]); len(xs) > 0 {
					e.pickHistory += float64(k) * mean(xs)
					e.fromHistory += k
					continue
				}
				agent := pickAgentUSD(pm, e.pickRepo)
				if c.Pick.Followup {
					agent = 2 * agent
				}
				if priced {
					agent = measure.PickRunTypicalUSD(measure.PickPrice(hn, p), pm, c.Pick.Followup, e.pickRepo)
				} else if !slices.Contains(e.flat, hn) {
					e.flat = append(e.flat, hn)
				}
				e.pickAgents += float64(k) * agent
			}
		}
	}
	return e
}

// runModels are the harnesses' models as the runs will use them: -model's, else sax.lock's
// ("" for the harness's own default).
func runModels(o options, suiteDir string) map[string]string {
	lock := readLock(suiteDir)
	out := map[string]string{}
	for _, h := range splitHarnesses(o.harness) {
		out[h] = cmp.Or(o.models[h], lock.Harnesses[h].Model)
	}
	return out
}

// agentPrice is the price of the model harness h's runs use (measure.RunModel), as the price table
// names it.
func agentPrice(h, model string) (price.Price, bool) {
	return measure.ModelPrice(price.Default(), measure.RunModel(h, model))
}

// pickAgentUSD is a pick agent run's estimate in mode when its model has no price: the default harness's
// plain pick runs on Sonnet 5.5 spent about $0.04 an agent run in a 30-run measurement, so plain's
// is $0.07, leaving headroom for longer runs; another mode's is plain's scaled by its typical run
// against plain's at Sonnet 5.5's price, searches included (search about five and a half times plain
// with a starter repository, repo, and about three and a third without). -max-usd caps the spend
// whatever the estimate.
func pickAgentUSD(mode string, repo bool) float64 {
	const plain = 0.07
	p := price.Default()[harness.DefaultsOf(harness.Default).Model]
	base := measure.PickRunTypicalUSD(p, "plain", false, repo)
	if base == 0 {
		return plain
	}
	return plain * measure.PickRunTypicalUSD(p, mode, false, repo) / base
}

// classifierRunUSD is a typical classification's cost at the pick classifier's price (the prompts'
// mean length; with pick.followup, the follow-up's own call too), 0 without a pick study or a price for its model (refuseBeforeProbe and envPrecheck refuse that).
func classifierRunUSD(c *Config, suiteDir, classifierProvider, classifierModel string) float64 {
	if c.Pick == nil || len(c.Pick.Prompts) == 0 {
		return 0
	}
	_, model := classifier(suiteDir, classifierProvider, classifierModel)
	p, ok := price.Default()[model]
	if !ok {
		return 0
	}
	t := 0.0
	for _, pr := range c.Pick.Prompts {
		t += measure.ClassifierTypicalUSD(p, pr.Text, c.Pick.Followup)
	}
	return t / float64(len(c.Pick.Prompts))
}

// estimateOutput is -estimate-only -json's output.
type estimateOutput struct {
	EstimateUSD float64 `json:"estimate_usd"`
	MaxUSD      float64 `json:"max_usd"`
	Fits        bool    `json:"fits"`
	TaskRuns    int     `json:"task_runs"`
	PickRuns    int     `json:"pick_runs"`
	Parts       string  `json:"parts"`
	// Harnesses are those the estimate counts; Skipped the default harnesses left out, and why.
	Harnesses []string         `json:"harnesses"`
	Skipped   []SkippedHarness `json:"skipped,omitempty"`
}

// planSteps returns the task modes and whether the pick study will run for o and mode.
func planSteps(c *Config, o options, mode string) (modes []string, pick bool) {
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
	return modes, !o.noPick && c.Pick != nil
}

// runEstimateOnly computes and prints the offline cost estimate without creating -run-dir,
// probing the network or calling Docker, for the harnesses sel chose (without -harness, only
// whether each default's key variable is set was read). It exits 0 whether the estimate fits
// -max-usd or not, matching sax's own -estimate-only.
func runEstimateOnly(c *Config, o options, sel Selection, mode string, warns []string, stdout, stderr io.Writer) int {
	for _, w := range warns {
		fmt.Fprintln(stderr, "warning:", w)
	}
	var prior []results.Run
	if o.runDir != "" {
		var err error
		if prior, err = walkRuns(o.runDir); err != nil {
			fmt.Fprintf(stderr, "can't read earlier runs in %s: %v\n", o.runDir, err)
			return 1
		}
	}
	modes, pick := planSteps(c, o, mode)
	est := c.estimate(splitHarnesses(o.harness), o.n, modes, pick, historyOf(prior), classifierRunUSD(c, filepath.Dir(o.config), o.classifierProvider, o.classifierModel), runModels(o, filepath.Dir(o.config)))
	total := est.total()
	fits := total <= o.maxUSD
	if o.maxUSD == 0 {
		fits = total == 0
	}
	if o.asJSON {
		out := estimateOutput{
			EstimateUSD: math.Round(total*10000) / 10000,
			MaxUSD:      o.maxUSD,
			Fits:        fits,
			TaskRuns:    est.taskRuns,
			PickRuns:    est.pickRuns,
			Parts:       est.parts(),
			Harnesses:   sel.Harnesses,
			Skipped:     sel.Skipped,
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if fits {
		fmt.Fprintf(stdout, "sax-check: estimate about $%.2f (%s; %s; cap $%.2f): fits\n", total, est.parts(), harnessesLine(&sel, nil), o.maxUSD)
	} else {
		need := int(math.Ceil(total))
		if need < 1 {
			need = 1
		}
		fmt.Fprintf(stdout, "sax-check: estimate about $%.2f (%s; %s; cap $%.2f): over (pass -max-usd %d)\n", total, est.parts(), harnessesLine(&sel, nil), o.maxUSD, need)
	}
	return 0
}
