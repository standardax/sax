// Package results reads what sax leaves in a run folder: record.json (what happened), verdict.json
// (how it was judged), selection.json (what a run or fix chose, and what didn't run or finish),
// classification.json (a pick run's answer, classified), judgments.json (the judge's cache),
// pick.json (a pick study's cells), fix.json (a fix's arms and outcome) and vendor-spend.json (the
// folder's spend on the product), and sax-check's report.json (Report). Load and Walk read run
// folders; the other files decode into their types here (Judgments, Pick, Fix, VendorSpend), and
// every file decodes from bytes (DecodeRecord, DecodeReport…) by the same rules, for a program that
// holds a stored run folder's files rather than a local folder. SpendOf counts a run's spend as
// sax's spend cap does.
//
// Run sax as a child process and read its results afterwards: sax.Main reads the process's
// arguments, handles its signals and returns an exit code meant for os.Exit, so a program that
// drives sax doesn't call it in its own; it runs the suite's command
// (go run ./cmd/<suite> test -case use/quote -run-dir out, or a built binary), waits for it, and
// reads the folder:
//
//	cmd := exec.Command("./acme", "test", "-case", "use/quote", "-n", "3", "-run-dir", dir)
//	err := cmd.Run() // exit 1: a run couldn't be made; 3: a spend cap stopped runs; failed runs are results
//	sel, _ := results.LoadSelection(dir)
//	runs, _ := results.Walk(dir)
//	for _, r := range runs {
//		if r.Record != nil { // a case run (a pick run has a Classification)
//			fmt.Println(r.Dir, r.Record.Case, r.Passed(), r.Record.AgentUSD+r.Record.JudgeUSD)
//		}
//	}
//
// The types are the run folder's own, as sax writes them (aliases of internal/runfiles', rec's and
// verdict's, which link nothing else), so they always read what this version of sax wrote. They are data to read: nothing in this package
// writes a run folder.
package results

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"

	"github.com/standardax/sax/internal/proctrace"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// record.json: one run of one case.
type (
	Record = rec.Record
	// UnrecognizedSecret is a value in a secret slot of a response from the vendor's API that looked random and
	// matched no known secret format, described without a byte of it.
	UnrecognizedSecret = rec.UnrecognizedSecret
	Harness            = rec.Harness
	// CustomPrice is a price from -prices, not sax's own, that priced the run's agent or its judging.
	CustomPrice = rec.CustomPrice
	// HarnessBlocked is what the proxy blocked of the harness's own traffic in a run.
	HarnessBlocked = rec.HarnessBlocked
	Turn           = rec.Turn
	Usage          = rec.Usage
	Event          = rec.Event
	Request        = rec.Request
	Lookup         = rec.Lookup
	Frame          = rec.Frame
	Unswapped      = rec.Unswapped
	ToolCall       = rec.ToolCall
	Failure        = rec.Failure
	// ProviderWait is how long the proxy held the harness's model calls through their provider's
	// refusals (Record.ProviderWait).
	ProviderWait = rec.ProviderWait
	Command      = rec.Command
	Edit         = rec.Edit
	Fetch        = rec.Fetch
	Search       = rec.Search
	SearchHit    = rec.SearchHit
	Skill        = rec.Skill
	Read         = rec.Read
	RejectedCall = rec.RejectedCall
	Narration    = rec.Narration
	Email        = rec.Email
	Attachment   = rec.Attachment
	PersonAction = rec.PersonAction
	Handover     = rec.Handover
	GradeResult  = rec.GradeResult
	// Exercise is what a case's exercise did, and ExerciseAnswer one of its requests and the app's answer.
	Exercise       = rec.Exercise
	ExerciseAnswer = rec.ExerciseAnswer
	Check          = rec.Check
	SuiteRev       = rec.SuiteRev
	Candidate      = rec.Candidate
	Keyless        = rec.Keyless
	RegistryCheck  = rec.RegistryCheck
	ToolsList      = rec.ToolsList
	// TraceFacts are a traced run's process trace in brief (Record.ProcessTrace).
	TraceFacts = rec.TraceFacts
)

// processes.jsonl: a traced run's process trace, loaded into Record.Trace by Load. Its first
// line is a ProcessesHeader, then a ProcessesLine per process.
type (
	// ProcessTrace is a run's process trace, as Load reads it (Record.Trace).
	ProcessTrace    = proctrace.Trace
	Process         = proctrace.Process
	ProcessImage    = proctrace.Image
	ProcessKill     = proctrace.Kill
	ProcessesHeader = proctrace.FileHeader
	ProcessesLine   = proctrace.FileProcess
	ProcessesImage  = proctrace.FileImage
	ProcessesKill   = proctrace.FileKill
)

