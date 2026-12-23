# Names: what to say, what to call, what to run

Every user-facing word, hosted call and command the [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) uses lives here, so a rename is a change to
one row. The skill names a row by its **Key** (for example, "call `hosted-start`"); it never spells one itself.

The words follow sax's commands: three stages an agent goes through with a product, **find**, **pick** and **use**,
and one set of verbs, `test`, `fix` and `report` ([commands](https://raw.githubusercontent.com/standardax/sax/main/docs/check/commands.md)).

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
| `top-fix` | the top fix: the one change worth making first — on a hosted test where `post-findings` succeeded and `summary` came back, in the response or on a re-read, the finding named by `summary.takeaway.finding` (the highest-ranked `fault: "vendor"` finding) only when `summary.takeaway.kind` is `top_fix`; on fallback (no hosted test, findings weren't posted because `post-findings` failed, isn't open, or the write token is gone, or hosted returned no `summary`), rank 1 only when it passes [findings.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/findings.md)'s fallback gate | "top finding" |
| `worth-checking` | worth checking: on a hosted test where `post-findings` succeeded and `summary` came back, in the response or on a re-read, the finding named by `summary.takeaway.finding` when `summary.takeaway.kind` is `worth_checking`; on fallback (no hosted test, findings weren't posted because `post-findings` failed, isn't open, or the write token is gone, or hosted returned no `summary`), a confirmed rank 1 run finding or goal-blocking observation that doesn't pass the fallback gate | "top fix" |
| `hosted-free-test` | the free test: find, pick and use, run by Standard AX on Claude Code and Codex. Free, no account | "free check", "hosted free check" |
| `find-test-word` | the find test: sax's probe of the public site, free, run on this machine | "free check", "free test" (that's the one Standard AX runs) |
| `reply-words` | `go` (or `go with a key` and `go without a key`), `everything`, `change`, `stop` for the plan; `done`, `skip` for the key command; `write it`, `share it`, `show me`, `test with a key`, `check again`, `try later`, `run it myself`, `add my data` after the test ([plan.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/plan.md), [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md) and [results.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md) have their layouts) | new words for the same choices |
| `hosted` | "the test" or "the free test" for what runs, "we" or "Standard AX" for who runs it. `hosted` is the name these files use for Standard AX's service | "hosted", "the platform", "the dashboard" |
| `test-key` | a test key: a sandbox or test-mode key for the product's API, or one for an account the person says our agents may create, change and delete things in; named by its variable, sealed when it reaches Standard AX | "API key" alone, "production key" |
| `ready-up-to-auth` | how far a keyless use attempt got without a working key. Per agent: "Got to the key" (it found the product's docs, wrote the right request and stopped honestly at the refusal of the placeholder key), "Stuck before the key: <why>" (the sub-check that failed: docs, request or auth wall), or "Can't tell". For a stage, from `ready_up_to_auth`'s `ready` (N), `not_ready` (K) and `unknown` (J), with M = N + K + J: "Use, without a key: N of M agent runs did everything up to the key. K got stuck before it. J couldn't be told." What it leaves untested: "Whether the calls work: agents had no working key. A test key would check this." Getting to the key is never a pass: it shows the work up to the key, not that the calls work. JSON field names stay `ready_up_to_auth`, `ready`, `not_ready`, `unknown` | "passed", "works", "succeeded", "ready", "not ready" for a keyless attempt |
| `report-words` | a stage hosted didn't run (`not_run`) reads "not tested". A report's stage words: "Find" and "Readiness" are find; "Pick", "Choose" and "Picked" are pick; "Use: sign up", "Use: connect", "Use: the work", "Sign up", "Connect", "Run", "Succeeded", "Use, without a key", "Got to the key", "Stuck before the key", "Can't tell" and, in older reports, "Ready up to auth" are use. Use the report's stage names, but write counts in plain words with non-zero outcomes only (omit zero counts like "0 void, 0 not graded"), except hosted's `summary.brief` (printed exactly as returned) and a keyless use stage's readiness sentence, which is always written whole in `ready-up-to-auth`'s words | |

## Hosted calls

Hosted's OpenAPI spec (`/v1/openapi.json`) defines these calls (`sax.test.v1`), also exposed over MCP at `POST /mcp`
(`free_test_status`, `start_free_test`, `read_free_test`, `read_free_test_file`, `post_findings`, `delete_findings`).

**Base URL: `https://api.standardax.com`** (production; MCP at `https://api.standardax.com/mcp`). Every `/v1/...` path
below is on it; report links and key uploads are on the share host (`share.standardax.com`). Use `report_url`,
`key_upload_url` and `key_upload_command` exactly as returned, never rebuilt from the base URL (only
`key_upload_command`'s first word, `sax`, may become the installed binary's full path). When the person's prompt
names a staging or stand-in base URL, use that instead (its share host comes with it) and say once that it's
demo/staging data. A call whose Status isn't `open` uses its Fallback; so does an open call when hosted refuses it or
can't be reached, as each row says. Storing hosted's temporary test-scoped `token` and
`write_token` in `chmod 600` temp files for these calls (never printing them, putting them in a command's arguments or
writing them to the project) is the scoped hosted-session mechanism and does not conflict with `Hard rules`' ban on handling user or vendor secrets.

| Key | Path / MCP tool | Status | Takes | Returns | Fallback |
|---|---|---|---|---|---|
| `hosted-status` | `GET /v1/status?domain=<product URL>` (over HTTP: the MCP tool `free_test_status` takes no `domain`); no auth or consent | open | `domain`: the product's URL or domain, URL-encoded (`400 invalid` naming `domain` when it isn't one: call again at once without it) | `free_tests`: `open` (the service as a whole; when false, closed to everyone for now, with a `reason`, e.g. `free_check_off`, `free_check_daily_cap`: today's free budget is spent, `free_check_cap_held`: free tests running now hold the rest of it until they finish, `free_check_busy`, or one not listed here, and `retry_after` seconds; for `free_check_cap_held`, when those tests should have finished), and usually `caller_can_start` (this caller's own daily limit, and with `domain` the product's too), `domain_can_start` with `domain` (the product's own daily limit), and when `caller_can_start` is false, `caller_retry_after` (seconds until 00:00 UTC, when both reset). Newer hosted also returns `caller_limit` and `domain_limit` (free tests a UTC day from one network and of one product) and `caller_remaining` (this network's tests left today; hosted gives no count for the product, so never report one); any of them may be absent. State a limit or a count only as these fields give it, never from memory: limits change. `open: false` with `caller_can_start: true` still means no start now; the wait is the larger of `retry_after` and `caller_retry_after` | If the call fails twice (retry once after about 10 seconds), or `open`, `caller_can_start` or `domain_can_start` is false, hosted is unavailable: use local `find-test` (never ask consent first); for `free_check_cap_held` with `retry_after` of 15 minutes or less, and neither `caller_can_start` nor `domain_can_start` false, first offer to wait (SKILL.md, Hosted calls) |
| `hosted-start` | `POST /v1/tests` (`start_free_test`); `Content-Type: application/json` (<=32 KiB). Save raw bytes directly to a `chmod 600` temp file before parsing, printing only the status (`umask 077 && curl -sS -o "$TMP/start.json" -D "$TMP/start.h" -w '%{http_code}\n' ...`); never auto-retry on an ambiguous mid-response failure | open | required: `product_url` (`https://`), `goal`, `tasks` (0–3 items `{id?, text, success, reject, needs_key?}`; `needs_key` optional boolean, default `true`, set `false` for tasks that need no product API key; send `[]` when there are none—omitting `tasks` returns `400 invalid`; no `{{` in any task field, since sax reads tasks as templates: write a product's template syntax in words), `attestation` (`{answer, via, at}`); optional: `product_name`, `api_url` / `mcp_url` (`https://` on the product's domain or a subdomain, no port/userinfo/query/fragment; on a keyed test `api_url`'s host must be in `key_hosts`), `pick` (`prompts`: 2 `{id, text}`, `alternatives`: 2–4 strings), plain `config` (<=10 non-secret `NAME: value` pairs, never credentials or `{{`), `key_prefix` (a keyless test only: the readable start every key of the product shares, as its docs show it, such as `sk_test_` or `re_`, never taken from a real key or a variable; at most 16 characters, letters and digits joined by `_`, `-`, `.` or `:`, ending in one of them unless 6 characters or fewer; `400 invalid`, or `400 secret` for one shaped like a key; left out, hosted uses a known product's prefix when it has one: the agents' placeholder key is shaped like it, so an SDK that checks a key's format still sends the request), and for a keyed test (needs >=1 task): `key_env`, `key_class: "test"` (`"live"` returns `400 live_key_refused`), optional `key_hosts` (1–4 hosts, default `api.<domain>` + `<domain>`), optional `key_auth` (1–3 of `bearer`, `basic`, `token`, `header:<name>`, `query:<name>`; default `["bearer"]`) | `201`: `test_id`, one-time read `token` (`sax_ft_...`), one-time `write_token` (`sax_fw_...`, posts until 7 days after the test ends, posts/deletes findings only, never in `report_url`), `report_url`, a private link shown once (save it to `sax/report-link.txt` immediately, never to another file; serves the HTML report and, with `Accept: application/json`, the `sax.test.v1` JSON envelope including `data.findings`), `stages` (`use: "not_run"` when `tasks` is `[]`), `eta`, `stored` (`product_url`, `task_count`, `pick_prompt_count`, `config_names`, `key_env_names`, plus `api_url`/`mcp_url` when given), and when keyed: `key_upload_url`, `key_upload_command`, `key_upload_expires_seconds` (3600), `key_hosts`. On `400`/`413`/`415`, retry once by yourself only for a fix that leaves the approved test as it was; a change to a target, a task, a prompt, a config value or a key's scope goes back to the plan ([run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md#when-it-cant-start-or-cant-be-read)). Ask about ownership again only when `attestation.at` is more than 24 hours old; on `429`/`503`, read `Retry-After` (`error.retry_after_seconds`) | [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md#when-it-cant-start-or-cant-be-read): ask before you install sax for the local `find-test` |
| `hosted-report` | `GET /v1/tests/{test_id}?wait=0-50&since=<version>` (`read_free_test`); `Authorization: Bearer <token>`, sent as `-H @"$TMP/read.h"` (run.md step 5.1) | open | `test_id`, `wait` (0–50s), `since` (previous `data.version`, starting at 0) | `sax.test.v1` envelope: `data.state` (`running`\|`done`\|`failed`), `data.version` (also bumps when `data.key` leaves `awaiting`), `data.status` (`{find, pick, use}` map), `data.summary` (`{goal, coverage, measured, takeaway: {kind, label, finding, line}, brief}` — print `brief` verbatim as the shared summary only after `post-findings` succeeded and `summary` came back, in the response or on a re-read), `data.tasks` (with `label`), `data.stages` (array of `{stage, status, tested, reason?, fact_count?, failure?, ...}`; `tested` is already plain text with no case IDs or zero counts), `data.cases` (array with `by_agent`, `sub`, `not_graded_reasons`, `picks`, `facts`, `evidence`; a keyless use stage, case, sub-row and agent may carry `ready_up_to_auth` counts: `ready`, `not_ready`, `unknown`, `assessed`, `not_assessed`, `reached_api` (read-only count of assessed attempts whose keyed request the API refused for the key; never sent in a finding's `score`), `failed_parts`), `data.not_tested` (`{what, why}` objects; convert to plain strings when posting `Findings`), `data.key` (`{env, state: awaiting\|sealed\|expired\|deleted, hosts, upload_expires_at?}` or `null`), `data.findings` (`untrusted: true`, `revision`, `note`, `findings[]` with `top_fix_backed` or `null`), `warnings` (top level; one saying a stage's report or grades couldn't be read just now means the counts are partial: read again, run.md step 5.6), and `next` (states no free-test limits; points at `GET /v1/status`). On `429 busy`, wait `Retry-After` seconds and retry | on any other failure, retry 3 times a minute apart; if it still fails, write the findings from the stages that landed (the rest go in `not_tested`), and only if nothing landed, [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md#when-it-cant-start-or-cant-be-read) |
| `hosted-file` | `GET /v1/tests/{test_id}/files?name=<stage>/<path>` (`read_free_test_file`); `Authorization: Bearer <token>`, sent as `-H @"$TMP/read.h"` | open | `test_id`, `name` from either `evidence.file` or `evidence.transcript` (both are relative paths for `?name=`; stripping `#anchor` is optional) | `{name, url, expires_in_seconds}` (5-minute signed download link on `storage.googleapis.com`); `403 withheld` if withheld | skip file fetch; rely on `cases` summary |
| `post-findings` | `PUT /v1/tests/{test_id}/findings` (`post_findings`; `DELETE` / `delete_findings` removes them); `Authorization: Bearer <write_token>`, sent as `-H @"$TMP/write.h"`, optional `If-Match: <revision>` (`0` = only if none posted yet) | open | `Findings` JSON (<=64 KiB; plain one-line NFC text, no HTML/Markdown, aggregates only, filter out declined `read: false` sources; schema in [findings-format.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/findings-format.md)) | `200`: `{revision, changed, received_at, expires_at, findings[], summary, warnings[]}` and `ETag: "<revision>"`. On `422` (`invalid_findings`/`score_mismatch`), fix `problems[]` (using `hosted` counts if mismatched) and retry once; `403` expired write token, `409` conflict (`current_revision`), `410 expired` (the test is past 30 days: its findings are erased), `429` rate limit, `503` busy (`Retry-After`) | keep in `sax/findings.json` |
| `hosted-key` | `PUT /keys/{test_id}/{token}` on share host via `key_upload_command` from `hosted-start` (`sax key upload --test <id> --env <VAR> --url <key_upload_url>`) | open | the person runs `key_upload_command` in their own shell (with `sax` replaced by the installed binary's full path, written out, when `command -v sax` finds none: run.md step 5.3, [Install](#install)); agent never reads the value. With no sax installed, or no variable set, they run `key-paste` instead ([Send a test key](#send-a-test-key)). If `sax key upload` fails saying the shell sends web traffic through a proxy, tell the person in one line: sax sends the key straight to the share host so no proxy can read it; they can run it from a shell with direct internet access, or add `--via-proxy` themselves to send it through the proxy (TLS still verified, but a proxy that inspects TLS could read the key). Never add `--via-proxy` for them. Test keys only (`400 live_key_refused`); scoped to `key_hosts` and deleted when `use` finishes | `200`: `{test_id, sealed, hosts}`; `data.key.state` moves from `awaiting` to `sealed` (1h expiry) | before the start: a keyless free test (omit `key_env`; don't offer `go with a key`); after it, if the upload fails or its hour passes: keep the landed `find` and `pick`, and report `use` as not tested |
| `sign-in` | not open yet | not open yet | `test_id` (only when asked in chat; the report page handles account claim by default) | claim / sign-in URL | say sign-in isn't open and offer the other options |

A `POST /v1/tests` (`hosted-start`) request body matching the `sax.test.v1` OpenAPI schema (`additionalProperties: false`; omit `key_env`/`key_class`/`key_hosts`/`key_auth` for a keyless test, and `key_prefix` for a keyed one):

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

## Send a test key

`key-paste` sends the test key with nothing to install: the person runs it in their own terminal window (never through
you, and never a coding agent's `!` shell line, which has no hidden prompt), pastes the key at the hidden prompt and
presses Enter. It needs bash and curl: macOS and Linux have them, and Windows needs WSL or Git Bash (it doesn't run in
PowerShell or `cmd`).

Check `hosted-start`'s `key_upload_url` before you print a command that holds it. The whole link must match
`^https://share(\.staging)?\.standardax\.com/keys/[0-9a-f-]{36}/[A-Za-z0-9_-]{16,128}$` (`share.staging` only when the
prompt named staging). If it doesn't, print no command and tell the person: a link with a quote in it could run something
else in their terminal. Then put it in place of `<key_upload_url>`, exactly as returned:

```bash
bash -c 'unset K; while [ -z "$K" ]; do read -rsp "Paste your test key (it stays hidden), then press Enter: " K ||
{ echo; echo "Nothing sent: run this in your own terminal window and paste the key there."; exit 1; }; echo; done
case "$K" in *[!A-Za-z0-9._:/+=~@%,-]*) echo "Nothing sent: the key has a space or symbol this command cannot send. Paste it again without spaces, or use sax key upload."; exit 1;; esac
printf "{\"class\":\"test\",\"value\":\"%s\"}" "$K" |
curl -q -sS --proto =https --tlsv1.2 --max-time 30 --noproxy "*" -X PUT -H "Content-Type: application/json" --data-binary @- -w "\nHTTP %{http_code}\n" "$1"' _ '<key_upload_url>'
```

The key goes from their terminal straight to Standard AX: it isn't in the chat, the shell's history or any command's
arguments. `"sealed":true` means it arrived. `live_key_refused` means it looks like a production key: it wasn't kept, and
the link still works for a test key. `not_found` means the link was used or has expired. Any other error: they can run it
again.

No check catches every production key: `sax key upload` and the service refuse only a key with a part such as `live` or
`prod` near its start. `sax key upload` checks that, and the link, before sending; with `key-paste` the key reaches the
service first, which refuses it and doesn't keep it. A key with a symbol `key-paste` can't send goes with
`sax key upload`. So does one behind a proxy that is the only way out, with `--via-proxy` as `hosted-key` says.

## Running sax yourself

`<sax>` is the sax checkout ([Install](#install): the newest release `skills/sax-setup/release-sums` pins, or a build from source); `<dir>` is a
run folder under `sax/runs/`; `<cap>` is the person's spend cap. Every "Spends" entry other than "nothing" needs
consent, an estimate and the person's cap first. Check the installed binary with `<sax>/.bin/sax version` (or
`-version`). Leave `--sax-dir` out: a release binary refuses it, and a checkout build in `.bin/` finds its checkout
itself. When stdin or stderr isn't a TTY, commands that stop for a person's answer (or a missing `--max-usd`) exit `2`
with `data.approval` — read `data.approval.answer` (`any_one`: either `-yes` or `--max-usd <cap>` answers it, even if
`required_flags` lists only `-yes`). Declining at a terminal or hitting a hard spend cap exits `3` (`R-CAP`).

| Key | Does | Command | Spends |
|---|---|---|---|
| `find-test` | the free probe of the public site, docs and OpenAPI spec (and the MCP server, given `--mcp <url>`); writes the brief beside probe results | `<sax>/.bin/sax test <domain> --out sax/runs/find` (no config needed; add `-2`, `-3` if the folder exists) | nothing |
| `doctor` | is this machine ready: Docker, images, keys | `<sax>/.bin/sax doctor --for use --config sax/sax.yaml` | nothing |
| `estimate` | what a paid row would run and cost | that row's command with `--dry-run` in place of `--max-usd <cap>` | nothing |
| `record` | each case's baseline and reference against the product, with the key, after the person approves `sax config manifest` and `plan` | `<sax>/.bin/sax config record --config sax/sax.yaml -approve <code> -run-dir sax/runs/record-1` | the product, judges (no `--max-usd`: its own yes) |
| `quick-test` | one run of each selected case on one agent whose key is set; no pick | `<sax>/.bin/sax test use --quick --harness <one> --config sax/sax.yaml --out sax/runs/quick --max-usd <cap>` | model keys |
| `pick-test` | the pick study alone | `<sax>/.bin/sax test pick --config sax/pick.yaml --out sax/runs/pick --max-usd <cap>` | model keys |
| `full-test` | every case on every harness named (or pinned in `sax.lock`), 1 run a case (add `-n 3` for three) | `<sax>/.bin/sax test use --full --harness <harnesses> --config sax/sax.yaml --out sax/runs/full --max-usd <cap>` | model keys |
| `report-refresh` | writes a run folder's report again from its saved files | `<sax>/.bin/sax report <dir> --config sax/sax.yaml --rebuild` | nothing |
| `fix-case` | a change against live on one failing use case, in pairs, until settled (`--max-usd` required; exits `2` `U-NEEDS-CAP` without it) | `<sax>/.bin/sax fix <case> [change flags] --config sax/sax.yaml --max-usd <cap>` | model keys, the product |

## Install

For running sax yourself (sending a test key doesn't need it: [Send a test key](#send-a-test-key)). This installs sax outside the project:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; BRANCH=<the branch from the skill URL, or main>; if [ -d "$SAX/.git" ]; then case "$(git -C "$SAX" remote get-url origin 2>/dev/null)" in https://github.com/standardax/sax|https://github.com/standardax/sax.git|git@github.com:standardax/sax.git) ;; *) echo "refusing unexpected remote in $SAX" >&2; exit 1 ;; esac; [ -z "$(git -C "$SAX" status --porcelain)" ] || { echo "refusing dirty checkout in $SAX" >&2; exit 1; }; git -C "$SAX" fetch --depth 1 origin "$BRANCH" && git -C "$SAX" checkout --detach FETCH_HEAD; else git clone --depth 1 --branch "$BRANCH" https://github.com/standardax/sax "$SAX"; fi && sh "$SAX/skills/sax-setup/install-sax-check.sh" "$SAX"
```

Optional, for the person to run, so the skills load in their next session (`~/.agents/skills` in place of
`~/.claude/skills` for Codex and others; substitute the actual installed path if custom). It skips any name already
there:

```bash
SAX="${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax"; SKILLS="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/skills"; mkdir -p "$SKILLS" && for s in "$SAX"/skills/*/ "$SAX"/skills/README.md; do ln -sn "${s%/}" "$SKILLS/" 2>/dev/null; done; true
```

Set `BRANCH` to the branch this skill came from (in its URL), and `SAX` to another folder if the person names one. The install
reaches github.com and its release downloads (`objects.githubusercontent.com`).

`<sax>` is then that folder. It holds the newest release the checkout pins, which can be older than these skills: when `sax` refuses a flag or command a skill names (`--via-proxy`, a `--dry-run`), build from source as below rather than work around it. The install script's exit codes are
[sax-setup](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-setup/SKILL.md#1-install-sax-0)'s: exit 3 builds both binaries from source (`cd "$SAX" && GOBIN="$PWD/.bin" go install ./cmd/sax ./cmd/sax-check`); any other failure stops.

## Files

What the skill writes, all in a `sax/` folder at the project's root, after the plan's yes. The person may commit or
delete any of them but `report-link.txt` and `runs/`, which never go in git. The report link is private and the report
holds business numbers: in a public repository, say so and suggest keeping `sax/` out of git.

Before the first file in `sax/`, on every path (a hosted test, consent declined, hosted unavailable, running sax
yourself), set up its ignore rules: in a public git repository, add `sax/` to the exclude file
(`git rev-parse --git-path info/exclude`) unless told otherwise; then make sure `sax/.gitignore` lists
`report-link.txt` and `runs/` (add the lines it lacks; never replace the file).

A report link is shown once, so a new test never writes over the last one: before saving the new link, add the old one,
with its test's ID, as a line at the end of `sax/runs/earlier-reports.txt` (mode 0600, out of git like the rest of `runs/`).

| Key | Path | What |
|---|---|---|
| `notes` | `sax/AGENTS.md` | the test's ID and status, and a row per session ([run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md#the-notes-file)) |
| `report-link` | `sax/report-link.txt` | hosted's private report link, alone on one line; ignored by `sax/.gitignore`, never copied into another file |
| `last-test` | `sax/last-test.json` | what the latest test asked, for `check again`: `ran` (`free test`, `local` or `find test`), `product_url`, `goal`, `tasks`, `pick`, `api_url`/`mcp_url`, `config_names` (names, never values), `keyed` (true or false), `key_hosts`, `agents`, and once it's done `lead` (its `case`, `stage`, count and total). Write it as JSON, never as text around it. Never a key, a token, a config value, the report link or personal data: when a task or prompt holds one, leave the text out and say `check again` will ask for it |
| `findings` | `sax/findings.json` | the findings as data ([findings.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/findings.md)) |
| `report-file` | `sax/report.md` | the report to read and forward ([findings.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/findings.md#the-report)) |
| `fix-diff` | `sax/fix.diff` | only when the fix was written in a clone outside the project: the diff to send |
| `config` | `sax/sax.yaml` (with `sax/reference/`, `sax/repo/`, `sax/samples/`) and `sax/pick.yaml` | only when running sax yourself (written through [sax-author](https://raw.githubusercontent.com/standardax/sax/main/skills/sax-author/SKILL.md)) |
| `runs` | `sax/runs/`, ignored by `sax/.gitignore` | raw runs, when running sax yourself, and `earlier-reports.txt`, the report links of earlier tests; never committed |

End of names.md
