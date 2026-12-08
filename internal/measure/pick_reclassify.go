package measure

// pick -reclassify: the classifier again over a pick run folder's saved answers, with no agent
// run, so a change to a study's Current or Outdated lists, its peers or the classifier itself
// needs no new runs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/verdict"
)

// PrevClassificationFile is where -reclassify keeps a run's earlier classification.json.
const PrevClassificationFile = "classification.prev.json"

// Reclassify classifies again every answer saved under o.RunDir (each classification.json whose
// study the suite still has, o.Study's alone when given) with the suite's current studies and
// product, and rewrites pick.json from every run in the folder. A run's earlier classification
// is kept beside it (PrevClassificationFile); its classifying spend adds to what the run already
// spent (judge_usd, and its record.json's). Runs with no answer are left as they are. The
// estimate (two classifier calls a run at most) is checked against o.Cost first, and the suite's
// Budget bounds the calls made.
func Reclassify(ctx context.Context, w io.Writer, o PickConfig) (PickResult, error) {
	var out PickResult
	if o.RunDir == "" {
		return out, fmt.Errorf("a run folder is required")
	}
	if f := PickFindings(o.Product, o.Studies); len(f) > 0 {
		return out, fmt.Errorf("%s", strings.Join(f, "; "))
	}
	studies := map[string]Study{}
	for _, st := range o.Studies {
		studies[st.ID] = st
	}
	if o.Study != "" {
		if _, ok := studies[o.Study]; !ok {
			return out, fmt.Errorf("no pick study %q", o.Study)
		}
	}
	runs, webs, err := readPickRuns(o.RunDir)
	if err != nil {
		return out, err
	}
	var todo []int
	for i, r := range runs {
		_, known := studies[r.Study]
		if known && (o.Study == "" || r.Study == o.Study) && r.Incomplete == "" && strings.TrimSpace(r.Answer) != "" {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return out, fmt.Errorf("no saved answer to classify under %s", o.RunDir)
	}
	prices, err := price.Table(o.PricesFile)
	if err != nil {
		return out, err
	}
	// The estimate needs only the classifier's model, not its key: -estimate-only and a refusal
	// come before any key is read.
	model := o.JudgeModel
	if o.Classify == nil && model == "" {
		model = llm.DefaultModel(o.JudgeProvider)
	}
	// At most two calls a run (one retry), each its prompt and the answer in (ClassifierMostUSD).
	p, priced := prices[model]
	per := func(r pickRun) float64 {
		return ClassifierMostUSD(p, o.JudgeProvider, r.Text, len(r.Answer)+len(r.Followup))
	}
	est := 0.0
	for _, i := range todo {
		est += per(runs[i])
	}
	if priced {
		fmt.Fprintf(w, "reclassifying %d saved answers under %s: at most $%.2f\n", len(todo), o.RunDir, est)
	} else {
		fmt.Fprintf(w, "reclassifying %d saved answers under %s: cost unknown (no price for the classifier's model %q)\n", len(todo), o.RunDir, model)
	}
	if !priced && o.Budget > 0 && !o.Cost.EstimateOnly {
		// The Budget couldn't stop the calls: their spend can't be counted against it.
		return out, fmt.Errorf("no price for the classifier's model %q, so its spend can't be counted against the suite's budget ($%.2f): give it in -prices", model, o.Budget)
	}
	if err := o.Cost.Allow(w, est, !priced); err != nil {
		return out, err
	}
	if o.Classify == nil {
		tm, err := llm.NewText(llm.Config{Provider: o.JudgeProvider, Model: o.JudgeModel, KeyRef: o.JudgeKeyEnv})
		if err != nil {
			return out, fmt.Errorf("the classifier: %w", err)
		}
		if err := tm.CheckAuth(); err != nil {
			return out, fmt.Errorf("classifying answers needs the judge's key: %w", err)
		}
		o.Classify = textClassifier(ctx, tm)
	}
	spent, done := 0.0, 0
	stopped, unpriced := "", ""
	for _, i := range todo {
		if ctx.Err() != nil {
			stopped = ctx.Err().Error()
			break
		}
		old := runs[i]
		if o.Budget > 0 && spent+per(old) > o.Budget {
			stopped = fmt.Sprintf("the suite's budget ($%.2f) leaves too little for another run ($%.2f spent)", o.Budget, spent)
			break
		}
		nr := reclassified(old)
		before := nr.JudgeUsage.Clone() // classifyAnswer adds to nr's ByModel in place
		classifyAnswer(&nr, studies[old.Study], o.Product, o.Classify)
		callUSD, callUnpriced := UsageUSD(nr.JudgeUsage.Since(before), prices)
		nr.JudgeUSD, nr.JudgeUnpriced = UsageUSD(nr.JudgeUsage, prices)
		nr.CostUSD = nr.AgentUSD + nr.JudgeUSD
		spent += callUSD
		if err := saveReclassified(old, nr); err != nil {
			return out, Failed(fmt.Errorf("%s: %w", old.Dir, err))
		}
		runs[i] = nr
		done++
		fmt.Fprintln(w, pickLine(nr))
		if callUnpriced != "" {
			unpriced = callUnpriced
			if o.Budget > 0 {
				stopped = fmt.Sprintf("no price for the classifier's model %s, so its spend can't be counted against the suite's budget ($%.2f)", callUnpriced, o.Budget)
				break
			}
		}
	}
	out.Cells = aggregatePicksWith(runs, o.evidenceIn(webs))
	keepStops(o.RunDir, out.Cells)
	out.SpentUSD = spent
	if unpriced != "" {
		out.Notes = append(out.Notes, fmt.Sprintf("reclassified %d of %d saved answers, spending $%.2f and an unknown amount (no price for %s: give it in -prices)", done, len(todo), spent, unpriced))
	} else {
		out.Notes = append(out.Notes, fmt.Sprintf("reclassified %d of %d saved answers, spending $%.2f", done, len(todo), spent))
	}
	if stopped != "" {
		out.Notes = append(out.Notes, "stopped: "+stopped)
	}
	out.SchemaVersion = verdict.SchemaVersion
	if err := writeJSON(filepath.Join(o.RunDir, "pick.json"), out); err != nil {
		return out, Failed(err)
	}
	out.written = true
	if stopped != "" {
		return out, Failed(fmt.Errorf("reclassifying stopped: %s", stopped))
	}
	return out, nil
}

// reclassified is old with its classification cleared: what the run was and what it spent stay
// (the agent's of a classification from before the split, its cost; its classifier usage a copy,
// which classifying adds to without changing old's).
func reclassified(old pickRun) pickRun {
	return pickRun{Dir: old.Dir, Study: old.Study, Segment: old.Segment, Prompt: old.Prompt, Harness: old.Harness,
		Model: old.Model, Mode: old.Mode, Run: old.Run, Started: old.Started, SaxRev: old.SaxRev, WebSearch: old.WebSearch, Text: old.Text, Answer: old.Answer, Followup: old.Followup, FollowupUSD: old.FollowupUSD,
		Skills: old.Skills, AgentUSD: agentSpend(old.AgentUSD, old.JudgeUSD, old.CostUSD), Unpriced: old.Unpriced,
		Tokens: old.Tokens, JudgeUsage: old.JudgeUsage.Clone()}
}

// saveReclassified keeps the run's classification.json as PrevClassificationFile, replaces
// classification.json with nr, whole (a rename), and then carries the classifying spend into its
// record.json, whole too. A record.json that doesn't read stops it before anything changes. The
// classification goes first because it carries the run's classifier usage: a -reclassify run
// again after an interruption between the two adds its calls to it, so record.json's judge_usd,
// written from it, keeps every call's spend.
func saveReclassified(old, nr pickRun) error {
	cur := filepath.Join(old.Dir, "classification.json")
	b, err := os.ReadFile(cur)
	if err != nil {
		return err
	}
	writeRecord, err := judgedRecord(old.Dir, nr.JudgeUSD, nr.JudgeUnpriced)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(old.Dir, PrevClassificationFile), b, 0o600); err != nil {
		return err
	}
	nr.SchemaVersion = verdict.SchemaVersion
	if err := replaceJSON(cur, nr); err != nil {
		return err
	}
	return writeRecord()
}

