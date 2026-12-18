# Running sax in CI

Two GitHub Actions workflows, one per way of using sax: [`sax.yml`](sax.yml) for a Go suite, and
[`sax-check.yml`](sax-check.yml) for a `vendor.json` checked with `sax-check`. Neither fails on what agents did, which
varies from run to run; each posts the report as the job's summary.

## A Go suite: sax.yml

[`sax.yml`](sax.yml) is a GitHub Actions workflow for a vendor's repository that holds a Go suite (its own Go
module, here `sax/`, with its command at `sax/cmd/acme`). On each pull request that touches the docs or the suite it:

1. **validates** the suite offline (`validate`: free, no keys), and fails the pull request on a finding;
2. **runs the cases the change affects:** `test -changed origin/<base>` selects the cases whose `Pages` or `Sources`
   changed against the pull request's base branch, two runs each (`-n 2`);
3. **caps the spend:** `-max-usd` refuses to start when the estimate is over it or partly unknown (exit 3, nothing run); the workflow
   turns an estimate over the cap into a warning, and a partly unknown one (a case without `Limits.USD` and no
   `-history`) into a failure, since nothing would ever run. It never passes `-yes`, which would start past the cap.
   Its actions are pinned by commit SHA. The
   suite's own `sax.Budget` and each case's `Limits` still apply during the runs;
4. **posts the report** as the job's summary: the checklist (`report`, plain with `NO_COLOR=1`) with `report -json` under it, and keeps
   `report.json` as an artifact (`sax-report`) for 14 days. The runs' JSON files (`record.json`, `verdict.json`,
   `judgments.json` and the rest sax writes redacted) are kept too (`sax-runs`), but only when sax exited 0 or 3,
   every run torn down: a job killed part way, or a sax that failed or crashed, can leave a run with files its
   teardown would have removed. No snapshot, workspace or proxy file is kept: a file redaction couldn't clean stays
   in the run folder (only a run storage leaves it out), and the upload would follow an agent's symlink. For whole
   run folders, store the runs (`-store`, [storage](../../docs/extend/storage.md)).

To use it: copy it to `.github/workflows/sax.yml`; change `paths`, `SUITE_DIR`, `SUITE_CMD`; add each key the suite's
credentials name as a repository secret (a sandbox account's, never production's) and map it to the variable the
credential reads (`ACME_API_KEY: ${{ secrets.ACME_TEST_API_KEY }}`). A fork's pull request gets no secrets, so its
`run` job is skipped; `validate` still runs.

## A vendor.json: sax-check

[`sax-check.yml`](sax-check.yml) is for a repository that holds a `vendor.json` ([sax-check](../../docs/check/README.md))
and no Go suite. It builds `sax-check` from a pinned sax (`SAX_REF`) and runs two jobs:

1. **static**, after each successful deployment (`deployment_status`), daily and by hand: find's probe alone
   (`-static-only`: free, no keys, no Docker). It posts `report.txt` as the job's summary, keeps the report for 14
   days, and fails the job on a failing hard blocker (below);
2. **full**, on Mondays and by hand (`full`): find's probe, keyless agent runs (use) and the pick study under `MAX_USD`
   (`-max-usd`, never `-yes`). It needs Docker (the runner has it) and the model keys `ANTHROPIC_API_KEY`,
   `CODEX_API_KEY` and `GEMINI_API_KEY` as repository secrets (pass `-harness` for a subset with fewer keys); keyless
   runs need no key of yours. It posts the report and fails only when
   sax-check couldn't make it (exit 1, the reason in the report's warnings); exit 3, refused or stopped for cost, is a
   warning. It keeps sax-check's report files (`sax-check-full-report`) for 14 days, and the runs' JSON files
   (`sax-check-full-runs`) only when sax-check exited 0 or 3, as `sax.yml` does. Delete the job to stay free.

To use it: copy it to `.github/workflows/sax-check.yml` and change `VENDOR_JSON`, `SAX_REF` (a release tag or a
commit) and `GATE_CHECKS`. The copy here pins a commit of sax's own history, which a release checks before it's
tagged.

### Gating on hard blockers

sax-check exits 0 whenever it writes a report: findings are results, not failures. The static job gates with `jq`
instead. Each row of `report.json`'s `checks` is one check's result. A **hard blocker** is a probe check no agent
gets past (robots.txt blocking agents, a bot wall, a soft 404; the Hard column in
[checks](../../docs/check/checks.md#find)); it is the only probe check whose `result` can be `fail`, so this step
fails the job on those rows (`source` `probe`, `result` `fail`):

```bash
failed=$(jq -r --arg only "$GATE_CHECKS" '
  ($only | split(" ") | map(select(length > 0))) as $ids
  | .checks[]
  | select(.source == "probe" and .result == "fail")
  | select(($ids | length) == 0 or (.check | IN($ids[])))
  | "\(.check): \(.name): \(.detail // "")"
' report.json)
[ -z "$failed" ] || { echo "$failed"; exit 1; }
```

`GATE_CHECKS` chooses which gate: blank for every hard blocker, or a space-separated list of check IDs
(`robots_purpose blocking_layer no_js_text`) to start with the ones you've fixed. Not gated, deliberately: an
inconclusive result (a robots.txt or page answering 5xx or 429, seen once), a check the probe couldn't test (when
robots.txt keeps it off the API, the report names those), and checks agents decide (`source` `agents` or
`probe+agents`), which vary from run to run.

## Tests

`go test ./examples/ci` checks both workflows: their syntax (actionlint when it's installed, else a YAML parser),
actions pinned by commit SHA, and that every sax and sax-check command in them uses flags they have, with the cap and
the summary in place. For `sax-check.yml`, it also checks that the listed hard blockers are the catalog's and runs
the gate's `jq` program on sax-check's own `report.json` golden: it names exactly the failing hard blockers, only
those `GATE_CHECKS` lists, and nothing once they pass.
