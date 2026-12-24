// Package saxhook connects package saxtest, and the tests of packages that read a run, to package
// sax's unexported evaluation without growing sax's public API: typed factories, which package
// sax sets in its init (ConfigPreflight aside: package saxconfig sets it); nothing else should.
package saxhook

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/standardax/sax/internal/bundle"
	"github.com/standardax/sax/internal/preflight"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
)

var (
	// Suite lowers s (a *sax.Suite) as sax.Main does: for cli.JudgeRun in the tests of checks and
	// sax-check, and saxtest.Findings.
	Suite func(s any) *suite.Suite
	// Case is one case, c (an sax.Case, or nil for Blocks alone), judged in suite (a *sax.Suite:
	// its baselines, product and verdict roles); nil or a nil *sax.Suite for none.
	Case func(c, suite any) suite.CaseEngine

	// At sets where the next assertions, branches and switches of t (a *sax.T) are, in place of
	// the Go caller's file and line: a config suite's JSON location ("vendor.json#/cases/0/checks/3").
	// "" goes back to the caller's file and line.
	At func(t any, where string)
	// Reads sets what the next assertions of t (a *sax.T) read, for verdict.json's "reads": a task
	// outcome's evidence class ("program_output", "response", "reply"...). "" clears it.
	Reads func(t any, reads string)
	// JudgeDeliverable is a judged assertion (a sax.Assertion) grading rubric samples times on
	// d's last run alone (bundle.Deliverable), never the conversation; it fails, without a judge,
	// when nothing ran d.
	JudgeDeliverable func(rubric string, samples int, d bundle.Deliverable) any
	// DeliverableRuns are the runs of d on r (a *sax.Record), a sax.Commands: an outcome's
	// deliverable_runs, each assertion over them recording its basis (verdict.Assertion.Basis).
	DeliverableRuns func(r any, d bundle.Deliverable) any
	// OutcomeApplied is the deciding requirement (a sax.Assertion), named label, that an outcome
	// check adds to say whether any of its deciding assertions applied. validate exempts it, and only
	// it, from failing on an empty record: an outcome's own assertions are what must.
	OutcomeApplied func(label string, applied bool) any
	// Applied reports whether t's (a *sax.T's) assertions apply: false under a Branch or When arm
	// that wasn't taken.
	Applied func(t any) bool
	// Unapplied is t (a *sax.T) with its assertions not applying, as under an arm not taken, but
	// without an arm: an outcome's check that would pass only because the file it reads isn't there
	// (verdict.Assertion.Applied false).
	Unapplied func(t any) any
	// OutcomeFile is the workspace file an outcome names by p on r (a *sax.Record), a sax.File: read
	// where bundle.ResolveFile finds it (at), still named p.
	OutcomeFile func(r any, p string, d bundle.Deliverable) (file any, at string)
	// OutputWritten reports whether r (a *sax.Record) shows d, the delivered program, wrote the
	// file p as the session left it, so reading it reads the program's output.
	OutputWritten func(r any, p string, d bundle.Deliverable) bool
	// Holds reports whether a (a sax.Assertion) holds on r (a *sax.Record); false for a judged one
	// (never graded here) or one that panics.
	Holds func(r, a any) bool
	// FakeFile writes a file into a fake's (a *sax.Fake's) workspace as the session leaves it, with
	// no edit: what a program the agent ran wrote.
	FakeFile func(f any, path, content string)
	// InScope reports whether a request with this URL is in the scope of c (a sax.Credential), as
	// its patterns match URLs: setup steps are refused off their credential's scope.
	InScope func(c any, u *url.URL) bool
	// ProofWarnings are, for s (a *sax.Suite), each case's warning that no check proves its task
	// was done, by case ID: a config suite's loader puts them at the cases' checks, and validate
	// then doesn't repeat them.
	ProofWarnings func(s any) map[string]string
	// ExerciseTies says, by case ID, why a deciding requirement of a case with an exercise could
	// prove it untied to the exercise's input (sax's exerciseTies): tokenSteps are, by case ID,
	// the verify steps whose URL names the run's token in its path.
	ExerciseTies func(s any, tokenSteps map[string][]string) map[string]string
	// FollowUps gives the manifest a config suite's Drive follow-ups for each case ID, in words:
	// s is a *sax.Suite. A config suite has no Go source to read them from.
	FollowUps func(s any, byCase map[string][]srcscan.FollowUp)
	// VerifySpecs gives the manifest a config suite's verify steps as written (canonical JSON), by
	// case ID and step name: s is a *sax.Suite. A step's closure (Case.VerifyRun) can't be read.
	VerifySpecs func(s any, byCase map[string]map[string]string)
	// V2Identity gives a suite expanded from a v2 config (s, a *sax.Suite) what each case's hash
	// adds (configv2.Expansion.CaseIdentity, by case ID): every case of such a suite hashes it.
	V2Identity func(s any, ident func(caseID string) string)
	// HoldsSecret reports whether v holds, or is part of, a real value the run knows (a
	// credential's part, an issued part), for s a *sax.Setup; it never returns the values.
	HoldsSecret func(s any, v string) bool
	// RunToken is the run's token ({{run.token}}) for s, a *sax.Setup: "" without one (before the
	// exercise made it, or a handle that has none).
	RunToken func(s any) string
	// SetupContext is the context a verify step's requests and polls run under, for s a
	// *sax.Setup: the run's (canceled with it); context.Background() without one.
	SetupContext func(s any) context.Context
	// TokenRecord is a *sax.Record holding only the run's token: what a verify step's poll
	// condition may read of the record.
	TokenRecord func(token string) any
	// ObserveVerify records q, a verify read of the step name, for s a *sax.Setup: Setup.ObserveVerify
	// with the read's error and whether its URL named the run's token.
	ObserveVerify func(s any, name string, q rec.Request)
	// EmptyRecord is a record with nothing in it (a *sax.Record), for wording a config's
	// assertions as the manifest does, from what they describe.
	EmptyRecord func() any
	// StepClient is a setup step's client for credential c (a sax.Credential), for s a *sax.Setup:
	// Setup.Client's swap transport, dialing only public addresses, following no redirect, and
	// giving up after timeout.
	StepClient func(s, c any, timeout time.Duration) (*http.Client, error)
	// Hide adds v to what the run redacts everywhere (its record, logs and the proxy's record), as
	// cred/label, for s a *sax.Setup: a value a setup step obtained for itself, never the agent's.
	// It fails when the run can't keep it (a fake's Setup) or v is too short to redact.
	Hide func(s any, cred, label, v string) error
	// NoteStep adds e to the run's step log (steps.jsonl), for s a *sax.Setup: a setup or cleanup
	// step's request as written, never what a template filled in.
	NoteStep func(s any, e Step)
	// FakeRunID sets f's (a *sax.Fake's) run ID, for a config test's record of a recorded run.
	FakeRunID func(f any, id string)
	// FakeStartFile puts a file in f's (a *sax.Fake's) starting snapshot, as the case's repo would
	// hold it: a config test's ".gitignore", so the files it names are git-ignored as in a run.
	FakeStartFile func(f any, path, content string)
	// Unswapped are the placeholders the proxy left as sent on q (a sax.Request: one of a
	// record's requests), and where: sax-check reads them to tell a call sax didn't put the key
	// in from one the API refused.
	Unswapped func(q any) []rec.Unswapped
	// RequestPos is where q (a sax.Request) is in its record (the request's index, then the
	// operation's within a batch), and whether sax fix served it from a recording or a shim: the
	// API never saw it.
	RequestPos func(q any) (index, op int, replayed bool)
	// RecordValues are r's (a *sax.Record's) state values (a state_list's each) and drive vars'
	// text values: what setup and the drive handed the run, for run_objects to never delete.
	RecordValues func(r any) []string
	// FakeUsing marks a fake request (a *sax.FakeEvent) as carrying these credentials' values, as
	// the proxy records it: a recorded run's requests in a config test.
	FakeUsing func(e any, names ...string)
	// FakeRec is the record a fake (a *sax.Fake) builds, to set what a format-2 sample recorded
	// that the Fake's own methods don't (an exercise's isolation and readiness, a request's source,
	// replay and headers, the credentials given).
	FakeRec func(f any) *rec.Record
	// Mention is a sax.Matcher of text that mentions v's text (internal/mention): a config's reply
	// term read from the run (the "mention" matcher, suite_version 2).
	Mention func(v any) any
	// CaseProofs gives validate a config suite's test records for each case ID (s is a *sax.Suite,
	// each value a []sax.Proof): candidate proofs for its requirements, constraints and branches,
	// where a Go suite has ProvedBy.
	CaseProofs func(s any, byCase map[string][]any)
	// ConfigPreflight is a config suite's declared preflight checks by credential, for cfg a
	// *saxconfig.Config (package saxconfig sets it): sax-check suite -mode cases runs them.
	ConfigPreflight func(cfg any) map[string][]preflight.Check
	// LiveFacts are s's (a *sax.Suite) Live credentials in words, for sax-check's live-key notice:
	// each as the manifest describes it (its secret's reference, never a value, and where it's
	// used), each MCP server one authenticates, and the guards on every case that uses one. Sorted;
	// nil when no case that runs uses a Live credential.
	LiveFacts func(s any) []string

	// EvidenceRubricSHA256 is the SHA-256 of the evidence judge's instructions and a rubric it was
	// asked, as sent (what verdict.JudgeRun's RubricSHA256 binds): a format-2 import checks it.
	EvidenceRubricSHA256 func(rubric string) string

	// GuardUnsupported says why the proxy can't enforce g (a sax.Guard) as a run would compile it,
	// "" when it can: package sax's guardUnsupported, so a config's loader can report a guard a run
	// would refuse (config check) without refusing to load it (reports and regrades of old runs).
	GuardUnsupported func(g any) string

	// RefusalProblems are what's wrong with cr's (a sax.Credential's) declared refusals, by index:
	// package sax's refusalProblems, so a config's loader reports them where they're written.
	RefusalProblems func(cr any) map[int][]string
)

// ToolCall is a tool call for CaseEngine.Blocks.
type ToolCall struct {
	Server, Tool string
	Args         []byte
}

// Step is one request a setup or cleanup step sent, for the run's step log: the phase ("setup" or
// "cleanup"), the step's name, its method and its URL as written (templates unfilled), the
// response's status (0 when none came), which attempt it was, how long it took, and for a request
// that got no response, why in words that carry no value; and for a run_objects cleanup, the
// object (rec.StepObject).
type Step struct {
	Phase, Name, Method, URL string
	Status, Attempt          int
	Millis                   int64
	Error                    string
	Object                   *rec.StepObject
}
