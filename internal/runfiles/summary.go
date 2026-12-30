package runfiles

// report.json's summary: the headline a person, a coding agent's skill or hosted reads first,
// computed by sax-check from the report's own results and each attempt's settled state (package
// summary), never by a model (docs/run/results.md, "The summary").

// SummaryVersion is the summary's shape version (Summary.Version): it goes up when a field
// changes meaning or the summary gains a block. 2: Pillars, and Succeeded's PassBasis. 3: ByStage
// (find, pick, use).
const SummaryVersion = 3

// Summary is report.json's summary: Picked, Succeeded and Readiness kept apart, never blended,
// with a line per stage, the issues ranked by their evidence, what the run didn't measure, and a
// fixed plain-text brief of all of it.
type Summary struct {
	Version   int              `json:"version"`   // summary shape version (SummaryVersion)
	Picked    SummaryPicked    `json:"picked"`    // pick study open-prompt pick share
	Succeeded SummarySucceeded `json:"succeeded"` // planned task attempts that succeeded
	Readiness SummaryReadiness `json:"readiness"` // static probe hard-check counts
	// Pillars are the same results by Discovery, Preference and Experience, with explicit counts
	// and every pass by its basis (SummaryPillars). Picked, Succeeded and Readiness keep their
	// meanings beside them.
	Pillars *SummaryPillars `json:"pillars,omitempty"`
	// ByStage are the same results by the three stages, find, pick and use (SummaryByStage;
	// version 3). Pillars and Stages stay beside it, unchanged, for readers of version 2.
	ByStage *SummaryByStage `json:"by_stage,omitempty"`
	// Stages are one line per check stage (Find, Choose, Sign up, Connect, Run), by
	// checkcatalog's stage names.
	Stages []SummaryStage `json:"stages"`
	Issues []SummaryIssue `json:"issues,omitempty"` // ranked product issues with their evidence
	// Limits are what the run didn't measure, in plain words, one line each.
	Limits []string `json:"limits,omitempty"`
	// Brief is the summary as fixed plain text (lines joined by "\n"), rendered only from the
	// fields above: what report.txt prints first and coding agents' skills read.
	Brief string `json:"brief"`
	// Plan is what sax-check planned to run: each task's attempts per harness and mode. Kept so a
	// later -report counts the same denominators.
	Plan []PlannedAttempts `json:"plan,omitempty"`
}

// PlannedAttempts are N planned attempts of one task on one harness in one mode.
type PlannedAttempts struct {
	Task    string `json:"task"`    // the task's ID
	Harness string `json:"harness"` // the harness name
	Mode    string `json:"mode"`    // run mode (keyless, keyed or accountless)
	N       int    `json:"n"`       // number of planned attempts
}

// SummaryPicked is how often agents picked the product in the pick study: Picked of Of
// classified agent answers (the memory baseline left out), by harness, with the products picked
// instead and a few of the answers' reasons for not picking it.
type SummaryPicked struct {
	Tested bool     `json:"tested"` // true when the open prompts have at least one classified answer
	Picked int      `json:"picked"` // classified agent answers that picked the product
	Of     int      `json:"of"`     // total classified agent answers
	Share  *float64 `json:"share"`  // Picked / Of; null when Of is 0
	// ByHarness are each harness's picks, in harness order.
	ByHarness []PickedHarness `json:"by_harness,omitempty"`
	// TopCompetitors are the products picked instead, most first (at most 3; never "none").
	TopCompetitors []PickCount `json:"top_competitors,omitempty"`
	// Rejections are at most 3 of the answers' own sentences on why they didn't pick it,
	// redacted and one line, taken in turn from each harness.
	Rejections []SummaryRejection `json:"rejections,omitempty"`
	// Unclassified are the pick runs with no answer to classify (report.json's pick_incomplete).
	Unclassified    int    `json:"unclassified,omitempty"`
	NotTestedReason string `json:"not_tested_reason,omitempty"` // why pick wasn't tested, when Tested is false
}

