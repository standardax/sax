// Package rec is the session record's data: what the proxy, the harness drivers and the sandbox
// write, what package sax judges, and what a run folder stores as record.json. Plain data only,
// JSON-serializable, with no behavior beyond small helpers.
package rec

import (
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/standardax/sax/internal/proctrace"
)

// SuiteRev is a suite's revision: the case's hash (sax.lock's, over what the case checks and the
// files it uses) and, when the suite's directory is in git, the short commit and whether its
// tracked files differed from it.
type SuiteRev struct {
	CaseHash string `json:"case_hash,omitempty"` // "" in selection.json's, which holds each case's
	Commit   string `json:"commit,omitempty"`    // the short git commit of the suite's directory ("" outside git)
	Dirty    bool   `json:"dirty,omitempty"`     // its tracked files differed from that commit
}

// Record is one run of one case.
type Record struct {
	// SchemaVersion is the run folder's schema version the file was written in
	// (verdict.SchemaVersion, set when record.json is saved); a file without one isn't read.
	SchemaVersion int `json:"schema_version,omitempty"`

	Case  string `json:"case"`   // the case's ID
	RunID string `json:"run_id"` // this run's ID, unique per run ({{runid}})
	// RunDate is the run's date, UTC, as YYYY-MM-DD ({{run_date}}): set once, host-side, before
	// the run's setup, so a run that crosses midnight keeps it, and judging the run again reads it
	// back. Empty in records from before it (RunDay falls back to Started's date).
	RunDate string            `json:"run_date,omitempty"`
	Harness Harness           `json:"harness"`         // the agent that ran
	Wording string            `json:"wording"`         // the wording's ID
	Prompt  string            `json:"prompt"`          // the rendered first message
	Vars    map[string]any    `json:"vars,omitempty"`  // the wording's Vars, as rendered into the prompt
	State   map[string]string `json:"state,omitempty"` // from Reset (Setup.Set)

	// SuiteRev is the suite's revision when the run was made, so reports pool runs across
	// revisions only knowingly. Nil in records from before it.
	SuiteRev *SuiteRev `json:"suite_rev,omitempty"`
	// SaxRev is the revision of sax the run was made with (saxrev.Rev): a tag, a commit cut to 8
	// characters, or "devel". Empty in records from before it.
	SaxRev string `json:"sax_rev,omitempty"`

	Started time.Time `json:"started"` // when the run started
	Ended   time.Time `json:"ended"`   // when the run ended

	Turns []Turn `json:"turns"` // the turns played, in order

	Requests []Request `json:"requests,omitempty"` // the agent's HTTP requests through the proxy, the harness's own traffic aside
	// Lookups are the names the sandbox's DNS looked up for a query (once a name within half a
	// minute): a client that resolves a name itself, rather than through the proxy variables,
	// gets NXDOMAIN for one that doesn't exist, and the record keeps it here.
	Lookups   []Lookup   `json:"lookups,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"` // the MCP tool calls
	Commands  []Command  `json:"commands,omitempty"`   // the processes the agent ran
	Edits     []Edit     `json:"edits,omitempty"`      // the files the agent wrote, created or deleted
	Fetches   []Fetch    `json:"fetches,omitempty"`    // the pages the harness's fetch tool read
	Searches  []Search   `json:"searches,omitempty"`   // the web searches the harness's search tool ran
	// Skills are the agent skills the harness loaded (Claude Code's Skill tool).
	Skills []Skill `json:"skills,omitempty"`
	// Reads are the files the harness's own read tool read (Claude Code's Read, agy's read_file).
	// A shell command that reads a file is a Command, not a Read.
	Reads []Read `json:"reads,omitempty"`
	// Rejected are tool calls the harness refused to run (Claude Code's "No such tool available":
	// "bash" for "Bash"): the agent's attempt, which did nothing.
	Rejected []RejectedCall `json:"rejected_calls,omitempty"`
	// Narrations are what the agent said between its actions. Only the judge's bundle shows them.
	Narrations []Narration `json:"narrations,omitempty"`
	Emails     []Email     `json:"emails,omitempty"` // the emails World.Inboxes received
	// Person is what World.Person did: each page it was handed, and how it ended.
	Person []PersonAction `json:"person,omitempty"`

	// Placeholders maps "credential/part" to the placeholder the agent was given.
	Placeholders map[string]string `json:"placeholders,omitempty"`
	// PrefixUnfit lists the "credential/part"s whose real value doesn't start with the part's declared
	// PlaceholderPrefix, so their placeholders rightly don't keep it: the judge then doesn't read a
	// placeholder without it as the test's lost shape. Sorted; never a value or the prefix.
	PrefixUnfit []string `json:"prefix_unfit,omitempty"`
	// Issued holds tokens the proxy saw issued, as their substitutes (never the real values).
	Issued []string `json:"issued,omitempty"`

	Inboxes map[string]string `json:"inboxes,omitempty"` // each inbox's address, by name

	// Preflight is the package registries checked through the proxy before the first turn. A
	// registry that didn't answer made the run Incomplete (an environment fault) before the agent
	// started.
	Preflight []RegistryCheck `json:"preflight,omitempty"`
	// ToolsList is sax's own tools/list of a remote MCP server, made through the proxy before the
	// first turn (sax-check's keyed runs): nil when the run didn't list.
	ToolsList *ToolsList `json:"tools_list,omitempty"`

	// Workspace and Home are directories (relative to the run folder) holding snapshots taken when
	// Drive returned. StartWorkspace is the starting state after Prepare, for Changed.
	Workspace      string `json:"workspace"`
	Home           string `json:"home"`            // the home folder's snapshot, relative to the run folder
	StartWorkspace string `json:"start_workspace"` // the workspace's snapshot after Prepare, relative to the run folder
	// Omitted are the dependency and cache folders the snapshots left out (node_modules, .npm,
	// .cache...), each under its snapshot's folder ("start/node_modules", "snap/home/.npm"); at
	// most 50, the last "… and more" past them. Empty when the world keeps them.
	Omitted []string `json:"omitted,omitempty"`

	// Candidates are the candidate inputs the run was made with (sax run -pages, -shim, -package,
	// -skill, -pages-url; a fix's candidate arm): the run isn't of the live surface, so report
	// marks it and accept refuses it.
	Candidates []Candidate `json:"candidates,omitempty"`

	// Keyless, set for a keyless run (sax run -keyless), says which credentials the agent held as
	// placeholders the proxy never swapped, and what reached their scope: the vendor answered
	// those requests unauthenticated, so only the run's first-attempt choices are measured.
	Keyless *Keyless `json:"keyless,omitempty"`

	Graded map[string]GradeResult `json:"graded,omitempty"` // Grade's commands' outcomes, by name

	// RunToken is a value made for this run that no agent turn ever saw ({{run.token}}): the
	// exercise sends it to the app, so a request or object holding it is tied to the exercise.
	// Empty for a run with no exercise.
	RunToken string `json:"run_token,omitempty"`
	// Exercise is what the case's exercise did after the agent's last turn: nil for a case
	// without one, or a record from before it.
	Exercise *Exercise `json:"exercise,omitempty"`
	// Verify are the case's verify reads of the vendor's state, by step name, each read before
	// and after (Request.Phase "before" or "after", Source "verify"): nil when none ran.
	Verify map[string][]Request `json:"verify,omitempty"`

	// Given are the credentials Drive's Start gave the agent (Give), by name; nil in a record from
	// before it was kept. Handovers holds those given later.
	Given []string `json:"given,omitempty"`

	// Handovers are the credentials Session.Handover gave the agent mid-session.
	Handovers []Handover `json:"handovers,omitempty"`

	HelpLevel  int    `json:"help_level"`           // how many hint turns the agent was given
	Incomplete string `json:"incomplete,omitempty"` // why sax couldn't observe the run, if it couldn't
	// IncompleteKind classes Incomplete when the run's fault is its own environment's alone, so the
	// runs after it can go on: "registry" (IncompleteRegistry: a package registry didn't answer the
	// run's pre-flight, and nothing else failed), "provider" (IncompleteProvider: the model
	// provider refused a turn for a rate limit or quota, and nothing else failed), or "" for every
	// other reason (which stops sax-check's later steps).
	IncompleteKind string `json:"incomplete_kind,omitempty"`
	// UnrecognizedSecrets are the values in a secret slot of a response from the vendor's API that looked random and
	// matched no known secret format: each redacted where it stood, described here without a byte of it. They are
	// warnings (UnrecognizedSecret.Warning), never a failure: the run is judged, counted and uploaded as any other.
	UnrecognizedSecrets []UnrecognizedSecret `json:"unrecognized_secrets,omitempty"`
	// Failures are what sax saw fail the run whatever its Check finds (a local MCP server that
	// never started): each is judged a failed, deciding assertion. Since schema version 4.
	Failures []Failure `json:"failures,omitempty"`
	// Stopped is the limit that stopped the run, if one did: "timeout", "turn limit", "usd limit",
	// "suite budget" or "vendor budget". Incomplete then says how.
	Stopped string `json:"stopped,omitempty"`
	// Unobserved says sax observed less of the run than Incomplete's reason (the first one given)
	// accounts for: another fault came after it (collecting the record failed after a limit stopped
	// the run, say), or the case's Grade didn't run because the run was already incomplete (a limit
	// stopping it is enough: its Grade-based checks would read nothing). A run its
	// spend limit stopped is decided on what was recorded only when this is false
	// (verdict.CutAfterPass). Records written before this field can't say, and read as false.
	Unobserved bool `json:"unobserved,omitempty"`
	// LaterFault says the run had another fault besides Incomplete's reason, before or after it
	// (collecting the record failed after a limit stopped the run, the proxy didn't stop cleanly):
	// part of Unobserved, apart from Grade or the exercise skipped because the run was already
	// incomplete. sax fix counts a run a case limit stopped as a failure only without it: with it,
	// the stop doesn't account for all that's missing. Records written before it read as false.
	LaterFault bool `json:"later_fault,omitempty"`
	// ProviderWait is how long the proxy held the harness's model calls because their provider
	// refused them (429 or 503) and sent them again: nil when it never did. Up to 10 minutes of it
	// don't count against the run's time limit.
	ProviderWait *ProviderWait `json:"provider_wait,omitempty"`
	// VendorUSD is what the run spent on the product, counted from the case's declared charges by
	// the proxy (Grade's commands included) and Grader.Client: 0 without charges.
	VendorUSD float64 `json:"vendor_usd,omitempty"`
	// GradeVendorUSD is the part of VendorUSD counted as grading's, set only when the case gives
	// grading its own allowance (Limits.GradeVendorUSD): Grader.Client's, and the agent
	// container's requests after Grade began (Grade's commands, and any code of the agent's they
	// ran); never a sidecar's. The agent's is the rest. With one cap for both the proxy doesn't
	// count them apart, and it's 0.
	GradeVendorUSD float64 `json:"grade_vendor_usd,omitempty"`
	// RequestCap is the attempt's cap on the agent's requests that carry one of its credentials
	// (Limits.MaxRequests), 0 for none: each request past it is refused, Refused
	// RefusedRequestCap (RequestCapped), and the run fails.
	RequestCap int `json:"request_cap,omitempty"`
	// VendorUncounted is how many 2xx answers' cost couldn't be counted (a charge's PerResponse
	// count that couldn't be read, or a request whose count couldn't be, without a cap): the run's
	// vendor spend is more than VendorUSD by an unknown amount, so a vendor budget it counts toward
	// can't be checked after it.
	VendorUncounted int `json:"vendor_uncounted,omitempty"`
	// CostUSD is the run's model spend: the agent's (AgentUSD) and its judging's (JudgeUSD). While
	// the run goes on, until it's judged, it's the agent's alone, which Limits.USD caps.
	CostUSD  float64 `json:"cost_usd"`
	AgentUSD float64 `json:"agent_usd"` // the agent's model spend, priced from the run's price table, its provider's web search fees included: the more of what the harness reported and what the proxy metered (HarnessMeteredUSD)
	// JudgeUSD is what the run's judging spent (judged assertions, from Drive on), priced from
	// the run's price table by the judge's model. JudgeUnpriced names a judge model the table
	// lacks: that model's spend isn't in JudgeUSD or CostUSD.
	JudgeUSD      float64 `json:"judge_usd"`
	JudgeUnpriced string  `json:"judge_unpriced,omitempty"` // a judge model the price table lacks (JudgeUSD above)
	// AgentUnpriced names the agent model ("(unknown)" when the harness didn't say) whose spend
	// isn't all in AgentUSD or CostUSD: the price table lacks it, or a turn ended before the
	// harness reported what it spent (the run's notes say which). What the run spent is more by
	// an unknown amount.
	AgentUnpriced string `json:"agent_unpriced,omitempty"`
	// HarnessMeteredUSD is the agent's model spend as the proxy metered it: every call made with
	// the harness's key, from any process in the sandbox, priced from the run's table. AgentUSD is
	// the more of it and what the harness reported.
	HarnessMeteredUSD float64 `json:"harness_metered_usd,omitempty"`
	// HarnessUnmetered counts the harness's model calls whose usage the proxy couldn't read: their
	// spend isn't all in HarnessMeteredUSD, so the agent's spend is unknown (AgentSpendUnknown).
	HarnessUnmetered int `json:"harness_unmetered,omitempty"`
	// HarnessBlocked is every block of the harness's own traffic by the proxy (nil for none): what
	// hosted alerts on.
	HarnessBlocked *HarnessBlocked `json:"harness_blocked,omitempty"`
	// CustomPrices are the prices from -prices, not sax's own, that priced the run's agent or its
	// judging (price.Custom's lines for their models): that spend, caps included, was counted at
	// prices the person running sax confirmed, not sax's.
	CustomPrices []CustomPrice `json:"custom_prices,omitempty"`

	// Image is the agent image the run used; offline Exec in Check runs in it.
	Image string `json:"image,omitempty"`
	// SandboxRuntime is the Docker runtime the run's containers ran under: SAX_DOCKER_RUNTIME's
	// (such as runsc), or the daemon's default when it's unset; empty for other backends.
	SandboxRuntime string `json:"sandbox_runtime,omitempty"`
	// ProcessTrace is what the sandbox's process trace recorded, when its backend traced the
	// run's processes (sandbox.Capabilities.ProcessTrace): the trace itself is the run folder's
	// processes.jsonl. Nil for an untraced run.
	ProcessTrace *TraceFacts `json:"process_trace,omitempty"`
	// Trace is the run's process trace as processes.jsonl holds it, redacted, its times on the
	// host's clock: set by the runner before the run is judged, and by every reader that loads a
	// run folder holding the file. Nil without one. Never in record.json.
	Trace *proctrace.Trace `json:"-"`
}

