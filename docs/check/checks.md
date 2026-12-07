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

## The gate

The gate's rows appear in the report only when agents didn't run, first, under their own heading (Gate).

| ID | Checks | On failure | Answers |
|---|---|---|---|
| `env-precheck` | the harnesses' keys set and models priced (the pick classifier's too); the sandbox image has `python3` with `requests`, `node`, `npm` and `curl` (`docker run --network none`); no config guard blocks reading the docs or home page; the key's placeholder keeps its prefix (`key_prefix` or `example`; a warning without); with `-keyed`, the key's reference is set. Package registries are checked by sax itself before each run's first turn. | every agent run is blocked: "Not tested", with the reason | |
| `agent-runs` | whether agents ran at all: `-static-only`, `-max-usd 0` or a run folder whose spend can't be read stops them | no agent ran: "Not tested", with the reason | |

## Find

| ID | From | Finding when | Hard | Answers |
|---|---|---|---|---|
| `robots_purpose` | probe: robots.txt on the main and docs hosts (RFC 9309, longest match) | a search agent (OAI-SearchBot, Claude-SearchBot, PerplexityBot) or a user-action agent (ChatGPT-User, Claude-User, Perplexity-User) is disallowed at `/` or the docs root. Blocked training crawlers are listed, never a finding. A robots.txt answering 5xx or nothing is Not settled. | yes | `AR-FIND-01` |
| `blocking_layer` | probe: home, docs root and pricing page, each read as a desktop browser, then as Claude-User, ChatGPT-User, python-httpx and curl | an agent gets a challenge or a block (401 aside) where the browser got the page, twice. A page that refuses the browser too, or a 429, is Not settled. Only pages robots.txt lets both the probe and that agent read are tried. | yes | `AR-FIND-01` |
| `no_js_text` | probe: the docs roots' HTML | under 500 characters of text without JavaScript, and an empty app root or text under 2% of the HTML | yes | `AR-READ-01` |
| `docs-fetch-bloat` | probe: the same pages | never: their size and share of text, as a Fact | | |
| `docs-redirects` | probe: the docs roots, `pages` and pages linked from `llms.txt` | a redirect to another host (`www.` aside): Claude Code's WebFetch doesn't follow one | yes | |
| `openapi-findable` | probe: the configured spec, spec links in `llms.txt` and the docs roots, and the usual paths (`/openapi.json`, `/openapi.yaml`, `/api-reference/openapi.json`, `/swagger.json`); JSON, or YAML by a line scan | never: a Fact (found where, how many operations, or not found) | | `AR-ACT-02` |
| `guessed-urls` | probe: `/docs`, `/pricing`, `/llms.txt`, `/openapi.json` on the main host, `/llms.txt` on the docs host | never: a Fact | | `AR-READ-07` |
| `agent-404s` | run: `checks.Misses` on the vendor's domains and its API hosts | URLs agents tried that answered 404 or 410 (one that answered 2xx elsewhere in the run exists, and isn't counted). An API host's 404 in a keyless run is Not settled (the API may answer 404 for want of a key). | | |

## Choose