// PickedHarness is one harness's picks: Picked of Of classified answers.
type PickedHarness struct {
	Harness string `json:"harness"` // the harness name
	Picked  int    `json:"picked"`  // classified answers that picked the product
	Of      int    `json:"of"`      // total classified answers for this harness
}

// SummaryRejection is one answer's sentence on why it didn't pick the product.
type SummaryRejection struct {
	Harness string `json:"harness"` // the harness that gave the answer
	Quote   string `json:"quote"`   // redacted one-line rejection quote
}

// The bases of Succeeded (SummarySucceeded.Basis): what its passes were proved on, the weakest
// of them, or, with no pass, why there is none.
const (
	// BasisVerified: the vendor's state, the delivered program's output (an output file it wrote),
	// declared code, or a judge calibrated against a person's labels proved it.
	BasisVerified = "verified_outcome"
	// BasisVendorResponse: the vendor's answer to the agent's own calls proved it.
	BasisVendorResponse = "vendor_response"
	// BasisUncalibratedJudge: a model judge decided, unchecked against a person's labels.
	BasisUncalibratedJudge = "uncalibrated_judge"
	// BasisHTTPStatus: a verdict judged before sax asked for proof (schema 4) passed on HTTP
	// statuses.
	BasisHTTPStatus = "http_status_only"
	// BasisLegacyUnproven: a verdict judged before sax asked for proof passed on the API's
	// answers, the agent's reply or other evidence.
	BasisLegacyUnproven = "legacy_unproven"
	// BasisUnknown: a pass proved by a class of evidence this sax doesn't know (a verdict written
	// by a newer sax, or a class a reader hasn't learned): counted, never as verified.
	BasisUnknown = "unknown"

	BasisKeyless   = "keyless_first_call_only" // keyless attempts only: not graded
	BasisNotRun    = "not_run"                 // no attempt was made
	BasisNoPass    = "no_pass"                 // attempts were graded and none passed
	BasisNotGraded = "not_graded"              // attempts were made and none could be graded
)

// The bases of a pass by what decided it (SummarySucceeded.PassBasis, SummaryAttempt.PassBasis):
// facts and judges kept apart, so a fact-only rate is always available.
const (
	// PassFact: a fact proved it (the vendor's state or answer, the program's output, declared
	// code, the exercise's evidence) and no judge decided anything.
	PassFact = "fact"
	// PassJudgeDependent: a fact proved it, and a deciding judge also had to pass.
	PassJudgeDependent = "judge_dependent"
	// PassJudgeOnly: only a judge proved it.
	PassJudgeOnly = "judge_only"
	// PassLegacy: a verdict judged before sax required proof, or one that names no proof.
	PassLegacy = "legacy"
	// PassUnknown: proved by a class of evidence this sax doesn't place (a newer sax's).
	PassUnknown = "unknown"
)

// PassBases are the pass bases in report order.
var PassBases = []string{PassFact, PassJudgeDependent, PassJudgeOnly, PassLegacy, PassUnknown}

// SummaryPillars are a report's results by Discovery (can agents find the product and start),
// Preference (do they pick it) and Experience (can they do the work). Each has explicit counts;
// a pillar the run didn't measure has Tested false and a reason.
type SummaryPillars struct {
	Discovery  SummaryDiscovery  `json:"discovery"`  // static probe and keyless runs
	Preference SummaryPreference `json:"preference"` // pick study open prompts and head-to-heads
	Experience SummaryExperience `json:"experience"` // keyed task and case attempts
}

// SummaryDiscovery is the static probe's hard checks and the keyless runs.
type SummaryDiscovery struct {
	Tested bool `json:"tested"` // true when the static probe got a pass, fail or inconclusive result on at least one hard check, or at least one keyless attempt ran
	// Probe are the probe's hard checks (Readiness's counts).
	Probe SummaryProbe `json:"probe"`
	// Keyless are the keyless task runs; nil when none was planned or made.
	Keyless         *SummaryKeyless `json:"keyless,omitempty"`
	NotTestedReason string          `json:"not_tested_reason,omitempty"` // why discovery wasn't tested, when Tested is false
}

