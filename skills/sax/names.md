# Names: what to say, what to call, what to run

Every user-facing word, hosted call and command the [sax skill](SKILL.md) uses lives here, so a rename is a change to
one row. The skill names a row by its **Key** (for example, "call `hosted-start`"); it never spells one itself.

The words follow sax's commands: three stages an agent goes through with a product, **find**, **pick** and **use**,
and one set of verbs, `test`, `fix` and `report` ([commands](../../docs/check/commands.md)).

## Words you say to the person

| Key | Say | Instead of |
|---|---|---|
| `product-name` | Standard AX (sax) | |
| `stages` | find (can agents find the product), pick (do they pick it over the alternatives), use (can they sign up, connect and do the work) | Discovery, Preference, Experience; "pillars"; "modes" |
| `test` | test: what measures how agents do, in every stage or one | "check" for the whole thing, "measure" |
| `case` | case: one thing that can pass or fail. In find it's a probe check, in pick a prompt, in use a task | "experience check" |
| `task` | task: a use case, one job a developer would ask an agent to do, with what success looks like | |
| `check` | check: one rule that grades a case (sax's checks, such as `robots_purpose`) | a whole test |
| `run` | run: one agent session, kept in a run folder | "attempt" in prose |
| `fix` | fix: prove a change on one failing use case, live against the change, before it ships | "prove", "experiment" |
| `consent-question` | "Do you own this product, or have its owner's consent to test it?" | |
| `re-check` | re-check: test find or pick again once the change is live, and compare. Find and pick findings get this, not `fix` | `fix` for find and pick |
| `report` | report: what a test found and why | "summary", "results" |
| `top-fix` | the top fix: the one change the findings say is worth making first | "top finding" |
| `hosted-free-test` | the free test: find, pick and use, run by Standard AX hosted on Claude Code and Codex. Free, no account | "free check", "hosted free check" |
| `find-test-word` | the find test: sax's probe of the public site, free, run on this machine | "free check", "free test" (that's hosted's) |
| `send-to-fixer` | Send this to whoever can fix it: a short message to paste, with the finding, its evidence and the report link | |
| `hosted` | Standard AX hosted | "the platform", "the dashboard" |
| `test-key` | a test key: a sandbox or test-mode key for the product's API, named by its variable, sent to hosted sealed | "API key" alone, "production key" |
| `report-words` | a stage hosted didn't run (`not_run`) reads "not tested". A report's stage words: "Find" and "Readiness" are find; "Pick", "Choose" and "Picked" are pick; "Use: sign up", "Use: connect", "Use: the work", "Sign up", "Connect", "Run" and "Succeeded" are use. Quote the report's own words, then name the stage | |

## Hosted calls

Hosted's OpenAPI spec (`/v1/openapi.json`) defines these calls (`sax.test.v1`), also exposed over MCP at `POST /mcp`
(`free_test_status`, `start_free_test`, `read_free_test`, `read_free_test_file`). Production addresses aren't open yet:
until a call's production base URL is filled in below (or the person's prompt names a stand-in or staging base URL),
use its fallback.

