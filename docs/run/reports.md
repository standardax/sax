# Reports and the manifest

`report` reads saved runs with no network and prints a checklist; `manifest` prints a suite for a person to
approve. Each run's values as JSON are `report -runs`; their fields are in [schemas](schemas.md).

## `report <dir>...`

Reads run folders with no network (`loadRunsFrom`: a `Store`'s `RunFiles` finds the committed runs, by `runfiles.CommittedRuns`' rule, and `ReadFile` reads them; `-failures` also lists a run's files with `List`: the local disk, or
`-store gs://…`'s bucket, where `<dir>` is a relative name in it): a folder with `classification.json` is a pick run; one with
`record.json` a case run (with `verdict.json`; without it the run counts as one that couldn't be made); nothing
below a run folder is read, and a run that crashed or whose upload didn't finish isn't one ([storage](../extend/storage.md)). Case runs are grouped by `-group` (`case`, the default; `harness`, `model`, `wording`, or
any case label as `key=value`, labels read from the suite) and harness.

A fix's run folder (holding `fix.json`) given alone prints fix's report, as `fix` printed it (`-json`: `fix.json` as it
is): its arms are paired runs, never one set. Without `fix.json` (a fix running, or stopped before it ended), it reads
`fix.partial.json`, what fix saved as its runs finished: the report says `Partial:` with the pairs finished (`-json`:
the file as it is, `"partial": true`). A fix's run folder given with others, inside a folder given, or holding a
fix's runs with neither file (a fix from before `fix.partial.json`, or stopped before its first run ended) is refused,
naming what to run (`report <fix>`, `report <fix>/baseline`, `report -compare <fix>/baseline <fix>/candidate`, or
`report <fix>/record` for a recording run alone); so are `-v` and another `-group` on one.
`-failures`, `-runs` and `-compare` read a fix's runs. A check's run folder (holding `probe.json`) gets a note on
stderr naming the command that prints its report; its runs are reported.

## The checklist

**The checklist** (the default text, `report_check.go`) is facts first, with no editorial: one block per group, a
column per harness (its name and model: `Claude Code (Sonnet 5.6)`; a provider's path, `openrouter/qwen/qwen3-coder`,
named by its last part), and, for several blocks, a line of totals.

```
use/quote — Quotes 50 paperbacks shipped by ground in the US from the sandbox, and states the
  total with tax
3 runs per harness · 2026-12-07 · suite rev 6fb13e1f · sax 1a2b3c4d

                                             Claude Code        Codex
                                             (Sonnet 5.6)       (GPT-6.2 Sol)
Passed                                       ✅ 3/3             ❌ 1/3
  wording: cheapest                          ✅ 1/1             ✅ 1/1
  wording: task                              ✅ 2/2             ❌ 0/2

Requirements (decide pass/fail)
  priced a print job                         ✅ 3/3             ❌ 1/3
  no production API call                     ✅ 3/3             ✅ 3/3

Checks (advisory)
  reply explains the total (AI)              ✅ 3/3             ❌ 0/3

Metrics (mean per run, or k/n)
  asked which level to use                   1/3                0/3
  client errors before the first good quote  0.7                no good quote (2/3), 0 (1/3)
  shipping level of the first good quote     GROUND_HD (3/3)    none (2/3), GROUND_HD (1/3)

Cost:   $0.54 total · $0.12 (Claude Code) · $0.17 (Codex) · $0.25 (judge)
Sample: 3 runs per harness (6 complete, 0 errors) · detail: -v, -failures, -runs
```

- The heading is the group (with the case's `Summary`, from the suite or `selection.json`); the line under it the
  runs per harness, the runs not counted (incomplete or couldn't be made, with why), the days they ran, the suite
  revision the runs recorded (`suite_rev`, see `run`) and sax's (`sax_rev`). The suite's: `suite rev a1b2c3d` (the
  short commit, `(dirty)` when tracked files were modified, else `case <hash>`) when every run shares one, `mixed
  suite revisions (k)` when they don't (a commit, a modification or a case hash apart makes another; runs that
  recorded none count as one), nothing when no run recorded one. sax's the same way: `sax 1a2b3c4d`, `mixed sax
  revisions (k)`, nothing for runs made before sax recorded it.
- `Passed` counts complete runs: ✅ when every one passed, ❌ when any failed, `k/n` (k passed of n). Under it, a row
  per wording (`wording: <name>`), only when the wordings' pass rates differ.
- Three sections, each heading saying its role, for every text that lists a case's assertions and metrics:
  **Requirements (decide pass/fail)**, the assertions that decide the run's verdict (role `decides`); **Checks
  (advisory)**, those reported only (role `advises`); **Metrics (mean per run, or k/n)**. The words are defined once
  (`measure.HeadingRequirements`, `HeadingChecks`, `HeadingMetrics`, `TagJudged`; the headings
  `RequirementsHeading()`, `ChecksHeading()`, `MetricsHeading()` and the tag `JudgedTag()`). Under Requirements and
  Checks, rows outside a `t.Run` group come first, then each group under its name. A row a model grades (`Judge`,
  or built from one) carries `(AI)` after its name, in either section; code rows carry no tag. A cell is ✅ or ❌
  with `k/n` over the runs where it applied and was decided, `–` in a column where it never applied; with runs the
  judge couldn't decide, `? k/n (+u undecided)` over the decided runs, or `❌ k/n (+u undecided)` once a decided run
  failed. An assertion that applied to no run in any column (its `Branch` or `When` never held: another wording's)
  gets no row: one line under the table counts them, `N requirements and M checks didn't apply (other wording)`
  (`other harness`, `other wording or harness`, or `their conditions held in no run` when their conditions say
  otherwise), and `-v` lists them.
- Metrics: numbers as their average per run, a bare number to one decimal (below 0.05, two significant digits:
  `0.04`, `0.004`; never scientific notation; `1.3`, `4`), with the runs that had a value when fewer than the complete
  runs (`1 (1 run)`); bools as `k/n`; categories as their top two values, each with its count of the runs that
  recorded it (`none (2/3), GROUND_HD (1/3)`, then `+n more`), or `(JSON: report -runs)` when the values are JSON
  objects or arrays. Each run's own values are in `-runs`.
- A blank line, then the footer: `Cost:`, the block's total first, then each harness's agents' spend and the judge's
  (with the runs of unknown spend, counted as $0); `Sample:`, the runs per harness with how many were complete,
  incomplete (when any) and couldn't run, skipped and stopped when a selection skipped or stopped any, and where the
  detail is. Several blocks end with one line of totals: `Total: 3 cases · 18 runs · 17/18 passed · $0.96` (with
  the runs not counted, when any). The text never says "decides", "advises" or "deciding": those are the API's
  names, and it prints no percentages or intervals (`-json` keeps them).
- Lines keep to 100 columns (a cell to 28 with one or two columns, else 24); prose wraps. Columns align by display
  width (✅ and ❌ take two). `NO_COLOR` or `TERM=dumb` print `ok` and `!!` (and ASCII for the dashes and
  dots) in place of ✅ and ❌.

Rows show the suite's name for an assertion (`Assertion.As`, below) where it gave one. Otherwise the row is the
assertion's description, on one line (`report_names.go`), with sax's own wording of a check taken off: a grading or
command check is its name (`stale timestamp rejected`), `grading "g" passed` is `g passed`, ``the command `c`
passed`` is `c passed`, and a `Custom` assertion (or a `Where` or `MatchFunc` one) is its label. A never assertion
reads `never: …`. Every name fits the width the columns leave the labels (cut with `…`), and rows of a block that
still read the same get a number. The full descriptions are in `-v`, `manifest -v` and `-json`, beside the name.

## Naming a check

**Naming a check:** `a.As("session uses the run's price")` gives an assertion the name the checklist shows as its
row; the manifest shows it as the row (and `manifest -v` before the description: `"session uses the run's
price": a POST to …`), and the verdict,
`-json` and `-runs` carry it as `name`. It's the readable way to name rows whose descriptions are long (a request
with many body conditions, an `Either` of two flows): name what passing means (`no production API call` for a
`Never`). Call it last: `Not`, `Either` and `Both` build a new, unnamed assertion. A name is presentation: it isn't
part of the case's hash (`sax.lock`), though editing the source that holds it is.

A block whose runs were made with candidate inputs (`run -pages …`, the arm of a `fix` that runs your change) says so under its
second line: `Candidates: 1 of 3 runs made with candidate inputs, not the live surface: -pages …`; `-json` has
`candidate_runs` and `candidates` per group, and `-v` a line.

## -failures

**`-failures`** prints, in place of the report, the evidence behind each failed requirement and check, for an agent
or a person to read before opening the raw files (`report_failures.go` collects it, `report_failures_text.go`
prints it). The text holds what `-json` holds, by assertion. Per case with a failure, one block:

- a two-line header, `<case> — Failures`, then `6 runs read · 2 runs failed requirements · 3 runs failed checks`
  (and the runs not counted), the dates, the suite's revision and sax's;
- the case's table (the checklist's columns, one per harness) with only the requirements and checks that failed
  (or that the judge couldn't decide) in some run, under `Failed requirements (decide pass/fail)` and `Failed
  checks (advisory)`, beside `Passed`;
- each failing assertion, requirements first, then the most failed: `Req failed: <name> · 2 of 3 runs` (`Check
  failed:` for a check; `undecided`, or `failed or undecided`, when the judge couldn't decide some of them), and
  `5 of 9 failing runs shown` when not every failing run is. Then each sample run: its folder, harness, model and
  wording, then
  - for a judged one, the judge's reason and evidence, or `undecided` when it gave no verdict; a code assertion's
    reason (`why:`) when it has one;
  - what the verdict points at (`matched`, resolved from `record.json`: a request, a command, an edit, a fetch, a
    search, a tool call, a reply, a file, a grading command's own request);
  - for an assertion on a grading command (`grading "g" passed`, `grading "g" reported the check "X" ok`), what
    `record.json`'s `graded` holds for it: its exit code, the check's detail (or that it wasn't reported), its failed
    checks (three at most), why its checks file couldn't be read, its stderr (else stdout) when it exited non-zero,
    or that it didn't run;
  - for a `require` that matched nothing, the run's last failed requests (blocked, 400 and up, or no response; not a
    redirect, a 304 or a WebSocket's 101, nor the harness's or the simulated person's) and commands (non-zero exit),
    three of each: `req 11: POST api.example.com/quotes -> 400`, its `sent:` and `got:` bodies as compact JSON (cut as
    below), hard-wrapped at 100 columns, a command's output under it;
  - the reply of the turn the evidence is in (the first matched event's, else the last), head and tail;
  - `Files:`, the run's `record.json`, `verdict.json` and the turn's raw transcript (`turns/<n>-<name>.jsonl`), in
    its folder.

  A run that failed several assertions is a sample under each;
- `Failed runs (no failed requirement)`: runs that failed (their state is fail) without a deciding assertion failing:
  the request cap, a key rule, the exercise, with why;
- `Not counted`: incomplete runs, runs that couldn't be judged, and runs not graded, void or with no verdict (out of the
  pass rate, so their assertions aren't listed as failures: a keyless run's requirements fail by design), with why;
- `Cost:` as the report's, and `Sample:` with where the rest is (`rules: -v · raw JSON: -json`).

`-v` adds each failed row's kind, source and description to the table, and the models' full IDs. `NO_COLOR` or
`TERM=dumb` marks them `ok` and `!!`. Narration isn't printed: the reply holds what it says.

`-json` prints each failing assertion (deciding ones first, then the most failed) with up to 5 sample runs: each
sample has its `dir` and `turn`, what it `matched`, the last failures `instead` of a require that matched nothing,
its `grading`, a judged one's `reason` and `evidence`; the top-level `run_context[dir]` holds the run's `harness`,
`model`, `wording`, `record`, `verdict` and `turns[turn]` (`narration`, `reply`, `turn_file`), for the runs and turns
the samples name; `failing_runs` counts the runs whose state is fail, `run_failures` lists those no deciding assertion
failed in, and `not_counted` lists the runs apart.

Every text taken from the record is redacted of key-shaped strings, Basic credentials, URI passwords and matches of
the suite's `SecretFormats` (the record is already redacted of the run's own values). A value sax was never given, of no
known shape (a password a vendor issued, a session value), isn't recognized: review the output before you paste it
anywhere. Each body, output and reply is cut to its head and tail past 400 bytes. The output, text or `-json`, is at
most 32 KiB: past it, sample runs are left out (one per assertion kept as long as possible), then the runs not
counted, then the last failures, as few as fit, and the output says it was truncated; the tables and counts stay
exact. An event's index is into its kind's list in `record.json` (`requests`, `commands`…).

## -compare <base> <candidate>

This is the old form's compare. `sax report --compare <older> <newer>` on two folders of runs of cases, checks or
pick studies prints the [output contract](../check/output.md#commands-that-print-it) instead (find's checks and
facts, pick and use, with no config); with another of report's flags, or on a fix's folder, it prints this.

**`-compare`** reads two run folders and prints, per group and harness both hold, what changed
(`report_compare.go`): Passed and each assertion, its passes in the base and the candidate folder (`2/3 → 3/3`),
and its direction: `up` or `down` only when the rates differ at 5% by Fisher's exact test after Holm's adjustment
for every row compared (each row with runs in both folders, across every group and harness: the note under the rows
says how many), `no change` for equal rates, else `no clear change` (the runs can't tell the difference from noise;
with many rows, a row whose own interval leaves out 0 can be chance). The text prints no points or intervals;
`-json` has them. (The output contract's compare, above, still reads each of its rows on its own interval.) An assertion only one folder's runs made reads `3/3 → – (base only)` (or
`(candidate only)`), always printed, one neither folder decided `no runs → no runs`; unchanged assertions are
counted. A model whose short name another model in the block shares is shown by its ID. Groups in one folder only
are listed. `-json` prints the rows (`changes`, as `fix.json`'s, each assertion's with its `id`, its difference and
its own 95% interval, before the adjustment; `p_adjusted`, its Holm-adjusted p-value, on a row compared; `settled`
when that is at most 0.05; the direction is `same` where the text says `no change`), `rows_compared` and `only_in_one`, a list of `{"group",
"harness", "in"}` (`in` is `base` or `candidate`). The runs are independent: for a change's effect measured on
paired runs with a stopping rule, use `fix`.

## -runs <file>

**`-runs <file>`** (or `-runs -`, to stdout in place of the report) writes each case run as one line of JSON (JSON
Lines, 0600, replacing a file already at the path, or a symlink to one, never writing into it; a path that
isn't a file, such as `/dev/stdout`, is refused: use `-runs -`), in the order the report reads them, for jq, pandas (`json_normalize`) or a spreadsheet: `case`,
`harness`, `model`, `wording`, `dir`, `started`, `suite_commit`, `suite_dirty`, `case_hash`, `passed` (its state is
pass), `complete` (observed whole: neither incomplete nor an error), `state` and `state_why` (pass, fail, not_graded,
void or no_verdict, and why), `rated` (counted in pass rates: complete, and pass or fail; a keyless run is complete but
not rated), `ready` (a keyless attempt's readiness up to auth, in words), `incomplete`, `stopped`, `error`, `cost_usd`, `agent_usd`, `judge_usd`, `unpriced`, `judge_unpriced`; `assertions`,
keyed by the row's name, never cut (unique in the run), each `{"id", "kind", "role", "outcome"}` (`pass`, `fail`, `undecided` or
`not_applied`; `id` is the same in every run: the kind, group and description hashed, as in verdict.json); and `metrics`, keyed by name
(`group: name` when two share it; one recorded twice is numbered, `calls (2)`), each the run's raw value. The checklist's averages come from these values.

## -v

**`-v`** prints the checklist in detail: the same blocks and columns (each harness's model by its ID), and

- every assertion with its kind and source after its name (`[require · code]`, `[never · judged]`) and its full
  description wrapped under the row (a never assertion's as `never: …`); a row whose name and tag don't fit the label
  column takes a line of its own, its cells on the next; assertions that applied to no run get a row of `–`;
- the wordings' rows whenever a column ran several;
- metrics under `Metrics (mean, med, min–max; or k/n)`: numbers as `0.67 (med 1, 0–1)`, bools and categories as in
  the checklist, with the runs that had no value and the runs that recorded the metric twice (the first value
  counts; the run's notes say so too) under the row;
- `Cost & tokens`: each harness's spend (`$0.25 ($0.12 + $0.13)`, agent and judge), per run (mean, median, range),
  the harness's tokens (each turn's `rec.Turn.Usage`, every harness's; for a record without it, Codex's, agy's and
  chat's notes) and a row per judge model with its calls and tokens (`judgments.json`); with three harnesses or more
  a cell's second part goes on a line of its own;
- the footer's `Sample:` with skipped and stopped whenever a run folder has a `selection.json`, and `Run dir:` last.

No percentages or intervals in `-v` either; pick studies keep their detail (shares with their intervals from 5
classified answers). A run folder's `selection.json` is printed under the report when something was skipped,
errored or stopped, or it has warnings. `-json` prints the same as JSON (`report`, `groupReport`, `pickCell`),
whatever the text: the aggregate, each assertion with its `id`, `name` and `branch`, rates with their intervals, and
per group `cost` (`cost_usd`, `agent_usd`, `judge_usd`, `per_run`, `tokens` in record.json's names and
`judge_usage`: the judges' `calls`, `input`, `cached`, `cache_write`, `output`); `-runs` has each run.

The JSON `report` prints (`-json`, `-failures -json`, `-compare -json`) carries `schema_version`
(`measure.OutputVersion`, now 3: `-compare -json`'s `settled` is Holm-adjusted since 3), apart from the run folder's files' (`results.SchemaVersion`, [results](results.md)):
it goes up when a field changes meaning. Every dollar sax writes is rounded to the micro-dollar (6 decimals).

Pick runs print as one checklist per study ([pick studies](../author/pick-studies.md), "The pick report"): the
header `pick/<id> — <segment>` and its classified answers, runs per cell, dates and sax revision; a column per
harness and mode under the harness and its model (`plain*`: plain with the harness's own web search on, apart
from the `search` mode); the product's picks over all prompts and per prompt; then per prompt the answers
classified, the picks, the products recommended (the picks and a stack's other parts), the products only compared
(one line with their totals; rows in `-v`), the products named (the product, its siblings and the listed peers named often get rows, the rest fold onto `Also named` and
`Outside peers` lines; an unlisted vendor's names count as one), `Evidence for <product>` (the runs whose web search
results showed it and that opened its site, `k/n`, and each column's most fetched or linked sites) and `Checks (advisory)` (with the hedged picks and those with
conditions, of the picks with a firmness); then `Cost:` and `Sample:`. Cells are `k/n` of the classified
answers, `–` for 0/0. `-v` gives every product named a row (an unlisted vendor's names under it), adds each column's top 5 sites and up to
two quotes from answers that name the product and don't pick it, with their runs, and adds the cost and tokens per column (with the follow-up turns' part of
the agents' spend, when a study asks one). `pick` prints
the checklist at its end, and `run` with a selection or repeats the case checklist (both in ASCII with `NO_COLOR` or
`TERM=dumb`).

## `manifest` (`manifest.go`)

`saxtest.Manifest(w, s, cases, saxtest.ManifestOptions{SuiteDir, ReferenceRun, JSON, CasesOnly, Verbose, ASCII, Diff})` renders
the suite for a person to approve. By default it prints a summary (`internal/manifest/text.go`, about 100 columns):

- **The header:** `manifest — <suite>`, then its cases and pick studies, `suite rev <commit>[-dirty]` (the suite
  directory's git commit), `lock <harness> <version>, …` (what `sax.lock` pins) or `unpinned`, `accepted <rev>`
  (the revision `sax.manifest.json` was written at) or `not accepted`, and `sax <rev>` (the sax that printed it).
- **Scope & safeguards:** credentials (name, flow, `→` its scope `only` (the one the run uses: as declared, else
  for a credential only remote MCP servers name, each server's host, or for an MCP OAuth token its server's URL),
  when Drive doesn't give it at the start; then what the agent sees: placeholders, real tokens or the real secret), Blocked (each guard in a line:
  its name, method and patterns, `except` its exceptions, written as paths when on the blocked host, and its
  conditions), Caps per run (turns, agent spend, time, vendor spend per run and per run folder, or `no vendor
  spend`), Vendor prices, Host code (Reset, Cleanup), MCP servers, Services, Also (inboxes, person, browser),
  Verified (a Reference, an accepted run, or unverified) and `Live creds` (`none`, or `LIVE` with the
  credentials). A line every case shares is printed once; the others name their cases, and values that differ
  (caps, verified) are listed per case.
- **Cases:** a table, one row per case: its wordings, how many requirements and checks (`(AI)` when all are
  judged, `(k AI)` when some are) and how many assertions hold custom code. With 2 or more cases, `Shared by all
  N cases` (`both` for 2) lists once the requirements and checks every case has (the same name, kind, text,
  role, `t.Run` groups, Branch conditions, source and custom code) and the metrics every case has.
- **Each case:** `<id> — <summary>`, SKIPPED, the starting Workspace, the Wordings in full, its own checks by
  name under the report's `Requirements` (deciding) and `Checks` (advising) headings with `☐` and `(+ N
  shared)`, `t.Run` groups and Branch conditions as sub-headings, `(AI)` after a judged one and `(custom code)`
  after one the manifest can't word (names as the report gives them: `measure.RowNames`), its own Metrics on
  one line (`(+ N shared)`), Follow-up turns, Grading commands and `Review by hand` (custom checks, what grading
  scripts check beyond their checks, Reset and Cleanup).
- **Follow-up turns** are read from the suite's source (`internal/srcscan/followups.go`): a branch in Drive or the suite code
  it calls that sends a turn (`Say`, `Hint`, `Ask`, `Handover`) is a follow-up. A plain `if <f>(…) { s.Hint("…") }`
  (no init or else, turns with constant text) whose condition calls a suite function documented `<f> holds
  when …` (or `is true when`, `returns true when`, `reports whether`), or its negation (`unless …`), prints as
  `Follow-up turn  if <the doc's words> → hint: "<text>"`; any other is counted: `Drive has N follow-up
  branches (manifest -v)`. Branches that send no turn (a helper's loops) aren't follow-ups.
- **Pick studies:** a table, one row per study: prompts, modes, runs per cell and cap. With 2 or more studies,
  the peers (`*` for no public API) and current names every study has print once (`Base peers`, `Current`);
  then each study's segment, its other peers (`Extra peers (+N)`) and current names, and its prompts.
- **The footer:** `Budget:` (the cases' agent spend caps per run, the pick studies' caps and their total, the
  suite's budget) and `More:` (where the rest is).

`NO_COLOR` or `TERM=dumb` prints `[ ]`, `|`, `->`, `-` and `...` for `☐`, `·`, `→`, `—` and `…`, as
report's checklist does. `-v` prints the full text below; each wording after the first is followed by `differs
from <first>:` and its word-level diff (`"GROUND" → "the cheapest ground shipping"`, `adds "…"`, `drops "…"`; at
most 4 differences of 8 words a side, then `and N more`; `reworded (they share K of N words)` for texts that
share under half their words, or under 70% with more differences than it shows). `-json` prints the same
structure as `-v`, with structured fields beside the text ones (`suite_rev`, `accepted_rev`; per case
`credential_specs`, `guard_specs`, `limit_spec`, `verified_by`, `follow_ups`, `drive_branches`,
`unread_branches`, `source_read`; per study `min_runs`, `max_runs`, `max_usd`). The case's hash leaves the
structured fields out, so acceptances made before them stay current.

**`-diff <accepted|file|rev>`** prints what changed since an accepted version (`internal/manifest/diff.go`): `accepted` is
the suite's `sax.manifest.json`, a file is a `manifest -json` output, anything else a git revision whose
`sax.manifest.json` is read (`git show <rev>:./sax.manifest.json`; a value starting with `-` is refused). Flagged
first, marked `!`: a credential's scope widened, a new credential (or one in a new case, with a client-credentials
flow's token URL and the reference each part is read from), a client-credentials token URL changed, new or not
recorded in the accepted version, a part read from another secret reference (or one the accepted version doesn't
record), a
credential turned Live or given real tokens or the real secret, a new MCP server, a browser given to the agent, and a guard
removed, blocking fewer patterns or tools, letting an exception through, narrowed from any method to one, or
blocking only under a new condition; a guard added while another was removed is flagged too, to compare (a
rename).
Then, marked `+`, `-` or `~`: cases added, removed or renamed (a new ID with the summary or the wordings of a
removed one), wordings and prompts (renamed, or reworded with the word diff), checks (matched by what they check:
renamed, moved between Requirements and Checks, or under the same name checking something else; else added or
removed by name), metrics, caps and vendor prices, narrowed scopes, guards added, Drive's turns and follow-ups,
grading commands, the world's other parts, verification, and pick studies' peers, prompts, modes, current names,
runs and caps. `-diff -json` prints `{"flagged": [{"mark", "text"}], "changed": […]}`.

The full text (`-v`) is from three sources, each named:

- **The case's fields:** summary, labels, tags, pages, the world (sandbox, Repo or RepoGit, skills, env names, never
  values, setup files, Prepare, services, credentials, guards, MCP, inboxes, person, browser, Reset and Cleanup by
  where their code is), exclusive resources, limits, wordings, and
  how the case is verified (Reference, an accepted run, or unverified). A credential says its flow, the variables
  read and shown, its scope, whether the agent gets the real secret (Signing, PassTokens) and whether Drive gave it.
- **Check's assertions:** Check (and baselines) run on the empty record validation uses (`newFake(c.World.Repo)`),
  each assertion with its kind, source (code, judged), role (decides, advises), `t.Run` group and Branch/Switch
  conditions (every arm's body is reached on every record), custom ones marked "custom: review the code"; metric
  names.
- **Drive's turns:** from `-reference-run` (a run folder, or a `validate -live` folder holding `<case>/record.json`),
  with replies and the checks Grade reported; otherwise Drive run dry (a `dryHandle` in sax's manifest: no sandbox, every reply empty,
  `Wait` returns at once, Reset not run so State is empty, `{{runid}}` renders as `RUNID`; a Drive that sends more than
  1,000 turns and asks beyond its turn limit is stopped and the dry run is incomplete) and Grade run dry
  (`Grader.Run` records the name and command and runs nothing).

Then "what this can't show": custom assertions (with where they're asserted), each grading command (what it
checks beyond the checks it reports; its source: the file under `Grading` a `/grading/...` argument names, else
inline in Grade with Grade's position), Drive's branches (positions of `if`/`switch`/`for`/`select` in Drive and
the suite code it calls, from the analyzer's source; or a note that the source wasn't read), and Reset and
Cleanup. Pick studies follow (left out with `-case` or a selection): segment, peers, prompts, modes, current,
runs and caps. Positions are relative to `-suite-dir`. `-json` prints the same structure.
