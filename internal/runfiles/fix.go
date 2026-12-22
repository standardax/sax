package runfiles

import "encoding/json"

// FixPage is one --pages overlay.
type FixPage struct {
	Prefix string `json:"prefix"` // the URL prefix the overlay serves
	Dir    string `json:"dir"`    // the folder it serves it from
}

// FixPageURL is one -pages-url: the origin's reads fetched from a public preview.
type FixPageURL struct {
	Origin  string `json:"origin"`  // the origin whose reads are replaced
	Preview string `json:"preview"` // the public preview they're fetched from
}

// FixPackage is one -package: a version the registry has, or a file (an absolute path).
type FixPackage struct {
	Manager string `json:"manager"`           // the package manager (npm, pip...)
	Name    string `json:"name"`              // the package's name
	Version string `json:"version,omitempty"` // the version the registry has
	File    string `json:"file,omitempty"`    // or the file (an absolute path)
	// Released is the version the live runs installed (the registry's latest release, or
	// -live-package's), so the pair differs only in the version; empty with -no-live-package, and
	// in a fix.json from before the live side had it.
	Released string `json:"released,omitempty"`
}

// FixSkill is one -skill: a folder holding SKILL.md, named by the folder.
type FixSkill struct {
	Name string `json:"name"` // the skill's name: its folder's
	Dir  string `json:"dir"`  // the folder holding SKILL.md
}

// FixFile is one -files: a host folder or file (an absolute path) placed at Dest in the agent's
// environment.
type FixFile struct {
	Host string `json:"host"` // the host folder or file (an absolute path)
	Dest string `json:"dest"` // where it is placed in the agent's environment
}

