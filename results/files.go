package results

import (
	"encoding/json"
	"slices"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// report.json: sax-check's report, as it writes it at the top of its run folder.
type (
	// Report is report.json. Its SchemaVersion is 0 in a report from before report.json was
	// versioned (DecodeReport reads one).
	Report = runfiles.Report
	// Preflight is report.json's preflight and preflight.json: the keyed run's test account,
	// checked before any attempt.
	Preflight = runfiles.Preflight
	// PreflightCheck is one check of the preflight (Preflight.Checks).
	PreflightCheck = runfiles.PreflightCheck
	// Stage is one stage's findings, and its line (Report.Stages).
	Stage = runfiles.Stage
	// Finding is one row of the report (Stage.Findings).
	Finding = runfiles.Finding
	// Count is k of n runs of one harness (Finding.Counts).
	Count = runfiles.Count
	// CheckRef is an outside standard's requirement a check answers (Finding.Refs).
	CheckRef = runfiles.CheckRef
	// PickFacts are one pick study cell's counts (Finding.Pick).
	PickFacts = runfiles.PickFacts
	// PickRatio is k of n runs (PickFacts' ratios).
	PickRatio = runfiles.PickRatio
	// Rejection is one sentence of a pick run's answer saying what the product lacks.
	Rejection = runfiles.Rejection
	// PickCount is how many of a cell's answers picked, recommended or compared a product.
	PickCount = runfiles.PickCount
	// HeadToHeadResult is one head-to-head question's answers, apart from the open prompts.
	HeadToHeadResult = runfiles.HeadToHeadResult
	// RunCount is how many runs of a task each harness made (Report.Runs).
	RunCount = runfiles.RunCount
	// RunOutcome is one task run's verdict and what decided it (Report.Outcomes).
	RunOutcome = runfiles.RunOutcome
	// OutcomeJudge is a judged outcome check's answer in one run (RunOutcome.Judge).
	OutcomeJudge = runfiles.OutcomeJudge
	// JudgeCalibration is a task's judged outcome check against the person's labels (Report.Calibration).
	JudgeCalibration = runfiles.JudgeCalibration
	// JudgeLabels is a judge that proved passes uncalibrated, against the person's labels
	// (SummarySucceeded.UncalibratedJudges).
	JudgeLabels = runfiles.JudgeLabels
	// PeerSummary is a peer's static probe, as facts (Report.Peers).
	PeerSummary = runfiles.PeerSummary
	// PeerFact is one probe result on a peer.
	PeerFact = runfiles.PeerFact
	// PickPromptChecks are the neutrality checks run on the pick prompts (Report.PickPromptChecks).
	PickPromptChecks = runfiles.PickPromptChecks
	// CheckedPrompt is a prompt the checks ran on (PickPromptChecks.Prompts).
	CheckedPrompt = runfiles.CheckedPrompt
	// SharedWording is wording a pick prompt shares with the vendor's site (PickPromptChecks.Shared).
	SharedWording = runfiles.SharedWording
	// InventoryBlock is the site inventory's facts and counts (Report.Inventory).
	InventoryBlock = runfiles.InventoryBlock
	// SurfacePage is a page that documents a surface (InventoryBlock.Surfaces).
	SurfacePage = runfiles.SurfacePage
	// ContentKind is one kind of page a report may suggest (InventoryBlock.Content).
	ContentKind = runfiles.ContentKind
	// ReportSpend is what the check cost (Report.Spend).
	ReportSpend = runfiles.ReportSpend
	// Gate is one item of env-precheck (Report.Gate).
	Gate = runfiles.Gate
	// HarnessSelection is which harnesses the check chose, and why (Report.Selection).
	HarnessSelection = runfiles.HarnessSelection
	// StepNotRun is a step the check didn't run, and why (Report.StepsNotRun).
	StepNotRun = runfiles.StepNotRun
	// SkippedHarness is a default harness left out (HarnessSelection.Skipped).
	SkippedHarness = runfiles.SkippedHarness
	// CheckResult is one catalog check's result (Report.Checks).
	CheckResult = runfiles.CheckResult
	// PassCount is one harness's count for a check's result (CheckResult.Counts).
	PassCount = runfiles.PassCount
	// HarnessInfo is one harness's (and mode's) task runs (Report.Harnesses).
	HarnessInfo = runfiles.HarnessInfo
	// UnregisteredSecret is one unregistered secret-looking value the runs' records list (Report.UnregisteredSecrets).
	UnregisteredSecret = runfiles.UnregisteredSecret
)

// The files a run folder's discovery reads, besides the run markers (RecordFile and
// ClassificationFile): a run's proxy CA (a run that started), an upload's claim, the run
// folder file; and sax-check's report.
const (
	ProxyCAFile   = runfiles.ProxyCAFile
	ClaimFile     = runfiles.ClaimFile
	RunFolderFile = runfiles.RunFolderFile
	ReportFile    = "report.json"
	PreflightFile = runfiles.PreflightFile
)

// The preflight's results (Preflight.Result, PreflightCheck.Result).
const (
	PreflightPass         = runfiles.PreflightPass
	PreflightSetupFailure = runfiles.PreflightSetupFailure
	PreflightInconclusive = runfiles.PreflightInconclusive
	PreflightSkipped      = runfiles.PreflightSkipped
)

// ErrNewerSchema is the error, wrapped, for a file whose schema_version is newer than
// SchemaVersion: a newer sax wrote it, and this one would misread it (errors.Is).
var ErrNewerSchema = verdict.ErrNewerSchema

// ErrNotRegular is ReadRegular's error for a file that isn't a regular one (a symlink, a FIFO, a
// folder).
var ErrNotRegular = runfiles.ErrNotRegular

// ErrTooLarge is ReadRegularMax's error for a file longer than its limit.
var ErrTooLarge = runfiles.ErrTooLarge

// DecodeRecord decodes record.json's bytes as Load reads the file: JSON null, a file without
// SchemaVersion or with another one is an error (a newer one ErrNewerSchema).
func DecodeRecord(b []byte) (*Record, error) { return decode[Record](b) }

// DecodeVerdict decodes verdict.json's bytes as Load reads the file.
func DecodeVerdict(b []byte) (*Verdict, error) { return decode[Verdict](b) }

// DecodeClassification decodes classification.json's bytes as Load reads the file.
func DecodeClassification(b []byte) (*Classification, error) { return decode[Classification](b) }

// DecodeSelection decodes selection.json's bytes as LoadSelection reads the file.
func DecodeSelection(b []byte) (*Selection, error) { return decode[Selection](b) }

// DecodePick decodes pick.json's bytes, versioned as record.json is.
func DecodePick(b []byte) (*Pick, error) { return decode[Pick](b) }

// DecodeFix decodes fix.json's bytes, versioned as record.json is.
func DecodeFix(b []byte) (*Fix, error) { return decode[Fix](b) }

// DecodeJudgments decodes judgments.json's bytes as sax's judge reads them (runfiles'
// ParseJudgments): it has no schema_version, and anything but a JSON object is an error.
func DecodeJudgments(b []byte) (*Judgments, error) {
	j, err := runfiles.ParseJudgments(b)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// DecodeVendorSpend decodes vendor-spend.json's bytes, versioned as record.json is.
func DecodeVendorSpend(b []byte) (*VendorSpend, error) { return decode[VendorSpend](b) }

// DecodeReport decodes report.json's bytes. report.json was versioned later than the run folder's
// other files, so one without a schema_version reads (its fields have only been added to); JSON
// null, an explicit null, a version below 1 and a newer one (ErrNewerSchema) are errors.
func DecodeReport(b []byte) (*Report, error) {
	if err := verdict.CheckOptional(b); err != nil {
		return nil, err
	}
	v := new(Report)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
}

// decode checks b's schema_version (verdict.CheckBytes) and decodes it.
func decode[T any](b []byte) (*T, error) {
	if err := verdict.CheckBytes(b); err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
}

// CommittedRuns is the rule every reader finds runs by (Walk's, and the stores'): given the slash
// paths, relative to a folder, of the run markers (RecordFile, ClassificationFile), proxy CAs
// (ProxyCAFile), claims (ClaimFile) and run folder files (RunFolderFile) under it, it returns the
// committed runs' markers, sorted. A run's folder is committed when it holds a marker and no
// claim; nothing below a run's folder is another run; other paths are ignored.
func CommittedRuns(files []string) []string { return runfiles.CommittedRuns(files) }

// StartedRuns is the folders of the runs that started, by CommittedRuns' rule of what a run's
// folder is: those holding a marker, the proxy's CA or a claim, committed or not, sorted (a run at
// the folder given is "."). A run that started but isn't committed spent what its record would
// have said.
func StartedRuns(files []string) []string { return runfiles.StartedRuns(files) }

// ReadRegular reads name inside dir as sax's own readers do: a regular file only, never through
// a symlink at its name nor blocking on a FIFO (ErrNotRegular; off unix, a FIFO isn't refused before
// it's opened), the file opened the one checked, and never outside dir. It reads the whole file:
// for a file you don't trust, use ReadRegularMax.
func ReadRegular(dir, name string) ([]byte, error) { return runfiles.ReadRegular(dir, name) }

// ReadRegularMax is ReadRegular reading at most max bytes of the file it opened: a longer one is
// ErrTooLarge, read no further than a byte past max, whatever it grows to meanwhile. A negative
// max is an error.
func ReadRegularMax(dir, name string, max int64) ([]byte, error) {
	return runfiles.ReadRegularMax(dir, name, max)
}

// BuildDir is sax-check's build module, at the top of its run folder: never part of a run.
const BuildDir = ".build"

// Skipped is the stores' rule for a run's file, given its clean slash path relative to the run's
// folder (one CommittedRuns names), never to a folder above it: true for what a stored run never
// holds (the proxy's config and passed tokens, the live workspace and home, the MCP servers' and the
// person's folders, partial copies, the run's lock and run folder file, git object stores, which
// redaction can't read). False doesn't make a file safe to store: a run also withholds the files
// its redaction couldn't read.
func Skipped(rel string) bool { return runfiles.Skipped(rel) }

// RunSpend is what one agent run spent, counted once as sax's spend cap counts it: a pick run by
// its classification.json (the agent's run or memory call, and its classifying), else a case run
// by its record.json (the agent's run and its judging). One per run's folder: a pick run's folder
// holds both files (Walk reads it as one Run; a reader of CommittedRuns' markers groups them by
// folder first).
type RunSpend struct {
	Dir     string
	Harness string
	// AgentUSD is the agent's part (its run, or a memory-baseline call); JudgeUSD the judge's or
	// the classifier's. USD is the run's total as the cap counts it.
	AgentUSD, JudgeUSD, USD float64
	// AgentKnown and JudgeKnown are false when that part's spend is unknown (a model without a
	// price, a turn that didn't report its spend, or a model call the proxy couldn't meter): its USD
	// is then a floor.
	AgentKnown, JudgeKnown bool
}

// Known reports whether both parts of the run's spend are known.
func (s RunSpend) Known() bool { return s.AgentKnown && s.JudgeKnown }

// SpendOf is r's spend; false for a Run with neither a classification nor a record. It reports
// model spend only, never the vendor's (vendor-spend.json), and the values as the files hold them:
// a part is unknown only when its file says so, and nothing is checked (a reader of files it doesn't
// trust checks that they aren't negative and that a classification's total is its parts).
func SpendOf(r Run) (RunSpend, bool) {
	s := RunSpend{Dir: r.Dir}
	switch {
	case r.Classification != nil:
		c := r.Classification
		s.Harness, s.AgentUSD, s.JudgeUSD, s.USD = c.Harness, c.AgentUSD, c.JudgeUSD, c.CostUSD
		s.AgentKnown, s.JudgeKnown = !c.Unpriced, c.JudgeUnpriced == ""
	case r.Record != nil:
		rc := r.Record
		s.Harness, s.AgentUSD, s.JudgeUSD, s.USD = rc.Harness.Name, rc.AgentUSD, rc.JudgeUSD, rc.AgentUSD+rc.JudgeUSD
		s.AgentKnown, s.JudgeKnown = !rc.AgentSpendUnknown(), rc.JudgeUnpriced == ""
	default:
		return s, false
	}
	return s, true
}

// OutcomeOf is run r's verdict and its outcome check (a sax-check task's outcome, a config suite
// case's): Verdict "passed" or "failed" (from the verdict alone when r has no record); Outcome
// "passed", "failed" or "not_tested" with DecidedBy (what decided it: "program_output", "judge",
// "response", "reply" or "other"), its Reason and Judge, or "not_configured" for a verdict with
// no outcome check. OutcomeChecked is true only when the program's output decided, with no judge:
// a judge's runs read checked once Calibrate finds it calibrated. Dir is r's, Task its record's
// case, Harness its harness; Mode is the caller's. An incomplete run (r.Incomplete) is the
// caller's to leave out: it neither passes nor fails.
func OutcomeOf(r Run) RunOutcome {
	o := RunOutcome{Dir: r.Dir, Outcome: runfiles.OutcomeNotConfigured}
	if r.Record != nil {
		o.Task, o.Harness = r.Record.Case, r.Record.Harness.Name
	}
	o.Verdict = runfiles.OutcomeVerdictOf(r.outcomeState())
	if r.Verdict == nil {
		return o
	}
	if runfiles.HasOutcome(*r.Verdict) {
		runfiles.FillOutcome(&o, *r.Verdict)
	}
	return o
}

// outcomeState is r's settled state for OutcomeOf: its State with a record; without one, the
// verdict's saved state (settled again only when it has none); for a run not judged, void when its
// record is incomplete, else "".
func (r Run) outcomeState() string {
	switch {
	case r.Verdict == nil && r.Record != nil && (r.Record.Incomplete != "" || r.Record.Unobserved):
		return StateVoid
	case r.Verdict == nil:
		return ""
	case r.Record != nil:
		return r.State()
	case r.Verdict.State != "":
		return r.Verdict.State
	}
	v := *r.Verdict
	v.Faults = slices.Clone(v.Faults)
	verdict.Settle(&v, verdict.RecordFacts{})
	return v.State
}

// Graded reports whether r is a judged case run whose settled state is pass or fail: one that
// counts in pass rates and calibrates a judge. Void, not graded and pick runs aren't.
func (r Run) Graded() bool { s := r.State(); return s == StatePass || s == StateFail }

// Calibrate compares each outcome check's judge (by Task, criteria and model) with a person's
// labels of the runs it graded, labels keyed by each run's folder as RunOutcome.Dir names it
// ("pass" or "fail"): it sets each outcome's Label, and marks the runs a calibrated judge decided
// Calibrated and OutcomeChecked. A judge is calibrated when it agreed with every label of the
// runs it graded, with at least MinCalibrationLabels pass and as many fail labels. A run the judge didn't grade (the
// deliverable never ran) calibrates nothing.
func Calibrate(outcomes []RunOutcome, labels map[string]string) []JudgeCalibration {
	return runfiles.Calibrate(outcomes, labels)
}

// MinCalibrationLabels is how many pass labels, and how many fail labels, a judge must agree with,
// every label agreeing, before Calibrate counts it calibrated.
const MinCalibrationLabels = runfiles.MinCalibrationLabels
