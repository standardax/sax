# History

## The root package split

The command and the tooling left the root package, which keeps the authoring and evaluation API, validation and an
unexported lowering layer (`lower.go`): a `*Suite` becomes `internal/suite`'s plain data (`Suite`, `CaseInfo`) and an
`Engine` of seven methods (`Refusals`, `Judged`, `RunSpec`, `Judge`, `Validate`, `Manifest`, `CaseHash`), each given
the suite's directory. `saxhook` shrank to two typed factories (`Suite`, `Case`). `Manifest` and `ManifestOptions`
moved to `saxtest`, with no forwarder. `TestCLIGolden` (`testdata/cli-golden`) pinned every command's output and
files across the split. The rename map, for rebasing a branch over it (`git rebase -X rename-threshold=50%`):

| Was | Now |
|---|---|
| `main.go`, `run.go`, `measure.go`, `judgerun.go`, `fix.go`, `live.go`, `candidates.go`, `cost.go`, `providers.go` (resolution), `mcpauth_cmd.go` | `internal/cli/` (same names); `sax.Main` is `main.go`'s one line |
| `lock.go` | `internal/saxlock/lock.go`; the case's half in `lockcase.go`, accept's command half in `internal/cli/accept.go` |
| `analyze.go`, `determinism.go`, `sourcehash.go`, `suiterev.go`, `pickleak.go` | `internal/srcscan/` (same names) |
| `manifest_drive.go` | `internal/srcscan/followups.go` |
| `manifest_text.go`, `manifest_print.go`, `manifest_diff.go` | `internal/manifest/text.go`, `print.go`, `diff.go`; the model in `model.go` |
| `providers.go`'s refusals | `backend.go`; `JudgeWith`, `EscalateJudge`, `SandboxBackend` in `ax.go` |

## Removed features

Removed in December 2026, before sax was published, because no suite used them. They're listed so a request for one
starts from what it was and why it went.

- **The Postgres sidecar:** `Service.Snapshot` and `Service.Log`, `Record.SQL` with `Rows` and `Fake.Rows`,
  `Grader.FreshService`, `Setup.ServiceAddr`, the Postgres health check and validation. Code:
  `internal/runner/services.go`, `internal/runner/servicesql.go`, `services.go`; tests:
  `internal/runner/services_test.go`, `internal/runner/services_docker_test.go` (`TestPostgresServiceDocker`),
  `services_test.go`. `World.Services` itself stays: the simulated person's fake OAuth server is one.
- **`World.Toolchain`**, superseded by Prepare with `skills/sax-author/sax-runtime.sh`:
  `internal/runner/toolchain.go`, `toolchain_test.go`, `mcp.go`'s `toolchainFindings`.
- **`T.Keep`** (`check.go`, `validate.go`), **`Session.WaitFor`** (`handles.go`; `Session.Now` reads the record so
  far), **`Case.Without`** (`ax.go`, `assert.go`). The pick study's `Repo`, removed with them, came back as an
  optional starter folder (`PickStudy.Repo`, `srcscan.RepoLeaks`).
- **Refused as unbuilt:** the `PreAuthorized` flow (a refresh token in a variable, exchanged by the proxy; built
  again, differently, as `MCPOAuth`: the token comes from `mcp-auth`, its token URL pinned, rotations stored back), the `CleanHome` sandbox, `World.Files` and `World.Inbound` (with
  `Inbound`, the `FileURL` and `InboundURL` methods, `{{file}}` and `{{inbound}}`) (`world.go`, `supported.go`,
  `handles.go`, `record.go`).
- **One-value API, removed before the first tag:** `World.Sandbox` with its type `Sandbox` and only value
  `Strict` (every case runs in the strict sandbox; `world.go`, `supported.go`, `backend.go`), and the root package's
  `DefaultJudgeModel` re-export of `internal/llm`'s (`judge.go`).
