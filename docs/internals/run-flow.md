# How a run flows

A vendor writes a **suite** in Go: cases (a task for an agent, the world it runs in, and checks) and pick studies
(buyer prompts). `sax.Main` is the suite's command. To run a case, the **runner** (`internal/runner`) starts a Docker **sandbox** whose
only way out is a TLS-intercepting **proxy** that holds the real credentials, drives an agent harness (**Claude
Code**, **Codex**, **agy**, **OpenCode**, **Pi**, **Cursor**, or **chat**, a chat client's agent with only MCP servers) turn by turn, and merges what the proxy saw with what the harness reported into one **record**
(`internal/rec`). The case's `Check` then judges that record with **assertions** built from typed, self-describing
**sets** and **matchers**, some decided by code and some by a **judge** model, producing **verdicts**
(`internal/verdict`). Everything after the run works from saved files, with no agent: a saved record can be
judged again, aggregated into reports, or validated against synthesized records. That isn't the same as no
network: `Judge` assertions call a model provider's API, and `Record.Exec` starts a Docker container. The backends that
can vary (model providers, sandbox backends, secret sources, run storage, Exclusive's locks) are interfaces with
today's behavior as the default ([extend](../extend/README.md)).

## The pipeline

```
 suite (Go)                     sax.Main ─ run / judge / validate / pick / report / fix / list
   │                                │
   ▼                                ▼
 Case{World, Drive, Grade, Check}  internal/runner (Run, given a Spec and Hooks by sax)
                                    │  credentials → placeholders     proxy config (real values)
                                    ▼                                   │
                        ┌── sandbox (internal/sandbox) ───────────────┐ │
                        │  agent container ── internal network ── proxy container (internal/proxy)
                        │   └ harness driver: claudecode | codex | agy | opencode | pi | cursor | reference scripts
                        │     (chat: its loop on the host, its MCP sessions in the agent container)
                        └─────────────────────────────────────────────┘
                                    │ turns + tool events           │ requests.jsonl, issued.json
                                    └──────────────┬─────────────────┘
                                                   ▼
                                     rec.Record (+ workspace/home snapshots)   ← record.json
                                                   │
                         ┌─────────────────────────┼──────────────────────────┐
                         ▼                         ▼                          ▼
                Check(t, *Record)           validate (synth, fake)      report / pick aggregation
                 assertions → verdict.Run    proofs on built records     stats over saved runs
                 (judge for Judge(...))
```

## Follow one run

`acme run -case use/quote -run-dir d` on Claude Code:

1. `sax.Main` lowers the suite (`lower.go`: plain data and the engine, `internal/suite`) and calls `cli.Main`, whose
   `run` command parses flags into `RunOptions`, applies harness defaults, calls `RunSuiteCase` → `runCase`. (With a
   selection or `-n`, it hands `internal/measure` the suite's metadata and `CaseRuns`, and measurement calls
   `RunSuiteCase` once per run, with the run's folder, index and budget share.)
2. `runCase` asks the engine for the case's refusals (`Engine.Refusals`: what this build can't provide, `supported`,
   `worldFindings`, and what the sandbox backend can't guarantee, `backendRefusals`), builds the options' half of the
   `Spec`, and has the engine complete it (`Engine.RunSpec`: the wording, the case as plain data: credential specs,
   the guards and World.Env as callbacks, limits, paths; and `Hooks`: Reset, Drive, Grade and Cleanup wrapped as sax's
   `Setup`, `Driver` and `Grader`). It adds Judge (`Engine.Judge`, with the judge's notes and spend) and calls
   `runner.Run`.
   `Run` makes and claims the run folder (`openFolder`), takes the `Exclusive` locks (`Spec.Locks`, `acquireLocks`), defers its teardown, copies the starting repo (made a git repository), installs
   skills and lets the harness seed the agent's home (`seedWorkspace`), loads credentials (real values resolved through the secret sources
   in one batch, the environment by default; placeholders shaped like them; `startWorld`) and runs `Reset` (`reset`). Each phase is a
   method in a file named for it; `Run` keeps the deferred teardown. Then `sessionPhase` (`session.go`) calls `session` (`limits.go`), which starts the timeout watcher and runs
   `Drive` (steps 3 to 5), then `stop` and the late reads of the proxy's requests and tool calls; `conclude` does the rest
   (the notes and Cleanup at the end of step 5, then steps 6 and 7).
3. `Drive` calls `d.Start(...)`: sax renders the wording, and the runner's `Handle.Start` records it and starts the
   sandbox (`run.startSandbox`, in named steps): it marshals the proxy's config (`proxyConfig`: real values, the guards
   rendered now), writes the relay's and the harness's MCP configuration (`setupMCP`), renders World.Env (`agentEnv`), starts the sandbox through its backend (`launch`: Docker builds the
   proxy binary and hands it the config in its container's environment, never a file), measures its clock and starts
   the browser (`afterLaunch`), runs `Prepare` (`prepare`: its requests are the turn "prepare"), checks the package
   registries through the proxy (`preflight`: an unanswering one ends the run incomplete, as an environment fault,
   before the agent starts; `save` marks it `IncompleteKind` "registry" when that was the run's only fault), lists a remote MCP server's tools itself when `Spec.ListTools` asks (`listTools`: `sax test --full --keyed`'s
   runs, through the proxy with the key's placeholder, its requests in the turn "prepare"), snapshots the starting workspace (`startSnapshot`), starts each local MCP server in its
   sidecar with that snapshot as its `/work` (`initMCP`), and makes the harness's session from the registry
   (`newSession`).
4. Each turn (`run.turn`) first checks the turn limit, then calls the session (`claudecode.Session.Turn` behind its
   adapter), which runs `claude -p` in the agent container and parses its stream into commands, edits, fetches,
   searches, skill loads, file reads, tool calls and narrations (its text between them), and the turn's tokens
   (`rec.Turn.Usage`, every harness's in one accounting); Codex's session also reads its rollout, and agy's its
   transcript, each copied out to a temporary folder, read through `sandbox.ReadInRoot` and removed (`sandbox.ReadOut`,
   `ReadOutDir`), so no unredacted copy outlives the turn; the spend limit is checked after the turn. Everything the agent sends goes through the
   proxy, which swaps placeholders for real values only within each credential's scope and writes `requests.jsonl`
   with real values redacted (and, for `PassTokens`, lists the real tokens it handed over in `passed-tokens.json`;
   for an `MCPOAuth` credential, refreshes the token and lists the new ones in `rotated-tokens.json`).
5. When `Drive` returns: `collect` reads the proxy's record into `rec.Record.Requests` (assigning turns by time,
   through `ReadProxyFile`) and snapshots the workspace and home (through `CopyOut`); `Grade` runs if the case has one, each command on the grading snapshot (`beforeGradeCommand`: the agent's
   processes stopped, then the snapshot made or put back); `stop` (once; also the deferred
   teardown's first step) stores a rotated MCP OAuth refresh token back, then removes the sandbox (the proxy's config
   with it), `passed-tokens.json` and `rotated-tokens.json`; the post-session notes (how
   the run differs from `sax.lock`) are taken; then the case's `Cleanup` runs. On a backend that traces processes
   (`sandbox.ProcessTracer`), `saveTrace` (`internal/runner/proctrace.go`) then writes the stopped sandbox's trace to
   `processes.jsonl`, its times the run's and every argv, path and working directory redacted, reads it back into
   `rec.Record.Trace` (what judging reads; the unredacted trace never leaves the runner) and sets `process_trace`.
6. Judging, through the Judge hook: sax's `newRecord` wraps the record with the secrets and the offline Exec the
   runner gives it; `judgeCase` (`check.go`) runs `Check` and the suite's baselines. The sets a check builds were
   filtered as it built them, so `t.Require(set.Exists())` only asks whether any event is left; `Judge` assertions
   call the judge engine (`internal/llm`). The result is a `verdict.Run`, its notes after the runner's.
7. The snapshots are redacted in place; `record.json` and `verdict.json` are written (redacted, owner-only), and
   `Run` returns them as written, so `measure.PrintRun` prints redacted verdicts. Then the locks are released. With
   `-store gs://…`, `runCase` uploads the folder, minus what a run never uploads and the files redaction couldn't clean.

`judge -run-dir d` repeats only step 6 from `record.json` (and `processes.jsonl`, when the run has one). `validate` runs step 6 against empty and synthesized
records instead of real ones. `validate -live` runs steps 2 to 7 with reference scripts in place of the harness.
