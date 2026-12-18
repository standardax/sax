# Converting a v1 vendor.json

Convert with your own judgment, not a mechanical converter: a converter would carry over what v2 exists to drop.

1. Read the v1 config (not its labeled runs). Keep every case ID and its task text.
2. Write `sax.yaml`: the product and `api` from the v1 credential, guards from its guards, and per case the facts that
   prove the task (`instructions verify`), dropping checks that pin print formats, command lines or routes. A v1 case
   whose starter app arrives through `prepare` (a `git clone`, a base64 archive) becomes a `repo:` folder with an
   `exercise: run`. A case that keeps its app in `prepare` (or points `env` at a local port) with no exercise is
   refused (`V-APP-NO-EXERCISE`): the agent's own build-time calls would prove it. v1 tests' `expect: {passed: true}` becomes `expect: {state: pass}`.
3. `sax-check config check` until clean; `sax-check config expand` to review the expansion.
4. Replay the v1 config's recorded runs with the v2 config into a copy of their folder, never over the original
   verdicts, and compare.

Old command lines still work for one minor release; `sax-check help` lists the new ones.