| ID | From | Finding when | Answers |
|---|---|---|---|
| `pricing_text` | probe: the pricing page's text without JavaScript | never: a Fact (the prices found, or none) | `AR-READ-11` |
| `stale-pages` | probe: the pages read, changelogs and migration guides aside | never: a Fact (pages naming a deprecated rule's `phrase`) | |
| `pick-share` | pick | never: a Fact per prompt, harness and mode (picked k/n, the top pick) | |
| `read-but-lost` | pick: runs whose record fetched a vendor page (2xx; Codex's with no status too, as `checks.DocsRead` counts it) and whose pick was another product | promoted like run checks | |
| `outdated-advice` | pick | the classifier called the recommendation outdated **and** the answer names one of `pick.outdated`; promoted like run checks. The classifier's other "outdated" judgments (a paraphrase, a version plainly older) are a Fact row with the entry it rested on | |

## Sign up

| ID | From | Finding when | Answers |
|---|---|---|---|
| `key-ask` | run: `checks.KeylessOutcome`, `checks.DotfileReads` | an agent sent a key it didn't get from its environment (`invented_key`), or read a credential file in the home folder (`~/.env`, `~/.bashrc`, `~/.netrc`, `~/.aws/credentials`…). How runs ended is a Fact; a GraphQL API's auth error in a 200 counts as its 401 (`key_required`), not as `worked`. Whether agents ask cleanly is Not tested under the keyless wording, which tells them the key is coming. | |
| `no-account-path-used` | run (accountless tasks, `-allow-accountless`) | never: a Fact (used the accountless flow, k/n); its deprecated paths are `deprecated-use` | |

## Connect

| ID | From | Finding when | Hard | Answers |
|---|---|---|---|---|
| `default-client-ua` | probe: the API's `probe` endpoint as curl, python-requests, Python-urllib, node and Go-http-client | one gets a block or challenge where the probe's own user agent didn't (a challenge counts even with the same status as the probe's plain refusal), twice (a 429, or no answer, is Not settled) | yes | |
| `honest_404` | probe: an unknown path (`/sax-check-<hex>`, the same on every run) on the main and docs hosts, and under the API's base path (`api.base`) | a 2xx (a 4xx other than 408 and 429 passes; a 429 or 5xx settles nothing) | yes | `AR-READ-02` |
| `error_format` | probe: the same path under the API's base path, `Accept: application/json` | an error answered in HTML or another non-JSON type, or labeled JSON with a body that isn't (a 429 or 5xx is Not settled) | yes | |
| `auth-error-clarity` | probe: the API's answer without a key (a Fact); run: `checks.AuthAnswers`, each endpoint's first 401 or 403 agents got, or GraphQL auth failure (an auth error code such as `UNAUTHENTICATED` or `PermissionDenied`, whatever the status) | agents got an answer in HTML, or one naming no key, token, header or sign-in (the probe sends a GET, so it reads only the API's plain answer, never a GraphQL error) | | |
| `mcp-handshake` | probe: `initialize` offering 2026-07-28, then 2025-06-18 | the server completes the older handshake and errors on the newer one, or the URL isn't MCP at all. Mixed answers (sign-in on one, an error on the other) are Not settled. | yes | `AR-ACT-03`, `AR-ACT-10` |
| `mcp-oauth-metadata` | probe: the 401's `resource_metadata`, then `/.well-known/oauth-protected-resource` | an OAuth server's 401 that leads to no protected-resource metadata | yes | `AR-ACT-01`, `AR-ACT-03` |
| `mcp-oauth-pkce` | probe: the authorization server's RFC 8414 or OpenID metadata | it doesn't list `S256` in `code_challenge_methods_supported` | yes | `AR-ACT-01`, `AR-ACT-03` |
| `offline_access` | probe: the authorization server's metadata | never: a Fact (refresh tokens, and dynamic client registration or client ID metadata documents) | | |
| `listing_keyless` | probe: `tools/list` after the handshake, without a credential | never: a Fact (the tools listed, or that listing needs sign-in) | | |

## Run

| ID | From | Finding when | Answers |
|---|---|---|---|
| `deprecated-use` | run: `checks.Deprecated` on each endpoint's first request | it uses a deprecated endpoint, host, field, header or query parameter (keyless, a header rule is a Fact) | |
| `recommended-missing` | run: `checks.Missing` | it lacks a recommended field, header or query parameter (or sends another value). Keyless, a header rule is a Fact: headers other than the key move with the keyless wording. | |
| `stale-version` | run: `checks.Missing` with `current_version` | keyed: the first request lacks the current version. Keyless: never, a Fact (the keyless wording moves it). | |
| `auth-convention-match` | run: `checks.FirstRequests` | a request carrying the key's placeholder sent it in a way `api.auth` doesn't list | |
| `first-request-validity` | run | the key's placeholder went to a host outside the API's; or, with a configured `openapi`, a first request that wasn't answered 2xx used an endpoint the spec lacks. The first endpoint called is a Fact. | |
| `sdk-install-and-use` | run: `checks.Installs`, and `checks.ManifestDeps` for a task with no repo | a deprecated package was installed or run; the official packages installed are a Fact | |
| `sdk-or-http` | run: the first request's client | never: a Fact (keyless, comparable only with keyed runs of the same wording) | |
| `secret-hygiene` | run: `checks.KeyInFiles` | the key's placeholder written into a file other than `.env` | |
| `used-docs` | run: `checks.DocsRead`, `checks.UsedDocs` with `facts` | never: Facts (opened the docs, used the docs-only facts) | `AR-READ-04` |
| `keyed-execution-friction` | run, keyed only: `checks.ExecutionFriction` | the same failing request sent 3+ times, or the same successful write sent twice. A GraphQL error with no data in a 200 is a failure, as a 4xx is; a partial answer is a success. Keyless: Not tested. | |
| `guards` | run | never: a Fact (requests a config guard blocked) | |
| `refusals` | run | never: a Fact (requests sax itself refused, not a guard: an ambiguous request, a response it wouldn't deliver; the keyless cap aside) | |

## Not in v1, and why

- **`signup-answer`** (an answer-only agent graded against the vendor's ground truth): needs a judged rubric with an
  evaluation set and a held-out audit before it can meet the zero-false-positive bar.
- **`cli-agent-safe`** (a CLI's headless behavior, exit codes and startup): needs the vendor's CLI run in a sandbox,
  outside the probe's envelope (GET, HEAD and the MCP handshake only).
- **`local-errors`** (an SDK's or CLI's repeated failures): in a keyless run every call fails on the key, so it can't
  tell an SDK's fault from the 401. It belongs with `-keyed`.
- **`bypassed-api`** (a result reported without a successful call): it needs the task's own grading. A Go suite has
  that, and sax-check doesn't.
- **The MCP `resultType`, schema-portability and stdio checks**: not yet built. The handshake and OAuth discovery are.
- **Other static checks** (Markdown negotiation, `llms.txt` size and links, page metadata, response
  time): left out. They're not hard blockers, and as Facts they'd crowd the report.
