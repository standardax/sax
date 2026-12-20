# Adding a harness

A harness is how a run drives one agent. Each one is a package under `internal/harness/<name>` whose `register.go`
registers its `Def` (`internal/harness`'s registry, linked by `internal/harness/builtin`), plus an image under
`images/`: a new harness lives in sax's module. Its `Def` says everything about it, its home's and MCP servers'
configuration and its sessions included: the runner names no harness. How today's seven (Claude Code, Codex, agy, OpenCode, Pi, Cursor and the chat harness) are driven is in
[the harness drivers](../internals/harnesses.md); read it before writing an eighth.

Nothing outside `internal/harness` names a harness: what sets one apart (its shell
keeping its working directory, the user agent of its own web fetches, the provider serving its models, the
variables that move its state) is a field of its `Def`, and the code that reads runs (checks, pick studies,
reports, the runner's attribution) looks its traits up by name (`harness.Of`), without importing a driver.
`TestHarnessNamesOnlyInTable` fails on any comparison with a harness's name outside `internal/harness`.

## What to build

Adding a harness is one package, `internal/harness/<name>`, plus its image and its prices:

1. **The package:**
   - **Its driver:** runs the agent's CLI in the sandbox through `sandbox.Instance.Exec` (one command per turn, the
     message on stdin, resuming the previous turn's session; `common.RunTurn` runs it, `common.Version` reads the
     CLI's version once, `common.UsageDelta` turns a running total into a turn's tokens), and parses its output into
     a turn's result. Give it a `Parse(transcript)` that re-reads a saved transcript, as the others have, tests over
     recorded transcripts, and a `TestHarnessContract` that runs the conformance suite over them
     (`harnesstest.Run`).
   - **Its `Def`,** registered from its `register.go` (`harness.Register`; the fields are documented in the code):
     its name, its `Rank` (the order of the agents and of their hosts) and whether a run may name it (`Agent`), the
     CLI `pin` reads `--version` from (`CLI`), its default image, model and key variable (`Defaults`; `KeyEnvFor`
     when the key variable depends on the model), the variable its CLI reads the key from (`KeyVar`) and where that
     key may go (`KeyScope`, which must be among its hosts; a `harness.Scope` is a host and a path, nothing else), or
     for a harness whose model names its provider (`provider/model`), the providers it runs on (`Providers`, each with
     its variable and scope, also `harness.Scope`s), the requests its CLI makes with that key (`KeyCalls`, or each
     provider's `Calls`: method, host, path and how the proxy meters the answer, `Meter`; the proxy swaps the real key
     into those requests alone, and `Register` refuses a key with a scope and no calls), the hosts that are
     its own traffic (`Hosts`: model APIs, telemetry, plugin sync, which the proxy records without bodies, in its own
     runs only; its key's scope is added, and a world reaching that scope, or its model hosts (`ModelHosts`: where
     the tokens its key is exchanged for go, Cursor's `*.cursor.sh`, each one of `Hosts`), is refused before the run,
     while another of its hosts the world reaches is the world's in that run; `Register` refuses `*`,
     a bare top-level domain and a wildcard over one), whether its web search can be turned off (`SearchOff`, for
     pick studies' plain mode) or it has none (`NoSearch`: a pick study's default search runs as plain on it), whether its agent has only the world's MCP servers and no
     shell (`ToolsOnly`, the chat harness's), whether it reports dollars (`SelfPriced`) or tokens to price from the
     table (`PriceModel` when it chooses its own model), state under the home that redaction can't clean (`State`,
     removed from the run folder), its own names for providers where they differ from sax's (`ProviderNames`), its
     model's name in its provider's API where it names it otherwise (`APIModel`, agy's, for pick studies' memory
     baseline), and a model check (`CheckModel`).
   - **What it does for a run,** on the `Def` too: its home's configuration (`WriteHome`, into `Files.Home`), its MCP
     servers' (`WriteMCP`, given each server as `MCPServer`; nil refuses a world with MCP servers; a file it mounts
     goes in `Files.Private`; both reach their files through `HomePath` and `PrivatePath`, which refuse a path that
     leaves them), and its session (`NewSession`, given a `SessionEnv`: the sandbox, its CLI's model and sax's name
     for it, the working folder, prices, the servers, web search off, and, for a tools-only harness only,
     `ToolModel`, the model provider's API with the run's key resolved on the host). `Register` refuses an agent with
     no `NewSession`. Where its CLI reads the run's key (its placeholder): `WriteKey` (into the harness's own
     configuration in the home) or `KeyOnCommandLine`, which keep the key's variable out of the agent's shell, or
     `KeyInEnv`, which leaves it there. `Register` refuses more than one,
     and any on a tools-only harness or one that isn't an agent; `harnesstest` requires exactly one of an agent with a
     shell ([the drivers](../internals/harnesses.md)).
   - **Its traits,** the `Def`'s `Traits` when they aren't all zero: its title in reports, whether its shell keeps
     its working directory (`KeepsCwd`), the user agent of the web fetches it makes outside the shell (`FetchUA`,
     attributed to the harness), whether it reports no status for pages its web tool read (`FetchStatusUnknown`), whether its fetch tool reads
     pages on the model provider's side, where sax's proxy never sees them (`ProviderFetch`; set only where verified), the
     provider serving its models (`ModelProvider`, for pick studies' memory baseline; empty when its model names
     one), whether it chooses its own model (`ChoosesModel`), whether it loads `~/.claude/skills` (`ClaudeSkills`),
     the variables that would move its configuration out of the run's home (`StateVars`, which `World.Env` may not
     set), and, for old runs only, whether its plain-mode pick runs searched without the record saying so
     (`PlainSearchedUnrecorded`; a new harness leaves it false).

   Then link it: a blank import in `internal/harness/builtin`. Nothing else changes: the runner, the command and the
   readers of runs find it by name.