// verdict.json: how a run was judged.
type (
	// Verdict is verdict.json. Its Passed method is the assertions' part alone (every applied,
	// deciding assertion passed); whether the run passed is Run.Passed (or the file's passed,
	// Verdict.RunPassed), which also needs the record complete, or the run stopped by its spend
	// limit after its requirements held (Run.CutAfterPass).
	Verdict      = verdict.Run
	Assertion    = verdict.Assertion
	JudgeRun     = verdict.JudgeRun
	EvidenceRun  = verdict.EvidenceRun
	Sample       = verdict.Sample
	VerdictEvent = verdict.Event
	Metric       = verdict.Metric
	// Readiness is a keyless use attempt's readiness up to auth (Verdict.ReadyUpToAuth), its checks,
	// parts and the answer that turned the key down (package ready assesses it).
	Readiness   = verdict.Readiness
	ReadyChecks = verdict.ReadyChecks
	ReadyCheck  = verdict.ReadyCheck
	ReadyPart   = verdict.ReadyPart
	ReadyWall   = verdict.ReadyWall
	// ReadyJudgeRun is one readiness judgment (Verdict.ReadyJudgeRuns), and PartVote a sample's
	// answer to one of its parts (Sample.Parts).
	ReadyJudgeRun = verdict.ReadyJudgeRun
	PartVote      = verdict.PartVote
)

// A run's states (Run.State, Verdict.State).
const (
	StatePass      = verdict.StatePass      // "pass"
	StateFail      = verdict.StateFail      // "fail"
	StateNotGraded = verdict.StateNotGraded // "not_graded"
	StateVoid      = verdict.StateVoid      // "void"
	StateNoVerdict = verdict.StateNoVerdict // "no_verdict"
)

// Fault is one fault of a run's (Verdict.Faults).
type Fault = verdict.Fault

// The deliverable's runs as the process trace saw them and as the shell text reads them
// (Verdict.Process).
type (
	ProcessCompare  = verdict.ProcessCompare
	DeliverableRuns = verdict.DeliverableRuns
)

// Where an assertion read the agent's processes from (Assertion.Basis, Verdict.ProcessBasis), and
// what ProcessCompare.Trace says of the run's trace.
const (
	BasisObserved = verdict.BasisObserved // "observed"
	BasisInferred = verdict.BasisInferred // "inferred"
	TraceComplete = verdict.TraceComplete // "complete"
	TraceNone     = verdict.TraceNone     // "none"
)

// Outcomes of an assertion in a run (Assertion.Outcome, RunAssertion.Outcome).
const (
	OutcomePass       = verdict.OutcomePass       // "pass"
	OutcomeFail       = verdict.OutcomeFail       // "fail"
	OutcomeUndecided  = verdict.OutcomeUndecided  // "undecided"
	OutcomeNotApplied = verdict.OutcomeNotApplied // "not_applied"
)

// Sources and roles of an assertion (Assertion.Source, Assertion.Role), and who chose its arms
// (Assertion.BranchBasis).
const (
	SourceCode   = verdict.SourceCode   // "code": built from the record
	SourceJudged = verdict.SourceJudged // "judged": graded by a model
	RoleDecides  = verdict.RoleDecides  // "decides": counts toward the run's verdict
	RoleAdvises  = verdict.RoleAdvises  // "advises": reported only
	BranchCode   = verdict.BranchCode   // "code": code alone chose whether its arms apply
	BranchJudged = verdict.BranchJudged // "judged": a judge graded a condition that chose
)

// AssertionID is a short ID for a, the same in every run of the case (Assertion.ID).
func AssertionID(a Assertion) string { return verdict.AssertionID(a) }

// AssertionOutcome is a's outcome: OutcomeNotApplied, OutcomeUndecided, OutcomeFail or
// OutcomePass (Assertion.Outcome).
func AssertionOutcome(a Assertion) string { return verdict.AssertionOutcome(a) }

// selection.json: what run (once, a selection, repeats) or fix chose, and what didn't run or
// finish, and why (docs/run/results.md, "selection.json").
type (
	Selection = runfiles.SelectionFile
	SelCase   = runfiles.SelCase
	SelSkip   = runfiles.SelSkip
	SelError  = runfiles.SelError
	SelStop   = runfiles.SelStop
)

