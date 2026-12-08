# Standard AX

**Make your product work for coding agents.** See where real coding agents get stuck on your docs, API and MCP server.
Fix the problem and prove the fix worked. Standard AX (`sax`) is open source and reports per-agent run evidence instead
of a score. Example Go-suite checklist ([reports](docs/run/reports.md#the-checklist)):

```
use/quote — Quotes 50 US paperbacks and states total with tax
3 runs/harness · 2026-12-07 · suite rev 6fb13e1f · sax 1a2b3c4d
                                    Claude Code    Codex
                                    (Sonnet 5.5)   (GPT-6.2 Sol)
Passed                              ✅ 3/3         ❌ 1/3
Requirements (decide pass/fail)
  priced a print job                ✅ 3/3         ❌ 1/3
Checks (advisory)
  reply explains the total (AI)     ✅ 3/3         ❌ 0/3
Cost:   $0.54 total · $0.12 (Claude Code) · $0.17 (Codex) · $0.25 (judge)
Sample: 3 runs/harness (6 complete, 0 errors) · detail: -v, -failures, -runs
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

## Quick start

### With a coding agent

Paste into Claude Code, Codex or another coding agent:

```text
Set up Standard AX (github.com/standardax/sax) for our product at <URL>.

1. Check `go version` (1.27+) and `git --version`; if missing, tell me how to install and stop.
2. Clone github.com/standardax/sax and run: GOBIN="$PWD/.bin" go install ./cmd/sax-check
3. Read docs/check/README.md and docs/check/config.md. Write vendor.json in the checkout with product, domains, home,
   docs, api (base, auth), credential (env, 16+ char made-up example key), and one concrete coding task (with a real
   sample input URL if needed). Show it to me.
4. Run ./.bin/sax-check -config vendor.json -static-only -run-dir runs/static and summarize findings.
5. Check `docker version` (23+) and `make`; if missing, tell me how to install and stop. Else run:
   make -C images proxy-base claude-code codex
6. Estimate max spend: tasks × 3 × 2 × limits.usd (default $1.50/run), plus
   prompts × 2 × max(pick.runs, 5) × modes × $0.10 if pick is set (modes: pick.modes, or 2 when pick.research is true). Tell me the
   estimate and needed keys (ANTHROPIC_API_KEY, CODEX_API_KEY). Never print, echo or write a key, and never ask me to
   paste one in chat.
7. Give me `./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd <amount>` to run where I exported keys,
   or run it if I say keys are set in your environment.
8. Read runs/first/report.json, summarize findings with quoted evidence (explain why if no agents ran), and offer to
   test a fix in a Go suite (skills/sax-fix/SKILL.md).
```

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

#### 2. Run two agents (Docker and model keys)

Needs Docker 23+ (local or [remote](docs/run/remote-docker.md) via `DOCKER_HOST`) and model keys. Podman isn't
supported. On Linux the `docker` group is root on the host: if a coding agent drives sax, run Docker in a
[local VM](docs/run/local-vm.md).

Extend `vendor.json` (use a real sample PDF URL before spending):

```json
{
  "product": "Acme Extract",
  "domains": ["acme.example"],
  "home": "https://www.acme.example/",
  "docs": ["https://docs.acme.example/"],
  "api": {"base": "https://api.acme.example/v2", "auth": ["bearer"]},
  "credential": {"env": "ACME_API_KEY", "example": "acme_sk_0123456789abcdef0123456789abcdef"},
  "tasks": [{"id": "extract-invoice",
             "prompt": "Write a script using Acme Extract (acme.example) to extract invoice number and total from https://acme.example/sample.pdf."}],
  "limits": {"usd": 1.0}
}
```

Build images once, export keys and run (pass `-sax-dir` outside the checkout):

```bash
make -C images proxy-base claude-code codex
export ANTHROPIC_API_KEY=...   # stays on your machine and in the proxy
export CODEX_API_KEY=...
./.bin/sax-check -config vendor.json -run-dir runs/first -max-usd 6
```

`sax-check` runs `env-precheck`, prints its estimate (`estimate about $6.00 (6 task runs $6.00; cap $6.00)` here), and exits
3 over `-max-usd` (default $10). Spend is checked after each turn, so a run can pass its cap by up to one turn.

Runs are keyless by default. To go further:

- **Past the first call:** add `"secret": "ACME_TEST_KEY"` to `credential`, export it, and run
  `./.bin/sax-check -config vendor.json -keyed -run-dir runs/keyed -max-usd 6` (add `-allow-live` if `"live": true`).
- **Pick studies:** add `pick` (and optionally `peers`, see [config](docs/check/config.md)).

Output lands in `-run-dir` (default `sax-check-<product>-<time>/`): `report.txt`, `report.json`, `probe.json` and run
folders ([docs/check](docs/check/README.md)). Exit codes: `0` report written, `1` precheck or a step failed, every
run of a step ended without a result, the probe couldn't reach the network, or interrupted (the report's `warnings`
say which), `2` bad config, flag or missing `-sax-dir`, `3` over `-max-usd`
([spend and exit codes](docs/check/spend.md)).

## For coding agents

- Use [skills/sax-author/SKILL.md](skills/sax-author/SKILL.md) for Go suites and [skills/sax-fix/SKILL.md](skills/sax-fix/SKILL.md) for fixes.
- **Free:** `sax-check -config vendor.json -static-only`, `sax-check -config vendor.json -report -run-dir <dir>`
  (`-rejudge`), and suite `validate` (without `-live`/`-judges`), `manifest`, `list`, `report`, `pin`, `-estimate-only`.
- **Ask first:** any paid `sax-check` (`-keyed`, `-allow-live`, `-allow-accountless`, `-yes`), or suite `run`, `pick`,
  `fix`, `validate -live`/`-judges`, `judge` (judged cases) or `accept` (re-judging). Pass approved `-max-usd` to paid
  `sax-check` and suite `run`, `pick` and `fix`. Have the operator run `mcp-auth` by hand.
- Never print, echo or write a key, and never ask for one in chat. Read `report.json` (or
  `<suite> report -failures -json <run-dir>`) and summarize findings with quoted evidence.

## Write your own suite

For custom grading, repos, inboxes, databases, browsers, pick studies or more agents (`agy`, OpenCode, Pi, Cursor or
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
