# Outside standards

Read this when you want to know which published agent-readiness requirements sax-check's checks answer. Each check
in the catalog (`internal/checkcatalog`) lists the requirements it answers as refs, and every row of `report.json`
carries its check's refs (`"refs": [{"standard": "agentready", "id": "AR-FIND-01"}]`). One requirement can map to
several checks, and one check to several requirements. sax-check runs its own checks; it doesn't run another
standard's scanner or import its results.

**When a requirement reads as met.**

- A requirement answered by pass/fail checks reads as met only when every check mapped to it that applies ran and
  passed, and at least one did. A check that doesn't apply is left out: the MCP checks without an MCP server in
  `vendor.json`, the OAuth checks for a server that signs in with an API key. A check that applies but failed, or
  didn't settle (Not settled, or Not tested because the probe was blocked or rate-limited), keeps the requirement from
  reading as met.
- A requirement answered only by Fact checks (`AR-READ-04`, `AR-READ-07`, `AR-READ-11` and `AR-ACT-02` below) is
  observed, never met or failed: the report shows what the check found ("no OpenAPI spec parsed", the prices found).
- sax covers most requirements in part. Met means the part it checks; the table says what's left.

## AgentReady

[AgentReady](https://github.com/agentready-org/standard) spec 2.0.1 (November 2026): 24 requirements with stable
`AR-*` IDs, in three groups (FIND, READ, ACT). sax-check answers 10 of them.

| ID | Level | sax checks | Covers |
|---|---|---|---|
| `AR-FIND-01` | MUST | `robots_purpose`, `blocking_layer` | For the pages the probe reads: robots.txt doesn't block search or user-action agents at `/` or the docs root (training crawlers are listed, not judged), and no firewall or bot manager refuses agents a browser gets past on the home page, the first docs root and the pricing page. |
| `AR-READ-01` | MUST | `no_js_text` | In part: the docs roots' text is in the HTML without JavaScript. The home page and inner pages aren't checked. |
| `AR-READ-02` | MUST | `honest_404` | In part: an unknown path answers a 4xx (not 408 or 429), never a 2xx, on the main, docs and API hosts. Whether throttling answers 429 with `Retry-After` isn't checked. |
| `AR-READ-04` | SHOULD | `used-docs` | In part, observed: whether agents opened the docs and used facts only the docs hold (a Fact). Whether the docs answer users' tasks is for a case's own grading. |
| `AR-READ-07` | SHOULD | `guessed-urls` | In part, observed: what `/llms.txt` answers on the main and docs hosts (a Fact). Its size, structure and links aren't checked. |
| `AR-READ-11` | SHOULD | `pricing_text` | In part, observed: the prices (amounts in $, €, £, USD, EUR or GBP) the pricing page shows as text without JavaScript (a Fact). Plans, a free tier and limits aren't read apart. |
| `AR-ACT-01` | SHOULD | `mcp-oauth-metadata`, `mcp-oauth-pkce` | In part: OAuth discovery for the MCP server (RFC 9728 protected-resource metadata, RFC 8414 or OpenID metadata with PKCE S256). Self-serve keys and the API's own OAuth aren't checked. |
| `AR-ACT-02` | SHOULD | `openapi-findable` | In part, observed: where an OpenAPI or Swagger document was found and whether it parses (JSON, or YAML by a line scan), as a Fact. Operation IDs, typed errors and documented rate limits aren't checked. |
| `AR-ACT-03` | SHOULD | `mcp-handshake`, `mcp-oauth-metadata`, `mcp-oauth-pkce` | In part: the configured MCP server completes the Streamable HTTP handshake (`server/discover` on 2026-07-28, `initialize` on the handshake-era versions), and its OAuth sign-in is discoverable with PKCE. Whether it sits at `/mcp`, and its MCP Registry listing, aren't checked. |
| `AR-ACT-10` | MUST | `mcp-handshake` | In part: the MCP branch of "an MCP server or a CLI". A passing handshake meets it; a failing or missing one doesn't fail it, since a CLI isn't checked. |

Not covered yet:

| ID | What it asks | Level | Why sax-check doesn't answer it |
|---|---|---|---|
| `AR-FIND-02` | answers on one canonical first-party docs page | SHOULD | Needs a judgment of which page answers, per question. |
| `AR-FIND-03` | a `sitemap.xml` referenced from robots.txt | SHOULD | Not probed yet. |
| `AR-FIND-04` | an AI Catalog at `/.well-known/ai-catalog.json` | MAY | Not probed yet. |
| `AR-READ-03` | the homepage as raw HTML with links to docs, product and pricing | SHOULD | The probe reads the home page for `blocking_layer` but doesn't judge its links. |
| `AR-READ-05` | code snippets fenced and language-tagged | SHOULD | Docs structure isn't checked ([checks](checks.md#not-in-v1-and-why)). |
| `AR-READ-06` | discovery files linked from pages agents visit | SHOULD | `openapi-findable` follows spec links in `llms.txt` and the docs roots, but nothing reports whether discovery files are linked. |
| `AR-READ-08` | JSON-LD on key pages | SHOULD | Page metadata isn't checked ([checks](checks.md#not-in-v1-and-why)). |
| `AR-READ-09` | a Markdown mirror advertised | MAY | Markdown negotiation isn't checked ([checks](checks.md#not-in-v1-and-why)). |
| `AR-ACT-04` | an MCP server card | MAY | Not probed yet. |
| `AR-ACT-05` | an MCP Apps view | MAY | Needs an MCP session past the handshake. |
| `AR-ACT-06` | SDKs and a CLI published | SHOULD | Runs report which official packages agents installed (`sdk-install-and-use`, a Fact), not whether they're published. |
| `AR-ACT-07` | WebMCP tools on `document.modelContext` | SHOULD | Needs a browser running the page. |
| `AR-ACT-08` | agents can pay | MAY | Needs a payment, outside the probe's read-only envelope. |
| `AR-ACT-09` | an NLWeb `/ask` endpoint | MAY | Needs a POST outside the probe's envelope. |

The MCP tool checks (`mcp-resulttype` and the `mcp-tool-*` checks) answer no AgentReady requirement: its spec has none
for a server's tool list.

AgentReady retired `AR-READ-10` (an `AGENTS.md` at the site root); sax-check doesn't check it.

The requirement IDs, and the requirements summarized above, are from the AgentReady standard
(https://github.com/agentready-org/standard, `spec/spec.md` and `spec/practices.json`, version 2.0.1), whose data is
licensed under the Creative Commons Attribution 4.0 International License (CC BY 4.0,
https://creativecommons.org/licenses/by/4.0/). The summaries are shortened from the original; see `NOTICE`.
