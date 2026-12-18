# Approval and spend

`config check` is offline and free. Everything after it needs a person:

- the plan and its cost: `sax-check experience run -estimate-only` prints it; a run over `-max-usd` (default $10)
  exits 3 unless the person passes `-yes`. An agent never picks `-max-usd`.
- a `live` key: only with the person's `-allow-live` and the code of the live-key notice (`sax-check live-notice`).
- accountless tasks (real resources on the vendor's hosts): `-allow-accountless`.

Run `sax-check doctor --for experience` first: it checks Docker, images, model keys and the config's key references
without spending anything. Under an agent (`CLAUDECODE`, `CODEX_SANDBOX`, `CURSOR_AGENT`, `GEMINI_CLI` or
`SAX_AGENT=1`, with no terminal), sax-check never prompts: a question becomes an error naming the flag that answers it.