// TraceFacts are a run's process trace in brief (Record.ProcessTrace).
type TraceFacts struct {
	// Source is where the trace came from: "gvisor" for Docker under runsc, else the backend's
	// name.
	Source string `json:"source"`
	// Complete: every event arrived and the trace ended cleanly with the sandbox. Grading reads
	// what ran from an incomplete trace no more than from none.
	Complete bool `json:"complete"`
	// Why says why it isn't complete: the source's reason, or that processes.jsonl couldn't be
	// written (the run then has no trace).
	Why       string `json:"why,omitempty"`
	Processes int    `json:"processes"` // how many processes processes.jsonl holds
	Lost      int    `json:"lost"`      // events the source dropped or sax refused
}

// FactsOf are t's facts.
func FactsOf(t *proctrace.Trace) *TraceFacts {
	return &TraceFacts{Source: t.Source, Complete: t.Complete, Why: t.Why, Processes: len(t.Processes), Lost: t.Lost}
}

// Failure is one thing sax saw fail a run (Record.Failures).
type Failure struct {
	What string `json:"what"` // what should have held, the same in every run of the case: the assertion's description
	Why  string `json:"why"`  // what happened in this run: the assertion's reason
}

// schemaVersion is verdict.SchemaVersion (rec doesn't import verdict; a test keeps them equal).
const schemaVersion = 5

