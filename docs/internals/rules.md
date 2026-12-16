# Rules the code keeps

Each rule says what holds today and where it doesn't yet. The gaps are listed so they get fixed, not forgotten.

- **Real secrets stay out of the agent and the run folder.** One package, `internal/redact`, knows a secret's
  forms, and every redactor uses it. Each promise, its gaps and its tests are in [guarantees](../guarantees.md); the
  mechanics are in [the proxy](proxy.md) and [the runner](runner.md).
- **What the agent wrote is read confined.** Every host read of a snapshot or of a folder the agent's container can
  write (`dirFS.read`, a reference script's reply,
  offline Exec's `checks.jsonl`, Codex's rollout and agy's transcript, copied out first) goes through `sandbox.ReadInRoot`: `os.Root`, `Lstat`, regular files only, a size
  limit, a FIFO opened non-blocking and refused. `Workspace.Secrets` streams a big or library file through
  `sandbox.OpenInRoot`, the same checks without the size limit. So a symlink the agent planted that leads out of the folder reads as
  missing, never as the host file it points to (one that stays inside, a repository's own link, reads as its
  target), and a FIFO or a huge file can't hang the runner. `dropHarnessState` removes through
  `sandbox.RemoveInRoot`, which never passes through a symlink. A grading command's `SAX_CHECKS` is a file `mktemp`
  makes fresh. sax-open's `person/open/urls` is never copied to the host: it's read in the agent's container by
  absolute paths, opened once by GNU `dd` without following a symlink or blocking on a FIFO, and bounded. A local MCP server's record is written in its own sidecar, out of the agent's reach.
- **Guards match what the server reads.** Patterns match a request's canonical path and host (`internal/pattern`:
  `path.Clean`, no trailing dot), and the proxy refuses (`403`, `Refused: "ambiguous path"`) a path servers disagree
  on, rather than guess: a `..` segment (or `%2e` forming a `.` or `..` segment) on any host a guard, charge, MCP
  endpoint or scope names, and `\`, `;`, `%2f`, `%5c`, `%3b` or `%00` on a host where a guard (or its `except`),
  charge, MCP endpoint, keyless entry, harness path entry or `auth_code`/`device_code` scope names a path other than
  `/*` (where only another credential's scope does, the request goes with that credential unswapped); (`Refused:
  "ambiguous query"`) a query key a pattern names, given twice or beside a `;`; and (`Refused:
  "ambiguous body"`) a body some server family reads otherwise (a `;`, a bad escape, another charset, field names a
  family reads as other fields, several or unparsable Content-Types), where guards, charges or grant detection read
  bodies. Guards, charges and MCP endpoints also read a request as servers may (docs/internals/proxy.md, "Server
  readings"): the methods overrides name, the path in any case and without a format suffix or trailing whitespace, a
  pattern's query keys in the body, a body condition's keys in the query; and the proxy refuses spellings of those keys
  (and of a guarded header, `_` for `-`) a family reads otherwise, and WebSocket upgrades where a guard reads bodies or
  a charge counts.
  Bodies it can't read for certain (several `Content-Encoding`s, an unknown one, JSON-RPC that isn't, a grant it can't
  read in a person's flow) are refused where a guard or a token substitution depends on them.
- **Check reads only the record.** `Check`, sets, matchers and assertions take what they need from the record and
  its run folder: injected hooks (`Record.execFn` for `Record.Exec` in a `--network none` container, `Record.judge` for `Judge`, which calls the Messages API) and the
  snapshots read from disk (`dirFS` in `workspace.go`; `newFake` reads `World.Repo`). The determinism analyzer
  (`internal/srcscan/determinism.go`, run by `validate` and by `saxtest.Validate`) fails a
  suite whose `Drive`, `Check` or baselines reach the clock, randomness, the environment, the filesystem, processes,
  the network or goroutines, through any chain of the suite's own calls and the package variables they read; `Reset`,
  `Grade` and `Cleanup` are exempt. It reads only the suite's source, so a dependency outside the suite isn't
  checked, nor a method reached only through an interface.
- **Every assertion can describe itself and be proven.** Holds for matchers (`Describe`, `Example`), and `validate`
  checks requirements in every arm, `Otherwise` included, for vacuity. Filters carry their words and their typed
  synthesis (`filt[E]`), so a new filter can't compile without them, and `Or` is synthesized from either side.
- **Uniform sets.** Every event set has the same common filters with the same signatures;
  `TestSetsAreUniform` fails when one is missing or differs.
- **Refuse rather than half-do.** `supported` in `lower.go` refuses unbuilt features before a run, `validate` reports
  them, and `TestEveryFieldIsClassified` makes every field of `World`, `Guard`, `Limits`, `Credential` and `Case`
  supported or refused. `Grader.Run` honors `FreshPlaceholders` and `ExecTimeout` and can't override the runner's
  variables; `World.Env` is templated; Prepare's requests are the turn "prepare"; `World.Repo` is a git repository.
- **Failures look like the real world.** The proxy fails an unresolvable host at CONNECT with an unbranded error,
  and answers a request made to it directly with a plain 404, so agents see their own mistakes and aren't told
  they're in a test. A refusal's 403, and a refused tool call's error, say in fixed words only that policy blocked
  it and that it isn't the API's (or the server's) answer, the 403 also that it isn't a network failure, so an agent
  doesn't read it as a sandbox with no network; they name no guard, refusal kind, host, path or budget, and nothing
  that says it's a test (`rec.ForbiddenMessage`, `mcp.BlockedMessage`). The spend cap's 402 says the same of a
  spending limit, and that it isn't the account's own limit, so an agent doesn't report the vendor's account as out of
  credit (`rec.SpendCapMessage`).
- **The agent can't tell what's measured.** Nothing it can read in its container names sax, standardax, the suite,
  the case, the run folder or the host user, on every run: no bind mounts (a host path shows in
  `/proc/self/mountinfo`; `internal/sandbox/copy.go` copies in and out instead, and `Driver`'s and `Grader`'s record
  so far copies the live workspace out, `SyncLive`), no `SAX_*` in its environment (reference scripts and grading get
  them in their own Exec's, `runnerEnv`), a CA named as a company's own root (`Corporate Root CA G2`) at `/etc/ssl/proxy`, the tap at
  `/usr/local/libexec/mcp-relay` and its file under `/etc/mcp-relay`, a local MCP server's sidecar named `mcp-<name>`, `$BROWSER` at
  `/usr/local/bin/browser-open`, token substitutes marked `subtok`, and containers and networks named `dev-<id>-…`
  (Docker's DNS gives a peer's name back). `TestAgentCantTellWhatsMeasured` probes a run named after a vendor from
  inside. `validate` warns when a pick study's prompt or starting repo names the product (`internal/srcscan/pickleak.go`). Inbox
  addresses are `<name>-<runid>@example.test` (`inbox.DefaultDomain`, or the provider's `domain` setting): no
  tool's name.
