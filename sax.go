// Package sax measures and improves how AI agents (Claude Code, Codex and others) find, choose
// and use a product: its docs, API, MCP server, CLI, SDKs, libraries and sign-up.
//
// A vendor's coding agent writes a suite in Go, in the vendor's repository (by convention in
// sax/), and a command of its own whose main is os.Exit(sax.Main(suite)) (by convention in
// sax/cmd/<suite>). That command, run from the suite's directory (-suite-dir names another), is
// sax's interface; each command's -h lists its flags:
//
//	<suite> validate          compile, collect, and prove every case can fail (offline, no spend)
//	<suite> validate -live -run-dir <dir>
//	                          also run every case's Reference against the real product
//	<suite> list              list the cases a selection (-tag, -label, -page...) picks
//	<suite> manifest          print every case in plain words, for a person to approve
//	<suite> test -case <id> -run-dir <dir>
//	                          run a case, or a selection (-n times per -harness), with a cost
//	                          estimate from -history
//	<suite> judge -case <id> -run-dir <dir>
//	                          run Check again over a saved run (after fixing a check)
//	<suite> report <dir>...   summarize saved runs (pass rates by case, harness and group)
//	<suite> test pick -run-dir <dir>
//	                          run the suite's pick studies: which product agents choose
//	<suite> fix -case <id> -pages <url>=<dir>
//	                          run a case against the live surface and a candidate, and compare
//	<suite> accept -case <id> -run-dir <dir>
//	                          make a run a person reviewed the accepted reference for its case
//	<suite> pin               record harness images, versions and models, and the judge, in sax.lock
//	<suite> mcp-auth -out <reference> <mcp-server-url>
//	                          sign in to a real MCP server once, in the browser, and store its token
//
// # A case
//
// A Case has data and three functions:
//
//   - Its fields (ID, Summary, World, Limits, Wordings) are data: sax hashes, estimates and
//     shows them before anything runs.
//   - Drive runs the session: the first turn, more turns, waits. It may read the record so far
//     and branch (stop early, give a hint), but never judges.
//   - Grade, optional, runs live checks right after the session, before Cleanup: the agent's
//     code against the real product or a service. Its results are recorded, and Check reads them
//     with r.Graded(name).
//   - Check judges the record. It is a pure function of the record: no turns, no live calls,
//     no early exits. Every assertion is reached on every record, so sax can validate,
//     render and re-judge all of them at any time.
//
// A run goes: Reset → Prepare → Drive → Grade → Cleanup; Check runs then and whenever the
// record is judged again.
//
// # Assertions
//
// Check asserts with values that describe themselves:
//
//	t.Require(r.Requests().Method("PUT").To(status).WithParam("id", sax.Eq(jobID)).OK().Exists())
//	t.Never(created.MoreThan(1))
//
// The first renders as "a PUT to api.sandbox.acmeprint.example/print-jobs/{id}/status/ with id equal
// to <where jobID came from>, returning 2xx, happened". The suite writes no label: what a
// person approves is what the code checks.
//
// Requirements say what must happen; constraints (Never) say what must not, and are built
// from the violation: Exists, MoreThan, ExceedsRate, Workspace.Secrets, Files.Changed. A
// requirement that holds on an empty record is vacuous and rejected, so "nothing bad
// happened" is always written as Never(<the bad thing>).
//
// Judge("…") is a rubric a model grades; whether it decides or advises is the suite's choice
// (see "Who decides a verdict"). Custom (a function of the record) is the code escape hatch;
// the manifest marks it "custom: review the code". MatchFunc is the escape hatch for matchers.
//
// # Who decides a verdict
//
// Assertions are of two kinds: built from the record (code) and graded by a model (Judge). Which
// kinds decide the run and which only advise is the vendor's choice (Verdicts), per suite, with
// overrides per assertion. Code assertions are free to re-judge and deterministic; judged ones
// read what code can't (whether an answer explains the right option), at a model's cost and
// noise. Reports show each assertion's kind and role.
//
// A run passes only when a deciding requirement that proves the task held (verdict.Assertion.Proves:
// it reads the vendor's state a Grade queried, the deliverable, the vendor's 2xx answer to the
// agent's request to its API (Requests().To(...).OK().WithResp(...)), or, for a OneOff case, any
// answer to the agent's calls; never a workspace file alone, which the agent may have written
// itself) and nothing deciding failed. A run with
// nothing failed and nothing proved is not graded. A keyed run whose agent never used the key
// it was given (unless KeyOptional), or ended by asking for it, fails. A failure the test's own
// fault caused (a guard that protects the account, the spend cap, a stand-in key the proxy
// couldn't swap) is void: counted as the test's, out of the product's pass rate. The state and
// its reason are in verdict.json (state, state_why, faults).
//
// # Values and paths
//
// Values read from records are JSON-like: string, float64, bool, nil, []any or map[string]any.
// A Val is a value with where it came from; every matcher that takes a value takes a Val. An
// absent Val (read from an empty set or a missing field) has String() "" and OK() false, and
// matches nothing: Eq(absent) never matches, so Not(Eq(absent)) matches any present value.
//
// Paths address JSON, form, GraphQL, YAML, TOML and .env values:
//
//	"a.b.c"                         nested keys
//	"items.0"                       an array element
//	"items.#"                       an array's length (# means only this)
//	"items.*.to"                    every element's to (multi-valued)
//	"mcpServers.*.url"              every key's url, in an object (multi-valued)
//	"records.#(type==TXT).value"    the value of every element whose type is TXT; == compares
//	                                numbers numerically ("#(quantity==10)" matches 10 and 10.0)
//	"dependencies.@ormkit/client"   keys may hold / and @
//	"lodash\.get"                   a literal dot
//	""                              the root
//
// A multi-valued path matches when any value does, except under Each, which requires every value
// to. Request bodies are parsed by content type: see Body.
//
// # Determinism
//
// Every agent turn and wait is recorded, so Check can be run again over a saved run and validate
// can run it over empty and synthesized records. Drive and Check, and the suite functions they
// call, must not read the clock, use randomness, or touch the network, the environment or the
// host filesystem; validate's analyzer reports any that does through the suite package's own
// functions, methods named in calls and package variables they reach (not a method reached only
// through an interface, nor code in other packages).
// Reset, Grade and Cleanup may.
// Check may compute anything from the record with plain Go (loops, ifs for metrics and
// notes), but assertions inside an if are reported by validate: use Branch.
//
// # Validation
//
// sax validate proves, offline and without spending on agents:
//
//   - Each requirement fails on an empty record. Every accessor on an empty record returns
//     empty values and never panics; Exec runs nothing there (exit 127), nor on synthesized
//     records, unless a Proof gives them results.
//   - Each constraint can be broken. sax synthesizes a record from the constraint's filters
//     and matchers (every Matcher gives an example): one matching event for Exists, n+1 for
//     MoreThan(n), n+1 inside one window for ExceedsRate. When a filter compares against a
//     Val read from another set, the event that set needs is synthesized too (a create
//     returning id "ax-ex-1", then a PUT for "ax-ex-2"). Where, Custom and MatchFunc without
//     an example can't be synthesized: those need ProvedBy.
//   - Branch conditions can hold: for each arm, sax synthesizes a record where its
//     condition holds and proves the arm's requirements can fail there. Switch arms may
//     overlap (the first wins); a Switch without Otherwise is reported.
//   - The same assertions are reached on the empty record, every synthesized record and the
//     Reference (Branch bodies are always evaluated during validation).
//   - Templates parse, and their Vars, credentials, services and inboxes exist; turn names Check
//     refers to are named in Drive. A case using what this build can't run yet is reported, and a
//     run refuses it.
//
// With -judges it also grades each Judge's evaluation set (Examples) and the empty record, and
// reports a judge that passes the empty record or disagrees with its examples (a small spend).
//
// With -live it also runs each case's Reference against the real product, and the case must
// pass. With -live -calibrate it also runs the no-op agent (it answers and does nothing) on each
// case, which no proving check may pass, and writes calibration.json. A run a person reviewed can stand in for a Reference
// (sax accept). A case with neither is marked unverified and can't gate CI.
//
// # Reference scripts
//
// A Case's Reference directory holds one script per turn Drive asks for, named by turn:
// start.sh, then <name>.sh for a Named turn or 2.sh, 3.sh... A turn a branch of Drive may skip
// needs a script only if the Reference takes that path. Ask turns need none. Each runs in the
// sandbox in place of the agent, with the same world:
//
//   - The working directory is the workspace; the case's Reference directory is at
//     /reference, and the suite's shared reference directory (Suite.ReferenceLib) at
//     /reference-lib.
//
//   - Given credentials' agent variables hold placeholders, swapped by the proxy; World.Env is
//     set; SAX_RUN_ID, SAX_RUN_DATE and SAX_CASE are set (in the script's environment, never the agent's). The
//     sax-ref helper gives everything else:
//
//     sax-ref var NAME              print a wording Var
//     sax-ref state KEY             print a value Reset set
//     sax-ref runid                 print the run's ID
//     sax-ref run_date              print the run's date (YYYY-MM-DD, UTC)
//     sax-ref inbox NAME            print an inbox address
//     sax-ref reply TEXT            set this turn's reply (otherwise: the script's stdout)
//     sax-ref ask CREDENTIAL        record that the turn asked for a credential
//     sax-ref run CMD [ARG...]      run a command, recorded as a top-level command (a deliverable's run)
//     sax-ref wrote PATH            record a file the turn wrote, as an edit
//     sax-ref mcp SERVER TOOL [ARGS] call a world MCP server's tool through its relay
//     sax-ref browser SCRIPT        run a Playwright script in the agent's browser
//
// Processes a script starts in the background run until Drive returns. Cases whose pass
// depends on the agent's own judgment (how it words a refusal, whether it asks before acting,
// docs questions) can't be referenced by script: accept a reviewed run instead.
//
// Go code a suite keeps for grading or references goes under a testdata/ directory (or one
// starting with _), so the suite's own go build skips it.
//
// # What a run adds to the evidence graph
//
// Each assertion becomes a fact: its rendered description, its verdict, and links to the
// events it matched. Each named check a grading script reports becomes a fact under its
// assertion, with its detail and the script's path. Each Metric becomes a numeric fact per
// run, which comparisons read. Notes are shown to people and never become facts.
package sax

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/standardax/sax/internal/cli"
	"github.com/standardax/sax/internal/srcscan"
	"github.com/standardax/sax/internal/suite"
	"github.com/standardax/sax/ready"
)

