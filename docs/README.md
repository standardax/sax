# Using and integrating Standard AX

How Standard AX's tools fit together, which command to run for each goal, and how to integrate `sax` into your repository and workflow.

## How the tools fit together

Standard AX has one measurement engine behind two entry points:

1. **`sax`** reads a config (`sax.yaml`, or the older `vendor.json`) and tests the product in three stages, the order an agent goes through with it: **find** (can agents find it and connect: the static probe), **pick** (do they pick it over the alternatives: the pick study) and **use** (can they do the work: sign up, connect, the work). `sax test` finds the failing cases, `sax fix` proves a change on one of them, and `sax report` says what a test found ([commands](check/commands.md)). No Go code required.
2. **A Go suite (`package sax`)** replaces the config with a small Go module (`./cmd/<suite>`) when you need what config can't say: Modal sandboxes, PR-scoped CI, custom extensions, or code in a check ([authoring](author/README.md)).

Start with a config. Graduate to a Go suite only when you hit one of the triggers below.

## Which command for what

A report groups its findings under the three stages (Find, Pick, and Use: sign up, connect, the work). The commands below are the jobs you run:

| Goal | Command | Needs | Cost & speed | Read |
|---|---|---|---|---|
| Find: check public docs, `robots.txt`, `llms.txt`, OpenAPI, MCP handshake, auth errors | `sax test find --config sax/vendor.json` (the pinned release: `-config F -static-only`) | sax (release binary or Go 1.27+) | $0, seconds | [docs/check](check/README.md) |
| See first-call choices and which product agents pick over peers | `sax test --full --config sax/vendor.json` | Docker + model keys | Paid (the cap the person approves), minutes | [docs/check](check/README.md), [spend](check/spend.md) |
| Use with the key: retries, execution friction, and failures past the first call | `sax test --full --config sax/vendor.json --keyed`, or `sax test use` (Go suite `test`) | Docker, model keys, the API key for your sandbox | Paid (capped), minutes | [docs/check](check/README.md), [docs/run](run/README.md) |
| Prove a docs, error shim, SDK, CLI, or skill change before shipping | `sax fix <case> --config sax/vendor.json --max-usd <cap>` and a change flag (Go suite `fix`) | Docker, model keys, the sandbox key, clean committed `sax/` | Paid (paired runs until settled) | [docs/check/fix.md](check/fix.md), [docs/improve](improve/README.md) |
| Test again after deployments and releases, or watch PRs touching docs and the config | Scheduled sax ([`sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check)); Go suite `validate` + `test -changed` in PR CI | Optional `sax.lock` (+ CI secrets for paid runs) | $0 probe and `validate`; capped paid runs | [examples/ci](../examples/ci/README.md), [lock](run/lock.md) |

## Integrating sax into your repo

### Where files live

Keep `sax/` inside your product repository, separate from your clone of `github.com/standardax/sax`:

- **With `vendor.json`:** commit `sax/vendor.json`, `sax/.gitignore` (ignoring `runs/`), and `sax/sax.lock` (if pinned). Commit `sax/` clean before editing product files so `fix`'s frozen-cases check can verify the test didn't change alongside the fix.
- **With a Go suite:** `sax/` is its own Go module (`sax/go.mod`, `sax/cmd/<product>`, `sax/sax.lock`, `sax/testdata/manifest.golden`, and `sax/.gitignore` ignoring `runs/`).

Install sax in a separate checkout of `github.com/standardax/sax`: `sh skills/sax-setup/install-sax-check.sh .` downloads the binary for your platform of the highest release the checkout pins in `skills/sax-setup/release-sums`, checks it against that pinned sum and the release's `SHA256SUMS`, and puts it at `.bin/sax-check` (exit 4: a check failed and nothing was installed). On exit 3 (no binary to get: none pinned for your platform, a failed download, or no `curl` or SHA-256 tool), build it with Go 1.27+ (`GOBIN="$PWD/.bin" go install ./cmd/sax-check`); a binary built from a checkout into its `.bin` finds that checkout itself (`-sax-dir <sax>` only for one installed elsewhere), and a release binary refuses `-sax-dir`.

### Release binaries

`go run ./tools/release binaries vX.Y.Z dist` builds `sax-<os>-<arch>` (and `sax-check-<os>-<arch>`, its old name, for one release) for darwin and linux, amd64 and arm64,
reproducibly. Each carries its Linux helpers (the proxy and the MCP tap), so it runs agents with no Go installed and
needs no `-sax-dir`. It still needs Docker and the agent images: the Claude Code, agy and Cursor images aren't
published, so build them from `images/`. The Modal backend (`-sandbox modal`) is a separate module and isn't in it.

### Where runs execute

Start locally, then move execution off laptops when runs grow:

1. **No Docker:** `sax test find`, `--dry-run`, `sax report <folder> --rebuild`, and Go suite `validate` run with no Docker or keys.
2. **Local Docker (or VM):** agent runs need Docker 28+ or Docker Desktop 4.39+ (Podman isn't supported). On Linux the `docker` group is root on the host: if a coding agent drives sax or its socket says "permission denied", point `DOCKER_HOST` at a [local VM](run/local-vm.md) rather than join the group.
3. **Remote Docker or Modal:** point `DOCKER_HOST` at a [remote Docker host](run/remote-docker.md) for parallel runs, or use [Modal](run/modal.md) (Go suites) for cloud sandboxes.

### CI and release cadence

- **Go suites in PR CI:** [`examples/ci/sax.yml`](../examples/ci/README.md#a-go-suite-saxyml) triggers on PRs matching its `paths` filter (`docs/**`, `sax/**`). It runs `validate` offline ($0, fails the PR on suite errors) and `run -changed origin/<base>` under a spend cap, posting the checklist as the job summary. Over-cap refusals or stops (exit 3) are warnings; a partly unknown estimate, a refused config or flag (exit 2), or a run sax couldn't make (exit 1) fails the job. Completed runs exit `0` and report failures in the summary, because individual runs are stochastic.
- **`vendor.json` on a schedule:** [`examples/ci/sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check) runs the free probe (`sax test find`; the example keeps the old `-static-only` form until a release with the new commands is pinned) after deployments and daily, failing the job when the probe can't run or a hard blocker fails (a `jq` gate on `report.json`), and the capped keyless check weekly (`-max-usd`, never `-yes`; model keys only), which fails on exit 1 or 2 and warns on exit 3. Findings never change sax's exit code: `0` means the report was written, `1` means precheck or a step failed (the report is still written with the reason in `warnings`), `2` means a bad config or flag, and `3` means the estimate exceeded `-max-usd` or a step was refused or stopped for cost ([exit codes](check/spend.md#exit-codes)). Pin models and images in `sax/sax.lock` with `sax config pin --config sax/vendor.json --harness claude-code,codex,agy` (without `-harness`, a new lock pins `claude-code` alone) ([lock](run/lock.md)) so release-to-release runs stay comparable.

## Humans and coding agents

- **Humans** own the product's API keys, spend approval (`-max-usd`, which they can't waive and an agent never picks), the permission to use a live key (`-allow-live`), CI secrets, and shipping changes to docs, APIs, SDKs, or skills.
- **Coding agents** drive the skills in [skills/README.md](../skills/README.md) (`sax`, the front door from one pasted prompt; `sax-setup`, `sax-fix`, `sax-author`), run free probes and `--dry-run` estimates first, and report findings with quoted evidence from `report.json` or `report -failures -json`, never a test-caused failure as the product's ([failure classes](run/failures.md)).

## When to graduate from config to a Go suite

A config (a [`sax.yaml`](check/config-v2.md) or a [vendor.json with cases](check/config-suites.md)) already has what used to need
Go: [grading commands](check/config-suites.md#grading-commands) that read the vendor's state back after the run, an
exercise that starts the agent's app and tries it, MCP servers attached to the agent, OAuth client credentials,
inboxes, starter repos, services, browsers and a person who answers a sign-in. Stay on config until you need one of
these:

1. **Modal sandboxes:** running on [Modal](run/modal.md); the release binary's sandbox is Docker.
2. **PR-scoped CI past pages and sources:** `test -changed` selects config cases by their `pages` and `sources`; mapping a
   changed file a page imports (a snippet, a component) to the pages that use it needs `PageSources`, which is code
   ([`sax.yml`](../examples/ci/README.md#a-go-suite-saxyml)). Scheduled checks of a config don't need it
   ([`sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check)).
3. **Custom extensions:** custom harnesses, judges, inboxes or secret backends ([docs/extend](extend/README.md)).
4. **Code in a check:** a hook ([what needs one](check/config-suites.md#hooks-when-you-need-go)): a custom assertion or
   matcher, a drive that loops (a simulated person until satisfied), a reply's table read as rows.

The hosted service doesn't take every config feature yet (it says which it refuses when a config is saved). When you
hit one of the triggers, follow [docs/author](author/README.md) or
[skills/sax-author/SKILL.md](../skills/sax-author/SKILL.md).

## Documentation map

- **Configs (`sax.yaml`, `vendor.json`):** [docs/check](check/README.md) · [config](check/config.md) · [cases in vendor.json](check/config-suites.md) · [config v2, `sax.yaml`](check/config-v2.md) · [commands](check/commands.md) · [output](check/output.md) · [error codes](check/errors.md) · [checks](check/checks.md) · [fix](check/fix.md) · [spend](check/spend.md) · [standards](check/standards.md)
- **Go suites:** [docs/author](author/README.md) · [examples/notes](../examples/notes/suite.go) · [examples/ci](../examples/ci/README.md)
- **Running and results:** [docs/run](run/README.md) · [flags](run/flags.md) · [reports](run/reports.md) · [failure classes](run/failures.md) · [harnesses](run/harnesses.md) · [schemas](run/schemas.md) · [local VM](run/local-vm.md) · [Modal](run/modal.md)
- **Proving fixes:** [docs/improve](improve/README.md) · [fix reference](improve/fix.md) · [CLI wrappers](improve/cli-wrapper.md)
- **Extending and internals:** [docs/extend](extend/README.md) · [docs/internals](internals/README.md) · [architecture](architecture.md) · [guarantees](guarantees.md)
- **Coding-agent skills:** [skills/README.md](../skills/README.md)
