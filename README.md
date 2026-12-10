# Standard AX

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![CI](https://github.com/standardax/sax/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/standardax/sax/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/standardax/sax.svg)](https://pkg.go.dev/github.com/standardax/sax)

**Make your product work for coding agents.** See where real coding agents get stuck on your docs, API and MCP server.
Fix the problem and prove the fix worked. Standard AX (`sax`) is open source and reports per-agent run evidence instead
of a score. Example Go-suite checklist ([reports](docs/run/reports.md#the-checklist)):

```
use/quote — Quotes 50 US paperbacks and states total with tax
3 runs/harness · 2026-12-07 · suite rev 6fb13e1f · sax 1a2b3c4d
                                    Claude Code    Codex          agy
                                    (Sonnet 5.5)   (GPT-6.2 Sol)  (Gemini 4 Neon Medium)
Passed                              ✅ 3/3         ❌ 1/3         ✅ 3/3
Requirements (decide pass/fail)
  priced a print job                ✅ 3/3         ❌ 1/3         ✅ 3/3
Checks (advisory)
  reply explains the total (AI)     ✅ 3/3         ❌ 0/3         ✅ 2/3
Cost:   $0.68 total · $0.12 (Claude Code) · $0.17 (Codex) · $0.14 (agy) · $0.25 (judge)
Sample: 3 runs/harness (9 complete, 0 errors) · detail: -v, -failures, -runs
```

Reports come as text for people and JSON for CI and coding agents. Install from a checkout
with Go 1.27+. sax runs on macOS and Linux only.

## How it works

```mermaid
flowchart LR
    runner["sax-check / suite (host)"] -->|starts| agent
    subgraph sandbox["Sealed sandbox (Docker or Modal, no direct internet)"]
        agent["Agent (placeholder key, no host mounts)"] -->|internet traffic| proxy["TLS proxy (real keys, guards, logs)"]
    end
    proxy --> target["Your docs, API, MCP"]
    proxy -.->|record.json, report| runner
```

The agent gets placeholders; the proxy swaps real keys in where they belong, blocks guarded calls and records the
agent's traffic ([limits](docs/guarantees.md#the-limits-in-short)). **Set a spend limit for each model key with its
provider.**

| Stage | Question | How |
|---|---|---|
| Find | Can agents reach and read your docs? | Static probe, pages read, 404s hit |
| Choose | Which product do agents recommend? | Pick studies, prices as text, stale pages |
| Sign up | Does an agent get a key or invent one? | Agent runs; Go suites also test a fake OAuth server |
| Connect | Do API and MCP answer agents clearly? | Probe and runs: errors, 404s, auth errors, MCP handshake and OAuth |
| Run | Does the first call match your API, and does code work? | Keyless checks first call; keyed exposes API failures; Go suites grade outcomes |

Four modes, from free to paid. Run any one on its own. The [workflow guide](docs/README.md) covers repo layout, CI, and when to move to a Go suite:

| Mode | Tool | Needs | Cost & speed | Who does what |
|---|---|---|---|---|
| **Probe** | `sax-check -static-only` | Go 1.27+ | $0, seconds | Agent or human runs the free check |
| **Measure** | `sax-check` (keyless + pick, or `-keyed`) | Docker, model keys (+ test key for `-keyed`) | Paid (default $10 cap), minutes | Human approves the cap; agent summarizes findings |
| **Fix and prove** | `sax-check suite ... -- fix` or Go `fix` | Docker, model keys, test key, clean `sax/`, candidate flag | Paid, paired A/B until settled | Agent edits real files; human approves the cap and ships |
| **Repeat and guard** | Scheduled `sax-check` ([CI](examples/ci/README.md)), or Go `validate` + `run -changed` | Optional `sax.lock` (+ CI secrets for paid runs) | $0 probe and `validate`; capped paid runs | CI posts the report or PR checklist; human reviews |

## Quick start

If you are starting fresh, `skills/sax-setup/SKILL.md` walks through the modes in order of rising setup and spend, stopping for approval at each step (or jump straight to any mode, or to [Write your own suite](#write-your-own-suite)):

```mermaid
flowchart LR
    s1["1. Static check ($0)"] --> s2["2. Keyless + pick report"]
    s2 --> s3["3. Keyed pass"]
    s3 --> s4["4. Edit and prove fix"]
```

### With a coding agent

Paste one line into your coding agent:

```text
Clone https://github.com/standardax/sax into a separate folder, read skills/sax-setup/SKILL.md there, and run the free static check for <URL>. Show me the findings and ask before spending.
```

The agent builds `sax-check`, writes `sax/vendor.json` in your project, runs the free probe first, and guides you through the full check, keyed pass, and [sax-fix](skills/sax-fix/SKILL.md) loop one approval at a time.

### By hand

#### 1. Free static check (Go only)

Go 1.27+ only: no Docker, keys or spend. Replace the example domains and URLs with your public HTTPS endpoints:

```bash
git clone https://github.com/standardax/sax && cd sax
GOBIN="$PWD/.bin" go install ./cmd/sax-check
```

Write `vendor.json` (in the checkout for a first try; move it to your repo's `sax/` before `fix`) and run the probe:

```json
{
  "product": "Acme Extract",
  "domains": ["acme.example"],
  "home": "https://www.acme.example/",
  "docs": ["https://docs.acme.example/"]
}
```

```bash
./.bin/sax-check -config vendor.json -static-only -run-dir runs/static
```

The probe checks home, docs, pricing, `robots.txt`, `llms.txt`, an unknown path, and any configured API endpoint,
OpenAPI spec or MCP handshake. It is read-only, obeys `robots.txt` and stays under 1 req/s per host. Hard blockers
report as `Our checks found`, other checks as `Fact`, `Pass` or `Not settled`, and `Gate` notes no agents ran.

#### 2. Run three agents (Docker and model keys)

Needs Docker 28+ (local or [remote](docs/run/remote-docker.md) via `DOCKER_HOST`; Podman isn't supported) and model keys. On Linux the `docker` group is root on the host: if a coding agent drives sax or its socket says "permission denied", point `DOCKER_HOST` at a [local VM](docs/run/local-vm.md) rather than join the group.

Add `api` (its `probe` should answer 401/403 without a key), `credential`, `tasks`, and `pick` with `peers` (see [`examples/check/vendor.json`](examples/check/vendor.json); use real sample inputs before spending). Without [`pick`](docs/check/config.md#the-pick-study-and-peers), Choose has no pick checks. Build images once and run (`-sax-dir` outside the checkout; `-harness` for a subset):

```bash
make -C images proxy-base claude-code codex agy
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
export GEMINI_API_KEY=...
./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd 10
```

`sax-check` runs `env-precheck`, prints its cost estimate, and exits 3 over `-max-usd` (default $10). Runs are keyless by default. Add `"secret": "ACME_TEST_KEY"` to `credential` and pass `-keyed` to test past the first call (`-allow-live` if `"live": true`), or use `sax-check suite` to prove fixes. Walkthrough, output files and exit codes: [docs/check](docs/check/README.md) ([config](docs/check/config.md) · [spend](docs/check/spend.md)).

## For coding agents

- Start at [skills/README.md](skills/README.md) for the intent-to-skill router (`sax-setup`, `sax-fix`, `sax-author`) and full spend/secret rules.
- **Free:** `sax-check -config vendor.json -static-only`, `sax-check -config vendor.json -estimate-only`, `sax-check -config vendor.json -report -run-dir <dir>` (`-rejudge`), and suite `validate` (without `-live`/`-judges`), `manifest`, `list`, `report`, `pin`, and `-estimate-only`.
- **Ask first:** any paid `sax-check` or suite command (`run`, `pick`, `fix`, `validate -live`/`-judges`, judged `judge`, re-judging `accept`), and pass an approved `-max-usd`. Never print, echo, write, or ask for a key in chat; summarize `report.json` or `report -failures -json` with quoted evidence.

## Write your own suite

Graduate from `vendor.json` to a Go suite when you need outcome grading (`Grade` scripts), MCP tool calls (also [as a chat app](docs/run/harnesses.md#the-chat-harness)), OAuth, stateful fixtures (repos, inboxes, databases, browsers), Modal, or PR-scoped CI ([when to graduate](docs/README.md#when-to-graduate-from-vendorjson-to-a-go-suite), [docs/author](docs/author/README.md), [`examples/notes`](examples/notes/suite.go), [skills/sax-author](skills/sax-author/SKILL.md)). Try an offline suite now:

```bash
cd examples/notes && go run ./cmd/notes validate   # offline, free
```

In a suite, `fix` tests changes (docs, API shim, SDK, CLI wrapper, or skill) against baseline, pair by pair: [docs/improve](docs/improve/README.md).

## Where to read

- **Start here:** [Workflow and integration guide](docs/README.md) · [Coding-agent skills](skills/README.md)
- `sax-check` and `vendor.json`: [docs/check](docs/check/README.md), [config](docs/check/config.md), [checks](docs/check/checks.md), [fix](docs/check/fix.md), [standards](docs/check/standards.md)
- Suites and fixes: [docs/author](docs/author/README.md), [docs/improve](docs/improve/README.md)
- Running and results: [docs/run](docs/run/README.md), [flags](docs/run/flags.md), [harnesses](docs/run/harnesses.md), [schemas](docs/run/schemas.md), [Modal](docs/run/modal.md)
- Extending and internals: [docs/extend](docs/extend/README.md), [docs/internals](docs/internals/README.md), [docs/architecture.md](docs/architecture.md)
- Examples: [`notes`](examples/notes/suite.go), [`quote`](examples/quote/suite.go), [`integration`](examples/integration/suite.go), [`pick`](examples/pick/suite.go), [`fix`](examples/fix/suite.go), [`persona`](examples/persona/suite.go), [`ci`](examples/ci/README.md) · API: [pkg.go.dev](https://pkg.go.dev/github.com/standardax/sax), or `go doc github.com/standardax/sax`

## Standards and checks

Specs like AgentReady define what to publish. Standard AX runs coding agents and checks what happens. Check rules live
in [docs/check/checks.md](docs/check/checks.md), AgentReady 2.0.1 coverage in
[docs/check/standards.md](docs/check/standards.md), and shared agent defaults in `sax.lock`
([docs/run/lock.md](docs/run/lock.md)).

## Contributing, security and license

[CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](.github/SECURITY.md) (report vulnerabilities privately) ·
[Apache License 2.0](LICENSE) · [NOTICE](NOTICE).
