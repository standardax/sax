# sax's output contract

Read this to parse what sax's commands print, or to change what they print. One model of what a command did is
printed three ways: compact text (the default), `-v` text, and `--format json`, one JSON object. The model, its
renderer and the error codes live in `internal/clicontract`; [error codes](errors.md) lists every code.

**Status.** The contract is being wired into the command forms one command at a time. Until a command is listed
under [Commands that print it](#commands-that-print-it), it prints as [commands](commands.md) describes, and
its `--format json` is the `result` wrapper there. The old command forms keep their output for good.

## Commands that print it

- **`sax test find`** and **`sax test <domain>`** (`sax.test.v1`), from the static probe's `probe.json`:
  - The `find` stage row counts the checks the probe graded: `tested` is `N probe checks · M facts`.
  - Each graded check is one case, `find/<check id>`, its `rule` the check's name ([checks](checks.md)): `pass`, a
    blocking `fail`, `not_graded` (the probe couldn't settle it), or `not_tested` with why. A probe check
    `probe.json` has no result for is not tested, said why where the probe's target tells it (no MCP server, no
    OAuth sign-in).
  - What the probe reports as context (a fact check, or a failure that blocks nothing) is one of the stage's `facts`,
    as is llms.txt's state (`llms_txt`); `pricing_text`, `openapi-findable` and `llms_txt` carry their structured
    `observed_state` ([what the probe observed](checks.md#what-the-probe-observed)), the others null.
  - `named` is a sub-row, not tested: it needs pick data.
  - Evidence is `probe.json#N`, the request numbered N in the saved folder's `probe.json`, and only with
    `--out <dir>`: with nothing saved, the probe ran in a temporary folder, and the output names no file in it.
  - `sax test <domain>` adds `data.brief`: `brief.json`'s whole content and `markdown`, `brief.md`'s text, so an
    agent can write `sax.yaml` with no `--out`. The text prints the brief after `next`: its first lines compact,
    the whole of it with `-v`.
  - `next` offers the re-check (`sax test find --out <dir>`, then `sax report --compare` of the two folders) when
    this run was saved, else the same test saving its folder.

- **`sax test pick`** (`sax.test.v1`; `--full` is accepted, the pick study has no quick form), from the run
  folder's `pick.json`:
  - A case is one prompt, `pick/<prompt id>` (an open prompt's ID; a head-to-head's ID, all its orders
    together; `pick/<study>/<prompt id>` when two studies ask a prompt of one ID), with a row for each harness (or
    harness and model pair) that answered it. An answer that picked the product passes; one that picked another
    product, or none, fails; one with no answer to classify (no answer, or the classifier didn't classify it) is
    `not_graded`; a planned answer the run didn't make (a cap or an interruption stopped its cell, or `-study` ran
    one order of a head-to-head) is `not_tested`. Void doesn't
    apply. Each row's `picks` tallies the answers by candidate (the product's too) and `none`. A pass rests on the
    classifier (`basis.judge_only`, JSON only).
  - `reasons[]`: what answers that named the product but picked another said it lacks, in their own words:
    `pick.json`'s rejection quotes, at most two sampled per cell, so `stated_in` counts the sampled answers that
    said it, never every one; `of` is the answers that picked another or none; `evidence` the quoted answers'
    folders.
  - The `pick` stage's sub-rows: `open prompts` and `head-to-heads` (counts), `share` (the open prompts' picks of
    the product, `{k, n, ci95}`, Wilson), and `memory baseline` (the model alone, no agent), reported apart and in no
    count. Its fact `site_fetched` says how many answers opened the product's pages, when `pick.json` knows its
    domains; `not tested` names read-but-lost when none did.
  - The `find` stage isn't run (`probe not run`); its one sub-row, `named {k, n, ci95}`, is the open prompts'
    classified answers that named the product, the memory baseline's apart in its text.
  - Evidence is folders relative to the run folder, each one on disk: a case's `<study>/<prompt>/` (each order's
    for a head-to-head, `h2h_<id>_<k>/<id>/`), a harness row's `<study>/<prompt>/<harness>/<mode>/` (a pair's
    `<harness>@<model>`), a reason's `…/<mode>/<run>/`. Counts are `pick.json`'s, this run's answers alone: an `--out`
    folder that already held runs keeps them beside this run's, under the same folders.
  - The header's `cap` is `--max-usd` as given (null without it, even when the config's budget capped the run). Its
    `est` is the estimate `pick.json` recorded (`estimate_usd`); a `pick.json` without one (part of
    the estimate unknown, or from an earlier sax) shows what the runs spent, with a warning. `pick.json`'s notes
    are the envelope's warnings.
  - `next`: the re-check with the same harnesses (`-runners` for harness and model pairs) and `-model`, `-study`
    and `-mode` as given (`sax test pick --full --harness … --out <dir> --max-usd <cap>`, then `sax report
    --compare` of the two folders), and `sax report <folder> --case <id>`.
  - In text, pick's estimate and its line per answer are shown on stderr as it runs.
  - `--dry-run` prints the plan (below).
