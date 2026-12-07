package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/results"
)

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
// runs (agent and classifier) by harness and mode (plain, research).
type history struct {
	task map[string][]float64 // mode + "|" + harness
	pick map[string][]float64 // harness + "|" + mode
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
			h.pick[c.Harness+"|"+c.Mode] = append(h.pick[c.Harness+"|"+c.Mode], c.CostUSD)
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
// pick runs of its mode spent (agent and classifier), else at pickAgentUSD plus classifyUSD (a
// typical classification at the classifier's price).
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
		k := len(c.Pick.Prompts) * max(c.Pick.Runs, 5) // runs per harness and mode
		for _, hn := range harnesses {
			for _, pm := range c.Pick.pickModes() {
				e.pickRuns += k
				if xs := h.pick[hn+"|"+pm]; len(xs) > 0 {
					e.pickHistory += float64(k) * mean(xs)
					e.fromHistory += k
					continue
				}
				agent, classify := pickAgentUSD, classifyUSD
				if c.Pick.Followup {
					agent, classify = 2*agent, 2*classify // a second turn, and its reply to classify
				}
				e.pickAgents += float64(k) * agent
				e.pickClassifier += float64(k) * classify
			}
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