// SummaryProbe is the probe's hard checks: Passed of Of configured checks.
type SummaryProbe struct {
	Tested       bool     `json:"tested"`             // true when the static probe ran, got answers, and got a pass, fail or inconclusive result on at least one hard check
	Of           int      `json:"of"`                 // configured hard checks (passed + failed + inconclusive + timed_out + not_tested)
	Passed       int      `json:"passed"`             // hard checks that passed
	Failed       int      `json:"failed"`             // hard checks that failed (Blockers + Hygiene)
	Inconclusive int      `json:"inconclusive"`       // hard checks with inconclusive results
	TimedOut     int      `json:"timed_out"`          // hard checks cut short by the probe deadline
	NotTested    int      `json:"not_tested"`         // hard checks that couldn't be tested
	Blockers     []string `json:"blockers,omitempty"` // catalog IDs of failed blocker checks
	Hygiene      []string `json:"hygiene,omitempty"`  // catalog IDs of failed hygiene checks
	// UndecidedBlockers are the blocker-class checks (Blockers' kind) that neither passed nor
	// failed: inconclusive, timed out or not tested. Any of them may be a blocker.
	UndecidedBlockers []string `json:"undecided_blockers,omitempty"`
}

// SummaryKeyless are the keyless runs: of the planned, the ones made, the graded (complete and
// read by sax-check), the incomplete and void ones, and of the graded the ones whose agent reached
// the API with its call. Attempted is Graded, Incomplete and Void.
type SummaryKeyless struct {
	Planned          int      `json:"planned"`            // planned keyless task runs
	Attempted        int      `json:"attempted"`          // keyless runs made (Graded + Incomplete + Void)
	Graded           int      `json:"graded"`             // complete keyless runs read by sax-check
	Incomplete       int      `json:"incomplete"`         // incomplete keyless runs
	ReachedFirstCall int      `json:"reached_first_call"` // graded keyless runs that reached the API with a call
	Void             int      `json:"void"`               // void keyless runs
	NotRun           int      `json:"not_run"`            // per planned task and harness cell, the runs it didn't make (an extra run of one cell never makes up for another's)
	ReachRate        *float64 `json:"reach_rate"`         // ReachedFirstCall / Graded; null when none was graded
	// Covered are the graded runs of the planned task and harness cells, each cell counted up to
	// its planned runs: extra runs of one task never stand for another's missing ones. Nil when
	// no keyless run was planned.
	Covered *int `json:"covered,omitempty"`
	// UngradedCells are the planned task and harness cells with no graded run at all.
	UngradedCells int `json:"ungraded_cells,omitempty"`
}

// SummaryPreference is the pick study's open prompts: Picked of Classified answers, with the
// answers that named the product at all beside it (context, never a pass).
type SummaryPreference struct {
	// Tested: the open prompts or a head-to-head have a classified answer (Summary.Picked.Tested
	// is the open prompts' alone).
	Tested bool `json:"tested"`
	// Runs are the pick runs made (memory baseline left out).
	Runs int `json:"runs"`
	// Classified are the runs whose answer was classified.
	Classified int `json:"classified"`
	// Unclassified are the agent pick runs with no classified answer (incomplete runs and answers
	// the classifier failed to classify).
	Unclassified int `json:"unclassified"`
	// Answered are the runs whose agent gave an answer, classified or not; nil in reports from
	// before it.
	Answered *int     `json:"answered,omitempty"`
	Picked   int      `json:"picked"` // classified open-prompt answers that picked the product
	Share    *float64 `json:"share"`  // Picked / Classified; null when none was classified
	// Named is the classified answers whose own answer (not the follow-up) named the product,
	// recommended or compared; nil when a cell's answers don't say (pick runs from before it).
	Named *int `json:"named,omitempty"`
	// HeadToHead are the head-to-heads, each apart: never pooled into Share.
	HeadToHead      []SummaryHeadToHead `json:"head_to_head,omitempty"`
	NotTestedReason string              `json:"not_tested_reason,omitempty"` // why preference wasn't tested, when Tested is false
}

