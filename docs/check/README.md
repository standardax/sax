# sax-check: the check pack from a vendor.json

Read this to measure a product from `vendor.json` without writing Go: the free probe on any public site, agent runs on yours or with its owner's consent ([how `sax-check`'s commands and Go suites fit together](../README.md)). `sax-check` probes public surfaces, runs keyless or keyed tasks and pick studies, and reports every check by stage (**Find, Choose, Sign up, Connect, Run**) with quoted evidence and no scores.

```bash
sh skills/sax-setup/install-sax-check.sh .       # in a checkout: the pinned release binary
./.bin/sax-check -config vendor.json -static-only # free probe
./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd <approved>  # probe, keyless runs, pick
./.bin/sax-check -config vendor.json -keyed -run-dir runs/keyed -max-usd <approved>  # with credential.secret
./.bin/sax-check suite -config vendor.json -mode keyed -- fix ...    # prove fixes (docs/check/fix.md)
```

For agent runs, build images (`make -C images proxy-base claude-code codex agy`), export model keys (`ANTHROPIC_API_KEY`, `CODEX_API_KEY`, `GEMINI_API_KEY`; see [choosing harnesses](harnesses.md) when you hold fewer), and pass `-sax-dir <sax>` when running outside the checkout ([release binaries](../README.md#release-binaries) don't). On Linux, if a coding agent drives sax or the Docker socket says "permission denied", point `DOCKER_HOST` at a [local VM](../run/local-vm.md) rather than join the `docker` group, or at [remote Docker](../run/remote-docker.md); Podman isn't supported. Config schema: [config](config.md) ([`examples/check/vendor.json`](../../examples/check/vendor.json)). Check rules: [checks](checks.md). AgentReady coverage: [standards](standards.md). Fixes: [fix](fix.md). Crawl: [crawl](crawl.md). Commands: [commands](commands.md).

## What it does, in order

1. **The static probe** (`internal/probe`) runs first and reads the home, docs and pricing pages, robots.txt,
   `llms.txt`, an unknown path on each host, the API's answer without a key, the OpenAPI spec and the MCP server's
   handshake. It never sends a credential, never writes, reads one page a second per host, obeys robots.txt and saves
   every request in `probe.json` ([guarantees](../guarantees.md#the-static-probe-sax-check)), even if a later step
   fails or refuses paid runs. Free and keyless.
2. **env-precheck**, the gate, runs before any agent spends. It checks that each selected harness's key is set
   ([choosing harnesses](harnesses.md)) and its model priced, that the sandbox image has `python3`
   (with `requests`), `node`, `npm` and `curl`, that sax's proxy builds, that no guard blocks the docs, and that the
   key's placeholder keeps its type prefix. A failure blocks every agent run and makes sax-check exit 1; the report
   says why. Models come from `-model`/`-classifier-model`, else `sax.lock` beside `vendor.json` (which also pins default
   images), else built-in defaults.
3. **The estimate.** From what runs of the same kind already in `-run-dir` spent, else each run as a typical
   run at its model's price (a task run never above its cap). Over `-max-usd` (default $10), sax-check exits 3
   before any run unless `-yes` ([spend and exit codes](spend.md#the-estimate)).
4. **The cap.** `-max-usd` is the ceiling, whatever the estimate: each step runs with what's left as its Budget, and
   a pick run's classifier is held out of it before the run starts ([the cap](spend.md#the-cap)). `-max-usd 0` runs
   nothing paid.
5. **The tasks** run keyless, through sax's `run` (`-keyless`): the agent holds a placeholder shaped like your key,
   and your API answers it with its own 401. `-n 3` per harness, Claude Code, Codex and agy by default, each whose key is set.
   Accountless tasks run only with `-allow-accountless` and stay accountless even with `-keyed`; `-keyed`
   runs keyed tasks with the real key instead.
6. **The pick study** runs sax's `pick`, `pick.runs` (5+) per prompt and harness, only if
   [`pick`](config.md#the-pick-study-and-peers) is set and `-no-pick` isn't (no `pick`: Not configured).
7. **The report**: `report.txt`, `report-v.txt` (the `-v` view), `report.json` and `probe.json` in `-run-dir`, with
   the runs' folders under `keyless/`, `keyed/`, `accountless/` and `pick/`. On stdout,
   `NO_COLOR` or `TERM=dumb` print `ok`, `!!`, `??`, `..`, `--` and `|` in place of ✅, ❌, `?`, `·`, `–` and `·` (the
   files keep them).

sax-check's tasks are sax cases and its checks the [check pack](../author/checks.md#the-record), for any Go suite.

## The report

```
sax check — Crawlkit (probe + keyless tasks) · 2026-12-07
task: scrape (2 runs/harness) · probe: 45 requests · sax 1a2b3c4d

50 checks: 11 passed, 3 failed, 2 inconclusive, 8 info, 7 not tested, 19 not configured, 0 not run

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

The [summary](../run/results.md#the-summary)'s brief, then the summary line (each check counted once, by result) and every check, by stage, with its
source (`Src`; `both` is the probe and agents) and its result: per harness as `k/n` runs that **passed**, `·` with
the runs that showed a fact, or one result for the row with its reason. The line under a row is its worst finding,
or a pass's caveats. Results, and what decides each, are in [checks](checks.md#results). `-v` adds each check's ID,
every finding with evidence, and env-precheck's items; `-json` has everything.
[Published standards](checks.md#published-standards) fold into one line.

Findings' statuses (`stages`, `-v`): [checks](checks.md#statuses).

## What a task run proves, and what it can't

A keyed or accountless run passes when no real key is left in its workspace, the API answered at least one of its
calls, and every API endpoint it called ended as expected: its last call a 2xx without a GraphQL error, or what the
task's `expect` names ([`api-calls-succeed`](checks.md#run)). That's what "Passed" counts in each step's progress.
Without an [outcome check](config.md#outcome-checks) on the program's output, a 200 with the wrong content passes. Keyless,
only the key's safety decides. For the vendor's state, MCP, OAuth or fixtures, write cases as [config](config-v2.md); Modal or custom extensions need Go
([when to graduate](../README.md#when-to-graduate-from-config-to-a-go-suite)).

## What keyless can and can't show

Keyless runs measure what agents choose before your API answers: the base host, the first endpoint, how the key is
sent, the variable it's read from, the first request's body fields, and the docs read before the first call. These
match keyed runs. The version header, other headers a rule names and the client (SDK, HTTP
library, `curl`) move with the keyless wording, so they're Facts, comparable only with keyed runs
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
| `-static-only` | the probe only (`discover probe`) |
| `-keyed`, `-allow-live`, `-live-notice` | the real key (`credential.secret`); a `live` key's [permission and notice](config.md#the-key) |
| `-allow-accountless` | run accountless tasks (they make real resources) |
| `-with-peers`, `-allow-barred-peers`, `-probe-timeout` | probe peers; [deadline](spend.md#exit-codes) |
| `-standards` | which [standards](standards.md#selecting-standards) to check |
| `-harness`, `-n`, `-parallel` | agents ([default](harnesses.md): each of `claude-code,codex,agy` whose key is set), runs per task and agent (3), runs at once |
| `-model`, `-classifier-provider`, `-classifier-model` | agents' model (one with one `-harness`, or `harness=model,...`), pick classifier provider (`anthropic`, `gemini`, `openai`) and model; each overrides `sax.lock` and the default |
| `-harness-key-env`, `-classifier-key-env` | `harness=VAR,...` and the pick classifier's variable, when not the default ones |
| `-outcome-judge-provider`, `-outcome-judge-model`, `-outcome-judge-key-env` | [outcome judge](config.md#a-judged-outcome) |
| `-max-usd`, `-yes`, `-estimate-only`, `-plan` | spend cap (default $10; 0: nothing paid), starting over the estimate, printing it offline, or [a plan's cap](spend.md#a-plans-cap) |
| `-no-pick`, `-json`, `-v` | skip the pick study; print JSON; print each check's ID and every finding with its evidence (`report-v.txt` either way) |
| `-report`, `-rejudge` | rewrite the report from `-run-dir`, offline (`report rebuild`); `-rejudge` first judges saved runs again with this version's checks ([rule hits](checks.md#run)) |
| `-locks` | tasks' `exclusive` [locker](../extend/storage.md#a-lock-hook) |
| `-sax-dir`, `-version` | a checkout's module folder, where a sax-check built from it builds the proxy; print the version and commit |
| `-inventory` | a [site inventory](crawl.md#in-the-report) (default: `-run-dir`'s) |

Exit codes: 0 when the report is written; 2 for a bad config or flag; 3 for the estimate over
`-max-usd`, or a step refused for cost; 1 for anything else (a hard check the probe's deadline left Not tested too),
the reason in the report's warnings, unless no harness has its key ([exit codes](spend.md#exit-codes)). Ctrl-C stops it after the step in flight
([interrupting](spend.md#interrupting)).

## Use it in CI

[`examples/ci/sax-check.yml`](../../examples/ci/sax-check.yml) runs the free probe after deployments and daily, and
the capped full check weekly, each posting its report. Findings never fail it; a `jq` step over `report.json` fails
the probe's job on a failing hard blocker ([walkthrough](../../examples/ci/README.md#a-vendorjson-sax-check)).
