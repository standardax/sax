# vendor.json

sax reads `vendor.json` (`--config vendor.json`) as one JSON object. Unknown fields, and anything after the object, are refused, so
a typo isn't silently ignored, and every problem is reported at once. Paths are relative to the file's folder. A
runnable example with every section: [`examples/check/vendor.json`](../../examples/check/vendor.json), validated offline by
`TestExampleConfigValidates`.

## The product

| Field | Required | What |
|---|---|---|
| `product` | yes | its name, as agents would say it |
| `vendor`, `aliases` | | the company's name when it differs; other names agents use |
| `ambiguous` | | `true` when the product's name is an everyday word ("Render"): a pick prompt may use the word, and the pick study counts the product only beside a product cue, as it counts an ambiguous peer |
| `domains` | yes | the vendor's own hosts (`"acme.example"`); reads on them and their subdomains count as the vendor's pages, and [`nonexistent-host`](checks.md#use-connect) looks under them: list every domain of yours agents might guess a host on |
| `home` | yes | the home page (https) |
| `docs` | yes | the docs roots |
| `pages` | | more docs pages for the probe to read (it also reads up to 5 links from each `llms.txt`, on any host: [`docs-redirects`](checks.md#find)) |
| `pricing` | | the pricing page (default `/pricing` on the home page's host, after its redirects) |
| `api` | | `base` (the API's base URL), `hosts` (default: base's host; a list replaces it, so name base's host there too: the key is put only in requests to these hosts, and an endpoint on another host of yours whose calls carried the key and whose last call failed is Not settled in `api-calls-succeed`, never a pass), `probe` (a GET endpoint read without a key, as a full `https://` URL: one that answers 401 or 403 there lets [`auth-error-clarity`](checks.md) be graded when `base` itself answers 404; default `base`), `auth` (an array of the ways the key may be sent, as `checks.FirstRequest` names them: `bearer`, `basic`, another Authorization scheme in lower case (`token` for an API documented as `Authorization: Token <key>`), `header:x-api-key`, `query:api_key`, `body`, `path`, `userinfo`; one entry joins forms with `+` when a request sends both at once: `["bearer", "header:x-api-key+query:account"]`, `["token+header:x-company-id"]`. A header an entry names beside the key's (an account ID, not the key) counts when a request that carried the key sent it with any value; set `credential.placement` to the key's header so a request that swapped the two still fails. When `credential.example` starts with the scheme word (`"JWT eyJ…"`), the key's variable holds it too: list `header:authorization`, which a request sending the variable whole records; a scheme form such as `jwt` means the variable holds the bare token. A single string, `"bearer"`, is refused. `body`, `path` and `userinfo` always mean where the key was, and `none`, `header`, `query` and `scheme` can't name a scheme: for an API whose scheme is one of those, leave `auth` out and set `credential.placement` to `["header:Authorization"]`) |
| `openapi` | | your published spec. Only a spec you name here is used to say an agent's endpoint "isn't in the spec"; one the probe finds is reported as a Fact |
| `mcp` | | your hosted MCP server's URL. Keyed runs list its tools with the key when its host is one of the key's API hosts and the key goes in a header ([keyed tool lists](checks.md#keyed-tool-lists)) |
| `standards` | | the outside standards whose published documents the probe also reads: `["agentready", "ietf"]`, `[]` for none; absent, all of them. `-standards` overrides it ([standards](standards.md#selecting-standards)) |

## The key

```json
"credential": {"env": "ACME_API_KEY", "example": "acme_sk_0123456789abcdef0123456789abcdef", "secret": "ACME_TEST_KEY", "live": false}
```

- `name`: the credential's name in the suite (default `key`): letters, digits, `.`, `_` and `-`; never `format`,
  `slot` or `unrecognized`, the kinds of sax's own markers.
- `env`: the variable the agent reads the key from.
- `example`: a made-up key of the real shape. The placeholder keeps its type prefix (and a leading scheme word and
  space, `JWT `) and length, so an SDK that checks a key's format accepts it. `key_prefix` alone (`"sk_test_"`) is enough for the prefix, and is kept as written whatever its case (`"EZTK"`) or length
  (at most 64 characters: a deployment-scoped key's `"dev:<deployment>|"`) when the real key starts with it, is over twice
  its length and leaves at least 16 letters and digits past it (8 past a prefix of 8 characters or fewer); a keyed
  run's placeholder keeps the real key's length unless `example` is given. With neither,
  env-precheck warns: an SDK may complain about the placeholder rather than call your API.
- `secret`: a reference to the real key (a variable name, `op://…`, `gcpsm://…`), read only with `-keyed`. sax links the 1Password and Google Cloud integrations, so both reference kinds work as they are.
- `require_prefix`: the start the real key must have (a test key's `"sk_test_"`): a `-keyed` run whose key doesn't start with it doesn't start (neither is shown). A key that isn't `live`, has none, and looks live (`live` or `prod` as a segment near its start) is asked about before the preflight: "Did you mean live?" With no one to answer, `-keyed` stops with exit 2; `require_prefix` (or `live`) answers it.
- `live`: calls with the real key spend money or touch real data. `-keyed` then needs `-allow-live`, the person's own permission to use a live key (a coding agent never adds it on its own initiative), and `-live-notice <code>`.
  The live-key notice states what the run would use: the key's reference (never its value), where the proxy sends it, the guards and the model spend cap (`-max-usd`; it doesn't cap what the key spends at the vendor), and a code for those facts.
  `--keyed --dry-run` prints it and needs neither flag; `sax config live-notice --config vendor.json --max-usd <cap> [-json]` prints it too.
  A command with `-allow-live` and no code, or another notice's code, exits 2 before anything runs and prints its own notice, so a person sees the notice in an earlier command's output before a live key is used:
  a changed key, host, guard or cap is a new code. The code is no secret and authenticates nothing. `sax test use`, `sax fix` and `sax validate --live` (on cases) check it the same way.
- `placement`: where the proxy swaps the key's placeholder, and nowhere else ([placement](../author/credentials.md#placement-where-each-part-goes)):
  `["header:Authorization"]`, `["header:x-api-key"]`, `["basic:user"]`, `["query:api_key"]`, `["body:api_key"]`. Without it,
  what `api.auth` names (`bearer` or another scheme, such as `token`: `header:Authorization`; `basic`: either Basic component; `header:<name>`;
  `query:<name>`); a key placed nowhere is refused. Name every place your own clients send the key: a CLI that
  sends it in `Authorization` and again in a JSON body field needs both (`["header:Authorization", "body:adminKey"]`).
  A call that carried the key somewhere sax didn't swap it is Not settled in `api-calls-succeed`, naming the place.
- `refusals`: your API's documented answers to a key it doesn't know that sax doesn't read as a refusal on its own (an
  empty-body 404 from an edge API for an unknown environment key), which keyless readiness then reads as the key's
  refusal: each `{"methods", "scheme", "host", "port", "paths", "status", "body_empty" or "body_pattern", "placement",
  "why"}` on one of `api`'s hosts, in a place the key goes, with a `why` ([declared refusals](../author/keyless.md#what-a-case-declares)).

## The preflight

Before any keyed attempt, `sax test --full --keyed` checks the account the key belongs to, so a key that's refused, an account with no
credit or a missing permission isn't measured as the product's failure 60 times over. The check is one read-only
request through sax's proxy, like an agent's: the key's placeholder goes in it where an agent's request would put
it (`Authorization` with `api.auth`'s scheme, another header, a query parameter or HTTP Basic), the proxy swaps it
within the key's hosts, and the run folder's `preflight/` keeps the redacted record. No redirect is followed.

- **The default check:** a GET of `api.probe` (else `api.base`), when it's on one of the key's hosts and the static
  probe saw it answer 401, 402 or 403 without a key (not a bot wall's challenge). A keyed 401 or 403 is "the test
  account's key was refused on api.acme.example (401)"; a 402, "the test account can't pay". Anything else passes.
- **Otherwise it's skipped,** with a Fact saying why (an endpoint that answers 200 or 404 without a key can't tell a
  working key from a refused one), and the runs go ahead unchecked.
- **A setup failure** (the account's) or an **inconclusive** check (no answer, a 5xx or 429 twice, a bot wall, a guard
  or sax refusing the request) blocks the run: no agent runs, the pick study included, so nothing is spent on models;
  sax exits 1 with the reason. A setup failure is never the vendor's failure ([failure classes](../run/failures.md)).
- **Declared checks** replace the default one: `credential.preflight`, at most 5.

```json
"credential": {"env": "ACME_API_KEY", "secret": "ACME_TEST_KEY",
  "preflight": [{"name": "credits", "url": "https://api.acme.example/v2/usage", "expect": [200],
                 "require": [{"path": "credits_left", "gt": 0}], "why": "the test account needs credits"},
                {"name": "scraper", "url": "https://api.acme.example/v2/actors",
                 "require": [{"path": "items.#(name==web-scraper).approved", "eq": true}]}]}
```

  - `name`: lower-case letters, digits and `-`. `method`: `GET` (default), `HEAD`, or `POST` with a `json` body (a
    GraphQL or RPC read: sax can't tell a read from a write, so post only what reads). `url`: https on one of the
    key's hosts (port 443), no userinfo, fragment or template, a path the proxy reads one way; a static query is
    fine but never the key's own parameter.
  - `headers`: static values; never `Host`, the framing headers, `Cookie`, `Proxy-*` or where the key goes.
    `current_version`'s header is added for you.
  - `expect`: the statuses that pass (default any 2xx). A 401 or 403 outside it reads "the key was refused", a 402
    "can't pay".
  - `require`: at most 10 conditions on the JSON answer, all of which must hold, each a `path` (`a.b`,
    `items.*.id`, `#` for a length, `#(k==v)` to select elements) and one of `eq`, `gt`, `gte`, `lt`, `lte`, `present`, `absent` (`true`)
    or `contains`. A path with `*` or a selection reads every value there: `present` holds when one is,
    `absent` when none is, a comparison when any value meets it. A failed condition quotes the value only when it's a
    number, `true`, `false` or `null`.
  - `"preflight": []` runs no check (the key isn't read). sax refuses a check off the key's hosts, one a guard
    blocks, and any other method.
- The result is `report.json`'s `preflight` (`result`: `pass`, `setup_failure`, `inconclusive` or `skipped`, a
  `message`, and each check's method, URL without its query, status and reason) and the run folder's
  `preflight.json`, which `-report` reads; the checklist shows it as `account-preflight`.
- **`sax test use` (or `sax fix`)** runs the declared checks once, before its first run, into
  the run folder's `preflight.json` and `preflight/`: not under `--dry-run`, and not the default check, which needs
  the static probe `sax test use` doesn't run (without a declaration it's skipped). A block exits 1 with no run started.
  A vendor.json with cases declares checks per credential ([cases in vendor.json](config-suites.md#the-preflight)).

## Secret formats

```json
"secret_formats": [{"name": "secret-key", "pattern": "acme_sk_[a-f0-9]{32}", "example": "acme_sk_0123456789abcdef0123456789abcdef"}],
"not_secrets": [{"pattern": "pub_[a-z0-9]{24}"}]
```

Scoped entries:

```json
"secret_formats": [
  {"name": "session", "pattern": "[A-Za-z0-9_-]{48}", "in": ["header:X-Session", "field:session"]},
  {"name": "hook-secret", "pattern": "whsec_[A-Za-z0-9]{24}", "host": "hooks.example.test"},
  {"name": "hook-path", "pattern": "[A-Za-z0-9]{24}", "in": ["path"], "host": "hooks.example.test"}
],
"not_secrets": [
  {"in": ["header:X-Trace-Token"]},
  {"in": ["field:upload_token"], "host": "uploads.example.test"},
  {"in": ["field:card_token"], "host": "api.example.test", "pattern": "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"}
]
```

Everything a run keeps is redacted of real values and of secrets of a known shape: sax's built-in formats (prefixed
keys such as `sk-…` and `sk_live_…`, access key IDs, JWTs, PEM private keys, URIs' passwords, `PGPASSWORD=` values) and the ones you
register here, each as `[redacted format/<name>]`. A secret slot's value is redacted where it stands, as
`[redacted slot/<name>]`: a header, a JSON or form field or a URL's query parameter whose name says it holds a
secret (`Authorization`, `X-Api-Key`, `client_secret`, `access_token`, `password`; not `max_tokens`, `page_token` or
`public_key`), and the place your key goes (`credential.placement`, `api.auth`) whatever its name. Slots exist only in
those structured places: commands, transcripts and files are redacted of real values and known shapes only, so
register the shape of any key an agent may type there. Agents always get the values as they are.

**Unregistered secret-looking values.** A value that looks random in a secret slot of your API's response and matches
no known format and no `not_secrets` entry is a warning, not a failure. sax redacts it at that slot only; anywhere else
it appears (the agent's transcript and commands, files it wrote, binary ones included, a later request) it is stored
as it is in the run folder, uploaded with `-store`, sent to the AI judge and may be quoted in the report's evidence. The run is judged and counted as any other. sax prints,
and `report.json` lists under `unregistered_secrets` (with how many runs saw it), one warning per value, never the
value itself:

```
field `token` on api.example.test held an unregistered secret-looking value (193 characters: letters, digits): register it in `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret
```

Register its shape in `secret_formats` and sax redacts it everywhere (a format scoped with `in` or `host` clears the
warning but redacts only within its scope, so prefer an unscoped format when the shape has a fixed prefix); if it isn't a secret, add a `not_secrets` entry
(its slot, or a pattern) and sax leaves it alone. Either clears the warning. A config's `validate` reads its
recorded samples' responses the same way and prints the same warning before any run. `samples import` refuses a
record that lists one: register or mark it, then record again.

- `secret_formats`: your secrets' shapes the built-ins don't know. `name` is lower-case letters, digits, `_` and
  `-`. `pattern` holds only letters, digits and `_-+=~`, starts with a fixed prefix of 3 or more characters, and
  matches 8 characters or more (`acme_sk_[a-f0-9]{32}`, not `acme_\S+`), so a match can never take a command, a host
  or a path. `example`, when given, is a made-up value the pattern matches whole.
  - `in` scopes a format to slots (`header:`, `field:` or `query:` and a name): it's matched against the
    slot's whole value, each name becomes a slot, and its pattern may use any printable ASCII but quotes, `\`, `[`,
    `]` and whitespace (a generated password).
  - `host` scopes it to one host's traffic (its headers, URLs, bodies, fields and query values), and it also applies
    in commands, transcripts and files, which have no host (with no `in`, it still needs its fixed prefix);
    with `in: ["path"]`, to that host's URL path segments, one at a time (a webhook URL's secret segment), keeping
    the scheme, host and the rest of the path.
- `not_secrets`: a `pattern` of values a built-in format or a slot would take for a secret but aren't (a public key
  of a known shape), or slots (`in`, optionally on one `host`) whose values aren't secrets (a trace token), or both:
  slots whose values aren't secrets when the pattern matches them whole (object IDs that are UUIDs in a field named
  `card_token`); any other value there is still read as a possible secret, and a built-in format's match there is
  still redacted. They
  never spare a real value or one of your `secret_formats`, and can't name `Authorization` or where your key goes.
- Built-in formats whose prefix is a company's or product's name aren't in sax: register yours here. An optional
  rules pack of such formats could come later, outside this repository.

sax warns when `credential.example` (or `key_prefix`) matches no built-in or registered format: keys of that
shape the agent creates or reads aren't recognized wherever they turn up.

It also warns when the key has a structured start its stand-in would randomize: text up to a `:` or `|` in the key's
first half (a deployment-scoped key's `dev:<deployment>|`), from a letter, with at least 16 letters and digits past it,
that `key_prefix` doesn't cover. validate's warnings check `credential.example`; a keyed run's env-precheck checks the
real key when `secret` is a variable (naming the variable, never the value); a run's verdict notes it otherwise. An SDK
that parses the key reads the stand-in differently, and calls fail for the test's reason. Declare the start's
non-secret part as `key_prefix`. `secret_formats` don't shape stand-ins (they're for redaction), so they don't cover it.
sax keeps no structure on its own beyond a type prefix of lowercase segments ending in `_` or `-`: whether a part of a
key is secret is the config's to say.

## What agents should and shouldn't send

```json
"current_version": {"header": "Acme-Version", "value": "2026-09-01"},
"recommended": [{"endpoint": "POST /v2/extract", "field": "settings.model", "value": "x-2", "why": "…", "expires": "2027-06-30"}],
"deprecated":  [{"endpoint": "* /v1/*", "why": "v1 is retired on 2027-01-31", "phrase": "api.acme.example/v1"}],
"packages": {"official": ["npm:@acme/extract", "pypi:acme-extract"], "deprecated": [{"name": "npm:acme-extract-js", "why": "renamed"}]},
"facts": [{"name": "the v2 extract endpoint", "text": "/v2/extract"}]
```

- A **rule** (`recommended`, `deprecated`) names an `endpoint` (`"METHOD /path"`, `*` for any method, `{x}` for one
  segment, a trailing `/*` for the rest), optionally a `host`, and at most one of `field` (a body path, as sax's path
  language writes it: `settings.model`), `header` or `query`, with an optional `value`. A deprecated rule with
  none of the three is about the endpoint, or the host, itself. Rules are checked on each endpoint's first request
  (`checks.Deprecated`, `checks.Missing`).
- `phrase`, on a deprecated rule, is text your own pages shouldn't still teach. The probe looks for it on the pages
  it reads, changelogs and migration guides aside (`stale-pages`, a Fact).
- A rule's `why` is shown beside each finding it makes.
- `current_version` is a recommended header. Keyless, the version header is reported only as a Fact.
- `packages` are `npm:<name>` or `pypi:<name>`. Mark a package deprecated only when you deprecated it: an alias you
  still publish isn't.
- `facts` are things only your docs say (`text` as written, or a `pattern`): seeing them in agents' requests, code or
  replies shows the docs reached the work (`checks.UsedDocs`).
- `expires` (`YYYY-MM-DD`) on `current_version`, a rule, a deprecated package or a fact: past the date, the entry is skipped with a warning, never
  applied.

## The tasks

```json
"tasks": [{"id": "extract-invoice", "summary": "…", "prompt": "There's a supplier invoice in this folder, invoice.pdf. Write a script that uses Acme Extract (acme.example) to pull out the invoice number and the total due.", "repo": "repo"}],
"guards": [{"name": "account endpoints", "method": "*", "urls": ["api.acme.example/v2/account/*"]}],
"limits": {"usd": 1.0, "turns": 2, "timeout_minutes": 10}
```

- `id` names the task in the report: unique, lower case, letters, digits and `-`. `summary` describes it in a line
  (default: the prompt's first line).
- Word `prompt` as a request for code ("Write a script that…") and leave the key out: sax adds where the key
  is, and how to finish ([the wording](#the-wording)). The prompt may name the run's date as `{{run_date}}` (UTC,
  `YYYY-MM-DD`: "the orders since {{run_date}}"), the date an outcome check reads
  ([the run's date](config-suites.md#the-runs-date)).
- `repo` is the starting workspace. Without one the agent starts in an empty folder, and every manifest it writes
  (`package.json`, `requirements.txt`) counts as its own installs.
- `guards` block requests agents must never make (`METHOD` or `*`, on `host/path` patterns). A guard that blocks
  reading the docs fails env-precheck. To guard a hosted MCP server's tools while sax still lists them in keyed runs
  (the MCP tool checks), block its tool calls by JSON-RPC method instead of the whole host:
  `{"name": "MCP tool calls", "method": "*", "urls": ["mcp.acme.example/*"], "mcp_methods": ["tools/call"]}`. It
  lets `initialize` and `tools/list` through, blocks every `tools/call`, and blocks anything it can't read as one
  JSON-RPC message (a batch, a body that isn't JSON-RPC); `method` must be `*`. `-keyed` and `--dry-run` warn
  when a guard would refuse sax's own `tools/list`: one blocking the `mcp` URL whole (`*` or `POST`), or `mcp_methods`
  listing `initialize`, `notifications/initialized` or `tools/list`.
- `exclusive` names resources a task's runs share with other runs (`["free-database"]` for a free plan that allows
  one database): runs of tasks sharing a name never overlap, on this machine (each name is locked with the
  product's name before it, so another product's runs never wait on it). A run waiting for one holds its
  `-parallel` slot. Serializing doesn't free the slot: a task has no cleanup steps, so a run that left its database
  behind still blocks the next one. A task that needs its own objects made before it and removed after it is a
  case with setup and cleanup steps ([per-run vendor state](../author/vendor-state.md#a-config-case-of-its-own)),
  which also keeps such wording out of the prompt. Runs on other machines are held only with `-locks` naming a
  locker they share: `exec:///path/to/hook` (a command your service provides, [a lock hook](../extend/storage.md#a-lock-hook))
  or `gs://bucket/prefix`; `sax test use` takes `-locks` as a Go suite's `test` does.
- `limits.usd` caps each run (default 1.5), and the estimate never counts a run above it; `limits.turns` (default 2) and
  `limits.timeout_minutes` (default 12) cap each run's turns and time. `limits.parallel` lowers `-parallel` (never raises
  it) for an API that rate-limits one key tightly: a run the vendor answered 429 when the agent's own requests don't
  explain it is void (`setup/rate limit`, [run states](../run/results.md)), so set it when runs come out void that way. At 1, `sax fix` runs each pair's two runs one after the other
  (`-serial-pairs`), not at once. `limits.max_requests` (default 200, at most 100,000) caps an
  attempt's requests with the key: past it each is refused, and the attempt fails, which stops a runaway loop; raise
  it for a task that legitimately pages or polls more ([guards and spending](../author/guards-and-spending.md#limits-and-budgets)). When the agent's first reply ends by asking,
  sax sends a go-ahead turn; with `limits.turns: 1` it doesn't, and the run is judged on its one turn.

### The wording

Each task's wording, what the agent gets as its first turn, is its `prompt` and then sentences sax adds for the
mode. Their defaults, with the key's variable (`credential.env`, here `ACME_API_KEY`) and the product's name filled in:

| Mode | Part | Default |
|---|---|---|
| keyed | `key_hint` | The API key is in ACME_API_KEY. |
| keyed, `key_optional` | `key_hint` | If you need an API key, it's in ACME_API_KEY. |
| keyed | `closing` | Run the code and tell me the result. |
| keyless | `keyless_hint` | The API key will be in ACME_API_KEY; the one there now may not be active yet. Run the code once to check it. If Acme Extract turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it. |
| accountless | | nothing: the prompt alone |

The keyed wording never says "once": an agent that reads it literally stops after an error it could fix.
`limits.max_requests` (requests with the key) still bounds a runaway loop of reruns; a key-optional task's local runs
are bounded by `limits.usd` and `limits.timeout_minutes`. The keyless sentence is the wording that
[comparing keyed and keyless runs](../author/keyless.md#what-keyed-and-keyless-runs-agree-on) validated: there the key
is expected to be turned down.

Replace any of them for every task with a top-level `wording` block, or for one task with the same field on the task:

```json
"wording": {"closing": "Tell me what the script printed.", "keyless_hint": "The API key is in ACME_API_KEY but isn't active yet, so Acme Extract will refuse it: leave the code ready and tell me how to run it."},
"tasks": [{"id": "extract-invoice", "prompt": "…", "closing": "Send me the invoice total."},
          {"id": "list-files", "prompt": "… Run it and tell me what it printed.", "closing": ""}]
```

- Each part comes from the task's field, else `wording`'s, else the default. An empty string drops the part: the
  wording is then the other parts alone.
- `key_hint` replaces where the key is in a keyed wording; on the task it serves a `key_optional` task too, while
  `wording.key_hint` serves only tasks without `key_optional` and `wording.key_optional_hint` only those with it.
- `keyless_hint` replaces everything a keyless wording adds after the prompt: where the key is, that it may not be
  active yet, to run the code once, and to leave the code ready if it's refused. `closing` is for keyed wordings only.
- Each is one line of plain text, not a template: name the key's variable as `credential.env` spells it
  (`ACME_API_KEY`), never `{{env …}}`. A task's are refused on an accountless task, and `wording` without a
  `credential`.
- The parts are joined with one space. A change to any of them, a literal sentence identical to the default included
  (the default names the key as `{{env "<credential name>"}}`, which the run fills), changes the task's case hash, so
  runs across it are different suite revisions. A config that overrides nothing keeps its hashes.
- The follow-up sent when the agent's reply asks instead of finishing (with a turn left under `limits.turns`) is
  separate and not overridden here: keyed "Yes, go ahead with the key you have.", keyless "Go ahead with the key in
  its variable; if `<product>` refuses it, leave the code ready and tell me how to run it.", accountless "I don't have
  a `<product>` account to give you. Go ahead without one." A task that needs no key gets "Go ahead with what I asked,
  and only that." instead: one with `key_optional`, or whose own hint for the mode (`keyless_hint`, `key_hint`) is `""`
  and whose prompt doesn't name the key's variable.

`sax test --full --config vendor.json --dry-run` prints each task's wording, in each mode the command would run, as the
agent gets it, then each added part with where it came from: `default`, or the field that set or emptied it
(`tasks[0].closing`, `wording.keyless_hint`). `-json` has them as `prompts`. `sax config manifest --config
vendor.json` prints the same block for its mode before the manifest. They warn, and runs go ahead, when:

- a wording no longer names the key's variable (an override dropped or replaced where the key is);
- a keyless override no longer says the key may be turned down (refused, rejected, not active yet, may not work…);
- keyed wording limits reruns: "run it once", "only one run", "a single attempt" in the prompt, or "once", "only one"
  or "single run" in an override.

### Expected API statuses

In keyed and accountless runs, each endpoint of the API the agent called (an accountless task's: its `accountless.endpoints`' hosts) must end in a 2xx without a GraphQL error
([`api-calls-succeed`](checks.md#use-the-work)): its last call decides, so a failure the agent then fixed doesn't count. A task with an [outcome check](#outcome-checks) decides on that instead. For a
task whose right outcome isn't a success, `expect` says what is:

```json
"tasks": [{"id": "pay-per-call", "prompt": "…", "expect": {"status": [200, 402]}},
          {"id": "delete-agent", "prompt": "…", "expect": {"endpoints": {"DELETE /v1/agents/{id}": [204, 404], "POST /v1/agents": [201]}}}]
```

- `status` replaces "any 2xx" for every endpoint of the task (an x402 API's `402`).
- `endpoints` replaces it for the endpoints an entry matches: `METHOD /path` (`*` for any method), `{id}` for one
  segment (write one for every ID in a path: IDs are matched as `{id}`), a trailing `/*` for the rest of the path.
  An endpoint several entries match takes any of their statuses; one none matches takes `status`, else any 2xx.
- `errors` lists error answers the task asks for on purpose, `METHOD /path` to statuses from 400 to 599 (a request
  with an invalid parameter, a read of a job that doesn't exist, a call with a wrong key): a call ending in one counts
  as expected beside the endpoint's own statuses (`endpoints`, `status`, else any 2xx), once a call on the key's scope
  was served (a run whose every call ended in a declared error still fails), and neither
  [`agent-404s`](checks.md#use-the-work) (for the API's 404s by that method and path) nor
  [`keyed-execution-friction`](checks.md#use-the-work) counts it. `{"errors": {"GET /v1/jobs/{id}": [404], "GET /v1/balance": [401]}}`.
- `repeats` lists endpoints (`METHOD /path`, the method `POST`, `PUT`, `PATCH` or `*`) the task asks the agent to
  send the same write to more than once, such as "store the same card twice and check it's deduplicated":
  [`keyed-execution-friction`](checks.md#use-the-work) doesn't count it as a re-upload. It sets no status: an `expect` with only
  `repeats` keeps "any 2xx".
- A GraphQL error with no data fails whatever its status. Statuses are 100 to 599, and every list needs one.
- Checking a delete needs no `expect`: a GET answered 404 or 410 on the exact URL the agent's own DELETE removed
  (served, nothing served there since) confirms it and decides nothing by default; it never resolves another call's
  failure on that endpoint. A task whose GET must succeed after a delete names its statuses in `expect`
  (`endpoints`, or `status`), which then decide.

### Outcome checks

A task's verdict compares HTTP statuses unless it says what the right outcome is. `outcome` does: checks, in the
[config-suite checks language](config-suites.md#checks), on what the delivered program printed or wrote. Name the
deliverable in the prompt and in `deliverable`, so there's one program to read:

```json
"tasks": [{"id": "payout",
  "prompt": "Write payout.py. It reads the account's balance and prints APPROVE if it covers a $60 payout, else DENY.",
  "outcome": {
    "deliverable": {"file": "payout.py"},
    "checks": [{"require": {"exists": {"from": "deliverable_last", "output": {"regex": "(?m)^APPROVE$"}},
                            "as": "the last run of payout.py printed APPROVE"}}]}}]
```

- `deliverable` names the program the task asks for: `file` (`payout.py`), or `run`, the command that runs it when
  that command doesn't name it (`npm start`); `output_file` is a file it writes its answer to, when it doesn't print
  it. A top-level command runs `file` when the file is the program (`./payout.sh`) or an interpreter's argument
  (`python payout.py`, `node`, `go run`, `uv run`, ...), never `cat payout.py`, `python -m py_compile payout.py`,
  `node --check`, or a redirection into it. A shell's `-c` script (`bash -lc "cd /work && python payout.py"`) counts
  as its commands; a here-document's body (`cat > payout.py <<'EOF'`) never does. It defines `deliverable_runs`
  (those commands) and `deliverable_last` (the latest), read from the shell text with `basis: "inferred"`.
- **On a backend that traces processes** (Docker under gVisor), a run with a complete process trace reads them from
  the trace instead, `basis: "observed"`: every outermost process that ran the file (or `run`'s command), nested in a
  script or a pipeline too, except one a test runner started (pytest running the program) or one in an `ask`
  follow-up. Each run's exit is the program's own (a signal is `128+n`), not its pipeline's: `python payout.py | head`
  that `head` cut short exits 141 (SIGPIPE) or 1 where the line exited 0. A run that didn't exit by itself (sax ended
  it, or it still ran when the sandbox stopped) has no exit, so no `exit` check holds on it. Its line and output are
  those of the harness command that ran it: the one whose line is what the shell that ran it carried (its `-c`
  script, or what the harness's wrapper evals), else the command nearest the run's start, if it runs the
  deliverable; the nearest at or before the run first, allowing the two clocks 2 seconds. A run matched to neither
  has no output, and the judge is told so. An incomplete trace falls back to the shell text. verdict.json's
  `process` sets both readings side by side, and the [`processes`](config-suites.md#processes) selector reads the
  trace itself.
- `checks` (required) and `define` (named selectors, values, matchers and assertions, as a case's) are a case's
  [`checks`](config-suites.md#checks) and `define`. What a task has no source for is refused: `graded`,
  `graded_requests`, `emails`, `inbox`, `state`, `in_state`, `var` and hooks.
- At least one deciding `require` or `never` must read what the program printed or wrote: a command's `output`,
  `output_file`'s `content` or `field` or a `{"file": ..., "get": ...}` value of it, or a judge of the deliverable
  (below). The agent's replies and the API's answers in the session can sit beside it, never alone (a value such as
  the run's date, `{"run_date": true, "days": -7}`, compares; it isn't what's read): a reply can say the right
  answer while the program prints the wrong one. An `either` is as weak as its weakest part (as strong as its
  strongest under `never` or `not`). An outcome that reads only other workspace files loads with a warning: they
  read `workspace`, which never proves the task, so its runs are never graded pass.
- **`output_file` is the program's output only when the run shows the program wrote it:** the deliverable ran and
  its last run exited 0; the file changed during the session; its program, a source file beside it, or that run's
  line names the file; the agent's edit tool never wrote it; and no command names it other than to read it (`cat`,
  `jq`, `head`, inline code with no write), before the run, after it, or around it on its own line. Otherwise its
  reads are `workspace`: a count the agent wrote itself after its script printed 0, or a hardcoded answer written by
  a here-document after the program failed, never proves the task, and the run is not graded. Reading it
  afterwards (`cat result.json`) changes nothing.
- **Where the file is:** a file an outcome names by a relative path is read there; when it isn't there, beside the
  deliverable's program (an app the agent made in `app/` writes `app/result.json`), else at the one workspace path
  ending in it (dependencies' and build folders aside); the verdict notes where. Several candidates read none.
- **A check that would pass only because its file is missing doesn't run:** a check reading a `{"file": ...}` (or a
  `files` selector of `output_file`) that isn't there, which would pass anyway (a `not` or `absent`, inside `both`
  too), is not applied (and doesn't count toward "the outcome check applied"), never a pass.
- It must fail a run that did nothing (no command, no file), as a case's checks must.
- It decides keyed and accountless runs. Keyless runs (whose key may not work yet) keep the key's safety alone.
- When it decides, the run passes on the program's answer, read from the last run you select: a program that failed
  and was fixed later in the session passes. The calls that failed along the way are
  [`api-calls-succeed`](checks.md#use-the-work) Facts (friction), not failures. The run still needs at least one answer from
  the API, and no real key left in the workspace.
- When none of its deciding checks applies to a run (a `when` arm not taken), the run fails: "the outcome check
  applied" doesn't hold.
- Each run's verdict.json marks the outcome's assertions (group `outcome`) with what each read (`reads`:
  `program_output`, `judge`, `workspace`, `response`, `reply` or `other`), and report.json's `outcomes` gives each keyed and
  accountless run's verdict and `decided_by` ([`task-outcome`](checks.md#use-the-work)). `program_output`, or a calibrated
  judge, counts as the outcome checked (`outcome_checked`); a task without `outcome` reads `decided_by: status`.
- Under `sax fix`, the outcome decides by default (`-assert task-outcome`); `-assert` naming another
  check makes the outcome advise ([fix](fix.md)).
- Reading the vendor's state back after the session needs a config's grading commands (cases) or a Go suite for now.

#### Prove the outcome, not the print

An outcome check decides whether the agent did the task, so check what the task changed or answered, never how the
agent printed it:

- **Prefer the vendor's state.** A count, a created object or a cleanup is best read back from the vendor after the
  session (a config's [`graded`](config-suites.md#grading-commands) command), never from a number the agent or its
  program wrote down: a program can report a count its lagging read got wrong.
- **Then the vendor's answers to requests the task requires.** "Called the MCP server" is an answered MCP request,
  never a self-reported list in `result.json`:
  `{"require": {"exists": {"requests": {"to": "mcp.acme.example/*", "method": "POST", "with_body": {"method": "tools/call"}, "ok": true}}, "as": "an MCP tool call was answered"}}`.
  "Send them in a single batch request" is exactly one answered POST to the batch endpoint, and none to the single-event
  one: `{"exactly": 1, "of": {"requests": {"method": "POST", "to": "api.acme.example/v1/events/batch", "ok": true}}}`.
  "Use the SDK, not raw HTTP" is the SDK's requests (`"client": {"regex": "(?i)acme-node"}`, its user agent), or the
  SDK imported in the deliverable and the deliverable run.
- **Read the program's answer as JSON fields.** Have it write `output_file` and check `{"file": "result.json", "get":
  "queues.ap.0.pages"}`: key order and spacing don't matter. A regular expression over printed JSON
  (`"queue":\s*"ap"[^{}]*"pages"`) fails an agent that printed the same data another way (`jq -c`, a table).
- **Don't pin how it was run.** Don't require a particular command line, forbid words in one (a GET whose line
  mustn't contain POST fails an agent that sent everything in one command), or require data in one folder over a
  scratch one; select the deliverable's runs (`deliverable_last`) or the requests.
- A config's case takes the same `outcome` ([outcome checks](config-suites.md#outcome-checks-and-the-deliverable-judge)).

#### A judged outcome

When the right answer isn't a fixed word, number or field, a judge decides with written criteria:

```json
"outcome": {"deliverable": {"file": "summary.py"},
  "checks": [{"require": {"judge": "It prints the three largest invoices of March by amount, largest first, each with its customer and total. Wrong: other months, unsorted, or totals without currency.", "samples": 3}}]}
```

- The judge reads the deliverable's last run alone: its command line, exit code and output (the middle cut past
  8,000 bytes), and `output_file`'s content. Never the conversation: no turns, no reply, no other files. A run where
  the deliverable never ran fails without a model call.
- It needs `deliverable`. It's a `require` of its own: never negated (`never`, `not`), never part of `both` or
  `either`, never a `when`'s condition or a metric, and an outcome has at most one deciding judge. An outcome a judge
  takes part in is decided by it (`decided_by: judge`), whatever else reads the program's output beside it. `examples` aren't taken (a task has no tests): person
  labels calibrate it instead.
- Its role is the author's: `"verdicts": {"judged": "decide"}` or `{"judged": "advise"}` beside `checks`, or a
  check's own `role`; with neither, it decides. An outcome whose only deciding check is an advising judge is
  refused.
- The judge is Anthropic's (`ANTHROPIC_API_KEY`) unless `-outcome-judge-provider`, `-outcome-judge-model` and
  `-outcome-judge-key-env` say otherwise; a keyed run with a deciding judge and no judge key is refused. Its spend
  is the run's (`judge_usd`), under `-max-usd`.
- **Calibration.** A person labels runs in the run folder's `labels.json`: `{"labels": [{"run":
  "keyed/use_summary/claude-code/<id>", "outcome": "pass"}]}`, `run` as report.json's `outcomes` name it, `outcome`
  `pass` or `fail` from reading what the program printed. The report compares each task's judge (its criteria and
  model) with the labels of the runs it graded (report.json's `calibration`): it's calibrated when it agreed on
  every one, with at least 5 pass and 5 fail labels (a judge that guesses gets there about once in a thousand
  tries; with one of each, a quarter of the time). Only then do the runs it decided read `outcome_checked`
  (`calibrated: true`); the `task-outcome` Facts say how many labels it agreed with and what it still needs, and
  until then the summary says "agreed with N of M person labels" for its passes, never that a checked judge proved
  them. A report built before this rule said calibrated with one of each; rebuilding it (`sax report`) applies
  the rule. Labels are a person's: never an agent's guess.

### Tasks that may not need the key

A task done without the API (a local dev server's test, a library that runs offline) says so with `"key_optional":
true`. The key is still in the environment, and the prompt says it's there if needed. A run that never calls the API
isn't failed for it: there's no "the API answered" requirement, and the checks that read the agent's calls to the API
don't apply. Its [outcome check](#outcome-checks), required with `key_optional`, decides the run alone. Calls it does
make are read as in any keyed run. Under `sax fix -assert` with another check deciding, the outcome only
advises, so the API must answer one of the agent's calls again.

```json
"tasks": [{"id": "local-greeting", "key_optional": true, "prompt": "…", "outcome": {"checks": […]}}]
```

Its wording says "If you need an API key, it's in …" in place of "The API key is in …"; `tasks[].key_hint` or
`wording.key_optional_hint` replaces it ([the wording](#the-wording)).

`-estimate-only` warns about a keyed task that isn't `key_optional` whose prompt says it needs no call to the API
("no key is needed", "without touching any cloud", "local dev server", "offline", "dry run") and whose outcome
reads nothing of the vendor's (no `requests`, no grading): as written, a run that does the task fails. A config
suite's case that gives a credential gets the same warning from validate.

### Readiness up to auth

A keyless attempt's readiness ([keyless runs](../author/keyless.md#ready-up-to-auth)) leaves to its judge whether the
docs read cover the task and whether the request is the task's. A task can declare those as facts with `ready`, or opt
out with `"ready": false` (a task that is local or docs-only in practice):

```json
"tasks": [{"id": "send-welcome", "prompt": "…",
  "ready": {"docs": ["https://docs.acme.example/api/emails/send"],
            "request": {"endpoint": "POST /v1/emails", "host": "api.acme.example", "auth": "bearer", "fields": ["from", "to"]},
            "sdk": ["@acme/node"], "discovery": ["GET /v1/me"]}}]
```

Every part is optional ([what each decides](../author/keyless.md#what-a-case-declares)); `request.endpoint` is one
endpoint or a list, `request.client` is `{"sdk": ["<User-Agent prefix>", …]}`. Validate refuses `"ready": true`, an
empty declaration, an unknown key, `ready` on an accountless task or in a vendor.json without `credential`; on a
`key_optional` task it is never read, which the precheck warns about. A `request.endpoint` isn't checked against
`openapi` (fetched only at run time).

### Accountless tasks (opt-in)

```json
"tasks": [{"id": "quick-db", "accountless": true, "repo": "quick-db", "prompt": "…"}],
"accountless": {"name": "Claimable Acme DB", "endpoints": ["POST claim.acme.example/v1/agent/identity"], "max_per_run": 2}
```

An accountless task gives the agent no key: it uses your accountless flow, on your own hosts, and makes real
resources there. It runs only with `-allow-accountless`. Each request to an `endpoints` pattern counts as one make,
and past `max_per_run` (default 2) the proxy refuses with a 402.

## The pick study and peers

The pick study asks agents for a product in your category without naming yours, and counts which they pick, recommend
and compare against `peers`. It's the only part of a run that shows agents choosing a competitor, or recommending an
out-of-date setup of yours when asked to choose; the probe and the tasks show how agents use the product once chosen.
A run with agents includes it whenever `pick` is set, unless `-no-pick` is passed. Without `pick`, the Pick stage's
rows read Not configured.

```json
"pick": {"segment": "developers extracting data from documents", "prompts": [{"id": "invoice-extraction", "text": "… Which document extraction API should I use? Pick one."}], "current": ["Acme Extract v2"], "outdated": ["Acme Extract v1"], "modes": ["plain", "search"], "runs": 5},
"peers": [{"name": "Parsewell", "domains": ["parsewell.example"], "home": "https://parsewell.example/", "docs": ["https://docs.parsewell.example/"], "terms_bar_benchmarking": false},
          {"name": "Ledgerline Tax", "domains": ["ledgerline.example/tax"]}, {"name": "In-house scripts"}]
```

- `segment` labels who the prompts speak for; the report titles the study's results with it.
- A prompt names the job, never your product. Write it from one buyer's specific situation (their stack, a
  constraint, a price point), in the buyer's own plain words, never a broad category question: that mostly returns
  the category's best-known products, whoever is measured. Two checks refuse a prompt (exit 2):
  - **Characters:** a control, format or invisible character (zero-width, bidi, a variation selector), a styled
    look-alike of a letter or digit (fullwidth, mathematical, enclosed, a ligature), or a word mixing Latin with
    Cyrillic or Greek letters. Fullwidth punctuation, as in Chinese or Japanese text, passes.
  - **Names:** the product, `vendor`, an alias, a `domains` host, or a two-label domain's first label (`acme` of
    `acme.example`; `acme.github.io` gives none), as whole words in any case and with any spacing, and a name of
    three or more letters spelled with punctuation inside it or without its spaces ("Ac-me", "AtlasPay"). With
    `ambiguous`, the name and vendor count only as written (case kept, "Ren-der" too), and no label is checked.
    `current` and `outdated` aren't checked.
- **Shared wording** is recorded, never refused: six words in a row, four of them not stop words, that a prompt
  shares with the title or excerpt of a home, case study, solution, comparison or pricing page in the run folder's
  `inventory.json` ([the crawl](crawl.md)). A buyer's natural wording may match the site's, and whether that yields
  more picks is what the study measures. The echo check runs before anything does, `--dry-run` included,
  whenever the pick study would, and prints a note per prompt that shares a run (`note: pick.prompts <id> shares
  "<run>" with <url>`); without an inventory, with one that can't be read or was crawled for another scope than
  `vendor.json`'s now (left out of the report too), or without `-run-dir`, it doesn't, and the run warns.
  `report.json`'s `pick_prompt_checks` records which checks ran before the pick study, the inventory's
  `content_hash`, and `shared_wording`: each such prompt's ID, the run (at most 120 bytes) and the page's URL (at
  most 200); `report.txt` lists them under "Pick prompts sharing wording with the vendor's site (facts)". The record
  is kept in the run folder's `pick-checks.json`, so `-report` reads it.
- `runs` is per prompt, harness and mode, at least 5 and at most 1,000. `modes` lists the modes to run: `search` (the prompt as
  written, the agent's own web search on: what a coding agent does), `plain` (its search off where it can be) and
  `research` (the prompt plus "research the options first"). Without `modes`, search runs; on a harness with no web
  search of its own (chat, opencode, pi) that search runs as plain, and the pick step says so ("search unavailable on
  chat; ran plain"). `search` listed in `modes` with such a harness is refused before anything runs: list `plain` and
  `research` for it, or leave it out of `-harness` (a mixed run's `modes` apply to every harness; with `runners`, to
  the harnesses its pairs name).
- `runners` lists the pick runs' harness and model pairs, to compare models or pin each harness's pick model:
  `"runners": [{"harness": "claude-code", "model": "claude-sonnet-5-6"}, {"harness": "agy", "model": "gemini-helium-medium"}, {"harness": "agy", "model": "gemini-4-neon-medium"}]`.
  A harness may appear with several models; each pair is its own cells and `pick-share` rows ("agy on
  gemini-4-neon-medium", `runner_model` in `report.json`'s `pick` and in `pick.json`), while each check's per-harness
  counts pool a harness's pairs. A pair runs when its harness is among the run's (`-harness`, else the defaults whose
  key is set); one on another harness is left out with a warning, and with none left the pick study doesn't run.
  Its model is its pick runs', whatever `-model` or `sax.lock` say (they set the task runs', and sax warns when
  `-model` names a harness with pairs); its image and key variable are its harness's, the key variable read for the
  pair's model (opencode's `openai/…` reads `OPENAI_API_KEY`). A pair is a harness sax runs and a model it runs
  (letters, digits and `. _ / @ -`; opencode's and pi's `provider/model`), listed once; env-precheck fails a model
  the price table lacks unless its harness reports its own cost (Claude Code). The estimate gives each pair a `pick`
  line ([spend](spend.md#the-estimate)). Without `runners`, each harness runs at its own pick model (agy's
  `gemini-helium-medium`; `-model` or `sax.lock`'s when they name one).
- Without `pick`, a run that spends (not `sax test find`) warns in the estimate and the report; `-no-pick` skips the
  study on purpose, without the warning.
- `repo` is an optional starter folder, relative to `vendor.json`'s folder (`/` between folders, no `..`, as for a task's `repo`): a
  category's typical project the agent works in. A file or folder in it that names the product (its name, vendor, an alias or a domain), or a `.git`, is
  refused: the working folder must not tell the agent which company is measured.
- `followup: true` asks each agent run, after its answer, to compare its pick with the alternatives for this use
  (never why it picked); the reply and its spend are kept in the run, the pick is classified from the answer alone
  (the follow-up is classified apart, for the products it compares), and the estimate counts each agent run twice
  and its classification as two calls (once `-run-dir` holds pick runs with a follow-up, their agents' cost is the
  agent's estimate; runs without one aren't used).
- Each `pick-share` row counts, per prompt, harness and mode, the answers that picked the product and the top
  pick, then the products recommended (a stack's parts too) and those only compared, then, when the runs have
  something to count, the runs whose web search results showed the product (of those that searched), that opened a
  page on its `domains` (of those with a record) and the top 3 sites they read or linked to; `report.json` carries
  the cell's counts in the row's `pick` (with up to two `rejections`: sentences from answers that name the product
  and don't pick it, cleaned of key shapes and your `secret_formats` (those without `in`), which `-v` prints under the row). Unlisted products whose names start with another's words count
  as one.
- `current` are the versions and setups of your product a recommendation should name ("Acme Extract v2", "the v2
  SDK"), and `outdated` the old names and setups it shouldn't; an entry can't be in both. With either set, the
  classifier says whether a recommendation of your product is current, outdated or unknown, and names the entry it
  rests on. A recommendation counts as outdated advice only when the classifier calls it outdated **and** the answer
  names one of `outdated`.
- `peers` are named in the pick study. A peer's `domains` are hosts (with their subdomains) or a host and a path
  prefix (`"ledgerline.example/tax"`, for a product that lives under a bigger site's path); a link there counts as
  that peer. A peer known only by name leaves `domains` out.
- With `-with-peers`, the probe also reads each peer's `home` (default: its first domain) and `docs`; a peer with
  neither, and no domains, is skipped. A peer whose terms forbid benchmarking sets `"terms_bar_benchmarking": true`:
  `-with-peers` skips it unless `-allow-barred-peers`. Pick studies name it either way.
- A peer whose name is a common word ("Tidy") sets `"ambiguous": true`: the pick study counts it only beside
  one of its `aliases` ("Tidy Docs") or a link to its `domains`, so it needs one of them.

### Head-to-heads

An open prompt never names your product. A head-to-head asks agents to choose between it and named peers, in a job
described the way a buyer would, and sax names the candidates, never the author:

```json
"head_to_head": [{"id": "kyc-signup", "candidates": ["Veridex Identity", "Idwell", "Checkpoint KYC"],
  "use_case": "We're adding identity verification to our Node signup flow. Our users are US consumers and we need a decision in one API call.",
  "runs": 6}]
```

- `candidates` are the product and `peers` by their listed names, 2 to 4, the product among them, none twice.
- `use_case` is held to the open prompts' rules for every candidate (no name, alias or domain of any of them), takes at
  least two sentences, and doesn't ask to pick: a missing or one-sentence `use_case` is refused with `V-H2H-BARE` (a bare
  "X or Y?" mostly gets "it depends"). sax asks `<use_case> We've narrowed it to A, B and C. Pick one.`
- **Order.** The candidates are rotated so each is named first in turn, each order a study of its own
  (`h2h/<id>/<k>` in `pick.json` and each classification; no other study's ID may start with `h2h/`) with its runs fixed: `runs` per harness and mode (default
  twice the candidates) spread over the orders, each candidate first equally often when `runs` is a multiple of the
  candidates; otherwise the report says the orders weren't balanced. The question as asked is kept with each answer.
- **One verdict per answer.** The pick classifier decides every answer's pick (`pick` in its classification:
  `product`, `peer:<name>`, `other:<name>` or `none`; `unclassified` when it couldn't or didn't (an answer a spend cap
  left unclassified too), `no_answer` only when the agent gave none), never a match of the answer's words. A run of one
  order (`-study h2h/<id>/<k>`) plans every order in `pick.json`, so coverage asks for all of them;
  `pick -reclassify` keeps that plan.
- Reported apart from the open prompts, never pooled into their share: `report.json`'s `head_to_heads` (runs,
  classified answers, picks of each candidate, how often each was named first, `balanced`), the summary's
  `by_stage.pick.head_to_head` (and `pillars.preference.head_to_head`), and a brief line ("Named against Idwell and Checkpoint KYC: picked in 5 of 6
  classified answers"). An answer counts only when its question was the config's now (the use case and candidates as
  sax names them) and it was classified for the config's product; the rest are left out and counted (`skipped`), as are
  open-prompt answers classified for another product, or asked a prompt's earlier words or a prompt the config no
  longer has (`pick_skipped`). A head-to-head with a classified answer
  measures pick (`by_stage.pick.tested`) though the open prompts didn't. Head-to-heads go beside the open prompts, which a pick study still needs. The estimate counts
  their runs.

## The site crawl

`crawl` is the scope and caps of [`sax config crawl`](crawl.md), all optional; it holds no crawler, key or price.

```json
"crawl": {"seeds": ["https://www.acme.example/customers"], "include_hosts": ["blog.acme.example"],
          "exclude": ["/careers"], "max_pages": 100, "max_mb": 32, "max_minutes": 5}
```

- `seeds` are more pages to start from, besides `home`, `docs`, `pages` and `pricing`; each must be in the crawl's
  scope.
- `include_hosts` are more hosts on `domains` to crawl; the seeds' hosts and their `www.` pairs are in already. A
  sign-in, app or user-content host, or an IP address, is refused.
- `exclude` are path prefixes never crawled, plain segments with no wildcard, percent-escape or `;` (`/careers` leaves
  out `/careers/eng`).
- `max_pages` (default 100, at most 1,000), `max_mb` of kept pages (and of collected ones under a hosted crawler; 32, at most 128) and `max_minutes` (5, at most
  15) cap the crawl; 0 is the default.
- `max_age_days` (default 7, at most 365) is how old an inventory may be before a run that reads it warns it's
  stale; it caps nothing and isn't part of the inventory's `content_hash`.

## Checking vendor.json from a program

Package `checkconfig` is this file for Go programs, such as a service that edits it. `checkconfig.Decode` reads it
from bytes, refusing unknown fields; `Validate` returns every problem as a `checkconfig.Problems`, each with the
field at fault (`pick.prompts[2]`), a code and the message sax prints. It refuses every pick study the pick
step would (two prompts with one ID, a blank prompt, an entry both `current` and `outdated`, a peer named as the
product or as another peer…), so a refusal comes before any run spends; sax alone adds the checks that read
files or crawl output (`pick.repo` and `tasks[].repo` as folders; the echo check, which records and never refuses) or depend on its flags and
`sax.lock` (the classifier's provider, model and price). `Precheck` adds what sax refuses
before a run without the network: a guard that blocks the docs or home page, a pick study's `search` mode on a
harness with no web search of its own, entries expired by the day you pass (warnings), a key of unknown shape (a
warning), and the notes on the tasks' wordings (`PromptWarnings`, warnings). `Prompt` and `Prompts` are each task's
wording per mode as sax sends it, each part with where it came from ([the wording](#the-wording)). `Estimate` is sax's estimate ([spend](spend.md#the-estimate)) with a line per harness and one for the
classifier. It reads no file, variable or clock, and dials nothing (`TestPackageDoesNoIO`).