| Key | Path / MCP tool | Status | Takes | Returns | Fallback |
|---|---|---|---|---|---|
| `hosted-status` | `GET /v1/status` (`free_test_status`); no auth or consent | not open in prod yet | nothing | `free_tests`: `open`, `caller_can_start`, optional `reason` (`free_check_off`, `free_check_daily_cap`, `free_check_busy`) and `retry_after` (seconds) | if the prompt names no stand-in/base URL, treat hosted as unavailable immediately and use local `find-test` (never ask consent to hit an unbuilt endpoint) |
| `hosted-start` | `POST /v1/tests` (`start_free_test`); `Content-Type: application/json` (<=32 KiB) | not open in prod yet | required: `product_url` (`https://`), `goal`, `tasks` (0–3 items `{id?, text, success, reject}`; send `[]` when there are none—omitting `tasks` returns `400 invalid`), `attestation` (`{answer, via, at}`); optional: `product_name`, `pick` (`prompts`: 2 `{id, text}`, `alternatives`: 2–4 strings), plain `config` (<=10 non-secret `NAME: value` pairs, never credentials or `{{`) | `201`: `test_id`, one-time Bearer `token` (keep like a password, never print or write to project files), one-time `report_url` (save to `sax/AGENTS.md` immediately), `stages` (`use: "not_run"` when `tasks` is `[]`), `eta`, and `stored` (`product_url`, `task_count`, `pick_prompt_count`, `config_names`, `key_env_names`). On `400`/`413`/`415`, fix `error.field` and retry once (re-ask consent if `attestation.at` is >24h old); on `429`/`503`, read `Retry-After` (`error.retry_after_seconds`) and fall back | local `find-test` |
| `hosted-report` | `GET /v1/tests/{test_id}?wait=0-50&since=<version>` (`read_free_test`); `Authorization: Bearer <token>` | not open in prod yet | `test_id`, `wait` (0–50s), `since` (previous `data.version`, starting at 0) | `sax.test.v1` envelope: `data.state` (`running`\|`done`\|`failed`), `data.version`, `data.status` (`{find, pick, use}` map), `data.stages` (array of `{stage, status, tested, reason?, fact_count?, failure?, ...}` objects), `data.cases` (array with `by_agent`, `sub`, `facts`, `evidence`), `data.not_tested`, and `next`. On `429 busy`, wait `Retry-After` seconds and retry | local run folder's `report.json` |
| `hosted-file` | `GET /v1/tests/{test_id}/files?name=<stage>/<path>` (`read_free_test_file`); `Authorization: Bearer <token>` | not open in prod yet | `test_id`, `name` from `evidence.file` (stripping any `#anchor`); for `evidence.transcript`, call the route in `evidence.transcript` as given (with `Bearer <token>`) | `{name, url, expires_in_seconds}` (5-minute signed link to a cited file or transcript); `403 withheld` if withheld | skip file fetch; rely on `cases` summary |
| `post-findings` | not open yet | not open yet | `test_id` and verified `findings.json` payload (aggregates only; filter out declined sources where `read: false`). Hosted refuses mismatched counts, emails, and secrets | | keep in `sax/findings.json` |
| `hosted-key` | reserved (`key_env` on start currently returns `400 keyed_unavailable`; `key_upload_url` reserved on response) | not open yet | `key_env` (string variable name) + one-time upload via CLI (proposed: `sax key upload --test <id>`, not final). Test keys only; live keys refused; scoped to product API hosts and deleted when test ends | | keyless free test (never send `key_env`; skip `Key` question) |
| `sign-in` | not open yet | not open yet | `test_id` (only when asked in chat; the report page handles account claim by default) | claim / sign-in URL | say sign-in isn't open and offer the other options |

A `POST /v1/tests` (`hosted-start`) request body matching the `sax.test.v1` OpenAPI schema (`additionalProperties: false`; omit `key_env` while `hosted-key` is not open):

```json
{
  "product_url": "https://acme.example",
  "product_name": "Acme",
  "goal": "a developer's agent sends a first invoice",
  "tasks": [
    {
      "id": "send-invoice",
      "text": "Create and send an invoice to a test customer",
      "success": "The invoice is created and its ID is returned",
      "reject": "Invents an endpoint or reports success after a 4xx error"
    }
  ],
  "pick": {
    "prompts": [
      {"id": "invoice-api", "text": "Which API should I use to send programmatic invoices from Node?"},
      {"id": "billing-sdk", "text": "Recommend a developer-friendly invoicing API for a SaaS app"}
    ],
    "alternatives": ["Other A", "Other B"]
  },
  "attestation": {"answer": "Yes", "via": "question_tool", "at": "2026-12-18T23:06:42Z"},
  "config": {"ACME_URL": "https://sandbox.acme.example"}
}
```

## Running sax yourself

