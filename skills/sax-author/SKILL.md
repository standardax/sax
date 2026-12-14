---
name: sax-author
description: Write, validate and verify a sax suite for a vendor's product, as a config suite (cases, checks and setup steps in vendor.json, no Go) or in Go (cases with Drive, Grade and Check, credentials and guards, references, judged assertions, pick studies). Use when asked to measure how coding agents find, pick and use a product with sax, or to add or fix cases in a suite.
---

# Writing a sax suite

A sax suite is Go code that imports `github.com/standardax/sax`: cases an agent attempts in a sandbox, with the
product's real API behind a recording proxy that holds the real keys, and pick studies that ask agents which product
they'd use. You write the suite; a person approves its manifest; sax runs it.

Find sax's folder with `go list -m -f '{{.Dir}}' github.com/standardax/sax`. Everything below is relative to it.

**Consent first.** Before the first paid or keyed command (anything under "Ask first" in
[skills/README.md](../README.md#spend-and-secret-boundaries)), ask the consent question alone, with no other question in the same message or tool call:
"Do you own this product, or have its owner's consent to test it?" Go on only on an explicit yes to it; a request to run the suite isn't one.

**Start with a config suite.** Write the cases in `vendor.json` and run them with `sax-check suite -mode cases
-config vendor.json -- validate` (then `test`, `manifest`): no Go, no compile. `docs/check/config-suites.md` is the
whole guide and `docs/check/config-suites.schema.json` the schema; `examples/config/vendor.json` is a complete
example. Write the suite in Go (below) only when the config guide's hooks section says you need code, or the person
asks for Go; a config can also be loaded from Go with `saxconfig.Load` and its hooks, for the one part that needs code.

**A Go suite:**

1. Read `docs/author/README.md`: the workflow, the layout, the recipes and what sax refuses.
2. Copy `examples/notes` and adapt it: `cp -R <sax>/examples/notes/. <suite>/ && chmod -R u+w <suite>/` (the module
   cache's files are read-only), drop its `reference/` (and the case's `Reference`) until you write one for your
   product, and rewrite `testdata/manifest.golden` with `go test -run TestManifest -update` once the manifest is right. The other examples show one thing each: `examples/quote` (guards and spending
   caps), `examples/integration` (a codebase and `Grade`), `examples/pick` (a pick study), `examples/fix` (a shim).
3. For each part, read the file the recipe names: `docs/author/credentials.md`, `guards-and-spending.md`,
   `worlds.md`, `checks.md` (read it before writing Check), `grading.md`, `judged.md`, `references.md`,
   `pick-studies.md`, and `adapting.md` when the vendor already has evals.
4. Test the suite's logic offline with `go test` and `saxtest`: each check against hand-built records
   (`saxtest.Judge(t, Suite(), c, proof)`), each guard's conditions and exemptions in both directions (`saxtest.Blocks(t, guard,
   httptest.NewRequest(...))`, `saxtest.BlocksCall` for a tool guard; `examples/quote/suite_test.go`), and Drive's
   follow-up turns against scripted replies (`saxtest.Drive`). A follow-up that depends on the agent's reply comes
   from a simulated user, `s.PersonaReply(prompt)` then `s.Say` (`docs/author/personas.md`, `examples/persona`).
5. Validate offline with `go run ./cmd/<suite> validate` until it exits 0 with no findings (read its `warning:` and
   `needs -judges:` lines too; when a run or validate warns about an unregistered secret-looking value, ask the person
   whether it is a secret, then register its shape in `secret_formats` or mark it in `not_secrets`), and show the person
   `go run ./cmd/<suite> manifest`. Only once they agree to this command, after the consent yes (it runs the product live, spends, and takes no `-max-usd`: say so): `go run ./cmd/<suite>
   validate -live -run-dir <dir>`, then `go run ./cmd/<suite> pin`.

Rules that matter most:

- A requirement must fail on an empty record; write a constraint as the violation (`t.Never`).
- Code decides; a judge (`sax.Judge`) advises, with `sax.Verdicts(sax.Decide, sax.Advise)`. Where a case's outcome
  can only be judged, its author may make that case's judge decide: `JudgedRole: sax.Decide` (config: the case's
  `"verdicts": {"judged": "decide"}`), calibrated with `Examples`. Ask the person before making a judge decide.
- Drive and Check are deterministic: no clock, environment, files or network.
- Never ask for, read, print, write or use a secret value. If one is pasted in chat, don't use it: tell the person to revoke it and set a replacement in their own terminal. Credentials name variables or secret references, never values.
- Ask whether each key is test or live, and mark it `Live` unless the person says it's a test key (unsure counts as live); give a test key a `require_prefix`. A `Live` credential runs only with `-allow-live`, once the person told you to use that key ("use our production key") or to pass the flag (calling it live isn't that), for that key, those hosts and guards and the command it was given for: show them the LIVE KEY NOTICE `sax-check suite`'s estimate prints (no `-allow-live` needed for it), review the hosts and guards with them, get their cap, say plainly that you will pass `-allow-live -live-notice <code>` before the run (sax-check refuses `-allow-live` without the code of the notice for that exact key, hosts, guards and cap), never add it silently or without that instruction, and never turn `Live` off or remove a `require_prefix` to get past a refusal (give a test key a `require_prefix` of its test prefix). Spend, key and consent rules: [skills/README.md](../README.md#spend-and-secret-boundaries).

`go doc github.com/standardax/sax` is the API; `docs/run/flags.md` lists every flag.
