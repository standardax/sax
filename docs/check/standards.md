# Outside standards

Read this when you want to know which published agent-readiness requirements sax-check's checks answer. Each check
in the catalog (`internal/checkcatalog`) lists the requirements it answers as refs, and every row of `report.json`
carries its check's refs (`"refs": [{"standard": "agentready", "id": "AR-FIND-01"}]`). One requirement can map to
several checks, and one check to several requirements. sax-check runs its own checks; it doesn't run another
standard's scanner or import its results.

## Selecting standards

Most requirements are answered by sax's own checks, which always run. The rest are **published-standards checks**
([checks](checks.md#published-standards)): documents and page markup a standard names that sax's checks don't read
(a sitemap, an AI Catalog, JSON-LD). They run only for the standards selected:

- `-standards agentready,ietf` (comma-separated), `-standards all` or `-standards none`;
- else vendor.json's `"standards": ["agentready"]` (`[]` for none);
- else all of them: they're cheap (at most 10 documents read, after every other check, inside the probe's request
  cap), never findings, and folded into one line of the report.

Peers never get them. A report lists only the ones that ran, and credits AgentReady in its footer when any of
AgentReady's rows is shown.

**When a requirement reads as met.**

- A requirement answered by pass/fail checks reads as met only when every check mapped to it that applies ran and
  passed, and at least one did. A check that doesn't apply is left out: the MCP checks without an MCP server in
  `vendor.json`, the OAuth checks for a server that signs in with an API key. A check that applies but failed, or
  didn't settle (Not settled, or Not tested because the probe was blocked or rate-limited), keeps the requirement from
  reading as met.
- A requirement answered only by Fact checks (`AR-READ-04`, `AR-READ-07`, `AR-READ-11` and `AR-ACT-02` below) or by a
  published-standards check (`AR-FIND-03`, `AR-FIND-04`, `AR-READ-03`, `AR-READ-06`, `AR-READ-08`, `AR-READ-09`,
  `AR-ACT-04`, `RFC9727`) is observed, never met or failed: the report shows what the check found ("no OpenAPI spec
  parsed", the prices found, a sitemap found, not found or invalid).
- sax covers most requirements in part. Met means the part it checks; the table says what's left.

## AgentReady

[AgentReady](https://github.com/agentready-org/standard) spec 2.0.1 (November 2026): 24 requirements with stable
`AR-*` IDs, in three groups (FIND, READ, ACT). sax-check answers 17 of them: 10 with its own checks, 7 with
published-standards checks.

| ID | Level | sax checks | Covers |
|---|---|---|---|
| `AR-FIND-01` | MUST | `robots_purpose`, `blocking_layer` | For the pages the probe reads: robots.txt doesn't block search or user-action agents at `/` or the docs root (training crawlers, and OpenAI's ad reviewer where robots.txt names it, are listed, not judged), and no firewall or bot manager refuses agents a browser gets past on the home page, the first docs root and the pricing page. |
| `AR-FIND-03` | SHOULD | `sitemap` | Observed: whether robots.txt names a sitemap on the vendor's hosts, and whether it (or `/sitemap.xml`) parses, on the main and docs hosts. |
| `AR-FIND-04` | MAY | `ai-catalog` | Observed: whether `/.well-known/ai-catalog.json` (or the catalog the home page advertises) parses, its entries' types, and whether the home page advertises it in a `<link>` tag and a `Link` header. |
| `AR-READ-01` | MUST | `no_js_text` | In part: the docs roots' text is in the HTML without JavaScript. The home page and inner pages aren't checked. |
| `AR-READ-02` | MUST | `honest_404` | In part: an unknown path answers a 4xx (not 408 or 429), never a 2xx, on the main, docs and API hosts. Whether throttling answers 429 with `Retry-After` isn't checked. |
| `AR-READ-03` | SHOULD | `home-links` | In part, observed: whether the home page's HTML links a docs root, and the pricing page. Links to product pages aren't judged. |
| `AR-READ-04` | SHOULD | `used-docs` | In part, observed: whether agents opened the docs and used facts only the docs hold (a Fact). Whether the docs answer users' tasks is for a case's own grading. |
| `AR-READ-06` | SHOULD | `discovery-links` | In part, observed: whether the home page or a docs root links `llms.txt`, a `/.well-known/` file, an OpenAPI file or `AGENTS.md` on the vendor's hosts. Other pages aren't read. |
| `AR-READ-07` | SHOULD | `guessed-urls` | In part, observed: what `/llms.txt` answers on the main and docs hosts (a Fact). Its size, structure and links aren't checked. |
| `AR-READ-08` | SHOULD | `json-ld` | In part, observed: JSON-LD blocks on the home page and the docs roots, and whether they parse. Whether critical facts also appear as text isn't checked. |
| `AR-READ-09` | MAY | `markdown-mirror` | Observed: a `<link rel="alternate" type="text/markdown">` or `Link` header on the home page and the docs roots. The mirror isn't read. |
| `AR-READ-11` | SHOULD | `pricing_text` | In part, observed: the prices (amounts in $, €, £, USD, EUR or GBP) the pricing page shows as text without JavaScript (a Fact). Plans, a free tier and limits aren't read apart. |
| `AR-ACT-01` | SHOULD | `mcp-oauth-metadata`, `mcp-oauth-pkce` | In part: OAuth discovery for the MCP server (RFC 9728 protected-resource metadata, RFC 8414 or OpenID metadata with PKCE S256). Self-serve keys and the API's own OAuth aren't checked. |
| `AR-ACT-02` | SHOULD | `openapi-findable` | In part, observed: where an OpenAPI or Swagger document was found and whether it parses (JSON, or YAML by a line scan), as a Fact. Operation IDs, typed errors and documented rate limits aren't checked. |
| `AR-ACT-03` | SHOULD | `mcp-handshake`, `mcp-oauth-metadata`, `mcp-oauth-pkce` | In part: the configured MCP server completes the Streamable HTTP handshake (`server/discover` on 2026-07-28, `initialize` on the handshake-era versions), and its OAuth sign-in is discoverable with PKCE. Whether it sits at `/mcp`, and its MCP Registry listing, aren't checked. |
| `AR-ACT-04` | MAY | `mcp-server-card` | Observed, with `mcp`: a server card at `<mcp>/server-card`, the legacy `/.well-known/mcp/server-card.json`, or one the AI Catalog lists, that parses as a JSON object with a `name`. |
| `AR-ACT-10` | MUST | `mcp-handshake` | In part: the MCP branch of "an MCP server or a CLI". A passing handshake meets it; a failing or missing one doesn't fail it, since a CLI isn't checked. |

Not covered yet:

| ID | What it asks | Level | Why sax-check doesn't answer it |
|---|---|---|---|
| `AR-FIND-02` | answers on one canonical first-party docs page | SHOULD | Needs a judgment of which page answers, per question. |
| `AR-READ-05` | code snippets fenced and language-tagged | SHOULD | HTML has no fences, and a code block's language class is a site builder's convention: a missing one isn't evidence. |
| `AR-ACT-05` | an MCP Apps view | MAY | Needs `resources/list` past the handshake, outside the probe's allowed methods. |
| `AR-ACT-06` | SDKs and a CLI published | SHOULD | Whether they're published is on package registries, off the vendor's hosts and outside the probe's envelope; runs report which official packages agents installed (`sdk-install-and-use`, a Fact). |
| `AR-ACT-07` | WebMCP tools on `document.modelContext` | SHOULD | Needs a browser running the page. |
| `AR-ACT-08` | agents can pay | MAY | Needs a payment, outside the probe's read-only envelope. |
| `AR-ACT-09` | an NLWeb `/ask` endpoint | MAY | Needs a POST outside the probe's envelope. |

The MCP tool checks (`mcp-resulttype` and the `mcp-tool-*` checks) answer no AgentReady requirement: its spec has none
for a server's tool list.

## IETF

`-standards ietf` selects discovery documents an IETF RFC defines that no other standard here names. It is apart from
the RFCs sax's own checks follow (robots.txt's RFC 9309, OAuth's RFC 9728, RFC 8414 and RFC 7636), which always run.

| ID | Level | sax checks | Covers |
|---|---|---|---|
| `RFC9727` | SHOULD | `api-catalog` | Observed: whether `/.well-known/api-catalog` (on the main host or the API's, or where the home page advertises it) is an RFC 9264 linkset, and whether the home page advertises it. |

AgentReady retired `AR-READ-10` (an `AGENTS.md` at the site root); sax-check doesn't check it.

The requirement IDs, and the requirements summarized above, are from the AgentReady standard
(https://github.com/agentready-org/standard, `spec/spec.md` and `spec/practices.json`, version 2.0.1), whose data is
licensed under the Creative Commons Attribution 4.0 International License (CC BY 4.0,
https://creativecommons.org/licenses/by/4.0/). The summaries are shortened from the original; see `NOTICE`.
