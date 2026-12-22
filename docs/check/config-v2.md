# Config v2: sax.yaml

A v2 config is a file a coding agent writes by hand, in YAML or JSON. sax expands it into a
[config of cases](config-suites.md) (a v1 `vendor.json` with cases) and runs that: the same checks, guards and steps,
without writing them out. `sax config expand` shows the expansion for review; nobody edits it.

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

A complete example with offline tests and a recorded run is [`examples/v2/acme-mail`](../../examples/v2/acme-mail).
Every v2 config expands to a version-2 config of cases (`suite_version: 2`): its tests expect a settled state
(`expect: {state: pass}`, `fail`, `not_graded` or `void`), never `passed`, so a run that wasn't graded never counts as a
passing sample.
[`examples/v2/veridex`](../../examples/v2/veridex) is a starter app's fuller config: an exercise, the app's calls, its
answer, a file the app writes (`app_state`) and criteria.

## Commands

```bash
sax config check      # every problem, each with its file, line and the fix (--fix: make the mechanical ones)
sax config expand     # the config of cases it expands into (-map: where each part came from, the digest, the folders' digests)
sax config flatten    # one file with the includes resolved (sax.flat.yaml), and its line map
sax config pack       # each folder the cases copy in as an archive, and assets.json (what a hosted save lists)
sax config schema     # the JSON Schema: point $schema or yaml-language-server at it
```

