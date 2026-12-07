# sax-check: the check pack from a vendor.json

Read this when you want sax's findings on a product (yours, or one you're assessing with its owner's consent) without
writing a Go suite. `sax-check` reads a `vendor.json`, probes the product's public surfaces, runs agents on its
tasks keyless, runs its pick study, and reports every check it has by stage: **Find, Choose, Sign up, Connect, Run**.
Every check has a result, and every result the evidence it rests on. There are no scores.

```bash
go install ./cmd/sax-check                     # from a sax checkout; github.com/standardax/sax/cmd/sax-check@latest once released
sax-check -config vendor.json                  # probe, keyless runs, pick study; $10 default spend threshold
sax-check -config vendor.json -static-only     # the probe only: no agent, no model spend
sax-check -config vendor.json -json            # the same report as JSON
sax-check -config vendor.json -v               # each check's ID, every finding's text and its evidence
```

The config is in [config](config.md) ([`examples/check/vendor.json`](../../examples/check/vendor.json)). Check rules
live in [checks](checks.md), AgentReady coverage in [standards](standards.md), and the method in [method](../method.md).

## What it does, in order

1. **The static probe** (`internal/probe`) runs first and reads the home, docs and pricing pages, robots.txt,
   `llms.txt`, an unknown path on each host, the API's answer without a key, the OpenAPI spec and the MCP server's
   handshake. It never sends a credential, never writes, reads one page a second per host, obeys robots.txt and saves
   every request in `probe.json` ([guarantees](../guarantees.md#the-static-probe-sax-check)), even if a later step
   fails or refuses paid runs. It's free and keyless.
2. **env-precheck**, the gate, runs before any agent spends a cent. It checks that the harnesses' keys are set and
   their models priced, that the sandbox image has `python3` (with `requests`), `node`, `npm` and `curl`, that no guard
   blocks the docs, and that the key's placeholder keeps its type prefix. A failure blocks every agent run and the
   report says why. A `sax.lock` beside `vendor.json` supplies default harness images, models and the classifier's
   model, which env-precheck and the runs use.
3. **The estimate.** Each task run is counted at its cap (`limits.usd`) and each pick run at $0.30. Over `-max-usd`
   (default $10), sax-check exits 3 before any run unless `-yes`. Each later step, the pick study included, is capped
   at what's left: it runs with that as its suite's Budget, so its runs stop once it's spent (each run's own spend is
   checked after each turn, so the last run can pass it by up to one turn). `-max-usd 0` runs nothing paid. What's
   left counts this invocation's runs only: runs already in a reused `-run-dir` don't count against it. A run whose
   agent, judge or classifier model has no price spent an unknown amount, so no later step starts after it; nor after
   a step that ended abnormally (killed or crashed), whose runs in flight saved nothing. A step skipped because
   `-max-usd` is spent is a warning, and sax-check exits 3.
4. **The tasks** run keyless, through sax's own `run` (`-keyless`): the agent holds a placeholder shaped like your key,
   and your API answers it with its own 401. `-n 3` per harness, Claude Code and Codex by default. Accountless tasks
   run only with `-allow-accountless` and stay accountless even with `-keyed`; `-keyed` runs keyed tasks with the real
   key instead.
5. **The pick study** runs through sax's own `pick`, `pick.runs` (at least 5) per prompt and harness.
6. **The report**: `report.txt`, `report-v.txt` (the `-v` view), `report.json` and `probe.json` in `-run-dir`, with
   the runs' own folders under `keyless/`, `keyed/`, `accountless/` and `pick/`. Its layout is below. On stdout,
   `NO_COLOR` or `TERM=dumb` print `ok`, `!!`, `??`, `..`, `--` and `|` in place of ✅, ❌, `?`, `·`, `–` and `·` (the
   files keep them).

sax-check is a thin wrapper. Its tasks are sax cases and its checks are the
[check pack](../author/checks.md#the-record) (`checks.FirstRequests`, `checks.Deprecated`, `checks.Missing`,
`checks.Misses`, `checks.Installs`…). The same checks are available to any Go suite.

## The report

```
sax check — PostGrid Print & Mail API (keyless) · 2026-12-07
task: postcard (2 runs/harness) · probe: 45 requests · sax 1a2b3c4d

38 checks: 9 passed, 3 failed, 2 inconclusive, 8 info, 3 not tested, 13 not configured, 0 not run

                                                        Claude Code          Codex
Check                                           Src     (claude-sonnet-5-5)  (gpt-6.2-sol)

Gate
  Environment ready for agent runs              gate    ✅ passed
    9 of 9 passed
...
Connect
  API accepts default HTTP clients              probe   ❌ failed
    https://api.postgrid.com/print-mail/v1/postcards refuses default HTTP clients' user agents: Pyt…
  Auth errors name the missing key              both    ❌ 0/2               ❌ 0/2
    POST /print-mail/v1/postcards answered agents 403 without naming the missing key or header (tex…
    likely cause: API accepts default HTTP clients
...
Cost: $0.19 total · $0.19 (agents) · $0.00 (judge) · $0.00 (probe)
More: -v for evidence · run dir: sax-check-postgrid-20261207-101500
```

Under the header and the summary line (every check counted once, by result), every check, by stage, with its
source (`Src`; `both` is the probe and agents) and its result: per harness as `k/n` runs that **passed**, `·` with
the runs that showed a fact, or one result for the row with its reason. The line under a row is its worst finding,
or a pass's caveats. Results, and what decides each, are in [checks](checks.md#results). `-v` adds each check's ID,
every finding with its evidence, and env-precheck's items; `-json` has everything.

Findings' statuses (in `stages` and `-v`) are in [checks](checks.md#statuses).

## What keyless can and can't show

Keyless runs measure what agents choose before your API answers: the base host, the first endpoint, how the key is
sent, the variable it's read from, the first request's body fields, and the docs read before the first call. These
match keyed runs. The version header, other headers a rule names (an `Idempotency-Key`) and the client (SDK, HTTP
library, `curl`) move with the keyless wording itself, so they're reported as Facts, comparable only with keyed runs
of the same wording. Nothing after the first call is
measured: retries, re-uploads and multi-step flows are "Not tested" without `-keyed`
([keyless runs](../author/keyless.md)).

## Peers

`-with-peers` reads each peer's public pages with the same probe (Find and Choose only). Their results are Facts,
for comparison only, and their requests are kept in `peers.json`. sax-check never runs an agent against a peer's API. A peer whose terms bar benchmarking
(`terms_bar_benchmarking`) is skipped with a warning unless you also pass `-allow-barred-peers`.

## Flags

| Flag | Does |
|---|---|
| `-config` | vendor.json (required) |
| `-run-dir` | where everything goes (default `sax-check-<product>-<time>`) |
| `-static-only` | the probe only |
| `-keyed`, `-allow-live` | the real key from `credential.secret` instead (keyless is the default); `-allow-live` for a key marked `live` |
| `-allow-accountless` | run accountless tasks, which make real resources on the vendor's hosts |
| `-with-peers`, `-allow-barred-peers` | probe the peers too |
| `-harness`, `-n`, `-parallel` | agents (default `claude-code,codex`), runs per task and agent (3), runs at once |
| `-harness-key-env`, `-judge-key-env` | `harness=VAR,...` and the pick classifier's variable, when the keys aren't in the default variables |
| `-max-usd`, `-yes` | the cap on what the agent runs spend (default $10; 0 runs nothing paid) and starting over the estimate; `-yes` reaches each step too |
| `-no-pick`, `-json`, `-v` | skip the pick study; print JSON; print each check's ID, every finding's text and its evidence (written to `report-v.txt` either way) |
| `-report`, `-rejudge` | write the report again from `-run-dir` with no request, run or spend; `-rejudge` first judges the saved task runs again with this version's check pack (code only, free). A rule hit keeps the rule it matched as the run was judged, so a rule that has since expired or changed still reports as it was; runs judged before sax-check kept the rule with the hit report it without its reason until `-rejudge` |
| `-sax-dir` | for a sax-check built from a checkout: the checkout's module folder, where the proxy is built |

Exit codes (the same contract as `sax.Main`'s, [exit codes](../run/README.md#exit-codes)): 0 when the report is written
(findings are results, not failures), and for `-h`, which prints the flags to stdout; 2 for a bad config or flag; 3 when the
estimate is over `-max-usd` (nothing runs and no report is written), or a step was refused for cost (the report is
still written); 1 for anything else,
including a step that failed or was interrupted (the report is still written, with the step in its warnings). When
what the runs spent can't be read (an unreadable run folder, or a model with no price), no later step starts, since
what's left of `-max-usd` is unknown. A run folder the report can't read is a warning and exit 1, the runs it could
read reported.

Ctrl-C (or SIGTERM) stops sax-check after the step in flight: that step's runs get SIGTERM and up to three minutes to
tear down and redact, as an interrupted `sax run` does, and no later step starts. A second Ctrl-C ends sax-check at
once; the step in flight still finishes its teardown (on Windows, it's killed).
