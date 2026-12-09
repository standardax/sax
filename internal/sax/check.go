package sax

import (
	"strings"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
)

// T judges one record. Check never exits early: every assertion is reached on every record.
type T struct {
	st       *judgeState
	group    []string
	arms     []int // the Branch and When arms it sits under
	applied  bool
	baseline bool // a baseline's, not the Check's
}

// Require records a requirement: the run fails unless a holds. Validation proves it fails on an
// empty record.
func (t *T) Require(a Assertion) { t.record("require", a) }

// Never records a constraint: the run fails if a holds. Validation proves it can hold.
func (t *T) Never(a Assertion) { t.record("never", a) }

// Branch applies body's assertions only when cond holds, for requirements that depend on a
// choice the agent made, the wording or the harness. The manifest shows "when <cond>:";
// validation always evaluates body, on a record where cond holds.
func (t *T) Branch(cond Assertion, body func(t *T)) { t.branch(cond, body) }

// Switch applies the first arm whose condition holds; arms may overlap, and the first wins.
// Validation reports a Switch without Otherwise; Otherwise(nil) says "no requirement" (a run that
// takes it, with no other deciding assertion of the Check applied, decides nothing: incomplete).
func (t *T) Switch(arms ...Arm) { t.switchArms(arms) }

// Arm is one arm of a Switch.
type Arm struct {
	cond Assertion
	body func(t *T)
	def  bool
}

// When is an arm that runs body when cond holds.
func When(cond Assertion, body func(t *T)) Arm { return Arm{cond: cond, body: body} }

// Otherwise is the arm that runs body when no When arm's condition holds.
func Otherwise(body func(t *T)) Arm { return Arm{body: body, def: true} }

// Run groups assertions under a name, like testing.T.Run.
func (t *T) Run(name string, body func(t *T)) {
	sub := *t
	sub.group = append(append([]string(nil), t.group...), name)
	if body != nil {
		body(&sub)
	}
}

// Holds evaluates a, for metrics and notes. It never records a verdict.
func (t *T) Holds(a Assertion) bool { return t.st.rec.Holds(a) }

// Metric records a value for reports and comparisons: a number, a bool, a string, a Val or an
// Assertion (1 when it holds). sax report summarizes numbers (mean, median, min, max), bools as a
// rate and strings as categories (t.Metric("shipping level", "GROUND_HD"): counts and shares).
// Metrics never affect the verdict. Record each name once per run: the report counts a name's first
// value, and a second gets the run a note.
func (t *T) Metric(name string, v any) { t.metric(name, v) }

// Note adds free text to the report. Analysis never reads notes.
func (t *T) Note(format string, args ...any) { t.note(format, args...) }

// Helper marks the calling function as a helper: findings are reported at the caller's line.
func (t *T) Helper() { t.helper() }

// Assertion is a statement about a record that describes itself.
type Assertion struct {
	desc   string
	name   string // As: the report's short name
	custom bool
	// invalid says why a matcher in it matches nothing (or everything) by how it was built
	// (invalidOf), or "": validate reports it.
	invalid string
	proof   Proof
	eval    func(r *Record) outcome
	synth   func(s *synth) bool // add events so it holds
	lose    func(s *synth) bool // change the record so it doesn't

	judge  *judgeSpec // set by Judge itself
	judged bool       // Judge, or built from one (Not, Either, Both)
	role   Role       // 0: the suite's Verdicts
}

// Describe is the assertion in plain words, as the manifest and report show it.
func (a Assertion) Describe() string { return a.desc }

// As names the assertion for people: the checklist (sax report) shows the name as its row, and the
// manifest and report -json show it beside the full description, which stays as it is. Without a
// name, the report derives a short one from the description. Name the assertion last:
// t.Require(sax.Either(a, b).As("made a checkout page")); Not, Either and Both build a new,
// unnamed assertion.
func (a Assertion) As(name string) Assertion {
	a.name = strings.Join(strings.Fields(name), " ")
	return a
}

// ProvedBy gives sax a fake record for an assertion it can't synthesize (Where, Custom,
// MatchFunc without an example): for Never, a record in which the violation happens; for a
// Branch condition, one in which it holds.
func (a Assertion) ProvedBy(p Proof) Assertion { a.proof = p; return a }

// Not holds when a doesn't.
func (a Assertion) Not() Assertion { return notA(a) }

// Either holds when any of as does. Branches a model judges are graded only when no other branch
// holds, so the evidence it shows comes from the branches evaluated.
func Either(as ...Assertion) Assertion { return eitherA(as) }

// Both holds when all of as do.
func Both(as ...Assertion) Assertion { return bothA(as) }

// That asserts a value matches: sax.That("saved status", status, sax.Eq("CANCELED")).
func That(label string, got any, m Matcher) Assertion { return thatA(label, got, m) }

// Custom is an assertion from a function of the record, evaluated on every record sax judges,
// fakes included. The manifest marks it "custom: review the code".
func Custom(label string, f func(r *Record) bool) Assertion { return customA(label, f) }

