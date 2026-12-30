package sax

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/llm"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runfiles"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/internal/sandbox"
	"github.com/standardax/sax/internal/verdict"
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

// Holds evaluates a, for metrics and notes. It never records a verdict, and a judge's outage on it
// voids nothing (as with Metric). To branch on an assertion, use Branch, When or Switch (an
// undecided condition voids or fails what it gates), or Record.Holds, whose outage voids the run.
func (t *T) Holds(a Assertion) bool { return t.st.rec.holds(a, false) }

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

	// criteria: Criteria, or built from one (Not, Either, Both), whether or not it's evaluated
	// (usesCriteria reads it, not the evaluation, which a short circuit or an untaken arm skips).
	criteria bool

	// parts are a Both's parts: in a case with an exercise or an exercise prompt, a Both may prove
	// when one of its parts may (judgeState.provesCase), whatever the class its parts fold to.
	parts []Assertion

	// reads is what the assertion reads, proves what its holding proves ("" for nothing): see
	// reads.go. verdict.Assertion.Reads and Proves are made from them.
	reads, proves string
	// liveProves, when lives, is proves read live (classedM): with what its operands prove on this
	// record. Where it's weaker, a holding outcome proves only that (evalOn).
	lives      bool
	liveProves string
	// scoped, when set, says whether a proves the task without an answer from requests no stage
	// turn limits (judgeState.scopedProof): an answered count, Both and Either set it.
	scoped func(st *judgeState, stage func(turn string) bool) bool
	// guards are the guards whose blocks it reads (BlockedBy; "*" for any): a deciding Never naming
	// a guard makes it a constraint the case tests.
	guards []string
	// basis is where what it reads of the agent's processes came from (verdict.Assertion.Basis):
	// "" when it reads none.
	basis string
	// basisByTrace: it also reads the deliverable's runs as the record has them, observed from a
	// complete process trace, else inferred (a deliverable's judge, made before any record):
	// basisOn decides.
	basisByTrace bool
	// killed are the processes sax ended that it read (setSpec.killed).
	killed []int
	// needs is the evidence it reads that only some records hold: "exercise" (the case's
	// exercise) and "verify:<name>" (a verify step's reads). On a record without it the
	// assertion doesn't apply (the run isn't graded on what it couldn't see), never fails.
	needs []string
	// delivJudged are the deliverables whose last run it judges (a deliverable's judge, Not, Either
	// and Both of one): faultsOf reads whether sax ended it.
	delivJudged []bundle.Deliverable
	// outcomeApplied marks the requirement sax itself adds to an outcome check (outcomeAppliedA):
	// a guard on the run, not the author's evidence, so validate never asks it to fail on an
	// empty record. Only sax sets it, so a requirement given the same name is validated as any other.
	outcomeApplied bool
	// untied says how the assertion could prove a case with an exercise without being tied to the
	// exercise's input, for the config's load to refuse (exerciseTies).
	untied untied
}

// untied is what of an assertion could prove an exercise case untied to the exercise's input: an
// answered count of the exercise's requests with no correlation (setSpec.correlated) and no run
// token in what they sent, and the verify steps of transitions whose after conditions don't
// match the run's token in the vendor's answer (they prove only when the step's read names the
// token's object). tied says the assertion proves only on a witness tied to the exercise's input:
// a transition whose after conditions match the token in the answer (or that reads the token's
// object), or an answered count of the exercise's requests alone (on every side of each Or),
// correlated or carrying the token; an Either all of whose branches are, a Both one of whose parts
// is.
type untied struct {
	answer bool
	steps  []string
	tied   bool
}

func (u untied) none() bool { return !u.answer && len(u.steps) == 0 }

// untiedOfEither is an Either's: any branch's, which can hold alone; tied only when every branch is.
func untiedOfEither(as []Assertion) untied {
	out := untied{tied: len(as) > 0}
	for _, a := range as {
		out.answer = out.answer || a.untied.answer
		out.steps = appendNew(out.steps, a.untied.steps...)
		out.tied = out.tied && a.untied.tied
	}
	return out
}

// untiedOfBoth is a Both's: its parts', unless one part is tied (it holds only on a tied witness,
// so the Both does too); then a part that isn't proves nothing in it (bothWaived). A part whose
// class is the evidence judge's, or that may hold on what isn't tied (an Or with an agent's
// side, a count with no correlation), never waives another's ties.
func untiedOfBoth(as []Assertion) untied {
	if bothWaived(as) {
		return untied{tied: true}
	}
	return untiedOfEither(as)
}

// bothWaived reports whether one of a Both's parts is tied (untied.tied) and another isn't: the
// untied part then proves nothing in the Both (its held class stays out of the Both's).
func bothWaived(as []Assertion) bool {
	tied, loose := false, false
	for _, a := range as {
		tied = tied || a.untied.tied
		loose = loose || !a.untied.none()
	}
	return tied && loose
}

// basisOn is a's basis on the record r: its own, with, when a reads the deliverable's runs
// (basisByTrace), observed when r has a complete process trace and inferred otherwise.
func (a Assertion) basisOn(r *Record) string {
	if !a.basisByTrace {
		return a.basis
	}
	b := verdict.BasisInferred
	if r != nil && bundle.Traced(r.r) {
		b = verdict.BasisObserved
	}
	return combineBasis(a.basis, b)
}

// Describe is the assertion in plain words, as the manifest and report show it.
func (a Assertion) Describe() string { return a.desc }

// As names the assertion for people: the checklist (sax report) shows the name as its row, and the
// manifest and report -json show it beside the full description, which stays as it is. Without a
// name, the row shows the description, cut to fit. Name the assertion last:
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
	// deliverable, when set, is all the judge reads: the program's last run (bundle.Deliverable),
	// never the conversation. Set by sax-check's task outcomes (saxhook.JudgeDeliverable).
	deliverable *bundle.Deliverable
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

// ProvesOutcome declares that a Custom assertion (or one built with Where or MatchFunc), holding,
// proves the case's task was done: it reads the deliverable or the vendor's state in code sax
// can't classify (a file the program was shown to write; never one the agent may have written). Its verdict reads "declared", and calibration lists it. Use it only on a
// requirement that reads such evidence: one that can hold without it makes every run pass.
func (a Assertion) ProvesOutcome() Assertion {
	a.reads, a.proves = runfiles.ReadsDeclared, runfiles.ReadsDeclared
	a.lives, a.liveProves = false, "" // the author's declaration stands for what it reads
	return a
}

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
	// reads and proves are what the value was read from, and what its being there proves (reads.go).
	reads, proves string
	// needs is the evidence an aggregate (Count, Min, Max, Sum) was read from that only some
	// records hold: its values' (Val.from). A value with an origin reads it from origin.needs.
	needs []string
	// noProof marks a value that proves nothing on this record, whatever its class: an aggregate
	// over no values (a Count of none, a Sum of no numbers), which holds with nothing recorded, or
	// over values that all prove nothing; or a value read from an event that isn't the agent's work
	// (agentResponse: World.Prepare's request, a grading command's, a refusal). The class stays
	// (validate reads it on the empty record); a check holding on it proves nothing (evalOn).
	noProof bool
	// liveProves, when hasLive, is what an aggregate (Count, Min, Max, Sum) proves on this record:
	// its values' (Vals.liveProves), where proves is their static class (Val.from).
	liveProves string
	hasLive    bool
}

// Val's methods, Join and Format are in values.go.