// SummaryByStage are a report's results by the three stages: find (can agents find the product:
// the static probe's hard checks, and how often unbranded answers named it), pick (do they pick
// it) and use (can they sign up, connect and do the work, with a key or without one). Each has
// explicit counts; a stage the run didn't measure has Tested false and a reason.
type SummaryByStage struct {
	Find SummaryFind `json:"find"` // find stage: static probe and unbranded naming rate
	Pick SummaryPick `json:"pick"` // pick stage: open-prompt picks and head-to-heads
	Use  SummaryUse  `json:"use"`  // use stage: keyed and keyless task attempts
}

// SummaryFind is the static probe's hard checks, and the open prompts' answers that named the
// product. Tested: the probe ran (Named is context, never a pass, and never makes find tested).
type SummaryFind struct {
	Tested bool         `json:"tested"` // true when the static probe ran, got answers, and got a pass, fail or inconclusive result on at least one hard check
	Probe  SummaryProbe `json:"probe"`  // static probe hard-check counts
	// Named are the classified answers to the pick study's open (unbranded) prompts that named
	// the product, of the classified ones (head-to-heads and the memory baseline never counted);
	// nil when there's no pick data or its answers don't say.
	Named           *SummaryNamed `json:"named,omitempty"`
	NotTestedReason string        `json:"not_tested_reason,omitempty"` // why find wasn't tested, when Tested is false
}

// SummaryNamed is Named of Of classified answers that named the product.
type SummaryNamed struct {
	Named int `json:"named"` // classified open-prompt answers that named the product
	Of    int `json:"of"`    // total classified open-prompt answers
}

// SummaryPick is the pick study: its open prompts' picks of the classified answers, and each
// head-to-head apart (SummaryPreference's fields, the named count moved to find).
type SummaryPick struct {
	// Tested: the open prompts or a head-to-head have a classified answer (Summary.Picked.Tested
	// is the open prompts' alone).
	Tested bool `json:"tested"`
	// Runs are the pick runs made (memory baseline left out).
	Runs int `json:"runs"`
	// Classified are the runs whose answer was classified.
	Classified int `json:"classified"`
	// Unclassified are the agent pick runs with no classified answer (incomplete runs and answers
	// the classifier failed to classify).
	Unclassified int `json:"unclassified"`
	// Answered are the runs whose agent gave an answer, classified or not; nil in reports from
	// before it.
	Answered *int     `json:"answered,omitempty"`
	Picked   int      `json:"picked"` // classified open-prompt answers that picked the product
	Share    *float64 `json:"share"`  // Picked / Classified; null when none was classified
	// HeadToHead are the head-to-heads, each apart: never pooled into Share.
	HeadToHead      []SummaryHeadToHead `json:"head_to_head,omitempty"`
	NotTestedReason string              `json:"not_tested_reason,omitempty"` // why pick wasn't tested, when Tested is false
}

// SummaryUse is the task and case attempts: those with a key (SummaryExperience's fields, Tested
// among them), the keyless ones apart, and a line for each of use's steps. Tested is about the
// attempts with a key alone: a keyless-only run has Tested false, its NotTestedReason, and
// Keyless filled, since keyless runs reach a first call at most and never pass.
type SummaryUse struct {
	SummaryExperience
	// Keyless are the keyless task runs; nil when none was planned or made.
	Keyless *SummaryKeyless `json:"keyless,omitempty"`
	// Steps are use's steps (sign up, connect, the work), each its stage's line from Stages.
	Steps []SummaryStep `json:"steps,omitempty"`
	// ReadyUpToAuth are the keyless use attempts' readiness up to auth (SummarizeReady), apart
	// from every state and count above, mixed keyed and keyless runs included; nil when no
	// keyless task needed the key. Never a pass.
	ReadyUpToAuth *SummaryReadyUpToAuth `json:"ready_up_to_auth,omitempty"`
}

// The steps of use (SummaryStep.Step), in order.
const (
	StepSignUp  = "sign_up"
	StepConnect = "connect"
	StepWork    = "work"
)

