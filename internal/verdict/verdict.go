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
	// 0 in a file written before versions, which isn't read. Marshaling a Run writes the current one.
	SchemaVersion int         `json:"schema_version,omitempty"`
	Assertions    []Assertion `json:"assertions"`        // every assertion Check made, in order
	Metrics       []Metric    `json:"metrics,omitempty"` // t.Metric values
	Notes         []string    `json:"notes,omitempty"`   // what the run and its judging noted: limits, missing files, disagreements
	// CheckNotes is how many of the first Notes are the judging's own (Check's t.Note lines and
	// the disagreements), which judging the run again replaces.
	CheckNotes int `json:"check_notes,omitempty"`
	// RunPassed is whether the run passed: sax observed all of it (record.json complete) and every
	// applied, deciding assertion passed (results.Run.Passed's rule). Set by the writers that know
	// the record (the run, judge); nil (left out) where a verdict is written without one, and in
	// files written before version 2. Passed (the method) is the assertions' part alone.
	RunPassed *bool `json:"passed,omitempty"`
	// Incomplete is why the verdict decided nothing, "" when it decided: no deciding assertion of
	// the case's Check applied to the run (a Check that returned before its assertions, a Branch
	// not taken, an Otherwise(nil) taken), or the case wasn't found. Such a run doesn't pass and
	// is left out of pass rates, as a run with an incomplete record is. A case that can't decide
	// isn't incomplete: its Check can make only advising assertions (read from the Check judged on
	// the empty record, as validate reads it, never from the assertions this run made), or none
	// and the suite's Verdicts are both Advise.
	Incomplete string `json:"incomplete,omitempty"`
}

// SchemaVersion is the version of the run folder's files (record.json, verdict.json,
// selection.json, pick.json, classification.json, fix.json, vendor-spend.json) this sax writes and
// reads. It goes up when a field changes meaning or a reader of an older version would misread a
// newer file; a field added alongside the old ones doesn't change it. Version 2: verdict.json's
// passed, and each assertion's id and outcome; one spelling for tokens (input, cached, output…)
// and dollars (cost_usd…); tool calls' JSON embedded rather than base64. Version 3: record.json's
// requests and tool calls hold sax's own refusals in refused, and blocked a guard's name alone (a
// record read in an older version has its refusals moved from blocked). Version 4: record.json's
// failures, each a failed deciding assertion whatever Check finds (an older reader would judge
// the run on its Check alone); verdict.json's incomplete (a verdict that decided nothing doesn't
// pass, where a reader of version 3 would count it as passed); the classifier's usage in pick.json
// and classification.json gains cache_write (as judgments.json's does, which has no
// schema_version). A file of version 3 is read as written, never upgraded: a verdict.json from
// before incomplete has none, and its run reads as its assertions say until it's judged again.
const SchemaVersion = 4

// MarshalJSON writes r in the current version: schema_version is always this sax's (a file read
// in an older version is written in this one), and each assertion carries its ID and Outcome.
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

	RoleDecides = "decides" // counts toward the run's verdict
	RoleAdvises = "advises" // reported only
)

// Assertion is one assertion Check made and its verdict.
type Assertion struct {
	ID          string   `json:"id,omitempty"`      // the same in every run of the case (AssertionID); written by Run.MarshalJSON, so empty in memory before it and in files before version 2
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

	// Undecided: a judged assertion with no verdict (the judge couldn't be parsed or reached,
	// samples split evenly, or no judge was available: NotJudged). Holds and Pass are false.
	Undecided bool `json:"undecided,omitempty"`
	// NotJudged: no judge was available (saxtest without a stub, offline validation).
	NotJudged bool `json:"not_judged,omitempty"`

	Reason   string    `json:"reason,omitempty"`   // a judged assertion's reason
	Evidence []string  `json:"evidence,omitempty"` // quotes or event references the judge cited
	Judge    *JudgeRun `json:"judge,omitempty"`    // how a judged assertion was graded
}

// JudgeRun is how a judged assertion was graded: the model and every sample.
type JudgeRun struct {
	Model   string   `json:"model"`            // the judge's model
	Samples []Sample `json:"samples"`          // each grading, in order
	Cached  bool     `json:"cached,omitempty"` // every sample came from the run folder's judgments.json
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
}

// Event points at one event of the record.
type Event struct {
	Kind  string `json:"kind"`           // "request", "tool_call", "command", "edit", "fetch", "search", "skill", "read", "email", "turn", "file", "home_file", "grade_request"
	Index int    `json:"index"`          // into the record's list of that kind (rec.Record.Requests...); Turns for "turn"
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

// Judged reports whether a model graded (or was to grade) the assertion.
func (a Assertion) Judged() bool { return a.Source == SourceJudged }

// Passed reports whether the verdict decided (Incomplete is empty) and every applied, deciding
// assertion passed. An undecided deciding assertion makes the run not pass; advising assertions
// never affect it.
func (r Run) Passed() bool {
	if r.Incomplete != "" {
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

// Unrecognized applies to v the rule for a run whose vendor API sent a secret of an unknown format (msg, its message; "" for
// none), the same live, judged again and at save: its judged assertions weren't judged (the AI judge isn't called),
// and it's incomplete with msg, unless a deciding assertion definitively failed, or it was incomplete already: then
// msg is a note. A finding never turns a failure into "couldn't be judged", and a pass can only become incomplete.
// Applying it twice changes nothing more.
func Unrecognized(v *Run, msg string) {
	if msg == "" || v.Incomplete == msg || slices.Contains(v.Notes, msg) {
		return
	}
	for i, a := range v.Assertions {
		if a.NotJudged && a.Judged() {
			v.Assertions[i].Reason = "not judged: the vendor's API sent a secret of an unknown format"
		}
	}
	failed := v.Incomplete != ""
	for _, a := range v.Assertions {
		failed = failed || a.Applied && a.Decides() && !a.Undecided && !a.Pass
	}
	if failed {
		v.Notes = append(v.Notes, msg)
		return
	}
	v.Incomplete = msg
}