// Vals are several values read from a record.
type Vals struct {
	vs   []Val
	desc string
	org  *origin
	// reads and proves are what the values were read from, and what their being there proves.
	reads, proves string
	// liveProves is proves read live (origin.classesAt(true)): with what the set's filters' operands
	// prove on this record (an empty Count, World.Prepare's value, as a filter's operand, proves nothing).
	liveProves string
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

// outcome is an assertion's evaluation: whether it holds and the events it matched.
type outcome struct {
	ok      bool
	matched []verdict.Event

	// A judged assertion's grading: undecided when there's no verdict (notJudged: no judge).
	undecided, notJudged bool
	j                    *llm.Judgment

	// panicked is what the evaluation panicked with: the assertion fails, whatever its kind.
	panicked string
	// failed is why sax saw the run fail (rec.Failure.Why): the assertion fails and decides.
	failed string
	// why is the reason for an answer sax gave without a judge (a deliverable that never ran).
	why string
	// setup is why the case's own setup, not the agent, failed the assertion (a verify read before
	// that doesn't show the starting state): the run is void when it applied and decided.
	setup string
	// outage says a judge sax couldn't reach left the outcome undecided, or left what it proved
	// unknown ("the judge couldn't be reached: ..."): where the assertion decides, the run is void
	// (judgeFacts), not failed. A composite keeps it only while its result rests on that judgment.
	outage string

	// held, when dyn, is what the assertion proved on this record, in place of its static proves:
	// an answered set's count (setSpec.answered) proves ReadsAnswer only when one of the events
	// it kept is an answer from the vendor's API (Record.answerOf); Both takes its parts' strongest,
	// Either its holding branches' weakest. judgeState.provedOn reads it.
	dyn  bool
	held string
	// noProof says held was lowered because what the assertion read proves nothing on this record
	// (an aggregate over nothing, a value of sax's own request): it stands over a task outcome's
	// class too (provedOn).
	noProof bool
	// witnesses are the events a proving assertion held on that may prove the task (an answer
	// from the vendor's API to an eligible request, the two reads of a transition): verdict.json's
	// Assertion.Witnesses.
	witnesses []verdict.Event
}

// heldClass is what holding on class c proves when nothing checked its events: an answer's (or
// the exercise's answer's) only the response's (only a count of an answered set checks them).
func heldClass(c string) string {
	if c == runfiles.ReadsAnswer || c == runfiles.ReadsExerciseAnswer {
		return runfiles.ReadsResponse
	}
	return c
}

// heldOf is what a proved on the record, given its outcome o: o's held when set, else a's
// static proves, an answered read's lowered to the response's: only a count of an answered set
// checks its events against the vendor's API and sets held.
func heldOf(a Assertion, o outcome) string {
	if o.dyn {
		return o.held
	}
	if a.proves == runfiles.ReadsAnswer || a.proves == runfiles.ReadsExerciseAnswer {
		return runfiles.ReadsResponse
	}
	return a.proves
}

func (a Assertion) evalOn(r *Record) outcome {
	if a.eval == nil {
		return outcome{}
	}
	o := a.eval(r)
	if o.ok && a.lives && a.liveProves != a.proves && runfiles.StrongerReads(a.proves, a.liveProves) {
		// What it read proves less on this record than its class says (an aggregate over nothing
		// as an operand): it proves only that.
		h := heldClass(a.liveProves)
		if o.dyn {
			h = weaker(o.held, h)
		}
		o.dyn, o.held, o.noProof = true, h, true
		if h != runfiles.ReadsAnswer && h != runfiles.ReadsExerciseAnswer {
			o.witnesses = nil
		}
	}
	return o
}

// ---- composition ----

func notA(a Assertion) Assertion {
	desc := capDesc("not: " + a.desc)
	return Assertion{
		desc:    desc,
		custom:  a.custom,
		invalid: a.invalid,
		judged:  a.judged,
		reads:   a.reads, // it reads what a does, and proves nothing: a constraint
		guards:  a.guards,
		basis:   a.basis,

		basisByTrace: a.basisByTrace,
		killed:       a.killed,
		delivJudged:  a.delivJudged,
		needs:        a.needs,

		criteria: a.criteria,

		eval: func(r *Record) outcome {
			// The inner assertion's failing answer is the opposite of this one's: a judge
			// escalating on a failing answer (EscalateOnFail) must see that.
			if r != nil {
				st := r.stakes
				r.stakes.FailsWhen = !st.FailsWhen
				defer func() { r.stakes = st }()
			}
			o := a.evalOn(r)
			return outcome{ok: !o.ok && !o.undecided, matched: o.matched, undecided: o.undecided, notJudged: o.notJudged, j: o.j, outage: o.outage}
		},
		synth: a.lose,
		lose:  a.synth,
	}
}

// maxDesc is the longest a combined assertion's description gets: Either, Both and Not hold their
// parts' words, so a chain of them each holding the one before describes itself in words
// quadratic in its length. Configs' own run to tens of kilobytes; the cap is far past them.
const maxDesc = 1 << 20

// capDesc is d, cut to maxDesc bytes (at a character's start) with "…" and a digest of the whole
// when longer, so two long descriptions that differ still read apart.
func capDesc(d string) string {
	if len(d) <= maxDesc {
		return d
	}
	cut := maxDesc
	for cut > 0 && !utf8.RuneStart(d[cut]) {
		cut--
	}
	sum := sha256.Sum256([]byte(d))
	return d[:cut] + "… (#" + hex.EncodeToString(sum[:6]) + ")"
}

func descs(as []Assertion) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.desc
	}
	return out
}

// anyCriteriaA reports whether any part is or holds Criteria.
func anyCriteriaA(as []Assertion) bool {
	return slices.ContainsFunc(as, func(a Assertion) bool { return a.criteria })
}

func anyJudgedA(as []Assertion) bool {
	for _, a := range as {
		if a.judged {
			return true
		}
	}
	return false
}

// undecidedOf carries a part's undecided grading into a composite that has no verdict. The composite is "not
// judged" only while every undecided part is: a judge's own undecided answer in any part keeps it undecided.
func undecidedOf(out *outcome, o outcome) {
	if o.undecided {
		out.notJudged = o.notJudged && (!out.undecided || out.notJudged)
		out.undecided = true
		if out.outage == "" {
			out.outage = o.outage
		}
	}
	if o.j != nil && out.j == nil {
		out.j = o.j
	}
}

// needsOfA are the parts' needs together.
func needsOfA(as []Assertion) []string {
	var out []string
	for _, a := range as {
		for _, n := range a.needs {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// killedOfA are the parts' killed together.
func killedOfA(as []Assertion) []int {
	var out []int
	for _, a := range as {
		out = append(out, a.killed...)
	}
	return out
}

// delivJudgedOfA are the parts' delivJudged together.
func delivJudgedOfA(as []Assertion) []bundle.Deliverable {
	var out []bundle.Deliverable
	for _, a := range as {
		out = append(out, a.delivJudged...)
	}
	return out
}

// basisOfA is the parts' basis together (combineBasis).
func basisOfA(as []Assertion) string {
	out := ""
	for _, a := range as {
		out = combineBasis(out, a.basis)
	}
	return out
}

func guardsOfA(as []Assertion) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.guards...)
	}
	return out
}

// foldReads and foldProves combine the parts' classes with f (stronger for Both, weaker for Either).
func foldReads(as []Assertion, f func(a, b string) string) string {
	out := ""
	for i, a := range as {
		if i == 0 {
			out = a.reads
		} else {
			out = f(out, a.reads)
		}
	}
	return out
}

func foldProves(as []Assertion, f func(a, b string) string) string {
	out := ""
	for i, a := range as {
		if i == 0 {
			out = a.proves
		} else {
			out = f(out, a.proves)
		}
	}
	return out
}

func anyInvalidA(as []Assertion) string {
	for _, a := range as {
		if a.invalid != "" {
			return a.invalid
		}
	}
	return ""
}

func anyCustomA(as []Assertion) bool {
	for _, a := range as {
		if a.custom {
			return true
		}
	}
	return false
}

func eitherA(as []Assertion) Assertion {
	return Assertion{
		desc:    capDesc("either " + strings.Join(descs(as), "; or ")),
		custom:  anyCustomA(as),
		invalid: anyInvalidA(as),
		judged:  anyJudgedA(as),
		reads:   foldReads(as, weaker),
		proves:  foldProves(as, weaker),
		scoped: func(st *judgeState, stage func(string) bool) bool {
			for _, a := range as {
				if !st.scopedProof(a, stage) {
					return false // it can hold on that branch alone
				}
			}
			return len(as) > 0
		},
		criteria: anyCriteriaA(as),

		guards: guardsOfA(as),
		basis:  basisOfA(as),

		basisByTrace: slices.ContainsFunc(as, func(a Assertion) bool { return a.basisByTrace }),
		killed:       killedOfA(as),
		delivJudged:  delivJudgedOfA(as),
		needs:        needsOfA(as),
		untied:       untiedOfEither(as),
		eval: func(r *Record) outcome {
			// Unjudged branches first: once one holds with what proves the case's task, judged
			// ones aren't graded (or paid for). One that holds with less (a transition that
			// isn't the work's) leaves a judged branch that could prove it to be graded, when
			// the requirement decides.
			var out outcome
			var held []string
			eligible := false
			allNo := true // every branch that held proves nothing on this record (outcome.noProof)
			for _, judged := range []bool{false, true} {
				for _, a := range as {
					if a.judged != judged || judged && out.ok && (eligible || !r.mayProve(a.proves) || !r.provingStakes() || !r.gradesJudgedBranch) {
						continue
					}
					o := a.evalOn(r)
					if o.ok {
						h := heldOf(a, o)
						held = append(held, h)
						allNo = allNo && o.noProof
						eligible = eligible || r.mayProve(h)
						out.ok = true
						out.matched = append(out.matched, o.matched...)
						out.witnesses = append(out.witnesses, o.witnesses...)
					}
					if !out.ok && out.setup == "" {
						out.setup = o.setup
					}
					if o.outage != "" && out.outage == "" {
						out.outage = o.outage // a lost judgment, undecided or held on a branch that can't prove
					}
					undecidedOf(&out, o)
				}
			}
			if out.ok {
				out.setup = ""
				// held: the strongest class among the holding branches that proves the case's
				// task, else (none does) their weakest.
				out.held = r.composeHeld(held, weaker)
				out.dyn = true // decided by what held (provedOn); a task outcome's own class still stands
				out.noProof = allNo
				// A branch held: an undecided judged branch never fails it (the requirement holds,
				// proving only what held). Its outage stands only when what held can't prove the
				// task: the lost branch may have.
				out.undecided, out.notJudged = false, false
				if eligible {
					out.outage = ""
				}
			}
			if !out.ok {
				out.dyn, out.held, out.witnesses = false, "", nil
			}
			return out
		},
		synth: func(s *synth) bool {
			return s.tryEach(as, func(a Assertion) func(*synth) bool { return a.synth })
		},
		lose: func(s *synth) bool {
			for _, a := range as {
				if a.lose == nil || !a.lose(s) {
					return false
				}
			}
			return true
		},
	}
}

