# sax test: running checks from config

Read this to measure a product from config without writing Go. You get the free `find` probe on any public site and sandboxed
agent runs on your product or with its owner's consent ([workflow overview](../README.md)). To run without local
Docker or model keys, see [the hosted free test](../hosted.md).

```bash
sh skills/sax-setup/install-sax-check.sh .                           # installs .bin/sax (the newest release release-sums pins)
./.bin/sax test acme.example --out sax/runs/find                     # free probe + authoring brief ($0)
./.bin/sax doctor --for use --config sax/sax.yaml                    # check Docker, images, keys ($0)
./.bin/sax test --config sax/sax.yaml --dry-run                      # preview plan and cost ($0)
./.bin/sax test use --full --harness claude-code,codex,agy --config sax/sax.yaml --out sax/runs/full --max-usd <approved>
./.bin/sax fix <case> <change flags> --config sax/sax.yaml --max-usd <approved>
```

For local agent runs, build images (`make -C images proxy-base claude-code codex agy`), export model keys
(`ANTHROPIC_API_KEY`, `CODEX_API_KEY`, `GEMINI_API_KEY`, see [choosing harnesses](harnesses.md)), and pass
`--sax-dir <sax>` only to a checkout build installed outside it ([release binaries](../README.md#release-binaries)
refuse it). On Linux, if a coding agent drives `sax` or the Docker socket says "permission denied", point `DOCKER_HOST`
at a [local VM](../run/local-vm.md) rather than joining the `docker` group, or at
[remote Docker](../run/remote-docker.md). Podman is not supported.

Related docs: [`sax.yaml` (config v2)](config-v2.md) · [commands](commands.md) · [output](output.md) ·
[flags and exit codes](flags.md) · [checks](checks.md) · [standards](standards.md) · [fixes](fix.md) · [crawl](crawl.md) ·
[legacy `vendor.json`](config.md).

## Running a `sax.yaml` config (config v2)

Write cases in `sax/sax.yaml` ([config-v2](config-v2.md), or through [sax-author](../../skills/sax-author/SKILL.md) and
its [worked examples](../../skills/sax-author/examples/README.md)), then validate offline with `sax config check` and
`sax doctor --for use`:

1. **`sax test` (quick by default):** runs `find`'s free static probe, then a quick `use` run of your cases on one
   harness (`--harness`, else the first pinned harness in `sax.lock` whose key is set, else Claude Code, Codex, or agy).
   The pick study runs separately with `sax test pick --config sax/pick.yaml`.
2. **`sax test use --full --harness <agents>`:** runs every case across the listed harnesses (or those pinned in
   `sax.lock`). Without either, sax refuses with `U-NEEDS-HARNESS`.
3. **`sax fix <case> --max-usd <cap> [change flags]`:** runs paired baseline-vs-candidate comparisons until the e-value
   settles or the cap stops it ([fix](fix.md)). `--max-usd` is required (exits `2` `U-NEEDS-CAP` without it).
4. **`sax report <folder>`:** summarizes any run folder at $0. Pass `--compare <older> <newer>` to compare two runs after you
   ship, or `--rebuild` to regenerate a report offline ([reports](../run/reports.md)).

## Legacy `vendor.json` task pipeline

For an older `vendor.json` of tasks ([config](config.md), [`examples/check/vendor.json`](../../examples/check/vendor.json)),
`sax test --full --config sax/vendor.json` runs the probe, keyless (or `-keyed`) tasks, and `pick` together:

1. **The static probe (`internal/probe`):** reads home, docs, pricing, `robots.txt`, `llms.txt`, an unknown path, the
   API's unauthenticated answer, OpenAPI spec and, when `mcp` is set, the MCP handshake. Read-only, obeys `robots.txt`, stays under 1 req/s per
   host, and saves every request in `probe.json` ([guarantees](../guarantees.md#the-static-probe)). Free and keyless.
2. **Readiness gate (`sax doctor` / `env-precheck`):** verifies model keys ([choosing harnesses](harnesses.md)), priced
   models, sandbox tools (`python3`, `node`, `npm`, `curl`), proxy build, guards and key placeholder prefixes. Failures
   block spending and exit `1`.
3. **Estimate and cap:** `--dry-run` prints the plan and cost. `--max-usd` caps spend across every step, reserving pick's
   classifier cost up front ([spend](spend.md#the-cap)).
4. **Tasks (`use`):** keyless by default (the agent holds a placeholder key and your API answers with its own auth error).
   Pass `-keyed` to use `credential.secret`, or `-allow-accountless` for accountless tasks.
5. **Pick study (`pick`):** runs `pick.runs` (5+) per prompt and harness when [`pick`](config.md#the-pick-study-and-peers)
   is configured and `-no-pick` is not set.
6. **Report files:** writes `report.txt`, `report-v.txt`, `report.json` and `probe.json` into `--out` (default
   `sax-<stage>-<time>`), with per-run transcripts under `keyless/`, `keyed/`, `accountless/` and `pick/`.

## What runs prove

- **Keyed or accountless runs** pass when no real key is left in the workspace, the API answered at least one call, and
  every endpoint or configured outcome check held ([`api-calls-succeed`](checks.md#use-the-work),
  [outcome checks](config.md#outcome-checks)). For vendor state read-back, OAuth client credentials or fixtures, write
  cases in [`sax.yaml`](config-v2.md); an MCP server attached to the agent or simulated sign-in needs a v1
  [vendor.json with cases](config-suites.md). Modal or custom code hooks need Go
  ([when to graduate](../README.md#when-to-graduate-from-config-to-a-go-suite)).
- **Keyless runs** measure what agents choose before your API answers (host, endpoint, auth header, env var, request
  shape, docs read). Multi-step flows past the first authenticated call stay "Not tested" without a key
  ([keyless runs](../author/keyless.md)).
- **Peers:** `-with-peers` probes peers' public pages (`find` and `pick` only). It never runs agents against a peer's API, and skips peers whose terms bar benchmarking unless `-allow-barred-peers` is passed.

## Flags

Full flag reference and exit codes (`0` done, `1` error, `2` usage/approval, `3` cap, `4` `--fail-on` broke, `5` too
little graded): [docs/check/flags.md](flags.md) and [spend](spend.md#exit-codes).

## Use it in CI

Gate CI runs on any metric with `--fail-on <metric>` ([thresholds for CI](commands.md#thresholds-for-ci)). The
workflows in `examples/ci` don't use it yet: [`sax-check.yml`](../../examples/ci/sax-check.yml) runs a v1
`vendor.json` on a schedule and fails on the probe's blockers with `jq`
([walkthrough](../../examples/ci/README.md#a-vendorjson-sax-check)), and [`sax.yml`](../../examples/ci/sax.yml) runs a
Go suite and reports without failing on what agents did.
