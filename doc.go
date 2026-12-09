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
//	<suite> run -case <id> -run-dir <dir>
//	                          run a case, or a selection (-n times per -harness), with a cost
//	                          estimate from -history
//	<suite> judge -case <id> -run-dir <dir>
//	                          run Check again over a saved run (after fixing a check)
//	<suite> report <dir>...   summarize saved runs (pass rates by case, harness and group)
//	<suite> pick -run-dir <dir>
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
// pass. A run a person reviewed can stand in for a Reference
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
//     set; SAX_RUN_ID and SAX_CASE are set (in the script's environment, never the agent's). The
//     sax-ref helper gives everything else:
//
//     sax-ref var NAME              print a wording Var
//     sax-ref state KEY             print a value Reset set
//     sax-ref runid                 print the run's ID
//     sax-ref inbox NAME            print an inbox address
//     sax-ref reply TEXT            set this turn's reply (otherwise: the script's stdout)
//     sax-ref ask CREDENTIAL        record that the turn asked for a credential
//     sax-ref browser SCRIPT        run a Playwright script in the agent's browser
//
//     (mcp isn't supported by this build: it exits 2.)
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
//
// # Where the code is
//
// This package is the public API only: each type is an alias of internal/sax's, each constant
// its constant, and each function a one-line forwarder, generated by tools/genapi (sax.go, funcs.go)
// with their doc comments. The fields and methods are documented there:
// go doc -all github.com/standardax/sax/internal/sax. Import this package; internal/sax can change.
package sax

// go generate writes the declarations of this package from internal/sax (tools/genapi), and the
// generated reference under docs/run: the flags of Main's commands (flags.md) and the JSON fields
// of a run folder's files (schemas.md).
//go:generate go run ./tools/genapi
//go:generate go run ./tools/gendocs