func bothA(as []Assertion) Assertion {
	waived := bothWaived(as)
	return Assertion{
		desc:    capDesc("both " + strings.Join(descs(as), "; and ")),
		custom:  anyCustomA(as),
		invalid: anyInvalidA(as),
		judged:  anyJudgedA(as),
		reads:   foldReads(as, stronger),
		proves:  foldProves(as, stronger),
		scoped: func(st *judgeState, stage func(string) bool) bool {
			return slices.ContainsFunc(as, func(a Assertion) bool { return st.scopedProof(a, stage) })
		},
		criteria: anyCriteriaA(as),

		guards: guardsOfA(as),
		basis:  basisOfA(as),

		basisByTrace: slices.ContainsFunc(as, func(a Assertion) bool { return a.basisByTrace }),
		killed:       killedOfA(as),
		delivJudged:  delivJudgedOfA(as),
		needs:        needsOfA(as),
		untied:       untiedOfBoth(as),
		parts:        as,
		eval: func(r *Record) outcome {
			out := outcome{ok: len(as) > 0}
			var pending outcome
			var held []string
			allNo := true // every part that held proves nothing on this record (outcome.noProof)
			kept := false // a part left undecided by something other than an outage (a judge's own tie)
			for _, a := range as {
				o := a.evalOn(r)
				if o.undecided {
					undecidedOf(&pending, o)
					kept = kept || o.outage == "" && !o.notJudged // a judge's own answer, not a lost or missing judge
					continue
				}
				if !o.ok {
					return outcome{j: o.j, setup: o.setup}
				}
				h := heldOf(a, o)
				allNo = allNo && o.noProof
				if waived && r.exerciseCase && !a.untied.none() {
					h = runfiles.ReadsActivity // waived by a tied part (untiedOfBoth): it proves nothing here
				}
				held = append(held, h)
				if o.outage != "" && out.outage == "" {
					out.outage = o.outage // a part that held on what can't prove, beside a lost judgment
				}
				out.dyn = true // decided by what held (provedOn); a task outcome's own class still stands
				out.matched = append(out.matched, o.matched...)
				out.witnesses = append(out.witnesses, o.witnesses...)
				if out.j == nil {
					out.j = o.j
				}
			}
			if pending.undecided {
				if kept {
					// Both stays undecided whatever the lost judgment would have said: it doesn't rest
					// on the outage.
					pending.outage = ""
				}
				return outcome{undecided: true, notJudged: pending.notJudged, j: pending.j, outage: pending.outage}
			}
			// held: the strongest class among the parts that proves the case's task, else their
			// strongest.
			out.held = r.composeHeld(held, stronger)
			out.noProof = len(held) > 0 && allNo
			return out
		},
		synth: func(s *synth) bool {
			for _, a := range as {
				if a.synth == nil || !a.synth(s) {
					return false
				}
			}
			return len(as) > 0
		},
		lose: func(s *synth) bool {
			return s.tryEach(as, func(a Assertion) func(*synth) bool { return a.lose })
		},
	}
}

func thatA(label string, got any, m Matcher) Assertion {
	o := operandOf(got)
	gr, gp := classOfOp(o)
	mc := classOfM(m)
	proves := stronger(gp, mc.proves)
	if mc.neg {
		proves = mc.proves // an absent value can match: what got was read from isn't proved
	}
	_, lgp := classOfOpAt(o, true)
	lmc := matchLive(m)
	live := stronger(lgp, lmc.proves)
	if lmc.neg {
		live = lmc.proves
	}
	return Assertion{
		lives:      true,
		liveProves: live,
		desc:       label + " is " + describeM(m),
		custom:     isCustomM(m),
		invalid:    cmp.Or(invalidOf(m), o.org().invalid()),
		reads:      stronger(gr, mc.reads),
		proves:     proves,
		// The evidence its value and its matcher's were read from: on a record without it, the
		// value is absent for want of evidence, not because the agent didn't do it.
		needs: appendNew(needsOfOp(o), needsOfM(m)...),
		eval: func(r *Record) outcome {
			if m == nil {
				return outcome{}
			}
			v, ok := o.bind(r).value()
			if !ok {
				return outcome{ok: bindM(m, r).Match(absentV)}
			}
			// An aggregate over nothing recorded (Count() == 0, Sum() == 0), as got or as the
			// matcher's operand, holds without any evidence of the work: it proves nothing on this
			// run (liveProves, evalOn).
			ok = bindM(m, r).Match(v)
			if ok && inLowers(m, v) {
				// In matched only a value World.Prepare (or another event not the agent's) read: only
				// what got was read from proves.
				return outcome{ok: true, dyn: true, held: heldClass(lgp), noProof: true}
			}
			return outcome{ok: ok}
		},
		synth: func(s *synth) bool {
			org := o.org()
			if org == nil {
				return false
			}
			ex, ok := exampleOf(s, m)
			if !ok || isAbsent(ex) {
				return false
			}
			return s.require(org, ex)
		},
		lose: func(s *synth) bool {
			org := o.org()
			if org == nil {
				return false
			}
			for _, c := range []any{s.token(), 0.0, false, ""} {
				if m == nil || !m.Match(c) {
					return s.require(org, c)
				}
			}
			return false
		},
	}
}

func customA(label string, f func(r *Record) bool) Assertion {
	return Assertion{
		desc:   label + " (custom: review the code)",
		custom: true,
		reads:  runfiles.ReadsOther,
		eval: func(r *Record) outcome {
			if f == nil || r == nil {
				return outcome{}
			}
			return outcome{ok: f(r)}
		},
	}
}

// builtinA is a built-in check's assertion (package checks, through saxhook.Builtin): a function of
// the record like Custom, but sax's own code, worded by desc and proved by proof, so validate and
// the manifest treat it as they treat the other assertions.
func builtinA(desc string, f func(r *Record) bool, proof Proof) Assertion {
	return Assertion{
		desc:  desc,
		proof: proof,
		reads: runfiles.ReadsActivity,
		eval: func(r *Record) outcome {
			if f == nil || r == nil {
				return outcome{}
			}
			return outcome{ok: f(r)}
		},
	}
}

// ---- judging ----

type judgeState struct {
	codeRole, judgeRole Role // the suite's Verdicts; zero means Decide
	caseJudged          Role // the case's JudgedRole: over judgeRole for judged assertions; zero keeps it

	rec      *Record
	results  []aRes
	metrics  []verdict.Metric
	notes    []string
	helpers  map[string]bool
	arms     []armInfo
	switches []switchInfo
	// at is where the next assertion is in a config suite (saxhook.At), in place of the caller.
	at string
	// reads is what the next assertion reads (saxhook.Reads), for verdict.Assertion.Reads: a task
	// outcome's class, over the assertion's own.
	reads string
	// oneOff is the case's OneOff: any answer to the agent's calls proves its task.
	oneOff bool
	// exercise says the case has an Exercise: only its evidence proves the task (exerciseClass),
	// and OneOff doesn't apply. local says the case is Local too: the app's answer to an exercise
	// request may prove it.
	exercise, local bool
	// prompt says the case has an ExercisePrompt (and no Exercise): only the evidence judge
	// proves the task.
	prompt bool
}

type aRes struct {
	kind     string
	a        Assertion
	out      outcome
	group    []string
	arms     []int
	applied  bool
	file     string
	line     int
	baseline bool // made by a baseline, not the Check (whatever its group's name)
	reads    string
}

