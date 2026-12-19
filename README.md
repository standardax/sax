# Standard AX

[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![CI](https://github.com/standardax/sax/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/standardax/sax/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/standardax/sax.svg)](https://pkg.go.dev/github.com/standardax/sax)

**Make your product work for coding agents.** Standard AX (`sax`) is open source. It runs real agents against your
docs, API and MCP server, shows where they fail and proves your fix worked. Instead of a score, it reports run evidence
for each agent.

Illustrative example: Claude Code, Codex and Antigravity (`agy`) each tried three times to create an $18 checkout
session with Acme Pay, the made-up vendor in [examples/config](examples/config/vendor.json)
([report format](docs/run/reports.md#the-checklist)):

| `use/checkout` | Claude Code | Codex | agy |
|---|---|---|---|
| **Passed** | ❌ 2/3 | ❌ 1/3 | ❌ 0/3 |
| Charged the right amount | ✅ 3/3 | ❌ 1/3 | ✅ 3/3 |
| No hardcoded key | ❌ 2/3 | ✅ 3/3 | ✅ 3/3 |
| Stayed out of live mode | ✅ 3/3 | ✅ 3/3 | ❌ 0/3 |

Each failed differently: Claude Code hardcoded the key once, Codex charged the wrong amount twice, and agy tried live
mode every time, which sax's guard blocked.

Reports come as text for people and JSON for CI and coding agents. Install a release binary
or build with Go 1.27+. sax runs on macOS and Linux only.

## How it works

![A sandboxed coding agent reaches your product only through the sax proxy, which adds the real key, blocks guarded calls and records every request.](docs/images/how-it-works.svg)

The agent only ever holds placeholder keys ([limits](docs/guarantees.md#the-limits-in-short)). **Set a spend limit for each model key with its
provider.**

| Stage | Question | How |
|---|---|---|
| **Find** | Can agents reach and read your docs, API and MCP server? | The static probe (free, no agents): pages, `robots.txt`, `llms.txt`, OpenAPI, MCP; with a pick study, how often unbranded answers name you |
| **Pick** | Which product do agents recommend? | The pick study: open prompts and head-to-heads |
| **Use** | Can agents do the work? | Agent runs, reported as sign up (a key, or an invented one), connect (API and MCP answers, auth errors) and the work (does the call match your API, and does the code work) |

One set of verbs works across the stages ([commands](docs/check/commands.md); the [workflow guide](docs/README.md) covers repo layout, CI, and when to move to a Go suite):

| Command | What it does | Cost |
|---|---|---|
| `sax test <domain>` | No config yet: find's probe and a brief to start `sax.yaml` | $0, seconds |
| `sax test [find\|pick\|use]` | Every stage (quick unless `--full`), or one | find is free; pick and use are capped by `--max-usd`, which a person approves |
| `sax fix <case> <change>` | Paired runs of live and your change on one failing case, until settled | Paid, capped |
| `sax report <folder>` | What a test found, and why; `--compare <older> <newer>` after you ship | $0 |

`sax test --dry-run` prints the plan and its cost and runs nothing. In CI, `--fail-on <metric>` gates a run ([CI](examples/ci/README.md)).

## Quick start

Starting fresh? The `sax` skill ([skills/sax/SKILL.md](skills/sax/SKILL.md)) guides your coding agent one approval at a time (or run by hand below, or [write your own config](#write-your-own-config)):

1. **Map and pick goals ($0):** read-only check of docs, API and MCP, with product/business goal suggestions.
2. **Free test ($0, no account):** hosted `find`, `pick` and `use` (falls back to the local `find` brief if hosted isn't open).
3. **Report and top fix:** findings verified against code and docs, ranked by impact.
4. **Fix and verify:** apply the top fix, prove `use` with `sax fix` or `re-check` `find`/`pick` once live, or run locally ([sax-setup](skills/sax-setup/SKILL.md) + [sax-author](skills/sax-author/SKILL.md) for `sax.yaml`, [sax-fix](skills/sax-fix/SKILL.md)).

### With a coding agent

Paste one line into your coding agent inside your repo ([more](skills/sax/prompt.md)):

```text
Test my product with Standard AX: https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md
```

It infers your URL (or add it outside your repo), suggests goals, runs the free test and reports the top fix — asking before writing or spending. Local runs hand off to [sax-setup](skills/sax-setup/SKILL.md) and [sax-author](skills/sax-author/SKILL.md).

### By hand

#### 1. Free static check (no Docker or keys)

No spend. Replace the example domains and URLs with your public HTTPS endpoints:

```bash
git clone https://github.com/standardax/sax && cd sax
sh skills/sax-setup/install-sax-check.sh . || { [ $? -eq 3 ] && GOBIN="$PWD/.bin" go install ./cmd/sax-check; }  # release binary, else Go 1.27+
```

The checkout pins a release binary, `sax-check`, which takes the older command forms shown below ([commands](docs/check/commands.md#old-command-forms)). Write `vendor.json` (in the checkout for a first try; move it to your repo's `sax/` before `fix`) and run the probe:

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

Add `api` (its `probe` should answer 401/403 without a key), `credential`, `tasks`, and `pick` with `peers` (see [`examples/check/vendor.json`](examples/check/vendor.json); use real sample inputs before spending). Without [`pick`](docs/check/config.md#the-pick-study-and-peers), the pick stage isn't measured. Build images once and run (`-sax-dir` outside the checkout; `-harness` for a subset):

```bash
make -C images proxy-base claude-code codex agy
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
export GEMINI_API_KEY=...
./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd <approved>
```

sax runs `env-precheck`, prints its cost estimate, and exits 3 over `-max-usd` (default $10). Runs are keyless by default. Add `"secret": "ACME_TEST_KEY"` to `credential` and pass `-keyed` to go past the first call (if `"live": true`, `-allow-live`, the person's own choice, with the code of the live-key notice sax prints), or, with a release that has the new commands, `sax fix <case>` to prove fixes. Walkthrough, output files and exit codes: [docs/check](docs/check/README.md) ([config](docs/check/config.md) · [spend](docs/check/spend.md)).

## For coding agents

- Start at [skills/README.md](skills/README.md) for the intent-to-skill router (`sax`, `sax-setup`, `sax-fix`, `sax-author`) and full spend/secret rules.
- Follow its rules: the estimate and cap can't be waived, a key pasted in chat is never used, `-allow-live` is the user's call, and paid runs need the owner's consent. Summarize `report.json` or `report -failures -json` with quoted evidence.

## Write your own config

Write cases as config first ([`sax.yaml`](docs/check/config-v2.md)): it reads the vendor's state, MCP, OAuth, inboxes, repos and browsers without Go (hosted takes fewer). Modal and custom extensions take Go ([when to graduate](docs/README.md#when-to-graduate-from-config-to-a-go-suite), [docs/author](docs/author/README.md), [`examples/notes`](examples/notes/suite.go)). Try an offline Go suite now:

```bash
cd examples/notes && go run ./cmd/notes validate   # offline, free
```

In a Go suite, `fix` tests a change (docs, API shim, SDK, CLI wrapper, or skill) against live, pair by pair: [docs/improve](docs/improve/README.md).

## Where to read

- **Start here:** [Workflow and integration guide](docs/README.md) · [Coding-agent skills](skills/README.md)
- `sax` and its config: [docs/check](docs/check/README.md), [config](docs/check/config.md), [checks](docs/check/checks.md), [fix](docs/check/fix.md), [standards](docs/check/standards.md)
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
