# sax's commands

Read this to pick the `sax` command for what you want to know, or to move a script off the old command forms.
Every command here runs the same code its old form ran: the new forms are names, not new behavior.

sax tests a product in three stages, the order an agent goes through with it: **find** (can agents find the product
and connect to it), **pick** (do they pick it over the alternatives), **use** (can they do the work). One set of verbs
works across them: `test` finds the failing cases, `fix` proves a change on one of them, `report` says what a test
found and why. `sax help` lists the commands; `sax help <command>` and `sax <command> -h` say more (exit 0), neither
needing a config.

| Command | Runs | Spends |
|---|---|---|
| `sax test <domain\|url>` | no config yet: find's probe and the authoring brief, printed ([below](#sax-test-domain)) | nothing |
| `sax test` | every stage the config runs, quick unless `--full` ([below](#sax-test)) | the estimate |
| `sax test find` | the static probe: a case per check, printed ([output](output.md#commands-that-print-it); `--out <dir>` saves its run folder) | nothing |
| `sax test pick` | the pick study: open prompts and head-to-heads, a case per prompt ([output](output.md#commands-that-print-it)) | models |
| `sax test use [--full] [--keyless\|--no-account]` | a config's cases, or a vendor.json's tasks with the key (`--full`: every case); without a key; without an account | models, the product |
| `sax fix <case> --max-usd <cap> [change flags]` | paired runs of live and your change on one case, until the result is settled ([fix](fix.md), [output](output.md#commands-that-print-it)) | models, the product |
| `sax report <folder> [--case <id>]`, `--pair <n>`, `--compare <older> <newer>`, `--outcomes` | what a test or a fix found (a quick run's folder too), one case's attempts, one pair of a fix; two run folders compared; the cases' outcomes | nothing |
| `sax report <folder> --rebuild`, `--regrade` | a check's report written again; a saved run graded again (`--case <id>` for one case's run; a pick study's folder: its saved answers classified again) | `--regrade` only: on a check's folder or with `--case`, a judged outcome whose evidence or criteria changed calls its judge (no `--max-usd`); on a pick study's folder, the classifier (`--dry-run` prints its estimate; `--max-usd` caps it) |
| `sax validate`, `--live`, `--judges`, `--examples`, `--autofix`, `--accept <folder>` | [the config's checks](config-suites.md) offline, against the product, of the judges; its examples; what config check can fix; accepting a reviewed run | `--live`, `--judges`, `--accept` (it calls a judged outcome's judge again) |
| `sax doctor [--for find\|pick\|use]` | what a test needs, checked ([below](#for-agents-and-ci)) | nothing |
| `sax config check\|expand\|flatten\|pack\|schema` | offline [config tools](config-v2.md) | nothing |
| `sax config manifest\|plan\|samples\|pin` | what a person approves, each case's steps, imported samples, `sax.lock` | nothing |
| `sax config record -approve <code>` | a v2 config's [baselines and references](config-v2.md#recording-references), recorded as samples | the product, judges |
| `sax config crawl`, `inventory` | a [crawl](crawl.md) and its saved inventory | crawl credits |
| `sax config live-notice` | the live-key notice for a command's credentials and cap | nothing |
| `sax auth mcp -out <ref> <url>` | signs in to an OAuth MCP server once | nothing |
| `sax key upload --test <id> --env <VAR> --url <url> [--via-proxy]` | sends the test key in `$VAR` to a hosted free test's one-time upload link ([below](#sax-key-upload)) | nothing |

Every command takes `--config` (default: the one config in the folder; a regular file: a pipe such as `<(jq ...)` or
`/dev/stdin` is refused, for a v1 vendor.json too), `--sax-dir`, and its run's own flags directly, with no `--`. A
config (a `sax.yaml`, or a vendor.json with `cases`) runs its cases; a vendor.json of tasks runs its tasks;
`-mode keyed|cases|accountless` says otherwise. Bare `sax` prints the commands and spends nothing.

- **Run folders.** A paid test (`test`, `test pick`, `test use`, `fix`) always saves a run folder, so what it spent is
  never lost to a closed terminal: `--out <dir>` says where (`sax-<stage>-<time>` without it; `-run-dir` is the same
  and goes alone). A free one (`test find`, `test <domain>`) prints, and saves only with `--out <dir>`.
- **Before you spend.** `--dry-run` prints the plan and its cost and runs nothing (`test`, `test pick`, `test use`,
  `fix`, and `report <pick folder> --regrade`); `test use --list` lists what would run; `--max-usd` caps the spend. `sax fix` needs `--max-usd`: without it
  (and without `-plan`) it prices a pair and the range for 8 to `-n` pairs, runs nothing and exits 2 (`U-NEEDS-CAP`);
  the old form `sax-check suite … -- fix` keeps its $10 default.

## sax test

Bare `sax test` runs every stage the config runs in one go, **quick unless `--full`**, and says so first:

- A vendor.json of tasks: the full check below, quick: the probe, then one keyless run of each task with one agent
  (`--harness`'s one, else the quick harness below, named in the note), capped at $5 unless `--max-usd` says
  otherwise; the pick study is left to `sax test pick`. A quick test refuses `-n`, `-case`, `-id`, `-all`,
  `-tag` and `-label`, and `--harness` naming several: give `--full` to run everything as you say, or test one stage.
  `sax test --full` is the full check: the probe, keyless runs of the tasks and the pick study (`-keyed`: with the
  key), on the default harnesses whose keys are set unless `--harness` names them.
- A config: find's free probe, then use's [quick run](#a-quick-first-run) of its cases on one harness (`--full`:
  every case, as `sax test use --full`); its pick study runs on its own (`sax test pick`). The exit is the worse of
  the two: 1 over 2 over 3. It prints [the output contract](output.md#commands-that-print-it): one output holding
  both stages, under `--format json` one object; find's `probe.json` is saved in the run folder as
  `find/probe.json` once use has run.
- Quick's one harness: `--harness`'s; else, when the config's `sax.lock` pins harnesses, the first of them whose key
  is set (Claude Code, Codex, agy, then the rest by name), else the first of them; else the first of Claude Code,
  Codex and agy whose key is set, else Claude Code. The header names it.
- `--full` on a config, and `sax test use --full`, run the harnesses `--harness` names, else those `sax.lock` pins;
  with neither, they're refused (`U-NEEDS-HARNESS`, exit 2), naming the harnesses whose keys are set.

`sax test -h` lists the exit codes: 0 done (findings are results, not failures); 1 a run or env step failed; 2 usage
or config; 3 the cost cap; 4 a `--fail-on` threshold broke; 5 too little was graded to judge one.

## For agents and CI

- `sax doctor [--for find|pick|use]` checks what a test needs, without running any: Docker,
  the images, the model and classifier keys, the config's key references (resolved, never printed; for a config
  of cases every credential part's, and the judge's key when a case's checks judge something, as the run reads them: a
  deciding judge's missing key fails, an advising one's warns, and a judge that can't grade `criteria` (one escalating
from a fast judge, or decision-only) fails as the run would; a resolver's failure is named by its kind, never its
  text) and the proxy's build. `--for pick` also fails on guards `sax test pick` refuses, and checks a config's
  own pick studies (`picks`) as any pick study's. It prints the [output contract](output.md) (`sax.doctor.v1`); run as
  `sax-check doctor`, one line per check, a `fix:` under each failure. Exit 0 ready, 1 a check failed, 2 usage. `--for` checks
  only what that stage needs: `find` runs no agent, so it checks no Docker, proxy or key, and `pick` never touches
  the product's key.
- `sax help <topic>` prints how to write a config (`flow`, `brief`, `config`, `tasks`, `verify`, `proof`,
  `references`, `exercise`, `guards`, `assets`, `approval`, `examples`, `convert`), with a complete case of each shape
  and its reference, and what `config check` refuses;
  `sax help skill` prints the whole `sax-author` skill, which is generated from the same text
  ([skills/sax-author/SKILL.md](../../skills/sax-author/SKILL.md)). `--format json` gives `schema_version`, `topic`,
  `topics`, `summaries` and `text`.
- `--format json` on any command (in `command` and in notes, a value given for a flag named `*key*` or `*secret*`
  is shown as written only when it's a reference, an environment variable's name or the like, and otherwise by its
  length): stdout is one JSON document (`ok`, `exit`, `command`, the command's own JSON as
  `result` or its lines as `output`, its stderr's other lines as `log`, `warnings`), and on a failure stderr is one
  envelope:
  `{"ok": false, "error": {"type": "config|usage|env|refused|run|threshold", "code", "message", "path", "hints", "exit"}, "warnings": [...]}`.
  An old form's note is a `warnings` entry. `config`, `doctor` and `help <topic>` write their own JSON; a `config`
  command's envelope takes its first error finding (code, message, place, fix), `doctor`'s its first failed check
  (name and detail, its fix the first hint; `config` for a check of the config's own, else `env`). An envelope's `code` is always an error's (`V-`), never a warning's. A command whose stdout is cut at the
  capture's cap (the largest expansion plus 1 MiB) is never a result: an error, exit 1 when the command itself
  succeeded.
- [The output contract](output.md) is what the command forms move to, one command at a time: one model printed as
  compact text, `-v` text or one JSON envelope, with typed [error codes](errors.md). `sax test find`,
  `sax test <domain>`, `sax test use`, `sax test`, `sax report <folder>`, `sax report --compare`, `--dry-run`,
  `sax doctor`, `sax validate` and `sax help --format json` print it now: under `--format json` their stdout is that one envelope, not the
  `result` document above (`--fail-on`'s thresholds and error on it too), and a failure before any data is one
  `sax.error.v1` on stderr with stdout empty. `--json-file <path>` writes that envelope to a file too, whatever
  `--format` says, so a script can keep the text (a run's progress on stderr) and read the typed result.
- `--non-interactive` turns every prompt into an error naming the flag that answers it (the spend question:
  `-yes`). It's on by itself when `CLAUDECODE`, `CODEX_SANDBOX`, `CURSOR_AGENT`, `GEMINI_CLI` or `SAX_AGENT=1` is set
  and stderr isn't a terminal, and under `--format json`, where nothing is asked either; a new form (`sax test`,
  `sax fix`, `sax config record`…) also turns it on when stdin or stderr isn't a terminal, and never reads stdin then.
  A new form stopped for a person's answer (the spend question, a live key's notice, an approval code, custom
  prices) exits 2 with the notice and the flags that answer it (`data.approval`, [the contract](output.md)); the
  old forms keep exit 3 for the spend question. It never changes any consent: `-allow-live`, `-live-notice`,
  `-allow-accountless` and `-max-usd` are the person's, under an agent too.

## Thresholds for CI

`--fail-on metric:max=N%` (or `min=`, or a count without `%`; thresholds compared exactly, counts whole), repeatable,
judges a run once it's finished, from what it wrote in its run folder (`--out`, required) while it ran: the
`report.json` of `sax test --full` (or `sax test find --out <dir>`, `sax report <folder> --rebuild`), which the
command itself must have written; a `sax test use` run's verdicts against what `selection.json`, `-harness` and `-n`
planned (`-runners` is `sax test pick`'s); a `sax test pick` study's `pick.json` (its `plan`, and `report.json`'s
`pick_coverage`). A file from an earlier run isn't read. `sax test --full`, `sax test use` and `sax test pick` judge
themselves alone, so their run folder must be new or empty; `sax test use` measures `use.*` but keyless reach,
`sax test pick` `pick.*`, and a keyless run of cases (`sax test use --keyless`) `use.keyless_ready_rate` alone (keyless
reach is judged on `sax test --full` only). Not
with `--dry-run`. Each threshold gets a `fail-on:` line on stderr; on `sax test` and `sax test use`, which print
[the output contract](output.md#commands-that-print-it), it's a line of the output's `result` instead, and in
`data.result.thresholds[]` under `--format json`.

| Metric | Numerator / denominator |
|---|---|
| `use.fail_rate` | failed / graded (passed and failed) |
| `use.pass_rate`, `use.fact_pass_rate` | passes (fact-proved passes) / graded |
| `find.blockers` | the probe's failed blocker checks (a count), judged only when graded (passed or failed) hard checks are at least `--min-graded` of the probe's hard checks and no blocker check is undecided (inconclusive, timed out or not tested) |
| `use.keyless_reach_rate` (`sax test --full` only) | keyless runs that reached a first call / keyless runs graded, judged when the planned runs graded (each task and harness counted up to its planned runs) are at least `--min-graded` of those planned and every planned task and harness has one |
| `use.keyless_ready_rate` (`sax test --full`, `sax test use --keyless`) | keyless use attempts [ready up to auth](../author/keyless.md#ready-up-to-auth) / those decided (ready or not ready; can't tell is undecided), from readiness's own task and harness cells, never from keyless reach's. Judged when the plan is known (no cell made more attempts than planned), the decided attempts (each planned task and harness counted up to its planned attempts) are at least `--min-graded` of those planned and every planned task and harness has one decided. Facts alone decide not ready, so attempts that all failed on facts are judged (rate 0); with any can't tell, it's judged only if coverage holds without them. `data.result.ready_coverage` (`decided`, `planned`, `min_graded`, `every_cell_decided`, `enough`) is its coverage, apart from `coverage` (use's with a key). Never a pass rate |
| `pick.share` (also `pick.pick_share`) | answers picking the product / classified answers (open prompts; the memory baseline left out) |
| `pick.h2h_win_rate:<id>` | a head-to-head's answers picking the product / its classified answers |

Metrics are named by stage (find, pick, use); `report.json` is read by its `summary.by_stage` (a version 2 report's
`pillars` read the same way). A threshold is judged only with enough behind it: for use, graded of planned at least
`--min-graded` (80% by default) and every planned harness graded at least once; for pick, 90% of the pick runs made
classified, at least `--min-graded` of the planned runs classified (each planned column, and each order of a
head-to-head, counted up to its planned runs), and every planned column (harness or runner, the memory baseline left
out) with a classified answer; `h2h_win_rate` needs every order of its head-to-head planned and run (as many as the
config has now). A gate whose plan is unknown can't be judged. A report's pick gates count the answers the report
itself counts (each classified for the config's product; a head-to-head's asked its question as the config asks it
now) against `pick.json`'s plan: where `pick.json`'s cells disagree with them, or an answer was classified before sax
recorded its product (`sax report <folder> --regrade` records it), the gate can't be judged. `-case` refuses a
selection beside it (`-id` and the like). Exit 4: a threshold broke; 5: one couldn't be judged; the command's own 1,
2 or 3 wins over both, and 5 over 4 ([exit codes](spend.md#exit-codes)).
`sax test use --config sax.yaml --out out --max-usd 5 --fail-on use.fact_pass_rate:min=70% --fail-on use.fail_rate:max=20%`.

## A quick first run

`sax test use --quick --config sax.yaml` (and bare `sax test` on a config) runs a small, fixed slice of a config and prints its plan
first: one harness (the first of `-harness`; else `-harness-key-env`'s, refused when it names several; else the one
harness whose key is set, refused when several are; else Claude Code), one run of each case at its first task version, the
cases tagged `quick` (else the first three in file order, by `run -id`), capped at $5 unless `-max-usd` says
otherwise, into a run folder of its own (`sax-quick-<time>` without `--out`) marked `quick.json`, written once
the run's checks pass, just before its first run (never by `-estimate-only`). It refuses a selection, `-n`,
`-wording`, `-runners`, `-plan`, `-store` or `-suite-dir` of yours, and a `-run-dir` that isn't empty.
`sax report <folder>` reads a quick run's folder as one, with no flag: its `quick.json` says it's quick, and the
report says what a quick run left out. `sax report --compare` of two quick folders warns that quick runs are too
small to show pick or use moving (a quick folder and a full one compare too, with the same warning). A quick folder
is never reported beside a full run's, and the old form's report
(`sax-check suite … -- report`) reads one only with `--quick`. A run without `--quick` refuses a quick
folder, one inside it, or one holding one (through links too). `report --regrade`, `validate --accept` and `report --outcomes`
refuse a quick folder. Only a regular `quick.json` saying `"quick": true` marks a folder: it's created exclusively, never through
a link, in a folder still empty. `--quick --fail-on` warns that it gates a sample. With `--format json` the plan comes
in the one JSON document's `warnings`, after the run: for the plan before anything runs, use `-estimate-only`. A quick
run is marked by its folder's `quick.json`, not in each record: a case's folder moved out of the quick folder is no
longer known as quick. (The pick study has no quick form yet: pass `-n 1 -harness <one> -max-usd 5`.)

## Old command forms

A release binary from before these commands takes only the old forms, so the skills and the lines that run a pinned
release (`./.bin/sax-check`) keep them until a release with the new ones is pinned. The old forms work for one minor
release, each printing a one-line `note:` on stderr with its new form, and are removed in the release after; so is
the binary's old name, `sax-check`, which runs `sax` and says so in one note when the line has none of its own.

| Old form | New form |
|---|---|
| `sax-check -config F [flags]` | `sax test --full --config F [flags]` |
| `sax-check -config F -static-only` | `sax test find --config F` (add `--out D` to keep its run folder) |
| `sax-check -config F -report -run-dir D [-rejudge]` | `sax report D --rebuild [--regrade] --config F` |
| `sax-check crawl …`, `inventory …`, `live-notice …` | `sax config crawl …`, `config inventory …`, `config live-notice …` |
| `sax-check suite -mode keyless -config F -- run …` | `sax test use --keyless --config F …` |
| `sax-check suite [-mode keyed\|cases] -config F -- run …` | `sax test use --config F …` |
| `sax-check suite -mode accountless -config F -- run …` | `sax test use --no-account --config F …` |
| `sax-check suite -mode pick -config F -- pick …` | `sax test pick --config F …` |
| `sax-check suite … -config F -- fix -case C …` | `sax fix C --config F …` |
| `sax-check suite … -config F -- validate …` | `sax validate --config F …` |
| `sax-check suite -mode cases -config F -- test` | `sax validate --examples --config F` |
| `sax-check suite … -config F -- list …` | `sax test use --list --config F …` |
| `sax-check suite … -config F -- outcomes -run-dir D` | `sax report D --outcomes --config F` |
| `sax-check suite … -config F -- report …` | `sax report … --config F` |
| `sax-check suite … -config F -- judge -case C -run-dir D …` | `sax report D --regrade --case C --config F …` |
| `sax-check suite … -config F -- accept -run-dir D` | `sax validate --accept D --config F` |
| `sax-check suite … -config F -- manifest\|plan\|samples\|pin …` | `sax config manifest\|plan\|samples\|pin --config F …` |
| `sax-check suite … -config F -- mcp-auth …` | `sax auth mcp --config F …` |
| `sax-check suite -mode cases -- schema` | `sax config schema --v1` |

`-static-only=true`, `-report=true` and a suite form without `--` get their notes too. `sax test pick` on a config
whose pick studies are its own (`picks`, no `pick`) runs them in the cases' mode. `sax test use --keyless` always runs
with `-keyless`, and refuses any other `-keyless` value; `report --rebuild` and `report --regrade` refuse a `-report` or
`-reclassify` of yours. A v2 config refuses a `-suite-dir` of yours other than its own folder, in every stage. Flags
before `--` (`-assert`, `-status-only`, `-sax-dir`, `-inventory`) carry over; a `-mode` the file doesn't decide is
written out (`sax test use -mode keyed` runs a config's own tasks with the key). `report`, `report --regrade --case`,
`config pin`, `validate --accept` and `auth mcp` take any `-mode` (`keyless` and `pick` too). The commands take no
`--`; a flag's value that starts with `-` is written `-config=-odd.json`. sax reads a command's flags as the command
parses them: a flag's value is never a flag (`-run-dir -allow-live` names a folder), `-h` asks for help only in a
flag's place, a flag after the first argument that isn't one is an argument, and a flag sax checks (`-allow-live`,
`-live-notice`, `-max-usd`, `-suite-dir`...) given twice is refused.

`report --regrade` without `--case` grades again what the folder holds: a pick study's answers (only `pick.json`),
or a check's task runs (only `probe.json`); a folder with both, neither, or a link in their place is refused, naming
the form that says which.

## sax test <domain>

`sax test <domain|url> [--out dir] [-config file] [-openapi url|file] [-mcp url] [-docs url]...
[-cli npm:<package>|image:<ref> -cli-bin <command>] [-local] [-force]` reads a product the way an agent writing its
config needs it: find's probe and the authoring brief. It prints find's results, a case per probe check, then the
brief: its first lines, the whole of `brief.md` with `-v`; `--format json` carries the whole brief
([output](output.md#commands-that-print-it)). It saves nothing; `--out <dir>` writes `brief.md` and `brief.json`
(`schema_version: brief.v1`) there, with the static probe's report beside them as `probe.json`, in its schema
([what it observed](checks.md#what-the-probe-observed));
like the brief's files, a `probe.json` already there is refused without `-force`. `-o <file>.md` names the brief's file
and writes no `probe.json`. It spends nothing: no model, no key, no judge.

- **What it reads.** The static probe's results; the OpenAPI spec (`-openapi`, else the one the probe finds; a local
  file too): its servers, security schemes and operations, with request and answer fields and enums through local
  `$ref`s; the MCP server's tools (`-mcp`, as a client without a key lists them); `llms.txt` at the site's root and
  the docs roots, and up to 20 docs pages (the ones given, and those `llms.txt` lists on the product's own domains): titles, headings, the start of the text, the
  install commands they show, what they call deprecated. Where the docs render with JavaScript it looks where agents
  look, within the probe's envelope (robots.txt honored) and a cap of 24 exchanges of its own: the `docs.`, `developer.` and
  `developers.` hosts of the product's domains, an `llms.txt` there or one `robots.txt` names, a page's Markdown twin
  (`<page>.md`) when the page shows under 200 characters without JavaScript, the docs pages the sitemap lists on the
  product's own hosts, and, when no spec was given, the spec paths agents try on `api.<domain>` (8 URLs at most).
- **What the checks get.** What you didn't give, it looks for before the probe, so the checks read it too: `/docs` on
  the site (when it's a public page) and the guessed docs hosts become docs roots (two at most), the probe tries the
  spec paths (`/openapi.json`, `/openapi.yaml`, `/api-reference/openapi.json`, `/swagger.json`) on the docs roots, the
  API host and the site, and without an API given it takes the API from the spec's servers, only on the product's own
  hosts (never a server on another company's domain). The brief lists a spec only when `openapi-findable` found it, or
  you gave it. `brief.json`'s `inputs`, brief.md's **Inputs, given and found** and a `found:` line in the
  printed text say which inputs you gave and which sax found. **What couldn't be read** (pages that need JavaScript, a docs host behind sign-in) is listed near the top, in sax's own words. `-config` takes the home page, docs and domains from a
  `sax.yaml` or `vendor.json` (and from a `vendor.json` its `openapi` and `mcp`).
- **A vendor CLI** (`-cli`, with its command as `-cli-bin`): its `--help` tree, read in containers, never on this
  machine: an npm package is installed in the agent images' pinned node image, on Docker's default network, by npm
  alone (`--ignore-scripts`), and only when every package it pulls in is a tarball from registry.npmjs.org; each
  `--help` runs in a fresh container with no network, as nobody, read-only, breadth-first to depth 3, at most 80
  commands, 10 seconds each. When the CLI can't be read, the brief is still written and says why. `update`, `upgrade`, `uninstall` and the like are never run. A CLI that needs its
  install scripts: build an image with it and pass `image:<ref>`.
- **What it writes.** sax's own guidance and a checklist of what the author must decide (the key and its class, live
  hosts, sensitive operations, every documented way, deprecated operations); **drafts**: candidate cases built from
  the API's structure only (methods, paths, enum values reduced to plain words), with draft wording, the facts that
  could prove each and the guard preset to consider, every value left to the author written as an `<author: …>`
  placeholder that `config check` refuses (`V-PLACEHOLDER`); and, apart, everything it read, quoted in fences as
  **untrusted evidence**. It never proposes a credential, a key's value, an `allow` entry or a command.
- **Where it reads from.** Through the static probe's own client and envelope ([guarantees](../guarantees.md#the-authoring-brief)),
  reusing what the probe read. `-local` reads a dev server on this machine instead: the target and every URL must
  be loopback, and only the target's port is read; a config's own home, domains, spec and server are then ignored.
- Exit 0 read; 1 nothing could be read (the brief is still printed or written); 2 usage. It won't write over a file that's
  there without `-force`.


## sax key upload

A hosted free test that names a test key's variable (`key_env`) answers with a one-time private page where you
paste the key ([hosted](../hosted.md#test-keys-and-sax-key-upload)), and a separate `key_upload_url` for a key that's
already in a variable. The two take one key between them. Run this in the shell that holds it:

```
sax key upload --test <test_id> --env ACME_TEST_KEY --url <key_upload_url>
```

sax reads the key from `$ACME_TEST_KEY` and sends it to the link, where it's sealed on arrival; it never prints the
key, and the agent that started the test only names the variable. It refuses, before sending anything, a link that
isn't https on the hosted service's share host (`share.standardax.com`, or staging's) or doesn't name the test, an empty or too short variable, and a key shaped like a live (production) one
(a `live` or `prod` segment in its first 32 characters, such as `sk_live_`): free tests take test keys only, and the
service refuses a live key again. It sends no key it wasn't asked to, follows no redirect, and prints only whether the
key was sealed and the hosts it may go to. The link works once and for an hour.

The key goes straight to the share host, never through a proxy the shell names (`HTTPS_PROXY` or `https_proxy`;
`NO_PROXY` is honored, `ALL_PROXY` isn't read): a proxy that inspects TLS, with a certificate the machine trusts, could
read it. In a shell that reaches the internet only through a proxy (some agent sandboxes and company networks), the
direct connection fails and sax says so, naming the variable, and that the key wasn't sent. Run it from a shell with
direct internet access, or add `--via-proxy` to send it through that proxy: sax tunnels to the share host (`CONNECT`)
and still verifies its certificate, so a proxy that only forwards sees the host name and nothing else, and an
inspecting proxy whose certificate the machine doesn't trust gets nothing (the upload fails). Exit 2 with
`--via-proxy` when the shell names no proxy, `NO_PROXY` covers the share host, or the variable isn't an http, https or
socks5 proxy URL. The proxy's address and password are never printed.