// FixOutput is fix.json.
type FixOutput struct {
	// SchemaVersion is the run folder's schema version the file was written in (results.SchemaVersion);
	// a file without one isn't read.
	SchemaVersion int         `json:"schema_version,omitempty"`
	Case          string      `json:"case"`                 // the case's ID
	Harness       string      `json:"harness"`              // the harness the runs used
	Model         string      `json:"model,omitempty"`      // its model, when one was chosen
	Wording       string      `json:"wording,omitempty"`    // the prompt wording, when one was chosen
	MaxRuns       int         `json:"max_runs_per_arm"`     // -n: the most runs of each arm
	Strict        bool        `json:"strict_replay"`        // the cassette's misses are 504s, not fetched live
	Manifest      FixManifest `json:"manifest"`             // what the candidate changes
	Estimate      FixEstimate `json:"estimate"`             // the cost estimate printed before the runs
	Record        *FixRun     `json:"record_run,omitempty"` // the recording run that filled the cassette
	Pairs         []FixPair   `json:"pairs"`                // each baseline and candidate pair, in order
	// PairsRan is how the pairs ran: "together" (each pair's baseline and candidate runs made at
	// once, so neither goes first) or "one_at_a_time" (the case's runs never overlap, an Exclusive
	// resource or a stored MCP OAuth token: each pair's runs one after the other, the first chosen
	// at random; FixPair.Ran says which). Empty in a fix.json from before: the baseline, then the
	// candidate.
	PairsRan string       `json:"pairs_ran,omitempty"`
	Stopped  string       `json:"stopped"`       // why fix stopped
	Early    bool         `json:"stopped_early"` // the e-value reached measure.FixStop (20) before -n pairs
	Baseline FixArmReport `json:"baseline"`      // the baseline arm's runs
	Cand     FixArmReport `json:"candidate"`     // the candidate arm's runs
	// Difference is the candidate's pass rate minus the baseline's, with its Newcombe-Wilson 95%
	// interval (over each arm's complete runs).
	Difference FixDiff `json:"difference"`
	// Changes are what changed, Passed then each assertion: the baseline's and the candidate's
	// rates, the difference and its direction (the report's "What changed").
	Changes []AssertionDelta `json:"changes,omitempty"`
	// ChangesCompared is how many of Changes had runs in both arms: the rows Holm's adjustment of
	// their settled ran over. Absent from a fix.json written before the adjustment, whose settled
	// read each row's interval alone, and when no row was compared (nothing settles then either).
	ChangesCompared int `json:"changes_compared,omitempty"`
	// VoidPairs are the pairs dropped because a run was void (FixRun.Void): the test's own faults,
	// which decide nothing.
	VoidPairs int `json:"void_pairs,omitempty"`
	// VoidReasons are the void pairs by what made a run void (the live run's when both were).
	VoidReasons map[string]int `json:"void_reasons,omitempty"`
	Wins        int            `json:"wins"`    // pairs only the candidate passed
	Losses      int            `json:"losses"`  // pairs only the baseline passed
	EValue      float64        `json:"e_value"` // the paired e-value of the wins and losses (measure.PairedEValue); 1 with none
	P           float64        `json:"p"`       // min(1, 1/E): anytime-valid
	// Misses are the URLs the cassette didn't have, after the recording pass: fetched live and
	// added (or 504s with Strict).
	Misses  []string `json:"misses,omitempty"`
	CostUSD float64  `json:"cost_usd"` // the agents' and the judges'
	// Notes say how the runs were decided where that's owed (sax-check suite on a tasks config:
	// HTTP statuses only), and what fix couldn't check (the frozen-cases check skipped outside git).
	Notes []string `json:"notes,omitempty"`
	// StatusOnly: the person chose a comparison of statuses only, not of the program's outcome
	// (sax-check suite -status-only on a task with no outcome check); the report's headline says so.
	StatusOnly bool `json:"status_only,omitempty"`
	// VendorUSD is what the runs spent on the product, counted from the case's charges.
	VendorUSD float64 `json:"vendor_usd,omitempty"`
	// AgentUSD and JudgeUSD split CostUSD.
	AgentUSD float64 `json:"agent_usd"`
	JudgeUSD float64 `json:"judge_usd"` // the judges'
	// Unpriced counts runs whose cost is unknown (counted as $0), JudgeUnpriced runs whose judging
	// had a model with no price (not counted).
	Unpriced      int `json:"unpriced,omitempty"`
	JudgeUnpriced int `json:"judge_unpriced,omitempty"` // runs whose judging had a model with no price
	// CustomPrices are the models some run's spend was priced for at a price from -prices, not
	// sax's own (its record.json's custom_prices), sorted.
	CustomPrices []string `json:"custom_prices,omitempty"`
	// Pages says whether the candidate's pages (-pages, -pages-url) could reach the candidate
	// runs; nil without candidate pages, and in a fix.json from before it was read.
	Pages *FixPagesReach `json:"candidate_pages,omitempty"`
	// Direction is fix's verdict in a word: "better" or "worse" once the e-value reached
	// measure.FixStop (20), by the wins against the losses; "not_testable" when Pages.NotTestable
	// says the candidate's pages reached no counted run (whatever the e-value); else "not_settled".
	// Empty in a fix.json from before it was written.
	Direction string `json:"direction,omitempty"`
	// Partial marks fix.partial.json: what fix saved as its runs finished, before fix.json (a fix
	// still running, or one stopped before it wrote fix.json). Never set in fix.json.
	Partial bool `json:"partial,omitempty"`
}

// FixExposed is the counted pairs whose candidate run fetched a candidate page through sax's proxy:
// how many, how many of each arm's runs passed, and the pairs only the candidate (Wins) or only
// the baseline (Losses) passed.
type FixExposed struct {
	Pairs           int `json:"pairs"`            // the counted pairs whose candidate fetched a candidate page
	BaselinePassed  int `json:"baseline_passed"`  // their baseline runs that passed
	CandidatePassed int `json:"candidate_passed"` // their candidate runs that passed
	Wins            int `json:"wins"`             // of them, pairs only the candidate passed
	Losses          int `json:"losses"`           // of them, pairs only the baseline passed
}

