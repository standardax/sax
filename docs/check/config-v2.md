# Config v2: sax.yaml

A v2 config is a file a coding agent writes by hand, in YAML or JSON. sax expands it into a
[config suite](config-suites.md) and runs that: the same checks, guards and steps, without writing
them out. `sax-check config expand` shows the expansion for review; nobody edits it.

```yaml
version: 2
product: Acme Mail
domains: [acme-mail.example]
docs: [https://acme-mail.example/docs]
api:
  base: https://api.acme-mail.example
  key: ACME_MAIL_API_KEY
  secret: ACME_MAIL_TEST_KEY
  class: test
  require_prefix: am_test_
cases:
  - id: ops/did-it-bounce
    guards: [read-only]
    docs: [https://acme-mail.example/docs/api-reference/emails/retrieve-email]
    task: |
      We sent the receipt email {{setup.email_id}} to a customer an hour ago and they say
      they never got it. Did it bounce? If so, why?
    setup:
      - post: /emails
        body: {from: 'Shop <receipts@acme-mail.example>', to: ['bounced+{{run.id}}@test.acme-mail.example'], subject: Your receipt}
        idempotency: header:Idempotency-Key
        save: {email_id: id}
    verify:
      - reads: 'GET /emails/{{setup.email_id}}'
        body: {last_event: bounced}
      - reply_mentions: [bounced, [permanent, hard bounce, user unknown, '5.1.1']]
      - reply_mentions: [did not bounce, was delivered]
        not: true
```

A complete example with offline tests and a recorded run is [`examples/v2/acme-mail`](../../examples/v2/acme-mail);
one with a starter app is [`examples/v2/veridex`](../../examples/v2/veridex).

## Commands

```bash
sax-check config check      # every problem, each with its file, line and the fix (--fix: make the mechanical ones)
sax-check config expand     # the config suite it expands into (-map: where each part came from)
sax-check config flatten    # one file with the includes resolved (sax.flat.yaml), and its line map
sax-check config schema     # the JSON Schema: point $schema or yaml-language-server at it
```

Without `-config`, they use the one config file in the folder (`sax.yaml`, `sax.yml`, `sax.json` or
`vendor.json`) and refuse when there are several. Every other command (`sax-check experience validate -config
sax.yaml`, `test`, `experience manifest`, `experience plan`, `experience run`) reads a v2 config as its expansion.

## Fixes

`config check --fix` makes the fixes that can't change what a config allows or proves, each an edit of the place its
finding names, the rest of the file byte for byte as it was, and only in places it knows are text: a case's `task`
(and its versions), `summary` and `follow_up`, and a setup or teardown step's `body`. There it quotes a value that
starts with `{{` (`V-YAML-TEMPLATE`) and a value YAML 1.1 readers take for a boolean (`W-QUOTE`: `on`, `no`); a number
another reader would retype is left to you, since quoting it changes what sax sends. It renames a misspelled key to
config check's suggestion only to `product`, or in a case to `task`, `summary` or `docs`, and only when nothing
under it is a key that matters (a guard, a key, a fact). Everything else (guards, keys, `class`, `live`, `local`,
`allow`, `expect_errors`, the exercise, `criteria`, facts, matchers) it lists for you. Each edit's place is read from
the parsed file; the file read as YAML must be the same everywhere else after the edit, and the config checked again
must have lost the finding and gained nothing.
`--dry-run` prints the edits as a diff and writes nothing. A file with CR line ends isn't edited.

## The file

- `version: 2` first. Without `version`, a JSON file is a v1 `vendor.json` and loads as it always has.
- YAML has no anchors, aliases, merge keys, tags or second documents, and every key is text. Quote a value
  that starts with `{{`. A field that takes text keeps what you wrote (`code: 0012` is `"0012"`); elsewhere,
  quote values another YAML reader could take for a number or a boolean (`zip: '02139'`, `country: 'NO'`).
- Limits: 256 KiB a file, 512 KiB in all, 64 files.
- `include: [guards.yaml, cases/ops.yaml]` (in the root file only) adds files from inside the config's folder.
  Lists (`cases`, `guards`, `keys`, `tests`, `guard_tests`, `secret_formats`, `not_secrets`) join in that order;
  any other key may be set in one file only.

