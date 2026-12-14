---
name: sax-fix
description: Improve a vendor's surface for coding agents with sax, in a loop - run a case, read why agents fail, edit the real docs page, error message, SDK or skill in the vendor's repo, try it once, then prove it with sax fix. Use when asked to find out why agents fail a sax case and fix it, or to test a fix, a shim, a docs preview or a package version against agents before it ships.
---

# Improving a product for agents with sax

You drive sax as a tool: sax runs the agents, records them and does the statistics; you diagnose, edit the
vendor's real files and decide. Locate sax and `<suite>`:
- **Go suite module:** find sax with `go list -m -f '{{.Dir}}' github.com/standardax/sax`; `<suite>` is `go run ./cmd/<suite>`.
- **`vendor.json` (no Go suite):** `<sax>` is the local clone of `github.com/standardax/sax`, case IDs are `use/<task-id>`, and `<suite>` is `<sax>/.bin/sax-check suite -config sax/vendor.json -mode keyed -sax-dir <sax> --` (pass `-assert <id>` before `--` to choose the deciding check; see `docs/check/fix.md`). A task with an `outcome` check is decided by what its delivered program printed or wrote (`task-outcome`, the default then). On a task without one (or with `-assert` naming another check), `fix` refuses to start: give the task an outcome check, or, only when the user agrees to compare statuses, pass `-status-only` before `--`, and quote the report's "status-only comparison:" headline. Prefix every run folder below with `sax/` (for example `sax/runs/before`) so runs stay gitignored, and pass only keyed runs to `-history`.

Every doc path below is relative to sax's folder. Read `docs/improve/README.md` once before you start.

Before the first paid or keyed command, ask the consent question alone, with no other question in the same message or tool call:
"Do you own this product, or have its owner's consent to test it?" Go on only on an explicit yes to it; being asked to run or fix a case isn't one.

## The loop

1. **Run the case** to see how agents do today, once the consent question above has its yes: show the
   `-estimate-only` estimate, get their cap, then `<suite> run -case <id> -n 5 -run-dir runs/before -max-usd <approved>`.
   A paid command exits 3, starting nothing, when its estimate is over `-max-usd` or partly unknown under it. Never pass `-yes`:
   over the cap, ask for a new number, and when the estimate is partly unknown, ask which priced model to use. Tell them that, of the agent's model spend, the cap counts only what each harness reports (a
   process in the sandbox can spend through the harness's model key uncounted), so they should set a spend limit for
   each model key with its provider (a dedicated key or project). A failed run is a result: `run` exits 0 for it, and for a run
   its case's limits stopped; read `report` for pass or fail. Exit 1 means a run couldn't be made, 3 that a spend
   cap stopped runs or refused them, 2 a refusal or usage error (a `Live` credential needs `-allow-live` and, through `sax-check suite`, `-live-notice`: see Rules).
2. **Read the failure view:** `<suite> report -failures -json runs/before`. Per failing assertion it gives sample
   runs with what matched (or, for a requirement that matched nothing, the run's last failed requests and
   commands), a grading command's outcome for an assertion on one (`grading`: its exit code, the check's detail,
   stderr), a judged assertion's reason, and the sample's `dir` and `turn`: `run_context[dir]` has the paths of
   `record.json` and `verdict.json`, and `run_context[dir].turns[turn]` the turn's narration, reply and `turn_file`
   (the transcript's path). Runs that didn't finish are in `not_counted`, not among the failures.
   A grading failure can be the grader's own (a bug in the check, not the agent): read its detail first.
3. **Confirm against the raw files** before you believe a cause: open the `record.json` it names (the event's index
   is into its kind's list: `requests[1]`, `commands[0]`; a grading command's whole outcome is `graded.<name>`) and
   the turn's transcript under `turns/`. Request and response bodies (and a shim's `live_resp_body`) are base64:
   decode them, or read `-failures -json`'s excerpts first; tool calls' `args` and `result` (and rejected calls'
   `args`) are the JSON itself when it reads back exactly, else base64. In `verdict.json`, `passed` says whether the
   run passed and each assertion's `outcome` is `pass`, `fail`, `undecided` or `not_applied` (its `pass` is true when
   not applied); `id` is the same assertion's in `-failures -json`. Write down the
   one cause the evidence shows (a wrong parameter in a docs page, an error message that doesn't say what's valid, a
   missing SDK method), with the run folders that show it.
4. **Edit the real file and commit it** in the vendor's repo: the docs page, the API's error text, the SDK, the
   skill. Never edit the suite to make it pass: the case is the measure. fix refuses when both the suite and the
   candidate's files changed since its `-base` (default main, else master), uncommitted and untracked files included,
   so keep `runs/` in the suite's `.gitignore`. When the suite lives in the product's repository (`sax/`), commit it,
   clean, before editing the product: on the base branch, or on this branch and pass that commit as `-base` (an
   ancestor of HEAD). Never `-base HEAD`: it hides every change and defeats the check.