// FixPagesReach is whether a candidate's pages reached the candidate runs. sax's proxy serves
// them, so a run that read the docs only with web tools on the model provider's side (a web
// search, Codex's fetch) read the live pages, never the candidate.
type FixPagesReach struct {
	Hosts []string `json:"hosts"` // the candidate pages' hosts
	Runs  int      `json:"runs"`  // the candidate runs counted (the pairs the arms' rates compare)
	// Fetched is how many of them got a candidate page from sax's proxy (a request with replay
	// "overlay").
	Fetched int `json:"fetched"`
	// WebTools is how many of them searched or fetched the pages' hosts with the agent's own web
	// tools, on the model provider's side (FixRun.WebTools).
	WebTools int `json:"web_tools"`
	// Exposed is the pairs whose candidate run fetched a candidate page, compared apart: what the
	// pages did where they were read.
	Exposed FixExposed `json:"exposed"`
	// NotTestable says why the comparison can't show what the pages do: no candidate run fetched
	// one through the proxy, and the candidate is pages only. "" when it can.
	NotTestable string `json:"not_testable,omitempty"`
	// Note says what the reach leaves open when the comparison is still testable: pages no run
	// fetched beside another candidate input.
	Note string `json:"note,omitempty"`
}

// FixManifest is what the candidate changes: every overlay with its files' hashes, every shim
// whole, and where the cassette is.
type FixManifest struct {
	Cassette string               `json:"cassette"`            // where the cassette is
	Pages    []FixManifestPage    `json:"pages,omitempty"`     // -pages overlays
	PageURLs []FixPageURL         `json:"page_urls,omitempty"` // -pages-url previews
	Shims    []json.RawMessage    `json:"shims,omitempty"`     // -shim shims, whole
	Packages []FixManifestPackage `json:"packages,omitempty"`  // -package packages
	Skills   []FixManifestSkill   `json:"skills,omitempty"`    // -skill skills
	Files    []FixManifestFiles   `json:"files,omitempty"`     // -files files
	// NoLivePackage: -no-live-package, the live runs started without the -package packages (a case
	// testing whether agents find the package); fix's notes warn that a better result may only
	// mean the package was installed for the candidate.
	NoLivePackage bool `json:"no_live_package,omitempty"`
}

// FixManifestFiles is one -files with its files' hashes.
type FixManifestFiles struct {
	FixFile
	Files map[string]string `json:"files"` // relative path ("" for a lone file) → sha256
}

// FixManifestPackage is one -package with its file's hash.
type FixManifestPackage struct {
	FixPackage
	SHA256 string `json:"sha256,omitempty"` // the file's
}

// FixManifestSkill is one -skill with its files' hashes.
type FixManifestSkill struct {
	FixSkill
	Files map[string]string `json:"files"` // relative path → sha256
}

// FixManifestPage is one -pages overlay with its files' hashes.
type FixManifestPage struct {
	FixPage
	Files map[string]string `json:"files"` // relative path → sha256
}

// FixEstimate is the cost estimate fix printed before its runs.
type FixEstimate struct {
	PerRunUSD   *float64 `json:"per_run_usd"`            // nil: unknown
	Source      string   `json:"source"`                 // where PerRunUSD comes from (the history's median, a typical run at the model's price, the case's Limits.USD, "unknown")
	MaxRuns     int      `json:"max_runs"`               // the most runs fix makes: the recording run and -n of each arm
	MaxUSD      *float64 `json:"max_usd,omitempty"`      // MaxRuns at PerRunUSD, the expected cost when every run is made; nil: unknown
	HistoryNote string   `json:"history_note,omitempty"` // why the history couldn't inform the estimate
	// WorstCaseUSD is MaxRuns at the case's Limits.USD: what the runs could spend at most, for a
	// caller that reserves money; nil without a limit and in fix.json from before it. -max-usd
	// stops the runs whatever it says.
	WorstCaseUSD *float64 `json:"worst_case_usd,omitempty"`
}

