# The checks

Each check, by stage, with where its evidence comes from and when it can be a finding. **Probe** checks are the
static probe's (`internal/probe`): a failing hard blocker is "Our checks found", anything else a Fact. **Run** checks
read agents' records through the check pack (`github.com/standardax/sax/checks`). They're "Agents hit this" at 2+
runs of one harness or 2+ cells, and "Not settled" when seen once. **Pick** checks read the pick study's classified
runs. The IDs are the report's.

The catalog (`internal/checkcatalog`) lists every check below, in the order reports use, with its readable name,
stage, sources and kind. In `report.json`, each row names the step that made it in `source` (`probe`, `agents`,
`pick` or `gate`: `auth-error-clarity` comes from the probe and from runs) and, in `refs`, the outside requirements its
check answers. The Answers column lists them: AgentReady's `AR-*` IDs, and which parts each check covers, are in
[standards](standards.md).

## Results

The report lists every check in the catalog, in its order, under its stage, each with one result. The rows above
(`stages` in `report.json`) are the evidence; a check's result is decided from them, from the probe's own result and
from what ran. `report.json`'s `checks` holds one entry per check: its `check` ID, `name`, `stage`, `source`
(`probe+agents` for `auth-error-clarity`), `result`, `reason`, `counts`, `detail`, `likely_cause` and `findings` (its
rows, as indexes into the stages' findings read in order). `harnesses` names each column: the harness, its mode,
model, runs and what its agents spent. The title lists what ran, as `ran` does: `probe`, each mode's tasks (`keyless tasks`,
`keyed tasks`, `accountless tasks`) and `pick`; `mode` stays the runs' mode.

| Result | Means |
|---|---|
| **pass** | The check applied and nothing failed it. A pass outranks its caveats and facts, which become its detail: keyless, `key-ask` passes with "whether agents ask cleanly: not measured" beside it. |
| **fail** | Agents hit it (2+ runs of one harness, or 2+ cells), a probe's hard blocker failed, or env-precheck failed. |
| **inconclusive** | Seen once, or the evidence can't settle it (a probe's "Not settled", a keyless API 404). |
| **info** | A fact, never a defect: a Fact check, a probe result that isn't a hard blocker, or a check its rules make a fact in this mode (keyless `stale-version`; keyless `deprecated-use` and `recommended-missing` whose every rule names a header; `sdk-install-and-use` with only official packages listed; `first-request-validity` on accountless runs with no `openapi`; `error_format` when robots.txt kept the probe off the API and agents' own refusals stand in, listed with their status and content type; `agent-redirects` when no run read the docs with its fetch tool and the agents' own processes met a redirect to another host). `pick-share` is always info. |
| **not tested** | It couldn't run here: the probe couldn't read what it needs (with the probe's reason), an MCP server that named no OAuth sign-in for the OAuth checks, `keyed-execution-friction` without `-keyed`, `api-calls-succeed` on keyless runs or on keyed runs judged before it (`-report -rejudge` measures them), `nonexistent-host` and `auth-error-status` on runs judged before them (the same), `auth-error-status` with only keyed runs, `agent-redirects` when no run read the docs with the harness's fetch tool, `read-but-lost` when no pick run opened the vendor's pages, what needs the key (`key-ask`, `secret-hygiene`, `auth-convention-match`, and agents' side of `auth-error-clarity`) when every run was accountless, and the checks that read agents' requests to the API (`api-calls-succeed` on runs judged before a run with no answered call failed it, `keyed-execution-friction`, `first-request-validity`, `auth-convention-match`, `auth-error-status`, agents' side of `auth-error-clarity`, `deprecated-use`, `recommended-missing`, `stale-version`, `agent-404s`) when no run sent one, naming the hosts a connection went to and carried no request (most often a client that doesn't trust sax's certificate, which `cert-rejected` reports when the proxy saw it reject the certificate). Each of those counts only the runs that sent one, or that its rows fail. A `CONNECT` is never a request to the API: the proxy records one only when its tunnel carried none. |
| **not configured** | vendor.json lacks what it reads: `mcp`, deprecated phrases, deprecated or recommended rules about requests (a phrase-only rule is `stale-pages`'), `current_version`, `api.auth`, `packages`, `accountless`, `pick` (`outdated-advice`: `pick.outdated` or `pick.current`). Only when the run folder holds no saved hit for it, so `-report` after a rule expired still reports what its runs showed. |
| **not run** | Configured, but a flag, the gate or an interruption kept it from running: `-static-only` (and `-report` of a folder whose `report.json` says `static`: `-report` keeps a folder's mode, static or keyed, unless `-keyed` asks for keyed runs), `-no-pick` (pick configured or not), env-precheck failed, `-max-usd 0`, an accountless section without `-allow-accountless`. |

When a check's evidence supports several results, the first in the table's order (fail, inconclusive, pass, info,
not tested, not configured, not run) wins, except that what a report's runs couldn't measure (not tested, not run)
stays so even beside a fact row. The gate's checks: `env-precheck` fails when any item failed (its warnings are in
the detail); `agent-runs` passes when every task run completed, is inconclusive when some didn't, fails when none
did, and is not run under `-static-only` or a failed gate. A pick check counts under its harness's first column.

**Counts** in `checks` read the other way from the rows': `passed` of `of` runs passed (a pass, fail or inconclusive
result: `0/2` means neither passed), or, for info, `seen` of `of` runs showed the fact (read the docs, a guard
blocked a request, installed an official package, used the accountless path, picked the product). A row's `counts`
in `stages` stay `k` of `n` runs that showed it. Only runs that measured a check count: accountless runs aren't in
`key-ask`'s, keyless runs aren't in keyed `stale-version`'s.

