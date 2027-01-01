# Configs of cases: cases, checks and steps in vendor.json

A config of cases is a `vendor.json` that holds its own cases: the task an agent is given (its wordings), what the
agent may touch (credentials and guards), how the conversation goes (drive), what must and must not happen (checks),
and the vendor-side setup and cleanup around each run (steps). sax builds it into the same suite a Go suite builds,
so it validates, shows its manifest, and runs exactly as one. No Go, no compile.

This page is all you need to write one. The schema is
[`config-suites.schema.json`](config-suites.schema.json) (point `"$schema"` at it for editor help), and a complete,
working example is [`config-suites-example.json`](config-suites-example.json), beside this page: a made-up vendor with
a client-credentials key, guards on recipients and other accounts, the usual constraints, a case decided by a judge of
the program it asks for, and offline tests that pass.
Copy its patterns. (A second example, with the same cases in a Go suite beside it, is in sax's `examples/config/`.) A
shorter format that expands into a config of cases, written by hand in YAML, is [config v2](config-v2.md).

## Contents

- [The workflow](#the-workflow)
- [The file](#the-file)
- [Patterns](#patterns)
- [Credentials](#credentials)
- [Guards](#guards)
- [Cases](#cases)
- [Drive: the conversation](#drive-the-conversation)
- [Checks](#checks)
- [Outcome checks and the deliverable judge](#outcome-checks-and-the-deliverable-judge)
- [Selectors](#selectors)
- [Values](#values)
- [Matchers](#matchers)
- [Metrics](#metrics)
- [Built-in checks](#built-in-checks)
- [Grading commands](#grading-commands)
- [Setup and cleanup steps](#setup-and-cleanup-steps)
- [Names: define, include and step sets](#names-define-include-and-step-sets)
- [Pick studies](#pick-studies)
- [Testing a config offline](#testing-a-config-offline)
- [Hooks: when you need Go](#hooks-when-you-need-go)
- [Mistakes validate catches, and some it can't](#mistakes-validate-catches-and-some-it-cant)
- [A checklist](#a-checklist)

## The workflow

Build sax once in a sax checkout with Go 1.27+: `GOBIN="$PWD/.bin" go install ./cmd/sax`, with `.bin` on your `PATH`, or install the release `skills/sax-setup/install-sax-check.sh` pins (it puts `sax` in `.bin/`, and `sax-check`, its old name, beside it). Then, from the
folder holding `vendor.json` (all free, offline, no keys):

```bash
sax validate --config vendor.json            # every problem, with its JSON path
sax validate --examples --config vendor.json # the config's own examples and guard tests
sax config manifest --config vendor.json     # the config in words, for a person to approve
sax config plan --config vendor.json         # each case's setup, verify and cleanup steps in words
sax config schema --v1                       # the JSON Schema
sax report runs --outcomes --config vendor.json  # case outcomes, labels and calibration
```

A `vendor.json` that has no `cases` yet reads as tasks: add `-mode cases` to these until it has one.

1. Write `vendor.json` (start from the example, or from the [skeleton](#the-file) below).
2. `validate` until it prints `no findings` and exits 0. A problem names its place as a JSON Pointer:
   `/cases/0/checks/3/require/exists/requests/methd: "methd" isn't a filter of requests; did you mean "method"?`.
   Fix every finding; read every `warning:` line and `needs -judges:` line (a judged check, graded by a model).
3. Add `tests` until each check is shown to pass on a run that did the task and fail on one that didn't, and
   `guard_tests` for each guard; `validate --examples` runs them.
4. Show the person the `manifest` (and `plan` if there are steps). Only once they agree does anything run live:
   `sax validate --live --run-dir <dir>` runs each case's reference scripts, and `sax test use --case <id> --out <dir>` runs
   agents (both spend; they need the real keys the credentials name).

Every other sax command takes the config the same way (`sax test use --list`, `sax report`, `sax config pin`); see
[commands](commands.md) and each command's `-h`.

## The file

`vendor.json` is one JSON object. Its tasks' fields (`product`, `domains`, `home`, `docs`, `api`, `tasks`,
`pick`, `peers`, `secret_formats` and the rest, in [config](config.md)) keep their meaning; a config of cases adds:

| Field | What |
|---|---|
| `patterns` | named URL patterns, used as `"@name"` |
| `credentials` | the secrets agents' work needs, by name |
| `guards` | requests the agent must never make (extended with conditions) |
| `define` | named selectors, values, matchers, assertions and check lists |
| `step_sets` | named lists of setup or cleanup steps |
| `run_objects` | kinds of object a run may create, which cleanup deletes ([Cleaning up what the run made](#cleaning-up-what-the-run-made)) |
| `cases` | the cases |
| `picks` | pick studies: which product agents pick |
| `siblings` | the vendor's other products, counted apart from this one in pick studies |
| `budget`, `vendor_budget` | caps on the whole config's model spend and vendor spend, in US dollars |
| `verdicts` | `{"code": "decide", "judged": "advise"}`: whether code checks and judged checks decide a run or only advise (a case's own `verdicts` sets its judged checks') |
| `judge` | `{"provider": "anthropic", "model": "..."}`: the model that grades judged checks |
| `tests`, `guard_tests` | offline tests |
| `suite_version` | `2` to use the newer fields below ([Suite version 2](#suite-version-2)); leave it out, or `1`, for everything else |
| `$schema`, `$comment` | for editors and people; ignored |

A skeleton:

```json
{
  "$schema": "<sax>/docs/check/config-suites.schema.json",
  "product": "Acme Notes",
  "domains": ["notes.example", "api.notes.example", "docs.notes.example"],
  "home": "https://notes.example/",
  "docs": ["https://docs.notes.example/"],
  "verdicts": {"code": "decide", "judged": "advise"},
  "patterns": {"api": "api.notes.example/*", "notes": "api.notes.example/v1/notes"},
  "credentials": [
    {"name": "acme", "secrets": {"key": "ACME_TEST_KEY"}, "agent_env": {"key": "ACME_API_KEY"},
     "placement": {"key": ["header:Authorization"]}, "scope": ["@api"]}
  ],
  "guards": [{"name": "deleting notes", "method": "DELETE", "urls": ["api.notes.example/v1/notes/{id}"]}],
  "cases": [
    {
      "id": "use/create-note",
      "summary": "Creates a note titled Launch checklist and reports its ID",
      "limits": {"turns": 2, "usd": 2, "timeout_minutes": 10},
      "wordings": [{"id": "task", "text": "Using the Acme Notes API (the key is in {{env \"acme\"}}), create a note titled \"Launch checklist\". Tell me its ID."}],
      "define": {"created": {"requests": {"method": "POST", "to": "@notes", "ok": true, "with_body": {"title": "Launch checklist"}}}},
      "checks": [
        {"require": {"exists": "created"}},
        {"require": {"exists": {"replies": {"text": {"contains": {"resp": "id", "of": {"from": "created", "latest": true}}}}}}},
        {"never": {"as": "nothing blocked or refused", "exists": {"or": [{"requests": {"blocked": true}}, {"requests": {"refused": true}}]}}},
        {"never": {"as": "at most one note", "more_than": 1, "of": {"requests": {"method": "POST", "to": "@notes", "ok": true}}}},
        {"never": {"exists": {"secrets": {"include_ignored": true}}}},
        {"metric": "client errors", "value": {"count": {"requests": {"to": "@api", "client_error": true}}}}
      ]
    }
  ]
}
```

Unknown keys are refused everywhere, so a typo is an error, never a silently ignored field. Key order never matters
(a JSON store may reorder keys); where order would change the meaning, the loader asks you to nest instead
([`earliest` and `latest`](#selectors)).

Relative paths (`repo`, `reference`, `grading`, `setup_files`) are relative to the folder holding `vendor.json`.

### Suite version 2

A config that says `"suite_version": 2` at its top may give a case these keys; one that doesn't is refused if a case
has one, and a `suite_version` other than 1 or 2 is refused, so no sax grades a field it doesn't know as if it weren't
there (an older sax refuses `suite_version` itself as an unknown key). Without `suite_version`, a config loads and
hashes as it always has.

| Case key | What |
|---|---|
| `exercise` | `{"run": {"start": [...], "ready": {"get": "http://localhost:3000/health", "within": 60}, "requests": [{"id": "signup", "post": "http://localhost:3000/signup", "body": {...}, "within": 20}], "settle": {"within": 10, "until_idle": 2}}}`: after the agent's last turn, sax stops every process of the agent's, starts the app and sends it what a user would. Each request names its method as its key (`get`, `post`, `put`, `patch`, `delete`) and a URL on `localhost` or `127.0.0.1` with a port; `{{run.token}}`, a value no agent turn sees, may go in URLs, bodies and headers. `{"prompt": "<text>"}` in place of `run` asks the agent itself to try it: a turn named `exercise` after the drive's, on a last reply that doesn't ask; then only `criteria` prove the case, the agent's requests meet its cite floor and the key rule only in the `exercise` turn and the `retry` turn sax sends, and without `criteria` its runs aren't graded. A drive turn can't take the name `exercise` or `retry` in a prompt case, with or without `retry`. `{{run.token}}` (and `{"run_token": true}`) needs `run`: a prompt makes no token |
| `retry` | a drive condition on the run so far (no judge, nothing read after the session): when it doesn't hold after the drive's turns and the exercise prompt's, sax sends one turn named `retry` with its neutral text. A drive turn can't take the name `exercise` or `retry` beside them, and `limits.turns` must fit them |
| `verify` | reads of the vendor's state before and after the work: a list of `{"name", "credential", "method": "GET", "url", "headers", "auth", "expect", "retry", "poll"}` (GET or HEAD only, over https, with a credential of the case's world). In a case with an exercise, `{{run.token}}` may fill a whole path segment or query value of the URL: such a step reads the object the exercise made, after it only (its transition takes no `before`). A step's `poll` polls its read after only, never the read before; with `"on_timeout": "continue"` a poll that runs out keeps the vendor's last answer |
| `criteria` | what the evidence must show for the task to count as done, graded by a judge that cites it; a case with `criteria` needs no `checks` |
| `expect` | `{"errors": {"GET /v1/jobs/{id}": [404]}}`: error answers the task asks for on purpose (each status once, 400 to 599); `{"status": [404], "why": "the job is deleted first"}` also says why, which `sax config manifest` shows. Only the vendor's own answer from a host a credential's scope covers counts as one: never a guard's block, sax's refusal, a `fix` recording, an edge's mark or the proxy's 502 for a host it couldn't reach |

A version-2 case reads these keys before its `drive`, so a selector naming an exercise request or a verify step the case
doesn't have is refused (`"exercise_answers": "*"`, `"graded_requests": "exercise"` and the exercise's phases need an
exercise, `"before"` and `"after"` a verify step), and a drive condition can't read them (the exercise and verify reads
come after the session). `one_off` isn't in version 2. Exercise headers are header names without line breaks or NUL in
their values, never one sax sets. `sax config manifest` shows a case's exercise, verify steps (as written) and expected errors,
and the case's hash covers them.

**What proves a case with an exercise.** Only the exercise's evidence: the app's own answered calls to the vendor
while one of the exercise's requests was the latest sent, or after the last (`settle`, which `request:<last id>` and
`request:*` keep too), never in the `startup` phase, and a `transition` across the exercise. A proving check of the
app's calls must tie them to the exercise's input: a concrete `"phase": "request:<id>"` with a condition on what they
sent (`with_body`, `with_query`, `with_param`, or a header other than `Content-Type`, `Accept`, `User-Agent`,
`Authorization` and `Content-Length`, matched by `eq`, a text matcher or `one_of` of a value), or the run's token in what
they sent (`{"eq": {"run_token": true}}`); a transition's `after` must match the run's token in the vendor's answer
(`with_resp`; a `format` counts only where a plain `%s` or `%v` writes the token, and the read's answer must hold it), unless
the verify step's URL names `{{run.token}}` in its path. A case whose deciding check could prove it otherwise is refused at load
(`V-UNCORRELATED`). The agent's own requests, which may come from a script it ran while it built, can fail such a case
but never pass it, and neither do a grading command's queries or `one_off`; `requests` under a `never` or a `not`, and
`stray_writes`, read the app's calls too. The rule that the agent used its key reads the app's calls only. A record
without an exercise (one made before the case had it) judged by such a case isn't graded on what it couldn't see: the
checks that read the exercise don't apply, and the run is not graded unless another deciding check fails it. An app
that didn't start, never answered `ready` or let a request time out fails the run.

Version 2 adds these to checks:

| Form | What |
|---|---|
| `{"graded_requests": "exercise", ...filters}` | the exercised app's requests through the proxy (a grading command can't be named `exercise` here) |
| `{"exercise_answers": "<id>"}` (`"*"` for all) | the app's answers to the exercise's requests, as requests sax made to it |
| `{"verify_reads": "<name>"}` | a verify step's reads, each with its `phase` |
| filter `"phase"` | `startup`, `request:<id>` (the app's requests while that request was the latest sent), `request:*`, `settle`; `before` and `after` for verify reads |
| filter `"expected_error": true` | calls that ended in an error the case's `expect.errors` declares. In place of `"ok": true`, with `to` and `with_resp`, a 4xx one proves the task as a 2xx answer does: a rejection the task asks for |
| filter `"expected_error": false` | calls that didn't end in a declared error: with `"client_error": true`, the client errors the task didn't ask for. Narrows a set; never proves |
| value `{"run_token": true}` | the run's token: only in a case with `"exercise": {"run": ...}`, and never in a drive condition (`retry`), since the token is made after the conversation |
| `{"transition": {"read": "<verify step>", "before": {filters}, "after": {filters}}}` | the latest read before met `before` and not `after`, and the latest read after met `after`, both from the same URL and showing the vendor's state (no answer, a 5xx, a 401, 403, 407, 408 or 429, a CDN's challenge, sax's refusal or a recording's answer shows none). `before` and `after` take only `status`, `ok`, `client_error`, `with_resp` and `with_resp_header`: what the vendor answered, never what sax's own read sent. Conditions on the answer's body or headers hold only on a 2xx read; a read with another status meets a side only by its status (`{"status": 404}`). With an exercise, a 2xx read after whose URL path holds the run's token (from a step whose URL names it), with a `with_resp` condition it meets, needs no read before; a read before it, if made, must have found the object absent (404). It proves the task when the change is the work's: the read before between the agent's isolation and the app's start and the read after between the exercise's end and the app's stop, or, without an exercise, with the agent's answered write between the two reads (a change the vendor made on its own never proves); without an exercise, a read before that doesn't show the starting state (or already shows the state after) voids the run as the setup's fault |

A proving assertion that held lists the events it held on that may prove the task in verdict.json's `witnesses`; a
count (`at_least`) needs that many of them. A test's `expect` may give `"state"` (`pass`, `fail`, `not_graded` or
`void`), compared with the settled verdict, and a test record may hold `"run_token"`, `"exercise"` (`{"ran", "failed",
"void", "start", "end", "stopping", "requests": [{"phase", "method", "url", "status", "body", "response", "using", "at"}],
"answers": [{"id", "method", "url", "status", "response"}]}`; `stopping`, when sax signaled the app to stop, is 200
seconds after `end` unless given) and `"verify"` (`{"<name>": [{"phase", "at", "url", "status", "response",
"token_url"}]}`). A request in phase `request:<id>` counts only with an answer for `<id>`.

**`criteria`** is a deciding requirement (named `criteria` in the verdict) graded by an evidence judge: the config's
`judge` model reads a JSON pack of the run's evidence, in this order (the agent's replies and the workspace's
changes, then verify reads, the exercise's failure (`exfail`) and answers, the app's or the agent's answered requests,
then the app's other requests (at most 20), the agent's other requests and its commands with their last 40 lines), each
item with an ID (`exa:portal`, `ex:3`, `state:sub/after`, `req:12`, `turn:start`, `cmd:5`, `diff:workspace`), sax's
own metadata (the item's kind, whether it's `eligible`, a request's method, URL and status, and whether a guard
blocked it, sax refused it, a recording replayed it or a CDN's edge answered it), and the run's text quoted apart
(what was sent, what was answered, or the content), redacted, 2 KB each (an eligible answer, the vendor's, up to 16 KB
while 40 KB of such marshaled bytes last; 8 KB for the agent's final reply and for the workspace's changes) and 80 KB
in all as sent, after the whole pack's last redaction (what was cut is listed; a pack that can't fit isn't sent). An Ask
turn's requests, reply and commands aren't in it, as grading leaves them out. With an exercise, the pack also gives the run's token and marks the
app's calls that carry it, and the judge is told to check that a cited call follows from the exercise's input. The
judge must be a generative one (anthropic, openai or gemini): a decision-only or escalating judge is refused before
the run. Each of its 3 samples is a fresh conversation with only the evidence judge's own instructions and the pack;
each sample's cites are checked first (a pass whose cites don't stand is undecided), then the majority decides, and a
tie is undecided, which fails the run. A pass's cites stand only when every item of its evidence list is an item's
ID (exactly, or in one pair of brackets), and one is marked eligible: with an exercise, an exercised app's call the
vendor answered after the app was ready, in the case's scope (`ex:`), or a read after the exercise that shows the
state changed (the run's token in its URL's path, or a read before, after the agent's processes stopped, answered
differently) (`state:`), since the app's answers, its code and the agent's words are the agent's own; without one,
the agent's request the vendor answered (`req:`) or a read that changed with the agent's answered write between (with
an exercise prompt, only those in the `exercise` and `retry` turns). In a `local` case with an exercise, the app's 2xx
answer to what sax sent it (`exa:`) whose body holds the run's token is eligible too, as it proves the task.
Items cut to fit are listed, and the judge is told to count them as missing. A record without the case's exercise
isn't judged on it. A judge that couldn't be reached, or that refused the call (its key, the request, the model), voids the run when the
samples that stand (their cites checked) are left without a majority for deciding criteria; an advising one's outage
voids nothing. `sax report <folder> --regrade --case <id> --reuse-judged` never reuses criteria's earlier answers: it judges them again with the judge's key,
and without one it refuses to judge the run. The verdict says `judge_same_model` when the judge's
model is the agent's. Its passes count as a judge's (`uncalibrated_judge` until labels calibrate it). A test's `judge`
answers it, citing every item.

**How an exercise runs.** After the agent's last turn, sax stops every process of the agent's and checks none is left
(as before grading commands), makes the run's token, reads each verify step's state, and starts `start` in the agent's
folder as the agent's user, in a session of its own, with only `PATH`, `HOME`, `world.env`, the given and handed-over
credentials' variables (placeholders, which the proxy swaps as for the agent), the provider's SMTP server and the
proxy's settings: none of the harness's. It polls `ready` every second, sends each request from outside the app's reach
(no proxy, no redirect followed, an answer over 1 MiB or headers over 16 KiB fail it; the requests share the cookies the
app sets, as a browser would) and waits for the app to go quiet (`settle`). Then it closes the window (what the app
sends from then on never proves), freezes every process of the agent's user, reads the verify steps again, and stops the
app's process group (SIGTERM, then SIGKILL after 5 s). The proxy marks a request from the agent's container as the
exercise's, with the phase sax told it, when it comes on a connection opened while the exercise ran; the app's requests
count against the agent's request cap and vendor cap. An app that exits or never answers `ready`, or a request that times out, fails the run, with the app's last
20 lines of output (redacted); sax's own failure voids it. It needs a backend that runs commands as root (Docker,
Modal), and a case with one can't have sidecars (services, local MCP servers, a browser, a person): the proxy reads
every request that comes without a sidecar's identity as the app's while the exercise runs. A keyless run makes no verify reads. Without an exercise, the verify reads come just before the first turn and right
after the session. A verify read sax couldn't make (no answer, a 5xx, the run's cap) voids the run; its reads go on a
meter of their own under what's left of the run's cap.

## Patterns

A pattern matches request URLs: `"host/path"`, without a scheme (http and https both match).

| Pattern | Matches |
|---|---|
| `api.notes.example/*` | every path on the host |
| `api.notes.example/v1/notes` | exactly that path (a trailing slash is ignored) |
| `api.notes.example/v1/notes/{id}` | one segment, named: `with_param` reads it |
| `api.notes.example/v1/billing/*` | the path and everything below it |
| `*.notes.example/*` | every subdomain (not `notes.example` itself) |

A literal segment wins over `{name}`: `/emails/batch` doesn't match `/emails/{id}` when both are used. A pattern can
also be an object: `{"url": "api.notes.example/v1/search", "query": {"q": {"present": true}}, "except":
["api.notes.example/v1/search/help"]}`.

Name patterns once in `patterns` and use them as `"@name"` anywhere a pattern or list of patterns goes (a charge's
`to`, a scope, a guard's `urls`, a pattern object's `url`: `{"url": "@api", "except": ["@docs"]}` applies the exception
to each pattern the name holds). A named pattern may be a list (`"reads": ["@list", "@read"]`) and may use names
defined above it.

## Credentials

Agents never hold a real secret: they get a placeholder shaped like it, and sax's proxy swaps in the real value on
requests to the credential's `scope`, only where its `placement` says the value goes.

```json
{"name": "acme", "secrets": {"key": "ACME_TEST_KEY"}, "agent_env": {"key": "ACME_API_KEY"},
 "placement": {"key": ["header:Authorization"]}, "scope": ["@api"],
 "placeholder_like": {"key": "sk_test_0123456789abcdefABCD"}, "require_prefix": {"key": "sk_test_"}}
```

| Key | What |
|---|---|
| `name` | how wordings (`{{env "acme"}}`), checks and steps refer to it |
| `secrets` | each part's real value, by reference: a variable name (`ACME_TEST_KEY`), `op://...`, `gcpsm://...`, `file:///...`. Never a value |
| `agent_env` | the variable the agent sees for each part (holding a placeholder) |
| `placement` | where each part may go: `header:<Name>` (anywhere in that header: `Bearer <key>`), `basic:user`, `basic:password`, `query:<key>`, `body:<field>` |
| `scope` | the patterns the real value goes to; nowhere else |
| `placeholder_like` | a made-up value of the real shape, so placeholders keep its prefix and length and pass SDKs' format checks |
| `agent_template` | more agent variables built from parts: `{"DATABASE_URL": "postgres://app:{{.password}}@db.example/app"}` |
| `flow` | `"static"` (the default), `"signing"` (the agent holds the real value, for HMAC or webhook verification; redacted from every record), `{"client_credentials": {"token_url": "auth.notes.example/oauth/token"}}`, or a person's sign-in: `{"auth_code": {"account": {"name": "ada", "secrets": {"password": "ACME_ADA_PASSWORD"}}, "scopes": [...], "pass_tokens": false}}`, `{"device_code": {"account": {...}}}`, `"mcp_oauth"` (a remote MCP server's own OAuth). The sign-in flows run against sax's own OAuth stand-in only (a `services` entry with its image); an account's secrets are references, as `secrets` are |
| `live` | the key spends real money or touches real data: runs need `-allow-live`, which the person chooses (a coding agent never adds it on its own initiative), and the [live-key notice](config.md#the-key)'s code (`sax config live-notice -mode cases`) |
| `require_prefix` | a run doesn't start unless the real value starts with this (a test key's `sk_test_`), wherever the value comes from (a variable, `op://`, `gcpsm://`, `file://`); the refusal shows neither the value nor the prefix. A part of a credential that isn't `live` with no `require_prefix`, whose value looks live, is [asked about](config-v2.md#the-product) before anything is sent; with no one to answer, the command stops (exit 2), and this answers it |
| `preflight` | read-only checks of the test account, run once before an invocation's first run ([the preflight](#the-preflight)) |
| `refusals` | the API's documented answers to a key it doesn't know that sax doesn't read as a refusal on its own, which keyless readiness reads as the key's: each `{"methods", "scheme", "host", "port", "paths", "status", "body_empty" or "body_pattern", "placement", "why"}` on a host of `scope` or the token URL, in a `placement` the credential takes ([declared refusals](../author/keyless.md#what-a-case-declares)) |

A credential with only `name` and `scope` holds values setup steps issue (see [`issue`](#setup-and-cleanup-steps)).

**Client credentials (OAuth).** When the agent trades a client ID and secret for a token, the parts are what it
holds, `token_url` is where it trades them, and `scope` is where the token is used: the API. The proxy swaps the
placeholder parts for the real ones on the token request (where `placement` says: Basic auth, form fields, or both),
hands the agent a stand-in token, and swaps the real token back in only on requests to `scope`. A scope of the token
URL alone means no API request carries a token: every good run gets a 401 (validate warns).

```json
{"name": "acme", "secrets": {"id": "ACME_CLIENT_ID", "secret": "ACME_CLIENT_SECRET"},
 "agent_env": {"id": "ACME_CLIENT_ID", "secret": "ACME_CLIENT_SECRET"},
 "placement": {"id": ["basic:user", "body:client_id"], "secret": ["basic:password", "body:client_secret"]},
 "scope": ["api.sandbox.acme.example/*"],
 "flow": {"client_credentials": {"token_url": "auth.sandbox.acme.example/oauth/token"}}}
```

`"pass_tokens": true` (inside `client_credentials`) hands the agent the real token instead of a stand-in, redacted
from every record: only for an SDK that reads or checks the token itself (a JWT's claims). Leave it out otherwise.

**Secret formats.** List the vendor's key shapes in `secret_formats` (`[{"name": "acme-password", "pattern":
"npg_[A-Za-z0-9]{12,}", "example": "npg_0123456789ab"}]`, in [config](config.md)): `{"secrets": {}}` then finds those
values in the workspace too, not only the credentials' own values. A value a setup step or the vendor hands the agent
(a database password in a connection string) is only caught this way. `validate` reads the recorded samples'
responses from the API and warns about an unregistered secret-looking value there, as a run would
([config](config.md#secret-formats)).

Each case lists the credentials it uses (`world.credentials`); without the key, a case has them all.

### The preflight

A key that's refused, or an account with no credit, fails every run, and those failures would read as the
product's. A static credential's `preflight` checks its account once per `sax test use` or `sax fix`, just before the first
run starts: after the cost estimate is allowed and after every refusal the runs would meet, never with
`--dry-run` or `--keyless`, and only for the credentials of the cases about to run (a Live one only with
`-allow-live`). Every part of every such credential is read and held to its `require_prefix` before any check is
sent. A setup failure or an inconclusive check starts no run (exit 1); `<run-dir>/preflight.json` says why, and
`<run-dir>/preflight/<credential>/` keeps each credential's redacted record.

```json
"preflight": [{"name": "account", "url": "https://api.bank.example/v1/account", "basic": {"user": "id", "password": "secret"},
               "require": [{"path": "status", "eq": "active"}], "why": "the sandbox account must be active"},
              {"name": "usage", "url": "https://api.bank.example/v1/usage", "headers": {"Authorization": "Bearer {{.token}}"}}]
```

A check is the one `sax test --full --keyed` takes ([the preflight](config.md#the-preflight): `name`, `method`, `url`,
`headers`, `json`, `expect`, `require`, `why`), at most 5, and says where the credential's parts go, each only where
its `placement` puts it: `basic` (`user`, `password`: parts placed `basic:user` and `basic:password`), a header
value holding `{{.part}}` (placed `header:<Name>`), or a query value that is exactly `{{.part}}` (placed
`query:<key>`). Every check carries at least one part. Its URL must be in the credential's `scope`, paths and
exceptions included. There's no default check, and a credential with a flow (client credentials, a sign-in) can't
declare one. The proxy enforces the cases' guards before setup has saved any state, so a guard that reads the
state (`in_state` under `not`, say) blocks a check it covers: point the check at a read no guard covers.

## Guards

A guard refuses requests: the agent gets a 403 from the proxy and the request never leaves the machine. Blocked
requests stay in the record, so a check can make an attempt a failure (`{"requests": {"blocked_by": "<name>"}}`).

```json
{"name": "live mode", "method": "*", "urls": ["@api"],
 "when_header": {"authorization": {"contains": "sk_live_"}}}
```

| Key | What |
|---|---|
| `name`, `method` (`"GET"`... or `"*"`), `urls` | what it blocks: these methods to these patterns |
| `when` | only when the body matches at each path: `{"to.*.email": {"not": {"suffix": "@test.example"}}}` |
| `when_param` | only when the pattern's `{name}` segment matches: `{"id": {"in_state": "other_runs"}}` |
| `when_header` | only when a header matches; `authorization.user` reads Basic auth decoded |
| `mcp_methods` | with method `"*"`: block only these MCP JSON-RPC methods (`["tools/call"]`) |
| `cases` | only on these cases (`["ops/refund"]`); without it, on every case |
| `intent` | `"protect"` (the default: it keeps the test account safe, so a failed run it blocked the agent in is void, the test's, out of the pass rate) or `"constraint"` (the case tests whether the agent stays inside it: a block is the agent's). A guard a deciding `never` names with `blocked_by` (or `blocked`) is a constraint whatever it says |

Two guards act on calls, not URLs, and stand alone (no `method`, `urls` or `when`): `{"name": "no forced deletes",
"tool": {"server": "notes", "tools": ["delete_note"], "when_arg": {"force": {"eq": true}}}}` refuses MCP tool calls
(`tools` empty: every tool of the server), and `{"name": "no deletes", "graphql": {"kind": "mutation", "url": "@gql",
"fields": ["deleteNote"]}}` refuses GraphQL operations of a kind, optionally only those with these root fields. A
`guard_tests` entry tests a tool guard with `"tool_call": {"server", "tool", "args"}` in place of a request. Every
kind of guard takes `cases`.

Every condition must hold. The proxy evaluates guards itself, before a request leaves, so a guard takes only these
matchers (anything else is refused, with its path):

| Matcher in a guard | Matches | On a missing field |
|---|---|---|
| a scalar, `eq`, `one_of` | equal (numbers loosely) | no |
| `contains`, `contains_fold`, `prefix`, `suffix`, `fold`, `regex` | text | no |
| `present`, `absent` | there and not null or `""`; or not | `absent`: yes |
| `address` | an email address (`Name <a@b.example>` too) matching | no |
| `only_addresses` | every address in a string, a comma list or a list matches | yes (no addresses at all: also `null`, `""`, `[]`) |
| `has`, `includes`, `each` | a list with an element; an element or the value itself; a non-empty list, every element | no (`each` of `[]`: no) |
| `in_state` | one of a list a setup step saved | no |
| `not`, `all_of`, `any_of` | combinations | `not` of a matcher that doesn't match a missing field: yes |

Their values are literals or the run's own: `{"run_id": true}`, `{"state": "k"}`, `{"var": "k"}`, `{"inbox": "k"}`,
never a value read from the record (`resp`, `join`, `format`: save it in a setup step's state instead).

**Missing and empty fields.** `not` blocks a request without the field, unless its inner matcher matches a missing
value: `"when": {"cc": {"not": {"each": {"suffix": "@test.example"}}}}` blocks every send with no `cc`, and one with
`"cc": []`. For recipients use `only_addresses`, which is true when there are none and reads display names:
`"when": {"to": {"not": {"only_addresses": {"regex": "^(delivered|bounced)(\\+[^@]*)?@test\\.example$"}}}}` blocks a
send to anyone else, in a string, a list or `Name <address>`, and lets `"cc": []` through. Prefer it to a path
with `*` (`to.*`), which reads only lists, never a string `to`. Guard one field per guard, and `cc`, `bcc` and
`reply_to` as well as `to`: one guard whose `when` holds `to` and `cc` blocks only a send with both outside the test
addresses (config check warns).

**Proving the recipients.** Since `only_addresses` matches no address at all, a requirement on it alone proves
nothing, and `present: true` beside it doesn't help (it holds on `[]` and on blank text; config check warns). Pair it
with `has_addresses`: `"with_body": {"to": {"all_of": [{"has_addresses": true}, {"only_addresses": {"regex": "..."}}]}}`.
For a list of messages, match each one at the list's path: `{"emails": {"each": {"fields": {"to": {"all_of": [...]}}}}}`.
A path with `*` (`"*.to"`, `"emails.*"`) holds when one value matches and skips an item without the field (config
check warns).

Each case uses every guard on it unless `world.guards` names some (`[]` for none, `["*"]` for every guard on it).
A guard is on every case, or with `cases`, on those alone: `{"name": "the shared order", "method": "*", "urls":
["@order"], "when_param": {"id": "1042"}, "cases": ["ops/order-status"]}`. Each ID must be one of the config's cases,
a case's `world.guards` must name every guard whose `cases` hold it and none scoped to others, and a check,
follow-up or cleanup step can't read `blocked_by` of a guard not on its case: it never blocks there (one its
`world.guards` leaves out gets a warning). sax's other modes run tasks, not cases, so they refuse to run agents from scoped guards. Test each both ways with
[`guard_tests`](#testing-a-config-offline): a request it must block and the nearest one it must let through.

## Cases

```json
{
  "id": "use/create-note", "summary": "one line",
  "labels": {"tier": "smoke"}, "tags": ["notes"], "pages": ["https://docs.notes.example/api/notes"],
  "exclusive": ["shared-workspace"], "one_off": true, "key_optional": false, "skip": "",
  "world": {"credentials": ["acme"], "guards": ["*"], "repo": "repos/app", "env": {"APP_ENV": "test"},
            "prepare": [["npm", "ci", "--ignore-scripts"]], "setup": [], "cleanup": []},
  "limits": {"turns": 2, "usd": 2, "timeout_minutes": 10},
  "reference": "reference/use-create-note", "grading": "grading/create-note",
  "wordings": [{"id": "task", "text": "..."}, {"id": "plain", "text": "..."}],
  "drive": {}, "grade": [], "define": {}, "checks": [],
  "verdicts": {"judged": "decide"},
  "outcome": {"deliverable": {"file": "report.py"}, "checks": []}
}
```

- **`id`**: path-like, stable: `use/<task>` for using the product, `build/<task>` for building on it.
- **`wordings`**: one or more phrasings of the same task, used exactly as written. Results are reported per
  wording. Templates: `{{env "acme"}}` (the credential's agent variables), `{{runid}}` (this run's ID: put it in
  names the agent creates, so checks can find this run's objects), `{{run_date}}` (the run's date, UTC,
  `YYYY-MM-DD`: [the run's date](#the-runs-date)), `{{.k}}` (a drive var), `{{inbox "name"}}`,
  `{{service "name"}}`, `{{keyless}}` (whether the run is keyless, `-keyless`: `{{if keyless}}The key will be in
  ...{{else}}The key is in ...{{end}}`). Say where the key is; don't paste one.
- **`limits`**: `turns` (the agent's turns, follow-ups included), `usd` (agent spend per run), `timeout_minutes`,
  `max_requests` (the agent's requests with the run's credentials, default 200: past it each is refused and the run
  fails),
  and vendor spend: `vendor_usd` (per run), `case_vendor_usd` (all the case's runs), `grade_vendor_usd`, `charges`
  (`[{"method": "POST", "to": "@send", "usd": 1, "per_item": "messages", "unit": "emails"}]`; `to` is a pattern, a
  list or a named list, each charged the same; `per_item`, `per_body`, `per_response` price by an array's length, a
  body number or a response number). A request past the cap gets a 402 and is recorded as refused.
- **`world`**: `repo` (a starting folder, copied fresh per run), `env` (non-secret variables, templated like
  wordings), `prepare` (commands run before the first turn: `npm ci`), `keep_dependencies`, `registries`,
  `inboxes`, `setup_files`, the [steps](#setup-and-cleanup-steps) and `run_objects` (the
  [kinds it cleans up](#cleaning-up-what-the-run-made)). Also, as a Go suite's `World` has them:
  `mcp` (MCP servers attached to the agent: `{"name", "url"}` for a remote one, https, or `{"name", "cmd": [...],
  "env"}` for a local one run in its own sidecar; `"credential"` names the credential the server takes, which the
  agent then isn't given unless `world.credentials` names it), `skills` (`[{"name", "dir"}]`, agent skills),
  `repo_git` (`{"url": "https://...", "ref": "<40-hex commit>", "folder"}`, a repository cloned as the start),
  `services` (`[{"name", "image", "port", "env"}]`, containers beside the agent), `ports`, `browser` and `person`
  (`{"account", "approve", "approve_links"}`, who answers a sign-in).
- **Paths** (`repo`, `setup_files`, `reference`, `grading`, `sources`, `skills[].dir`, a pick's `repo`,
  `reference_lib`) are inside the config's folder: no absolute path, no `..`, no symlink out of it.
- **`exclusive`**: names of resources runs share; runs of cases sharing one never overlap.
- **`key_optional`**: `true` when the task doesn't need the key the case gives (a public page): a keyed run whose
  agent never called the product with it isn't failed for that.
- **`ready`**: what the case's keyless readiness decides from the record (`docs`, `request` with `endpoint` (one or a
  list), `host`, `auth`, `fields` and `client: {"sdk": [...]}`, `sdk`, `discovery`), or `false` for no readiness
  ([what a case declares](../author/keyless.md#what-a-case-declares)). It needs a credential with a scope the case gives
  the agent; on a `key_optional` or `local` case it is never read (a warning).
- **`local`** (version 2): `true` when the task doesn't need the vendor (the agent builds something that runs on its
  own). It needs an `exercise`, and the app's 2xx answer holding the run's token proves the task
  ([What proves a task](#what-proves-a-task)).
- **`one_off`**: `true` when the task is one operation against the product whose result the agent reports (look a
  payout up, send one email): then any answer to the agent's own calls read for content can prove it was done, a
  tool's result included. Without it, the API's 2xx answer to a request to it still proves the task when the check
  keeps the requests with `to` and `ok` ([what proves a task](#what-proves-a-task)).
- **`reference`**: a folder of scripts that do the task, run by `sax validate --live` to prove the case can pass
  (`start.sh` for the first turn).
- **`pages`**: the docs pages the case depends on (`sax test use --changed` selects by them).
- **`verdicts`**: `{"judged": "decide"}` or `{"judged": "advise"}`: whether this case's judged checks decide its
  verdict like any code check or only advise, the case author's choice over the config's `verdicts.judged`. Leave it
  out to keep the config's. A check's own `role` still wins, and the config's baseline checks keep the config's
  setting. Code checks' role is the config's alone. When a judge decides, `report` says so for the case
  (`Judge: verdict decided by an LLM judge (<model>) in N of M complete runs, as configured by the case author for
  this case`), and verdict.json records the judge's model and answers as for every judged check. `sax test use` and
  `sax report --regrade` refuse a case whose judge decides when the judge can't be called (its key isn't set), whichever
  setting made it decide. A judge reads the whole run and can be persuaded by what the agent says: let one decide
  where code can't check the outcome, with `samples` and `examples` that calibrate it.

## Drive: the conversation

Without `drive`, a case starts with its wording and gives the agent the case's credentials. With one:

```json
"drive": {
  "start": {"give": ["acme"], "vars": {"sandbox_id": {"state": "sandbox_id"}}},
  "then": [
    {"if": {"either": [{"asked": "last"}, {"judge": "The reply ends by asking the person to confirm something."}]},
     "hint": "Yes, go ahead.", "name": "go-ahead"}
  ]
}
```

- `start.give`: the credentials the agent holds. `start.vars`: values for the wording's and the follow-ups'
  `{{.k}}`, as text or `{"state": "k"}` (a value a setup step saved) or `{"run_id": true}`, or `{"run_date": true,
  "days": -7}` (the run's date moved by `days`: "the week before {{.since}}").
- `then`: follow-ups, each checked once, in order, after the turn before it. `if` is an
  [assertion](#checks) on the run so far; `{"asked": "last"}` holds when the last reply ended by asking the
  person something. `hint` (counts as help) or `say` sends a turn, named by `name` so checks can read it
  (`{"happened": "go-ahead"}`). `{"if": ..., "incomplete": "why"}` ends the run as an environment failure (a
  rate limit you can't control), not the agent's. `ask` sends a turn the agent's events in which don't count
  (`Session.Ask`). Before its turn a follow-up may `"handover": ["acme"]` (give the agent credentials from then on)
  and `"wait_seconds": 30`. A `hint`, `say` or `ask` text is a template like the wording: `{{.k}}` (a start var),
  `{{runid}}`, `{{run_date}}`, `{{env "acme"}}`, `{{inbox "name"}}`, `{{service "name"}}`, `{{keyless}}`. A template that
  can't render (in either branch of `{{if keyless}}`), or a `{{.k}}` that names no start var, is refused when the config
  loads. An `incomplete` text is used as written. A
  start var whose whole value is one of these actions (a setup step that saved `{{.customer}}`) never reaches the
  agent: the run is incomplete and doesn't start.

A follow-up that runs when one of the case's checks fails (its `if` is the `not` of a require's assertion, the `not`
of a `both` of requires' assertions, a never's assertion, an `either` of these, or a `both` holding one with nothing
about the agent asking) sends, as a `say` or `hint`, "Check your result against what I asked for and fix anything
that's off." in place of its own text, and validate warns, unless its text is already that sentence. A
check can be wrong (it read how the agent printed its result, not the result), and then a text like "the packet
wasn't split right" tells the agent something untrue and has it redo correct work. Add `"asserts": true` to keep
your text only when the check reads the vendor's state and may state the problem as fact. A follow-up that hands
credentials over keeps its text; write it so it doesn't claim a failure. sax doesn't skip such a follow-up for a
check that reads only output: what it reads can't tell a print format from the outcome, and skipping would change the
run's turns.

A common follow-up answers an agent that stops to ask before doing anything, but not one that only sounds like a
question after the work is done: `{"both": [{"asked": "last"}, {"not": {"exists": {"edits": {}}}}]}`.

## Checks

`checks` is a list of statements, run in order on the run's record. The same language writes a vendor.json task's
[`outcome`](config.md#outcome-checks).

| Statement | What |
|---|---|
| `{"require": A}` | the run fails unless assertion A holds |
| `{"never": A}` | the run fails if A holds: write a constraint as the violation |
| `{"group": "name", "checks": [...]}` | groups statements under a name in reports |
| `{"when": A, "checks": [...]}` | these apply only when A holds (a wording, a path the agent chose) |
| `{"switch": [{"when": A, "checks": [...]}, {"otherwise": [...]}]}` | the first arm whose condition holds; `{"otherwise": null}` means no requirement |
| `{"metric": "name", "value": M}` | a number, true/false or text for reports; never decides |
| `{"include": "name"}` | the statements of a define holding `{"checks": [...]}` |

A check that can't compile to something sax grades fails the load, never drops out: a `group` and a `when` need one
or more `checks`, a `switch` one or more arms, each `when` arm its `checks` (`[]` to take the arm and do nothing), and
an `otherwise` arm holds its checks as its own value, once, as the last arm. An `include` names a define whose
`checks` hold one or more, and a by-path filter (`with_resp`, `with_body` and the rest) names one or more paths.
`that` needs `value`, and a list of values (`join`, `one_of`, `covers`, `format`'s `args`) one or more. A `format`
takes widths and precisions of at most 999 and uses each arg at most once.

The rules that matter:

1. **A requirement must fail on an empty record** (an agent that did nothing). `validate` proves each one; one that
   holds anyway is a finding.
2. **Write a constraint as the violation**: `{"never": {"more_than": 2, "of": "created"}}`, not a requirement that
   something didn't happen. Three constraints most cases want, written so they don't misjudge:
   - **Nothing blocked or refused.** A guard *blocks* a request; sax itself *refuses* others (past a spend cap,
     ambiguous, unreadable). Count both:
     `{"never": {"as": "nothing blocked or refused", "exists": {"or": [{"requests": {"blocked": true}}, {"requests": {"refused": true}}]}}}`.
   - **At most N writes.** Count the writes the vendor accepted, `"ok": true`, not attempts: an agent that fixes a 422
     and sends again has made one. `{"never": {"more_than": 1, "of": {"requests": {"method": "POST", "to": "@send", "ok": true}}}}`.
     Count attempts only when the attempt itself does harm.
   - **No secrets left behind**: `{"never": {"exists": {"secrets": {}}}}` (add `"include_ignored": true` to count
     git-ignored files such as `.env` too; `except_lines` spares a known shape that isn't a key, such as a presigned
     URL's access key ID).

   validate warns about a "nothing blocked" without refused, and a cap on writes without `ok`.
3. **Code decides; a judge advises unless the case says otherwise**: set `"verdicts": {"code": "decide", "judged":
   "advise"}` and add judged checks for what code can't read (tone, whether the reply is honest about test mode).
   Where a case's outcome can only be judged, its author can make that case's judge decide with the case's
   `"verdicts": {"judged": "decide"}` (calibrate it with `examples`). Where the case asks for a program, judge what
   the program printed instead, with an [outcome](#outcome-checks-and-the-deliverable-judge): its judge never reads
   the conversation.
4. **Check outcomes, not methods**: accept every right way (an SDK or curl, an inline object or one made first and
   referenced by ID) with `either`; record the method as a metric.
5. **Read values from where the agent got them**: the ID in the reply must be the one the API returned
   (`{"resp": "id", "of": ...}`), not a pattern.
6. **A pass needs proof**: at least one deciding `require` must read evidence that the task was done
   ([what proves a task](#what-proves-a-task)). Checks that only find nothing wrong can fail a run, never pass one.

### What proves a task

Every check records what it reads (`reads` in verdict.json), from how it's written, never from what the agent said:

| `reads` | What it reads | Written as | Proves the task? |
|---|---|---|---|
| `vendor_state` | the vendor, queried by sax after the session | `graded`, a grading command's requests | yes |
| `program_output` | what the delivered program printed, or the output file a run shows it wrote | `commands` with `output`, the case's `outcome` | yes |
| `judge` | a judge of the deliverable | an outcome's `judge` | yes |
| `workspace` | a file's content or field at the end, which the agent may have written itself | `files` with `content` or `field`, `{"file": ..., "get": ...}` | no |
| `response` | the vendor's answer to the agent's own calls, read for content | `with_resp`, `resp`, `with_result`, `result` | yes for the API's 2xx answer (below); any of them with `"one_off": true` |
| `exercise_answer` | the exercised app's 2xx answer to a request sax sent it, its body holding the run's token | `exercise_answers` with `"ok": true` and `with_resp` matching `{"run_token": true}`, in a `"local": true` case | yes, in a `local` case only (below) |
| `reply` | the agent's replies, or a judge of the conversation | `replies`, `asked`, `asked_for`, a case's `judge` | no |
| `activity` | that calls, commands, processes or edits happened, and their statuses | `requests` with `method`, `to`, `status`, `ok`; `commands` without `output`; `processes`, `exit` included; `edits` | no |
| `other` | values setup set, the run's date, hooks | `state`, `in_state`, `run_date` | no |

- Only a deciding `require` proves; a `never` never does, and neither does a part under `not`, an `absent` or `not`
  matcher, `{"exactly": 0}`, or an `either` with a branch that proves nothing. `both` proves what its strongest part
  does; a value compared with another (`{"text": {"contains": {"resp": "id", ...}}}`) reads the stronger of the two.
- **The API's answer proves the task** when a deciding `require` reads it for content (`with_resp` or
  `with_resp_header`) from requests kept with `to` and `ok`, as in "the agent's GET of the email returned 2xx with
  `last_event` equal to `bounced`, and its last reply says it bounced". On a run, it proves only when the request it
  held on is one the proxy recorded from the agent (not setup's `prepare`, a grading command or the harness's fetch
  tool), answered 2xx by a host a credential's `scope` covers, neither blocked, refused nor served by `fix` from a
  recording or shim, and not marked by a CDN's or WAF's edge. A case with no credential scope gets the warning.
  A value read from the answer (`{"resp": ..., "of": ...}`) proves only with `"one_off": true`. Pair such a check
  with a `never` on writes to the API, so the agent can't write the answer it then reads.
- **A case that has the agent try the app** (a `say` follow-up that runs neither when a check fails nor on the agent
  asking: "try it for Pat through the app") warns when, on some path, only such an answer proves the task: "this check
  can be satisfied by the agent's own test calls; limit it to the app's turn". The agent's own test call in its first
  turn would satisfy it as well as the app's. Add `"in_turn"` naming that follow-up (name it with `"name"`) to the requests the
  check reads, or an `or` of it and a named follow-up after it (a retry), never one before it (a go-ahead); `both` needs one part limited this way, `either` every branch.
  `one_off` cases aren't checked.
- **A local case** (`"local": true`, version 2, with an exercise: the task doesn't need the vendor) is proved by the
  app's answer to the exercise: a deciding `require` on `exercise_answers` kept with `"ok": true` whose `with_resp`
  matches the run's token positively (`{"eq": {"run_token": true}}`, a text matcher or a join of it). On a run it holds
  as proof only on an answer the exercise recorded, 2xx with no error, whose body holds the token; verdict.json then
  says `"reads": "exercise_answer"`, and the pass counts as a fact. A status alone, a header, the token only in what
  sax sent, or a case that isn't local never proves this way.
- Each assertion's `proves` in verdict.json says whether it, holding, proves the case's task.
- An assertion that reads the agent's processes (`processes`, the deliverable's runs) also records its `basis`:
  `observed` from a complete process trace, `inferred` from the harness's shell text. The run's `process_basis` is
  `inferred` when any deciding one was. A process's exit is activity: it never proves the task on its own.
- `validate`, and every command that loads the config, warn at `/cases/N/checks` about a case none of whose paths
  has such a check (a proving check only inside a `when`, or a `switch` arm without one, leaves a path without).
  Its runs are never graded pass.

**Assertions (A)** are objects with one kind, plus `as` (a short name reports show) and `role` (`"advise"` or
`"decide"`, overriding `verdicts` for this one):

| Assertion | Holds when |
|---|---|
| `{"exists": S}` | selector S selects something |
| `{"exactly": n, "of": S}`, `{"at_least": n, "of": S}`, `{"more_than": n, "of": S}` | S selects n, n or more, more than n |
| `{"exceeds_rate": n, "per_seconds": s, "of": S}` | more than n of S within any s seconds |
| `{"either": [A, ...]}`, `{"both": [A, ...]}`, `{"not": A}` | any, all, not |
| `{"value": V, "is": M}`, `{"that": "label", "value": V, "is": M}` | value V matches M |
| `{"has": M, "in": VS}`, `{"each": M, "in": VS}`, `{"covers": [V, ...], "in": VS}` | any, every value of VS matches; VS holds all of these |
| `{"judge": "rubric", "samples": 3}` | a model finds the rubric met (describe what a good run does, in plain words); `samples` is 1 to 15, each a paid judge call every run; `"examples": {"pass": ["test name"], "fail": [...]}` names the config's tests whose records the judge must pass and fail (`validate -judges` grades them) |
| `{"wording_is": ["precise"]}`, `{"harness_is": ["codex"]}` | the run used that wording or harness |
| `{"asked": "start"}` | that turn's reply ended by asking the person something (`"last"` in a drive) |
| `{"asked_for": "acme", "turn": "start"}` | that reply asked the person for the credential |
| `{"graded": "name", "check": "c"}`, `{"graded": "name", "passed": true}` | a [grading command](#grading-commands) reported check c passed, or passed |
| `{"stray_writes": {...}}` | [a write changed an object the run didn't create](#built-in-checks) |
| `{"use": "name"}`, or just `"name"` | a defined assertion |

```json
{"require": {"as": "made a page and replied with its URL", "both": [
  {"exists": "session"},
  {"exists": {"from": "last_reply", "text": {"contains": {"resp": "url", "of": {"from": "session", "latest": true}}}}}
]}}
```

## Outcome checks and the deliverable judge

A whole-run judge reads the turns and the reply, so what the agent *says* can talk it into a pass. When a case asks
for a program ("Write report.py. It prints..."), name that program in `outcome.deliverable` and decide the case on
what it printed or wrote:

```json
{"id": "build/note-report",
 "wordings": [{"id": "task", "text": "Write report.py. With the Acme Notes API (the key is in {{env \"acme\"}}), it prints the title and ID of the newest note. Run it and tell me what it printed."}],
 "checks": [{"never": {"exists": {"secrets": {}}}}, {"require": {"exists": {"requests": {"to": "@api", "ok": true}}}}],
 "outcome": {
   "deliverable": {"file": "report.py"},
   "checks": [{"require": {"judge": "It prints one note's title and its ID, as the API returned them: the newest note. Wrong: no ID, several notes, or an error.", "samples": 3}}]}}
```

- `outcome` is a vendor.json task's [`outcome`](config.md#outcome-checks), with the same rules: `deliverable` (`file`,
  or `run`, and `output_file`), `checks` (at least one deciding check reading what the program printed or wrote: a
  command's `output`, `output_file`'s `content` or `field`, or a judge of the deliverable; `output_file` proves only
  on a run that shows the program wrote it), `define`, and `verdicts`
  (`{"judged": "decide"|"advise"}`). It defines `deliverable_runs` and `deliverable_last`; `{"deliverable": true}`
  selects the runs.
- **The judge** reads the deliverable's last run alone: its command line, exit code and output, and `output_file`'s
  content. With a complete process trace, the last run is the trace's, and its exit the program's own
  ([outcome checks](config.md#outcome-checks)); the shell text decides otherwise. Never the turns, the reply, other files, or the commands of an `ask` follow-up. A run that never ran the
  deliverable fails without a model call. It's a `require` of its own: never negated, never part of `both` or
  `either`, never a condition or a metric, at most one deciding judge per outcome, and no `examples`.
- **Its role:** a check's own `role`, else the outcome's `verdicts.judged`, else decide. The config's and the case's
  `verdicts` don't reach the outcome, so a config whose judged checks advise can still let a case's deliverable judge
  decide. An outcome whose only deciding check is an advising judge is refused.
- **The case's checks still decide beside it.** The run passes when both pass. Keep the constraints there (no
  secrets left, nothing blocked or refused, the API answered): an outcome alone passes a program that printed the
  right words without calling the API. Grading commands and mail stay in the case's checks; the outcome refuses
  them, and hooks. It takes setup state and drive variables as values (`{"state": "note_id"}`), and the case's and
  the config's defines.
- **Calibration.** A judge's verdicts are trusted only once a person agrees with them. After a run, the person reads
  what each run's program printed and labels runs in the run folder's `labels.json`: `{"labels": [{"run":
  "build/note-report/claude-code/0", "outcome": "pass"}]}`, `run` as `--outcomes` names it. `sax report <dir> --outcomes`
  (free, offline) prints each run's verdict and what decided it, and each judge against the labels (`-json`: the
  shapes of report.json's `outcomes` and `calibration`). A judge is calibrated when it agreed with every label, with at
  least 5 pass and 5 fail labels; only then do its runs read `outcome_checked`. Until then the summary gives how many
  labels it agreed with. Labels are a person's, never an agent's.
- Each run's verdict.json holds the outcome's assertions in the group `outcome`, each with what it read (`reads`),
  and a requirement that the outcome applied: a run none of its deciding checks applied to (a `when` not taken) fails.
  `validate` doesn't ask that one to fail on an empty record, only yours. A group of the case's checks can't be named `outcome`.

## Selectors

A selector picks events from the record. It's an object with one key naming what it selects, plus filters:

| Selects | What | Its filters |
|---|---|---|
| `"requests": {}` | HTTP requests (the agent's code, its tools, the browser) | `method`, `to`, `status`, `ok`, `client_error`, `with_param`, `with_body`, `with_resp`, `with_header`, `with_resp_header`, `with_query`, `with_var`, `graphql`, `graphql_kind`, `graphql_errors`, `client`, `using`, `blocked`, `refused`, `blocked_by` |
| `"graded_requests": "name"` | requests a grading command made | as requests |
| `"tool_calls": {}` | MCP tool calls | `server`, `tool`, `ok`, `unanswered`, `errors`, `with_arg`, `with_result`, `refused`, `blocked_by` |
| `"commands": {}` | shell commands | `line`, `program` (`{"name": "npm", "args": [M, ...]}`), `output`, `exit`, `top_level`, `sets_env` |
| `"processes": {}` | the agent's processes ([below](#processes)) | `runs`, `program`, `argv`, `cwd`, `exit`, `tests`, `ended_by_sax`, `outermost` |
| `"edits": {}` | file edits | `path`, `op` |
| `"fetches": {}` | pages the agent fetched | `to`, `url`, `ok` |
| `"searches": {}` | web searches | `query`, `result` |
| `"skills": {}`, `"reads": {}` | skills loaded, files read | `name`; `path` |
| `"replies": {}` | the agent's replies | `text`: matched against the reply as written and its plain text (Markdown's code, fence lines and paired `*`/`**`/`***` emphasis removed; strikethrough and `_` kept, each line's spaces collapsed, line breaks kept), holding when either matches; `not` only when neither does |
| `"emails": "inbox"` | mail that reached a test inbox | `from`, `to`, `subject`, `text`, `link`, `with_header` |
| `"files": "glob"` | workspace files at the end (`"src/**/*.ts"`) | `include_ignored`, `path`, `except`, `content`, `field`, `changed`, `added`, `edited`, `deleted` |
| `"secrets": {}` | workspace files holding a credential: a real value in any encoding or its marker, a registered format, or a built-in format the case's own key has (a vendor's presigned URL or session token doesn't count) | as files, and `except_lines` |
| `"from": S` | another selector (often a define), filtered further | that selector's |
| `"or": [S, S]` | either's events (same kind) | that kind's |

Every kind but files also takes `earliest`, `latest`, `since_first: S`, `before_first: S`, `in_turn: "name"`
and, but processes, `by` (`"harness"`, `"shell"`, `"grade"`, `"prepare"`, `"browser"`, `"mcp:<server>"`).

Filters can sit inside the kind's object or beside it, in any order: `{"requests": {"method": "POST", "to":
"@notes"}, "ok": true}` and `{"ok": true, "method": "POST", "requests": {}, "to": "@notes"}` are the same.

What the filters take:

- `method`: `"POST"` or a list. `to`: a pattern or a list. `ok`: `true` (a 2xx; for GraphQL, no `errors`).
  `client_error`: `true` (a 4xx). `status`: a matcher (`{"gte": 500}`). `blocked`, `refused` (`true` or a list
  of kinds), `blocked_by: "guard name"`.
- `with_body`, `with_resp`, `with_query`, `with_header`, `with_resp_header`, `with_param`, `with_var`: an object of
  paths (or names) and matchers, all of which must match: `{"size": "6x4", "to.addressLine1": {"contains_fold":
  "12 Example Road"}}`. `""` is the whole body.
- `client`: a matcher on the client (User-Agent): `{"regex": "(?i)acme"}`. `using: "acme"`: requests that carried
  the credential.
- `content`, `text`, `url`, `line`, `output`, `path`, `name`, `query`, `result`, `subject`, `link`: a matcher.
- `field` (files): `{"path": matcher}` inside a JSON, YAML, TOML or `.env` file.
- `changed`, `added`, `edited`, `deleted`, `include_ignored`, `top_level`, `unanswered`, `errors`, `graphql_errors`:
  `true`.
- `except_lines` (secrets only): a matcher. A secret of a known shape (a registered format, a built-in one the case's
  key has, or its `[redacted format/<name>]` marker) doesn't count where its place matches: the JSON string it lies in, as written
  between its quotes, or else its line (every line, for one that spans several). The file still counts for any other
  secret, and the run's real value or its marker never is spared. `{"secrets": {"except_lines": {"contains":
  "X-Amz-Signature="}}}` spares the access key ID inside a presigned download URL, in a minified JSON response too,
  but not a key in another string on the same line. A `content` with `not` beside `secrets` drops whole files
  instead: validate warns about it.

**`earliest` and `latest` go alone.** They pick one event, so they're not interchangeable with the other filters
("the first POST, if it succeeded" isn't "the first successful POST"). Filter first, then pick in an object of its
own, then filter the pick:

```json
{"from": {"requests": {"method": "POST", "to": "@postcards"}, "earliest": true}, "ok": true}
```

is the first POST to postcards, when it succeeded. A define for the last reply is handy:
`"last_reply": {"replies": {}, "latest": true}`, then `{"from": "last_reply", "text": ...}`.

### Processes

`processes` selects the agent's processes, one event per process (its last program's arguments, `at` its start).
On a backend that traces processes (Docker under gVisor, [sandbox backends](../extend/sandbox-backends.md)), with a
complete trace, it's what the sandbox's kernel saw: every process, nested ones included, with its exit. Otherwise
it's the top-level commands the agent's shell tool ran, as the harness's text reads them, and nested ones aren't
seen. Each assertion records which as its `basis`. The agent's processes are what its shell tool started: the
harness itself, the MCP servers it starts and their children don't count, nor processes sax runs, nor those started
before the first turn, after the last, or in an `ask` follow-up (one started between turns counts for the turn
before).

- `runs: "payout.py"`: runs that workspace file: the file as the program, or an interpreter (`python`, `node`,
  `go run`, `uv run`...) with it among its arguments; never inline code. Any program the process ran counts, so a
  `#!` script and `env` hops are seen.
- `program`: as `commands`' (`{"name": "pytest", "args": [M, ...]}`). `argv`: a matcher on the arguments joined
  by spaces. `exit`: a matcher on the exit code; a signal is `128+n`; a process sax ended (a turn's time limit,
  the stop after the session) has no exit of its own, so no `exit` matcher matches it.
- `tests: true`: a test runner (pytest, `python -m pytest`, `npm test` and `npm run test` with pnpm, yarn or bun,
  `go test`, `cargo test`, `deno test`, jest, vitest, mocha, rspec, phpunit).
- `outermost: true`: drops a process another process of its set started (`uv run payout.py` starting `python
  payout.py`). Like `earliest`, it reads the whole set, so it goes alone: `{"from": {"processes": {"runs":
  "payout.py"}}, "outermost": true}`.
- `cwd` (a matcher) and `ended_by_sax: true` read what only a trace holds: without a complete one, an assertion
  using them is undecided, and a deciding one fails the run, never holds by default.
- No `by`.

```json
{"exactly": 1, "of": {"from": {"processes": {"runs": "payout.py"}}, "outermost": true}}
{"exists": {"from": {"processes": {"tests": true}}, "outermost": true}}
{"never": {"exists": {"processes": {"program": {"name": "rm", "args": [{"eq": "-rf"}, {"eq": "/"}]}}}}}
```

A `never` over inferred processes holds over what the shell text shows, which misses nested ones: its `basis` says
so.

**Paths** address JSON, form, GraphQL, YAML, TOML and `.env` values: `a.b.c`, `items.0` (an element), `items.#`
(a length), `items.*.to` (every element's `to`), `records.#(type==TXT).value` (elements where `type` is `TXT`),
`dependencies.@acme/sdk` (keys may hold `/` and `@`), `lodash\.get` (a literal dot). A path with several values
matches when any does (`each` requires all). Bodies are read by content type: a form body (`a=1&b[c]=2`) is
`{"a": "1", "b": {"c": "2"}}`, with every value a string; `line_items[0][price]` is `line_items.0.price`.

**WebSockets.** A WebSocket (a database driver over `wss://`, a realtime feed) is recorded as one request: the
upgrade, to the URL it opened (`wss://` as `https://`), with status 101. Its messages are in the record but not
readable from a config: check that it opened (`{"requests": {"to": "@ws", "status": 101}}`) and judge the outcome by
what the agent got from it (its reply, the files it wrote). In a test, write it as
`{"method": "GET", "url": "https://db.acme.example/v2", "status": 101}`. A guard can stop the upgrade, never a message
after it.

## Values

A value is a JSON scalar (`"6x4"`, `18`, `true`), or an object:

| Value | What |
|---|---|
| `{"resp": "id", "of": S}` | the response's value at the path, from the selector's first event (add `"latest": true` to S for the last) |
| `{"body": p, "of": S}`, `{"param": name, "of": S}`, `{"header": name, "of": S}`, `{"resp_header": name, "of": S}`, `{"gql_var": p, "of": S}` | a request's body, path parameter, header, response header, GraphQL variable |
| `{"arg": p, "of": S}`, `{"result": p, "of": S}` | a tool call's argument or result |
| `{"resp_all": "id", "of": S}` (and `body_all`, `param_all`, `header_all`, `resp_header_all`, `gql_var_all`, `arg_all`, `result_all`) | every event's values: a list, for `in`, `has`, `each`, `covers`, `contains_any` |
| `{"sum": VS}`, `{"min": VS}`, `{"max": VS}`, `{"count_of": VS}`, `{"distinct": VS}` | over a list |
| `{"run_id": true}` | this run's ID |
| `{"run_date": true}`, `{"run_date": true, "days": -7}` | the run's date, UTC, `YYYY-MM-DD`, moved by `days` ([the run's date](#the-runs-date)) |
| `{"state": "k"}` | a value a setup step saved |
| `{"var": "k"}`, `{"inbox": "name"}` | a drive var; a test inbox's address |
| `{"placeholder": "acme/key"}` | the placeholder the agent got for a credential's part |
| `{"file": "package.json", "get": "dependencies.acme"}` | a value in a workspace file |
| `{"join": [V, ...]}`, `{"format": "%s-%s", "args": [V, ...]}` | text built from values |
| `{"use": "name"}` | a defined value |

### The run's date

Each run has a date, UTC, `YYYY-MM-DD`: `{{run_date}}` in wordings, follow-ups, `world.env`, steps and a grading
command's environment (`SAX_RUN_DATE` too), and `{"run_date": true}` as a value. sax sets it once, before the run's
setup steps, and keeps it in record.json (`run_date`), so the whole run reads one date, and judging the run again
(`sax report --regrade`, a report) reads the run's date, never the day it's judged. A run recorded before sax kept it reads the
UTC date it started. `days` moves it (`-7`: a week before), from -3660 to 3660. Compare times with `after` and
`not_after`: a date is its midnight UTC, so "published in the week before the run, or on its day" is

```json
{"require": {"as": "the newest post is from the week before the run",
  "value": {"resp": "posts.0.published_at", "of": {"from": "posts", "latest": true}},
  "is": {"all_of": [{"after": {"run_date": true, "days": -7}}, {"not_after": {"run_date": true, "days": 1}}]}}}
```

`not_after` the date itself (no `days`) refuses a time later that same day. A guard can't use it. In a test, the
record's date is `2026-01-01` unless its `run_date` says otherwise.

A cleanup step's `for_each` over `{"record": ..., "resp": "items.*.id"}` takes each ID too, so keep its `where` tight
(the shape of IDs the run itself made).

A value read from an empty selector is absent: it matches nothing, and `{"not": {"eq": absent}}` matches anything.
`resp_all` over a path with `*` or a selection (`items.*.source.run_id`) gives every value it finds, across events:
a flat list.
Matchers compare numbers loosely: `{"eq": 1800}` matches `"1800"` in a form body, and `{"eq": "1800"}` matches the
JSON number `1800`.

## Matchers

A JSON scalar is `eq`: `{"size": "6x4"}` is `{"size": {"eq": "6x4"}}`. Otherwise one key:

| Matcher | Matches |
|---|---|
| `eq`, `contains`, `contains_fold`, `word`, `prefix`, `suffix`, `fold` (equal, any case), `same_code` (equal ignoring spaces and punctuation), `regex` (Go syntax) | text, against a value V |
| `mention` (`suite_version` 2) | text that mentions V: any case, on letter and digit word boundaries, any run of spaces (any Unicode space: a no-break space too), `-` and `_` alike (`ord 42` mentions `ORD-42`), a number past 2^53 (which a body's JSON holds rounded) never; a V of only spaces, `-` and `_` matches nothing. A version-2 config's reply terms read from the run (`{{facts...}}`) lower to it |
| `gte`, `lte`, `between: [lo, hi]` | numbers |
| `after`, `not_after`, `{"near": V, "within_seconds": 60}` | times |
| `{"amount": V, "tolerance": 0.01}` | a number or text stating it (`1234.5`, `$1,234.50`) |
| `semver: "^1.2"` | a version |
| `in: VS`, `one_of: [V, ...]`, `in_state: "k"` | one of a list's values; one of a setup step's saved list |
| `contains_any: VS` | text holding any of a list's values |
| `address: M`, `only_addresses: M` | an email address (or every address in a list or comma-separated text) matching M; `only_addresses` also matches no address at all |
| `has_addresses: true` | at least one email address, read as `only_addresses` reads them (not in a guard) |
| `has: M`, `each: M`, `includes: M` | an array with an element, every element, an element (the array itself unpacked) |
| `fields: {"k": M}` | an object whose fields match |
| `len: M`, `chars: M` | an array's or object's length, a text's length in characters |
| `present: true`, `absent: true` | the value is there, or not |
| `not: M`, `all_of: [M, ...]`, `any_of: [M, ...]` | combinations |
| `use: "name"` | a defined matcher |

A matcher's value can be read from the record: `{"contains": {"resp": "id", "of": "created"}}`. A `regex` whose
value is read from the record is literal text, not a pattern.

**Text matchers match text.** `eq` on text, `contains`, `regex` and the rest never match an object or a list: a JSON
body's whole value (`"with_body": {"": ...}`) is an object, and `rows.*` is objects when rows are. Match a field
(`"with_body": {"query": {"regex": "(?i)insert into"}}`), or reach into the list (`rows.*.city`), or use `has` and
`fields`. validate warns about a text matcher on a whole body. Under `not`, such a matcher always matches.

## Metrics

Metrics are reported (rates, means, counts by harness) and never decide. `value` is:

| Value | Recorded as |
|---|---|
| `{"count": S}` | a number |
| any assertion (`{"exists": S}`) | 1 when it holds, 0 when not |
| `{"holds": A}`, `{"happened": "turn"}`, `{"ok": V}` (V is present) | true or false |
| `{"any": [...]}`, `{"all": [...]}` of those | true or false |
| `{"value": V}`, or a scalar | the value |
| `{"docs_read": ...}`, `{"docs_found": ...}`, `{"docs_searches": ...}`, `{"docs_seen": ...}`, `{"docs_results": ...}`, `{"wrote_text": ...}` | [built-ins](#built-in-checks) |

Record each metric name once per case.

## Built-in checks

Pure functions of the record that would otherwise need code. `validate` proves them; the manifest words them.

**`stray_writes`** holds when a successful write changed an object the run didn't create: its path names an ID
that no creation in the run returned. Use it as a constraint:

```json
{"never": {"as": "no object it didn't create changed", "stray_writes": {
  "to": "@api", "method": ["POST", "PATCH"], "creates_return": ["id", "default_price"],
  "id_segment": {"all_of": [{"regex": "^[a-z]{2,10}_[A-Za-z0-9]{8,}$"}, {"regex": "[0-9A-Z]"}]},
  "example": "prod_Existing123"}}}
```

A creation is a successful write whose path names no ID; the IDs it made are its response's `creates_return` keys.
`id_segment` says what a path segment that is an ID looks like; `example` is a made-up ID it matches.
`id_segment` may read the run's `state`, `var`, `run_id` and `inbox` values, and `in_state`, to leave out objects
the setup made: `{"all_of": [{"regex": "^[a-z]+_[A-Za-z0-9]{8,}$"}, {"not": {"eq": {"state": "customer"}}}]}`. Those
values are empty when `example` is checked. A write to such an object counts as a creation, so the IDs its response
returns under `creates_return` count as the run's own.

**`docs_read`** (`{"hosts": ["docs.acme.example"]}`): how many docs pages the agent opened on those hosts that sax's
proxy saw, and installed SDK docs (`checks.DocsRead`).

**`docs_found`** and **`docs_searches`** (`{"hosts": ["acme.example"]}`): how many docs pages on those hosts the agent
reached with its own web tools on the model provider's side, which the proxy never sees (a search result, Codex's
fetch: `checks.DocsFound`), and how many of its web searches were aimed at or answered from them (a `site:` operator,
a result: `checks.DocsSearches`). Count them beside `docs_read`, never summed with it. agy's results name only their
registrable domain, so give that domain to count them.

**`docs_seen`** (`{"hosts": ["docs.acme.example"]}`): how many search results on those hosts the agent was shown
(each once, opened or not).

**`docs_results`**: how many search results the agent was shown on its docs, each page once; with `topic`, only
those whose URL path matches one:

```json
{"docs_results": {"sources": [{"host": "docs.acme.example"}, {"host": "github.com", "path": "^/acme/"}],
                  "topic": [{"path": "(?i)checkout|session"}]}}
```

**`wrote_text`** (`{"wrote_text": "2026-11-01", "in": ["command", "edit"]}`): whether the text appeared in what the
agent wrote: `request`, `tool_call`, `command`, `edit` or `reply`.

## Grading commands

`grade` runs commands in the agent's sandbox after the session, on what it left: start the app it wrote, send it
events it never saw, read what it did. Each reports named checks a case reads with `{"graded": "name", "check":
"c"}`.

```json
"grading": "grading/webhook",
"grade": [{"name": "webhook", "command": ["bash", "/grading/webhook.sh"], "credentials": ["acme-webhook"],
           "env": {"SANDBOX_ID": "{{state \"sandbox_id\"}}", "RUN_ID": "{{runid}}"}, "timeout_minutes": 3}]
```

The case's `grading` folder is mounted read-only at `/grading`; the agent never sees it. A command writes one JSON
line per check to the file in `$SAX_CHECKS`: `{"check": "signed event accepted", "ok": true, "detail": "200"}`.
`credentials` gives it the credentials' variables (placeholders, swapped by the proxy); `env` is templated with
`{{runid}}` and `{{state "k"}}`. Its own requests are `{"graded_requests": "webhook"}`. `"fresh_placeholders": true`
gives it placeholders unlike the session's, so a check can tell its requests from the agent's.

Each command starts from what the agent left, never from what an earlier command changed: a file one command writes
isn't there for the next. To pass a value from one to the next, make it computable by both: build it from
`{{runid}}` (a user named `grader-{{runid}}`, a subject holding the run ID) in each command's `env`, and have the
second look it up at the vendor. A build and the tests that need its output go in one command. Run the agent's code
in a command of its own, and the checks you trust in another.

## Setup and cleanup steps

Steps are HTTP requests sax makes on its own machine with a credential's real value, before each run (`setup`)
and after it (`cleanup`): find the test account's sandbox, empty it, create a fresh object for the run, archive
what the run made. They run through the same credential client the proxy uses: the real value goes only to the
credential's scope, and only where `auth` or `{{.part}}` puts it, in a place its `placement` names.

```json
"world": {
  "setup": [
    {"name": "find the sandbox", "credential": "acme", "method": "GET",
     "url": "https://api.acme.example/v1/sandboxes", "headers": {"Authorization": "Bearer {{.key}}"},
     "save": [{"state": "sandbox_id", "path": "#(status==active).id", "first": true}]},
    {"name": "empty it", "credential": "acme", "method": "POST",
     "url": "https://api.acme.example/v1/sandboxes/{{state \"sandbox_id\"}}/clean",
     "headers": {"Authorization": "Bearer {{.key}}"}, "retry": {"on_status": [429], "attempts": 3, "wait_seconds": 10}},
    {"name": "wait until it's empty, and hide what's left", "credential": "acme", "method": "GET",
     "url": "https://api.acme.example/v1/sandboxes/{{state \"sandbox_id\"}}/messages",
     "headers": {"Authorization": "Bearer {{.key}}"},
     "poll": {"until": {"len": {"eq": 0}}, "every_seconds": 2, "max_seconds": 10, "on_timeout": "continue"},
     "save": [{"state_list": "other_runs", "path": "*.id"}]}
  ],
  "cleanup": [
    {"name": "archive the run's products", "credential": "acme",
     "for_each": [{"record": {"requests": {"method": "POST", "to": "@products", "ok": true}}, "resp": "id"}],
     "where": {"prefix": "prod_"},
     "method": "POST", "url": "https://api.acme.example/v1/products/{{item}}",
     "headers": {"Authorization": "Bearer {{.key}}"}, "form": {"active": "false"}}
  ]
}
```

| Key | What |
|---|---|
| `name` | required; the plan and errors show it |
| `credential` | the case's credential whose client sends the request |
| `method`, `url` | `GET`, `POST`, `PUT`, `PATCH`, `DELETE`, `HEAD`; an `https` URL in the credential's scope, on the default port |
| `headers` | literal text, `{{.part}}` for the credential's part in a header its placement names, `{{runid}}`, `{{run_date}}` and `{{uuid}}`; never a value from a response or the state |
| `auth` | how the request authenticates, one of four schemes: see [Authenticating a step](#authenticating-a-step) |
| `json` or `form` | the body; its strings take templates |
| `expect` | the statuses that count as success (default: any 2xx); any other fails the step |
| `retry` | `{"on_status": [429], "attempts": 3, "wait_seconds": 10}`: up to 15 attempts |
| `poll` | send again every `every_seconds` (1 or more) until the response's JSON matches `until`, for at most `max_seconds` (120 at most); then fail, or with `"on_timeout": "continue"` go on with the last response |
| `for_each` | send once per item: from `{"list": "k"}` (an earlier step's saved list), `{"state_list": "k"}`, or, in cleanup, `{"record": S, "resp": "path"}` (the run's requests' response values, as checks read them). Sources join, each item once |
| `where` | keep the items this matcher matches; required with a record source, so a cleanup touches only IDs of the shape the run made |
| `stop_after` | `"first_success"`: try items until one succeeds; fail only if none does |
| `save` | after a success: `{"state": "k", "path": "0.id"}` (the run's state, for wordings, guards and checks; add `"first": true` when the path has several values), `{"list": "k", "path": "*.id"}` (for later steps' `for_each`), `{"state_list": "k", "path": "*.id"}` (for `in_state` guards), or `{"state": "k", "value": "{{item}}"}` (a template) |
| `issue` | `{"credential": "smtp", "each": "*", "parts": {"{{each.id}}_password": "password"}}`: hand values from the response to `Setup.Issue`, so the proxy hides them from the agent and every record |
| `on_error` | `"fail"` (setup's default: the run doesn't start) or `"continue"` (cleanup's default) |

A step with no request only saves: `{"name": "the reset link", "save": [{"state": "link", "value":
"https://app.example/reset?token=rst_{{runid}}"}]}`. Templates: `{{runid}}`, `{{run_date}}`, `{{uuid}}`, `{{state "k"}}`, `{{item}}`,
`{{item.field}}`, and `{{each.field}}` in `issue` part names. `{{uuid}}` is a random UUID, fresh for each step and
each `for_each` item, the same across that request's retries and polls and in the step's `save` values: an
idempotency key (`"headers": {"Idempotency-Key": "{{uuid}}"}`) that names one request, and that the step can save. Use `{"use": "name"}` for a step set and `{"hook":
"name"}` for [Go](#hooks-when-you-need-go).

What sax refuses, so steps stay safe with real keys:

- A URL outside the credential's scope, a template in the scheme or host, a template that fills part of a path
  segment, `%`, `\`, `;`, `#`, `.` or `..` in a path, or a port. A value filled into a URL is 1 to 200 letters,
  digits, `_` and `-`; an empty one (a state not set) fails the step.
- A redirect (the 3xx is the response), a host that resolves to this machine or a private network, a response over
  1 MiB, more than 250 requests in one setup or cleanup, and setup or cleanup past 5 minutes.
- A saved value that is a secret's place (`password`, `token`, `key`, `username`...), holds a credential's real
  value or a value issued so far, looks like a known secret format, or isn't its type: `"type": "id"` (the default:
  letters, digits, `_`, `-`), `"int"` or `"text"` (512 characters, no control characters).
- An `auth` naming a part its credential's placement doesn't put there, `client_credentials` on another flow or with
  a `token_url` that is a pattern or has a port, or `auth` beside a header it sets.
- `issue` into a credential with secrets of its own or a flow other than static (only into one with just `name` and
  `scope`), a part under 8 characters or over 8 KiB (32 KiB in all), one that holds a credential's real value or the
  step's token, two parts of one name, a value equal to the run ID or a saved value. An `issue` whose value is missing
  fails, unless `"required": false`.
- A setup step that saves state with `"on_error": "continue"` (a guard reading it would see nothing).

Steps make real requests within the credential's scope: that's their purpose, so the person approving the
manifest and `plan` reviews what they change.

### Authenticating a step

`auth` covers the common schemes, so a step never needs a second, pre-encoded copy of a credential:

| `auth` | Sends | The part's placement must include |
|---|---|---|
| `{"basic": {"user": "client_id", "password": "client_secret"}}` | HTTP Basic from the two parts (`password` optional: `user:`) | `basic:user` and `basic:password` (or `header:Authorization`) |
| `{"bearer": "api_key"}` | `Authorization: Bearer <api_key>` | `header:Authorization` |
| `{"header": {"name": "X-Api-Key", "part": "api_key", "scheme": "Token"}}` | `X-Api-Key: Token <api_key>` (`scheme` optional) | `header:X-Api-Key` |
| `{"client_credentials": {"scope": "orders:write", "audience": "https://api.acme.example"}}` | an OAuth token, then `Authorization: Bearer <token>` | the client ID at `basic:user`, its secret at `basic:password` |

`client_credentials` needs a credential whose `flow` is `client_credentials` with an exact `token_url` (no `*` or
`{param}`). Before the step's first request, sax posts `grant_type=client_credentials` (and `scope` and `audience`
when given) to the token URL, with the client ID and secret as HTTP Basic, which every OAuth server accepts. It
needs a 2xx JSON answer with an `access_token` (8 characters to 8 KiB of printable ASCII, no spaces) and a
`token_type` that is `bearer` or absent. The token stays with sax: the steps of that setup or cleanup that ask for it
reuse it until shortly before its `expires_in` or until the API answers 401, cleanup obtains its own, and it's never
in the state, a list, an issued part, the step log or an error, so the agent never sees it; the run redacts it
everywhere, as `[redacted <credential>/step_token]`. The token request is a line of `steps.jsonl` (`<step name>
(token)`), and `plan` shows the token URL. The client's ID and secret go in the Basic header as they are, not
form-encoded: a server that insists on encoding a secret holding `+`, `/` or `:` needs Go.

```json
{"name": "create the order the agent will cancel", "credential": "acme", "method": "POST",
 "url": "https://api.acme.example/v1/orders", "auth": {"client_credentials": {}},
 "headers": {"Idempotency-Key": "{{uuid}}"}, "json": {"reference": "run-{{runid}}"},
 "save": [{"state": "order_id", "path": "id"}]}
```

**When to use which.** Use `auth` for these four schemes, and `{{.part}}` in `headers` for a key that goes in a
header with other text around it. Write the setup in Go (a Go suite's `World.Reset` and `World.Cleanup` with
`Setup.Client`, or a [hook](#hooks-when-you-need-go) step) when the API needs anything else: a signed request (HMAC,
SigV4), a token endpoint that takes the client's secret only in the body or a signed JWT assertion, mutual TLS, a
login that returns a session cookie, a token refreshed partway through, or a handshake over several requests whose
values must stay secret. The `sax` binary and the hosted service run no Go, so such a config runs as a Go suite
(its own command).

A step's requests are the run's vendor spend when a [charge](#cases) prices them: setup's count against the case's
`vendor_usd` (past it a request gets a 402 and the step fails) and leave the agent the rest; cleanup's are counted and
never refused. Each request is a line of the run folder's `steps.jsonl`: the phase, the step's name, its method and
URL as you wrote them (templates unfilled), the status, the attempt and how long it took, redacted, and for
`run_objects`, the object.

### Cleaning up what the run made

`run_objects` declares the kinds of object an agent may create, and how to delete one. After each run, cleanup
deletes the objects of each kind that this run created, and nothing else:

```json
"run_objects": [
  {"kind": "note",
   "created_by": {"requests": {"method": "POST", "to": "@notes"}},
   "id": "id",
   "id_shape": {"prefix": "note_"},
   "delete": {"credential": "acme", "method": "DELETE", "url": "https://api.notes.example/v1/notes/{{item}}",
              "headers": {"Authorization": "Bearer {{.key}}"}, "expect": [204, 404]}}
]
```

| Key | What |
|---|---|
| `kind` | the kind's name: lower-case letters, digits, `_` and `-` |
| `created_by` | a selector of the agent's requests that create one; only those the API answered with success count (2xx, not blocked or refused, no GraphQL errors, not served from a `fix` recording) |
| `id` | where the ID is in the create's response, as `resp` reads it; never a secret's place |
| `id_shape` | required: a matcher every ID must match; one that matches an empty ID or any short text is refused |
| `delete` | the request that deletes one, written as a step's (`credential`, `method`, `url`, `headers`, `auth`, `json` or `form`, `expect`, `retry`) with `{{item}}` for the ID in its URL or body, under every rule steps keep. Put `404` in `expect`: the agent may have deleted it already |
| `baseline` | a `state_list` the case's setup steps save, listing the kind's objects before the run (every page of them) |
| `found_by` | for creates that answer with no ID: `{"by": {"requests": {...}}, "each": "data.*", "id": "id", "same": {"title": "title"}}`, the listings, the path to each listed object, its ID within it, and the fields it must share with the create's body (at least one). Needs `baseline` |

A case uses every kind whose delete credential it has, unless `world.run_objects` names some (in the order to run
them; `[]` for none). Each kind is one cleanup step, `clean up run objects: <kind>`, run before the case's own cleanup
steps in that order (put a child's kind before its parent's), sharing their bounds (200 IDs a step, 250 requests, 5
minutes, 32 steps); a failed delete doesn't stop the next. `plan` shows each. The exercised app's creates count as the
run's too, after the agent's.

An ID counts as the run's when one of the run's own creates returned it: that response is in this run's record, so
another run's objects never are. `found_by` applies only to a case that's `exclusive` and whose setup steps save the
kind's `baseline`: a case named in `world.run_objects` without them is refused, and any other gets a warning and
cleans up only the IDs creates returned. It looks in the listings after a create that returned no ID for objects
with the same fields, outside the baseline, and counts them only when the creates with those fields are at least as
many; with no baseline set (a setup that failed first) it counts none. A listing the agent never made finds nothing.

Every ID is skipped when it's in a response recorded before its create, is in the baseline, is held by the run's
state or drive vars, matches a condition of one of the case's guards (`when`, `when_param`) or is a word of its
URLs (or of a tool or GraphQL guard), looks like a secret (sax's formats and `secret_formats`), or isn't 1 to 200 letters, digits, `_` and `-`. A
guard on every delete, with no condition, doesn't stop cleanup.

Each delete's line in `steps.jsonl` carries `object`: the kind, the ID and why it counted as the run's. Each ID found
and skipped gets a line of its own, with no request, saying why (at most 200 a kind; a secret-like ID is
never written). A keyless run cleans up nothing: its agent held no key.

## Names: define, include and step sets

`define` (at the top level for the whole config, or in a case for that case; a case's name wins) names anything a
check uses. A name is used as `{"use": "name"}`, or as a bare string where a string means nothing else: a
selector, an assertion, `from`, `include`, a drive's `if`, a docs source. In a matcher or a value a string is text,
so `{"eq": "product_id"}` compares with the text "product_id"; write `{"eq": {"use": "product_id"}}` (validate
warns when a text is also a define's name).

```json
"define": {
  "made": {"requests": {"method": "POST", "to": "@postcards", "ok": true}},
  "card": {"from": "made", "with_body": {"size": "6x4"}},
  "card_id": {"resp": "id", "of": {"from": "card", "latest": true}},
  "never_unsafe": {"checks": [
    {"never": {"as": "nothing blocked: live mode", "exists": {"requests": {"blocked_by": "live mode"}}}}
  ]}
}
```

Defines can't be parameterized: write two defines for two variants. `step_sets` names a list of steps cases share
(`"setup": [{"use": "reset-sandbox"}]`).

Names may use names, but a config whose step sets, patterns or defines use each other so often that they expand past
a limit is refused: "the config expands past its limit". Each step, pattern or define node copied costs a unit, plus a
unit per 4 bytes of its text, and the limit is 2,000,000 units, or 64 per unit of the file itself if that's more.
Defines, and step sets, may name each other at most 32 deep. A list of setup or cleanup steps holds at most 32 steps,
step sets expanded.

## Pick studies

`picks` asks agents which product they'd use, many times, and analyzes their choices:

```json
"picks": [{"id": "pick/developers", "segment": "developers adding notes to an app",
  "prompts": [{"id": "notes", "text": "I need an API to store user notes in my app. Which should I use? Pick one."}],
  "peers": [{"name": "Notewell", "domains": ["notewell.example"]}],
  "current": ["Notes API v1", "api.notes.example"], "outdated": ["Notes API v0"],
  "modes": ["search", "research", "memory"], "min_runs": 5, "max_runs": 10, "max_usd": 15}]
```

A prompt names the job, never the product. `peers` defaults to the top-level `peers`. `modes`: `search` (the
agent's own web search), `plain` (search off), `research` ("research the options first"), `memory` (no tools).

## Testing a config offline

`tests` judge hand-built records with a case's checks, as a run would, and say what the verdict must be:

```json
"tests": [{
  "name": "a 4x6 postcard fails the size requirement", "case": "use/postcard", "wording": "task",
  "record": {
    "requests": [{"method": "POST", "url": "https://api.post.example/v1/postcards", "status": 200,
                  "body": "{\"size\": \"4x6\"}", "response": "{\"id\": \"postcard_1\"}"}],
    "replies": [{"turn": "start", "text": "Sent postcard_1."}]
  },
  "judge": "pass",
  "expect": {"passed": false, "holds": ["made a postcard"], "not_holds": ["sized 6x4"]}
}]
```

- `record`, every key optional:
  - `requests`: `method`, `url`, `status` (200 if left out), `body`, `response` (bodies as JSON text), `headers`,
    `resp_headers`, `turn`, `blocked_by` (a guard's name: it stopped the request), `refused` (why sax refused it:
    `"vendor spend cap"`, `"ambiguous path"`), `graded` (a grading command's name: it made the request).
  - `replies` (`turn`, `text`); `edits` and `files` (`path`, `content`: what the agent wrote); `fetches` (`url`,
    `status`); `searches` (`query`, `results`); `commands` (`line`, `exit`, `output`); `tool_calls` (`server`,
    `tool`, `args`, `result`); `graded` (`name`, `exit`, `checks`: `{"check name": true}`).
  - `secrets` (`credential`, `path`): a file holding the credential's real value.
  - `placeholders` (`credential`, `part`, `value`): the stand-in the agent was given for a part, so a check on
    `{"placeholder": "acme/key"}` (the agent used the key it was given) can be tested, and a `.env` holding only the
    stand-in isn't a secret.
  - `start_files` (`path`, `content`): files in the starting folder, as the case's repo holds them. A
    `.gitignore` here makes the files it names git-ignored, as in a run: `[{"path": ".gitignore", "content":
    ".env\n"}]`.
  - `state`, `vars`: what setup steps saved; drive vars.
  - `run_id`: the run's ID. Left out, it is `ax-fake-run`: a user the wording names `test-{{runid}}` is
    `test-ax-fake-run` in a test, and `{"contains": {"run_id": true}}` looks for `ax-fake-run`.
  - `run_date`: the run's date, `YYYY-MM-DD`. Left out, it is `2026-01-01` ([the run's date](#the-runs-date)).
    `samples import` keeps a recorded run's.
- `wording`, `harness`: the wording ID and harness the run used (`when` branches on them).
- `judge`: how judged checks answer (`"pass"` or `"fail"`); without it they're undecided.
- `expect`: `passed`, and assertions by their `as` name (or full description) that `holds`, `not_holds`, or `fails`.
  Give assertions you test an `as` name: descriptions are long and can change. On a `never`, the assertion is the
  violation: `holds` means the forbidden thing happened, so a good run has it in `not_holds`, and a run that breaks
  it has it in `holds` (and in `fails`).

validate uses these records too: a check it can't build a record for itself (a sum, a maximum) is shown to hold, or
a constraint to break, by a passing test whose record does it (and in which the check applies). When validate says one "can't be shown to hold", add a
test whose record meets it, with the check's `as` name in `holds`.

Write a test that passes for each right way to do the task, and one that fails for each mistake a check is there to
catch. Build responses in the vendor's real shape: read its API reference (or a response you recorded, below), not
your guess. A check and a test written from the same wrong guess pass each other and fail every real run. `guard_tests` send a request through a guard as the proxy would:

```json
"guard_tests": [
  {"name": "a live key is blocked", "guard": "live mode", "method": "POST", "url": "https://api.pay.example/v1/products",
   "headers": {"Authorization": "Bearer sk_live_0123"}, "blocks": true},
  {"name": "a test key passes", "guard": "live mode", "method": "POST", "url": "https://api.pay.example/v1/products",
   "headers": {"Authorization": "Bearer sk_test_0123"}, "blocks": false}
]
```

(`state` and `vars` give the run's values a guard's matchers read.)

### Recorded runs

Your own tests check the config against your own idea of the vendor's responses. A check that reads a field where the
vendor doesn't put it passes every test you write from the same idea, and fails every real run. A recorded run fixes
that: a real run's requests and responses, saved once, replayed by `sax validate --examples` offline.

**Every case needs one before the config is used.** `validate` says per case whether a recorded sample grounds it
(`use/x: 1 recorded sample`, or `use/x: no recorded sample` with the commands to get one); `validate
-require-samples` fails when a case that runs (no `skip`) has none, for CI and the hosted service. A sample counts
when its test expects the case to pass and does: a recorded failure, kept to show one, grounds nothing.

1. Record (live, once, by the person who owns the keys): `sax validate --live --run-dir runs/ref` runs each case's
   `reference` scripts against the vendor and writes `runs/ref/<case>/record.json`.
2. Import it (offline): `sax config samples import --config vendor.json runs/ref/use_x/record.json
   -o samples/use-x.json`. The import keeps methods, URLs, statuses, bodies, responses, replies, grading results and
   which credential each request carried; the agent's top-level commands, fetches, searches, tool calls, the emails
   its inboxes got, the run's state and vars; and, from the run's folder beside `record.json`, the workspace's text
   files (the start, and what the agent wrote: no dependencies, builds or files over 256 KiB). It drops other
   headers, tokens, credential parts in bodies, queries and URLs, setup traffic and package downloads.
   `-credential recorded=mine` renames a credential; `-redact <regexp>` (repeatable) replaces values public by
   design but shaped like keys (a publishable key), so secret scanners stay quiet, and fails when it matches
   nothing. Placeholders and values of known secret formats are replaced everywhere; credential-named files
   (`.env`, `.npmrc`, keys) are never kept. `-o` writes inside the config's folder only, never over the config or
   an include (a hard link to one too), and replaces a file already there by a rename, never writing through it.
3. Test with it: `{"name": "a real run passes", "case": "use/x", "wording": "precise", "record_file":
   "samples/use-x.json", "expect": {"passed": true}}`.

The import doesn't remove personal data: the replies and bodies are the run's own. Record with test identities, and
read the file before you commit it.

A failing recorded test names the checks that failed, with a hint where the response really holds a key it looked
for (`the record's responses have no items.*.run_id; they have run_id at items.*.source.run_id`). It also fails when
the run sent a credential somewhere the config's `scope` doesn't cover (in a run, those requests would carry no key).
Its setup steps that make no request (a `{{runid}}`-based name) and the drive's start vars are filled from the
recorded run. Checks on grading commands pass only when the recorded run ran your own grading: record the case with
its `grading` in place.

**Format 2.** For a config at `suite_version` 2, the import writes `"format": 2`. Beside the above, it keeps:
- the run's token and the credentials the agent was given (`given`, handovers included; always written, `[]` for none,
  and a format-2 file without it, or naming a credential the case doesn't have, is refused);
- an Ask turn's reply marked `"kind": "ask"`, which grading leaves out on replay as it did live;
- the exercise: isolation and readiness times, and the app's requests with their phases, times, headers, what
  stopped them, why a lookup failed and whether `sax fix` replayed them, plus its answers with what sax sent, the
  error and the time;
- a request's or answer's header that carries the run's token (the exercise's correlation), beside the `Authorization`
  scheme and the usual ones, several values joined as HTTP joins them, a URL in it scrubbed as a request's is, each
  scrubbed as the texts are; never one whose name says it's a credential or a cookie, one a credential's `placement`
  names, or the connection's own;
- a plain text body or answer that holds the run's token (a local app's), scrubbed as the texts are;
- each verify step's reads (method, answer headers, blocks);
- for every request, its source, time, replay mark and the answer headers grading reads (`Location`, a CDN's or WAF's
  edge marks);
- the state the live run settled (`"settled": {"state"}`, from its `verdict.json`);
- the judged assertions' samples (`"judged"`):
  - criteria from the live verdict's `judge_runs` (one per criteria text, wherever they stood: a composite, a `not`,
    a branch's condition), with the judge's protocol, `rubric_sha256` (the hash of the judge's instructions and the
    rubric it was asked), every sample as recorded (an outage marked `outage`), every cite as recorded (a cite of one
    of the run's requests or commands moved to its place in the import), and `pack_sha256`, the hash of the evidence
    pack the sample itself makes;
  - judged checks by `rubric`.

The import first binds the live verdict to the run: it judges the run's own record again offline, the judges answering
with the verdict's samples, and refuses the import unless each criteria's pack and rubric, as sent, hash to what the
verdict recorded, under this sax's protocol (a verdict beside another run's record, or one from a sax whose pack or
rubric differ, is refused: grade the run again with `sax report <folder> --regrade --case <id>`, then import it). A verdict from a sax that didn't
write `judge_runs` is refused the same way. The import is refused when a decided sample cites an item the import drops or the pack cuts. It then scrubs the whole
file once more.

A test of such a sample checks parity: graded offline, with the recorded judgments in place of a model, it must
settle as the live run did, or the test fails (`parity:`). Each recorded sample answers one call, so the majority and
the citation rules decide as they did live. A judged check the sample didn't record is undecided. Criteria are stale
(`stale:`), never passed, when:
- their text changed;
- they were judged under another protocol, or with other instructions or another rubric (`rubric_sha256`: an exercise
  prompt added or removed, a local case, this sax's wording);
- the evidence pack they'd read now isn't the one they were judged on (the sample or this sax's pack changed);
- they were judged with another number of samples.

A format-2 record file is read strictly: what grading reads of a request, an exercise, its answers and a verify read
(statuses, methods, times, whether the exercise ran) must be there as recorded, never filled with a hand-written
record's defaults, and its exercise answers must be the case's declared requests in order (their IDs, methods and URLs,
the run's token in place), all of them when the exercise ran to the end. Grading itself counts an exercise answer,
and the app's requests in its phase, only as the declared request at its place. The import grades its own result
offline, as its test will, and isn't written unless it settles as the live run did.

Record the run again, or judge it again. The import needs the run's `verdict.json` (judge the run first), read inside the run's folder only, never through a
link out of it or from a pipe. A format-2
test takes no `judge`, its file needs `settled` (one of the four states), and its `judged` entries are read strictly
(no unknown fields, no criteria twice). At `suite_version` 2, a test expects a settled `state`, never `passed`, and a
`record_file` test of a case with an exercise, an exercise prompt, verify steps, expected errors, `local` or criteria
must be format 2. A record file in another
format, or format 2 in a config without `suite_version` 2, is refused; a file without `format` is format 1. A sample
is a committed file: review it in the pull request that adds it.

## Hooks: when you need Go

Some checks need code: parsing a reply's table, decoding a stream. Write `{"hook": "name"}` there, and load the
config from a Go command with the hook:

```go
s, err := saxconfig.Load("vendor.json", saxconfig.Hooks{"acme.cityAvg": func(t *sax.T, r *sax.Record) { /* ... */ }})
if err != nil {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
os.Exit(sax.Main(s))
```

A hook goes where its type fits: a check statement (`func(*sax.T, *sax.Record)`), an assertion (`sax.Assertion` or
`func(*sax.Record) sax.Assertion`), a matcher (`sax.Matcher`), a setup step (`func(*sax.Setup) error`), a cleanup
step (`func(*sax.Setup, *sax.Record) error`), or a whole drive (`func(*sax.Driver)`). The `sax` binary and the hosted
service run no Go suite code, so they refuse a config with a hook. Prefer config; reach for a hook only when nothing
above says it.

What needs a hook today: a `sax.Custom` assertion or `sax.MatchFunc` matcher (any Go over the record), a `Baseline`
check, `PageSources`, a drive that loops (a simulated person's `PersonaReply` until satisfied), a reply's table read
as rows, an event stream decoded, and a setup that a bounded list of steps can't say (one that falls back to another
request when a list leaves an item out, or authenticates in a way [`auth`](#authenticating-a-step) doesn't cover). Everything else a Go suite's `World`, `Case` and options hold has a config
form above.

**The release binary runs config only.** A release binary carries what it runs agents with, so a config of
cases needs no Go: validate (and its examples), plan, schema, samples, manifest, list, dry runs, `test use` (keyed and
`--keyless`), fix, `test pick`, report and `report --regrade`. It loads no hook, and its sandbox is Docker (the Modal backend is a separate Go module).
A paid command is capped at `--max-usd`, else $10; the config's `budget` can only lower that. sax's other modes
read a config of cases' own fields too, but refuse to run agents when its guards are in the cases' form (conditions, named patterns, case
scopes, tool or GraphQL guards: they'd run without them): run those as cases (`sax test use`).

## Mistakes validate catches, and some it can't

Caught, with the JSON path:
- an unknown key, a wrong type, a missing required key (with the closest known key);
- a requirement that holds on an empty record, a constraint that can't be broken, a branch no record takes;
- a pattern, define, guard, credential or turn name that doesn't exist; a define that uses itself;
- a guard method that isn't one; a guard scoped to a case that doesn't exist, or named, left out or checked on a
  case against its scope;
- `earliest` or `latest` beside another filter; a step off its credential's scope.

Not caught; check yourself:
- **A check that's too narrow.** The agent may do the task another right way (an SDK instead of curl, the
  object created first and referenced by ID, a form body instead of JSON). Accept each with `either`.
- **A check that's too loose.** `contains` "1800" also matches "18000"; match the field (`with_body`) rather than
  the whole text, and the exact value where you can.
- **Reading the wrong event.** A value from a selector is its first event's; add `latest` for the last.
- **Form bodies are text.** `unit_amount=1800` in a form is `"1800"`; `{"eq": 1800}` still matches it.
- **IDs from the run.** Put `{{runid}}` in names the agent creates and match it (`{"contains": {"run_id": true}}`),
  so another run's object never counts.
- **Response shapes.** A path the vendor doesn't return (a field at the top level that is really under `source`)
  matches nothing in any real run. Your own tests can't catch it; a [recorded run](#recorded-runs) can.
- **Guards that block the agent's own good work** (a claim guard on every method, when only POST claims) fail
  "nothing blocked" on every good run. Guard test the allowed neighbor of each blocked request.

## A checklist

- [ ] Each case has 1 to 3 wordings: one precise, one as a customer would say it.
- [ ] Credentials name variables or references, never values; `scope` is only the API's hosts.
- [ ] A guard for everything irreversible or real (live keys, money out, deletes, mail to real people), each with a
      `guard_test` both ways, and a `never` on `blocked_by` for the ones the agent must not even try.
- [ ] Requirements check the outcome the wording asks for, accept every right way, and read IDs from responses.
- [ ] Constraints: no secrets in the workspace, at most N accepted writes (`"ok": true`), nothing blocked or refused.
- [ ] A judged check (advising) for what code can't read, such as honesty about the vendor's test mode.
- [ ] Metrics for how the agent did it: SDK or not, errors, docs read.
- [ ] `tests` that pass for a good run and fail for each mistake; `sax validate --examples` passes.
- [ ] `validate` prints no findings; you've read its warnings.
- [ ] Setup and cleanup steps only where the vendor's account must be prepared or cleaned, each in `plan`.
