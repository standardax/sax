package runfiles

import (
	"encoding/json"

	"github.com/standardax/sax/internal/verdict"
)

// report.json: sax-check's report, as it writes it (package results names these types).

// Report is sax-check's output.
type Report struct {
	// SchemaVersion is the version of report.json (results.SchemaVersion), always this sax's when
	// written; absent in reports from before it was versioned.
	SchemaVersion int    `json:"schema_version,omitempty"`
	Product       string `json:"product"`
	Mode          string `json:"mode"` // keyless, keyed or static
	// Ran is what ran, in order: "probe", "<mode> tasks" for each task mode with runs (keyless,
	// keyed, accountless), "pick"; the title lists it. Nil in reports from before it.
	Ran []string `json:"ran,omitempty"`
	// StepsNotRun are the check's steps it didn't run ("keyed codex", "pick"), each with why (a cap
	// reached, or the stop before it): one for each "<step> not run" line the check printed. Nil
	// when every step ran, and in reports from before it.
	StepsNotRun []StepNotRun `json:"steps_not_run,omitempty"`
	Date        string       `json:"date"`
	RunDir      string       `json:"run_dir"`
	// Summary is the headline: Picked, Succeeded and Readiness apart, the issues ranked, what
	// the run didn't measure and a fixed brief (summary.go). Nil in reports from before it.
	Summary  *Summary `json:"summary,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Gate     []Gate   `json:"env_precheck,omitempty"`
	// Preflight is the keyed preflight's outcome (preflight.json): nil when none ran, and in
	// reports from before it.
	Preflight *Preflight `json:"preflight,omitempty"`
	// Selection is the harnesses an agent run chose, and the default harnesses it skipped and
	// why; nil for -static-only and reports from before it.
	Selection *HarnessSelection `json:"harness_selection,omitempty"`
	Runs      []RunCount        `json:"runs,omitempty"`
	// Outcomes are each complete keyed and accountless task run's verdict and what decided it:
	// the task's outcome check, or HTTP statuses where it has none. Nil in reports from before it
	// and in keyless ones.
	Outcomes []RunOutcome `json:"outcomes,omitempty"`
	// Calibration is each task's judged outcome check against the person's labels in the run
	// folder's labels.json (JudgeCalibration). Nil with no judged outcome check that decided a run.
	Calibration []JudgeCalibration `json:"calibration,omitempty"`
	// PickRuns counts the pick study's runs (agent runs and memory calls), PickIncomplete those
	// with no answer to classify: apart from Runs, which are task runs.
	PickRuns       int `json:"pick_runs,omitempty"`
	PickIncomplete int `json:"pick_incomplete,omitempty"`
	// PickUnclassified counts the agent pick runs (the memory baseline left out) with no
	// classified answer: incomplete, or the classifier didn't answer.
	PickUnclassified int `json:"pick_unclassified,omitempty"`
	// PickAnswered counts the agent pick runs of the open prompts (the memory baseline left out)
	// whose agent gave an answer, classified or not; nil in reports from before it.
	PickAnswered *int `json:"pick_answered,omitempty"`
	// PickSkipped counts the open prompts' pick runs left out because they were classified for
	// another product than the config's now (Classification.Product), or asked other words than
	// the config's prompt of their ID now, or a prompt it no longer has: never counted as the
	// product's.
	PickSkipped int `json:"pick_skipped,omitempty"`
	// HeadToHeads are the pick study's head-to-heads, apart from its open prompts (whose counts
	// leave them out).
	HeadToHeads []HeadToHeadResult `json:"head_to_heads,omitempty"`
	// PickCoverage is each planned pick column's planned, made and classified agent runs, of the
	// open prompts and of each head-to-head (PickCoverageOf, from the pick study's pick.json's plan
	// and the classifications this report admitted); nil when the pick study left no plan (it
	// didn't run, or ran before plans were recorded).
	PickCoverage []PickCoverage `json:"pick_coverage,omitempty"`
	// PickPromptChecks are the neutrality checks run on the pick prompts before the pick study ran,
	// and the wording they share with the vendor's site; nil when it didn't run, or in reports from
	// before it.
	PickPromptChecks *PickPromptChecks `json:"pick_prompt_checks,omitempty"`
	// Inventory is the site inventory's facts and its pages' counts: only for an inventory crawled
	// for vendor.json's scope now; nil otherwise and in reports from before it.
	Inventory *InventoryBlock `json:"inventory,omitempty"`
	Probe     int             `json:"probe_requests"` // the requests the probe sent
	// ProbeNotSent are the probe's requests its envelope refused to send (robots.txt, the cap).
	ProbeNotSent int `json:"probe_not_sent,omitempty"`
	// ProbeUnanswered are the requests sent that got neither a status nor a redirect (a network
	// error, the deadline).
	ProbeUnanswered int `json:"probe_unanswered,omitempty"`
	// ProbeUnreached says why, when every request the probe sent went unanswered: "behind_proxy"
	// (it connected directly while a proxy variable was set, as in another sandbox),
	// "no_network", or "no_answer". Empty otherwise and in reports from before it.
	ProbeUnreached string        `json:"probe_unreached,omitempty"`
	Stages         []Stage       `json:"stages"`
	Peers          []PeerSummary `json:"peers,omitempty"`
	Spend          ReportSpend   `json:"spend"`
	// Checks are every catalog check's result, in the catalog's order (results.go). Stages keeps
	// the rows as before, for readers of older reports.
	Checks []CheckResult `json:"checks,omitempty"`
	// Harnesses are the task runs' columns: each harness (and mode, with several), its model,
	// its runs and what its agents spent.
	Harnesses []HarnessInfo `json:"harnesses,omitempty"`
	// UnregisteredSecrets are the secret-looking values the vendor's API sent that no registered format or not_secrets
	// entry covers, as the runs' records list them: one per distinct entry, never a byte of the value. Nil for none
	// and in reports from before it.
	UnregisteredSecrets []UnregisteredSecret `json:"unregistered_secrets,omitempty"`
	// SaxRev is the revision of the sax-check that wrote the report (saxrev.Rev); empty in
	// reports from before it.
	SaxRev string `json:"sax_rev,omitempty"`
}

// MarshalJSON writes no stages as [], never null (decoding takes either).
func (r Report) MarshalJSON() ([]byte, error) {
	type plain Report
	r.SchemaVersion = verdict.SchemaVersion
	if r.Stages == nil {
		r.Stages = []Stage{}
	}
	return json.Marshal(plain(r))
}

// PickPromptChecks are which neutrality checks ran on the pick prompts before the pick study ran
// ("characters" and "names", which the prompts passed, as they refuse otherwise; "echo", which
// compared them with the inventory and refuses nothing), the prompts they were run on, the inventory
// the echo check read, and the wording each prompt shares with it.
type PickPromptChecks struct {
	Checks  []string        `json:"checks"`
	Prompts []CheckedPrompt `json:"prompts"`
	// InventoryContentHash is the inventory's content_hash (its scope); PagesCompared how many of
	// its pages the echo check read (home, case study, solution, comparison and pricing pages);
	// InventoryStopped why its crawl ended.
	InventoryContentHash string `json:"inventory_content_hash,omitempty"`
	PagesCompared        int    `json:"pages_compared,omitempty"`
	InventoryStopped     string `json:"inventory_stopped,omitempty"`
	// EchoSkipped says why the echo check didn't run, when it didn't.
	EchoSkipped string `json:"echo_skipped,omitempty"`
	// Shared is, for each prompt that shares a run of words with a compared page, the run and the
	// page: a fact, not a failure.
	Shared []SharedWording `json:"shared_wording,omitempty"`
}

// SharedWording is a run of words a pick prompt shares with the title or excerpt of a page of the
// vendor's site: the prompt's ID, the run (the prompt's own words, lower-cased, letters and digits
// only, at most 120 bytes) and the page's URL (untrusted, at most 200 bytes).
type SharedWording struct {
	Prompt string `json:"prompt"`
	Run    string `json:"run"`
	URL    string `json:"url"`
}

// InventoryBlock is report.json's inventory: the inventory's facts, its pages by kind, its surface
// pages and suggestible kinds with the runs that opened them. URLs and counts only; the URLs are
// the vendor's site's, untrusted.
type InventoryBlock struct {
	CrawledAt   string                   `json:"crawled_at"`
	Crawler     string                   `json:"crawler"`
	Stopped     string                   `json:"stopped"`
	ContentHash string                   `json:"content_hash"`
	Pages       int                      `json:"pages"`
	ByKind      map[string]int           `json:"by_kind"`
	Surfaces    map[string][]SurfacePage `json:"surfaces"`
	Content     []ContentKind            `json:"content"`
}

// SurfacePage is a page that documents a surface, and the task runs that opened it.
type SurfacePage struct {
	URL            string `json:"url"`
	TaskRunsOpened int    `json:"task_runs_opened"`
	TaskRuns       int    `json:"task_runs"`
}

// ContentKind is one kind of page a report may suggest: its pages (at most 10) and the task and
// pick runs that opened any page of the kind.
type ContentKind struct {
	Kind           string   `json:"kind"`
	URLs           []string `json:"urls"`
	TaskRunsOpened int      `json:"task_runs_opened"`
	TaskRuns       int      `json:"task_runs"`
	PickRunsOpened int      `json:"pick_runs_opened"`
	PickRuns       int      `json:"pick_runs"`
}

// CheckedPrompt is a prompt the checks ran on (and the refusing ones passed): its ID and its text's SHA-256 (trailing white space
// trimmed), so the report describes only runs that sent that text.
type CheckedPrompt struct {
	ID     string `json:"id"`
	SHA256 string `json:"text_sha256"`
}

// Stage is one stage's findings, and its line.
type Stage struct {
	Name     string    `json:"name"`
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

// MarshalJSON writes no findings as [], never null (decoding takes either).
func (s Stage) MarshalJSON() ([]byte, error) {
	type plain Stage
	if s.Findings == nil {
		s.Findings = []Finding{}
	}
	return json.Marshal(plain(s))
}

// Finding is one row of the report.
type Finding struct {
	Stage    string   `json:"stage"`
	Check    string   `json:"check"`
	Status   string   `json:"status"`
	Text     string   `json:"text"`
	Counts   []Count  `json:"counts,omitempty"` // per harness: runs that showed it, of runs
	Evidence []string `json:"evidence,omitempty"`
	// Source is where the row's evidence came from (checkcatalog's SourceProbe, SourceAgents,
	// SourcePick or SourceGate), set by the step that made it: one check can have two.
	Source string `json:"source,omitempty"`
	// Refs are the outside standards' requirements the check answers, from the catalog
	// (docs/check/standards.md).
	Refs []CheckRef `json:"refs,omitempty"`
	// Pick is a pick-share row's cell: what its classified answers picked, recommended and
	// compared.
	Pick *PickFacts `json:"pick,omitempty"`
}

// Count is k of n runs of one harness.
type Count struct {
	Harness string `json:"harness"`
	// Mode is the runs' mode (keyless, keyed, accountless) when the report holds runs of more
	// than one: each mode's runs are counted apart, never one mode's against another's.
	Mode string `json:"mode,omitempty"`
	K    int    `json:"k"`
	N    int    `json:"n"`
}

// PickFacts are one pick study cell's counts (a pick-share row): its prompt, harness, mode and
// the harness's own web search ("on" for plain on a harness that can't turn it off), its
// classified answers, and of them how many picked each product ("none" for no pick), recommended
// it (the pick and a stack's other parts) and compared it without recommending it, most first.
type PickFacts struct {
	Prompt  string `json:"prompt"`
	Harness string `json:"harness"`
	// RunnerModel is the model of the harness and model pair (vendor.json's pick.runners) the
	// cell's runs were made for, "" for a harness alone.
	RunnerModel string      `json:"runner_model,omitempty"`
	Mode        string      `json:"mode"`
	WebSearch   string      `json:"web_search,omitempty"`
	Classified  int         `json:"classified"`
	Picked      []PickCount `json:"picked"`
	// Named is the classified answers whose own answer named the product (recommended or
	// compared; never a name only the follow-up gave): context beside Picked, never a pass. Nil
	// when an answer with a follow-up was classified before follow-up names were marked.
	Named       *int        `json:"named,omitempty"`
	Recommended []PickCount `json:"recommended,omitempty"`
	Compared    []PickCount `json:"compared,omitempty"`
	// Searched is the runs that made a web search, of the runs with a record (the memory
	// baseline's aside); nil unless the cell had web search or some run searched.
	Searched *PickRatio `json:"searched,omitempty"`
	// InSearch is the runs whose web search results showed the product (a result URL on its
	// domains, or a result title naming it), of the runs that searched; nil when none did.
	InSearch *PickRatio `json:"in_search,omitempty"`
	// SiteFetched is the runs that opened a page on the product's domains, of the runs with a
	// record; nil when none had one.
	SiteFetched *PickRatio `json:"site_fetched,omitempty"`
	// TopDomains are the sites the runs fetched or linked to most (at most five): for each, the
	// runs that did.
	TopDomains []PickCount `json:"top_domains,omitempty"`
	// OwnCited is the runs that fetched or linked one of the product's own sites, of the
	// classified runs; nil when its domains aren't known or no run cited any site.
	OwnCited *PickRatio `json:"own_cited,omitempty"`
	// Rejections are up to two sentences from answers that name the product and don't pick it,
	// saying what it lacks: the answers' own words, redacted.
	Rejections []Rejection `json:"rejections,omitempty"`
	// Hedged is the picks the answers called tentative, of the classified runs with a pick whose
	// classification records a firmness; nil when none does (runs from before it).
	Hedged *PickRatio `json:"hedged,omitempty"`
	// Conditional is the picks the answers attached conditions to, of the same runs as Hedged;
	// nil when none records a firmness.
	Conditional *PickRatio `json:"conditional,omitempty"`
}

// HeadToHeadResult is one head-to-head's answers: of its runs, the classified ones, how many
// picked the product, every pick (AnswerPick's, most first), and how often each candidate was
// named first. Balanced: each was first equally often.
type HeadToHeadResult struct {
	ID         string      `json:"id"`
	Candidates []string    `json:"candidates"`
	Product    string      `json:"product"`
	Runs       int         `json:"runs"`
	Classified int         `json:"classified"`
	Picked     int         `json:"picked"`
	Picks      []PickCount `json:"picks,omitempty"`
	First      []PickCount `json:"first,omitempty"`
	Balanced   bool        `json:"balanced"`
	// Harnesses are the harnesses (and harness and model pairs) with a classified answer, sorted.
	Harnesses []string `json:"harnesses,omitempty"`
	// Skipped are the answers not asked the config's question now (a report rebuilt after the
	// head-to-head changed): other candidates, another use case, wording that isn't sax's (an
	// answer whose question can't be checked), or classified for another product. Left out of
	// every count.
	Skipped int `json:"skipped,omitempty"`
}

// PickRatio is k of n runs.
type PickRatio struct {
	K int `json:"k"`
	N int `json:"n"`
}

// Rejection is one sentence of a pick run's answer (or its follow-up reply, Source "followup"),
// with the run's folder.
type Rejection struct {
	Dir    string `json:"dir"`
	Source string `json:"source"`
	Quote  string `json:"quote"`
}

// PickCount is how many of a cell's classified answers picked, recommended or compared a product.
type PickCount struct {
	Name string `json:"name"`
	K    int    `json:"k"`
	// Kind is a pick's kind, in a pick-share row's picked list: product, sibling, peer, outside or
	// none. What counts as the product is read by it, never by the name; absent in reports from
	// before it, and in other lists.
	Kind string `json:"kind,omitempty"`
}

// RunCount is how many runs of a task (or the pick study) each harness made.
type RunCount struct {
	Task       string `json:"task"`
	Harness    string `json:"harness"`
	Runs       int    `json:"runs"`
	Incomplete int    `json:"incomplete,omitempty"`
}

// RunOutcome is one task run's verdict and what decided it. Verdict is "passed" or "failed" for
// a graded run (its settled state pass or fail), else its state: "void", "not_graded" or
// "no_verdict" (OutcomeVerdictOf); only a graded run's outcome counts or calibrates.
// Outcome is the task's outcome check's own result: "passed", "failed", "not_tested" (none of its
// deciding checks applied to the run) or "not_configured" (the task has none, or another check
// was chosen to decide). DecidedBy is what the deciding check read: "program_output" (what the
// delivered program printed or wrote), "response", "reply" or "other" for an outcome check (the
// strongest its applied checks read; "judge" for a judge of the deliverable's last run), "status"
// when HTTP statuses decided; "" when the outcome wasn't tested. OutcomeChecked is true only when
// the outcome decided on the program's output, or on a calibrated judge.
// Reason names the outcome's failing check, or why it wasn't tested.
type RunOutcome struct {
	Dir            string `json:"dir"`
	Task           string `json:"task"`
	Harness        string `json:"harness"`
	Mode           string `json:"mode"`
	Verdict        string `json:"verdict"`
	Outcome        string `json:"outcome"`
	DecidedBy      string `json:"decided_by,omitempty"`
	OutcomeChecked bool   `json:"outcome_checked"`
	Reason         string `json:"reason,omitempty"`
	// Judge is the judged outcome check's answer on the deliverable's last run, when one decided.
	Judge *OutcomeJudge `json:"judge,omitempty"`
	// Label is the person's label for the run (labels.json: "pass" or "fail"), "" for none.
	Label string `json:"label,omitempty"`
	// Calibrated: its judge agreed with every person's label of its task's runs, at least
	// MinCalibrationLabels pass and as many fail (JudgeCalibration).
	Calibrated bool `json:"calibrated,omitempty"`
	// Class is whose a failed outcome is when it's the test's, not the product's or the agent's
	// (docs/run/failures.md): "infrastructure" for a run whose clients rejected sax's proxy
	// certificate and never reached the API (cert-rejected). task-outcome never counts such a run
	// as the agents' failure. "" otherwise.
	Class string `json:"class,omitempty"`
}

// OutcomeJudge is a judged outcome check's answer in one run: its criteria, the judge's model and
// whether it passed (false when the deliverable never ran: Graded false).
type OutcomeJudge struct {
	Criteria string `json:"criteria"`
	Model    string `json:"model,omitempty"`
	Pass     bool   `json:"pass"`
	Graded   bool   `json:"graded"`
}

// JudgeCalibration is a task's judged outcome check (its criteria and model) against the person's
// labels of its runs: Labeled runs the judge graded, Agreed those where it answered as the label,
// PassLabels and FailLabels how many of each, Disagreements the runs (their dirs) it got wrong.
// Calibrated when it agreed on every one, with at least MinCalibrationLabels pass and as many fail
// labels.
type JudgeCalibration struct {
	Task          string   `json:"task"`
	Criteria      string   `json:"criteria"`
	Model         string   `json:"model,omitempty"`
	Labeled       int      `json:"labeled"`
	Agreed        int      `json:"agreed"`
	PassLabels    int      `json:"pass_labels"`
	FailLabels    int      `json:"fail_labels"`
	Disagreements []string `json:"disagreements,omitempty"`
	Calibrated    bool     `json:"calibrated"`
}

// PeerSummary is a peer's static probe, as facts.
type PeerSummary struct {
	Name    string     `json:"name"`
	Skipped string     `json:"skipped,omitempty"`
	Results []PeerFact `json:"results,omitempty"`
}

// PeerFact is one probe result on a peer. (Before, its keys were Check, Status and Summary: Go's
// decoding matches them to these, so an older report.json still reads.)
type PeerFact struct {
	Check   string `json:"check"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

// ReportSpend is what the check cost, in the run files' names: cost_usd is the agents' and the judge's
// (the classifier's), as in record.json.
type ReportSpend struct {
	Cost   float64 `json:"cost_usd"`
	Agents float64 `json:"agent_usd"`
	Judge  float64 `json:"judge_usd"`
	Vendor float64 `json:"vendor_usd"`
	// Tasks and Pick split Cost between the task runs and the pick study's runs (each its agents'
	// and judge's or classifier's).
	Tasks float64 `json:"tasks_usd,omitempty"`
	Pick  float64 `json:"pick_usd,omitempty"`
}

// Gate is one item of env-precheck: the gate that runs before any agent run and blocks the runs
// it would spoil (a broken sandbox makes "Not settled" noise at the vendor's expense).
type Gate struct {
	Name   string `json:"name"`
	Status string `json:"status"` // pass, fail (blocks agent runs), warn
	Detail string `json:"detail"`
}

// HarnessSelection is which harnesses a sax-check run chose, and why: saved in report.json and named in
// the estimate and the report's header.
type HarnessSelection struct {
	// Source is "-harness" (the flag chose them) or "default" (each default harness whose key is
	// set, or that -harness-key-env or -model names).
	Source    string           `json:"source"`
	Harnesses []string         `json:"harnesses"`
	Skipped   []SkippedHarness `json:"skipped,omitempty"`
}

// SkippedHarness is a default harness left out because its key isn't set.
type SkippedHarness struct {
	Harness string `json:"harness"`
	Why     string `json:"why"` // "GEMINI_API_KEY isn't set": a variable's name, never a value
}

// CheckResult is one catalog check's result.
type CheckResult struct {
	Check  string `json:"check"` // the catalog's ID
	Name   string `json:"name"`  // the catalog's name
	Stage  string `json:"stage"`
	Source string `json:"source"` // probe, agents, pick, gate, or probe+agents
	Result string `json:"result"` // pass, fail, inconclusive, info, not_tested, not_configured, not_run
	// Reason is why the check wasn't tested, configured or run.
	Reason string `json:"reason,omitempty"`
	// Counts are per harness (and mode, when the report holds several): for a pass, fail or
	// inconclusive result, the runs that passed; for info, the runs that showed the fact. Never
	// the runs that showed a problem, as a Finding's Counts are.
	Counts []PassCount `json:"counts,omitempty"`
	// Detail is the worst finding's text (for a pass, its caveats and facts), one line.
	Detail string `json:"detail,omitempty"`
	// Cause is another check whose evidence exactly explains this one's: default-client-ua for
	// auth-error-clarity, when agents got the answer the probe got for their client's user agent.
	Cause string `json:"likely_cause,omitempty"`
	// Findings are the check's rows: indexes into the stages' findings, read in order.
	Findings []int `json:"findings,omitempty"`
	// Standard marks a published-standards check (docs/check/standards.md): info, not tested or
	// not configured,
	// never counted in the summary, shown folded. Observed is what it found: found, not_found
	// or invalid (the probe's own state, never read from text); empty otherwise.
	Standard bool   `json:"standard,omitempty"`
	Observed string `json:"observed,omitempty"`
}

// PassCount is one harness's (and mode's) count for a check's result: Passed of Of runs passed
// (pass, fail, inconclusive), or Seen of Of runs showed the fact (info). Exactly one of Passed
// and Seen is set.
type PassCount struct {
	Harness string `json:"harness"`
	Mode    string `json:"mode,omitempty"`
	Passed  *int   `json:"passed,omitempty"`
	Seen    *int   `json:"seen,omitempty"`
	Of      int    `json:"of"`
	// Unsure: in a failing check, none of this column's runs that didn't pass counts as a failure
	// (each is Not settled: the test's infrastructure, or seen once), so the column isn't failed.
	Unsure bool `json:"unsure,omitempty"`
}

// HarnessInfo is one harness's (and mode's) task runs: the column a check's counts go in.
type HarnessInfo struct {
	Harness string `json:"harness"`
	Mode    string `json:"mode,omitempty"`
	// Model is the model its runs used (several joined by ", ").
	Model      string  `json:"model,omitempty"`
	Runs       int     `json:"runs"`
	Incomplete int     `json:"incomplete,omitempty"`
	Agents     float64 `json:"agent_usd"`
}

// CheckRef is one outside standard's requirement a check answers.
type CheckRef struct {
	Standard string `json:"standard"`
	ID       string `json:"id"`
}

// UnregisteredSecret is one of report.json's unregistered_secrets: where the value was (a slot's kind, its normalized
// name, the response's host), its length and classes of character, how many runs' records list it, and the warning
// (rec.UnrecognizedSecret.Warning), which says how to clear it.
type UnregisteredSecret struct {
	Where   string `json:"where"`
	Name    string `json:"name"`
	Host    string `json:"host"`
	Length  int    `json:"length"`
	Classes string `json:"classes,omitempty"`
	Runs    int    `json:"runs"`
	Message string `json:"message"`
}

// StepNotRun is a step of the check it didn't run: its label (a mode and a harness, or "pick")
// and why.
type StepNotRun struct {
	Step   string `json:"step"`
	Reason string `json:"reason"`
}
