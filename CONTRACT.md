# CONTRACT.md has moved

This file held sax's formats, flags and promises in one place. Each topic now has one home:

| Topic | Now |
|---|---|
| Guarantees, each with its test | [docs/guarantees.md](docs/guarantees.md) |
| The proxy's config, swapping, tokens, echoes, redaction, MCP tool guards | [docs/internals/proxy.md](docs/internals/proxy.md) |
| The sandbox and images | [docs/internals/sandbox.md](docs/internals/sandbox.md) |
| The Claude Code, Codex, agy, OpenCode, Pi, Cursor and chat drivers; MCP configuration and the tap | [docs/internals/harnesses.md](docs/internals/harnesses.md) |
| Choosing a harness, keys, models, prices, the chat harness's refusals | [docs/run/harnesses.md](docs/run/harnesses.md) |
| The commands and their flags | [docs/run/flags.md](docs/run/flags.md) (generated), [docs/run/running.md](docs/run/running.md) |
| `selection.json`, the suite's revision, the `results` package | [docs/run/results.md](docs/run/results.md); fields in [docs/run/schemas.md](docs/run/schemas.md) |
| `report`, `-runs`, `manifest` | [docs/run/reports.md](docs/run/reports.md) |
| `sax.lock`, `pin`, `accept` | [docs/run/lock.md](docs/run/lock.md) |
| Credentials, templates, Handover, Live, a real MCP server's OAuth token (`MCPOAuth`, `mcp-auth`) | [docs/author/credentials.md](docs/author/credentials.md) |
| Guards, guard conditions, limits, vendor spend, budgets | [docs/author/guards-and-spending.md](docs/author/guards-and-spending.md) |
| World.Env, Prepare, the registry pre-flight, Repo, skills, MCP servers, services, SetupFiles, inboxes, browser, person | [docs/author/worlds.md](docs/author/worlds.md) |
| A shared test account's other runs, kept from the agent (`SetList`, `InState`) | [docs/author/vendor-state.md](docs/author/vendor-state.md) |
| Record fields, the check pack, multi-valued paths, `In` | [docs/author/checks.md](docs/author/checks.md) |
| `sax-check`, `vendor.json`, the static probe and its envelope | [docs/check](docs/check/README.md), [guarantees](docs/guarantees.md#the-static-probe-sax-check) |
| Method v0.1, counts per agent and disputing a check | [docs/method.md](docs/method.md) |
| Grade and offline Exec | [docs/author/grading.md](docs/author/grading.md) |
| Judged assertions and verdict roles | [docs/author/judged.md](docs/author/judged.md) |
| References and `validate -live` | [docs/author/references.md](docs/author/references.md) |
| Pick studies | [docs/author/pick-studies.md](docs/author/pick-studies.md) |
| `fix` | [docs/improve/fix.md](docs/improve/fix.md) |
| Secrets in the run folder, teardown | [docs/internals/runner.md](docs/internals/runner.md) |
| Model providers, sandbox backends, secret sources, run storage, locks, inbox providers | [docs/extend](docs/extend/README.md) |
| The browser's and the simulated person's mechanics | [docs/internals/browser-and-person.md](docs/internals/browser-and-person.md) |
| The determinism analyzer | [docs/internals/evaluation.md](docs/internals/evaluation.md) |
| Interfaces' Go signatures | their doc comments: `go doc -all ./internal/<package>` |
