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

- **Passed** (`results.Run.Passed`): judged, complete, decided, and every applied deciding assertion passed.
- **Incomplete:** `record.json`'s `incomplete` says why sax couldn't observe or finish the whole run (a timeout, an
  interrupt, a refused Give in chat, a person that met a CAPTCHA, a package registry that didn't answer before the first turn, `environment: …`). A run is incomplete too when its verdict decided nothing: `verdict.json`'s `incomplete` says why (no deciding assertion of the Check applied; [checks](../author/checks.md#the-rules-that-matter)). Incomplete runs are left out of pass rates. A run whose agent never ran (its sandbox didn't start, or Drive never started it) isn't judged: its `verdict.json` has no assertions, only a note saying so.
- **Stopped:** `stopped` names the limit that ended it: `timeout`, `turn limit`, `usd limit` (`Limits.USD`),
  `suite budget` (`sax.Budget`'s share) or `vendor budget` (`CaseVendorUSD`, `VendorBudget`). A stopped run is
  incomplete, not failed: the agent was cut off, not wrong. `fix` is the exception for the case's own limits: there
  `timeout`, `turn limit` and `usd limit` count as failures, while `suite budget` and `vendor budget` drop the pair.
  `measure.PrintRun` prints `INCOMPLETE (stopped by the <limit>)`, and `selection.json` lists every stopped run,
  whatever the limit, under `stopped`. Limits are in [guards, limits and spending](../author/guards-and-spending.md#limits-and-budgets).
- **Cost:** `agent_usd` is the agent's model spend, `judge_usd` the judging's (priced by the judge's model;
  `judge_unpriced` names a judge model the price table lacks), `cost_usd` their sum, `vendor_usd` what it spent on
  the product through declared charges, and `grade_vendor_usd` grading's part of it when the case gives grading its own
  allowance (`Limits.GradeVendorUSD`). A record from before the split has no `agent_usd`: read its `cost_usd` as the
  agent's. `sax judge` over a saved run adds its usage to `judgments.json`, not to `record.json`; the new `verdict.json` keeps the earlier one's notes about the run (its turns' tokens, vendor spend, redaction), with the new judging's usage in place of the earlier judging's.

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
  case-limit stops it counts as failures too. A file from before `limit` lists only `usd limit`, `suite budget` and
  `vendor budget` stops.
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
(`results.SchemaVersion`, now 4), and is always written in this sax's: one with 2 or 3 was written before version 4
and reads as it was written; a file without one, or with one below 2, was written by a sax before schema version 2 and
is refused ("written by a sax before schema version 2"), and so is a newer one: an error rather than a misread, and
sax never writes over one. Version 2: verdict.json's `passed` (the run passed: complete,
and every deciding assertion passed; left out where a verdict is written without its record) and each assertion's
`id` (the same in every run of the case) and `outcome` (`pass`, `fail`, `undecided`, `not_applied`); one spelling for
tokens (record.json's `input`, `cached`, `cache_write`, `output`, `reasoning`, in judgments.json, pick.json and
classification.json too; a judgments.json, which has no `schema_version`, with the older `input_tokens`,
`cached_tokens`, `output_tokens` is unreadable: the judge sets it aside as `judgments.json.unreadable`, a report
doesn't count its spend, and decoding it into `results.Judgments` is an error; an older sax reads a newer judgments.json's tokens as 0) and dollars
(`cost_usd`, `agent_usd`, `judge_usd`, `vendor_usd`: pick.json's `spent_usd` and vendor-spend.json's `total_usd` are
now `cost_usd` and `vendor_usd`), rounded to the micro-dollar; and record.json's tool calls'
`args` and `result` (and rejected calls' `args`) written as the JSON itself where it reads back byte for byte
and repeats no key (`rec.JSONValue`), else as base64 as before. Version 3: record.json's requests and tool calls
keep sax's own refusals in `refused` (`ambiguous path`, `vendor spend cap`, `unreadable response`…: `rec.RefusedKinds`)
and `blocked` a guard's name alone; a record before version 3 wrote those refusals in `blocked`, and reads with them
moved to `refused` (its requests', tool calls' and Grade commands' requests'), so a reader sees one meaning in every
version. A reader of version 2 would take a refusal for a request no one stopped. Version 4: record.json's
`failures` (`results.Failure`: `what` should have held, `why` it didn't in this run), what sax saw fail the run
whatever its Check found: a local MCP server that never started. Judging makes each a failed, deciding assertion in
the group `the run` (its description `what`, its reason `why`, shown by `report -failures`); a record before version
4 has none. A reader of version 3 would judge such a run on its Check alone. Version 4 also marks verdict.json's
`incomplete` (the verdict decided nothing: the run doesn't pass and is left out of pass rates), which a reader of
version 3 would count as a pass; and the classifier's usage (pick.json's and classification.json's `judge_usage`)
gains `cache_write`, the input tokens written to the provider's cache, a part of `input` priced at the table's
cache-write rate. A version-3 verdict.json is read as written, never upgraded: one from before `incomplete` has none,
and its run reads as its assertions say until `sax judge` judges it again (which assertions came from baselines isn't
recorded, so whether it decided can't be worked out from the file); one an unreleased sax wrote with `incomplete` is
honored. judgments.json's usage gains `cache_write` too, but judgments.json has no `schema_version`: an older sax reads
a newer one's cache writes as plain input (they're in `input`), underpricing only the write premium, and drops the
field if it saves the file again. A price table (`-prices`) keeps `cached_input`: it's an input. `Walk` that hits an error returns the runs it read before it, with the error. sax's own
readers (`report`, `-failures`, `judge`, `pick -reclassify`) check the files the same way. `Run.Passed` is a judged, complete run whose deciding assertions passed. The command's exit code says whether runs
could be made (1 for an error, 2 for a refusal before anything ran, 3 for a spend cap's stop or refusal: [exit codes](README.md#exit-codes)); a
failed run is a result, read from its folder. `TestRealFilesRoundTrip` reads saved runs' files (redacted) with every field known and writes them back
unchanged; `TestVersion1FilesRefused` checks the same files as version 1 wrote them are refused, not misread.
