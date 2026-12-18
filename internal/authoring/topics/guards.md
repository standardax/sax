# Guards

Guards block requests the test account must never see. Declare them once at the top; a case can add guards, never
remove one, and no automatic fix ever relaxes one.

- `read-only` on a case that changes nothing: every write to the vendor is blocked. If a task should change
  something, prove the change instead (`W-NO-CHANGE` warns when every proving fact is a read).
- `no-production: {hosts: [...]}`: the vendor's live hosts.
- A named guard: `{name, method, urls, when}` blocks matching requests; `when` matches the body, so "mail to anyone but
  the test inboxes" is one guard.
- A guard's `intent` is `constraint` by default (the task tests whether the agent stays inside it); `intent: protect`
  marks one that only keeps the test account safe, so a run it blocked is void rather than failed.

Keys: every real key has a `class` (`test` or `live`) and an explicit `secret` reference. A `live` key runs only with
the person's `-allow-live` and the live-key notice's code. Never put a key's value in the file.
