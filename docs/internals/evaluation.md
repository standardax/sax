# Evaluation and the determinism analyzer

## The determinism analyzer (`internal/srcscan`: `analyze.go`, `determinism.go`)

`validate` (the CLI, over `-suite-dir`) loads the suite package's source: the files `go/build` would compile in
the directory, parsed with `go/parser` and type-checked by `go/types` against empty stand-ins for every import (no
dependency build, no network): `time.Now` resolves to package `time`, the suite's own identifiers to their
declarations; sax's stand-in holds one type, `Case`, so an expression of type `sax.Case` or `*sax.Case` is known.
Roots: each `sax.Case` literal's `Drive` and `Check` (also in `[]sax.Case{...}`, in a literal built in a loop, and in
`c.Drive = ...` and `c.Check = ...` assignments where `c` is a `sax.Case` or `*sax.Case`), and each `sax.Baseline`'s
check. From a root it follows references to the suite's functions,
methods and package-level variables, walking each variable's initializer whatever it is (`var clock = time.Now`,
`var client = &http.Client{}`, `var start = time.Now()`; a factory such as `Check: checkWith("x")` is walked whole), and reports, as findings
(`determinism: <file>:<line>: <what> (<pkg.Name>), reached from <roots> via <chain>`): the clock (`time.Now`, `Since`,
`Until`, `Sleep`, `After`, `Tick`, timers; `context.WithTimeout` and `WithDeadline`), randomness (`math/rand`,
`math/rand/v2`, `crypto/rand`), the environment and the host (`os.Getenv` and kin, `os.Args`, `os.Hostname`...,
`time.Local`, `time.LoadLocation`, `runtime.NumCPU` and kin, `fmt.Scan*`, `flag`'s command line), the filesystem
(`os.ReadFile`, `Open`, `Stat`, `ReadDir`, `OpenRoot`, writes; `io/ioutil`; `filepath.Glob`, `Walk`, `Abs`,
`EvalSymlinks`), processes (`os/exec`, `syscall`, `os/signal`, `os/user`, `database/sql`, `log/syslog`, `plugin`,
`unsafe`), the network (`net` and `net/http` except their constants and parsing helpers; `net/rpc`, `net/smtp`,
`net/http/httputil`, `cookiejar`, `httptrace`, `crypto/tls`'s dialers, `httptest`'s servers), `go` statements and a
method call named `Go` (`sync.WaitGroup.Go`, `errgroup.Group.Go`). A dot-imported name (`import . "time"`; `Now()`)
counts as its package's (`TestAnalyzerHarderCases`). Calls through an interface the suite defines aren't followed. Reset, Grade and Cleanup aren't roots. As warnings: `t.Require` or `t.Never` on a `*sax.T`
parameter, or a call to a suite function that asserts, inside the body of an `if`, `switch`, type switch or `for`
whose condition (a switch's tag or its cases' expressions) reads a local variable (a parameter such as the record, or a
value computed from it). A condition on a package-level value doesn't count, nor, in a Check written as a function
literal, one on a variable it captured from the code that built the case (the case's config, fixed for the case)
unless a function literal assigns it or takes its address, nor on a variable the literal defines only from such values
(`configVars`: a range variable over them, `:=` or `var` from them, a type switch's variable over them) and never
assigns again (`TestAnalyzerSwitchOverCapturedValues`). In a named function Check calls, a parameter is local. Without source (`-suite-dir` not the suite's package) the analyzer doesn't run and validate says
so. On the examples it reports nothing, nor on `testdata/analyze/config`, a suite built from JSON in a loop with
Drive and Check closures over each check (`TestAnalyzerConfigSuite`; `TestCaseHashFallsBackToSuiteSource` shows its
acceptance going stale when its loader changes).

## Adding an event kind or a matcher

An event kind (a new set on `Record`) touches, in order:

1. `internal/rec`: the record's field, with a doc comment (it's the field's description in schemas.md), and
   whatever writes it (the runner, a harness's parser); `results/results.go`: the public alias of its type.
2. `activity.go`: the set's type, its common filters (copy another set's) and value readers, and the event's
   type; add the set to `TestSetsAreUniform`'s list, which checks every set has the common filters with the same
   signatures.
3. `record.go`: the set built in `build` (an Ask turn's events left out unless they come from outside) and its
   `Record` method; `filters.go`: each filter, a method of the set, with its evaluation and words; `synth.go`: its draft, so synthesis can make
   one (`filters_test.go`'s goldens list what can't be). The event's kind (`evMeta.ref`, a `verdict.Event`)
   is a new name: add it to the list in `internal/verdict/verdict.go`'s `Event.Kind` comment.
4. `fake.go`: a `Fake` method, the event in `clone` and `events` (`TestFakeCloneCopiesEveryRecordField`), and its
   `FakeEvent.ev` case; `TestSetsAreUniform` lists the sets.
5. `internal/bundle`'s `eventItems`, so the judge sees it; the redaction of the saved record (`internal/runner`) when
   it can carry a secret.
6. `checks/checks.go`, when the docs-use facts should read the event's text (`DocsUse`'s list of where a fact is
   found), and `manifest.go`'s `worldText` when the world declares something the event records.
7. `internal/measure/report_failures.go`'s `describeEvent`: a case that renders the event for `report -failures`,
   or the kind in `TestFailuresReportKnowsEveryKind`'s list of kinds shown only as "see record.json".
8. The docs: docs/author/checks.md's set table, and docs/run/schemas.md (`go generate ./...`).

A matcher touches `matchers.go` (its type: `Match`, `Describe`, `Example`; `bind` when it reads a `Val`,
`synthExample` when its example needs the record, `customMatcher` when it wraps another), `synth.go`
when synthesis must build a value it matches (`filters_test.go`'s goldens), and docs/author/checks.md's
Matchers list (`TestChecksDocListsEveryMatcher`). When guards, scopes or charges may use it (the proxy evaluates the
same matcher): `guards.go`'s `compileQuery` (the one lowering to the proxy's subset, and the refusal's list of
matchers it names), `internal/query/match.go`'s op (`Matcher.Compile`'s switch and `Match`, with the op's semantics
in one function both sax's matcher and `Match` call: `MatchText`, `MatchList`, `MatchOnlyAddresses`…),
`Pattern.spec` in `filters.go`, `TestCompiledMatchersAgree`, `TestRefusedConditionsNeverReachTheProxy`, the pins
(`TestMatcherPin`, `TestProxyRefusalsPin`), and the list of ops in
docs/author/guards-and-spending.md ("Guards"). A matcher that can match nothing because of its arguments says so in
`Describe` (with the words of `matchers.go`'s constants `invalidPattern` and `invalidConstraint`), which validate reports.

## Adding a command

A command of `Main` (`sax <command>`, and a suite's `go run ./cmd/<suite> <command>`) touches:

1. `internal/cli/main.go`: the command table (`commands`), the usage line, and its `<command>Main` with its flags.
2. `TestMainDispatches` (`internal/repocheck/complexity_test.go`: `cli.Main` only dispatches), and the command's own tests.
   `tools/gendocs` reads the commands from `cli.Commands`.
3. `tools/gendocs`, then `go generate ./...`: docs/run/flags.md lists every command's flags (`TestGeneratedDocsCurrent`).
4. The docs: docs/run/README.md's list of commands, `sax.go`'s package comment where it names the commands, the
   skills that list flags (`skills/`), and `examples/ci/workflow_test.go` when CI should run it.

## Known holes

What the evaluation doesn't do, on purpose or not yet; each is a place a suite can be wrong without validate saying
so:

- The determinism analyzer reads only the suite's own package: it follows calls by name to the suite's functions,
  methods and package variables, not into other packages (a helper module's clock is unseen), through interface
  methods, through function-typed struct fields, or through `reflect`.
  `runtime.Caller` and map iteration order aren't flagged. A package variable some function assigns (Drive, Reset, a
  helper) and Check reads is a warning; one an `init` assigns makes the analyzer walk every `init` with Check's
  rules. A variable mutated through a pointer method of another package's type isn't seen. A finding points at
  non-determinism; no finding doesn't prove determinism.
- An assertion after `if <condition on the run> { return }` is warned about as one inside the `if` would be; an
  early return under a `switch` or a loop isn't.
- Validate shows each assertion can fail from records it synthesizes, one assertion at a time: two assertions that
  can never hold together in one real run (a request both 200 and 404) each validate. A command's filters build one
  command line: `Program`'s argv first, then each `Line` matcher's example the line doesn't match yet (a `Line` that
  reads a Val counts as met once the line holds its example); a line and a program that can't agree (`Program("npm")`
  with `Line(Prefix("yarn "))`) aren't synthesized (`TestSynthesisCommandLines`,
  `TestSynthesisCommandLineCombinations`).
- A `sax.Custom`, a `Where` and a `sax.MatchFunc` without an example are code validate can't see into: it reports
  that they "can't be shown to break" until `.ProvedBy` gives a record that breaks them.
- A judged assertion is as good as its wording and the judge's model: nothing offline checks the judge reads it
  right.
- The proxy evaluates the serializable subset of matchers (guards, scopes, charges): a condition outside it is
  refused when the suite is validated, never approximated.
