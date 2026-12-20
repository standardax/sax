# Writing a suite

Read this when you're writing or changing a suite: the cases an agent attempts against a vendor's product, and the
pick studies that ask agents which product they'd choose. A suite is Go code in its own module (or a package in the
vendor's) that imports `github.com/standardax/sax`; its command is `os.Exit(sax.Main(Suite()))` (Main returns the exit code).

This section doesn't cover running a suite and reading results ([run](../run/README.md)), measuring a fix to docs
or an API ([improve](../improve/README.md)), or adding a backend to sax ([extend](../extend/README.md)).

## Start from an example

Each example validates offline in `go test ./...` and holds no secrets. The examples are for copying, not
importing: their packages aren't API and change without notice.

| Example | Shows |
|---|---|
| [`examples/notes`](../../examples/notes/suite.go) | the smallest suite: one case, a credential, a guard, a Reference, code checks, a metric |
| [`examples/quote`](../../examples/quote/suite.go) | an API task: a guard with a body condition, a vendor spend cap, checking the reply's total against the API's |
| [`examples/integration`](../../examples/integration/suite.go) | a starting workspace and `Grade`: scripts that exercise the agent's code and report named checks |
| [`examples/pick`](../../examples/pick/suite.go) | a pick study: peers, prompts, modes and caps |
| [`examples/fix`](../../examples/fix/suite.go) | a case and a shim file for `fix` |
| [`examples/persona`](../../examples/persona/suite.go) | a Drive that plays a person: a simulated user's follow-ups (`PersonaReply`) |

Give the suite its own module first, so `go list` can find sax (with a checkout instead of a release,
`go mod edit -replace github.com/standardax/sax=<checkout>` before `go get`):

```bash
mkdir -p sax && cd sax && go mod init example.com/acme/sax && go get github.com/standardax/sax
cp -R "$(go list -m -f '{{.Dir}}' github.com/standardax/sax)/examples/notes/." . && chmod -R u+w .
```

Then rename `package notes` and `cmd/notes` for the product and fix the import in its `main.go`, drop `reference/`
and the case's `Reference` until you write one, and replace the case.

```
sax/                      the suite's own Go module (or a package in the vendor's module)
  suite.go                the product, credentials, guards, cases, pick studies, Suite()
  suite_test.go           saxtest.Validate(t, Suite()) and saxtest.Judge tests of the checks
  cmd/<vendor>/main.go    func main() { os.Exit(sax.Main(<vendor>.Suite())) }
  reference/<case>/       start.sh (and <name>.sh per Named turn): what a correct integration does
  repos/<name>/           starting workspaces (World.Repo)
  grading/<case>/         scripts Grade runs (mounted at /grading; the agent never sees them)
  sax.lock                written by pin and accept
  sax.manifest.json       written by accept: the manifest as accepted, for manifest -diff
```

Go code kept for references or grading goes under `testdata/` or a directory starting with `_`, so the suite's own
build skips it.

## The workflow

1. **Read the vendor's docs** for the tasks you'll test: endpoints, auth, the test environment, what costs money,
   what reaches real people. Each page's URL becomes a case's `Pages`.
2. **Learn the account, without its keys.** Never use the person's keys yourself, not with `curl` or a script, not
   even read-only: ask the person for the non-secret IDs the cases need (a project, a test customer), or for what
   their own terminal lists when they run the docs' read-only command there.
3. **Write the suite:** the product, credentials and guards first, then one case per task, then pick studies.
4. **Validate offline:** `go run ./cmd/<suite> validate`. It proves every requirement fails on an empty record and
   every constraint can be broken, reports a matcher that can't work as written (a `Regex` or `Semver` that doesn't parse, a reversed `Between`, an empty `OneOf`) a Check that panics on the empty record and a case with no Drive or no Check, checks Drive and Check for
   non-determinism, and checks `sax.lock`. Fix every
   finding. `validate -judges` also grades judged assertions (a small model spend).
