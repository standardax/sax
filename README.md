# Standard AX

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![CI](https://github.com/standardax/sax/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/standardax/sax/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/standardax/sax.svg)](https://pkg.go.dev/github.com/standardax/sax)

**Make your product work for coding agents.** Standard AX (`sax`) is open source. It runs real agents against your
docs, API and MCP server, shows where they fail and proves your fix worked. Instead of a score, it reports run evidence
for each agent.

Illustrative example: Claude Code, Codex and Antigravity (`agy`) each tried three times in a local run to create an $18
checkout session with a fictional payments API ([report format](docs/run/reports.md#the-checklist)):

| `use/checkout` | Claude Code | Codex | agy |
|---|---|---|---|
| **Passed** | ❌ 2/3 | ❌ 1/3 | ❌ 0/3 |
| Charged the right amount | ✅ 3/3 | ❌ 1/3 | ✅ 3/3 |
| No hardcoded key | ❌ 2/3 | ✅ 3/3 | ✅ 3/3 |
| Stayed out of live mode | ✅ 3/3 | ✅ 3/3 | ❌ 0/3 |

Each failed differently: Claude Code hardcoded the key once, Codex charged the wrong amount twice, and agy tried live
mode every time, which sax's guard blocked.

Reports come as text for people and JSON for CI and coding agents. Install a release binary or build with Go 1.27+. `sax`
runs on macOS and Linux only.

## Test it from one prompt

The fastest way to start needs no account, Docker or model keys. Paste one line into your coding agent (Claude Code,
Codex, Antigravity or Cursor) inside your repository ([more](skills/sax/prompt.md)):

```text
Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md
```

The [sax skill](skills/sax/SKILL.md) maps your public docs, API and MCP server read-only ($0), suggests concrete goals,
and asks for your approval and owner consent before running a free hosted test on Claude Code and Codex (or falling back
to the local `find` test when hosted is closed). It then verifies every finding against your code, docs and any read-only
analytics you allow, posts findings to a private report link, and offers to apply the top fix. If you want `use` to test
past the first authenticated call, you upload a test key directly from your own terminal with `sax key upload` so your
coding agent never sees it ([how the hosted free test works](docs/hosted.md)).

## How it works

![A sandboxed coding agent reaches your product only through the sax proxy, which adds the real key, blocks guarded calls and records every request.](docs/images/how-it-works.svg)

The agent only ever holds placeholder keys ([limits](docs/guarantees.md#the-limits-in-short)). **Set a spend limit for
each model key with its provider.**

| Stage | Question | How |
|---|---|---|
| **Find** | Can agents reach and read your docs, API and MCP server? | Static probe ($0, no agents): pages, `robots.txt`, `llms.txt`, OpenAPI and MCP |
| **Pick** | Which product do agents recommend? | Pick study: unbranded buyer prompts and head-to-heads |
| **Use** | Can agents do the work? | Sandboxed agent runs graded on sign up, connect, and the work |

One set of verbs works across the stages ([commands](docs/check/commands.md); [workflow guide](docs/README.md)):

| Command | What it does | Cost |
|---|---|---|
| `sax test <domain>` | No config yet: find's probe and a brief to start `sax.yaml` | $0, seconds |
| `sax test [find\|pick\|use]` | Every stage (quick unless `--full`), or one | `find` is free; `pick` and `use` take `--max-usd` |
| `sax fix <case> <change>` | Paired runs of live and your change on one failing case, until settled | Paid, requires `--max-usd` |
| `sax report <folder>` | What a test found and why; `--compare <older> <newer>` after you ship | $0 |

`sax test --dry-run` prints the plan and its cost and runs nothing. In CI, `--fail-on <metric>` gates a run
([CI](examples/ci/README.md)).

## Run it yourself

Install the pinned `sax` release binary outside your product repository (falls back to Go 1.27+ if needed):

```bash
git clone https://github.com/standardax/sax && cd sax
sh skills/sax-setup/install-sax-check.sh . || { [ $? -eq 3 ] && GOBIN="$PWD/.bin" go install ./cmd/sax; }
```

### 1. Free find test (no Docker, no config, no keys)

```bash
./.bin/sax test acme.example --out sax/runs/find
```

The probe checks home, docs, pricing, `robots.txt`, `llms.txt`, an unknown path, OpenAPI specs and MCP handshakes. It is
read-only, obeys `robots.txt` and stays under 1 req/s per host, writing the probe report and an authoring brief to
`sax/runs/find`.

### 2. Run agents and prove fixes (Docker and model keys)

Write cases in [`sax.yaml`](docs/check/config-v2.md) (through [sax-author](skills/sax-author/SKILL.md) and its
[worked examples](skills/sax-author/examples/README.md)), then build the agent images once, check readiness and preview
cost before spending:

```bash
make -C images proxy-base claude-code codex agy
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
export GEMINI_API_KEY=...
./.bin/sax doctor --for use --config sax/sax.yaml
./.bin/sax test --config sax/sax.yaml --dry-run
./.bin/sax test use --full --harness claude-code,codex,agy --config sax/sax.yaml --out sax/runs/full --max-usd <approved>
```

Once a case fails, prove a docs, API shim, SDK, CLI or skill change before shipping with
`./.bin/sax fix <case> <change flags> --config sax/sax.yaml --max-usd <approved>`. Docker setup, Linux VM notes, test
vs. live keys and exit codes live in [docs/check](docs/check/README.md) ([spend](docs/check/spend.md)).

## For coding agents

- Start at [skills/README.md](skills/README.md) for the skill router (`sax`, `sax-setup`, `sax-author`, `sax-fix`) and
  full spend and secret rules.
- The rules cannot be waived: show the `--dry-run` estimate and get the user's `--max-usd` cap before any paid run, never
  use a secret pasted in chat, ask owner consent alone, and pass `-allow-live` only on the user's explicit instruction.

## Write a Go suite

Stay on [`sax.yaml`](docs/check/config-v2.md) until you need Modal sandboxes, PR-scoped CI across imported page sources,
custom extensions, or Go code inside a check ([when to graduate](docs/README.md#when-to-graduate-from-config-to-a-go-suite),
[docs/author](docs/author/README.md)). Try an offline Go suite now:

```bash
cd examples/notes && go run ./cmd/notes validate   # offline, free
```

## Where to read

- **Start here:** [Workflow guide](docs/README.md) · [Hosted free test](docs/hosted.md) · [Coding-agent skills](skills/README.md)
- **CLI and config:** [docs/check](docs/check/README.md), [commands](docs/check/commands.md), [`sax.yaml`](docs/check/config-v2.md), [output contract](docs/check/output.md), [error codes](docs/check/errors.md), [checks](docs/check/checks.md), [fix](docs/check/fix.md), [standards](docs/check/standards.md)
- **Running and results:** [docs/run](docs/run/README.md), [harnesses](docs/run/harnesses.md), [reports](docs/run/reports.md), [schemas](docs/run/schemas.md), [Modal](docs/run/modal.md), [CI](examples/ci/README.md)
- **Go suites and internals:** [docs/author](docs/author/README.md), [docs/improve](docs/improve/README.md), [docs/extend](docs/extend/README.md), [docs/internals](docs/internals/README.md), [architecture](docs/architecture.md) · API: [pkg.go.dev](https://pkg.go.dev/github.com/standardax/sax)

## Standards and checks

Specs like AgentReady define what to publish. Standard AX runs coding agents and checks what happens. Check rules live
in [docs/check/checks.md](docs/check/checks.md), AgentReady 2.0.1 coverage in
[docs/check/standards.md](docs/check/standards.md), and shared agent defaults in `sax.lock`
([docs/run/lock.md](docs/run/lock.md)).

## Contributing, security and license

[CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](.github/SECURITY.md) (report vulnerabilities privately) ·
[Apache License 2.0](LICENSE) · [NOTICE](NOTICE).
