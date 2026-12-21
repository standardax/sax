// Package verdict is a judged record's data: what Check concluded, assertion by assertion. Package
// sax produces it; saxtest, the runner and reports read it. Plain data, JSON-serializable.
package verdict

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// Run is one judged record.
type Run struct {
	// SchemaVersion is the run folder's schema version the file was written in (SchemaVersion);
	// a file without one isn't read (CheckFile). Marshaling a Run writes the current one.
	SchemaVersion int         `json:"schema_version,omitempty"`
	Assertions    []Assertion `json:"assertions"`        // every assertion Check made, in order
	Metrics       []Metric    `json:"metrics,omitempty"` // t.Metric values
	Notes         []string    `json:"notes,omitempty"`   // what the run and its judging noted: limits, missing files, disagreements
	// CheckNotes is how many of the first Notes are the judging's own (Check's t.Note lines and
	// the disagreements), which judging the run again replaces.
	CheckNotes int `json:"check_notes,omitempty"`
	// RunPassed is whether the run passed: sax observed all of it (record.json complete), or its
	// spend limit stopped it after its requirements held (CutAfterPass), and every applied,
	// deciding assertion passed (results.Run.Passed's rule). Set by the writers that know
	// the record (the run, judge); nil (left out) where a verdict is written without one. Passed
	// (the method) is the assertions' part alone.
	RunPassed *bool `json:"passed,omitempty"`
	// Incomplete is why the verdict decided nothing, "" when it decided: no deciding assertion of
	// the case's Check applied to the run (a Check that returned before its assertions, a Branch
	// not taken, an Otherwise(nil) taken), or the case wasn't found. Such a run doesn't pass and
	// is left out of pass rates, as a run with an incomplete record is. A case that can't decide
	// isn't incomplete: its Check can make only advising assertions (read from the Check judged on
	// the empty record, as validate reads it, never from the assertions this run made), or none
	// and the suite's Verdicts are both Advise.
	Incomplete string `json:"incomplete,omitempty"`
	// CutAfterPass marks a run its case's spend limit (Limits.USD) stopped after every deciding
	// require had held (CutAfterPass, the function): it went on, and the limit cut it off. It's
	// decided on what was recorded before the cut (observed only until then: its never assertions
	// were watched only that far), so RunPassed says whether it passed. Set by the writers that know
	// the record (the run, judge), as RunPassed is.
	CutAfterPass bool `json:"cut_after_pass,omitempty"`

	// State is the run's state (StatePass, StateFail, StateNotGraded, StateVoid, StateNoVerdict),
	// and StateWhy says why in one line: set by Settle once the record is known, as RunPassed is
	// (which is true only for StatePass). Since schema version 5.
	State string `json:"state,omitempty"`
	// StateWhy is why the run has its State, in one line.
	StateWhy string `json:"state_why,omitempty"`
	// Faults are what went wrong that isn't the product's: the test's own (void: a failed run
	// with one is void) and those shown beside the verdict.
	Faults []Fault `json:"faults,omitempty"`
	// The judge's facts Settle reads. NoKeyedCall names the credentials the case gave that no
	// call of the agent's carried to their scope and got an answer with ("" when the rule doesn't
	// apply: a keyless run, a case whose key is optional, no credential given). AskedForKey names
	// the credential the agent's final reply asked for though it was given. Pick marks a pick
	// run, Keyless a keyless one.
	NoKeyedCall string `json:"no_keyed_call,omitempty"`
	// NoKeyedCallExpected, with NoKeyedCall, says the agent's keyed calls did reach the API, but
	// each that was answered ended in an error the case declares (Case.ExpectErrors) without being
	// the witness of a proving fact that held: the run reached the API, it didn't show the key used
	// for the work.
	NoKeyedCallExpected bool `json:"no_keyed_call_expected,omitempty"`
	// AskedForKey names the credential the agent's final reply asked for though the case gave it.
	AskedForKey string `json:"asked_for_key,omitempty"`
	// ExerciseFailed says why the app the agent built failed the case's exercise (it didn't
	// start, never answered ready, or a request timed out): the run fails.
	ExerciseFailed string `json:"exercise_failed,omitempty"`
	// MissingEvidence says what the case grades that the record doesn't hold ("the case needs an
	// exercise this record doesn't have"): the checks that read it didn't apply, so a run nothing
	// else failed isn't graded.
	MissingEvidence string `json:"missing_evidence,omitempty"`
	// JudgeSameModel says the evidence judge's model is the agent's: each sample is a fresh
	// conversation, which removes shared context but not shared blind spots.
	JudgeSameModel bool `json:"judge_same_model,omitempty"`
	// JudgeRuns are the evidence judge's judgments (a config's criteria), one per criteria text,
	// apart from the assertions they decide (a composite holds several, a Not or a branch's
	// condition one): what a format-2 import replays.
	JudgeRuns []EvidenceRun `json:"judge_runs,omitempty"`
	// RequestCap says the agent passed the attempt's request cap (rec.Record.RequestCap): how
	// many of its requests with the run's credentials the cap refused. The run fails
	// (RequestCapDecides), even after its checks held: only a runaway loop reaches the cap.
	RequestCap string `json:"request_cap,omitempty"`
	// Pick marks a pick run: it has no verdict of its own (StateNoVerdict).
	Pick bool `json:"pick,omitempty"`
	// Keyless marks a keyless run (sax run -keyless): not graded in this version.
	Keyless bool `json:"keyless,omitempty"`
	// ReadyUpToAuth is a keyless use attempt's readiness: what it did before a working key would
	// have mattered (Readiness). Beside the state, never part of it; nil for every other run, a
	// void one, and verdicts from before it.
	ReadyUpToAuth *Readiness `json:"ready_up_to_auth,omitempty"`
	// NoProvingCheck says the case's Check has no deciding requirement that could prove its task
	// on any path (one that reads the reply alone): such a run is never graded pass, and may stand
	// as a reference not graded (ReferencePass). Set by the judge; a verdict from before it lacks
	// it, and isn't a reference unless it passed.
	NoProvingCheck bool `json:"no_proving_check,omitempty"`
	// OutagesMarked says each undecided assertion whose judgment a judge's outage lost carries
	// Assertion.Outage, so the outage (a judge fault) voids only a failure resting on those
	// (judgeOnly). Set by the judge beside a judge fault; a verdict from before it lacks it, and
	// reads as it did then: any undecided failing assertion rests on the outage.
	OutagesMarked bool `json:"outages_marked,omitempty"`
	// ReadyJudgeRuns are the readiness judge's judgments of ReadyUpToAuth's open parts (one per
	// pack it read), apart from JudgeRuns; nil when it wasn't judged, and dropped with the
	// readiness.
	ReadyJudgeRuns []ReadyJudgeRun `json:"ready_judge_runs,omitempty"`

	// ProcessBasis is where the deciding assertions that read the agent's processes (the
	// deliverable's runs, a processes selector) read them from: BasisObserved when every one read a
	// complete process trace, BasisInferred when any read the harness's shell text; "" when none
	// read processes.
	ProcessBasis string `json:"process_basis,omitempty"`
	// Process compares, for a case with a deliverable, what the process trace saw run with what
	// the harness's shell text says ran; nil without a deliverable.
	Process *ProcessCompare `json:"process,omitempty"`
}