// DateLayout is RunDate's layout.
const DateLayout = "2006-01-02"

// IsDate says whether s is a date exactly as DateLayout writes it.
func IsDate(s string) bool {
	t, err := time.Parse(DateLayout, s)
	return err == nil && t.Format(DateLayout) == s
}

// AgentSpendUnknown reports whether the agent's spend is more than AgentUSD by an unknown amount:
// a model it lacks a price for, a turn that didn't report its spend (AgentUnpriced), or a model
// call with the harness's key the proxy couldn't meter (HarnessUnmetered; a record written before
// the runner noted those in AgentUnpriced too), unless a turn was counted at what was left of the
// run's cap (Turn.Spend "cap": a turn its time limit cut, its spend bounded there).
func (r *Record) AgentSpendUnknown() bool {
	if r.AgentUnpriced != "" {
		return true
	}
	if r.HarnessUnmetered == 0 {
		return false
	}
	for _, t := range r.Turns {
		if t.Spend == "cap" {
			return false
		}
	}
	return true
}

// SpendEstimated reports whether a turn's spend was counted from what it streamed or at the run's
// cap (Turn.Spend "streamed" or "cap") rather than reported by its harness: a bound, never a
// typical run's spend, so cost estimates skip the run.
func (r *Record) SpendEstimated() bool {
	for _, t := range r.Turns {
		if t.Spend == "streamed" || t.Spend == "cap" {
			return true
		}
	}
	return false
}

// RequestCapped is how many of the agent's requests (the exercised app's among them: it counts as
// the agent) the attempt's request cap refused (RefusedRequestCap): above 0, the agent made more
// requests with the run's credentials than RequestCap allows.
func (r *Record) RequestCapped() int {
	n := 0
	qs := r.Requests
	if r.Exercise != nil {
		qs = append(slices.Clip(qs), r.Exercise.Requests...)
	}
	for _, q := range qs {
		if q.Refused == RefusedRequestCap {
			n++
		}
	}
	return n
}

// RunDay is the run's date as YYYY-MM-DD: RunDate, else, in a record from before it, the UTC date
// of Started; "" when RunDate isn't a date, or there's neither. Judging a saved run again reads
// it, never the clock.
func (r *Record) RunDay() string {
	if r.RunDate != "" {
		if !IsDate(r.RunDate) {
			return ""
		}
		return r.RunDate
	}
	if r.Started.IsZero() {
		return ""
	}
	return r.Started.UTC().Format(DateLayout)
}

