![Standard AX (sax): open-source testing for coding agents across Find, Pick, and Use](docs/images/banner.svg)

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![CI](https://github.com/standardax/sax/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/standardax/sax/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/standardax/sax)](https://github.com/standardax/sax/releases)
[![Go Reference](https://pkg.go.dev/badge/github.com/standardax/sax.svg)](https://pkg.go.dev/github.com/standardax/sax)

[Quickstart](#quickstart) · [How it works](#how-it-works) · [Commands](#commands) · [Run it yourself](#run-it-yourself) · [Harnesses](#harnesses-and-environments) · [Documentation](#documentation)

**Test whether Claude Code, Codex and other coding agents can use your API, docs and MCP server.** Standard AX (`sax`) is an open-source eval tool for products that developers use through coding agents. It gives real agents real tasks, checks the result, and shows where each one got stuck. Then it reruns a task with and without your fix, so you can see whether the fix helped.

New to this? Read [How to test whether Claude Code and Codex can use your API](docs/test-your-api-with-coding-agents.md).

![Illustrative sax report and fix proof on a fictional payments API](docs/images/report-preview.svg)

In the fictional `acme.example` checkout example above ([report format](docs/run/reports.md#the-checklist)), each agent failed differently across three local runs: Claude Code hardcoded the key once (`2/3`), Codex charged the wrong amount twice (`1/3`), and Antigravity (`agy`) tried live mode on all three runs (`0/3`), which sax's guard blocked. Running `sax fix` on Antigravity against a candidate docs fix proves the change across paired runs (`0/8` to `8/8`, settled `BETTER`). Reports come as text for people and JSON for CI and coding agents.

## Quickstart

Start with a free initial hosted test (no account, Docker, or model keys). Paste one line into your coding agent inside your repository ([more prompt variants](skills/sax/prompt.md)):

```text
Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md
```

![Four-step hosted test flow from prompt to verified report and top fix](docs/images/self-serve-flow.svg)

To test authenticated `use` calls, upload a test key from your own terminal with `sax key upload` so your coding agent never sees it. If hosted is closed, rate-limited or unreachable, the [sax skill](skills/sax/SKILL.md) falls back to the local `find` test ([how the hosted test works](docs/hosted.md)).

### Choose your path

| Path | Best for | Setup | Cost |
|---|---|---|---|
| **[Hosted service](#quickstart)** | Fast baseline from inside your repo | Paste one prompt in your coding agent | Free initial test; paid ongoing |
| **[Local CLI (`sax.yaml`)](#run-it-yourself)** | Full cases, CI gates, and `sax fix` proofs | Release binary (Docker for `use`) | `find` is `$0`; model API keys for `pick`/`use` |
| **[Go suite (`sax.Main`)](#write-a-go-suite)** | Modal sandboxes, PR-scoped CI, custom checks | Go 1.27+ | Offline `validate` is `$0`; model API keys for runs |

## How it works

![A sandboxed coding agent reaches your product through the sax proxy, which injects the real key, enforces configured guards, and records HTTP and MCP calls](docs/images/how-it-works.svg)

> [!IMPORTANT]
> Sandboxed agents receive placeholder keys by default ([limits and exceptions](docs/guarantees.md#the-limits-in-short)). **Set a spend limit for each model key with its provider** before running local paid tests.

| Stage | Question | How |
|---|---|---|
| **Find** | Can agents reach and read your docs, API, and MCP server? | Static probe (`$0`, no agents): pages, `robots.txt`, `llms.txt`, OpenAPI, and MCP (with `--mcp <url>`) |
| **Pick** | Which product do agents recommend? | Pick study: unbranded buyer prompts and head-to-heads |
| **Use** | Can agents complete the work? | Sandboxed agent runs graded on sign up, connect, and task outcomes |

## Commands

One set of verbs works across every stage ([command reference](docs/check/commands.md), [workflow guide](docs/README.md)):

| Command | What it does | Cost |
|---|---|---|
| `sax test <domain>` | Zero-config `find` probe plus an authoring brief for `sax.yaml` | `$0`, seconds |
| `sax test [find\|pick\|use]` | `find` plus a quick `use` run (`--full` for every case), or one stage (`pick` runs via `sax test pick`) | `find` is `$0`; `pick` and `use` take `--max-usd` |
| `sax fix <case> <change>` | Paired live-vs-change runs on one failing case until settled | Paid, requires `--max-usd` |
| `sax report <folder>` | Print findings and failure reasons; `--compare <older> <newer>` diffs two runs | `$0` |
| `sax doctor` / `sax key upload` | Check local prerequisites / seal a test key into a hosted run from your terminal | `$0` |

Add `--dry-run` to any paid command to print its plan and cost estimate without spending. In CI, gate builds with `--fail-on` such as `--fail-on use.fail_rate:max=20%` ([thresholds for CI](docs/check/commands.md#thresholds-for-ci)).

## Run it yourself

Install the pinned `sax` release binary outside your product repository (falls back to Go 1.27+ if needed; macOS and Linux only):

```bash
git clone https://github.com/standardax/sax && cd sax
sh skills/sax-setup/install-sax-check.sh . || { [ $? -eq 3 ] && GOBIN="$PWD/.bin" go install ./cmd/sax; }
```

### 1. Free find test

Needs only the `sax` binary (no Docker or keys):

```bash
./.bin/sax test <domain> --out sax/runs/find
```

The probe checks home, docs, pricing, `robots.txt`, `llms.txt`, an unknown path, OpenAPI specs, and, given `--mcp <url>`, MCP handshakes. It is read-only, obeys `robots.txt`, and stays under 1 req/s per host.

### 2. Run agents and prove fixes

Write cases in [`sax.yaml`](docs/check/config-v2.md) using [sax-author](skills/sax-author/SKILL.md) and its [worked examples](skills/sax-author/examples/README.md). Build the agent images once, check readiness, and preview cost on the exact command before spending:

```bash
make -C images proxy-base claude-code codex agy
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
export GEMINI_API_KEY=...
./.bin/sax doctor --for use --config sax/sax.yaml
./.bin/sax test use --full --harness claude-code,codex,agy --config sax/sax.yaml --dry-run
./.bin/sax test use --full --harness claude-code,codex,agy --config sax/sax.yaml --out sax/runs/full --max-usd <approved>
```

Once a case fails, prove a docs, API shim, SDK, CLI, or skill change before shipping:

```bash
./.bin/sax fix <case> <change flags> --config sax/sax.yaml --max-usd <approved>
```

Docker setup, Linux VM notes, test vs. live keys, and exit codes live in [docs/check](docs/check/README.md) and [spend](docs/check/spend.md).

## Harnesses and environments

| Layer | Supported | Details |
|---|---|---|
| **Tested harnesses** | Claude Code (`claude-code`), Codex (`codex`), Antigravity (`agy`) | [harnesses](docs/run/harnesses.md) · pinned versions in `sax.lock` ([lock](docs/run/lock.md)) |
| **Agents running the skill** | Claude Code, Codex, Antigravity, Cursor | [skills/README.md](skills/README.md) |
| **Sandboxes** | Local Docker, Linux VM, Modal (Go suites) | [Docker & VM](docs/check/README.md) · [Modal](docs/run/modal.md) |
| **Host OS & build** | macOS and Linux (release binary or Go 1.27+) | [release binaries](docs/README.md#release-binaries) |

## For coding agents

- Start at [skills/README.md](skills/README.md) for the skill router (`sax`, `sax-setup`, `sax-author`, `sax-fix`) and full spend and secret rules.
- Non-waivable rules: show the `--dry-run` estimate and get the user's `--max-usd` cap before any paid run, never use a secret pasted in chat, ask owner consent alone, and pass `-allow-live` only on the user's explicit instruction.

## Write a Go suite

Stay on [`sax.yaml`](docs/check/config-v2.md) until you need Modal sandboxes, PR-scoped CI across imported page sources, or Go code inside a check ([when to graduate](docs/README.md#when-to-graduate-from-config-to-a-go-suite), [docs/author](docs/author/README.md)). Try an offline Go suite now:

```bash
cd examples/notes && go run ./cmd/notes validate   # offline, free
```

## Documentation

| Goal | Start here | Reference |
|---|---|---|
| **Get started** | [Workflow guide](docs/README.md) | [Test your API with coding agents](docs/test-your-api-with-coding-agents.md) · [Hosted free test](docs/hosted.md) · [Coding-agent skills](skills/README.md) · [Prompt variants](skills/sax/prompt.md) |
| **Configure & run CLI** | [docs/check](docs/check/README.md) | [Commands](docs/check/commands.md) · [`sax.yaml`](docs/check/config-v2.md) · [Output contract](docs/check/output.md) · [Error codes](docs/check/errors.md) · [Checks](docs/check/checks.md) · [Fix](docs/check/fix.md) · [Standards](docs/check/standards.md) |
| **Read reports & CI** | [docs/run](docs/run/README.md) | [Harnesses](docs/run/harnesses.md) · [Reports](docs/run/reports.md) · [Schemas](docs/run/schemas.md) · [Modal](docs/run/modal.md) · [CI](examples/ci/README.md) |
| **Build suites & internals** | [docs/author](docs/author/README.md) | [Improve](docs/improve/README.md) · [Extend](docs/extend/README.md) · [Internals](docs/internals/README.md) · [Architecture](docs/architecture.md) · [pkg.go.dev](https://pkg.go.dev/github.com/standardax/sax) |

Specs like AgentReady define what to publish; Standard AX runs coding agents and checks what happens ([checks](docs/check/checks.md), [AgentReady 2.0.1 coverage](docs/check/standards.md)).

## Contributing, security, and license

[CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](.github/SECURITY.md) (report vulnerabilities privately) · [Apache License 2.0](LICENSE) · [NOTICE](NOTICE)