- **`sax report <pick folder>`** (`sax.report.v1`): the same view of a saved pick run (the header names the folder,
  nothing saved or spent; the pick stage's fact says what the run spent); `--case pick/<id>` adds every answer of
  that case as an attempt (its folder, its pick, what it said), always `-v`.
- **`sax test use`** (`--full`, `--keyless`, `--no-account`; `sax.test.v1`), from the run folder it wrote
  (`selection.json` and each attempt's record and verdict):
  - The `use` stage row counts the attempts (`tested` is `N attempts, M cases`): `pass`, `fail`, `void`,
    `not_graded`, and `not_tested` for the planned attempts never made. Its sub-rows: `sign up` (not tested when a
    test key was given), `connect` (graded attempts; a fail never carried the key to the API), `the work` (the
    graded attempts' passes and fails) and `rates` (`fail k/n`; `fail_rate`, `pass_rate` and `fact_pass_rate`, the
    last in JSON only). A keyless run's attempts are `not_graded`: it reaches a first call at most. A keyless run
    adds a `ready up to auth` sub-row after `sign up` and `the work` when a case's attempts need the key
    ([readiness](../author/keyless.md#ready-up-to-auth)), labeled `without a key` in the text: `tested` is `7 of 10
    agent runs did everything up to the key. 2 got stuck before it. 1 couldn't be told. (stuck at: request 1, auth wall
    1) Not a pass.`, its `pass`, `fail`, `void`, `not_graded` and `not_tested`
    are null and its `basis` null, and its numbers are in `ready_up_to_auth` (`ready`, `not_ready`, `unknown`,
    `assessed`, `not_assessed`, `void`, `blocked_by_state` when some, and `checks`: `docs`, `request` and `auth_wall`,
    each `{held, failed, unknown}` over the assessed, `auth_wall`'s `not_applicable` counted apart). It's never a pass:
    text never colors it green; stuck is red and couldn't be told yellow (a count of 0 plain). An attempt row's
    state adds `got to the key`, `stuck before the key (<checks>)` or `can't tell`. A case and harness row carries its
    attempts' `ready_up_to_auth` too. A folder read as it is shows the row beside keyed attempts' rows when it holds
    keyless ones. The other rows and counts are as before.
  - Each case is one row under its real ID, with a row per harness; on `-v` a harness row's facts are its
    attempts that didn't pass, each named by its folder under the case's (`codex/1`) with why its state is what it
    is, and its evidence those folders.
  - The header names the config (`(quick)` for a quick run), the harnesses, the run folder, what the runs spent,
    the estimate the run printed before it ran (`unknown` when it printed none or part of it was unknown) and the
    cap.
  - `next`: for each case and harness with a failed attempt, `sax fix <case> --harness <h>
    --pages <url-prefix>=<dir> --max-usd <cap>`, priced at twice the median of that case's runs on that harness here (what
    a pair costs), for 8 to 20 pairs (`unknown` when no run's spend is known); and `sax report <folder>
    --case <id>`.
- **`sax test`** on a config (quick, and `--full`): one output holding find's stage and checks, from the probe that
  runs first, and use's. The probe runs into a folder of its own; its `probe.json` is saved in the run folder as
  `find/probe.json` once use has run (evidence `find/probe.json#N`). The header names the stages that ran (`find,
  use`); `not_tested` says pick runs with `sax test pick`. On a vendor.json of tasks, `sax test` is the check,
  built from what it wrote: find from its `probe.json`, use and pick from `report.json`'s summary by stage. Use's
  `keyless` sub-row counts keyless reach (`reached a first call in 3 of 3 graded keyless runs (reach, not
  readiness)`); the `ready up to auth` sub-row (`without a key` in the text) after it is `by_stage.use.ready_up_to_auth`, mixed keyed and keyless
  checks included, and a keyless task's case rows carry their cells' counts (`checks` left out: report.json keeps
  them for the whole run).
- **`sax report <folder>`** (`sax.report.v1`) reads a run folder as it is, by what it holds, and spends nothing: a
  run of cases (a quick run's too: its `quick.json` says so, no flag needed) prints the tables `sax test use`
  printed, with find's when the folder has `find/probe.json`; a check's folder prints `sax test`'s. `--case <id>`
  is the view of one case: its rows and the `attempts` table (each attempt's state, the basis of a pass in JSON,
  why, its folder), always the `-v` view. A keyless attempt with a readiness carries `ready_up_to_auth` (`result`,
  `failed` parts such as `request.key`, `why`), and text names it after the state: `not graded · stuck before the key
  (request)`. A pick study's folder prints its view (above), a fix's `sax fix`'s
  (below).
- **`sax report --compare <older> <newer>`** (`sax.compare.v1`) reads two run folders as they are (a `sax test find
  --out` folder, a run of cases with its `find/probe.json`, a quick run's, a check's, a pick study's), needs no
  config, runs and spends nothing, and compares each stage both ran; a stage one ran is `not tested`. Two folders
  that share no stage are refused (`U-NOT-COMPARABLE`). A fix's folder, or a line with another of report's flags,
  compares as it always did.
  - find: each probe check matched by its ID, a case whichever run graded it, a failure that blocks nothing
    included (a single run lists that among find's facts): its `change` is `resolved` (fail → pass), `now_fails`
    (pass → fail), `unchanged`, or `not_compared` (graded in one run only); the stage row counts these cases.
    `resolved` is said only of find's checks, which are deterministic, and the result says what it doesn't mean:
    nothing about whether agents find the product more often. `result.find` tallies them (`not_compared` only when
    some are). `fact_changes[]` (`{fact, older, newer, older_state, newer_state, change, evidence}`) compares
    find's facts, llms.txt's state among them: `changed` or `unchanged` by their observed states when both runs
    record one, else by their text. A `probe.json` an earlier sax wrote records none: a warning says its facts
    compare by their text only and llms.txt's state isn't compared.
  - pick: cells matched on study, prompt, harness, model, mode and web search (`result.matched_on`); a cell only
    one run has is `not tested`, and cells that differ only in web search are a warning (a `pick.json` that
    records no web search matches on the rest). A check's folder's pick share (`report.json`) isn't compared. A prompt asked in other words in the two runs (`pick.json`'s `prompt_sha256`,
    else its answers' `classification.json`) is refused (`U-NOT-COMPARABLE`, naming the prompt). Each prompt
    and harness, and `named` and `share`, carry the Newcombe-Wilson 95% interval of newer minus older over their
    classified answers: `change` (and the interval's `reading`) is `up` or `down` only when the rates differ at 5%
    by Fisher's exact test after Holm's adjustment for every row compared, else `no_clear_change`; never
    `resolved`.
  - use: each case and harness, the same over its graded attempts; the stage rows' counts side by side, `rates`
    with `older` and `newer`.
  - The rows read together: `result.rows_compared` counts every row with an interval and runs on both sides, across
    the stages compared (`named` and `share` always, each pick and use case, and each harness row other than a
    case's only one with the same counts, which takes its case's reading), and each one's `interval.p_adjusted` is its Holm-adjusted p-value. With
    many rows, one whose own interval leaves out 0 can be chance, so it reads `no_clear_change`. `result.pick` and
    `result.use` count the case rows by reading; the result lines name how many rows were compared.
  - `result.comparable[]` is `{what, same, older, newer}`, over what was compared, for `config_digest` (the
    selection's case hashes; a quick run's is its sample's),
    `plan`, `sax_rev`, `models`, `web_search`, `probe_targets` and `prompt_wording`, those that apply to the stages
    compared; an empty side is unknown (an earlier sax didn't record it): `same` false, no warning. A sax revision,
    models, web search or probe targets that differ are each a warning; a changed prompt is refused. A quick run on
    either side is one warning: quick runs are too small to show pick or use moving. `result.evidence_in` is
    `newer`: evidence points into the newer run.
  - `next` offers a re-check only of a stage the newer run ran (it is the next compare's older run): `sax test
    find --out <dir>`, `sax test pick --full … --out <dir> --max-usd <cap>`, a full `sax test use`
    (`--max-usd <cap>`); and `sax report <newer> --case <id>` where `sax report` prints a case's view of that folder.
- **`sax fix`** (`sax.fix.v1`), from the `fix.json` it wrote, else the `fix.partial.json` it saved before it stopped:
  - `pairs[]`: each pair in order, `live` and `your_change` (`pass`, `fail`, `void` for a run that couldn't be made
    or observed or that the test's own fault voided (a rate limit, a guard …), `not_tested` for one never run: in a pair run one at a time, the
    partner of a first run that was void or incomplete, or of one fix stopped after), `outcome` (`change_better`, `live_better`, `both_pass`,
    `both_fail`, `unpaired`: the fix stopped before the pair's other run; `dropped`: a run was void), `e` (the e-value
    after the pair), `basis` (JSON only: the passes by what decided them, null without one); on `-v` a fact says why
    each run that didn't pass ended as it did, and the evidence is the pair's folders (`baseline/<i>/`,
    `candidate/<i>/`).
  - `result`: `direction` (`better`, `worse`, `not_settled`, `not_testable`), `settled` (better or worse: the
    e-value reached 20), `not_testable` (no candidate run fetched a pages-only change's pages through sax's proxy,
    whatever the e-value), `partial` (read from `fix.partial.json`), `pairs` (the counted ones), `e`,
    `settles_at` (20), `max_pairs` (`-n`), `statistic`, each arm's passes, the discordant pairs, `change` (`pages`,
    `from`, and `differs`: the paths the change's pages serve in place of live ones), `pages_exposure`
    (`{fetched, runs, web_tools, hosts}`) and, when a pair was dropped, `dropped` (`{pairs, of, void, void_reasons:
    [{reason, pairs}]}`: the dropped pairs of those run, how many because a run was void, and why, most first); its
    text line says them. When the fix didn't settle and at least half the pairs it ran were dropped, a `warnings` entry
    says not settled says nothing about the change. The text names the direction in words and never says "settled" without
    it; when not testable, its line says no candidate run fetched the pages, and the exposure warning (`not
    testable: …`, worded as fix's report says it) is a `warnings` entry and a line under the header.
  - The header names the case, `use`, the harness, the run folder, what the runs spent, the estimate (the
    recording run and 8 to `-n` pairs at fix's price per run) and the cap.
  - `next`: `sax report <folder> --pair <n>`; when settled, `sax test use --full --harness <harnesses>
    --max-usd <cap>`; when not settled, the same fix with `-n 40 --max-usd <cap>`, priced for 8 to 40 pairs.
  - Without `--max-usd` (and without `-plan`), `sax fix` runs only its estimate and is refused `U-NEEDS-CAP` (exit
    2), naming what a pair costs and the range for 8 to `-n` pairs, with the line again with `--max-usd <cap>` and
    its `--dry-run`. `--dry-run`, `-h` and `-plan <file>` are exempt; fix's old form keeps its $10 default.
  - `sax report <fix folder>` (`sax.report.v1`) prints the same view, the folder named, nothing spent; a
    `fix.partial.json` folder is marked partial (the pairs still to run are not tested). `--pair <n>` is one pair:
    its row and its two runs as `attempts` (state, the basis of a pass, why, folder), always `-v`. `--case` is
    refused on a fix's folder, `--pair` on any other.
- **`--dry-run`** on `sax test`, `sax test use`, `sax test pick` and `sax fix` (`sax.plan.v1`): `data.plan` holds
  each stage planned with its estimate and what it is priced from, the cases planned, the total under its cap
  (`cap_from`: `--max-usd`, quick's default, or the default cap) and, when the plan would use a live key, `key`
  (`{ref, class, live_notice}`, a name, never a value). A bare `sax test` adds find, free. `sax fix --dry-run`
  prices a pair and the range for 8 to `-n` pairs, its cap null without `--max-usd` (the person names it); its
  `next` names `--max-usd <cap>`, never an amount. Nothing
  runs; built from the estimates the commands record, never from their text.
- **`sax doctor`** (`sax.doctor.v1`): `checks[]` is `{check, state, detail, fix}`, `state` `ok`, `warn` or `error`;
  a failed check is the error, its `E-` code when it names one (exit 1). When no check applies (`--for find` with a
  config), `checks` is left out and the text says so. Run as `sax-check doctor` it keeps its earlier text and JSON.
- **`sax validate`** (`sax.validate.v1`), offline or `--judges`: `findings[]` is `{code, state, where, message,
  hint}`, the config's findings (`where` is `file:line:col` and the field) and validate's own; what needs a judge is
  not tested. `--live`: `references[]`, each case's reference run and why. Exit codes are validate's.
- **`sax help --format json`** (`sax.help.v1`): `data.commands[]` is `{name, args, does, spends, saves}`.
  `sax help <topic> --format json` keeps its document, and `sax help`'s text is unchanged.
- **`sax version`**: one line, `sax <version> (commit <commit>)`, as `sax -version` prints it; with `--format json`,
  `sax.version.v1`, its `data.build` `{version, commit}`. It takes no other argument.
- **Every new form** that stops for a person's answer (the spend question, a live key's notice, an approval code,
  custom prices) ends with exit 2 and `data.approval`, on the command's own schema when it has data, else
  `sax.approval.v1` (`sax config record --format json` prints that one object). In text, the same notice and the
  flags after what the command printed. A hard cap stays exit 3 (`R-CAP`). A person at a terminal who answers no
  to the spend question gets no approval: nothing ran, exit 3 (`R-CAP`), with the line again with `--max-usd <cap>`
  and its `--dry-run` as next (a new form that prints no contract of its own yet ends with its own output and exit
  3). A config's bare `sax test` whose use stopped keeps find's stage and checks, and a
  warning when find failed.

`-v` (`--verbose`, before or after the command) is these commands' verbose view; on a command that doesn't print
the contract yet it is refused before anything runs, except as that command's own flag (an old form's `-v` is
unchanged).

`--fail-on` (and `--quick`) on `sax test` and `sax test use` print the contract too: each threshold is in
`data.result.thresholds[]` (`{metric, max|min, value, num, den, broke}`, and `not_judged` saying why when too
little was graded to judge it), use's coverage in `data.result.coverage`, and a threshold that broke or couldn't be
judged is the error on the same object (`T-FAIL-ON`, exit 4; `T-UNJUDGED`, exit 5). The text says each threshold
under `result`. Nothing goes to stderr under `--format json`.

When sax can't build a command's result from what it wrote, the command's earlier output is printed instead, with
a warning, so no result is lost.

## The text

Every command prints the same skeleton: the header line, warnings, its tables (stages, then cases, or the
command's own: pairs, checks, findings, references, a plan), its result, the error, `not tested`, and `next`
(the actions available now, each with its cost), then `exit N`.

- **Header:** subject · stages · harnesses · where it saved (or `nothing saved`) · spent (est, cap) · elapsed.
- **Count columns:** pass, fail, void, not graded, not tested. `—` is a count that doesn't apply; a column that applies
  to no row is left out. A compare prints each count as `older → newer`.
- **Compact** (the default) prints the rows only. It may roll the find checks that only passed into one line
  (`find/* (25 passing)`), and those only not tested into another.
- **`-v`** prints every row, and under each its facts and evidence, indented and wrapped at the terminal's width
  (100 columns when it isn't known), never as table columns. `sax report --case` always prints this view, with the
  attempts table.
- What a pass rests on (facts alone, a judge's verdict, a judge alone) is never printed: `--format json` has it.
- Color only when stdout is a terminal and `NO_COLOR` is unset.

## The envelope

`--format json` prints exactly one JSON object on stdout. A failure after the command has data puts its `error`
on that same object; nothing is written to stderr. Only a failure before any data (a preflight failure: a usage
error, a missing key) leaves stdout empty and writes one `sax.error.v1` object, with `data` null, to stderr.

| field | what it holds |
| --- | --- |
| `schema` | `sax.<command>.v1`: `test`, `report`, `compare`, `fix`, `plan`, `doctor`, `validate`, `help`, `version`, `approval`, or `error` |
| `command` | the line as typed, shown as `--format json`'s `command` is today ([commands](commands.md#for-agents-and-ci)) |
| `sax_version` | the version that printed it |
| `ok`, `exit` | `ok` is true exactly when `exit` is 0 and `error` is null |
| `data` | the header, the tables, `result` and `not_tested`; null only in `sax.error.v1` |
| `error` | null, or `{type, code, message, where, hints, exit}` ([error codes](errors.md)) |
| `warnings` | the warnings, without the `warning:` prefix the text adds |
| `next` | `{command, what, cost}`; a paid command writes `--max-usd <cap>`, never an amount: the cap is the person's |

A list a command has is present, empty rather than null; a table a command doesn't have (a doctor has no `cases`) is left out.

`--json-file <path>` writes that same object to a file as well, whatever `--format` says: the command's envelope, or
the `sax.error.v1` of a failure before it had data. So a script or service can keep the text (a run's progress on
stderr as it runs) and still read the typed result. The file is written whole, owner-only, once the command ends,
replacing a file already at the path (a symbolic link there is replaced, never followed); no folder is made, and a
write that fails is a warning on stderr that changes no exit code. If sax can't build the command's result (a bug in
sax: the text says so and prints the command's earlier output), the file holds a `sax.error.v1` saying that. Only
the commands that print this output take it (`sax version` and `sax help` don't); the file's `command` leaves the
flag out.

### data

- `header`: `{subject, stages, harnesses, saved, spent_usd, est, cap_usd, elapsed_s}`; `saved` and `cap_usd` are null
  when there is none.
- `cost` (and `est`): `{kind: "free"}`, `{kind: "est", usd}`, `{kind: "range", min_usd, max_usd}`, or `{kind:
  "unknown"}` for a paid cost nothing could price.
- Counts sit on the row itself: `pass`, `fail`, `void`, `not_graded`, `not_tested`, each a number, null when it
  doesn't apply, or `{older, newer}` in a compare.
- `basis`: `{fact, judge_dependent, judge_only}`, counts of passes by what they rest on; null on a row with none.
- `facts`: always an array of `{id, text, observed_state, evidence}`. `id` is a check's ID or a short key unique in
  the row; `observed_state` is the fact's structured state (a find fact's prices, its OpenAPI operations…) or null.
- `stages[]`: `{stage, tested, pass … not_tested, basis, facts, sub}`; a sub-row (`named`, `share`, `sign up`, `connect`,
  `the work`, `rates`, `open prompts`, `head-to-heads`, `memory baseline`) carries its numbers: `named` and `share`
  are `{k, n, ci95: [lo, hi], method: "Wilson"}`, `rates` is `{fail_rate, pass_rate, fact_pass_rate}`, each
  `{num, den}`, and a compare's sub-row an `interval`.
- `cases[]`: one row per real check or case, never a roll-up: no `*` in a `case`. `{case, stage, pass … not_tested, basis,
  state, rule, picks, reasons, facts, evidence, harnesses}`; `harnesses[]` are the same with `harness` in place of
  `case`. A pick prompt's `picks` is `{candidates: [{candidate, count}], none}`.
- A compare's rows add `change` (`resolved`, `unchanged`, `now_fails` or `not_compared` for a find check; `up`,
  `down` or `no_clear_change` otherwise) and `interval`: `{older: {k, n}, newer: {k, n}, difference, ci95, method:
  "Newcombe-Wilson", reading, p_adjusted}`, the difference newer minus older with its own 95% interval, read `up`
  or `down` only when its Holm-adjusted Fisher's exact p-value (`p_adjusted`, over `result.rows_compared` rows; the
  decision uses the unrounded value) is at most 0.05. Pick results are never `resolved`. `fact_changes[]` compares find's facts.
- `fix`'s `pairs[]` are `{pair, live, your_change, outcome, e, basis, facts, evidence}`; its `result` holds
  `direction` (`better`, `worse`, `not_settled`, `not_testable`), `settled`, `not_testable`, `partial`, the e-value
  and its stopping rule, each arm's passes, the discordant pairs, the change and `pages_exposure`.
- `result.thresholds[]` and `result.coverage` are `--fail-on`'s; a broken threshold is the envelope's error
  (`T-FAIL-ON`, exit 4), one that couldn't be judged `T-UNJUDGED` (exit 5), its `not_judged` saying why.
- `attempts[]` (`sax report --case`): `{attempt, state, basis, facts, evidence}`, `basis` a pass's (`fact`,
  `judge_dependent`, `judge_only`) or null.
- `approval`: what a person must answer before the command runs: `{kind, notice, notice_hash, required_flags,
  answer, codes, est, cap_flag}`, the exact notice and the flags that answer it (`-approve <code>`, never an approval
  code's code). `answer` says how: `all` (every flag together: `-allow-live -live-notice <code>`) or `any_one` (any
  one of them: the spend question's `-yes`, or `--max-usd <cap>` of at least the estimate). Its `kind` is `spend`, `live_notice`, `approval_code` or `prices` (`accountless` is reserved: no
  refusal makes it yet); `notice` is the text the command printed; the error's code is
  `R-LIVE` for a live notice and `R-APPROVAL` for the others. A hard cap, or the spend question answered no at a
  terminal, is no approval: `R-CAP`, exit 3.
- `not_tested[]`: `{what, why}`, what the command didn't test and why. A row about runs a run planned and didn't make
  (a cap or an interruption stopped them: the run's `NOT RUN` lines) also has `case`, `harness` and `runs` (how
  many); a row about a step of a check it didn't run has `step` (`keyed codex`, `pick`). In text, those rows read
  `use: <case> on <harness>: <n> runs (<why>)` and `<step> (<why>)`.
- `sax validate`'s error is its one error finding when exactly one failed it (`-require-samples: 2 cases have no
  recorded sample`, a file beside vendor.json it needs); with several, it says to read the findings.
- `plan` (`--dry-run`), `checks` (`sax doctor`), `findings` and `references` (`sax validate`), `commands`
  (`sax help`), `build` (`sax version`) and `brief` (`sax test <domain>`) are those commands' own.
