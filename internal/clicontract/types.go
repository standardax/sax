// Package clicontract is the output contract of sax's command forms (sax test, sax fix, sax
// report, sax validate, sax doctor, sax help and the errors before any of them run): one model
// of what a command did (Output), and one renderer (Render) that prints it as compact text, -v
// text or one JSON envelope (docs/check/output.md). Builders fill the model from a run folder or
// from what a command planned; nothing here reads files, runs anything or detects a terminal:
// the caller says whether color and what width (Style).
//
// It never imports package sax or internal/measure: the engine reports, this package presents.
package clicontract

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// The schemas an envelope may name: sax.<command>.v1.
const (
	SchemaTest     = "sax.test.v1"
	SchemaReport   = "sax.report.v1"
	SchemaCompare  = "sax.compare.v1"
	SchemaFix      = "sax.fix.v1"
	SchemaPlan     = "sax.plan.v1"
	SchemaDoctor   = "sax.doctor.v1"
	SchemaValidate = "sax.validate.v1"
	SchemaHelp     = "sax.help.v1"
	SchemaApproval = "sax.approval.v1"
	SchemaVersion  = "sax.version.v1"
	// SchemaError is the stderr-only document of a failure before any data: stdout stays empty.
	SchemaError = "sax.error.v1"
)

// Schemas are every schema an envelope may name.
var Schemas = []string{SchemaTest, SchemaReport, SchemaCompare, SchemaFix, SchemaPlan, SchemaDoctor, SchemaValidate,
	SchemaHelp, SchemaApproval, SchemaVersion, SchemaError}

// Output is what one command did: the model Render prints. Envelope is its JSON form.
type Output struct {
	// Schema is one of Schemas.
	Schema string
	// Command is the line as typed, secret-looking values redacted.
	Command string
	// Version is sax's version.
	Version string
	// Exit is the process's exit code; 0 only without an Error.
	Exit int
	// Data is the command's header, tables and result. A preflight failure's Data holds only what
	// its text prints (the header and not tested); its envelope's data is null.
	Data *Data
	// Preflight marks a failure before any data: the envelope is SchemaError with data null, on
	// stderr, and stdout stays empty.
	Preflight bool
	// Error is why the command failed, or nil.
	Error *Error
	// Warnings are said once, under the header in text and in the envelope's warnings.
	Warnings []string
	// Next are the actions available now, each with its cost.
	Next []Next
	// Text is what only the text prints.
	Text TextOnly
}

// TextOnly is what only the text output prints: never in the envelope.
type TextOnly struct {
	// Result are the result's lines, in words (the envelope carries Data.Result typed).
	Result []string
	// Post are lines printed after next (a brief's first lines).
	Post []string
	// AlwaysVerbose prints the -v view whatever the mode (sax report --case).
	AlwaysVerbose bool
}

// Envelope is the one JSON object a command prints: on stdout, or for SchemaError on stderr.
type Envelope struct {
	Schema     string   `json:"schema"`
	Command    string   `json:"command"`
	SaxVersion string   `json:"sax_version"`
	OK         bool     `json:"ok"`
	Exit       int      `json:"exit"`
	Data       *Data    `json:"data"`
	Error      *Error   `json:"error"`
	Warnings   []string `json:"warnings"`
	Next       []Next   `json:"next"`
}

// Data is an envelope's data: the header, the command's tables, its result and what it didn't
// test. A table the command doesn't have is left out.
type Data struct {
	Header      Header          `json:"header"`
	Stages      []StageRow      `json:"stages,omitempty"`
	Cases       []CaseRow       `json:"cases,omitempty"`
	Pairs       []PairRow       `json:"pairs,omitempty"`
	Attempts    []AttemptRow    `json:"attempts,omitempty"`
	FactChanges []FactChange    `json:"fact_changes,omitempty"`
	Checks      []CheckRow      `json:"checks,omitempty"`
	Findings    []Finding       `json:"findings,omitempty"`
	References  []Reference     `json:"references,omitempty"`
	Plan        *Plan           `json:"plan,omitempty"`
	Result      *Result         `json:"result,omitempty"`
	Approval    *Approval       `json:"approval,omitempty"`
	Brief       json.RawMessage `json:"brief,omitempty"`
	Commands    []HelpCommand   `json:"commands,omitempty"`
	Build       *Build          `json:"build,omitempty"`
	NotTested   []NotTested     `json:"not_tested"`
}

