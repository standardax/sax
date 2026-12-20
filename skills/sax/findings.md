# Findings and the report

Read this file in step 6. The [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) writes `sax/findings.json` (data) and `sax/report.md` (human summary) at the end of a test. Hosted's results, or a local run folder, hold the evidence; these files say what it means and why it matters to this business. `sax/findings.json` matches hosted's `Findings` schema (`PUT /v1/tests/{test_id}/findings`) directly, filtering out declined (`read: false`) sources when posting.

## Checking findings against code, docs and pages

Check every finding before ranking it, then confirm it, drop it or mark it `unsure`:

- **Reproduction rules.** With consent, you may send the product keyless GET or HEAD requests using the client or user agent the evidence names, and you may repeat a keyless step the runs took (such as a sign-up form), never with a key and never messaging people outside the test. Without consent (hosted unavailable or consent declined), make only the public reads step 1 allows.
- **Code check.** Spend a few minutes in reachable code for each top finding, including every other path that takes the same input or enforces the same rule (a second endpoint, an import, a cache), so the fix names them all. Public code is a public page: read it even after `"Read public code only"`, using the repo tree/search or a shallow read-only clone in your temporary folder.
- **Status (`confirmed` / `unsure`).** Only `confirmed` and `unsure` are valid in `findings.json` (`resolved` is set only by hosted and is refused with `resolved_by_hosted`):
  - `confirmed`: supported by the code, your own reproduction, docs/spec, or hosted's direct run evidence (for closed code or silent docs where hosted's runs are the evidence, still mark `confirmed`, cite any page or file you read that shows it, note in the report that it wasn't reproduced locally, and give the person a way to verify it — a logged-out browser check for a non-engineer, or a keyless `curl` / test-key check for an engineer). Status is about the **symptom** the runs saw: if you confirm the symptom but not its cause (closed code), mark `confirmed` and say the cause is likely, not seen. A docs section that is empty until a browser runs its script is empty for agents (`confirmed` from the fetched HTML; note a browser may show more). Add a `url` or `file` evidence entry with `"agrees": true` beside the `case` or `sax` entries whenever something you read supports the finding (a docs page missing the step counts). Hosted accepts a `confirmed` finding other than an observation without one, but answers the post with the warning "confirmed, but no evidence of the agent's agrees" (shown to you, not to people): expected when only hosted's runs show the symptom (closed code, a keyed call), so keep it `confirmed` then. Never set `agrees: true` on a page that doesn't support the finding.
  - `unsure`: when you can't tell either way, when hosted's evidence doesn't match the case, or when your own requests failed to reproduce a hosted claim about a public page/host (put your results beside it in `evidence`). A search engine's summary isn't reading the page and never confirms a finding.
- **Hosted versus what you read.** When a page hosted calls missing answers 200 **and actually holds the expected docs content** (not a login wall, marketing redirect or soft 404), go by what you read and say so. When hosted's claim matches what you read, it's `confirmed`, not a mismatch. A code bug no run hit is an observation, ranked after run findings.
- **Hosted's own mismatches** (note briefly in `report.md`, and in a `url` or `file` entry's `says` when you have one; runs hosted calls void stay out of every denominator):
  - When a stage line disagrees with its cases, lead with each agent's own counts from the cases.
  - When a case's evidence describes another task in the test, keep it on the case hosted gave it with that case's counts, name which task the evidence is about, and mark it `unsure` unless you confirm its attribution against code or docs.
  - When evidence fits no task (names a tool or step no task used), mark it `unsure`.
  - One root cause across multiple cases is one finding; cite each case in `evidence[]` rather than summing counts across cases.
- **Agents' reasons.** A guessed host counts as evidence when an agent's quoted reason names it; **only with consent**, when a reason points at a login wall or missing developer site, you may check likely hosts (`developer.`, `docs.`) with GET or HEAD. When an agent says a page is missing that actually exists, the finding is that agents don't find it: count links to it from the pages agents start at (home, `/llms.txt`, product page). Also flag any API call the goal needs that isn't in the docs and had to be dug out of a spec.

## What counts as a finding

- **Run finding or observation.** Every finding points at test evidence (a hosted `case` or `sax` artifact, or a check/issue/request/transcript in a local run folder). Problems noticed while mapping are observations (`"score": {"type": "observation"}`, pointing at the `url`/`file` you read). Anything you can't point at is neither.
- **A probe Fact is context, not a finding, unless it blocks the goal.** Missing sitemap or JSON-LD is context; `robots.txt` blocking the only API spec is a finding.
- **Fault.** One of sax's [failure classes](https://raw.githubusercontent.com/standardax/sax/main/docs/run/failures.md): `vendor`, `agent`, `infrastructure`, `guard`, `setup`, or `unsure`. Only `vendor` and `agent` are about the product; put `infrastructure`, `guard` and `setup` under "What wasn't tested" in `report.md`, never among fixes (and if included in `findings.json`, rank them last after product findings and observations).
- **Counts with denominators.** Always write `"0 of 2 runs"`, `"2 of 9 probe checks"` in `report.md`. Every count traces to a case or stage line; when hosted gives no denominator (a note), quote the note and invent none. Never write a grade, a score out of 100, or a word like "good".