// Kinds of skip (SelSkip.Kind).
const (
	SkipCase        = runfiles.SkipCase        // "skip": Case.Skip
	SkipRefused     = runfiles.SkipRefused     // "refused": refused before it started
	SkipBudget      = runfiles.SkipBudget      // "budget": never started, a budget was spent or couldn't be checked
	SkipInterrupted = runfiles.SkipInterrupted // "interrupted": never started, the invocation was interrupted
)

// classification.json: a pick run's answer and what it picked and named.
type (
	// Classification is classification.json.
	Classification = runfiles.Classification
	// NamedProduct is a product the answer named (Classification.Named, NotProducts).
	NamedProduct = runfiles.NamedProduct
	// PickJudgment is the classifier's answer as given (Classification.Judge).
	PickJudgment = runfiles.PickJudgment
	// NamedJudgment is a product the classifier named (PickJudgment.Named).
	NamedJudgment = runfiles.NamedJudgment
	// Tokens are a memory-baseline call's tokens (Classification.Tokens).
	Tokens = runfiles.Tokens
	// JudgeUsage is the classifier's calls and tokens (Classification.JudgeUsage).
	JudgeUsage = runfiles.Usage
)

// judgments.json, pick.json, fix.json and vendor-spend.json: the run folder's other files.
type (
	// Judgments is judgments.json: the judge's cached samples, by rubric and bundle, and its usage.
	// It has no schema_version: one whose usage has the names a build from before sax's first
	// release wrote (input_tokens, cached_tokens, output_tokens) is a decoding error, never zero
	// spend.
	Judgments = runfiles.JudgmentsFile
	// CachedJudgment is one rubric's decided samples over one bundle (Judgments.Entries).
	CachedJudgment = runfiles.CachedJudgment
	// Pick is pick.json: a pick run's cells and spend.
	Pick = runfiles.PickOutput
	// Fix is fix.json: a fix's manifest, estimate, arms and outcome.
	Fix = runfiles.FixOutput
	// VendorSpend is vendor-spend.json: the folder's spend on the product across runs.
	VendorSpend = runfiles.VendorLedger
)

// pick.json's parts (Pick.Cells).
type (
	// PickCell is the runs of one study, prompt, harness and mode, aggregated.
	PickCell = runfiles.PickCell
	// PickPlanned is one cell a pick study planned before it ran (Pick.Plan).
	PickPlanned = runfiles.PickPlanned
	// PickCoverage is one planned pick column's planned, made and classified agent runs, of the
	// open prompts or one head-to-head (Report.PickCoverage).
	PickCoverage = runfiles.PickCoverage
	// PickShare is the share of a cell's classified answers that picked (or named) a product.
	PickShare = runfiles.PickShare
	// SkillShare is the runs of a cell that loaded a skill.
	SkillShare = runfiles.SkillShare
	// Proportion is a count out of a total, with its Wilson 95% interval.
	Proportion = runfiles.Proportion
	// PickEvidence is what a cell's runs show of the product beyond its picks (PickCell.Evidence).
	PickEvidence = runfiles.PickEvidence
	// DomainShare is the runs of a cell that fetched a site or linked to it
	// (PickEvidence.TopDomains).
	DomainShare = runfiles.DomainShare
	// RejectionQuote is a sentence in which an answer that names the product but doesn't pick it
	// says what it lacks (PickEvidence.Rejections).
	RejectionQuote = runfiles.RejectionQuote
)

