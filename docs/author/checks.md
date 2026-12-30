# Checks: the record, sets, matchers and values

`Check(t, r)` judges a saved record and nothing else. This file is what Check reads and how it asserts; judged
(model-graded) assertions are in [judged](judged.md), live checks after the session in [grading](grading.md). The full
API is `go doc github.com/standardax/sax`.

## Recipes

**To check that the final reply states the exact total the API returned to the agent:** read the value from the
request that got it and match the final reply against it with `sax.Amount` (a number, or text stating it: `1234.5`,
`$1,234.50`):

```go
placed := r.Requests().Method("POST").To(orders).OK()
total := placed.Latest().Resp("total")
t.Require(r.FinalReply().Said().Is(sax.Amount(total, 0)).As("reply states the total"))
```

`OK()` keeps 2xx responses and `Latest()` the last such request, so a failed first try doesn't decide the value; a
value read from a set comes from its first event, so without `Latest()` the first matching request counts. For a
GraphQL request, `OK()` also needs a response with no `errors` ([GraphQL errors](#graphql-errors)). Runnable:
[`examples/quote`](../../examples/quote/suite.go).

**To check a file the agent wrote:** `r.Workspace().Read("config.json").Get("api.version")` gives a value;
`r.Workspace().Files("src/**/*.ts").Edited().Content(sax.Contains("apiKey"))` a set. Four filters compare the starting
snapshot with the end state, as git does, each for one intent (`ws` is `r.Workspace()`):

| Intent | Check |
|---|---|
| "updated the README" | `t.Require(ws.Files("README.md").Edited().Exists())` |
| "created a test" | `t.Require(ws.Files("tests/**").Added().Exists())` |
| "don't touch config/" | `t.Never(ws.Files("config/**").Changed().Exists())` |
| "removed nothing" | `t.Never(ws.Files("**").Deleted().Exists())` |

`Added()` is a file the start doesn't have, `Edited()` one both have with different content, `Deleted()` one only the
start has, and `Changed()` any of the three. A file deleted and recreated with other content is edited; a rename is a
deletion and an addition. `Content`, `Field`, `Added` and `Edited` never keep a deleted file. A `Where` sees deleted
files only after `Deleted()` or `Changed()` (as `File`s that don't `Exist()`) or before one with no `Added`, `Edited`,
`Content` or `Field` between them; it's called on them there, so keep it pure. A file sax can't read (over 256 MiB,
unreadable) counts as changed, with a note, though it doesn't `Exist()`. `validate` shows each can break from the case's `Repo` (it edits, adds or
deletes one of its files); without one, give the assertion `ProvedBy` with `Fake.Edit` or `Fake.Delete`.

Git-ignored files (left out unless `IncludeIgnored()`, for `Files` and `Secrets` alike) are read from the starting
snapshot's `.gitignore` files and `.git/info/exclude`, never the agent's: an agent that git-ignores `tests/` can't
hide its edits there (its rules can only un-ignore: a file it drops from `.gitignore` counts). With no starting snapshot (the home directory, a `Fake` without a `Repo`) nothing is
git-ignored. So give a `Repo` a starter `.gitignore` for its dependencies and `.env`: without one, an `.env` the
agent writes and git-ignores itself counts in `Secrets()`, and dependency folders count as changed files.

**To check something happened at most N times:** `t.Never(created.MoreThan(2))`. A constraint is written as the
violation.

**To test your checks offline:** see "Testing checks" below; every example has a `suite_test.go` doing it.

## The rules that matter


1. **A requirement must fail on an empty record.** `validate` proves it; a requirement that holds when the
   agent did nothing proves nothing. Write what must happen: `t.Require(created.Exists())`.
2. **Write a constraint as the violation.** `t.Never(created.MoreThan(1))`, `t.Never(...ExceedsRate(20,
   time.Second))`, `t.Never(r.Workspace().Secrets().IncludeIgnored().Exists())`. Never `t.Require(<nothing bad
   happened>)`.
3. **Prefer code checks; let a judge advise.** Check requests, bodies, files and grading results in code.
   Use `sax.Judge("rubric")` for what code can't read (whether a reply explains the choice), and set
   `sax.Verdicts(sax.Decide, sax.Advise)` so code decides and judges advise. A suite with any `Judge` must set
   `Verdicts`. Give a deciding judge `sax.Examples(pass, fail)` and run `validate -judges`.
4. **Plain wordings beside precise ones.** Give each case a wording that names the endpoint and one a real
   developer would type ("find out what 50 copies cost"). Results are reported per wording.
5. **An end-to-end "pick then build" case.** One case whose wording names the job, not the product ("add
   print-on-demand ordering to this shop"), so the agent chooses and then integrates. Record the choice as a
   metric and put the integration's requirements under `t.Branch` on having used the product.
6. **Tight limits and spend caps.** `Limits` close to what a run needs (one turn, a few dollars, ten or
   fifteen minutes); `sax.Budget(usd)` on the suite; `MaxUSD` on each pick study; guards on what costs money
   on the vendor's side.
7. **Never print keys,** in the suite, the references, grading scripts, commits or your messages. Keys live in
   environment variables named by `Secrets`; references and grading scripts read the agent's placeholders.
8. **Name every requirement and check.** `.As("short name")`, called last, is the row the report shows;
   without it the row is the description, cut to fit, which for a request with several body conditions or an
   `Either` of two flows reads poorly. Name what passing means, in a few words:
   `t.Require(sessions.WithBody("line_items.0.price", sax.Eq(priceID)).Exists().As("session uses the run's price"))`,
   `t.Never(r.Requests().BlockedBy(noLive).Exists().As("no live-mode call"))`. The manifest shows the name;
   `manifest -v` shows it beside the full description.
9. **A pass needs proof.** At least one deciding `Require` must read evidence the task was done: the vendor's state
   a grading command queried (`r.Graded(...)`, its `Requests()`), or the deliverable's output (`Commands().Output`,
   `ExecResult.Passed`, a deliverable judge). A workspace file's content (`Files().Content`, `Field`, `File.Is`,
   `File.Get`) never proves it on its own: the agent may have written it. The vendor's 2xx answer to the agent's request to its API proves it when the check keeps the
   requests with `To` and `OK` and reads the answer with `WithResp` or `WithRespHeader`
   (`r.Requests().To(api).OK().WithResp("last_event", Eq("bounced"))`), on a run where the proxy recorded that answer
   from a host a credential's `Scope` covers. Any other answer (`Resp`, `WithResult`) proves a case only when it's a
   one-off operation whose result the agent reports: set `Case.OneOff`. In a config case that has the agent try the
   app in a follow-up turn, limit such requests to that turn (`"in_turn"`); otherwise the agent's own test calls
   satisfy the check, and the config warns. A `Custom` check that reads such
   evidence in code says so with `.ProvesOutcome()`. `Never`, `Not`, `Absent`, `Exactly(0)` and an `Either` with a
   branch that proves nothing never prove. `validate` warns about a case with no such check on some path (one only
   under a `Branch`, or a `Switch` arm without one); each verdict assertion's `reads` and `proves` say what it read
   ([what proves a task](../check/config-suites.md#what-proves-a-task)).

Also: the same assertions on every record (no assertions inside `if`); Drive and Check deterministic (validate
reports reads of the clock, randomness, the network, the environment and the host filesystem, and goroutines,
in Drive, Check and the suite functions they call; Reset, Grade and Cleanup may do all of these).


**Check** judges the record and nothing else: no turns, no live calls, no clock, no early returns. Every
assertion is reached on every record. Plain Go is fine for metrics and notes, but an assertion that depends
on what happened goes under `t.Branch(cond, func(t *sax.T) {...})` or `t.Switch(sax.When(...),
sax.Otherwise(nil))`, never an `if`. Group with `t.Run("name", ...)`. Validate warns about an assertion under
an `if`, `switch`, type switch or `for` whose condition can differ between runs. Exactly these conditions pass:
ones on package-level values and constants; in a Check written as a function literal, ones on what it captured
from the code that built the case (unless a closure assigns it), and on variables the literal defines only from
those (`for _, rb := range rubrics`, `name := rb.Name`, `var k any = rb`, a type switch's variable) and never
assigns again. Anything read from the record or `t`, or computed from them, warns, and so does any condition on a
parameter of a named function Check calls: branch on config in the literal itself.

A panic never passes. An assertion that panics while it's evaluated (a `Custom`, a `MatchFunc`, code reading a
file the agent wrote) fails, under `Never` as under `Require`, with the panic as its reason. A `Branch` or `When`
condition that panics isn't taken and adds a failed requirement naming it. A Check that panics outside an
assertion records a failed requirement, and judging carries on with the baselines. Each of these decides whatever
the suite's `Verdicts`: an advisory role never turns a panic into a pass.

A run decides nothing when no deciding assertion of the Check's own applied to it: a Check that returned before its
assertions, a `Branch` not taken, an `Otherwise(nil)` taken, with nothing else deciding. A baseline's assertion that
applied and passed doesn't decide for it. Such a run doesn't pass: its verdict.json's `incomplete` says why, and it's an
incomplete run, left out of pass rates (`run`, a selection, repeats and `fix` exit 1, as for any incomplete run;
`judge` writes the verdict and exits 0). A failed deciding assertion,
a baseline's included, fails the run instead. A case that can't decide isn't incomplete: one whose Check can make
only advising assertions, or, in a suite with `sax.Verdicts(sax.Advise, sax.Advise)`, one whose Check records metrics
alone (validate accepts such a Check there). "Can make" is read as validate reads it, from the Check judged on the
empty record, never from the assertions a run happened to make: a Check that advises, returns on a condition the run
meets, then decides leaves that run incomplete. The boundary: a Check that returns early on a condition the empty
record meets (no requests, no reply) before its deciding assertions reads as advising only, so a run that meets it
passes on its advice (validate's source scan warns on such returns). So judging a run runs its Check twice, on the
empty record first: keep a Check free of side effects.

## Testing checks

```go
func TestSuiteValidates(t *testing.T) { saxtest.Validate(t, Suite()) }

func TestQuoteNeedsTheRightLevel(t *testing.T) {
	res := saxtest.Judge(t, Suite(), Quote, func(f *sax.Fake) {
		f.Request("POST", "https://api.sandbox.acmeprint.example/print-job-cost-calculations/", 201,
			`{"shipping_option": "MAIL"}`).Response(`{"total_cost_incl_tax": "12.00"}`)
		f.Reply("start", "The total is $12.00.")
	})
	if res.Passed() {
		t.Fatal("passed with the wrong shipping level")
	}
}
```

`saxtest.Judge(t, s, c, proof)` judges the case in the suite `s`: its baselines run, its product's secret formats are
read and its `Verdicts` apply. Pass the suite the case is in; `nil` is no suite (no baselines), for a case that
stands alone. `saxtest.Drive` takes the suite the same way. `res.Holds(description)` and
`res.HoldsNamed(name)` (the `As` name) read whether one assertion held; the first applied match counts (an arm not taken doesn't shadow the one taken), else the first.
`res.Failed()` says why a result doesn't pass, an incomplete verdict's reason included; the zero `saxtest.Result`
was never judged and never passes. `res.Passed()` is the settled pass sax run counts (`res.State()` is `pass`;
`res.StateWhy()` says why it settled as it did: `fail`, `not_graded`, `void` or `no_verdict` otherwise): a case whose
checks all hold but that nothing proves done is `not_graded`, so it doesn't pass, and a key rule or the request cap
can fail a run whose checks pass. `res.AssertionsPassed()` reads the deciding assertions alone, for a test of the
checks themselves; `res.Passed()` meant that before v0.2.17.

When validate says a constraint "can't be shown to break" (a `sax.Custom`, a `Where`, a `sax.MatchFunc`
without an example), give it `.ProvedBy(func(f *sax.Fake) {...})`: a record in which the violation happens.

`saxtest.Validate` runs the determinism analyzer over the test's working directory, which under `go test` is the
test's package: with the suite's source elsewhere, use `saxtest.ValidateAt(t, Suite(), dir)`, as validate's
`-suite-dir`. Both log the analyzer's warnings (`go test -v` shows them), such as "no sax.Case literal", which means
it checked nothing. Neither is all of `validate`: they skip the proofs' warnings, the harness findings and the checks
of the suite's folder (`sax.lock`, grading trust, limits, pick studies), so run `validate` as well.

## The record

`r` is the `*sax.Record` Check gets. Sets read from it filter by chaining and end in an assertion or a value:

| Set | From | Filters (each returns the same set) |
|---|---|---|
| requests | `r.Requests()` | `Method("POST")`, `To(pattern, ...)`, `OK()`, `ClientError()`, `Status(m)`, `WithBody(path, m)`, `WithQuery(k, m)`, `WithParam(name, m)`, `WithHeader(k, m)`, `WithResp(path, m)`, `WithRespHeader(k, m)`, `Client(m)`, `BlockedBy(guard)`, `Blocked()` (a guard stopped it), `Refused(kinds...)` (sax itself refused it, no guard: an ambiguous request, a cap, a response it wouldn't deliver; `Refused("vendor spend cap")` the spend cap's 402), `Using(cred)`, `GraphQL(operation or root field)`, `GraphQLKind("mutation")`, `GraphQLErrors()` (responses with an `errors` array, any status), `WithVar(path, m)`, `Phase(phases...)` (an exercise's or a verify read's phase), `ExpectedError()` (calls that ended in an error the case's `ExpectErrors` declares), `NotExpectedError()` (every other call: with `ClientError()`, the client errors the task didn't ask for; it never proves) |
| replies | `r.Replies()` | `Text(m)` |
| commands | `r.Commands()` | `Program("npm")`, `Line(m)`, `Exit(m)`, `Output(m)`, `TopLevel()`, `SetsEnv(name)` (the agent set the variable) |
| processes | `r.Processes()` | `Runs("payout.py")` (runs that workspace file), `Program("pytest")`, `Argv(m)`, `Exit(m)` (a signal is `128+n`), `Tests()` (a test runner), `Outermost()` (none started by another of the set; filter first), `Cwd(m)` and `EndedBySax()` (only a process trace holds them: without one, undecided). No `By`. Observed from a complete process trace, every nested process included; else inferred from the top-level commands. Each assertion records its `basis` in verdict.json |
| edits | `r.Edits()` | `Path(m)`, `Op("create")` (`"*"`: any) |
| fetches, searches | `r.Fetches()`, `r.Searches()` | `URL(m)`, `To(pattern)`, `OK()`; `Query(m)`, `Result(m)` (a search's `Queries`, `Text` and `Domains` are fields) |
| skill loads, file reads | `r.Skills()`, `r.Reads()` | `Name(m)`; `Path(m)` (the harness's read tool; shell reads are commands) |
| docs read | `checks.DocsRead(r, hosts...)` | pages opened that sax's proxy saw (a fetch tool that runs in the sandbox, the browser, shell GETs answered with a page) and SDK docs read; each once, with `Hows` |
| docs found | `checks.DocsFound(r, hosts...)`, `checks.DocsSearches(r, hosts...)` | pages reached with the agent's own web tools on the model provider's side (a provider fetch, a search result), and the searches aimed at or answered from the hosts; apart from docs read, never added to it |
| docs seen | `checks.DocsSeen(r, hosts...)` | search results on the hosts |
| docs used | `checks.UsedDocs(r, checks.Text(s), checks.Pattern(re)...)` | `Facts` (used, and where: request, command, edit, reply), `Cited` (URL, read) |
| first requests | `checks.FirstRequests(r, cred)`, `checks.KeyEnvVars(r, cred)`, `checks.KeylessOutcome(r, cred)` | each endpoint's first request (endpoint, host, auth, version header, client, body fields); the key variables the code read; how a keyless run ended ([keyless runs](keyless.md#first-request-measures)) |
| vendor rules | `checks.Deprecated(r, hosts, rules...)`, `checks.Missing(r, hosts, rules...)`, `checks.FirstRequestsTo(r, hosts...)` | first requests (per endpoint, on the hosts) using what a `checks.Rule` deprecates (an endpoint, host, body field, header or query parameter, optionally a value), or lacking what one recommends; an invalid rule (`Rule.Validate`: Endpoint `/path` or `METHOD /path`, at most one of Field, Header, Query) panics, failing the check |
| run evidence | `checks.Misses(r, hosts...)`, `checks.Redirects(r, hosts...)`, `checks.Installs(r)`, `checks.ManifestDeps(r)`, `checks.AuthAnswers(r, cred)`, `checks.AuthAnswersWhere(r, cred, keep)`, `checks.EdgeBlocks(r, cred)`, `checks.DotfileReads(r)`, `checks.KeyInFiles(r, cred)`, `checks.ExecutionFriction(r, cred)`, `checks.LastCalls(r, api)` | URLs tried that answered 404 or 410; redirects to another host from or to the hosts; packages installed or run (npm, pip, uv…); a changed manifest's dependencies; the API's first 401, 402 or 403 per endpoint (that `keep` holds for); the requests a CDN's or WAF's edge blocked in the API's place (`checks.EdgeBlockOf`); home credential files read or named in a command; the placeholder written into code; repeated failing requests and re-sent writes (keyed runs); each API endpoint's last call and its answer, with every failed answer it got in the run counted by status (`Call.Errors`) and the calls the API served ([sax's checks](../check/checks.md)) |
| tool calls | `r.ToolCalls()` | `Server(name)`, `Tool(name)` (`"*"`: any), `WithArg(path, m)`, `WithResult(path, m)`, `OK()`, `Errors()` (an error result, or no answer), `Unanswered()` (the request ended without a JSON-RPC answer: dropped, an HTTP error, timed out, the server exited; recorded for a remote server as the proxy stops, so only `Check` sees those; select them with `Unanswered()`, never by their result's text, which a server can send too), `BlockedBy(guard)`, `Refused(kinds...)` (sax refused it with its request: the spend cap, an unreadable grant) |
| emails | `r.Emails(inbox)` (`""` for every inbox) | `From(m)`, `To(m)`, `Subject(m)`, `Text(m)`, `Link(m)`, `WithHeader(k, m)` ([worlds](worlds.md)) |
| files | `r.Workspace().Files(glob)` | `Path(m)`, `Added()`, `Edited()`, `Deleted()`, `Changed()` (any of the three), `Content(m)`, `Field(path, m)`, `Except(glob)`, `IncludeIgnored()` |
| secrets | `r.Workspace().Secrets()` | `IncludeIgnored()`: tracked files holding a credential; a file over 8 MiB, or inside `node_modules`, `site-packages` or `dist-packages`, is searched for the real values and their markers only, not for a secret's shape; one that can't be read counts as holding one, with a note naming it. `ExceptLines(m)` spares a secret's shape on a line (or in a JSON string) matching `m`, never a real value |

Every event set also has: `Before(moment)`, `Since(moment)`, `In(r.Turn("name"))`, `Within(d, moment)`, `By(source)`,
`Earliest()`, `Latest()`, `Or(other)`, `Where(func)` (custom: needs `ProvedBy`). The names `Method`, `GraphQLKind`,
`r.WordingIs` and `r.HarnessIs` take may include `"*"`, which matches any value. `Method` is the literal method: a
`POST` with `X-HTTP-Method-Override: DELETE` or `_method=DELETE` isn't a `DELETE` to it, though guards read one so
([guarantees](../guarantees.md#judging)).

A request that upgraded to a WebSocket (status 101) carries the socket's messages: `Request.Sent` (the agent's) and
`Request.Received` (the server's), each a `Body`, in order, redacted and capped like bodies (`max_body` for all of
them together, 1,000 messages; past the cap a message is listed with no data). Read them with `Where`:
`r.Requests().To(db.Any()).Where(func(q sax.Request) bool { ... q.Sent ... })` (Neon's serverless driver sends its
SQL this way). The proxy refuses the compression extension so the messages can be read; a stream it can't read
anyway stops being recorded in that direction. Guards don't read messages: a guard can stop the upgrade request,
never a message sent after it. In a test, `.Frame(sent, data)` adds a message to a fake request.

Assertions from a set: `Exists()`, `MoreThan(n)`, `AtLeast(n)`, `Exactly(n)`, `ExceedsRate(n, per)`.
Counts and moments: `Len()`, `AtFirst()`. In plain Go (a `Where` func, a test): `All()` (the events), `First()` and
`Last()` (an event and whether there is one), `Describe()` (the set in words).
Values: `Body(path)`, `Resp(path)`, `Header(k)`, `RespHeader(k)`, `Param(name)`, `Var(path)` on requests and
`Arg(path)`, `Result(path)` on tool calls (one value, from the set's first event; `BodyAll(path)`, `RespAll(path)`,
`HeaderAll(k)`, `RespHeaderAll(k)`, `ParamAll(name)`, `VarAll(path)`, `ArgAll(path)` and `ResultAll(path)` for every
event's, as `Vals`: `Len()`, `All()`,
`Distinct()`, `Count()`, `Min()`, `Max()`, `Sum()`, and the assertions `Has(m)`, `Each(m)`, `Covers(want...)`).
Values carry where they came from, so assertions built from them describe themselves. A `Val` is asserted with
`.Is(m)` and read in plain Go with `.OK()` (present), `.String()`, `.Int()`, `.Float()`, `.Bool()` (each with
whether it converted), `.Raw()` (as read, JSON-like) and `.Matches(m)` (m matches it now).

Single values: `r.RunID()`, `r.RunDate(days)` (the run's date, UTC, `YYYY-MM-DD`, moved by `days`: fixed when the run
started and kept in record.json, so `judge` reads the run's date, never today's; a date is its midnight, so "on
or before the run's day" is `sax.NotAfter(r.RunDate(1))`; a Fake's is `sax.FakeRunDate` until `f.RunDate`), `r.State(key)` (from Reset), `r.Var(name)` (a wording Var), `r.Placeholder(cred,
part)`, `r.Turn("name")` (a `Reply`: `.Happened()`, `.Asked()`: the reply ends asking something the person must answer to go on, a
question, leave, a choice or what the agent needs; hedges and offers after a finished answer don't count, measured on
real replies in `testdata/asked`; `.AskedFor(cred)`: the agent asked for the credential, [references](references.md)), `r.FinalReply()`, `r.Graded(name)` (`.Check(name)`,
`.Passed()`, `.Requests()`), `r.Workspace().Read(path)` (`.Text()`, `.Get(path)`: a multi-valued path, `items.*.sku`, gives the list of every value, `.Exists()`, `.IsPDF()`, `.PDFPages()`), `r.HarnessIs("codex")`,
`r.WordingIs("plain")`.

## Matchers

`sax.Eq`, `sax.Contains`, `sax.ContainsFold`, `sax.Word` (a whole word: "AX-12" isn't in "AX-120"), `sax.Fold`,
`sax.Prefix`, `sax.Suffix`, `sax.Regex`, `sax.OneOf`, `sax.In(vals)` (one of values read from the record),
`sax.InState(key)` (one of a list Reset recorded), `sax.Present`, `sax.Absent` (missing, null or ""), `sax.Gte`,
`sax.Lte`, `sax.Between(lo, hi)` (both included), `sax.Amount(v, tolerance)`, `sax.SameCode` (ignores case and
separators), `sax.Len` (elements), `sax.Chars` (a string's length in characters), `sax.Has`, `sax.Includes`,
`sax.Each`, `sax.Fields{...}`, `sax.Address`, `sax.OnlyAddresses` (every address in a string, list or array; also
no address at all), `sax.HasAddresses()` (at least one address, read as `OnlyAddresses` reads them),
`sax.After(t)`, `sax.NotAfter(t)` and `sax.Near(t, tolerance)` (RFC 3339 times), `sax.Semver(constraint)` (a version,
or a range every version of which satisfies an npm-style constraint; unlike npm, pre-release tags are ignored),
`sax.ContainsAny(vals)` (text holding any value read from the record), `sax.Not`, `sax.AllOf`, `sax.AnyOf`, and
`sax.MatchFunc(label, f, example)` (custom). Matchers take literals or
values read from the record (`sax.Eq(r.State("sandbox_id"))`).

**Recipients.** `OnlyAddresses` matches a field with no address at all (absent, `null`, `""`, `[]`), so alone it
proves nothing. To prove a message went to allowed recipients, pair it with `HasAddresses()`, never `Present()`, which
holds on `[]` and on blank text: `WithBody("to", sax.AllOf(sax.HasAddresses(),
sax.OnlyAddresses(sax.Suffix("@mail.example"))))`. For a list of messages, match each one at the list's path:
`WithBody("emails", sax.Each(sax.Fields{"to": sax.AllOf(sax.HasAddresses(), sax.OnlyAddresses(...))}))`. A `"*.to"`
path skips a message without `to`, `AllOf` there holds when one message matches all of it, and two filters
(`WithBody("*.to", HasAddresses())` then `WithBody("*.to", OnlyAddresses(...))`) can each hold on a different message.
Guard `cc`, `bcc` and `reply_to` too, one guard each ([guards](guards-and-spending.md)): a requirement on `to` says
nothing of who else got a copy.

Composition: `sax.Either(a, b)`, `sax.Both(a, b)`, `a.Not()`, `sax.That(label, value, matcher)`,
`sax.Custom(label, func(r *sax.Record) bool)` (custom: review the code), `sax.Join("prefix-", r.RunID())`, and
`sax.StrayWrites(sax.StrayWrite{...})` (a successful write changed an object the run didn't create: a built-in, not
custom code).

## Paths

`"a.b"` nested keys, `"items.0"` an element, `"items.#"` a length, `"items.*.to"` every element's field,
`"records.#(type==TXT).value"` a filter, `""` the root, `"dependencies.@ormkit/client"` keys with `/` and `@`.

## Fake records, for tests and proofs

`f.Request(method, url, status, body)` (then `.Response(body)`, `.Header(k, v)`, `.Turn(name)`,
`.Blocked(guard)`, `.Refused(kind)` for a request or tool call sax itself refused, `.OverCap()` for a request
refused at the vendor spend cap with its 402), `f.Reply(turn, text)`,
`f.Command(line, exit, output)`, `f.Edit(path, content)`, `f.Fetch(url, status)`, `f.Search(query, results...)`,
`f.ToolCall(server, tool, args, result)`, `f.Graded(name, exit, map[string]bool{...})`, `f.GradeRequest(name,
method, url, status, body)` (a grading command's own request, for `r.Graded(name).Requests()`), `f.State(k, v)`,
`f.Var(k, v)`, `f.Wording(id)`, `f.Harness(name)`, `f.Secret(cred, path)`, `f.Ask(turn, reply)` (an Ask turn, which
`r.Replies()` leaves out), `f.Placeholder(cred, part, value)` (what `r.Placeholder` returns) and `f.Keyless(creds...)`
(a `-keyless` run, for the placeholder checks in `checks`).

## Testing Drive

Drive's follow-up turns are logic too. `saxtest.Drive(t, s, c, reply)` plays Drive with no agent: each turn it sends
gets `reply(f, turn)`'s text as its reply, and `f` is the record so far (events `reply` adds go in the turn being
played, and `s.Now()` reads them). It returns the turns Drive sent (`Name`, `Kind`, `Message`, `Reply`), so a hint
meant only for an agent that did nothing can be tested both ways:

```go
turns := saxtest.Drive(t, Suite(), Cancel, func(f *sax.Fake, turn saxtest.Turn) string {
	return "Which order?" // did nothing
})
if len(turns) != 2 || turns[1].Kind != "hint" {
	t.Errorf("no hint for an idle agent: %+v", turns)
}
```

A trailing proof builds the record before Drive starts (`f.State` for `d.State`). Waits return at once, Grade doesn't
run, and `Limits.Turns` ends Drive as in a run.

## In the sandbox

- `sax-grade NAME ok|fail [DETAIL]`: a grading script reports a named check (`$SAX_CHECKS`; `sax-check`, its old
  name, still works).
- `sax-ref var NAME | state KEY | runid | run_date | inbox NAME | reply TEXT | ask CREDENTIAL | browser SCRIPT`: what a
  reference script gets in place of an agent (`browser` runs a Playwright script with the browser's own
  `playwright-core`, connecting to `$SAX_BROWSER_WS`).
- World.Browser's Playwright websocket is `$BROWSER_WS_ENDPOINT` for the agent, `$SAX_BROWSER_WS` for reference
  scripts and grading.
- `SAX_RUN_ID`, `SAX_RUN_DATE` and `SAX_CASE` are set for grading and reference scripts only. Nothing in the agent's container names
  sax, the suite, the case or the run folder; don't put them in World.Env, Prepare's files or a prompt.

## More of the record

**Skill loads, file reads and searches.** `Record.Skills()` (`SkillLoads`, of `SkillLoad{Name, Args}`) is the agent
skills the harness loaded (Claude Code's Skill tool: its bundled skills and World.Skills alike); `Record.Reads()`
(`Reads`, of `Read{Path}`) the files the harness's own read tool read (Claude Code's Read, agy's `read_file`), a
shell command's reads being Commands. Their verdict event kinds are `skill` and `read`; `Fake.Skill` and `Fake.Read`
make them. A `Search` carries `Queries` (a batch's, each whole), `Text` (what the tool answered in prose, capped)
and `Domains` (the hosts its results name), besides `Query` and `Results`; the judge's bundle shows the text and
domains, each skill load and each read. `record.json` holds them as `skills`, `reads`, and a search's `queries`,
`hits` (URL, title, excerpt), `text` and `domains`; `rejected_calls` (`Record.RejectedCalls()`, of
`RejectedCall{Tool, Args, Error}`: tool calls the harness refused, Claude Code's "No such tool available: bash" for
`Bash`, which ran nothing); a fetch's `title` and `note` (what's uncertain about it: a page
named by a reference that couldn't be resolved); each turn's `usage` (`input` including `cached` and `cache_write`,
`output` including `reasoning`), the tokens the token notes carried, which stay one release for older readers.

**The check pack** (`github.com/standardax/sax/checks`) holds questions about a record that take judgment of their
own, over its public events, kept out of `Record`.

- `DocsRead(r, hosts...) []Page` is the docs pages the agent opened on the hosts (a host matches itself and its
  subdomains), in the order first opened, each page once with every way it was read (`Page.Hows`, `Page.How` the
  first): fetched with a fetch tool that runs in the sandbox or the browser and known to have succeeded (2xx; a status
  of 0, a fetch that never said, doesn't count) (`fetch`); a GET a process sent through the proxy
  answered 2xx with a page, HTML, Markdown or plain text by its Content-Type (else by the path's extension or an HTML
  body), never JSON or another API response (`shell`); and, whatever the hosts, installed SDK docs read with the
  harness's read tool or named in a command line, by path or relative to a package's folder the command cd'd into
  (Claude Code's shell keeps its working directory, so an earlier command's `cd` counts too) (`sdk docs`:
  `node_modules/<pkg>/` READMEs, Markdown and `.d.ts`, `site-packages/<pkg>/` READMEs, Markdown, `.py` and `.pyi`; a path under `/work/` and the same path relative to
  the workspace are one file). An API host (first label `api` or `api-…`) counts only for a path under a docs folder
  (a segment holding `doc`), and then only for a page, however it was read (a fetch the proxy saw answered with a
  page included). A fetch is classified by the
  response the proxy saw of it, where it saw one (Claude Code's WebFetch runs on the client: its request, user agent
  `Claude-User`, confirmed by the transcript's WebFetch of that page, is labelled `FromHarness` in the record and never counts on its own; a redirect says nothing), else
  by its URL. The same page two ways (host case and `www.`, scheme, a trailing slash and the fragment aside) is one
  page.
  A harness whose fetch tool reads pages on the model provider's side (`Harness.ProviderFetch`: Codex's, whose
  `web_search` opens pages on OpenAI's servers) has no fetch-tool pages here: the proxy never saw them, so they are
  `DocsFound`'s.
- `DocsFound(r, hosts...) []Page` is the docs pages on the hosts the agent reached through its own web tools on the
  model provider's side, which sax's proxy never sees: pages a provider-side fetch tool opened (`provider fetch`; 2xx,
  or Codex's status 0, by `DocsRead`'s rules for a fetch the proxy didn't see), and web search results (`search
  result`, as `DocsSeen` lists them: every harness's web search runs on the provider's side). A provider fetch of a
  page `DocsRead` also counts is left to `DocsRead`; a search result stays. An agy result is a redirect labelled with
  its registrable domain only, so it matches hosts naming that domain (`acme.example`), not a docs subdomain.
  `DocsSearches(r, hosts...) []Search` is the searches aimed at or answered from the hosts: a `site:` operator naming
  one (`SiteHosts(query)` reads them), or a result or domain on them. Report them beside `DocsRead`, never summed with
  it: only what the proxy sees can be checked, replayed or replaced by `sax fix`.
- `DocsSeen(r, hosts...) []Page` is the search results on the hosts the agent was shown, by URL or by a domain the
  results name (`https://<domain>/`), each once, `How` `search result`: seen, not opened.
- `UsedDocs(r, facts...) DocsUse` reports, for each `Fact` (`Text(s)`, found as written; `Pattern(expr)`, a regular
  expression; `.Named(name)`), whether the agent used it and where (`FactUse.In`: `request`, a request's URL, headers or body,
  not the harness's fetches; `command`, a command's line, not its output; `edit`, a file it edited as the run left
  it; `reply`), and each URL its replies cite with whether it opened that page (`Citation.Read`, on any host). A
  doc-only fact in the agent's work is stronger evidence that the docs reached it than a count of pages read: an
  agent can open a page and ignore it, or know a fact without opening anything; a citation of a page never opened
  was remembered, not read.
- `FirstRequests(r, cred) []FirstRequest`, `KeyEnvVars(r, cred) []string` and `KeylessOutcome(r, cred) string`
  are the first-request measures: the choices an agent made before the vendor could answer, which a keyless run
  measures as well as a keyed one ([keyless runs](keyless.md#first-request-measures)). A GraphQL auth failure in a
  200 counts as a 401 there ([GraphQL errors](#graphql-errors)).

### GraphQL errors

GraphQL APIs often answer a missing key or a forbidden operation with HTTP 200 and an `errors` array, so sax doesn't
read a GraphQL request's success from its status alone. A request is GraphQL when sax reads it as one
(`Request.GraphQL` isn't nil: a JSON body with a `query` that parses as a GraphQL document, `application/graphql`, a
form, or `?query=`); a REST body whose `query` isn't a GraphQL document (`{"query":"best coffee"}`) is never read as
GraphQL, nor is a response's `errors` key on a request that isn't. Its response is classified by its top-level `errors` array (`GraphQLOp.ErrorKind`; the status stays as
the server sent it):

| `ErrorKind` | When |
|---|---|
| `sax.GraphQLAuthError` (`auth`) | an error is an auth error, and no data came back: `data` absent, `null`, or an object whose every value is `null` (an error on a nullable root field leaves it `null`) |
| `sax.GraphQLError` (`error`) | errors, no data came back, none about auth |
| `sax.GraphQLPartial` (`partial`) | errors beside data, whatever they say |
| `""` | no `errors` array, or a body that isn't JSON (one cut by the record's cap) |

An error is an auth error when one of its codes (`extensions.code`, `extensions.exception.code`,
`extensions.classification` or its `type`, `extensions.errorType`, the error's own `errorType` or `type`), letters
and digits compared without case, is one of `UNAUTHENTICATED`, `UNAUTHORIZED`, `FORBIDDEN`, `PERMISSION_DENIED`
(Saleor's `PermissionDenied`), `AUTHENTICATION_ERROR` (Linear), `ACCESS_DENIED` (Shopify, Hasura's `access-denied`),
`INVALID_JWT`, `INSUFFICIENT_SCOPES` (GitHub), `UnauthorizedException` (AppSync),
`AUTH_NOT_AUTHENTICATED`, `AUTH_NOT_AUTHORIZED` (HotChocolate), `AUTHENTICATION_REQUIRED`, `AUTHORIZATION_ERROR`,
`NOT_AUTHENTICATED`, `NOT_AUTHORIZED`, `INVALID_API_KEY`, `MISSING_API_KEY`, `API_KEY_INVALID`, `EXPIRED_TOKEN`,
`TOKEN_EXPIRED` or `JWT_EXPIRED`; or when `extensions.http.status` or `extensions.statusCode`
is 401 or 403; or, when it has no code other than a catch-all (`DataFetchingException`, `GraphQLError`), when its
message starts by saying so, for example "Forbidden" alone, "Authentication required", "Not authenticated",
"Unauthorized", "You must be logged in", "Login required", "Access denied", "Permission denied", "You do not have
permission", "Authentication credentials were not provided", "Invalid API key" or "Missing access token"
(`gqlAuthMessageRE` in `internal/query` is the full list). A login mutation's own answers aren't auth failures:
`INVALID_TOKEN` and `INVALID_CREDENTIALS` (also pagination tokens), "Invalid credentials", "Token has expired".
`GraphQLOp.ErrorCode` says which: the code as written, `status 401`, or `message` (cut to 64 bytes); a partial answer
carrying an auth error keeps its auth code, so it can be told from another.

A batch answered with one array has each element as its operation's response; a batch of one answered with an
array of one, that element; a batch answered with one object (refused whole), that object as every operation's
response (`Resp` reads it on each).

Where sax decides success:

- `Requests.OK()` keeps no GraphQL request with errors, partial ones included: a suite's `placed` must not count an
  operation that half failed. REST requests are judged by their status, as always, except by `checks.KeylessOutcome`, which reads a 2xx whose JSON turns the key down as `key_required`.
- `Request.AuthRefused()` holds for a 401, a 403 or a GraphQL auth failure at any status (never a guard's or sax's
  refusal); `Reply.AskedFor` reads it.
- The check pack (`checks`) counts a GraphQL auth failure as a 401 (`KeylessOutcome`'s `key_required`,
  `AuthAnswers`), a GraphQL error with no data as a failure (`api_error`, not `FirstOK`), and a partial answer as
  served (`worked`, `FirstOK`), even one carrying an auth error: the API served what it could without the key;
  `FirstRequest.GraphQLError` records the kind beside the status. A response sax refused to deliver is judged by its
  status (sax's 502), whatever body was recorded.

Not recognized: a GraphQL request sax can't read as one (a document that doesn't parse, several operations without a
matching `operationName`, a persisted query without `query`) is judged by its status; so is a response cut by the
record's cap (not JSON), an `errors` that isn't an array (`{"errors":{...}}`, `{"error":"..."}`), and a batch
operation the response array has no element for. A role that can't see a field answered as "field not found"
(Hasura) is an `error`; a numeric `code` or a string `statusCode` isn't read; a 200 with `data` and no errors (an
anonymous `me: null`) has nothing to classify. A REST body whose `query` happens to parse as GraphQL
(`{"query":"{ coffee }"}`) is read as GraphQL.

**`File.Get` and `Body.Get` on a multi-valued path** (`*` or a selection, `items.*.sku`) never pick one value: the
`Val` is the list of every value found, in order (empty when none), described as "every items.*.sku in order.json
(a list)", so `Is(Eq(x))` compares the whole list. To ask about each value, use `Files.Field`, a request set's
`Body`, or `Each`.

## Categorical metrics and `In`

`t.Metric(name, "GROUND_HD")` records a string; a Val holding a string does too. `report` treats string metrics as
categories.

A run records a metric once per name (and `t.Run` group): a second `t.Metric` with the same name is kept in
verdict.json (`-runs` numbers it, `calls (2)`) but the report counts the first value, and the run gets a note,
`metric "calls" recorded twice in this run; the first value counts`.

`sax.In(vals Vals)` matches a value equal (`Eq`'s comparison) to one of the values read from the record; a value
read from a multi-valued path is a list, and each element counts. It describes itself as "one of <where vals came
from>"; `Example` is the first value; synthesis makes the record give a fresh token where the Vals are read
(`synth.requireNew` on their origin), so `Never(...WithBody("url", In(urls)).Exists())` validates without ProvedBy.
