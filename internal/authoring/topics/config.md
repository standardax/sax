# Writing sax.yaml

## Rules

- Start with `version: 2`, the product and its `api`; then cases, facts, guards, references.
- No anchors, aliases, merge keys or tags; quote any value that starts with `{{` or could read as a number or a
  boolean.
- `config check --fix` makes mechanical fixes only; it never touches a key's class, a secret, guards, `allow`, `expect_errors` or a proof fact.

## Detail

A config is one file you write by hand, in YAML or JSON, that `sax` reads as it is: no generator, no build
step. `sax config expand` shows what it expands into, for review only.

1. Start with `version: 2`, the product (`product`, `domains`, `docs`) and its API (`api`: `base`, `auth`, `key`
   the agent's variable, `secret` where sax reads the real key, `class: test` or `live`).
2. Add cases, one per job a developer would hand an agent (`sax help tasks`).
3. Give each case facts that prove the job was done (`sax help verify`, `sax help proof`).
4. Add guards for anything the account must never do (`sax help guards`).
5. Run `sax config check` until it prints no errors. It's offline and free: every finding names its file, line,
   code and the fix. `config check --fix --dry-run` shows the mechanical fixes it can make (quoting a template in a
   task, renaming a misspelled `docs`) and exits as config check would on the fixed config; it never touches
   a key's class, a secret, guards, `allow`, `expect_errors` or a proof fact.
6. A person approves `manifest` and `plan`; `record -approve <code>` records each case
   (`sax help flow`); the person reviews the samples; then `sax test use`
   (`sax help approval`).

Rules of the file: no anchors, aliases, merge keys or tags; quote any value that starts with `{{`; quote values
another YAML reader could take for a number or a boolean (`zip: '02139'`). `include: [cases/ops.yaml]` adds files
from the config's folder. Point your editor at the schema: `# yaml-language-server: $schema=https://standardax.com/schemas/config.v2.json`
(`sax config schema` prints it).

Auth (`api.auth`; the agent gets a placeholder in `api.key`'s variable, and the proxy swaps the real key in where the
placeholder appears):

- `auth: bearer` (the default): `Authorization: Bearer <key>`.
- `auth: header:X-Api-Key`: the key alone in that header.
- `auth: basic`: the key as the basic-auth user (`curl -u "$KEY:"`).
- `auth: token`: `Authorization: Token <key>`.
- Another scheme word (`Authorization: ApiKey <key>`): `auth: header:Authorization`; the agent sends the scheme word
  and the placeholder, the proxy swaps the placeholder. Setup steps can't add the word: write them in v1 form in a
  step set (`step_sets`, and `use: <set>` in the case's setup; `sax help convert`).
- `auth: query:api_key`: the key in the query (setup steps in a step set, as above).

Setup (each case's `setup:`, run by sax before the agent with the API's key):
`- post: /emails` with `body:`, `idempotency: header:Idempotency-Key` for a POST the vendor may see twice, and
`save: {email_id: id}` to name a field of the answer; the task and the facts then read `{{setup.email_id}}`. `get`,
`put`, `patch` and `delete` work the same way; `teardown:` undoes what setup made.