// Where an assertion read the agent's processes from (Assertion.Basis, Run.ProcessBasis).
const (
	BasisObserved = "observed" // a complete process trace: what the sandbox's kernel saw run
	BasisInferred = "inferred" // the harness's shell text, as sax parses it
)

// ProcessCompare is the deliverable's runs as the process trace saw them and as the harness's
// shell text reads (Run.Process), so the parser can be measured against the trace.
type ProcessCompare struct {
	// Trace is TraceComplete, TraceNone, or "incomplete: " and why.
	Trace string `json:"trace"`
	// Observed is the trace's answer, nil without a complete trace.
	Observed *DeliverableRuns `json:"observed,omitempty"`
	// Parsed is the shell text's answer.
	Parsed DeliverableRuns `json:"parsed"`
	// Agree: the two answers have as many runs and the same last exit; nil without Observed.
	Agree *bool `json:"agree,omitempty"`
}

// What ProcessCompare.Trace says of the run's process trace.
const (
	TraceComplete = "complete"
	TraceNone     = "none"
)

// DeliverableRuns are the deliverable's runs by one reading: how many, and the last one's exit as
// a shell reports it (128 plus the signal that ended it), nil when none ran or its exit wasn't seen.
type DeliverableRuns struct {
	Runs     int  `json:"runs"`                // how many runs
	LastExit *int `json:"last_exit,omitempty"` // the last one's exit
}

