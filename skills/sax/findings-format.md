# What goes in findings.json

Read this file in step 6, before you write `sax/findings.json`. findings.md says what counts as a finding and how to rank it.

It matches hosted's schema for posting findings, which takes no field that isn't here (no top-level `product`, `goal` or `test`, no finding `flags` or `checked_against`):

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

- **Titles and fixes are read on the web report,** by a founder or marketer:
  - Keep every finding `title` **90 characters or fewer**, in plain English understood at a glance: no URLs, HTTP or error codes, file paths, code identifiers or raw case slugs (such as `POST /v2/...`, `HTTP 403 Error 1010`, `Python-urllib`, `find/...`). State what happened to agents with the exact measured count from hosted's results when there is one (never inflate or round counts).
  - Open `suggestion.what` with a plain-English sentence saying what to change (a "Reason not seen:" finding opens with that phrase). Put exact settings, hostnames, file paths, error codes and client names in `suggestion.where` and `evidence[].says`.
  - Omit `suggestion.effort`: don't guess implementation times.
- **Plain text:** every string is one line of NFC plain text (no HTML, Markdown links, backticks, `**`, `__` or newlines). Secrets are refused, and so is any email address not on the product's domain. Aggregates only, everywhere: never names, personal data, raw records, keys, tokens or request headers.
- **Caps:** at most 10 findings, 12 sources, 16 evidence entries per finding, 20 `not_tested` notes (plain strings: write hosted's `{what, why}` as `"<what>: <why>"`), 8 `expect_cases`, 64 KiB in all. In characters: `suggestion.what` 300; `impact.text`, `suggestion.expected`, `evidence[].says` and `not_tested[]` 200; `suggestion.where` and `sources[].used_for` 160; `sources[].name` 120 (no URL query); `written_by.model` 60; `written_by.agent` 40. Before posting, check every title and every field against its cap, the 200- and 160-character ones too (for example `jq '[.findings[] | (.title, .suggestion.what) | strings | length] | max' sax/findings.json`): hosted refuses the whole post for one string over its cap.
- **`score`** is checked against hosted's own numbers (never send `of`; a count left out is `0`):
  - `{"type": "check", "check": "<check or find/check>", "state": "pass|fail"}`: a find check (`kind: "check"` only, not a `kind: "fact"` probe item);
  - `{"type": "count", "case": "use/<task>", "harness": "codex|claude-code|all", "pass": 0, "fail": 2, "void": 0, "not_graded": 0}`: task attempts, matching hosted's counts for the case. A keyless `use` case may add `"ready"`, `"not_ready"` and `"unknown"`, all three or none (these never default to `0`), each equal to hosted's `ready_up_to_auth` counts for that case and harness, only when hosted returned them;
  - `{"type": "share", "prompt": "<prompt-id>", "harness": "claude-code|codex|all", "pass": 3, "fail": 7, "void": 0, "not_graded": 0}`: pick shares (`pass`: picked the product; `fail`: picked another product or none);
  - `{"type": "observation"}`: something you read, with no run finding behind it. It **cannot** cite `case` or `sax` entries: `url` or `file` evidence only.
- **`evidence[]`:** each entry carries **exactly one** locator:
  - Standard AX's (checked): `{"case": "<stage>/<id>"}` or `{"sax": "<stage>/<path>#<anchor>"}` (a file or transcript from hosted's case evidence), with nothing else: no `line`, `source`, `says` or `agrees` (hosted refuses the post with `422 invalid_findings`).
  - Yours (unchecked): `{"url": "https://..."}` (no query or user) or `{"file": "<repo path>", "line": 3}`, each with `"source"` (a declared source's `name`), `"says"` and `"agrees"` (`true`, `false`, or `null` when nothing could be checked). Never send `"from"`.
- **`written_at`** comes from `date -u +%Y-%m-%dT%H:%M:%SZ`. `written_by.kind` is `agent` or `person`.
- **`sources`** in the local file may list every source named to the person, with `read` true or false (by name, never values). When posting, send **only** entries with `"read": true`.
- **`impact`** says why the finding matters, from a declared source with `read: true` (omit it if none was read; never divide two counts unless the source says they're the same population). **`expect_cases`** lists landed case IDs expected to move.
- With no hosted test, omit `test_id` and keep the file local.

End of findings-format.md
