# Writing sax.yaml

## Rules

- Start with `version: 2`, the product and its `api`; then cases, facts, guards, references.
- No anchors, aliases, merge keys or tags; quote any value that starts with `{{` or could read as a number or a
  boolean.
- A key the agent trades for a token (OAuth client credentials: a client ID and secret) goes in `keys:` as one key with
  both parts, a `placement` for each, and `flow: {client_credentials: {token_url: host/path}}`; never in `api:`
  (`sax help config`, "OAuth client credentials").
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
- A client ID and secret traded for a token (OAuth client credentials): not `api.auth`; see "OAuth client credentials"
  below.

Setup (each case's `setup:`, run by sax before the agent with the API's key):
`- post: /emails` with `body:`, `idempotency: header:Idempotency-Key` for a POST the vendor may see twice, and
`save: {email_id: id}` to name a field of the answer; the task and the facts then read `{{setup.email_id}}`. `get`,
`put`, `patch` and `delete` work the same way; `teardown:` undoes what setup made.

## OAuth client credentials

When the vendor's key is a client ID and a secret that the agent's code exchanges for an access token, declare
them as one key in `keys:`, not in `api:`, which takes a single key sent as it is:

- `secrets` names where sax reads each part, and `agent_env` names the variable the agent reads it from. Both map
  part to name: `{client_secret: ACME_PRINT_CLIENT_SECRET}`.
- `placement` says where each part goes in the token request: the client ID at `basic:user` and the secret at
  `basic:password` (HTTP Basic), plus `body:client_id` and `body:client_secret` for servers that read them from the
  form. Every part needs one, or `config check` refuses the key (`V-PLACEMENT`).
- `flow: {client_credentials: {token_url: host/path}}` names the token endpoint, written without `https://` (sax
  drops it if you write it). `scope` is where the issued token is used: the API's hosts.
- The issued token: the agent posts its placeholders to the token URL, the proxy puts the real ones in, and the
  agent gets a stand-in token. It sends that as `Authorization: Bearer <token>` to `scope`, and the proxy puts the
  real token in there. `pass_tokens: true` (with the key's `allow_real_value: true`) hands over the real token
  instead, only for an SDK that reads the token's claims.
- A key that reads as a client secret and declares no flow is refused (`V-KEY-FLOW`): the vendor's token would
  reach the agent real, or broken. Write `flow: static` only if the API takes the ID and secret as they are on every
  request.
- List the key in each case's `keys:`, and add `allow` entries for the token request on a `read-only` case.
- Setup and teardown steps that need the token go in a step set (`step_sets`, v1 form) with
  `credential: <key>` and `auth: {client_credentials: {}}`; sax gets its own token at `token_url`. Step sets write
  `{{runid}}` and `{{state "name"}}`, not `{{run.id}}` and `{{setup.name}}` (`sax help convert`).

{{example client-credentials}}