// SchemaVersion is the version of the run folder's files (record.json, verdict.json,
// selection.json, pick.json, classification.json, fix.json, vendor-spend.json) this sax writes, and
// the only one it reads: a file without one, or with an older one, was written by a build from
// before sax's first release, and one with a newer one by a newer sax; CheckFile refuses both. It
// goes up when a field changes meaning or a reader of an older version would misread a newer
// file; a field added alongside the old ones doesn't change it. sax-check's report.json and its
// probe report (probe.json, each peers.json entry) carry it too, read by CheckOptional: they were
// versioned later, so one without it still reads.
const SchemaVersion = 5

// MarshalJSON writes r in the current version: schema_version is always this sax's, whatever
// r.SchemaVersion holds, and each assertion carries its ID and Outcome.
func (r Run) MarshalJSON() ([]byte, error) {
	type plain Run
	r.SchemaVersion = SchemaVersion
	as := make([]Assertion, len(r.Assertions)) // a copy: marshaling never changes the caller's
	for i, a := range r.Assertions {
		a.ID, a.Outcome = AssertionID(a), AssertionOutcome(a)
		as[i] = a
	}
	if r.Assertions != nil {
		r.Assertions = as
	}
	return json.Marshal(plain(r))
}

// Outcomes of an assertion in a run (Assertion.Outcome, report -runs).
const (
	OutcomePass       = "pass"
	OutcomeFail       = "fail"
	OutcomeUndecided  = "undecided"
	OutcomeNotApplied = "not_applied"
)

// AssertionOutcome is a's outcome: not_applied when an enclosing Branch or When arm wasn't
// taken, undecided when a judge gave no verdict, else pass or fail.
func AssertionOutcome(a Assertion) string {
	switch {
	case !a.Applied:
		return OutcomeNotApplied
	case a.Undecided:
		return OutcomeUndecided
	case !a.Pass:
		return OutcomeFail
	}
	return OutcomePass
}

// AssertionID is a short ID for a, the same in every run of the case: its kind, group and
// description hashed (12 hex digits).
func AssertionID(a Assertion) string {
	h := sha256.Sum256([]byte(a.Kind + "\x00" + strings.Join(a.Group, "/") + "\x00" + a.Description))
	return hex.EncodeToString(h[:6])
}

// Sources and roles of an assertion.
const (
	SourceCode   = "code"   // built from the record
	SourceJudged = "judged" // graded by a model (sax.Judge)

	BranchCode   = "code"   // Assertion.BranchBasis: code alone chose whether its arms apply
	BranchJudged = "judged" // a judge graded a condition that chose whether they apply

	RoleDecides = "decides" // counts toward the run's verdict
	RoleAdvises = "advises" // reported only

	RoleByAssertion = "assertion" // the assertion's own role (Decides, Advises)
	RoleByCase      = "case"      // the case's JudgedRole
	RoleBySuite     = "suite"     // the suite's Verdicts
	RoleByDefault   = "default"   // none of them: sax's default, decides
)

