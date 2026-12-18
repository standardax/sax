package runfiles

// report.json's summary: the headline a person, a coding agent's skill or hosted reads first,
// computed by sax-check from the report's own results and each attempt's settled state (package
// summary), never by a model (docs/run/results.md, "The summary").

// SummaryVersion is the summary's shape version (Summary.Version): it goes up when a field
// changes meaning.
const SummaryVersion = 1

// Summary is report.json's summary: Picked, Succeeded and Readiness kept apart, never blended,
// with a line per stage, the issues ranked by their evidence, what the run didn't measure, and a
// fixed plain-text brief of all of it.
type Summary struct {
	Version   int              `json:"version"`
	Picked    SummaryPicked    `json:"picked"`
	Succeeded SummarySucceeded `json:"succeeded"`
	Readiness SummaryReadiness `json:"readiness"`
	Stages    []SummaryStage   `json:"stages"`
	Issues    []SummaryIssue   `json:"issues,omitempty"`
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
	Task    string `json:"task"`
	Harness string `json:"harness"`
	Mode    string `json:"mode"`
	N       int    `json:"n"`
}

// SummaryPicked is how often agents picked the product in the pick study: Picked of Of
// classified agent answers (the memory baseline left out), by harness, with the products picked
// instead and a few of the answers' reasons for not picking it.
type SummaryPicked struct {
	Tested bool     `json:"tested"`
	Picked int      `json:"picked"`
	Of     int      `json:"of"`
	Share  *float64 `json:"share"` // Picked / Of; null when Of is 0
	// ByHarness are each harness's picks, in harness order.
	ByHarness []PickedHarness `json:"by_harness,omitempty"`
	// TopCompetitors are the products picked instead, most first (at most 3; never "none").
	TopCompetitors []PickCount `json:"top_competitors,omitempty"`
	// Rejections are at most 3 of the answers' own sentences on why they didn't pick it,
	// redacted and one line, taken in turn from each harness.
	Rejections []SummaryRejection `json:"rejections,omitempty"`
	// Unclassified are the pick runs with no answer to classify (report.json's pick_incomplete).
	Unclassified    int    `json:"unclassified,omitempty"`
	NotTestedReason string `json:"not_tested_reason,omitempty"`
}

// PickedHarness is one harness's picks: Picked of Of classified answers.
type PickedHarness struct {
	Harness string `json:"harness"`
	Picked  int    `json:"picked"`
	Of      int    `json:"of"`
}

// SummaryRejection is one answer's sentence on why it didn't pick the product.
type SummaryRejection struct {
	Harness string `json:"harness"`
	Quote   string `json:"quote"`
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

// SummarySucceeded is how many planned attempts did the task: Passed of Of planned (keyless
// attempts left out when other modes ran), each planned attempt in exactly one of passed,
// failed, not graded, void and not run.
type SummarySucceeded struct {
	Tested bool `json:"tested"`
	// Verified: there are passes, and every one was proved by verified evidence
	// (BasisVerified or BasisVendorResponse).
	Verified  bool     `json:"verified"`
	Basis     string   `json:"basis"`
	Passed    int      `json:"passed"`
	Of        int      `json:"of"`   // planned
	Rate      *float64 `json:"rate"` // Passed / Of; null when no attempt was graded
	Failed    int      `json:"failed"`
	NotGraded int      `json:"not_graded"`
	Void      int      `json:"void"`
	NotRun    int      `json:"not_run"`
	// Proof counts the passes by what proved them (the Basis* values of passes).
	Proof map[string]int `json:"proof,omitempty"`
	// ProcessBasis counts the passes whose deciding checks read the agent's processes (the
	// deliverable's runs, a processes selector) by where they read them: "observed" (a complete
	// process trace) or "inferred" (the harness's shell text). Passes that read none aren't counted.
	ProcessBasis map[string]int  `json:"process_basis,omitempty"`
	ByHarness    []SucceededCell `json:"by_harness,omitempty"`
	// ByTask are the same counts per task, harness and mode.
	ByTask           []SucceededCell   `json:"by_task,omitempty"`
	CoverageWarnings []CoverageWarning `json:"coverage_warnings,omitempty"`
	NotTestedReason  string            `json:"not_tested_reason,omitempty"`
}

// SucceededCell is one harness's (and mode's, and in ByTask task's) attempts. Passed, Failed,
// NotGraded, Void and NotRun add up to Planned. Complete and Incomplete split the attempts made
// by whether their record captured the run; Unreached and AskedForKey are among the failed
// attempts; VoidKinds counts the void attempts by their primary fault ("infra/provider"), Shown
// the attempts with each shown fault ("off-scope host").
type SucceededCell struct {
	Task        string         `json:"task,omitempty"`
	Harness     string         `json:"harness"`
	Mode        string         `json:"mode"`
	Planned     int            `json:"planned"`
	Passed      int            `json:"passed"`
	Failed      int            `json:"failed"`
	NotGraded   int            `json:"not_graded"`
	Void        int            `json:"void"`
	NotRun      int            `json:"not_run"`
	Complete    int            `json:"complete"`
	Incomplete  int            `json:"incomplete"`
	Unreached   int            `json:"unreached,omitempty"`
	AskedForKey int            `json:"asked_for_key,omitempty"`
	VoidKinds   map[string]int `json:"void_kinds,omitempty"`
	Shown       map[string]int `json:"shown,omitempty"`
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
	Harness string `json:"harness"`
	Mode    string `json:"mode"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
}

// SummaryReadiness is the static probe's hard checks of the product's site, docs, API and MCP
// server (never agent runs): Of the ones it could test, how many passed, failed, were
// inconclusive or cut by the probe's deadline. Blockers and Hygiene name the failed ones
// (catalog IDs); together they are Failed.
type SummaryReadiness struct {
	Tested          bool     `json:"tested"`
	Of              int      `json:"of"`
	Passed          int      `json:"passed"`
	Failed          int      `json:"failed"`
	Inconclusive    int      `json:"inconclusive"`
	TimedOut        int      `json:"timed_out"`
	NotTested       int      `json:"not_tested"`
	Blockers        []string `json:"blockers,omitempty"`
	Hygiene         []string `json:"hygiene,omitempty"`
	NotTestedReason string   `json:"not_tested_reason,omitempty"`
}

// SummaryStage is one stage's line.
type SummaryStage struct {
	Stage string `json:"stage"`
	Line  string `json:"line"`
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
	Check        string `json:"check"`
	Name         string `json:"name"`
	Evidence     string `json:"evidence"`
	WhyItMatters string `json:"why_it_matters"`
	Affected     string `json:"affected,omitempty"`
	Detail       string `json:"detail,omitempty"`
	LikelyCause  string `json:"likely_cause,omitempty"`
}