// SummaryStep is one of use's steps and its stage's line.
type SummaryStep struct {
	Step string `json:"step"` // step ID ("sign_up", "connect" or "work")
	Line string `json:"line"` // summary line from the matching stage
}

// stepStages are use's steps by the check stage whose line each takes (checkcatalog's
// StageSignUp, StageConnect and StageRun; runfiles doesn't import it).
var stepStages = []struct{ step, stage string }{{StepSignUp, "Sign up"}, {StepConnect, "Connect"}, {StepWork, "Run"}}

// ByStageOf are a summary's pillars by the three stages: find takes Discovery's probe (its reason
// Readiness's) and Preference's named count, of its classified answers; pick the rest of
// Preference; use Experience, with Discovery's keyless runs and its steps' lines from Stages. Nil
// when s has no pillars. It reads a version 2 summary as version 3 has it; a summary with its own
// ByStage (version 3) is that. The result shares the summary's slices, maps and pointers: copy
// them before changing either.
func ByStageOf(s *Summary) *SummaryByStage {
	if s != nil && s.ByStage != nil {
		return s.ByStage
	}
	if s == nil || s.Pillars == nil {
		return nil
	}
	p := s.Pillars
	d, pr := p.Discovery, p.Preference
	f := SummaryFind{Tested: d.Probe.Tested, Probe: d.Probe}
	if pr.Named != nil {
		f.Named = &SummaryNamed{Named: *pr.Named, Of: pr.Classified}
	}
	if !f.Tested {
		f.NotTestedReason = s.Readiness.NotTestedReason
	}
	pk := SummaryPick{Tested: pr.Tested, Runs: pr.Runs, Classified: pr.Classified, Unclassified: pr.Unclassified,
		Answered: pr.Answered, Picked: pr.Picked, Share: pr.Share, HeadToHead: pr.HeadToHead, NotTestedReason: pr.NotTestedReason}
	u := SummaryUse{SummaryExperience: p.Experience, Keyless: d.Keyless}
	for _, ss := range stepStages {
		for _, st := range s.Stages {
			if st.Stage == ss.stage {
				u.Steps = append(u.Steps, SummaryStep{Step: ss.step, Line: st.Line})
			}
		}
	}
	return &SummaryByStage{Find: f, Pick: pk, Use: u}
}

// SummaryHeadToHead is one head-to-head: the product picked in Picked of Classified answers,
// against the other candidates, the order of their naming balanced or not.
type SummaryHeadToHead struct {
	ID         string   `json:"id"`                  // head-to-head question ID
	Against    []string `json:"against"`             // other candidate names compared against the product
	Picked     int      `json:"picked"`              // classified answers that picked the product
	Classified int      `json:"classified"`          // total classified answers
	Runs       int      `json:"runs"`                // total runs made
	Share      *float64 `json:"share"`               // Picked / Classified; null when none was classified
	Balanced   bool     `json:"balanced"`            // true when every candidate was named first equally often among classified answers within each harness, model and mode
	Harnesses  []string `json:"harnesses,omitempty"` // with a classified answer
}

// SummaryExperience is the task and case attempts with a key (or a config suite's cases):
// each planned attempt passed, failed, void, not graded or not run, and the passes by basis.
// Rates are over the graded attempts (passed and failed).
type SummaryExperience struct {
	Tested    bool `json:"tested"`    // true when keyed or accountless attempts were planned (even if all are not_run)
	Planned   int  `json:"planned"`   // planned attempts
	Attempted int  `json:"attempted"` // attempts made (Planned - NotRun)
	Graded    int  `json:"graded"`    // graded attempts (Passed + Failed)
	Passed    int  `json:"passed"`    // attempts that passed
	// PassedByBasis counts every pass by its basis: fact, judge_dependent, judge_only, and
	// legacy or unknown when there are any. The keys always add up to Passed.
	PassedByBasis      map[string]int `json:"passed_by_basis"`
	JudgeOnlySameModel int            `json:"judge_only_same_model"`       // judge-only passes whose judge ran on the agent's own model
	JudgeCalibrated    int            `json:"judge_calibrated"`            // judged passes whose deciding judge was calibrated against person labels
	Failed             int            `json:"failed"`                      // attempts that failed
	Void               int            `json:"void"`                        // attempts voided by environment or harness faults
	NotGraded          int            `json:"not_graded"`                  // attempts made that couldn't be graded
	NotRun             int            `json:"not_run"`                     // planned attempts never started
	Unreached          int            `json:"unreached"`                   // failed or not-graded attempts that never carried the key to the API
	PassRate           *float64       `json:"pass_rate"`                   // Passed / Graded
	FactPassRate       *float64       `json:"fact_pass_rate"`              // fact passes / Graded
	FailRate           *float64       `json:"fail_rate"`                   // Failed / Graded
	NotTestedReason    string         `json:"not_tested_reason,omitempty"` // why experience wasn't tested, when Tested is false
}