// Header is the command's first line: what it tested, how, where it saved, what it spent.
type Header struct {
	Subject   string   `json:"subject"`
	Stages    []string `json:"stages"`
	Harnesses []string `json:"harnesses"`
	// Saved is the run folder, or nil when nothing was saved.
	Saved    *string `json:"saved"`
	SpentUSD float64 `json:"spent_usd"`
	Est      Cost    `json:"est"`
	// CapUSD is the cap in force, or nil without one.
	CapUSD   *float64 `json:"cap_usd"`
	ElapsedS float64  `json:"elapsed_s"`
}

// Count is one count: one number, a compare's older and newer pair, or not applicable (JSON
// null, text "—"). The zero Count is not applicable.
type Count struct {
	set   bool
	n     int
	pair  bool
	older int
}

// N is the count n.
func N(n int) Count { return Count{set: true, n: n} }

// Cmp is a compare's count: older, then newer.
func Cmp(older, newer int) Count { return Count{set: true, pair: true, older: older, n: newer} }

// NA is a count that doesn't apply.
var NA = Count{}

// Applies reports whether the count applies.
func (c Count) Applies() bool { return c.set }

// IsPair reports whether the count is a compare's pair.
func (c Count) IsPair() bool { return c.pair }

// Value is the count (a pair's newer side), and whether it applies.
func (c Count) Value() (int, bool) { return c.n, c.set }

// Sides are a pair's older and newer counts (a single count's twice).
func (c Count) Sides() (older, newer int) {
	if c.pair {
		return c.older, c.n
	}
	return c.n, c.n
}

// Pair is a compare's two sides of one count.
type Pair struct {
	Older int `json:"older"`
	Newer int `json:"newer"`
}

// MarshalJSON writes null, a number, or {"older", "newer"}.
func (c Count) MarshalJSON() ([]byte, error) {
	switch {
	case !c.set:
		return []byte("null"), nil
	case c.pair:
		return json.Marshal(Pair{Older: c.older, Newer: c.n})
	}
	return json.Marshal(c.n)
}

// UnmarshalJSON reads what MarshalJSON writes, and nothing else.
func (c *Count) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case string(b) == "null":
		*c = NA
		return nil
	case len(b) > 0 && b[0] == '{':
		var p Pair
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return fmt.Errorf("count: %w", err)
		}
		*c = Cmp(p.Older, p.Newer)
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("count: %w", err)
	}
	*c = N(n)
	return nil
}

// Counts are a row's counts: what passed, failed, was void, wasn't graded, wasn't tested.
type Counts struct {
	Pass      Count `json:"pass"`
	Fail      Count `json:"fail"`
	Void      Count `json:"void"`
	NotGraded Count `json:"not_graded"`
	NotTested Count `json:"not_tested"`
}

// Basis is what the passes rest on: facts alone, facts a judge's verdict decided, a judge alone.
// JSON only: the text never prints it.
type Basis struct {
	Fact           Count `json:"fact"`
	JudgeDependent Count `json:"judge_dependent"`
	JudgeOnly      Count `json:"judge_only"`
}

// Fact is one thing a row observed: its ID (a check's or a short key, unique in the row), the
// sentence the text prints, its observed state when it has a structured one, and its evidence.
type Fact struct {
	ID            string          `json:"id"`
	Text          string          `json:"text"`
	ObservedState json.RawMessage `json:"observed_state"`
	Evidence      []string        `json:"evidence"`
}

