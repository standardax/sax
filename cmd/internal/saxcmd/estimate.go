package saxcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"

	"github.com/standardax/sax/checkconfig"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/outrec"
	"github.com/standardax/sax/internal/textfmt"
	"github.com/standardax/sax/results"
)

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

// estimateOf is the estimate for o's harnesses, modes and pick study: priced at sax's built-in
// table, with the runs already in -run-dir (prior) as history, and the classifier and models the
// runs will use (sax.lock, -classifier-provider, -classifier-model, -model).
func estimateOf(c *Config, o options, modes []string, pick bool, prior []results.Run) checkconfig.Estimate {
	dir := filepath.Dir(o.config)
	provider, model := classifier(dir, o.classifierProvider, o.classifierModel)
	return c.Estimate(checkconfig.EstimateInput{Harnesses: splitHarnesses(o.harness), Models: runModels(o, dir), Runs: o.n,
		Modes: modes, Pick: pick, Classifier: checkconfig.Classifier{Provider: provider, Model: model}, Prices: checkconfig.DefaultPrices(),
		History: checkconfig.HistoryOf(prior), ReadyJudge: readyJudgeModel(o, modes)})
}

// readyJudgeModel is the readiness judge's model for the estimate: the outcome judge's (keyless
// runs' readiness uses it), "" when no keyless runs are planned or -no-ready-judge is given.
func readyJudgeModel(o options, modes []string) string {
	if o.noReadyJudge || !slices.Contains(modes, modeKeyless) {
		return ""
	}
	if o.judgeProvider != "" && o.judgeProvider != llm.Anthropic {
		return o.judgeModel
	}
	return cmp.Or(o.judgeModel, llm.DefaultJudgeModel)
}

// estimateOutput is -estimate-only -json's output.
type estimateOutput struct {
	// EstimateUSD is what the runs are expected to cost; Fits compares it with MaxUSD.
	EstimateUSD float64 `json:"estimate_usd"`
	// TaskCapUSD is the worst case of the task runs, each at limits.usd
	// (checkconfig.Estimate.TaskCap), for a caller that reserves money before a run. A pick run
	// has no limit of its own: -max-usd bounds the whole, whatever either figure says.
	TaskCapUSD float64 `json:"task_cap_usd"`
	MaxUSD     float64 `json:"max_usd"`
	Fits       bool    `json:"fits"`
	TaskRuns   int     `json:"task_runs"`
	PickRuns   int     `json:"pick_runs"`
	Parts      string  `json:"parts"`
	// Harnesses are those the estimate counts; Skipped the default harnesses left out, and why.
	Harnesses []string         `json:"harnesses"`
	Skipped   []SkippedHarness `json:"skipped,omitempty"`
	// Lines are the estimate by harness and for the classifier (checkconfig.EstimateLine), each
	// rounded as EstimateUSD is.
	Lines []checkconfig.EstimateLine `json:"lines"`
	// LiveNotice is the live-key notice of a -keyed estimate whose credential is live: what the
	// run would use, under this -max-usd, and the code its -live-notice needs.
	LiveNotice *LiveNotice `json:"live_notice,omitempty"`
	// Prompts are the wordings of the tasks that run, in each of the run's modes, as sax-check
	// sends them: the parts sax-check adds, each with where it came from (checkconfig.Prompt).
	Prompts []checkconfig.Prompt `json:"prompts"`
}