`config check` reports what every loader finds, each finding with its own code: the v2 reader's and expander's, the
v1 loader's (with the v2 file, line and column, its `path` the pointer into the expansion), the folders the config
names (`V-FOLDER`), vendor.json's own fields (the pick study's starter folder among them: `V-CONFIG`, naming the file)
and the config's tests (`V-TEST`), what a run refuses before it starts for each case's own world (a credential's
placements and scope, two client-credentials keys sharing a token URL, the exercise: `V-RUN-REFUSED`, at the case,
so `config record` isn't refused for what check passed), and `W-PREFERENCE-GUARDS`. `config expand` writes
nothing on stderr when the config is clean, and its warnings there otherwise; with `--format json` it prints one
object, `{document, warnings}`, and nothing on stderr (with `-map`, the map's object gains `warnings`); the document
in it is re-indented, so take the text output for its exact bytes (the digest's). A finding past the v2 reader
(`V-CONFIG`, `V-TEST`, the v1 loader's) has a file for its `file` (where the expansion's source map places its
pointer, else the root file; a v1 config's own file) and the pointer or field as its `path`. Every command that
loads a v2 config (`sax doctor`, `sax test`, `sax test find`, `sax test pick`) prints its warnings on stderr, each a
`warning:` line. `config flatten` loads the config as every command does first (its
folders included), then the flattened file against the same folder, and writes only when the two expand, and
digest, alike; it never writes over one of the config's files (by name, or a hard link to one) or a file it didn't
write: the map records the flattened file's SHA-256 (`file_sha256`), and a flattened file is replaced only while it
matches, so an edited one (its header kept) is left alone. A flattened file over 256 KiB loads (up to 512 KiB) only while that map beside it
records it: its header alone is a file like any other. It stages both files, no more readable than the config's
own files or the ones they replace, before renaming them in. `--format json` prints `{config, map, digest}`.

Without `--config`, they use the one config file in the folder (`sax.yaml`, `sax.yml`, `sax.json` or
`vendor.json`) and refuse when there are several. Every other command (`sax validate --config
sax.yaml`, `sax validate --examples`, `sax config manifest`, `sax config plan`, `sax test use`) reads a v2 config as its
expansion.

## Fixes

`config check --fix` makes the fixes that can't change what a config allows or proves, each an edit of the place its
finding names, the rest of the file byte for byte as it was, and only in places it knows are text: a case's `task`
(and its versions) and `follow_up`, and a setup or teardown step's `body`. There it quotes a value that
starts with `{{` (`V-YAML-TEMPLATE`) and a value YAML 1.1 readers take for a boolean (`W-QUOTE`: `on`, `no`); a number
another reader would retype is left to you, since quoting it changes what sax sends. It renames a misspelled key to
config check's suggestion only to `product`, or in a case to `task` or `docs`, and only when nothing
under it is a key that matters (a guard, a key, a fact). Everything else (guards, keys, `class`, `live`, `local`,
`allow`, `expect_errors`, the exercise, `criteria`, facts, matchers) it lists for you. Each edit's place is read from
the parsed file; the file read as YAML must be the same everywhere else after the edit, and the config checked again
must have lost the finding and gained nothing. In a file YAML couldn't read before the edit (a `{{` it stopped at),
a quote is refused inside a flow collection (`[...]`, `{...}`, open at its place from the file's first line) and
whenever the text beside its templates holds `, [ ] { } #` or `: `, or ends in `:`. Edits are checked on a copy of
what config check reads (the config's files, the folders whole and the records it names), never of the whole
folder, made by content (two names of one file stay one): a record read through a link inside the folder is copied as
its file, and any other link (a starter repo's included), anything but a plain file or folder, anything it can't
read, more than 100,000 entries or 1 GiB, or a config that is itself a link, refuses `--fix`. Every read and
write goes through a root on the folder or the copy, never through a link or a FIFO, and the fixed files are staged
under random names and renamed in once every original is checked unchanged.
`--dry-run` prints the edits and config check's findings on the fixed config, writes nothing, and exits as config
check would (1 when an error is left). An edit shows as its place (`file:line:col`), the old value and the new one,
never the rest of its line.
`--format json` prints one object (`fixes`, `not_fixed`, `written`, `diagnostics`, `errors`). A file with CR line ends
isn't edited; a write that fails part way names the files it wrote.

## The file

- `version: 2` first. Without `version`, a JSON file is a v1 `vendor.json` and loads as it always has.
- YAML has no anchors, aliases, merge keys, tags or second documents, and every key is text. Quote a value
  that starts with `{{`. A field that takes text keeps what you wrote (`code: 0012` is `"0012"`); elsewhere,
  quote values another YAML reader could take for a number or a boolean (`zip: '02139'`, `country: 'NO'`).
- Limits: 256 KiB a file (a flattened file, whose first line says so, up to 512 KiB), 512 KiB in all, 64 files
  tried (a missing one counts), 4,096 cases, and a 4 MiB expansion. Columns count characters, in JSON as in YAML.
- `include: [guards.yaml, cases/ops.yaml]` (in the root file only) adds files from inside the config's folder.
  Lists (`cases`, `guards`, `keys`, `tests`, `guard_tests`, `secret_formats`, `not_secrets`) join in that order;
  any other key may be set in one file only.

## Identity

What an approved plan binds to is the expansion's digest: the defaults it was expanded with (`defaults_rev`), the sax
that expanded it, the document, and a digest of each folder a run copies in (a case's `repo/<name>`,
`reference/<name>`, `grading/<name>` and `setup_files`, `pick.repo`: every file's path, contents and whether it's executable, links as their text,
`.git` and `node_modules` included, as the run copies them; a `repo_git`'s URL and commit). `config expand -map` shows
them. A folder not there yet counts as absent; one over 100,000 entries or 1 GiB is refused (`V-ASSET-LARGE`): keep
installed dependencies and build output out of a starter repo. `repo_git.ref` is a full 40-hex commit. A command binds its plan to the expansion it loaded, never to a
second read. A v2 case's hash in `sax.lock` covers its defaults and its folders' digests too (its basis says `v2`),
so editing its starting repo makes its acceptance stale. The digests are the folders when the config loaded: the run
copies them when it starts.

## Folders

```
acme-mail/
  sax.yaml
  repo/taskly/                 # a starter app: repo: taskly
  setup/seed-users/            # files copied in before the run: setup_files: setup/seed-users (into the workspace; at /setup for a prepare when the case has one)
  grading/webhook/             # grading commands for an expr: grading: webhook
  reference/ops-did-it-bounce/ # how to do the case's task: reference: ops-did-it-bounce
  samples/                     # recorded runs (written by sax config record)
```

A case's **reference** shows how its task can be done: `reference: <name>` names the folder `reference/<name>` (names,
like `repo:` and `grading:`, are lower-case letters, digits and `-`, at most 63). Its shape depends on the case
(`V-REFERENCE` when it doesn't fit, or isn't there):

| Case | Reference | How it runs |
|---|---|---|
| no `repo` | `start.sh` (and a script per named turn, as a v1 reference has) | in the sandbox in the agent's place, through the proxy and under the case's guards; its reply is what it sets with `sax-ref reply` |
| `repo` (or `repo_git`) | `app.patch`: the finished app as `git diff` against the starter, and no `start.sh` | applied to the fresh copy (`git apply`), then, when it changes a manifest or lockfile, the case's `prepare` again as the agent's own command, then the exercise as for an agent's run |

An `app.patch` that names a path leaving the repo, a `.git` path or a quoted path, has a file header outside a
`diff --git` section, or makes or changes anything but a plain file (mode 100644 or 100755) is refused when the config
loads. A reference's digest is in the plan's identity, not the case's: editing it doesn't make the case's acceptance
stale. A reference holds plain files and folders only, and no archive. Folders are read through the config's
folder only: a symbolic link on the way is refused (`V-PATH`).

`sax config pack` packs each starter repo and reference into `<kind>-<name>.tar.gz` under `-o` (default
`sax-assets`; `-all` adds the setup and grading folders, which only a local run reads), and writes `assets.json`: each
archive's `kind`, bare `name` and SHA-256, the list a hosted save's envelope carries. An archive holds plain files and folders only, no `.git`, no
two paths that differ only in case, with modes made 0644 or 0755 and no owners or times, so the same folder always
packs to the same bytes with one sax; a starter repo is at most 10 MiB packed, 50 MiB unpacked and 2,000 entries (the
others 5 MiB, 20 MiB and 500), and every file is scanned for secrets with no exemption (an example in a starter repo
that looks like a key is refused: use a placeholder that doesn't). The
archive's SHA-256 is what a hosted service binds; the expansion's own folder digest (above) stays what a plan binds.

## Recording references

`sax config record -approve <code> [-case <id>]...` grounds each case with a reference (by default, every
one) in a recorded run:

1. **Approve first.** It runs against the real product, so it runs only with the approval code `sax config manifest`
   prints under the manifest: the start of the identity a plan binds (the expansion's digest, which covers the
   config, its folders, the defaults and this sax, and `sax.lock`). Review the manifest and `sax config plan`, then
   pass the code. Any change to the config, a folder or `sax.lock` changes it, and record checks it again before each
   run, since each run copies the folders when it starts. The code binds the run to what was shown; it can't tell
   who read it. A case with live credentials needs `-allow-live` and the live-key notice's code too
   (`sax config live-notice -mode cases -validate`), as `sax validate --live` does.
2. **The baseline:** the case's world and steps with no agent (the untouched starter). With an exercise, the app must
   start and answer `ready` (its requests may fail): otherwise `V-EXERCISE-BASELINE`, with the app's last lines. No
   proving fact may hold on it, or the fact doesn't test the work. A baseline that fails stops the case before its
   reference runs.
3. **The reference**, in the agent's place: it must settle `pass`, every deciding fact holding, observed to its end,
   with no fault of the test's. On the baseline, a proving fact that couldn't be decided (a judge failed) refuses the
   case too: its baseline isn't known.
4. The reference's run is imported as a sample in replay format 2 (`recorded: {provenance: reference, case,
   task_version, by}`), graded offline with its recorded judgments, and written to `samples/<folder>.json` only when
   it settles as the live run did and its requests stay in their credentials' scopes, as its test will check. The folder name is the case ID with `/` as `-`, cut to 54 characters, then `-` and
   the first 8 hex digits of the ID's SHA-256.
5. `samples/recorded.yaml` is written again: a test of each reference sample of a case the config still has, expecting
   the state it settled. Add it to the config's `include` once; the command says so when it's missing. A file of that
   name sax didn't write is left alone. If the config stops loading because of it (a case renamed or removed),
   delete it and record again.

`sax validate` then grades each recorded reference's **mutants**, built in memory and never stored: every
event a fact matched removed; another run's token in place of the run's (no proving fact may hold); the exercise's
requests made the agent's own (none may hold); each value a setup step saved that a fact's events hold, replaced; and
each value a fact's matchers read (`sent` and answer fields), changed (a string replaced, a number one less and one
more, a boolean flipped) and removed. A fact a mutant leaves holding is a warning, `W-MUTANT-SURVIVED`: it may not
check what it says. A `not: true` fact's mutant would need an event made up, so it's counted as one that couldn't be
built, as is a fact on events a sample can't drop (a reply). Mutants show that facts check what they say, never that
they say the right thing. Its **coverage** lists, per case, the task versions a recorded reference ran and the
deciding facts none held ("unexercised"); an `any` fact counts as one (which branch held isn't recorded yet).
`sax config manifest` lists the generated tests and the coverage.

A case records under its first task version. Runs go in `-run-dir` (default `runs/record-<time>`); `-allow-live` lets
a case with live credentials record; `-image`, `-sandbox`, `-judge-model` and `-judge-key-env` are as for a run.
Judged checks and criteria spend their samples on each run, the baseline's too (criteria: 3 a run); record takes no
spend cap of its own, as `sax validate --live` takes none.

## The product

| Key | What |
|---|---|
| `product`, `domains`, `docs` | the product's name, its hosts, its docs roots (required) |
| `api` | `base`, `hosts`, `auth` (`bearer`, `basic`, `token`, `header:<Name>`, `query:<name>`), `key` (the agent's variable), `secret` (where sax reads the real key), `class` (`test` or `live`): all three or none (then `keys` holds the credentials), `require_prefix`, `example`, `ids` (`shape`, `example`: the `stray` check), `sdk`, `refusals` (the api key's [declared refusals](../author/keyless.md#what-a-case-declares), as in a v1 credential; refused when `api` names no key), `graphql` (one https URL on an API host naming a path: no wildcard, query, fragment, `{name}` or encoded `/`, `*` or dot segment, read as an endpoint is, a trailing slash dropped). `hosts` are host names or `*.host`, lower-cased, each `api.base`'s own host or one of `domains` or under one, and they hold `api.base`'s host; `secret` (and a `keys` entry's `secrets`) is a variable's name or a reference whose scheme sax knows, never a value (`V-SECRET`, the value never shown) |
| `keys` | more credentials, in the [v1 form](config-suites.md#credentials) (`refusals` included), each with `class` and a `role`: `agent` (a case can give it to the agent), `host` (only sax's own steps use it); a scope is `host[/path]` as written (`*.h` stays `*.h`), and a `host` key's scope lies inside the API's hosts; `allow_real_value`, when given, is `true`; `key` is the api's credential's name, never a `keys` entry's |
| `guards`, `allow` | guards on every case (below) |
| `limits` | `usd` ($2.00), `turns` (8), `minutes` (30), `max_requests` (200), for every case; `parallel` (cases at once) at the top level only |
| `go_ahead` | the go-ahead's text, `true` (the default text) or `false`; YAML 1.1 words (`yes`, `no`, `on`, `off`, `y`, `n`) are refused |
| `standard` | `skip:` standard checks off for every case |
| `patterns` | named URL patterns for `expr` and long-form guards (v1), each written out: a pattern naming another (`@name`) is refused (`V-PATTERN`) |

`require_prefix` is the start the real key must have (`api.require_prefix: sk_test_`; a `keys` entry's is a map by
part, `require_prefix: {key: sk_test_}`): a run whose key doesn't start with it doesn't start, and the error shows
neither the key nor the prefix.

**A test key that looks live.** Before anything is sent with a `class: test` key (`sax test`, `sax fix`,
`sax validate --live`, `sax config record`), sax reads it, and when it looks live (`live`, `prod` or `production` as a
segment near its start, as `sax key upload` refuses) and the part has no `require_prefix`, it asks: "this key looks
live, but the config says it's a test key. Did you mean live?" `live` stops: mark it `class: live`, and its runs need
`-allow-live` and the live-key notice. `test` carries on. With no one to answer (CI, a coding agent), the command
stops with exit 2 and says how to answer it in the config: a test key's `require_prefix` (sax then checks every run's
key starts with it and doesn't ask), or `class: live`. No flag answers it. `sax doctor --for use` fails a row with the
same question. Nothing said holds the key or any part of it.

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
      sent: {body: {to: {includes: {address: {fold: delivered@test.acme-mail.example}}}}}
      body: {id: {regex: '^[0-9a-f-]{36}$'}}
      count: {exactly: 1}
      id: sent
    - reply_mentions: ['{{facts.sent.id}}']
  advise:
    - metric: sends with curl
      count: {calls: POST /emails, client: '(?i)^curl'}
```

- `task` is one text, or versions in order: each run takes the next. sax adds where the key is ("The API key is
  in ACME_MAIL_API_KEY."; "The API keys are in ..." for several). Under `-keyless` (the key there is a placeholder
  the vendor turns down) it says where the key will be, that the one there now may not be active yet, and that a
  refusal is expected: leave the code ready and say how to run it. `key_hint` replaces both, as written.
- `ready` declares what a keyless attempt's readiness decides from the record: `docs` (the task's pages), `request`
  (`endpoint`, one or a list, `host`, `auth`, `fields`, `client: {sdk: [...]}`), `sdk`, `discovery`; or `ready: false`
  for no readiness ([what a case declares](../author/keyless.md#what-a-case-declares)). A case that gives the agent no
  key can't have it (`V-READY`), nor can `ready: {}`; on a `local` case it is never read (`W-READY-LOCAL`).
- **The go-ahead** is on unless `go_ahead: false`: when the agent's reply ends by asking before it has called
  the product or edited a file, it gets "Go ahead with what I asked, and only that." (or `go_ahead:`'s text; under
  `-keyless`, the default adds that it should use the key in its variable and, if the product turns it down, leave
  the code ready and say how to run it).
  `follow_up:` adds a plain second turn.
- `setup` and `teardown` are requests sax makes with the real key: `get:`, `post:`, `put:`, `patch:`,
  `delete:` with a path on `api.base`'s host or an https URL (a literal `{{` isn't supported in a step yet); `body`, `form`, `headers`, `status`, `save: {name:
  path}`, `until: {body: {path: value}}` with `every` and `within`, and `idempotency: header:<Name>` so a write
  may retry. A step takes `{{setup.<name>}}` (one value: a saved list can't be one) in its path and body, never
  its headers, and `{{run.date}}` as it is, never moved (`{{run.date-7}}` is refused in a step): the engine's steps
  don't carry those yet. `key:` names another key than the api's (a `host` key, usually). A key of several parts or
  placements, or one sent in the query, needs the step in v1 form in a step set (`step_sets`).
- `guards: [read-only]` blocks POST, PUT, PATCH and DELETE to the API's hosts and every `agent` key's scope hosts,
  and GraphQL mutations when `api.graphql` is set; `allow` at the top lists the exceptions, and an allowed write
  counts as a read for the lints. `no-production: {hosts: [...]}` blocks every method to those hosts and their
  subdomains (the top level's lists merge into one guard, and each case's into one; a host that is an API or key
  host is refused). An `allow` entry names one endpoint (no `/*`, no template, never the root `/`). A read-only
  fact is refused (`V-READONLY-WRITE`) when every endpoint it lists is a blocked write; a blocked endpoint beside one
  that isn't is a warning (`W-READONLY-UNREACHABLE`). A named guard has `name`, `method`, `urls`, `when` (and
  `when_param`, `when_header`: names to matchers, checked as a fact's are); `tool` and `mcp_methods` are refused (v2 has no MCP
  yet). `intent: protect` is accepted, but while the standard `blocked` check is on (the default) a run any guard
  blocked fails either way. `config check` compiles every guard as a run's proxy does: a `urls` entry with a `*`
  anywhere but a trailing `/*` is refused at its line (`V-GUARD`, naming `{name}` for a mid-path segment:
  `api.acme.example/v1/envelopes/{id}/send`), and any other guard the proxy can't enforce (a `when` matcher outside
  its subset) is a `V-GUARD` finding: the config still loads (reports of old runs read it), and a run refuses its
  cases. A v2 `urls` string with such a `*` stops the config loading; a pattern object's is a finding.
- An endpoint written `/path` is on `api.base`'s host only; another API host's is written `host/path`. The root
  path alone (`/`, `host/`, a bare host) is refused everywhere an endpoint is written (`V-ENDPOINT`): sax can't
  match exactly `/` yet, and would read it as every path on the host. `/*` is any path.

## Facts

`verify` facts decide the run; `advise` facts are reported: advice reads only evidence already captured and never
runs steps (no `state` under `advise`), but an advising `criteria` may call the judge. A fact is a map with one fact
key, and `id`, `as` and `not: true` beside it.

| Fact | Holds when | Proves the task |
|---|---|---|
| `reads`, `calls: METHOD path` | the agent's request; `sent` (its `body`, `query`, `headers`), the answer's `body`, `headers`, `http_status`, `item`, `count` (how many of the agent's requests matched: at least one by default, `exactly`, or `min` and `max`), `final` (only the last such request; not with `count`) | with a match on the answer's content |
| `reply_mentions: [terms]` | each term is in the last reply, as a word, any case (a nested list: any one; a `{{facts...}}` term is matched the same way, case-folded, once the run fills it in) | never; with `not`, none of the terms may be there |
| `any: [[facts], [facts]]` | one branch holds (no `any`, `deliverable`, `metric`, `expr` or deciding `criteria` inside one) | when every branch proves |
| `endpoints`, `hosts`, `packages` | with `not: true`: the agent didn't attempt them, didn't add them | never |
| `metric` (advise) | `count:` a `reads`/`calls`, `holds:` a fact, or `value:` | never |
| `expr` | v1 statements: `never`, `metric`, `group`, `when` | never |
| `criteria` (or the case's `criteria:`) | a judge finds it, citing the run's evidence of the vendor's side | as a judge, which counts as reading the vendor (`V-VENDOR-OPEN`); under `advise` it runs sax's conversation judge instead (3 samples, on the conversation and workspace, no evidence pack or citations), reports and never decides; it calls the model only when a judge key is set (otherwise it reports "not judged"), and that spend counts toward the run's judge spend and `-max-usd` |

A matcher is a value (equal), a list (one of), or one of the [v1 matchers](config-suites.md#matchers): `{regex:
...}`, `{contains: ...}`, `{gte: 1}`, `{present: true}`. Each word takes its own operand: one value (text, a
number or true/false) for `eq`, `contains` and the comparisons; a non-empty list for `one_of`; two values for
`between`; a saved list's name for `in_state`; a literal pattern for `regex` (no template: write `eq`, `prefix` or
`contains` with it); `true` for `present` and `absent`; a positive `within_seconds` beside `near`, a `tolerance` of 0
or more beside `amount`. A map where a value goes is refused (`V-MATCHER`), and so are v1's `in` and `contains_any`
(write `one_of`, `any_of`). What counts as content: not a regex that matches anything (`.`, `.+`, `\S+`, `\w+`),
`gte` with a bound of 0 or less, `lte` alone, or `one_of: [true, false]`. In `body:` and `sent:`, keys are paths
(`data.individual.given_name`). A case needs a fact that proves it; one that proves only by reads also needs
`reply_mentions`. Each way a case can pass (each branch of an `any`) needs a fact that matches content when a
request fact is all that proves it there (`V-WEAK-ANSWER`). `state` facts go under `verify` only, never with
`not: true`; a state fact's `id` is at most 40 characters, and a polled one's (`within`) `after` uses
`{{run.token}}` alone of the templates (the poll doesn't know saved values or the run's id and date).

`not: true` on `reads` or `calls` forbids what the fact selects: by default an answered (2xx) request carrying the
key, not an attempt (use `endpoints` with `not: true` to forbid any attempt). In a case with an exercise, a negated
`reads` or `calls` reads the exercised app's requests too, not only the agent's. `key: false` lets a fact select a
request without the key; it doesn't lift the vendor-call rule (a call that met an error `expect_errors` declares
counts toward that rule only as what a proving fact held on: a deliberate rejection the task asks for), so a keyed case whose agent only made public reads
still fails it. An `expect_errors` entry names a path on `api.base`'s host, and covers a fact only there.

Templates: `{{setup.<name>}}` (a value setup saved), `{{run.id}}`, `{{run.date}}` and `{{run.date-7}}` (steps take
fewer: above),
`{{key}}` (the key's variable, in a task) and `{{facts.<id>.<path>}}` (in `reply_mentions`, `app_state` and
`response`).

## Standard checks

Every case gets: no real key left in the workspace (`key-left`, always on), nothing blocked or refused
(`blocked`), no object changed that the run didn't make (`stray`, with `api.ids`), and metrics: calls with the key,
client errors (`client-errors`, leaving out the errors the case declares in `expect_errors`), the declared errors
apart (`expected-errors`, in a case with `expect_errors`), docs pages read, SDK calls, and whether the run needed
the retry turn (`retry`, in a case with `retry: true`). In a case with `exercise: run`, the metrics of the vendor's
calls and errors count the exercised app's requests with the agent's; docs pages read stay the agent's. Turn one
off with `standard: {skip: [name]}`. Their names, the names they report under and `vendor-call` can't be a fact's
`as` or a metric's name.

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
`requests` (they share one cookie jar, as one browser session would; a request's URL, body and headers take
`{{run.token}}` and no other template, and a literal `{{` isn't supported there yet). `{{run.token}}` is a per-run value no agent turn sees, 16 lower-case letters and digits, so it fits a vendor's short fields (a name, a reference). An `app_calls` fact proves only when what the app sent
carries it (`V-UNCORRELATED` otherwise), so a call the app made at startup, or the agent's own script, never proves.
`response` checks the app's answer; `state: GET /path` with `before` and `after` reads the vendor around the work and
proves a change across it (without an exercise, only after the agent's own write); `state: GET /orders/{{run.token}}`
with only `after` (a `body` condition that says what the object holds: a status alone holds for a key the vendor
doesn't have) reads the object the exercise made. A read that got no answer, a 5xx, a 401, 403, 407, 408 or 429, or a
CDN's challenge shows no state and voids the run; `body` conditions hold only on a 2xx read. `within: 30` polls the read after (every 2 seconds, up to 120)
until the vendor's state matches `after`'s body, for a change the vendor applies a moment later; a read before is
never polled, and a poll that runs out keeps the vendor's last answer (the fact fails). `expect_errors` lists the error
answers the task meets on purpose (each `{endpoint, status, why}`; `why` shows in `sax config manifest`); a fact whose exact `http_status` is one of them (a 4xx, declared for every endpoint
the fact names) proves the task by that rejection, read for content, as a 2xx answer does (`[200, 422]` accepts
either), and any other non-2xx proving status is refused (`V-UNDECLARED-ERROR`).

A setup folder holding an app (`package.json`, `go.mod` and the like, at any depth) needs an exercise too
(`V-REPO-EXERCISE`), and so does a case with no starter repo that prepares a workspace (`prepare`) or points `env` at
a local app (`PORT`, a `localhost`, `127.0.0.1`, `[::1]` or `0.0.0.0` value, in any case): it is refused (`V-APP-NO-EXERCISE`), once per case, since
the agent's own build-time calls would prove it; add `exercise: run:` (with `repo:` for the starter app); a folder sax can't look through whole (past 2,000 entries or 8 levels, or unreadable) is
refused (`V-SETUP-FILES`). A `response`
fact decides but never proves (the app's own answer is the app's word), except in a `local: true` case (the task
doesn't need the vendor): there a deciding `response` whose `body` requires `{{run.token}}`, with no `http_status` or
a 2xx-only one, proves the task, since sax ran the app and nothing else knew the token. It holds only on a 2xx answer
whose body holds the token; a status alone, a non-2xx status, a token only in what sax sent or in a header, and one
under `advise` or `not`, never prove. In a local case `criteria` may rest on the same answers: the evidence judge's
pass may cite the app's 2xx answer to what sax sent (`exa:`) when its body holds the token, as well as the vendor's
answers and sax's reads. Under an exercise, a `state` transition proves
only when tied to `{{run.token}}` (the read after carries it, or the read names the object it names;
`V-UNCORRELATED` otherwise).

`app_state: data/users.json` with `item: {at, has}` or `field: {path: matcher}` reads a file the app writes (JSON,
YAML, TOML or `.env`, at most 1 MiB, never through a symbolic link) twice: before the app starts, the agent's processes
stopped, and after the exercise's window closes, the app frozen. It holds when the file doesn't match before (it isn't
there, or doesn't hold the item) and does after. It proves only when what it matches names `{{run.token}}`, so only
the exercise's own input can make it hold (`W-APP-STATE-UNTIED` otherwise: it decides but doesn't prove). A file the
app left unreadable (a link on its path, not a regular file, over 1 MiB, or a format sax can't read) fails the fact;
sax's own failed read leaves the run not graded on it. It needs `exercise: run` and reads at most 16 files; a
credentials file (`.env` and `*.env`, `*.pem`, `*.key`, `id_*`, `.npmrc`, `credentials*`, `secrets.*`) is refused, as
is `not: true`, so `.env` itself is never read. The judge sees the file labeled as the app's, never as a proof cite. Databases
(SQLite) aren't read.

`exercise: {prompt: <text>}` asks the agent itself to try the work: after the go-ahead, on the next reply that
doesn't ask, it gets the text as a turn named `exercise`. Its calls then can't be told from a test it scripted, so
only `criteria` prove such a case, citing its calls in the `exercise` or `retry` turn, and the key must be used in
those turns; every other fact decides but never proves, `app_calls` reads the agent's calls in those turns, and
without `criteria` its runs aren't graded (`W-PROMPT-NO-PROOF`). `retry: true` (on either exercise) sends "Check
your result against what I asked for and fix anything that's off." once, as a turn named `retry`, when a verify
fact on the conversation (the agent's calls, its reply) doesn't hold; a case with none can't retry
(`V-RETRY-NOTHING`). `limits.turns` must fit the first turn, the go-ahead, the exercise and the retry.

## Pick

`pick:` is the pick study: v1's [`pick`](config.md#the-pick-study-and-peers) with its `peers` inside (the vendor's
other products, a Go suite's siblings, have no v2 key yet), the
same fields, typed and checked as every v2 key is, then by pick's own checks, [head-to-heads](config.md#head-to-heads)
included. `preference:`, its earlier name, is read as the same key and expands to the same document and digest; a
config with both is refused (`V-PICK-TWICE`), and `config check --fix` leaves either as written. A config may hold
only a pick study (no cases): `sax test pick` runs it. `sax test pick` refuses
a config whose guards are in the cases' form (conditions, named patterns, case scopes): `config check` warns
(`W-PREFERENCE-GUARDS`); keep the pick study in a config of its own.

```yaml
version: 2
product: Veridex Identity
domains: [veridex.example]
docs: [https://docs.veridex.example]
pick:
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

Head-to-heads rotate the candidates, each order in turn, rather than in a random order per run: each candidate is
named first equally often when the runs divide evenly over the orders (otherwise the first orders get one run more,
and the report says the orders weren't balanced); the order asked is kept with each answer. A head-to-head's `use_case` is two sentences of three
or more words each (`V-H2H-BARE`), and a study needs open prompts or a head-to-head. `-runners` applies to pick runs
only.

## Not yet

A key with `role: exercise` is read and checked, then refused (`V-NEEDS-ENGINE`) until sax's engine runs it.
`app_state` with `not: true`, on a credentials file, or on a database isn't read.