// fix.json's parts (Fix's fields).
type (
	// FixManifest is what the candidate changes (Fix.Manifest).
	FixManifest = runfiles.FixManifest
	// FixManifestPage is one -pages overlay with its files' hashes.
	FixManifestPage = runfiles.FixManifestPage
	// FixManifestPackage is one -package with its file's hash.
	FixManifestPackage = runfiles.FixManifestPackage
	// FixManifestSkill is one -skill with its files' hashes.
	FixManifestSkill = runfiles.FixManifestSkill
	// FixManifestFiles is one -files with its files' hashes.
	FixManifestFiles = runfiles.FixManifestFiles
	// FixPage is one -pages overlay.
	FixPage = runfiles.FixPage
	// FixPageURL is one -pages-url preview.
	FixPageURL = runfiles.FixPageURL
	// FixPackage is one -package.
	FixPackage = runfiles.FixPackage
	// FixSkill is one -skill.
	FixSkill = runfiles.FixSkill
	// FixPagesReach is whether the candidate's pages reached the candidate runs (Fix.Pages).
	FixPagesReach = runfiles.FixPagesReach
	// FixExposed is the pairs whose candidate run fetched a candidate page (FixPagesReach.Exposed).
	FixExposed = runfiles.FixExposed
	// FixFiles is one -files (runfiles' FixFile; FixFile here is fix.json's name).
	FixFiles = runfiles.FixFile
	// FixEstimate is the cost estimate fix printed before its runs (Fix.Estimate).
	FixEstimate = runfiles.FixEstimate
	// FixRun is one of fix's runs.
	FixRun = runfiles.FixRun
	// FixPair is a baseline run and its candidate run (Fix.Pairs).
	FixPair = runfiles.FixPair
	// FixArmReport is one arm's runs (Fix.Baseline, Fix.Cand).
	FixArmReport = runfiles.FixArmReport
	// FixDiff is a difference in rates with its 95% interval (Fix.Difference).
	FixDiff = runfiles.FixDiff
	// AssertionDelta is one row of what changed (Fix.Changes).
	AssertionDelta = runfiles.AssertionDelta
	// AssertionReport is an assertion's pass rate over an arm's runs.
	AssertionReport = runfiles.AssertionReport
	// MetricReport is a metric's values over an arm's runs.
	MetricReport = runfiles.MetricReport
	// MetricCategory is one value of a category metric (MetricReport.Categories).
	MetricCategory = runfiles.Category
	// NumStats summarizes a number metric's values (MetricReport.Number).
	NumStats = runfiles.NumStats
)

// report -runs <file>: one RunLine per case run, as JSON Lines.
type (
	// RunLine is a line report -runs <file> writes, one per case run, as JSON Lines: the run's
	// values, its assertions' outcomes and its metrics.
	RunLine = runfiles.RunLine
	// RunAssertion is an assertion's outcome in one run (RunLine.Assertions).
	RunAssertion = runfiles.RunAssertion
)

// SchemaVersion is the schema_version of the run folder's files this package reads, the only one.
// A newer one is an error, and so is a file without one or with an older one: a build from before
// sax's first release wrote it.
const SchemaVersion = verdict.SchemaVersion

// The files a run folder may hold.
const (
	RecordFile         = "record.json"
	VerdictFile        = "verdict.json"
	SelectionFile      = runfiles.SelectionFileName
	ClassificationFile = "classification.json"
	JudgmentsFile      = runfiles.JudgmentsFileName
	PickFile           = "pick.json"
	FixFile            = "fix.json"
	VendorSpendFile    = runfiles.VendorLedgerFile
	ProcessesFile      = runfiles.ProcessesFile
)

// Run is one run folder's results: a case run's record and verdict (the verdict nil when the run
// wasn't judged), or a pick run's classification (with its agent run's record and verdict, when
// it had one).
type Run struct {
	Dir            string
	Record         *Record
	Verdict        *Verdict
	Classification *Classification
}

// Passed reports whether a case run passed: its State is pass.
func (r Run) Passed() bool { return r.State() == StatePass }

// State is a case run's state (verdict.Settle's rule, applied to the saved files): pass (a check
// that proves the task held and nothing deciding failed), fail, not_graded (nothing failed, but
// nothing proved the task was done; keyless runs too), void (the test's own fault: Faults says
// which), or no_verdict (a pick run). "" for a run that wasn't judged. A verdict written before
// states existed (schema version 4) settles by the old rule.
func (r Run) State() string {
	v := r.Settled()
	if v == nil {
		return ""
	}
	return v.State
}

// Settled is the run's verdict settled against its record (verdict.Settle), a copy: State,
// StateWhy and every Fault, the record's included. nil for a run that wasn't judged.
func (r Run) Settled() *Verdict {
	if r.Record == nil || r.Verdict == nil {
		return nil
	}
	v := *r.Verdict
	v.Faults = slices.Clone(v.Faults)
	verdict.Settle(&v, runfiles.Facts(r.Record))
	return &v
}

// ReadyUpToAuth is a case run's readiness up to auth, settled against its record (Settled's): a
// keyless use attempt's that needs the key, nil for any other run, one not judged, a void one, a
// pick, or one judged before readiness. It never changes the run's state and is never a pass.
func (r Run) ReadyUpToAuth() *Readiness {
	if v := r.Settled(); v != nil {
		return v.ReadyUpToAuth
	}
	return nil
}

