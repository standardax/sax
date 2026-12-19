package measure

// pick -reclassify: the classifier again over a pick run folder's saved answers, with no agent
// run, so a change to a study's Current or Outdated lists, its peers or the classifier itself
// needs no new runs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"io"
	"io/fs"
	"math"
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
// product, and rewrites pick.json from every run in the folder, keeping its plan. A run's
// earlier classification is kept beside it (PrevClassificationFile); its classifying spend adds to what the run already
// spent (judge_usd, and its record.json's). Runs with no answer are left as they are. The
// estimate (two classifier calls a run at most, four with a follow-up) is checked against o.Cost first, and the suite's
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
	runs, webs, todo := []pickRun(nil), map[string]*pickWeb(nil), []int(nil)
	load := func() (err error) {
		runs, webs, todo, err = pickTodo(o.RunDir, studies, o.Study)
		return err
	}
	if err := load(); err != nil {
		return out, err
	}
	prices, err := o.Prices.TableOr(o.PricesFile)
	if err != nil {
		return out, err
	}
	// The estimate needs only the classifier's model, not its key: -estimate-only and a refusal
	// come before any key is read.
	o = o.withClassifierDefault()
	model := o.ClassifierModel
	// At most three calls a run (two tries and the retry on a missed pick), and two more with a follow-up, each the request as it
	// will be sent: the study's catalog, the question, the answer and, in the follow-up's call, the
	// follow-up (classifyingMostUSD).
	p, priced := prices[model]
	per := func(r pickRun) float64 {
		st := studies[r.Study]
		return classifyingMostUSD(p, o.ClassifierProvider, pickCatalog(o.Product, st), st, &r)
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
	if !(o.Budget >= 0) || math.IsInf(o.Budget, 0) {
		return out, fmt.Errorf("the suite's budget ($%v) must be zero (none) or more", o.Budget)
	}
	if !priced && o.Budget > 0 && !o.Cost.EstimateOnly {
		// The Budget couldn't stop the calls: their spend can't be counted against it.
		return out, fmt.Errorf("no price for the classifier's model %q, so its spend can't be counted against the suite's budget ($%.2f): use a classifier model sax prices", model, o.Budget)
	}
	if err := o.Cost.Allow(w, est, !priced); err != nil {
		return out, err
	}
	if o.LockDir != nil {
		release, err := o.LockDir(o.RunDir, false)
		if err != nil {
			return out, err
		}
		defer release()
		if err := reloadCounted(load, &runs, &todo); err != nil {
			return out, err
		}
	}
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
	spent, done := 0.0, 0
	stopped, unpriced := "", ""
	capStop := false // the budget alone stopped it, every spend known: exit 3
	for _, i := range todo {
		if ctx.Err() != nil {
			stopped = ctx.Err().Error()
			break
		}
		old := runs[i]
		if o.Budget > 0 && spent+per(old) > o.Budget {
			stopped = fmt.Sprintf("the suite's budget ($%.2f) leaves too little for another run ($%.2f spent)", o.Budget, spent)
			capStop = unpriced == ""
			break
		}
		nr := reclassified(old)
		nr.Product = o.Product.Name     // classified for the suite's product now
		before := nr.JudgeUsage.Clone() // classifyAnswer adds to nr's ByModel in place
		callErr := o.classify(&nr, studies[old.Study])
		delta := nr.JudgeUsage.Since(before)
		callUSD, callUnpriced := UsageUSD(delta, prices)
		if callErr != nil {
			// The classifier couldn't be reached: the run keeps its classification (and its
			// earlier one, PrevClassificationFile).
			kept, err := keepClassification(old, nr, delta, prices)
			if err != nil {
				return out, Failed(fmt.Errorf("%s: %w", old.Dir, err))
			}
			runs[i] = kept
			spent += callUSD
			if callUnpriced != "" {
				unpriced = callUnpriced
			}
			stopped = fmt.Sprintf("the classifier couldn't be reached (%v): %s keeps its classification", callErr, old.Dir)
			break
		}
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
	promptHashes(out.Cells, runs)
	out.Plan = keepStops(o.RunDir, out.Cells)
	out.SpentUSD = spent
	out.Notes = reclassifyNotes(done, len(todo), spent, unpriced, stopped)
	out.ClassifierModel = o.ClassifierModel
	out.SchemaVersion = verdict.SchemaVersion
	if err := writeJSON(filepath.Join(o.RunDir, "pick.json"), out); err != nil {
		return out, Failed(err)
	}
	out.written = true
	switch {
	case stopped != "" && capStop:
		return out, &CapStopped{Err: fmt.Errorf("reclassifying stopped: %s", stopped)}
	case stopped != "":
		return out, Failed(fmt.Errorf("reclassifying stopped: %s", stopped))
	}
	return out, nil
}

// saveUsage writes a run's classifier usage and spend into its classification.json (whole, a
// rename) and its record.json, its classification and PrevClassificationFile untouched: a
// reclassification whose classifier failed after it was billed.
func saveUsage(kept pickRun) error {
	writeRecord, err := judgedRecord(kept.Dir, kept.JudgeUSD, kept.JudgeUnpriced)
	if err != nil {
		return err
	}
	kept.SchemaVersion, kept.Pick = verdict.SchemaVersion, runfiles.AnswerPick(kept)
	if err := replaceJSON(filepath.Join(kept.Dir, "classification.json"), kept); err != nil {
		return err
	}
	return writeRecord()
}

// reclassified is old with its classification cleared: what the run was and what it spent stay
// (its classifier usage a copy, which classifying adds to without changing old's).
func reclassified(old pickRun) pickRun {
	return pickRun{Dir: old.Dir, Study: old.Study, Segment: old.Segment, Candidates: old.Candidates, Prompt: old.Prompt, Harness: old.Harness,
		Model: old.Model, RunnerModel: old.RunnerModel, Mode: old.Mode, Run: old.Run, Started: old.Started, SaxRev: old.SaxRev, WebSearch: old.WebSearch, Text: old.Text, Answer: old.Answer, Followup: old.Followup, FollowupUSD: old.FollowupUSD,
		Skills: old.Skills, AgentUSD: old.AgentUSD, Unpriced: old.Unpriced,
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
	nr.SchemaVersion, nr.Pick = verdict.SchemaVersion, runfiles.AnswerPick(nr)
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
		if err := verdict.CheckFile(p, b); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", p, err)
		}
		r.Dir = runDir
		if w := webFromRecord(&r, func() ([]byte, error) { return (store.Local{}).ReadFile(ctx, runDir, "record.json") }); w != nil {
			webs[r.Dir] = w
		}
		out = append(out, r)
	}
	return out, webs, nil
}

