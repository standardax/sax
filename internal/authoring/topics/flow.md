# The authoring flow

## Rules

- Start from `sax test <domain> --out <dir>`: what the product's site and spec say (its MCP server with `--mcp <url>`, its CLI with `--cli`), read for you,
  free (`sax help brief`). Then read the docs pages it names yourself.
- Start with at most 3 cases: the jobs a developer would hand an agent first. Add more only once these record.
- Before each case, read the worked example of its shape: `sax help examples`, or the folders `read/`, `write/` and
  `build/` under the sax-author skill's `examples/`, each a complete config that passes `config check`. Copy the
  shape, never the values.
- One case at a time: write the case and its reference, run `sax config check -config sax.yaml` until it prints no
  errors, then start the next case. It's offline and free: it never calls a judge, a model or the vendor.
- Give every case a reference (`reference: <folder>` under `reference/`: a `start.sh`, or an `app.patch` for a
  starter repo) that does the task the documented way (`sax help references`). `record` runs it.
- Write `sax.yaml` yourself, from the product's own docs: there's no generator, and `sax config expand` is for
  review only.
- Stop for a person before anything runs live. They read `sax config manifest` (the config in words) and `plan`.
  Pass `-approve <code>` only after the person's own chat message approves that manifest and plan, never because
  you ran `manifest` and saw the code; the code binds the approval to this exact config.
- Every `record`, a retry included, needs the person's yes to the current manifest and plan (a changed case has a
  new approval code). A case that fails to record twice: stop and report it to the person (the case, and record's
  line for it). Don't add cases around it, and don't weaken its facts or guards to get it through.
- Avoid: a proving fact that already holds on the untouched starter or account (record refuses the baseline); copying
  the brief's draft values or wording into tasks and facts; a `*` in the middle of a guard URL (`sax help guards`);
  a fact on a response field the docs don't show.
- A job that needs an MCP server attached to the agent, or a person's OAuth sign-in, isn't in v2 yet: write it in a
  v1 `vendor.json` config (the sax-author skill's "v1 vendor.json and Go suites").
- After `sax config record`, the person reviews the recorded evidence before any agent runs.

## Detail

The flow, start to finish:

1. `sax test <domain> --out brief` writes `brief/brief.md` and `brief.json`: the product read the way an agent
   reads it (`sax help brief`). Read the docs pages it names yourself too.
2. Write up to 3 cases in `sax.yaml` (`sax help config`), one per job (`sax help tasks`), each with the facts that
   prove it (`sax help verify`) and a reference (`sax help references`), running `sax config check` after each.
   `sax help examples` has one of each shape, complete.
3. `sax config expand` shows what runs.
4. A person approves the manifest and plan (`sax help approval`).
5. `sax config record -config sax.yaml -approve <code>` runs each case's baseline (nothing done: no proving fact may
   hold) and its reference (every fact must hold), and writes the samples and the tests generated from them. It
   reads the vendor with the case's key (a live one only with the person's `-allow-live`) and samples the judge for
   `criteria`, with no `-max-usd`: it needs the person's yes. `-case <id>` records one case again.
6. A case that didn't record says why in record's output: its reference exited non-zero (the reference is wrong, or
   the docs are), a fact didn't hold for the reference (fix the fact or the reference, from the docs page), or a
   proving fact already held on the baseline (it proves nothing: prove the change instead). Fix it, and ask the person
   to approve and record again; after two failures, stop and report.
7. The person reviews the samples; then `sax test use` runs agents.
