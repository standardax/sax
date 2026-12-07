# Method v0.1

Standard AX is an open method, not another spec. Specs such as AgentReady.org, `llms.txt` and the MCP specification say
what to publish; Standard AX runs coding agents against a product and checks what happens.

This document defines Method v0.1: what a check is, how findings are counted, how agents are pinned, and how to dispute
a check.

## What a check is

A check is a deterministic rule over recorded evidence, never an opaque score. Checks come from three sources:

- **Static probe checks** (`internal/probe`): read-only HTTPS requests to public pages (`robots.txt`, `llms.txt`, home,
  docs, pricing, an unknown path, unauthenticated API endpoint, OpenAPI spec, MCP handshake). Every request is saved in
  `probe.json`, and every row points to its exchange (`probe.json#<n>`).
- **Agent run checks** (`checks` package): inspect saved `record.json` files from real coding-agent sessions in a sealed
  sandbox (what the agent read, installed, sent and wrote). Each row names the run folders that showed it.
- **Pick study checks** (`pick`): ask buyers' questions many times per agent, from memory and after research, and report
  which product each run picked.

Every check's ID, evidence source, and finding condition are documented in [docs/check/checks.md](check/checks.md) and
implemented in the repository's source (`internal/probe/` and `checks/`). In custom Go suites, your own `Check`
functions run over the same `record.json` format ([docs/author/checks.md](author/checks.md)).

## Counts per agent, and why there is no score

Standard AX reports counts per agent (`Claude Code 3/3, Codex 0/3`) and never a score or total.

- **No score:** a single score ranks a site on someone's checklist, shifts when weights change, and can reward files
  agents never use. It cannot tell you which agent got stuck, at which step, or whether a fix helped.
- **Spread shown, not hidden:** agents vary between runs, so each row shows `k/n` per agent (and per mode when a report
  combines keyless and accountless runs) and keeps incomplete runs visible.
- **Promotion thresholds:** in `sax-check`, a static probe blocker that stops agents directly is reported as **Our
  checks found**; a behavior from agent runs is **Agents hit this** when seen in at least 2 runs of one harness or at
  least 2 task-and-harness cells, and **Not settled** when seen once or ambiguous; context is **Fact**; unrun checks are
  **Not tested**.
- **Same method, not identical runs:** models vary between runs, so Standard AX promises the same method, not the same
  model answer twice. Every result carries its task, what counted as done, the pinned agents, the run counts and its
  saved records, so anyone can rerun the same case.

## Pinned agents (`sax.lock`)

Each run records the harness, CLI version, container image and model that ran it. To pin those across runs and machines,
commit `sax.lock` ([docs/run/lock.md](run/lock.md)):

- In a Go suite, `go run ./cmd/<suite> pin` writes `sax.lock` with each harness's image, version and model, plus the
  judge model.
- In `sax-check`, placing `sax.lock` beside `vendor.json` pins the harnesses' images and models and the pick
  classifier's model; `env-precheck` verifies them before any agent runs.

## Disputing a check

Every check rule is open to challenge. If a check misfires on your product, reports a non-blocker as **Our checks
found**, or misreads an agent's record:

1. Open an issue using the [Dispute a check](https://github.com/standardax/sax/issues/new?template=dispute-a-check.md)
   template ([`.github/ISSUE_TEMPLATE/dispute-a-check.md`](../.github/ISSUE_TEMPLATE/dispute-a-check.md)).
2. Include the check ID, the method version (`v0.1`), the relevant `probe.json` exchange or redacted run record, and
   what happened instead. Never include real API keys or secrets.

A check proven wrong is fixed or demoted to a `Fact` in the next method version, with a changelog entry recording the
change.