## Ranking, and the top fix

Rank the findings `1..n` with no gaps and call rank `1` the top fix ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)'s `top-fix`):

When runs found nothing worth fixing, lead with `"nothing to fix from these runs"` and name any untested stages in the same lines; mapping observations follow as `"also noticed"` unless one blocks the goal. Say the same in chat: which stages the verdict covers and which weren't tested. Any stage the goal depends on that wasn't tested goes in the first lines of any report.

1. **Blockers first:** a probe blocker (`summary.readiness.blockers`), a task every agent failed in graded runs, or a check every run failed. In keyless `use` runs, quote hosted's `pass`/`fail`/`void`/`not_graded` counts verbatim and rank by customer harm (tasks that require a working key are `not_graded`, not failed tasks). **Rank order enforced by hosted:** product findings (`vendor`, `agent`, `unsure`) with a measured score (`check`, `count`, `share`) first, then product `observation` findings, then test failures (`infrastructure`, `guard`, `setup`). An observation leads only when no run found anything and it blocks the goal (labeled as reading, not a run).
2. **Then by impact:** flow usage, error clusters and issues from the context sources the person allowed. If numbers are too thin (a few dozen views), say so and rank by centrality to the goal.
3. **Then by effort** among fixes for the same root cause: docs or error-message change before API/SDK change. When the root cause is API behavior, the API change is the fix and a docs edit is its stopgap named beside it. When the behavior is intended and documented somewhere agents didn't read, the fix is the docs agents read, with an API change named as the open decision.

