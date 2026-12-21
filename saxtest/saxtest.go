// Package saxtest runs a suite's checks under go test, against hand-built records, with no agent,
// sandbox or network:
//
//	func TestCancelCheck(t *testing.T) {
//		res := saxtest.Judge(t, acme.Suite(), acme.CancelPrintJob, func(f *sax.Fake) {
//			f.Var("order", "BS-1043")
//			f.Request("POST", "https://api.sandbox.acmeprint.example/print-jobs/", 201,
//				`{"external_id": "BS-1043"}`).Response(`{"id": 42}`)
//		})
//		if res.Passed() {
//			t.Fatal("passed without a cancel")
//		}
//	}
package saxtest

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/standardax/sax"
	"github.com/standardax/sax/internal/manifest"
	"github.com/standardax/sax/internal/saxhook"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/internal/verdict"
	"github.com/standardax/sax/results"
)

// Judge runs c's Check, in the suite s, against the record p builds, and returns the verdicts:
// s's baselines run too, its product's secret formats are read and its verdict roles (Verdicts)
// apply. A nil s means none: no baselines, an empty product, the default roles. Pass the suite the
// case is in (Suite()), or nil for a case that stands alone.
//
// No model grades judged assertions (sax.Judge) here: they are reported not judged, which makes
// a deciding one undecided and the result not passed, unless StubJudge supplies a grader.
func Judge(t testing.TB, s *sax.Suite, c sax.Case, p sax.Proof, opts ...Option) Result {
	t.Helper()
	if c.Check == nil {
		t.Errorf("saxtest: case %q has no Check", c.ID)
		return Result{}
	}
	return Result{run: saxhook.Case(c, s).Judge(p, stubOf(opts)), judged: true}
}

// Option configures Judge.
type Option func(*options)

type options struct {
	stub func(rubric, evidence string) (bool, string)
}

// StubJudge grades judged assertions with f instead of a model: f gets the rubric and the
// evidence bundle a model would read (the turns, the agent's actions, the final reply and the
// workspace diff) and returns the verdict and its reason.
func StubJudge(f func(rubric, evidence string) (pass bool, reason string)) Option {
	return func(o *options) { o.stub = f }
}

func stubOf(opts []Option) any {
	var o options
	for _, f := range opts {
		if f != nil {
			f(&o)
		}
	}
	if o.stub == nil {
		return nil
	}
	return o.stub
}

// Blocks reports whether the guard g would block r in a run: g compiled as the proxy gets it and
// evaluated by the proxy's own code (method, patterns, When, WhenParam, WhenHeader, BlockGraphQL;
// a body it can't read whole or decode blocks a guard that reads bodies). r needs an absolute URL
// (httptest.NewRequest("POST", "https://api.example.com/v1/orders", body)); its body is consumed.
// Refs in g's conditions (VarRef, StateRef, RunIDRef, InboxRef) read the record refs build
// (f.Var, f.State); without one they match nothing, as in a run where they have no value. A guard
// the proxy can't enforce, or a tool guard (BlocksCall), fails t.
func Blocks(t testing.TB, g sax.Guard, r *http.Request, refs ...sax.Proof) bool {
	t.Helper()
	ok, err := saxhook.Case(nil, nil).Blocks(g, r, proofOf(refs))
	if err != nil {
		t.Errorf("saxtest.Blocks: %v", err)
	}
	return ok
}

// BlocksCall is Blocks for a tool guard (BlockTool): whether it refuses a call of tool on the
// MCP server with args (JSON; "" for none).
func BlocksCall(t testing.TB, g sax.Guard, server, tool, args string, refs ...sax.Proof) bool {
	t.Helper()
	var raw []byte
	if args != "" {
		raw = []byte(args)
	}
	ok, err := saxhook.Case(nil, nil).Blocks(g, saxhook.ToolCall{Server: server, Tool: tool, Args: raw}, proofOf(refs))
	if err != nil {
		t.Errorf("saxtest.BlocksCall: %v", err)
	}
	return ok
}

// proofOf joins proofs into one (nil for none).
func proofOf(ps []sax.Proof) any {
	if len(ps) == 0 {
		return nil
	}
	return sax.Proof(func(f *sax.Fake) {
		for _, p := range ps {
			if p != nil {
				p(f)
			}
		}
	})
}

// Turn is a turn Drive sent, with the reply the script gave it.
type Turn struct {
	Name    string // "start", a Named name, or "2", "3"...
	Kind    string // "start", "say", "hint", "ask" or "persona" (Message is then its system prompt)
	Message string
	Reply   string
}

