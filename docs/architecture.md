# sax architecture

sax is two halves joined by one data type. The I/O half (`internal/runner`, with `internal/sandbox`,
`internal/proxy` and the harnesses) runs an agent in a sandbox (Docker; or Modal, through the nested module
`backends/modal`, which keeps its SDK out of the core) behind a credential-holding TLS proxy and
writes what happened as a `rec.Record` (`record.json`). The judging half (package `sax`'s evaluation engine) reads
that record with the case's `Check` and writes a `verdict.Run` (`verdict.json`). Measurement (`internal/measure`)
repeats runs, aggregates reports, runs `fix` and pick studies. The command (`sax.Main`) is `internal/cli`: package
`sax` lowers a suite to plain data and an engine (`internal/suite`), and everything after the lowering is the
command's. The internal packages never import `sax`. Each harness is one package under `internal/harness/<name>`
that registers its `Def` (defaults, key and hosts, traits, home and MCP configuration, sessions) in
`internal/harness`'s registry; the runner names none of them. `internal/saxhook` holds two factories `sax` sets in
its init, so `saxtest` (and the tests of `checks` and `cmd/internal/saxcmd`) reach its unexported evaluation without a public API.
Two public packages read records without importing `sax`: `apianswer` (whether an answer is an edge's block or turns
the key down, from its status, headers and body; `checks` reads answers through it) and `ready` (whether an answer was
the product refusing a keyless attempt's key, `Wall`), so the grader and readers of run folders share one reading;
`ready/words`, which imports nothing, is how readiness is said to people, shared the same way.
Vendors a suite may not use are integrations it links by choice: 1Password (`op://`), Google Cloud (`gcpsm://`,
`gs://` storage and leases), the jev judge and the Mailtrap inbox each register from an internal package when the
suite blank-imports `integrations/<vendor>`; the core links none of them (`TestCoreLinksNoIntegration`), and a name an
unlinked one provides is refused with its import line.

```
 suite (Go) ── sax.Main ── internal/runner ── sandbox: agent container ── internal network ── proxy container
                                 │                     (harness driver)                     (real credentials)
                                 ▼
                    rec.Record (record.json) ── Check(t, *Record) ── verdict.Run (verdict.json)
                                 │
                    report / fix / pick (internal/measure), validate (synthesized records)
```

The `sax` command (`cmd/sax`, its code in `cmd/internal/saxcmd`; `cmd/sax-check` builds it under its old name for one
release) is a thin command over both halves: it builds a suite from a `vendor.json`, runs it through `sax.Main`
(as a child process for `sax test --full`, and in-process for the `suite` entry point the other commands lower to), adds the static probe (`internal/probe`,
its own HTTP client with a read-only envelope, never given a credential; behind sign-in, the MCP tool checks read the
`tools/list` pages sax listed itself in a keyed run, through the run's proxy, kept in its record) and reports by stage ([docs/check](check/README.md)). Its `vendor.json`, with its validation and the offline refusals, is the public package `checkconfig`, which
reads no file, environment or clock and dials nothing, so another program can check a `vendor.json` as sax does.
A `vendor.json` with its own cases is a config of cases (a config suite in the code): the public package `saxconfig` builds it into a `*sax.Suite`
from sax's own values (filters, matchers, guards, `Driver`, `Setup`), with setup and cleanup steps run through a
credential's `Setup.Client`; `sax test use` on such a config (`suite -mode cases` inside) loads it with no Go hooks ([config suites](check/config-suites.md)).

Read next, in [docs/internals](internals/README.md):

- [how a run flows](internals/run-flow.md): `run -case` from `Main` to `record.json`, function by function;
- [packages and files](internals/packages.md): each package's job and what it may import, the root package file
  by file;
- [rules the code keeps](internals/rules.md) and [guarantees](guarantees.md), with their tests;
- [the proxy](internals/proxy.md), [the sandbox](internals/sandbox.md),
  [the harness drivers](internals/harnesses.md), [the runner](internals/runner.md),
  [the browser and the person](internals/browser-and-person.md), [evaluation](internals/evaluation.md);
- [the extension points](extend/README.md).
