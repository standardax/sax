package results

import (
	"encoding/json"
	"strings"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// report.json: sax-check's report, as it writes it at the top of its run folder.
type (
	// Report is report.json. Its SchemaVersion is 0 in a report from before report.json was
	// versioned (DecodeReport reads one).
	Report = runfiles.Report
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
	// RunCount is how many runs of a task each harness made (Report.Runs).
	RunCount = runfiles.RunCount
	// PeerSummary is a peer's static probe, as facts (Report.Peers).
	PeerSummary = runfiles.PeerSummary
	// PeerFact is one probe result on a peer.
	PeerFact = runfiles.PeerFact
	// ReportSpend is what the check cost (Report.Spend).
	ReportSpend = runfiles.ReportSpend
	// Gate is one item of env-precheck (Report.Gate).
	Gate = runfiles.Gate
	// HarnessSelection is which harnesses the check chose, and why (Report.Selection).
	HarnessSelection = runfiles.HarnessSelection
	// SkippedHarness is a default harness left out (HarnessSelection.Skipped).
	SkippedHarness = runfiles.SkippedHarness
	// CheckResult is one catalog check's result (Report.Checks).
	CheckResult = runfiles.CheckResult
	// PassCount is one harness's count for a check's result (CheckResult.Counts).
	PassCount = runfiles.PassCount
	// HarnessInfo is one harness's (and mode's) task runs (Report.Harnesses).
	HarnessInfo = runfiles.HarnessInfo
)

// The files a run folder's discovery reads, besides the run markers (RecordFile and
// ClassificationFile): a run's proxy CA (a run that started), an upload's claim, the run
// folder file; and sax-check's report.
const (
	ProxyCAFile   = runfiles.ProxyCAFile
	ClaimFile     = runfiles.ClaimFile
	RunFolderFile = runfiles.RunFolderFile
	ReportFile    = "report.json"
)

// ErrNewerSchema is the error, wrapped, for a file whose schema_version is newer than
// SchemaVersion: a newer sax wrote it, and this one would misread it (errors.Is).
var ErrNewerSchema = verdict.ErrNewerSchema

// ErrNotRegular is ReadRegular's error for a file that isn't a regular one (a symlink, a FIFO, a
// folder).
var ErrNotRegular = runfiles.ErrNotRegular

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

// DecodeJudgments decodes judgments.json's bytes (it has no schema_version; JSON null is an
// error).
func DecodeJudgments(b []byte) (*Judgments, error) {
	if err := verdict.CheckOptional(b); err != nil {
		return nil, err
	}
	v := new(Judgments)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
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
// a symlink nor blocking on a FIFO (ErrNotRegular), the file opened the one checked. It reads
// the whole file: bound its size before calling it on a file you don't trust.
func ReadRegular(dir, name string) ([]byte, error) { return runfiles.ReadRegular(dir, name) }

// Skipped says whether a file (a clean relative slash path) is never part of a stored run: given
// a path relative to a run's folder (one CommittedRuns names), the stores' rule (the proxy's
// config and passed tokens, the live workspace and home, partial copies, the run's lock and run
// folder file, git object stores, which redaction can't read); given one relative to sax-check's
// run folder, also its build module, .build/.
func Skipped(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	return first == ".build" || runfiles.Skipped(rel)
}

// RunSpend is what one agent run spent, counted once as sax's spend cap counts it: a pick run by
// its classification.json (the agent's run or memory call, and its classifying), else a case run
// by its record.json (the agent's run and its judging).
type RunSpend struct {
	Dir     string
	Harness string
	// AgentUSD is the agent's part (its run, or a memory-baseline call); JudgeUSD the judge's or
	// the classifier's. USD is the run's total as the cap counts it.
	AgentUSD, JudgeUSD, USD float64
	// AgentKnown and JudgeKnown are false when that part's spend is unknown (a model without a
	// price, or a turn that didn't report its spend): its USD is then a floor.
	AgentKnown, JudgeKnown bool
}

// Known reports whether both parts of the run's spend are known.
func (s RunSpend) Known() bool { return s.AgentKnown && s.JudgeKnown }

// SpendOf is r's spend; false for a Run with neither a classification nor a record. It reports
// model spend only: never the vendor's (vendor-spend.json), and the values as the files hold them.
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
		s.AgentKnown, s.JudgeKnown = rc.AgentUnpriced == "", rc.JudgeUnpriced == ""
	default:
		return s, false
	}
	return s, true
}
