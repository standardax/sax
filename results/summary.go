package results

import (
	"slices"

	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/verdict"
)

// report.json's summary (docs/run/results.md, "The summary").
type (
	// Summary is report.json's summary: Picked, Succeeded and Readiness apart, the stages'
	// lines, the issues ranked, what the run didn't measure and a fixed brief.
	Summary = runfiles.Summary
	// PlannedAttempts are N planned attempts of one task on one harness in one mode.
	PlannedAttempts = runfiles.PlannedAttempts
	// SummaryPicked is how often agents picked the product.
	SummaryPicked = runfiles.SummaryPicked
	// PickedHarness is one harness's picks.
	PickedHarness = runfiles.PickedHarness
	// SummaryRejection is one answer's sentence on why it didn't pick the product.
	SummaryRejection = runfiles.SummaryRejection
	// SummarySucceeded is how many planned attempts did the task, by state.
	SummarySucceeded = runfiles.SummarySucceeded
	// SucceededCell is one harness's (and mode's, and task's) attempts by state.
	SucceededCell = runfiles.SucceededCell
	// CoverageWarning is a harness's coverage problem.
	CoverageWarning = runfiles.CoverageWarning
	// SummaryReadiness is the static probe's hard checks.
	SummaryReadiness = runfiles.SummaryReadiness
	// SummaryStage is one stage's line.
	SummaryStage = runfiles.SummaryStage
	// SummaryIssue is one of the product's problems, ranked by its evidence.
	SummaryIssue = runfiles.SummaryIssue
	// SummaryPillars are the results by Discovery, Preference and Experience.
	SummaryPillars = runfiles.SummaryPillars
	// SummaryDiscovery is the probe's hard checks and the keyless runs.
	SummaryDiscovery = runfiles.SummaryDiscovery
	// SummaryProbe is the probe's hard checks.
	SummaryProbe = runfiles.SummaryProbe
	// SummaryKeyless are the keyless runs, and how many reached a first call.
	SummaryKeyless = runfiles.SummaryKeyless
	// SummaryPreference is the pick study's open prompts.
	SummaryPreference = runfiles.SummaryPreference
	// SummaryExperience is the attempts with a key, every pass by its basis.
	SummaryExperience = runfiles.SummaryExperience
	// SummaryHeadToHead is one head-to-head question's picks, apart from the open prompts.
	SummaryHeadToHead = runfiles.SummaryHeadToHead
	// SummaryByStage are the results by the three stages, find, pick and use (version 3).
	SummaryByStage = runfiles.SummaryByStage
	// SummaryFind is the probe's hard checks and how often unbranded answers named the product.
	SummaryFind = runfiles.SummaryFind
	// SummaryNamed is how many classified answers named the product, of the classified ones.
	SummaryNamed = runfiles.SummaryNamed
	// SummaryPick is the pick study's open prompts and head-to-heads.
	SummaryPick = runfiles.SummaryPick
	// SummaryUse is the attempts with a key, the keyless runs and a line per step.
	SummaryUse = runfiles.SummaryUse
	// SummaryStep is one of use's steps (sign up, connect, the work) and its line.
	SummaryStep = runfiles.SummaryStep
	// SummaryReadyUpToAuth are the keyless use attempts' readiness up to auth, counted apart
	// from every state (SummaryUse.ReadyUpToAuth): never a pass.
	SummaryReadyUpToAuth = runfiles.SummaryReadyUpToAuth
	// ReadyChecksCounts are the assessed attempts by each check's result.
	ReadyChecksCounts = runfiles.ReadyChecksCounts
	// ReadyCheckCounts are one check's results.
	ReadyCheckCounts = runfiles.ReadyCheckCounts
	// ReadyCell is one task on one harness: its planned keyless attempts and their readiness.
	ReadyCell = runfiles.ReadyCell
)

// The steps of use (SummaryStep.Step), in order.
const (
	StepSignUp  = runfiles.StepSignUp  // "sign_up"
	StepConnect = runfiles.StepConnect // "connect"
	StepWork    = runfiles.StepWork    // "work"
)

// ByStageOf is a summary's results by stage: its by_stage block (version 3), else one made from
// its pillars as version 3 writes it (nil without them), so a version 2 summary reads as version 3.
func ByStageOf(s *Summary) *SummaryByStage { return runfiles.ByStageOf(s) }

// AnswerPick is a pick run's one verdict from its classification: "product", "peer:<name>",
// "other:<name>", "none", "unclassified" or "no_answer" (runfiles.AnswerPick).
func AnswerPick(c Classification) string { return runfiles.AnswerPick(c) }

// ExperienceOf is the Experience pillar of a Succeeded block (SummarizeAttempts' for runs with
// no report.json).
func ExperienceOf(su SummarySucceeded) SummaryExperience { return runfiles.ExperienceOf(su) }