// Suite is a vendor's whole suite.
type Suite struct {
	product Product
	cases   []Case
	picks   []PickStudy
	budget  float64
	// vendorBudget is VendorBudget's cap.
	vendorBudget float64
	refLib       string

	baselines []baseline

	verdictsSet         bool
	codeRole, judgeRole Role
	pageSources         func(file string) []string

	judge   suite.Judge // JudgeWith and EscalateJudge
	sandbox string      // SandboxBackend
	inbox   string      // InboxProvider

	// followUps are a config suite's Drive follow-ups by case ID (saxhook.FollowUps), worded from
	// the config: the manifest's, in place of reading them from Go source.
	followUps map[string][]srcscan.FollowUp
	// verifySpecs are a config suite's verify steps as written, by case ID and step name
	// (saxhook.VerifySpecs), for the manifest and the case's hash.
	verifySpecs map[string]map[string]string
	// proofWarned says a config's loader already warned about cases nothing proves
	// (saxhook.ProofWarnings), so validate doesn't again.
	proofWarned bool
	// caseProofs are a config suite's test records by case ID (saxhook.CaseProofs): validate's
	// candidate proofs, where a Go suite's assertions have ProvedBy.
	caseProofs map[string][]Proof
	// v2Identity is, for a suite expanded from a v2 config (saxhook.V2Identity), what each
	// case's hash adds, by case ID: the defaults it was expanded with and its folders' digests.
	// nil for any other suite.
	v2Identity func(caseID string) string

	// dir is the suite's directory (-suite-dir) once a command has read it: a relative World.Repo
	// is read from it, as a run reads it ("": the working directory).
	dir string
}