Within each rank tier (measured product findings first, then product observations, then test failures), place `unsure` findings after `confirmed` ones (`rank` still sequential integers `1..n` in `findings.json`, listed under "Unsure" in `report.md`). Write at most 10 findings (fewer is fine; `[]` when nothing is worth fixing). A find-test-only report states it tells nothing about pick and use.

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
      "title": "robots.txt disallows Claude-User and ChatGPT-User at /docs",
      "stage": "find",
      "score": {"type": "check", "check": "find/robots_purpose", "state": "fail"},
      "fault": "vendor",
      "status": "confirmed",
      "evidence": [
        {"case": "find/robots_purpose"},
        {"sax": "find/probe.json#1"},
        {"file": "public/robots.txt", "line": 3, "source": "acme/docs", "says": "Disallow: /docs under User-agent: Claude-User", "agrees": true},
        {"url": "https://acme.example/robots.txt", "source": "https://acme.example", "says": "Live robots.txt matches repo", "agrees": true}
      ],
      "impact": {"text": "/docs/quickstart is the first page for 61% of new sign-ups", "source": "posthog"},
      "suggestion": {
        "what": "Allow Claude-User, ChatGPT-User, and Perplexity-User on /docs",
        "where": "public/robots.txt",
        "effort": "minutes",
        "expected": "the robots check passes and agents can fetch the docs",
        "expect_cases": ["find/robots_purpose"]
      }
    },
    {
      "id": "f2",
      "rank": 2,
      "title": "Codex picked Acme in 1 of 5 answers for invoicing API recommendations",
      "stage": "pick",
      "score": {"type": "share", "prompt": "invoice-api", "harness": "codex", "pass": 1, "fail": 4, "void": 0, "not_graded": 0},
      "fault": "vendor",
      "status": "confirmed",
      "evidence": [
        {"case": "pick/invoice-api"},
        {"url": "https://acme.example/llms.txt", "source": "https://acme.example", "says": "No comparison against alternatives", "agrees": true}
      ],
      "suggestion": {
        "what": "Add a concise capability and pricing comparison to /llms.txt",
        "where": "https://acme.example/llms.txt",
        "effort": "hours",
        "expected": "agents cite Acme accurately on invoicing API prompts",
        "expect_cases": ["pick/invoice-api"]
      }
    }
  ],
  "not_tested": ["use: keyless test stopped at the first signed-in API call"]
}
```

- **Plain text & limits:** every string is one line of NFC plain text (no HTML, no Markdown links, backticks, `**`, `__`, or newlines). Limits: at most 10 findings, 12 sources, 16 evidence entries per finding, 20 `not_tested` notes (plain strings; convert `{what, why}` objects from `GET /v1/tests/{id}` into `"<what>: <why>"`), 8 `expect_cases`, 64 KiB total; per-field character caps: `title` and `suggestion.what` <= 300, `impact.text`, `suggestion.expected`, `evidence[].says`, and `not_tested[]` <= 200, `suggestion.where` and `sources[].used_for` <= 160, `sources[].name` <= 120 (no URL query), `written_by.model` <= 60, `written_by.agent` <= 40. Before posting, check every field against its cap, the 200- and 160-character ones too (for example `jq '[.findings[] | (.title, .suggestion.what) | strings | length] | max' sax/findings.json` for the 300-character ones): hosted refuses the whole post for one string over its cap. Secrets are refused, and so is any email address not on the product's domain.
- `score` is typed and checked against hosted's own numbers (never send `of`; omitted counts default to `0`):
  - `{"type": "check", "check": "<check or find/check>", "state": "pass|fail"}`: a find check (`kind: "check"` only — not `kind: "fact"` probe items);
  - `{"type": "count", "case": "use/<task>", "harness": "codex|claude-code|all", "pass": 0, "fail": 2, "void": 0, "not_graded": 0}`: task attempts (`pass`/`fail`/`void`/`not_graded` must match hosted's case counts);
  - `{"type": "share", "prompt": "<prompt-id>", "harness": "claude-code|codex|all", "pass": 3, "fail": 7, "void": 0, "not_graded": 0}`: pick shares (`pass`: picked product; `fail`: picked another product or abstained/`none`);
  - `{"type": "observation"}`: something you read while mapping, with no run behind it (**cannot** cite `case` or `sax` entries in `evidence[]` — use `url`/`file` evidence only, and rank after measured product findings).
- `evidence[]` entries (`EvidenceEntry`): each carries **exactly one** locator:
  - Standard AX's (checked): `{"case": "<stage>/<id>"}` or `{"sax": "<stage>/<path>#<anchor>"}` (a file or transcript from hosted's case evidence), with nothing else: no `line`, `source`, `says` or `agrees` (hosted refuses the post with `422 invalid_findings`); put your own checks of product pages or code in separate `url` or `file` entries;
  - Agent's (unchecked; replaces `checked_against`): `{"url": "https://..."}` (no query/user) or `{"file": "<repo path>", "line": 3}`, each paired with `"source"` (a declared source `name`), `"says"`, and `"agrees"` (`true`, `false`, or `null` when nothing could be checked). Never send `"from"` (hosted sets it on read).
- `written_at` comes from `date -u +%Y-%m-%dT%H:%M:%SZ`. `written_by.kind` is `agent` or `person`.
- `sources` in local `sax/findings.json` may list every source named to the person with `read` true/false (by source name, never values). When calling `post-findings`, send **only** entries with `"read": true` (filter out any declined source).
- `impact` states why the finding matters from a declared source with `read: true` (omit if none was read; never divide two counts unless the source says they're the same population).
- `suggestion.effort` is one of `minutes`, `hours`, `days`, `weeks`. `expect_cases` lists landed case IDs expected to move.
- Aggregates only everywhere (never names, personal emails, personal data, raw records, keys, tokens or request headers). For local-only runs with no `test_id`, omit `test_id` and keep `sax/findings.json` local.

## The report

`sax/report.md`, in this order, under 500 words when it can be:

1. **The top fix**, in one or two plain sentences: what to change, where, what it should change, and why it matters (`impact`). When the root cause is API behavior, the API change leads even if only docs are editable; the docs edit follows as its stopgap. Then counts and evidence.
2. **What agents did**, one line per stage (each agent's count before the total when they differ), quoting hosted's stage lines or `report.json`'s `summary.brief`, each with denominator and stage ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)'s `report-words`). Untested stages read `"not tested"` with the reason.
3. **The other findings**, ranked, each with fault, counts, evidence and suggestion. (Then **Unsure**, if any.)
4. **What wasn't tested**: `limits`, not-tested/not-settled checks, and test failures (`infrastructure`, `guard`, `setup`). If `use` ran keyless (not when `tasks: []` / `not_run`), note which tasks stopped for a working key; with a narrowly scoped test key, which tasks stopped at the key's scope. Those are `setup` limits: if you cite them in `findings.json`, keep hosted's counts as they are, with `"fault": "setup"`.
5. **What more would show**: a new test with a test key past the first call (`sax key upload`, no account needed), more tasks, and history once signed in and how to verify the top fix (`fix` for a use finding; `re-check` once live for find or pick).
6. **Sources**: what you read and what you were offered but didn't use.
7. **What would sharpen this**, only when ranking rested on centrality to the goal: one or two figures or sources (e.g. weekly sign-ups on the goal's flow) that would rank it better.

Never write the report link into `sax/report.md` or `sax/findings.json` (it lives in `sax/report-link.txt`): they may be committed or forwarded.

In chat, show a short version: the top fix, one line per stage, and where the full report is (hosted's link when there is one, else `sax/report.md`), in under 25 lines, then ask step 7's question in the same turn.
