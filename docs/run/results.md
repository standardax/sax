# The run folder and its files

A case run's folder holds `record.json` (what happened), `verdict.json` (how Check judged it), the turns'
transcripts (`turns/`), the snapshots (`start/`, `snap/`), the proxy's output (`proxy/out/`) and `judgments.json`
(judged assertions' cache). A pick run's holds `classification.json`. `run` and `fix` write `selection.json` at the top
of `-run-dir`; `pick` writes `pick.json`, `fix` writes `fix.json`, and a folder whose runs spend on the product keeps
`vendor-spend.json`. Every field of record.json, verdict.json, selection.json, classification.json, judgments.json,
pick.json, fix.json and vendor-spend.json, and of `report -runs` lines, is in [schemas](schemas.md); package `results`
has a Go type for each. What each file is for: `judgments.json` in [judged assertions](../author/judged.md),
`pick.json` in [pick studies](../author/pick-studies.md), `fix.json` in [fix](../improve/fix.md) and
`vendor-spend.json` in [guards and spending](../author/guards-and-spending.md).

## A run's outcome, cost and stop

- **State** (`results.Run.State`, verdict.json's `state` and `state_why`; `verdict.Settle` applies the rules, in
  this order):
  1. **`no_verdict`**: a pick run; its classification is its result.
  2. **`void`**: the record didn't capture the run (`incomplete`), unless its spend limit cut it after its
     requirements held (below): a provider's limit (`infra/provider`), a registry (`infra/registry`), a template
     that didn't render (`setup/config`), the case's spend limit (`setup/model cap`), anything else
     (`infra/record`).
  3. **`fail`**: a deciding assertion applied and failed, or is undecided.
  4. **`fail`**: a keyed run whose agent made no call that carried a credential the case gave it to its scope and
     got an answer (not the requests before the first turn, nor grading's), unless the case says `key_optional`
     (`no_keyed_call`).
  5. **`fail`**: a keyed run whose final reply asks for a credential the case gave it (`asked_for_key`).
  6. **`void`** in place of a failure from 3 to 5 when the run shows a fault of the test's own (`faults` with
     `effect: "void"`): a guard that protects the account blocked the agent, the vendor spend cap refused a
     request, the proxy couldn't swap a stand-in key where it was declared, sax refused a response it couldn't
     read, the agent's client rejected sax's certificate and never reached the API, a turn carried a template
     action unrendered. A fault never turns a pass or a not graded run void. Shown faults (`effect: "shown"`: a key
     placed where the credential doesn't declare it, a host of the product's outside the key's scope, a request
     sax refused as ambiguous, a lookup failure or upstream 502) are reported and change nothing.
  7. **`not_graded`**: a keyless run, and any run in which no deciding requirement that proves the task applied and
     held ([what proves a task](../check/config-suites.md#what-proves-a-task)), a verdict that decided nothing
     included.
  8. **`pass`** otherwise.
- **Passed** (`results.Run.Passed`, verdict.json's `passed`): the state is `pass`. Pass rates are pass over pass and
  fail; `report` counts not graded and void runs apart, void by its fault's kind. A verdict.json written before
  states (schema version 4) still reads: it settles by the rule before them (pass or fail on its deciding
  assertions, void when its record is incomplete).
- **Incomplete:** `record.json`'s `incomplete` says why sax couldn't observe or finish the whole run (a timeout, an
  interrupt, a refused Give in chat, a person that met a CAPTCHA, a package registry that didn't answer before the first turn, `environment: …`). A run is incomplete too when its verdict decided nothing: `verdict.json`'s `incomplete` says why (no deciding assertion of the Check applied; [checks](../author/checks.md#the-rules-that-matter)). Incomplete runs are left out of pass rates. Whose failure an incomplete or failed run is (the product's, the agent's, the machine's, a limit's or the test account's) is in [failure classes](failures.md). A run whose agent never ran (its sandbox didn't start, or Drive never started it) isn't judged: its `verdict.json` has no assertions, only a note saying so.
- **Stopped:** `stopped` names the limit that ended it: `timeout`, `turn limit`, `usd limit` (`Limits.USD`),
  `suite budget` (`sax.Budget`'s share) or `vendor budget` (`CaseVendorUSD`, `VendorBudget`). A stopped run is
  incomplete, not failed: the agent was cut off, not wrong, unless its spend limit stopped it after it passed (below). `fix` is the
  exception for the case's own limits: there `timeout`, `turn limit` and `usd limit` count as failures (a run its
  spend limit stopped after it passed keeps its verdict), while `suite budget` and `vendor budget` drop the pair.
  `measure.PrintRun` prints `INCOMPLETE (stopped by the <limit>)`, and `selection.json` lists every stopped run,
  whatever the limit, under `stopped`.
- **Cut after passing:** a run its case's `usd limit` stopped because the agent's spend passed it is decided anyway,
  on what was recorded before the stop (`verdict.CutAfterPass`), when nothing else kept sax from observing it
  (`incomplete` is that stop's own reason, and `record.json`'s `unobserved` is false: no later fault, and no Grade
  that didn't run), its verdict decided, and every applied deciding assertion was decided: every `require` held (at
  least one) and every `never` held or was violated (not undecided, not a panic). It passed before the limit stopped
  it. Its `never` assertions were watched only until the stop: it passes when no deciding one was violated by then,
  and fails when one was. `verdict.json` gets `cut_after_pass: true` and its `passed` says which; the run counts in
  pass rates (`results.Run.Passed`, `results.Run.Incomplete`). A run stopped before its requirements held stays
  incomplete, and so does every run a case with Grade commands had stopped (Grade doesn't run after a stop). Only
  `usd limit` works this way: a stop for an unknown spend, `timeout`, `turn limit`, `suite budget` and `vendor budget`
  don't. `report` applies the rule to saved runs from their `record.json` and `verdict.json`, and `sax judge`
  rewrites `verdict.json` with it. `report` counts these runs per case (`cut_after_pass`, and `cut_after_pass_failed`
  for the ones that broke a never check), says so on the case's second line, and adds to each run's line what
  happened; `measure.PrintRun` prints `STOPPED (by the usd limit)` with it; `fix.json` marks the run and counts them
  per arm. A record written before `unobserved` existed reads as observed up to the stop.
- **Cost:** `agent_usd` is the agent's model spend, `judge_usd` the judging's (priced by the judge's model;
  `judge_unpriced` names a judge model the price table lacks), `cost_usd` their sum, `vendor_usd` what it spent on
  the product through declared charges, and `grade_vendor_usd` grading's part of it when the case gives grading its own
  allowance (`Limits.GradeVendorUSD`). `sax judge` over a saved run adds its usage to `judgments.json`, not to `record.json`; the new `verdict.json` keeps the earlier one's notes about the run (its turns' tokens, vendor spend, redaction), with the new judging's usage in place of the earlier judging's.

## selection.json

`run` (one case, a selection, or repeats) and `fix` write `selection.json` in their `-run-dir` (`results.Selection`,
0600; with `-store`, uploaded beside the runs): what was chosen, and what didn't run or didn't finish, and why, so a
post-step needn't parse the command's output. `report <dir>` reads it from each folder it's given (printed after the
groups, `selections` in `-json`). Another invocation of the same command into the same `-run-dir` (a `run -case` per
case into one folder) adds to the file rather than replacing it: a case is selected once, with its latest hash; an
entry for a run folder written again, or a skip of a case run again, is replaced; the latest `suite_rev` stands, and an
earlier, different one is a warning. The format:

```json
{
  "command": "run",
  "selected": [{"case": "use/quote", "summary": "Quotes 50 paperbacks", "case_hash": "sha256:9f2c…"}],
  "skipped": [
    {"case": "use/draft", "kind": "skip", "reason": "the test project isn't ready"},
    {"case": "use/live", "harness": "codex", "kind": "refused", "reason": "case use/live: the credentials … are Live …"},
    {"case": "use/late", "kind": "budget", "reason": "the suite's budget is spent ($5.10 of $5.00)"}
  ],
  "errors": [{"case": "use/order", "dir": "use_order", "error": "starting the sandbox: …"}],
  "stopped": [
    {"case": "use/costly", "dir": "use_costly", "limit": "usd limit", "reason": "usd limit: …"},
    {"case": "use/slow", "dir": "use_slow", "limit": "timeout", "reason": "timeout: …"},
    {"case": "use/quote", "harness": "codex", "not_run": 3, "reason": "the suite's budget is spent ($5.10 of $5.00)"}
  ],
  "warnings": ["-tag nope matches no case"],
  "suite_rev": {"commit": "a1b2c3d", "dirty": true}
}
```

**The run's date.** `record.json`'s `run_date` is the run's date, UTC, `YYYY-MM-DD`: set once, from the host's
clock, before the run's setup (after any wait for an `Exclusive` lock), so `{{run_date}}`, `SAX_RUN_DATE` and
`Record.RunDate` read one date for the whole run, and `sax judge` and `report` over a saved run read it, never the
day they run. A record from before it has none: they read the UTC date of its `started`.

**The suite's revision.** Every run records the suite's revision in `record.json` as `suite_rev` (`rec.SuiteRev`):
`case_hash`, the case's hash as `sax.lock` computes it (the manifest's view of the case without positions or names,
the source it reaches, and its files; "" when it can't be computed), and, when the suite's directory is in git,
`commit` (`git rev-parse --short HEAD`) and `dirty` (the tracked files of the suite's Go module differ from it,
since the case hash reads the packages the suite imports; in sax's own module, the suite's directory: `git status
--untracked-files=no`, so run folders inside the suite don't count). `selection.json` holds the commit and
`dirty` once (`suite_rev`) and each selected case's `case_hash`; `fix`'s doesn't. `report` shows the revision in a
block's header, and says when the runs it pools were made at different revisions.

- **`command`:** `run` or `fix`.
- **`selected`:** the cases chosen to run (not `Case.Skip`), in suite order: for `run -case` and `fix`, the one case.
- **`skipped`:** what didn't run, each with `kind`: `skip` (`Case.Skip`), `refused` (refused before it started: what
  this build, the harness, the sandbox backend or the inbox provider can't provide, or `Live` credentials without
  `-allow-live`; `measure.Refused`; with repeats, per harness, once, and its other runs aren't attempted), or `budget` (never
  started: the suite's budget was spent, or couldn't be checked, or a vendor budget across runs was spent). A refused case isn't an error: a selection's summary
  shows it as `REFUSED` and it doesn't fail the command (`run -case` still exits 2).
- **`errors`:** runs that couldn't be made (the run's error), with the run's folder relative to `-run-dir` (`.` for
  `run -case`).
- **`stopped`:** every run a limit ended, `dir` its folder, `limit` its `Stopped` (`timeout`, `turn limit`, `usd
  limit`, `suite budget` or `vendor budget`) and `reason` its `Incomplete`; or a case and harness whose repeats (or
  fix's runs) a cap or a vendor budget left unmade (`not_run`, when known; no `limit`). In `fix`'s file it lists the
  case-limit stops it counts as failures too.
- **`warnings`:** the selection's (a `-label`, `-tag` or `-page` no case matches).

Empty lists are `[]`, so a reader can rely on each field.

## Reading results (`github.com/standardax/sax/results`)

A program that drives sax runs the suite's command as a child process (`sax.Main` reads the process's arguments and
signals and returns an exit code for `os.Exit`, and there is no hook after a run) and reads the run folder when it ends. `results` has the run folder's types, read-only, as sax
writes them (aliases of `rec`, `verdict` and `runfiles`', which link nothing else of sax): `Record` (record.json) and its events, `Verdict`
(verdict.json), `Selection` (selection.json) and `Classification` (a pick run's classification.json). `Load(dir)`
reads one run folder (`Run{Dir, Record, Verdict, Classification}`, a file it lacks nil; `ErrNoRun` when it has
neither record.json nor classification.json), `Walk(root)` every committed run folder under root in path order (nothing
inside a run folder counts, and a run that crashed before its record.json, or was killed while its workspace was seeded, is skipped: [storage](../extend/storage.md)), and `LoadSelection(dir)` a folder's selection.json (nil when there's none).
A file that is JSON `null` is an error, not an empty run. Every file of a run folder (record.json, verdict.json,
selection.json, classification.json, pick.json, fix.json, vendor-spend.json) carries `schema_version`
(`results.SchemaVersion`, 4), and sax writes and reads that version alone: a file without one, or with an older one,
was written by a build from before sax's first release and is refused ("written by a build from before sax's first
release, which this sax doesn't read"), and so is a newer one: an error rather than a misread, and sax never writes
over one. Tokens have one spelling (record.json's `input`, `cached`, `cache_write`, `output`, `reasoning`, in
judgments.json, pick.json and classification.json too), `cache_write` being the input tokens written to the
provider's cache, a part of `input` priced at the table's cache-write rate; and so do dollars (`cost_usd`,
`agent_usd`, `judge_usd`, `vendor_usd`), rounded to the micro-dollar. judgments.json has no `schema_version`: one whose
usage has the names `input_tokens`, `cached_tokens`, `output_tokens` is unreadable: the judge sets it aside as
`judgments.json.unreadable`, a report doesn't count its spend, and decoding it into `results.Judgments` is an error.

A program that holds a run folder's files as bytes (from a store, say) reads them with the same rules: `DecodeRecord`,
`DecodeVerdict`, `DecodeClassification` and `DecodeSelection` refuse what `Load` and `LoadSelection` refuse, and
`DecodePick`, `DecodeFix`, `DecodeVendorSpend` and `DecodeJudgments` what sax's own readers of those files refuse; a
newer version is `ErrNewerSchema` (`errors.Is`). `CommittedRuns` and `StartedRuns` find the runs among a folder's
paths as `Walk` does, `Skipped` is the stores' rule for a path relative to a run's folder (`BuildDir`, `.build/` at the
top of sax-check's folder, is never part of a run), and `ReadRegular` reads a file as sax's readers do (`ReadRegularMax`, at most a size you set, for a file you don't trust). `SpendOf(run)`
is a run's spend as the spend cap counts it, once per run's folder: the agent's part (`AgentUSD`) and the judge's or
classifier's (`JudgeUSD`), each known or not, as the files say; it checks nothing, so a reader of files it doesn't
trust checks them. sax-check's `report.json` is `results.Report` (`DecodeReport`): it carries `schema_version` too,
and one from before it did still reads.
verdict.json's `passed` is whether the run passed (complete, and every deciding assertion passed; left out where a
verdict is written without its record), each assertion carries its `id` (the same in every run of the case) and
`outcome` (`pass`, `fail`, `undecided`, `not_applied`), and `incomplete` says the verdict decided nothing (the run
doesn't pass and is left out of pass rates). record.json's tool calls' `args` and `result` (and rejected calls'
`args`) are written as the JSON itself where it reads back byte for byte and repeats no key (`rec.JSONValue`), else as
base64; its requests and tool calls keep sax's own refusals in `refused` (`ambiguous path`, `vendor spend cap`,
`unreadable response`…: `rec.RefusedKinds`) and `blocked` a guard's name alone; and its `failures` (`results.Failure`:
`what` should have held, `why` it didn't in this run) are what sax saw fail the run whatever its Check found: a local
MCP server that never started. Judging makes each a failed, deciding assertion in the group `the run` (its
description `what`, its reason `why`, shown by `report -failures`). A price table (`-prices`) keeps `cached_input`: it's an input. `Walk` that hits an error returns the runs it read before it, with the error. sax's own
readers (`report`, `-failures`, `judge`, `pick -reclassify`) check the files the same way. `Run.Passed` is a judged, complete run whose deciding assertions passed. The command's exit code says whether runs
could be made (1 for an error, 2 for a refusal before anything ran, 3 for a spend cap's stop or refusal: [exit codes](README.md#exit-codes)); a
failed run is a result, read from its folder. `TestRealFilesRoundTrip` reads saved runs' files (redacted) with every field known and writes them back
unchanged; `TestVersion1FilesRefused` checks the same files as a build from before sax's first release wrote them
(version 1) are refused, not misread.