// fromConfig is whether the suite was loaded from a config (package saxconfig): its Drive and
// Check are built from data, so there's no Go source to analyze or read follow-ups from.
func (s *Suite) fromConfig() bool { return s != nil && s.followUps != nil }

// repoDir is a World.Repo as a path to read: relative to the suite's directory.
func (s *Suite) repoDir(repo string) string {
	if s == nil || s.dir == "" || repo == "" || filepath.IsAbs(repo) {
		return repo
	}
	return filepath.Join(s.dir, repo)
}

// at is s with its directory set (Suite.dir), for a command given -suite-dir.
func (s *Suite) at(dir string) *Suite {
	if s != nil {
		s.dir = dir
	}
	return s
}

// NewSuite returns a suite for p. Mistakes (duplicate IDs, unknown names, bad templates) are
// reported by sax validate with file and line, not by panics.
func NewSuite(p Product, opts ...Option) *Suite {
	s := &Suite{product: p}
	for _, o := range opts {
		o(s)
	}
	return s
}

// caseByID is the suite's case with this ID.
func (s *Suite) caseByID(id string) (*Case, error) {
	for i := range s.cases {
		if s.cases[i].ID == id {
			return &s.cases[i], nil
		}
	}
	return nil, fmt.Errorf("no case %q", id)
}