// CutAfterPass reports whether the case's spend limit (Limits.USD) stopped the run after every
// deciding require had held: it's decided on what was recorded before the stop, passed when no
// deciding never assertion was violated by then (Passed) and failed when one was. Such a run counts
// in pass rates; a run stopped before its requirements held is incomplete. A verdict.json written
// before this rule says passed false for it until sax judge writes it again; Passed applies the
// rule to the saved files either way.
func (r Run) CutAfterPass() bool {
	return r.Record != nil && r.Verdict != nil && r.Record.Incomplete != "" &&
		verdict.CutAfterPass(r.Record.Stopped, r.Record.Incomplete, r.Record.Unobserved, r.Verdict)
}

// Incomplete is why a case run is left out of pass rates, "" when it counts: its record's reason
// (sax didn't observe all of it), unless its spend limit stopped it after its requirements held
// (CutAfterPass) or it failed for passing its request cap before an agent limit stopped it
// (verdict.RequestCapDecides), else its verdict's (it decided nothing). A run not judged has its record's reason
// only.
func (r Run) Incomplete() string {
	if r.Record != nil && r.Record.Incomplete != "" && !r.CutAfterPass() && !verdict.RequestCapDecides(runfiles.Facts(r.Record), r.Verdict) {
		return r.Record.Incomplete
	}
	if r.Verdict != nil {
		return r.Verdict.Incomplete
	}
	return ""
}

// ErrNoRun is Load's error for a folder with neither record.json nor classification.json.
var ErrNoRun = errors.New("not a run folder: no record.json or classification.json")

// Load reads the run folder dir, and its processes.jsonl into the Record's Trace when it has one.
func Load(dir string) (Run, error) {
	r := Run{Dir: dir}
	var err error
	if r.Record, err = read[Record](dir, RecordFile); err != nil {
		return r, err
	}
	if r.Record != nil {
		// The process trace, when the run has one: one that can't be read loads as an incomplete
		// trace saying why, never as none.
		r.Record.Trace, _ = runfiles.LoadTrace(dir, r.Record.Started)
	}
	if r.Verdict, err = read[Verdict](dir, VerdictFile); err != nil {
		return r, err
	}
	if r.Classification, err = read[Classification](dir, ClassificationFile); err != nil {
		return r, err
	}
	if r.Record == nil && r.Classification == nil {
		return r, fmt.Errorf("%s: %w", dir, ErrNoRun)
	}
	return r, nil
}

// LoadSelection reads dir's selection.json: nil, with no error, when there's none.
func LoadSelection(dir string) (*Selection, error) {
	return read[Selection](dir, SelectionFile)
}

// Walk reads every run folder under root (root included), in lexical path order ("run/10" comes
// before "run/2"): each committed run's folder, by the rule sax's own readers use (a folder holding
// a regular file record.json or classification.json, never a symlink, and no upload's claim).
// Nothing inside a run's folder (its snapshots, the agent's files) is taken for a run, and a run's
// folder whose run hasn't finished (it holds the run's proxy CA, proxy/out/ca.pem, or its run
// folder file, .sax-run, but no record.json yet, as a crashed run leaves it) is skipped whole. An error (a folder or file it
// can't read, a file Load refuses) ends the walk: the runs read before it are returned with it.
func Walk(root string) ([]Run, error) {
	files, err := runfiles.LocalRunFiles(root)
	// A walk that stopped still returns the runs it found before the error.
	seen := map[string]bool{}
	var dirs []string
	for _, f := range files {
		d := filepath.Dir(filepath.FromSlash(f))
		if d == filepath.Clean(root) {
			d = root // a run at root keeps the folder as given
		}
		if !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	out := make([]Run, 0, len(dirs))
	for _, d := range dirs {
		r, lerr := Load(d)
		if lerr != nil {
			return out, errors.Join(err, lerr)
		}
		out = append(out, r)
	}
	return out, err
}

// read decodes dir/name: nil, with no error, when the file isn't there. It reads as sax's own
// readers do: a regular file only, never through a symlink at its name nor blocking on a FIFO
// (either is an error). A file that is JSON null is an error (decoding it would leave an empty
// value, which reads as a passed run), and so is a record.json or verdict.json whose
// schema_version is absent or isn't SchemaVersion (verdict.CheckFile).
func read[T any](dir, name string) (*T, error) {
	path := filepath.Join(dir, name)
	b, err := runfiles.ReadRegular(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// Every file of a run folder is versioned: another version is refused.
	v, err := decode[T](b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}
