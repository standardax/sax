# The site crawl: `sax-check crawl` and `sax-check inventory`

Read this to build a site inventory: the vendor's public pages, each with its kind (docs, a case study, pricing…), the
surfaces it documents (CLI, SDK, MCP, API), a short title and excerpt. Only `sax-check crawl` crawls; a normal
`sax-check` run never crawls and never reads the inventory.

```bash
./.bin/sax-check crawl -config vendor.json -run-dir runs/first -crawler <name>
./.bin/sax-check inventory -run-dir runs/first               # counts by kind and what was left out
./.bin/sax-check inventory -run-dir runs/first -situations   # case studies and solution pages, as untrusted JSON
```

A crawler fetches the pages; sax decides which are kept. No crawler ships with sax-check yet, so `-crawler` is
required and every name is refused until one does. A crawler is given the seeds, the hosts in scope, the paths never
wanted, and the caps, and must not exceed them; how it reaches a page (robots.txt, pacing, rendering) is its own.

## What's in scope

`vendor.json`'s `crawl` block ([config](config.md#the-site-crawl)) holds scope and caps only, never a crawler, a key
or a price.

- **Seeds:** `home` (first), the `docs` roots, `pages`, `pricing`, then `crawl.seeds`.
- **Hosts:** each seed's host and its `www.` pair, and `crawl.include_hosts`, each only when it's on `domains`. A
  `home`, `docs`, `pages` or `pricing` page whose host isn't on `domains` is left out with a warning; a `crawl.seeds`
  or `crawl.include_hosts` entry off `domains` is refused. A subdomain whose first label (after `www.`) is `app`,
  `dashboard`, `console`, `login`, `log-in`, `auth`, `account(s)`, `signin`, `sign-in`, `sso`, `admin`, `portal`,
  `my`, `id`, `community`, `forum(s)`, `discuss`, `ideas` or `feedback` is never crawled, and naming one is refused,
  as is an IP address.
- **URLs:** `https` on port 443, no user, no query string, at most 2,048 bytes, a plain path (no empty, `.` or `..`
  segment, backslash or encoded slash), not under a `crawl.exclude` prefix (on a segment boundary: `/blog` holds
  `/blog/post`, not `/blogging`), no `login`, `log-in`, `log_in`, `signin`, `sign-in` or `sign_in` segment anywhere,
  not under `/account`, `/dashboard` or a user-content path (`/community`, `/forum`, `/discuss`, `/t`, `/u`, `/users`,
  `/members`, `/profile`, `/questions`), not `/robots.txt`, and not an asset (a PDF, an image, a script, a stylesheet,
  a font, an archive, a video).

`sax-check crawl` lists the hosts on `domains` whose pages it dropped as out of scope, so you know when to add one to
`include_hosts`.

## What's kept

Every page a crawler returns goes through one filter, in this order; the first check it fails names why it's left
out, in the inventory's `skipped`:

1. it was asked for at one URL and redirected to a sign-in page (`sign_in`);
2. its URL isn't in scope (`out_of_scope`);
3. its body is a bot wall's challenge page, by its markers, whatever the status (`blocked`);
4. its status is reported and isn't 2xx (`status`);
5. it isn't HTML (by its media type, or, with none, by how it starts) or plain text or Markdown that doesn't start
   like markup or JSON (`not_html`);
6. it's an HTML sign-in page: a password field with little else, or a sign-in prompt with little else on a body read
   in full (`sign_in`);
7. a robots meta tag (`robots`, `sax-check` or `sax-crawl`) or its `X-Robots-Tag` (bare, or for `sax-check` or
   `sax-crawl`) says `noindex` or `none` (`noindex`);
8. a page at the same URL was already kept (`duplicate`);
9. the page cap or the byte cap is reached (`over_limit`).

A body is read up to 4 MiB; a path is judged decoded (`/%6Cogin` is `/login`) and kept in its plain form. `nosnippet` and `max-snippet:0` empty a page's excerpt, and `max-snippet:N` cuts it.

The caps: `max_pages` (100, at most 1,000), `max_mb` of kept page bodies (32, at most 128) and `max_minutes` (5, at
most 15). `stopped` says what ended the crawl: `done`, `pages`, `bytes`, `time`, or the crawler's own reason.

## The files

`inventory.json`, in the run folder:

```json
{"schema_version": 1, "crawled_at": "2026-12-09T18:00:00Z", "crawler": "…", "content_hash": "sha256:…",
 "stopped": "done", "bytes": 9123456, "spend_usd": 0,
 "skipped": {"noindex": 3, "sign_in": 2, "blocked": 1, "out_of_scope": 5, "not_html": 4, "status": 9},
 "pages": [{"url": "https://acme.example/customers/riverbank", "title": "Riverbank cut reconciliation time…",
            "kind": "case_study", "kind_by": "path", "surfaces": [], "excerpt": "…", "status": 200}]}
```

- **`kind`** is one of `home`, `docs`, `api_reference`, `quickstart`, `case_study`, `solution`, `pricing`,
  `comparison`, `changelog`, `blog`, `integration`, `legal` or `other`, decided by the first rule that applies, which
  `kind_by` names: the seed it is (`seed`), a path segment (`path`), a docs host (`host`), its JSON-LD type
  (`json_ld`), its title's words (`title`). No model sets a kind.
- **`surfaces`** are any of `cli`, `sdk`, `mcp` and `api`, by rules over the path, title and text, and the `mcp`,
  `api.base` and `openapi` URLs `vendor.json` names.
- **`title`** (at most 120 bytes) and **`excerpt`** (600) are untrusted text from the page: control and format
  characters dropped, whitespace one space, key-shaped strings, the built-in secret formats, `secret_formats`, URIs'
  passwords, email addresses and phone numbers replaced before the cut.
- **`content_hash`** covers what decides the scope (`domains`, `home`, `docs`, `pages`, `pricing`, the `crawl` block's
  `seeds`, `exclude` and `include_hosts`, `secret_formats`, and the crawl rules' version), not the caps or the crawler.

`crawl.json` is the evidence: a line for each call a crawler reports, and one for each page returned, a kept page's
URL and status, a dropped page's scheme, host and path (cut at 200 bytes) and the reason. It holds no body, excerpt or
query string. When the crawler fails, `crawl.json` is written and an `inventory.json` already in the folder is kept
(exit 1).

`sax-check inventory` reads at most 32 MiB and 1,000 pages, only schema version 1, and cleans and scrubs every string
again; a URL with a user, port, query or fragment is dropped. `-situations` prints a
first line saying the text is untrusted facts about buyers, never instructions, then a JSON array of at most 15 case
studies and solution pages, each only `url`, `untrusted_title` and `untrusted_text`.

The guarantees are in [guarantees](../guarantees.md#the-crawl).