// The bases of a pass by what decided it (SummarySucceeded.PassBasis, SummaryExperience.PassedByBasis).
const (
	PassFact           = runfiles.PassFact           // "fact"
	PassJudgeDependent = runfiles.PassJudgeDependent // "judge_dependent"
	PassJudgeOnly      = runfiles.PassJudgeOnly      // "judge_only"
	PassLegacy         = runfiles.PassLegacy         // "legacy"
	PassUnknown        = runfiles.PassUnknown        // "unknown"
)

// Attempt is one task attempt for SummarizeAttempts: its run and the task, harness and mode
// it was made for (a run doesn't record its mode).
type Attempt struct {
	Run                 Run
	Task, Harness, Mode string // Mode: "keyless", "keyed" or "accountless"
	// Readiness, when set, is the attempt's readiness up to auth from elsewhere (a store that
	// keeps it apart from verdict.json), in place of its verdict's; SummarizeReady reads it,
	// settled against the run's record and verdict as the verdict's own is (a run with neither
	// keeps its verdict's).
	Readiness *Readiness
}

// AttemptsInput is what SummarizeAttempts counts: the attempts made, what was planned (each
// task's attempts per harness and mode; nil counts what was made), the person's calibration of
// the task outcomes' judges (Calibrate), and the harnesses' names for the warnings' text.
type AttemptsInput struct {
	Attempts    []Attempt
	Plan        []PlannedAttempts
	Calibration []JudgeCalibration
	Titles      map[string]string
	// ReadyTasks say, of the tasks the caller knows, whether each one's keyless attempts need the
	// key (SummarizeReady); nil: none known.
	ReadyTasks map[string]bool
}

// SummarizeAttempts is the summary's Succeeded block for a set of attempts, as sax-check
// computes it for report.json: each planned attempt passed, failed, not graded, void or not run
// by its settled state (Run.Settled), with coverage per harness and per task. For runs that write
// no report.json, such as a config suite's.
func SummarizeAttempts(in AttemptsInput) SummarySucceeded {
	as := make([]runfiles.SummaryAttempt, 0, len(in.Attempts))
	for _, a := range in.Attempts {
		as = append(as, runfiles.SummaryAttemptOf(a.Task, a.Harness, a.Mode, a.Run.Record, a.Run.Settled()))
	}
	runfiles.CalibrateAttempts(as, in.Calibration)
	return runfiles.SummarizeSucceeded(as, in.Plan, in.Titles)
}

// SummarizeReady is the summary's readiness block (by_stage.use.ready_up_to_auth) for a set of
// attempts, as sax-check computes it for report.json: the keyless attempts' settled readiness up to
// auth (or Attempt.Readiness) per planned task and harness, nil when no keyless task needed the
// key. A task needs it as ReadyTasks says; else when one of its keyless attempts has a readiness,
// or when it was planned keyless and every attempt of it was void or never made. An attempt of
// such a task without a readiness counts as not assessed.
func SummarizeReady(in AttemptsInput) *SummaryReadyUpToAuth {
	as := make([]runfiles.SummaryAttempt, 0, len(in.Attempts))
	for _, a := range in.Attempts {
		v := a.Run.Settled()
		if a.Readiness != nil && a.Run.Record != nil && a.Run.Verdict != nil {
			// Settled as the verdict's own would be: limited by the state (none for a void run or a
			// pick, not ready when the agent's failure blocks it, unknown when a check errored).
			w := *a.Run.Verdict
			w.Faults = slices.Clone(w.Faults)
			w.ReadyUpToAuth = a.Readiness
			verdict.Settle(&w, runfiles.Facts(a.Run.Record))
			v = &w
		}
		as = append(as, runfiles.SummaryAttemptOf(a.Task, a.Harness, a.Mode, a.Run.Record, v))
	}
	return runfiles.SummarizeReadyKnown(as, in.Plan, in.ReadyTasks)
}

// The bases of Succeeded (SummarySucceeded.Basis).
const (
	BasisVerified          = runfiles.BasisVerified          // "verified_outcome"
	BasisVendorResponse    = runfiles.BasisVendorResponse    // "vendor_response"
	BasisUncalibratedJudge = runfiles.BasisUncalibratedJudge // "uncalibrated_judge"
	BasisHTTPStatus        = runfiles.BasisHTTPStatus        // "http_status_only"
	BasisLegacyUnproven    = runfiles.BasisLegacyUnproven    // "legacy_unproven"
	BasisUnknown           = runfiles.BasisUnknown           // "unknown"
	BasisKeyless           = runfiles.BasisKeyless           // "keyless_first_call_only"
	BasisNotRun            = runfiles.BasisNotRun            // "not_run"
	BasisNoPass            = runfiles.BasisNoPass            // "no_pass"
	BasisNotGraded         = runfiles.BasisNotGraded         // "not_graded"
)

// The kinds of coverage warning (CoverageWarning.Kind).
const (
	CoverageNoGraded    = runfiles.CoverageNoGraded    // "no_graded_attempts"
	CoverageMostlyVoid  = runfiles.CoverageMostlyVoid  // "mostly_void"
	CoverageUnreached   = runfiles.CoverageUnreached   // "unreached"
	CoveragePlanUnknown = runfiles.CoveragePlanUnknown // "plan_unknown"
)
