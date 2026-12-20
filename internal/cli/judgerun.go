package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/standardax/sax/internal/runfiles"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/measure"
	pricing "github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/saxlock"
	"github.com/standardax/sax/internal/secrets"
	"github.com/standardax/sax/internal/store"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
)

// Judging a saved run again (sax judge): its options, the judge they choose, and judgeRun, which
// fetches a stored run first and writes its new verdict back.

// JudgeOptions configures the judge of judgeRun: the model (default: sax.lock's, else the
// suite's, else the provider's) and the key's variable or secret reference (default: the
// provider's variable, ANTHROPIC_API_KEY for Anthropic).
//
// SuiteDir (default ".") and Image are for Record.Exec, which runs again: the suite's directory,
// for the case's Grading and the suite's ReferenceLib, and the image to run in (default: the one
// the run recorded).
type JudgeOptions struct {
	Model, KeyEnv string
	SuiteDir      string
	Image         string

	Choice JudgeChoice // -judge-provider and the escalation's flags
	// ReuseJudged (-reuse-judged) grades every judged assertion with the answer the run folder's
	// earlier verdict.json recorded for the same rubric, with no model call for those; a rubric
	// it holds no answer for is undecided. A case's criteria are judged again with the judge's
	// key (judgeKeys), and refused without a judge that can grade evidence (reuseRefusal).
	ReuseJudged bool
	// NoReadyJudge (-no-ready-judge): a keyless attempt's readiness from the facts alone, as RunOptions'.
	NoReadyJudge bool
	Store        string           // -store: the run is fetched from it, and the new verdict written back
	Ctx          context.Context  // Main's: Ctrl-C cancels the judge's calls
	Endpoint     string           // tests: a stand-in for the judge provider's API
	Launcher     *runner.Launcher // tests: a stand-in for Docker
}

// Resolved is the judge these options choose, with sax.lock and the suite's options.
func (o JudgeOptions) Resolved(s *suite.Suite) JudgeChoice {
	c := o.Choice
	c.Model, c.KeyRef = o.Model, o.KeyEnv
	c.Endpoint = firstNonEmpty(c.Endpoint, o.Endpoint)
	return ResolveJudge(s, firstNonEmpty(o.SuiteDir, "."), c)
}

// JudgeSpend prices the judge's usage by model (ByModel's "provider/model") from prices: the
// priced total, and the models it has no price for, comma-separated ("" when all are priced).
func JudgeSpend(u llm.Usage, prices map[string]pricing.Price) (float64, string) {
	return measure.UsageUSD(u, prices)
}

// refuseUnpricedJudge refuses, before the run starts, a judged run under a spend cap (capped) whose
// judge's model, or the first-pass model of one that escalates, has no price: its judging would count
// as $0 against the cap.
func refuseUnpricedJudge(caseID string, capped bool, jc JudgeChoice, prices map[string]pricing.Price) error {
	if !capped {
		return nil
	}
	models := []string{jc.Model}
	if jc.Fast != "" { // a first pass that escalates (judgeProvider)
		models = append(models, jc.FastModel)
	}
	for _, m := range models {
		if m == "" {
			continue
		}
		if _, ok := prices[m]; !ok {
			return fmt.Errorf("case %s: a spend cap applies and sax has no price for the judge's model %s, so its spend can't be counted against the cap: use a judge model sax prices", caseID, m)
		}
	}
	return nil
}

// usageModels are the models u's calls used, as the price table names them (UsageUSD's).
func usageModels(u llm.Usage) []string {
	var out []string
	for k := range u.ByModel {
		_, model, ok := strings.Cut(k, "/")
		if !ok {
			model = k
		}
		out = append(out, model)
	}
	return out
}

// judgeSpendNote says what the run's judging cost, or why it isn't counted.
func judgeSpendNote(usd float64, unpriced string) string {
	if unpriced != "" {
		return fmt.Sprintf("judge spend: $%.4f priced; no price for %s, whose spend isn't counted", usd, unpriced)
	}
	return fmt.Sprintf("judge spend: $%.4f", usd)
}

