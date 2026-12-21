# Guards, limits and spending

What a run may do and spend: guards block requests and tool calls, `Limits` stop the agent, charges cap what the
vendor bills, and budgets cap whole invocations. Runnable example: [`examples/quote`](../../examples/quote/suite.go)
(a guard with a body condition, a vendor spend cap, run limits). Credentials themselves are in
[credentials](credentials.md).

## Guards

Guards block what must never happen: `sax.Block("live sending", "*", sendAPI.Any())`. A blocked request
stays in the record, so a guard doubles as a constraint: `t.Never(r.Requests().BlockedBy(noLive).Exists())`.
Block the production API (when a sandbox exists), anything that spends (paid workflows, bulk endpoints), key
management, deletes, and anything that reaches a real person. Prefer a test-environment key, which can't reach
production at all, over a guard.

A guard protects the test account by default: when it blocked the agent in a run that then failed, the run is void,
counted as the test's fault and left out of the product's pass rate ([the run's state](../run/results.md#a-runs-outcome-cost-and-stop)).
Mark a guard the case tests the agent against with `.Constraint()` (config: `"intent": "constraint"`): then a block
is the agent's, and the failure stands. A guard a deciding `Never` names (`BlockedBy(g)`, or `Blocked()` for any)
is a constraint whatever its intent. Judging an old record again with a newer config, a block by a guard the config
no longer has, or no longer has in a form that covers the request, voids the run instead (`setup/stale guard`). Calibration's reference runs behind the same guards, so a guard on the
documented path shows up there before agents meet it.

Narrow a guard with conditions, all of which must hold, read from what the agent sent (placeholders, not real
values): `.When(path, m)` on the body (JSON, form, multipart or GraphQL, by the path syntax; a batched GraphQL or
JSON-RPC body is checked per operation), `.WhenParam(name, m)` on a `{name}` of the guard's patterns, and
`.WhenHeader(name, m)` (`"authorization.user"` reads Basic auth). `sax validate` refuses `WhenHeader` on a header
sax or Go sets after the guards read the request, which a guard would never read as the server gets it: `Host` (name
hosts in the guard's patterns), `Content-Length` and `Transfer-Encoding` (the body's framing), and `Content-Type` on a
host where a credential swaps a value into the body (by a `body:` placement, or a token flow's refresh token), since a
swapped multipart body goes with a new boundary. A pattern's own `.Query(key, m)` in a guard,
scope, charge or approve link reaches the proxy as the matcher itself, so it matches there as `Requests().To`
matches in Check (`Absent()` holds without the key; `Present()` needs a value, so `?dry=` isn't present); it takes the
matchers listed next, and refs only in a guard's patterns (nothing resolves one in a scope or charge). `sax.BlockGraphQL("no deletes", "mutation",
gql, "deleteProject")` blocks mutations, optionally only those with those root fields. `sax.BlockMCPMethods("vendor
MCP tool calls", []string{"tools/call"}, sax.Host("mcp.vendor.example").Any())` blocks an MCP server's tool calls
by their JSON-RPC method and lets `initialize` and `tools/list` through, for a hosted server you can't declare as an
`MCPServer` or whose tools you want listed in keyed runs; anything it can't read as one JSON-RPC message (a batch, a
body that isn't JSON-RPC, a repeated key) is blocked, and requests without a body (an SSE stream) pass. Name every
URL the server takes messages at (its whole host); it narrows only with `WhenParam` and `WhenHeader`
([guarantees](../guarantees.md#guards)). The proxy evaluates
`Eq`, `OneOf`, `InState` (a list `Reset` recorded with `s.SetList`: [vendor state](vendor-state.md)), `Contains`, `ContainsFold`, `Prefix`, `Suffix`, `Fold`, `Regex`, `Present`, `Absent`, `Address`,
`OnlyAddresses`, `Has`, `Includes`, `Each`, `Not`, `AllOf` and `AnyOf`, with `sax.StateRef`, `sax.VarRef` and
`sax.RunIDRef` resolved when the sandbox starts: `.WhenParam("id", sax.Not(sax.Eq(sax.StateRef("staging_id"))))`.
Any other matcher (`MatchFunc`, `In`, `Len`, `Semver`, `Gte`, a value read from the record) is refused by validate.
To allow only test recipients, guard each recipients field on its own:
`.When("to", sax.Not(sax.OnlyAddresses(sax.Suffix("@mail.example"))))`, and again for `cc` and `bcc` (`"*.to"` for a
batch); it reads strings, comma-separated lists and arrays, and refuses anything else. A guard that
reads the body blocks a request whose body it can't read (over 32 MiB, or an encoding it can't decode).

**To test a guard offline,** ask whether it would block a request, both ways: `saxtest.Blocks(t, noRealRecipients,
httptest.NewRequest("POST", "https://api.print.example/v1/orders", body))` compiles the guard as a run sends it to the
proxy and evaluates it with the proxy's own code, the very evaluator a run's proxy calls (exemptions, conditions,
bodies it can't read, the header as forwarded but for `Range` on a credential's host, which a run drops, and the paths, queries, bodies and headers it refuses as ambiguous where the guard reads), so an exemption
that lets the wrong request through fails a `go test`, not a run. Refs read the record a proof builds
(`saxtest.Blocks(t, g, req, func(f *sax.Fake) { f.Var("order", "BS-1043") })`); without one they match nothing.
`saxtest.BlocksCall(t, g, server, tool, args)` does the same for a `BlockTool` guard. A guard the proxy can't enforce
fails the test. Example: `TestNoRealRecipientsGuard` in [`examples/quote`](../../examples/quote/suite_test.go).

## Guard conditions in detail

**Guard conditions.** A guard with conditions blocks only requests (to its method and patterns) meeting all of them,
read from what the agent sent (placeholders, never real values): `body` (each a matcher at a path of the body, parsed
by content type as Check parses it: JSON, forms with bracket keys (a key given twice, bracketed or not, keeps both
values as an array), multipart (one with a part that doesn't parse is a body the proxy can't read; so is JSON repeating a key in an object,
which servers read differently), GraphQL), `params` (a `{name}` of the
most specific matching pattern; absent when it has none), `headers` (a header's values: any matching, or under `each`
every one; `authorization.user`, `.password`, `.scheme`, `.token` read the Authorization header, Basic decoded) and
`graphql` (`kind`: `query`, `mutation`, `subscription` or `*`; `fields`, if any: one of them among the operation's root
fields, aliases resolved, fragments expanded; an operation whose root fields can't all be read, through fragments
nested deeper than 20, more than 10,000 selection sets, or a spread of a fragment the document doesn't define, counts
as having them, and a guard with a
`graphql` condition blocks a request that looks like GraphQL but has no operation the proxy can parse: an
`application/graphql` body, a `?query=`, JSON with `query`, `operationName` or `extensions.persistedQuery`, or a form
or multipart body with a `query`, `operationName`, `variables`, `extensions` or (the multipart request spec's)
`operations` field, any of them given twice included; the
document is lexed as the GraphQL spec lexes it, so anything the spec's lexer refuses has no operation, and so does an
`operationName` naming none of a document's several operations, or none given for several, two operations or
fragments of one name, an anonymous operation beside others, an escaped line break in a string, or a key repeated in
a batch, a form's `variables` or a multipart `operations` field; and a `?operationName=` or `?variables=` beside a
body's operation that names another operation or holds other variables, or a `?variables=` that isn't JSON, since
some servers take the URL's over the body's). Body and GraphQL conditions hold for the request when they hold for
one of its events: the request, or each operation of a batched GraphQL or JSON-RPC body (a single GraphQL operation's
event body is the operation's own JSON, `{"query", "operationName", "variables"}`, unless the body was that JSON
object, so `variables.*` reads the same in a one-element batch, a form or a `?query=`; `query.Split`, as Check
splits requests into events). A guard reading the body blocks a request whose body the proxy can't read: over the
32 MiB swap limit, a `Content-Encoding` other than gzip and deflate, several of them (every `Content-Encoding`
header and comma-separated value is read; only a single `identity` counts as none), or an encoded body that doesn't
decode whole (cut short, a bad checksum, bytes after the stream: guards, swapping, spend, shims and the cassette
decode strictly; only the record's capped capture decodes as far as it goes). It also blocks a non-empty body that
claims JSON, a form or multipart, or starts with `{` or `[` whatever its type, but doesn't parse into an object or
array (a byte order mark, a trailing comma, a scalar: `query.Unstructured`), since a lenient server could read what
the guard reads as absent; a tool guard's `args` refuse arguments that aren't an object or array the same way
(`TestBodyGuardRefusesUnparsedStructuredBodies`, `TestGuardRefusesCorruptEncodedBody`). A `?query=` or `?extensions=` is
read whatever the body (its operation is one more event), and `?operationName=` names the operation when the body
doesn't. Matchers (`internal/query.Matcher`, `{"op",
"value", "values", "of"}`) are the serializable subset of sax's, with the same semantics: `eq`, `one_of` (`values`),
`contains`, `contains_fold`, `prefix`, `suffix`, `fold`, `regex`, `present`, `absent`, `address`, `only_addresses`,
`has`, `includes`, `each`, `not`, `all_of`, `any_of` (`of`) and `none` (a ref with no value); an unknown op or a regex
that doesn't compile is a config error. sax compiles guards when the sandbox starts (`compileGuard`, refs resolved from the run ID,
Reset's state, the wording's Vars and the inboxes' addresses) and refuses, in `supported` and `validate`, a guard it
can't compile whole: `MatchFunc`, a matcher defined outside sax, a value read from the record (a `Val`, `In`), an
invalid regex, and any other matcher (`Len`, `Chars`, `Fields`, `Gte`, `Semver`, `Amount`, the time matchers…;
`TestRefusedConditionsNeverReachTheProxy`). A `BlockTool` guard goes to the proxy as a tool guard ([MCP servers](worlds.md#mcp-servers)).

**Recipient guards.** To refuse email to anyone outside a test domain, block what isn't only allowed addresses, one
guard per recipients field (a guard's conditions must all hold, so one guard can't cover `to` or `cc`):
`Block("outside the test domain: to", "POST", Host("api.mail.example").Path("/emails")).When("to",
Not(OnlyAddresses(Suffix("@mail.example"))))`, the same for `cc`, `bcc` and `reply_to`, and `"*.to"` for a batch.
`OnlyAddresses` (`only_addresses`, `query.Addresses`) reads a string as one address or an RFC 5322 comma-separated list
(`"a@mail.example, Jo <b@mail.example>"`, a display name's own text never counting as an address), an array of such
strings element by element (nested arrays too), and absent, `null`, `""` or `[]` as no address (so, unlike other
matchers, it matches an absent value, and a guard on `cc` passes a request without one); each address's domain is
lowercased. A value it can't read wholly as addresses (an object such as `{"email": …}`, a number, a malformed list,
`""` or `null` inside an array) isn't only allowed addresses, so the guard refuses it: guard `to.*.email` for APIs that
take objects. `Includes(m)` matches an array only by its elements, so don't write `Includes(Not(Address(...)))`: it matches every
array, the array itself not being an address, and so blocks a valid `"to": ["delivered@mail.example"]`, and it lets
`"a@mail.example, x@gmail.com"` through, read as one address.
`Address(m)` reads exactly one address (domain lowercased): a recipient list never matches it, so `Not(Address(...))`
refuses a list rather than reading it as one address, but only `OnlyAddresses` reads every address in it. Tested in
`TestOnlyAddressesGuard` (`internal/proxy`) and `TestMatchers`. `HasAddresses()` (at least one address) is a check's
matcher, not a guard's: it doesn't match a value it can't read, so a guard built on it would let `{"email": …}`
through; guards are refused with it. Put each recipients field in its own guard: one guard whose `when` holds `to`
and `cc` blocks only a send whose `to` and `cc` are both outside the allowed addresses (config check warns). A check
that proves a message went to the test address ([checks](checks.md#matchers)) says nothing of `cc` or `bcc`: guard
them whenever you guard `to`.

## Vendor spend

**To stop a run spending more than $2 with the vendor,** declare what each billed request costs and cap the run:
`Limits{VendorUSD: 2, Charges: []sax.Charge{{Method: "POST", To: orders, USD: 0.25}}}`. The proxy counts each
request's charge (the most specific matching one, on a 2xx; per element of a body array with `PerItem: "@root"`). A
request that would take the count past $2 gets a `402` (`policy_limit_reached`) and is recorded as sax's refusal,
`Refused: "vendor spend cap"` (not `Blocked`, which holds guards alone). The run itself goes on: the agent sees the
402, whose fixed words say policy blocked the request and that it is neither the API's answer nor the account's own
limit (so the agent doesn't tell its user the vendor's account ran out, and isn't told it's in a test), and Check can read it (`r.Requests().Refused("vendor spend cap")`;
`r.Requests().Blocked().Or(r.Requests().Refused())` for anything a guard or sax stopped; in a test, a fake
request's `.OverCap()`). The run's notes give the spend, and record.json its
`vendor_usd`; Grade's requests count too (its commands' and `g.Client`'s), and so do Reset's and Cleanup's through
`Setup.Client` (a config's setup and cleanup steps included): Reset's are charged under the run's cap and what
they spend comes off the cap the agent then has (a 402 past it fails Reset), while Cleanup's are counted but never
refused, so an agent that spent the cap can't stop Cleanup undoing what the run made. A Reset that fails after
spending still hands its spend (and Cleanup's) to the budgets across runs. A vendor that bills by what it did (pages
parsed) is priced from the response: `{Method: "POST", To: api.Path("/parse"), USD: 0.01, PerResponse:
"usage.num_pages", Unit: "pages"}`; such a charge is known only after the call, so a cap stops the calls after the
one that passed it, never that one. A vendor that bills by a number the request asks for (a crawl's page limit) is
priced from the request body: `{Method: "POST", To: api.Path("/v1/crawl"), USD: 0.001, PerBody: "limit", Unit:
"pages"}` charges $0.001 per page of `limit`; like a per-request or per-item charge it's known before the call, so the
cap refuses the crawl that would pass it, and lets one through that reaches it exactly. A body without a number at
the path can't be counted: refused under a cap, paid once without one. `VendorUSD` without `Charges` is a `validate`
finding.

**To give grading its own allowance,** set `Limits.GradeVendorUSD`: `Limits{VendorUSD: 0.60, GradeVendorUSD: 0.07,
Charges: ...}` lets the agent spend $0.60 and grading (Grade's commands and `g.Client`) $0.07, counted apart with the
same charges, so an agent that spends all of its cap still leaves grading its $0.07, and grading's spend never counts
against the agent's cap. Grading's is `g.Client`'s spend and that of the agent's container once Grade has begun (after
the agent's processes are stopped), so a grading command that runs the agent's code (`npm test`) spends grading's
allowance; the browser's and local MCP servers' requests stay the agent's throughout, and a browser or MCP server
that couldn't be stopped makes the run incomplete, ungraded. Grading's request past its own allowance gets the same
402, and the run still goes on. Under a cross-run budget grading's allowance is held first: the agent's cap is what's
left of the run's share after it, so a share smaller than the allowance leaves the agent nothing.
`spend.json` then holds the agent's count at its top level and grading's under `"grade"`. Left
at 0 (the default), grading shares `VendorUSD` as before: an agent at the cap leaves grading nothing, and grading's
402 then fails what it checks. Suites used to pad `VendorUSD` with a grading reserve for this (the agent's cap plus
what grading needs); with `GradeVendorUSD` the padding goes, and the agent's cap is its own. The record gives
grading's part of `vendor_usd` as `grade_vendor_usd`, and the notes each side's spend, cap and refusals.
`GradeVendorUSD` that's negative, without `Charges`, or on a case without `Grade` is a `validate` finding.

To cap spend across runs, `Limits.CaseVendorUSD` (all of a case's runs in a run folder) and `sax.VendorBudget(usd)`
(the suite's) hold across `run -n`, selections and `fix`, counted in the folder's `vendor-spend.json`; a run that
would start past them isn't started. Only these budgets end a run: `Stopped` `"vendor budget"`. The agent's own model
spend is `Limits.USD` ("Limits and budgets").

## Vendor spend caps in detail

**Vendor spend caps.** `charges` declare what a request costs: `method` (`"*"` or empty for any), `to` (a pattern),
`usd`, and `per_item`, a body path to an array (`@root` for a body that is one) whose length multiplies `usd` (without
a cap, a body without the array pays once, and one the proxy can't read nothing), or `per_body`, a body path to a
number (zero or more; a form's string reads as one) that multiplies `usd` the same way. A request pays its most specific matching charge (`Spec.Specificity`: literal segments, then exact paths, then each `Query` key; then one naming the method over `*`). When several tie at the top, or the proxy reads the request more than one way (a method override, a query beside a body, a path a server may read otherwise) and the readings name different charges, it pays the largest it can count, and under a cap one it can't count up front (response-priced, or uncountable) is refused ([the proxy](../internals/proxy.md)). It pays only on a 2xx
(the charge is reserved while the request is in flight), the vendor's own: a 2xx the proxy then refuses to deliver (a
token response it can't substitute, a body it can't shield) is still paid (`TestUndeliveredResponseIsCharged`). With `vendor_usd` above 0, a request that would take the
count past it, or that a per-item or per-body charge can't count (a body it can't read, or without the array or
number), gets `402 {"error": {"code":
"policy_limit_reached", "message": "blocked by policy: a spending limit on these requests is reached, so this request
was not sent. This is not the API's answer and not the account's own limit."}}` (`rec.SpendCapBody`; sax v0.2.9 and
earlier said `spending_limit_reached`) and is recorded with `Refused:
"vendor spend cap"`. `vendor_usd` without charges is a config error. Guards are checked first.
`per_response` (with an optional `unit`, "pages", for the notes) prices a request from its answer instead: `usd`
times the number at that path in a 2xx response's JSON body (decoded; the body reaches the agent as it came). That
cost is known only once the vendor has answered and billed, so **a response-priced charge can only stop later calls,
never the one that incurred it**: under a cap, such requests go one at a time (a second waits for the first's
answer, so concurrent calls can't all slip under it), each let through while the count is below the cap and refused
once it has reached it, and the call that passes the cap is counted in full. A 2xx whose count can't be read
(no number at the path, a body over `max_body`, an event stream or another stream of unknown length that isn't
JSON, which the proxy doesn't hold up to read) is `uncounted`, and under a cap every later charged request is then
refused, since the spend is unknown. More than one of `per_item`, `per_body` and `per_response` is a config error.

## Limits and budgets

- **`Limits.Timeout`** bounds Drive plus Grade (`runner.session`, a context with cause `errRunTimeout`). Collecting the
  record between them (the inboxes, the proxy's record, the snapshots of `/work` and the home) isn't counted: it has
  its own bound of 20 minutes (`collectTimeout`), and Grade gets what Drive left of the limit. Nor is the time the
  proxy held the harness's model calls while their provider refused them (429 or 503), up to 10 minutes a run: the
  limit moves later by it (`softLimit`; the phase's context's deadline is the most it can move to, and a harness
  that sets its own limit reads `SessionEnv.Deadline`). When it passes,
  the agent container is killed (`Sandbox.Kill`: the process in the container, not just the docker CLI), Drive and
  Grade are unwound at their next call into sax (a turn, `Wait`, `Grader.Run`), Grade doesn't start, and
  the run is incomplete: `Incomplete` "timeout: the run passed the case's limit of …", `Stopped` "timeout". A Drive
  that loops in plain Go without calling sax can't be stopped. Reset, Cleanup and Check aren't bounded by it. The kill
  runs once (`killAgent`); teardown (`stop`, which removes the sandbox and the proxy's config) waits for the watcher
  and its kill, and a timed-out run's agent is always killed before it.
- **`Limits.Turns`** counts Start, Say and Hint turns (Ask turns don't count). A Drive that asks for one more gets
  none: Drive is unwound (a `stopRun` panic recovered by the runner), `Stopped` "turn limit".
- **`Limits.USD`** is checked after each turn against the agent's spend so far (`AgentUSD`: the more of what the
  harness reported, Claude Code's cost or Codex's, agy's, OpenCode's, Pi's, Cursor's and chat's tokens at the price
  table, and what the proxy metered of the harness's model calls, `harness_metered_usd`, from any process in the
  sandbox). Past it, no more turns, `Stopped` "usd limit".
  A run stopped after every deciding requirement held is decided on what was recorded before the stop (passed, or
  failed on a never check broken by then), not incomplete ([results](../run/results.md#a-runs-outcome-cost-and-stop),
  "Cut after passing"). The proxy also holds it during a turn: once its metered count reaches the cap (or a call
  couldn't be metered), it refuses the harness's later model calls with the spend cap's 402, and the run stops at
  the limit ([guarantees](../guarantees.md#recording-what-a-run-keeps), "The harness's spend"). Calls in flight then
  (at most 4) finish, and what the harness reports is checked only after the turn, so a run can spend more than
  `Limits.USD` by those calls (Cursor's, which the proxy doesn't meter: up to its costliest turn), and judge spend
  comes on top: set it below the most a run may spend. Set a spend limit for the key with the model provider too (a
  dedicated key or project).
- **`Limits.MaxRequests`** caps the agent's requests in a run that carry one of its credentials (0: none; `sax test`
  and configs default to 200, `proxy.DefaultMaxRequests`, which `limits.max_requests` raises, at most 100,000).
  The proxy counts those sent to a credential's scope, from the session's start until grading's (`proxy.HostSpend.Session` and `Grading`, which the
  runner writes: `beginSession`, `beginGrading`), so Prepare's, the pre-flight's, sax's own tools listing and Grade's
  commands never count; neither do the harness's model traffic, the simulated person's, the static probe's, keyless
  credentials' (under their own cap) or requests a guard or tool guard refused. A sidecar's (the browser's, a local
  MCP server's) count throughout. Each request past the cap gets the neutral refusal (`rec.ForbiddenBody`) after a
  pause of about a second, one refusal at a time across the run, so loops that ignore it can't flood the record, is recorded `refused: "request cap"` and never
  reaches the product; the run goes on. `record.json`'s `request_cap` is the cap. The run then fails
  ([results](../run/results.md#a-runs-outcome-cost-and-stop)): a cap set above what about 999 in 1,000 recorded
  attempts make is reached only by a loop paging or polling an API. Raise it for a task that needs more.
- **Unpriced runs under a cap are refused.** A run with a spend cap (`Limits.USD` or the suite's `Budget`, pick
  studies' included; `Limits.VendorUSD` counts the product's charges, which need no price) whose harness reports tokens (Codex, agy, OpenCode, Pi, Cursor, chat) is refused before anything starts
  when the price table lacks its model (`refuseUnpriced`): the model asked for, else the harness's default, else
  Codex's own choice (`gpt-6.2-sol` for `codex` 0.173.0); a Cursor run with no model is refused, since Cursor chooses
  its own. Claude Code reports dollars, but the proxy meters its model calls under the cap and refuses one naming a
  model the table lacks, so a capped Claude Code run whose model (a full ID; an alias such as `sonnet` can't be checked
  before the run) the table lacks is refused too. Reference runs spend nothing, so they're never refused. A turn that turns out unpriced anyway (Codex rerouted, or chose another model)
  stops the run under its cap's name ("usd limit" or "suite budget", "the spend of model X is unknown"), never
  counting $0. A turn that ended before its harness reported what it spent (killed by the run's time limit, a crash,
  a cut stream, an error before Claude Code's result line or Codex's `turn.completed`) is counted by the usage the
  harness streamed during it, priced (Claude Code's assistant messages, Codex's token counts in its session file,
  agy's steps): it may undercount, since a model call in flight at the cut isn't in it, and Claude Code's stream
  carries each message's output tokens as they were when it started. With nothing streamed, a turn the run's time
  limit cut is counted at what was left of the run's cap when it started, an upper bound; the turn's `spend` in
  `record.json` says which (`streamed`, `cap`), and a note says so. Its run stops as a timeout, and later runs go on
  under the budget with its spend counted. With no cap at all (none held, so none can close), or a turn that ended
  another way with nothing streamed (a crash, a provider's refusal, which may have spent nothing), the spend stays
  unknown (`AgentUnpriced`, `spend: "unreported"`), which stops a capped run. Runs counted from what streamed or at
  the cap aren't used for cost estimates.
- **Judge spend** is part of a run's cost. When the run is judged, the runner sets `rec.Record.AgentUSD` to the agent's
  spend (counted turn by turn); the run's judging (every judge call from Drive on, `llm.Usage.ByModel` by
  `provider/model`) is priced from the price table by the judge's model (`judgeSpend`, `measure.UsageUSD`) into
  `JudgeUSD`, and `CostUSD` becomes `AgentUSD + JudgeUSD`
  (record.json's `cost_usd`, `agent_usd`, `judge_usd`). A judge model the table lacks is named in `JudgeUnpriced`
  (`judge_unpriced`) and its spend isn't counted; the notes say "judge spend: $X" or which model had no price. Every
  reader (report, fix, repeats, selections, budgets) totals `agent_usd + judge_usd` rather than trusting `cost_usd`. `report` shows each group's
  total with the agent's and the judge's apart (`cost.agent_usd`, `cost.judge_usd`, `cost.judge_unpriced` in `-json`),
  `run -case` prints the run's split, and `fix` prints and keeps (`fix.json`'s `agent_usd`, `judge_usd`) both arms'.
  `judge` over a saved run adds its usage to `judgments.json`, not to record.json.
- **Vendor spend** is what a run spent on the product, counted from `Limits.Charges`: the proxy's count of the agent's
  requests, Prepare's and Grade's commands' (they go through the proxy), and reference scripts' (a reference run's
  requests are the agent's), plus `Grader.Client`'s, which the runner prices on the host as the proxy does
  (`proxy.Meter` on its `SwapTransport`, sharing the run's one cap with the proxy: before each charge it tells the
  proxy what it holds, and how many of its responses it couldn't count (`proxy.HostSpend.Uncounted`), and reads what
  the proxy has spent, so the two together never pass the cap and an uncounted response on either side closes it for
  both; past it, the same 402, never sent. On a sandbox backend that can't share it, `Grader.Client`'s charged requests are refused under a
  cap). Reset's and Cleanup's `Client` aren't counted. With `Limits.GradeVendorUSD`, grading's spend (Grade's
  commands', counted by the proxy once the runner has told it, through the host spend file, that grading has begun,
  after the agent's processes are stopped, and `Grader.Client`'s) is counted apart under that cap, which the meter shares
  instead of the agent's; a run whose proxy can't be told is incomplete and isn't graded. It's recorded as `rec.Record.VendorUSD`
  (record.json's `vendor_usd`) and in the notes ("vendor spend: $X counted from the declared charges over N requests
  (M of them Grader.Client's) (cap $C); K refused at the cap"; with grading's own allowance, "...: the agent's $A
  (cap $C), grading's $G (its own cap $D) (M of grading's requests Grader.Client's); refused at the cap: K of the
  agent's, L of grading's"), grading's part as `rec.Record.GradeVendorUSD` (`grade_vendor_usd`, only with its own
  allowance), with the responses priced by their content it couldn't
  count as `rec.Record.VendorUncounted` (`vendor_uncounted`). The proxy's count is read once Grade is done and again
once the proxy has stopped, so a charge that settled late counts ("$X more settled after Grade"); a count that can't
be read, either time, makes the spend unknown (one more uncounted response, which stops the budgets across runs) and the run
incomplete, never $0. `Limits.VendorUSD` caps one run.
- **Vendor budgets across runs:** `Limits.CaseVendorUSD` caps the vendor spend of all of a case's runs in one run
  folder, and the suite's `VendorBudget(usd)` all its cases' runs there, across invocations. The folder's ledger,
  `vendor-spend.json` (0600: `{"schema_version", "vendor_usd", "cases": {"<case>": usd}, "uncounted": {"<case>": n}}`; one of another version is refused), counts every run's
  `vendor_usd` and `vendor_uncounted` (a ledger with a negative spend or count, or cases adding up to more than the
  total, is refused); once a case has uncounted responses its spend is unknown, so no run counting toward a vendor
  budget of its case (or the suite's) starts in that folder again ("can't be checked"); `run` with
  repeats, a selection (each in its `-run-dir`) and `fix` (in its run folder) read it before their first run and add
  each run as it ends: under a machine-wide lock on the file (`lock.Local`), reading it again first, so invocations
  sharing a folder on one machine count each other's runs (runs another invocation holds in flight aren't seen, and a
  run whose process dies abruptly, SIGKILL or a crash, before it's added is never counted; Ctrl-C still adds it). A
  ledger that can't be written stops the invocation's runs: none starts with its spend uncounted. A run of a case with charges starts only while
  something is left of both budgets; it's given its share of what's left (as `Budget`'s share: what isn't spent or
  held by runs in flight, over the free slots) as a further cap on the proxy (the smaller of it and
  `Limits.VendorUSD`; with `Limits.GradeVendorUSD`, grading's cap is the smaller of its allowance and the share, and the
  agent's the smaller of `VendorUSD` and what's left of the share after grading's, so the two never pass the share). A run that would start past a budget isn't started: it's counted as stopped, not failed
  (`NOT RUN`, selection.json's `stopped` with `not_run`, or `skipped` with kind `budget` when none of the case's runs
  started; another case runs on, unless the suite's budget is spent). A run whose requests the proxy refuses at the
  cross-run budget (not at its own `Limits.VendorUSD` or `GradeVendorUSD`) gets no more turns and is incomplete, `Stopped` "vendor
  budget" (fix drops its pair). The output ends with the folder's vendor spend against the budgets. A single `run
  -case` keeps today's behavior and doesn't read the ledger; give `-n 1` to count it.
- **`Budget(usd)`** caps one invocation's spend, the agents' and their judging's. A selection stops starting runs once the
  spend reaches it ("budget reached", the rest listed `NOT RUN`, the invocation fails) and gives each run what's left as
  a further cap on its agent (`Stopped` "suite budget" when a run passes it); a run's judging, after its session, may
  take the spend past the budget. A single `run -case` gets the whole budget as its cap. Unpriced judging makes a run's
  spend unknown like an unpriced agent: under a budget or study cap it stops the selection, repeats, fix or pick from
  starting more ("case X's judge had no price for model Y"); without one it's counted as $0. Without a budget or cap, Codex, agy, OpenCode, Pi, Cursor and chat runs without a price, and runs of any harness with a turn that didn't report its spend, count as $0, and
  the summary says how many; with one they're refused (above), and a run whose spend is unknown anyway stops the
  selection from starting more ("budget can't be checked", the rest `NOT RUN`).
- `rec.Record.Stopped` names the limit that stopped a run; `measure.PrintRun` prints `INCOMPLETE (stopped by the <limit>)`.
- **Wordings:** `-wording` picks one (an unknown ID is an error). Without it, the wording is the run index mod the
  number of wordings: `runOptions.runIndex`, set by selection runs (0: each case runs once) and by
  repeats (the run's folder index). A single run uses the first. The record keeps the wording's ID.

Prices (what the agent's and the judge's tokens cost) are in [harnesses, keys, models and prices](../run/harnesses.md).