// Drive plays c's Drive, in the suite s (what Driver's handles read of it; nil for none), with no
// agent: each turn it sends gets reply's answer, and returns the turns it sent, so follow-up logic
// ("hint only if nothing was done yet") can be tested both ways. reply gets the turn and the record
// so far, a Fake it may add to (events go in the turn being played), which Session.Now reads; its
// result is the turn's reply text. setup, if given, builds the record before Drive starts (f.State
// for Driver.State). Waits return at once, Grade doesn't run, and the case's turn limit ends Drive
// as it would a run. A Drive that panics or never starts the agent fails t.
func Drive(t testing.TB, s *sax.Suite, c sax.Case, reply func(f *sax.Fake, turn Turn) string, setup ...sax.Proof) []Turn {
	t.Helper()
	fn := func(f *sax.Fake, kind, name, msg string) string {
		if reply == nil {
			return ""
		}
		return reply(f, Turn{Name: name, Kind: kind, Message: msg})
	}
	var pre any
	if p := proofOf(setup); p != nil {
		pre = p
	}
	turns, incomplete := saxhook.Case(c, s).Drive(fn, pre)
	if incomplete != "" && !strings.HasPrefix(incomplete, "turn limit") {
		t.Errorf("saxtest.Drive: %s", incomplete)
	}
	out := make([]Turn, len(turns))
	for i, tr := range turns {
		out[i] = Turn{Name: tr.Name, Kind: tr.Kind, Message: tr.Message, Reply: tr.Reply}
	}
	return out
}

// Validate runs sax validate's offline proofs on each of a suite's cases and the determinism
// analyzer over the test's working directory (under go test, the test's package directory), fails
// t for each finding and logs each of the analyzer's warnings. It is narrower than validate: it
// skips the proofs' warnings, the harness findings and the checks of the suite's folder (sax.lock,
// grading trust, limits, the escalation threshold, pick studies' Repo and leaks), so run validate
// too. A warning "no sax.Case literal" says the analyzer checked nothing (the
// suite's source is in another directory: use ValidateAt).
func Validate(t testing.TB, s *sax.Suite) {
	t.Helper()
	validate(t, s, "")
}

// ValidateAt is Validate for the suite's package directory dir, as validate's -suite-dir: the
// analyzer reads dir's source and World.Repo is relative to dir. A dir with no Go source, or one
// that can't be read, fails t.
func ValidateAt(t testing.TB, s *sax.Suite, dir string) {
	t.Helper()
	if dir == "" {
		dir = "."
	}
	validate(t, s, dir)
}

func validate(t testing.TB, s *sax.Suite, dir string) {
	t.Helper()
	findings, warnings := saxhook.Suite(s).Offline(dir)
	for _, w := range warnings {
		t.Log(w)
	}
	for _, f := range findings {
		t.Error(f)
	}
}

// Findings are the offline proofs' findings over the working directory, for tests of the proofs
// themselves.
func Findings(s *sax.Suite) []string {
	findings, _ := saxhook.Suite(s).Offline("")
	return findings
}

// Result is a judged record. The zero Result (a missing entry in a table of results) was never
// judged, and never passes.
type Result struct {
	run    verdict.Run
	judged bool // false: nothing was judged (no Check, the zero Result)
}

// Passed holds when the run settled pass (State is "pass"), as sax run and sax report count a pass:
// every deciding assertion that applied passed, a check that proves the task was done held, and no
// key rule, request cap or fault stands against it. A case whose checks all hold but that nothing
// proves done (one that reads the reply alone) is not graded, so it doesn't pass; AssertionsPassed
// reads the deciding assertions alone. Never when nothing was judged (the case has no Check, or the
// Result is the zero one).
//
// Before sax v0.2.17, Passed meant what AssertionsPassed does.
func (r Result) Passed() bool { return r.judged && r.run.State == verdict.StatePass }

// AssertionsPassed holds when every deciding assertion that applied passed (none undecided) and
// the verdict decided something (it isn't incomplete), whatever the settled state: a check-level
// result, for a test of the checks themselves. Never when nothing was judged.
func (r Result) AssertionsPassed() bool { return r.judged && r.run.Passed() }

// State is the run's settled state, as sax run and sax report count it: "pass", "fail",
// "not_graded", "void" or "no_verdict" (verdict.Settle; docs/run/results.md). Passed is State
// "pass". "" for a Result nothing was judged for.
func (r Result) State() string {
	if !r.judged {
		return ""
	}
	return r.run.State
}

// StateWhy says why the run settled as State, in words; "" for a Result nothing was judged for.
func (r Result) StateWhy() string {
	if !r.judged {
		return ""
	}
	return r.run.StateWhy
}

// Failed says why the result doesn't pass: "not judged" for a Result nothing was judged for;
// else "incomplete: " and why, for a verdict that decided nothing, then the descriptions of
// failed deciding assertions, a constraint's prefixed "never: " and an undecided judged one's
// "undecided: ". Advising assertions aren't listed. Last, when the run didn't settle pass, the
// state and why ("not_graded: no check that proves the task was done ...", "void: ..."), unless
// it's a fail the assertions listed already say.
func (r Result) Failed() []string {
	if !r.judged {
		return []string{"not judged"}
	}
	out := r.failedAssertions()
	// The settled state when it adds to them: always unless it's the failure of a deciding check
	// the assertions above already say (a void, a not graded run, a key rule, the request cap).
	if r.run.State != "" && r.run.State != verdict.StatePass &&
		(len(out) == 0 || r.run.State != verdict.StateFail || !strings.HasPrefix(r.run.StateWhy, "a deciding check failed")) {
		out = append(out, r.run.State+": "+r.run.StateWhy)
	}
	return out
}

