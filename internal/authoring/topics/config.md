# Writing sax.yaml

## Rules

- Start with `version: 2`, the product and its `api`; then cases, facts, guards, references.
- No anchors, aliases, merge keys or tags; quote any value that starts with `{{` or could read as a number or a
  boolean.
- `config check --fix` makes mechanical fixes only; it never touches a key's class, a secret, guards, `allow`, `expect_errors` or a proof fact.

## Detail

A config is one file you write by hand, in YAML or JSON, that `sax-check` reads as it is: no generator, no build
step. `sax-check config expand` shows what it expands into, for review only.

1. Start with `version: 2`, the product (`product`, `domains`, `docs`) and its API (`api`: `base`, `auth`, `key`
   the agent's variable, `secret` where sax reads the real key, `class: test` or `live`).
2. Add cases, one per job a developer would hand an agent (`instructions tasks`).
3. Give each case facts that prove the job was done (`instructions verify`, `instructions proof`).
4. Add guards for anything the account must never do (`instructions guards`).
5. Run `sax-check config check` until it prints no errors. It's offline and free: every finding names its file, line,
   code and the fix. `config check --fix --dry-run` shows the mechanical fixes it can make (quoting a template in a
   task, renaming a misspelled `docs`) and exits as config check would on the fixed config; it never touches
   a key's class, a secret, guards, `allow`, `expect_errors` or a proof fact.
6. A person approves `experience manifest` and `plan`; `experience record -approve <code>` records each case
   (`instructions flow`); the person reviews the samples; then `sax-check experience run` (`instructions approval`).

Rules of the file: no anchors, aliases, merge keys or tags; quote any value that starts with `{{`; quote values
another YAML reader could take for a number or a boolean (`zip: '02139'`). `include: [cases/ops.yaml]` adds files
from the config's folder. Point your editor at the schema: `# yaml-language-server: $schema=https://standardax.com/schemas/config.v2.json`
(`sax-check config schema` prints it).
