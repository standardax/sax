# Method v0.1

Specs like [AgentReady](check/standards.md), `llms.txt` and the MCP specification define what to publish. Standard AX
runs coding agents against a product and checks what happens.

This page documents Method v0.1: what a check reads, how per-agent `k/n` counts work, how `sax.lock` pins defaults, and
what to include when reporting a check error.

## What a check is

A `sax-check` check is a code rule over recorded evidence. Pick-study rows also rest on a model classifier's reading of
each answer, and Go suites can add judged checks graded by a model ([judged](author/judged.md)). Evidence comes from
three sources:

- **Static probe checks** (`internal/probe`): read-only HTTPS requests to public pages (`robots.txt`, `llms.txt`, home,
  docs, pricing, an unknown path, an unauthenticated API endpoint, an OpenAPI spec and an MCP handshake). Every request
  is saved in `probe.json`, and probe findings cite their exchange (`probe.json#<n>`) when available.
- **Agent run checks** (`checks` package): rules over saved `record.json` files from coding-agent sessions in a sealed
  sandbox, covering what the agent read, installed, sent and wrote. Task findings cite up to three sample run folders.
- **Pick study checks** (`pick`): buyers' questions asked many times per agent from memory (and optionally after
  research when `"research": true`), classified by a model to report which product each run picked.

Every check ID, catalog stage, evidence source and trigger condition is listed in [docs/check/checks.md](check/checks.md)
and implemented in `internal/checkcatalog/`, `internal/probe/` and `checks/`. AgentReady 2.0.1 coverage is mapped in
[docs/check/standards.md](check/standards.md). In custom Go suites, your own `Check` functions read the same
`record.json` format ([docs/author/checks.md](author/checks.md)).

## Per-agent counts instead of a score

Standard AX reports `k/n` counts per agent (for example `Claude Code 3/3, Codex 0/3`) instead of a single score or
total. Read `k/n` as the number of completed runs for that harness that showed the behavior (or passed, in the check
summary table).

A score collapses different failure modes into one weighted number and shifts when weights change. It cannot show which
agent got stuck, at which step, or whether a change fixed the failure.

Because agents vary from run to run, every row keeps the `k/n` spread per harness (and per mode when a report mixes
keyless and accountless runs) and lists incomplete task runs separately so they stay visible. The method stays fixed
across runs while model output varies. To rerun a case, keep `vendor.json` or the suite revision, the task inputs, and
`sax.lock` alongside the saved records.

In `sax-check`, each catalog check receives one of seven results (`pass`, `fail`, `inconclusive`, `info`, `not tested`,
`not configured`, `not run`, see [checks.md#results](check/checks.md#results)), and each finding row in `stages` and
`-v` carries one of six statuses:

| Status | Meaning |
|---|---|
| **Our checks found** | A static probe check flagged a hard blocker (`checks.md`'s Hard column). |
| **Agents hit this** | Behavior seen in at least 2 completed runs of one harness, or at least 2 task-and-harness cells. |
| **Not settled** | Behavior seen once, or ambiguous evidence (such as a keyless API 404). |
| **Fact** | Context reported alongside findings (docs read, client used, pick share). |
| **Not tested** | A check that could not run (gated, skipped, or requires `-keyed`). |
| **Pass** | A pass/fail check that passed. |

## Pinned agents (`sax.lock`)

Each run records the harness, CLI version, container image and model used. Commit `sax.lock` to set shared defaults
across runs and machines ([docs/run/lock.md](run/lock.md)):

- In a Go suite, `go run ./cmd/<suite> pin` writes `sax.lock` with each harness's image, version and model, plus the
  judge model. Suite flags can override those defaults, and suite runs report drift from the lock.
- In `sax-check`, placing `sax.lock` beside `vendor.json` supplies the default harness images, models and classifier
  model. `env-precheck` checks image availability, tools, keys and model pricing using the lock's settings.

## Disputing a check

Every check rule is open to challenge. If a check misfires on your product, flags a non-blocker as **Our checks found**,
or misreads an agent's record, report it with:

- the check ID and the `sax` revision (`sax_rev` in `report.json`, or the commit you built)
- the exact command you ran
- the relevant `probe.json` exchange or a redacted run record (keep real API keys and secrets out)
- what happened instead

Confirmed errors are fixed or demoted to a `Fact` in the check catalog.