// keepStops carries each cell's Stopped from the folder's earlier pick.json, and returns its plan:
// why its runs ended, and what they planned, are the runs', not the classifier's. Nil without an
// earlier pick.json or a plan in it, and when the folder holds runs its cells don't (another pick
// run into the folder since, or before it): that plan isn't theirs.
func keepStops(dir string, cells []pickCell) []runfiles.PickPlanned {
	b, err := os.ReadFile(filepath.Join(dir, "pick.json"))
	if errors.Is(err, fs.ErrNotExist) || err != nil {
		return nil
	}
	var prev PickOutput
	if verdict.CheckFile("pick.json", b) != nil || json.Unmarshal(b, &prev) != nil {
		return nil
	}
	stops, runs := map[string]string{}, map[string]int{}
	for _, c := range prev.Cells {
		stops[cellKey(c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode, c.WebSearch)] = c.Stopped
		if c.Runs > 0 {
			runs[cellKey(c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode, c.WebSearch)] += c.Runs
		}
	}
	plan := prev.Plan
	for i := range cells {
		c := &cells[i]
		k := cellKey(c.Study, c.Prompt, c.Harness, c.RunnerModel, c.Mode, c.WebSearch)
		if runs[k] != c.Runs {
			plan = nil // runs the earlier pick.json doesn't count: its plan didn't make them all
		}
		delete(runs, k)
		c.Stopped = stops[k]
		if strings.HasPrefix(c.Stopped, notClassifiedCap) {
			c.Stopped = "" // its answer is classified now: that stop no longer says why the cell ended
		}
	}
	if len(runs) > 0 {
		plan = nil // cells the earlier pick.json counts that the folder no longer holds
	}
	return plan
}

// keepClassification is old once a reclassification of it (nr) failed to reach the classifier: a
// failed call that was billed (delta) adds its usage and spend to old's, saved in its
// classification.json and record.json (saveUsage); one that wasn't writes nothing.
func keepClassification(old, nr pickRun, delta llm.Usage, prices map[string]price.Price) (pickRun, error) {
	if delta.Calls == 0 {
		return old, nil
	}
	kept := old
	kept.AgentUSD = nr.AgentUSD
	kept.JudgeUsage = nr.JudgeUsage
	kept.JudgeUSD, kept.JudgeUnpriced = UsageUSD(kept.JudgeUsage, prices)
	kept.CostUSD = kept.AgentUSD + kept.JudgeUSD
	return kept, saveUsage(kept)
}

// reclassifyNotes are pick.json's notes on a -reclassify: how many it classified of n and spent, and
// why it stopped.
func reclassifyNotes(done, n int, spent float64, unpriced, stopped string) []string {
	notes := []string{fmt.Sprintf("reclassified %d of %d saved answers, spending $%.2f", done, n, spent)}
	if unpriced != "" {
		notes[0] = fmt.Sprintf("reclassified %d of %d saved answers, spending $%.2f and an unknown amount (no price for %s)", done, n, spent, unpriced)
	}
	if stopped != "" {
		notes = append(notes, "stopped: "+stopped)
	}
	return notes
}

// reloadCounted reads the runs again (load) under the folder's claim, so what another -reclassify
// wrote while the estimate waited (its classifier usage) is kept, and keeps to classify only the
// runs the estimate counted: runs a pick added meanwhile weren't allowed for.
func reloadCounted(load func() error, runs *[]pickRun, todo *[]int) error {
	counted := map[string]bool{}
	for _, i := range *todo {
		counted[(*runs)[i].Dir] = true
	}
	if err := load(); err != nil {
		return err
	}
	kept := (*todo)[:0]
	for _, i := range *todo {
		if counted[(*runs)[i].Dir] {
			kept = append(kept, i)
		}
	}
	*todo = kept
	return nil
}

// pickTodo reads the pick runs under dir and the indexes of those to classify: a known study's (study's
// alone when given), complete or left unclassified for cost (notClassifiedCap), with an answer.
func pickTodo(dir string, studies map[string]Study, study string) ([]pickRun, map[string]*pickWeb, []int, error) {
	runs, webs, err := readPickRuns(dir)
	if err != nil {
		return nil, nil, nil, err
	}
	var todo []int
	for i, r := range runs {
		_, known := studies[r.Study]
		complete := r.Incomplete == "" || strings.HasPrefix(r.Incomplete, notClassifiedCap)
		if known && (study == "" || r.Study == study) && complete && strings.TrimSpace(r.Answer) != "" {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return nil, nil, nil, fmt.Errorf("no saved answer to classify under %s", dir)
	}
	return runs, webs, todo, nil
}