// failedAssertions are Failed's lines for the verdict and its assertions.
func (r Result) failedAssertions() []string {
	var out []string
	if r.run.Incomplete != "" {
		out = append(out, "incomplete: "+r.run.Incomplete)
	}
	for _, a := range r.run.Assertions {
		if a.Pass || !a.Applied || !a.Decides() {
			continue
		}
		if a.Undecided {
			out = append(out, "undecided: "+a.Description)
		} else if a.Kind == "never" {
			out = append(out, "never: "+a.Description)
		} else {
			out = append(out, a.Description)
		}
	}
	return out
}

// Holds reports whether the assertion with this description held: for a Never, whether the
// thing it forbids happened. When several have the description, the first one applied counts
// (an arm not taken doesn't shadow the one taken), else the first; false when none has it.
// HoldsNamed looks an assertion up by its As name.
func (r Result) Holds(desc string) bool {
	return r.holds(func(a verdict.Assertion) bool { return a.Description == desc })
}

// HoldsNamed is Holds for the assertion named name with As. False when none has the name; when
// several have it, the first applied counts, else the first.
func (r Result) HoldsNamed(name string) bool {
	return r.holds(func(a verdict.Assertion) bool { return a.Name != "" && a.Name == name })
}

// holds is the first applied assertion match picks, else its first; false for none.
func (r Result) holds(match func(verdict.Assertion) bool) bool {
	first := -1
	for i, a := range r.run.Assertions {
		if !match(a) {
			continue
		}
		if a.Applied {
			return a.Holds
		}
		if first < 0 {
			first = i
		}
	}
	return first >= 0 && r.run.Assertions[first].Holds
}

// Run is the full verdict, as verdict.json holds it: every assertion with its kind, description,
// verdict, matched events and location, and the metrics and notes.
func (r Result) Run() results.Verdict { return r.run }

// String lists every assertion and its verdict, for test failure messages, and then why an
// incomplete verdict decided nothing; "not judged" for a Result nothing was judged for.
func (r Result) String() string {
	if !r.judged {
		return "not judged\n"
	}
	var sb strings.Builder
	for _, a := range r.run.Assertions {
		mark := "ok  "
		if a.Undecided {
			mark = "UNDC"
		} else if !a.Pass {
			mark = "FAIL"
		} else if !a.Applied {
			mark = "n/a "
		}
		role := ""
		if !a.Decides() {
			role = " (advises)"
		}
		fmt.Fprintf(&sb, "%s %-7s %s%s\n", mark, a.Kind, a.Description, role)
		switch {
		case a.Judged() && a.Reason != "":
			fmt.Fprintf(&sb, "     judge: %s\n", a.Reason)
		case a.Reason != "": // a code assertion's: why it panicked
			fmt.Fprintf(&sb, "     %s\n", a.Reason)
		}
	}
	if r.run.Incomplete != "" {
		fmt.Fprintf(&sb, "incomplete: %s\n", r.run.Incomplete)
	}
	if r.run.State != "" {
		fmt.Fprintf(&sb, "state: %s (%s)\n", r.run.State, r.run.StateWhy)
	}
	return sb.String()
}

// ManifestOptions configures Manifest.
type ManifestOptions struct {
	SuiteDir string // the suite's package directory (default "."): its source, Repo and lock
	// ReferenceRun is a saved run folder (or a validate -live run folder holding one folder per
	// case) whose turns stand for Drive's.
	ReferenceRun string
	JSON         bool
	// CasesOnly leaves out the pick studies (a manifest of one case or a selection).
	CasesOnly bool
	// Verbose prints the full text: every field, each check's matcher text, Drive's turns and
	// branches with their line numbers (manifest -v).
	Verbose bool
	// ASCII prints [ ], | and -> in place of ☐, · and → (NO_COLOR or TERM=dumb).
	ASCII bool
	// Diff prints what changed since an accepted version instead of the manifest: "accepted"
	// (the suite's sax.manifest.json, which accept writes), a file a manifest -json wrote, or a
	// git revision whose sax.manifest.json is read.
	Diff string
}

// Manifest writes the manifest of the suite's cases (all when cases is nil) and its pick
// studies, as the manifest command does: the summary a person approves, the full text with
// Verbose, JSON, or with Diff what changed since an accepted version. A suite's golden test
// calls it, so a change to what a person approves is a change to review.
func Manifest(w io.Writer, s *sax.Suite, cases []sax.Case, o ManifestOptions) error {
	var ids []string
	if cases != nil {
		ids = []string{}
		for _, c := range cases {
			ids = append(ids, c.ID)
		}
	}
	m, err := saxhook.Suite(s).Engine.Manifest(ids, suite.ManifestInput{SuiteDir: o.SuiteDir, ReferenceRun: o.ReferenceRun, CasesOnly: o.CasesOnly})
	if err != nil {
		return err
	}
	return manifest.Render(w, m, manifest.Options(o))
}