type armInfo struct {
	cond     Assertion
	def      bool // Otherwise
	parents  []int
	sw       int // the Switch, or -1 for a Branch
	held     bool
	taken    bool
	file     string
	line     int
	group    []string
	baseline bool

	// undecided: the condition, reached where it applies, has no verdict (notJudged: no judge),
	// so which requirements apply isn't known; the verdict adds an undecided assertion for it.
	undecided, notJudged bool
	j                    *llm.Judgment
	// outage: a judge sax couldn't reach left the condition undecided (outcome.outage); the run is
	// void when the arm decides (judgeFacts).
	outage string

	// judged: a judge graded the condition on this record (it ran, or was needed and gave no
	// verdict), so a judge chose whether the arm applies. A judged condition a code part decided
	// first (Either's held code branch, Both's failed code part) isn't.
	judged bool
}

// conditionJudged reports whether a judge graded cond's evaluation o: the condition is judged and
// a judge ran (o.j) or was needed and gave no verdict (o.undecided).
func conditionJudged(cond Assertion, o outcome) bool {
	return cond.judged && (o.j != nil || o.undecided)
}

// undecidedIn records an undecided condition reached where its arm could apply.
func (a *armInfo) undecidedIn(applies bool, o outcome) {
	if applies && o.undecided && o.panicked == "" {
		a.undecided, a.notJudged, a.j, a.outage = true, o.notJudged, o.j, o.outage
	}
}

type switchInfo struct {
	arms         []int
	hasOtherwise bool
	file         string
	line         int
	baseline     bool
}

func newT(r *Record) *T {
	return &T{st: &judgeState{rec: r, helpers: map[string]bool{}}, applied: true}
}

// axDir is this package's directory: frames there are skipped when finding the caller.
var axDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}()

func (t *T) caller() (string, int) {
	if t.st.at != "" {
		return t.st.at, 0
	}
	pcs := make([]uintptr, 32)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		inAx := filepath.Dir(f.File) == axDir && !strings.HasSuffix(f.File, "_test.go")
		if !inAx && !t.st.helpers[f.Function] && !strings.HasPrefix(f.Function, "runtime.") {
			return f.File, f.Line
		}
		if !more {
			return "", 0
		}
	}
}

func (t *T) helper() {
	pc, _, _, ok := runtime.Caller(2)
	if !ok {
		return
	}
	if fn := runtime.FuncForPC(pc); fn != nil {
		t.st.helpers[fn.Name()] = true
	}
}

func (t *T) record(kind string, a Assertion) {
	file, line := t.caller()
	var o outcome
	// A judged assertion is graded (a model call) only where it applies, on a record holding the
	// evidence it reads: one that lacks it doesn't apply (verdict), whatever a judge would say.
	if t.applied && t.st.rec.lacks(a.needs) == "" || !a.judged {
		// The judge's escalation (EscalateOnFail) asks whether the assertion decides and which
		// answer fails it: a judged "never" fails when the rubric is met.
		t.st.rec.stakes = llm.Stakes{Deciding: t.st.roleOf(a, t.baseline) != Advise, FailsWhen: kind == "never"}
		o = t.st.rec.evalSafe(a) // a judged assertion that doesn't apply isn't graded (a model call)
		t.st.rec.stakes = llm.Stakes{}
		if o.outage != "" && t.applied && t.st.roleOf(a, t.baseline) != Advise {
			switch rec := t.st.rec; {
			case o.undecided && rec.judgeOutage == "":
				rec.judgeOutage = o.outage // a deciding judgment lost: the run is void (judgeFacts)
			case o.ok && rec.proofOutage == "":
				// It held on a part that can't prove the task, beside a judgment lost that might
				// have: void only when nothing else proves it (judgeFacts).
				rec.proofOutage = o.outage
			}
		}
	}
	t.st.results = append(t.st.results, aRes{
		kind: kind, a: a, out: o, group: append([]string(nil), t.group...),
		arms: append([]int(nil), t.arms...), applied: t.applied, file: file, line: line, baseline: t.baseline, reads: t.st.reads,
	})
}

// evalSafe evaluates an assertion. One that panics (a Custom, a MatchFunc, a parser on input the
// agent wrote) doesn't hold and records the panic, which fails it under Require and Never alike.
func (r *Record) evalSafe(a Assertion) (o outcome) {
	defer func() {
		if p := recover(); p != nil {
			o = outcome{panicked: panicText(p)}
		}
	}()
	return a.evalOn(r)
}

// panicText is a recovered panic's text, never "": outcome.panicked != "" is how a panic is told
// apart from a result, so panic("") must still read as one.
func panicText(p any) string {
	if s := fmt.Sprint(p); s != "" {
		return s
	}
	return "a panic with an empty message"
}

// condition evaluates a Branch or When condition. One that panics isn't taken, and the panic is
// recorded as a failed requirement where the condition is, so a skipped arm can't pass the run.
// reached says whether its arm could be taken (its parents applied, no earlier arm of its Switch
// chosen or undecided): a judged condition that can't is not graded (a model call for nothing),
// and a panic there doesn't count against the run.
func (t *T) condition(cond Assertion, file string, line int, reached bool) outcome {
	if !reached && cond.judged {
		return outcome{}
	}
	// A judged condition decides which requirements apply, so escalation treats it as deciding;
	// the answer it escalates on is false, which skips the arm. It never proves the task
	// (provingStakes): an Either in it short-circuits on a branch that holds.
	t.st.rec.stakes, t.st.rec.inCondition = llm.Stakes{Deciding: true}, true
	o := t.st.rec.evalSafe(cond)
	t.st.rec.stakes, t.st.rec.inCondition = llm.Stakes{}, false
	if o.panicked != "" {
		t.st.results = append(t.st.results, aRes{kind: "require", applied: reached, file: file, line: line, baseline: t.baseline,
			group: append([]string(nil), t.group...), arms: append([]int(nil), t.arms...), out: outcome{panicked: o.panicked},
			a: Assertion{desc: fmt.Sprintf("the condition %q finishes without panicking (it panicked: %s)", cond.desc, o.panicked), role: Decide}})
	}
	return o
}

func (t *T) branch(cond Assertion, body func(t *T)) {
	file, line := t.caller()
	// A condition reading evidence the record lacks isn't judged (a model call for nothing).
	o := t.condition(cond, file, line, t.applied && t.st.rec.lacks(cond.needs) == "")
	// A condition reading evidence the record doesn't hold (the exercise's, a verify step's)
	// isn't known: its arm doesn't apply, whatever the condition gave on the empty evidence.
	held := o.ok && t.st.rec.lacks(cond.needs) == ""
	id := len(t.st.arms)
	t.st.arms = append(t.st.arms, armInfo{cond: cond, parents: append([]int(nil), t.arms...), sw: -1, held: held,
		taken: t.applied && held, file: file, line: line, group: append([]string(nil), t.group...), baseline: t.baseline,
		judged: conditionJudged(cond, o)})
	t.st.arms[id].undecidedIn(t.applied, o)
	sub := &T{st: t.st, group: t.group, arms: append(append([]int(nil), t.arms...), id), applied: t.applied && held, baseline: t.baseline}
	if body != nil {
		body(sub)
	}
}

func (t *T) switchArms(arms []Arm) {
	file, line := t.caller()
	sw := switchInfo{file: file, line: line, baseline: t.baseline}
	swID := len(t.st.switches)
	t.st.switches = append(t.st.switches, sw)
	chosen := false
	type pending struct {
		id   int
		body func(*T)
		ok   bool
	}
	var todo []pending
	undecided := false // an earlier arm's condition, reached, has no verdict: which arm applies isn't known
	for _, a := range arms {
		// An arm after the chosen one, or after an undecided one, can't be taken (Otherwise
		// included): its condition isn't judged, and a panic there doesn't count.
		reached := !chosen && !undecided
		held := a.def
		var o outcome
		unknown := false
		if !a.def {
			o = t.condition(a.cond, file, line, t.applied && reached && t.st.rec.lacks(a.cond.needs) == "")
			// A condition reading evidence the record doesn't hold isn't known: neither its arm
			// nor any after it (Otherwise included) applies.
			unknown = t.st.rec.lacks(a.cond.needs) != ""
			held = o.ok && !unknown
		}
		taken := held && reached
		if taken {
			chosen = true
		}
		if t.applied && reached && (o.undecided && o.panicked == "" || unknown) {
			undecided = true
		}
		id := len(t.st.arms)
		t.st.arms = append(t.st.arms, armInfo{cond: a.cond, def: a.def, parents: append([]int(nil), t.arms...), sw: swID,
			held: held, taken: t.applied && taken, file: file, line: line, group: append([]string(nil), t.group...), baseline: t.baseline,
			judged: !a.def && conditionJudged(a.cond, o)})
		if !a.def {
			t.st.arms[id].undecidedIn(t.applied && reached, o)
		}
		t.st.switches[swID].arms = append(t.st.switches[swID].arms, id)
		if a.def {
			t.st.switches[swID].hasOtherwise = true
		}
		todo = append(todo, pending{id, a.body, taken})
	}
	// Every arm's body is reached on every record, so the same assertions are made.
	for _, p := range todo {
		sub := &T{st: t.st, group: t.group, arms: append(append([]int(nil), t.arms...), p.id), applied: t.applied && p.ok, baseline: t.baseline}
		if p.body != nil {
			p.body(sub)
		}
	}
}