// StageRow is one row of the stages table, or one of its sub-rows (named, share, sign up,
// connect, the work, rates, open prompts, head-to-heads, memory baseline).
type StageRow struct {
	Stage  string `json:"stage"`
	Tested string `json:"tested"`
	Counts
	Basis    *Basis     `json:"basis"`
	Named    *Share     `json:"named,omitempty"`
	Share    *Share     `json:"share,omitempty"`
	Rates    *Rates     `json:"rates,omitempty"`
	Interval *Interval  `json:"interval,omitempty"`
	Facts    []Fact     `json:"facts"`
	Sub      []StageRow `json:"sub,omitempty"`
	// ReadyUpToAuth are the keyless use attempts' readiness up to auth: on the "ready up to auth"
	// sub-row, whose Counts are all null (it's never a pass or a fail).
	ReadyUpToAuth *ReadyCounts `json:"ready_up_to_auth,omitempty"`
}

// ReadyCounts are keyless use attempts' readiness up to auth, apart from every state: ready, not
// ready and unknown of the assessed; not assessed (graded before readiness) and void beside them;
// and each check's results over the assessed (absent where only the cells' counts are known: a
// check's case rows). Never a pass.
type ReadyCounts struct {
	Ready       int `json:"ready"`
	NotReady    int `json:"not_ready"`
	Unknown     int `json:"unknown"`
	Assessed    int `json:"assessed"`
	NotAssessed int `json:"not_assessed"`
	Void        int `json:"void"`
	// BlockedByState are the not ready attempts their state (the request cap, a violated never)
	// kept from ready.
	BlockedByState int               `json:"blocked_by_state,omitempty"`
	Checks         *ReadyCheckTotals `json:"checks,omitempty"`
}

// ReadyCheckTotals are the assessed attempts by each check's result.
type ReadyCheckTotals struct {
	Docs     ReadyCheckCount `json:"docs"`
	Request  ReadyCheckCount `json:"request"`
	AuthWall ReadyCheckCount `json:"auth_wall"`
}

// ReadyCheckCount is one check's results: held, failed, unknown (adding up to the assessed), and,
// the auth wall's alone, not_applicable: those whose wall part didn't apply, counted apart.
type ReadyCheckCount struct {
	Held          int  `json:"held"`
	Failed        int  `json:"failed"`
	Unknown       int  `json:"unknown"`
	NotApplicable *int `json:"not_applicable,omitempty"`
}

// AttemptReady is one attempt's readiness up to auth: its result (ready, not_ready, unknown), its
// failed parts ("request.key") and why.
type AttemptReady struct {
	Result string   `json:"result"`
	Failed []string `json:"failed"`
	Why    string   `json:"why"`
}

// Share is k of n with its 95% interval: find's named and pick's share in one run (Wilson).
type Share struct {
	K      int        `json:"k"`
	N      int        `json:"n"`
	CI95   [2]float64 `json:"ci95"`
	Method string     `json:"method"`
}

// KN is k of n.
type KN struct {
	K int `json:"k"`
	N int `json:"n"`
}

// Interval is a compare's difference newer minus older, with its own Newcombe-Wilson 95% interval
// and its reading: up or down only when the rates differ at 5% by Fisher's exact test after Holm's
// adjustment for every row the compare compared (SettleReadings), else no_clear_change. The
// interval is the row's own, before the adjustment: one that leaves out 0 isn't enough.
type Interval struct {
	Older      KN         `json:"older"`
	Newer      KN         `json:"newer"`
	Difference float64    `json:"difference"`
	CI95       [2]float64 `json:"ci95"`
	Method     string     `json:"method"`
	Reading    string     `json:"reading"`
	// PAdjusted is the Holm-adjusted p-value its reading came from; none when a side has no runs.
	PAdjusted *float64 `json:"p_adjusted,omitempty"`
}

// Ratio is num of den.
type Ratio struct {
	Num int `json:"num"`
	Den int `json:"den"`
}

