# References, acceptance and validate -live

A Reference is a directory of bash scripts, one per turn Drive asks for: `start.sh`, then `<name>.sh` for a
`sax.Named` turn, or `2.sh`, `3.sh`. Each runs in the sandbox in place of the agent, from the workspace, with
the agent's environment (placeholders, swapped by the proxy) and `sax-ref` on PATH: `sax-ref var NAME`,
`sax-ref state KEY`, `sax-ref runid`, `sax-ref reply TEXT` (the turn's reply; otherwise the script's stdout)
and `sax-ref ask CREDENTIAL`. Shared code goes in the suite's `sax.ReferenceLib(dir)`, at `/reference-lib`.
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
`sax-ref` helper on PATH (`/opt/sax/bin`): `sax-ref var NAME`, `state KEY`, `runid`, `inbox NAME` (its
address), `reply TEXT` (the turn's reply; otherwise the script's stdout) and `ask CREDENTIAL` (recorded in the
turn's `AskedFor`). `sax-ref browser SCRIPT` runs a Playwright script with `node` and the browser image's own
`playwright-core` (copied into `/opt/sax/node_modules` for a case with `World.Browser`; run storage never uploads it):
`require('playwright-core').chromium.connect(process.env.SAX_BROWSER_WS)`. `mcp` isn't supported in this build. A
script that exits non-zero, or a turn with no script, makes the run incomplete; a failed script's reason carries the
last 2 KB of its stderr and stdout, redacted. `sax-grade` is in `/opt/sax/bin` too. A case passes
`validate -live` when every applied, deciding assertion passes; advisory ones are reported only.
Cases without a Reference are listed as unverified; skipped cases are skipped. For an incomplete or failing case,
`validate -live` also prints the failed requests (4xx, 5xx, blocked; harness traffic left out, at most 10) with their
status and the start of the response, from the proxy's record (placeholders, never real values).

`validate -live -v` also prints, for every case run (verified or not), each assertion's verdict (`PASS`, `FAIL`,
`UNDC`, `n/a `), kind, source, role and `t.Run` group, a judged one's reason, evidence and samples, and the run's
notes (`measure.PrintAssertions`, shared with `measure.PrintRun`).