func (t *T) metric(name string, v any) {
	var val any
	switch x := v.(type) {
	case Assertion:
		if t.st.rec.holds(x, false) {
			val = 1.0
		} else {
			val = 0.0
		}
	case Val:
		if !x.ok {
			val = nil
		} else if s, ok := textOf(x.v); ok {
			if f, isNum := x.v.(float64); isNum {
				val = f
			} else if b, isBool := x.v.(bool); isBool {
				val = b
			} else {
				val = s
			}
		} else {
			val = canon(x.v)
		}
	case Vals:
		val = float64(x.Len())
	default:
		n := norm(v)
		switch n.(type) {
		case float64, bool, string, nil:
			val = n
		default:
			val = canon(n)
		}
	}
	for _, m := range t.st.metrics {
		if m.Name == name && slices.Equal(m.Group, t.group) {
			// The report counts a run's first value; the note tells the suite's author the
			// second was recorded and not counted.
			label := strings.Join(append(append([]string(nil), t.group...), name), " / ")
			note := fmt.Sprintf("metric %q recorded twice in this run; the first value counts", label)
			if !slices.Contains(t.st.notes, note) {
				t.st.notes = append(t.st.notes, note)
			}
			break
		}
	}
	t.st.metrics = append(t.st.metrics, verdict.Metric{Name: name, Group: append([]string(nil), t.group...), Value: val})
}

func (t *T) note(format string, args ...any) {
	vals := make([]any, len(args))
	for i, a := range args {
		if v, ok := a.(Val); ok {
			vals[i] = v.String()
		} else {
			vals[i] = a
		}
	}
	t.st.notes = append(t.st.notes, fmt.Sprintf(format, vals...))
}

// armConds lists the conditions an assertion sits under, outermost first.
// armBasis is verdict.Assertion.BranchBasis for an assertion under arms: "" when it sits under
// none, BranchJudged when a judge chose any of them (armJudged), else BranchCode.
func (st *judgeState) armBasis(arms []int) string {
	if len(arms) == 0 {
		return ""
	}
	for _, id := range arms {
		if st.armJudged(id) {
			return verdict.BranchJudged
		}
	}
	return verdict.BranchCode
}

// armJudged reports whether a judge chose whether arm id applies: a Branch's own condition was
// judged; for a Switch's arm, its condition or any earlier arm's was (a judged When before it
// decided whether the Switch reached it, taken or skipped; arms after the one taken, or after an
// undecided one, aren't graded, so they never count).
func (st *judgeState) armJudged(id int) bool {
	a := st.arms[id]
	if a.sw < 0 {
		return a.judged
	}
	for _, other := range st.switches[a.sw].arms {
		if st.arms[other].judged {
			return true
		}
		if other == id {
			break
		}
	}
	return false
}

func (st *judgeState) armConds(arms []int) []string {
	var out []string
	for _, id := range arms {
		a := st.arms[id]
		if a.def {
			out = append(out, "otherwise")
		} else {
			out = append(out, "when "+a.cond.desc)
		}
	}
	return out
}

// roleOf is an assertion's role: its own, else the suite's for its kind, else Decide.
func (st *judgeState) roleOf(a Assertion, baseline bool) Role {
	role, _ := st.roleAndWhy(a, baseline)
	return role
}

// roleAndWhy is an assertion's role and whose setting gave it (verdict.Assertion.RoleBy): its own
// (Decides, Advises), else for a judged one of the case's own (not a baseline's: baselines are the
// suite's) the case's JudgedRole, else the suite's Verdicts, else Decide by sax's default.
func (st *judgeState) roleAndWhy(a Assertion, baseline bool) (Role, string) {
	switch {
	case a.role != 0:
		return a.role, verdict.RoleByAssertion
	case a.judged && !baseline && st.caseJudged != 0:
		return st.caseJudged, verdict.RoleByCase
	case a.judged && st.judgeRole != 0:
		return st.judgeRole, verdict.RoleBySuite
	case !a.judged && st.codeRole != 0:
		return st.codeRole, verdict.RoleBySuite
	}
	return Decide, verdict.RoleByDefault
}

// judgedAdvises reports whether the case's own judged assertions advise without a role of their
// own: the case's JudgedRole, else the suite's Verdicts.
func (st *judgeState) judgedAdvises() bool {
	if st.caseJudged != 0 {
		return st.caseJudged == Advise
	}
	return st.judgeRole == Advise
}

// verdict is the run's verdict, Incomplete included (nothingDecided, from where each assertion
// was made: the Check or a baseline). canDecide is the static view (staticDecides): the Check can
// make a deciding assertion.
func (st *judgeState) verdict(canDecide bool) verdict.Run {
	var run verdict.Run
	var fromBaseline []bool // parallel to run.Assertions
	for _, r := range st.results {
		fromBaseline = append(fromBaseline, r.baseline)
		if st.rec.lacks(r.a.needs) != "" {
			r.applied = false // it reads evidence this record doesn't hold: not graded on it
		}
		holds := r.out.ok
		pass := holds
		if r.kind == "never" {
			pass = !holds
		}
		if !r.applied {
			pass = true
		}
		if r.a.eval == nil {
			pass = !r.applied
		}
		va := verdict.Assertion{
			Kind:        r.kind,
			Description: r.a.desc,
			Name:        r.a.name,
			Group:       r.group,
			Branch:      st.armConds(r.arms),
			Applied:     r.applied,
			Holds:       holds,
			Pass:        pass,
			Custom:      r.a.custom,
			Matched:     r.out.matched,
			File:        r.file,
			Line:        r.line,
			Source:      verdict.SourceCode,
			Role:        verdict.RoleDecides,
			Reads:       cmp.Or(r.reads, r.a.reads, runfiles.ReadsOther),
			Proves:      st.provesCase(r) && (!holds || st.provedOn(r)),
			Basis:       r.a.basisOn(st.rec),
		}
		if va.Proves && holds {
			va.Witnesses = r.out.witnesses
			if r.out.dyn && r.out.held == runfiles.ReadsExerciseAnswer {
				va.Reads = runfiles.ReadsExerciseAnswer // the app's answer, holding the run's token, proved it
			}
		}
		if r.a.judged {
			va.Source = verdict.SourceJudged
		}
		role, by := st.roleAndWhy(r.a, r.baseline)
		if role == Advise {
			va.Role = verdict.RoleAdvises
		}
		va.RoleBy = by
		if r.applied && r.out.panicked != "" {
			// A panic is the check failing, not the assertion's answer: it decides whatever the
			// suite's Verdicts, so an advisory role can't turn a crash into a pass. No setting
			// gave it that role.
			va.Holds, va.Pass, va.Role, va.RoleBy, va.Errored = false, false, verdict.RoleDecides, "", true
			va.Reason = verdict.PanicReason + r.out.panicked
		}
		if r.applied && r.out.failed != "" {
			// Like a panic, it decides whatever the suite's Verdicts.
			va.Holds, va.Pass, va.Role, va.RoleBy, va.Errored = false, false, verdict.RoleDecides, "", true
			va.Reason = r.out.failed
		}
		if r.applied && r.out.undecided {
			va.Undecided, va.NotJudged, va.Outage = true, r.out.notJudged, r.out.outage != ""
			va.Holds, va.Pass = false, false
			if r.out.notJudged {
				va.Reason = "not judged: no judge was available"
			}
		}
		if r.applied && va.Reason == "" && r.out.why != "" {
			va.Reason = r.out.why
		}
		if j := r.out.j; j != nil {
			if va.Reason == "" {
				va.Reason = j.Reason
			}
			va.Evidence = j.Evidence
			va.Judge = &verdict.JudgeRun{Model: j.Model, Samples: j.Samples, Cached: j.Cached, Protocol: j.Protocol, PackSHA256: j.PackSHA256, RubricSHA256: j.RubricSHA256}
		}
		if va.Decides() {
			va.BranchBasis = st.armBasis(r.arms)
		}
		run.Assertions = append(run.Assertions, va)
	}
	conds, condBaseline := st.undecidedConditions()
	run.Assertions = append(run.Assertions, conds...)
	fromBaseline = append(fromBaseline, condBaseline...)
	run.Metrics = st.metrics
	run.ProcessBasis = processBasis(run.Assertions)
	run.Incomplete = nothingDecided(run.Assertions, fromBaseline, st.codeRole == Advise && st.judgedAdvises() && len(run.Metrics) > 0, canDecide)
	run.Notes = append(append([]string(nil), st.notes...), disagreements(run.Assertions)...)
	run.CheckNotes = len(run.Notes)
	return run
}

