# Worked examples

Each folder is a complete sax config that passes `sax config check`: copy the shape of the case you're writing,
never its values. They are generated from the guidance `sax help examples` prints (`internal/authoring`); don't
edit them here.

- [`read/`](read/sax.yaml): a read-only question, proved by what the vendor answered the agent's own read (`reference/did-it-bounce/`).
- [`write/`](write/sax.yaml): a write, proved by the state change sax reads before and after (`reference/cancel-reminder/`).
- [`build/`](build/sax.yaml): a build into a starter app, proved by the app's own call under `exercise: run` (`reference/verify-signup/`).
- [`client-credentials/`](client-credentials/sax.yaml): an API whose key is OAuth client credentials, a client ID and secret traded for a token (`sax help config`) (`reference/print-quote/`).

Each case's reference does the task the documented way; `sax config record` runs it, after a person approves.
`sax help examples` prints the first three, and what `config check` refuses; `sax help config` the last.