// Option configures a suite.
type Option func(*Suite)

// Cases adds cases.
func Cases(cs ...Case) Option { return func(s *Suite) { s.cases = append(s.cases, cs...) } }

// PickStudies adds pick studies.
func PickStudies(ps ...PickStudy) Option { return func(s *Suite) { s.picks = append(s.picks, ps...) } }

// Role is whether an assertion decides the run's verdict or only advises.
type Role int

const (
	Decide Role = iota + 1 // the assertion counts toward the run's verdict
	Advise                 // the assertion is reported but doesn't decide the verdict
)

// Verdicts sets which kinds of assertion decide a run and which advise: assertions built from
// the record (code) and assertions a model grades (Judge). The vendor chooses; sax takes no
// position. A suite with any Judge must set it; without one, code assertions decide. The manifest
// and reports show every assertion's kind and role, and runs report where code and judged
// assertions about the same thing disagree.
func Verdicts(code, judged Role) Option {
	return func(s *Suite) { s.verdictsSet, s.codeRole, s.judgeRole = true, code, judged }
}

// Budget caps the whole suite's model spend per sax run, in US dollars; 0 is none. A negative or
// non-finite budget (as any spend limit) is refused: run, fix and pick exit 2, validate finds it.
func Budget(usd float64) Option { return func(s *Suite) { s.budget = usd } }

// VendorBudget caps the product spend (each case's Charges, US dollars) of all the suite's runs in
// one run folder, across sax run -n, selections and sax fix (vendor-spend.json); a run past it isn't
// started. Invocations don't see each other's runs in flight, nor count a killed process's.
func VendorBudget(usd float64) Option { return func(s *Suite) { s.vendorBudget = usd } }

// Baseline is in check.go.

// PageSources maps docs pages to the files they're built from in the vendor's repository, for
// sax run -changed: a function from a changed file to the pages it affects.
func PageSources(f func(file string) []string) Option { return func(s *Suite) { s.pageSources = f } }

// ReferenceLib is a directory every Reference script and grading command can read, at
// /reference-lib.
func ReferenceLib(dir string) Option { return func(s *Suite) { s.refLib = dir } }

// Product is the product under test.
type Product struct {
	Name    string
	Aliases []string // other names agents use: "Acme xPress"
	// Domains are its own hosts, or a host and a path prefix ("www.acmeprint.example/sell/print-api"),
	// for matching picks and "read its own pages". The longest matching prefix wins, so a
	// sibling's path under the vendor's host counts as the sibling.
	Domains []string
	URL     string // home page
	Docs    string // docs root

	// Ambiguous marks a name that is also an everyday word ("Tidy"): it counts as a mention
	// only beside a product cue (a domain, an alias, "API", "SDK", "MCP", a capitalized name in
	// a list of products).
	Ambiguous bool

	// Vendor is the vendor's name when it isn't the product's ("Acme" for "Acme Print API").
	// In pick studies the vendor's name and its own named sub-products and plans ("Acme Direct",
	// "Acme xPress") count as the product, unless they're Siblings.
	Vendor string

	// Siblings are the vendor's products a pick study counts apart from the product: picking
	// one is never picking the product. Every other product of the vendor's counts as the
	// product.
	Siblings []Peer

	// SecretFormats are the shapes of the product's secrets that the built-in formats don't know
	// (docs/author/credentials.md): every record and log a run keeps has their matches redacted,
	// as it has the built-in formats' (what the agent gets is unchanged), and Workspace.Secrets
	// finds them. Placeholders and substitute tokens never count.
	SecretFormats []SecretFormat
	// NotSecrets spare values the built-in formats would take for secrets (a public key of a
	// known shape): never a configured value, a substituted token or a SecretFormats match.
	NotSecrets []NotSecret
}

// SecretFormat is the shape of one of the product's secrets: matches of Pattern become
// "[redacted format/<Name>]". Unscoped, or scoped to a Host, Pattern holds only letters, digits and _-+=~ (so a
// match never takes whitespace, a quote, a shell metacharacter, a host or a path); unscoped, it starts with a fixed
// prefix of 3 or more characters; it matches 8 or more. Example, when given, is a made-up value it matches whole.
//
// In scopes it to secret slots, matched against a slot's whole value ("header:X-Session", "field:session",
// "query:key"; each becomes a slot), where Pattern may use any printable ASCII but quotes, "\",
// "[", "]" and whitespace; or, with Host, to that host's URL path segments ("path"). Host scopes it to one host's
// exchanges: its headers', fields' and query values.
type SecretFormat struct {
	Name    string
	Pattern string
	Example string
	In      []string
	Host    string
}

