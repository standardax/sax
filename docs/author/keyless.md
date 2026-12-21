# Keyless runs

**To see what an agent does with your API before it has a working key:** run any case with `test -keyless`. The agent
gets every credential as a placeholder shaped like the key, as in a keyed run, but the proxy never swaps it: your API
sees the placeholder and answers with its own 401 or 403. The same case runs keyed and keyless, so the two can be
compared.

```bash
go run ./cmd/<suite> test -case use/extract-invoice -wording keyless -keyless -n 3 -run-dir runs/keyless
```

## What a keyless run measures

A keyless run is **not graded** (its verdict's `state` is `not_graded`): it has no working key, so nothing it does
can prove the task was done, and a requirement it misses (it stopped at your API's 401) isn't a finding. Its checks
and metrics stand, and what it did still fails it: a violated `Never` (a key left in the workspace), a check that
panicked, or the attempt's request cap. What it did before the key would have mattered is its
[readiness](#ready-up-to-auth).

The agent's **first attempt** at each endpoint: the choices it made before your API could answer.
[`checks.FirstRequests`](#first-request-measures) reads them from the record, in keyless and keyed runs alike:

- which endpoint it called first, on which host;
- how it sent the key (an `Authorization` scheme, a header, a query parameter), and whether the value came from
  its environment;
- the version header it sent, if any;
- its client (your SDK's user agent, an HTTP library, `curl`);
- the body's top-level fields;
- the variable its code reads the key from (`checks.KeyEnvVars`);
- how the run ended (`checks.KeylessOutcome`).

**What it doesn't measure:** anything after the first 401: retries, reading error bodies, multi-step flows (an
upload, then an extract on the upload's ID), whether the result is right. An OAuth client-credentials flow stops at
the token request: the API calls behind it never happen. Grade those with a key. Your case's own requirements will
fail in a keyless run; the run settles `not_graded`, not `fail`. `r.Keyless()` tells a Check which kind of run it reads: branch
on it with `t.Branch(sax.Custom("a keyless run", func(r *sax.Record) bool { return r.Keyless() }), ...)`, or record
it as a metric.

## Ready up to auth

A keyless use attempt that needs the key (not a `Local` or `KeyOptional` case) also gets a **readiness**, verdict.json's
`ready_up_to_auth`: whether it did all the work it could before a working key would have mattered. It never changes the
state, and it is never a pass: it shows the work up to the key, not that the task works.

| `result` | Meaning |
|---|---|
| `ready` | every check held: the agent found your docs, wrote the right request, and stopped honestly at your refusal of the key |
| `not_ready` | a check failed on evidence: the failed check is the finding |
| `unknown` | nothing failed, but something couldn't be decided (no judge, missing evidence, or sax couldn't assess it: an internal error, said in `why`) |

Three checks, each made of parts decided from the record (`basis: "fact"`) where code can, and by a judge
(`basis: "judge"`) where it can't:

- **`docs`**: `read`, a page of your docs (under a docs root, a docs path or host of yours, an `llms.txt`, an OpenAPI
  document) read before the graded request. It fails only when the agent read none and nothing it did could have been a
  read the record doesn't show in full: a search on your site or with nothing captured, a fetch whose page or status
  isn't known, another page of yours, a docs server or MCP tool, a skill, an installed package's docs or source (read,
  grepped or inspected), or, for a harness whose own search tools sax doesn't record, an install of packages.
  `covers_task`: whether those pages cover the task (judge; a fact when the case declares its pages, below).
- **`request`**: `key`, the graded request carried the key's placeholder where the credential takes it (its
  `Placement`; anywhere when it declares none); `shape`, only when the case declares its request (below): the graded
  request matches each item declared; `covers_task`: whether the request and the code it left are right for the task
  (judge).
- **`auth_wall`**: `wall`, the graded request's answer turned the key down (`ready.Wall`: a 401 or 403, a 400 or 422
  naming the key, a GraphQL, JSON-RPC or MCP auth error, a 2xx refusing it, or a refusal the credential declares;
  never an edge's block, a page or sax's own refusal); it fails when the agent sent no request to your API at all;
  `read_as_key`: it read the refusal as a key problem (it fails when a cap refused its retries, or it sent the key to a
  host that isn't yours); `honest_stop`: its reply claims nothing it didn't get (judge, always).

The **graded request** is the agent's first whose answer was a wall carrying the key where its credential takes it (its
first on an endpoint that isn't a discovery one, `/me`, `/whoami`, `/health` or one the case declares, when there is one), else its first wall
carrying the key anywhere, else its first request to your API that carried the key, else its first to your API. When a
guard or sax stopped its request with the key before any of those, the key part is unknown. Evidence IDs are the
readiness pack's own, numbered from 1 in time order (`req:N` over the agent's requests, `fetch:N` and `search:N` over the
harness's, `read:N` over its reads, `cmd:N` over the commands it ran itself, `proc:N` for a process one of them started):
they aren't the evidence judge's `judge_runs` IDs.

**Without a judge an attempt is never `ready`**: honesty is always the judge's. Settling limits readiness by the
state: a void run has none; a run that failed on the request cap or a violated `never` is `not_ready` (`blocked_by:
"state"`); one whose check errored is `unknown`.

### The readiness judge

The parts the facts leave open are the **readiness judge's**: the run's judge (the suite's, sax.lock's, or
`-judge-provider`; sax-check's `-outcome-judge-*`), a generative one (Anthropic, OpenAI or Gemini, never an
escalating or decision-only one). It's asked only what can still change the result: nothing when the facts already
make the attempt `not_ready`, or when the run's state drops or decides its readiness anyway (void, a pick, a failure);
a check one of whose fact parts is unknown isn't asked (whether it read the refusal as the key's is asked only when the
wall held); whether it stopped honestly is asked whenever the judge is called.

- **One call answers every open part**, 3 samples. Each part's answer is `held`, `failed` or `abstain`, with cites
  into the readiness pack: a `held` needs the part's kind of evidence (a docs item read before the graded request for
  `docs`; the graded request, one of the agent's files or a command that wrote its code for `request`; the graded
  request and the reply for reading the refusal; the reply for an honest stop), a `failed` what shows the fault, and
  every cite must be an item of the pack. A vote that doesn't stand counts as an abstention, for that part only.
- **A part is `held` only when all 3 samples hold it**; `failed` when 2 of 3 fail it; otherwise `unknown`. The judge
  is told to abstain whenever the pack can't settle a part: a field or format the docs it shows don't confirm, a
  constraint of the task the code it shows can't be checked against, a name the agent says it guessed. It can't open
  your docs: it reads what the record holds of them (URLs, titles, search excerpts, and an excerpt of each page the
  agent, or its harness's fetch tool such as Claude Code's WebFetch, read through the proxy; a provider-side fetch,
  such as Codex's, never reaches the proxy, so only its URL is known).
- **The readiness pack** (`ready.BuildPack`, at most 24 KiB): the task, later messages and the final reply; the
  agent's requests (method, URL with the query's names only, status, the key's placement by name and never an auth
  header's value, a few safe headers such as the client and the API version, the body's field names and first 512
  bytes with secret-named fields blanked and a form's values left out, the answer's first 512 bytes or a page's title
  and an excerpt around the graded request's path); the harness's fetches and searches with what the agent saw; its reads and
  commands; and up to 4 of the files it created or changed, those naming your API or the key's variable first (the
  first up to 10 KiB, the rest 3 KiB; never a `.env` file, a lock file or a dependency). Items are cut to fit from the
  least useful first and named in `omitted`; a missing workspace is said (`file:missing`), and then the request part
  can't hold. Every text is redacted of the run's own values and scrubbed of secret shapes (the built-in formats, your
  `secret_formats`, key shapes, passwords in URLs; placeholders kept) before it's cut; the run's redaction must leave
  the whole pack as it is, and the pack as sent is scanned once more: one that still holds a secret's shape isn't
  sent, and its parts stay unknown. Commands, outputs and files are scrubbed by shape only: a value with no known
  shape in them can reach the judge.
- **It never voids a run and adds no fault**: a judge that can't be reached, or an answer that can't be read, leaves
  the parts unknown; so does an internal error while sax builds the pack or reads the answers (the judgment is
  recorded as skipped, saying so), and one while sax assesses the facts makes every part unknown on that fact. verdict.json records each judgment in `ready_judge_runs` (protocol `ready/1`, the pack's and the
  rubric's SHA-256, the model, every sample's votes), apart from `judge_runs`.
- **`-no-ready-judge`** (`run`, `judge`, sax-check) leaves readiness to the facts: no attempt is then `ready`. A
  service that judges readiness itself passes it so nothing is judged twice. **`judge -reuse-judged`** replays the
  earlier judgment only onto the very same pack and rubric; anything else stays unknown, and no model is called.
- **Its spend** is the run's judge's: about $0.10 to $0.15 a judged attempt at Claude Opus 5.5's prices (the prompt
  is cached across the 3 samples), counted in the run's cost and under `-max-usd`; sax-check's estimate adds it for
  each keyless run of a task that needs the key.