// Rates are a stage's rates over its graded attempts. FactPassRate is JSON only. A compare sets
// Older and Newer instead.
type Rates struct {
	FailRate     *Ratio `json:"fail_rate,omitempty"`
	PassRate     *Ratio `json:"pass_rate,omitempty"`
	FactPassRate *Ratio `json:"fact_pass_rate,omitempty"`
	Older        *Rates `json:"older,omitempty"`
	Newer        *Rates `json:"newer,omitempty"`
}

// CaseRow is one real check or case (Case), or one harness's row under it (Harness). JSON has
// one row per real check: no roll-ups, no "*" in an ID.
type CaseRow struct {
	Case    string `json:"case,omitempty"`
	Harness string `json:"harness,omitempty"`
	Stage   string `json:"stage,omitempty"`
	Counts
	Basis *Basis `json:"basis"`
	// State is one attempt's state (pass, fail, void, not_graded, not_tested), when the row is one.
	State string `json:"state,omitempty"`
	// Change is a compare's: resolved, unchanged, now_fails, not_compared (find); up, down,
	// no_clear_change.
	Change    string    `json:"change,omitempty"`
	Rule      string    `json:"rule,omitempty"`
	Picks     *Picks    `json:"picks,omitempty"`
	Reasons   []Reason  `json:"reasons,omitempty"`
	Interval  *Interval `json:"interval,omitempty"`
	Facts     []Fact    `json:"facts"`
	Evidence  []string  `json:"evidence"`
	Harnesses []CaseRow `json:"harnesses,omitempty"`
	// ReadyUpToAuth are a keyless case's (or its harness's) attempts' readiness up to auth.
	ReadyUpToAuth *ReadyCounts `json:"ready_up_to_auth,omitempty"`
}

// Picks are a pick prompt's tallies: each candidate's picks, and the answers that picked none.
type Picks struct {
	Candidates []PickTally `json:"candidates"`
	None       int         `json:"none"`
}

// PickTally is one candidate's picks.
type PickTally struct {
	Candidate string `json:"candidate"`
	Count     int    `json:"count"`
}

// Reason is a reason the answers that picked another stated, in how many of them.
type Reason struct {
	Reason   string   `json:"reason"`
	StatedIn int      `json:"stated_in"`
	Of       int      `json:"of"`
	Evidence []string `json:"evidence"`
}

// PairRow is one of fix's pairs: live and your change's states, its outcome (change_better,
// live_better, both_pass, both_fail) and the e-value after it.
type PairRow struct {
	Pair       int      `json:"pair"`
	Live       string   `json:"live"`
	YourChange string   `json:"your_change"`
	Outcome    string   `json:"outcome"`
	E          float64  `json:"e"`
	Basis      *Basis   `json:"basis"`
	Facts      []Fact   `json:"facts"`
	Evidence   []string `json:"evidence"`
}

// AttemptRow is one attempt (sax report --case): its state and the basis of a pass (fact,
// judge_dependent, judge_only), or none.
type AttemptRow struct {
	Attempt  string   `json:"attempt"`
	State    string   `json:"state"`
	Basis    *string  `json:"basis"`
	Facts    []Fact   `json:"facts"`
	Evidence []string `json:"evidence"`
	// ReadyUpToAuth is a keyless use attempt's readiness up to auth, beside its state.
	ReadyUpToAuth *AttemptReady `json:"ready_up_to_auth,omitempty"`
}

// FactChange is one find fact's observed state in two runs: changed or unchanged.
type FactChange struct {
	Fact     string          `json:"fact"`
	Older    string          `json:"older"`
	Newer    string          `json:"newer"`
	OlderObs json.RawMessage `json:"older_state"`
	NewerObs json.RawMessage `json:"newer_state"`
	Change   string          `json:"change"`
	Evidence []string        `json:"evidence"`
}

