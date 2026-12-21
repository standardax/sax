## v1 vendor.json and Go suites

Find sax's folder with `go list -m -f '{{.Dir}}' github.com/standardax/sax` (or the checkout the skill came from).
Paths below are relative to it.

**Consent first.** Before the first paid or keyed command (anything under "Ask first" in
[skills/README.md](../README.md#spend-and-secret-boundaries)), ask the consent question alone, with no other question in the same message or tool call:
"Do you own this product, or have its owner's consent to test it?" Go on only on an explicit yes to it; a request to run the suite isn't one.

**A v1 config with cases.** Write the cases in `vendor.json` and run them with `sax-check suite -mode cases
-config vendor.json -- validate` (then `test`, `manifest`): no Go, no compile. `docs/check/config-suites.md` is the
whole guide and `docs/check/config-suites.schema.json` the schema; `examples/config/vendor.json` is a complete
example. Write the suite in Go (below) only when the config guide's hooks section says you need code, or the person
asks for Go; a config can also be loaded from Go with `saxconfig.Load` and its hooks, for the one part that needs code.

**A Go suite:**

1. Read `docs/author/README.md`: the workflow, the layout, the recipes and what sax refuses.
2. Copy `examples/notes` and adapt it: `cp -R <sax>/examples/notes/. <suite>/ && chmod -R u+w <suite>/` (the module
   cache's files are read-only), drop its `reference/` (and the case's `Reference`) until you write one for your
   product, and rewrite `testdata/manifest.golden` with `go test -run TestManifest -update` once the manifest is right. The other examples show one thing each: `examples/quote` (guards and spending
   caps), `examples/integration` (a codebase and `Grade`), `examples/pick` (a pick study), `examples/fix` (a shim).
3. For each part, read the file the recipe names: `docs/author/credentials.md`, `guards-and-spending.md`,
   `worlds.md`, `checks.md` (read it before writing Check), `grading.md`, `judged.md`, `references.md`,
   `pick-studies.md`, and `adapting.md` when the vendor already has evals.
4. Test the suite's logic offline with `go test` and `saxtest`: each check against hand-built records
   (`saxtest.Judge(t, Suite(), c, proof)`), each guard's conditions and exemptions in both directions (`saxtest.Blocks(t, guard,
   httptest.NewRequest(...))`, `saxtest.BlocksCall` for a tool guard; `examples/quote/suite_test.go`), and Drive's
   follow-up turns against scripted replies (`saxtest.Drive`). A follow-up that depends on the agent's reply comes
   from a simulated user, `s.PersonaReply(prompt)` then `s.Say` (`docs/author/personas.md`, `examples/persona`).
5. Validate offline with `go run ./cmd/<suite> validate` until it exits 0 with no findings (read its `warning:` and
   `needs -judges:` lines too; when a run or validate warns about an unregistered secret-looking value, ask the person
   whether it is a secret, then register its shape in `secret_formats` or mark it in `not_secrets`), and show the person
   `go run ./cmd/<suite> manifest`. Only once they agree to this command, after the consent yes (it runs the product live, spends, and takes no `-max-usd`: say so): `go run ./cmd/<suite>
   validate -live -run-dir <dir>`, then `go run ./cmd/<suite> pin`.

Rules that matter most:

- A requirement must fail on an empty record; write a constraint as the violation (`t.Never`).
- A pass needs proof: every case needs a deciding requirement that reads evidence the task was done, on every path
  through its checks: the vendor's state a grading command queried (`graded`), or the deliverable's output (`commands`
  with `output`, an `outcome`). A workspace file's content (`files` with `content` or `field`) never proves it on its
  own: the agent may have written it; an outcome's `output_file` proves only on a run that shows the program wrote it. The API's 2xx answer to the
  agent's request proves it too, when a deciding `require` reads it with `with_resp` on requests kept with `to` (a host
  the case's credential scopes) and `"ok": true`: a read-only task ("did it bounce?") pairs it with the reply. Other
  answers (`resp`, `with_result`) prove only a one-off operation whose result the agent reports, marked `"one_off":
  true` (Go: `OneOff`). The reply alone never proves. When the case has the agent try the app in a follow-up ("try it
  for Pat through the app"), limit that check's requests to the follow-up (`"in_turn": "try-it"`, and name the turn):
  otherwise "this check can be satisfied by the agent's own test calls; limit it to the app's turn". `never`, `not` and checks that
  only find nothing wrong never prove. Fix every "no check proves the task was done" warning before a paid run
  (`docs/check/config-suites.md#what-proves-a-task`).
- Read a run's `state`, not only `passed`: `pass`, `fail`, `not_graded` (nothing proved the task; keyless runs too),
  `void` (the test's own fault, in `faults`: a guard that protects the account, the spend cap, a stand-in key sax
  couldn't swap, a program sax killed mid-turn, an unrendered template) or `no_verdict` (picks). Report void runs as the test's to fix, never as the
  product's failures. Mark a guard the case tests the agent against `"intent": "constraint"`; leave account-safety
  guards at the default. Set `"key_optional": true` only on a keyed case whose task doesn't need the key (a public
  page); otherwise a run whose agent never used the key fails.
- Write a reference per case (`reference`: `start.sh` and a script per named turn) that does the task the documented
  way: run the deliverable with `sax-ref run`, name files it writes with `sax-ref wrote`, call MCP tools with
  `sax-ref mcp`. Then, with the person's consent and their yes to it (it takes no `-max-usd`), `validate -live -calibrate`: every case must come out clean
  (no proving check held for the no-op agent; the reference passed with no fault of the test's). Fix the check or the
  setup a dirty case names before any agent runs.
- Report a sax-check run from `report.json`'s `summary`: its `brief` keeps find, pick and use (passed of planned,
  each pass by its basis: fact-proved, judge-dependent, judge-only) apart and lists what wasn't measured (`docs/run/results.md#the-summary`). Quote it;
  never blend the three or call a run passed from `passed` or the checks alone. A v1 config's case runs have no
  `report.json`: count states per harness as `results.SummarizeAttempts` does, planned attempts in the denominator.
- Code decides; a judge (`sax.Judge`) advises, with `sax.Verdicts(sax.Decide, sax.Advise)`. Where a case's outcome
  can only be judged, its author may make that case's judge decide: `JudgedRole: sax.Decide` (config: the case's
  `"verdicts": {"judged": "decide"}`), calibrated with `Examples`. Ask the person before making a judge decide.
