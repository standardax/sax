# The hosted free test

Standard AX hosted runs the free test (`find`, `pick` and `use`) for your product without an account, local Docker, or
your own model keys. Your coding agent drives the session through [skills/sax/SKILL.md](../skills/sax/SKILL.md) and
checks hosted's results against your repository, docs and any read-only context you allow.

The hosted service is live at `https://api.standardax.com` (its OpenAPI spec is at `/v1/openapi.json`). Its rules are service documentation rather than code guarantees tested in this repository ([guarantees](guarantees.md)).

## What runs

- **Agents tested:** Claude Code and Codex run in isolated hosted sandboxes against your public docs, API and MCP server
  (local runs can also add Antigravity and other harnesses).
- **Stages:** **Find** probes your public pages, `robots.txt`, `llms.txt`, OpenAPI spec and MCP server; **Pick** asks
  unbranded buyer prompts comparing your product with alternatives; **Use** runs up to three developer tasks from an
  empty account. Products without a public API run Find and Pick (`use` is reported as not tested).
- **Time and cost:** free initial test with no account required, typically 10 to 15 minutes end to end; ongoing hosted
  runs are paid (the CLI itself is open source and runs locally with your own model keys). You can stop waiting at any
  stage or skip hosted altogether.

## What leaves your machine

Your coding agent asks for your plan approval and explicit owner consent before making any start call:

- **Sent to start the test:** your product URL, goal, up to three task descriptions, two pick prompts with alternatives,
  optional API/MCP URLs, optional non-secret config values (such as a sandbox base URL), on a keyless test the
  readable prefix your docs show your keys start with (such as `sk_test_`, so the agents' placeholder key has your
  keys' shape; never a key), and your consent record.
- **Posted back as findings (optional):** after the test finishes, your agent verifies what failed against your local
  code, docs and any read-only analytics or issue sources you approved, then posts plain-text findings (`sax/findings.json`)
  to your report. No source files, raw analytics rows, personal data or credentials are sent.

## Test keys and `sax key upload`

With a **test key**, agents make real calls and you learn whether they work. Without one, the test still runs, and `use`
stops once your API rejects a placeholder key. A sandbox or test-mode key is best; if your product has none, use a key for
an account where agents may create, change and delete things (a new, empty one is safest):

- Your coding agent only names the environment variable (for example `ACME_TEST_KEY`) and the API hosts it is scoped to. It never reads or sends the key value.
- **You send the key on a private web page.** Your agent shows its address when the test starts, and carries on by itself
  once the key arrives. The page works in any browser, on any device, for one key, within an hour. Opening it doesn't use
  it up. It says which domain, hosts and tasks the key is for.
- **Only send a key for a test you started.** Whoever started a test chose its tasks, and can read everything the agents
  got back. If someone sent you the link, close the page.
- **Prefer a terminal?** Ask your agent for the terminal command. It asks for the key at a hidden prompt in your own
  terminal window and sends it with `curl`, with nothing to install, save or download. On Windows, use WSL or Git Bash.
- **The key is already in a variable, and sax is installed?** Run the command the test's start also returns:
  `sax key upload --test <id> --env <VAR> --url <upload_url>`.
- The key is sealed on arrival, sent only to the declared hosts inside the sandbox proxy, and deleted when the `use`
  stage finishes.
- Never send a production key. Only keys that look live (a part such as `live` or `prod` near the start) are refused:
  the service checks on arrival and doesn't keep a key it refuses, and `sax key upload` also checks before sending.
- The terminal command and `sax key upload` go straight to the share host, never through a proxy your shell names: a
  proxy that inspects TLS could read the key. A browser follows your computer's own proxy settings. If your shell reaches the internet only through a proxy, run it from a shell with direct access, or
  use `sax key upload` with `--via-proxy` to send it through the proxy ([sax key upload](check/commands.md#sax-key-upload)).

## The report link

Each test creates one private, unguessable `report_url`. Your agent gives it to you when the test starts, and saves it in `sax/report-link.txt`, which
`sax/.gitignore` keeps out of git. Anyone you forward that link to can
read it, including the findings your agent posted. Findings are kept for 30 days from the test's start and then
erased; hosted accepts posts and replacements until 7 days after the test ends. The 30 days apply to findings only.
Posted findings are rendered as escaped plain text and kept visibly separate from Standard AX's own measurements
("Your agent says" vs. "Standard AX measured").
Hosted's own raw test tokens stay only in a private temporary folder during the session and are deleted right after your agent posts the findings (or would have).

## What hosted refuses and the local fallback

- Hosted requires your confirmation that you own the product or have its owner's consent.
- Hosted enforces daily spend caps, per-IP and per-domain rate limits, and refuses live keys, secret-shaped config
  values, and configs that cannot prove a case.
- When hosted is closed, rate-limited or unreachable (or when you decline consent), the `sax` skill
  offers the local free `find` test (`sax test <domain>`) instead: a read-only probe report at $0. It installs sax on your
  machine, so your agent says so first.