5. **Show the manifest:** `go run ./cmd/<suite> manifest` prints what the person approves
   ([reports and the manifest](../run/reports.md#manifest-manifestgo)). Show it, and go on only once they agree to it
   and to the live validation next.
6. **Validate live:** `go run ./cmd/<suite> validate -live -run-dir <dir>` runs each case's Reference in place of the
   agent, against the real product, with the key: it spends (the product, judges) and takes no `-max-usd`. It needs Docker and sax's images, built once from sax's folder:
   `make -C images proxy-base claude-code` ([remote Docker](../run/remote-docker.md) for another machine's daemon). When one fails, decide which is wrong, the expectation or the script, before
   changing either ([references](references.md)).
7. **Pin:** `go run ./cmd/<suite> pin` writes `sax.lock`. Commit it.

## Recipes

- **Give the agent an API key it never sees:** a `sax.Credential` and `sax.Give`.
  [credentials](credentials.md); example: `examples/notes`.
- **Block production, deletes or email to real people:** `sax.Block` with `Guard.When` conditions.
  [guards, limits and spending](guards-and-spending.md#guards); example: `examples/quote`.
- **Stop a run before it spends $2 with the vendor:** `Limits{VendorUSD: 2, Charges: ...}`; the request past the
  cap gets a 402 and is recorded as refused (`Refused: "vendor spend cap"`); `GradeVendorUSD` gives grading its own allowance.
  [guards, limits and spending](guards-and-spending.md#vendor-spend);
  example: `examples/quote`.
- **Cap the agent's model spend, turns or time:** `Limits{USD, Turns, Timeout}`, `sax.Budget` on the suite. Zero
  means no cap; `validate` warns about a case with a Drive that leaves any of the three uncapped.
  [guards, limits and spending](guards-and-spending.md#limits-and-budgets).
- **Check the reply states the total the API returned:** `sax.Amount` over a value read with `Resp`.
  [checks](checks.md#recipes); example: `examples/quote`.
- **Start from a codebase, run its build after the session:** `World.Repo` or `World.RepoGit`, `Grade`, `sax-grade`.
  [worlds](worlds.md#the-starting-workspace), [grading](grading.md); example: `examples/integration`.
- **Give the agent an MCP server, a browser, an inbox, a service or a person on a sign-in page:**
  [worlds](worlds.md).
- **Judge what code can't read** (how a reply explains a choice): `sax.Judge`, with `sax.Verdicts` so code decides.
  [judged](judged.md).
- **Prove a case passes without an agent:** a Reference script, or `accept` a reviewed run.
  [references](references.md).
- **Ask agents which product they'd pick:** a `sax.PickStudy` added with `sax.PickStudies`.
  [pick studies](pick-studies.md); example: `examples/pick`.
- **Keep a shared test account's other runs out of view** (a shared sandbox, a grader's file): empty it in Reset, or
  hide what's left with `s.SetList` and `sax.InState`. [vendor state](vendor-state.md).
- **See what agents do before they have a working key** (the endpoint, auth scheme, version header and client of
  each first request): `run -keyless`, a wording with the key to come later, and `checks.FirstRequests`.
  [keyless runs](keyless.md).
- **Load the vendor's existing evals** (YAML beside docs pages): [adapting](adapting.md).
- **Follow up as a user would,** depending on what the agent said: `s.PersonaReply`, then `s.Say`.
  [personas](personas.md); example: `examples/persona`.
- **Run the suite on pull requests** (validate, the changed cases under a cap, the report as the job's summary):
  [`examples/ci`](../../examples/ci/README.md).

## A case at a glance

- **Fields are data** a person approves: `World`, `Limits`, `Wordings` (a Go template: `{{env "cred"}}`,
  `{{runid}}`, `{{run_date}}`, `{{inbox "name"}}`), `Labels`, `Tags`, `Pages`, `Sources`, `Exclusive`, `Skip`. Without `-wording`,
  runs rotate through the wordings by run index; the record keeps the wording's ID.
- **Drive** runs the session: `s := d.Start(sax.Give(cred))`, then `s.Say`, `s.Hint` (counts as help) or `s.Ask`
  (doesn't count toward `Limits.Turns`), and `s.Wait(d)` waits d (or until a limit stops the run); `sax.Vars(map)` in
  `Start` fills the wording's template. It may read the record so far (`s.Last()`, `s.Now()`) and branch, but never
  judges, and never reads the clock, the environment, files or the network. A simulated user's follow-up comes from
  `s.PersonaReply` ([personas](personas.md)).
- **Grade** (optional) runs live checks in the sandbox after the session ([grading](grading.md)).
- **Check** judges the record and nothing else: no live calls, no clock, no early returns, the same assertions on
  every record (branch with `t.Branch` or `t.Switch`, never `if`) ([checks](checks.md)).
- **Reset** and **Cleanup** (`World.Reset`, `World.Cleanup`) run on the host before and after each run; they may
  call the vendor and pass values with `s.Set(key, value)`. Name what a run creates after `s.RunID()` (Cleanup's record also has `r.RunID()`).

## What sax refuses

What this build can't provide or enforce is refused before a run and reported by offline `validate`, never silently
ignored: a simulated person and the `AuthCode` and `DeviceCode` flows against anything but sax's fake OAuth server,
guard conditions the proxy can't evaluate, `Live` credentials without `-allow-live`, a world a harness
can't give its agent (chat's list: [harnesses](../run/harnesses.md#what-it-refuses)), and what the sandbox backend
can't guarantee ([sandbox backends](../extend/sandbox-backends.md)). The full list is in
[running cases](../run/running.md#refused-cases).