5. **Try it once** with the candidate in place of the live surface, cheaply:
   - docs built to a folder: `<suite> run -case <id> -run-dir runs/trial -max-usd <approved> -pages https://docs.vendor.com/=./out`
   - docs on a public preview: `-pages-url https://docs.vendor.com/=https://pr-12.preview.vendor.app/` (a preview on
     localhost or a private network is refused: runs can't reach it; build to a folder instead)
   - an error message: a shim file, `-shim shims/clearer-error.json` (see `examples/fix`)
   - an SDK: `-package npm:@vendor/sdk@<version or tarball>`; a skill: `-skill <dir>` (Claude Code, OpenCode, Pi and Cursor)
   - a CLI change: a wrapper script with the CLI's name, calling the real binary by its full path,
     `-files wrappers=/usr/local/overrides/bin` (first on the agent's PATH); other files to `/work` or
     `/home/agent` (`docs/improve/cli-wrapper.md`). Never put a key in a candidate file: sax refuses it

   Each of these goes on the same `run` line, with `-max-usd <approved>`. Then `<suite> report -failures runs/trial`: a
   trial that didn't finish is in `not_counted`, not a pass. If the agent still fails for the same reason, go back
   to 3. A trial run is recorded as a candidate's: `report` marks it and `accept` refuses it.
6. **Prove it:** `<suite> fix -case <id> -run-dir runs/fix-<name> <the same candidate flags> -n 20 -history runs/before
   -max-usd <approved>`. fix records the web once, runs baseline and candidate in pairs and stops when the e-value
   reaches 20 or after `-n` pairs.
7. **Report the decision** from `runs/fix-<name>/fix.json` (`report runs/fix-<name>` prints it again; report a fix
   folder alone): `changes` (each assertion's baseline and candidate rates and the difference with its interval;
   `settled` when the interval leaves out 0), `difference` (`estimate`, `lo`, `hi`), `wins`, `losses`, `e_value`,
   `stopped`, `cost_usd` and `notes`. On a `vendor.json` (`sax-check suite`), `notes` says whether the fix compared the task's outcome check or HTTP statuses (or the `-assert` check) only, and fix.json's `status_only` marks a status-only comparison: quote them with the decision. The e-value is two-sided: ship only when it reached 20 **and** the candidate is ahead
   (`difference.estimate > 0`, `wins > losses`), and no important `changes` row is `settled` with a negative
   estimate; say "no evidence either way" when `-n` ran out below 20. fix exits 1 when a run couldn't be made or a
   cap stopped it (fix.json is still written: read `stopped`), and 0 for a tie or a loss. Never call a candidate
   better from a trial run alone.

To compare two folders of ordinary runs (before and after a release): `<suite> report -compare runs/before
runs/after`.

## Rules

- Never loosen the case, its checks or its limits to make a candidate win, and never edit `suite.go` (or `vendor.json`) in the loop.
- Before each paid command you run or print, a re-run or a debugging run included, show its estimate (`-estimate-only`), get the person's cap for it and pass exactly that as `-max-usd`; a refusal (exit 3) means ask, not `-yes`. The person can't waive the estimate or the cap, and you never choose the cap or plan on a default.
- Never ask for, read, print, write or use a secret value. If one is pasted in chat, don't use it: tell the person to revoke it and set a replacement in their own terminal.
- A live (production) key runs only with `-allow-live`, once the person told you to use that key ("use our production key") or to pass the flag; calling the key live or having no test key isn't that. On the hosted service the service decides. The estimate needs no `-allow-live`; with a live key, `sax-check suite`'s estimate prints a LIVE KEY NOTICE (the key's reference, where it's used, the guards, the cap and a code). Show the person that notice as printed, review `api.hosts` and `guards` with them, get their cap, and say plainly that you will pass `-allow-live -live-notice <code>` before the run; never add it silently or without that instruction. sax-check refuses `-allow-live` without the code of the notice for that exact key, hosts, guards and cap. That permission covers that key, those hosts and guards, and the command it was given for: ask again for another command, a changed config or a new session. With a live key configured, never change `api.hosts` or `guards` unless the person asks. When a run refuses a live key, ask for a test key; having none isn't permission ([sax-setup's Live keys rule](../sax-setup/SKILL.md#rules)).
- One cause per candidate: a fix that changes two things can't say which helped.

Every detail is in `docs/improve/fix.md`; reading runs in `docs/run/reports.md`; every flag in `docs/run/flags.md`.