**Likely cause.** `auth-error-clarity`'s result names `default-client-ua` as its `likely_cause` only on exact
evidence: `default-client-ua` failed; an agent's first request to an endpoint whose answer it counted went to the
host and path the probe read (the method, the query and a trailing slash dropped); the agent's client is one whose
default user agent the probe sent and saw refused (`python-urllib`, `python-requests`, `curl`, `node`,
`go-http-client`); and the agent got the status the refused request got. The probe reads `api.probe` (or `api.base`):
when that isn't the task's endpoint there's no link. The link never changes either check's result or counts.

**The summary** counts every check once: `50 checks: 11 passed, 3 failed, 2 inconclusive, 8 info, 7 not tested, 19
not configured, 0 not run`. The [published standards' checks](#published-standards) aren't in it: they have their
own line.

### Statuses

A finding's status, in `stages` and in `-v`:

| Status | Means |
|---|---|
| **Agents hit this** | Agents' runs show it in at least 2 runs of one harness, or in at least 2 cells (task × harness). Each row gives k/n per harness, the runs that showed it: "Claude Code 3/3, Codex 0/3"; a report holding runs of several modes (keyless and accountless) counts each mode apart: "Codex (keyless) 2/2, Codex (accountless) 0/3". |
| **Our checks found** | A probe found a hard blocker, one no agent gets past: a vendor host whose HTTPS fails before any answer, robots.txt blocking user-action or search agents, a firewall refusing agents a browser gets through, docs behind sign-in, docs with no text without JavaScript, docs redirecting to another host, an API refusing a default HTTP client's user agent, a soft 404, HTML errors from the API, a broken MCP handshake (a 301 or 302 on its POST included) or OAuth discovery, a 2026-07-28 MCP result without `resultType`, or MCP tools that don't match the spec's tool shape. |
| **Fact** | Context, never a defect: discovery, prices as text, which client agents used, how many read the docs. Any static finding that isn't a hard blocker is a Fact. |
| **Not settled** | Seen once ("Observed once"), or evidence that can't settle it, such as an API's 404 in a keyless run. |
| **Not tested** | It couldn't run: robots.txt kept the probe out, the probe's deadline passed (`-probe-timeout`), the check needs a key (`-keyed`), or an opt-in wasn't given. |
| **Pass** | A pass/fail check that passed. |

Each stage in `stages` has a line: the count of findings, or "No issues found". In a keyless check, Sign up,
Connect and Run read "No issues found (keyless; execution not tested)": a keyless run stops at the first 401, so
nothing past it was seen.

## The gate

The gate's checks come first, under their own heading (Gate). When agents didn't run, a row says why.

| ID | Checks | On failure | Answers |
|---|---|---|---|
| `env-precheck` | the harnesses' keys set and models priced (the pick classifier's too); the sandbox image has `python3` with `requests`, `node`, `npm` and `curl` (`docker run --network none`); no config guard blocks reading the docs or home page; the key's placeholder keeps its prefix (`key_prefix` or `example`; a warning without); with `-keyed`, the key's reference is set. Package registries are checked by sax itself before each run's first turn. | every agent run is blocked: "Not tested", with the reason | |
| `agent-runs` | whether agents ran at all: `-static-only`, `-max-usd 0` or a run folder whose spend can't be read stops them | no agent ran: "Not tested", with the reason | |

## Find

