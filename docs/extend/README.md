# Extending sax

Read this when you're adding a sandbox backend, a judge model provider, a harness, a secret source, run storage, a
lock backend or an inbox provider. Each is an interface (or, for harnesses, a table) in `internal/*`, with today's
behavior as the default adapter.

**The registries are internal.** Adapters register through `internal/*` registries (`internal/sandbox`,
`internal/llm`, `internal/secrets`, `internal/store`, `internal/lock`, `internal/inbox`), so Go's `internal` rule
keeps code outside sax's import path from adding one. A new backend, provider or store lives in this repository: add
it in a pull request to sax. Three shapes:

- **Built in:** registered by its own package's `init` (Mailpit, the environment and `file://` secrets, local storage
  and locks, and the judges anthropic, openai, openai-decisions, gemini and gemini-decisions). Every suite has it.
- **An integration without a dependency:** an internal package with an idempotent `Register()`
  (`internal/secrets/onepassword`, `internal/secrets/gcpsm`, `internal/store/gcs`, `internal/lock/gcslease`,
  `internal/llm/jev`, `internal/inbox/mailtrap`), and a public opt-in package, `integrations/<vendor>`, whose `init`
  calls it. A suite links it with a blank import in its `main`
  (`import _ "github.com/standardax/sax/integrations/gcp"`); without it, the name is refused, by `validate`, the
  flags and `sax.lock`, with that import line (`internal/optin`). Add its name to the registry's unlinked table, so
  the refusal and the flags' help name the package.
- **An integration with a dependency:** a nested module below the module root (`backends/modal`, with Modal's SDK),
  which may import sax's internal packages and register from its `init`; a suite opts in with a blank import, so
  Modal's SDK stays out of sax's core module.

`TestCoreLinksNoIntegration` checks the core (`sax`, `results`, `checks`, `saxtest`, the runner) links no
integration. Suites only choose among the registered ones, by name: the options `sax.JudgeWith`,
`sax.EscalateJudge`, `sax.SandboxBackend` and `sax.InboxProvider`, flags (`-judge-provider`, `-sandbox`, `-store`,
`-locks`, `-inbox`) and `sax.lock`, which records a choice only when it isn't the default.

This section doesn't cover writing suites ([author](../author/README.md)) or how the runner works around these
interfaces ([internals](../internals/README.md)).

## Recipes

- **A sandbox backend** (a cloud sandbox): implement `sandbox.Backend` and `sandbox.Instance` and declare its
  `Capabilities` honestly; without `StrictEgress` it runs no credentialed or guarded case. Modal's
  (`backends/modal`) is the cloud example.
  [sandbox backends](sandbox-backends.md); `go doc ./internal/sandbox`.
- **A judge model provider:** implement `llm.JudgeProvider` (and `TextModel` for pick's classifier, `ToolModel`
  for the chat harness) and register an `llm.Provider`, built in or as an integration.
  [model providers](judges.md); `go doc ./internal/llm`.
- **A coding-agent harness:** a driver package registering its `Def` (`internal/harness`).
  [harnesses](harnesses.md).
- **A secret source** (a new `scheme://` reference): `secrets.Source`, registered with `secrets.RegisterScheme`.
  [secret sources](secrets.md).
- **Run storage or Exclusive's locks** (another bucket service): `store.Store`, `lock.Locker`, registered with
  `store.Register` and `lock.Register`.
  [storage](storage.md).
- **An inbox provider:** `inbox.Driver` and `inbox.Provider`, registered with `inbox.Register`.
  [inbox providers](inboxes.md).

## What isn't a plugin

By design: credential flows (security code in the proxy), the proxy, the record and verdict formats, statistics,
and matchers and filters (`sax.MatchFunc` and `Where` already take custom code). A sandbox backend that can't keep
the agent's only way out through the proxy refuses every case (each runs in the strict sandbox) rather than run it
unguarded.

## The rules every adapter keeps

- Refuse rather than half-do: what an adapter can't provide is refused before a run and reported by `validate`.
- Keys are secret references (`go doc ./internal/secrets`), held in memory only and scrubbed from errors.
- A choice that isn't the default is recorded in `sax.lock`; a suite that chooses nothing runs exactly as before.