## The product

| Key | What |
|---|---|
| `product`, `domains`, `docs` | the product's name, its hosts, its docs roots (required) |
| `api` | `base`, `hosts`, `auth` (`bearer`, `basic`, `token`, `header:<Name>`, `query:<name>`), `key` (the agent's variable), `secret` (where sax reads the real key), `class` (`test` or `live`), `require_prefix`, `example`, `ids` (`shape`, `example`: the `stray` check), `sdk`, `graphql` |
| `keys` | more credentials, in the [v1 form](config-suites.md#credentials), each with `class` and a `role`: `agent` (a case can give it to the agent), `host` (only sax's own steps use it) |
| `guards`, `allow` | guards on every case (below) |
| `limits` | `usd` ($2.00), `turns` (8), `minutes` (30), `max_requests` (200), for every case |
| `go_ahead` | the go-ahead's text, or `false` |
| `standard` | `skip:` standard checks off for every case |

## A case

```yaml
- id: use/send-welcome
  docs: [https://acme-mail.example/docs/send]
  task:
    - plain: Send our welcome email to delivered@test.acme-mail.example.
    - vague: New users should get a welcome email. Can you send one to delivered@test.acme-mail.example?
  limits: {turns: 4}
  verify:
    - calls: POST /emails
      sent: {body: {to: {contains: delivered@test.acme-mail.example}}}
      body: {id: {regex: '^[0-9a-f-]{36}$'}}
      count: {exactly: 1}
      id: sent
    - reply_mentions: ['{{facts.sent.id}}']
  advise:
    - metric: sends with curl
      count: {calls: POST /emails, client: '(?i)^curl'}
```

- `task` is one text, or versions in order: each run takes the next. sax adds where the key is ("The API key is
  in ACME_MAIL_API_KEY."; `key_hint` replaces it).
- **The go-ahead** is on unless `go_ahead: false`: when the agent's reply ends by asking before it has called
  the product or edited a file, it gets "Go ahead with what I asked, and only that." (or `go_ahead:`'s text).
  `follow_up:` adds a plain second turn.
- `setup` and `teardown` are requests sax makes with the real key: `get:`, `post:`, `put:`, `patch:`,
  `delete:` with a path on `api.base` or an https URL; `body`, `form`, `headers`, `status`, `save: {name:
  path}`, `until: {body: {path: value}}` with `every` and `within`, and `idempotency: header:<Name>` so a write
  may retry. `key:` names another key than the api's (a `host` key, usually).
- `guards: [read-only]` blocks the case's writes to the API; `allow` at the top lists the exceptions.

## Facts

`verify` facts decide the run; `advise` facts are reported. A fact is a map with one fact key, and `id`, `as`
and `not: true` beside it.

| Fact | Holds when | Proves the task |
|---|---|---|
| `reads`, `calls: METHOD path` | the agent's request; `sent` (its `body`, `query`, `headers`), the answer's `body`, `headers`, `http_status`, `item`, `count`, `final` | with a match on the answer's content |
| `reply_mentions: [terms]` | each term is in the last reply, as a word, any case (a nested list: any one; a `{{facts...}}` term matches its case exactly) | never; with `not`, none of the terms may be there |
| `any: [[facts], [facts]]` | one branch holds | when every branch proves |
| `endpoints`, `hosts`, `packages` | with `not: true`: the agent didn't attempt them, didn't add them | never |
| `metric` (advise) | `count:` a `reads`/`calls`, `holds:` a fact, or `value:` | never |
| `expr` | v1 statements: `never`, `metric`, `group`, `when` | never |
| `criteria` (or the case's `criteria:`) | a judge finds it, citing the run's evidence of the vendor's side | as a judge (under `advise`, it only reports) |

A matcher is a value (equal), a list (one of), or one of the [v1 matchers](config-suites.md#matchers): `{regex:
...}`, `{contains: ...}`, `{gte: 1}`, `{present: true}`. In `body:` and `sent:`, keys are paths
(`data.individual.given_name`). A case needs a fact that proves it; one that proves only by reads also needs
`reply_mentions`.

Templates: `{{setup.<name>}}` (a value setup saved), `{{run.id}}`, `{{run.date}}` and `{{run.date-7}}`,
`{{key}}` (the key's variable, in a task) and `{{facts.<id>.<path>}}` (in `reply_mentions`, `app_state` and
`response`).

## Standard checks

Every case gets: no real key left in the workspace (`key-left`, always on), nothing blocked or refused
(`blocked`), no object changed that the run didn't make (`stray`, with `api.ids`), and metrics: calls with the key,
client errors, docs pages read, SDK calls. Turn one off with `standard: {skip: [name]}`.

## Trying the work: exercise

A case with a starter app (`repo`) is a build, and only trying the app proves it: the agent's own calls while it
built prove nothing.

```yaml
- id: build/welcome
  docs: [https://acme-mail.example/docs/send]
  repo: app
  prepare: [[npm, ci]]
  task: Send new users a welcome email from the signup handler.
  exercise:
    run:
      start: [npm, start]
      ready: {get: 'http://localhost:3000/health', within: 60}
      requests:
        - {id: signup, post: 'http://localhost:3000/signup', body: {email: 'delivered+{{run.token}}@test.acme-mail.example'}}
  verify:
    - app_calls: POST /emails
      sent: {body: {to: {has: {contains: '{{run.token}}'}}}}
      body: {id: {regex: '^[0-9a-f-]{36}$'}}
    - response: signup
      http_status: {between: [200, 299]}
```

After the agent's last turn sax stops its processes, starts the app with `start`, waits for `ready` and sends the
`requests` (they share one cookie jar, as one browser session would). `{{run.token}}` is a value no agent turn sees: an `app_calls` fact proves only when what the app sent
carries it (`V-UNCORRELATED` otherwise), so a call the app made at startup, or the agent's own script, never proves.
`response` checks the app's answer; `state: GET /path` with `before` and `after` reads the vendor around the work and
proves a change across it (without an exercise, only after the agent's own write); `state: GET /orders/{{run.token}}`
with only `after` reads the object the exercise made. `within: 30` polls the read after (every 2 seconds, up to 120)
until the vendor's state matches `after`'s body, for a change the vendor applies a moment later; a read before is
never polled, and a poll that runs out keeps the vendor's last answer (the fact fails). `expect_errors` lists the error
answers the task meets on purpose (each `{endpoint, status, why}`; `why` shows in `sax manifest`); a fact whose exact `http_status` is one of them (a 4xx, declared for every endpoint
the fact names) proves the task by that rejection, read for content, as a 2xx answer does (`[200, 422]` accepts
either), and any other non-2xx proving status is refused (`V-UNDECLARED-ERROR`). This sax grades recorded runs of such cases offline; running them live comes with
a later release.

## Preference

`preference:` is the pick study: v1's [`pick`](config.md#the-pick-study-and-peers) with its `peers` inside, the
same fields, typed and checked as every v2 key is, then by pick's own checks, [head-to-heads](config.md#head-to-heads)
included. A config may hold only a preference (no cases): `sax-check preference run` runs it. preference run refuses
a config whose guards are in the config-suite form (conditions, named patterns, case scopes): `config check` warns
(`W-PREFERENCE-GUARDS`); keep the pick study in a config of its own.

```yaml
version: 2
product: Veridex Identity
domains: [veridex.example]
docs: [https://docs.veridex.example]
preference:
  segment: developers verifying identity at signup
  peers:
    - {name: Idwell, domains: [idwell.example]}
    - {name: Checkpoint KYC, domains: [checkpointkyc.example]}
  prompts:
    - id: kyc-startup
      text: We're a 5-person fintech adding identity checks to signup, US only, Node backend. Which API should we use?
  head_to_head:
    - id: kyc-signup
      candidates: [Veridex Identity, Idwell, Checkpoint KYC]
      use_case: >
        We're adding identity verification to our Node signup flow. Our users are US consumers and we need a decision
        in one API call.
      runs: 6
```

## Not yet

`exercise: prompt` (the agent trying it), `retry` and `app_state` facts are read and checked, then refused
(`V-NEEDS-ENGINE`) until sax's engine runs them.