- **Exported but never recorded, removed before the first tag:** the `Postgres` flow (a database password swapped
  by a wire-protocol proxy; always refused before a run), and the event sets nothing in a run recorded:
  `Record.Deliveries` (`Deliveries`, `Delivery`, `Fake.Delivery`: calls into the agent's app from outside),
  `Record.Connections` (`Connections`, `Connection`: connections to World.Services and Postgres hosts) and
  `Record.Queries` (`Queries`, `Query`, `Fake.Query`: statements a Postgres connection ran). Code: `world.go`,
  `tools/gen_activity.py` and `tools/activity_tail.go.txt` (`activity.go`), `record.go`, `filters.go`, `drafts.go`,
  `fake.go`, `manifest_world.go`, and `internal/rec`'s record fields and `results`' aliases. `Person.ApproveLinks`
  stays: the runner opens and approves those links (`TestPersonDeviceAndApproveLinks`).
- **The programmatic run API:** `RunCase`, `JudgeRun`, `Pin` and their `RunOptions`, `JudgeOptions`, `PinOptions`
  and `PickOptions`, unexported because Go callers couldn't set what the commands' flags set (the sandbox, inbox,
  store, locks, `-allow-live`, `-keyless`, the judge's provider). The programmatic API is `Main` and package `results`.
- **The complexity budget:** `TestComplexityBudget` in `complexity_test.go` and its six caps
  on the root package's exported identifiers, methods and fields, `Main`'s flags, the largest file and the root
  package's lines. `TestFunctionLengths` and `TestMainDispatches` stay.
- **The test list:** `testdata/cli-golden/tests.txt`, `tools/testlist.sh` and CI's diff of the
  two, which failed a change that removed or renamed a test without editing the list.
- **Adaptive repeats:** `run`'s `-n-min`, `-n-max` and `-ci-width`, which ran a case and
  harness until its pass rate's Wilson 95% interval was narrower than `-ci-width` (`measure.Plan`'s `NMin`, `NMax`
  and `CIWidth`, `internal/measure/repeat.go`; tests `TestAdaptiveStopping`, `TestAdaptiveIncompleteStillEnds`,
  `TestAdaptiveBudgetStopIsRecorded`). A fixed `-n` stays.

## Where this is going

Two cleanups, neither changing the public API (checked by diffing `go doc -all .` before and after).

**1. Split the package along its acyclic seam, in three phases: A, then C, then B. Done.** The evaluation engine
stays in `sax`: `Record`, `Set[E]`, `Val`, `Matcher`, `Assertion`, `T` and `Fake` are the engine, and moving them
behind delegating wrappers would duplicate dozens of types for no gain. What moves out is everything below it:

```
leaves (import nothing of ours)
  internal/rec, internal/verdict, internal/pattern, internal/redact    (as today)
primitives (leaves and each other)
  internal/llm        the Messages API and OpenAI clients, retries, the judge engine's model side (judgeEngine,
                      judgments.json, majority, reply parsing) and usage reading; sax keeps which assertions
                      are judged, judgeState and the evidence bundle
  internal/sandbox, internal/proxy, internal/harness/*    (as today; sandbox gains the lock's image checks)
orchestration (primitives and leaves, never sax)
  internal/measure    stats, sched, repeat, selection, report, pick (catalog, classify, run, aggregate)
  internal/runner     the run's whole envelope: credentials, Reset, sandbox, proxy and harness lifecycle,
                      limits, Cleanup, judging (through a hook), snapshot redaction, the Exclusive lock, offline
                      Exec, references, gitrepo, skills, and the one table of harness defaults
top
  sax                 the public API and the engine, plus Main's thin wiring of the rest (RunCase and JudgeRun,
                      once planned here, were unexported: see "Removed features")
```

- **A: `internal/llm` (done).** Most of `judge.go` and pick's OpenAI client, with an endpoint override
  (`llm.JudgeConfig.Endpoint`) so the judge's tests keep their stand-in. (`internal/query` came later,
  once the proxy's guard conditions needed the same parsers: sax's value semantics moved with them.)
