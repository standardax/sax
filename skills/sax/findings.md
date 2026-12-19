# Findings and the report

Read this file in step 6. The [sax skill](SKILL.md) writes `sax/findings.json` (data) and `sax/report.md` (human summary) at the end of a test. Hosted's results, or a local run folder, hold the evidence; these files say what it means and why it matters to this business. The format is version 1 and provisional: hosted's API defines what `post-findings` sends, and the skill maps these fields onto it.

## Checking findings against code, docs and pages

Check every finding before ranking it, then confirm it, drop it or mark it `unsure`:

- **Reproduction rules.** With consent, you may send the product keyless GET or HEAD requests using the client or user agent the evidence names, and you may repeat a keyless step the runs took (such as a sign-up form), never with a key and never messaging people outside the test. Without consent (hosted unavailable or consent declined), make only the public reads step 1 allows.
- **Code check.** Spend a few minutes in reachable code for each top finding, including every other path that takes the same input or enforces the same rule (a second endpoint, an import, a cache), so the fix names them all. Public code is a public page (ask once to allow its host if your sandbox blocks it): read it even after `"Read public code only"`, using the repo tree/search or a shallow read-only clone in your temporary folder.
- **Status (`confirmed` / `reported` / `unsure`).**
  - `confirmed` needs the code, your own reproduction, or docs/spec that state or contradict what the runs saw (say what you didn't reproduce). Status is about the **symptom** the runs saw: if you confirm the symptom but not its cause (closed code), mark `confirmed` and say the cause is likely, not seen. A docs section that is empty until a browser runs its script is empty for agents (`confirmed` from the fetched HTML; note a browser may show more).
  - `reported` is for closed code or silent docs (or when a sandbox blocked direct fetches) where hosted's runs are the evidence; it ranks like `confirmed`. Give the person a way to check it: a logged-out browser check for a non-engineer, or a keyless `curl` / test-key check for an engineer.
  - `unsure` is when you can't tell either way, or when your own requests failed to reproduce a hosted claim about a public page/host (put your results beside it). A search engine's summary isn't reading the page and never confirms a finding.
- **Hosted versus what you read.** When a page hosted calls missing answers 200 **and actually holds the expected docs content** (not a login wall, marketing redirect or soft 404), go by what you read and say so. When hosted's claim matches what you read, it's `confirmed`, not a mismatch. A code bug no run hit is an observation, ranked after run findings.
- **Hosted's own mismatches** (one short sentence each in `flags`; runs hosted calls void stay out of every denominator):
  - When a stage line disagrees with its cases, lead with each agent's own counts from the cases.
  - When a case's evidence describes another task in the test, keep it on the case hosted gave it with that case's counts, name which task the evidence is about, and flag the label; keep it `unsure` (unranked) unless you confirm its attribution against code or docs.
  - When evidence fits no task (names a tool or step no task used), mark it `unsure`.
  - One root cause across multiple cases is one finding, listing each case's counts rather than summing them as separate failures.
- **Agents' reasons.** A guessed host counts as evidence when an agent's quoted reason names it; **only with consent**, when a reason points at a login wall or missing developer site, you may check likely hosts (`developer.`, `docs.`) with GET or HEAD. When an agent says a page is missing that actually exists, the finding is that agents don't find it: count links to it from the pages agents start at (home, `/llms.txt`, product page). Also flag any API call the goal needs that isn't in the docs and had to be dug out of a spec.

## What counts as a finding

- **Run finding or observation.** Every finding points at test evidence (a hosted case, or a check/issue/request/transcript in a local run folder). Problems noticed while mapping are observations (`"score": {"type": "observation"}`, pointing at the page/file you read). Anything you can't point at is neither.
- **A probe Fact is context, not a finding, unless it blocks the goal.** Missing sitemap or JSON-LD is context; `robots.txt` blocking the only API spec is a finding.
- **Fault.** One of sax's [failure classes](../../docs/run/failures.md): `vendor`, `agent`, `infrastructure`, `guard`, `setup`, or `unsure`. Only `vendor` and `agent` are about the product; put `infrastructure`, `guard` and `setup` under "What wasn't tested", never among fixes.
- **Counts with denominators.** Always write `"0 of 2 runs"`, `"2 of 9 probe checks"`. Every count traces to a case or stage line; when hosted gives no denominator (a note), quote the note and invent none. Never write a grade, a score out of 100, or a word like "good".

## Ranking, and the top fix

Rank the findings and call the first one the top fix ([names.md](names.md)'s `top-fix`):

When runs found nothing worth fixing, lead with `"nothing to fix from these runs"` and name any untested stages in the same lines; mapping observations follow as `"also noticed"` (`"rank": null`, `"status": "confirmed"` when you read the page yourself) unless one blocks the goal. Say the same in chat: which stages the verdict covers and which weren't tested. Any stage the goal depends on that wasn't tested goes in the first lines of any report.

1. **Blockers first:** a probe blocker (`summary.readiness.blockers`), a task every agent failed in graded runs, or a check every run failed. Keyless runs never pass: rank them by how many reached the first API call, never as failed tasks. Run findings before observations; an observation leads only when no run found anything and it blocks the goal (labeled as reading, not a run). A `reported` top fix notes it comes from hosted's runs and wasn't reproduced here.
2. **Then by impact:** flow usage, error clusters and issues from the context sources the person allowed. If numbers are too thin (a few dozen views), say so and rank by centrality to the goal.
3. **Then by effort** among fixes for the same root cause: docs or error-message change before API/SDK change. When the root cause is API behavior, the API change is the fix and a docs edit is its stopgap named beside it. When the behavior is intended and documented somewhere agents didn't read, the fix is the docs agents read, with an API change named as the open decision.

Unsure findings aren't ranked (`"rank": null`): list them after fixes under "Unsure". Write at most 10 findings (fewer is fine; `[]` when nothing is worth fixing). A find-test-only report states it tells nothing about pick and use.

## findings.json

```json
{
  "version": 1,
  "rubric": "sax-findings-1",
  "written_by": {"kind": "agent", "agent": "claude-code", "model": "claude-opus-5-5"},
  "written_at": "2026-12-18T21:04:00Z",
  "product": "Acme Extract",
  "goal": "A developer gets a key and extracts a PDF's tables in under 10 minutes",
  "test": {"hosted_id": "<the test's ID>", "report_link": "<its link>", "runs": []},
  "sources": [
    {"kind": "public_site", "name": "https://acme.example", "used_for": "what agents read", "read": true},
    {"kind": "repo", "name": "acme/docs", "used_for": "check findings against the docs' source", "read": true},
    {"kind": "mcp", "name": "posthog", "used_for": "rank flows by use", "read": true}
  ],
  "findings": [
    {
      "id": "f1",
      "rank": 1,
      "title": "robots.txt disallows Claude-User and ChatGPT-User at /docs",
      "stage": "find",
      "score": {"type": "check", "check": "robots_purpose", "result": "fail"},
      "fault": "vendor",
      "status": "confirmed",
      "evidence": [
        {"hosted_case": "find/robots_purpose"},
        {"url": "https://acme.example/robots.txt"}
      ],
      "impact": {"text": "/docs/quickstart is the first page for 61% of new sign-ups", "source": "posthog"},
      "checked_against": [{"file": "public/robots.txt", "line": 3, "agrees": true}, {"url": "https://acme.example/docs/agents", "agrees": true}],
      "fix": {
        "what": "Allow the user-action agents (Claude-User, ChatGPT-User, Perplexity-User) on /docs",
        "where": "public/robots.txt (a file), or a setting: \"Cloudflare: bot fight mode\"",
        "effort": "minutes",
        "expected": "the probe's robots check passes; agents can fetch the docs"
      }
    },
    {
      "id": "f2",
      "rank": null,
      "title": "Hosted's find says the docs answer 429 to agents; 9 of 9 requests here got 200",
      "stage": "find",
      "score": {"type": "check", "check": "blocking_layer", "result": "not_settled"},
      "fault": "unsure",
      "status": "unsure",
      "evidence": [{"hosted_case": "find/blocking_layer"}, {"url": "https://docs.acme.example/"}],
      "flags": ["hosted's 429 didn't reproduce: 9 of 9 GETs with an agent user agent answered 200"]
    }
  ],
  "not_tested": ["pick: no pick study ran", "use: no agent ran"]
}
```

- `score` is typed, so numbers can't be blended:
  - `{"type": "check", "check": "<id>", "result": "pass|fail|not_settled|not_tested|info"}`: a probe or run check;
  - `{"type": "count", "passed": 0, "of": 2, "harness": "codex", "task": "<id>"}`: task attempts (`passed` is the case's own passed count, never a number lifted from evidence prose);
  - `{"type": "share", "picked": 3, "of": 10, "harness": "claude-code"}`: pick shares (`"harness": "all"` for a total);
  - one cause across several cases: add `"cases": {"<case>": "<k of n>", ...}` beside the score, with `"task": "all"` and per-agent counts in each case's value;
  - a check failing while some or all runs pass the task: score the check and note per-agent task counts in `cases`: `{"type": "check", "check": "<the check>", "result": "fail", "cases": {"use/<task>": "4 of 4 failed the check"}}`;
  - `{"type": "observation"}`: something you read while mapping, with no run behind it.
- `written_at` comes from `date -u +%Y-%m-%dT%H:%M:%SZ`.
- `flags` lists short sentences for hosted evidence mismatches; a flagged case keeps its own counts.
- `checked_against` entries take `"agrees": null` with a `note` when nothing could be checked (closed code or sandbox-blocked fetch).
- `test.runs` lists local run folders when sax ran locally. `written_by.kind` is `agent` or `person`.
- `sources` in local `sax/findings.json` lists every source named to the person with `read` true/false (by source name, never values). When calling `post-findings`, send **only** entries with `"read": true` (filter out any source the person declined).
- `impact` states why the finding matters from an allowed source (omit if none was read; never divide two counts unless the source says they're the same population).
- Aggregates only everywhere (never names, emails, personal data, raw records, keys, tokens or request headers).
- `evidence` points at a hosted case, local run pointer (`{"run": "sax/runs/find", "file": "report.json", "pointer": "/summary/issues/0"}`), URL or file.

## The report

`sax/report.md`, in this order, under 500 words when it can be:

1. **The top fix**, in one or two plain sentences: what to change, where, what it should change, and why it matters (`impact`). When the root cause is API behavior, the API change leads even if only docs are editable; the docs edit follows as its stopgap. Then counts and evidence.
2. **What agents did**, one line per stage (each agent's count before the total when they differ), quoting hosted's stage lines or `report.json`'s `summary.brief`, each with denominator and stage ([names.md](names.md)'s `report-words`). Untested stages read `"not tested"` with the reason.
3. **The other findings**, ranked, each with fault, counts, evidence and fix. (Then **Unsure**, if any.)
4. **What wasn't tested**: `limits`, not-tested/not-settled checks, and test failures (`infrastructure`, `guard`, `setup`). Without a key, note use stopped at the first API call.
5. **What more would show**: signing in (more tasks, a test key past the first call, history) and how to verify the top fix (`fix` for a use finding; `re-check` once live for find or pick).
6. **Sources**: what you read and what you were offered but didn't use.
7. **What would sharpen this**, only when ranking rested on centrality to the goal: one or two figures or sources (e.g. weekly sign-ups on the goal's flow) that would rank it better.

In chat, show a short version: the top fix, one line per stage, and where the full report is (hosted's link when there is one, else `sax/report.md`), in under 25 lines.
