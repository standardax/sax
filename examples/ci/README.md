# Running a suite in CI

[`sax.yml`](sax.yml) is a GitHub Actions workflow for a vendor's repository that holds a sax suite (its own Go
module, here `sax/`, with its command at `sax/cmd/acme`). On each pull request that touches the docs or the suite it:

1. **validates** the suite offline (`validate`: free, no keys), and fails the pull request on a finding;
2. **runs the cases the change affects:** `run -changed origin/<base>` selects the cases whose `Pages` or `Sources`
   changed against the pull request's base branch, two runs each (`-n 2`);
3. **caps the spend:** `-max-usd` refuses to start when the estimate is over it or partly unknown (exit 3, nothing run); the workflow
   turns an estimate over the cap into a warning, and a partly unknown one (a case without `Limits.USD` and no
   `-history`) into a failure, since nothing would ever run. It never passes `-yes`, which would start past the cap.
   Its actions are pinned by commit SHA. The
   suite's own `sax.Budget` and each case's `Limits` still apply during the runs;
4. **posts the report** as the job's summary: the checklist (`report -ascii`) with `report -json` under it, and keeps
   the run folders and `report.json` as an artifact for 14 days (they hold no real values: sax redacts every run
   folder).

To use it: copy it to `.github/workflows/sax.yml`; change `paths`, `SUITE_DIR`, `SUITE_CMD`; add each key the suite's
credentials name as a repository secret (a test account's, never production's) and map it to the variable the
credential reads (`ACME_API_KEY: ${{ secrets.ACME_TEST_API_KEY }}`). A fork's pull request gets no secrets, so its
`run` job is skipped; `validate` still runs.

`go test ./examples/ci` checks the workflow: its syntax (actionlint when it's installed, else a YAML parser) and that
every sax command in it uses flags sax has, with the cap and the summary in place.