// Judge is an assertion a model grades: the rubric, in plain words, against the run's trace
// (turns, tool calls, commands, requests, and what the agent said between them), its final reply,
// the workspace diff, and the final content, with line numbers, of the workspace files the rubric
// names (a path, or the end of one: "src/main.tsx") and of small changed files. The verdict
// carries the judge's reason and the evidence it cites. The judge model is pinned in sax.lock, and
// verdicts are cached by the hash of the rubric, the record and the judge, so sax judge reruns
// only what changed. Whether a judged assertion decides the run or only advises is the suite's
// choice (Verdicts), and each assertion can override it (Decides, Advises).
func Judge(rubric string, opts ...JudgeOption) Assertion { return judgeA(rubric, opts) }

// JudgeOption configures Judge.
type JudgeOption func(*judgeConfig)

type judgeConfig struct {
	pass, fail []Proof
	samples    int
}

// Examples gives the judge an evaluation set: records it must pass and records it must fail.
// sax validate -judges grades them (a small model spend) and reports a judge that disagrees.
func Examples(pass, fail []Proof) JudgeOption {
	return func(c *judgeConfig) { c.pass, c.fail = pass, fail }
}

// JudgeSamples grades the rubric n times and takes the majority, for rubrics where one grading is
// too noisy.
func JudgeSamples(n int) JudgeOption { return func(c *judgeConfig) { c.samples = n } }

// Decides makes an assertion count toward the run's verdict. Without Decides or Advises, the
// suite's Verdicts setting applies.
func (a Assertion) Decides() Assertion { a.role = Decide; return a }

// Advises makes an assertion report only, without deciding the run's verdict.
func (a Assertion) Advises() Assertion { a.role = Advise; return a }

// Proof builds a fake record.
type Proof func(f *Fake)

// Fake is a hand-built record, starting from the case's Repo after Prepare, with nothing else.
// Its methods are in fake.go.

// Matcher matches a JSON-like value. Implement it for domain matchers; Example lets sax
// synthesize records without a Proof.
type Matcher interface {
	Match(v any) bool
	Describe() string
	// Example returns a value Match accepts, or false if none can be produced.
	Example() (any, bool)
}

// Fields matches an object whose fields match: sax.Has(sax.Fields{"quantity": sax.Eq(10)}). Its
// methods, and the other matchers, are in matchers.go.
type Fields map[string]Matcher

// Val is a value read from a record, with where it came from. The zero Val is absent.
type Val struct {
	v    any
	ok   bool
	desc string
	org  *origin
}

// Val's methods, Join and Format are in values.go.

// Vals are several values read from a record.
type Vals struct {
	vs   []Val
	desc string
	org  *origin
}

// Ref is a value known only when a run starts, usable where a Val is: in guards, matchers and
// wordings.
type Ref struct{ kind, name string }

// StateRef (a value Reset set), VarRef (a wording Var), InboxRef (an inbox address) and RunIDRef
// are in values.go.

// Record and its methods are in record.go.

// Workspace and File are in workspace.go.

// ExecOption configures Exec and Grader.Run.
type ExecOption func(*execConfig)

type execConfig struct {
	env     map[string]string
	stdin   string
	dir     string
	timeout time.Duration
	creds   []Credential
	fresh   bool
}

// Env sets environment variables for the command; a later Env replaces an earlier one. It can't
// set HOME, SAX_ variables, the proxy variables or the harness's key variables.
func Env(env map[string]string) ExecOption { return func(c *execConfig) { c.env = env } }

// Stdin gives the command s on its standard input.
func Stdin(s string) ExecOption { return func(c *execConfig) { c.stdin = s } }

// Dir runs the command in d; without it, the command runs in the workspace.
func Dir(d string) ExecOption { return func(c *execConfig) { c.dir = d } }

// ExecTimeout limits how long the command may run.
func ExecTimeout(d time.Duration) ExecOption { return func(c *execConfig) { c.timeout = d } }

// WithCredentials gives the command the credentials' agent variables, as during the session.
func WithCredentials(cs ...Credential) ExecOption {
	return func(c *execConfig) { c.creds = append(c.creds, cs...) }
}

// FreshPlaceholders gives WithCredentials placeholders unlike the session's.
func FreshPlaceholders() ExecOption { return func(c *execConfig) { c.fresh = true } }

// ExecResult is an offline command's outcome.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string

	cmd    string
	checks []rec.Check
	unread string // why its checks file couldn't be read, when it was there
}

// ExecResult.Passed and Check are in record.go.

// Grader runs live checks after the session, before Cleanup.
type Grader struct {
	h      runner.GradeHandle
	record func(*rec.Record) *Record // wraps the record so far
}

// GradeResult is a live command's recorded outcome.
type GradeResult struct {
	ExitCode int
	Stdout   string
	Stderr   string

	name   string
	found  bool
	checks []rec.Check
	unread string // why its checks file couldn't be read: its checks are unknown, never passed
	reqs   []rec.Request
	rec    *Record
}

// GradeResult.Passed, Check and Requests are in record.go.