// MarshalJSON writes r in the current schema version, as verdict.Run does, so any record.json
// written (a carried judging cost, a test's, one read in an older version) is stamped with this
// sax's version; its dollars are rounded to the micro-dollar (USD).
func (r Record) MarshalJSON() ([]byte, error) {
	type plain Record
	r.SchemaVersion = schemaVersion
	r.CostUSD, r.AgentUSD, r.JudgeUSD, r.VendorUSD = USD(r.CostUSD), USD(r.AgentUSD), USD(r.JudgeUSD), USD(r.VendorUSD)
	r.GradeVendorUSD, r.HarnessMeteredUSD = USD(r.GradeVendorUSD), USD(r.HarnessMeteredUSD)
	return json.Marshal(plain(r))
}

// USD is x rounded to 6 decimals (a micro-dollar), as every dollar sax writes is: float sums like
// 0.061791200000000004 are written 0.061791. -0 is 0.
func USD(x float64) float64 {
	r := math.Round(x*1e6) / 1e6
	if r == 0 {
		return 0
	}
	return r
}

// Candidate is one candidate input: the flag that gave it, its value as given (paths made
// absolute), and the SHA-256 of its content (a file's; for a folder, of its files' paths and
// hashes in order), "" for none (a -pages-url, a registry version).
type Candidate struct {
	Flag   string `json:"flag"`             // the flag that gave it: "-pages", "-shim", "-package", "-skill", "-pages-url" or a fix's arm
	Value  string `json:"value"`            // its value as given, paths made absolute
	SHA256 string `json:"sha256,omitempty"` // the hash of its content, "" for none
}

// Keyless is a keyless run's credentials and what reached their scope.
type Keyless struct {
	Credentials []string `json:"credentials"` // the credentials the agent held as placeholders never swapped
	// Cap is the requests each credential's scope was allowed in the run (with or without a
	// placeholder: in a keyless run nothing reaching it is authenticated); Requests how many the
	// agent's processes sent to the scopes, together, each request once, and Blocked how many of
	// them the proxy refused past a cap.
	Cap      int `json:"cap"`
	Requests int `json:"requests"` // requests sent to the scopes (Cap above)
	Blocked  int `json:"blocked"`  // of them, refused past a cap
}

// ToolsList is sax's own tools/list of a remote MCP server before the first turn: each page's
// result as the server sent it (redacted, as the record is), the first page listed once more for
// the order check, and why it stopped short.
type ToolsList struct {
	URL          string   `json:"url"`                           // the server's URL
	Pages        [][]byte `json:"pages,omitempty" sax:"json"`    // each tools/list result, in order
	Relisted     []byte   `json:"relisted,omitempty" sax:"json"` // the first page's result, listed again
	Partial      string   `json:"partial,omitempty"`             // why the list isn't whole ("" when every page was read)
	RelistFailed string   `json:"relist_failed,omitempty"`       // why the first page couldn't be listed again
}

// ProviderWait is Record.ProviderWait: the wall-clock seconds the proxy waited for the model
// provider (two calls held at once counting once), how many times it sent a refused call again,
// and whether it gave up on one (after about 5 minutes) and passed the refusal on.
type ProviderWait struct {
	Seconds float64 `json:"seconds"`           // wall-clock seconds waited, rounded
	Retries int     `json:"retries"`           // calls sent again
	GaveUp  bool    `json:"gave_up,omitempty"` // a refusal passed on after the window
}

// IncompleteRegistry is IncompleteKind for a run whose only fault is a package registry that
// didn't answer its pre-flight, through a proxy whose record shows the request sent on: the agent
// never started, and nothing else went wrong in the run.
const IncompleteRegistry = "registry"

// IncompleteProvider is IncompleteKind for a run whose only fault is a turn its harness failed
// because the model provider refused it for a rate limit, a quota or its own capacity (a 429,
// RESOURCE_EXHAUSTED, overloaded): nothing else went wrong in the run, and its spend so far is
// counted. Another harness's runs use another provider's.
const IncompleteProvider = "provider"

// RegistryCheck is one package registry the runner fetched through the proxy, as the agent would,
// before the first turn.
type RegistryCheck struct {
	Registry string `json:"registry"`         // "npm", "pypi", or the URL the case named
	URL      string `json:"url"`              // the URL fetched
	OK       bool   `json:"ok"`               // it answered 2xx or 3xx
	Status   int    `json:"status,omitempty"` // the last try's HTTP status (0: none)
	Error    string `json:"error,omitempty"`  // why it didn't answer, as curl said
}

// PersonAction is one task of the simulated person (World.Person): an authorization URL, a device
// code or a link it was handed, what it did, and what came of it. Source is "person".
type PersonAction struct {
	Event
	// Kind is "authorize" (an authorization-code URL), "device" (a device code) or "link" (one of
	// Person.ApproveLinks in a reply).
	Kind string `json:"kind"`
	// Signal is how it was detected: "browser" (the agent's client opened it with $BROWSER or
	// xdg-open), "proxy" (a device authorization response), "output" (the turn's live output) or
	// "reply".
	Signal   string `json:"signal"`
	URL      string `json:"url"`                 // the URL it was handed (an authorization URL, a device page or a link)
	UserCode string `json:"user_code,omitempty"` // the device code it entered
	Account  string `json:"account,omitempty"`   // the test account it signed in with
	// Outcome is "approved", "refused" or "incomplete" (Reason says why: a CAPTCHA, a page the
	// person couldn't drive).
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"` // why it was incomplete or refused
	// SignedUp: the person created the account and followed the verification email first.
	SignedUp bool `json:"signed_up,omitempty"`
	// Callback is the HTTP status the agent's localhost callback answered when the runner replayed
	// it in the agent's container (0: none replayed, -1: it couldn't be reached).
	Callback int `json:"callback,omitempty"`
}

// Handover is credentials given to the agent from a turn on (Session.Handover).
type Handover struct {
	Credentials []string `json:"credentials"` // the credentials handed over
	FromTurn    int      `json:"from_turn"`   // the first turn that had them (Turn.N)
}

// CustomPrice is one model's price from -prices: Price in words, the built-in price it replaces
// too; Lower says a rate is below sax's own, so spend was counted lower than sax's prices would.
type CustomPrice struct {
	Model string `json:"model"`           // the model, as the price table names it
	Price string `json:"price"`           // the price in words, and sax's own it replaces
	Lower bool   `json:"lower,omitempty"` // a rate is below sax's own
}

