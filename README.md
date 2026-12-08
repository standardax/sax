# Standard AX

**Make your product work for coding agents.** See where real coding agents get stuck on your docs, API and MCP server.
Fix the problem and prove the fix worked. Standard AX (`sax`) is open source and reports per-agent run evidence instead
of a score. Example Go-suite checklist ([reports](docs/run/reports.md#the-checklist)):

```
use/quote — Quotes 50 US paperbacks and states total with tax
3 runs/harness · 2026-12-07 · suite rev 6fb13e1f · sax 1a2b3c4d
                                    Claude Code    Codex          agy
                                    (Sonnet 5.5)   (GPT-6.2 Sol)  (Gemini 4 Hydrogen Medium)
Passed                              ✅ 3/3         ❌ 1/3         ✅ 3/3
Requirements (decide pass/fail)
  priced a print job                ✅ 3/3         ❌ 1/3         ✅ 3/3
Checks (advisory)
  reply explains the total (AI)     ✅ 3/3         ❌ 0/3         ✅ 2/3
Cost:   $0.63 total · $0.12 (Claude Code) · $0.17 (Codex) · $0.09 (agy) · $0.25 (judge)
Sample: 3 runs/harness (9 complete, 0 errors) · detail: -v, -failures, -runs
```

Reports come as text for people and JSON for CI and coding agents. Standard AX is Apache 2.0. Install from a checkout
with Go 1.27+.

## How it works

```mermaid
flowchart LR
    runner["sax-check / suite (host)"] -->|starts| agent
    subgraph sandbox["Sealed sandbox (Docker or Modal, no direct internet)"]
        agent["Agent (placeholder key, no host mounts)"] -->|all traffic| proxy["TLS proxy (real keys, guards, logs)"]
    end
    proxy --> target["Your docs, API, MCP"]
    proxy -.->|record.json, report| runner
```

The agent sees only a placeholder key. The proxy injects real keys only on your hosts, blocks guarded calls, enforces
spend caps and records every exchange ([guarantees](docs/guarantees.md)).

| Stage | Question | How |
|---|---|---|
| Find | Can agents reach and read your docs? | Static probe, pages read, 404s hit |
| Choose | Which product do agents recommend? | Pick studies, prices as text, stale pages |
| Sign up | Does an agent get a key or invent one? | Agent runs; Go suites also test a fake OAuth server |
| Connect | Do API and MCP answer agents clearly? | Probe and runs: errors, 404s, auth errors, MCP handshake and OAuth |
| Run | Does the first call match your API, and does code work? | Keyless checks first call; keyed exposes API failures; Go suites grade outcomes |

You can run any mode on its own, in any order:

- **Probe (`-static-only`):** free public check of docs, `robots.txt`, `llms.txt`, OpenAPI, MCP handshake, and unauthenticated API calls.
- **Measure (`sax-check`, `run`, `pick`):** keyless first-call checks, keyed runs, and pick studies against peers.
- **Fix and prove (`sax-check suite ... -- fix` or a Go suite's `fix`):** test a docs, shim, SDK, or skill change against baseline, pair by pair, until the sequential test settles.
- **Repeat and guard:** re-run `sax-check` on releases, or write a Go suite for custom `Grade` scripts, MCP tool calls, OAuth, Modal, or PR CI.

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

Needs Go 1.27+ only (no Docker, keys or spend). Replace the example domains and URLs with your public HTTPS endpoints:

```bash
git clone https://github.com/standardax/sax && cd sax
GOBIN="$PWD/.bin" go install ./cmd/sax-check
```

Write `vendor.json` in the checkout and run the probe:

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

Needs Docker 23+ (local or [remote](docs/run/remote-docker.md) via `DOCKER_HOST`; Podman isn't supported) and model
keys. On Linux the `docker` group is root on the host: point `DOCKER_HOST` at a [local VM](docs/run/local-vm.md)
instead of joining it.

Extend `vendor.json` (use a real sample PDF URL before spending; `probe` answers 401/403 without a key):

```json
{
  "product": "Acme Extract",
  "domains": ["acme.example"],
  "home": "https://www.acme.example/",
  "docs": ["https://docs.acme.example/"],
  "api": {"base": "https://api.acme.example/v2", "probe": "https://api.acme.example/v2/me", "auth": ["bearer"]},
  "credential": {"env": "ACME_API_KEY", "example": "acme_sk_0123456789abcdef0123456789abcdef"},
  "tasks": [{"id": "extract-invoice",
             "prompt": "Write a script using Acme Extract (acme.example) to extract invoice number and total from https://acme.example/sample.pdf."}],
  "limits": {"usd": 1.0}
}
```

Build images once, export keys and run (pass `-sax-dir` outside the checkout; pass `-harness` for a subset with fewer keys):

```bash
make -C images proxy-base claude-code codex agy
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
export GEMINI_API_KEY=...
./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd 9
```

`sax-check` runs `env-precheck`, prints its estimate (`estimate about $9.00 (9 task runs $9.00; cap $9.00)`), and exits
3 over `-max-usd` (default $10). Spend is checked after each turn, so a run can pass its cap by one turn.

Runs are keyless by default. To go further:

- **Past the first call:** add `"secret": "ACME_TEST_KEY"` to `credential`, export it, and run
  `./.bin/sax-check -config vendor.json -keyed -run-dir runs/keyed -max-usd 9` (add `-allow-live` if `"live": true`).
- **Pick studies:** add `pick` (and optionally `peers`, see [config](docs/check/config.md)).

Output lands in `-run-dir` (default `sax-check-<product>-<time>/`): `report.txt`, `report.json`, `probe.json` and run
folders ([docs/check](docs/check/README.md)). Exit codes: `0` report written, `1` precheck, a step or
the network failed, or interrupted (the report's `warnings` say which), `2` bad config, flag or missing `-sax-dir`,
`3` over `-max-usd` ([spend and exit codes](docs/check/spend.md)).

## For coding agents

- Use [skills/sax-setup/SKILL.md](skills/sax-setup/SKILL.md) for guided setup, [skills/sax-author/SKILL.md](skills/sax-author/SKILL.md) for Go suites, and [skills/sax-fix/SKILL.md](skills/sax-fix/SKILL.md) for fixes.
- **Free:** `sax-check -config vendor.json -static-only`, `sax-check -config vendor.json -estimate-only`, `sax-check -config vendor.json -report -run-dir <dir>`
  (`-rejudge`), and suite `validate` (without `-live`/`-judges`), `manifest`, `list`, `report`, `pin`, `-estimate-only`.
- **Ask first:** any paid `sax-check` (`-keyed`, `-allow-live`, `-allow-accountless`, `-yes`), or suite `run`, `pick`,
  `fix`, `validate -live`/`-judges`, `judge` (judged cases) or `accept` (re-judging). Pass approved `-max-usd` to paid
  `sax-check` and suite `run`, `pick` and `fix`. Have the operator run `mcp-auth` by hand.
- Never print, echo or write a key, and never ask for one in chat. Read `report.json` (or
  `<suite> report -failures -json <run-dir>`) and summarize findings with quoted evidence.

## Write your own suite

For custom grading, repos, inboxes, databases, browsers, pick studies or more agents (OpenCode, Pi, Cursor or
`chat`), write a Go suite: [docs/author](docs/author/README.md), [`examples/notes`](examples/notes/suite.go),
[skills/sax-author/SKILL.md](skills/sax-author/SKILL.md). Try an offline suite now:

```bash
cd examples/notes && go run ./cmd/notes validate   # offline, free
```

In a suite, `fix` tests changes (docs, API shim, SDK, CLI wrapper or skill) before and after on recorded pages:
[docs/improve](docs/improve/README.md).

## Where to read

- `sax-check` and `vendor.json`: [docs/check](docs/check/README.md), [config](docs/check/config.md), [checks](docs/check/checks.md), [standards](docs/check/standards.md)
- Suites and fixes: [docs/author](docs/author/README.md), [docs/improve](docs/improve/README.md)
- Running and results: [docs/run](docs/run/README.md), [flags](docs/run/flags.md), [schemas](docs/run/schemas.md), [Modal](docs/run/modal.md)
- Extending and internals: [docs/extend](docs/extend/README.md), [docs/internals](docs/internals/README.md), [docs/architecture.md](docs/architecture.md)
- Examples: [`notes`](examples/notes/suite.go), [`quote`](examples/quote/suite.go), [`integration`](examples/integration/suite.go), [`pick`](examples/pick/suite.go), [`fix`](examples/fix/suite.go), [`persona`](examples/persona/suite.go), [`ci`](examples/ci/README.md) · API: `go doc github.com/standardax/sax`

## Standards and checks

Specs like AgentReady define what to publish. Standard AX runs coding agents and checks what happens. Check rules live
in [docs/check/checks.md](docs/check/checks.md), AgentReady 2.0.1 coverage in
[docs/check/standards.md](docs/check/standards.md), and shared agent defaults in `sax.lock`
([docs/run/lock.md](docs/run/lock.md)).

## Contributing, security and license

[CONTRIBUTING.md](CONTRIBUTING.md) · [SECURITY.md](.github/SECURITY.md) (report vulnerabilities privately) ·
[Apache License 2.0](LICENSE) · [NOTICE](NOTICE).
