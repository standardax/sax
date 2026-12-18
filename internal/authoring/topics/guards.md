# Guards

Guards block requests the test account must never see. Declare them once at the top; a case can add guards, never
remove one, and no automatic fix ever relaxes one.

- `read-only` on a case that changes nothing: POST, PUT, PATCH and DELETE to the API's hosts (and the agent keys'
  hosts, and GraphQL mutations) are blocked (`allow`, at the top only, lists exceptions). If a task should change
  something, prove the change instead (`W-NO-CHANGE` warns when every proving fact is a read).
- `no-production: {hosts: [...]}`: the vendor's live hosts.
- A named guard: `{name, method, urls, when}` blocks matching requests; `when` matches the body, so "mail to anyone but
  the test inboxes" is one guard. `tool` and `mcp_methods` are refused: v2 has no MCP yet.
- `intent: protect` is accepted, but while the standard `blocked` check is on (the default) a run any guard blocked
  fails all the same.

Keys: every real key has a `class` (`test` or `live`) and an explicit `secret` reference. A `live` key runs only with
the person's `-allow-live` and the live-key notice's code. Never put a key's value in the file.