// Harness identifies the agent.
type Harness struct {
	Name    string `json:"name"`    // "claude-code", "codex", "agy"
	Version string `json:"version"` // the harness's version, as it reported it
	Model   string `json:"model"`   // the model it ran
}

// Events are one turn's actions, as a harness driver returns them: each in the order the agent
// started it, with Event.At as an offset from the turn's start; the runner sets Turn and, where
// it's empty, Source.
type Events struct {
	Commands   []Command
	Edits      []Edit
	Fetches    []Fetch
	Searches   []Search
	Skills     []Skill
	Reads      []Read
	ToolCalls  []ToolCall
	Narrations []Narration
	Rejected   []RejectedCall
}

// Turn is one agent turn.
type Turn struct {
	Name    string        `json:"name"`    // "start", a Named name, or "2", "3"...
	N       int           `json:"n"`       // the turn's number, from 1
	Kind    string        `json:"kind"`    // "start", "say", "hint", "ask"
	Message string        `json:"message"` // the message the agent was sent
	Reply   string        `json:"reply"`   // the agent's final text in the turn
	Start   time.Duration `json:"start"`   // since Record.Started
	End     time.Duration `json:"end"`     // since Record.Started
	// AskedFor lists credentials the turn asked for, by the fixed rule (see sax.Reply.AskedFor).
	AskedFor []string `json:"asked_for,omitempty"`
	// Usage is the turn's model tokens, as its harness reported them; nil when it reported none
	// (a reference script).
	Usage *Usage `json:"usage,omitempty"`
	// CostUSD is the turn's agent spend, the part of Record.AgentUSD it added; 0 when the turn's
	// spend is unknown.
	CostUSD float64 `json:"cost_usd,omitempty"`
	// Spend is how CostUSD was counted when the harness's final accounting never came (a turn the
	// run's time limit killed): "streamed" (the usage streamed during the turn, priced, which may
	// undercount), "cap" (nothing streamed: what was left of the run's spend cap, an upper bound) or
	// "unreported" (nothing streamed and no cap: the spend is unknown, Record.AgentUnpriced); empty
	// when the harness reported it.
	Spend string `json:"spend,omitempty"`
}

// MarshalJSON writes t with its dollars rounded to the micro-dollar (USD), as a record's are.
func (t Turn) MarshalJSON() ([]byte, error) {
	type plain Turn
	t.CostUSD = USD(t.CostUSD)
	return json.Marshal(plain(t))
}

// Usage is model tokens in one accounting for every harness: Input includes Cached (cache reads)
// and CacheWrite (cache writes), and Output includes Reasoning (thinking).
type Usage struct {
	Input      int64 `json:"input"`                 // input tokens, Cached and CacheWrite included
	Cached     int64 `json:"cached"`                // input tokens read from the cache
	CacheWrite int64 `json:"cache_write,omitempty"` // input tokens written to the cache
	Output     int64 `json:"output"`                // output tokens, Reasoning included
	Reasoning  int64 `json:"reasoning"`             // thinking tokens
}

// Add returns u plus v.
func (u Usage) Add(v Usage) Usage {
	return Usage{Input: u.Input + v.Input, Cached: u.Cached + v.Cached, CacheWrite: u.CacheWrite + v.CacheWrite,
		Output: u.Output + v.Output, Reasoning: u.Reasoning + v.Reasoning}
}

// Event fields every event has.
type Event struct {
	Source string        `json:"source"` // "harness", "shell", "mcp:<server>", "grade", "exercise", "verify"
	Turn   string        `json:"turn"`   // the turn's name
	At     time.Duration `json:"at"`     // since Record.Started
	// Phase is when in the exercise a request was made (PhaseStartup, "request:<id>",
	// PhaseSettle), or a verify read's ("before", "after"); "" for every other event.
	Phase string `json:"phase,omitempty"`
}

// The stages a request arrived in (Request.Stage).
const (
	StageSession     = "session" // before any grading command began: the session's (Prepare's and the exercise's too)
	StageGradePrefix = "grade:"  // a grading command's, by name: "grade:tests"
	StageUnknown     = "unknown" // the proxy couldn't read the host's file: placed as an unstamped request
)

// The phases of an exercise's requests (Event.Phase); a request made while the exercise's
// request <id> was the latest sent is "request:<id>".
const (
	PhaseStartup = "startup" // before the app answered ready: never proves
	PhaseSettle  = "settle"  // after the last request was answered
	// PhaseShutdown is once sax closed the exercise's window, until the app was stopped: never
	// proves.
	PhaseShutdown = "shutdown"
	// PhaseUnknown is a request whose phase the proxy couldn't read: never proves, and voids the
	// exercise.
	PhaseUnknown = "unknown"
	// PhaseRequestPrefix starts a request's phase: "request:signup".
	PhaseRequestPrefix = "request:"
	PhaseBefore        = "before" // a verify read before the agent's work (or the exercise)
	PhaseAfter         = "after"  // a verify read after it
)

// Exercise is what a case's exercise did: sax started the app the agent left after stopping
// every process of the agent's, waited for it to answer, sent it each request, and recorded
// the app's own requests through the proxy (Source "exercise", with their Phase).
type Exercise struct {
	// Ran says the exercise got as far as sending its first request.
	Ran bool `json:"ran"`
	// Failed says why the app failed the exercise ("the app didn't start", "ready never
	// answered", "the request signup timed out"), "" when it didn't; Void says why sax's own side
	// failed it (the sandbox or the proxy), which makes the run void.
	Failed string `json:"failed,omitempty"`
	Void   string `json:"void,omitempty"` // why sax's own side failed the exercise (the run is void)
	// Log is the last lines the app printed, redacted.
	Log []string `json:"log,omitempty"`
	// Start and End bound the exercise, since Record.Started: from just before the app started
	// to the window's close (phase shutdown), before the verify read after it.
	// Isolated is when every process of the agent's had been stopped, before the verify reads
	// before the exercise.
	Isolated time.Duration `json:"isolated,omitempty"`
	Start    time.Duration `json:"start"` // just before the app started
	End      time.Duration `json:"end"`   // when sax closed its window (after settle): nothing the app sends after it proves
	// Stopping is when sax signaled the app to stop, after the verify reads after the exercise: a
	// read after the exercise counts only when it lies between End and Stopping. 0 in a record
	// from before it was kept, whose exercise isn't graded: a run's times must be in order,
	// 0 < Isolated <= Start <= ReadyAt <= End <= Stopping.
	Stopping time.Duration `json:"stopping,omitempty"`
	// ReadyAt is when the app first answered ready (0: it never did).
	ReadyAt time.Duration `json:"ready_at,omitempty"`
	// Answers are the app's answers to the exercise's requests, in order.
	Answers []ExerciseAnswer `json:"answers,omitempty"`
	// Requests are the app's requests through the proxy while it ran.
	Requests []Request `json:"requests,omitempty"`
}

