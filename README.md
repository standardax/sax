# Standard AX

**Make your product work for coding agents.** See where they get stuck, fix it, and prove the fix worked, with real
agents on your real docs, API and MCP server. Open source. No score.

Standard AX (`sax`) runs Claude Code, Codex and other coding agents on your users' tasks in a sealed sandbox, records
what they read, send, run and write, and tests fixes before and after on the same task. Example report from a Go suite
([reports](docs/run/reports.md#the-checklist)):

```
build/webhook-handler — Adds a signature-verified webhook to an Express shop that marks orders paid
3 runs per harness · 2026-12-04 · suite rev a1b2c3d
                                              Claude Code    Codex
                                              (Sonnet 5.5)   (GPT-6.2 Sol)
Passed                                        ✅ 3/3         ✅ 3/3
Requirements
    signed event marks order paid             ✅ 3/3         ✅ 3/3
    wrong signature rejected                  ✅ 3/3         ✅ 3/3
    no request blocked                        ✅ 3/3         ✅ 3/3
Checks
  handler explains its failures AI            ✅ 3/3         ❌ 2/3
Cost: $0.16 (Claude Code) · $0.23 (Codex) · judge $0.00
```

Reports are JSON for CI and agents, text for people. **License:** Apache 2.0. **Status:** unreleased (install from a
checkout, Go 1.27+; prebuilt images and binaries come with the first release).

## Quick start: paste this into your coding agent

```text
Set up Standard AX (github.com/standardax/sax) to see where coding agents get stuck with our product.
Our site is <URL>.

1. Check `go version` (1.27+) and `docker version` (23+). If either is missing, tell me how to install it and stop.
2. Clone github.com/standardax/sax (or use a checkout I name) and, in it, run:
   GOBIN="$PWD/.bin" go install ./cmd/sax-check
3. Read docs/check/README.md and docs/check/config.md. From our site and docs, write vendor.json in the checkout:
   product, domains, home, docs, api (base, auth), credential (env, 16+ char made-up example key), and one common
   task worded as a request for code. Show it to me.
4. Run ./.bin/sax-check -config vendor.json -static-only and summarize what it found.
5. Build images: make -C images proxy-base claude-code codex
6. Calculate the max-spend estimate (tasks × 3 runs × 2 agents × limits.usd, default $1.50/run; +$0.30/pick run
   if set). Tell me the estimate and keys needed (ANTHROPIC_API_KEY, CODEX_API_KEY). Never print, echo, write, or
   ask me to paste a key: I'll export them myself.
7. Once I export keys and approve a cap, run ./.bin/sax-check -config vendor.json -max-usd <amount>.
8. From the run folder's report.json, lead with the finding that stopped the most runs, quote its evidence, and
   state what the agent couldn't finish. Offer to draft a fix and test it in a Go suite (skills/sax-fix/SKILL.md).
```

## By hand: your own site, free

Needs Go 1.27+. No Docker, keys, or model spend.

```bash
git clone https://github.com/standardax/sax && cd sax
GOBIN="$PWD/.bin" go install ./cmd/sax-check
```

Write `vendor.json` in the checkout and run the static probe:

```json
{
  "product": "Acme Extract",
  "domains": ["acme.example"],
  "home": "https://www.acme.example/",
  "docs": ["https://docs.acme.example/"]
}
```

```bash
./.bin/sax-check -config vendor.json -static-only
```

The probe reads home, docs, pricing, `robots.txt`, `llms.txt`, and an unknown path (plus, if configured, your API's
unauthenticated response, OpenAPI spec, and MCP handshake). Read-only, no credentials, obeys `robots.txt`, 1 req/s per
host. Direct blockers (like JS-only docs) report as `Our checks found`; other checks report as `Fact` or `Pass`; `Run`
reads `Not tested`.

## By hand: two agents, one task

Needs Docker 23+ (local, [remote](docs/run/remote-docker.md) via `DOCKER_HOST`, or [local VM](docs/run/local-vm.md) on
Linux) and your model keys. Extend `vendor.json`:

```json
{
  "product": "Acme Extract",
  "domains": ["acme.example"],
  "home": "https://www.acme.example/",
  "docs": ["https://docs.acme.example/"],
  "api": {"base": "https://api.acme.example/v2", "auth": ["bearer"]},
  "credential": {"env": "ACME_API_KEY", "example": "acme_sk_0123456789abcdef0123456789abcdef"},
  "tasks": [{"id": "extract-invoice",
             "prompt": "Write a script using Acme Extract (acme.example) to extract the invoice number and total from a PDF URL."}],
  "limits": {"usd": 1.0}
}
```

Build images once on the Docker daemon, then run from the checkout (else pass `-sax-dir <checkout>`):

```bash
make -C images proxy-base claude-code codex
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
./.bin/sax-check -config vendor.json -max-usd 6
```

`sax-check` runs `env-precheck`, prints its upper-bound estimate (`1 × 3 × 2 × $1 = $6`), and exits 3 before starting
if it exceeds `-max-usd` (default $10). Spend is checked after each turn; past runs cost a few cents each.

Runs are keyless by default (agents hold a shaped placeholder) and report host, endpoint, auth placement, and docs read
per agent (`Claude Code 3/3, Codex 0/3`). To go further:

- **Past the first call:** add `"secret": "ACME_TEST_KEY"` to `credential`, export it, pass `-keyed` (`-allow-live` if
  `"live": true`).
- **Pick studies:** add `pick` and `peers` ([config](docs/check/config.md)).

Output lands in `sax-check-<product>-<time>/` (or `-run-dir`): `report.txt`, `report.json`, `probe.json`, and run
records ([docs/check](docs/check/README.md)). Exit codes: `0` report written (in CI, check `report.json`'s
`env_precheck` and `runs`), `1` step failed/interrupted (partial report written), `2` bad config/flag or missing
`-sax-dir`, `3` over `-max-usd` (no report if refused up front; report written for `-max-usd 0` or a later step).

## For coding agents

- Go suites: [skills/sax-author/SKILL.md](skills/sax-author/SKILL.md). Fixes: [skills/sax-fix/SKILL.md](skills/sax-fix/SKILL.md).
- **Free:** `sax-check -static-only`, `sax-check -report -run-dir <dir>` (and `-rejudge`), and a suite's `validate`
  (no `-live`/`-judges`), `manifest`, `list`, `report`, `-estimate-only`.
- **Ask first:** any other `sax-check` (including `-keyed`, `-allow-live`, `-allow-accountless`, `-yes`), or a suite's `run`,
  `pick`, `fix`, `validate -live`/`-judges`, `judge` (judged cases), `mcp-auth`. Pass the approved `-max-usd`.
- Never print, echo, write, or ask for a key in chat. Read `report.json` (or `<suite> report -failures -json`) and lead
  with the finding that stopped the most runs, quoting evidence.

## What it measures

| Stage | Question | How |
|---|---|---|
| Find | Can agents reach and read your docs? | Static probe and pages read |
| Choose | Which product do agents recommend? | Pick studies (memory and research) |
| Sign up | Can an agent get a key alone? | Simulated person against Standard AX's fake OAuth server so far |
| Connect | Does the first call hit the right host, path and auth? | Keyless or keyed runs |
| Run | Does the code work? | Keyed runs, code or judge checks |

No score and no total. Every check's rule is in [docs/check/checks.md](docs/check/checks.md).

## Write your own suite

For custom grading, repos, inboxes, databases, browsers, pick studies, or more agents (`agy`, OpenCode, Pi, Cursor, or
`chat` with only your MCP server), write a Go suite: [docs/author](docs/author/README.md),
[`examples/notes`](examples/notes/suite.go), [skills/sax-author/SKILL.md](skills/sax-author/SKILL.md). In a suite,
`fix` tests changes (docs, API shim, SDK, CLI wrapper, skill) before and after on recorded pages:
[docs/improve](docs/improve/README.md).

## How it works

```
 your machine                      sandbox (Docker, local or remote; or Modal)
 ┌──────────────────────┐          ┌─ internal network, no route out ────────────────────────────┐
 │ suite (Go)           │  starts  │  agent container               proxy container              │
 │  go run ./cmd/<you>  │ ───────▶ │  Claude Code, Codex, ...  ───▶ TLS proxy: holds the real    │──▶ internet
 │                      │          │  sees placeholder keys only    keys, swaps them in, blocks  │
 │ record.json ◀────────│◀──────── │  no host mounts                guarded calls, records all   │
 │ verdict.json, report │          └─────────────────────────────────────────────────────────────┘
 └──────────────────────┘
```

The agent sees only a placeholder; the proxy swaps the real key only on your hosts. Guards block forbidden calls, caps
stop costly runs, and every promise names its test: [guarantees](docs/guarantees.md).

## Where to read

- `sax-check` and `vendor.json`: [docs/check](docs/check/README.md), [config](docs/check/config.md), [checks](docs/check/checks.md)
- Method and disputes: [docs/method.md](docs/method.md)
- Writing suites and testing fixes: [docs/author](docs/author/README.md), [docs/improve](docs/improve/README.md)
- Running suites and results: [docs/run](docs/run/README.md), [flags](docs/run/flags.md), [schemas](docs/run/schemas.md), [Modal](docs/run/modal.md)
- Extending and internals: [docs/extend](docs/extend/README.md), [docs/internals](docs/internals/README.md), [ARCHITECTURE.md](ARCHITECTURE.md)
- Examples: [`notes`](examples/notes/suite.go), [`quote`](examples/quote/suite.go), [`integration`](examples/integration/suite.go), [`pick`](examples/pick/suite.go), [`fix`](examples/fix/suite.go), [`persona`](examples/persona/suite.go), [`ci`](examples/ci/README.md) · API: `go doc github.com/standardax/sax`

## The method

Standard AX is an open method, not another spec. Specs such as AgentReady.org say what to publish; Standard AX runs
agents and checks what happens. Rules live in the source ([Method v0.1](docs/method.md)); results show the task, `k/n`
counts and pinned agents (`sax.lock`), so anyone can rerun a case. To dispute a check,
[open an issue](https://github.com/standardax/sax/issues/new?template=dispute-a-check.md).

## Contributing, security, license

[CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](SECURITY.md) (report vulnerabilities privately) ·
[Apache License 2.0](LICENSE) · [NOTICE](NOTICE).
