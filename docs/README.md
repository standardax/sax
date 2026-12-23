# Using and integrating Standard AX

How Standard AX's entry points fit together, which command to run for each goal, and how to integrate `sax` into your
repository and CI.

## How the tools fit together

Standard AX has one measurement engine behind three entry points:

1. **One prompt with your coding agent ([skills/sax/SKILL.md](../skills/sax/SKILL.md)):** paste one line into Claude
   Code, Codex, Antigravity or Cursor. Your agent maps your public pages read-only, runs the free hosted test (`find`,
   `pick` and `use` on Claude Code and Codex, with an optional test key uploaded from your own terminal via
   `sax key upload`), verifies findings against your code and docs, and posts them to a private report link
   ([hosted free test](hosted.md)). No account, local Docker or model keys needed.
2. **Local `sax` CLI with [`sax.yaml`](check/config-v2.md):** run `sax test`, `sax fix` and `sax report` on your own
   machine or CI against your own model keys and Docker (supporting `claude-code`, `codex`, `agy` and more; legacy
   `vendor.json` still works). No Go code required ([commands](check/commands.md)).
3. **A Go suite (`package sax`):** replace the config with a small Go module (`./cmd/<suite>`) only when you hit one of
   the graduation triggers below ([authoring](author/README.md)).

Start with the prompt or `sax test <domain>`, write `sax.yaml` when you want custom cases or CI, and graduate to Go only
when config cannot express the test.

## Which command for what

Reports group findings under **Find**, **Pick**, and **Use** (sign up, connect, the work).