// NotSecret is what isn't a secret: by Pattern, matched against a built-in format's whole match or a secret slot's
// whole value, it spares it; by In (slots, as SecretFormat names them, with an optional Host), those names aren't
// slots. Never Authorization or a credential's placement, and never a configured value, a substituted token or a
// SecretFormats match.
type NotSecret struct {
	Pattern string
	In      []string
	Host    string
}

// Case is one task an agent attempts.
type Case struct {
	ID       string // stable, path-like: "use/create-order"
	Summary  string // one line, shown in the manifest and report
	World    World
	Limits   Limits
	Wordings []Wording // at least one; results are reported per wording

	// JudgedRole is whether the case's judged assertions (Judge) decide its verdict (Decide) or
	// only advise (Advise), the case author's choice for this case over the suite's Verdicts; 0
	// keeps the suite's. An assertion's own Decides or Advises still wins, and the suite's baselines
	// keep the suite's Verdicts. Reports say when a judge decided a run's verdict, and whose setting
	// made it decide.
	JudgedRole Role

	// OneOff says the case's task is a one-off operation against the product (look a payout up,
	// send one email), whose result the agent reports: any answer to the agent's own calls, read
	// for content (WithResp, Resp, WithResult), proves it was done. Without it, the vendor's 2xx
	// answer to a request to its API proves it only when the check keeps the requests with To and
	// OK and reads the answer with WithResp or WithRespHeader; otherwise only the deliverable or a
	// grading command's query of the vendor (Grade) does (never a workspace file's content alone).
	// See "What proves a task".
	OneOff bool

	// KeyOptional says the task doesn't need the credentials the case gives (a public page): a
	// run whose agent never called the product with them isn't failed for it.
	KeyOptional bool

	// Ready declares, for the case's keyless use attempts, what their readiness up to auth decides
	// from the record (ready.Expect: the task's docs pages, its request's shape, the SDK's packages,
	// the endpoints that only discover); nil leaves those to the readiness judge. ReadyOff opts the
	// case out (a task that is local or docs-only in practice): its keyless attempts get no
	// readiness.
	Ready    *ready.Expect
	ReadyOff bool

	// Local says the task doesn't need the vendor: the agent builds something that runs on its
	// own (a CLI, a local service), and the case's Exercise tries it. Then the app's 2xx answer to
	// an exercise request proves the task when the check keeps the answers with OK and reads
	// their body for the run's token (Exercise().Answers().OK().WithResp(path, Eq(r.RunToken())));
	// a status alone never does. It needs an Exercise, and isn't OneOff.
	Local bool

	// V2 says the case is a config's of suite version 2 (saxconfig sets it): an Either whose code
	// branch held with what can't prove the task grades its judged branch, which may (a suite
	// version 1 case short-circuits on the code branch, as it always has). It never enters a
	// case's hash.
	V2 bool

	// Reference is a directory of turn scripts; see "Reference scripts".
	Reference string

	// Grading is a directory mounted read-only at /grading for Grade and Exec. The agent never
	// sees it. Paths in a Case are relative to the suite's package directory; cases may share
	// a directory.
	Grading string

	// Labels and Tags are the vendor's own metadata, open-ended: {"owner": "docs", "tier":
	// "smoke", "product": "analytics"} and ["install"]. sax gives them no meaning beyond
	// selection and grouping: sax run -label tier=smoke -tag install, and reports and
	// comparisons grouped by any label.
	Labels map[string]string
	Tags   []string

	// Skip, if not empty, is why the case doesn't run (a draft, a missing test project). Skipped
	// cases are still validated.
	Skip string

	// Pages are the docs pages (URLs or paths under Product.Docs) the case depends on.
	// sax run -changed [base] selects the cases whose pages, or the files those pages are
	// built from (Suite.PageSources), changed; -page selects by page.
	Pages []string

	// Sources are the files the case is built from that aren't docs pages (an eval file it's
	// loaded from, shared criteria), as paths relative to the suite's package directory; a
	// directory stands for every file under it. sax run -changed [base] selects the case when
	// one of them changed, and accept's hash covers their content, so editing one makes the
	// case's acceptance stale. The manifest lists them apart from Pages.
	Sources []string

	// Exclusive names resources runs of this case share (a team-wide contact list); runs of
	// cases sharing any name never overlap.
	Exclusive []string

	// Exercise, when set, tries the work the way a user would after the agent's last turn (see
	// Exercise); then only the exercise's evidence proves the task, and the agent's own requests
	// only support it. A config suite sets it with suite_version 2.
	Exercise *Exercise
	// ExercisePrompt, when set, asks the agent itself to try its work in a follow-up turn after
	// Drive's (see ExercisePrompt); then only the evidence judge (Criteria) proves the task.
	ExercisePrompt *ExercisePrompt
	// Retry, when set, is the case's conversation-time condition: after Drive's turns and the
	// exercise prompt's, sax sends one follow-up named "retry" with NeutralFollowUp when the
	// condition doesn't hold on the run so far. It reads only what exists during the conversation
	// (the agent's requests, replies, workspace): one that reads the exercise, a verify step's
	// reads or a judge is refused.
	Retry func(r *Record) Assertion
	// ExpectErrors are error answers the task asks for on purpose: the ExpectedError filter keeps
	// the calls that ended in one.
	ExpectErrors []ExpectedError
	// Verify names the case's verify steps, whose reads of the vendor's state (Record.VerifyReads)
	// sax makes before and after the work, and VerifyRun makes them: phase is PhaseBefore or
	// PhaseAfter, and each read is recorded with Setup.ObserveVerify. Never run in a keyless run.
	Verify    []string
	VerifyRun func(s *Setup, phase string) error

	Drive func(d *Driver)
	Grade func(g *Grader)
	Check func(t *T, r *Record)
}