// withKeptNotes is a new judging's notes with the ones it keeps from the run folder's earlier
// verdict.json: the run's own (its turns' tokens, vendor spend, what redaction couldn't reach,
// a sandbox that didn't stop cleanly), less the earlier judging's: its Check notes and
// disagreements (the first CheckNotes; in a verdict from before that count, the disagreements)
// and its usage and spend notes, which the new judging reports for itself. The new judging's
// Check notes stay first, so its CheckNotes still counts them. A note already kept isn't
// repeated.
func withKeptNotes(dir string, v verdict.Run) []string {
	var old verdict.Run
	if b, err := os.ReadFile(filepath.Join(dir, "verdict.json")); err != nil || json.Unmarshal(b, &old) != nil {
		return v.Notes
	}
	own := min(max(v.CheckNotes, 0), len(v.Notes))
	out := append([]string(nil), v.Notes[:own]...)
	seen := map[string]bool{}
	for _, n := range out {
		seen[n] = true
	}
	for i, n := range old.Notes {
		if i < old.CheckNotes || strings.HasPrefix(n, "disagreement in ") || strings.HasPrefix(n, "judge: ") ||
			strings.HasPrefix(n, "judge spend: ") || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	for _, n := range v.Notes[own:] {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// judgeSaveNote says why the judge's cache, judgments.json, couldn't be saved (its gradings are
// then graded again next time), or "".
func judgeSaveNote(e *llm.Engine) string {
	if err := e.SaveErr(); err != nil {
		return fmt.Sprintf("judge cache: %s couldn't be saved, so its gradings aren't reused: %v", llm.JudgmentsFileName, err)
	}
	return ""
}

// judgeNote reports the judge's usage in this invocation, if it made calls.
func judgeNote(e *llm.Engine, before llm.Usage) string {
	u := e.Usage()
	if u.Calls == before.Calls {
		return ""
	}
	return fmt.Sprintf("judge: %s, %d calls, %d input and %d output tokens", e.Model(), u.Calls-before.Calls,
		u.InputTokens-before.InputTokens, u.OutputTokens-before.OutputTokens)
}

// caseOfRun is the case a saved run is judged or accepted as: given (-case), which must be
// record.json's when that names one, else record.json's.
func caseOfRun(s *suite.Suite, given, dir string, r rec.Record) (string, error) {
	switch {
	case given == "" && r.Case == "":
		return "", fmt.Errorf("record.json in %s has no case: give -case", dir)
	case given != "" && r.Case != "" && given != r.Case:
		return "", fmt.Errorf("-case %s, but the run in %s is of case %s", given, dir, r.Case)
	}
	id := firstNonEmpty(given, r.Case)
	if s.Case(id) == nil {
		return "", fmt.Errorf("the run in %s is of case %q, which this suite doesn't have", dir, id)
	}
	return id, nil
}

// readRecordFile reads a run folder's record.json as package results does: a null document, or
// one written by a newer sax (its schema_version), is refused rather than read in part. Its
// processes.jsonl, when there is one, is the record's Trace (runfiles.LoadTrace).
func readRecordFile(dir string) (rec.Record, error) {
	path := filepath.Join(dir, "record.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return rec.Record{}, err
	}
	if err := verdict.CheckFile(path, b); err != nil {
		return rec.Record{}, err
	}
	var r rec.Record
	if err := json.Unmarshal(b, &r); err != nil {
		return rec.Record{}, fmt.Errorf("%s: %w", path, err)
	}
	// The process trace, when the run has one: one that can't be read is judged as an
	// incomplete trace, never as none.
	r.Trace, _ = runfiles.LoadTrace(dir, r.Started)
	return r, nil
}

// claimRunDir claims the run folder dir as a run claims it (runner.LockRunDir), so another sax
// using it (a run still going, a second judge) is refused, and runs fetch: before it when the
// folder is there, after it when the fetch makes it. release gives the folder up.
func claimRunDir(dir string, fetch func() error) (release func(), err error) {
	release = func() {}
	if fi, serr := os.Stat(dir); serr == nil && fi.IsDir() {
		if release, err = runner.LockRunDir(dir); err != nil {
			return func() {}, err
		}
		if err := fetch(); err != nil {
			release()
			return func() {}, err
		}
		return release, nil
	}
	if err := fetch(); err != nil {
		return func() {}, err
	}
	if _, serr := os.Stat(dir); serr == nil {
		if release, err = runner.LockRunDir(dir); err != nil {
			return func() {}, err
		}
	}
	return release, nil
}

// JudgeRun runs a case's Check again over a saved run's record.json, with no agent, and writes
// the new verdict.json. Judged assertions call the judge's model (from the host) unless the run
// folder's judgments.json already holds their grading. The run folder holds no real values: its
// snapshots were redacted, so Workspace.Secrets finds a leak by its redaction marker, by key
// patterns, and by the case's credential values when they're in the environment. verdict.json,
// and the verdict returned, are redacted of those values, the judge's key and, if the proxy's
// list of the tokens it passed the agent survived (a run killed before its teardown), those.
func JudgeRun(s *suite.Suite, caseID, runDir string, o JudgeOptions) (verdict.Run, *rec.Record, error) {
	if runDir == "" {
		return verdict.Run{}, nil, errors.New("give the run's folder (-run-dir)")
	}
	if caseID != "" && s.Case(caseID) == nil { // a typo fails before a stored run is fetched
		return verdict.Run{}, nil, fmt.Errorf("no case %q", caseID)
	}
	dir, err := filepath.Abs(runDir)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	ctx := o.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// The run folder is claimed for the whole judging, before anything in it is read or written
	// (claimRunDir), a stored run fetched into it first: Check reads its snapshots, and
	// Record.Exec runs on them.
	var st store.Store
	if o.Store != "" {
		if st, err = CheckStore(o.Store, runDir); err != nil {
			return verdict.Run{}, nil, err
		}
	}
	release, err := claimRunDir(dir, func() error {
		if st == nil {
			return nil
		}
		if err := st.FetchRun(ctx, store.RunID(runDir), dir); err != nil {
			return fmt.Errorf("fetching the run from %s: %w", st.Name(), err)
		}
		return nil
	})
	if err != nil {
		return verdict.Run{}, nil, err
	}
	defer release()
	r, err := readRecordFile(dir)
	if err != nil {
		return verdict.Run{}, nil, err
	}
	if caseID, err = caseOfRun(s, caseID, runDir, r); err != nil {
		return verdict.Run{}, nil, err
	}
	warnUnregistered(os.Stderr, runDir, r.UnrecognizedSecrets)
	ci := s.Case(caseID)
	if _, err := saxlock.Read(firstNonEmpty(o.SuiteDir, ".")); err != nil {
		return verdict.Run{}, nil, err // its judge, sandbox and image would silently fall back to the defaults
	}
	jc := o.Resolved(s)
	// Every value the case's secrets name is read before anything is judged or written: a source
	// that fails (signed out, unreachable, an integration this build doesn't link, an unknown
	// scheme) would leave verdict.json redacted of only the values that could be read, so the run
	// isn't judged. Before the engine, too: a refused judge doesn't touch judgments.json.
	criteria := o.ReuseJudged && usesCriteria(s, suite.CaseRef{ID: caseID}, firstNonEmpty(o.SuiteDir, "."))
	keyRefs, evidence := judgeKeys(jc, dir, o.ReuseJudged, criteria)
	if err := reuseRefusal(criteria, evidence); err != nil {
		return verdict.Run{}, nil, err
	}
	red, secretVals, rerr := runner.SavedRedactor(ctx, ci.Credentials, ci.Person, dir, secrets.Default(), s.Formats, keyRefs...)
	if rerr != nil {
		return verdict.Run{}, nil, fmt.Errorf("%w: the run isn't judged, rather than its verdict.json redacted of only the values that could be read", rerr)
	}
	var eng *llm.Engine
	if o.ReuseJudged {
		eng = reusedJudge(dir)
		eng.Evidence = evidence
		if evidence == nil {
			eng.Evidence = llm.NewEngine(noEvidenceJudge{}, "")
		}
	} else if eng, err = jc.Engine(dir); err != nil {
		return verdict.Run{}, nil, err
	}
	switch {
	case o.NoReadyJudge:
		eng.Ready = readyJudgeOff()
	case o.ReuseJudged:
		// The earlier readiness judgments, replayed only onto the same pack and rubric: never a live call.
		eng.Ready = reusedReadyJudge(dir)
	}
	suiteDir := o.SuiteDir
	if suiteDir == "" {
		suiteDir = "."
	}
	ref := suite.CaseRef{ID: caseID}
	if _, err := judgeReady(s, ref, suiteDir, caseID, eng); err != nil && (evidence != nil || !o.ReuseJudged || eng.NoKey) {
		return verdict.Run{}, nil, err
	}
	image := o.Image
	if image == "" {
		image = r.Image
	}
	if image == "" {
		image = RunOptions{Harness: r.Harness.Name, SuiteDir: suiteDir}.WithHarnessDefaults().Image
	}
	launcher := o.Launcher
	if launcher == nil {
		launcher = TestHooks.Launcher
	}
	counted := eng // whose spend this judging's notes report
	if evidence != nil {
		counted = evidence
	}
	before := counted.Usage()
	v := s.Engine.Judge(ctx, ref, &r, suite.JudgeEnv{SuiteDir: suiteDir, RunDir: dir, Secrets: secretVals, Redactor: red, Judge: eng,
		Saved: &suite.SavedExec{Image: image, Sandbox: resolveSandbox(s, suiteDir, ""), Launcher: launcher}})
	if n := judgeNote(counted, before); n != "" {
		v.Notes = append(v.Notes, n)
	}
	if u := counted.Usage().Since(before); u.Calls > 0 {
		// Priced with the built-in table, as a run's judging is without -prices.
		if prices, err := pricing.Table(""); err == nil {
			usd, unpriced := JudgeSpend(u, prices)
			v.Notes = append(v.Notes, judgeSpendNote(usd, unpriced))
		}
	}
	if n := judgeSaveNote(counted); n != "" {
		v.Notes = append(v.Notes, n)
	}
	if o.ReuseJudged {
		note := reusedJudgeNote
		if evidence != nil && criteriaJudged(v) {
			note = reusedEvidenceNote
		}
		v.Notes = append(v.Notes, note)
	}
	v.Notes = withKeptNotes(dir, v)
	verdict.Settle(&v, runfiles.Facts(&r)) // results.Run.State's rule
	var vp *verdict.Run                    // set only once read back redacted: nothing unredacted is returned
	if err := runner.WriteRedactedJSON(red, filepath.Join(dir, "verdict.json"), v, &vp); err != nil {
		var out verdict.Run
		if vp != nil {
			out = *vp
		}
		if fi, serr := os.Lstat(filepath.Join(dir, "verdict.json")); serr == nil && fi.Mode().IsRegular() {
			// The file is replaced whole or not at all: the earlier judging's is still there.
			err = fmt.Errorf("%w; verdict.json is left as it was, from the earlier judging", err)
		}
		return runner.NotSaved(out), &r, fmt.Errorf("saving verdict.json: %w", err)
	}
	v = *vp
	if st != nil && st.Name() != "local" {
		for _, f := range []string{"verdict.json", llm.JudgmentsFileName} {
			b, err := os.ReadFile(filepath.Join(dir, f))
			if errors.Is(err, fs.ErrNotExist) {
				continue // no judged assertion, no judgments.json
			}
			if err == nil {
				err = st.PutFile(ctx, store.RunID(runDir), f, b)
			}
			if err != nil {
				return v, &r, fmt.Errorf("writing %s back to %s: %w", f, st.Name(), err)
			}
		}
	}
	return v, &r, nil
}

// criteriaJudged reports whether v holds criteria the evidence judge graded.
func criteriaJudged(v verdict.Run) bool {
	for _, a := range v.Assertions {
		if a.Applied && a.Reads == runfiles.ReadsJudgeEvidence && !a.NotJudged && a.Judge != nil {
			return true
		}
	}
	return false
}

// usesCriteria reports whether a case has criteria (the evidence judge): a judge that can't
// grade them is refused for it.
func usesCriteria(s *suite.Suite, ref suite.CaseRef, suiteDir string) bool {
	return s.Engine.JudgeRefusal(ref, suiteDir, llm.NewEngine(noEvidenceJudge{}, "")) != nil
}

// judgeKeys are the judge's key references a saved run's redaction reads, and, with
// -reuse-judged, the judge that grades criteria again (nil without its key). Earlier answers are
// reused, never an evidence judgment's (verdict.json doesn't bind one to the evidence it judged):
// criteria are judged again when the judge's key is there, else they aren't judged, and only
// then is its key read.
func judgeKeys(jc JudgeChoice, dir string, reuse, criteria bool) ([]string, *llm.Engine) {
	if !reuse {
		return jc.KeyRefs(), nil
	}
	if !criteria {
		return nil, nil // nothing is judged again: no key is read, judgments.json isn't touched
	}
	if ev, err := jc.Engine(dir); err == nil && !ev.NoKey && llm.CanJudgeEvidence(ev.Provider()) == nil {
		return jc.KeyRefs(), ev
	}
	return nil, nil
}

// reuseRefusal is why -reuse-judged can't judge a case with criteria: criteria are never reused
// (judgeKeys), and without a judge that can grade them (evidence nil) they'd go unjudged, the
// run's verdict rewritten from what it settled to not graded.
func reuseRefusal(criteria bool, evidence *llm.Engine) error {
	if criteria && evidence == nil {
		return errors.New("-reuse-judged judges the case's criteria again, and no judge that can is available (its key, or a provider that judges evidence): give the judge's key, or judge without -reuse-judged")
	}
	return nil
}

// reusedJudgeNote is the note a verdict judged with -reuse-judged carries; reusedEvidenceNote
// one whose criteria were judged again.
const (
	reusedJudgeNote    = "judge: judged assertions took the answers of the earlier verdict.json (-reuse-judged); no model was called"
	reusedEvidenceNote = "judge: judged assertions took the answers of the earlier verdict.json (-reuse-judged), except criteria, which were judged again"
)

// noEvidenceJudge is -reuse-judged's evidence judge without the judge's key: criteria aren't
// judged (an earlier evidence judgment is never reused).
type noEvidenceJudge struct{}

func (noEvidenceJudge) Name() string  { return "reused" }
func (noEvidenceJudge) Model() string { return "earlier verdict.json" }
func (noEvidenceJudge) CheckAuth() error {
	return errors.New("-reuse-judged never reuses an evidence judgment, and the judge's key isn't set")
}
func (noEvidenceJudge) Grade(context.Context, string, string) verdict.Sample {
	return verdict.Sample{Undecided: true, Reason: "not judged: -reuse-judged never reuses an evidence judgment"}
}

// reusedJudge is -reuse-judged's judge: for each rubric, the answer the run folder's earlier
// verdict.json recorded for a judged assertion grading it, sample by sample in the order recorded
// (whether the rubric was met, the reason, the evidence and the sections it rests on). A judged
// assertion's description is its rubric; Not's is "not: <rubric>", whose rubric was met when it
// didn't hold. A rubric it has no answer for (a changed one, a judged Branch or When condition,
// which verdict.json doesn't record once decided, an Either's or Both's part) is undecided. It
// caches nothing and calls no model. Criteria (the evidence judge) are never answered from it:
// the engine's Evidence judges them again, or leaves them not judged.
func reusedJudge(dir string) *llm.Engine {
	type answer struct {
		samples  []verdict.Sample
		next     int
		evidence bool // an evidence judge's (a config's criteria)
	}
	answers := map[string]*answer{}
	var mu sync.Mutex // the engine may grade samples at once
	var old verdict.Run
	if b, err := os.ReadFile(filepath.Join(dir, "verdict.json")); err == nil && json.Unmarshal(b, &old) == nil {
		for _, a := range old.Assertions {
			if !a.Judged() || !a.Applied {
				continue
			}
			// verdict.json doesn't say whether a Not made the description, so one starting with
			// "not: " is read as a Not's: a rubric that itself starts with it finds no answer
			// (undecided), never the inverse rubric's.
			rubric, met := a.Description, a.Holds
			if r, ok := strings.CutPrefix(rubric, "not: "); ok {
				rubric, met = r, !a.Holds
			}
			if _, seen := answers[rubric]; seen {
				continue
			}
			var ss []verdict.Sample
			if a.Judge != nil {
				ss = append(ss, a.Judge.Samples...) // the rubric's own answers, under a Not too
			}
			if len(ss) == 0 {
				ss = []verdict.Sample{{Pass: met, Undecided: a.Undecided, Reason: a.Reason, Evidence: a.Evidence}}
			}
			answers[rubric] = &answer{samples: ss, evidence: a.Reads == runfiles.ReadsJudgeEvidence}
		}
	}
	return llm.NewEngine(llm.FuncProvider{Provider: "reused", ModelName: "earlier verdict.json", F: func(rubric, _ string) verdict.Sample {
		mu.Lock()
		defer mu.Unlock()
		a, ok := answers[rubric]
		if _, isEvidence := runfiles.EvidenceCriteria(rubric); isEvidence || ok && a.evidence {
			// An evidence judgment is never reused: verdict.json doesn't bind it to the evidence it
			// judged (the engine's Evidence judges criteria again).
			return verdict.Sample{Undecided: true, Reason: "not judged: -reuse-judged never reuses an evidence judgment"}
		}
		if !ok {
			return verdict.Sample{Undecided: true, Reason: "no recorded answer for this rubric in the earlier verdict.json"}
		}
		s := a.samples[a.next%len(a.samples)]
		a.next++
		return s
	}}, "")
}