// ExperienceOf is the Experience pillar of a Succeeded block: its counts, and its passes by
// basis, for runs with or without a report.json (a config suite's, through SummarizeAttempts).
func ExperienceOf(su SummarySucceeded) SummaryExperience {
	if !su.Tested {
		// Untested (keyless attempts only, or none): no counts, so a keyless run is never
		// counted again here beside Discovery's.
		e := SummaryExperience{NotTestedReason: su.NotTestedReason, PassedByBasis: map[string]int{}}
		for _, b := range PassBases[:3] {
			e.PassedByBasis[b] = 0
		}
		return e
	}
	e := SummaryExperience{Tested: su.Tested, Planned: su.Of, Passed: su.Passed, Failed: su.Failed, Void: su.Void,
		NotGraded: su.NotGraded, NotRun: su.NotRun, JudgeOnlySameModel: su.JudgeOnlySameModel,
		JudgeCalibrated: su.JudgeCalibrated, NotTestedReason: su.NotTestedReason, PassedByBasis: map[string]int{}}
	e.Attempted = e.Planned - e.NotRun
	e.Graded = e.Passed + e.Failed
	for _, h := range su.ByHarness {
		e.Unreached += h.Unreached
	}
	for _, b := range PassBases[:3] {
		e.PassedByBasis[b] = su.PassBasis[b]
	}
	for _, b := range PassBases[3:] {
		if n := su.PassBasis[b]; n > 0 {
			e.PassedByBasis[b] = n
		}
	}
	e.PassRate = rate(e.Passed, e.Graded)
	e.FactPassRate = rate(su.PassBasis[PassFact], e.Graded)
	e.FailRate = rate(e.Failed, e.Graded)
	return e
}

// rate is k / n, nil when n is 0.
func rate(k, n int) *float64 {
	if n == 0 {
		return nil
	}
	x := float64(k) / float64(n)
	return &x
}

// JudgeLabels is a judge that proved passes against the person's labels (JudgeCalibration
// without its criteria and the runs it disagreed on).
type JudgeLabels struct {
	Task string `json:"task"` // the task's ID
	// Criteria are what the judge was asked; "" for passes no single judge proved (two judges, a
	// judged arm), which no one judge's labels check.
	Criteria   string `json:"criteria,omitempty"`
	Model      string `json:"model,omitempty"` // judge model name
	Labeled    int    `json:"labeled"`         // labeled runs the judge graded
	Agreed     int    `json:"agreed"`          // labeled runs where the judge matched the person's label
	PassLabels int    `json:"pass_labels"`     // number of "pass" person labels
	FailLabels int    `json:"fail_labels"`     // number of "fail" person labels
}