// FixRun is one of fix's runs.
type FixRun struct {
	Dir        string `json:"dir"`                  // the run's folder, relative to fix's
	Passed     bool   `json:"passed"`               // the run passed
	Error      string `json:"error,omitempty"`      // why the run couldn't be made
	Incomplete string `json:"incomplete,omitempty"` // why sax couldn't observe the whole run
	Stopped    string `json:"stopped,omitempty"`    // a case limit that stopped it: a failure, not a drop
	// CutAfterPass: the spend limit stopped it after its requirements held, so it keeps its
	// verdict (verdict.Run.CutAfterPass), not a failure for the stop.
	CutAfterPass bool           `json:"cut_after_pass,omitempty"`
	CostUSD      float64        `json:"cost_usd"`         // the agent's and the judge's
	Replay       map[string]int `json:"replay,omitempty"` // hits, misses, overlays, shimmed
	Misses       []string       `json:"misses,omitempty"` // the URLs the cassette didn't have
	// WebTools are a candidate run's searches and fetches on the model provider's side that
	// touched the candidate pages' hosts (a site: operator, a result or a fetch on them, or a result
	// whose label names their domain), up to 5, each as `search "<query>"` or `fetch <url>`.
	WebTools []string `json:"web_tools,omitempty"`
	// Void says why the run is void (what made it so: "rate limit", "guard", "stand-in key", …): the
	// test's own fault, not the agent's, so it decides nothing and its pair is dropped. "" for a run
	// that isn't void, one that errored or was incomplete (dropped for that), and in a fix.json from
	// before sax dropped void runs.
	Void string `json:"void,omitempty"`
}

// FixPair is a baseline run and its candidate run.
type FixPair struct {
	I         int    `json:"i"`         // the pair's index, from 1
	Baseline  FixRun `json:"baseline"`  // the baseline's run
	Candidate FixRun `json:"candidate"` // the candidate's run
	// Outcome is "tie", "win" (only the candidate passed), "loss" (only the baseline passed) or
	// "dropped" (a run errored, was incomplete or was void: FixRun.Void; one run of a pair run one
	// at a time drops it before the other is run) or "unpaired" (fix stopped before the pair's other
	// run; left out of the arms' rates). The run that wasn't made has no Dir.
	Outcome string `json:"outcome"`
	// Ran is how the pair ran: "together" (both runs at once), "live_first" or "change_first" (one
	// at a time, FixOutput.PairsRan). Empty in a fix.json from before: live first.
	Ran string `json:"ran,omitempty"`
}

// How fix's pairs ran (FixOutput.PairsRan, FixPair.Ran).
const (
	PairsTogether   = "together"
	PairsOneAtATime = "one_at_a_time"
	RanTogether     = "together"
	RanLiveFirst    = "live_first"
	RanChangeFirst  = "change_first"
)

// FixArmReport is one arm's runs: the baseline's or the candidate's.
type FixArmReport struct {
	Runs int        `json:"runs"` // the arm's runs
	Pass Proportion `json:"pass"` // its pass rate over complete runs
	// Descriptive: fix stopped early on this data, so the interval describes the runs and isn't
	// a confidence interval.
	Descriptive bool              `json:"descriptive,omitempty"`
	Deciding    []AssertionReport `json:"deciding,omitempty"` // each deciding assertion's pass rate
	Advising    []AssertionReport `json:"advising,omitempty"` // each advising assertion's
	Metrics     []MetricReport    `json:"metrics,omitempty"`  // each metric's values
	CostUSD     float64           `json:"cost_usd"`           // the arm's spend
	// CutAfterPass counts its runs the spend limit stopped after their requirements held, counted
	// on what was recorded before the stop (verdict.Run.CutAfterPass).
	CutAfterPass int `json:"cut_after_pass,omitempty"`
}