// Assertion is one assertion Check made and its verdict.
type Assertion struct {
	ID          string   `json:"id,omitempty"`      // the same in every run of the case (AssertionID); written by Run.MarshalJSON, so empty in memory before it
	Outcome     string   `json:"outcome,omitempty"` // pass, fail, undecided or not_applied (AssertionOutcome); written by Run.MarshalJSON
	Kind        string   `json:"kind"`              // "require", "never"
	Description string   `json:"description"`       // what it states, in words
	Name        string   `json:"name,omitempty"`    // the suite's short name for it (Assertion.As)
	Group       []string `json:"group,omitempty"`   // t.Run names, outermost first
	Branch      []string `json:"branch,omitempty"`  // conditions of the Branch or When arms it sits under
	Applied     bool     `json:"applied"`           // false when an enclosing Branch or When arm wasn't taken
	Holds       bool     `json:"holds"`             // whether the assertion itself held
	Pass        bool     `json:"pass"`              // the verdict: Holds for require, !Holds for never; true when not applied; false when undecided
	Custom      bool     `json:"custom,omitempty"`  // built from Custom, Where or MatchFunc: review the code
	Matched     []Event  `json:"matched,omitempty"` // the events that made it hold (or, under never, break)
	File        string   `json:"file,omitempty"`    // the Check source file it was made in
	Line        int      `json:"line,omitempty"`    // and the line

	Source string `json:"source,omitempty"` // "code" (SourceCode) or "judged" (SourceJudged); "" in older verdicts means code
	Role   string `json:"role,omitempty"`   // "decides" (RoleDecides) or "advises" (RoleAdvises); "" in older verdicts means decides
	// RoleBy is whose setting gave the assertion its role: "assertion" (its own Decides or Advises,
	// a config check's role), "case" (the case's JudgedRole, a config case's verdicts), "suite" (the
	// suite's Verdicts) or "default" (none: sax's default, decides). "" when no setting did: a panic,
	// a run failure or an undecided condition, which decide whatever the settings; and in verdicts
	// written before it.
	RoleBy string `json:"role_by,omitempty"`
	// BranchBasis, on a deciding assertion with a Branch, says who chose whether its arms apply:
	// "judged" (BranchJudged) when a judge graded any of their conditions on this run (for a
	// Switch's arm, its own or an earlier arm's), else "code" (BranchCode). Set whether or not
	// the arms were taken. "" with a Branch means a verdict written before sax recorded it: a
	// judge may have chosen the arm.
	BranchBasis string `json:"branch_basis,omitempty"`

	// Errored: the assertion failed because its check errored (it panicked, or sax saw the run
	// fail: Group RunFailureGroup), not on its answer. Such an assertion decides whatever the
	// suite's Verdicts, and fails a keyless run too.
	Errored bool `json:"errored,omitempty"`

	// Undecided: a judged assertion with no verdict (the judge couldn't be parsed or reached,
	// samples split evenly, or no judge was available: NotJudged). Holds and Pass are false.
	Undecided bool `json:"undecided,omitempty"`
	// NotJudged: no judge was available (saxtest without a stub, offline validation).
	NotJudged bool `json:"not_judged,omitempty"`
	// Outage: an undecided assertion whose judgment a judge's outage lost (sax couldn't reach the
	// judge: Sample.Outage), so an answer might have decided it. A judge's own undecided answer (a
	// tie, an unreadable answer) isn't one. Read only in a verdict with Run.OutagesMarked.
	Outage bool `json:"outage,omitempty"`

	// Reads is what the assertion reads: "vendor_state" (sax's own query of the vendor after the
	// session), "program_output" (the delivered program's output, or the output file a task
	// outcome's run shows it wrote), "judge" (a judge of the deliverable), "workspace" (a file's
	// content or field the agent may have written itself), "declared"
	// (code its author declared proves the outcome), "response" (the vendor's answers to the
	// agent's calls), "exercise_answer" (in a Local case, the exercised app's 2xx answer holding
	// the run's token, on a proving assertion that held on one), "reply" (the agent's replies, or
	// a judge of the conversation), "activity"
	// (that calls, commands or edits happened, or their statuses) or "other". "" in verdicts
	// written before every assertion carried it (only a task outcome's did).
	Reads string `json:"reads,omitempty"`
	// Basis is where it read the agent's processes from, when it read them (the deliverable's
	// runs, a processes selector): BasisObserved or BasisInferred.
	Basis string `json:"basis,omitempty"`
	// Proves is whether the assertion, a requirement of the case's own Check, would prove the
	// case's task was done by holding: it reads the vendor's state, the deliverable or declared
	// code (never a workspace file alone), the vendor's 2xx answer to the agent's request to its
	// API (requests kept with To and OK, read for content; on a run where it held, only when the
	// proxy recorded such an answer from a credential's scope), or, in a one-off case
	// (Case.OneOff), any answer to the agent's calls, and nothing under it can hold without that
	// evidence (never, Not, Absent).
	Proves bool `json:"proves,omitempty"`
	// Witnesses are, for a proving assertion that held, the events that may prove the task it
	// held on: an answer from the vendor's API to a request that may prove (in a case with an
	// exercise, only the exercised app's), a transition's two reads.
	Witnesses []Event `json:"witnesses,omitempty"`

	Reason   string    `json:"reason,omitempty"`   // a judged assertion's reason
	Evidence []string  `json:"evidence,omitempty"` // quotes or event references the judge cited
	Judge    *JudgeRun `json:"judge,omitempty"`    // how a judged assertion was graded
}

