# Method v0.1

Specs like AgentReady.org, `llms.txt` and the MCP specification define what to publish. Standard AX runs coding agents
against a product and checks what happens.

This page documents Method v0.1: what a check reads, why results use per-agent counts instead of a score, how agents
are pinned, and how to dispute a check.

## What a check is

A check is a deterministic rule run over recorded evidence. Checks come from three sources:

- **Static probe checks** (`internal/probe`): read-only HTTPS requests to public pages (`robots.txt`, `llms.txt`, home,
  docs, pricing, an unknown path, unauthenticated API endpoint, OpenAPI spec and MCP handshake). Every request is saved
  in `probe.json`, and every row points to its exchange (`probe.json#<n>`).
- **Agent run checks** (`checks` package): rules over saved `record.json` files from real coding-agent sessions in a
  sealed sandbox, covering what the agent read, installed, sent and wrote. Each row names the run folders that showed
  it.
- **Pick study checks** (`pick`): buyers' questions asked many times per agent, from memory and after research,
  reporting which product each run picked.

Every check ID, evidence source and trigger condition is listed in [docs/check/checks.md](check/checks.md) and
implemented in `internal/probe/` and `checks/`. In custom Go suites, your own `Check` functions read the same
`record.json` format ([docs/author/checks.md](author/checks.md)).

## Per-agent counts instead of a score

Standard AX reports `k/n` counts per agent (for example `Claude Code 3/3, Codex 0/3`) instead of a single score or
total.

A score ranks a site on someone's checklist. It shifts when weights change and can reward files agents ignore. It also
cannot show which agent got stuck, at which step, or whether a change fixed the failure.

Because agents vary from run to run, every row keeps the `k/n` spread per agent (and per mode when a report mixes
keyless and accountless runs) and keeps incomplete runs visible. Standard AX guarantees the same test method across
runs rather than identical model output. Each result carries the task, pass criteria, pinned agents, run counts and
saved records so anyone can rerun the same case.

In `sax-check`, each row gets one of five statuses:

| Status | Meaning |
|---|---|
| **Our checks found** | A static probe blocker that stops agents directly. |
| **Agents hit this** | Behavior seen in at least 2 runs of one harness, or at least 2 task-and-harness cells. |
| **Not settled** | Behavior seen once, or ambiguous evidence (such as a keyless API 404). |
| **Fact** | Context reported alongside findings (docs read, client used, pick share). |
| **Not tested** | A check that could not run (gated, skipped, or requires `-keyed`). |

## Pinned agents (`sax.lock`)

Each run records the harness, CLI version, container image and model used. Commit `sax.lock` to pin those across runs
and machines ([docs/run/lock.md](run/lock.md)):

- In a Go suite, `go run ./cmd/<suite> pin` writes `sax.lock` with each harness's image, version and model, plus the
  judge model.
- In `sax-check`, placing `sax.lock` beside `vendor.json` pins the harnesses' images and models and the pick
  classifier's model. `env-precheck` verifies those pins before any agent runs.

## Disputing a check

Every check rule is open to challenge. If a check misfires on your product, flags a non-blocker as **Our checks found**,
or misreads an agent's record:

1. Open an issue with the [Dispute a check](https://github.com/standardax/sax/issues/new?template=dispute-a-check.md)
   template ([`.github/ISSUE_TEMPLATE/dispute-a-check.md`](../.github/ISSUE_TEMPLATE/dispute-a-check.md)).
2. Include the check ID, method version (`v0.1`), the relevant `probe.json` exchange or redacted run record, and what
   happened instead. Keep real API keys and secrets out of the issue.

When a check is shown to be wrong, it is fixed or demoted to a `Fact` in the next method version with a changelog entry.