// CheckRow is one of doctor's checks: ok, warn or fail, and its fix.
type CheckRow struct {
	Check  string `json:"check"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Finding is one of validate's findings: an error's or a warning's code, where, and its hint.
type Finding struct {
	Code    string `json:"code"`
	State   string `json:"state"`
	Where   string `json:"where"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

// Reference is one case's reference run under validate --live.
type Reference struct {
	Case     string   `json:"case"`
	State    string   `json:"state"`
	Facts    []Fact   `json:"facts"`
	Evidence []string `json:"evidence"`
}

// HelpCommand is one of sax help's commands: its name as typed, its arguments, what it does, what
// it may spend (empty for a free command; the kinds of spend, such as "model tokens" or "the
// product's own API"), and what it saves.
type HelpCommand struct {
	Name   string   `json:"name"`
	Args   string   `json:"args"`
	Does   string   `json:"does"`
	Spends []string `json:"spends"`
	Saves  string   `json:"saves"`
}

// Plan is what --dry-run would run: by stage, by case, the total, and the key it would use.
type Plan struct {
	Stages []PlanStage `json:"stages"`
	Cases  []PlanCase  `json:"cases"`
	Total  PlanTotal   `json:"total"`
	Key    *PlanKey    `json:"key,omitempty"`
	Ran    bool        `json:"ran"`
}

// PlanStage is one stage's plan, its estimate and what it is priced at.
type PlanStage struct {
	Stage    string `json:"stage"`
	Planned  string `json:"planned"`
	Est      Cost   `json:"est"`
	PricedAt string `json:"priced_at"`
}

// PlanCase is one case's plan and estimate.
type PlanCase struct {
	Case string `json:"case"`
	Plan string `json:"plan"`
	Est  Cost   `json:"est"`
}

// PlanTotal is the plan's estimate and the cap it would run under.
type PlanTotal struct {
	Est    Cost     `json:"est"`
	CapUSD *float64 `json:"cap_usd"`
	// CapFrom says where the cap comes from (quick's default, --max-usd), for the text.
	CapFrom string `json:"cap_from,omitempty"`
}

// PlanKey is the product key a plan would use: its reference (never its value), its class, and
// whether it would need a live key's notice.
type PlanKey struct {
	Ref        string `json:"ref"`
	Class      string `json:"class"`
	LiveNotice bool   `json:"live_notice"`
}

// Result is a command's result. Each command fills its own part: thresholds and coverage
// (--fail-on), the compare's parts, or fix's (FixResult, its fields at this level).
type Result struct {
	Thresholds   []Threshold  `json:"thresholds,omitempty"`
	Coverage     *Coverage    `json:"coverage,omitempty"`
	Comparable   []Comparison `json:"comparable,omitempty"`
	MatchedOn    []string     `json:"matched_on,omitempty"`
	Find         *FindChanges `json:"find,omitempty"`
	Pick         *Readings    `json:"pick,omitempty"`
	Use          *Readings    `json:"use,omitempty"`
	FactsChanged *FactTally   `json:"facts_changed,omitempty"`
	// RowsCompared is a compare's count of rows with an interval and runs on both sides (named,
	// share, each pick and use case and each harness row that isn't its case's only one): the
	// family Holm's adjustment of their readings ran over (SettleReadings).
	RowsCompared *int   `json:"rows_compared,omitempty"`
	EvidenceIn   string `json:"evidence_in,omitempty"`
	// ReadyCoverage is use.keyless_ready_rate's coverage, apart from Coverage (use's with a key).
	ReadyCoverage *ReadyCoverage `json:"ready_coverage,omitempty"`
	*FixResult
}

// Threshold is one --fail-on threshold: the metric, its max or min, the value and whether it broke.
type Threshold struct {
	Metric string   `json:"metric"`
	Max    *float64 `json:"max,omitempty"`
	Min    *float64 `json:"min,omitempty"`
	Value  float64  `json:"value"`
	Num    int      `json:"num"`
	Den    int      `json:"den"`
	Broke  bool     `json:"broke"`
	// NotJudged says why the threshold couldn't be judged (too little graded, the plan unknown);
	// empty when it was.
	NotJudged string `json:"not_judged,omitempty"`
}

// Coverage is what --fail-on judged: graded of planned, the floor, and whether it was enough.
type Coverage struct {
	Graded             int     `json:"graded"`
	Planned            int     `json:"planned"`
	MinGraded          float64 `json:"min_graded"`
	EveryHarnessGraded bool    `json:"every_harness_graded"`
	Enough             bool    `json:"enough"`
}

// ReadyCoverage is what --fail-on judged use.keyless_ready_rate on: the keyless attempts decided
// ready or not ready (each planned task and harness counted up to its planned attempts) of those
// planned, the floor, whether every planned task and harness has one decided, and whether it was
// enough.
type ReadyCoverage struct {
	Decided          int     `json:"decided"`
	Planned          int     `json:"planned"`
	MinGraded        float64 `json:"min_graded"`
	EveryCellDecided bool    `json:"every_cell_decided"`
	Enough           bool    `json:"enough"`
}

// Comparison is one thing two compared runs must share: same, or older and newer.
type Comparison struct {
	What  string `json:"what"`
	Same  bool   `json:"same"`
	Older string `json:"older"`
	Newer string `json:"newer"`
}

// FindChanges are a compare's find checks by change.
type FindChanges struct {
	Checks        int `json:"checks"`
	Resolved      int `json:"resolved"`
	StillFail     int `json:"still_fail"`
	PassBoth      int `json:"pass_both"`
	NotTestedBoth int `json:"not_tested_both"`
	NowFails      int `json:"now_fails"`
	// NotCompared are the checks one run passed or failed and the other didn't grade (absent
	// when none).
	NotCompared int `json:"not_compared,omitempty"`
}

// Readings are a compare's rows by reading.
type Readings struct {
	Up            int `json:"up"`
	Down          int `json:"down"`
	NoClearChange int `json:"no_clear_change"`
}

// FactTally is a compare's find facts by change.
type FactTally struct {
	Changed   int `json:"changed"`
	Unchanged int `json:"unchanged"`
}

// FixResult is fix's result: the direction (better, worse, not_settled, not_testable), the
// e-value and its stopping rule, each arm's passes, the discordant pairs and the change tested.
type FixResult struct {
	Direction     string         `json:"direction"`
	Settled       bool           `json:"settled"`
	NotTestable   bool           `json:"not_testable"`
	Partial       bool           `json:"partial"`
	PairsRun      int            `json:"pairs"`
	E             float64        `json:"e"`
	SettlesAt     float64        `json:"settles_at"`
	MaxPairs      int            `json:"max_pairs"`
	Statistic     string         `json:"statistic"`
	YourChange    PassOf         `json:"your_change"`
	Live          PassOf         `json:"live"`
	Discordant    Discordant     `json:"discordant"`
	Change        FixChange      `json:"change"`
	PagesExposure *PagesExposure `json:"pages_exposure,omitempty"`
	// Dropped are the pairs left out of the result (a run errored, was incomplete or was void), of
	// those run; nil when none was.
	Dropped *FixDropped `json:"dropped,omitempty"`
}

// FixDropped are a fix's dropped pairs: how many of the pairs it ran (counted and dropped), how
// many because a run was void (the test's own fault), and why, most first.
type FixDropped struct {
	Pairs       int          `json:"pairs"`
	Of          int          `json:"of"`
	Void        int          `json:"void"`
	VoidReasons []VoidReason `json:"void_reasons"`
}

// VoidReason is why pairs were void, and how many.
type VoidReason struct {
	Reason string `json:"reason"`
	Pairs  int    `json:"pairs"`
}

// PassOf is an arm's passes of its runs.
type PassOf struct {
	Pass int `json:"pass"`
	Of   int `json:"of"`
}

// Discordant are the pairs whose arms disagreed, by which arm passed.
type Discordant struct {
	ChangeBetter int `json:"change_better"`
	LiveBetter   int `json:"live_better"`
}

// FixChange is the change a fix tested: the pages it overrode, from where, and what differs.
type FixChange struct {
	Pages   string   `json:"pages"`
	From    string   `json:"from"`
	Differs []string `json:"differs"`
}

// PagesExposure is how many candidate runs fetched the overridden pages through the proxy.
type PagesExposure struct {
	Fetched  int      `json:"fetched"`
	Runs     int      `json:"runs"`
	WebTools bool     `json:"web_tools"`
	Hosts    []string `json:"hosts"`
}

// NotTested is one thing the command didn't test, and why.
type NotTested struct {
	What string `json:"what"`
	Why  string `json:"why"`
	// Case, Harness and Runs name runs a run planned and didn't make (a NOT RUN row: the case, its
	// harness and how many), Step a step of a check it didn't run ("keyed codex", "pick"); empty
	// when the row is about something else.
	Case    string `json:"case,omitempty"`
	Harness string `json:"harness,omitempty"`
	Step    string `json:"step,omitempty"`
	Runs    int    `json:"runs,omitempty"`
}

// Next is one action available now: the command (a paid one with --max-usd <cap>, never a
// number), what it does, and its cost.
type Next struct {
	Command string `json:"command"`
	What    string `json:"what"`
	Cost    Cost   `json:"cost"`
}

// The kinds of Cost.
const (
	CostFree    = "free"
	CostEst     = "est"
	CostRange   = "range"
	CostUnknown = "unknown"
)

// Cost is free, an estimate (USD), a range (MinUSD to MaxUSD), or unknown (paid, and nothing of
// it could be priced: no amount).
type Cost struct {
	Kind   string   `json:"kind"`
	USD    *float64 `json:"usd,omitempty"`
	MinUSD *float64 `json:"min_usd,omitempty"`
	MaxUSD *float64 `json:"max_usd,omitempty"`
}

// Free is no cost.
func Free() Cost { return Cost{Kind: CostFree} }

// Est is an estimate of usd.
func Est(usd float64) Cost { return Cost{Kind: CostEst, USD: &usd} }

// Range is an estimate from lo to hi.
func Range(lo, hi float64) Cost { return Cost{Kind: CostRange, MinUSD: &lo, MaxUSD: &hi} }

// Unknown is a paid cost nothing could price.
func Unknown() Cost { return Cost{Kind: CostUnknown} }

// USD is a pointer to x, for the fields a missing amount leaves null.
func USD(x float64) *float64 { return &x }

// Error is why a command failed: its type, its registered code (Codes), the message, where, hints
// and the exit code.
type Error struct {
	Type    string   `json:"type"`
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Where   string   `json:"where,omitempty"`
	Hints   []string `json:"hints"`
	Exit    int      `json:"exit"`
}

// The kinds of Approval.
const (
	ApprovalSpend        = "spend"
	ApprovalLiveNotice   = "live_notice"
	ApprovalApprovalCode = "approval_code"
	ApprovalAccountless  = "accountless"
	ApprovalPrices       = "prices"
)

// The ways an Approval's flags answer it.
const (
	// AnswerAll: every one of the required flags, together.
	AnswerAll = "all"
	// AnswerAnyOne: any one of the required flags answers it (the spend question: -yes, or a cap
	// of at least the estimate).
	AnswerAnyOne = "any_one"
)

// Approval is what a person must answer before the command runs (exit 2 under
// --non-interactive): the exact notice, its hash, the flags that answer it and the codes the
// text printed (never an approval code's), the estimate, and the cap flag with its placeholder.
type Approval struct {
	Kind          string   `json:"kind"`
	Notice        string   `json:"notice"`
	NoticeHash    string   `json:"notice_hash,omitempty"`
	RequiredFlags []string `json:"required_flags"`
	// Answer says how RequiredFlags answer it: AnswerAll or AnswerAnyOne.
	Answer  string   `json:"answer"`
	Codes   []string `json:"codes"`
	Est     *Cost    `json:"est,omitempty"`
	CapFlag string   `json:"cap_flag"`
}

// Build is the binary sax version prints (sax.version.v1): its version and the commit it was built
// from.
type Build struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// CapFlag is the cap flag a next line or an approval names: the person fills in <cap>.
const CapFlag = "--max-usd <cap>"