// JudgeRun is how a judged assertion was graded: the model and every sample.
type JudgeRun struct {
	Model   string   `json:"model"`            // the judge's model
	Samples []Sample `json:"samples"`          // each grading, in order
	Cached  bool     `json:"cached,omitempty"` // every sample came from the run folder's judgments.json
	// Protocol is, for the evidence judge (criteria), the protocol it judged under: what a
	// replayed sample's samples are bound to.
	Protocol string `json:"protocol,omitempty"`
	// PackSHA256 is, for the evidence judge (criteria), the SHA-256 of the evidence pack it read,
	// as sent.
	PackSHA256 string `json:"pack_sha256,omitempty"`
	// RubricSHA256 is, for the evidence judge, the SHA-256 of its instructions and the rendered
	// rubric it was asked (the criteria, and how they must be cited: an exercise's, a prompt's).
	RubricSHA256 string `json:"rubric_sha256,omitempty"`
}

// EvidenceRun is one evidence judgment: the criteria it judged, under what protocol, over which
// pack and rubric (their SHA-256s, as sent), by which model, and its samples, each sample's cites
// checked (a pass whose cites didn't stand is undecided).
type EvidenceRun struct {
	// Criteria is the criteria's text, as the case gives it.
	Criteria string `json:"criteria"`
	// Protocol is the evidence judge's protocol it judged under (sax.EvidenceProtocol).
	Protocol string `json:"protocol"`
	// PackSHA256 is the SHA-256 of the evidence pack the judge read, as sent.
	PackSHA256 string `json:"pack_sha256"`
	// RubricSHA256 is the SHA-256 of the judge's instructions and the rubric it was asked, as sent.
	RubricSHA256 string `json:"rubric_sha256"`
	// Model is the judge's model.
	Model string `json:"model,omitempty"`
	// Samples are its samples, each one's cites checked (a pass whose cites didn't stand is undecided).
	Samples []Sample `json:"samples"`
}

// Sample is one grading of a rubric. Provider and Model are set for every provider but the
// default (Anthropic), whose samples read as they always have. A decision-only provider gives
// Confidence (max(p, 1-p) for its probability p of a pass) and no Reason. Escalated marks a
// fallback's sample, given because the fast provider wasn't confident enough (or failed a
// deciding assertion, with EscalateOnFail): its Confidence is the fast provider's.
type Sample struct {
	Pass      bool     `json:"pass"`                // the sample passed the rubric
	Undecided bool     `json:"undecided,omitempty"` // the sample gave no verdict
	Reason    string   `json:"reason"`              // the judge's reason
	Evidence  []string `json:"evidence,omitempty"`  // quotes or event references it cited
	// Sections are the bundle sections the sample said its answer rests on (turns, trace, reply,
	// workspace, files): every one that could hold what the rubric asks about. None when the
	// provider names none (a decision-only one), or named one sax doesn't know.
	Sections   []string `json:"sections,omitempty"`
	Provider   string   `json:"provider,omitempty"`   // its provider, "" for Anthropic
	Model      string   `json:"model,omitempty"`      // its model, "" for the default provider's
	Confidence *float64 `json:"confidence,omitempty"` // a decision-only provider's confidence
	Escalated  bool     `json:"escalated,omitempty"`  // a fallback's sample
	// Outage marks an undecided sample the provider couldn't give, sax's side's fault: it couldn't
	// be reached (a network error, a timeout, a 408, 429 or 5xx after its retry), the call was
	// canceled, or the provider refused it (a malformed or oversized request, a revoked or refused
	// key, now or earlier, a retired model). Never set on an answer the model gave, readable or not.
	Outage bool `json:"outage,omitempty"`
	// Parts are a readiness judge's answers, one per open part it was asked ("docs.covers_task"):
	// a readiness sample answers them all at once, and Pass, Evidence and Sections are then unused.
	Parts map[string]PartVote `json:"parts,omitempty"`
}

// PartVote is a readiness judge's answer to one part in one sample.
type PartVote struct {
	Answer string   `json:"answer"`          // "held", "failed" or "abstain"
	Cites  []string `json:"cites,omitempty"` // the readiness pack's IDs it rests on
	Why    string   `json:"why,omitempty"`   // why, in at most 300 characters
	// Invalid says why sax didn't count the vote (a cite the pack doesn't hold, none of the part's
	// kinds): the vote then counts as an abstention.
	Invalid string `json:"invalid,omitempty"`
}

