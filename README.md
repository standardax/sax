# sax

sax measures how coding agents find, pick and use your product. It runs real agents (Claude Code, Codex, agy,
OpenCode, Pi, Cursor, or a chat agent with only MCP servers) on your users' tasks in a
sealed sandbox, records everything they do (the docs they read, the requests they send, the commands they run, the
code they write), and checks the record against what a correct integration does: a checklist of facts per agent,
such as "sent the version header: Claude Code 5/5, Codex 2/5", never a score.

A **suite** is a small Go program: **cases** (a task, the world it runs in, and checks) and **pick studies**
(buyers' questions, asked many times, to see which product agents recommend). Without Go, `sax-check` builds cases
from a `vendor.json`.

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

The agent never holds a real key and can't tell it's being measured. Guards refuse what it must never do (delete
data, email real people), spending caps stop costly runs, and every promise names its test:
[guarantees](docs/guarantees.md).

A report, trimmed ([reports](docs/run/reports.md#the-checklist)):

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

## Install

You need Go 1.27 or later, git, and Docker 23 or later, local or [remote](docs/run/remote-docker.md) (`DOCKER_HOST`).
On Linux the `docker` group is passwordless host root: keep its socket from coding agents
([local VM](docs/run/local-vm.md)). Podman isn't supported.
Runs never build or pull the agents' images, so build them once, on the daemon that runs them:

```bash
git clone https://github.com/standardax/sax && cd sax
make -C images proxy-base claude-code      # add codex, agy, opencode, pi, chat as you need them
```

sax has no release yet, so use a checkout. Once released, a suite will `go get github.com/standardax/sax` and
prebuilt images will be at `ghcr.io/standardax`. [Modal](docs/run/modal.md) runs need no Docker.

## Quickstart

Validate the example suite offline, with no Docker or keys:

```bash
cd examples/notes
go run ./cmd/notes validate        # no findings
go run ./cmd/notes manifest        # what running it touches, for a person to approve
```

A first live run: one Claude Code turn, capped at $2 of model spend. Acme Notes is made up, so the agent can't
reach its API and the case fails; the report shows what it tried:

```bash
export ANTHROPIC_API_KEY=...      # your key: it stays on your machine and in the proxy
export ACME_NOTES_KEY=made-up-notes-key
go run ./cmd/notes run -case use/create-note -run-dir ../../runs/first -estimate-only   # the estimate
go run ./cmd/notes run -case use/create-note -run-dir ../../runs/first
go run ./cmd/notes report -failures ../../runs/first
```

For your own product, copy `examples/notes` and follow [docs/author](docs/author/README.md), or ask your agent
(below). Without writing Go: `go install ./cmd/sax-check` in the checkout (`@latest` once released), write a
`vendor.json`, then
`sax-check -config vendor.json -static-only` (free, read-only) first: [docs/check](docs/check/README.md).

## What it costs

Each harness uses your own key, by default `ANTHROPIC_API_KEY` (Claude Code, OpenCode, Pi, chat, and the judge),
`CODEX_API_KEY` (Codex), `GEMINI_API_KEY` (agy). `Limits.USD` (a run) and `sax.Budget` (a suite) are checked after each turn, so the turn that passes one
finishes. Paid commands print an estimate and refuse to start when it's over `-max-usd` or partly unknown, unless
`-yes`; `-estimate-only` just prints it. `sax-check` stops at $10 by default. Details: [harnesses, keys and prices](docs/run/harnesses.md).

## Use it with your coding agent

Paste this into your coding agent at your product's repository root, with the first line filled in:

```text
Our product's docs are at: <URL or folder; if blank, find them in this repository and ask me if unsure>.

Set up sax (github.com/standardax/sax) to measure how coding agents use our product. Work in a new folder sax/
in this repository.

1. Check `go version` (1.27 or later) and `docker version`. If Go is missing, stop and tell me.
2. In sax/, run `go mod init` (a module path under this repository's, or example.com/<product>/sax if it has
   none), then, unless I named a sax checkout, `go get github.com/standardax/sax@latest`. With a checkout (ask me
   for one if that fails), run instead
   `go mod edit -require github.com/standardax/sax@v0.0.0 -replace github.com/standardax/sax=<its path>`.
   Let SAX be the output of `go list -m -f '{{.Dir}}' github.com/standardax/sax`. Add `runs/` to sax/.gitignore.
3. Read $SAX/skills/sax-author/SKILL.md and follow it, with the docs it names ($SAX/docs/author/README.md first).
   If I asked for no Go code, read $SAX/docs/check/README.md and write sax/vendor.json instead.
4. From our docs, pick one to three tasks our users ask agents to do. For each, note the endpoints, how the key is
   sent, what costs money or reaches real people, and what must never happen (a guard).
5. Write the suite by adapting $SAX/examples/notes: `cp -R $SAX/examples/notes/. sax/ && chmod -R u+w sax/`
   (keeping your go.mod), rename `package notes` and cmd/notes to our product's name and fix the import, and drop its `reference/` folder and
   the case's `Reference` (or write one for our API). Adapt the product, credentials (environment variable names
   only), guards, the cases and suite_test.go. Give every case a `Limits.USD` and the simplest one
   `Tags: []string{"smoke"}`.
6. Test offline until clean: `go vet ./...`, `go test ./...` (`-run TestManifest -update` rewrites the manifest's
   golden), then `go run ./cmd/<product> validate` must exit 0 (read any `warning:` and `needs -judges:` lines).
   Show me its `manifest`.
7. Estimate the first run without running it:
   `go run ./cmd/<product> run -tag smoke -n 3 -run-dir runs/first -estimate-only` prints the estimate and runs
   nothing. Tell me the estimate, and the keys and Docker images the manifest lists (`make -C $SAX/images proxy-base claude-code`).
8. Ask me before anything that spends money or touches the live product: any `run` without `-estimate-only`,
   `validate -live` or `-judges`, `-allow-live`, `-yes`, sax-check without -static-only. Then run only with
   `-max-usd` set to the amount I approve.
9. Report from `go run ./cmd/<product> report runs/first` and `report -failures runs/first` (`-json` to parse):
   facts first, each failing check with the run that shows it. A failed run is a result: `run` exits 0 for it
   (exit codes: $SAX/docs/run/README.md). To fix what agents get wrong, follow $SAX/skills/sax-fix/SKILL.md.

Never print, echo or write a key, and never ask me to paste one into this chat: I'll export the variables myself.
```

## Where to read

| You are | Read |
|---|---|
| Writing a suite (a vendor's agent or developer) | [docs/author](docs/author/README.md) |
| Measuring whether a docs, error, SDK or skill change helps agents | [docs/improve](docs/improve/README.md) |
| Getting findings from a `vendor.json` (`sax-check`) | [docs/check](docs/check/README.md) |
| Running a suite and reading results | [docs/run](docs/run/README.md), [flags](docs/run/flags.md), [schemas](docs/run/schemas.md), [Modal](docs/run/modal.md) |
| Adding a harness, sandbox backend, judge, secret source, store or inbox | [docs/extend](docs/extend/README.md) |
| Maintaining sax | [docs/internals](docs/internals/README.md) and [docs/architecture.md](docs/architecture.md) |

Examples, validated by `go test ./...`: [`notes`](examples/notes/suite.go) (smallest),
[`quote`](examples/quote/suite.go) (guards, caps), [`integration`](examples/integration/suite.go) (a codebase;
grading scripts report with `sax-grade`), [`pick`](examples/pick/suite.go), [`fix`](examples/fix/suite.go),
[`persona`](examples/persona/suite.go) (a simulated user), [`ci`](examples/ci/README.md). Agents load
[`skills/sax-author`](skills/sax-author/SKILL.md) and [`skills/sax-fix`](skills/sax-fix/SKILL.md). API reference:
`go doc github.com/standardax/sax`.

## Contributing, security, license

Development: [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities as [SECURITY.md](.github/SECURITY.md) says, never
in a public issue.

Licensed under the [Apache License 2.0](LICENSE); third-party notices are in [NOTICE](NOTICE).
