# Standard AX skills

Router for coding agents using Standard AX (`sax`) against a product. (Contributors editing the `sax` repository itself should read [AGENTS.md](../AGENTS.md) and [CONTRIBUTING.md](../CONTRIBUTING.md).)

Pick the skill that matches the user's goal, run the free command first, and ask for approval before any paid run or key use:

| User intent | Skill | First free step ($0) |
|---|---|---|
| Set up `sax`, run a free static check, or run a first keyless, pick, or keyed report | [sax-setup](sax-setup/SKILL.md) | `<sax>/.bin/sax-check -config sax/vendor.json -static-only -run-dir sax/runs/static` |
| Diagnose failing runs, edit product docs/API/SDK/skill, and prove a fix with `fix` | [sax-fix](sax-fix/SKILL.md) | `<suite> report -failures -json <keyed-run-dir>` (`<suite>` below; e.g. `sax/runs/first/keyed`, with the `-mode` that produced the runs). No keyed runs yet: start with sax-setup |
| Write or extend a suite: a config suite in `vendor.json` first, or Go (`Grade`, MCP tool calls, OAuth, Modal, PR CI) | [sax-author](sax-author/SKILL.md) | Config: `sax-check suite -mode cases -config vendor.json -- validate`; Go: copy `examples/notes`, then `go run ./cmd/<suite> validate` |

`sax-fix` works on both `vendor.json` (`sax-check suite`) and Go suites (`./cmd/<suite>`); see [sax-fix](sax-fix/SKILL.md) for `<suite>` setup and run-folder paths.

## Spend and secret boundaries

- **Free:** `sax-check -config vendor.json -static-only`, `sax-check -config vendor.json -estimate-only`, `sax-check crawl -check`, `sax-check inventory -situations`, `sax-check -config vendor.json -report -run-dir <dir>` (with or without `-rejudge`, which re-judges with code only), and suite `validate` (without `-live`/`-judges`), `manifest`, `list`, `report`, `pin`, and `-estimate-only`.
- **Ask first:** every `sax-check` command not in the Free list, the bare `sax-check -config vendor.json` and `crawl` (but `crawl -check`) included, or suite `run`, `pick`, `fix`, `validate -live`/`-judges`, `judge` (judged cases), or `accept` (re-judging). For each paid run, show its estimate and pass the `-max-usd` the user approved for that run: the user can't waive the estimate or the cap, and you never choose the cap yourself (leaving `-max-usd` out lets a default choose it). Never pass `-yes` or draft a command with it: over the cap, ask for a new number; with an estimate that's partly unknown, change what's unpriced until it's whole. Have the user run `mcp-auth` by hand. Tell the user that, of the agents' model spend, `-max-usd` counts only what each harness reports: a process in the sandbox can spend through the harness's model key uncounted, so they should set a spend limit for each model key with its provider (a dedicated key or project).
- **Keys:** never ask for, read, print, write or use a secret value (a key, token or password). If one is pasted in chat, don't use it: tell the user to revoke it, and go on only with a replacement they set in their own terminal. Prefer `op://` or `gcpsm://` secret references, or print the command for the user's terminal when a raw test key is needed.
- **Live keys:** ask whether a key is test or live, and mark a live one `live`. Use a live key only when the user has explicitly allowed it: locally, only by telling you to pass `-allow-live`; on the hosted service the service decides, and you never assert or act on that permission. Never add `-allow-live` unasked, offer it as the way around a declined live key, or turn `live` off or change `api.hosts` or `guards` to get past a refusal: ask for a test key first. A permission covers that key and the run the user named (its estimate and the run); once allowed, use it, with the estimate, the cap and the guards still applying ([sax-setup's rules](sax-setup/SKILL.md#rules)).
- **Whose site:** the free static check reads public pages, makes one GET to the API without a key and an MCP handshake, and obeys `robots.txt`, so run it on any public site. Before the first paid or keyed command, ask whether the user owns the product or has its owner's consent to test it, and go on only on an explicit yes.
- **Workflow overview:** see [docs/README.md](../docs/README.md) for repo layout, CI cadence, and when to graduate from `vendor.json` to a Go suite.