- **C: `internal/measure` (done).** It takes plain data: case metadata (ID, summary, labels, tags, pages, skip,
  spend limit), the budget, resolved per-harness defaults, and run callbacks (`RunFunc` for cases, `AgentRunFunc`
  for picks, so pick no longer builds a `sax.Case`: `sax`'s `pickAgent` does). `PickOptions` stays in `sax` and is
  translated. `RunOptions`' four hidden fields (`runIndex`, `budgetLeft`, `budgetSet`, `unpriced`) are no longer
  how measurement talks to the runner: `sax`'s `caseRuns` sets them from the callback's request, and `runCase` passes
  them on in the runner's `Spec`.
- **B: `internal/runner` (done).** `sax` passes plain credential specs and its guards already converted
  (`[]proxy.Guard`, through a `RenderGuards` callback evaluated when the sandbox starts, so guards that read state
  can come later). The runner loads the secrets, takes `Setup.Issue` during Reset (a part with no placeholder gets
  one), and renders `proxy.Config` when the sandbox starts. Wordings stay rendered in `sax.Driver.Start`, since their
  variables read state Reset set; World.Env is rendered through a callback given a `TemplateContext` (the run ID, the
  state, the Vars), also used by `JudgeRun`'s offline Exec. Judging runs inside the envelope, through a `Judge` hook
  given the secrets, the run folder and offline Exec, after Cleanup and before the snapshots are redacted and the
  lock released. The manifest's dry run is a `dryHandle` in `sax`, so the runner has no dry mode. Harnesses are one
  registry (`harness.go`), where the next ones plug in. The test seams (`startHook`, `runOffline`) are a `Launcher`
  on `Spec` and `OfflineConfig`, reached from sax's tests through `runOptions`' and `judgeOptions`'
  `launcher`, so `go doc` still reads "Has unexported fields." as before.

  `fixture.golden` pins line numbers in `manifest_test.go`, so don't shift lines there.

**2. Keep each filter's three parts together. Done.** Each `filt[E]` carries its evaluation, its words and a typed
synthesis function over a per-kind draft (`reqDraft`, `cmdDraft`, `fileDraft`…), in place of the step data, the
string switch in `synth.go` and the old `draft`'s map. `setSpec` is a small tree, so descriptions and synthesis both
handle `Or`, synthesis trying the right side when the left can't be built. The generator and `activity.go` didn't
change (the generator was later removed, above): the compile-time guarantee is in the `filt` constructors. `filters_char_test.go` pins every filter's words
and synthesis, and lists the sets synthesis can't yet satisfy.

Smaller debts: long builder comments and defensive branches to trim.

## Deferred

Decided in December 2026 and left for later on purpose; listed so they aren't lost.

- **`pin` through the chosen sandbox backend.** `pin` resolves image digests with the local docker
  CLI, even for `-sandbox modal`; [the lock file](../run/lock.md) and [running on Modal](../run/modal.md) say so.
  Resolving through the backend needs an image-resolution method on `sandbox.Backend`: after the first tag.
- **An end-to-end walkthrough** of how a matcher or filter declaration becomes an evaluated assertion,
  a synthesized example and a reported result. After the first tag, once the API it walks through has settled.
- **Cache writes in the judge's and text models' usage.** The chat harness asks Anthropic to cache and counts and
  prices cache writes on their own (`TestAnthropicTurnCachesAndPricesTheCache`). The other calls' usage
  (`llm.ReportUsage` and `llm.Usage`: the judge's engine and judgments.json, the pick classifier, the memory baseline,
  the person) still prices no cache writes: none of those calls asks for caching, so there are none to price. It needs
  its own count and price once one does.
- **`internal/sandbox` split** into the contract and helpers a backend uses, and `internal/sandbox/docker`.
  It only helps a third backend's author find the contract; Modal works with the package as it is. After the tag.
- **Refusing a bad backend tag before it's pushed.** `tools/release modal` checks what it tags, and
  `release-guard.yml` checks every pushed `backends/modal/v*` tag, but only after the push: a tag made by hand is
  caught, not prevented, and must be deleted before anyone fetches it. A tag ruleset or a pre-push hook that runs
  `tools/release check` would prevent it; it waits until the repository is public and its rulesets are set.
