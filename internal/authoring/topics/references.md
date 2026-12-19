# Writing references

## Rules

- A reference does the task exactly as the case's docs page says: its method, path, body field names and auth. Not
  a shortcut, not an endpoint the docs don't name.
- Use the key's variable (the one the agent gets, e.g. `$ACME_MAIL_API_KEY`), never a key's value. Take what setup
  made from `sax-ref var setup.<name>`, a per-run value from `sax-ref runid`.
- Exit 0 only when the task is done: `set -eu` and `curl -sS --fail-with-body`, so a 4xx or 5xx stops the script.
- End with `sax-ref reply "..."`: the answer the developer should get, saying what every `reply_mentions` fact
  checks.
- A build's reference is an `app.patch` (`git diff` against the starter, `a/` and `b/` paths) that makes the app do
  the work; it never sees `{{run.token}}`, which the exercise sends to the app: the patched app must carry what it
  receives into its call to the vendor.

## Detail

`reference: <name>` is the folder `reference/<name>/` beside `sax.yaml`. `record` runs it in the agent's place, in
the same sandbox, through the same proxy (which swaps the key's placeholder for the real key), and grades it with the
case's facts: every deciding fact must hold. The baseline (nothing done) runs first: no proving fact may hold there.

- `start.sh` (a case without a starter repo): a shell script, run from the workspace, with `sax-ref` on `PATH`:
  `sax-ref var NAME` (a setup value: `setup.email_id`), `sax-ref runid`, `sax-ref reply TEXT`. `curl`, `jq` and
  `python3` are there.
- `app.patch` (a case with `repo:`): applied to the starter, then the exercise runs the patched app as it runs the
  agent's: `prepare`, `start`, `ready`, the requests carrying `{{run.token}}`. Write it in the starter's own style
  and libraries; make it with `git diff` in a copy of `repo/<name>/`.

`sax help examples` has a complete reference for each shape.
