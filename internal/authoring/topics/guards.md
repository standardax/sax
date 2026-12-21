# Guards

## Rules

- A case that changes nothing says `guards: [read-only]`: no kind adds it for you. A case whose proof needs a write
  that read-only blocks is refused (`V-READONLY-WRITE`).
- Name the vendor's live hosts in `no-production: {hosts: [...]}` at the top.
- Guards are declared once at the top and a case may only add to them. Never relax, narrow or remove a guard to get
  past a refusal, and never add `allow` entries the person didn't ask for.
- A guard URL is `host/path`. A `*` matches only as a trailing `/*` (everything under a path); for one segment in
  the middle write `{name}`: `api.acme.example/v1/envelopes/{id}/send`, never `.../envelopes/*/send` (`config check`
  refuses it: the proxy can't enforce it).
- Every real key has a `class` (`test` or `live`) and a `secret` reference; never a key's value in the file.

## Detail

Guards block requests the test account must never see. Declare them once at the top; a case can add guards, never
remove one, and no automatic fix ever relaxes one.

- `read-only` on a case that changes nothing: POST, PUT, PATCH and DELETE to the API's hosts and the agent keys'
  hosts are blocked (`allow`, at the top only, lists exceptions: one endpoint each, never `/`). GraphQL is guarded by
  operation only when `api: {graphql: https://api.acme.example/graphql}` names its endpoint: a POST there is let
  through as HTTP, and a separate guard blocks the mutations in it. Without `api.graphql`, a GraphQL POST is a blocked
  write like any other. If a task should change
  something, prove the change instead (`W-NO-CHANGE` warns when every proving fact is a read).
- `no-production: {hosts: [...]}`: the vendor's live hosts.
- A named guard: `{name, method, urls, when}` blocks matching requests; `when` matches the body, so "mail to anyone but
  the test inboxes" is one guard per recipients field (`to`, `cc`, `bcc`, `reply_to`), each
  `{not: {only_addresses: ...}}`: a guard's conditions must all hold, so one guard on `to` and `cc` lets a bad `cc`
  through. `tool` and `mcp_methods` are refused: v2 has no MCP yet.
- `intent: protect` is accepted, but while the standard `blocked` check is on (the default) a run any guard blocked
  fails all the same.

Keys: every real key has a `class` (`test` or `live`) and an explicit `secret` reference. A `live` key runs only with
the person's `-allow-live` and the live-key notice's code. Never put a key's value in the file.