// FixDiff is a difference in rates with its 95% interval.
type FixDiff struct {
	Estimate float64 `json:"estimate"` // the difference in rates
	Lo       float64 `json:"lo"`       // its 95% interval's lower bound
	Hi       float64 `json:"hi"`       // and upper bound
}

// AssertionDelta is one row of what changed: Passed (the run's verdict) or an assertion, its pass
// rate in the base runs and the candidate runs, the difference (candidate minus base, rates) with
// its interval, and the direction: "up", "down" or "same", or "new" or "gone" for an assertion
// only the candidate's or only the base's runs made.
type AssertionDelta struct {
	ID          string     `json:"id,omitempty"`    // verdict.AssertionID; none for the Passed row
	Kind        string     `json:"kind"`            // "passed", "require", "never"
	Description string     `json:"description"`     // what it states, in words
	Name        string     `json:"name,omitempty"`  // the suite's short name (Assertion.As)
	Group       []string   `json:"group,omitempty"` // t.Run names, outermost first
	Role        string     `json:"role,omitempty"`  // "decides" or "advises"; "" for the Passed row
	Base        Proportion `json:"base"`            // its pass rate in the base runs
	Cand        Proportion `json:"candidate"`       // and in the candidate runs
	Delta       FixDiff    `json:"delta"`           // candidate minus base, with its interval
	Direction   string     `json:"direction"`       // "up", "down", "same", "new" or "gone"
	// Settled: the rates differ at 5% after Holm's adjustment for every row compared (Fisher's
	// exact test of each row, adjusted over the rows with runs on both sides: report -compare's
	// rows_compared, fix.json's changes_compared), so a chance difference among many rows isn't
	// called. The interval alone isn't enough. Descriptive only for an arm fix stopped early, and
	// fix's paired runs are read here as independent.
	Settled bool `json:"settled,omitempty"`
	// PAdjusted is the row's Holm-adjusted p-value (Settled when at most 0.05); none for a row
	// not compared (new, gone, or no runs on either side).
	PAdjusted *float64 `json:"p_adjusted,omitempty"`
}

// AssertionReport is an assertion's pass rate over runs.
type AssertionReport struct {
	// ID is verdict.AssertionID: the same in every run and file. It is the kind, group and
	// description, so two rows that differ only by name or role share it.
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`             // "require", "never"
	Description string     `json:"description"`      // what it states, in words
	Name        string     `json:"name,omitempty"`   // the suite's short name (Assertion.As)
	Group       []string   `json:"group,omitempty"`  // t.Run names, outermost first
	Branch      []string   `json:"branch,omitempty"` // the conditions it sits under
	Source      string     `json:"source"`           // "code" or "judged"
	Applied     int        `json:"applied"`          // runs it applied in
	Undecided   int        `json:"undecided"`        // applied runs with no verdict (a judge that gave none)
	Pass        Proportion `json:"pass"`             // over applied runs with a verdict
}

// MetricReport is a metric's values over runs.
type MetricReport struct {
	Name       string      `json:"name"`                 // the metric's name (t.Metric)
	Group      []string    `json:"group,omitempty"`      // t.Run names, outermost first
	Type       string      `json:"type"`                 // "number", "bool", "category"
	Runs       int         `json:"runs"`                 // runs that recorded it with a value
	Missing    int         `json:"missing,omitempty"`    // complete runs of a case that records it with no value for it
	Number     *NumStats   `json:"number,omitempty"`     // a number metric's values
	Bool       *Proportion `json:"bool,omitempty"`       // a bool metric: the runs where it was true
	Categories []Category  `json:"categories,omitempty"` // a category metric: each value's count, most common first
}

// Category is one value of a category metric, and how many runs recorded it.
type Category struct {
	Value string  `json:"value"` // the category
	N     int     `json:"n"`     // the runs that recorded it
	Share float64 `json:"share"` // of the runs that recorded the metric
}
