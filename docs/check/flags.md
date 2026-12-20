# CLI flags and exit codes (`sax test`)

Reference for common `sax test` and `sax fix` flags ([commands](commands.md), [spend](spend.md)).

## Common flags

| Flag | Does |
|---|---|
| `--config` | config file (`sax.yaml`, or legacy `vendor.json`; defaults to the one config in the folder) |
| `--out` (`-run-dir`) | where the run folder goes (default `sax-<stage>-<time>`) |
| `--quick`, `--full` | quick runs one harness; `--full` runs every case on `--harness` or `sax.lock` harnesses (refused with `U-NEEDS-HARNESS` if neither is set) |
| `--dry-run` | print the plan and estimated cost without running agents |
| `--max-usd`, `-plan` | spend cap (`sax fix` requires `--max-usd` or `-plan`; exits `2` `U-NEEDS-CAP` without it), or [a plan's cap](spend.md#a-plans-cap) |
| `--harness`, `-n`, `-parallel` | agents ([default](harnesses.md): `claude-code,codex,agy` whose keys are set), runs per case and agent, parallel runs |
| `--keyless`, `--no-account`, `-keyed` | run `use` without a key, without an account, or with a configured key |
| `-allow-live`, `-live-notice` | explicit permission and notice code for a `live` key ([the key](config.md#the-key)) |
| `--fail-on` | CI metric gate ([thresholds for CI](commands.md#thresholds-for-ci)) |
| `--format json`, `--non-interactive`, `-v` | machine-readable JSON envelope ([output](output.md)), refuse interactive prompts, verbose evidence |
| `-model`, `-classifier-provider`, `-classifier-model` | override agents' model or pick classifier (`anthropic`, `gemini`, `openai`) |
| `-harness-key-env`, `-classifier-key-env` | custom env var names for harness or classifier keys |
| `-outcome-judge-provider`, `-outcome-judge-model`, `-outcome-judge-key-env` | [outcome judge](config.md#a-judged-outcome) overrides; on keyless runs too (their judged checks and the readiness judge) |
| `-no-ready-judge` | keyless runs' readiness up to auth from the facts alone ([the readiness judge](../author/keyless.md#the-readiness-judge)) |
| `-with-peers`, `-allow-barred-peers`, `-probe-timeout` | probe peers; [probe deadline](spend.md#exit-codes) |
| `-standards` | which [standards](standards.md#selecting-standards) to check |
| `-locks` | exclusive [lock hook](../extend/storage.md#a-lock-hook) |
| `--sax-dir`, `-version` | checkout root only for a checkout build installed elsewhere (release binaries refuse it); print version and commit (`sax version` or `sax -version`) |
| `-inventory` | [site inventory](crawl.md#in-the-report) path |

## Exit codes

Matches the typed error codes in [errors.md](errors.md):

- `0`: done (findings are results, not failures).
- `1`: environment (`E-*`) or run failure.
- `2`: usage or config error (`U-*`, `V-*`), missing `--max-usd` (`U-NEEDS-CAP`) or `--harness` (`U-NEEDS-HARNESS`), or stopped for human approval (`R-APPROVAL`, `R-LIVE`, with `data.approval` under `--non-interactive`, [commands](commands.md#for-agents-and-ci)).
- `3`: hard cap reached (`R-CAP`, [spend](spend.md#exit-codes)).
- `4`: a `--fail-on` threshold broke (`T-FAIL-ON`).
- `5`: too few attempts were graded to judge `--fail-on` (`T-UNJUDGED`).

Ctrl-C stops cleanly after the step in flight ([interrupting](spend.md#interrupting)).