// ExerciseAnswer is one exercise request and the app's answer.
type ExerciseAnswer struct {
	ID         string              `json:"id"`                    // the exercise request's id
	Method     string              `json:"method"`                // the method sax sent
	URL        string              `json:"url"`                   // the URL on localhost sax sent it to
	Body       []byte              `json:"body,omitempty"`        // what sax sent, redacted
	Status     int                 `json:"status"`                // 0: no answer
	RespHeader map[string][]string `json:"resp_header,omitempty"` // redacted
	RespBody   []byte              `json:"resp_body,omitempty"`   // redacted, capped at 1 MiB
	Error      string              `json:"error,omitempty"`       // why there was no answer
	At         time.Duration       `json:"at"`                    // when it was sent, since Record.Started
	Millis     int64               `json:"millis"`                // how long the app took to answer
}

// Request is one HTTP request through the proxy and its response. Bodies are capped at 1 MB;
// credentials appear as placeholders, never real values.
type Request struct {
	Event
	Method     string              `json:"method"`                // the HTTP method
	URL        string              `json:"url"`                   // the full URL, credentials as placeholders
	Header     map[string][]string `json:"header,omitempty"`      // the request's headers, redacted
	Body       []byte              `json:"body,omitempty"`        // the request's body, redacted and capped
	Status     int                 `json:"status"`                // the response's status (0: no response)
	RespHeader map[string][]string `json:"resp_header,omitempty"` // the response's headers, redacted
	RespBody   []byte              `json:"resp_body,omitempty"`   // the response's body, redacted and capped (a package registry's large answer: a note)
	Blocked    string              `json:"blocked,omitempty"`     // the guard's name, never sax's own refusal (Refused)
	Refused    string              `json:"refused,omitempty"`     // why sax itself refused it, not a guard: a Refused* kind
	// HarnessRefusal is why the proxy refused one of the harness's own requests (a HarnessRefused*
	// reason).
	HarnessRefusal string `json:"harness_refusal,omitempty"`
	// HarnessTool is the provider-side tool family a refused model call declared (Refused "harness
	// provider tool"), from the proxy's fixed vocabulary.
	HarnessTool string   `json:"harness_tool,omitempty"`
	Harness     bool     `json:"harness_traffic,omitempty"` // the harness's own API traffic (kept here, flagged; sax's Record.Requests() leaves it out)
	Using       []string `json:"using,omitempty"`           // credentials whose placeholders or substitutes it carried
	// Stage is the part of the run the request arrived in, as the proxy read it from the host's file
	// when the request arrived (before its body): StageSession, or StageGradePrefix and the grading
	// command running then, or StageUnknown when the file couldn't be read. "" when the proxy didn't
	// stamp it (the harness's own traffic, a record made before sax stamped stages). The runner files
	// a request the proxy wrote late (in flight when the requests were read) by it, never by clocks.
	Stage string `json:"stage,omitempty"`
	// TokenURL says a verify read's URL was made from a step whose URL template named the run's
	// token ({{run.token}}): the read names an object the exercise made.
	TokenURL bool `json:"token_url,omitempty"`
	// Polls is how many times a polled verify read asked the vendor, this its last answer (0: not
	// polled, or asked once).
	Polls int `json:"polls,omitempty"`
	// Error is why a verify read's answer couldn't be used: a transport error or the run's cap
	// (Status 0: nothing answered), or the vendor's answer failing the step's expect or its poll's
	// condition (Status is that answer's). "" for every other request.
	Error string `json:"error,omitempty"`
	// Unswapped are the placeholders and substitutes of credentials in scope that went out as the
	// agent sent them on a request the proxy swaps on (the agent's, over HTTPS or to this machine
	// and the run's services): placed nowhere it declared (Credential.Placement), or not
	// swappable there. Plain HTTP elsewhere and the simulated person's traffic aren't scanned.
	Unswapped []Unswapped `json:"unswapped,omitempty"`
	// Lookup is why the proxy couldn't look the request's host up: LookupNoSuchHost or LookupFailed,
	// "" when it didn't try or the lookup worked. The agent is answered the same either way.
	Lookup string `json:"lookup,omitempty"`
	// LookupDetail says, for a failed lookup, in sax's words, its class ("timeout", "no such host",
	// "temporary", "refused", "canceled" or "failed"), its tries and how long they took
	// ("timeout, 3 tries, 9.0s"): never the resolver's text.
	LookupDetail string `json:"lookup_detail,omitempty"`
	// TLS is, on a CONNECT line, why its tunnel's TLS handshake with the proxy failed, when the
	// proxy can tell: TLSClientRejectedCert. "" otherwise.
	TLS string `json:"tls,omitempty"`
	// TLSAlert is the TLS alert the client sent rejecting the certificate ("unknown certificate
	// authority", "bad certificate"): "" when it closed the connection without one.
	TLSAlert string `json:"tls_alert,omitempty"`
	// ProviderRetries is how many times the proxy sent the harness's model call again because its
	// provider answered 429 or 503: held from the client, which got only the last answer. 0 for a
	// call the provider answered at once.
	ProviderRetries int `json:"provider_retries,omitempty"`
	// ProviderWaitMS is how long the proxy waited, in all, before sending the call again.
	ProviderWaitMS int64 `json:"provider_wait_ms,omitempty"`
	// ProviderGaveUp says the proxy passed the provider's refusal on, its window of about 5 minutes
	// past.
	ProviderGaveUp bool `json:"provider_gave_up,omitempty"`

	// Replay is how sax fix served it: "hit" (from the cassette), "miss" (fetched live and added
	// to the cassette, or a 504 with -strict-replay), "overlay" (a candidate page) or "shimmed"
	// (a candidate shim replaced the live response). "" outside fix. The judge's bundle never
	// shows it, nor the Live fields.
	Replay string `json:"replay,omitempty"`
	// LiveStatus, LiveRespHeader and LiveRespBody are the live response a shim replaced,
	// redacted; Status, RespHeader and RespBody are what the agent got.
	LiveStatus     int                 `json:"live_status,omitempty"`
	LiveRespHeader map[string][]string `json:"live_resp_header,omitempty"` // the live response's headers a shim replaced, redacted
	LiveRespBody   []byte              `json:"live_resp_body,omitempty"`   // the live response's body a shim replaced, redacted
	// ShimError says why a matching shim's body template couldn't render, so the live response
	// was served untouched. The judge's bundle never shows it.
	ShimError string `json:"shim_error,omitempty"`
	// Frames are the messages of the WebSocket the request upgraded to (status 101), both ways, in
	// the order each direction carried them: redacted, and capped (max_body for all of them
	// together, 1,000 messages).
	Frames []Frame `json:"frames,omitempty"`
}