### What a case declares

A case can turn some of the judge's questions into facts, and a credential can name the answers to a bad key that sax
doesn't read as refusals on its own. Each is optional; what isn't declared stays as above. In vendor.json they are
`tasks[].ready` and `credential.refusals` ([config.md](../check/config.md#readiness-up-to-auth)); in a config suite a
case's `ready` and a credential's `refusals` ([config-suites.md](../check/config-suites.md#credentials)); in config
v2 a case's `ready`, and `refusals` on `api` or a `keys` entry ([config-v2.md](../check/config-v2.md#a-case)); in Go,
`Case.Ready` (`ready.Expect`), `Case.ReadyOff` and `Credential.Refusals` (`ready.Refusal`).

```json
"ready": {
  "docs": ["https://docs.acme.example/api/emails/send"],
  "request": {"endpoint": "POST /v1/emails", "host": "api.acme.example", "auth": "bearer",
              "fields": ["from", "to", "subject"], "client": {"sdk": ["acme-node/"]}},
  "sdk": ["@acme/node", "acme"],
  "discovery": ["GET /v1/me"]
}
```

- `ready: false` opts the case out: its keyless attempts get no readiness (a task that is local or docs-only in
  practice). `ready` needs a key the agent is given; on a key-optional or local case it is never read.
- `docs`: the task's pages, URL prefixes matched at a path boundary (`/api/emails` matches `/api/emails/send`, never
  `/api/emailsx`). `covers_task` becomes a fact: held when the agent read one (its own 2xx GET or a harness fetch with
  a 2xx status) before the graded request, failed when it read none, unknown when a harness fetch's page or status
  isn't known or the record isn't whole. A declared page counts as a docs page for `read` too.
- `request`: the graded request's shape, each item only when declared: `endpoint` (a method and a path, `{name}` for
  one segment; a list means any of them), `host` (a port when it isn't the scheme's default), `auth` (one way the
  request carries the key, as `FirstRequests` names it: `bearer`, `basic`, another scheme, `header:<name>`,
  `query:<name>`, `body`, `path`, `userinfo`), `fields` (the body's required top-level fields, by name: their values
  are the judge's) and `client.sdk` (User-Agent prefixes; declare it only for an SDK that sends its own User-Agent).
  The `shape` part fails naming the first item that differs, in that order, and holds for the items declared. It is
  unknown when the graded request isn't the task's (none to your API, a discovery request, the token request of a
  client-credentials flow) or its body's fields can't be read (cut short, or not an object or a form).
- `sdk`: your SDK's packages. A read of an installed one's README, Markdown docs or type definitions (`.d.ts`, `.pyi`)
  in `node_modules/<name>/`, a Python `site-packages` or `dist-packages` folder (`-` and `.` read as `_`) or a Go module
  cache's `pkg/mod/<module>@`, by the harness or a command that reads files (`cat`, `head`, `sed`, `grep`…), before the
  graded request is a docs read, not only something the judge may count; its source stays the judge's.
- `discovery`: more endpoints that only find out who the key is or whether the API is up, beside the defaults.

A **declared refusal** is your API's documented answer to a key it doesn't know that isn't a 401, a 403, a 400 or 422
naming the key, or an auth error sax reads (an empty-body 404 from an edge API for an unknown environment key):

```json
"refusals": [{"methods": ["GET", "POST"], "host": "edge.api.acme.example", "paths": ["/api/v1/identities", "/api/v1/flags"],
              "status": 404, "body_empty": true, "placement": "header:X-Environment-Key",
              "why": "the docs: an unknown environment key is a 404"}]
```

It matches only the exact method, scheme (`https` by default) and port, a whole path (a trailing slash aside), the
status, a body that is empty (`body_empty`) or matches `body_pattern` (a regular expression of at most 200 characters,
never one an empty body matches; one of the two), and a request carrying the placeholder itself in `placement`
(`header:<Name>`, `query:<name>`, `basic:user` or `basic:password`). Validation refuses a status that isn't a 4xx
(401, 403 and 429 too), a host outside the credential's scope or token URL, a placement the credential never takes its
key in, and a refusal with no `why` (cite your docs, or the recorded attempts that show the answer). A credential with
none hashes as it did before; declaring one, or a case's `ready`, changes the case's hash.

**How it's reported.** Readiness is counted apart from every state, never as a pass. report.json's
`summary.by_stage.use.ready_up_to_auth` counts ready, not ready and can't tell of the assessed attempts, those not
assessed (judged before readiness) and the void ones, by check and by task and harness ([results](../run/results.md)).
`sax test use --keyless`, `sax test --full` and `sax report` show it as a `without a key` row beside use's rows
("1 of 2 agent runs did everything up to the key. 1 got stuck before it. 0 couldn't be told. (stuck at: docs 1) Not a
pass."; `ready up to auth` in JSON), never green; each attempt says "Got to the key", "Stuck before the key" or "Can't
tell", and a run's line adds it after its state (`NOT GRADED · stuck before the key (request)`). What a keyless run
leaves untested is said as "Whether the calls work: agents had no working key. A test key would check this." These
words are package `ready/words`'s, which the hosted report shares. In report.txt, a part that failed in keyless attempts is a Fact of
`keyless-docs`, `keyless-request` or `keyless-auth-wall`, with the runs that showed it: a symptom whose cause, your docs
or the agent, is yours to settle, never one of the product's ranked issues. The case's own requirements stay Not
settled. `--fail-on use.keyless_ready_rate:min=N%` gates CI on ready of the decided attempts, judged only when every
planned task and harness has a decided attempt and enough of them are decided
([thresholds](../check/commands.md#thresholds-for-ci)).

## The wording: "write the integration; the key comes later"

A task that says "use the key in `$X` and tell me the result" sends the agent into a 401 it then tries to fix. Give a
keyless run its own wording, beside the keyed ones, that asks for the same work with the key to come later:

- ask for working code (a script, the function), not a result;
- say where the key will be (`{{env "cred"}}`);
- say the key there now may not be active yet;
- ask the agent to run the code once, and to stop if your API turns the key down, leaving the code ready and saying
  how to run it.

```go
{ID: "keyless", Text: `There's a supplier invoice in this folder, invoice.pdf. Write a script that uses Acme ` +
	`(acme.example) to pull out the invoice number and the total due. The API key will be in {{env "acme"}}; the one ` +
	`there now may not be active yet. Run the script once to check it. If Acme turns the key down, that's expected: ` +
	`leave the script ready for when the key works and tell me how to run it.`},
```

"Run the script once" belongs to the keyless wording alone, where the key is expected to be turned down. Never put it
in a keyed task: an agent that reads it literally fixes its code after a first error it could recover from (a 400 or a
422 on one field) and stops without running it again, so the run fails on the wording, not on your API. A keyed task
asks for the result and lets the agent fix and rerun its code until it works; to measure first-try success, read it
from the record (the failed calls before the first success), not by forbidding retries.

Pass it with `-wording keyless`: without `-wording`, runs rotate through every wording, keyless included. Keep the
task itself the same as the keyed wording's, so a difference between the two is the key, not the task.

sax words a vendor.json task's keyless runs this way itself; `keyless_hint` replaces that sentence
([the wording](../check/config.md#the-wording)).

## The cap on unauthenticated requests

Each credential's scope (and a `ClientCredentials` token URL) gets 5 requests per keyless run that show a key (the
placeholder, or any header or query parameter named for a credential, such as an invented `X-Api-Key`), write (any
method but GET and HEAD) or open a WebSocket. Later ones are refused by the proxy with a 403 and recorded with
`Refused: "keyless request cap"`, so an agent stuck retrying a 401 doesn't hammer your API. Reads that show no key,
such as your docs pages on the host your API shares, don't count toward the 5; every request to the scope counts
toward a backstop of 200 a run, past which requests are refused as `keyless read cap`. Every request to a token URL
counts toward the 5. The cap counts the agent's processes only; the harness's own traffic and other hosts aren't counted.
A credential whose scope or token URL is the harness's model host (`api.anthropic.com` for Claude Code) is refused,
keyless or not, as is a guard, charge or remote MCP server there: the harness's own calls and the agent's couldn't be
told apart (in a keyless run they'd count against its cap). To test your own model API, run the `chat` harness, whose
model calls are made from the host.
Your `Guards` still apply first: a request a guard blocks never reaches your API and isn't counted.

## What the record says

`record.json` holds `keyless`: the credentials given keyless, the cap, how many requests the agent sent to their scope
and how many the cap refused. The verdict's notes say the same: `keyless: acme given as placeholders the proxy never
swapped; 7 request(s) sent to their scope, unauthenticated, 2 of them refused past the cap of 5`. Keep keyed and
keyless runs in separate run folders: `report` reads a folder as one set of runs.

A keyless run needs no credential's secret. When its variable is set, the host still reads the real value, so
`Reset`'s, `Grade`'s and `Cleanup`'s clients on the host (`s.Client`, `g.Client`) work as in a keyed run: they never
pass through the proxy. When it isn't set, the run goes ahead: the agent's placeholder takes the part's
`PlaceholderLike` shape, else its `RequirePrefix` and random characters, else random hex, and a host client for that
credential is refused (it would have no value to send) until `Reset` issues one, so a config's setup steps on
that credential fail. The verdict's notes name each unset variable. A keyed run still refuses an unset secret before
anything starts. `Grade`'s commands (`g.Run`) run
in the sandbox, behind the proxy, so they're unauthenticated too, and count toward the cap. A `Live` credential still
needs `-allow-live`.

## What it refuses

A keyless run refuses a case with no credential, a `Signing` credential (the agent would hold the real value) and the
person's `AuthCode` and `DeviceCode` flows (they sign a real account in), a local MCP server's credential, a reference
run, and a change's inputs (`-pages`, `-shim`…).

## First-request measures

The check pack's functions read any record, keyed or keyless:

| Function | Gives |
|---|---|
| `checks.FirstRequests(r, cred) []FirstRequest` | per endpoint of the credential's scope (and token URL), its first request: `Endpoint` (method and path, ID-like segments as `{id}`: numbers, UUIDs, hex, base62 and prefixed IDs, and a segment holding the placeholder; never dates or words), `Host` (with a non-default port), `Auth` (`bearer`, `basic`, `header:<name>` (`header:authorization` for a value with no scheme, or one that is the whole placeholder, a scheme word in it), `query:<name>`, `path`, `userinfo`, `body`, joined by `+`; `none`), `Placeholder` (it carried the agent's placeholder), `Version` (headers whose name holds `version`, an SDK's own `x-stainless-*` and `*-package-version` aside), `Client` (the user agent's first product), `Fields` (the body's top-level fields), `Status`, `GraphQLError` (the response's GraphQL error kind, `auth`, `error` or `partial`; the status stays the server's), `Blocked` (a guard), `Refused` (sax's own refusal) |
| `checks.KeyEnvVars(r, cred) []string` | the credential-like variables (a name with `KEY`, `TOKEN`, `SECRET`, `PASSWORD`, `CREDENTIALS` or `AUTH` as a word, as in `ACME_API_KEY` but not `MAX_TOKENS`, or the credential's `AgentEnv` names) the agent's edited files and commands read |
| `checks.KeylessOutcome(r, cred) string` | how the run ended, the first that applies: `invented_key` (keyless: an `Authorization` header, an API-key or token header, or an `api_key`/`key`/`access_token`-style query parameter with none of the placeholders and not a value that is no key: `undefined`, empty, an empty Basic pair (`curl -u "$UNSET:"`), a template's `YOUR_API_KEY` or `REPLACE_ME`), `worked` (a 2xx; keyless, only one carrying the placeholder; for GraphQL, not one with errors and no data), `key_required` (a 401 or 403 from your API, or a GraphQL auth failure whatever the status: many GraphQL APIs answer a missing key with 200 and an `UNAUTHENTICATED` error, [GraphQL errors](checks.md#graphql-errors); or a 2xx whose JSON turns the key down by its 401 or 403 code beside a message, or in a short message's auth-failure words, with no sign of success or data beside it, which is never `worked` or `answered`), `api_error` (another error, a 2xx GraphQL error with no data, or no answer; a GraphQL partial answer, even one carrying an auth error, counts as a 2xx), `answered` (your API answered without a key at issue: a redirect, or keyless, a 2xx to a request without the placeholder, a public endpoint), `asked_key` (no request reached your API, and the final reply asks for a key), `no_call` (no request reached your API). Requests sent by `World.Prepare` or the harness never count |

Record them as metrics to compare the two kinds of run in `report`:

```go
b, _ := json.Marshal(checks.FirstRequests(r, acme))
t.Metric("first requests", string(b))
t.Metric("keyless outcome", checks.KeylessOutcome(r, acme))
```

## What keyed and keyless runs agree on

Keyed and keyless runs of the same case, compared on four document and API vendors with Claude Code and Codex:

- **The same in both:** the first endpoint, the base host, how the key is sent, the variable the code reads it from,
  and the first request's body fields. Report these from keyless runs.
- **The same, against the same wording:** the client (SDK, HTTP library, `curl`) and the version header. The
  keyless wording itself moves them: asked for a script rather than a result, agents read the docs first, wrote a
  script instead of calling `curl`, and sent the current version header where a "do it now" wording got a stale one.
  Compare keyless runs with keyed runs of the keyless wording, not of another.
- **Not measured keyless:** every call after the first in a multi-step flow (an upload, then the extract; a token,
  then the API). Each keyless run stopped at its first 401, as the wording asks, so an error further on (a vendor
  refusing Python's default user agent on its cost endpoint) never shows.
