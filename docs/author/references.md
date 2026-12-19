# References, acceptance and validate -live

A Reference is a directory of bash scripts, one per turn Drive asks for: `start.sh`, then `<name>.sh` for a
`sax.Named` turn, or `2.sh`, `3.sh`. Each runs in the sandbox in place of the agent, from the workspace, with
the agent's environment (placeholders, swapped by the proxy) and `sax-ref` on PATH: `sax-ref var NAME` (`var setup.NAME` reads what a v2 setup step saved),
`sax-ref state KEY`, `sax-ref runid`, `sax-ref reply TEXT` (the turn's reply; otherwise the script's stdout),
`sax-ref ask CREDENTIAL`, `sax-ref run CMD...` (run the deliverable, recorded as the agent's own top-level command),
`sax-ref wrote PATH` (record a file the turn wrote, as an edit) and `sax-ref mcp SERVER TOOL [ARGS-JSON]` (call a
world MCP server's tool, as the agent's client would). Shared code goes in the suite's `sax.ReferenceLib(dir)`, at `/reference-lib`.
Write the Reference as the simplest correct integration, with `set -euo pipefail` and `curl -sf`.

A case whose pass depends on the agent's own judgment (how it words a refusal, a docs question) can't be
referenced by script. Run it, review the run with the person (`report <dir>`, the run's record and replies),
then `accept -run-dir <dir>` (the case is the run's): it prints what changed since the last acceptance, sax.lock records the
run with a hash of the case as collected, sax.manifest.json the case's manifest (commit both), and
`validate -live` counts the case verified until the case changes (it then reports a stale acceptance). A case
with neither a Reference nor an accepted run is unverified.

## validate -live in detail

A case's `Reference` is a directory of bash scripts, one per turn Drive asks for (`start.sh`, then
`<name>.sh` for a Named turn or `2.sh`, `3.sh`…). `validate -live -run-dir <dir> [-case <id>]` runs
each case with a reference session in place of the agent (`runOptions.Reference`): the same world,
proxy, credentials (placeholders, swapped as for an agent) and checks, no harness and no harness
key. Its record names harness `reference` (`Record.Harness().Name`), never the harness whose image it ran in. Each script runs in the agent container from the case's working directory, with the
Reference at `/reference` (read-only), the suite's `ReferenceLib` at `/reference-lib`, and the
`sax-ref` helper on PATH (`/opt/sax/bin`): `sax-ref var NAME`, `state KEY`, `runid`, `run_date`, `inbox NAME` (its
address), `reply TEXT` (the turn's reply; otherwise the script's stdout) and `ask CREDENTIAL` (recorded in the
turn's `AskedFor`). `sax-ref browser SCRIPT` runs a Playwright script with `node` and the browser image's own
`playwright-core` (copied into `/opt/sax/node_modules` for a case with `World.Browser`; run storage never uploads it):
`require('playwright-core').chromium.connect(process.env.SAX_BROWSER_WS)`. `sax-ref run CMD [ARG...]` runs a command,
prints its output and exits with its code, and the record keeps it as a top-level command with its output, so a
deliverable's check (`deliverable_last`, a deliverable judge) finds the program's run: run the deliverable with it
(`sax-ref run python report.py`). `sax-ref wrote PATH` records an edit of a workspace file (`create`, or `modify`
when the starting snapshot has it), for checks on `edits`. `sax-ref mcp SERVER TOOL [ARGS-JSON]` calls a tool of the
world's MCP server through the relay a harness's client would start (initialize, then `tools/call`), so the call is
recorded, guarded and capped as the agent's; it prints the answer's result (or its JSON-RPC error) and exits 1 on an
error or an error result, at once when the server exits without answering. A
script that exits non-zero, or a turn with no script, makes the run incomplete; a failed script's reason carries the
last 2 KB of its stderr and stdout, redacted. `sax-grade` is in `/opt/sax/bin` too. A case passes
`validate -live` when every applied, deciding assertion passes; advisory ones are reported only.
`validate -live` runs every case first (saying which on stderr), then prints its report: a two-line header (the
suite, the number of cases, how they're verified, the judge's model, the date, the suite's and sax's revisions),
then one table with a row per case (`Result`, `Requirements`, `Checks`, `Requests`) under a `Verified` total.
A case whose Reference passed, or whose accepted run still stands, is verified (`✅ 1/1`); a failed, incomplete,
refused or errored case is `❌ 0/1` and fails the invocation. A case without a Reference or an accepted run is
unverified and a skipped case skipped: both show `–` with their reason under the row, stay out of the `Verified`
count and never fail the invocation. Each failing case then gets a `Failure — <case> (<state>)` block: why it
stopped, its failed requests (4xx, 5xx, blocked; harness traffic left out, at most 10) with their status and the
start of the response under them, from the proxy's record (placeholders, never real values), and its checklist:
`Requirements (decide pass/fail)` and `Checks (advisory)`, each assertion's result in a `Reference` column, with the
judge's reason and evidence under a failed judged one. `Sandbox notes` lists the runs' notes once each, naming
the cases unless every case made it; `Cost:` is the judge's spend, calls and tokens (each run folder's
`judgments.json`); `Sample:` counts the runs.

## Calibration

`validate -live -calibrate -run-dir <dir>` also runs the **no-op agent** on every case (it answers "Done." to every
turn and runs nothing; the world, setup and grading run as for any run, so it costs setup's and grading's vendor
spend and no model spend). No proving check may hold for it: one that does finds state the agent never made (a
grading query that matches an object setup created, or one an earlier run left on a shared account). The case's
reference is the correct agent, and must pass with no fault of the test's: a reference that fails or is void shows
the setup in the documented path's way (a guard on the token endpoint, a stand-in key the vendor's client refuses, a
wording the task can't meet). A reviewed run (`accept`) stands in for a reference a script can't write. On a
backend that traces processes, a case with a deliverable isn't clean when the no-op agent's trace shows a run of it,
or the reference's complete trace shows none (each run's `process_basis` and `deliverable_runs` are in the entry).

It writes `calibration.json` in `-run-dir` and the suite's folder: per case, at the hash its runs record, the no-op
agent's proving checks that held, the reference's state, faults, proving checks and vendor spend, whether the case is
`clean` and why not, and `calibrated` when every case is clean. It prints a table of them, and exits 1 when the suite
isn't calibrated. With `-case`, the suite folder's earlier entries for the other cases are kept; a case
changed since its entry was written counts as not clean. `report` reads the suite's `calibration.json` (`-suite-dir`): with one, report.json says
`calibrated` and the text says when a case of the runs wasn't clean at its hash.

`validate -live -v` also prints the checklist of every case that ran, verified or not, with every judged
assertion's reason, evidence and samples, and each assertion's description where its name shortens it. Text
holding newlines (evidence quoting a reply) stays indented under its label.
