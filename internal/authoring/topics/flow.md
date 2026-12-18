# The authoring flow

## Rules

- Write `sax.yaml` yourself, from the product's own docs: there's no generator and no compiler, and
  `sax-check config expand` is for review only.
- Run `sax-check config check -config sax.yaml` until it prints no errors. It's offline and free: it never calls a
  judge, a model or the vendor.
- Give every case a reference (`reference: <folder>` under `reference/`: a `start.sh`, or an `app.patch` for a
  starter repo) that does the task the documented way. `experience record` runs it.
- Stop for a person before anything runs live. They read `sax-check experience manifest` (the suite in words) and
  `plan`, and approve; the approval code is bound to this exact config.
- After `sax-check experience record`, the person reviews the recorded evidence before any agent runs.

The flow, start to finish:

1. Read the product the way an agent would: its docs pages, API reference, OpenAPI spec, the MCP server's tools and
   the CLI's help.
2. Write `sax.yaml` (`instructions config`), one case per job a developer would hand an agent (`instructions
   tasks`), each with the facts that prove it (`instructions verify`) and a reference.
3. `sax-check config check` until clean, and `config expand` to read what runs.
4. A person approves the manifest and plan (`instructions approval`).
5. `sax-check experience record -approve <code>` runs each case's baseline (nothing done: no proving fact may hold)
   and its reference (every fact must hold), and writes the samples and the tests generated from them. It reads the
   vendor with the case's test key and samples the judge for `criteria`, with no `-max-usd`: it needs the person's
   yes, as `validate -live` does.
6. The person reviews the samples; then `sax-check experience run` runs agents.