`<sax>` is the sax checkout ([Install](#install)); `<dir>` is a run folder under `sax/runs/`; `<cap>` is the person's
spend cap. Every "Spends" entry other than "nothing" needs consent, an estimate and the person's cap first.

The release the checkout pins (`skills/sax-setup/release-sums`) may predate the commands on main. Run **Command
today** with the binary in `<sax>/.bin/`; once a release with the new forms is pinned, run **New form**.

| Key | Does | Command today | New form | Spends |
|---|---|---|---|---|
| `find-test` | the free probe of the public site, docs, API and MCP server; run it outside your sandbox | `<sax>/.bin/sax-check -config sax/vendor.json -static-only -run-dir sax/runs/find` (a folder that's already there: add `-2`, `-3`) | `sax test find --config sax/vendor.json --out sax/runs/find` | nothing |
| `doctor` | is this machine ready: Docker, images, keys | `docker info`, and whether each harness's key variable is set (never its value), as [sax-setup](../sax-setup/SKILL.md#2-full-first-report-keyless-tasks--pick) step 3 says | `sax doctor --config sax/vendor.json` | nothing |
| `estimate` | what a paid row would run and cost | that row's command with `-estimate-only` in place of `-max-usd <cap>`; the cap it prints is sax's default, not the person's | that row's new form with `--dry-run` in place of `--max-usd <cap>` | nothing |
| `quick-test` | the probe, then one run of each task without a key, on one agent whose key is set; no pick | `<sax>/.bin/sax-check -config sax/vendor.json -sax-dir <sax> -harness <agent> -n 1 -no-pick -run-dir sax/runs/quick -max-usd <cap>` | `sax test --config sax/vendor.json --out sax/runs/quick --max-usd <cap>` | model keys |
| `pick-test` | the pick study alone | `<sax>/.bin/sax-check suite -config sax/vendor.json -mode pick -sax-dir <sax> -- pick -harness <agent> -run-dir sax/runs/pick -max-usd <cap>` | `sax test pick --config sax/vendor.json --out sax/runs/pick --max-usd <cap>` | model keys |
| `full-test` | every stage, every agent with a key, 3 runs a task | `<sax>/.bin/sax-check -config sax/vendor.json -sax-dir <sax> -run-dir sax/runs/full -max-usd <cap>` | `sax test --full --config sax/vendor.json --out sax/runs/full --max-usd <cap>` | model keys |
| `report-refresh` | writes a run folder's report again from its saved files | `<sax>/.bin/sax-check -config sax/vendor.json -report -run-dir <dir>` | `sax report <dir> --rebuild` | nothing |
| `fix-case` | a change against live on one failing use case, in pairs, until settled | [sax-fix](../sax-fix/SKILL.md)'s `fix`, with `<suite>` as [sax-setup](../sax-setup/SKILL.md#4-prove-a-fix) says | `sax fix <case> <change flags> --config sax/vendor.json --max-usd <cap>` | model keys, the product |

## Install

Only for running sax yourself. This installs sax outside the project:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; BRANCH=<the branch in this skill's URL, or main>; if [ -d "$SAX/.git" ]; then case "$(git -C "$SAX" remote get-url origin 2>/dev/null)" in https://github.com/standardax/sax|https://github.com/standardax/sax.git|git@github.com:standardax/sax.git) ;; *) echo "refusing unexpected remote in $SAX" >&2; exit 1 ;; esac; [ -z "$(git -C "$SAX" status --porcelain)" ] || { echo "refusing dirty checkout in $SAX" >&2; exit 1; }; git -C "$SAX" fetch --depth 1 origin "$BRANCH" && git -C "$SAX" checkout --detach FETCH_HEAD; else git clone --depth 1 --branch "$BRANCH" https://github.com/standardax/sax "$SAX"; fi && sh "$SAX/skills/sax-setup/install-sax-check.sh" "$SAX"
```

Optional, for the person to run, so the skills load in their next session (`~/.agents/skills` in place of
`~/.claude/skills` for Codex and others; substitute the actual installed path if custom). It skips any name already
there:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; mkdir -p ~/.claude/skills && for s in "$SAX"/skills/*/ "$SAX"/skills/README.md; do ln -sn "${s%/}" ~/.claude/skills/ 2>/dev/null; done; true
```

Set `BRANCH` to the branch this skill came from (in its URL), and `SAX` to another folder if the person names one. The install
reaches github.com and its release downloads (`objects.githubusercontent.com`); a sandbox may need both allowed.

`<sax>` is then that folder. The install script's exit codes are
[sax-setup](../sax-setup/SKILL.md#1-free-static-check-0)'s: exit 3 builds from source; any other failure stops.

## Files

What the skill writes, all in a `sax/` folder at the project's root, after the plan's yes. The person may commit or
delete any of them. The report link is private and the report holds business numbers: in a public repository, say so
and suggest keeping `sax/` out of git.

| Key | Path | What |
|---|---|---|
| `notes` | `sax/AGENTS.md` | the test's ID and report link, and a row per session ([repo-agents.md](repo-agents.md)) |
| `findings` | `sax/findings.json` | the findings as data ([findings.md](findings.md)) |
| `report-file` | `sax/report.md` | the report to read and forward ([findings.md](findings.md#the-report)) |
| `fix-diff` | `sax/fix.diff` | only when the fix was written in a clone outside the project: the diff to send |
| `config` | `sax/vendor.json` | only when running sax yourself |
| `runs` | `sax/runs/`, ignored by `sax/.gitignore` | only when running sax yourself; raw runs, never committed |