// Event points at one event of the record.
type Event struct {
	Kind  string `json:"kind"`           // "request", "tool_call", "command", "edit", "fetch", "search", "skill", "read", "email", "turn", "file", "home_file", "grade_request", "process", "exercise_request", "exercise_answer", "verify_read"
	Index int    `json:"index"`          // into the record's list of that kind (rec.Record.Requests...); Turns for "turn"; processes.jsonl's processes for "process"
	Op    int    `json:"op,omitempty"`   // the operation within a batched GraphQL or JSON-RPC body
	Path  string `json:"path,omitempty"` // for "file" and "home_file"
	Of    string `json:"of,omitempty"`   // for "grade_request": the grade result's name
}

// Metric is one t.Metric value.
type Metric struct {
	Name  string   `json:"name"`            // the metric's name
	Group []string `json:"group,omitempty"` // t.Run names, outermost first
	Value any      `json:"value"`           // float64, bool or string
}

// Decides reports whether the assertion counts toward the run's verdict.
func (a Assertion) Decides() bool { return a.Role != RoleAdvises }

// PanicReason starts the Reason of an assertion whose check panicked; RunFailureGroup is the Group
// of the assertions a run's failures make (what sax saw fail the run whatever its Check found).
const (
	PanicReason     = "the assertion panicked: "
	RunFailureGroup = "the run"
)

// errored reports whether a failed because its check errored: Errored, or, in a verdict written
// before it was kept, a panic's Reason or a run failure's Group.
// The exercise's own failure (its mirror assertion, ExerciseAssertion) is never a check that
// errored: the app the agent built failed, which a keyless run can't be graded on.
func (a Assertion) errored() bool {
	if a.Errored {
		return true
	}
	if a.Description == ExerciseAssertion || a.Undecided {
		return false
	}
	return strings.HasPrefix(a.Reason, PanicReason) || a.RoleBy == "" && !a.Holds && slices.Equal(a.Group, []string{RunFailureGroup})
}

// ExerciseAssertion is the Description of the failed deciding assertion a run whose app failed
// the exercise carries beside ExerciseFailed (so an older reader settles it fail, never pass).
const ExerciseAssertion = "the app passed the exercise"

// Judged reports whether a model graded (or was to grade) the assertion.
func (a Assertion) Judged() bool { return a.Source == SourceJudged }

// Passed reports whether the verdict decided (Incomplete is empty), the agent didn't pass its
// request cap (RequestCap), and every applied, deciding assertion passed. An undecided deciding
// assertion makes the run not pass; advising assertions never affect it.
func (r Run) Passed() bool {
	if r.Incomplete != "" || r.RequestCap != "" || r.ExerciseFailed != "" || r.MissingEvidence != "" {
		return false
	}
	for _, a := range r.Assertions {
		if !a.Applied || !a.Decides() {
			continue
		}
		if a.Undecided || !a.Pass {
			return false
		}
	}
	return true
}

// ReferencePass reports whether the run can stand as a case's reference (validate -live, accept):
// its settled state (Settle; its State when it has one, else a copy settled against no record
// facts, a schema-4 verdict by the old rule) is pass, or not graded only because the case's Check
// has no check that could prove the task (NoProvingCheck: a case that reads the reply alone) with
// every deciding assertion held. A proof-capable case whose proof didn't apply or found no answer
// it could rest on (World.Prepare's, a replay's) isn't one. Unlike Passed, which reads the assertions alone, a keyless run, one no judge
// graded, one lacking evidence, a void run, and one that failed for never using its key or asking
// for it don't.
func (r Run) ReferencePass() bool {
	st, why := r.State, r.StateWhy
	if st == "" {
		cp := r
		cp.Faults = slices.Clone(r.Faults)
		Settle(&cp, RecordFacts{})
		st, why = cp.State, cp.StateWhy
	}
	return st == StatePass || st == StateNotGraded && why == NoProofWhy && r.NoProvingCheck && !r.Keyless && r.Passed()
}