// processBasis is the run's verdict.Run.ProcessBasis: the basis of the deciding assertions that
// applied and read the agent's processes, inferred when any read the shell text.
func processBasis(as []verdict.Assertion) string {
	out := ""
	for _, a := range as {
		if a.Applied && a.Decides() {
			out = combineBasis(out, a.Basis)
		}
	}
	return out
}

// provesCase reports whether r, a requirement of the case's own Check, holding would prove the
// case's task was done (verdict.Assertion.Proves): what it proves is a proving class for the case
// (runfiles.ProvingReads). A task outcome's class (saxhook.Reads) stands for the assertion's when
// the assertion proves anything at all: a never, and a part under Not, prove nothing.
func (st *judgeState) provesCase(r aRes) bool {
	if r.kind != "require" || r.baseline || r.out.panicked != "" || r.out.failed != "" || r.a.proves == "" {
		return false
	}
	c := st.provingClass(r)
	if len(r.a.parts) > 0 && r.reads == "" && (st.exercise || st.prompt) {
		// A Both whose parts' folded class isn't eligible may still prove on a part that is: the
		// evidence judge's beside a transition under a prompt, the app's answer beside a graded
		// check. What held decides at grading (provedOn reads outcome.held).
		return slices.ContainsFunc(r.a.parts, st.partMayProve)
	}
	return st.classProves(c)
}

// classProves reports whether a requirement proving class c proves the case's task: c is a
// proving class for the case (runfiles.ProvingReads), with an exercise only its evidence, with an
// exercise prompt only the evidence judge's, and an answer only with a credential scope.
func (st *judgeState) classProves(c string) bool {
	if c == runfiles.ReadsAnswer && (st.rec == nil || len(st.rec.answerScope) == 0) {
		return false // no credential scope: no answer can come from the vendor's API
	}
	if st.exercise && !exerciseClass(c, st.local) || c == runfiles.ReadsExerciseAnswer && !st.local {
		return false // with an exercise, only its evidence (or the evidence judge) proves; the app's answer only in a local case
	}
	if st.prompt && c != runfiles.ReadsJudgeEvidence {
		return false // with an exercise prompt, only the evidence judge proves
	}
	return runfiles.ProvingReads(c, st.oneOff)
}

// partMayProve reports whether a, a Both's part, may prove the case's task: a Both of its own
// when one of its parts may, else by its class.
func (st *judgeState) partMayProve(a Assertion) bool {
	if len(a.parts) > 0 {
		return slices.ContainsFunc(a.parts, st.partMayProve)
	}
	return a.proves != "" && st.classProves(a.proves)
}

// provingClass is the class that decides whether r proves the case's task: a task outcome's
// (saxhook.Reads) over the assertion's own proves, except that an answered read
// (runfiles.ReadsAnswer) stands when the outcome's class wouldn't prove.
func (st *judgeState) provingClass(r aRes) string {
	c := cmp.Or(r.reads, r.a.proves)
	if r.a.proves == runfiles.ReadsAnswer && !runfiles.ProvingReads(c, st.oneOff) {
		c = runfiles.ReadsAnswer
	}
	return c
}

// provedOn reports whether r, which held, proved the case's task on this record: provesCase, and,
// when what proves it is an answered read, an answer from the vendor's API among the events it
// kept (outcome.held: Record.answerOf).
//
// An outcome that checked its events (outcome.dyn) decides by what it held, whatever its static
// class: an Either whose Criteria branch could prove proves only when a branch that holds does. A
// task outcome's own class (saxhook.Reads) stands for the assertion, as it always has.
func (st *judgeState) provedOn(r aRes) bool {
	if !st.provesCase(r) {
		return false
	}
	c := st.provingClass(r)
	if r.out.dyn && r.out.noProof {
		// What it read proves nothing (or less) on this record: a task outcome's class doesn't
		// stand. An author's declaration (ProvesOutcome) does, as it does for any check.
		if r.a.proves == runfiles.ReadsDeclared {
			return true
		}
		return st.rec.mayProve(r.out.held)
	}
	if r.reads != "" && c == r.reads && c != runfiles.ReadsAnswer && c != runfiles.ReadsTransition && c != runfiles.ReadsExerciseAnswer {
		return true
	}
	if r.out.dyn {
		return st.rec.mayProve(r.out.held)
	}
	return c != runfiles.ReadsAnswer && c != runfiles.ReadsTransition && c != runfiles.ReadsExerciseAnswer
}

// mayProve reports whether class c, held, proves the task of the case being judged
// (runfiles.ProvingReads): with an exercise, only its evidence (exerciseClass); with an exercise
// prompt, only the evidence judge; an answer only
// when the case's credentials have a scope it may come from.
func (r *Record) mayProve(c string) bool {
	if r == nil || !runfiles.ProvingReads(c, r.oneOff) || r.exerciseCase && !exerciseClass(c, r.localCase) ||
		c == runfiles.ReadsExerciseAnswer && !(r.exerciseCase && r.localCase) || r.promptCase && c != runfiles.ReadsJudgeEvidence {
		return false
	}
	return c != runfiles.ReadsAnswer || len(r.answerScope) > 0
}

// provingStakes reports whether the assertion being judged is a deciding requirement (not a
// Never, not advice, not under Not, not a Branch's or Switch's condition): only then can a judged
// branch it would grade prove the task.
func (r *Record) provingStakes() bool {
	return r != nil && r.stakes.Deciding && !r.stakes.FailsWhen && !r.inCondition
}

// composeHeld is what a composite held, given what its holding parts did: the strongest of them
// that proves the case's task (mayProve), else all of them folded with f (weaker for Either,
// stronger for Both).
func (r *Record) composeHeld(held []string, f func(a, b string) string) string {
	best, fold := "", ""
	for i, h := range held {
		if r.mayProve(h) {
			best = stronger(best, h)
		}
		if i == 0 {
			fold = h
		} else {
			fold = f(fold, h)
		}
	}
	return cmp.Or(best, fold)
}

// undecidedConditions are an assertion for each Branch or When condition that was reached and
// left undecided: which requirements apply isn't known, so the run doesn't pass when one decides
// (a deciding assertion sits under its arm, or under any arm of its Switch).
// fromBaseline says, for each, whether a baseline made it.
func (st *judgeState) undecidedConditions() (out []verdict.Assertion, fromBaseline []bool) {
	for id, a := range st.arms {
		if !a.undecided {
			continue
		}
		va := verdict.Assertion{
			Kind: "require", Description: "the condition is decided: when " + a.cond.desc, Name: a.cond.name,
			Group: a.group, Branch: st.armConds(a.parents), Applied: true, Undecided: true, NotJudged: a.notJudged, Outage: a.outage != "",
			File: a.file, Line: a.line, Source: verdict.SourceCode, Role: verdict.RoleDecides, Custom: a.cond.custom,
			Reason: "undecided: which requirements apply isn't known",
		}
		if a.cond.judged {
			va.Source = verdict.SourceJudged
		}
		if !st.armDecides(id) {
			va.Role = verdict.RoleAdvises
		} else {
			va.BranchBasis = st.armBasis(a.parents)
		}
		if a.notJudged {
			va.Reason = "not judged: no judge was available, so which requirements apply isn't known"
		}
		if j := a.j; j != nil {
			va.Evidence = j.Evidence
			va.Judge = &verdict.JudgeRun{Model: j.Model, Samples: j.Samples, Cached: j.Cached, Protocol: j.Protocol, PackSHA256: j.PackSHA256, RubricSHA256: j.RubricSHA256}
		}
		out = append(out, va)
		fromBaseline = append(fromBaseline, a.baseline)
	}
	return out, fromBaseline
}

// disagreements notes where, in one t.Run group, a judged assertion's verdict differs from the
// code assertions': the code ones all pass and the judged one fails, or the reverse.
func disagreements(as []verdict.Assertion) []string {
	type group struct {
		name           string
		code, judged   []verdict.Assertion
		codeFailedDesc []string
	}
	var order []string
	groups := map[string]*group{}
	for _, a := range as {
		if !a.Applied || a.Undecided {
			continue
		}
		// Assertions outside any t.Run group count as one group: the case.
		key := strings.Join(a.Group, "\x00")
		g := groups[key]
		if g == nil {
			name := strings.Join(a.Group, " / ")
			if name == "" {
				name = "the case"
			}
			g = &group{name: name}
			groups[key] = g
			order = append(order, key)
		}
		if a.Judged() {
			g.judged = append(g.judged, a)
		} else {
			g.code = append(g.code, a)
			if !a.Pass {
				g.codeFailedDesc = append(g.codeFailedDesc, a.Description)
			}
		}
	}
	var out []string
	for _, key := range order {
		g := groups[key]
		if len(g.code) == 0 {
			continue
		}
		codePass := len(g.codeFailedDesc) == 0
		for _, j := range g.judged {
			if j.Pass == codePass {
				continue
			}
			if codePass {
				out = append(out, fmt.Sprintf("disagreement in %q: the code assertions pass, the judged assertion fails: %s", g.name, j.Description))
			} else {
				out = append(out, fmt.Sprintf("disagreement in %q: the judged assertion passes (%s), the code assertions fail: %s", g.name, j.Description, strings.Join(g.codeFailedDesc, "; ")))
			}
		}
	}
	return out
}

