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
(`free_test_status`, `start_free_test`, `read_free_test`, `read_free_test_file`, `post_findings`, `delete_findings`).
Production addresses aren't open yet: until a call's production base URL is filled in below (or the person's prompt
names a stand-in or staging base URL), use its fallback. Storing hosted's temporary test-scoped `token` and
`write_token` in a `chmod 600` temp file for these calls (never printing them or writing them to the project) is the
scoped hosted-session mechanism and does not conflict with `Hard rules`' ban on handling user or vendor secrets.

| Key | Path / MCP tool | Status | Takes | Returns | Fallback |
|---|---|---|---|---|---|
| `hosted-status` | `GET /v1/status` (`free_test_status`); no auth or consent | not open in prod yet | nothing | `free_tests`: `open`, `caller_can_start`, optional `reason` (`free_check_off`, `free_check_daily_cap`, `free_check_busy`) and `retry_after` (seconds) | if the prompt names no stand-in/base URL, treat hosted as unavailable immediately and use local `find-test` (never ask consent to hit an unbuilt endpoint) |
| `hosted-start` | `POST /v1/tests` (`start_free_test`); `Content-Type: application/json` (<=32 KiB). Save raw bytes directly to a `chmod 600` temp file (`umask 077 && curl -sS -o "$TMP/start.json" ...`) before parsing; never auto-retry on an ambiguous mid-response failure | not open in prod yet | required: `product_url` (`https://`), `goal`, `tasks` (0–3 items `{id?, text, success, reject}`; send `[]` when there are none—omitting `tasks` returns `400 invalid`), `attestation` (`{answer, via, at}`); optional: `product_name`, `api_url` / `mcp_url` (`https://` on the product's domain or a subdomain, no port/userinfo/query/fragment; on a keyed test `api_url`'s host must be in `key_hosts`), `pick` (`prompts`: 2 `{id, text}`, `alternatives`: 2–4 strings), plain `config` (<=10 non-secret `NAME: value` pairs, never credentials or `{{`), and for a keyed test (needs >=1 task): `key_env`, `key_class: "test"` (`"live"` returns `400 live_key_refused`), optional `key_hosts` (1–4 hosts, default `api.<domain>` + `<domain>`), optional `key_auth` (1–3 of `bearer`, `basic`, `token`, `header:<name>`, `query:<name>`; default `["bearer"]`) | `201`: `test_id`, one-time read `token` (`sax_ft_...`), one-time `write_token` (`sax_fw_...`, 7 days, posts/deletes findings only, never in `report_url`), one-time `report_url` (save to `sax/AGENTS.md` immediately; serves the HTML report and, with `Accept: application/json`, the `sax.test.v1` JSON envelope including `data.findings`), `stages` (`use: "not_run"` when `tasks` is `[]`), `eta`, `stored` (`product_url`, `task_count`, `pick_prompt_count`, `config_names`, `key_env_names`, plus `api_url`/`mcp_url` when given), and when keyed: `key_upload_url`, `key_upload_command`, `key_upload_expires_seconds` (3600), `key_hosts`. On `400`/`413`/`415`, fix `error.field` and retry once (re-ask consent if `attestation.at` is >24h old); on `429`/`503`, read `Retry-After` (`error.retry_after_seconds`) and fall back | local `find-test` |
| `hosted-report` | `GET /v1/tests/{test_id}?wait=0-50&since=<version>` (`read_free_test`); `Authorization: Bearer <token>` | not open in prod yet | `test_id`, `wait` (0–50s), `since` (previous `data.version`, starting at 0) | `sax.test.v1` envelope: `data.state` (`running`\|`done`\|`failed`), `data.version` (also bumps when `data.key` leaves `awaiting`), `data.status` (`{find, pick, use}` map), `data.stages` (array of `{stage, status, tested, reason?, fact_count?, failure?, ...}` objects), `data.cases` (array with `by_agent`, `sub`, `facts`, `evidence`), `data.not_tested` (`{what, why}` objects; convert to plain strings when posting `Findings`), `data.key` (`{env, state: awaiting\|sealed\|expired\|deleted, hosts, upload_expires_at?}` or `null`), `data.findings` (`untrusted: true`, `revision`, `note`, `findings[]` or `null`), and `next`. On `429 busy`, wait `Retry-After` seconds and retry | local run folder's `report.json` |
| `hosted-file` | `GET /v1/tests/{test_id}/files?name=<stage>/<path>` (`read_free_test_file`); `Authorization: Bearer <token>` | not open in prod yet | `test_id`, `name` from either `evidence.file` or `evidence.transcript` (both are relative paths for `?name=`; stripping `#anchor` is optional) | `{name, url, expires_in_seconds}` (5-minute signed download link on `storage.googleapis.com`); `403 withheld` if withheld | skip file fetch; rely on `cases` summary |
| `post-findings` | `PUT /v1/tests/{test_id}/findings` (`post_findings`; `DELETE` / `delete_findings` removes them); `Authorization: Bearer <write_token>`, optional `If-Match: <revision>` (`0` = only if none posted yet) | not open in prod yet | `Findings` JSON (<=64 KiB; plain one-line NFC text, no HTML/Markdown, aggregates only, filter out declined `read: false` sources; schema in [findings.md](findings.md#findingsjson)) | `200`: `{revision, changed, received_at, expires_at, findings[], warnings[]}` and `ETag: "<revision>"`. On `422` (`invalid_findings`/`score_mismatch`), fix `problems[]` (using `hosted` counts if mismatched) and retry once; `403` expired write token, `409` conflict (`current_revision`), `429` rate limit | keep in `sax/findings.json` |
| `hosted-key` | `PUT /keys/{test_id}/{token}` on share host via `key_upload_command` from `hosted-start` (`sax key upload --test <id> --env <VAR> --url <key_upload_url>`) | not open in prod yet | the person runs `key_upload_command` in their own shell; agent never reads the value. Test keys only (`400 live_key_refused`); scoped to `key_hosts` and deleted when `use` finishes | `200`: `{test_id, sealed, hosts}`; `data.key.state` moves from `awaiting` to `sealed` (1h expiry) | keyless free test (omit `key_env`; skip `Key` question) |
| `sign-in` | not open yet | not open yet | `test_id` (only when asked in chat; the report page handles account claim by default) | claim / sign-in URL | say sign-in isn't open and offer the other options |

A `POST /v1/tests` (`hosted-start`) request body matching the `sax.test.v1` OpenAPI schema (`additionalProperties: false`; omit `key_env`/`key_class`/`key_hosts`/`key_auth` for a keyless test):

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

The release the checkout pins (`skills/sax-setup/release-sums`) may predate the commands on main (until `v0.2.14+` is
pinned, `sax-setup` builds `sax` from source). Run **Command today** when only `<sax>/.bin/sax-check` is present; once
`<sax>/.bin/sax` is installed, run **New form**.

| Key | Does | Command today | New form | Spends |
|---|---|---|---|---|
| `find-test` | the free probe of the public site, docs, API and MCP server; writes the brief beside probe results | `<sax>/.bin/sax-check -config sax/vendor.json -static-only -run-dir sax/runs/find` (a folder that's already there: add `-2`, `-3`) | `<sax>/.bin/sax test <domain> --out sax/runs/find` (no config needed) | nothing |
| `doctor` | is this machine ready: Docker, images, keys | `docker info`, and whether each harness's key variable is set (never its value), as [sax-setup](../sax-setup/SKILL.md#5-run-agents) says | `<sax>/.bin/sax doctor --for use --config sax/sax.yaml --sax-dir <sax>` | nothing |
| `estimate` | what a paid row would run and cost | that row's command with `-estimate-only` in place of `-max-usd <cap>`; the cap it prints is sax's default, not the person's | that row's new form with `--dry-run` in place of `--max-usd <cap>` | nothing |
| `record` | each case's baseline and reference against the product, with the key, after the person approves `sax config manifest` and `plan` | — | `<sax>/.bin/sax config record --config sax/sax.yaml --sax-dir <sax> -approve <code> -run-dir sax/runs/record-1` | the product, judges (no `--max-usd`: its own yes) |
| `quick-test` | one run of each selected case on one agent whose key is set; no pick | `<sax>/.bin/sax-check -config sax/vendor.json -sax-dir <sax> -harness <agent> -n 1 -no-pick -run-dir sax/runs/quick -max-usd <cap>` | `<sax>/.bin/sax test use --quick -harness <agent> --config sax/sax.yaml --sax-dir <sax> --out sax/runs/quick --max-usd <cap>` | model keys |
| `pick-test` | the pick study alone | `<sax>/.bin/sax-check suite -config sax/vendor.json -mode pick -sax-dir <sax> -- pick -harness <agent> -run-dir sax/runs/pick -max-usd <cap>` | `<sax>/.bin/sax test pick --config sax/pick.yaml --sax-dir <sax> --out sax/runs/pick --max-usd <cap>` | model keys |
| `full-test` | every case on every agent with a key, 3 runs a case (`-all` is required) | `<sax>/.bin/sax-check -config sax/vendor.json -sax-dir <sax> -run-dir sax/runs/full -max-usd <cap>` | `<sax>/.bin/sax test use --config sax/sax.yaml --sax-dir <sax> -all -harness <agents> --out sax/runs/full --max-usd <cap>` | model keys |
| `report-refresh` | writes a run folder's report again from its saved files | `<sax>/.bin/sax-check -config sax/vendor.json -report -run-dir <dir>` | `<sax>/.bin/sax report <dir> --config sax/sax.yaml --rebuild` | nothing |
| `fix-case` | a change against live on one failing use case, in pairs, until settled | [sax-fix](../sax-fix/SKILL.md)'s `fix`, with `<suite>` as [sax-setup](../sax-setup/SKILL.md#6-prove-a-fix) says | `<sax>/.bin/sax fix <case> <change flags> --config sax/sax.yaml --sax-dir <sax> --max-usd <cap>` | model keys, the product |

## Install

Only for running sax yourself. This installs sax outside the project:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; BRANCH=<the branch in this skill's URL, or main>; if [ -d "$SAX/.git" ]; then case "$(git -C "$SAX" remote get-url origin 2>/dev/null)" in https://github.com/standardax/sax|https://github.com/standardax/sax.git|git@github.com:standardax/sax.git) ;; *) echo "refusing unexpected remote in $SAX" >&2; exit 1 ;; esac; [ -z "$(git -C "$SAX" status --porcelain)" ] || { echo "refusing dirty checkout in $SAX" >&2; exit 1 ;; }; git -C "$SAX" fetch --depth 1 origin "$BRANCH" && git -C "$SAX" checkout --detach FETCH_HEAD; else git clone --depth 1 --branch "$BRANCH" https://github.com/standardax/sax "$SAX"; fi && sh "$SAX/skills/sax-setup/install-sax-check.sh" "$SAX"
```

Optional, for the person to run, so the skills load in their next session (`~/.agents/skills` in place of
`~/.claude/skills` for Codex and others; substitute the actual installed path if custom). It skips any name already
there:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; SKILLS="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/skills"; mkdir -p "$SKILLS" && for s in "$SAX"/skills/*/ "$SAX"/skills/README.md; do ln -sn "${s%/}" "$SKILLS/" 2>/dev/null; done; true
```

Set `BRANCH` to the branch this skill came from (in its URL), and `SAX` to another folder if the person names one. The install
reaches github.com and its release downloads (`objects.githubusercontent.com`).

`<sax>` is then that folder. The install script's exit codes are
[sax-setup](../sax-setup/SKILL.md#1-install-sax-0)'s: exit 3 builds both binaries from source (`cd "$SAX" && GOBIN="$PWD/.bin" go install ./cmd/sax ./cmd/sax-check`); any other failure stops.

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
| `config` | `sax/sax.yaml` (with `sax/reference/`, `sax/repo/`, `sax/samples/`) and `sax/pick.yaml` | only when running sax yourself (written through [sax-author](../sax-author/SKILL.md)) |
| `runs` | `sax/runs/`, ignored by `sax/.gitignore` | only when running sax yourself; raw runs, never committed |
