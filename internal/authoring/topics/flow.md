# The authoring flow

## Rules

- Start from `sax-check test <domain>`: what the product's site, spec, MCP server and CLI say, read for
  you, free (`instructions brief`).
- Write `sax.yaml` yourself, from the product's own docs: there's no generator and no compiler, and
  `sax-check config expand` is for review only.
- Run `sax-check config check -config sax.yaml` until it prints no errors. It's offline and free: it never calls a
  judge, a model or the vendor.
- Give every case a reference (`reference: <folder>` under `reference/`: a `start.sh`, or an `app.patch` for a
  starter repo) that does the task the documented way. `record` runs it.
- Stop for a person before anything runs live. They read `sax-check suite -config sax.yaml -- manifest` (the config in words) and
  `plan`. Pass `-approve <code>` only after the person's own chat message approves that manifest and plan, never
  because you ran `manifest` and saw the code; the code binds the approval to this exact config.
- A job that needs an MCP server attached to the agent, or a person's OAuth sign-in, isn't in v2 yet: write it in a
  v1 `vendor.json` config (the sax-author skill's "v1 vendor.json and Go suites").
- After `sax-check suite -config sax.yaml -- record`, the person reviews the recorded evidence before any agent runs.

## Detail

The flow, start to finish:

1. `sax-check test <domain> -o brief.md` reads the product the way an agent would: its docs pages, its
   OpenAPI spec, the MCP server's tools and the CLI's help (`instructions brief`). Read the docs pages it names
   yourself too.
2. Write `sax.yaml` (`instructions config`), one case per job a developer would hand an agent (`instructions
   tasks`), each with the facts that prove it (`instructions verify`) and a reference.
3. `sax-check config check` until clean, and `config expand` to read what runs.
4. A person approves the manifest and plan (`instructions approval`).
5. `sax-check suite -config sax.yaml -- record -approve <code>` runs each case's baseline (nothing done: no proving fact may hold)
   and its reference (every fact must hold), and writes the samples and the tests generated from them. It reads the
   vendor with the case's key (a live one only with the person's `-allow-live`) and samples the judge for
   `criteria`, with no `-max-usd`: it needs the person's yes, as `validate -live` does.
6. The person reviews the samples; then `sax-check suite -config sax.yaml -- run` runs agents.