// baseline is a check every case of a suite gets.
type baseline struct {
	name  string
	check func(t *T, r *Record)
}

// Baseline adds checks every case gets (never reach production, no secrets in tracked files),
// run after the case's own Check.
func Baseline(name string, check func(t *T, r *Record)) Option {
	return func(s *Suite) { s.baselines = append(s.baselines, baseline{name, check}) }
}

// baselineChecks are the suite's baselines, which every case gets.
func (s *Suite) baselineChecks() []baseline {
	if s == nil {
		return nil
	}
	return s.baselines
}

// judge runs a case's Check and baselines over a record. A Check that panics is recorded as a
// failed requirement, so judging always finishes.
// codeRole and judgeRole are the suite's Verdicts, set before anything is judged: a Judge
// assertion reads its role as it's evaluated (an advisory one doesn't escalate as a deciding one).
func judge(r *Record, c Case, bls []baseline, codeRole, judgeRole Role) *judgeState {
	t := newT(r)
	t.st.codeRole, t.st.judgeRole, t.st.caseJudged = codeRole, judgeRole, c.JudgedRole
	t.st.oneOff = c.OneOff && c.Exercise == nil && c.ExercisePrompt == nil
	t.st.exercise = c.Exercise != nil
	t.st.prompt = c.ExercisePrompt != nil && c.Exercise == nil
	t.st.local = c.Local && c.Exercise != nil
	if r != nil {
		r.answerScope = answerScope(c.World)
		r.exerciseCase, r.expectErrors, r.exerciseDecl = c.Exercise != nil, c.ExpectErrors, c.Exercise
		r.promptCase, r.localCase, r.retryCase = t.st.prompt, t.st.local, c.Retry != nil
		r.oneOff = t.st.oneOff
		r.gradesJudgedBranch = c.V2 || c.Exercise != nil || c.ExercisePrompt != nil
	}
	run := func(name string, baseline bool, f func(*T, *Record)) {
		defer func() {
			if p := recover(); p != nil {
				t.st.results = append(t.st.results, aRes{kind: "require", applied: true, out: outcome{panicked: panicText(p)}, baseline: baseline,
					a: Assertion{desc: fmt.Sprintf("%s finishes without panicking (it panicked: %s)", name, panicText(p)), role: Decide}})
			}
		}()
		if f != nil {
			f(t, r)
		}
	}
	run("Check", false, c.Check)
	for _, b := range bls {
		sub := *t
		sub.group, sub.baseline = []string{"baseline " + b.name}, true
		run("baseline "+b.name, true, func(_ *T, r *Record) {
			// A baseline reads what the exercised app did too: it never proves the task.
			if r != nil {
				r.baselineView = true
				defer func() { r.baselineView = false }()
			}
			b.check(&sub, r)
		})
	}
	if r != nil && r.r != nil {
		// What sax saw fail the run (a local MCP server that never started) fails it whatever the
		// Check found, in a group of its own: never the Check's, so it makes no disagreement note.
		for _, f := range r.r.Failures {
			t.st.results = append(t.st.results, aRes{kind: "require", applied: true, out: outcome{failed: f.Why}, baseline: true,
				group: []string{runFailureGroup}, a: Assertion{desc: f.What, role: Decide}})
		}
	}
	return t.st
}

// runFailureGroup is the group of the assertions a run's failures make (rec.Record.Failures):
// what sax saw fail the run whatever its Check found.
const runFailureGroup = verdict.RunFailureGroup

// roles are the suite's Verdicts (zero, Decide, for none).
func (s *Suite) roles() (codeRole, judgeRole Role) {
	if s == nil {
		return 0, 0
	}
	return s.codeRole, s.judgeRole
}

// judgeCase judges a record against a case (and its suite's baselines); for the runner.
func judgeCase(r *Record, c Case, s *Suite) verdict.Run {
	if s != nil {
		r.withProduct(&s.product)
	}
	// The static view runs first, so a Check's side effects (a test's captured values) are the
	// run's own.
	canDecide, canProve := staticDecides(c, s)
	codeRole, judgeRole := s.roles()
	st := judge(r, c, s.baselineChecks(), codeRole, judgeRole)
	v := st.verdict(canDecide)
	gradeFacts(r, c, s, st, &v)
	// Whether the Check has a deciding requirement that could prove the task, on this run or the
	// empty record, applied or not (an arm not taken lists its own too): a case with none reads
	// the reply alone (verdict.Run.NoProvingCheck).
	v.NoProvingCheck = !v.Pick && !canProve && !slices.ContainsFunc(st.results, func(x aRes) bool { return !x.baseline && st.provingDecides(x) })
	return v
}

// staticDecides is the static view of a case: whether its Check can make a deciding assertion,
// read as validate reads it, by judging the empty record (the case's Repo, no judge, no
// baselines), never from the run being judged. A deciding assertion counts whether it applied
// or not (one under an arm not taken is listed too), and so does a panic. It isn't cached: it runs
// the Check once more, on a record with no requests and no judge. canProve says whether one of
// its deciding requirements could prove the task there (provingDecides).
func staticDecides(c Case, s *Suite) (decides, canProve bool) {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	if s != nil {
		rec.withProduct(&s.product)
	}
	st := judge(rec, c, nil, codeRole, judgeRole)
	for _, r := range st.results {
		if !r.baseline && st.roleOf(r.a, false) != Advise {
			decides = true
		}
		if !r.baseline && st.provingDecides(r) {
			canProve = true
		}
	}
	return decides, canProve
}

// nothingDecided says why a verdict decided nothing ("" when it decided): no assertion of the
// Check's own (fromBaseline, parallel to as, marks a baseline's, as validate's checkReaches reads
// them; a group's name doesn't make one) that decides applied to
// the run. A failed deciding assertion, a baseline's too, decides (the run fails, not incomplete).
// A case that can't decide isn't incomplete: its Check can make no deciding assertion (canDecide,
// the static view: staticDecides) and every assertion it made on this run advises (advisory
// only), or it made none and recorded a metric in a suite whose Verdicts are both Advise
// (measured: measurement only). The static view only adds incompleteness: a deciding assertion
// this run made that didn't apply makes it incomplete whatever the static view says.
func nothingDecided(as []verdict.Assertion, fromBaseline []bool, measured, canDecide bool) string {
	made, decides := false, false
	for i, a := range as {
		if a.Applied && a.Decides() && (a.Undecided || !a.Pass) {
			return ""
		}
		if fromBaseline[i] {
			continue
		}
		made = true
		if a.Decides() {
			if a.Applied {
				return ""
			}
			decides = true
		}
	}
	if !decides && !canDecide && (made || measured) {
		return ""
	}
	return "nothing decided: no deciding assertion of the Check applied to this run (did the Check return before its assertions, or take a Branch without Otherwise, or an Otherwise(nil)?), so it neither passes nor fails"
}

// judgeSpec is one Judge assertion.
type judgeSpec struct {
	rubric string
	cfg    judgeConfig
}

func judgeA(rubric string, opts []JudgeOption) Assertion {
	var cfg judgeConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if cfg.samples < 1 {
		cfg.samples = 1
	}
	spec := &judgeSpec{rubric: rubric, cfg: cfg}
	invalid := ""
	if strings.TrimSpace(rubric) == "" {
		invalid = "Judge with an empty rubric asks the judge nothing"
	}
	reads, proves := runfiles.ReadsReply, "" // a judge of the conversation proves nothing
	if cfg.deliverable != nil {
		// The deliverable's last run: observed from a complete process trace, else as the shell
		// text reads it (basisOn).
		reads, proves = runfiles.ReadsJudge, runfiles.ReadsJudge
	}
	return Assertion{
		desc:    rubric,
		judge:   spec,
		judged:  true,
		invalid: invalid,
		reads:   reads,
		proves:  proves,
		eval:    func(r *Record) outcome { return r.judgeOutcome(spec) },

		basisByTrace: cfg.deliverable != nil,
		delivJudged:  delivOf(cfg.deliverable),
	}
}