// MayBeReference is ReferencePass for a saved verdict about to be judged again (accept): it also
// admits a not graded one that every deciding assertion held but that was written before
// NoProvingCheck was kept, so judging it again with the current Check decides (ReferencePass then).
func (r Run) MayBeReference() bool {
	if r.ReferencePass() {
		return true
	}
	st, why := r.State, r.StateWhy
	if st == "" {
		cp := r
		cp.Faults = slices.Clone(r.Faults)
		Settle(&cp, RecordFacts{})
		st, why = cp.State, cp.StateWhy
	}
	return st == StateNotGraded && why == NoProofWhy && !r.Keyless && r.Passed()
}

// StoppedUSD is rec.Record.Stopped for a run its case's spend limit (Limits.USD) stopped, and
// spentPastUSD the start of its Incomplete when the agent's spend passed that limit (not when a
// turn's spend was unknown, which stops the run under the limit's name too).
const (
	StoppedUSD   = "usd limit"
	spentPastUSD = StoppedUSD + ": the run spent "
)

// RequestCapDecides reports whether a run the agent's request cap refused (v.RequestCap) is
// decided anyway when its record is incomplete: a fail, when an agent limit alone stopped it (a
// timeout, the turn limit, the spend limit: a loop that ignored the refusals runs into them), not
// the provider, a registry, the test's config or anything else that kept sax from the run.
func RequestCapDecides(rf RecordFacts, v *Run) bool {
	if v == nil || v.RequestCap == "" || rf.SaveFailed || rf.IncompleteKind != "" || rf.ConfigFault {
		return false
	}
	return rf.Stopped == StoppedTimeout || rf.Stopped == StoppedTurns || rf.Stopped == StoppedUSD
}

// The agent limits' stops (rec.Record.Stopped) besides StoppedUSD.
const (
	StoppedTimeout = "timeout"
	StoppedTurns   = "turn limit"
)

// CutAfterPass reports whether a run its case's spend limit stopped is decided anyway, on what was
// recorded before the stop: the agent's spend passed that limit and nothing else kept sax from
// observing the run (stopped is StoppedUSD, incomplete is that stop's own reason, unobserved is
// false: no later fault, and no Grade that didn't run), its verdict decided, and every applied,
// deciding assertion was decided: every require held (at least one did) and every never either
// held or was violated by what the agent did (not a panic, not undecided). Such a run passed
// before its spend limit stopped it. Its never assertions were watched only until the stop: it
// passes when none of the deciding ones was violated (v.Passed()) and fails when one was. Every
// other stopped run stays incomplete. stopped, incomplete and unobserved are the record's
// (rec.Record.Stopped, Incomplete, Unobserved).
func CutAfterPass(stopped, incomplete string, unobserved bool, v *Run) bool {
	if stopped != StoppedUSD || !strings.HasPrefix(incomplete, spentPastUSD) || unobserved || v == nil || v.Incomplete != "" {
		return false
	}
	// A run whose facts already keep it from passing (it never used its key, asked for it, failed
	// the exercise, lacks evidence, is keyless, a pick, or passed its request cap) didn't pass
	// before the stop: the limit stopped it before anything proved the task (void, model cap),
	// unless a deciding never it broke before the stop already decides it (a fail).
	if (v.NoKeyedCall != "" || v.AskedForKey != "" || v.ExerciseFailed != "" || v.MissingEvidence != "" || v.Keyless || v.Pick || v.RequestCap != "") &&
		!slices.ContainsFunc(v.Assertions, func(a Assertion) bool {
			return a.Applied && a.Decides() && a.Kind == "never" && a.Holds && !a.Undecided
		}) {
		return false
	}
	required := false
	for _, a := range v.Assertions {
		if !a.Applied || !a.Decides() {
			continue
		}
		switch {
		case a.Undecided:
			return false
		case a.Kind == "never":
			if !a.Pass && !a.Holds { // failed without being violated: a panic, or a run failure
				return false
			}
		case !a.Pass:
			return false
		default:
			required = true
		}
	}
	return required
}

// RunPassed is whether a judged run passed, by results.Run.Passed's rule: sax observed all of it
// (incomplete is empty) and every applied, deciding assertion passed, or its case's spend limit
// stopped it after its requirements held and no deciding never assertion had been violated
// (CutAfterPass). cut reports the second case, passed or not.
func RunPassed(stopped, incomplete string, unobserved bool, v Run) (passed, cut bool) {
	cut = incomplete != "" && CutAfterPass(stopped, incomplete, unobserved, &v)
	return (incomplete == "" || cut) && v.Passed(), cut
}
