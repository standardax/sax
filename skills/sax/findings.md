# Findings and the report

Read this file in step 6. The [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) writes `sax/findings.json` (data) and `sax/report.md` (human summary) at the end of a test. Hosted's results, or a local run folder, hold the evidence; these files say what it means and why it matters to this business. `sax/findings.json` matches hosted's `Findings` schema (`PUT /v1/tests/{test_id}/findings`) directly, filtering out declined (`read: false`) sources when posting.

## Checking findings against code, docs and pages

Check every finding against hosted's cases, probe data and transcripts before ranking it, then confirm it, drop it or mark it `unsure`. Claim only what a run or your own check showed:

- **Reproduction rules.** With consent, you may send the product keyless GET or HEAD requests using the client or user agent the evidence names, and you may repeat a keyless read the runs made; never submit a form or write anything (no new sign-ups or sends), never with a key, never a paid call, and never messaging people outside the test. Without consent (hosted unavailable or consent declined), make only the public reads step 1 allows.
- **Follow-up before posting.** For each finding you'd rank in the top three, make about one read-only check outside hosted's results, within the consent already given (the reproduction rules above): read the docs page, code or published package the failure points at (read a package's files, never run its install scripts), or reproduce one request. In code, include every other path that takes the same input or enforces the same rule (a second endpoint, an import, a cache), so the fix names them all. Public code is a public page: read it even after `"Read public code only"`, using the repo tree/search or a shallow read-only clone in your temporary folder.
- **Never restate a tool's output unchecked.** Local `report.json`'s `summary.brief`, probe facts and your own earlier notes are claims: check each one you repeat against the case, probe item or page it describes. A report once said "llms.txt: none" while the probe had found one. (On a hosted test, `data.summary.brief` returned after `post-findings` is computed directly from Standard AX's own counts and hero gate and is printed verbatim.)
- **Status (`confirmed` / `unsure`).** Only `confirmed` and `unsure` are valid in `findings.json` (`resolved` is set only by hosted and is refused with `resolved_by_hosted`):
  - `confirmed`: supported by the code, your own reproduction, docs/spec, or hosted's direct run evidence (for closed code or silent docs where hosted's runs are the evidence, still mark `confirmed`, cite any page or file you read that shows it, note in the report that it wasn't reproduced locally, and give the person a way to verify it — a logged-out browser check for a non-engineer, or a keyless `curl` / test-key check for an engineer). Status is about what the **title** claims, so a `confirmed` title states the symptom the runs saw. A cause no run or check showed (closed code, why an agent picked another product when no answer says) is inference: write it in `suggestion` and `report.md` as "likely" or "inferred", never as seen. A title that claims a cause is `confirmed` only with a `url` or `file` entry with `"agrees": true` that shows that cause; otherwise retitle it to the symptom or mark it `unsure`. A docs section that is empty until a browser runs its script is empty for agents (`confirmed` from the fetched HTML; note a browser may show more). Add a `url` or `file` evidence entry with `"agrees": true` beside the `case` or `sax` entries whenever something you read supports the finding (a docs page missing the step counts). Hosted accepts a `confirmed` finding other than an observation without one, but answers the post with the warning "confirmed, but no evidence of the agent's agrees" (shown to you, not to people): expected when only hosted's runs show the symptom (closed code, a keyed call), so keep it `confirmed` then; the warning is never acceptable for a cause you inferred. Never set `agrees: true` on a page that doesn't support the finding.
  - `unsure`: when you can't tell either way, when hosted's evidence doesn't match the case, or when your own requests failed to reproduce a hosted claim about a public page/host (put your results beside it in `evidence`). A search engine's summary isn't reading the page and never confirms a finding.
- **Hosted versus what you read.** When a page hosted calls missing answers 200 **and actually holds the expected docs content** (not a login wall, marketing redirect or soft 404), go by what you read and say so. When hosted's claim matches what you read, it's `confirmed`, not a mismatch. A code bug no run hit is an observation, ranked after run findings.
- **Hosted's own mismatches** (note briefly in `report.md`, and in a `url` or `file` entry's `says` when you have one; runs hosted calls void stay out of every denominator):
  - When a stage line disagrees with its cases, lead with each agent's own counts from the cases.
  - When a case's evidence describes another task in the test, keep it on the case hosted gave it with that case's counts, name which task the evidence is about, and mark it `unsure` unless you confirm its attribution against code or docs.
  - When evidence fits no task (names a tool or step no task used), mark it `unsure`.
  - One root cause across multiple cases is one finding; cite each case in `evidence[]` rather than summing counts across cases.
- **Agents' reasons.** A guessed host counts as evidence when an agent's quoted reason names it; **only with consent**, when a reason points at a login wall or missing developer site, you may check likely hosts (`developer.`, `docs.`) with GET or HEAD. When an agent says a page is missing that actually exists, the finding is that agents don't find it: count links to it from the pages agents start at (home, `/llms.txt`, product page). Also flag any API call the goal needs that isn't in the docs and had to be dug out of a spec.

## What counts as a finding

- **Run finding or observation.** Every finding points at test evidence (a hosted `case` or `sax` artifact, or a check/issue/request/transcript in a local run folder). Problems noticed while mapping, and generic hygiene no agent hit (below), are observations (`"score": {"type": "observation"}`, pointing at the `url`/`file` you read). Anything you can't point at is neither.
- **A probe Fact is context, not a finding, unless it blocks the goal.** Missing sitemap or JSON-LD is context (at most an observation, as below); `robots.txt` blocking the only API spec is a finding when an agent in the runs hit it.
- **Generic hygiene ranks only when an agent hit it.** Redirects, the body format of 404s and 401s, `robots.txt`, JSON-LD, sitemaps, file-name case (`/AGENTS.md`) and user-agent quirks (such as one client's user agent refused) are run findings only when an agent in the runs hit them: a transcript or case shows an agent's request met it and it changed what the agent did. A failed probe check is the probe, not an agent. Otherwise keep the item, as an observation: `url` evidence from your own request, the probe check named in `says`, and in `expect_cases` only when hosted landed a `find/<check>` case for it. It ranks after every run finding, never as the top fix, and goes under "Also noticed" in `report.md`. Within the 10-finding cap, run findings come first.
- **The fix follows the evidence.** A suggestion addresses what the evidence shows went wrong, not a gap you noticed elsewhere. For a pick share, read the answers (the case's facts and its `sax` records): when an answer says why it picked another product (price, a missing feature, a remembered default), the fix addresses that reason and the finding cites that record. When no answer says why, `suggestion.what` starts "Reason not seen:" and names a follow-up that would show it (a rerun with a prompt that asks for the reason), with no `where`, `effort` or `expect_cases`; don't pick a gap to fix. A `pick` finding (`score.type == "share"`) is never `"Top fix"` — rank it below any confirmed `find`/`use` vendor defect, and label it **"Worth checking"** per Ranking below. A "Reason not seen" finding ranks after confirmed findings with a fix in its tier, before `unsure` ones.
- **Fault.** One of sax's [failure classes](https://raw.githubusercontent.com/standardax/sax/main/docs/run/failures.md): `vendor`, `agent`, `infrastructure`, `guard`, `setup`, or `unsure`. Only `vendor` findings point to a product change the vendor can make. A test agent skipping clear, reachable docs is not a vendor-facing finding and never a top fix: omit it from `findings.json`, and don't relabel it `unsure` to keep it (note it in one line under "Limits and next check" in `report.md` if counts need context). Exception: when the agent called a retired, renamed or legacy host, endpoint or version of this product, and you confirmed that the old one fails or misleads, or that the docs agents start from don't say it's retired, keep the finding. Title it by that symptom; use `vendor` when you confirmed the product-side gap, else `unsure`. Keep `infrastructure`, `guard` and `setup` under "Limits and next check" in `report.md`, never among fixes (and if included in `findings.json`, rank them last after product findings and observations). Setup artifacts (a keyless 401, a placeholder key, sax's proxy) are `setup`, never product findings. The exception: the product's answer to a setup artifact is a `vendor` finding when it misled an agent (a bad key answered with 404 instead of 401, which an agent read as a wrong endpoint); cite the transcript where it misled. That needs a cited case that `fail`ed or is `not_graded`: hosted refuses a product finding whose every case is `void` or not tested, so then write it as an observation from your own reproduction (a keyless request that shows the same answer); if you can't reproduce it keylessly, put it under "Limits and next check". Hosted's warning "every case it cites is not graded" is expected for this finding.
- **Counts with denominators.** Always write `"0 of 2 runs"`, `"2 of 9 probe checks"` in `report.md`. Every count traces to a case or stage line; when hosted gives no denominator (a note), quote the note and invent none. Never write a grade, a score out of 100, or a word like "good".

## Ranking, and the top fix

Rank the findings `1..n` with no gaps, then label the report's lead ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)'s `top-fix` and `worth-checking`):

- **On a hosted test when `post-findings` succeeded and `summary` came back, in the response or on a re-read (single source of truth):** post `sax/findings.json` first and follow the `summary` hosted returns (or `data.summary` on a re-read). Lead with the finding `summary.takeaway` names (`takeaway.finding`, the highest-ranked `fault: "vendor"` finding, whatever rank 1's fault is), using the finding's own number from `takeaway.line`, not `"finding 1"`. Name it by `takeaway.label` exactly as returned, never a label of your own, and call it a top fix only when `takeaway.kind` is `top_fix`. Reserve `pending` (whose `takeaway.label` is `""`) for a test with no findings written. If `takeaway.finding` has `status: "unsure"`, state that in the lead and don't repeat it under `"Unsure"`. Never call a pick-only finding or `"Reason not seen"` the top fix.
- **Fallback (when no hosted test ran, the findings weren't posted — `post-findings` failed, isn't open, or the write token is gone — or hosted returned no `summary`):** label the lead with the first matching rule below, say the findings weren't posted if a hosted test ran without a successful post, and do not print hosted's `summary.brief` as the verdict (its takeaway is still `pending`):
  - **Top fix:** rank `1` is `confirmed`, fault `vendor`, and is a failed `find` check, a failed `use` count, a `use` count whose `ready_up_to_auth.failed_parts` has a part other than `docs.read` above `0` (an attempt not ready only because the agent skipped reading the docs, `docs.read`, never backs a Top fix by itself; counts are per case, so a case where another attempt failed `request.key` still backs it), or a CDN/WAF block an agent hit (`score.type` is `check` or `count`, never `share` or `observation`).
  - **Worth checking:** any other `confirmed` rank `1` run finding (`pick`, or cause not known / fault `unsure`), or an `observation` that blocks the goal (labeled as reading, not a run).
  - **Nothing to fix:** everything else (`findings: []`, only non-blocking observations, or only `unsure`-status findings — `unsure` findings stay under `"Unsure"`), leading with `"No confirmed top fix from keyless checks"` (when `use` ran keyless, pointing to a test key as the next step) or `"nothing to fix from these runs"` otherwise, naming any untested stages in the same lines; mapping observations follow as `"also noticed"`.

When the goal needs working API calls and no working key was used, say once (not again when hosted's `summary.brief` or the keyless sentence already says agents had no key), at the top of chat and `report.md`: `"Your API workflow goal wasn't fully tested: agents had no working key. A test key would check whether the calls work."` When no agents ran at all (the find test alone), say instead: `"Your API workflow goal wasn't tested: no agents ran. This checked your public pages only."`, and don't lead with `"nothing to fix from these runs"`: say `"The public pages passed these checks"`, with the count. Name only the stages that ran. If `use` didn't run, say so. If every attempt was void, give that reason instead. This holds even when some keyless attempts were graded. Skip it when there is no API or the goal is only about getting picked. Say the same in chat: which stages the verdict covers and which weren't tested. Any stage the goal depends on that wasn't tested goes in the first lines of any report.

1. **Blockers first:** a probe blocker (`summary.readiness.blockers`; generic hygiene only when an agent hit it), a task every agent failed in graded runs, or a check every run failed. Measured `vendor` defects in `find` or `use` always outrank `pick` shares (`pick` findings are labeled `"Worth checking"`, never `"Top fix"`). In keyless `use` runs, state only non-zero outcome counts in plain words (omit zero counts like `"0 void, 0 not graded"`), then, when the stage has `ready_up_to_auth` with `assessed` above 0, how far the agents got without a key in [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)'s `ready-up-to-auth` words (this sentence is exempt from the zero-count rule and is always written whole): "Use, without a key: N of M agent runs did everything up to the key. K got stuck before it. J couldn't be told." (N `ready`, K `not_ready`, J `unknown`, M their sum; add how many weren't assessed when `not_assessed` is above 0; when the stage has `ready_up_to_auth` but none was assessed, write "Use, without a key: none assessed."), in these words whatever words hosted's own line uses, and rank by customer harm (tasks that require a working key are `not_graded`, not failed tasks). An agent stuck before the key is a measured symptom (a `count` score carrying hosted's `ready_up_to_auth` counts, all three or none), attributed by the Fault rules above (`vendor` only with evidence the product caused it; omit skipped-clear-docs quirks per Fault rather than relabeling them `unsure`; `unsure` otherwise). Never call getting to the key a pass, or say the task passed or the calls work: the agents had no working key. **Rank order enforced by hosted:** product findings (`vendor`, `agent`, `unsure` — this skill omits `agent` quirks per Fault) with a measured score (`check`, `count`, `share`) first, then product `observation` findings, then test failures (`infrastructure`, `guard`, `setup`). On the fallback, an observation leads only when no run found anything and it blocks the goal (labeled as reading, not a run); when `findings.json` holds no run finding (only non-blocking observations and test failures), rank `1` is not a top fix: lead with `"No confirmed top fix from keyless checks"` (when `use` ran keyless) or `"nothing to fix from these runs"` and list them under `"Also noticed"`. On a hosted test where `post-findings` succeeded and `summary` came back, in the response or on a re-read, follow `summary.takeaway` even when it names an observation, and say it came from reading, not a run.
2. **Then by impact:** flow usage, error clusters and issues from the context sources the person allowed. If numbers are too thin (a few dozen views), say so and rank by centrality to the goal.
3. **Then by effort** among fixes for the same root cause: docs or error-message change before API/SDK change. When the root cause is API behavior, the API change is the fix and a docs edit is its stopgap named beside it. When the behavior is intended and documented somewhere agents didn't read, the fix is the docs agents read, with an API change named as the open decision.

Within each rank tier (measured product findings first, then product observations, then test failures), place `unsure` findings after `confirmed` ones (`rank` still sequential integers `1..n` in `findings.json`, listed under "Unsure" in `report.md`, then observations under "Also noticed"). Write at most 10 findings (fewer is fine; `[]` when nothing is worth fixing). A find-test-only report states it tells nothing about pick and use.

## findings.json

Matches hosted's `PUT /v1/tests/{test_id}/findings` (`Findings`) schema (`additionalProperties: false` everywhere — do not add top-level `product`, `goal`, `test`, or finding `flags`/`checked_against` when posting):

```json
{
  "version": 1,
  "rubric": "sax-findings-1",
  "test_id": "00000000-0000-4000-8000-000000000001",
  "written_by": {"kind": "agent", "agent": "claude-code", "model": "claude-opus-5-5"},
  "written_at": "2026-12-18T21:04:00Z",
  "stages_covered": ["find", "pick", "use"],
  "sources": [
    {"kind": "public_site", "name": "https://acme.example", "used_for": "what agents read", "read": true},
    {"kind": "repo", "name": "acme/docs", "used_for": "check findings against the docs source", "read": true},
    {"kind": "mcp", "name": "posthog", "used_for": "rank flows by use", "read": true}
  ],
  "findings": [
    {
      "id": "f1",
      "rank": 1,
      "title": "Acme's site rules tell Claude not to read the docs, and its fetch was refused",
      "stage": "find",
      "score": {"type": "check", "check": "find/robots_purpose", "state": "fail"},
      "fault": "vendor",
      "status": "confirmed",
      "evidence": [
        {"case": "find/robots_purpose"},
        {"sax": "find/probe.json#1"},
        {"sax": "use/keyless/use_send-invoice/claude-code/0/record.json"},
        {"file": "public/robots.txt", "line": 3, "source": "acme/docs", "says": "Disallow: /docs under User-agent: Claude-User", "agrees": true},
        {"url": "https://acme.example/robots.txt", "source": "https://acme.example", "says": "Live robots.txt matches repo", "agrees": true}
      ],
      "impact": {"text": "/docs/quickstart is the first page for 61% of new sign-ups", "source": "posthog"},
      "suggestion": {
        "what": "Allow AI assistant crawlers to read the documentation pages.",
        "where": "public/robots.txt (Claude-User, ChatGPT-User, Perplexity-User on /docs)",
        "expected": "the robots check passes and agents can fetch the docs",
        "expect_cases": ["find/robots_purpose"]
      }
    },
    {
      "id": "f2",
      "rank": 2,
      "title": "Codex recommended Acme in only 1 of 5 answers about invoicing tools",
      "stage": "pick",
      "score": {"type": "share", "prompt": "invoice-api", "harness": "codex", "pass": 1, "fail": 4, "void": 0, "not_graded": 0},
      "fault": "vendor",
      "status": "confirmed",
      "evidence": [
        {"case": "pick/invoice-api"},
        {"sax": "pick/pick/pick_acme/invoice-api/codex/search/0/record.json"},
        {"url": "https://acme.example/pricing", "source": "https://acme.example", "says": "The free tier (100 invoices a month) appears only in an image", "agrees": true},
        {"url": "https://acme.example/llms.txt", "source": "https://acme.example", "says": "No pricing or free tier stated", "agrees": true}
      ],
      "suggestion": {
        "what": "State the free tier in plain text on the pricing page and in the AI index. The cited answer said Acme has none.",
        "where": "https://acme.example/pricing and https://acme.example/llms.txt",
        "expected": "answers stop saying Acme has no free tier",
        "expect_cases": ["pick/invoice-api"]
      }
    }
  ],
  "not_tested": ["Whether the calls work: agents had no working key. A test key would check this."]
}
```

- **Plain-English headlines & fixes (shown on the web report):**
  - Keep every finding `title` **90 characters or fewer**, in plain English a founder or marketer understands at a glance: no URLs, HTTP or error codes, file paths, code identifiers or raw case slugs (such as `POST /v2/...`, `HTTP 403 Error 1010`, `Python-urllib`, `find/...`).
  - State what happened to agents with the exact measured count from hosted's results when there is one (never inflate or round counts).
  - Open `suggestion.what` with a plain-English sentence saying what to change (except `"Reason not seen:"` findings, which open with that phrase); put exact settings, hostnames, file paths, error codes and client names in `suggestion.where` and `evidence[].says`.
  - Omit `suggestion.effort` (do not guess implementation times; the field is optional).
  - Before calling `post-findings`, check every finding `title` is <=90 characters and free of URLs, error codes, file paths or case slugs, and rewrite any failure before posting.
- **Plain text & API limits:** every string is one line of NFC plain text (no HTML, no Markdown links, backticks, `**`, `__`, or newlines). Limits: at most 10 findings, 12 sources, 16 evidence entries per finding, 20 `not_tested` notes (plain strings; convert `{what, why}` objects from `GET /v1/tests/{id}` into `"<what>: <why>"`), 8 `expect_cases`, 64 KiB total; per-field API character caps: `title` and `suggestion.what` <= 300 (keep `title` <= 90 per above), `impact.text`, `suggestion.expected`, `evidence[].says`, and `not_tested[]` <= 200, `suggestion.where` and `sources[].used_for` <= 160, `sources[].name` <= 120 (no URL query), `written_by.model` <= 60, `written_by.agent` <= 40. Before posting, check every field against its cap, the 200- and 160-character ones too (for example `jq '[.findings[] | (.title, .suggestion.what) | strings | length] | max' sax/findings.json`): hosted refuses the whole post for one string over its cap. Secrets are refused, and so is any email address not on the product's domain.
- `score` is typed and checked against hosted's own numbers (never send `of`; omitted `pass`/`fail`/`void`/`not_graded` counts default to `0`):
  - `{"type": "check", "check": "<check or find/check>", "state": "pass|fail"}`: a find check (`kind: "check"` only — not `kind: "fact"` probe items);
  - `{"type": "count", "case": "use/<task>", "harness": "codex|claude-code|all", "pass": 0, "fail": 2, "void": 0, "not_graded": 0}`: task attempts (`pass`/`fail`/`void`/`not_graded` must match hosted's case counts); a keyless `use` case may add `"ready"`, `"not_ready"` and `"unknown"`, all three or none (unlike the others they never default to `0`, and never on a keyed or non-`use` case), each equal to hosted's `ready_up_to_auth` counts for that case and harness (only when hosted returned `ready_up_to_auth` for it);
  - `{"type": "share", "prompt": "<prompt-id>", "harness": "claude-code|codex|all", "pass": 3, "fail": 7, "void": 0, "not_graded": 0}`: pick shares (`pass`: picked product; `fail`: picked another product or abstained/`none`);
  - `{"type": "observation"}`: something you read while mapping, or generic hygiene no agent hit, with no run finding behind it (**cannot** cite `case` or `sax` entries in `evidence[]` — use `url`/`file` evidence only, and rank after measured product findings).
- `evidence[]` entries (`EvidenceEntry`): each carries **exactly one** locator:
  - Standard AX's (checked): `{"case": "<stage>/<id>"}` or `{"sax": "<stage>/<path>#<anchor>"}` (a file or transcript from hosted's case evidence), with nothing else: no `line`, `source`, `says` or `agrees` (hosted refuses the post with `422 invalid_findings`); put your own checks of product pages or code in separate `url` or `file` entries;
  - Agent's (unchecked; replaces `checked_against`): `{"url": "https://..."}` (no query/user) or `{"file": "<repo path>", "line": 3}`, each paired with `"source"` (a declared source `name`), `"says"`, and `"agrees"` (`true`, `false`, or `null` when nothing could be checked). Never send `"from"` (hosted sets it on read).
- `written_at` comes from `date -u +%Y-%m-%dT%H:%M:%SZ`. `written_by.kind` is `agent` or `person`.
- `sources` in local `sax/findings.json` may list every source named to the person with `read` true/false (by source name, never values). When calling `post-findings`, send **only** entries with `"read": true` (filter out any declined source).
- `impact` states why the finding matters from a declared source with `read: true` (omit if none was read; never divide two counts unless the source says they're the same population).
- Omit `suggestion.effort` (do not guess implementation times; the field is optional). `expect_cases` lists landed case IDs expected to move.
- Aggregates only everywhere (never names, personal emails, personal data, raw records, keys, tokens or request headers). For local-only runs with no `test_id`, omit `test_id` and keep `sax/findings.json` local.

## The report

`sax/report.md`, in this order, under 400 words when it can be. **Plain prose, no jargon:** never write raw case IDs (`find/default-client-ua`, `pick/...`, `use/...`), internal field names (`docs.read`, `ready_up_to_auth`, `not_graded`), numbered section headings (`## 1. The top fix`), or zero counts (`0 pass, 0 fail, 0 void, 1 not graded` — write only non-zero outcomes in plain words, e.g., `"5 of 6 passed, 1 not graded"`), **except** hosted's `summary.brief` (printed exactly as returned) and the whole `ready-up-to-auth` sentence. Keep internal identifiers in `findings.json` only.

1. **The lead** — on a hosted test where `post-findings` succeeded and `summary` came back, in the response or on a re-read, open with hosted's `summary.brief` verbatim, then expand `summary.takeaway.finding` under `summary.takeaway.label`, exactly as returned (using its own number from `summary.takeaway.line`, not `"finding 1"`; if `takeaway.finding` has `status: "unsure"`, note that here and don't repeat it under **Unsure**). When no hosted test ran, the findings weren't posted (`post-findings` failed, isn't open, or the write token is gone), or hosted returned no `summary`, label per the Fallback under Ranking (**The top fix**, **Worth checking**, or **Nothing to fix**), note that findings weren't posted if a hosted test ran without a successful post, and include the API-goal line at the top when it applies (Ranking says when, and its words when no agents ran). In one or two plain sentences: what to change, where, what it should change, and why it matters (`impact`) — or for a `"Reason not seen"` finding under **Worth checking**, its share and the follow-up. When the root cause is API behavior, the API change leads even if only docs are editable; the docs edit follows as its stopgap. Then counts and evidence.
2. **What agents did**, one short line per stage in plain words (each agent's count before the total when they differ), reading hosted's plain `stages[].tested`, `cases[].not_graded_reasons` (translating reason codes like `edge_block` or `needs_key` into plain words), `cases[].picks` and `tasks[].label` directly (or checked against local `report.json`), each with denominator and stage ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)'s `report-words`). Untested stages read `"not tested"` with the reason. A keyless `use` stage's line gives its non-zero outcomes, then the `ready-up-to-auth` stage line (Ranking, item 1, always written whole), never "ready up to auth".
3. **Other findings**, ranked: every other `confirmed` run finding with fault `vendor` or `unsure` (write "cause not known" for `unsure`), each with counts, evidence and suggestion. Add **Unsure** (status `unsure`, excluding any already led above) and **Also noticed** (observations, generic hygiene no agent hit, excluding any already led above) only when non-empty.
4. **Limits and next check**: one tight section (not four separate boilerplate sections) covering:
   - what wasn't tested (`limits`, not-tested checks, test failures like `infrastructure`/`guard`/`setup`, and any `agent` quirk such as a test agent skipping clear docs in one line). If `use` ran keyless with at least one task that needs a key (not when `tasks: []`, `not_run`, or every task has `needs_key: false`), write `"Whether the calls work: agents had no working key. A test key would check this."` and name the tasks a test key would test next (with a narrowly scoped test key, which tasks stopped at its scope; tasks stopped for a key or scope are `setup` limits if cited in `findings.json`);
   - the single best next check (a new free test with a test key, to get past the first call, or `fix` / `re-check` to verify the top fix);
   - one line of sources read (plus 1–2 missing business figures that would sharpen ranking only when ranking rested on centrality).

Never write the report link into `sax/report.md` or `sax/findings.json` (it lives in `sax/report-link.txt`): they may be committed or forwarded.

In chat, the closing message ([messages.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/messages.md), step 7) tells the same story as `report.md` and the report page: the same lead, the same label and the same counts. It adds no claim they don't hold.
