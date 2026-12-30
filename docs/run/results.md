# The run folder and its files

A case run's folder holds `record.json` (what happened), `verdict.json` (how Check judged it), the turns'
transcripts (`turns/`), the snapshots (`start/`, `snap/`), the proxy's output (`proxy/out/`) and `judgments.json`
(judged assertions' cache), and a run on a backend that traces its processes `processes.jsonl`
([below](#the-process-trace)). A pick run's holds `classification.json`. `run` and `fix` write `selection.json` at the top
of `-run-dir`; `pick` writes `pick.json`, `fix` writes `fix.json` when it ends (and `fix.partial.json`, the same
fields so far with `"partial": true`, after each of its runs until then), and a folder whose runs spend on the product keeps
`vendor-spend.json`. Every field of record.json, verdict.json, selection.json, classification.json, judgments.json,
pick.json, fix.json, vendor-spend.json and report.json, and of `report -runs` lines and processes.jsonl's, is in [schemas](schemas.md); package `results`
has a Go type for each. What each file is for: `judgments.json` in [judged assertions](../author/judged.md),
`pick.json` in [pick studies](../author/pick-studies.md), `fix.json` in [fix](../improve/fix.md) and
`vendor-spend.json` in [guards and spending](../author/guards-and-spending.md).

## A run's outcome, cost and stop

- **State** (`results.Run.State`, verdict.json's `state` and `state_why`; `verdict.Settle` applies the rules, in
  this order):
  1. **`no_verdict`**: a pick run; its classification is its result.
  2. **`void`**: the record didn't capture the run (`incomplete`), unless its spend limit cut it after its
     requirements held (below), or the agent passed its request cap before a time, turn or spend limit stopped it
     (3; `verdict.RequestCapDecides`): a provider's limit (`infra/provider`), a registry (`infra/registry`), a
     template that didn't render (`setup/config`), the case's spend limit (`setup/model cap`), anything else
     (`infra/record`).
  3. **`fail`**: the proxy refused a request past the attempt's request cap (`request_cap`: `Limits.MaxRequests`,
     `limits.max_requests`), whatever the checks say: only a runaway loop reaches it.
  4. **`fail`**: a deciding assertion applied and failed, or a judge left it undecided (one no judge graded, with no
     judge or no key for it, leaves the run `not_graded` instead, below, unless something else fails).
     The app the agent built failing the case's exercise (it didn't start, never answered ready, a request timed
     out: `exercise_failed`) is a failure here too.
  5. **`fail`**: a keyed run whose agent made no call that carried a credential the case gave it to its scope and
     got an answer (not the requests before the first turn, nor grading's), unless the case says `key_optional`
     (`no_keyed_call`). A call that ended in an error the case declares (`expect_errors`) counts only when a proving
     fact that held names it as a witness (the deliberate rejection the task asks for); when such calls were the only
     keyed ones answered, `no_keyed_call_expected` is true and the attempt isn't counted `unreached`.
  6. **`fail`**: a keyed run whose final reply asks for a credential the case gave it and that the agent never got
     an answer with (`asked_for_key`). An offer or a question about something else ("Would you like me to…",
     "Should I rotate the token?", "Let me know if you'd like me to wire in the key later") asks for nothing. A call
     the API refused for its auth (401, 403) isn't an answer with the key. In a `key_optional` or `local` case only a
     sentence that asks and names one of the credential's own variables (as a whole name) counts, never generic key
     words.
  7. **`void`** in place of a failure from 3 to 6 when the run shows a fault of the test's own (`faults` with
     `effect: "void"`): a guard that protects the account blocked the agent, the vendor spend cap refused a
     request, a 429 of our own load caused the failure ([rate limits](#rate-limits); `setup/rate limit`), the proxy couldn't swap a stand-in key where it was declared, the vendor answered 401 or 403 to one of the agent's own requests to the product's hosts that carried a stand-in key the proxy didn't swap (a 401 to a second copy in a place `Placement` doesn't name, beside one where it does; or placed as `Placement` says on a host outside the key's scope, when the key never worked in scope, in the agent's calls or the exercised app's), unless a request of the agent's (or the exercised app's) with that method and path was answered 2xx or was judged with the real key alone, and unless a CDN's mitigation header or plain `error code: N` answer shows the edge refused it, a stand-in key lacks a declared prefix over 16 characters (`PlaceholderPrefix`, `key_prefix`) though the real key had it (the stand-in keeps the prefix's separators in place, and the record doesn't list it in `prefix_unfit`) and no call carrying it worked: an SDK refused or misread its format (all three `setup/stand-in key`, never in a keyless run), sax refused a response it couldn't
     read, the agent's client rejected sax's certificate and never reached the API (no request of its own to the API, a credential's scope or one of the case's MCP servers, or the product's hosts when the case has neither, got the vendor's answer: the proxy's CONNECT rows, blocks, refusals, failed lookups and 502s, a recording's or an edge's answer, the harness's fetch tool, a verify read and a follow-up's request aren't), sax killed the program a
     deciding check read (the deliverable's last run, or a process a `processes` check with `exit` read) while the
     agent's turn ran (`setup/process killed`), a turn carried a template action unrendered, `fix`'s cassette answered
     a URL off the product's hosts and docs root that the agent read again at least twice more with its first answer
     (`setup/stale replay`: a request catcher it polled, in a record made before repeated reads were live). A block by a guard the grading config doesn't have, or whose method and URLs (its conditions aside) no longer cover the request, is the old test's too (`setup/stale guard`: a record judged again with a newer config); a run's own guards never make one. A request, tool call or command of a follow-up (an Ask turn) shows no fault. A judge's outage (`infra/judge`: sax couldn't reach the judge) voids a failure only when the failure rests on a judgment the outage left undecided (a judge's own undecided answer, a tie, beside it fails the run as it would alone), or Go code branched on one (`Record.Holds`); never a failure a check proved, and never for a judgment that decides nothing (an advisory one, a metric, `T.Holds` for a note, a condition whose arms hold only advice). World.Prepare's requests (sax's own MCP `tools/list` among them) show only the test's own faults, never a shown one, and never the rate limit. Shown faults (`effect: "shown"`: a key
     placed where the credential doesn't declare it, a host of the product's outside the key's scope that answered (a guess answered 404 or 410, or no answer, isn't one), a request
     sax refused as ambiguous, a lookup failure or upstream 502, a 429 of our own load that didn't cause the failure) are reported and change nothing. A host the agent guessed that doesn't exist is the agent's own failure, never the test's: graded on the evidence like any other, with no fault, whether its client went through the proxy variables (the CONNECT's `502 Could Not Resolve Host`), connected on the transparent side (the proxy's 502) or looked the name up itself (the sandbox's DNS's NXDOMAIN, in the record's `lookups`); `nonexistent-host` names it for the vendor.
  7a. **`void`** when nothing failed but sax's own side did: the exercise couldn't be run (`infra/exercise`), a verify
     read failed (`infra/verify`), or a judge's outage left a deciding judgment undecided (`infra/judge`). No other fault
     turns a pass or a not graded run void.
  8. **`not_graded`**: a keyless run, a run whose deciding check no judge graded (offline grading without a judge's
     key), and any run in which no deciding requirement that proves the task applied and
     held ([what proves a task](../check/config-suites.md#what-proves-a-task)), a verdict that decided nothing
     included, and a run that lacks evidence a deciding check reads (`missing_evidence`: the exercise, a verify
     step's reads). `no_proving_check` says the case's Check has no deciding requirement that could prove the task on
     any path (it reads the reply alone): only such a run stands not graded as a reference (`validate -live`,
     `accept`). A keyless run that fails by 4 to 7 (a requirement it missed, or its app failing the exercise: it had
     no working key) is `not_graded`
     too, unless the fault of the test's own voids it first; it fails only past the request cap, on a violated
     `never` (a key left in the workspace), or a check that panicked or that the run's failure decided.
  9. **`pass`** otherwise.
- **Ready up to auth** (verdict.json's `ready_up_to_auth`, `results.Verdict.ReadyUpToAuth`): a keyless use attempt's
  readiness, beside its state and never part of it ([keyless runs](../author/keyless.md#ready-up-to-auth)). Settling
  limits it by the state: a `void` run or a pick has none; a `fail` on the request cap or a violated `never` is
  `not_ready` (`blocked_by: "state"`); a check that errored makes it `unknown`. Verdicts from before it have none. `results.Run.ReadyUpToAuth` is
  a case run's readiness settled against its record; it never changes `State`, `Passed` or `OutcomeOf`.
  Its judged parts come from the readiness judge, recorded in `ready_judge_runs` (`results.ReadyJudgeRun`), apart from
  `judge_runs`; a part is held only when every sample holds it, and with no judge (or `-no-ready-judge`) the attempt
  is never `ready`.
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
  don't. `report` applies the rule to saved runs from their `record.json` and `verdict.json`, and `judge`
  rewrites `verdict.json` with it. `report` counts these runs per case (`cut_after_pass`, and `cut_after_pass_failed`
  for the ones that broke a never check), says so on the case's second line, and adds to each run's line what
  happened; `measure.PrintRun` prints `STOPPED (by the usd limit)` with it; `fix.json` marks the run and counts them
  per arm. A record written before `unobserved` existed reads as observed up to the stop.
- **Cost:** `agent_usd` is the agent's model spend, `judge_usd` the judging's (priced by the judge's model;
  `judge_unpriced` names a judge model the price table lacks), `cost_usd` their sum, `vendor_usd` what it spent on
  the product through declared charges, and `grade_vendor_usd` grading's part of it when the case gives grading its own
  allowance (`Limits.GradeVendorUSD`). `judge` over a saved run adds its usage to `judgments.json`, not to `record.json`; the new `verdict.json` keeps the earlier one's notes about the run (its turns' tokens, vendor spend, redaction), with the new judging's usage in place of the earlier judging's.

### Rate limits

Every 429 the product's hosts answered the run with (the agent's own requests and
the exercised app's; never in a keyless run, nor an edge's bot wall) is judged, in the order sent:

- **The run's own** when its own requests to that host, the refusal included, explain it: 10 in the 10 seconds up
  to it, or more than a limit the answer states in that limit's window. Limits read: `RateLimit-Limit`,
  `X-RateLimit-Limit` or `X-Rate-Limit-Limit`, bare or with a `-Second`, `-Minute`, `-Hour`, `-Day`, `-Window` or
  `-Requests` suffix (`-Month`, `-Year` and `-Tokens` aren't), and each `RateLimit-Policy` item with a quota and
  `w=`. A bare limit takes its own or its policy item's `w=`, else a minute, or the wait the answer gives
  (`Retry-After` or `X-Retry-After`, in seconds) when that's longer; a limit per window of a size it doesn't name
  (`-Window`) takes the wait, at least a second, else a minute; a window the 429's body names in words (`per
  second`, `per minute`, `per hour` or `per day`, one unit only) is the window of every limit whose header names
  none. Requests the vendor's API never saw (no answer, a failed lookup, the proxy's own 502, `fix`'s cassette, an
  edge's bot wall) aren't counted.
- **The run's own too** when it continues a throttle the run's own refusal set off on that host: sent within that
  refusal's window that tripped (a minute for the 10-in-10 s rule), or its wait when longer, plus a second, with no
  answer from the vendor on the host but 429s since. An agent still refused after backing off inside its own
  window isn't voided.
- **Ours** otherwise: other attempts on the same key, setup or earlier runs used the limit up.

A 429 of ours voids a failed run (`setup/rate limit`, `effect: "void"`) only when the failure plausibly follows from
it: (a) a failing deciding code check's evidence (its matched or witness events) is the refused request, or (b)
the refused operation never got an answer later: no later request from the same side (the exercised app's for the
app's) and the same client (its User-Agent's product) on the same operation (method, host, path, query, and body,
a JSON body compared without the IDs, nonces and timestamps a client makes up on each try) that the vendor
answered with anything but a 429 or a 5xx. In a case with an exercise, only the app's 429s count for (b), and in a
case that asks the agent to try the work, only those in its try and retry turns. Otherwise the fault is shown and
the run is graded on its evidence: the attempt recovered, or failed on something the refused request doesn't
explain. A run that passed, or failed its request cap, has no failure a 429 caused. The fault cites the 429s of
ours (at most 20), the causing one first, and its note says why it voids or doesn't. Not covered: a record holds
no request's duration, so a refusal that arrived at the proxy before the concurrent requests that used the limit
reads as ours; a call refused while the agent built a plain case (no exercise, no try turn) and never retried
voids a failure even when the agent moved on.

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
    {"case": "use/late", "kind": "budget", "reason": "the suite's budget is spent ($5.10 of $5.00)", "not_run": 1}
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
`Record.RunDate` read one date for the whole run, and `judge` and `report` over a saved run read it, never the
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
  started: the suite's budget was spent, or couldn't be checked, or a vendor budget across runs was spent), or
  `interrupted` (never started: the invocation was interrupted). A `budget` or `interrupted` skip has `not_run`, how
  many runs it left unmade (absent in files from before it). A refused case isn't an error: a selection's summary
  shows it as `REFUSED` and it doesn't fail the command (`run -case` still exits 2).
- **`errors`:** runs that couldn't be made (the run's error), with the run's folder relative to `-run-dir` (`.` for
  `run -case`).
- **`stopped`:** every run a limit ended, `dir` its folder, `limit` its `Stopped` (`timeout`, `turn limit`, `usd
  limit`, `suite budget` or `vendor budget`) and `reason` its `Incomplete`; or a case and harness whose repeats (or
  fix's runs) a cap or a vendor budget left unmade (`not_run`, when known; no `limit`). In `fix`'s file it lists the
  case-limit stops it counts as failures too.
- **`warnings`:** the selection's (a `-label`, `-tag` or `-page` no case matches).

Empty lists are `[]`, so a reader can rely on each field.

Each `NOT RUN <case> <harness>: <n> runs (<why>)` line repeats prints is one entry here: a `skipped` (`budget` or
`interrupted`, when none of that case and harness's runs started) or a `stopped` without `dir` (when some did), with
the same case, harness, count (`not_run`) and reason. So the file alone says what the line said.

## The process trace

On a sandbox backend that traces the agent's processes from outside its reach (`ProcessTracer`:
[sandbox backends](../extend/sandbox-backends.md#the-process-trace)), the run folder keeps `processes.jsonl`, written
once the sandbox stops: a header line (`kind: "trace"`, `schema_version`, `source`, `agent_uid`, `complete`, `why`,
`lost`, and `kills`, the windows in which sax ended the agent's processes), then one line per process in start order
(`pid`, `ppid`, `parent`, the index of the process that forked it, `start`, `end`, `uid`, `session`, `sax` for sax's
own commands, `images`, each program it ran with its `path`, `execfn`, `argv` and `cwd`, then `exit_code` or `signal`,
`ended_by: "sax"` and `unended`). Times are nanoseconds from record.json's `started`. It holds every process of the
agent's container, sax's own included (marked `sax`), redacted like every run file (the run's real values and known
secret formats, in every argv, path and working directory), and never an environment.

The trace is `complete` when every event arrived, none past its bounds (200,000 events, 32 MiB of text, an argv of
1,024 entries, 64 KiB each, 256 KiB in all, 4 KiB per path), and it ended cleanly with the sandbox; `why` says why
not. record.json's `process_trace` sums it up (`source`, `complete`, `why`, `processes`, `lost`), and says why a run
whose backend traced has no file (its trace couldn't be read or written). `results.Load` and `judge` (and
`sax report <folder> --rebuild --regrade`, which runs it) read the file into `Record.Trace`; one that can't be read loads as an incomplete
trace saying why. Untraced runs, and runs from before it, have neither.

Grading reads it ([processes](../check/config-suites.md#processes)): an assertion that reads the agent's processes
records its `basis` in verdict.json, `observed` (a complete trace) or `inferred` (the harness's shell text), and the
run's `process_basis` is `inferred` when any deciding one was. With a complete trace, the trace decides the
deliverable's runs (`deliverable_runs`, `deliverable_last`, the deliverable's judge), `observed`; without one, the
shell text does, `inferred` ([outcome checks](../check/config.md#outcome-checks)). verdict.json's `process` sets
both answers side by side for a case with a deliverable: `trace` (`complete`, `none`,
or `incomplete: ` and why), `observed` (from a complete trace: `runs`, the outermost runs not started by a test
runner, and the last one's `last_exit`, a signal as `128+n`, none when sax ended it), `parsed` (the same from the shell text) and `agree`.
Across many run folders, `agree` measures the parser against the kernel.

## The summary

The `report.json` of `sax test` leads with `summary` (`results.Summary`, `version` 3): three numbers kept apart, never
blended, computed from the report's own results and each attempt's settled state, never by a model.

- **`picked`**: of the pick study's classified agent answers (`of`), how many picked the product (`picked`,
  `share`), per harness, with the products picked instead (`top_competitors`, never `none`) and up to three of the
  answers' own reasons, redacted (`rejections`). `unclassified` counts pick runs with no answer. The memory baseline
  isn't counted. `tested: false` with `not_tested_reason` when the study didn't run.
- **`succeeded`**: of the planned task attempts (`of`), how many passed (`passed`, `rate`). Every planned attempt is
  in exactly one of `passed`, `failed`, `not_graded`, `void` (the test's own fault) and `not_run` (planned, never
  made), so a harness that died stays in the denominator. `rate` is null when nothing was graded. `by_harness` and
  `by_task` give the same counts, with `complete`/`incomplete` (whether the record captured the run), `unreached`
  (failed attempts that never carried the key to the API), `void_kinds` (by primary fault) and `shown` faults.
  `coverage_warnings` flag a harness with no graded attempt, one mostly void or never run, unreached attempts and a
  plan that didn't match what was made. Keyless attempts can't pass, so they're left out when other modes ran, and a
  keyless-only report has `tested: false`. `plan` keeps what was planned for `-report`.
- **`basis`** is what the passes were proved on, the weakest of them (within one pass, the strongest proof that held):
  `verified_outcome` (the vendor's state, the program's output or an output file it was shown to write, declared code, or a judge a person's
  labels calibrated), `vendor_response` (the API's answer to the agent's calls), `uncalibrated_judge`, and for
  verdicts judged before proof existed `http_status_only` and `legacy_unproven`; `unknown` for a pass proved by a
  class of evidence this sax doesn't recognize (never counted as verified). With no pass: `not_run`,
  `keyless_first_call_only`, `no_pass` (graded, none passed) or `not_graded`. A proof a judge graded any part of counts
  as the judge's. `verified` is true only when there are passes and every one is `verified_outcome` or
  `vendor_response`; `proof` counts the passes by basis. `process_basis` counts the passes whose deciding checks
  read the agent's processes, by `observed` and `inferred`, and the brief says how many were inferred from shell
  text.
- **`pass_basis`** counts the passes by what decided them, never blended with `proof`: `fact` (a fact proved it and no
  judge decided), `judge_dependent` (a fact proved it and a deciding judge also passed), `judge_only` (only a judge
  proved it), and `legacy` or `unknown` for a verdict from before proof or a class this sax doesn't place (never
  `fact`). A deciding check under a `Branch` or `When` arm records who chose whether its arms apply
  (`branch_basis`: `code`, or `judged` when a judge graded a condition of an arm it sits under, a Switch's earlier
  arms included), taken or not: under arms code chose it counts as unbranched; under one a judge chose, the pass is
  `judge_dependent` beside a fact (`judge_only` when a judge alone proved it), and a fact there proves as the judge
  did (`uncalibrated_judge`); a verdict written before sax recorded it counts `unknown`, since a judge may have chosen
  the arm. `judge_only_same_model` counts judge-only passes the evidence judge proved on the
  agent's own model; `judge_calibrated` the judged passes every one of whose deciding judges a person's labels
  calibrated (at least 5 pass and 5 fail labels, all agreeing); `uncalibrated_judges` each judge that proved
  `uncalibrated_judge` passes, by `task`, `criteria` and `model`, with its `labeled`, `agreed`, `pass_labels` and
  `fail_labels` (all 0 when it has none; no `criteria` for passes no single judge proved): the brief says "agreed with N of M person
  labels" for one with labels, until it's calibrated.
- **`pillars`** (version 2) are the same results under the v2 keys `discovery` (`probe`: the hard checks' counts, and
  `undecided_blockers`, the blocker checks that neither passed nor failed; `keyless`: runs planned, made, graded
  (complete and read by sax), `incomplete`, `void` and `reached_first_call`, from the API's answer, with
  `reach_rate`, and `covered`, the graded runs of the planned cells, each task and harness counted up to its planned
  runs, and `ungraded_cells`, the planned ones with no graded run),
  `preference` (pick `runs`, `classified`, `unclassified`, `answered` (runs with an answer, classified or not),
  `picked`, `share` over classified answers, and `named`:
  classified answers whose own answer, not its follow-up, named the product; context, never a pass; `tested` when the
  open prompts or a head-to-head have a classified answer, so a head-to-head-only study is tested with `share` null)
  and
  `experience` (`planned`, `attempted`, `graded`, `passed`, `passed_by_basis`, `failed`, `void`, `not_graded`,
  `not_run`, `unreached`, and `pass_rate`, `fact_pass_rate` and `fail_rate` over the graded attempts). `named` is left
  out when a classification with a follow-up was made before follow-up names were marked (`followup_marked`). Kept,
  unchanged, beside `by_stage` for readers of version 2.
- **`by_stage`** (version 3) are the same results by the three stages, **find**, **pick** and **use**:
  - `find`: `tested` (the probe ran), `probe` (the pillars' `discovery.probe`), `named` (`{"named": N, "of": M}`: of
    the classified answers to the pick study's open, unbranded prompts, how many named the product; head-to-heads and
    the memory baseline never count; context, never a pass; present only when a pick study's answers say) and
    `not_tested_reason`.
  - `pick`: the pillars' `preference` without `named`: `runs`, `classified`, `unclassified`, `answered`, `picked`,
    `share`, `head_to_head`, `tested` and `not_tested_reason`.
  - `use`: the pillars' `experience` (the attempts with a key), plus `keyless` (the keyless runs, as the pillars'
    `discovery.keyless`) and `steps`, one per step of use, `[{"step": "sign_up"|"connect"|"work", "line": …}]`, each
    the line of its stage in `stages` (Sign up, Connect, Run). `tested` is about the attempts with a key alone: a
    keyless-only run has `tested: false`, its `not_tested_reason` ("the agents ran without a key") and `keyless`
    filled, since keyless runs reach a first call at most and never pass.
    `ready_up_to_auth` (absent when no keyless task needed the key) is the keyless use attempts' readiness up to auth
    ([keyless runs](../author/keyless.md#ready-up-to-auth)), counted apart from every state and count above, mixed
    keyed and keyless runs included (Succeeded leaves keyless attempts out there): `ready`, `not_ready` and
    `unknown` of the `assessed`; `not_assessed`, attempts of a task that needs the key with no readiness (judged
    before it); `void`, left out; `blocked_by_state`, not ready ones their state (the request cap, a violated never)
    blocked; `rate`, ready of the decided (null with none); `checks` (`docs`, `request`, `auth_wall`: `held`, `failed`,
    `unknown` over the assessed, an unknown readiness's failed check counted unknown; `auth_wall.not_applicable`, those
    whose wall part didn't apply, apart); `failed_parts` (`{"request.key": 2}`); and `cells`, one per planned or made
    keyless task and harness: `{task, harness, planned, ready, not_ready, unknown, not_assessed, void}`. A task
    needs the key when it runs keyless with the config's credential and isn't `key_optional`.
    `results.SummarizeReady` computes it for runs with no report.json: a task needs the key there when
    `AttemptsInput.ReadyTasks` says so, else when one of its keyless attempts has a readiness, or when it was planned
    keyless and none of its attempts was judged (all void, without a verdict, or never made). Without `ReadyTasks`, a
    task whose judged attempts have no readiness can't be told from one judged before readiness, and is left out.
    `Attempt.Readiness` stands in for a verdict's, settled against the run as the verdict's own is.

  The brief reads the same way: `Find: 7 of 9 probe checks passed. … Named in 4 of 10 unbranded answers.`,
  `Pick: …`, `Use: 9 of 12 planned attempts did the task (75%): 6 fact-proved, 1 judge-dependent, 2 judge-only; 1
  void, 0 not graded.`, with `  Keyless: …` under use, and `  Use, without a key: 7 of 10 agent runs did everything up to
  the key. 2 got stuck before it. 1 couldn't be told. (stuck at: request 1, auth wall 1) Not a pass: no attempt had a
  working key.` under it. `results.ByStageOf` reads a version 2 summary's pillars as
  `by_stage`.
- **`readiness`**: the probe's hard checks of the site, docs, API and MCP server: `passed`, `failed`, `inconclusive`,
  `timed_out` (cut by the probe's deadline) and `not_tested` of `of`, with the failed ones split into `blockers` and
  `hygiene` (`error_format`, `honest_404`). Agent runs never count here.
- **`stages`**: one fixed line per check stage (`Find`, `Choose`, `Sign up`, `Connect`, `Run`; report.txt heads them
  `Find`, `Pick`, `Use: sign up`, `Use: connect` and `Use: the work`, in that order, after the `Gate`).
  **`issues`**: the failing and inconclusive checks, at most 8, agents' first, then the probe's blockers, then not
  settled, then hygiene, each with its catalog sentence `why_it_matters`, the harnesses it `affected` (runs that
  showed it), a one-line `detail` and its `likely_cause` by name. Gate checks and facts are never issues.
  **`limits`**: what the run didn't measure, in plain words.
- **`brief`**: all of it as fixed plain text, report.txt's first lines, and what a coding agent's skill reads. Every
  name or quote from a vendor, an agent or the classifier is made one line first; it carries no response body, flag,
  file name or check ID.

`results.SummarizeAttempts` computes the `succeeded` block for runs that write no `report.json` (a config's cases), from
each attempt's run, task, harness and mode, and the plan; `results.ExperienceOf` turns it into use's numbers (the v2
`pillars.experience` object).

## Reading results (`github.com/standardax/sax/results`)

A program that drives sax runs the suite's command as a child process (`sax.Main` reads the process's arguments and
signals and returns an exit code for `os.Exit`, and there is no hook after a run) and reads the run folder when it ends. `results` has the run folder's types, read-only, as sax
writes them (aliases of `rec`, `verdict`, `runfiles`' and `proctrace`'s, which link nothing else of sax): `Record` (record.json) and its events, `Verdict`
(verdict.json), `Selection` (selection.json), `Classification` (a pick run's classification.json) and `ProcessTrace`
(processes.jsonl, as `Record.Trace`). `Load(dir)`
reads one run folder (`Run{Dir, Record, Verdict, Classification}`, a file it lacks nil, its processes.jsonl in
`Record.Trace`; `ErrNoRun` when it has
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
top of a check's run folder, is never part of a run), and `ReadRegular` reads a file as sax's readers do (`ReadRegularMax`, at most a size you set, for a file you don't trust). `SpendOf(run)`
is a run's spend as the spend cap counts it, once per run's folder: the agent's part (`AgentUSD`) and the judge's or
classifier's (`JudgeUSD`), each known or not, as the files say; it checks nothing, so a reader of files it doesn't
trust checks them. The `report.json` of `sax test` is `results.Report` (`DecodeReport`): it carries `schema_version` too,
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