// SummarySucceeded is how many planned attempts did the task: Passed of Of planned (keyless
// attempts left out when other modes ran), each planned attempt in exactly one of passed,
// failed, not graded, void and not run.
type SummarySucceeded struct {
	Tested bool `json:"tested"` // true when keyed or accountless attempts were planned (even if all are not_run)
	// Verified: there are passes, and every one was proved by verified evidence
	// (BasisVerified or BasisVendorResponse).
	Verified  bool     `json:"verified"`
	Basis     string   `json:"basis"`      // weakest proof basis among passes, or why there is no pass (Basis* constants)
	Passed    int      `json:"passed"`     // planned attempts that passed
	Of        int      `json:"of"`         // planned
	Rate      *float64 `json:"rate"`       // Passed / Of; null when no attempt was graded
	Failed    int      `json:"failed"`     // planned attempts that failed
	NotGraded int      `json:"not_graded"` // planned attempts that couldn't be graded
	Void      int      `json:"void"`       // planned attempts voided by environment or harness faults
	NotRun    int      `json:"not_run"`    // planned attempts never started
	// Proof counts the passes by what proved them (the Basis* values of passes).
	Proof map[string]int `json:"proof,omitempty"`
	// PassBasis counts the passes by what decided them (the Pass* values): a fact alone, a fact
	// and a judge, a judge alone, or a basis sax can't place (legacy, unknown). Never blended
	// with Proof, which keeps its meaning.
	PassBasis map[string]int `json:"pass_basis,omitempty"`
	// JudgeOnlySameModel counts the judge-only passes whose judge ran on the agent's own model
	// (each sample in a fresh conversation).
	JudgeOnlySameModel int `json:"judge_only_same_model,omitempty"`
	// JudgeCalibrated counts the judge-only and judge-dependent passes whose deciding judge the
	// person's labels calibrated.
	JudgeCalibrated int `json:"judge_calibrated,omitempty"`
	// UncalibratedJudges are the judges that proved passes without being calibrated, each with
	// its labels: how many it agreed with of how many, pass and fail (none, Labeled 0, when no run
	// it graded has a person's label, or no single judge proved the pass). The summary's words
	// say "agreed with N of M person labels" until a judge has MinCalibrationLabels of each.
	UncalibratedJudges []JudgeLabels `json:"uncalibrated_judges,omitempty"`
	// ProcessBasis counts the passes whose deciding checks read the agent's processes (the
	// deliverable's runs, a processes selector) by where they read them: "observed" (a complete
	// process trace) or "inferred" (the harness's shell text). Passes that read none aren't counted.
	ProcessBasis map[string]int  `json:"process_basis,omitempty"`
	ByHarness    []SucceededCell `json:"by_harness,omitempty"` // attempt counts grouped by harness and mode
	// ByTask are the same counts per task, harness and mode.
	ByTask           []SucceededCell   `json:"by_task,omitempty"`
	CoverageWarnings []CoverageWarning `json:"coverage_warnings,omitempty"` // per-harness coverage warnings
	NotTestedReason  string            `json:"not_tested_reason,omitempty"` // why task execution wasn't tested, when Tested is false
}

// SucceededCell is one harness's (and mode's, and in ByTask task's) attempts. Passed, Failed,
// NotGraded, Void and NotRun add up to Planned. Complete and Incomplete split the attempts made
// by whether their record captured the run; Unreached counts failed or not-graded attempts that
// never carried the key to the API, and AskedForKey counts failed attempts where the agent asked
// for a key; VoidKinds counts the void attempts by their primary fault ("infra/provider"), Shown
// the attempts with each shown fault ("off-scope host").
type SucceededCell struct {
	Task        string         `json:"task,omitempty"`          // task ID (set in ByTask; empty in ByHarness)
	Harness     string         `json:"harness"`                 // the harness name
	Mode        string         `json:"mode"`                    // run mode (keyless, keyed or accountless)
	Planned     int            `json:"planned"`                 // planned attempts in this cell
	Passed      int            `json:"passed"`                  // attempts that passed
	Failed      int            `json:"failed"`                  // attempts that failed
	NotGraded   int            `json:"not_graded"`              // attempts that couldn't be graded
	Void        int            `json:"void"`                    // void attempts
	NotRun      int            `json:"not_run"`                 // planned attempts never started
	Complete    int            `json:"complete"`                // attempts made whose record captured the run
	Incomplete  int            `json:"incomplete"`              // attempts made that ended incomplete
	Unreached   int            `json:"unreached,omitempty"`     // failed or not-graded attempts that never carried the key to the API
	AskedForKey int            `json:"asked_for_key,omitempty"` // failed attempts where the agent asked for a key
	VoidKinds   map[string]int `json:"void_kinds,omitempty"`    // void attempt counts by primary fault kind
	Shown       map[string]int `json:"shown,omitempty"`         // attempt counts by shown fault label
}

