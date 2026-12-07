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
its init, so `saxtest` (and the tests of `checks` and `sax-check`) reach its unexported evaluation without a public API.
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

`cmd/sax-check` is a thin command over both halves: it builds a suite from a `vendor.json`, runs it through `sax.Main`
as a child process, adds the static probe (`internal/probe`, its own HTTP client with a read-only envelope) and reports
by stage ([docs/check](docs/check/README.md)).

Read next, in [docs/internals](docs/internals/README.md):

- [how a run flows](docs/internals/run-flow.md): `run -case` from `Main` to `record.json`, function by function;
- [packages and files](docs/internals/packages.md): each package's job and what it may import, the root package file
  by file;
- [rules the code keeps](docs/internals/rules.md) and [guarantees](docs/guarantees.md), with their tests;
- [the proxy](docs/internals/proxy.md), [the sandbox](docs/internals/sandbox.md),
  [the harness drivers](docs/internals/harnesses.md), [the runner](docs/internals/runner.md),
  [the browser and the person](docs/internals/browser-and-person.md), [evaluation](docs/internals/evaluation.md);
- [the extension points](docs/extend/README.md) and [history](docs/internals/history.md) (removed features).