// readPickRuns reads the classification.json of every committed pick run under dir (store.Local's
// RunFiles: never one inside a run's folder, such as a saved study in the agent's snapshot), in
// path order, and what each agent run's record shows of the web, by its Dir. Both files are read
// as the local store reads them: regular files only, never through a symlink nor blocking on a
// FIFO.
func readPickRuns(dir string) ([]pickRun, map[string]*pickWeb, error) {
	ctx := context.Background()
	files, err := store.Local{}.RunFiles(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	for _, f := range files {
		if path.Base(f) == "classification.json" {
			paths = append(paths, filepath.FromSlash(f))
		}
	}
	sort.Strings(paths)
	var out []pickRun
	webs := map[string]*pickWeb{}
	for _, p := range paths {
		runDir := filepath.Dir(p)
		b, err := (store.Local{}).ReadFile(ctx, runDir, "classification.json")
		if err != nil {
			return nil, nil, err
		}
		var r pickRun
		if err := verdict.CheckFile(p, b, true); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, err)
		}
		r.Dir = runDir
		if w := backfillFromRecord(&r, func() ([]byte, error) { return (store.Local{}).ReadFile(ctx, runDir, "record.json") }, true); w != nil {
			webs[r.Dir] = w
		}
		out = append(out, r)
	}
	return out, webs, nil
}

// keepStops carries each cell's Stopped from the folder's earlier pick.json: why its runs ended
// is the runs', not the classifier's.
func keepStops(dir string, cells []pickCell) {
	b, err := os.ReadFile(filepath.Join(dir, "pick.json"))
	if errors.Is(err, fs.ErrNotExist) || err != nil {
		return
	}
	var prev PickOutput
	if verdict.CheckFile("pick.json", b, true) != nil || json.Unmarshal(b, &prev) != nil {
		return
	}
	stops := map[string]string{}
	for _, c := range prev.Cells {
		stops[cellKey(c.Study, c.Prompt, c.Harness, c.Mode, c.WebSearch)] = c.Stopped
	}
	for i := range cells {
		c := &cells[i]
		c.Stopped = stops[cellKey(c.Study, c.Prompt, c.Harness, c.Mode, c.WebSearch)]
	}
}