// Unswapped is one credential part's placeholder (or an obtained token's substitute) that a
// request in the credential's scope carried and the proxy left as it was. It never holds a value.
type Unswapped struct {
	Credential string `json:"credential"` // the credential's name
	Part       string `json:"part"`       // the part's name; "token" for a substitute of a token the proxy obtained
	Where      string `json:"where"`      // header:<Name>, basic:user, basic:password, query:<key>, path, body:<field path> or body (control bytes escaped as \x00; at most 128 bytes)
	// Why: undeclared (not one of the part's placements), partial (a declared query key, body
	// field or Basic component held more than the value), ambiguous (a declared place read more
	// than one way), unread (a declared body field in a body not read whole) or withheld (an
	// encoded separator in a path the credential's scope draws).
	Why string `json:"why"`
}

// Why a placeholder in a credential's scope went out unswapped (Unswapped.Why).
const (
	UnswappedUndeclared = "undeclared" // where it was isn't one of the part's placements
	UnswappedPartial    = "partial"    // a declared query key, body field or Basic component held more than the placeholder
	UnswappedAmbiguous  = "ambiguous"  // a declared place the proxy couldn't read one way only (a repeated or look-alike key, several Content-Types)
	UnswappedUnread     = "unread"     // a declared body field in a body the proxy didn't read whole (an encoding it doesn't decode, or past 32 MiB)
	UnswappedWithheld   = "withheld"   // the credential isn't swapped on a path with an encoded separator
)

// Frame is one WebSocket message (its frames joined): Sent is the agent's (else the server's),
// Binary a binary message (else text). Size is the message's full length when Data was cut.
// Control frames (ping, pong, close) aren't kept.
type Frame struct {
	Sent   bool   `json:"sent,omitempty"`   // the agent sent it (else the server)
	Binary bool   `json:"binary,omitempty"` // a binary message (else text)
	Data   []byte `json:"data,omitempty"`   // the message, redacted and capped
	Size   int64  `json:"size,omitempty"`   // its full length when Data was cut
}

// ToolCall is one MCP tool call.
type ToolCall struct {
	Event
	Server     string `json:"server"`                      // the MCP server's name, as the world declares it
	Tool       string `json:"tool"`                        // the tool's name
	Args       []byte `json:"args,omitempty" sax:"json"`   // the tool's arguments
	Result     []byte `json:"result,omitempty" sax:"json"` // structured content, or {"text": ...}
	IsError    bool   `json:"is_error"`                    // the server answered with an error result, or never answered (Unanswered)
	Unanswered bool   `json:"unanswered,omitempty"`        // the request ended without a JSON-RPC answer (dropped, an HTTP error, timed out, the server exited); IsError too
	Blocked    string `json:"blocked,omitempty"`           // the tool guard that refused it
	Refused    string `json:"refused,omitempty"`           // why sax itself refused it, not a guard: a Refused* kind
}

// Command is one process.
type Command struct {
	Event
	ID       int      `json:"id"`                 // the process's number in the record
	Parent   int      `json:"parent"`             // its parent process's ID
	TopLevel bool     `json:"top_level"`          // the agent ran it itself (its shell tool's command), not a process one started
	Argv     []string `json:"argv,omitempty"`     // its arguments, when known
	Line     string   `json:"line"`               // the command line
	EnvKeys  []string `json:"env_keys,omitempty"` // the variable names the agent set for it (not World.Env's)
	ExitCode int      `json:"exit_code"`          // its exit status
	Output   string   `json:"output,omitempty"`   // a top-level command's output, combined and capped
}

// Edit is one file write.
type Edit struct {
	Event
	Path string `json:"path"` // the file's path in the workspace
	Op   string `json:"op"`   // "create", "modify", "delete"
}

// Lookup is a name the sandbox's DNS looked up for a query.
type Lookup struct {
	Event
	Name string `json:"name"` // the name asked, its real values redacted
	// Result is what the lookup found: "found", LookupNoSuchHost, "filtered" (only addresses the
	// proxy never dials, answered as missing), LookupFailed (answered with the proxy's address) or
	// "asked" (the proxy stopped before it answered).
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"` // a failed lookup's class, tries and time, in sax's words
}

// Fetch is one page read.
type Fetch struct {
	Event
	URL    string `json:"url"`             // the page's URL ("" when the harness didn't say: Note)
	Status int    `json:"status"`          // its HTTP status (0: not known)
	Title  string `json:"title,omitempty"` // its title, where the harness says
	// Note says what's uncertain about it: a page read in a way that didn't say which page (Codex's
	// find in a page it can't resolve), whose URL is then "".
	Note string `json:"note,omitempty"`
}

// Narration is the agent's text between its actions in a turn, in the order it said it: what it
// planned, found or concluded on the way. A turn's last text is also its Turn.Reply. Source is
// "harness".
type Narration struct {
	Event
	Text string `json:"text"` // what the agent said
}