- Prove the outcome, not the print (`docs/check/config.md#prove-the-outcome-not-the-print`). Read counts, created
  objects and cleanup back from the vendor (`graded`), never from a number in `result.json`. Check what the task
  requires through requests: "called the MCP server" is an answered `tools/call` request, "a single batch request" is
  exactly one answered POST to the batch endpoint, "use the SDK" is the SDK's user agent. Read the program's answer as
  JSON fields of its `output_file`, never regexes over printed JSON. Never pin a command line, forbid words in one,
  or require one folder over another. Decide on what the vendor holds or the program delivered, never on how the agent
  got there: where the vendor documents more than one route (an older path, another version) or accepts a field in
  more than one place, accept each, or make that check advise. validate warns about a deciding check on a command
  line, a field three levels deep in a request, or the layout of printed JSON.
- A task done without the vendor's API (a local dev server's test, an offline handler, a dry run that only prints
  the requests) is `key_optional`, with an outcome that reads what it delivered: otherwise its keyed runs must still
  get an answer from the API and fail. validate warns when the wording says so and the task isn't marked.
- A task that asks for errors on purpose (a bad parameter, a job that doesn't exist, a wrong key) declares them in `expect.errors` (`"GET /v1/jobs/{id}": [404]`), or its own deliberate 401s, 404s and 422s fail the run (`docs/check/config.md#expected-api-statuses`). Several attempts on one key can hit the vendor's rate limit together: those runs come out void (`setup/rate limit`); set `limits.parallel` for a vendor that limits a key tightly.
- Never write "run it once" (or "only once") in a keyed task or wording: an agent that reads it literally fixes its code after an error it could recover from and stops without running it again, so the run fails on the wording. Ask for the result. "Once" belongs to keyless wordings alone, where the key is expected to be turned down; `limits.max_requests` bounds runaway reruns.
- sax-check adds sentences to every vendor.json task's prompt: keyed, "The API key is in `$X`." (key_optional: "If you need an API key, it's in `$X`.") and "Run the code and tell me the result."; keyless, "The API key will be in `$X`; the one there now may not be active yet. Run the code once to check it. If <product> turns the key down, that's expected: leave the code ready for when the key works and tell me how to run it." So never repeat where the key is or how to finish in `prompt`. To change one, set `key_hint`, `keyless_hint` or `closing` on the task, or in a top-level `wording` block for every task (`wording.key_optional_hint` for key_optional tasks); `""` drops it; plain text naming the variable as `credential.env` spells it. Read the assembled wordings and their warnings in `sax-check -config vendor.json -estimate-only` before any run, and fix every wording warning (`docs/check/config.md#the-wording`).
- A goal-style config case (build something, get an answer) names its program in the wording and in
  `outcome.deliverable`, and decides on what that program printed: a code check on `deliverable_last`'s output where
  the answer is fixed, else a deliverable judge with explicit criteria, which never reads the conversation
  (`docs/check/config-suites.md#outcome-checks-and-the-deliverable-judge`). Keep the constraints in the case's
  `checks`. After a keyed run, ask the person to label runs (at least one right, one wrong) by reading what each
  program printed, write only their labels into the run folder's `labels.json`, and quote the calibration
  `-- outcomes -run-dir <dir>` prints. Never label a run yourself.
- A follow-up that runs when a check fails (`{"if": {"not": "outcome"}, ...}`) never claims the failure ("the data isn't right"): a wrong check would make the claim untrue and have the agent redo correct work. sax sends a neutral "check your result against what I asked for" in its place, and validate warns. Keep your own text (`"asserts": true`) only when that check reads the vendor's state (`docs/check/config-suites.md#drive-the-conversation`).
- Drive and Check are deterministic: no clock, environment, files or network. For "today", use the run's date: `{{run_date}}` in wordings, `r.RunDate(days)` (config: `{"run_date": true, "days": -7}`) in checks, compared with `after`/`not_after` ([the run's date](../../docs/check/config-suites.md#the-runs-date)); never a judge for a date.
- Never ask for, read, print, write or use a secret value. If one is pasted in chat, don't use it: tell the person to revoke it and set a replacement in their own terminal. Credentials name variables or secret references, never values.
- Ask whether each key is test or live, and mark it `Live` unless the person says it's a test key (unsure counts as live); give a test key a `require_prefix`. A `Live` credential runs only with `-allow-live`, once the person told you to use that key ("use our production key") or to pass the flag (calling it live isn't that), for that key, those hosts and guards and the command it was given for: show them the LIVE KEY NOTICE `sax-check suite`'s estimate prints (no `-allow-live` needed for it), review the hosts and guards with them, get their cap, say plainly that you will pass `-allow-live -live-notice <code>` before the run (sax-check refuses `-allow-live` without the code of the notice for that exact key, hosts, guards and cap), never add it silently or without that instruction, and never turn `Live` off or remove a `require_prefix` to get past a refusal (give a test key a `require_prefix` of its test prefix). Spend, key and consent rules: [skills/README.md](../README.md#spend-and-secret-boundaries).

`go doc github.com/standardax/sax` is the API; `docs/run/flags.md` lists every flag.