// planSteps returns the task modes and whether the pick study will run for o and mode: not with
// pick.runners when none of its pairs is on o's harnesses.
func planSteps(c *Config, o options, mode string) (modes []string, pick bool) {
	pick = !o.noPick && c.Pick != nil
	if rs := c.Pick.RunnersOn(splitHarnesses(o.harness)); pick && rs != nil && len(rs) == 0 {
		pick = false
	}
	return c.TaskModes(mode, o.accountless), pick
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
	if mode == modeKeyed {
		for _, l := range c.preflightLines() {
			fmt.Fprintln(stderr, l)
		}
	}
	est := estimateOf(c, o, modes, pick, prior)
	if pl, code := startCheckPlan(context.Background(), c, o, mode, pick, est, stderr); code != 0 {
		return code
	} else if pl != nil {
		o.maxUSD = pl.capUSD // what's left of the plan: the cap the estimate fits or not
	}
	total := est.Total()
	writeCheckEstimate(est, sel.Harnesses, o.maxUSD)
	fits := total <= o.maxUSD
	if o.maxUSD == 0 {
		fits = total == 0
	}
	if o.asJSON {
		out := estimateOutput{
			EstimateUSD: math.Round(total*10000) / 10000,
			TaskCapUSD:  math.Round(est.TaskCap*10000) / 10000,
			MaxUSD:      o.maxUSD,
			Fits:        fits,
			TaskRuns:    est.TaskRuns,
			PickRuns:    est.PickRuns,
			Parts:       est.Parts(),
			Harnesses:   sel.Harnesses,
			Skipped:     sel.Skipped,
			Lines:       []checkconfig.EstimateLine{},
			Prompts:     promptsIn(c, modes),
		}
		for _, l := range est.Lines {
			l.USD = math.Round(l.USD*10000) / 10000
			out.Lines = append(out.Lines, l)
		}
		if n, ok := liveNoticeOf(keyedSuite(c, o.config), o.maxUSD, true); ok && mode == modeKeyed {
			out.LiveNotice = &n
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
		fmt.Fprintf(stdout, "sax-check: estimate about $%.2f (%s; %s; cap $%.2f): fits\n", total, est.Parts(), harnessesLine(&sel, nil), o.maxUSD)
	} else {
		need := int(math.Ceil(total))
		if need < 1 {
			need = 1
		}
		fmt.Fprintf(stdout, "sax-check: estimate about $%.2f (%s; %s; cap $%.2f): over (pass -max-usd %d)\n", total, est.Parts(), harnessesLine(&sel, nil), o.maxUSD, need)
	}
	printPrompts(stdout, promptsIn(c, modes), c)
	return 0
}

// writeCheckEstimate records a check's estimate for the new forms' plan (outrec.KindEstimate, only
// when SAX_OUTPUT_RECORDS is set): its task runs as use, its pick runs as pick, each harness's line
// a case of its stage, under the check's cap.
func writeCheckEstimate(est checkconfig.Estimate, harnesses []string, capUSD float64) {
	from := "a typical run at each model's price"
	if est.FromHistory > 0 {
		from += fmt.Sprintf("; %s from what the runs already in -run-dir spent", textfmt.Plural(est.FromHistory, "run"))
	}
	stage := func(name string, runs int, usd float64, what func(l checkconfig.EstimateLine) int) {
		if runs == 0 {
			return
		}
		r := outrec.Estimate{Stage: name, Planned: textfmt.Plural(runs, map[string]string{"use": "task run", "pick": "pick run"}[name]),
			Harnesses: harnesses, USD: outrec.USD(usd), PricedAt: from, CapUSD: outrec.USD(capUSD)}
		for _, l := range est.Lines {
			if n := what(l); n > 0 && l.Harness != "" {
				r.Cases = append(r.Cases, outrec.Case{Case: l.Harness, Plan: textfmt.Plural(n, map[string]string{"use": "task run", "pick": "pick run"}[name]) + " · " + l.Model})
			}
		}
		measure.WriteRecord(outrec.Record{Kind: outrec.KindEstimate, Estimate: &r})
	}
	stage("use", est.TaskRuns, est.Tasks, func(l checkconfig.EstimateLine) int { return l.TaskRuns })
	stage("pick", est.PickRuns, est.PickAgents+est.PickHistory+est.PickClassifier, func(l checkconfig.EstimateLine) int {
		if l.Kind == checkconfig.LineClassifier {
			return 0
		}
		return l.PickRuns
	})
}