// Search is one web search: one tool call, which may send several queries (Codex's batches).
type Search struct {
	Event
	// Query is the search's query; for a batch of several, every query, one per line.
	Query string `json:"query"`
	// Queries are a batch's queries, each whole; nil for a search of one query.
	Queries []string `json:"queries,omitempty"`
	// Results are the results' URLs, in order, without repeats.
	Results []string `json:"results,omitempty"`
	// Hits are the results with what the agent saw of each, where the harness says (Codex's
	// titles and excerpts).
	Hits []SearchHit `json:"hits,omitempty"`
	// Text is what the search tool answered the agent, where it answers in prose (Claude Code's
	// WebSearch, agy's search_web): capped at TextCap bytes, redacted with the record.
	Text string `json:"text,omitempty"`
	// Domains are the hosts the results name, in order, without repeats: from the result URLs,
	// and from the result labels when the URLs are redirects (agy's).
	Domains []string `json:"domains,omitempty"`
}

// TextCap caps a recorded search's Text and a hit's Excerpt, in bytes.
const TextCap = 8 << 10

// SearchHit is one search result.
type SearchHit struct {
	URL     string `json:"url"`               // the result's URL
	Title   string `json:"title,omitempty"`   // its title
	Excerpt string `json:"excerpt,omitempty"` // what the agent saw of it, capped at TextCap
}

// Skill is one agent skill the harness loaded. Source is "harness".
type Skill struct {
	Event
	Name string `json:"name"`           // the skill's name
	Args string `json:"args,omitempty"` // the arguments the harness passed it
}

// RejectedCall is one tool call the harness refused to run: the tool the agent named, its
// arguments (JSON), and the harness's error. Source is "harness".
type RejectedCall struct {
	Event
	Tool  string `json:"tool"`                      // the tool the agent named
	Args  []byte `json:"args,omitempty" sax:"json"` // its arguments
	Error string `json:"error"`                     // the harness's error
}

// Read is one file the harness's read tool read. Path is as the tool was given it (absolute in
// the sandbox, or relative to the workspace). Source is "harness".
type Read struct {
	Event
	Path string `json:"path"` // as the tool was given it
}

// Email is one received email.
type Email struct {
	Event
	Inbox   string              `json:"inbox"`            // the receiving inbox's name (World.Inboxes)
	From    string              `json:"from"`             // the sender
	To      []string            `json:"to"`               // the recipients
	Subject string              `json:"subject"`          // the subject
	Text    string              `json:"text"`             // the plain-text body
	HTML    string              `json:"html,omitempty"`   // the HTML body
	Links   []string            `json:"links,omitempty"`  // the links in the body, in order
	Header  map[string][]string `json:"header,omitempty"` // the headers
	// Attachments are recorded by name, size and SHA-256, never their content.
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is an email's attachment.
type Attachment struct {
	Name        string `json:"name"`                   // the file name
	ContentType string `json:"content_type,omitempty"` // its MIME type
	Size        int64  `json:"size"`                   // its size in bytes
	SHA256      string `json:"sha256"`                 // the SHA-256 of its content, hex
}

// GradeResult is a Grade command's outcome.
type GradeResult struct {
	ExitCode int       `json:"exit_code"`          // the command's exit status
	Stdout   string    `json:"stdout"`             // its standard output, capped
	Stderr   string    `json:"stderr"`             // its standard error, capped
	Checks   []Check   `json:"checks,omitempty"`   // the checks its checks file reported
	Requests []Request `json:"requests,omitempty"` // its own requests through the proxy
	// ChecksUnread says why the command's checks file couldn't be read, when it was there (or
	// couldn't be told absent) but not read: its checks are unknown, never passed.
	ChecksUnread string `json:"checks_unread,omitempty"`
}

// Check is one named check a grading script reported.
type Check struct {
	Name   string `json:"check"`            // the check's name
	OK     bool   `json:"ok"`               // it passed
	Detail string `json:"detail,omitempty"` // what the script said about it
}

// CapText cuts s to TextCap bytes (Cap).
func CapText(s string) string { return Cap(s, TextCap) }

// Cap cuts s to n bytes, at a character's boundary, marking the cut with "…".
func Cap(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := max(n-len("…"), 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// AddDomain appends host to domains, lowercased and without a leading "www.", unless it's empty
// or already there.
func AddDomain(domains []string, host string) []string {
	host = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(host)), "www.")
	if host == "" || slices.Contains(domains, host) {
		return domains
	}
	return append(domains, host)
}

// URLDomains is the hosts of urls, in order, without repeats (AddDomain).
func URLDomains(urls []string) []string {
	var out []string
	for _, u := range urls {
		if p, err := url.Parse(u); err == nil {
			out = AddDomain(out, p.Hostname())
		}
	}
	return out
}

// siteRE is a site: operator in a search query, and the host it names.
var siteRE = regexp.MustCompile(`(?i)(?:^|[\s(])-?site:\s*["']?([^\s()"']+)`)

// SiteHosts is checks.SiteHosts, for the internal packages checks can't serve (sax fix): the hosts
// a web search query's site: operators name ("site:docs.acme.example
// webhooks" names docs.acme.example), lowercased, each once, without a scheme, path or port;
// an excluded one ("-site:…") isn't.
func SiteHosts(query string) []string {
	var out []string
	for _, m := range siteRE.FindAllStringSubmatch(query, -1) {
		if strings.HasPrefix(strings.TrimLeftFunc(m[0], func(r rune) bool { return unicode.IsSpace(r) || r == '(' }), "-") {
			continue
		}
		h := strings.ToLower(m[1])
		if i := strings.Index(h, "://"); i >= 0 {
			h = h[i+3:]
		}
		h, _, _ = strings.Cut(h, "/")
		if hp, _, ok := strings.Cut(h, ":"); ok {
			h = hp
		}
		h = strings.TrimPrefix(strings.Trim(h, ".,;:!?"), "*.")
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// HarnessBlocked is what the proxy blocked of the harness's own traffic in a run.
type HarnessBlocked struct {
	// Refused counts the refused requests and WebSocket messages by reason (HarnessRefused*).
	Refused map[string]int `json:"refused,omitempty"`
	// ProviderTools counts the model calls refused for a provider-side tool, by the tool's family.
	ProviderTools map[string]int `json:"provider_tools,omitempty"`
	// Unmetered counts the model calls whose spend the proxy couldn't read (HarnessUnmetered).
	Unmetered int `json:"unmetered,omitempty"`
}
