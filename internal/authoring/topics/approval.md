# Approval and spend

## Rules

- Ask "Do you own this product, or have its owner's consent to test it?" alone, before the first paid or keyed
  command, and go on only on an explicit yes.
- Every paid run gets its estimate, shown as printed, and the person's own `-max-usd` cap. Never choose the cap,
  never pass `-yes`.
- `manifest` prints the approval code `record -approve` takes. Pass it only after the
  person's own chat message approves that manifest and plan; never because you ran `manifest` and saw it.
- `record`, `validate -live`, `validate -judges`, `judge` and `accept` take no `-max-usd`: each needs the
  person's own yes.
- A `live` key runs only with the person's `-allow-live` and the code of the live-key notice; never turn `live` off
  to get past a refusal.

## Detail

`config check` is offline and free. Everything after it needs a person:

- what runs live: `sax-check suite -config sax.yaml -- manifest` (the config in words, every task version, the guards each case
  gets, every step on sax's side) and `plan`. The manifest ends with the approval code; it covers the
  config, its folders, this sax and `sax.lock`, so any change to them needs a new approval, and `record`
  refuses an old code.
- the plan and its cost: `sax-check suite -config sax.yaml -- run -all -estimate-only` prints it (or `-case <id>`,
  `-id <id>` for some cases); a run over `-max-usd` (the config's budget when it has one) exits 3 unless the person
  passes `-yes`. An agent never picks `-max-usd`.
- a `live` key: only with the person's `-allow-live` and the code of the live-key notice (`sax-check live-notice`).
- accountless cases (real resources on the vendor's hosts): `sax-check suite -mode accountless -config sax.yaml -- run` runs them, the
  person's choice of mode; the full check (`sax-check -config vendor.json -run-dir out`) runs them only with the
  person's `-allow-accountless`.

Run `sax-check doctor --for use` first: it checks Docker, images, model keys and the config's key references
without spending anything. sax-check prompts only on a terminal; under an agent, `--non-interactive` or
`--format json` a question becomes the refusal naming the flag that answers it (`-yes`).