// The kinds of coverage warning (CoverageWarning.Kind).
const (
	CoverageNoGraded    = "no_graded_attempts" // a planned harness with no attempt passed or failed
	CoverageMostlyVoid  = "mostly_void"        // half or more of its planned attempts void or not run
	CoverageUnreached   = "unreached"          // some of its attempts never reached the API
	CoveragePlanUnknown = "plan_unknown"       // more attempts were made than planned: planned is what was made
)

// CoverageWarning is a harness's (and mode's) coverage problem, and a line saying it.
type CoverageWarning struct {
	Harness string `json:"harness"` // the harness name
	Mode    string `json:"mode"`    // run mode
	Kind    string `json:"kind"`    // warning kind (Coverage* constants)
	Text    string `json:"text"`    // human-readable warning line
}

// SummaryReadiness is the static probe's hard checks of the product's site, docs, API and MCP
// server (never agent runs): Of configured hard checks, how many passed, failed, were
// inconclusive, cut by the probe's deadline, or not tested. Blockers and Hygiene name the failed
// ones (catalog IDs); together they are Failed.
type SummaryReadiness struct {
	Tested          bool     `json:"tested"`                      // true when the static probe ran, got answers, and got a pass, fail or inconclusive result on at least one hard check
	Of              int      `json:"of"`                          // configured hard checks (passed + failed + inconclusive + timed_out + not_tested)
	Passed          int      `json:"passed"`                      // hard checks that passed
	Failed          int      `json:"failed"`                      // hard checks that failed (Blockers + Hygiene)
	Inconclusive    int      `json:"inconclusive"`                // hard checks with inconclusive results
	TimedOut        int      `json:"timed_out"`                   // hard checks cut short by the probe deadline
	NotTested       int      `json:"not_tested"`                  // hard checks that couldn't be tested
	Blockers        []string `json:"blockers,omitempty"`          // catalog IDs of failed blocker checks
	Hygiene         []string `json:"hygiene,omitempty"`           // catalog IDs of failed hygiene checks
	NotTestedReason string   `json:"not_tested_reason,omitempty"` // why readiness wasn't tested, when Tested is false
}

// SummaryStage is one stage's line.
type SummaryStage struct {
	Stage string `json:"stage"` // stage name (Find, Choose, Sign up, Connect, Run)
	Line  string `json:"line"`  // one-line summary for the stage
}

// The evidence of an issue (SummaryIssue.Evidence), in rank order.
const (
	EvidenceAgentsHit    = "agents_hit"    // agents hit it in 2+ runs of a harness, or 2+ cells
	EvidenceProbeBlocker = "probe_blocker" // the probe found a hard blocker
	EvidenceInconclusive = "inconclusive"  // seen once, or the evidence can't settle it
	EvidenceProbeHygiene = "probe_hygiene" // the probe found a minor problem (error format, 404s)
)

// SummaryIssue is one of the product's problems: its check (ID and name), its evidence, why it
// matters, which harnesses it affected (k of n runs that showed it), the worst row's text (one
// line, clipped) and the check that likely causes it, by name.
type SummaryIssue struct {
	Check        string `json:"check"`                  // catalog check ID
	Name         string `json:"name"`                   // catalog check name
	Evidence     string `json:"evidence"`               // evidence rank (Evidence* constants)
	WhyItMatters string `json:"why_it_matters"`         // impact statement for this check
	Affected     string `json:"affected,omitempty"`     // harnesses affected (k of n runs that showed it)
	Detail       string `json:"detail,omitempty"`       // worst finding row's text (one line, clipped)
	LikelyCause  string `json:"likely_cause,omitempty"` // name of the check that likely causes this one
}
