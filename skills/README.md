# Standard AX skills

Router for coding agents using Standard AX (`sax`) against a product. (Contributors editing the `sax` repository itself should read [AGENTS.md](../AGENTS.md) and [CONTRIBUTING.md](../CONTRIBUTING.md).)

Pick the skill that matches the user's goal, run the free command first, and ask for approval before any paid run or test-key use:

| User intent | Skill | First free step ($0) |
|---|---|---|
| Set up `sax`, run a free static check, or run a first keyless, pick, or keyed report | [sax-setup](sax-setup/SKILL.md) | `<sax>/.bin/sax-check -config sax/vendor.json -static-only -run-dir sax/runs/static` |
| Diagnose failing runs, edit product docs/API/SDK/skill, and prove a fix with `fix` | [sax-fix](sax-fix/SKILL.md) | `<suite> report -failures -json <keyed-run-dir>` (`<suite>` below; e.g. `sax/runs/first/keyed`, with the `-mode` that produced the runs). No keyed runs yet: start with sax-setup |
| Write or extend a suite: a config suite in `vendor.json` first, or Go (`Grade`, MCP tool calls, OAuth, Modal, PR CI) | [sax-author](sax-author/SKILL.md) | Config: `sax-check suite -mode cases -config vendor.json -- validate`; Go: copy `examples/notes`, then `go run ./cmd/<suite> validate` |

`sax-fix` works on both `vendor.json` (`sax-check suite`) and Go suites (`./cmd/<suite>`); see [sax-fix](sax-fix/SKILL.md) for `<suite>` setup and run-folder paths.

## Spend and secret boundaries

- **Free:** `sax-check -config vendor.json -static-only`, `sax-check -config vendor.json -estimate-only`, `sax-check -config vendor.json -report -run-dir <dir>` (`-rejudge`), and suite `validate` (without `-live`/`-judges`), `manifest`, `list`, `report`, `pin`, and `-estimate-only`.
- **Ask first:** any paid `sax-check` (`-keyed`, `-allow-live`, `-allow-accountless`, `-yes`), or suite `run`, `pick`, `fix`, `validate -live`/`-judges`, `judge` (judged cases), or `accept` (re-judging). Pass an approved `-max-usd` to every paid run, and have the user run `mcp-auth` by hand. Tell the user that, of the agents' model spend, `-max-usd` counts only what each harness reports: a process in the sandbox can spend through the harness's model key uncounted, so they should set a spend limit for each model key with its provider (a dedicated key or project).
- **Keys:** never print, echo, write, or ask for a key value in chat. Prefer `op://` or `gcpsm://` secret references, or print the command for the user's terminal when a raw test key is needed.
- **Workflow overview:** see [docs/README.md](../docs/README.md) for repo layout, CI cadence, and when to graduate from `vendor.json` to a Go suite.