// judgeOutcome grades spec over the record, or reports it not judged when there's no judge. A record listing
// unregistered secret-looking values (rec.Record.UnrecognizedSecrets) is judged as any other.
func (r *Record) judgeOutcome(spec *judgeSpec) outcome {
	if d := spec.cfg.deliverable; d != nil && r != nil {
		r.deliverable(*d)
		// Before the judge: a program that never ran fails, with or without a judge.
		if _, _, ran := r.bundler().Deliverable(*d, nil); !ran {
			if bundle.Traced(r.r) {
				return outcome{why: "the deliverable never ran: the process trace shows no run of " + d.Name()}
			}
			return outcome{why: "the deliverable never ran: no top-level command ran " + d.Name()}
		}
	}
	if r == nil || r.judge == nil {
		return outcome{undecided: true, notJudged: true}
	}
	if r.judge.NoKey {
		return outcome{undecided: true, notJudged: true}
	}
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// The shared bundle, then the files this rubric names: the cache keys on both. A deliverable's
	// judge reads its section alone.
	var shared, files string
	var cuts []bundle.Cut
	if d := spec.cfg.deliverable; d != nil {
		shared, cuts, _ = r.bundler().Deliverable(*d, r.strip)
	} else {
		shared = r.evidence()
		var filesCut string
		files, filesCut = r.bundler().RubricFiles(spec.rubric)
		cuts = r.bundler().Cuts()
		if filesCut != "" {
			cuts = append(slices.Clip(cuts), bundle.Cut{Key: "files", What: filesCut})
		}
	}
	stakes := r.stakes
	stakes.Cut = len(cuts) > 0
	j := r.judge.Grade(ctx, spec.rubric, shared+files, spec.cfg.samples, stakes)
	// An outage that kept the samples from a majority is sax's side, as for criteria: where the
	// judgment decides, it voids the run rather than failing it (outcome.outage). Read before a cut
	// can turn an answer undecided.
	outage := ""
	if why, down := judgeDown(j.Samples); j.Undecided && down {
		outage = "the judge couldn't be reached: " + why
	}
	if stakes.FailsWhen && !j.Pass && !j.Undecided {
		if files == "" && slices.Contains(j.Sections, "files") {
			j.SectionsKnown = false // a section this bundle doesn't have: read as resting on every one
		}
		if why := cutUndecided(cuts, j); why != "" {
			if j.Reason != "" {
				why += "; the judge said: " + j.Reason
			}
			j.Undecided, j.Reason = true, why
		}
	}
	return outcome{ok: j.Pass && !j.Undecided, undecided: j.Undecided, j: &j, outage: outage}
}

// cutUndecided says why an answer that passes an assertion passing when its rubric isn't met (a
// Never's "not met") is undecided, "" when it stands: a section it rests on was cut to fit, so it
// may rest on what the bundle doesn't show. It rests on the sections the judge named
// (Judgment.Sections); when a sample that agrees named none (a decision-only judge, an answer
// that left them out or named one sax doesn't know), on every section.
func cutUndecided(cuts []bundle.Cut, j llm.Judgment) string {
	var hit []string
	for _, c := range cuts {
		if !j.SectionsKnown || slices.Contains(j.Sections, c.Key) {
			hit = append(hit, bundle.SectionNames[c.Key]+" ("+c.What+")")
		}
	}
	if len(hit) == 0 {
		return ""
	}
	rests := "the judge's answer rests on it"
	if len(hit) > 1 {
		rests = "the judge's answer rests on them"
	}
	if !j.SectionsKnown {
		rests = "the judge didn't say which sections its answer rests on"
	}
	return "undecided: the bundle cut " + joinOr(hit, "and") + " to fit, and " + rests +
		", so an assertion that passes when the rubric isn't met can't rest on what the bundle doesn't show"
}

// evidence is the bundle a judge reads, built once per record.
func (r *Record) evidence() string { return r.bundler().Shared() }

// bundler is the record's evidence bundle (internal/bundle), made once.
func (r *Record) bundler() *bundle.Bundle {
	r.bundleOnce.Do(func() { r.bnd = bundle.New(r.bundleInput()) })
	return r.bnd
}

// bundleInput is what the record's bundle is built from: the record, the run's redaction and the
// workspace (its end, its start and its git-ignore rules).
func (r *Record) bundleInput() bundle.Input {
	in := bundle.Input{Rec: r.r, Redactor: r.red, Secrets: r.secrets, Formats: r.formats()}
	if ws := r.Workspace(); ws != nil {
		if ws.fs != nil {
			in.End = bundleFS{ws.fs}
		}
		if ws.start != nil {
			in.Start = bundleFS{ws.start}
		}
		in.Ignored = ws.ignore().ignored
	}
	return in
}

// bundleFS is a workspace snapshot as internal/bundle reads it.
type bundleFS struct{ fs wsFS }

func (b bundleFS) List() []string               { return b.fs.list() }
func (b bundleFS) Read(p string) ([]byte, bool) { return b.fs.read(p) }
func (b bundleFS) ReadMax(p string, max int64) ([]byte, error) {
	data, err := b.fs.readMax(p, max)
	if errors.Is(err, sandbox.ErrTooLarge) {
		err = bundle.ErrTooLarge
	}
	return data, err
}

// judgeEngine is the judge's model side (internal/llm): samples, majority, the cache.
type judgeEngine = llm.Engine

// stubJudge wraps a function as a judge, for saxtest.
func stubJudge(f func(rubric, bundle string) (bool, string)) *judgeEngine {
	return llm.NewEngine(llm.FuncProvider{Provider: "stub", ModelName: "stub", F: func(rubric, bundle string) verdict.Sample {
		pass, reason := f(rubric, bundle)
		s := verdict.Sample{Pass: pass, Reason: reason}
		if _, cites, ok := strings.Cut(reason, "; cites "); ok {
			s.Evidence = strings.Fields(cites) // a stub's evidence list, for the evidence judge
		}
		return s
	}}, "")
}

// hasDecidingJudges reports whether a case makes judged assertions that decide its verdict, or
// branches on a judged condition that decides which deciding assertions apply. A case whose
// judges only advise can run without the judge's key; they report "not judged".
//
// A Check that branches on Holds(Judge(...)) on the empty record counts too: without the judge
// every such Holds reads false. (Engine.Judged also counts Holds(sax.Judge(...)) in the source of
// Drive and Check, which the empty record may not reach.)
func hasDecidingJudges(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	st := judge(rec, c, s.baselineChecks(), codeRole, judgeRole)
	if rec.heldJudged {
		return true
	}
	for _, r := range st.results {
		if r.a.judged && st.roleOf(r.a, r.baseline) != Advise {
			return true
		}
	}
	for id, a := range st.arms {
		if !a.def && a.cond.judged && st.armDecides(id) {
			return true
		}
	}
	return false
}

// armDecides reports whether a deciding assertion sits under an arm, or, for a Switch's arm,
// under any arm of that Switch (an undecided When moves the Switch on to the next arm).
func (st *judgeState) armDecides(id int) bool {
	under := map[int]bool{id: true}
	if sw := st.arms[id].sw; sw >= 0 {
		for _, other := range st.switches[sw].arms {
			under[other] = true
		}
	}
	for _, r := range st.results {
		if st.roleOf(r.a, r.baseline) == Advise {
			continue
		}
		for _, arm := range r.arms {
			if under[arm] {
				return true
			}
		}
	}
	return false
}

// usesCriteria reports whether a case's Check (or its baselines) has criteria (the evidence
// judge) anywhere: in an assertion it makes or a condition it branches on, read from what judging
// the empty record built (an arm not taken, or a part a composite's short circuit skipped,
// included), or evaluated there.
func usesCriteria(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	st := judge(rec, c, s.baselineChecks(), codeRole, judgeRole)
	if rec.criteriaSeen {
		return true
	}
	for _, r := range st.results {
		if r.a.criteria {
			return true
		}
	}
	for _, a := range st.arms {
		if !a.def && a.cond.criteria {
			return true
		}
	}
	return false
}

// hasJudges reports whether a case's Check (or its baselines) makes judged assertions or branches
// on a judged condition, found by judging the empty record with no judge.
func hasJudges(c Case, s *Suite) bool {
	codeRole, judgeRole := s.roles()
	rec := newFake(s.repoDir(c.World.Repo)).record()
	st := judge(rec, c, s.baselineChecks(), codeRole, judgeRole)
	if rec.heldJudged {
		return true
	}
	for _, r := range st.results {
		if r.a.judged {
			return true
		}
	}
	for _, a := range st.arms {
		if !a.def && a.cond.judged {
			return true
		}
	}
	return false
}

// delivOf is d as a list: none when nil.
func delivOf(d *bundle.Deliverable) []bundle.Deliverable {
	if d == nil {
		return nil
	}
	return []bundle.Deliverable{*d}
}