2. **An image,** `images/<name>`, built from `images/common` (the shared tools), tagged `<version>-<IMAGE_REV>`, with
   its updater and telemetry off. Nothing in it may name sax or standardax (`go test -tags docker ./images`).
3. **Prices** for its default model in sax's built-in table, `internal/price/default.json`, with its source in
   `internal/price/PRICES.md`; `TestPricesDocumentsDefault` keeps the two equal. Needed even when the harness reports
   dollars, and for every model its CLI calls on the side with its key too (a session title's or a search's small
   model): under a spend cap the proxy refuses a metered model call naming a model the table lacks.

## What its session must produce

The driver's session is a `harness.Session` (`internal/harness`): `NewSession` returns it, and the runner plays it
(`play`, applying the turn's notes). `Session.Turn(ctx, name, message)` returns a
`harness.TurnResult`:

- `Reply`: the turn's final reply text.
- `Events`: the turn's commands, edits, fetches, searches, skill loads, file reads, tool calls, narrations and
  rejected calls, each in the order the agent started them, with `At` as an offset from the turn's start (the runner
  sets `Turn` and the source).
- `CostUSD`, the turn's cost: the harness's own dollars, or the driver's pricing of the turn's tokens with the
  session's price table (the runner adds what the driver says and prices nothing itself), and `Usage`, the turn's own
  tokens (not a running total); `Unpriced` names a model the table lacks, which stops a capped run.
- `Version` and `Model` when the harness says them; `Raw`, the transcript as received (kept redacted); `Notes` for
  the run's notes, in order, with `NoteOnce` naming those kept only the first time the session gives them (a
  model with no price: `NoPrice`), and `Cut`, what of the turn's output the driver cut, which the runner notes first.
- `Close` ends the session's own processes before the sandbox goes (a no-op for most).

A turn that ended without a result returns what it parsed and an error, never a silent empty reply. The agent's
traffic needs nothing from the driver: the proxy records it. Its credential (`KeyVar`) reaches the agent as a
placeholder, like any other.
