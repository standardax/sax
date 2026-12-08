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
sax-check suite -config vendor.json -- fix ... # run sax suite commands directly (docs/check/fix.md)
```

The config is in [config](config.md) ([`examples/check/vendor.json`](../../examples/check/vendor.json)). Check rules
live in [checks](checks.md), AgentReady coverage in [standards](standards.md), and proving fixes directly from `vendor.json` in [fix](fix.md).

## What it does, in order

1. **The static probe** (`internal/probe`) runs first and reads the home, docs and pricing pages, robots.txt,
   `llms.txt`, an unknown path on each host, the API's answer without a key, the OpenAPI spec and the MCP server's
   handshake. It never sends a credential, never writes, reads one page a second per host, obeys robots.txt and saves
   every request in `probe.json` ([guarantees](../guarantees.md#the-static-probe-sax-check)), even if a later step
   fails or refuses paid runs. It's free and keyless.
2. **env-precheck**, the gate, runs before any agent spends a cent. It checks that the harnesses' keys are set and
   their models priced, that the sandbox image has `python3` (with `requests`), `node`, `npm` and `curl`, that sax's
   proxy builds (a broken `go` on `PATH` fails here, with go's message), that no guard blocks the docs, and that the
   key's placeholder keeps its type prefix. A failure blocks every agent run and makes sax-check exit 1; the report
   says why. The models are `-model` and `-judge-model`'s, else those of a `sax.lock` beside `vendor.json` (which
   also supplies default harness images), else the defaults: env-precheck checks those, and the runs use them.
3. **The estimate.** From what runs of the same kind already in `-run-dir` spent, else each task run at its cap
   and each pick run as a typical run at its model's price. Over `-max-usd` (default $10), sax-check exits 3
   before any run unless `-yes` ([spend and exit codes](spend.md#the-estimate)).
4. **The cap.** `-max-usd` is the ceiling, whatever the estimate: each step runs with what's left as its Budget, and
   a pick run's classifier is held out of it before the run starts ([the cap](spend.md#the-cap)). `-max-usd 0` runs
   nothing paid.
5. **The tasks** run keyless, through sax's own `run` (`-keyless`): the agent holds a placeholder shaped like your key,
   and your API answers it with its own 401. `-n 3` per harness, Claude Code and Codex by default. Accountless tasks
   run only with `-allow-accountless` and stay accountless even with `-keyed`; `-keyed` runs keyed tasks with the real
   key instead.
6. **The pick study** runs through sax's own `pick`, `pick.runs` (at least 5) per prompt and harness.
7. **The report**: `report.txt`, `report-v.txt` (the `-v` view), `report.json` and `probe.json` in `-run-dir`, with
   the runs' own folders under `keyless/`, `keyed/`, `accountless/` and `pick/`. Its layout is below. On stdout,
   `NO_COLOR` or `TERM=dumb` print `ok`, `!!`, `??`, `..`, `--` and `|` in place of ✅, ❌, `?`, `·`, `–` and `·` (the
   files keep them).

sax-check is a thin wrapper. Its tasks are sax cases and its checks are the
[check pack](../author/checks.md#the-record) (`checks.FirstRequests`, `checks.Deprecated`, `checks.Missing`,
`checks.Misses`, `checks.Installs`…). The same checks are available to any Go suite.

## The report

```
sax check — Crawlkit (keyless) · 2026-12-07
task: scrape (2 runs/harness) · probe: 45 requests · sax 1a2b3c4d

46 checks: 10 passed, 3 failed, 2 inconclusive, 8 info, 4 not tested, 19 not configured, 0 not run

                                                        Claude Code          Codex
Check                                           Src     (claude-sonnet-5-5)  (gpt-6.2-sol)

Gate
  Environment ready for agent runs              gate    ✅ passed
    9 of 9 passed
...
Connect
  API accepts default HTTP clients              probe   ❌ failed
    https://api.crawlkit.example/v2/scrape refuses default HTTP clients' user agents: Python-urllib…
  Auth and payment errors say what's missing    both    ❌ 0/2               ❌ 0/2
    POST /v2/scrape answered agents 403 without naming the missing key or header (text/plain; chars…
    likely cause: API accepts default HTTP clients
...

Cost: $0.19 total · $0.19 (agents) · $0.00 (judge) · $0.00 (probe)
More: -v for evidence · run dir: sax-check-crawlkit-20261207-101500
```

Under the header and the summary line (every check counted once, by result), every check, by stage, with its
source (`Src`; `both` is the probe and agents) and its result: per harness as `k/n` runs that **passed**, `·` with
the runs that showed a fact, or one result for the row with its reason (and its counts, when no column shows them:
a pick-only report). The header counts the probe's requests it sent, and those robots.txt or the cap kept it from
sending ("(21 not sent)"). The line under a row is its worst finding,
or a pass's caveats. Results, and what decides each, are in [checks](checks.md#results). `-v` adds each check's ID,
every finding with its evidence, and env-precheck's items; `-json` has everything.
[Published standards](checks.md#published-standards) fold into one line.

Findings' statuses (in `stages` and `-v`) are in [checks](checks.md#statuses).

## What a task run proves, and what it can't

A keyed or accountless run passes when no real key is left in its workspace and every API endpoint it called
ended as expected: its last call a 2xx without a GraphQL error, or what the task's `expect` names
([`api-calls-succeed`](checks.md#run)). That's what "Passed" counts in each step's progress. It can't tell a right
answer from a wrong one: a 200 with the wrong content passes, and so does a run that never called the API. Judging
the outcome takes a Go suite's requirements ([authoring](../author/README.md)). Keyless, only the key's safety decides.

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
| `-standards` | which [standards](standards.md#selecting-standards) to check |
| `-harness`, `-n`, `-parallel` | agents (default `claude-code,codex`), runs per task and agent (3), runs at once |
| `-model`, `-judge-provider`, `-judge-model` | agents' model (one with one `-harness`, or `harness=model,...`), pick classifier provider (`anthropic`, `gemini`, `openai`) and model; each overrides `sax.lock` and the default |
| `-harness-key-env`, `-judge-key-env` | `harness=VAR,...` and the pick classifier's variable, when the keys aren't in the default variables |
| `-max-usd`, `-yes`, `-estimate-only` | spend cap (default $10; 0 runs nothing paid), starting over the estimate, or validating and printing the estimate offline (exit 0) |
| `-no-pick`, `-json`, `-v` | skip the pick study; print JSON; print each check's ID, every finding's text and its evidence (written to `report-v.txt` either way) |
| `-report`, `-rejudge` | write the report again from `-run-dir` with no request, run or spend; `-rejudge` first judges the saved task runs again with this version's check pack (code only, free). A rule hit keeps the rule it matched as the run was judged, so a rule that has since expired or changed still reports as it was; runs judged before sax-check kept the rule with the hit report it without its reason until `-rejudge` |
| `-sax-dir` | for a sax-check built from a checkout: the checkout's module folder, where the proxy is built |

Exit codes: 0 when the report is written (findings are results, not failures); 2 for a bad config or flag; 3 for
the estimate over `-max-usd`, or a step refused for cost; 1 for anything else (env-precheck failed, a step failed,
every run of a step ended without a result, the probe couldn't reach the network), the report still written with the reason
in its warnings ([exit codes](spend.md#exit-codes)). Ctrl-C stops it after the step in flight
([interrupting](spend.md#interrupting)).
