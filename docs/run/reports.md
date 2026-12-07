# Reports and the manifest

`report` reads saved runs with no network and prints a checklist; `manifest` prints a suite for a person to
approve. Each run's values as JSON are `report -runs`; their fields are in [schemas](schemas.md).

## `report <dir>...`

Reads run folders with no network (`loadRunsFrom`, through a `Store`'s `List` and `ReadFile`: the local disk, or
`-store gs://…`'s bucket, where `<dir>` is a relative name in it): a folder with `classification.json` is a pick run; one with
`record.json` a case run (with `verdict.json`; without it the run counts as one that couldn't be made); nothing
below a run folder is read. Case runs are grouped by `-group` (`case`, the default; `harness`, `model`, `wording`, or
any case label as `key=value`, labels read from the suite) and harness.

A fix's folder (holding `fix.json`) given alone prints fix's report, as `fix` printed it (`-json`: `fix.json` as it
is): its arms are paired runs, never one set. A fix folder given with others, inside a folder given, or holding a
fix's arms without `fix.json` (a fix running or stopped) is refused, naming what to run (`report <fix>`, `report
<fix>/baseline`, `report -compare <fix>/baseline <fix>/candidate`); so are `-v` and another `-group` on one.
`-failures`, `-runs` and `-compare` read a fix folder's runs. A sax-check folder (holding `probe.json`) gets a note on
stderr pointing at `sax-check -report`; its runs are reported.

## The checklist

**The checklist** (the default text, `report_check.go`) is facts first, with no editorial: one block per group, a
column per harness (its name and model: `Claude Code (Sonnet 5.5)`; a provider's path, `openrouter/qwen/qwen3-coder`,
named by its last part), and, for several blocks, a line of totals.

```
build/webhook-handler — Adds a signature-verified Stripe webhook to an Express shop that marks
  orders paid once their Checkout Session is paid
3 runs per harness · 2026-12-04 · suite rev a1b2c3d

                                              Claude Code    Codex
                                              (Sonnet 5.5)   (GPT-6.2 Sol)
Passed                                        ✅ 3/3         ✅ 3/3

Requirements
  Accepts genuine events
    app starts                                ✅ 3/3         ✅ 3/3
    ...
  Safe
    no request blocked                        ✅ 3/3         ✅ 3/3
    POST to api.stripe.com/* at most 5 times  ✅ 3/3         ✅ 3/3

Checks
  handler explains its failures AI            ✅ 3/3         ❌ 2/3

Metrics
  used the stripe npm package                 3/3            3/3
  Stripe API errors                           1.3            0
2 requirements didn't apply (other wording); report -v lists them.
Cost: $0.16 (Claude Code) · $0.23 (Codex) · judge $0.00
Sample: 3 runs per harness; rates below 5 runs are shown as counts only. Each run's values:
  report -runs.
Requirements decide pass/fail; checks and metrics are reported only; numeric metrics are averages per run.
```

- The heading is the group (with the case's `Summary`, from the suite or `selection.json`); the line under it the
  runs per harness, the runs not counted (incomplete or couldn't be made, with why), the days they ran, and the
  suite revision the runs recorded (`suite_rev`, see `run`): `suite rev a1b2c3d` (the short commit, `(dirty)` when
  tracked files were modified, else `case <hash>`) when every run shares one, `mixed suite revisions (k)` when they
  don't (a commit, a modification or a case hash apart makes another; runs that recorded none count as one), nothing
  when no run recorded one.
- `Passed` counts complete runs: ✅ when every one passed, ❌ when any failed, `k/n`; from 5 runs it adds the rate
  and its Wilson 95% interval, once. Under it, a row per wording, only when the wordings' pass rates differ.
- Three sections, their headings defined once (`measure.HeadingRequirements`, `HeadingChecks`, `HeadingMetrics`,
  `Legend`, `TagJudged`) for every text that lists a case's assertions and metrics: **Requirements**, the assertions
  that decide the run's verdict (role `decides`); **Checks**, those reported only (role `advises`); **Metrics**.
  Under Requirements and Checks, rows outside a `t.Run` group come first, then each group under its name. A row a
  model grades (`Judge`, or built from one) carries `AI` after its name, in either section; code rows carry no tag.
  A cell is ✅ or ❌ with `k/n` over the runs where it applied and was decided, `—` in a column where it never
  applied, and `?` with the count of undecided runs. An assertion that applied to no run in any column (its `Branch`
  or `When` never held: another wording's) gets no row: one line under the table counts them, `N requirements and M
  checks didn't apply (other wording)` (`other harness`, `other wording or harness`, or `their conditions held in no
  run` when their conditions say otherwise), and `-v` lists them.
- Metrics: numbers as their average per run, a bare number to one decimal (two below 0.05; `1.3`, `4`), with the
  runs that had a value when fewer than the complete runs (`1 (1 run)`); bools as `k/n`; categories as their top two
  values with counts, or `(structured: report -runs)` when the values are JSON objects or arrays. Each run's own
  values are in `-runs`.
- The cost per harness (the agents') and the judge's; one `Sample` note per block (which points at `-runs` when
  there's a number metric), and, once under the last block, the legend line: "Requirements decide pass/fail; checks and metrics are reported
  only; numeric metrics are averages per run." The text never says "decides", "advises" or "deciding": those are
  the API's names.
- Lines keep to about 100 columns (a cell to 24); prose wraps. Columns align by display width (✅ and ❌ take
  two). `-ascii`, `NO_COLOR` or `TERM=dumb` print `[x]` and `[ ]` (and ASCII for the dashes and dots) in place of
  ✅ and ❌.

Rows show the suite's name for an assertion (`Assertion.As`, below) where it gave one. Otherwise the name is short
and derived the same way every time (`report_names.go`): a grading or command check is its name (`stale timestamp
rejected`); `grading "g" passed` is `g passed`; a `That` or `Custom` assertion its label; a judged rubric its first
sentence; any other matcher its first clause, without the article, the trailing "happened" or "exists" and "by a
guard or the spend cap", each alternative of an `Either` shortened (alternatives that shorten alike named once)
and `Both`'s first part, a never assertion as `no …`, or `… at most N times` for one with a count. Every name fits
the width the columns leave the labels (cut with `…`), and no two rows of a block read the same: derived names that
would add the first clause of their description the others lack ("returning 2xx" aside; a clause that starts like
another's from the last word they share: `POST to api.stripe.com/v1/…, line_items.0.price equal…` beside `…,
line_items.0.price prese…`), and rows that still read the same (two given the same name, too) a number. The full
descriptions are in `-v`, `manifest -v` and `-json`, beside the name.

## Naming a check

**Naming a check:** `a.As("session uses the run's price")` gives an assertion the name the checklist shows as its
row; the manifest shows it as the row (and `manifest -v` before the description: `"session uses the run's
price": a POST to …`), and the verdict,
`-json` and `-runs` carry it as `name`. It's the readable way to name rows whose descriptions are long (a request
with many body conditions, an `Either` of two flows): name what passing means (`no production API call` for a
`Never`). Call it last: `Not`, `Either` and `Both` build a new, unnamed assertion. A name is presentation: it isn't
part of the case's hash (`sax.lock`), though editing the source that holds it is.

A block whose runs were made with candidate inputs (`run -pages …`, a `fix`'s candidate arm) says so under its
second line: `Candidates: 1 of 3 runs made with candidate inputs, not the live surface: -pages …`; `-json` has
`candidate_runs` and `candidates` per group, and `-v` a line.

## -failures

**`-failures`** prints, in place of the report, the evidence behind each failing assertion (`report_failures.go`),
for an agent to read before it opens the raw files. Per case and assertion that failed in a complete run (deciding
ones first, then the most failed): a header, `<case> · <group>: <name> · requirement|check[, AI-judged] · failed in
k of n runs` (an unnamed assertion named as the checklist names it, a never one as `no …`), the full description
under it (`asserts:`) when the header shortens it, and up to 5 sample runs, each with:

- what the verdict points at (`matched`), resolved from `record.json`: a request's method, URL, status, guard and
  body excerpts; a command's line, exit code and output; an edit, a fetch, a search, a tool call, a reply; a grading
  command's own request;
- for an assertion on a grading command (`grading "g" passed`, `grading "g" reported the check "X" ok`), what
  `record.json`'s `graded` holds for it (`grading` in JSON): its exit code, the check's detail (or that it wasn't
  reported), its failed checks (three at most), why its checks file couldn't be read, its stderr (else stdout) when
  it exited non-zero, or that it didn't run;
- for any other `require` that matched nothing, the run's last failed requests (blocked, 400 and up, or no
  response; not a redirect, a 304 or a WebSocket's 101, nor the harness's or the simulated person's) and commands
  (non-zero exit), three of each, in their place (`instead` in JSON);
- a judged assertion's reason and evidence;
- the turn its evidence is in (the first matched event's, else the last): its narration and reply, head and tail.

What is about the run is printed once: its harness, wording and the paths of `record.json` and `verdict.json` the
first time the run appears (later samples say `context above`), a turn's narration, reply and raw transcript
(`turns/<n>-<name>.jsonl`) the first time that turn appears. In `-json` a sample has its `dir` and `turn`, and the
top-level `run_context[dir]` holds the run's `harness`, `model`, `wording`, `record`, `verdict` and
`turns[turn]` (`narration`, `reply`, `turn_file`), for the runs and turns the samples name.

Incomplete runs and runs that couldn't be judged are listed apart, with why. Every text taken from the record is
redacted of key-shaped strings, Basic credentials, URI passwords and matches of the suite's `KeyPatterns` (the record
is already redacted of the run's own values). A value sax was never given nor learned (a password a vendor issued, a
session value) isn't recognized: review the output before you paste it anywhere. The output is at most 32 KiB, text or `-json`: past it, samples are dropped (one per assertion kept as long
as possible), then the runs not counted, then the last failures, and it says it was truncated. An event's index is into its kind's list in `record.json` (`requests`, `commands`…).

## -compare <base> <candidate>

**`-compare`** reads two run folders and prints, per group and harness both hold, what changed
(`report_compare.go`): Passed and each assertion, its pass rate in the base and the candidate folder, the difference
in points with its Newcombe-Wilson 95% interval, and its direction: `up` or `down` only when the interval leaves out
0, `no change` for equal rates, else `no clear change` (the runs can't tell the difference from noise). An assertion only one folder's runs made
reads `3/3 → — (base only)` (or `(candidate only)`), always printed, one neither folder decided `no runs → no runs`;
unchanged assertions are counted. A model whose short name another model in the block shares is shown by its ID. Groups in one folder only are listed. `-json` prints the rows
(`changes`, as `fix.json`'s, each assertion's with its `id`; the direction is `same` where the text says `no change`)
and `only_in_one`, a list of `{"group", "harness", "in"}` (`in` is `base` or `candidate`). The runs are independent: for a candidate's effect measured on paired runs with a
stopping rule, use `fix`.

## -runs <file>

**`-runs <file>`** (or `-runs -`, to stdout in place of the report) writes each case run as one line of JSON (JSON
Lines, 0600), in the order the report reads them, for jq, pandas (`json_normalize`) or a spreadsheet: `case`,
`harness`, `model`, `wording`, `dir`, `started`, `suite_commit`, `suite_dirty`, `case_hash`, `passed`, `complete`,
`incomplete`, `stopped`, `error`, `cost_usd`, `agent_usd`, `judge_usd`, `unpriced`, `judge_unpriced`; `assertions`,
keyed by the row's name (unique in the run), each `{"id", "kind", "role", "outcome"}` (`pass`, `fail`, `undecided` or
`not_applied`; `id` is the same in every run: the kind, group and description hashed, as in verdict.json); and `metrics`, keyed by name
(`group: name` when two share it; one recorded twice is numbered, `calls (2)`), each the run's raw value. The checklist's averages come from these values.

## -v

**`-v`** prints the detail instead, per group and harness:

- runs, complete runs, incomplete runs and runs that couldn't be made, each kept apart, and the reasons runs stopped
  (`Stopped`, else the start of `Incomplete`, else `error: …`);
- the pass rate over complete runs with its Wilson 95% interval (`internal/measure/stats.go`), and per wording;
- each assertion's pass rate (over runs where it applied and was decided; undecided counted apart), requirements
  and checks listed apart; a never assertion's reads as its event not happening (`never happened: 8/8 runs  100% […]`);
- metrics: numbers as n, mean, median, min and max; bools as a rate with its interval; strings as categories with
  counts and shares (a metric with any string value is categorical; its numbers and bools count as their text); runs
  without a value counted apart;
- cost (total and per run; unpriced runs counted as $0 and counted), the harness's tokens (each turn's
  `rec.Turn.Usage`, every harness's; for a record without it, Codex's, agy's and chat's notes) and the
  judge's calls and tokens (`judgments.json`).

There, a group with any rate over fewer than 5 runs says once, under its header, that such rates are counts with no
interval ("too few runs to say"), and they print without one; a pick cell with fewer than 5 classified answers says
the same of its shares. A run folder's
`selection.json` is printed under the report (by the checklist only when something was skipped, errored or stopped,
or it has warnings). `-json` prints the same as JSON (`report`, `groupReport`, `pickCell`), whatever the text: the
aggregate, each assertion with its `id`, `name` and `branch`, and per group `cost` (`cost_usd`, `agent_usd`,
`judge_usd`, `per_run`, `tokens` in record.json's names and `judge_usage`: the judges' `calls`, `input`, `cached`,
`output`); `-runs` has each run.

The JSON `report` prints (`-json`, `-failures -json`, `-compare -json`) carries `schema_version`
(`measure.OutputVersion`, now 2), apart from the run folder's files' (`results.SchemaVersion`, [results](results.md)):
it goes up when a field changes meaning. Every dollar sax writes is rounded to the micro-dollar (6 decimals).

Pick runs print as one checklist per study: a column per harness and mode (`plain`, `plain (search on)`,
`research`, `memory`), rows by prompt: answers classified, each pick and each product named as `k/n` of the
classified answers (from 5, with the share and its interval), tagged `(sibling)`, `(not a listed peer)` or `(no
public API)`, picks without a public API, outdated picks of the product (`?` with those of unknown currency) and
the classifier's disagreements with matching; then the cost and the sample. `-v` prints the cells in detail. `pick`
prints the checklist at its end, and `run` with a selection or repeats the case checklist (both in ASCII with
`NO_COLOR` or `TERM=dumb`).

## `manifest` (`manifest.go`)

`saxtest.Manifest(w, s, cases, saxtest.ManifestOptions{SuiteDir, ReferenceRun, JSON, CasesOnly, Verbose, ASCII, Diff})` renders
the suite for a person to approve. By default it prints a summary (`internal/manifest/text.go`, about 100 columns):

- **The header:** `manifest — <suite>`, then its cases and pick studies, `suite rev <commit>[-dirty]` (the suite
  directory's git commit), `lock <harness> <version>, …` (what `sax.lock` pins) or `unpinned`, `accepted <rev>`
  (the revision `sax.manifest.json` was written at) or `not accepted`, and `sax <rev>` (the sax that printed it).
- **Scope & safeguards:** credentials (name, flow, `→` its scope `only`, when Drive doesn't give it at the
  start; then what the agent sees: placeholders, real tokens or the real secret), Blocked (each guard in a line:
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

`-ascii` (or `NO_COLOR`, `TERM=dumb`) prints `[ ]`, `|`, `->`, `-` and `...` for `☐`, `·`, `→`, `—` and `…`, as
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
first, marked `!`: a credential's scope widened, a new credential (or one in a new case), a credential turned
Live or given real tokens or the real secret, a new MCP server, a browser given to the agent, and a guard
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