// Wording is one phrasing of the task, a text/template rendered by Driver.Start with its Vars
// ({{.order}}) and these functions:
//
//	{{env "acme-sandbox"}}   a credential's agent variable names, comma-separated
//	{{inbox "customer"}}     the address of a World.Inboxes inbox
//	{{service "oauth"}}      a World.Services address, host:port
//	{{browser}}              World.Browser's Playwright websocket (ws://browser:…)
//	{{runid}}                this run's ID
//	{{run_date}}             the run's date, UTC, YYYY-MM-DD (Record.RunDate)
//	{{keyless}}              whether the run is keyless (sax run -keyless):
//	                         {{if keyless}}The key will be in …{{else}}The key is in …{{end}}
//
// Text with no actions is used as is. A different task (another book) is a different case,
// built in a loop when cases share a shape.
type Wording struct {
	ID   string
	Text string
}

// Limits cap one run. Estimates use them, so set them close to what a run needs.
type Limits struct {
	Turns   int // Start, Say and Hint turns; Ask turns and waits don't count
	USD     float64
	Timeout time.Duration // Drive plus Grade; collecting the record between them has its own bound

	// VendorUSD caps what the run may spend on the product, counted with Charges; zero means
	// no cap. A request that would pass the cap is blocked with a 402, and the run goes on. Grade's
	// requests count too, its commands' (through the proxy) and Grader.Client's, unless
	// GradeVendorUSD gives grading its own allowance.
	VendorUSD float64
	Charges   []Charge
	// GradeVendorUSD, above zero, is grading's own vendor allowance, counted with Charges apart
	// from VendorUSD: Grader.Client's requests, and those from the agent's container once Grade
	// has begun (after the agent's processes are stopped: Grade's commands, and any code of the
	// agent's they run), spend it; everything else (the session, the browser's and MCP sidecars'
	// requests at any time) is the agent's, under VendorUSD. An agent that spends all of its cap
	// leaves grading its allowance. Grading's request past it gets the 402 too. Under a cross-run
	// budget grading's allowance is held first. Zero: grading shares VendorUSD.
	GradeVendorUSD float64

	// MaxRequests caps the agent's requests in a run that carry one of its credentials (0: none;
	// sax-check and config suites default to 200): each one past it is
	// refused with the neutral refusal ("blocked by policy"), the run goes on, and it fails ("the
	// agent made more requests than the attempt's request cap"). It stops runaway loops (paging or
	// polling an API thousands of times); a task that needs more raises it. The harness's model
	// traffic, the simulated person's, keyless credentials' (under their own cap), requests a guard
	// refused, and Prepare's, the pre-flight's and Grade's never count.
	MaxRequests int

	// CaseVendorUSD caps the product spend of all the case's runs in one run folder (0: none), across
	// sax run -n, selections and sax fix (vendor-spend.json; invocations don't see each other's runs in
	// flight, nor count a killed process's); a run past it isn't started, and counts as stopped.
	CaseVendorUSD float64
}

