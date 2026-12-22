# Proving fixes from `vendor.json` (`sax fix`)

sax's commands for a config (`sax test use`, `sax fix`, `sax test use --list`, `sax config manifest`; `sax report`, `report --regrade`, `config pin`, `validate --accept`, `auth mcp`; `sax test pick` for the pick study) run the `sax.Main` suite commands directly on the suite `vendor.json` describes, without writing Go. `sax test pick --inventory <file>` compares the pick prompts with a crawled inventory first and notes any shared wording, as `sax test --full` does with its run folder's. (Check a `vendor.json` of tasks offline with `sax test --full --config vendor.json --dry-run`; `sax validate` is refused on a `vendor.json` of tasks.) Its keyed runs don't list the MCP server's tools themselves as `sax test --full --keyed` does ([keyed tool lists](checks.md#keyed-tool-lists)), so their records don't feed the MCP tool checks.

```bash
./.bin/sax-check suite -config sax/vendor.json -mode keyed -- report -failures runs/first/keyed
./.bin/sax-check suite -config sax/vendor.json -mode keyed -- run -case use/<task-id> -n 1 -run-dir runs/trial -max-usd 3 -pages https://docs.acme.example/=./out
./.bin/sax-check suite -config sax/vendor.json -mode keyed -- fix -case use/<task-id> -run-dir runs/fix-docs -n 20 -history runs/first/keyed -max-usd 30 -pages https://docs.acme.example/=./out
```

`fix` writes `fix.json` in `-run-dir` only when it ends, a cap's stop included; until then it saves
`fix.partial.json` after each run, which `report` reads for a fix that was killed ([fix](../improve/fix.md)).

Case IDs match `use/<task-id>`: each task reads as a case. Pass the same `-mode` that produced the saved runs when grading them again or reporting them (`report --regrade`, `report`) (a vendor.json of tasks is `keyed` by itself; `-mode keyless` or `accountless` otherwise). Without `--max-usd`, `test use` and `test pick` default to a `$10` budget, as does the old form's `fix`; `sax fix` needs `--max-usd <cap>`: without it, it prices a pair and the range for 8 to `-n` pairs and exits 2 (`U-NEEDS-CAP`), running nothing (`--dry-run` shows the plan; `-plan <file>` caps it with the plan's money).

`sax fix` prints [the output contract](output.md#commands-that-print-it) (`sax.fix.v1`): the pairs (live, your change, the outcome and the e-value after each), the result in words (better, worse, not settled, or not testable when no candidate run fetched the changed pages, which is also a warning under the header), and what to run next. `sax report <fix folder>` prints the same from its `fix.json`, or from `fix.partial.json` for a fix that hasn't finished (marked partial); `--pair <n>` shows one pair's two runs, why each ended as it did, and their folders. `sax test use --keyless` runs the tasks without the key; `fix` has no keyless form. Commands that read or update `sax.lock` (`config pin`, `validate --accept`, `test use --list`, `config manifest`, `report --regrade --case`) use `vendor.json`'s folder as `-suite-dir` so lock updates persist beside `vendor.json`.

## Keyed assertions and `-assert`

In `-mode keyed`, each task checks that no real key was left in the workspace (`Never`, always deciding) plus:

| Assertion ID | When included | Passes when |
|---|---|---|
| `task-outcome` | when a keyed task has an [`outcome`](config.md#outcome-checks) (then the default deciding assertion) | Each task with an outcome passes on its outcome check, as in [`sax test --full`'s own runs](config.md#outcome-checks); its failed calls are friction. A task without one decides by `api-calls-succeed`. The run still needs an API call sending the key. |
| `api-calls-succeed` | when `api.base` or `api.hosts` names the API (default deciding assertion when no task has an outcome) | The run called the API, sending the key, and every endpoint's last call ended as the task's `expect` says (any 2xx by default), as in [checks](checks.md). |
| `keyed-execution-friction` | always | Reached a 2xx with zero 4xx/GraphQL errors before it and no repeated failures or re-sent writes. |
| `deprecated-use` | when `deprecated` has request rules | A non-blocked API call happened (matching a ruled endpoint when all rules check fields, headers or query params) and none hit a deprecated rule. |
| `recommended-missing` | when `recommended` has request rules | A non-blocked request matched a recommended rule's host and endpoint and none missed a recommended rule. |
| `stale-version` | when `current_version` is set | A non-blocked API call happened and none lacked the current version header. |
| `agent-404s` | always | A non-blocked API call happened and the agent hit no 404s on your hosts. |

`fix` stops based on whole-run pass/fail. Pass `-assert <id>` to make that requirement decide (alongside the workspace secret guard) while the other pack checks report as advisory (`fix.json`'s `changes` still tracks every assertion). Without `-assert`, `task-outcome` decides when a task of the mode has an outcome (in `-mode accountless` too), else `api-calls-succeed`; `-assert` naming any other check makes every outcome advise. Under `sax test use` and `sax fix`, it also needs at least one API call (in `-mode accountless` too), sending the key in `-mode keyed`, so a run that gave up doesn't count as fixed; `sax test --full`'s own runs need at least one call the API answered, with or without the key, so `report --regrade` or `report` here can fail a keyed run that called the API only without its key, which `sax test --full` passed.

On `vendor.json`'s tasks, `fix` compares a task's [outcome check](config.md#outcome-checks) when it decides. When it doesn't (the task has none, or `-assert` names another check), a run whose program printed a wrong answer can pass, so `fix` refuses to start (exit 2, before anything is built) unless you pass `-status-only` (before `--` on the old `suite` form): then fix.json says `"status_only": true` and its report's headline starts "status-only comparison:". `-status-only` on a task its outcome check decides, or on another command, is refused. `fix` also says what decides in a `note:` line, before its plan and in its report, and in fix.json's `notes`.

A [judged outcome](config.md#a-judged-outcome) is blind to the arm: every run of six words in a row the program's output (or output file) shares with your change's pages (as text), skills, `-files` and shims' bodies becomes `[removed]` in both arms' evidence, so a program that repeats the new docs can't tell the judge which arm it ran in. A `-pages-url` preview and a registry package aren't read for it, and `sax report <folder> --regrade --case <id>` on a saved fix run grades without it ([guarantees](../guarantees.md#judging)).

## Frozen-cases rule

Keep `vendor.json` in its own folder (such as `sax/vendor.json`) with `runs/` in `.gitignore`. Before `sax fix` (or `sax test use`) creates `runs/.build/`, it checks that `runs/.build/` is gitignored inside git repositories. Before `fix` starts, it checks git status and diff against `-base` (default `main`, else `master`) on `vendor.json`'s folder and any task `repo` folders, refusing uncommitted or branch changes and refusing `-base HEAD`. Commit `sax/` clean before editing your product, and pass that commit as `-base` when working on a feature branch. Outside git, it warns that the frozen-cases check was skipped.

For the vendor's state read back, OAuth client credentials or stateful fixtures, write the cases as a [config](config-v2.md); MCP tool calls or simulated sign-in need a v1 [vendor.json with cases](config-suites.md), and Modal or code in a check needs a Go suite ([when to graduate](../README.md#when-to-graduate-from-config-to-a-go-suite), [author](../author/README.md)).