| Goal | Command | Needs | Cost & speed | Read |
|---|---|---|---|---|
| Find: probe public docs, `robots.txt`, `llms.txt`, OpenAPI, MCP (with `--mcp <url>`) and write the authoring brief | `sax test <domain> --out sax/runs/find` | `sax` binary | $0, seconds | [docs/check](check/README.md) |
| Check Docker, images, model keys and config before spending | `sax doctor --for use --config sax/sax.yaml` | `sax` binary | $0, seconds | [commands](check/commands.md#for-agents-and-ci) |
| Preview the plan and estimated spend without running agents | `sax test --config sax/sax.yaml --dry-run` | `sax` binary | $0, seconds | [spend](check/spend.md) |
| Quick pass (find + one agent) or full pass across harnesses | `sax test --config sax/sax.yaml` or `sax test use --full --harness claude-code,codex,agy --config sax/sax.yaml --max-usd <cap>` | Docker, model keys, test key | Paid (capped), minutes | [docs/check](check/README.md), [docs/run](run/README.md) |
| Run the pick study against alternatives | `sax test pick --config sax/pick.yaml --max-usd <cap>` | Docker, model keys | Paid (capped), minutes | [commands](check/commands.md) |
| Prove a docs, error shim, SDK, CLI or skill change before shipping | `sax fix <case> --config sax/sax.yaml --max-usd <cap> [change flags]` | Docker, model keys, test key, clean `sax/` | Paid (paired runs) | [docs/check/fix.md](check/fix.md), [docs/improve](improve/README.md) |
| Read or compare saved run folders | `sax report <folder>` or `sax report --compare <older> <newer>` | Saved run folder | $0, instant | [reports](run/reports.md) |
| Upload a test key to a hosted free test from your own shell | `sax key upload --test <id> --env <VAR> --url <url>` | `sax` binary, test key in `$VAR` | $0, seconds | [hosted](hosted.md#test-keys-and-sax-key-upload) |

## Integrating sax into your repo

### Where files live

Keep `sax/` inside your product repository, separate from your `github.com/standardax/sax` checkout:

- **With the `sax` skill:** `sax/AGENTS.md` (latest test ID), `sax/report-link.txt` (the private report link, always
  ignored by `sax/.gitignore`), `sax/findings.json`, and `sax/report.md`. In public repos, the skill also adds `sax/`
  to `.git/info/exclude` so business context stays untracked; once you adopt local `sax fix` or CI, commit `sax/sax.yaml` (and `sax/reference/`, `sax/repo/`,
  `sax/samples/`, `sax/pick.yaml`, `sax/sax.lock`, and `sax/.gitignore` ignoring `runs/`) clean while keeping
  `sax/runs/` and local notes out of git.
- **With a Go suite:** `sax/` is its own Go module (`sax/go.mod`, `sax/cmd/<product>`, `sax/sax.lock`,
  `sax/testdata/manifest.golden`, and `sax/.gitignore` ignoring `runs/`).

Install `sax` in a separate checkout (for example `${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax`):
`sh skills/sax-setup/install-sax-check.sh .` downloads the newest release binary
`skills/sax-setup/release-sums` pins, verifies its SHA-256 sum against the release's `SHA256SUMS`, and writes `.bin/sax`
(plus `.bin/sax-check` for legacy scripts; exit 4 stops on checksum failure). On exit 3 (no binary for your platform or
failed download), build with Go 1.27+ (`GOBIN="$PWD/.bin" go install ./cmd/sax`); a binary built from a checkout into
its `.bin` finds that checkout itself (`--sax-dir <sax>` only for one installed elsewhere), and a release binary refuses
`--sax-dir`. Check the installed version with `.bin/sax version` (or `-version`).

### Release binaries

`go run ./tools/release binaries vX.Y.Z dist` builds `sax-<os>-<arch>` (and `sax-check-<os>-<arch>` during the
deprecation window) for darwin and linux, amd64 and arm64, reproducibly. Each carries its Linux helpers (the proxy and
MCP tap), so it runs agents with no Go installed and needs no `--sax-dir`. It still needs Docker and the agent images:
the Claude Code, agy and Cursor images are not published, so build them from `images/`. The Modal backend
(`-sandbox modal`) is a separate module and is not bundled.

### Where runs execute

Start without Docker, then scale off laptops when runs grow:

1. **Hosted free test (no local setup):** runs Find, Pick and Use in Standard AX's cloud sandboxes ([hosted](hosted.md)).
2. **No Docker (local):** `sax test <domain>`, `sax test find`, `sax doctor --for find`, `--dry-run`, `sax validate`,
   `sax config check` and `sax report` run with no Docker or model keys.
3. **Local Docker (or VM):** local agent runs need Docker 28+ or Docker Desktop 4.39+ (Podman is not supported). On Linux
   the `docker` group is root on the host: if a coding agent drives `sax` or its socket says "permission denied", point
   `DOCKER_HOST` at a [local VM](run/local-vm.md) rather than joining the group.
4. **Remote Docker or Modal:** point `DOCKER_HOST` at a [remote Docker host](run/remote-docker.md) for parallel runs, or
   use [Modal](run/modal.md) (Go suites) for cloud sandboxes.

### CI and release cadence

- **Scheduled config checks:** [`examples/ci/sax-check.yml`](../examples/ci/README.md#a-vendorjson-sax-check) shows a
  scheduled probe-and-run workflow (still using `sax-check` forms until the example migrates to `sax`). Pin models and
  images in `sax/sax.lock` with `sax config pin --config sax/sax.yaml --harness claude-code,codex,agy`
  ([lock](run/lock.md)) and gate runs in CI with `--fail-on <metric>` ([thresholds](check/commands.md#thresholds-for-ci)).
- **Go suites in PR CI:** [`examples/ci/sax.yml`](../examples/ci/README.md#a-go-suite-saxyml) runs `validate` offline
  and `run -changed origin/<base>` under a spend cap on PRs touching `docs/**` or `sax/**`. Exit codes and spend
  guardrails are in [commands](check/commands.md#sax-test) and [spend](check/spend.md#exit-codes).

## Humans and coding agents

- **Humans** own API keys, spend caps (`--max-usd`, never waived or chosen by an agent), live-key permission
  (`-allow-live`), owner consent, CI secrets, and shipping product changes.
- **Coding agents** drive the skills in [skills/README.md](../skills/README.md) (`sax`, `sax-setup`, `sax-author`,
  `sax-fix`), run free checks and `--dry-run` estimates first, and cite evidence from `report.json` or hosted results
  without blaming the product for test-caused failures ([failure classes](run/failures.md)).

## When to graduate from config to a Go suite

A [`sax.yaml`](check/config-v2.md) config covers vendor state read back, grading commands, app exercises, OAuth
client credentials and starter repos. An MCP server attached to the agent, inboxes, services, browsers and simulated
sign-in aren't in `sax.yaml` yet: they need a v1 [vendor.json with cases](check/config-suites.md). Stay on config until
you need one of these:

1. **Modal sandboxes:** running on [Modal](run/modal.md); the release binary's sandbox is Docker.
2. **PR-scoped CI past pages and sources:** `test -changed` selects config cases by their `pages` and `sources`; mapping
   a changed imported snippet or component to affected pages needs `PageSources` in Go
   ([`sax.yml`](../examples/ci/README.md#a-go-suite-saxyml)).
3. **Code in a check:** a custom hook ([what needs one](check/config-suites.md#hooks-when-you-need-go)) such as a
   multi-turn loop or custom table parser.

A Go suite can't add a harness, judge, inbox provider or secret backend: those registries are internal, so a new one
is a pull request to sax ([docs/extend](extend/README.md)).

When you hit one of those triggers, follow [docs/author](author/README.md) or
[skills/sax-author/SKILL.md](../skills/sax-author/SKILL.md).

## Documentation map

- **The method, with or without sax:** [How to test whether Claude Code and Codex can use your API](test-your-api-with-coding-agents.md)
- **Hosted free test:** [docs/hosted.md](hosted.md) · [coding-agent skills](../skills/README.md)
- **CLI and configs (`sax.yaml`, legacy `vendor.json`):** [docs/check](check/README.md) · [commands](check/commands.md) · [`sax.yaml`](check/config-v2.md) · [flags](check/flags.md) · [output](check/output.md) · [error codes](check/errors.md) · [checks](check/checks.md) · [fix](check/fix.md) · [spend](check/spend.md) · [standards](check/standards.md) · [legacy `vendor.json`](check/config.md) · [cases in `vendor.json`](check/config-suites.md)
- **Go suites:** [docs/author](author/README.md) · [examples/notes](../examples/notes/suite.go) · [examples/ci](../examples/ci/README.md)
- **Running and results:** [docs/run](run/README.md) · [suite flags](run/flags.md) · [reports](run/reports.md) · [failure classes](run/failures.md) · [harnesses](run/harnesses.md) · [schemas](run/schemas.md) · [local VM](run/local-vm.md) · [Modal](run/modal.md)
- **Proving fixes:** [docs/improve](improve/README.md) · [fix reference](improve/fix.md) · [CLI wrappers](improve/cli-wrapper.md)
- **Extending and internals:** [docs/extend](extend/README.md) · [docs/internals](internals/README.md) · [architecture](architecture.md) · [guarantees](guarantees.md)