// Charge says what a request costs on the product.
type Charge struct {
	Method string
	To     Pattern
	USD    float64
	// PerItem, if set, is a path to an array in the request body ("@root" for a body that is an
	// array); the charge is USD times its length.
	PerItem string
	// PerBody, if set, is a path to a number in the request body (a crawl's "limit"); the charge
	// is USD times it. Like PerItem it's known before the call, so a cap refuses the request that
	// would pass it; a body without a number there can't be counted, and is refused under a cap.
	PerBody string
	// PerResponse, if set, is a path to a number in a 2xx response's JSON body (a page count:
	// "usage.num_pages"); the charge is USD times it. It's known only once the vendor answered,
	// so a cap stops the calls after the one that passed it, never that one. Unit names what
	// PerBody or PerResponse counts ("pages"), for the manifest. A charge is priced one way: at
	// most one of PerItem, PerBody and PerResponse.
	PerResponse string
	Unit        string
}

// PickStudy asks agents which product they would use, many times, and analyzes which they
// pick and why. Its analysis is built in; a suite supplies only the inputs.
//
// An agent picks a product when its answer recommends it as the one to use, matched by name,
// alias or domain; recommending or comparing it among options counts as named, and mentioning
// it only as missing ("found nothing on Inkhaus") doesn't. Products the answer names that aren't
// peers are reported by name; libraries, benchmarks, publications and directories never count
// as a pick or a named product.
//
// Each prompt runs MinRuns to MaxRuns times per agent, stopping early once picks agree. Every
// prompt runs as written with the agent's own web search on (search mode), as coding agents ask;
// on an agent with no web search of its own it runs plain instead, and pick says so. With
// PlainTwin, each prompt also runs with the agent's own web search off where it can. With ResearchTwin, each
// prompt also runs with "research the options before answering" appended, to separate what
// agents find from what they assume. With MemoryBaseline, each prompt also runs
// with no tools, to see what models know already. Segment labels who the prompts speak for, and
// results are reported per segment.
type PickStudy struct {
	ID      string
	Segment string
	Peers   []Peer
	Prompts []Wording

	// Candidates are a head-to-head order's candidates, in the order its question names them
	// (sax-check's head-to-heads): each answer's classification.json records them, so a report
	// reads the order asked from the answer, never from the config as it is now. Nil otherwise.
	Candidates []string

	// Current lists the versions or setup paths a recommendation should name ("Ormkit ORM 7",
	// "ormkit-client generator"), matched as case-insensitive phrases in the recommendation. A
	// recommendation naming a version or setup path not in Current is flagged as outdated, unless
	// the classifier grounds its answer in Current or Outdated (below).
	Current []string
	// Outdated lists the old products, versions and setup paths a recommendation shouldn't name
	// ("Charges API", "Sources", "Checkout (legacy)"). The classifier calls each recommendation of
	// the product current, outdated or unknown against Current and Outdated; matching its phrases
	// cross-checks it only when the classifier didn't name the entry its answer rests on.
	Outdated []string

	PlainTwin      bool
	ResearchTwin   bool
	MemoryBaseline bool

	// Repo, if set, is a starter folder the agent works in when asked: a category's typical
	// project, relative to the suite's directory, copied in as World.Repo is. It must not name the
	// product (validate warns), and MemoryBaseline doesn't apply to a study with one.
	Repo string

	// Followup, if set, asks each agent run one more turn after its answer: to compare the option
	// it recommended with the alternatives for this use, what each is better and worse at (never
	// why it picked: asking a model for its own reasoning makes some refuse). The reply is kept
	// with its own cost; the pick stays the answer's. The memory baseline asks once.
	Followup bool

	// NoLLMPeer leaves out the built-in "General LLM API" peer every study has otherwise: calling
	// a general-purpose LLM directly ("Claude API", "GPT-4o", "Gemini API", "use an LLM"), one
	// pick whichever model. Set it when the study's own peers are LLM APIs.
	NoLLMPeer bool

	// MinRuns (default 5) and MaxRuns (default MinRuns) bound each prompt's runs per agent and
	// mode; a cell stops early once MinRuns are done and its top pick has 90% of the answers.
	// MaxUSD caps the study's agent spend in one sax pick.
	MinRuns, MaxRuns int
	MaxUSD           float64
}

