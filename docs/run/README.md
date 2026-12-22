# Running a suite and reading results

Read this when you have a suite and want to run it, repeat it across harnesses, read what happened, or feed the
results to another program. Every command is the suite's own: `go run ./cmd/<suite> <command>` (or a built binary),
from the suite's directory or with `-suite-dir`. A suite at `evals/sax` builds `sax`, shadowing the CLI
([adapting](../author/adapting.md#the-rules)).

This section doesn't cover writing cases ([author](../author/README.md)), `fix` ([improve](../improve/README.md)) or
sax's internals ([internals](../internals/README.md)).

## Recipes

- **Run one case once:** `test -case use/quote -run-dir out`. The run's folder is `out` itself.
- **Run the cases tagged `smoke`, on Codex, 5 times each:** `test -tag smoke -harness codex -n 5 -run-dir out`. Each
  run lands in `out/<case ID with / as _>/codex/<i>`; a second invocation adds runs. Selection flags
  (`-label k=v`, `-tag`, `-page`, `-changed <base>`) and repeats are in [running cases](running.md).
- **Run on several harnesses:** `-harness claude-code,codex,agy`; `-model`, `-image` and `-harness-key-env` then take
  `harness=value,...`. Keys, models and prices: [harnesses](harnesses.md).
- **Cap the whole invocation's spend:** `-max-usd` (or `sax.Budget(usd)`, the lower) stops the runs once they've
  spent it; `run` first prints what they're expected to cost and refuses (exit 3) when that's over the cap, or
  partly unknown, unless `-yes` ([running cases](running.md#refused-for-cost)).
- **Give a heavy build more room:** the agent's container gets 8 GiB of memory, 4,096 processes, 4 CPUs and, where
  Docker's storage driver can cap it, 32 GiB of storage by default; `-agent-resources memory=16g,pids=8192,cpus=8,disk=64g`
  (any of them, or `none`) raises them on `run` and `fix`.
- **See why runs failed, for an agent to read:** `report -failures out` (`-json` for JSON): per case, a table of the
  failed requirements and checks, then each failing assertion with up to 5 sample runs: what it matched or the run's
  last failed requests and commands, a grading command's outcome, the judge's reason, the reply and the run's files,
  at most 32 KiB. [reports](reports.md#-failures).
- **Try your change once before a paid `fix`:** `test -case use/quote -run-dir trial -pages https://docs.example.com/=out`
  (or `-pages-url`, `-shim`, `-package`, `-skill`, `-files`, as `fix` takes them). The run is recorded as your change's:
  `report` marks it and `accept` refuses it. [running cases](running.md#a-trial-run-with-your-change).
- **Compare two folders of runs:** `report -compare before after`: each assertion's passes in both (`k/n → k/n`) and
  whether it went up or down, adjusted for the number of rows compared (`-json`: the difference, its 95% interval
  and its adjusted p-value). [reports](reports.md#-compare-base-candidate).
- **Read the results as a checklist:** `report out` (a column per harness, a row per assertion; `-v` the detail,
  `-json` the same as JSON). [reports](reports.md).
- **Get each run's values for a spreadsheet or jq:** `report -runs runs.jsonl out` (JSON Lines).
  [reports](reports.md#-runs-file), [schemas](schemas.md#report--runs-lines).
- **Find one run's cost:** its `record.json`: `agent_usd` (the agent's model spend), `judge_usd` (judging it) and
  `cost_usd` (their sum); `vendor_usd` is what it spent on the product. `run -case` prints the split.
- **Find why a run is "incomplete" or "stopped":** `record.json`'s `incomplete` (why sax couldn't observe the whole
  run) and `stopped` (the limit that ended it: `timeout`, `turn limit`, `usd limit`, `suite budget`,
  `vendor budget`). A stopped run is incomplete, not failed: it's left out of pass rates and listed, with its
  limit, in `selection.json`'s `stopped` (in `fix`, the case's own limits count as failures). [the run folder](results.md).
- **Judge a saved run again:** `judge -run-dir out` (the case is record.json's; judged assertions cached in `judgments.json`).
- **Show what a suite touches before running it:** `manifest`; `manifest -diff accepted` for what changed since
  the last acceptance. [reports and the manifest](reports.md#manifest-manifestgo).
- **Pin images and models:** `pin` writes `sax.lock`; `accept -run-dir <dir>` records a reviewed run (of the case record.json names).
  [lock](lock.md).
- **Read results from your own program:** run the suite's command as a child process, then
  `results.LoadSelection(dir)` and `results.Walk(dir)` (`go doc github.com/standardax/sax/results`).
  [the run folder](results.md#reading-results-githubcomstandardaxsaxresults).
- **Scan a run folder for secrets:** package `scan`. [guarantees](../guarantees.md#scanning-a-run-folder-scan).
- **Keep runs in Cloud Storage:** `-store gs://bucket/prefix` on `run`, `report` and `judge`, once the suite links
  `integrations/gcp` (`import _ "github.com/standardax/sax/integrations/gcp"` in its `main`). `fix` and `pick` keep their runs in their local `-run-dir` (copy the folder to keep it).
  [storage](../extend/storage.md).
- **Give the agent a real MCP server that signs in with OAuth:** `mcp-auth -out <reference> <server-url>` once, on
  your machine (it opens your browser), then an `MCPOAuth` credential naming the reference.
  [credentials](../author/credentials.md#a-real-mcp-servers-oauth-token-mcp-auth), [running cases](running.md#authorizing-with-an-mcp-server-mcp-auth).
- **Run on a bigger machine's Docker:** set `DOCKER_HOST` (`ssh://user@host` or a forwarded socket) and build the
  images there. [running on a remote Docker host](remote-docker.md).
- **Let a coding agent drive sax without the host's Docker socket:** run Docker in a Lima VM with no host folders and
  set `DOCKER_HOST` to its socket. [running on Docker in a local VM](local-vm.md).
- **Run in Modal instead of local Docker:** blank-import `github.com/standardax/sax/backends/modal` in the suite's
  command, then `run -sandbox modal`. [running on Modal](modal.md).

## Reference

- [flags](flags.md): every command's flags, generated from `Main`'s flag sets (`go generate ./...`).
- [schemas](schemas.md): every field of `record.json`, `verdict.json`, `selection.json`, `classification.json` and
  `report -runs`' lines, generated from the `results` package.
- [the run folder](results.md): `selection.json`, the suite's revision, the `results` package.
- [running cases](running.md): selections, repeats, budgets, refusals, `Exclusive`.
- [running on a remote Docker host](remote-docker.md): the Docker backend against another machine's daemon.
- [running on Docker in a local VM](local-vm.md): a daemon a coding agent can hold without root on your machine.
- [running on Modal](modal.md): the Modal sandbox backend's setup, settings and differences.
- [reports and the manifest](reports.md), [lock](lock.md), [harnesses](harnesses.md).

## Exit codes

Every command of `sax.Main` (and `sax`, docs/check/README.md) exits:

| Code | Means |
|---|---|
| 0 | The command did its job. A failed run, a failed verdict (`judge`) and a run its case's limits stopped (`Stopped` is `timeout`, `turn limit` or `usd limit`) are results: read them from the run folders or `report`. `-h` prints the command's flags to stdout and exits 0. |
| 1 | Runs were started and one couldn't be made or saved: an error, a run stopped by a budget whose spend so far was unknown, a run incomplete for any reason other than its case's limits, a file (`selection.json`, `fix.json`, `pick.json`) that couldn't be written, an interruption, a crash (a panic, printed with its stack). `fix` and `pick` exit 1 once their report is printed and saved. `validate` exits 1 for a finding or a failed `-live` reference. |
| 2 | A usage error, or a refusal before anything ran: a bad flag or argument, an unknown or skipped case, a case this build or the sandbox can't support, a key or token that isn't set, an unpriced model under a spend cap, a folder that already holds a run, a `-pages-url` preview on this machine or a private network. `report` and `judge` exit 2 for a folder they can't read or write. |
| 3 | Refused for cost: the estimate is over `-max-usd`, or partly unknown under it, and nothing ran (`run`, `fix`, `pick`). Or stopped for cost: a spend cap alone (the suite's `Budget`, the vendor's budget, a pick study's `MaxUSD`) stopped runs or left them unstarted, every spend known, and nothing else failed; the runs made are saved and the report printed (`run`, `pick`, `pick -reclassify`; `fix` exits 1). |

A run whose MCP OAuth refresh token rotated and couldn't be stored back is an error (1), after its folder is saved.
`mcp-auth` exits 0 once the token is stored, 1 when the authorization or the store failed, and 2 for a usage error or
a refusal before the browser opens.

| Error | What to do |
|---|---|
| `-pages-url: http://localhost:3000 is on this machine, and runs can't reach it …` (exit 2) | The sandbox's proxy reaches public addresses only. Build the docs to static files and pass the folder: `-pages https://docs.example.com=./out`; or deploy a public preview and pass its URL. A private-network address, or a name resolving to one, is refused the same way. |
| `refused: the estimate, about $X, is over -max-usd $Y; nothing was run …` (exit 3) | Raise `-max-usd`, run less, or pass `-yes` (the runs still stop at `-max-usd`). |
| `refused: part of the estimate is unknown …` (exit 3) | Run a model sax prices, set the case's `Limits.USD`, pass `-history` with saved runs, or `-yes` to start anyway. |
| `refused: -max-usd 0 lets nothing paid run …` (exit 3) | Raise `-max-usd`; `-yes` doesn't override it. |
| `-files: … is outside where candidate files go …`, `… has .. in it`, `… is a symlink`, `… is over 32 MiB` (exit 2) | Place files under `/work`, `/home/agent` or `/usr/local/overrides/bin`, from a folder of regular files only ([fix in detail](../improve/fix.md#files)). |
| `-files: … holds a value shaped like a key` or `… holds one of the run's real values` | Take the secret out: the wrapper reads the agent's variables, which hold placeholders the proxy swaps. |
| `run … was made with candidate inputs …, not the live surface` (`accept`) | Accept a run made without `-pages`, `-pages-url`, `-shim`, `-package`, `-skill` or `-files`. |
