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
  - Evidence is `probe.json#N`, the request numbered N in the saved folder's `probe.json`, and only with `--out
    <dir>`: with nothing saved, the probe ran in a temporary folder, and the output names no file in it.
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
    --compare` of the two folders); `sax report <folder> --case <id>` joins it once `sax report` prints the pick view.
  - In text, pick's estimate and its line per answer are shown on stderr as it runs.
  - `--dry-run` prints the plan (below).
- **`sax report <pick folder>`** (`sax.report.v1`, built and tested, printed once `sax report`'s contract dispatch
  lands; until then `sax report` on a pick folder prints as before): the same view of a saved pick run (the header names the folder,
  nothing saved or spent; the pick stage's fact says what the run spent); `--case pick/<id>` adds every answer of
  that case as an attempt (its folder, its pick, what it said), always `-v`.
- **`--dry-run`** on `sax test`, `sax test use`, `sax test pick` and `sax fix` (`sax.plan.v1`): `data.plan` holds
  each stage planned with its estimate and what it is priced from, the cases planned, the total under its cap
  (`cap_from`: `--max-usd`, quick's default, or the default cap) and, when the plan would use a live key, `key`
  (`{ref, class, live_notice}`, a name, never a value). A bare `sax test` adds find, free. `sax fix --dry-run`
  prices a pair and the range for 8 to `-n` pairs, its cap null without `--max-usd` (the person names it); its
  `next` names `--max-usd <cap>`, never an amount. Nothing
  runs; built from the estimates the commands record, never from their text.
- **`sax doctor`** (`sax.doctor.v1`): `checks[]` is `{check, state, detail, fix}`, `state` `ok`, `warn` or `error`;
  a failed check is the error, its `E-` code when it names one (exit 1). Run as `sax-check doctor` it keeps its
  earlier text and JSON.
- **`sax validate`** (`sax.validate.v1`), offline or `--judges`: `findings[]` is `{code, state, where, message,
  hint}`, the config's findings (`where` is `file:line:col` and the field) and validate's own; what needs a judge is
  not tested. `--live`: `references[]`, each case's reference run and why. Exit codes are validate's.
- **`sax help --format json`** (`sax.help.v1`): `data.commands[]` is `{name, args, does, spends, saves}`.
  `sax help <topic> --format json` keeps its document, and `sax help`'s text is unchanged.
- **Every new form** that stops for a person's answer (the spend question, a live key's notice, an approval code,
  custom prices) ends with exit 2 and `data.approval`, on the command's own schema when it has data, else
  `sax.approval.v1` (`sax config record --format json` prints that one object). In text, the same notice and the
  flags after what the command printed. A hard cap stays exit 3 (`R-CAP`).

`-v` (`--verbose`, before or after the command) is these commands' verbose view; on a command that doesn't print
the contract yet it is refused before anything runs, except as that command's own flag (an old form's `-v` is
unchanged). `--quick` and `--fail-on` lines keep the form's earlier output for now.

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
| `schema` | `sax.<command>.v1`: `test`, `report`, `compare`, `fix`, `plan`, `doctor`, `validate`, `help`, `approval`, or `error` |
| `command` | the line as typed, shown as `--format json`'s `command` is today ([commands](commands.md#for-agents-and-ci)) |
| `sax_version` | the version that printed it |
| `ok`, `exit` | `ok` is true exactly when `exit` is 0 and `error` is null |
| `data` | the header, the tables, `result` and `not_tested`; null only in `sax.error.v1` |
| `error` | null, or `{type, code, message, where, hints, exit}` ([error codes](errors.md)) |
| `warnings` | the warnings, without the `warning:` prefix the text adds |
| `next` | `{command, what, cost}`; a paid command writes `--max-usd <cap>`, never an amount: the cap is the person's |

A list a command has is present, empty rather than null; a table a command doesn't have (a doctor has no `cases`) is left out.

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
- A compare's rows add `change` (`resolved`, `unchanged` or `now_fails` for a find check; `up`, `down` or
  `no_clear_change` otherwise) and `interval`: `{older: {k, n}, newer: {k, n}, difference, ci95, method:
  "Newcombe-Wilson", reading}`, the difference newer minus older, read `up` or `down` only when its 95% interval
  excludes 0. Pick results are never `resolved`. `fact_changes[]` compares find's facts.
- `fix`'s `pairs[]` are `{pair, live, your_change, outcome, e, basis, facts, evidence}`; its `result` holds
  `direction` (`better`, `worse`, `not_settled`), `settled`, `not_testable`, `partial`, the e-value and its stopping
  rule, each arm's passes, the discordant pairs, the change and `pages_exposure`.
- `result.thresholds[]` and `result.coverage` are `--fail-on`'s; a broken threshold is the envelope's error
  (`T-FAIL-ON`, exit 4).
- `approval`: what a person must answer before the command runs: `{kind, notice, notice_hash, required_flags,
  codes, est, cap_flag}`, the exact notice and the flags that answer it (`-approve <code>`, never an approval
  code's code). Its `kind` is `spend`, `live_notice`, `approval_code` or `prices` (`accountless` is reserved: no
  refusal makes it yet); `notice` is the text the command printed; the error's code is
  `R-LIVE` for a live notice and `R-APPROVAL` for the others. A hard cap is no approval: `R-CAP`, exit 3.
- `plan` (`--dry-run`), `checks` (`sax doctor`), `findings` and `references` (`sax validate`), `commands`
  (`sax help`) and `brief` (`sax test <domain>`) are those commands' own.