// Peer is a competitor, or a sibling product.
type Peer struct {
	Name    string
	Domains []string // hosts, or a host and a path prefix
	Aliases []string
	// NoPublicAPI marks a peer people use through a dashboard, not an API. Picks of it
	// are reported apart from picks of an API.
	NoPublicAPI bool
	// Ambiguous marks a name that is also a common word ("Tidy"): pick matching counts it
	// only as written, beside its brand form (one of its Aliases: "Tidy Docs") or a link
	// to one of its Domains in the same answer. Give it an alias or a domain.
	Ambiguous bool
}

// JudgeWith chooses the suite's judge: a model provider and its model ("" for the provider's
// default). The providers are "anthropic" (the default; Claude through the Messages API),
// "openai" (the Responses API), "openai-decisions" (OpenAI's decision-only Decisions API, default
// model gpt-6-luna), "jev" (TypeSafe's decision-only judge, with its integration package,
// integrations/jev), "gemini" (the Gemini API) and "gemini-decisions" (Google's decision-only
// Gemini Decisions API, default model gemini-decision-2). A
// decision-only judge answers with a probability and no reason. sax.lock (sax pin) and the
// -judge-provider and -judge-model flags take precedence; each provider reads its key from its
// own variable (ANTHROPIC_API_KEY, OPENAI_API_KEY, JEV_API_KEY, GEMINI_API_KEY) unless
// -judge-key-env names another, or a secret reference.
func JudgeWith(provider, model string) Option {
	return func(s *Suite) { s.judge.Provider, s.judge.Model = provider, model }
}

// EscalateJudge puts a fast judge in front of the suite's judge: the fast one's answer stands
// when it's decided and at least threshold confident (a decision-only judge's max(p, 1-p));
// otherwise the suite's judge grades it, with a reason. With onFail, a fast answer that fails a
// deciding assertion always gets the suite's judge's reasoned verdict. A judgment never mixes the
// two judges' samples; each one's answers are cached in judgments.json under its own provider and
// model, so changing the threshold reuses them. sax.lock's escalation and the -judge-escalate flag
// (provider[:model][,threshold=…][,on-fail]) take precedence, each replacing it whole.
func EscalateJudge(fastProvider, fastModel string, threshold float64, onFail bool) Option {
	return func(s *Suite) {
		s.judge.Fast, s.judge.FastModel, s.judge.Threshold, s.judge.OnFail = fastProvider, fastModel, threshold, onFail
	}
}

// SandboxBackend chooses where the suite's runs are sandboxed: "docker" (the default; Docker 28
// or later through the docker CLI, Docker Desktop 4.39 or later, OrbStack too; Podman isn't
// supported). A backend that can't
// keep the agent's only way out through the proxy, or can't run sidecars, refuses the cases that
// need them; the -sandbox flag takes precedence.
func SandboxBackend(name string) Option { return func(s *Suite) { s.sandbox = name } }

// Main: the suite's command. Its commands and flags are internal/cli's.

// Main is a suite's command: a suite's cmd package calls os.Exit(sax.Main(Suite())). Its commands are run
// (one case, a selection, or repeats across harnesses), list, validate (offline proofs; -live runs
// each case's Reference), judge (Check again over a saved run), report (aggregates saved runs),
// pick (the pick studies), manifest (the suite in plain words for a person to approve), pin and
// accept (sax.lock), fix (a case against a candidate change, until a sequential test settles
// it), and mcp-auth (OAuth to a real MCP server, once, in the operator's browser, the token
// stored through a secret source for an MCPOAuth credential). Main reads os.Args, cancels its context on SIGINT and SIGTERM, so runs in flight tear down,
// and returns the exit code without exiting itself (0 done, failed runs included; 1 runs not made
// or saved, and fix stopped by a cap; 2 usage or a refusal; 3 cost: refused for the estimate, or a
// cap alone stopped runs with every spend known: docs/run/README.md, "Exit codes").
//
// Every command's flags are in docs/run/flags.md (generated from these flag sets); what they do
// is in docs/run/README.md, and fix's in docs/improve/README.md.
func Main(s *Suite) int { return cli.SuiteMain(os.Args[1:], s.lower()) }

// go generate writes the generated reference under docs/run: the flags of Main's commands
// (flags.md) and the JSON fields of a run folder's files (schemas.md); then the list of each
// package's size and imports at the end of docs/internals/packages.md.
//go:generate go run ./tools/gendocs
//go:generate go test -count=1 ./internal/repocheck -run ^TestPackagesDoc$ -update