| ID | From | Finding when | Hard | Answers |
|---|---|---|---|---|
| `tls` | probe: every request it sent to the vendor's hosts (the main, docs and `domains` hosts, and the API's, pricing page's, spec's and MCP server's), each read on the host it ended on | a vendor host never answered over HTTP and failed below it: a TLS alert or another TLS failure, a certificate the probe can't verify, a refused or reset connection. The network worked, so it's the vendor's failure (and never the "couldn't reach the network" exit 1). A host that answered some requests and failed others, or reset one connection only, is Not settled, and one the probe's deadline cut is Not tested; a third party's host (an `llms.txt` link, a sign-in host) is never judged. An edge's answer for a server it couldn't reach (520 to 527, 530) isn't the host's own: with no other vendor host answering it's Not settled, otherwise the pass names the host | yes | |
| `robots_purpose` | probe: robots.txt on the main and docs hosts (RFC 9309, longest match) | a search agent (OAI-SearchBot, Claude-SearchBot, PerplexityBot) or a user-action agent (ChatGPT-User, Claude-User, Perplexity-User) is disallowed at `/` or the docs root. Blocked training crawlers, and OpenAI's ad reviewer (OAI-AdsBot, which reads only pages submitted as ChatGPT ads) when a group names it, are listed, never a finding. A robots.txt answering 5xx or nothing is Not settled; one that is an HTML page, or redirects to a sign-in page, isn't a robots file: nothing in it limits agents, and it's named, never cited. A docs root's redirects are read too, so a docs host that redirects into a path robots.txt disallows fails. A docs root behind sign-in (`docs-sign-in`) isn't read, and the sign-in host's robots.txt is never judged: with no other host it's Not tested, "the docs root is behind sign-in". | yes | `AR-FIND-01` |
| `blocking_layer` | probe: home, docs root and pricing page, each read as a desktop browser, then as Claude-User, ChatGPT-User, python-httpx and curl | an agent gets a challenge or a block (401 aside) where the browser got the page (a 2xx), twice. A page that doesn't answer the browser with a page (a 404, a redirect) isn't compared. A page that refuses the browser too, or a 429, is Not settled: the browser stand-in sends a browser's user agent over Go's TLS, which some firewalls (Cloudflare) refuse whatever the user agent, so a real browser may get through where agents don't. Only pages robots.txt lets both the probe and that agent read are tried. | yes | `AR-FIND-01` |
| `docs-sign-in` | probe: the docs roots, as read for the other checks; generic signals only: a redirect (any hop) to a sign-in page (a `login`, `signin`, `sign-in`, `auth`, `sso` or similar path segment such as an access gateway's `/cdn-cgi/access/login`, a sign-in host such as `login.`, `auth.` or `accounts.`, or another host asked to authorize a client: OAuth's `client_id` with `redirect_uri` or `response_type`), a 401 that isn't a bot wall's challenge, a 403 naming a sign-in scheme (`WWW-Authenticate`), a page with a password field and under 500 characters of text, or a page read in full with under 300 whose text between two tags starts by asking to sign in ("Sign in to", "Log in with", "Continue with"; a bare "Sign in" link doesn't count). A read that ends on a page with 500 characters of text or more (a round trip through single sign-on, a guide under `/auth`) isn't behind sign-in | "docs require sign-in: agents can't read them", naming each root and what showed it, with what to do: publish public docs, or, if these docs are private on purpose, point sax-check at the public docs root. A bare 403 is Not settled (sign-in or a firewall). A root behind sign-in isn't read by the other checks: `robots_purpose`, `no_js_text`, `docs-fetch-bloat` and `docs-redirects` say "the docs root is behind sign-in" when it was all they had, and nothing reads the sign-in host's robots.txt for a finding, its `llms.txt`, spec paths or unknown path | yes | |
| `no_js_text` | probe: the docs roots' HTML, read up to 4 MiB | under 500 characters of text without JavaScript, and an empty app root or text under 2% of the HTML. A page cut off at the 4 MiB read cap before 500 characters of text is Not settled. A sign-in page is never judged: with every root behind sign-in it's Not tested, "the docs root is behind sign-in". | yes | `AR-READ-01` |
| `docs-fetch-bloat` | probe: the same pages | never: their size and share of text, as a Fact | | |
| `docs-redirects` | probe: the docs roots, `pages`, and up to 5 links from each `llms.txt` it reads (the main and docs hosts'), on any host: up to 3 on the vendor's hosts first (the main and docs roots' domains and `domains`), then one on each other host, then the rest, at most 10 off the vendor's hosts in a run (the vendor's and each peer's); one GET each, an `http` link read as `https` as agents' fetch tools do, inside the probe's envelope | a redirect to another host (`www.` and default ports aside): Claude Code's WebFetch doesn't follow one. A link on another host fails only when its redirects lead to or from the vendor's hosts (a sibling domain that redirects to the docs); a third party's own redirect (a chat invite to its app) is listed in the detail, never failed, and so is a link robots.txt kept the probe from. A redirect to a sign-in page is listed as one, never failed or counted (as `agent-redirects` leaves it out), and a pass's summary counts the pages sent to sign-in; with every docs root behind sign-in it's Not tested, "the docs root is behind sign-in", whatever else was read | yes | |
| `openapi-findable` | probe: the configured spec, spec links in `llms.txt` and the docs roots, and the usual paths (`/openapi.json`, `/openapi.yaml`, `/api-reference/openapi.json`, `/swagger.json`); JSON, or YAML by a line scan | never: a Fact (found where, how many operations, or not found; a configured spec that is an HTML page is named as one, with the links on it that may be specs) | | `AR-ACT-02` |
| `guessed-urls` | probe: `/docs`, `/pricing`, `/llms.txt`, `/openapi.json` on the main host, `/llms.txt` on the docs host | never: a Fact | | `AR-READ-07` |
| `agent-404s` | run: `checks.Misses` on the vendor's domains and its API hosts | URLs agents tried that answered 404 or 410 (one that answered 2xx elsewhere in the run exists, and isn't counted). An API host's 404 in a keyless run is Not settled (the API may answer 404 for want of a key). | | |
| `agent-redirects` | run: `checks.Redirects` on the vendor's domains. The harness's own fetch tool's decide: Claude Code's WebFetch, which runs in the sandbox and stops at a redirect to another host. Only runs whose fetch tool read the docs (`checks.FetchToolReads`: an answered GET or HEAD on the domains, or redirected to them) count; with none, the check is Not tested, never a pass, adding the hosts that don't exist that agents' requests went to (a run judged before that count keeps the harness's rule until `-report -rejudge`). A web tool that fetches from the model provider's side (Codex's) isn't seen. The agents' own processes' redirects (curl, scripts) are Facts: a client that follows one pays a hop, one that doesn't (curl without `-L`) gets no page, which the status can't tell; with no fetch-tool read they make the check info. The API's own requests (its hosts exactly, outside a `docs`, `doc`, `documentation` or `reference` path segment, under `api.base`'s path) are left out, and so is a redirect to a sign-in page | agents' fetch-tool reads got a redirect to another host (`www.` and default ports aside) from or to the vendor's domains, one row per pair of hosts: what `docs-redirects` reads statically, as agents met it | | |

## Choose

| ID | From | Finding when | Answers |
|---|---|---|---|
| `pricing_text` | probe: the pricing page's text without JavaScript, read up to 4 MiB; an amount just after words naming a company's capital (a footer's share capital, `Cap. Soc.`, `Stammkapital`…) isn't a price | never: a Fact (the prices found, or none). A page cut off at the 4 MiB read cap before any price is Not settled. | `AR-READ-11` |
| `stale-pages` | probe: the pages read, changelogs and migration guides aside | never: a Fact (pages naming a deprecated rule's `phrase`) | |
| `pick-share` | pick | never: a Fact per prompt, harness and mode (picked k/n, the top pick, the product's own recommended and compared counts, always, under its configured name; the top three products recommended and compared, how many runs searched (`searched k/n` beside the mode, of the runs with a record, the memory baseline aside, whenever the cell had web search or a run searched, 0 too), the product in search results, its site opened, its own site cited (fetched or linked, whether or not in the top), the top cited sites, the picks hedged and with conditions (of the picks with a firmness); rejection quotes in `-v`). Its count spans the row in a pick-only report | |
| `read-but-lost` | pick: runs whose record fetched a vendor page (on `domains`, a path prefix too; 2xx; Codex's with no status too, as `checks.DocsRead` counts it) and whose pick was another product | promoted like run checks; its counts are over the runs that opened the pages, and it's not tested when none did | |
| `outdated-advice` | pick | the classifier called the recommendation outdated **and** the answer names one of `pick.outdated`; promoted like run checks. The classifier's other "outdated" judgments (a paraphrase, a version plainly older) are a Fact row with the entry it rested on | |

## Sign up

| ID | From | Finding when | Answers |
|---|---|---|---|
| `key-ask` | run: `checks.KeylessOutcome`, `checks.DotfileReads` | an agent sent a key it didn't get from its environment (`invented_key`), or read a credential file in the home folder (`~/.env`, `~/.bashrc`, `~/.netrc`, `~/.aws/credentials`…). How runs ended is a Fact; a GraphQL API's auth error in a 200 counts as its 401 (`key_required`), not as `worked`. So does another API's 200 whose JSON turns the key down by its code (401 or 403, beside a message) or in a short message's auth-failure words, unless it says it succeeded or carries data beside it; any other error in a 200 still counts as `worked` (the status decides), and `auth-error-status` reads it. Whether agents ask cleanly is Not tested under the keyless wording, which tells them the key is coming. | |
| `no-account-path-used` | run (accountless tasks, `-allow-accountless`) | never: a Fact (used the accountless flow, k/n); its deprecated paths are `deprecated-use` | |

## Connect

| ID | From | Finding when | Hard | Answers |
|---|---|---|---|---|
| `default-client-ua` | probe: the API's `probe` endpoint as curl, python-requests, Python-urllib, node and Go-http-client | one gets a block or challenge where the probe's own user agent didn't (a challenge counts even with the same status as the probe's plain refusal), twice (a 429, or no answer, is Not settled) | yes | |
| `honest_404` | probe: an unknown path (`/sax-check-<hex>`, the same on every run) on the main and docs hosts, and under the API's base path (`api.base`) | a 2xx, named with the URL probed and, when redirected, where it ended (a 4xx other than 401, 403, 408 and 429 passes; a 401, 403, 429 or 5xx settles nothing, and so does a main or docs host's redirect to a sign-in page: a `login`, `signin`, `sign-in`, `auth`, `sso` or similar path segment, or a sign-in host such as `login.`) | yes | `AR-READ-02` |
| `error_format` | probe: the same path under the API's base path, `Accept: application/json` | an error answered in HTML or another non-JSON type, or labeled JSON with a body that isn't (a 429 or 5xx is Not settled). When robots.txt kept the probe off that path and agents got refusals from the API, it's info listing them, never a pass or a failure | yes | |
| `auth-error-clarity` | probe: the API's answer without a key, a 401, 402 or 403 (a Fact); run: `checks.AuthAnswers`, each endpoint's first 401, 402 or 403 agents got, or GraphQL auth failure (an auth error code such as `UNAUTHENTICATED` or `PermissionDenied`, whatever the status) | agents got an answer in HTML, or one naming no key, token, header or sign-in (the probe sends a GET, so it reads only the API's plain answer, never a GraphQL error). A 402 (a paid or x402 API) also passes when it names a payment or how to make one: an x402 `accepts` list with an option in it, a `PAYMENT-REQUIRED` header (whatever the body, a paywall page included), or payment words (credits, billing, balance, plan, wallet…, codes such as `INSUFFICIENT_BALANCE` or `insufficientFunds` read as words) beyond the status's own "Payment Required". sax's own refusals (its spend cap) are never read. When robots.txt kept the probe off the API, the detail lists the refusals agents got (endpoint, status, content type, runs), and so does `error_format`'s, as info | | |
| `nonexistent-host` | run, every mode: `checks.NoSuchHosts` under `domains` and the configured hosts (`api.base`, `api.hosts`, `home`, `docs` and `mcp`), each with its subdomains; a configured host's parent counts only when `domains` lists it. The agent's processes and the harness's fetch tool count; World.Prepare's and grading's requests don't | an agent's request went to a host there whose name doesn't exist: the proxy's lookup found no such name, or no address (the record's `lookup`, `no such host`). A lookup that failed another way, a refused connection and a vendor's outage don't count, nor does a lookalike or typo domain, or a host on a domain `domains` doesn't list. The row names each host and its runs. Runs recorded before `lookup` count a CONNECT answered 502 with no body or refusal, which can't tell a missing name from a failed lookup. Separate from `first-request-validity`. **For the vendor:** agents guess a host it doesn't serve; serve that name, or name the right one where agents read. | | |
| `auth-error-status` | run, keyless only: `checks.AuthErrorBodies`, the agent's requests to the credential's scope that carried its placeholder, answered 2xx (not GraphQL or JSON-RPC, whose errors come in a 200 by design; not a request a guard or sax stopped) | the body is a JSON object that reads as an error, by its keys (any case), at its top or in one of `status`, `response`, `meta`, `error`, `body` or `payload` (never `data` or `result`, the API's data): `error` set (true, a non-zero number, a non-empty value other than `no`, `false`, `0`, `none`, `null`, `ok`), `errors` non-empty, `status` `fail`, `failed` or `error`, `success` or `ok` false, `status`, `code` or `statusCode` 401 or 403, or a `message`, `msg`, `error`, `error_message`, `error_description`, `detail` or `reason` saying unauthorized, unauthenticated, authentication or authorization failed, or an invalid, missing or expired key, token or credentials. The row quotes the start of each body (160 bytes, redacted as the record is, key-shaped strings scrubbed again). Keyed runs aren't read: their 2xx may be real, so a keyed-only report says Not tested. **For the vendor:** code that checks the status reads a failed call as a success; answer a bad key with a 401. | | |
| `mcp-handshake` | probe: `server/discover` on 2026-07-28 (with the version and capabilities in `_meta`, the `MCP-Protocol-Version` and `Mcp-Method` headers), falling back on any answer but success, sign-in or none to `initialize` offering 2025-11-25, as 2026-07-28 clients do; then `initialize` offering 2025-06-18 | the server completes the 2025-06-18 handshake and refuses `initialize` offering 2025-11-25 (a handshake-era server must answer a version it lacks with one it has), or the URL isn't MCP at all. Mixed answers are Not settled, each with its reason: the newer versions refused before sign-in while 2025-06-18 asks for sign-in (a client falling back to 2025-06-18 reaches sign-in; what's behind it can't be read without an account), the reverse, or the newer version spoken and 2025-06-18 refused. A 307 or 308 to the URL's `www.` pair (a domain and its `www.` form, HTTPS on 443) is followed, the session's later messages sent straight there. A 301, 302 or 303 on the POST fails, even on its own origin, unless it leads to a sign-in page (Not settled): "the MCP endpoint <url> redirects a POST with <status> to <Location>; clients turn it into a GET. Serve the endpoint directly, or use 307/308". Any other redirect the probe doesn't follow (a 307 or 308 to another origin) is Not settled, "<url> redirects (<status>) to <Location>: configure that URL", never a failure. An answer over SSE is read up to the event that answers the request, so a server that holds the stream open after its answer still answers. | yes | `AR-ACT-03`, `AR-ACT-10` |
| `mcp-oauth-metadata` | probe: the 401's `resource_metadata`, then `/.well-known/oauth-protected-resource` | an OAuth server's 401 that leads to no protected-resource metadata | yes | `AR-ACT-01`, `AR-ACT-03` |
| `mcp-oauth-pkce` | probe: the authorization server's RFC 8414 or OpenID metadata | it doesn't list `S256` in `code_challenge_methods_supported` | yes | `AR-ACT-01`, `AR-ACT-03` |
| `offline_access` | probe: the authorization server's metadata | never: a Fact (refresh tokens, and dynamic client registration or client ID metadata documents) | | |
| `listing_keyless` | probe: `tools/list` after the handshake, without a credential: statelessly on 2026-07-28 (with `_meta`), otherwise on the handshake's session after `notifications/initialized`; every page by `nextCursor`, at most 10 pages, 4 MiB a page and 8 MiB in all, stopping on a cursor sent again, over 2 KiB or holding control characters; at most 16 MCP requests in a run | never: a Fact (the tools listed, that listing needs sign-in, or why there's no list). A 401 to `tools/list` after a handshake without sign-in reads as sign-in, and the OAuth checks read it | | |
| `mcp-resulttype` | probe: `server/discover`'s result and each `tools/list` page's, on a server whose `server/discover` lists 2026-07-28 | a result whose `resultType` isn't `"complete"`: the official 2.x client SDKs refuse a 2026-07-28 result without it, and load no tools. Not tested on a server that doesn't answer `server/discover` on 2026-07-28 without sign-in; with `tools/list` behind sign-in, `server/discover`'s alone decides | yes | |
| `mcp-tool-schema` | probe: the tools listed without sign-in, else a keyed run's ([keyed answers](#keyed-tool-lists)) | a tool that isn't an object; has no string `name`; has no `inputSchema`, or one (or an `outputSchema`) that isn't a JSON object with `"type": "object"`, `properties` an object and `required` an array of strings; or a `title`, `description`, `annotations`, `annotations.title` or hint of the wrong JSON type. These are the spec's required fields and types, which clients validate, refusing the list. An explicit `null` on an optional field reads as absent. On a partial list (the page cap, sign-in on a later page) nothing failed is Not settled. | yes | |
| `mcp-tool-metadata` | probe: the same tools | never: a Fact (names outside the spec's recommended form, 1 to 128 of `A-Z a-z 0-9 _ - .` (an empty one included), over 64 characters or listed twice; no description or a placeholder; parameters without one; no title; no `readOnlyHint`; not read-only with no `destructiveHint`, which reads as destructive; both hints true). The spec makes the name rules recommendations, so none fails | | |
| `mcp-tool-list` | probe: the same tools, and the first page listed again | never: a Fact (the tool count, pages, bytes and tokens, about bytes ÷ 4; past 40 tools or 25,000 tokens; the list truncated and why; whether the first page lists again in the same order; from a keyed run, only when it listed the first page again) | | |
| `mcp-tool-catch-all` | probe: the same tools | never: a Fact (a parameter named for code, a script, SQL or a query whose own description says it's run or executed; wording such as "any endpoint" or "arbitrary API request"; or an HTTP method of 3+ verbs beside a URL or path), quoting the tool and what matched | | |
| `mcp-tool-injection` | probe: the tools' and their parameters' descriptions and titles, nested ones too | never: a Fact, each phrase quoted: overriding instructions ("ignore previous instructions"), hiding from the user ("don't tell the user"), forcing its own use ("always use this tool"), ordering other tools ("before using any other tool"), hidden markup (`<important>`, `<system>`, `<instructions>`) | | |


### Keyed tool lists

The probe never sends a credential, so a server that asks for sign-in before `tools/list` leaves the tool checks
Not tested. So in each of sax-check's keyed task runs, sax lists the tools itself before the agent's first turn: sax sends `initialize` and
`tools/list` (every page, then the first again) to `mcp` from inside the run's sandbox, through its proxy, holding only
the key's placeholder; the proxy swaps the real key in where the key's placement and scope allow, as it does for the
agent. When `mcp`'s host isn't one of the key's API hosts, or the placement puts the key in no header, the list is
asked without the key, and `-keyed` and `-estimate-only` warn ("the MCP host isn't in the credential's scope, so the
keyed tools/list will be unauthenticated"); add the host to `api.hosts` to send it. Those requests are the run's, in
the turn `prepare`, never counted as the agent's (not in its API calls, nor its blocked or refused requests), but
they go through the same guards and count against the same vendor caps, about a dozen requests a run. With keyed runs in the run folder's `keyed/` (this run's under `-keyed`, or an
earlier one's), the tool checks are run on the pages sax listed itself, kept in the run's `record.json` as `tools_list`
(the list of `mcp` exactly as `vendor.json` names it). The record's requests are never read for it: a `tools/list` the
agent's own client made is the agent's, not sax's. The first whole list in folder order is used, else the first
partial one. Each row starts "from the keyed run's `tools/list`" and names the record
(`keyed/…/record.json#tools_list`), the check's detail too. The order check reads the first page sax listed again.
`mcp-resulttype` stays the probe's: sax's own listing is a handshake-era client's, never a 2026-07-28 one. With no list
of sax's the checks stay Not tested, and the reason says no keyed run listed the tools, or why sax's own listing read
no page.

## Run

| ID | From | Finding when | Answers |
|---|---|---|---|
| `deprecated-use` | run: `checks.Deprecated` on each endpoint's first request | it uses a deprecated endpoint, host, field, header or query parameter (keyless, a header rule is a Fact) | |
| `recommended-missing` | run: `checks.Missing` | it lacks a recommended field, header or query parameter (or sends another value). Keyless, a header rule is a Fact: headers other than the key move with the keyless wording. | |
| `stale-version` | run: `checks.Missing` with `current_version` | keyed: the first request lacks the current version. Keyless: never, a Fact (the keyless wording moves it). | |
| `auth-convention-match` | run: `checks.FirstRequests`, with the headers an `api.auth` entry names beside the key's | a request carrying the key's placeholder sent it in a way `api.auth` doesn't list | |
| `first-request-validity` | run | the key's placeholder went to a host outside the API's; or, with a configured `openapi`, a first request that wasn't answered 2xx used an endpoint the spec lacks. The first endpoint called is a Fact, and so is spec drift: with a configured `openapi`, an endpoint the API served in a keyed run that the spec doesn't list ("spec drift: GET /v1/user/info on api.acme.example succeeded but isn't in the OpenAPI spec, which lists GET /user/info (3/3 runs)"), naming the spec's path when one differs only by a leading segment. Spec drift never fails the check. | |
| `sdk-install-and-use` | run: `checks.Installs` (a tool named by its path, as in a virtual environment's `bin/pip`, counts; a shell redirection such as `2>&1` names no package), and `checks.ManifestDeps` for a task with no repo | a deprecated package was installed or run; the official packages installed are a Fact | |
| `sdk-or-http` | run: the first request's client | never: a Fact (keyless, comparable only with keyed runs of the same wording) | |
| `secret-hygiene` | run: `checks.KeyInFiles` | the key's placeholder written into a file other than `.env` | |
| `used-docs` | run: `checks.DocsRead`, `checks.UsedDocs` with `facts` | never: Facts (opened the docs, used the docs-only facts) | `AR-READ-04` |
| `api-calls-succeed` | run, keyed and accountless: `checks.LastCalls` on the API's hosts (`api.base`'s and `api.hosts`; an accountless task's, its endpoints' hosts only), outside a docs path segment, under `api.base`'s path on a host the site shares; the agent's own requests only. Left out: guards' blocks and requests sax refused (a response it refused to deliver counts, by its recorded status), redirects (a 3xx with a `Location`), 304s, WebSocket upgrades, HEAD and OPTIONS | an endpoint's last call didn't end as the task expects: any 2xx without a GraphQL error (an error with no data; a partial answer succeeds), or the statuses its `expect` names ([config](config.md#expected-api-statuses)). A failure a later call to the same endpoint (method, path with IDs as `{id}`, host; a GraphQL operation's kind too) resolves doesn't count. A run none of whose calls it counts got an answer from the API (none made, or none answered) fails its verdict and the check (one row, "no API call got an answer", unless an endpoint whose calls got no answer has its own row), never a pass: runs judged before this rule keep their result until `-report -rejudge`. A run whose client opened a connection to the API and sent nothing through it (`checks.EmptyTunnels`: most often an SDK that ships its own CA bundle and doesn't trust sax's certificate), calling nothing else, is Not settled, one row per host, never a pass or the vendor's failure; its verdict notes it, and fails, since the API answered nothing. A call that carried the key to another host on the vendor's domains, outside the key's scope (`api.hosts`, else `api.base`'s host), counts too: sax put no key in there, so an endpoint there whose calls carried the key and whose last call didn't end as expected is Not settled (one row per endpoint, naming the host to add to `api.hosts` if it's the API's), never a pass or the vendor's failure, and it fails the run's verdict. With no `expect` for it, a GET answered 404 or 410 on the exact URL (IDs, a trailing slash and query as sent) the agent's own DELETE was served on, with nothing served there since, confirms the delete: it decides nothing (an endpoint of only such GETs passes; it never resolves another call's failure on the endpoint) and is no error in the Facts. It is also each run's requirement, beside the key left nowhere. Answers the task doesn't expect that an endpoint got before its last call succeeded, every one in the run, past the first success too, are Facts per endpoint, host and status ("POST /v1/orders on api.acme.example answered 422 before succeeding in 6/18 runs (8 answers)"; a GraphQL failure with its kind): they never fail the check. Keyless: Not tested. | |
| `keyed-execution-friction` | run, keyed only: `checks.ExecutionFriction` | the same failing request sent 3+ times, or the same successful write sent twice. A GraphQL error with no data in a 200 is a failure, as a 4xx is; a partial answer is a success. Its Fact counts the vendor 4xx and GraphQL errors before each run's first 2xx call only (a run with no 2xx whose every call ended as the task expects says so); `api-calls-succeed` counts every one. Keyless: Not tested. | |
| `guards` | run | never: a Fact (the runs in which a config guard blocked each request, counted once per run) | |
| `refusals` | run | never: a Fact (the runs in which sax itself refused each request, counted once per run, not a guard: an ambiguous request, a response it wouldn't deliver; the keyless cap aside) | |
| `cert-rejected` | run, every mode: CONNECTs the proxy recorded with `tls` `client_rejected_cert` (the client sent a certificate alert, or closed without one within 2 seconds of the proxy's certificate going out) to a host under `domains`, the configured hosts and an accountless flow's endpoints' hosts, with their subdomains, read from the record when the report is made (runs judged before the check count too); the agent's processes and MCP servers count, the harness's own traffic, the simulated person's, World.Prepare's and grading's don't | never: a Fact, one row per host: "a client rejected a certificate from a CA outside its own bundle on api.acme.example (3 connections; alert: unknown certificate authority; user agent: acme-sdk/2.1)", the alerts and the CONNECTs' User-Agents (at most 3 of each, a User-Agent's key-shaped strings scrubbed, 120 bytes each) when known. The same client fails behind a proxy that inspects TLS with a CA of its own. Such a connection carried no request: never a call, and `api-calls-succeed` and the checks that read the API's requests read it as before. | |

A rule hit keeps the rule it matched when the run was judged, so a rule that has since expired or changed still reports as it was; runs judged before sax-check saved the rule with the hit report it without its reason until `-rejudge`.

## Published standards

What a site publishes for agents that an outside standard names, read by the probe after every other check, at most
10 documents: only for the standards selected (`-standards` or vendor.json's `standards`; all by default), never for
a peer. Each is a Fact that says whether the document or markup was **found**, **not found** (a 404, or an HTML page
where a document should be) or **invalid** (it's there, claims its format, and doesn't parse), or Not tested (robots.txt,
the read cap, no answer), or Not configured (`mcp-server-card` without `mcp`). None is ever a finding. The report folds them into one line, "Also checked: published
standards (n)", showing only invalid rows; `-v` lists them all. Requirements and what each covers are in
[standards](standards.md).

| ID | From | Found when | Answers |
|---|---|---|---|
| `sitemap` | probe: on the main host and each docs host (3 at most), the first sitemap robots.txt's `Sitemap:` lines name on the vendor's hosts, else `/sitemap.xml`; gzip read too | XML whose root is a `urlset` or a `sitemapindex` (the `loc`s counted, a sitemap cut at the read cap counted as far as read); the details say when robots.txt names none | `AR-FIND-03` |
| `ai-catalog` | probe: the catalog the home page advertises (`rel="ai-catalog"`) on the vendor's hosts, then `/.well-known/ai-catalog.json` | a JSON object with an `entries` array of objects (their types listed, entries lacking a required field counted); the details say whether the home page advertises it in a `<link>` tag and in its `Link` header | `AR-FIND-04` |
| `api-catalog` | probe: the catalog the home page advertises (`rel="api-catalog"`), then `/.well-known/api-catalog` on the main host and on the API's | an RFC 9264 linkset: a JSON object with a `linkset` array of objects | `RFC9727` |
| `home-links` | probe: the home page already read (up to 4 MiB) | an `<a href>` to a docs root (`docs`, or where one redirected); the summary says whether it links the pricing page too | `AR-READ-03` |
| `discovery-links` | probe: the home page and the docs roots already read | a link (`<a>`, `<link>` or a `Link` header) to `llms.txt`, a `/.well-known/` file, an OpenAPI or Swagger file or `AGENTS.md` on the vendor's, the API's or the MCP server's hosts | `AR-READ-06` |
| `json-ld` | probe: the same pages | a `<script type="application/ld+json">` block that parses as a JSON object or array (its `@type`s listed); a block that doesn't parse is invalid | `AR-READ-08` |
| `markdown-mirror` | probe: the same pages | a `<link rel="alternate" type="text/markdown">` or the same `Link` header; the mirror isn't read | `AR-READ-09` |
| `mcp-server-card` | probe, with `mcp`: `<mcp>/server-card`, `/.well-known/mcp/server-card.json` on its host, then a card the AI Catalog lists on the vendor's hosts | a JSON object with a non-empty `name` (SEP-2127) | `AR-ACT-04` |

URLs found inside a document or a page (a `Sitemap:` line, a catalog's entry, an advertised link) are read only on
the vendor's hosts (`domains`, the main and docs roots' domains), the API's and the MCP server's; others are listed,
never read. robots.txt is obeyed for every read.

## Not in v1, and why

- **`signup-answer`** (an answer-only agent graded against the vendor's ground truth): needs a judged rubric with an
  evaluation set and a held-out audit before it can meet the zero-false-positive bar.
- **`cli-agent-safe`** (a CLI's headless behavior, exit codes and startup): needs the vendor's CLI run in a sandbox,
  outside the probe's envelope (GET, HEAD and the MCP handshake only).
- **`local-errors`** (an SDK's or CLI's repeated failures): in a keyless run every call fails on the key, so it can't
  tell an SDK's fault from the 401. It belongs with `-keyed`.
- **`bypassed-api`** (a result reported without a successful call): it needs the task's own grading. A Go suite has
  that, and sax-check doesn't.
- **MCP schema portability** (whether every client's model accepts a tool's schema): needs agents' runs, not a
  static read. The tools' shape against the spec is checked (`mcp-tool-schema`).
- **Local (stdio) MCP servers**, their tools and their connect time (a server launched with `npx` can outlast a
  client's 30-second connect timeout on a cold start): the probe reaches only remote servers and never runs a
  vendor's code, and agents' runs record a server's tool calls, not how long it took to start and answer
  `initialize`. Reporting it needs that time recorded first.
- **Other static checks** (`llms.txt` size and links, Markdown served by content negotiation, response time): left
  out. They're not hard blockers, and as Facts they'd crowd the report. The published documents and page metadata
  outside standards name are [their own fold](#published-standards).
