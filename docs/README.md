# Using and integrating Standard AX

How Standard AX's tools fit together, which command to run for each goal, and how to integrate `sax` into your repository and workflow.

## How the tools fit together

Standard AX has one measurement engine behind three tiers:

1. **`vendor.json` (`sax-check`)** runs the static probe, check pack, keyless and keyed tasks (with optional [`outcome`](check/config.md#outcome-checks) checks on stdout or files), pick studies, and `sax-check suite -- fix`. No Go code required.
2. **A config suite (`vendor.json` with `cases`, run via `sax-check suite -mode cases`)** adds vendor-state `grade` commands, live MCP tool calls (`world.mcp`), fake OAuth (`person`), stateful fixtures (`repo`, `services`, `inboxes`, `browser`, `setup`/`cleanup` steps), `pages`/`sources` for `run -changed`, and offline `validate` and `test` ([config suites](check/config-suites.md)). Still no Go.
3. **A Go suite (`package sax`) or `saxconfig.Load` hooks** adds Go code only when you need custom hooks, Modal sandboxes, or custom extensions ([when you need Go](check/config-suites.md#hooks-when-you-need-go), [authoring](author/README.md)).

Start with `vendor.json`. Add `cases` for a config suite when you need deeper grading or fixtures, and reach for Go only when you hit one of the triggers below.

## Which tool for what

Stages (**Find, Choose, Sign up, Connect, Run**) are how `sax-check` groups findings in a report. The four modes below are the jobs you run:

| Mode | Goal | Use | Needs | Cost & speed | Read |
|---|---|---|---|---|---|
| **Probe** | Check public docs, `robots.txt`, `llms.txt`, OpenAPI, MCP handshake, auth errors | `sax-check -config sax/vendor.json -static-only` | `sax-check` (release binary or Go 1.27+) | $0, seconds | [docs/check](check/README.md) |
| **Measure** (keyless + pick) | See first-call choices and which product agents pick over peers | `sax-check -config sax/vendor.json` | Docker + model keys | Paid (the cap the person approves), minutes | [docs/check](check/README.md), [spend](check/spend.md) |
| **Measure** (keyed) | See retries, execution friction, and post-first-call failures | `sax-check -config sax/vendor.json -keyed` (or config / Go suite `run`) | Docker, model keys, test API key | Paid (capped), minutes | [docs/check](check/README.md), [docs/run](run/README.md) |
| **Fix and prove** | Test a docs, error shim, SDK, CLI, or skill change before shipping | `sax-check suite -config sax/vendor.json -mode keyed -- fix` (or config / Go suite `fix`) | Docker, model keys, test API key, clean committed `sax/`, candidate flag | Paid (paired A/B until settled) | [docs/check/fix.md](check/fix.md), [docs/improve](improve/README.md) |
| **Repeat and guard** | Re-check after deployments and releases, or watch PRs touching docs and suite | Scheduled `sax-check` ([`sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check)); suite `validate` + `run -changed` in PR CI ([`sax.yml`](../examples/ci/README.md#a-go-suite-saxyml)) | Optional `sax.lock` (+ CI secrets for paid runs) | $0 probe and `validate`; capped paid runs | [examples/ci](../examples/ci/README.md), [lock](run/lock.md) |

## Integrating sax into your repo

### Where files live

Keep `sax/` inside your product repository, separate from your clone of `github.com/standardax/sax`:

- **With `vendor.json`:** commit `sax/vendor.json`, `sax/.gitignore` (ignoring `runs/`), and `sax/sax.lock` (if pinned). Commit `sax/` clean before editing product files so `fix`'s frozen-cases check can verify the test didn't change alongside the fix.
- **With a Go suite:** `sax/` is its own Go module (`sax/go.mod`, `sax/cmd/<product>`, `sax/sax.lock`, `sax/testdata/manifest.golden`, and `sax/.gitignore` ignoring `runs/`).

Install `sax-check` in a separate checkout of `github.com/standardax/sax`: `sh skills/sax-setup/install-sax-check.sh .` downloads the binary for your platform of the highest release the checkout pins in `skills/sax-setup/release-sums`, checks it against that pinned sum and the release's `SHA256SUMS`, and puts it at `.bin/sax-check` (exit 4: a check failed and nothing was installed). On exit 3 (no binary to get: none pinned for your platform, a failed download, or no `curl` or SHA-256 tool), build it with Go 1.27+ (`GOBIN="$PWD/.bin" go install ./cmd/sax-check`); a binary built from a checkout needs `-sax-dir <sax>` when running outside that checkout, a release binary doesn't.

### Release binaries

`go run ./tools/release binaries vX.Y.Z dist` builds `sax-check-<os>-<arch>` for darwin and linux, amd64 and arm64,
reproducibly. Each carries its Linux helpers (the proxy and the MCP tap), so it runs agents with no Go installed and
needs no `-sax-dir`. It still needs Docker and the agent images: the Claude Code, agy and Cursor images aren't
published, so build them from `images/`. The Modal backend (`-sandbox modal`) is a separate module and isn't in it.

### Where runs execute

Start locally, then move execution off laptops when runs grow:

1. **No Docker:** `sax-check -static-only`, `-estimate-only`, `-report`, and Go suite `validate` run with no Docker or keys.
2. **Local Docker (or VM):** agent runs need Docker 28+ or Docker Desktop 4.39+ (Podman isn't supported). On Linux the `docker` group is root on the host: if a coding agent drives sax or its socket says "permission denied", point `DOCKER_HOST` at a [local VM](run/local-vm.md) rather than join the group.
3. **Remote Docker or Modal:** point `DOCKER_HOST` at a [remote Docker host](run/remote-docker.md) for parallel runs, or use [Modal](run/modal.md) (Go suites) for cloud sandboxes.

### CI and release cadence

- **Go suites in PR CI:** [`examples/ci/sax.yml`](../examples/ci/README.md#a-go-suite-saxyml) triggers on PRs matching its `paths` filter (`docs/**`, `sax/**`). It runs `validate` offline ($0, fails the PR on suite errors) and `run -changed origin/<base>` under a spend cap, posting the checklist as the job summary. Over-cap refusals or stops (exit 3) are warnings; a partly unknown estimate, a refused config or flag (exit 2), or a run sax couldn't make (exit 1) fails the job. Completed runs exit `0` and report failures in the summary, because individual runs are stochastic.
- **`vendor.json` on a schedule:** [`examples/ci/sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check) runs the free `-static-only` probe after deployments and daily, failing the job when the probe can't run or a hard blocker fails (a `jq` gate on `report.json`), and the capped keyless check weekly (`-max-usd`, never `-yes`; model keys only), which fails on exit 1 or 2 and warns on exit 3. Findings never change sax-check's exit code: `0` means the report was written, `1` means precheck or a step failed (the report is still written with the reason in `warnings`), `2` means a bad config or flag, and `3` means the estimate exceeded `-max-usd` or a step was refused or stopped for cost ([exit codes](check/spend.md#exit-codes)). Pin models and images in `sax/sax.lock` with `sax-check suite -config sax/vendor.json -- pin -harness claude-code,codex,agy` (without `-harness`, a new lock pins `claude-code` alone) ([lock](run/lock.md)) so release-to-release runs stay comparable.

## Humans and coding agents

- **Humans** own test API keys, spend approval (`-max-usd`, which they can't waive and an agent never picks), the permission to use a live key (`-allow-live`), CI secrets, and shipping changes to docs, APIs, SDKs, or skills.
- **Coding agents** drive the skills in [skills/README.md](../skills/README.md) (`sax-setup`, `sax-fix`, `sax-author`), run free probes and `-estimate-only` checks first, and report findings with quoted evidence from `report.json` or `report -failures -json`, never a test-caused failure as the product's ([failure classes](run/failures.md)).

## When to move to a config suite or Go

1. **Stay on `vendor.json` tasks (`sax-check`)** for the free probe, pick studies, first-call checks, and tasks whose [`outcome`](check/config.md#outcome-checks) can be checked from the delivered program's stdout or files (without an outcome check, keyed `sax-check` decides on HTTP status alone).
2. **Add `cases` to `vendor.json` ([config suites](check/config-suites.md), `-mode cases`)** when you need vendor-state readback (`grade` scripts), live MCP tool calls (`world.mcp`), fake OAuth (`person`), stateful fixtures (`repo`, `services`, `inboxes`, `browser`, `setup`/`cleanup` steps), `pages`/`sources` for `run -changed`, or offline `test` cases. No Go required.
3. **Add Go (`saxconfig.Load` hooks or a Go suite)** only when you hit what [Hooks: when you need Go](check/config-suites.md#hooks-when-you-need-go) lists: custom Go assertions, matchers, drives (`PersonaReply` loops), or setup logic; `Baseline` or `PageSources`; [Modal](run/modal.md) sandboxes; or custom extensions ([docs/extend](extend/README.md)).

When you move past `vendor.json` tasks, follow [skills/sax-author/SKILL.md](../skills/sax-author/SKILL.md) (config suites first, then [docs/author](author/README.md) for Go).

## Documentation map

- **Config-driven checks (`vendor.json`):** [docs/check](check/README.md) · [config](check/config.md) · [config suites](check/config-suites.md) · [checks](check/checks.md) · [fix](check/fix.md) · [spend](check/spend.md) · [standards](check/standards.md)
- **Go suites:** [docs/author](author/README.md) · [examples/notes](../examples/notes/suite.go) · [examples/ci](../examples/ci/README.md)
- **Running and results:** [docs/run](run/README.md) · [flags](run/flags.md) · [reports](run/reports.md) · [failure classes](run/failures.md) · [harnesses](run/harnesses.md) · [schemas](run/schemas.md) · [local VM](run/local-vm.md) · [Modal](run/modal.md)
- **Proving fixes:** [docs/improve](improve/README.md) · [fix reference](improve/fix.md) · [CLI wrappers](improve/cli-wrapper.md)
- **Extending and internals:** [docs/extend](extend/README.md) · [docs/internals](internals/README.md) · [architecture](architecture.md) · [guarantees](guarantees.md)
- **Coding-agent skills:** [skills/README.md](../skills/README.md)
