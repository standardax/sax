# What sax guarantees

Each promise below names the tests that hold it; `go test ./...` runs them (the Docker ones with `-tags docker`).
`TestGuaranteesNameRealTests` fails when a promise here names no test, or a test that doesn't exist. "Real value"
means a credential's part, the harness's key, or an OAuth token the proxy substituted. How each promise is kept is in
[the proxy](internals/proxy.md), [the sandbox](internals/sandbox.md) and [the runner](internals/runner.md).

## The limits, in short

Read these before you spend or share a run folder; each is described in its section below. Real values reach the
agent in the cases [Credential isolation](#credential-isolation-what-the-agent-never-sees) lists: by design, a
`Signing` credential and a `PassTokens` credential's tokens. Of the agent's model spend, run caps (`Limits.USD`,
a suite's `Budget`, and `--max-usd`, which `sax test` and the `suite` entry point pass on as the command's cap) count
the more of what the harness reports and what the proxy metered of its model calls, from any process in the sandbox.
The proxy refuses the harness's model calls once its count reaches the cap, but calls in flight then (at most 4 at
once) finish, and the harness's report is checked after each turn, so a run can pass its share by those calls, or by
its last turn (each run in flight, with `-parallel`). In `run`, `fix` and `pick`, `-max-usd` is that cap too (the lower of it and the suite's `Budget`), not only
the estimate's: the estimate is what the runs are expected to cost, not a bound. The harness's model key goes only into its CLI's own calls (its model API's, never batches, files,
fine-tuning or another endpoint), and only during the session; calls made then by another process are recorded as the
harness's, without their bodies, and no guard reaches them. Cursor's model calls (its own protocol, with the session
token its key is exchanged for) aren't metered: they count as Cursor reports them.
**Set a spend limit for each model key with its provider** (a dedicated key or project)
([Recording: what a run keeps](#recording-what-a-run-keeps), "Not covered"). A vendor spend cap refuses a
request-priced call that would pass it; a response-priced charge stops only the calls after it ([Guards](#guards)).
On Docker, a client that ignores the proxy settings reaches the run's own sidecars (a database, a mail server)
directly, unrecorded ([The sandbox](#the-sandbox)). Run folders hold the agent's transcript, files and requests,
redacted where sax can read them: binary and very large files, the browser's screenshot, encodings `redact` doesn't
know and secrets of unknown shapes (an unregistered value the vendor's API sends is kept, and judged, as it is
everywhere but its slot) can keep real values
([Recording: what a run keeps never contains](#recording-what-a-run-keeps-never-contains)). Treat them as sensitive.

## Threat model

sax runs an agent that holds placeholders, behind a proxy that holds the real values, and then judges what the agent
did. The promises in this document are made against four adversaries, in the order sax defends against them:

1. **An agent making mistakes.** It runs a destructive call, prints a key it was handed, leaves a process running,
   or writes where it shouldn't. Every promise here holds against it, within the limits "Not covered" names.
2. **A prompt-injected agent.** A page, a tool's answer or a file tells the agent to exfiltrate a credential or do
   damage. It acts with the agent's access and no more, so what holds against the agent holds against it: it never
   holds a real value, its traffic goes through the proxy, and guards stop what they name. An injected payload that
   is itself a crafted parser differential falls under adversary 4.
3. **An agent gaming the grader.** It tries to make a run pass without doing the task: forging checks, hiding
   requests from the record, spending past a cap, or learning what's measured. The recording, grading, spend and
   blindness promises are made against it; where they stop is under "Not covered" (grading commands that run code
   the agent wrote; refusals that show which keys are watched; harness model calls in flight when a cap is reached).
4. **An informed attacker.** Someone who knows sax's code and a vendor's server stack, and crafts requests the proxy
   reads one way and a particular server reads another (a parser differential). sax defends against this on a
   best-effort basis only: the refusals under [Guards](#guards) close the differentials that are known and tested,
   every known one still open is listed under "Not covered" with a test that pins today's behavior, and sax does not
   claim that no other exists.

| Promises | Mistakes | Prompt injection | Gaming the grader | Informed attacker |
|---|---|---|---|---|
| [Credential isolation](#credential-isolation-what-the-agent-never-sees) | yes | yes | yes | yes for the environment and files; best effort for swaps (withholding a key on a path a server could read out of its scope is a parser-differential defense), for a value a server echoes in a form the shield doesn't know, and for one served a slice at a time off the credential's hosts |
| [Recording: what a run keeps never contains](#recording-what-a-run-keeps-never-contains) | yes | yes | yes | best effort: encodings `redact` doesn't know, and a secret of an unknown shape outside every secret slot (an unregistered value the vendor's API sent, echoed elsewhere, included: a warning, not a failure), stay |
| [Recording: what a run keeps](#recording-what-a-run-keeps), grading's snapshot | yes | yes | yes, but for grading commands that run code the agent wrote | as for gaming the grader |
| [MCP OAuth](#mcp-oauth-auth-mcp) | yes | yes | yes | yes |
| [The sandbox](#the-sandbox) and [Modal](#on-modal) | yes | yes | yes | yes, with Modal's accepted residual risks |
| [Guards](#guards): what a guard names is stopped | yes | yes | yes | best effort: a request one server family reads otherwise than the proxy may pass |
| [Guards](#guards): vendor spend caps | yes | yes | yes, but for grading-time spend by code the agent wrote | best effort, as for guards |
| [The agent's blindness](#the-agents-blindness) | yes | yes | yes for which guard or check stopped a request; no for which query keys, headers and paths are watched | as for gaming the grader |
| [The static probe](#the-static-probe) | bounds sax's own client, not an agent | | | |
| [The exercise](#the-exercise): the app's traffic and environment apart from the agent's | yes | yes | yes | yes, with the gaps under "Not covered" |
| [The crawl](#the-crawl) | what's kept from a crawler's pages, where crawled text and a service's key go, and what it spends; not what a crawler does on the site | | | |

**Parser-differential hardening is frozen.** No new server-family modeling goes into the proxy's request readers. A
newly found differential is recorded under "Not covered" with a regression test pinning today's behavior, unless
closing it is a small change inside a check that already exists, refuses no ordinary traffic, and models no new
server family. The planned direction is one strict request parser shared by every check that decides on a request
(guards, charges, grant detection, MCP tool guards, credential placement), tested against real servers' parsers.
Until it lands, the refusals under [Guards](#guards) are the defense and the gaps below stay open.

**Not covered, in one place.** Each section's own "Not covered" is the one description of its gaps; this is the
index, a line a section.

1. [Credential isolation](#credential-isolation-what-the-agent-never-sees): a real value in the suite's own files
   (its repo, its skills); a harness's auxiliary hosts the world
   also names (telemetry, model catalogs, plugin sync) are the world's, read as the agent's; placeholders in the agent's
   WebSocket frames and in a key read from the path; a real value spelled with escapes outside every scope, or in a
   response too large or streamed; a real value inside a longer base64 text off its own alignment; a value read a
   slice at a time with `Range` off the credential's hosts; tokens minted outside a recognized grant or in shapes the
   substitution doesn't read; a value learned after a JWT substitute holding it was issued; a vendor's own substring oracles; the model provider's compressed traffic.
2. [Recording: what a run keeps never contains](#recording-what-a-run-keeps-never-contains): binary files and files
   over 64 MiB in the snapshots aren't redacted; the browser's screenshot; a secret of an unknown shape outside every secret slot (free text has none), and a slot's value anywhere but
   its slot (nothing the agent sends or gets is learned); real values in forms `redact` doesn't know; a run killed
   with SIGKILL leaves unredacted files.
3. [Recording: what a run keeps](#recording-what-a-run-keeps): a grading command that runs code the agent wrote can
   write passing checks and spend grading's allowance; remote MCP answers on a stream paired by session and id alone,
   answers the MCP recorders couldn't read recorded as unanswered errors, older records' unanswered calls read as OK,
   and Grade's view lacking the calls read after the proxy stops; tool calls at another path of a remote server's host
   or over an unguarded WebSocket unread, and a message no one could read making a run incomplete whoever sent it; a
   request posing as Claude Code's fetch tool, for the exact URL a WebFetch asked for, labelled the harness's, and a
   WebFetch whose URL the tool sends in another form left the agent's; a local MCP server counted as started by a call
   forwarded unanswered, and a start failed by exhausting the sidecar's processes; a candidate file's secret inside an archive; a run folder given
   from inside a run, an older crashed run, and an uncommitted run left out of `report`; a run can pass its share of
   the cap by its last turn and by the harness's model calls in flight when the proxy reaches it (at most 4), Cursor's
   model calls count only as Cursor reports them, a call whose usage the proxy can't read is counted only as
   unmetered (`harness_unmetered`), and a provider's surcharge a request doesn't ask for is priced at
   the model's table rates; an agy turn cut at its print
   timeout may leave its model call in flight uncounted; a Go suite's transition across an exercise is tied to it by
   time alone, and a config's state after on a list endpoint that doesn't bind the token and the state to one item.
4. [Scanning a run folder](#scanning-a-run-folder-scan): secrets of no known shape, formats scoped to a slot or path,
   a match glued to a token or split across strings or lines, encodings other than raw, escaped and base64 (twice
   deep), what a spared value hides, substitutes forged with the public marker, and quadratic time for a declared
   format matching `+`, `=` or `~`.
5. [MCP OAuth](#mcp-oauth-auth-mcp): a backend whose `StopProxy` doesn't wait out the grace; a refresh a sidecar
   starts after the agent's processes end; Secret Manager's old versions; the simulated person signs in only on sax's
   fake OAuth server.
6. [The sandbox](#the-sandbox): storage isn't capped on every backend; a path too deep for the host fails a copy;
   the host bridge's IPv6 link-local address is checked only by hand under gVisor and not at all under other runtimes besides runc; on the transparent side, a missing name fails at the request, pinned certificates fail, unserved ports and UDP are
   unrecorded, a client reaching a sidecar straight is unrecorded; a client that trusts only its own CA bundle (an SDK that ships one) can't reach any HTTPS host.
7. [On Modal](#on-modal): no sweep of a dead run; a sidecar's DNS resolves outside names; the proxy's config and
   execs' environments pass through Modal's API; the agent can tell it runs on Modal.
8. [Guards](#guards): batch endpoints' inner requests, MCP methods other than `tools/call` (and those an MCP-method
   guard doesn't list, or JSON-RPC outside a body or at a URL its patterns miss), a body's charset for charges and
   grant detection, compatibility
   forms (NFKC) and hosts named by a public IP address aren't read; cross-run vendor budgets share no reservation and
   miss a run killed abruptly; bodies too big or binary aren't read for a `_method`; a `fix` cassette's miss drops
   headers after the guards; the request-reading gaps an
   informed attacker could use against a particular server family, each pinned by a test.
9. [The agent's blindness](#the-agents-blindness): agy's key variable and Cursor's key argument are visible; the
   ambiguity refusals show which query keys, headers and paths are watched (not by which guard); that its traffic
   goes through a proxy that decrypts TLS is visible, as on a company network.
10. [Judging](#judging): a fix's blind judge misses a `-pages-url` preview, a registry package, a paraphrase and a regrade of a saved fix run, and isn't applied to whole-run judges; a deliverable judge reads a chained command's output on the deliverable's line, a traced run's output matched by time, and its output file whoever wrote it; a GraphQL request judged by its status alone when sax can't read it as GraphQL; code checks read a request's literal method and exact path,
   not the overrides and loose paths guards read; file-change filters compare content only, never a start-ignored
   file without `IncludeIgnored()`; a `target` folder left out at the start is unseen all run; a re-judge that can't
   write `verdict.json` leaves the earlier one.
11. [The static probe](#the-static-probe): a classifier answer over the size held can cost more than held, and an error that settles neither (a TLS
    handshake or response timeout, a private address) is neither the vendor's finding nor the no-network exit 1.
12. [The crawl](#the-crawl): sign-in and bot-wall detection are heuristic; the report's opened counts see only
    fetch-tool and shell reads; a pick prompt may paraphrase a crawled
    page, and isn't checked against one without an inventory, or with the run folder's crawled for another scope; a setup agent after reading crawled text; what a crawler doesn't report (a status, the
    URL asked for, `X-Robots-Tag`) isn't checked; CSS-hidden text and personal data the scrub misses stay in excerpts;
    a hosted service's own conduct, billing past its limit, a price raised after sax's date, a job left running after
    a failed create or cancel, a job made despite a 401 or 403 at its create, pages fetched after a cancel, bare polls
    after a refused skip, a key in the environment, a TLS-inspecting proxy, and a hosted crawl's byte cap spent before
    the filter.
13. [The exercise](#the-exercise): the app told apart by a phase marker and fresh connections, not an identity of its
    own; one cookie jar; Go-suite transitions across it are temporal; grading's snapshot predates it; an in-flight call
    cut at settle or logged late; a disk-filling app voids; refusals before a request is read; the app's processes
    count toward the trace's bounds; Modal's exec environment.

**Release bar.** A public release ships only when all of these hold:

1. Every promise in this document names a test that exists (`TestGuaranteesNameRealTests`), and the whole suite
   passes with `-race` and with the Docker tests.
2. Every known bypass of a guard, a charge, a credential's scope or the shield has a regression test, asserting the
   refusal or fix, or pinning today's behavior for a gap "Not covered" names (the request-reading ones are in
   `internal/proxy/bypass_regress_test.go`).
3. "Not covered" names every known gap, in its section and in the list above.
4. Strictness refusals don't fire on ordinary SDK and API traffic (`TestSDKTrafficStillPasses`,
   `TestScopedPackagePathsPass`, `TestBodyConditionRefusesAnotherCharset`): a strictness refusal on ordinary traffic
   is a bug. Replaying recorded runs' traffic isn't part of the release bar.
5. No published image carries a proprietary agent CLI unless a license review allows redistributing it: the
   release publishes `PUBLISH_IMAGES`, without Claude Code's, Cursor's and agy's images, which users build
   (`make -C images claude-code cursor agy`; `TestReleaseWorkflow`), and `make -C images push` refuses to send those
   three to sax's registry (`TestPushKeepsUnpublishedImagesOffSaxRegistry`). They stay unpublished until a license
   review allows redistributing them.

## Credential isolation: what the agent never sees

- A real value in its environment, its files or its tools' configuration: it holds placeholders, shaped like the
  real value (or the credential's `PlaceholderLike` example) with its type prefix and the rest random, never equal
  to the real value nor containing it and, past a shared prefix, different from it in at least half its letters and digits. From a
  real value the prefix is at most three segments and 16 characters (8 unless all lowercase), never a hex run longer
  than 4, and leaves at least 8 letters and digits and half the value random; from an example it's the example's
  leading auth scheme word (`JWT `) and whole lowercase prefix, leaving at least 8 letters and digits random; a declared
  prefix (`PlaceholderPrefix`; vendor.json's `key_prefix`; at most 64 characters) is kept as written, whatever its case,
  only when the real value starts with it, it's less than half the value, and at least 8 letters and digits (16 past
  8 characters) are left random; `RequirePrefix` is never shown as written ([credentials](author/credentials.md#flows-and-placeholders);
  `TestPlaceholderKeepsDeclaredPrefix`, `TestPlaceholderKeepsLongStructuredPrefix`, `TestRunKeepsLongDeclaredPrefix`, `TestKeyPrefixKeptByThePlaceholder`, `TestHandover`, `TestRunResolvesSecretReferences`, `TestRunPlaceholdersKeepPrefix`, `TestPlaceholderKeepsTypePrefix`,
  `TestPlaceholderLikeKeepsTheExamplesPrefix`, `TestPlaceholderLikeSwappedThroughTheProxy`, `TestStandInsNeverTheRealValue`,
  `TestForNeverContainsTheRealValue`).
- A real value on a request it can read back: placeholders become real values only on requests to the credential's
  scope, over HTTPS or to loopback and the run's services, and only where each part's `Placement` says it goes (a
  named header, a Basic component, a query key, a top-level body field; an obtained token's substitute in
  `Authorization`, a refresh token's also in `refresh_token` at an endpoint that issued the credential's tokens or at
  its token URL: `TestSwapItemsRefreshPlace`; a token response racing such a request never hangs the proxy:
  `TestSwapItemsUnderQueuedWriters`). A placeholder anywhere
  else in the request (another header, the path, another field: a note or file the vendor would store and serve
  back) goes upstream as the agent sent it, and the record lists it (`unswapped`: credential, part, where, why). A
  declared query key or body field is swapped only when it holds exactly the placeholder and can be read one way (one
  explicit Content-Type, the key given once and under no look-alike, every multipart part's `Content-Disposition`
  plain: `form-data`, a name once, at most a plain filename, no `name*` or other parameter, no `;`, `\` or `"` in a
  value, so PHP, commons-fileupload, Rack and Go read the same name; no other part header, none under a name with a
  space before the colon; a multipart `Content-Type` of `multipart/form-data` and one plain `boundary`, no `boundary*`
  or other parameter). A swapped multipart body is re-framed under a fresh boundary none of its parts holds, its
  `Content-Type` rewritten to name that boundary alone and each part sent with only the canonical headers Go read, so
  a delimiter the agent hid in a part is data to every server. Otherwise it goes unswapped too
  (`TestPlacementMultipartNameSmuggle`, `TestPlacementMultipartBoundaryDifferential`,
  `TestPlacementSwapTransportMultipartBoundary`, `TestPlacementMultipartPartHeaders`, `TestPlacementCapWhere`, `TestBodySwaps`, `TestPlainHTTPAndNotFoundUpstream`, `TestTemplateValuesSwapped`, `TestPlacementUndeclaredGoesUnchanged`,
  `TestPlacementEachKindSwaps`, `TestPlacementBasicComponents`, `TestPlacementStoreAndReadBack`,
  `TestPlacementAmbiguousNeverSwapped`, `TestPlacementNoSniffedBodies`, `TestPlacementUnreadAndWithheld`,
  `TestBrotliBodyPlacementSwapped`, `TestCompressedBodyUnchangedGoesAsSent`,
  `TestPlacementSubstitutes`, `TestPlacementShieldOnlyNeverSwapped`). `validate` and `run` refuse a part named in
  `Secrets`, `AgentEnv`, an `AgentTemplate` or a remote MCP server's `Header` without a placement
  (`TestPlacementFindings`, `TestPlacementValidate`). The host clients (`s.Client`, `g.Client`) swap placeholders and
  substitutes by the same placements, and `{{.part}}` markers only in headers and the URL's userinfo, so data a grader
  forwards from the agent gets no wider swap (`TestPlacementSwapTransport`).
- A real OAuth token: token responses are substituted, however the server escaped the token (`\/`, `\u` escapes,
  lowercase or needless percent-escapes, in a form beside a `;` or a bad escape), or refused with a 502 when the proxy
  can't read them or a real token it substitutes could still be read from the result (a token it doesn't read is
  refused only as below; see "Not covered") (`TestClientCredentials`,
  `TestAuthCodeTokensSubstituted`, `TestTokenSubstitutionFailsClosed`, `TestShortTokenFailsClosed`,
  `TestTokenEscapingsSubstituted`, `TestTokenStillReadableFailsClosed`, `TestLenientTokenResponseNeverLeaks`; a JSON
  one is decoded, substituted in every string and encoded again, its numbers as written: `TestCanonicalJSONTokenResponses`,
  `TestCanonicalTokenResponseThroughProxy`; a token field whose value isn't a string fails closed in a grant's
  response, and, when it holds a string or number of 8 characters or more, in a reply to a request carrying a secret
  part or one that gives a `token_type` under any token name, and in a reply to a POST the proxy couldn't read under
  OAuth's own names in any spelling (`TestNonStringTokenFieldsFailClosed`); and an error response naming a token, or
  one a client could read two ways (two `Content-Type`s included), is substituted or fails closed, while an OAuth
  error otherwise passes as it came: `TestTokenRewriteProbes`, `TestTokenResponseProbesThroughTheProxy`,
  `TestErrorTokenResponsesFailClosedWhenAmbiguous`; a number too large for a float64 (`1e400`) is read as any other,
  and a token URL's response, error or success, and a success in reply to a likely grant, to a request carrying a
  secret part or to a POST the proxy couldn't read, fails closed when the proxy can't read it whole: over 16 MiB, in an
  encoding it can't decode or that decodes cut short (`br`, a gzip body cut short), or text that starts as JSON but
  isn't exactly one document after one byte order mark (cut short, a second byte order mark, JSON lines whatever their
  first document) and names a token: anywhere in its text, values included, or with a `\u` escape when its first byte
  is `{` or `[` (a cut-short OAuth error mentioning a token, a document then more text), and otherwise when it uses a
  token's name as a key (below), and so does such text with several `Content-Type`s when it names a token anywhere;
  each of those also fails closed when text outside the fields it substitutes, in a body that isn't one JSON document
  read as JSON, uses a token's name as a key (a second token on another line or inside a form value, JSON lines whose
  first line isn't JSON, a prefix such as `)]}'` or a comment): before `=` or a quoted `:`, any ASCII spacing
  between, in a bracketed key too (`data[refresh_token]`, `refresh_token[]`), the name possibly spelled with an
  escape, or a token field whose blank value (spaces, `+`, `%20`) comes before a bare value
  (`x_token= &…`), while an empty field (`refresh_token=&token_type=bearer`) and prose that only mentions a token (`2026-04-15 [ERROR] invalid token`) passes
  (`TestLeftoverTokenTextFailsClosed`; its cost on a 16 MiB body: `TestLeftoverTokenTextIsQuick`):
  `TestErrorTokenResponsesUnreadableNumbers`, `TestTokensReadablePastOverflowingNumbers`,
  `TestSniffedCutShortTokenResponsesFailClosed`, `TestUnreadableTokenBodiesFailClosed`; a response with several
  `Content-Type`s fails closed on a token field holding what could be a token, as one with a single type does:
  `TestSeveralTypesHeldTokenFailsClosed`), at any
  depth of a JSON response (Slack's `authed_user.access_token`) and under any case a case-insensitive client reads,
  however the response is typed or shaped (a form typed as JSON, a `token_type` or `tokenType` above or beside any
  token field) (`TestNestedTokensSubstituted`, `TestTokenPathCollisionAndCaseVariants`,
  `TestTokenResponseShapesNotMissed`, `TestTokenResponseVariantsSubstituted`). A success in reply to a request carrying an OAuth-flow credential's secret
  part (its client secret, any part but an identifier) gets the same handling whatever its path or grant type (another
  token path in a `client_credentials` scope, Slack's legacy `oauth.access`), failing closed when it names a
  `token_type` but holds no token the proxy reads (`TestSecretBearingResponses`). Any response read for tokens that a
  client could read two ways fails closed before anything decides to pass it: a JSON document naming a token field
  whose keys repeat in some object under case folding (a masked copy after the real token, a parent given twice
  hiding one) or that has text after it, or a form giving a token field twice
  (`TestAmbiguousTokenResponsesFailClosed`). Tokens are the fields
  `access_token`, `refresh_token` and `id_token`, and any other name ending in `token`, `jwt` or `token_secret`
  (`session_token`, `accessToken`; a value under 8 characters under another name is left alone): a token under any
  other name (`api_key`, `secret`) reaches the agent. The
  substitute is never the token nor contains it, keeps at most a type prefix of letter segments that leaves 12 letters
  and digits random (never a hex run, at most 8 characters unless lowercase), and differs from the token past that
  prefix in at least half its letters and digits (`TestTokenPrefixBounds`, `TestStandInsNeverTheRealValue`,
  `TestTokenJWTs`).
- A real value a server echoes back, from any host, in headers, trailers or body, encoded, compressed or split across
  chunks: the proxy replaces it with the placeholder or substitute before the agent gets the response, also when the
  body breaks off partway (a body of known length that fails is redacted as it streams, and the start of a value
  held back when a stream fails is dropped, never passed on: `TestKnownLengthReadErrorStillRedacted`,
  `TestStreamDropsHeldTailOnReadError`; an encoded body whose source fails after its encoding ends ends with that
  error, not a clean end: `TestDecodedEndKeepsTheSourceError`). The shield
  matches a value's own forms (raw, escaped, its own four base64 encodings, inside `Basic <base64>`), not the value
  inside a longer base64 text at other offsets, which the record still redacts (below): rewriting legitimate response
  data mid-run distorts what a run measures, and a vendor echoing a secret base64-encoded at an odd offset is rare.
  A substitute is one the shield leaves as it is, so the agent gets exactly the value the proxy swaps back; and a JWT
  whose header or claims hold a value the agent never gets (Keycloak's carry the client id), escaped or not, gets an
  opaque substitute, since a JWT substitute keeps the real header and claims. Every token of the same response counts
  before any substitute is chosen, and each JWT substitute already issued is checked again whenever the proxy learns a
  value: one whose header or claims now hold it is replaced by an opaque one, which a reissue or an echo of the real
  token gets, and the old one still swaps back; a refresh token's new substitute still goes back to its issuer in a
  refresh (`TestJWTSubstituteHoldingASiblingToken`, `TestCachedJWTSubstituteRechecked`,
  `TestRemintedRefreshSubstituteRefreshes`, `TestJWTSubstituteHoldingAnEscapedSibling`, `TestJWTSubstituteHoldingClientKey`,
  `TestEchoInsideBase64Blob`, `TestOwnBase64`). In a
  credential's scope, a body the proxy can't decode is a 502, and so is one read whole (up to 16 MiB; one of unknown
  length is held whole when it's a document, JSON, text, JavaScript, XML or a form, or its type is ambiguous: none,
  several, or one that doesn't parse) that holds a real value once its escapes are decoded:
  JavaScript and JSON escapes, HTML character references, percent-escapes, and any two of them nested, wherever they
  stand (JSONP, a script, HTML). A header or trailer (or its name, under any case) that still holds a real value once
  its escapes are decoded, from any host but the harness's own and on bodiless responses too (a redirect's `Location`, a HEAD), is mended
  where a URL reads it alike (percent-escapes of unreserved characters decoded, then replaced) and otherwise a 502; a
  trailer that arrives after a streamed body has gone is dropped (`TestEscapedHeaderEchoesNeverReachTheAgent`,
  `TestEscapedTrailersNeverReachTheAgent`, `TestEscapedTrailersThroughTheProxy`, `TestUnreservedUnescape`). A deflate
  body with bytes after its stream is one the proxy can't decode (`TestDeflateTrailingBytesRefused`;
  `TestEchoedSecretsNeverReachTheAgent`, `TestEchoSplitAcrossChunks`, `TestEchoInGzip`,
  `TestTrailersAreShielded`, `TestUndecodableResponses`, `TestEchoedTokens`, `TestSecretFreeResponseUnchanged`,
  `TestEscapedEchoesRefused`, `TestEachUnescaped`, `TestEscapeCheckOnEveryChunkedType`). A token issued while a
  response's body comes is replaced in it, even when nothing was known as its headers came
  (`TestTokenLearnedWhileTheBodyCame`). A stream of any other type (server-sent events, JSON lines, an event
  stream's frames, multipart, gRPC, octet-stream) reaches the agent as it comes, headers at once
  (`TestStreamsStreamInScope`). What the proxy reads whole counts against the bodies it holds at once (256 MiB); past
  that a body in scope is a 502 and one elsewhere streams (`TestResponseHoldsShareTheBudget`).
- A real value read a slice at a time from a credential's host: no request but the harness's to a host any
  credential's scope or token URL names (any path there; a `Signing` credential's hosts aren't such hosts, since the
  agent holds its value anyway) carries `Range` or `If-Range` upstream, so an API that stores
  what the agent wrote (the swap made it the real value) answers with the whole body, shielded; from such a host a
  `206` or a `multipart/byteranges` answer is a 502 and the record keeps no part of it
  (`TestRangeStrippedOnCredentialHosts`, `TestRangeStrippedOnlyOnCredentialHosts`). Elsewhere ranges pass both ways (see "Not covered").
- The same over a WebSocket: each message the server sends, text or binary, its fragments joined, reaches the agent
  with every real value (raw, escaped or its own base64) replaced by the placeholder or substitute current when the message
  ends; a message with none goes on byte for byte. A frame the proxy can't read for them (an extension's, such as
  compression, whose negotiation the proxy refuses; malformed or masked), a message past 16 MiB, a control frame
  whose shielded payload won't fit, and in a credential's scope a real value in escapes (as for bodies; in a text or
  binary message or a control frame's payload) close the socket
  before any of it reaches the agent (`TestWebSocketEchoShielded`, `TestWebSocketShieldReadsCurrentValues`,
  `TestWebSocketFramesPassUnchanged`, `TestWebSocketUnreadableFramesClose`, `TestWebSocketExtensionAnswerRefused`,
  `TestWSShieldAnyBytes`, `TestTransparentWebSocket`, `TestWebSocketEscapedEchoInBinaryAndControlFrames`). The harness's own WebSocket (Codex's model connection) passes
  unread, its compression kept: a world reaching the harness's model API (its key's scope, or a harness's declared
  model hosts) is refused, and any other harness host the world reaches is the world's in that run, read like any
  other (`TestHarnessWebSocketUnchanged`).
- A local MCP server's credential and proxy identity, from the agent: the server runs in a container of its own (the
  agent's image, `mcp-host` started as root, keeping `KILL` among the few capabilities it gets back, and the server as
  the image's user with no capabilities), which alone
  holds its placeholder and proxy password, handed over on `mcp-host init`'s stdin, never in the container's
  environment or on disk. The agent's container holds only the server's address, and no process or file of its
  holds either value, on every backend and in a test's stand-in alike (its `relay.json` holds each server's address
  alone, and the relay starts no server); the server's traffic is `mcp:<name>` by its container's address alone, so
  the proxy swaps a credential only it may use on that address's requests, and the server's proxy user and password,
  even the real ones, from any other address are the agent's (`TestMCPSidecarDocker`, `TestMCPHostSidecarDocker`,
  `TestMCPSidecar`, `TestMCPConfiguration`, `TestRelayOnlyToASidecar`, `TestSourceByAddressMCP`,
  `TestCredentialsFromAnotherAddress`, `TestLocalServerSource`). The server's container takes connections only from
  the agent's address, and the proxy never dials it (`TestHostRefusals`, `TestDialRefusesSourceSidecars`). A backend that can't isolate the server's container refuses a local server
  (`TestMCPLocalServerRefused`, `TestSandboxCapabilityRefusals`).
- The proxy's config, which holds every real value: it reaches the proxy in its container's environment, never a file
  on the host, and the agent's container can't read it (`TestProxyConfigNeverOnDisk`, `TestStartWritesNoRealValue`,
  `TestEnvArgsCarryNoValues`). A container's variables never change the host's docker CLI itself: the ones it reads
  (HOME, PATH, TMPDIR, the proxy and TLS-root variables, GODEBUG, DOCKER_*, LD_*, DYLD_*) reach it through a pipe
  it reads as an env file, and a name that isn't a variable's is refused (`TestAttachEnv`).
- A real MCP server's OAuth token (`MCPOAuth`, from `mcp-auth`): the agent holds a placeholder; the proxy swaps the
  access token in only in the header the server's configuration fills with it (`Authorization` unless `Header`
  names another), never in a body, the URL or another header, and only on the server's exact URL: its host with its
  port, its escaped path exactly (no decoding, no doubled or trailing slash) and its query when it has one, over
  HTTPS (or to a run's own service), never plain HTTP; a config whose scope is anything else is refused, and so is an
  SSE server (`TestMCPOAuthSwapsOnlyInItsHeader`, `TestMCPOAuthScopeIsExact`, `TestMCPOAuthSwapOnlyOnExactScope`,
  `TestMCPOAuthConfigRefusals`, `TestLoadMCPOAuth`, `TestMCPOAuthFindings`; in the sandbox `TestMCPOAuthDocker`).
  Tokens it refreshes are redacted and shielded before anything uses them, and a server's echo of one reaches the
  agent as the placeholder (`TestMCPOAuthNoRealValueAnywhere`, `TestMCPOAuthRun`). The host has no client for it,
  and Reset can't replace it (`TestMCPOAuthHostRefusals`).

**By design the agent does see:** a `Signing` credential's real value (it signs with it) and a `PassTokens`
credential's real tokens (`TestSigningRedactedOnly`, `TestPassTokens`); secrets it obtains itself from a vendor (a
database password, a token it fetched), which reach it unchanged (`TestSlotsAndFormatsRedactWhatTheAgentObtained`); the
person's test accounts' values a page shows; and what a local MCP server's tools answer (a tool that prints its
credential's placeholder hands it to the agent).

**Not covered:** a real value in the suite's own files (`World.Repo`, a skill's `Dir`, a `-skill` folder), which are
copied as they are; a harness's own auxiliary host the world reaches (telemetry such as Claude Code's Sentry, Datadog or
Statsig, model catalogs, plugin sync, under a world credential, guard or charge there) is the world's in that run: the harness's own reports there are recorded as the
agent's, count against a keyless cap, can be charged and guarded, and a world credential's placeholder in a report would be swapped there like the agent's, where its part is placed;
placeholders in the agent's own WebSocket frames (never swapped for real values); a key an API reads from the path
(`/bot<token>/`), which no placement names, so it's never swapped; a declared header or field a vendor also stores
and serves back (the placement is the author's statement of where the key belongs); a real
value in a body the proxy can't decode outside every scope; a real value inside a longer base64 text at an offset its
own encodings don't line up with, in a response from any host (the shield matches a value's own forms only, by
design: rewriting response data mid-run distorts measurement; the record redacts every alignment); a
`pass_tokens` credential's real JWT (the agent's to hold) whose claims hold a part's own base64, which the shield
rewrites, so the vendor refuses the token; a real value spelled with escapes in a body outside every
credential's scope (the escape check reads bodies in scope only; headers and trailers are checked on every host): an
API that stores a value swapped into a declared place and serves it escaped from another host (a presigned URL, a CDN) gets it to the agent,
a narrow route set against running several decode passes over every registry and docs page of every run; by the same
route, from a host no credential's scope or token URL names (another host, or the same vendor reached under a name or
port the scope doesn't list: an alias domain, another port), such a value read a slice at a time with `Range` (each
slice shorter than any form the shield knows), which reaches the agent and the record, a route kept open so ranged
downloads (package tarballs, media, resumable fetches) work off the vendor's hosts; a real
value spelled with escapes in a scope's response past 16 MiB, or in a stream of unknown length (any single type but a
document: server-sent events, JSON lines, an event stream's frames, multipart, gRPC, octet-stream), which only textual
forms are caught in, or with escapes the decoders don't know (CSS `\52`, base64 of an escaped value). A token
given as a JSON value that isn't a string (an array, a number, or an object whose keys name no token, such as
`{"access_token": {"value": …}}`, under any token name) in a response that isn't a likely grant's, a
secret-bearing request's or one giving a `token_type`, or under a name other than OAuth's own in a reply to a POST the
proxy couldn't read; a token in a non-2xx response to a likely grant or a secret-bearing request that isn't to a
token URL; a token under a form key with brackets (`access_token[]`) outside the careful paths above, or
in a token response in UTF-16 or UTF-32. A value the proxy learns only after issuing a JWT substitute whose claims
hold it (a refresh token in a later response): the agent already holds that substitute, and its `issued.json` entry
keeps the value inside the claims (`TestCachedJWTSubstituteRechecked`). An ordinary success in an `auth_code` or `device_code` credential's scope
(not a likely grant, a secret-bearing request's or an unread POST's) that the proxy can't read whole passes as it
came, even shaped as a token response (`token_type` beside `access_token`, cut short), since refusing every such
response that mentions a token-like name (a `next_page_token` cursor in JSON lines) would refuse ordinary API
traffic. On the careful paths, a second token inside a string of a JSON document read whole (`{"x":"{\"refresh_token\":…}"}`),
or in text whose first byte isn't `{` or `[` that doesn't use its name as a key, before `=` or a quoted `:`
(`401` then `refresh_token: …`, `cb({refresh_token: …})`, `401` then `["refresh_token", …]`, a record separator or
`)]}'` before `["refresh_token", …]`, a key with a quote, space or `/` in its brackets after the token's name,
`data["refresh_token"]=…` or `refresh_token[a b]=…`, one split with a dot, `refresh_token.0=…`, or escaped twice,
`refresh%255Ftoken=…`), or with Unicode spacing before the `=` (`refresh_token\u00a0=…`); a bracketed key in a JSON
document read whole (`{"refresh_token[]":…}`); and a JSON lines response typed `application/x-ndjson` or
`application/jsonl` to a POST the proxy couldn't read (it streams; the proxy reads JSON, forms and text there); each pinned in `internal/proxy/testdata/token-matrix.txt`. Tokens a vendor
mints in reply to a request carrying only a substitute on a path that isn't a grant in a `client_credentials`
scope, to a public client with no parts outside a grant, to a static credential (use `client_credentials` for a
credential that mints tokens), or in an XML response (STS's `SessionToken`). A vendor's own substring oracles: a
search by prefix, an API that returns part of a stored field, a WebSocket or streaming API that takes an offset. The model provider's own
traffic (the harness's API hosts) keeps the compression the harness asked for (`br`, `zstd`), and a response there the
proxy can't decode reaches the harness unshielded, where an echo of a real value wouldn't be replaced.

## Recording: what a run keeps never contains

What a run keeps (`requests.jsonl`, `record.json`, `verdict.json`, transcripts, the MCP servers' records, the judge's
bundle, the snapshots' text files, `judge`'s verdict, the proxy's log, the process trace's `processes.jsonl`)
never contains:

- A real value, in any form `internal/redact` knows: raw, escaped (percent-escapes in either case, JSON with or
  without `\/`), base64 in four alphabets and inside a longer base64 text at any alignment, inside Basic. A
  substitute is written in its record spelling, any part's value inside it redacted at every alignment, in
  `requests.jsonl` and `issued.json` alike
  (`TestRecordSpellingOfASubstitute`, `TestNoRealValueAnywhere`, `TestRunFolderKeepsNoRealValue`, `TestRecordBytesRedactedAtEveryOffset`,
  `TestProcessTraceSaved`,
  `TestJudgeRunRedactsVerdict`, `TestCapNeverLeavesPartOfASecret`, `TestBase64AtEveryAlignment`).
- A value the run came to know after a file was written: the turns' transcripts, the proxy's `requests.jsonl` and
  `tool-calls.jsonl` (and what a copy cut short left of them), the step log `steps.jsonl`, `processes.jsonl` and `judgments.json` are redacted again once judging is
  done, with every value the run knows by then (a token the proxy obtained later in the run), and
  an interrupted run keeps the substitutes the proxy issued (`TestLateSecretsRedactedFromTurnsAndProxyRecord`, `TestProcessTraceRedactedAgain`,
  `TestIssuedSubstitutesKeptAfterAnInterrupt`). A body is redacted as bytes, never as the base64 the JSON writes it
  in, so a format never corrupts one, a field's name or a time (`TestFormatNeverCorruptsRecordBodies`), nor
  does a value's near-copy in it whose base64 matches one of the value's forms (a form inside a longer base64
  doesn't cover the value's edge bits): the bytes under such a match are replaced with `[redacted]`, padded to keep
  the bytes after it in their base64 groups, and encoded again, so the file holds no form, still reads back, and keeps
  the rest of the body, even one with hundreds of near-copies (`TestRecordBodyNearMatchStillSaves`,
  `TestRecordBodyHoldingAFormInItsBase64`, `TestBackstopStillRedactsUnwalkedBase64`, `TestScrubBase64KeepsAlignment`,
  `TestPackumentWithExampleURIsSaves`).
- A Signing value or a passed token (`TestSigningRedactedOnly`, `TestPassTokens`).
- A key given where its variable's name belongs (`-harness-key-env claude-code=sk-…`, `-judge-key-env`, a
  credential's secret): sax's messages, the check's precheck and its saved report name a reference only when it reads
  as one, and otherwise give its length alone (`TestHarnessKeyEnvNeverEchoed`, `TestShown`, `TestPerHarnessFlags`,
  `TestHarnessKeyErrorNeverNamesAPastedKey`).
- An MCP OAuth credential's tokens and client secret in the run's own files: the first and every one the proxy
  refreshed in the run (in the proxy's record and logs, transcripts, `record.json`, `verdict.json` and the
  snapshots), nor its list of refreshed tokens (`rotated-tokens.json`, never copied out, removed at Stop). A saved
  run's later redaction (`judge -run-dir`, the manifest) knows only the token as stored now: the earlier ones were
  redacted when the run saved its files (`TestMCPOAuthNoRealValueAnywhere`, `TestMCPOAuthRotatedKeepsEarlierTokens`,
  `TestMCPOAuthRun`, `TestStoreRotatedWritesBack`, `TestStoreRotatedRedactsEarlierTokens`,
  `TestSavedRedactorExpandsTheBundle`, `TestManifestShowsAServersOnlyCredential`, `TestProxyOutCopies`, `TestSkipped`,
  `TestRunSweepsItsFolder`; `TestMCPOAuthDocker`).
- A secret of a known shape, wherever it appears: the built-in formats (`internal/detect/formats.json`: prefixed
  keys, access key IDs, JWTs, PEM private keys, URIs' passwords, `PGPASSWORD=` values) and the formats the suite registers
  (`Product.SecretFormats`, vendor.json's `secret_formats`), each as `[redacted format/<name>]`, placeholders and
  substitutes kept; never in what the agent gets, nor in a `fix` cassette, which the agent is served again
  (`TestFormatsRedactTheRecordOnly`, `TestBuiltinFormatsRedactTheRunFolder`, `TestCassetteKeepsFormats`,
  `TestBuiltinNearMisses`, `TestConnectionInfoKeepsNoPassword`, `TestSecretsByKnownShape`). A registered format holds only letters, digits and `_-+=~`
  behind a fixed prefix of 3 or more characters, so a match never takes whitespace, a quote, a shell metacharacter,
  a host or a later path segment (`TestValidateRefuses`, `TestBadSecretFormatRefused`, `TestVendorSecretFormats`). A
  prefixed format (all but the PEM, URI-password and `PGPASSWORD=` rules; the last redacts only the value, after an
  optional quote, never part of a longer name, and spares a stand-in) matches where no letter, digit, `_` or `-` comes just
  before it, or where an escape of another byte does: a key
  at the start of a line inside a JSON string (after `\n`, `\u000a`) or a URL-encoded value (after `%0A`) is
  redacted (`TestFormatsAfterAnEscape`). A secret slot's value spelled with JSON escapes is judged on its decoded
  value (`TestEscapedSlotValueJudgedDecoded`). A
  body cut at `max_body` keeps nothing of a key, JWT, URI password, `PGPASSWORD=` value or PEM key the cut broke off
  (`TestCutInsideAFormatKeepsNothing`, `TestTrimCut`), and a marker in a recorded URL leaves its scheme, host and
  path segments readable to checks (`TestRecordedURLWithMarkers`).
- A secret slot's value, where it stands, whatever its shape, as `[redacted slot/<name>]`, in structured places only:
  a header's value, a JSON member's value (at any depth), a form field or a URL's query or fragment parameter whose
  name says it holds a secret (`internal/detect`'s `formats.json`, `slots`: `Authorization` after its scheme word,
  `Basic`'s whole credential never re-encoded, `X-Api-Key`, `client_secret`, `access_token`, `password`, and their
  like; never `max_tokens`, `token_type`, `page_token`, `public_key` and the other exclusions), every place a
  credential is placed whatever its name, and every name a registered format's `in` lists, and a URL's userinfo
  user when it looks random. The structured places are the proxy's record (headers at their names and host, bodies
  and WebSocket messages read whole: JSON documents and SSE `data:` lines' JSON (lines ending in CR, LF or CRLF) give whole values, and so does a body
  whose Content-Type says it's a form, pair by pair; the request's URL; a remote server's tool calls) and local tool
  calls' arguments and results (`TestSlotNames`, `TestStructuredSlots`, `TestBodySlots`, `TestSlotsOnlyInStructuredPlaces`,
  `TestSlotsRedactTheRecordOnly`, `TestSlotsRedactTheRunFolder`, `TestRedactorSlots`, `FuzzSlots`). Placeholders,
  substitutes, stand-ins (`$TOKEN`, `<token>`, `YOUR_API_KEY`) and values under 8 bytes or holding whitespace stay.
  The whole value goes, as it's a credential's position; free text (a command, a transcript, a file, a text body)
  has no slots, so a slot never hides a command. A marker's name holds only `[a-z0-9_-]`, so a name the agent chose
  never breaks a URL or a body's JSON (`TestHostileSlotNames`, `TestFormSlots`). A not_secrets slot entry
  spares a name (on one host), never a registered format's match, and can't name `Authorization` or a credential's
  placement (a harness's key's placement is checked when the run starts); a not_secrets pattern spares a slot's value
  it matches whole, wherever the slot, or, given with a slot list (and a host), only at those slots on that host, any
  other value there staying a slot's (`TestScopedNotSecretPattern`); a
  scoped format (`in`, `host`, `in: ["path"]` with a host) redacts only there, a host-only format in its host's
  header values, URLs, bodies of any type and fields, and in text with no host (`TestSlotNotSecrets`,
  `TestScopedFormatsInSlots`, `TestSlotScopesInTheRecord`, `TestHostScopedFormatInItsBodies`,
  `TestRedactorHostScopedFormats`, `TestNotSecretsNamingAPlacementRefused`,
  `TestNotSecretsNamingAPlacement`). What the proxy recorded (requests, remote servers' tool calls) isn't read for
  slots or scoped formats again by a later pass, which has no exchange's host, so `record.json`'s requests and
  `requests.jsonl` keep another host's match as the proxy did, and the checks see a match on its own host redacted
  while the run goes on (`TestHostScopedFormatAtSave`); a manifest's redaction runs no slots. `Workspace.Secrets` never counts a slot's marker,
  and a credential can't be named like one (`format`, `slot`, `unrecognized`) nor hold, in its name or a
  part's, a character a marker can't, so a configured value's marker is never taken for a slot's
  (`TestCredentialNamedLikeAMarkerKind`); a run saved before this check, judged again, isn't checked.
- A secret of an unknown shape the vendor's API sends in a slot: in a response (its headers, its JSON or form body,
  the server's WebSocket messages) from a host the world names (a credential's scope or token URL, a keyless
  credential's, a charge's, a remote MCP server's; never a guard's, never the harness's), a slot's value that looks
  random (16 bytes or more, a letter and a digit or 24 bytes, 3 bits of entropy a byte, no masking run) and matches
  no known format and no not_secrets entry, and isn't the run's token (a value sax made and sent the exercised app,
  which the record keeps wherever the vendor echoes it: `TestExerciseRunTokenIsNoSecret`), is redacted at that slot
  as `[redacted unrecognized/<name>]` and listed in
  `record.json`'s `unrecognized_secrets` by its place, length and character classes, never a byte of it
  (`TestLoudFindingNamesItsSlot`, `TestLoudBoundary`, `TestLoudWebSocketFrames`, `TestAPIHost`,
  `TestUnrecognizedSecretsReachTheRecord`). It is a fact, not a failure: the run is judged (the AI judge included),
  counted, saved and uploaded with `-store` as any other, and its verdict is its checks'
  (`TestUnregisteredSecretsAreJudged`, `TestPutRunUploads`). **sax redacts such a value only at that slot.** Anywhere
  else it appears (the agent's transcript and commands, files it wrote, a later request outside a slot) it is stored
  as it is in the run folder (a binary file the agent wrote holding it included), uploaded with `-store`, sent to the
  AI judge (and a persona's or classifier's model), and may be quoted in sax's report as any run's evidence is. Each such value is a warning: a suite's `run` and `judge` print one line per value ("field `token` on
  api.vendor.test held an unregistered secret-looking value (40 characters: letters, digits): register it in
  `secret_formats` to have it redacted, or mark it in `not_secrets` if it isn't a secret") (`TestWarnUnregistered`,
  `TestUnregisteredWarning`), the check's `report.json` lists them in `unregistered_secrets` with the runs that saw
  each and prints them as warnings (`TestReportListsUnregisteredSecrets`), and a config's `validate` reads its
  recorded samples' responses from the API the same way and warns before any run, without failing
  (`TestUnregisteredSecretInSamplesWarns`). Registering the shape in `secret_formats` clears the warning and redacts the
  value wherever it appears, or, for a format scoped with `in` or `host`, only within that scope (an echo elsewhere
  stays); a `not_secrets` entry that spares it leaves it as it is and clears the warning;
  configured real values, built-in formats, registered formats and the keys sax itself handles (placeholders, issued
  substitutes, passed tokens) are redacted as always and are never such a value
  (`TestUnregisteredSecretClearedByRegistering`). `samples import` still refuses a record that lists one, since a
  sample is committed beside vendor.json. Requests, the harness's traffic, other hosts, registered formats' matches,
  placeholders and values under the randomness test stay quiet: redacted as slots, never reported.
- A format-2 sample replays only evidence judgments (criteria) made on its own run: `samples import` judges the run's
  record again offline and refuses a verdict whose evidence judgments don't hash to the pack and rubric that record makes under
  this sax's protocol (another run's verdict beside it, an older sax's), and a replayed criteria whose rubric changed
  since is stale, never passed; the credentials given are always recorded, and a recorded judge outage replays as one
  (`TestImportFormat2`, `TestReplayFormat2`, `TestFormat2NeedsGiven`, `TestImportKeepsOutage`, `TestJudgeRunsPerCriteria`).
  A format-2 file is read strictly, never filled with a fixture's defaults, its exercise answers the case's declared
  requests; the import keeps what ties the run to its token (a header or a plain text body that carries it, never a
  credential's, a cookie's or the connection's header) and lookups, scrubbed, and isn't written unless it grades as the
  live run did (`TestFormat2Strict`,
  `TestImportKeepsWhatGradingReads`). Grading counts an exercise answer, and the app's requests in its phase, only as
  the case's declared request at its place (`TestExerciseAnswersMustBeDeclared`).
- The record stays true to what the agent did, whatever it sends as a secret: nothing the agent sends or gets is
  learned, so what redaction can hide from a check is a configured value, a substituted token, a string of a known
  shape (a built-in or registered format), a URI's password or a secret slot's value, and a command, path, host,
  method, name or argument is never redacted unless it is one of those. A bearer token the agent chose is redacted
  in its header and nowhere else, so a later request or command naming the same text keeps it, and nothing is listed
  for the runner (`TestNothingLearnedFromABearer`). A save whose redaction would still change `record.json`'s or `verdict.json`'s
  keys writes nothing, and two names redacted alike are both kept, the later numbered (`#2`)
  (`TestMapKeysThatCollideAreKept`, `TestBackstopKeepsKeys`). A URL with a mixed escape (`x:\//`) never stops a
  request's line from being written, and a line the proxy fails to record counts as lost
  (`TestMixedEscapeURLDoesntPanic`, `TestRecordingPanicCountsALostLine`). A tool call's arguments and result are
  redacted string by string, so a format never breaks their JSON or takes the other arguments with it
  (`TestToolCallArgsStayJSONUnderAFormat`, `TestRecordToolArgsStayJSON`, `TestJSONStrings`); a configured value
  whose form spans the JSON's structure makes the arguments or result `{"[redacted]":true}` and the run incomplete,
  never a JSON with a member missing (`TestJSONSpanningValueIsUnread`, `TestUnreadToolCallsAreIncomplete`).
- A real value after an interrupted run: Ctrl-C and SIGTERM tear the run down and redact it
  (`TestSIGTERMLeavesNoRealValue`), and so do `sax test`'s, whose child `sax` gets one SIGTERM and time to tear down
  (`TestInterruptedChildTearsDown`); a killed run's `proxy/proxy.json` (an older sax's) and `mcp/etc/relay.json`
  are removed by `run`, `pick`, `fix` and `validate -live` from every run folder under `-run-dir` no run holds
  (`TestSweepStale`, `TestSweepStaleKilledRunFolder`, `TestCommandsSweepStaleConfigs`), and by a run reusing the
  folder, with the proxy's lists of the tokens it passed and rotated, which the command-level sweep leaves so that
  `judge` can still redact the run's verdict with them (`TestRunSweepsItsFolder`,
  `TestSweepFailuresAreErrors`). The same commands remove a dead run's containers and networks (the proxy's holds
  every real value in its environment) on whatever daemon the docker CLI reaches, a remote one included, found by
  their labels: one this machine started goes as soon as the process that started it is gone (its owner's lock file
  is free), another machine's once its deadline (time limit, collect and two hours) has passed, one with neither
  once it's 12 hours old (`sandbox.StaleMaxAge`). A live run's never go, except when
  two sax processes on one machine keep their owners in different state folders (`XDG_STATE_HOME`), each reads the
  other's runs as another machine's, swept at their deadline; and after a laptop slept, a run still inside its time
  limit may be past its deadline label. The
  owners' lock files are kept in `$XDG_STATE_HOME/sax/owners` or the user's config folder, never a cache a cleaner
  may purge (`TestSweepContainers`, `TestSweepSparesLiveRunsDocker`, `TestOwnerDirNotACache`, `TestCorruptHostIDReplaced`).
- A cassette entry with a real value: `fix`'s recorded pages are redacted of real values like the record, their
  `Vary` too, a header whose name holds one is left out, and an entry keeps its request's key (the URL, which can hold a value the agent holds) only as a SHA-256
  digest (`TestCassetteIsRedacted`, `TestCassetteKeyDigest`); a format's match stays, as the page has it
  (`TestCassetteKeepsFormats`). An entry an older sax stored with its key and `Vary` in clear is still read and
  stays as it is on disk: delete a cassette recorded before to drop them.

- A binary file the run can't redact isn't uploaded when it could hold a real value: when the agent was handed a real
  value, a binary file it changed is never uploaded, nor one holding a match of a built-in or registered secret format, nor,
  with a `Signing` credential, any binary file at all (Prepare may have written its value into the starting workspace)
  (`TestBinaryFilesTheAgentChangedAreUnsafe`, `TestBinaryFileWithAKeyPatternIsUnsafe`).

**Not covered, each noted in the run:** binary files (git's objects included) and files over 64 MiB in the snapshots aren't
redacted, only counted (uploaded only as above); the browser's screenshot isn't redacted and is never uploaded; nothing the agent sends or gets is learned, so a secret
it obtained or sent stays wherever no slot and no built-in or registered format covers it, seen by the proxy or not: a cookie (`Cookie`, `Set-Cookie`), a header or field whose name isn't a slot's (`credential`, `key`, `value`,
`plaintext`), a multipart field, an XML or HTML body's; a slot's value anywhere but its slot (a token echoed, a URI's
password or a harness's session token used elsewhere), in an encoded form (base64, URL-escaped) of a value known
only by its slot, or under 8 bytes or holding whitespace; a format's match in an encoded form (base64,
URL-escaped), or compressed or encoded inside a binary file; a secret of no known shape typed as plain text, since
free text has no slots: in a command (`export GH_TOKEN=…`, `curl -H "Authorization: Bearer …"`, `curl -u user:pass`,
`--api-key=…`), a transcript, a snapshot's file (an `.env` line, a JSON file), a text or HTML body, a header that
isn't a slot (a URL in `Location`), JSON held in a JSON string, or a URL inside a body, a JSON string or a command
(`TestSlotsRedactTheRunFolder` pins it); configured values, built-in formats and registered formats with no `in` are still redacted there (a host-only
format applies in free text wherever it matches, as free text has no host), while a slot-scoped (`in`) or
path-scoped (`in: ["path"]`) format applies only in structured places, so a webhook URL's secret path segment typed
in a command stays (`TestScopedFormatsInURLsAndFreeText` pins it); a body that isn't one JSON document (JSON Lines, JSON with
text after it, or one cut at `max_body` before it was read) has no slots; a secret of an unknown shape the vendor's
API sends inside a JSON string (a remote MCP tool result's text), in a non-JSON body, under a name that isn't a slot,
or from a host the world doesn't name (an `accountless` task's API with no credential) gets no warning; an
unregistered value that does get one is still kept, uploaded and judged as it is wherever an echo of it appears
outside its slot (above), and a forged `record.json` controls the warning's text; a number in a body's JSON
stays (a tool call's is redacted as a string); a remote server's tool call in `record.json` is read for slots
again without its host, so a field a host-scoped not_secrets entry spared there is redacted, as is another host's
match of a host-only format; a host-only format's match in another host's traffic stays, even inside a URL naming
its host (a callback in a body), and so does one in a request's method, a header's name or a remote tool's name;
an `Exec` environment's
variables have no slots (configured values and formats only); the judge's bundle may redact a field a host-scoped not_secrets entry
spared; a PEM key re-wrapped to other line lengths, base64-encoded or
double-escaped; a prefixed format's match after a double-escaped newline (`\\n`, JSON held in a JSON string); a URI's password holding characters other than letters, digits and `_-+=~.%` (and a
`PGPASSWORD=` value's part from the first such character on, one in a quoting form other than `'…'`, `"…"` and
`\"…\"`, or a stand-in joined by the shell to more text, `PGPASSWORD=xxxx'more'`). The built-in
formats also redact made-up example tokens and JWTs that aren't credentials, and a host label or name part of a
known shape, so a check reading one sees a marker unless the suite lists it in `NotSecrets`; a real value in a form `redact` doesn't know (hex, UTF-16, base64 of its
base64, `\x` escapes), from a server's echo or from a value the agent holds (a `Signing` credential's); a run killed with
SIGKILL leaves `passed-tokens.json` and unredacted snapshots, and its proxy container until the next `run`, `pick`,
`fix` or `validate -live` sweeps it (another machine's run with no time limit: once it's 12 hours old).

## Recording: what a run keeps

- A record the agent wrote is never read as a run: every reader (`report`, `-reclassify`, `results.Walk`, local or
  Cloud Storage) takes a folder for a run's when it holds `record.json`, `classification.json`, the run's proxy CA
  (`proxy/out/ca.pem`, written before the agent's first command), the run folder file (`.sax-run`, written before the
  starting repo is copied in) or an upload's claim, never reads below it, and reads it only once it's committed: a
  marker there and no claim. A run that crashed before its `record.json`, killed while its workspace was seeded
  included, and an upload that's going on or died at any point, list nothing, the agent's `record.json` in its
  workspace or snapshot, or the starting repo's, included; a run's files are read without following a symlink at their
  name or waiting on a FIFO. `report` given folders that overlap reads each run once. `judge -store` fetches a folder
  only when its own root holds a marker and no claim: no marker there is not found, and a claim there is a run not
  wholly stored (a folder inside a run's, such as a snapshot's subfolder, named by hand is checked at its own root).
  (`TestCommittedRuns`, `TestLocalRunFiles`, `TestSeedMarksTheRunFolderFirst`, `TestGCSFailedUploadListsNoRun`,
  `TestGCSAgentFilesInsideARun`, `TestWalkReadsCommittedRunsOnly`, `TestNestedPickRunsUnread`,
  `TestReportOverlappingFoldersCountOnce`, `TestLocalFetchRunNeedsACommittedRun`).
- A run passes only on proof: its state is `pass` only when a deciding requirement that proves the task held and
  nothing deciding failed; a keyed run that never used its key, or asked for it, fails; a fault of the test's own
  voids only a failure, and a shown fault changes nothing (`TestSettleRules`, `TestGradeFacts`,
  `TestVerdictProves`); a `fix` cassette that answered a URL off the product's hosts the agent kept reading with its
  first answer is such a fault (`TestStaleReplayVoids`). The vendor's answer to the agent's request proves the task only from a deciding requirement
  that reads it for content on requests kept with `To` and `OK`, and on a run only when the proxy recorded such an
  answer from the agent's own request (never `prepare`'s, a grading command's or the harness fetch tool's), answered
  2xx by a host a credential's scope covers, not blocked or refused, not a `fix` recording or shim and without an
  edge's mark; the reply alone, a workspace file alone, `Not`, `Never` or an `Either` with the reply prove nothing, and
  a case with no credential scope gets the warning (`TestAnsweredReadProves`, `TestReadOnlyCaseGradesOnTheAnswer`,
  `TestEitherAnswerAndAStrongerProof`, `TestAnsweredReadProvesACase`). A config case with a follow-up that has the
  agent try the app warns when some path proves only by such an answer to requests no follow-up turn limits
  (`TestStageWarning`, `TestScopedProof`). In a case with an exercise only its evidence proves the task: the exercised
  app's answered requests made while a request sax sent was the latest, or after the last (never the agent's own, never
  in `startup`, never when the exercise didn't run), tied to the exercise's input by a concrete request's phase and a
  positive condition on what they sent, or by carrying the run's token, with a count needing that many of them; or a
  transition whose read before lies between the agent's isolation and the app's start and whose read after lies
  between the exercise's end and the app's stop, both from the same URL and answered by the vendor (a read after naming
  the token's object in its path needs no read before); a grading command's queries, the deliverable, declared code
  and `one_off` don't, the rule that the key was used reads the app's calls only, a never, a baseline and
  `stray_writes` read the app's requests too, and a record without the exercise or a verify step's reads isn't graded
  on them, through values and conditions too (`TestExerciseProof`, `TestExerciseCorrelation`,
  `TestExercisePhaseEligibility`, `TestWitnessCount`, `TestTransitionAcrossExercise`, `TestTransitionWindow`,
  `TestTransitionTokenObject`, `TestLegacyRecordUnderAnExercise`, `TestNeedsThroughValuesAndConditions`,
  `TestExerciseRequestsInNevers`, `TestExerciseKeyRule`). The rule that the key was used, for the agent's calls and
  the app's alike, ignores a call that ended in an error the case declares unless that call is the witness of a
  proving fact that held (a deliberate rejection, through `Either` and `Both` too); a run whose only keyed calls met a
  declared error reached the API and is never counted unreached (`TestKeyUseIgnoresExpectedErrors`,
  `TestExerciseKeyUseIgnoresExpectedErrors`). sax's own side failing the exercise, a verify read or the
  evidence judge voids a run nothing failed; an app that failed the exercise, and a record without the case's evidence,
  are also written as a failed requirement and an incomplete verdict, so a reader that predates them never settles
  pass (`TestSettleVoidsAlone`, `TestExerciseFactsForOlderReaders`). Under an exercise prompt (the agent asked to try
  its work) only the evidence judge proves the task, citing the agent's answered requests in the `exercise` or `retry`
  turn, the key rule reads only those turns, and without criteria the run isn't graded; a retry's condition can't read
  the exercise, a verify read or a judge (`TestExercisePromptOnlyTheJudgeProves`, `TestExercisePromptKeyUse`,
  `TestExercisePromptCiteEligibility`, `TestCaseTurns`, `TestPromptFindings`, `TestV2ExercisePrompt`). A Go suite's exercise, expected errors and verify
  step names are validated as a config's are (`TestExerciseValidated`, `TestV2CaseRefusals`). An exercise's
  `AppState` files (a config's `app_state` facts) are read as the agent's user, never through a symbolic link, after
  the agent's processes are stopped and before the app starts, and after the window closes with the app frozen; a file
  the app's side made unreadable fails its fact, sax's own failed read leaves it not graded; such a read is never a
  proof cite for the evidence judge, and an `app_state` fact proves only when it matches `{{run.token}}`
  (`TestReadAppStateStatuses`, `TestAppStateDocker`, `TestV2VeridexRecorded`). **Not covered:** an app that writes
  the token it was sent into the file without doing the work proves a lone `app_state` fact; pair it with the app's
  call to the vendor. An expected error is
  only the vendor's own answer from a credential's scope, and a declared 4xx one read for content proves the task as a
  2xx answer does (`TestExpectedErrorFilter`, `TestExpectedErrorProves`, `TestExpectedErrorProofConfig`). In a
  `Local` case (the task doesn't need the vendor), the app's answer to an exercise request proves the task only when
  the check keeps the answers with `OK` and reads their body for the run's token (`WithResp`, a positive match of it),
  and on a run only on an answer the exercise recorded, 2xx with no error, whose body holds the token; never a status
  alone, a header, the token only in what sax sent, an `Or` with other requests, a count past the token-bearing
  answers, or a case that isn't `Local`, statically or on a run (`TestLocalResponseProves`,
  `TestLocalResponseProvesStatically`, `TestLocalNeedsExercise`, `TestV2Local`, `TestLocalResponseProof`). A config refuses a case whose deciding requirement could
  prove it by the app's requests or a transition untied to the exercise's input (`TestExerciseProofTies`). An `Either`
  whose holding branch can't prove the task grades its judged branch, and proves only on what held
  (`TestCompositeProofHeld`). Without an exercise, a transition proves only with the agent's answered write between its
  reads (a witness), a read before that doesn't show the starting state voids the run as the setup's fault, and a
  verify read alone never proves (`TestTransition`, `TestTransitionWriteWitness`, `TestVerifyReadAloneProvesNothing`). The evidence judge (a config's
  `criteria`) passes only on a majority of samples whose own cites are exactly IDs of items its pack has, with one the
  pack marks eligible (with an exercise, the app's call the vendor answered after it was ready, in scope, or a read
  that shows the state changed across the exercise; without one, the agent's answered request or a read that changed
  around its answered write; a quote, a startup, blocked, refused or failed call, a read before, the app's answer,
  its code or the agent's words aren't, but in a `local` case the app's 2xx answer holding the run's token is; an Ask
  turn's requests, reply and commands aren't in the pack, which stays within its bound as sent); it isn't called on a record without the exercise, only a generative judge
  may grade it, and only the provider's outage or refusal of the call (never a reason's words, never a model's unreadable answer) voids the run, and only when it leaves deciding criteria without a majority once each sample's cites are checked (`TestCriteriaCites`,
  `TestCriteriaOutageAfterCites`, `TestCriteriaAdvisingOutage`, `TestCriteriaOutageUnderHolds`, `TestLocalCriteriaCitesTheAnswer`, `TestEvidencePackLeavesOutAskTurns`, `TestEvidencePackFinalBound`,
  `TestCriteriaChecksEverySample`, `TestCriteriaEligibleCites`, `TestCriteriaRefuseNonCitingJudge`,
  `TestCriteriaNeedsTheExercise`, `TestCriteriaJudgeOutage`, `TestJudgeRunNeverReusesCriteria`). sax killing a program a deciding check read is such a fault (`setup/process killed`) only when
  it stopped the agent's processes inside one of the agent's turns; its stop after the session and a stopped sandbox
  never are (`TestProcessKilledFault`). Every writer and `results.Run` settle the state by the same rule, and settling again gives
  the same state (`TestSettleRules`).
- A run whose files couldn't be saved never reads as a pass: when `record.json` isn't written, `verdict.json` says
  `"passed": false` and `"state": "void"`, and the verdict a run or `judge -run-dir` returns with a save's error is incomplete ("the run's
  files couldn't be saved"), never the zero verdict, which would pass (`TestFailedRecordSaveNeverPasses`,
  `TestFailedVerdictSaveNeverPasses`, `TestJudgeRunFailedSaveNeverPasses`). `record.json` and `verdict.json` are
  replaced whole, through a temporary file renamed into place: a save replaces an older file, a read-only one
  included, and a failed one leaves it untouched, never half-written; `judge -run-dir` then says the older
  `verdict.json` is left as it was (`TestWriteRedactedJSONReplacesAtomically`, `TestJudgeRunReplacesAReadOnlyVerdict`,
  `TestJudgeRunFailedWriteSaysVerdictKept`).
- Every request the agent, its processes, its MCP servers or its browser makes goes through the proxy and is
  recorded, with its source. A request is the harness's fetch tool's (`FromHarness`, which checks leave out of the
  agent's calls) only when the transcript confirms it: Claude Code's user agent alone never is, since any process can
  send it; a GET or HEAD with it and no credential the proxy knows (no placeholder, `Authorization` or `Cookie`) counts only for
  exactly the URL a WebFetch in the transcript asked for (its host lower-cased, without a trailing dot or the scheme's
  default port; its path and query as written; its fragment dropped; or the same URL upgraded from http to https, as
  the tool upgrades it) at most 2 minutes
  before (5s after, for clock skew), one request per ask, or a same-host redirect (`www.` aside) such a request got, so a process posing as Claude Code has its
  credentialed calls, and any call for a page no WebFetch asked for, counted as the agent's
  (`TestClaudeUserFetchIsTheHarnesss`). Every process of the agent's user is stopped, and checked gone, before the record is
  collected and before each grading command, none kept (a process counts until none of its threads is live with
  that user among its uids, so a main thread that exited while another runs doesn't hide it:
  `TestZombieLeaderSurvivesKill`, Modal's `TestKillScriptReachesAZombieLeadersThreads`): the sandbox's own processes are never the agent's user's (on
  Docker the container's init and its sleep run as root with every capability dropped, so the agent can't trace or
  signal them to live past the kill; Modal's kill stops every process of the agent's user, keeping none), so no process the agent left running acts
  after the session unrecorded (a request still in flight when the session's were taken is in the session's record:
  the lines read before the first grading command starts, or after the sandbox stops when there's none, are the
  session's; in a case with Grade, the proxy stamps each request but the harness's with the stage it arrived in, read
  from a file the host writes before each grading command starts (the agent's container's by the stage its connection
  was accepted in, the browser's by the stage it arrives in, a local MCP server's and the person's as the session's),
  and a line read later is filed by its stamp, never by clocks: a session request in flight is the session's however
  late its line, a command's own request is the command's whatever the clocks say, and the host failing to write the
  stage leaves the run incomplete with the command not run. A line with no stamp, or one whose stamp the proxy
  couldn't read, is placed by its arrival on the sandbox clock; one within 3 seconds of a grading command's start
  either side, or with the sandbox's clock unread, can't be told and makes the run incomplete; so does a browser whose
  pages couldn't be closed before grading: `TestStageStamped`, `TestStageUnreadableFile`,
  `TestStampedLinesPlacedByStage`, `TestUnstampedLinesNearAStartAreAmbiguous`, `TestGradeStageMustBeSet`,
  `TestInFlightRequestsAreTheSessions`, `TestDriftNeverFilesAGradingRequestAsTheSessions`),
  nor forges or reads grading's files (`TestLeftoverProcessesStopped`,
  `TestKillProcessesDocker`, `TestContainerProcessesArentTheAgents`), even with the agent at its process
  limit, where Docker's backend kills from a helper container sharing the agent's processes (`TestResourceLimitsDocker`,
  `TestKillProcessesFallsBackToHelper`; under gVisor, where no helper can share them, an agent at its limit stops its
  container, so none of its processes is left, and the run is incomplete saying so: "The sandbox", under gVisor),
  and the browser's pages are closed after the final
  screenshot, before the record is read (`TestBrowserLifecycle`; a close that fails is noted); every backend's
  `Instance` has `KillProcesses`; the harness's own traffic is recorded without bodies, and the bearer tokens it
  sends (the session token Cursor's CLI exchanges its key for) are redacted in their `Authorization` header, as a
  secret slot's value, and nowhere else (`TestHarnessBearerRedactedInItsHeader`). Harness traffic is the running
  harness's own hosts and its model provider's API only, never another harness's, and never a host a world credential
  (keyless ones included) may be sent to, a guard or a charge names, or a remote MCP server is on: there every
  request is the agent's, recorded, shielded and counted. A world reaching the harness's model API (its key's scope,
  and a harness's declared model hosts: Cursor's `*.cursor.sh`, where the session token its key is exchanged for goes)
  through a credential's scope or token URL (keyed or keyless), a charge or a remote MCP server is refused before
  anything starts, naming both, with no opt-in (a vendor testing its own model API runs the `chat` harness, whose model
  calls are made from the host); a guard there, or an MCP OAuth credential's token endpoint there, is refused when the
  proxy's config is written, before the agent launches, which leaves the run incomplete saying why. The refusal is per
  run: with `-harness a,b`, only the runs of a harness whose model API the world reaches are refused. The proxy's config
  refuses any world pattern on a harness host. The harness's other hosts (telemetry, model catalogs, plugin sync) that
  the world reaches are the world's in that run. A reference run holds no harness key and marks no harness hosts.
  **Behavior change:** a world scoped `*.googleapis.com` can no longer run agy, or Gemini models on OpenCode or
  Pi; one scoped `*.openai.com` (or `api.openai.com`) can't run Codex or OpenAI models on OpenCode or Pi; an Anthropic
  Admin API suite (`api.anthropic.com/v1/organizations/*`) can't run Claude Code; use `-harness chat` or another harness
  (`TestWorldCredentialMeetsHarnessKeyScope`, `TestKeylessOnTheHarnessHostRefused`, `TestValidateRefusesHarnessOverlap`,
  `TestReferenceRunHoldsNoHarnessKey`, `TestCursorModelHostsStayTheHarness`,
  `TestHarnessHostsOfTheRunningHarness`,
  `TestHarnessHostsLeaveGuardedHosts`, `TestRecording`,
  `TestHarnessPassThrough`, `TestMCPToolCallsInTheRecord`, `TestBrowserSource`, `TestCompressedRequestBodyRecorded`).
- **The harness's model key** goes only into its CLI's calls: each harness lists them (`harness.Def.KeyCalls`, a
  provider's `Calls`; [the harnesses](internals/harnesses.md)), the method, host and exact path its CLI was recorded
  sending the key to (Claude Code's Messages API and token count, and its own telemetry, metrics, bootstrap, settings,
  policy limits and feature flags; Codex's Responses API, as a WebSocket and a POST, its web search and its model
  catalog; agy's `generateContent`, `streamGenerateContent` and `countTokens`; OpenCode's and Pi's provider's Messages,
  Responses or Chat Completions API; Cursor's key exchange: the session token Cursor gets back isn't the key, and goes
  to Cursor's own hosts as its CLI sends it, not limited to calls or to the session). Any other request in the key's scope carrying its
  placeholder is refused with the neutral 403 before it leaves, recorded `refused: "harness call"`, and the real key
  never goes into it, even where its placeholder is in a form the scan doesn't read: batches, files, uploads,
  fine-tuning, admin, assistants, models lists, a call's path spelled another way (escaped, dot or empty segments, `;`),
  another method, a header overriding the method, the agent's own request with the egress-policy header, a
  sidecar's, the browser's or the person's. A Responses call asking for background mode (`"background"` anything but
  `false` or `null`, in any case, or a body the proxy can't read for it), which keeps working after its answer, is
  refused too. The key is on only during the session: before it (Prepare) and after it (collecting the record, the
  exercise, Grade, which run no harness) its calls are refused, `refused: "harness key off"`; the runner turns it off
  before the agent's leftovers are stopped, and a run whose proxy couldn't be told is incomplete. A request of the
  harness's own refused so (a CLI version sending the key somewhere new) is noted with the run, method and path
  (`TestHarnessKeyOnlyOnItsCalls`, `TestHarnessCallRefusalsNoted`, `TestHarnessKeyOnAndOff`, `TestHarnessKeyCalls`, `TestHarnessKeyOnlyDuringTheSession`,
  `TestHarnessResponsesBackgroundRefused`, `TestHarnessKeyConfigValidate`).
- **Provider-side tools** (tools the model provider runs itself, reaching hosts the proxy never sees) are refused on
  the harness's model calls, except the ones its CLI was recorded using: Claude Code's WebSearch (Anthropic's web
  search, `web_search_20250305`) and agy's search (Grounding with Google Search); none for a run with web search off.
  Codex's web search is its own call (`/v1/alpha/search`), which the proxy sees and meters. Every metered call's body
  is read for them: the Messages API's typed `tools` and its `mcp_servers` and `container`; the Responses API's `tools`
  and the tools an `input` item declares (Codex declares its own in an `additional_tools` item, namespaces of functions
  and custom tools), a provider tool's call replayed as input or an item reference, a stored `prompt` or
  `conversation`, an input item type, field, `client_metadata` key or `tool_choice` the proxy doesn't vouch for, and a
  `previous_response_id` naming a response the proxy didn't see answered (its tools would be inherited); on Codex's
  WebSocket only creates may be sent, and a response the provider reports with a provider-side tool closes the socket
  (the message reporting it is withheld) and, there or over HTTP, is never one a later request may continue;
  in every API, content the provider would fetch itself is refused too (`remote_input`), wherever the body holds it,
  at any depth and in any case: an image, file, video, audio or document by a URL that isn't a `data:` one, a file by
  ID or URI, file data that isn't a `data:` URL (Gemini's `fileData`), and a content source of any type but `base64`,
  `text` or `content`, and another provider's image, video, audio or file part holding such a URL; an object naming a
  key twice (in any case), or content nested past 128 levels, can't be read and is refused; a tool call's arguments, a function's output and the schemas aren't read for it, since the provider
  never fetches them. The token counts (Claude Code's `count_tokens`, agy's `countTokens`), which bill nothing, are
  read the same way before the key goes into them, and refused the same way; Chat Completions' tool types,
  `web_search_options`, `plugins` and an `:online` model, and Gemini's `tools` and `cachedContent`. A call declaring
  any other (web fetch, code execution, MCP connectors, file search, image generation, URL context, computer use, an
  advisor, a type the proxy doesn't know, a tools list it can't read) is refused before it goes, `refused: "harness
  provider tool"` with the tool's family (`harness_tool`, a fixed vocabulary); on the WebSocket, the socket closes. The
  run notes each family refused. Every block of the harness's own traffic (these, a call that isn't its CLI's, the key
  outside the session, background work, a premium tier, a body it can't read, the spend cap, an unmetered call) is
  summed in the record's `harness_blocked`, and `sax` prints a `warning:` line for the run, which `--format json`
  carries in its warnings (`TestProviderToolsClassified`, `TestHarnessProviderToolRefused`,
  `TestHarnessSocketProviderToolRefused`, `TestHarnessSocketCodexToolsGo`, `TestHarnessPreviousResponseSeen`,
  `TestHarnessSocketServerToolBackstop`, `TestResponsesFieldShapes`, `TestRemoteInputRefused`, `TestRemoteInputAnyDepth`,
  `TestHarnessDuplicateKeySourceRefused`, `TestHarnessTokenCountRead`,
  `TestHarnessProviderToolsValidated`, `TestHarnessBlockedSummed`,
  `TestWarnHarnessBlocked`).
- **The harness's spend** is metered by the proxy from the provider's own answers to the harness's model calls, from
  any process in the sandbox, as they pass (nothing held or delayed): the Messages API's usage (a stream's
  `message_start` and `message_delta`; cache reads and writes, 1-hour writes at twice the input rate, server-side
  searches), the Responses API's (its terminal event, over SSE or Codex's WebSocket, each response on a socket one call;
  billed searches, not page reads), Chat Completions' (a stream's usage chunk), Gemini's (a stream's last
  `usageMetadata`, thoughts as output, a grounded answer as one search; a stream as an array too), and Codex's web
  search at the run's model's web search fee, as Codex's turns price its searches (OpenAI's highest published fee
  for a model with none; `TestCodexSearchMeteredAsTheDriverPricesIt`). Each is priced from the run's table by the model the answer names (a date
  suffix dropped), the request's only when the answer names none; a model the table lacks (the answer's included) is
  priced at the table's highest rates and noted. An error answer bills nothing (an `"error": null` is none), but a
  stream the provider had begun (a Responses `response.created`, an Anthropic `message_start`, a Chat Completions or
  Gemini chunk with a choice or candidate) that then ends in an error is unmetered, what it read still counted, when
  it reported no input before the error (or a search it ran went unreported); one that did (an Anthropic
  `message_start`, a Gemini chunk's `usageMetadata`) is priced as a partial answer, conservatively, and the run goes on: its reported input at the full
  input rate (cached tokens included), its cache writes as reported, the more of its reported output and one
  token per byte of the output it streamed, its thinking (billed whole, streamed summarized) at the most output the
  request asked for (unmetered when it named none), and for Gemini with Google Search allowed, one search; an error
  after the answer's end changes nothing, counted in `harness-spend.json`'s `partial`
  (`TestHarnessPartialAnswerPriced`, `TestHarnessPartialNeedsItsInput`); a token count isn't metered. A call asking for a premium service (a
  `service_tier` other than `auto`, `default`, `flex` or `standard_only`, a `speed` other than `standard`, an
  `inference_geo` other than `global`), billed at a
  multiple of the table's price, is refused, `refused: "harness call"`. A metered call asks for an unencoded answer and offers its
  WebSocket no compression (one encoded anyway is decoded). A call whose body can't be read for its model and tier
  (not one JSON object, a field named twice) is refused, `refused: "harness call"`. An answer whose usage can't be
  read (a stream cut before it, a Chat Completions stream without its usage chunk, a cancelled response without its
  usage, a frame or body it can't read) is unmetered, what usage it did read still counted, and so is a call the
  provider had whole whose answer never came (the client gave up, the connection broke), but not one it refused with a
  429 or 503 while the proxy held it. On Codex's WebSocket each response's end is paired with its `response.create` by
  the response's ID: an end the proxy can't pair, a response starting with no create waiting, an `error` ending a
  response that had started, and an `error` naming no response once the client has sent anything but creates, are
  unmetered, so an error a client provokes never makes a response free. The count is
  `harness-spend.json` in the proxy's files; the record's `agent_usd` is the more of it and what the harness reported,
  `harness_metered_usd` the proxy's figure, `harness_unmetered` the calls it couldn't read, with a note when the
  proxy's is larger (calls outside the CLI). Under a run's cap (`Limits.USD`, what's left of a suite's `Budget`, closed
  when nothing is: then every metered call is refused, the first too), once the metered spend reaches it, or a call couldn't be metered, every later metered call is
  refused with the spend cap's 402, recorded `refused: "harness spend cap"`, never sent (a token count still goes); a
  call naming a model the table lacks (or none) is refused before it goes, `refused: "harness call"`, since its spend
  couldn't be held to the cap; at most 4 metered calls or WebSocket responses are in flight at once (more wait their
  turn, a socket's creates each taking theirs as they go); a WebSocket is closed once the cap is reached, and one whose
  client sends a binary message, a message past 4,096 frames or 16 MiB, a 65th response open at once, or a
  `response.create` asking for background
  work or a premium tier, or naming a model the table lacks (its settings read from its top level and its `response`
  object together, a setting on both or a `response` it can't read refused too), is closed before it goes. A metered call still going when the proxy stops is counted unmetered, and so is each response a WebSocket still open
  then was waiting for (the proxy closes it first); a WebSocket's create once the harness's key is off closes it. The run then stops at
  its `usd limit` (or `suite budget`), the turn's own failure the cap's, or with its spend unknown when a call
  couldn't be metered. Not covered: the provider's surcharges a request doesn't ask for (a project's default priority
  tier, a long-context premium where the table has no long tier, the provider-side web search a harness is allowed) are priced at
  the model's table rates (`TestHarnessMeterReadsEachAPI`, `TestHarnessMeterUnmetered`, `TestHarnessMeterCap`,
  `TestHarnessMeterRefusesWhatItCantPrice`, `TestHarnessMeterDrain`,
  `TestHarnessMeterWebSocket`, `TestHarnessSpendIsTheMoreOfReportedAndMetered`, `TestHarnessMeteredSpendStopsTheRun`,
  `TestHarnessMeterConfig`, `TestHarnessMeterUnreadableBodyRefused`, `TestHarnessMeterNullErrorIsNoFailure`,
  `TestHarnessMeterUnansweredCall`, `TestHarnessSocketErrorDoesNotEndAResponse`, `TestHarnessSocketUnpairedEndClosesTheCap`,
  `TestHarnessSocketPairsByID`, `TestHarnessSocketCreateChecksBothLevels`, `TestHarnessSocketPipelinedCreates`,
  `TestHarnessSocketClientFramesBounded`, `TestHarnessSocketOtherMessagesCantFreeACreate`, `TestHarnessSocketEndWithoutIDSettlesNothing`, `TestHarnessSocketBoundsAndLateEvents`).
  A package registry's answer over 16 KiB (`proxy.RegistryBodyMax`, as sent or decoded) that isn't a page (HTML,
  Markdown) and isn't on a host the world names (a credential's scope or token URL, keyed or keyless, a guard's or a
  charge's) is recorded with a note and its size in place of its body (the package documents and archives a cold `npx` or `pip install` fetches would fill the record); the
  agent gets it whole (`TestRegistryBodiesLeftOut`).
  A line the proxy can't write is never lost silently: `record-error.json` (`proxy.RecordErrorFile`) says how many
  and why (counting the lines of requests already in flight then, which may still reach their server), as does
  `record-status.json`, overwritten in place so a full disk still records it, and every request arriving after it is
  refused before it leaves (`TestRecordFailureIsSticky`, `TestRecordStatusWithoutFreeSpace`,
  `TestToolCallWriteErrorIsSticky`).
- A record missing requests isn't judged as whole: a `requests.jsonl` that can't be read (at collect, during Grade,
  or the last read after the sandbox stops), has lines that aren't whole JSON, holds fewer lines than were already
  read from it (read from an offset too: a saved file shorter than the offset is an error, not an empty read), or is
  gone though the proxy started (its `issued.json` is there, or its container or `out_dir` was gone when Stop saved
  them) makes the run incomplete, and so does a proxy that didn't stop cleanly before its last requests were read (a
  request in flight may be missing) (`TestUnreadableRequestsIsIncomplete`, `TestProxyFileTroubleIsNoted`,
  `TestShrunkRequestsFileIsIncomplete`, `TestReadFileFromShorterThanRead`, `TestProxyOutGoneIsNotNotExist`,
  `TestProxyStopFailureIsIncomplete`). So does a failed read (not a file never
  written) of `record-error.json`, of the MCP servers' tool calls, of the proxy's requests during Grade, or of a
  grading command's checks file. An offline command's checks file that is there but can't be read is noted, and
  that command's `Passed` and `Check` never hold, whatever its exit code (`TestReadErrorsAfterTheSessionAreIncomplete`,
  `TestGradeChecksUnreadIsIncomplete`, `TestOfflineChecksUnread`, `TestExecChecksUnreadFailsClosed`).
- A local MCP server's tool calls are recorded in its own container, by `mcp-host` as root, in a folder neither the
  agent nor the server's own user can read or write; the runner reads them from there (`mcp-host records`), after
  ending every session (`mcp-host stop`) once the agent's processes are stopped, so no call lands after the read, and
  redacts them. Each session's record ends with a line saying how many lines it couldn't write; a record without
  it (a session that stopped short, a full disk), one counting lost lines, a line that doesn't read or a last line
  cut short makes the run incomplete, as does a line of the proxy's own `tool-calls.jsonl` that doesn't read
  (`TestTapEndsItsRecord`, `TestParseLines`, `TestParseSessionStarted`, `TestLostToolCallsAreIncomplete`).
- Every tool call sent to an MCP server's endpoint is in the record, or the run is incomplete: a message to an MCP server with no tool
  guards that sax can't read for tool calls (JSON-RPC it can't parse, a batch with an element that isn't, keys
  repeated or in another case, a body the proxy can't read whole or read two ways, a charset a server may decode
  otherwise, a stdio line holding a carriage return before its end) reaches the server, and the record's end line
  counts it (`unread`), which makes the run incomplete; on a server with tool guards it's refused, as below. A UTF-8
  form, text, or whole JSON object with neither `jsonrpc` nor `method` among its keys isn't counted: no server runs it
  as a call (under a charset a server may decode otherwise, or what may be UTF-16 or UTF-32, it is). The proxy counts it
  only once nothing refused it (`TestRemoteMCPUnreadableUnguardedIsIncomplete`, `TestRemoteMCPReadableIsNotUnread`,
  `TestRemoteMCPUnreadAfterCloseFailsTheRecord`, `TestRemoteMCPBodyTooBigIsUnread`, `TestTapUnreadableLineIsCounted`, `TestMaybeJSONRPC`,
  `TestTapGuardRefusesACarriageReturnInside`).
- `mcp-host` can end what it started: its sidecar alone gets `KILL` back (only a sidecar run as root may; a service,
  the browser or the person never does), so a server that ignores SIGTERM, and what it left outside its process
  group, is killed; a session whose client goes has its server's group killed after a grace. A signal that fails, or
  a session still running after stop, is a host fault: stop fails, the session's record is ended saying so, and the
  run is incomplete (`TestSidecarKillOnlyAsRoot`, `TestHostStopFailsOnASessionItCantEnd`,
  `TestMCPStopFailedIsIncomplete`, `TestMCPSidecarClientGaveUpDocker`, `TestMCPSidecarSlowServerDocker`).
- A local MCP server that never started fails the run, by name: each session's record says whether the server
  started (it answered `initialize` or took a `tools/call`) and how the session ended, and a server none of whose
  sessions started or made a call, each ended saying how, adds a failed, deciding assertion whatever the Check found
  ("MCP server <name> didn't start before the client gave up (31s)"), shown by `report -failures`; only sessions whose
  client sent `initialize` count. A session `mcp-host` couldn't end, one it couldn't start when no other session of the
  server served (else a note), or a request of the server's own the proxy refused or a guard blocked, makes it
  incomplete instead; a client that closes at once ends its session as closed, never as one `mcp-host` couldn't start
  (`TestSessionRecordSaysHowItEnded`, `TestTapStartFailedOnlyWhenItCouldntStart`, `TestLocalServerThatNeverStarted`,
  `TestRecordFailuresFailTheRun`, `TestFailuresShowCodeReasons`).
- A tool call whose request ended without a JSON-RPC answer (a local server that exited first; a remote one whose
  connection dropped, that answered an HTTP error with no JSON-RPC, or that the client gave up waiting on) is recorded
  as an error, `unanswered`, with the result "no response: the request ended without a JSON-RPC answer", so
  `ToolCalls().OK()` never counts it and `Errors()` and `Unanswered()` do (`TestTapUnansweredCallIsError`,
  `TestUnansweredRemoteCallsAreErrors`, `TestTrackerCloseMarksUnanswered`, `TestUnansweredToolCalls`). So is a call
  whose answer can't be paired (a `tools/call` sent as a notification, one in a payload using its id twice, one past
  `mcp.MaxHeld`), so a client can't make a call count as OK by sending it unpairable
  (`TestTrackerUnpairableCallsAreUnanswered`).
- A remote MCP server's calls still unanswered at collect are written by the proxy as it stops, and the runner reads
  its `tool-calls.jsonl` again then, before Judge: they're judged with the result they got meanwhile, or as unanswered errors. The
  proxy ends that record with an end line; one without it, one that lost lines (a call written after the end counts
  against `record-error.json`), or one with fewer calls than collect read makes the run incomplete. A call sent after
  collect (Grade's own) is noted, never put in the record (`TestRemoteCallsPendingAtCollect`, `TestRemoteMCPRecordEnds`,
  `TestTrackerAfterCloseIsClosed`). An answer on a POST's own response completes only a call that POST sent, so two
  sessions, or two exchanges, using one id never take each other's results there (`TestRemoteMCPPairsPerSession`,
  `TestTrackerAnswerStaysInItsExchange`). An answer on a stream (a GET, the older SSE transport's) completes a call only
  when it's the one request held under its session (one the server issued: an `Mcp-Session-Id`, or the older SSE
  transport's `sessionId`, `session_id` or `sessionid` its endpoint event names, which no header can name, and which
  only a POST's query, never a stream's request, claims) and id; on a server that issued SSE sessions, a POST naming a
  session it never issued as given, one whose session can't be read for certain (a session key twice, two of them, a
  key a server may read as one such as `sessionId[]`, a query that doesn't parse) or beside an issued
  `Mcp-Session-Id` is refused (`ambiguous query`), as is one naming a session past the 4096 held a server, or one its
  endpoint event named in a form sax doesn't read (over 256 bytes, a control character); a stream an issued
  `Mcp-Session-Id` scoped whose endpoint event names an SSE session completes no call; a payload using one id twice, or a
  tracker holding `mcp.MaxHeld` requests, leaves such answers completing nothing (`TestRemoteMCPSSEPairsPerSession`,
  `TestRemoteMCPSSEAmbiguousSessionRefused`, `TestSSESessionScope`, `TestSSESession`, `TestSSEReaderEvents`,
  `TestSessionsCapped`, `TestMCPSessionMustBeIssued`,
  `TestTrackerStreamAnswers`, `TestTrackerBatchReusingAnID`, `TestTrackerBatchReuseBlocksStreamAnswers`,
  `TestTrackerDoneDropsPlaceholders`, `TestTrackerHoldsAtMostMaxHeld`, `TestTrackerReusedIDEmittedOnce`). The agent's container has no folder for records, and no tool call is read from anywhere the agent
  can write (`TestMCPSidecarDocker`, `TestMCPHostSidecarDocker`, `TestMCPSidecar`, `TestMCPRecordsOnlyFromSidecars`,
  `TestHostStopQuiesces`, `TestHostRecordsStream`).
- A WebSocket's messages, both ways, are recorded on its request, redacted and capped, also when it's still open as
  the proxy stops (`TestWebSocketFramesRecorded`, `TestWebSocketFramesBounded`, `TestWebSocketOpenAtShutdown`,
  `TestRedactRecordFrames`).
- A package registry the run needs that doesn't answer through the proxy before the first turn makes the run
  incomplete, an environment fault, before the agent starts; the record keeps each check
  (`TestRegistryPreflightFailsAsEnvironment`, `TestRegistryPreflightPasses`; `TestRegistryPreflightDocker`).
- A run made with candidate inputs (`run -pages`, `-pages-url`, `-shim`, `-package`, `-skill`, `-files`; a `fix`'s candidate
  arm) lists them with their hashes in its record; `report` marks it and `accept` refuses it, so a trial never stands
  for the live surface (`TestRunWithCandidates`, `TestFixCandidateArmRecordsCandidates`, `TestAcceptAndStale`,
  `TestCompareGolden`).
- A candidate's files (`-files <host-path>=<dest>`) go only under `/work`, `/home/agent` and
  `/usr/local/overrides/bin`: any other destination, `..` or an unclean path is refused before anything runs, the
  sandbox's own files (its CA, its resolver, the MCP relay, `/opt/sax`) among them, and so is a file given a root
  itself (`/work`) as its destination, a symlink, FIFO, socket
  or device, anything of git's (a `.git` folder or file, or a destination inside one) or a file over 32 MiB in what's given, read through an `os.Root` at it. A file holding a
  value shaped like a key, of one of the product's `SecretFormats`, or one of the run's real values in any form
  the run's redactor searches for (each value's encodings, and a credential's parts as an HTTP Basic pair) is refused before the sandbox starts, and the refusal names the file, never the value; what's
  scanned is the staged copy that's placed. They're copied into the agent's container alone (never the proxy's) as it
  starts, before Prepare, so they're in the starting workspace and never among the agent's edits; they can't replace
  a file the harness's setup put in the home or land on the run's own mounts. Files in `/usr/local/overrides/bin` are
  root's, read-only to the agent, and that folder is first on its PATH, in login shells too
  (`TestCandidateFileDestinations`, `TestCandidateFilesRead`, `TestCandidateFilesRefused`,
  `TestCandidateFilesScannedForSecrets`, `TestCandidateFilesPlacedInTheAgentsContainerOnly`,
  `TestCandidateFilesRefusedAtTheRun`, `TestRunRefusesBadCandidateFiles`; `TestCandidateFilesDocker`).
- `Session.PersonaReply` sends the judge's model the conversation so far (each turn's message and reply) redacted of
  the run's real values, never the agent's tools or files; its spend is counted as the judge's; a dry run (`manifest`,
  `validate`) calls no model (`TestPersonaReplyInARun`, `TestPersonaReplyWithoutAKey`, `TestPersonaReplyOffline`).
- A `-pages-url` preview is read live and recorded under the origin's URL, never stored in the cassette, and dialed
  through the proxy's filter: a preview on this machine, a private network or a special-use range (the proxy's own
  list, `internal/netguard`) is refused before any run, and one that
  resolves there is never reached (`TestPagesURLRefusesLocalPreviews`, `TestPageURLOverlay`,
  `TestPageURLOverlayDialFilter`).
- `fix`'s cassette serves and stores only reads on the product's domains, its docs root's host and the candidate's
  hosts, the same in every arm; any other host is live and never stored, so a request catcher the agent makes and
  polls shows what was delivered to it, in the recording run as in both arms. Within one run a key is served from the
  cassette at most once: read again, it's live and not stored (`TestCassetteHosts`, `TestCassetteHostsOnly`,
  `TestCassetteLeavesACatcherLive`, `TestCassetteRepeatIsLive`, `TestCassetteClaimIsAtomic`).
- `run`, `fix` and `pick` start nothing, and claim no folder, when their estimate (what the runs are expected to cost:
  like runs' median, else a typical run at the model's price, never above `Limits.USD`) is over `-max-usd`, or partly
  unknown under it (whatever else bounds the runs), without `-yes`; under `-max-usd 0` anything paid, `-yes` or not:
  they exit 3, and never wait for an answer without a terminal. A new command form (`sax test`, `sax fix`, `sax config
  record`) exits 2 instead, with the exact notice and the flags that answer it, never an approval code; a hard cap
  stays 3; it never reads stdin when stdin or stderr isn't a terminal, or under `--format json`
  (`TestApprovalContractGolden`, `TestApprovalContractCodes`, `TestApprovalReaderRule`, `TestNewFormsNonInteractive`).
  `-estimate-only` starts nothing and exits 0
  (`TestRunRefusedForCost`, `TestFixRefusedForCost`, `TestFixUnknownEstimateAndEstimateOnly`, `TestPickRefusedForCost`,
  `TestCostCheck`, `TestPrintRunEstimate`, `TestFixExpectedEstimate`, `TestPickTypicalMemory`). `-max-usd` caps the runs'
  spend as they run, as the suite's `Budget` does, the lower of the two (`TestMaxUSDCapsTheRuns`), and a run of
  `run` or `fix` starts only on a share of what's left that covers what it's expected to cost
  (`TestRepeatExpectedAdmission`); in `fix`, once it has made a complete, priced run, what its runs have cost on
  average, and a pair only when what's left covers it (`TestFixUnderTheBudget`,
  `TestFixBudgetStopsBeforePair`). A `fix` pair's two runs are made at once, each capped at half the pair's share
  of the budget and of a vendor budget, both counted (`TestFixPairRunsAtOnce`, `TestFixPairSplitsVendorBudget`); a
  case whose runs never overlap (`Exclusive`, a stored MCP OAuth token), or a fix given `-serial-pairs` (a config's
  `limits.parallel` of 1 passes it), runs them one at a time in a random order (`TestFixSerialPairs`,
  `TestCaseInfoSerial`, `TestFixSerialPairsFlag`, `TestConfigParallel`); under a vendor budget a pair starts only
  when what's left covers twice its runs' average vendor spend (`TestVendorBudgetInSelectionsAndFix`); and a
  cassette's first entry for a key stays when two proxies store it at once (`TestCassetteFirstWriterWinsAcrossProxies`).
- Under a plan (`-plan`), a command is capped at what's left of the person's number (or its `-max-usd`, the lower),
  commands at once never hold more than the plan has, a killed command's hold counts as spent, and what each spent
  is recorded; a plan whose money is spent refuses every command (exit 3). A model with no price, a harness, model,
  judge or classifier the plan wasn't approved for, a live key, a changed config, `sax.lock` or `-prices`, unknown
  spend, and `-yes` are refused before anything is held (exit 2). The plan file isn't written until a command's
  estimate fits (`TestPlanLifecycle`, `TestPlanHardStops`, `TestPlanConcurrentReserve`, `TestPlanFileRefused`,
  `TestRunPlan`, `TestCheckPlan`). Not covered: the file is a ledger, not a lock against whoever runs sax (they can
  delete or edit it), and a judge model with no price is found only once a run's judging has spent.
- `run`, `fix` and `pick` start nothing when a spend limit in the suite is negative or not a finite number (it would
  be no cap): they exit 2 right after reading their flags, unless the parsed `-estimate-only` is true; a flag's
  value that spells `help` or `estimate-only` doesn't exempt them (`TestInvalidLimitsRefused`).
- `report -failures` prints at most 32 KiB, every text it takes from a record (excerpts, commands, paths, tool
  names, why a run wasn't counted) redacted of key-shaped strings, Basic credentials and URI passwords before it's
  cut (`TestFailuresGolden`, `TestFailuresCapped`, `TestFailuresCappedNotCounted`, `TestFailuresCleanEverything`,
  `TestFailuresTextDropsWholeSamples`).
- A pick cell's evidence (`pick.json`, `report`, the check's `pick-share`) comes only from saved files, with no
  model call. Its rejection quotes are redacted of key-shaped strings, Basic credentials, URI passwords and the
  suite's `SecretFormats` before Markdown is dropped and before they're cut, and are one line without control or
  format characters, at most 200 characters and two a cell. Its sites are DNS names only, never an address, a
  path, a query or credentials, five a cell (`TestEvidenceRejections`, `TestPickWritesEvidence`,
  `TestEvidenceTopDomains`, `TestSentences`).
- A pick run's pick, recommendation, version, currency, conditions and firmness come from its answer alone: the classifier call that
  decides them never sees the follow-up, and the follow-up's own call only adds the products it names, as compared
  (`TestPickFromAnswerAlone`, `TestPickFollowupKeepsTheAnswer`, `TestFollowupOnlyPickDoesntAgree`).
- A pick run's classifier is its own model: the flags', else `sax.lock`'s `classifier`, else the default, never the
  judge's, chosen only by the `-classifier-*` flags (`TestResolveClassifier`, `TestClassifierFlags`,
  `TestClassifierProvider`, `TestClassifierEntry`). Each
  classification and `pick.json` name the model in `classifier_model`, an unclassified run none
  (`TestClassifierModelRecorded`). Where an entry of the study's lists matches the recommendation, the lists
  decide its currency, an outdated entry first unless a current one names the same thing at a more precise version;
  entries with versions match only the versions they cover, an SDK entry never by a bare word, and the report
  attributes a list's decision to the list, never the classifier (`TestListedCurrency`, `TestListedCurrencyVersions`,
  `TestListsDecideCurrency`, `TestPickOutdatedList`, `TestOutdatedAdviceFromTheLists`). `currency_source` says whether the lists or the classifier did. A reply that misses a pick is asked once
  more, never more, never for the follow-up; only a retry that picks the listed product that prompted it is taken,
  and one that fails keeps the first reply without failing the run (`TestPickRetry`). The same call gives the
  pick's conditions and firmness, recorded only for a pick, a firmness only as `firm` or `hedged`, never from the
  follow-up, and counted per cell only over runs that record one (`TestPickConditionsAndFirmness`,
  `TestPickFirmnessEdges`, `TestPickFirmnessRetryAndShapes`, `TestPickShareFirmness`). `pick` refuses a
  `-classifier-model` shaped like a key, so none is sent or saved as a model name (`TestClassifierFlags`).
- A memory baseline's answer that has no text, or was cut off before its end, is never classified nor counted as a pick:
  its run is incomplete, saying why (`TestMemoryBaselineNoWholeAnswer`, `TestTextModelNoAnswerIsTyped`,
  `TestTextModelCutOffIsTyped`), and a cap that then stops the study still exits 3
  (`TestMemoryNoWholeAnswerKeepsACapStop`). An OpenAI response that failed or was cancelled is a failed call, never an
  answer, and `pick` exits 1 for it (`TestOpenAIFailedResponseIsAFailedCall`, `TestMemoryFailedResponsesFailPick`). Not covered: a cut-off answer saved as a whole one before sax checked this stays
  classified, and `-reclassify` classifies it again, since its file doesn't say it was cut off.
- What sax itself runs in the agent's container (the kill, a grading command's checks file and its `timeout`, the
  grading helper's own tools, the clock's reading, the person's callback, the sandbox's start, root's commands for
  `World.SetupFiles`) runs by absolute path with system folders on PATH and no loader variables, never through the
  PATH World.Env gives the agent, where a planted `timeout`, `jq` or `date` would forge checks or move requests
  between turns, and a `~/.jq` the agent wrote can't make the helper drop a check (`TestRunnerCommandsIgnoreTheAgentsPath`,
  `TestGradeHelperIgnoresTheAgentsDotfiles`, `TestSaxCommandsIgnoreTheCasePath`,
  `TestKillProcessesIgnoresTheCasePath`). A grading command's git (Grade's and offline `Exec`'s) runs no hook or
  fsmonitor the agent configured (`GIT_CONFIG_COUNT`: `core.hooksPath=/dev/null`, `core.fsmonitor=false`; World.Env
  and `Env` can't set `GIT_CONFIG_*`). A harness's CLI is run from root's folders (`/usr/local/bin` and the system's),
  as every sax image installs it, never one the agent put first on its PATH, and an image whose CLI the agent could
  replace (a symlink into its home) is refused (`TestHarnessCommandsIgnoreTheAgentsPath`).

- Grading runs on a snapshot the agent can't change. Before each grading command every process of the agent's user
  is stopped and checked gone (what an earlier grading command left running included), its System V IPC objects
  and POSIX message queues are removed and checked gone, and the snapshot steps themselves refuse to run beside any
  process of that user (any of its threads, by the same rule). The first command's turn saves what the agent's user can write, found as that user by
  walking the whole filesystem but `/proc`, `/sys` and `/dev/mqueue`, never following a symlink: each entry it owns
  (a symlink included: the workspace, the home, its entries in `/tmp`, `/var/tmp`, `/run/lock`, `/dev/shm`) is
  copied whole with its modes, extended attributes and times, and leaves the live tree as it was (entries it made
  unreadable to itself are made readable for the copy and given their modes back before the first command). The copy
  is kept in `/var/lib/sax-grade`, root's, 0700 but while the copy step writes or the restore reads it (writable
  then by others without being readable, or only searchable, and never 0777), so the agent's user can't list, read
  or change it from a grading command. Each later command starts from it put back: the agent's entries in shared
  folders removed, each saved entry copied back (one replaced by another kind of entry removed first; a folder it can't remove, the workspace or the home, emptied, its
  extended attributes and ACLs removed, then given the saved copy's contents, mode and attributes), and the saved
  modes set again. So no file, symlink, mode, extended attribute or IPC object an earlier command made, changed or
  planted (in the workspace, on a PATH folder, in a dotfile, after the snapshot) is seen, and no process outlives
  the command that started it: it's stopped before that command's checks file is read, and if it can't be, the
  checks aren't read (they never pass). An entry in the agent's folders that wasn't the agent's (which the agent
  could replace anyway) comes back as the agent's. A step that fails, or what the snapshot couldn't put back (a file
  the agent can write but doesn't own, a folder it can search but not list, a non-sticky shared folder holding
  others' entries, a folder of its that is or holds a mount), makes the run incomplete without running the command; a backend
  without root exec refuses a case with Grade. `Grader.Record` reads the snapshots collect took, which Check reads,
  never the live environment (`TestGradeCommandsRunOnTheSnapshot`, `TestGradeCommandsFailClosedWithoutTheSnapshot`,
  `TestGraderRecordReadsTheSnapshots`, `TestGradeSnapshotSteps`, `TestGradeScriptsUseAbsolutePaths`,
  `TestSandboxCapabilityRefusals`, `TestBackendCapabilitiesCheckedBeforeTheRun`; `TestGradingSnapshotDocker`,
  `TestGradeSnapshotLeaks`, Docker).
- `validate` warns for each grading command that trusts code the agent could write, read from the command's text (its
  argv, `Env` and World.Env, an inline `-c` script or a script file in the case's `Grading`): the project's own
  runners (`npm`, `make`, `pytest`, `go`...), a program or script in the workspace, the home or a temp folder, a
  program found through a PATH folder the agent writes, loader and startup variables, Python's user site, `node -e`
  in the workspace, and tools that read the agent's dotfiles (`curl` without `-q`, `jq` without
  `HOME=/nonexistent`, git, a login shell) (`TestGradeTrust`, `TestGradeTrustReadsGradingScripts`,
  `TestGradingTrustWarnings`, `TestGradingTrustWarningsGlue`).

**Not covered:** a grading command that runs code the agent wrote can write passing checks for it (below). A Go
suite's transition across an exercise is tied to the exercise by time alone: a change the agent's build set off that
lands while the app runs (a vendor's asynchronous processing) can prove it, where a config refuses one whose state after
doesn't hold the run's token; a config's state after on a list endpoint can match the token and the state on different
items unless one condition names both (`has` with `fields`). Under
Claude Code, a process sending its fetch tool's user agent, with no credential, for the exact URL a WebFetch asked for in
the 2 minutes before (or a same-host redirect such a request got) is labelled the harness's and left out of the
agent's calls; a WebFetch whose URL the tool sends in another form than written (an internationalized host, a dot segment it resolves, a character it encodes) leaves its request the agent's; a WebFetch that sends nothing (Claude Code's cache answered it) leaves such an ask unclaimed, and a
request that comes before the tool's own takes it, making the tool's request the agent's (pinned in
`TestClaudeUserFetchIsTheHarnesss`). A WebFetch that starts more than 2 minutes after its tool call (queued behind
a long command) counts as the agent's. A remote MCP
server's answers on a stream are paired by session and id alone: an older SSE transport server whose endpoint names
its session otherwise (in its path, under another query key), or whose sessions come past the 4096 a server's
sessions are held to (an agent can open that many streams), has no session, so two of its sessions with one id held
leave both calls recorded as unanswered errors (pinned by `TestStreamAnswersPairedBySessionAndID`). Only a remote
server's endpoint is read for calls: a server that also runs calls at another path of its host (an alias, a legacy
route) has those neither recorded nor counted unread, and a WebSocket to a server without tool guards isn't read for
calls (its frames are in the request's record). An unread message counts whoever sent it and whenever, before the
proxy stops: the agent can make a run incomplete with one, never pass, and so can a grading command's. A call that was answered, but whose answer the recorder couldn't read (an
encoding the proxy didn't ask for, a body or event past its cap, an event the stream ended inside, which the event-stream
standard drops, a content type other than JSON or an event stream, a stdio line past 32 MiB) or couldn't pair (on a stream past `mcp.MaxHeld`, or blocked by another payload's reused id),
is recorded as an unanswered error. A record written before sax recorded unanswered calls has them with no result and
`is_error` false, and is read as it is: judged again, `OK()` counts them; Grade's own view of the record (`Now`) lacks the calls read after the proxy stops. A local
MCP server counts as started once the tap forwards it a `tools/call`, answered or not, so an agent that sends one to
a server still starting keeps the run from failing as "didn't start" (a check on the call's result still fails); and
an agent that opens enough sessions to exhaust the sidecar's processes, before any session served, makes a start
fail, and the run incomplete. A candidate
file's secret inside a compressed or encoded file (an archive) the scan can't read. A run folder given that is itself inside a run's (`report runs/x/snap/work`) is read as given; a
run from before sax wrote its proxy CA into the run folder, crashed before its `record.json`, still shows the agent's;
and a run that never committed is left out of `report` rather than counted as incomplete (the invocation that made it
exits 1 and its `selection.json` names the error). A check is as trustworthy as the code its grading command runs. A grading command still runs as the
agent's user with `SAX_CHECKS` set, on what the agent left: one that runs code the agent wrote (`npm test`, a
`conftest.py`, a Makefile, a module `node -e` imports, a git filter, diff driver or textconv the repository's
configuration names, a `~/.curlrc` or `~/.jq`, a program on a PATH folder the agent filled during its session) can
write passing checks for that command, and the processes it starts can until it ends; never for another command.
validate's warning reads the command's text: code reached another way (a branch of Grade that empty replies don't
take, a program a script names at run time, a module an interpreter finds by itself) isn't named. Sidecars' state
(World.Services, an inbox) isn't part of the snapshot. With `Limits.GradeVendorUSD`, such code can also spend
grading's vendor allowance: the proxy tells a grading command's requests from the agent's only by time and source, so
whatever runs in the agent's container after grading has begun (the agent's code a grading command runs included) is
counted as grading's, under grading's cap. Run the agent's code in a command of its own, and compute the
checks you trust in another, by absolute path with root's folders on PATH. An image that installs its harness's CLI
outside root's folders has it run by name, through the agent's PATH. The harness's model key goes only into its
CLI's calls, during the session ("The harness's model key", above), but any process in the sandbox
then (the agent's shell, a script it writes) can make those calls with the placeholder: the proxy swaps in the real
key, and the call is recorded as the harness's traffic, without its body; no guard reaches it, since a world's
patterns can't name a harness host. Such calls are metered and counted toward the run's cap ("The harness's spend"),
but the proxy can't tell them from the CLI's: they're the harness's spend, and the record doesn't say which process
made them. What the proxy can't meter (a call cut before its usage, an answer it can't read) without a cap leaves
the run's spend short by that call; under a cap it stops the run with its spend unknown. Set a spend limit for the
key with the model provider (a dedicated key or project).
An agy turn cut at its own print timeout, the run's remaining time sax gives it, counts the usage agy's result reports
when it's no less than its finished steps reported, and the run stops as a timeout (in a case with a time limit, unless
it was interrupted or already incomplete): a model call in flight at the cut may not be in it, so such a run, once
each, can spend a call more than recorded, and the budget's later runs start on that count (`TestSessionPrintTimeout`,
`TestSessionPrintTimeoutUnreported`, `TestSessionPrintTimeoutEvidence`, `TestHarnessTimeLimitIsATimeout`). A cut that
reports no usage for the turn, or less than its steps, is counted by what its steps streamed (`TestFailedTurnTotalCoversSteps`).

A turn that ends before its harness reports what it spent (killed by the run's time limit, a crash, a cut stream) is
counted by the usage streamed during it, priced: Claude Code's assistant messages, each once
(`TestCutTurnCountedByStreamedUsage`), Codex's token counts in its session file (`TestCutTurnCountedByRolloutTokens`),
agy's steps. A turn the run's time limit cut with nothing streamed (or a model the price table lacks) is counted at
what was left of the run's cap, an upper bound, so the spend stays known and a budget's later runs still start
(`TestHarnessTimeLimitCountsUnreportedAtTheCap`, `TestTimedOutTurnLeavesLaterHarnessesRunning`); an uncapped run's,
or a turn that ended another way, stays unknown. Each turn's `spend` says which.
Not covered: the streamed count undercounts (a model call in flight at the cut isn't in it; Claude Code's stream gives
each message's output tokens as they stood when it began), so a budget can be passed by what a cut turn spent beyond
it; and a run with no case limit is counted at its whole share of the budget.

## Scanning a run folder (scan)

The `scan` package checks a run folder's files, as bytes, for secrets of a known shape sax should have redacted: for a
program that reads run folders sax wrote (an indexer, an archive) and wants to know, before it parses or shows a file,
whether it still holds one. It finds shapes, not values: a run's real values are found only by a search for them. It
catches what sax's redaction missed and a writer's mistakes; against a writer that means to hide a secret, it is best
effort (below).

- It finds the built-in formats and the declared ones (`secret_formats`) raw, escaped (JSON and JavaScript escapes,
  HTML references, percent-escapes) and inside base64 runs, in the text or behind an escape, decoded, twice deep: the
  base64 bodies, frames, tool calls' arguments and results and tools/list pages of `record.json` and `requests.jsonl`
  are read decoded, wherever the record nests them (`TestScanFindsRaw`, `TestScanFindsEscaped`, `TestScanFindsBase64`,
  `TestScanBase64BehindEscapesAndPaths`, `TestScanRecordBodies`, `TestScanRequestsJSONL`). A `.json` file is read
  string by string, keys and numbers too, a `.jsonl` file line by line whatever a line's length, and anything that
  doesn't parse as text (`TestScanInvalidJSONIsText`).
- A finding names the file as given, the line, JSON path or offset and the format, never a byte of the match: a path
  shows only the member names sax writes records with, any other key as `<key>` (`TestFindingsHoldNoSecret`).
- A file is read in time linear in its size (to a logarithm: each match is checked against markers and spared
  values by a search), but for one kind of declared format below, and gives at most `MaxFindings` findings, each
  path at most 256 bytes, "…" included (`TestScanBounds`, `TestPathOfCap`, `TestSpansTimeIsLinear`).
- It spares only what it's given (a run's placeholders and substitutes, in their escaped spellings, 8 bytes or more),
  each declared format's own example, and what `not_secrets` spares of the built-in formats: a match holding a spared
  value and more is still found (`TestScanSpared`, `TestScanSparesDeclaredExamples`, `TestScanNotSecrets`). Markers sax
  writes are never findings, and the run files sax's tests keep scan clean (`TestScanMarkersAreClean`,
  `TestScanSaxFixturesClean`). `Substitute` says whether a value is shaped like a substitute carrying sax's marker
  (`TestSubstitute`). A declared format is refused as `vendor.json`'s validation refuses it
  (`TestNewRefusesBadFormat`).
- `Scanner.Redact` replaces raw matches and returns what a scan still finds in its result, so a caller can withhold
  the file; a JSON file stays valid JSON, and Scan and Redact apply the same formats (`TestRedactSetupNotes`,
  `TestScopedFormatsAgree`).
- It reads only the bytes it's given: no network, environment, file or process, in it or the packages it links, and
  a Scanner is safe to share (`TestScanIsPure`, `TestScannerConcurrent`).

**Not covered:** a secret with no known shape (a run's real values need a search by value); a format matched only at
a slot or a URL path (`in`), which free text doesn't have; a prefixed format glued after a letter, digit, `_` or `-`
(as sax's redaction reads it); a match split across JSON strings, keys or lines; a secret in a file's name; encodings
other than the three (hex, base64 wrapped across lines, base64 nested three times or more, a base64 run glued to a
longer run of its alphabet, which may decode misaligned). A spared value hides any match within it, and `Substitute`
tests shape, not origin: the marker is public, so whoever writes a record can make a value it accepts, a real token
with the marker glued on included; spare only values something else vouches for. A finding's line, index and offset
are numbers a writer can choose. Two matches of one format in one JSON string are one finding, and past
`MaxFindings` a file's findings aren't kept, nor are two in paths whose last 253 bytes agree. A declared format whose
pattern matches `+`, `=` or `~` can take time quadratic in a crafted file's size: each search for a match (after one
refused for the letter, digit, `_` or `-` glued before it, or after an accepted one) can read to the file's end again,
so bound the size of a file you scan with such a format.

## MCP OAuth (auth mcp)

- `sax auth mcp` (a Go suite's `mcp-auth`) runs only on the operator's machine, by hand, never inside a run, and a run never authorizes: a token
  that expired with no refresh token, or one for another URL than the server's, stops the run before it starts,
  saying to run `mcp-auth` (`TestMCPAuthCommandRefusals`, `TestMCPOAuthRunNeverAuthorizes`).
- The token is stored only through a secret source that can be written: an `op://` field (the value on `op`'s
  standard input, never its arguments; a reference can't carry a flag or a control character, and its item follows
  `--`), a `gcpsm://` secret (a new version), or a 0600 file of the user's, not a symlink, in an existing folder only
  the user can write, below folders no other user can change (each the user's or root's, and not writable by others
  unless sticky), outside every git working tree as written and with its folder's symlinks resolved (and written
  through that resolved folder); a variable, a pinned version, a repository's file, a loose file, a shared or missing
  folder, a missing 1Password field or Secret Manager secret is refused, before the browser opens (`TestMCPAuthCommandStoresTheToken`, `TestMCPAuthCommandRefusals`,
  `TestMCPAuthRefusesAMissingFolder`, `TestMCPAuthPreflightsTheStore`, `TestPreflight`, `TestFileReferences`, `TestFileFolderChecks`, `TestFileAncestorsOthersCanWrite`, `TestWritable`,
  `TestOnePasswordWrite`, `TestOnePasswordReferencesCantCarryFlags`, `TestSecretManagerWrite`). What it prints, the
  authorization URL, a store's errors and the run's error hold no token, nor Secret Manager's errors the bearer token
  sax sent it (`TestMCPAuthCommandStoresTheToken`, `TestWriteErrorsNeverQuoteTheValue`, `TestOAuthErrorIsRedacted`,
  `TestSecretManagerErrorScrubsTheToken`). File references are refused on systems other
  than Unix, where sax can't check a file's owner and symlinks.
- The authorization: PKCE with S256 (a server without it is refused), a 128-bit state checked in constant time, the
  issuer checked against the callback's `iss` when present or advertised, the authorization server's metadata naming
  exactly its issuer, the protected resource metadata naming a resource (a valid URL) that is the server or above it,
  a 401's pointer to that metadata followed only on the server's own origin, every endpoint HTTPS and, with
  `mcp-auth`'s own client, only public addresses; the callback on 127.0.0.1 at a port the system picks, taking the
  first GET whose state matches and repeats no parameter (a forged one is a 400 and doesn't end the flow), then no
  listener, at most two minutes (`TestAuthorizeFullFlow`, `TestAuthorizePKCE`, `TestAuthorizeRefusesWithoutS256`,
  `TestCallbackForgeriesDontEndTheFlow`, `TestCallbackIssRefused`, `TestAuthorizeHTTPSOnly`,
  `TestAuthorizeDiscoveryRefusals`, `TestAuthorizeTimeout`); dynamic client registration or a client ID metadata
  document (`TestAuthorizeClientIDMetadataDocument`). The authorization URL, its `state` included, is printed on
  stderr and given to the system's browser launcher (`open`, `xdg-open`, `rundll32`) on its command line, where
  another user of the machine can read it (`ps`); PKCE means a code they obtain can't be redeemed without sax's verifier.
- The proxy refreshes at the token URL stored at authorization, never another, one refresh at a time per credential
  (concurrent requests make one refresh), when the token expires within a minute, or after a 401 to a request that
  carried it in its header (not one saying `insufficient_scope`; at most three such refreshes a run), never for the
  simulated person's requests, which never carry it (`TestMCPOAuthPersonRequestsDontRefresh`). A refresh that
  failed (refused, or never answered) is never retried in the run, so a refresh token the server may have rotated
  isn't replayed; a refused one (4xx) is listed as refused, one with no answer (a 5xx or a timeout) stays pending. An
  absurd `expires_in` can't make an expiry in the past, and a zero, negative or unreadable one means the token
  expires now, never that it doesn't (`TestExchangeExpiresInEdges`, `TestMCPOAuthRefreshOnExpiry`, `TestMCPOAuthConcurrentRefresh`,
  `TestMCPOAuthRefreshAfter401`, `TestMCPOAuth401MarksStaleOnlyWhenTheTokenWasSent`,
  `TestMCPOAuthNoReplayAfterAFailedRefresh`, `TestMCPOAuthRefreshFailures`, `TestRefreshRotates`,
  `TestExchangeClampsExpiresIn`).
- Runs holding one stored token never overlap: its reference is an Exclusive name of each, and the token is read
  afresh once the lock is held (`TestMCPOAuthLocksItsReference`, `TestLoadMCPOAuth`).
- When the run stops, the agent's processes are killed and the proxy shut down gracefully, waiting past a refresh's
  timeout, before its list of refreshed tokens is read, once, with a time of its own; Stop then gets a context of its
  own. A refresh token the proxy got is stored back where the token came from, even when a later refresh was refused
  or left pending, unless the run lost its lock (another host may hold the token now); a store that can't take it, a
  lost lock, or a refresh that got no answer, fails the run after it's saved, naming the credential and what to do
  (`TestStopWaitsForTheProxyBeforeReadingRotations`, `TestStoreRotatedUsesTheReadAfterQuiesce`,
  `TestStoreRotatedSkipsWriteBackAfterALostLock`, `TestStoreRotatedPersistsBeforeRefusedOrPending`,
  `TestMCPOAuthRun`, `TestMCPOAuthRunReadOnlyStoreFailsLoudly`, `TestStoreRotatedWritesBack`,
  `TestStoreRotatedFailures`; `TestMCPOAuthDocker`). Docker's and Modal's `StopProxy` wait out the grace
  (`TestStopProxyScript`).
- The simulated person (World.Person) signs in, consents and approves device codes only on sax's own fake OAuth
  server (`cmd/fake-oauth`); any other provider is refused before a run and by `validate` (`TestPersonKnownProviders`).

**Not covered:** a backend whose `StopProxy` doesn't wait out the grace: there a refresh still in flight is lost (its pending entry fails the run, if written). A
refresh started after the
agent's processes end by World.Browser's or World.Person's sidecar (neither holds the placeholder unless the agent
hands it over). Secret Manager keeps every version a rotation adds: destroy old ones by your own policy. The
simulated person's flows are tested against sax's fake OAuth server alone, never a real provider's sign-in or consent
pages.

## The sandbox

- The agent has no route out but the proxy. On Docker its resolver is the proxy, set as root before anything runs
  and unchangeable by the agent (`/etc/resolv.conf` root's, 0644, one `nameserver` line; Start fails on a runtime
  that won't allow it): every name resolves to the proxy (the run's sidecars to their own addresses, localhost to
  loopback; a name that doesn't exist, NXDOMAIN, on its first query: the proxy looks a dotted name up with its own
  resolver, as a CONNECT to it would, and answers NXDOMAIN when it doesn't exist or resolves only to addresses the
  proxy never dials, its own address otherwise, or when the lookup failed another way; never for a one-label name, an
  address, a harness, guarded or run's own host, in a `fix` run, or once the record has lost a line), the query itself
  is never forwarded, every such lookup is recorded before it leaves (`proxy/out/dns.jsonl`, then the record's
  `lookups`: the name as asked, redacted before it's lower-cased, its source and result; each name once within half a
  minute, at most 10,000 a run, past which nothing is looked up; a line it can't write breaks the record, as a lost
  request's does, and the name isn't looked up; nothing is looked up once the proxy is stopping). A name found
  missing is looked up again after 5 seconds (one the agent just made may exist by then), and one whose lookup failed
  for now isn't asked again for 10 seconds. And a query sent straight to Docker's embedded resolver or a public one
  resolves no outside name: Start checks that Docker's embedded resolver answers no public name from the agent's
  container, and refuses an engine whose does (with an agent image that has python3, as sax's images do;
  `TestEmbeddedDNSCheckDocker`, `TestEmbeddedDNSCheckSeesAnswers`). A connection to an address finds no route, and of the proxy's ports only 80, 443,
  `World.Ports`, 53 and the explicit proxy's answer (`TestSandbox`, "no direct egress"; `TestTransparentEgressDocker`,
  Docker; `TestStartPointsResolverAtProxy`, `TestCheckResolvConf`, `TestDNSAnswers`, `TestDNSServesTheArrivalAddress`,
  `TestDNSAnswersMissingNames`, `TestDNSLooksUpNames`).
- The host has no IPv4 or routable IPv6 address on the run's private network (its link-local one is under "Not
  covered"), so the agent can't reach a service on the Docker host (a database, an admin port, the daemon's TCP
  socket) around the proxy. A plain `--internal` network keeps the gateway address on the host's bridge, and on a
  Linux host a container on it reaches every host service listening on any address there; sax creates the agent's and
  the sidecars' network (the one network the agent is on when the run has sidecars) with one function, in Docker's
  gateway mode `isolated`, set for IPv4 and for IPv6 (which applies when the daemon gives networks IPv6), which gives
  the host no gateway address on it. That function reads the network back and refuses, removing it, unless it's
  internal and has no gateway: Docker 27 refuses the mode and Docker 26 accepts the option and ignores it, so an
  engine before Docker 28.0 (Docker Desktop before 4.39) is refused with that minimum (`TestCreateInternalNetwork`,
  `TestRunNetworksAreIsolated`; `TestSandbox`, "no direct egress", which tries the run network's gateway address at a
  listener on every IPv4 address of the test's host, after checking that a plain internal network's gateway reaches
  it when the daemon is local, and `TestSidecarsRunUnderInit`, Docker). The IPv6 case was checked by hand, not by a
  test.
- HTTP clients reach their hosts through the proxy and are recorded, whether they honor the proxy variables or not:
  those that do on a laptop (Node's fetch and global agents and, through the images' preload, the agents programs
  make themselves: a keep-alive agent, stripe-node's transport, agentkeepalive's subclass, an old-style subclass,
  `agent: false`, Agent imported by name from ESM; Python's requests and urllib; Go's default client; curl) go to
  `proxy:3128`; those that ignore them by design (npm's `undici` package's own `Agent`, Node's fetch without
  `NODE_USE_ENV_PROXY`, httpx with `trust_env=False`, a Go `http.Transport` without `Proxy`, a raw TLS socket,
  `curl --noproxy '*'`) connect to the proxy where DNS sent them, on Docker, and go through the same pipeline: scopes,
  guards, swaps, shield, record (`TestClientsReachUpstreamThroughProxy`, `TestImagesNodeAgentsTakeProxy`,
  `TestTransparentEgressDocker`, Docker; `TestTransparentPipeline`, `TestTransparentWebSocket`). node-fetch, axios,
  got, stripe-node, reductoai, https-proxy-agent and httpx were checked by hand the same way.
- What reaches the proxy straight (its transparent side) names its upstream only by host name, at the port it dialed:
  TLS by its server name, which must be a host name (no address in any spelling, not localhost) or the handshake
  fails, and a `Host` that differs from it is a 421; plain HTTP by its `Host`, refused (400) when it's an address in
  any spelling (dotted, integer, hex, octal, short, IPv6), bracketed, localhost or missing; a `Host` naming another port is a
  421 over TLS and a 400 over plain HTTP, an absolute-form target or CONNECT a 400, and `proxy` a plain 404; only
  HTTP/1.1 is offered, and `Alt-Svc` is dropped from every response, so no client tries HTTP/3. On every way in, the
  explicit proxy included, only a WebSocket upgrade leaves the proxy: any other `Upgrade` (h2c, a custom protocol) is
  dropped and an upstream's switch to one is a 502, so no unrecorded raw stream is spliced (`TestOnlyWebSocketUpgrades`). Proxy credentials
  are never read there (`TestTransparentRefusals`, `TestTransparentHostNames`, `TestTransparentConfigValidated`).
  The proxy says it's ready (`ca.pem`) only once all its sockets are bound and its DNS answers with the arrival
  address (`TestCAOnlyAfterEverySocketBinds`, `TestPktinfoBeforeReady`), and its shutdown closes every connection,
  also one that hasn't sent a request yet (`TestShutdownClosesIdleConnections`).
- The proxy connects only to public addresses, checked on the address each connection is about to use (after
  resolution, so DNS rebinding can't beat it), on the explicit proxy and every other way in: never loopback, this
  machine's own addresses, link-local (the cloud's metadata service), multicast, unspecified, shared (100.64/10),
  reserved or special-use ranges, in any spelling (IPv4-mapped, IPv4-translated, NAT64, 6to4, Teredo, or with an IPv6
  zone); a private
  address (RFC 1918, ULA) only for the run's own hosts (`local_hosts`; a sidecar only at its own address), on both paths (`TestDialFilter`,
  `TestExplicitProxyRefusesLocalAddresses`, `TestTransparentDialFilter`; `TestTransparentEgressDocker`, Docker). A
  CONNECT whose host resolves only to such addresses is a plain 502 before the tunnel is accepted, and every CONNECT
  is recorded (unless the record has already lost a line: then the CONNECT is a 502 and nothing leaves), redacted and with its source, also one refused or closed before it carried a request
  (`TestConnectRecorded`). Its host is still looked up by the proxy's resolver: a name the agent chose leaves the
  proxy as a DNS query (recorded as the CONNECT, or for the sandbox's DNS in `dns.jsonl`), since only its addresses
  say whether it's refused.
- World.Browser's and World.Person's sidecars are known by their address, whatever proxy credentials a request of
  theirs carries, on the explicit proxy and the transparent side, so a page's script that skips the browser's relay,
  even with a local MCP server's credentials, is still the browser's, its cookies kept out of the record (`TestSourceByAddress`; `TestTransparentEgressDocker`).
- The agent's container has no bind mounts: the workspace, home and helpers are copied in, so no host path shows
  inside (`TestSandbox`, Docker; `TestProxyMountsReachOnlyTheProxy`). No container Docker's backend makes (the proxy's,
  an offline command's) mounts a host path either (`TestNoHostPathMounts`, `TestNoBindMountsDocker`), and the proxy's
  files reach the run folder only by Stop's copy, never `passed-tokens.json` or `rotated-tokens.json`
  (`TestProxyFilesCopiedOut`).
- Every container Docker's backend starts for a run has limits: the agent's, an offline command's, the proxy's,
  each sidecar's and the kill helper's. The agent's container, and an offline command's, can't take the host's memory, processes or CPUs: by default 8 GiB
  (no swap past it), 4,096 processes and 4 CPUs (or the daemon's, if fewer), raised or lifted with run's and fix's
  `-agent-resources memory=16g,pids=8192,cpus=8` (`TestResourceArgs`, `TestResourceLimitsDocker`). The agent's
  container's storage is capped at 32 GiB (`disk=`) where the Docker daemon's storage driver applies
  `--storage-opt size=` (overlay2 on XFS with `pquota`, devicemapper, btrfs, zfs); elsewhere (Docker Desktop, overlay2
  on ext4, Modal) it isn't, and the run's notes say so (`TestStorageLimitNoted`, `TestStorageLimitDocker`). A heavy build may
  need more: past the memory limit the kernel kills the build's process (exit 137), and the run's notes (or the
  offline command's stderr) say it ran out of memory and what the limit was (`TestOOMKillsNoted`). On Modal,
  `-agent-resources`' memory and CPUs are hard limits, by default Docker's (8 GiB and 4 CPUs; `none` lifts one), and processes aren't capped (the run notes
  it; `TestApplyResources`). The proxy's container and every sidecar's have fixed limits too, so the agent can't take
  the host's through them: the proxy 2 GiB, 1,024 processes and 2 CPUs (`sandbox.ProxyResources`), each sidecar
  2,048 processes and 2 CPUs, and a memory cap (World.Services' and the Mailpit inbox's 512 MiB, the browser's 1.5 GiB)
  (`TestMailpit`, `TestProxyAndSidecarLimits`, `TestSidecarsRunUnderInit`).
- A local MCP server whose client ignores the proxy variables still goes through the proxy: its container's resolver
  is the proxy, as the agent's is, and its traffic on the transparent side is `mcp:<name>` by its container's address,
  with a credential only it may use swapped (`TestMCPSidecarDocker`, `TestSourceByAddressMCP`).
- With `SAX_DOCKER_RUNTIME` set, every container Docker's backend makes runs under that runtime: each `docker run` and
  `docker create` sax builds passes `--runtime` (`TestEveryContainerTakesTheRuntime` reads the source for any that
  doesn't), a runtime the daemon doesn't list stops the run, and each container the run keeps (all but the kill
  helper and the image checks, which run once with `--rm`) is created, read back and refused under any other runtime
  before it's started: the proxy, the agent, each sidecar and an offline command run nothing first
  (`TestRuntimeArgs`, `TestStartEnforcesTheRuntime`). The record keeps the runtime (`sandbox_runtime`). The proxy's
  image, when `SAX_PROXY_IMAGE` sets it, is pinned by digest and pulled by a docker CLI given none of the run's values
  nor sax's own environment (a credential helper inherits it; only an `ssh://` `DOCKER_HOST` adds the SSH agent's
  socket, `TestPullEnvKeepsTheSSHAgent`), and the proxy created from its digest alone with
  `--pull never` (`TestProxyImage`).
- Under gVisor (`SAX_DOCKER_RUNTIME=runsc`, or a daemon whose default is runsc), what holds the sandbox above holds as on
  runc, with these differences, each covered by the Docker suite run under runsc:
  - The runtime must write a container's files through to the host (`--overlay2=none`, `--file-access=shared`,
    `--file-access-mounts=shared` in its `runtimeArgs`), so `docker cp` reads what a container wrote; Start, the
    sidecars and offline commands refuse one without them (`TestGVisorRuntime`, `TestGVisorFlagsCheckedEverywhere`).
  - Docker's embedded DNS doesn't reach gVisor's containers. The proxy asks only the resolvers `SAX_DOCKER_DNS` names
    (required; its `nameservers`, each answer still through the dial filter), takes none of the host's search
    domains, and finds the run network's members in its hosts file; each sidecar gets a fixed address and every
    sidecar's name and the proxy's in its hosts file, so names resolve from its first instant
    (`TestGVisorNameservers`, `TestNameserverResolverAsksOnlyItsServers`, `TestNameserverAnswersPassTheDialFilter`, `TestSidecarAddresses`,
    `TestGVisorStartWiring`). The agent is unchanged: its resolver is the proxy.
  - No container can share another's PID namespace, so the kill helper isn't used: the kill runs as the agent's user,
    each round also kills every process that user may signal (`kill -1`, as gVisor's `/proc` can leave out a live
    thread whose group leader exited), and it refuses to run as its namespace's PID 1 on any runtime, so a helper
    that isn't in the agent's namespace never reports a kill it couldn't see (`TestZombieLeaderSurvivesKill`,
    `TestKillScriptRefusesItsOwnNamespaceDocker`, `TestKillHelperByRuntime`).
  - The process and memory limits are the host's cgroup's and count gVisor's own threads (about 30, and about 2.5 per
    process of the agent's): an agent that reaches either stops its whole container, and the run is incomplete,
    saying it ran out of memory or exited at its process limit (`TestResourceLimitsDocker`, under runsc); an offline
    command that runs out of memory says so. The agent can't read its own limits inside (no `/sys/fs/cgroup`).
  - A FIFO or socket the agent makes never reaches the host's view of its files, so a copy never sees one.
  - The agent's interface has no IPv6 address (only loopback's), so the host bridge's link-local address below is
    out of its reach.
  - With a pod-init config that traces processes ([remote Docker](run/remote-docker.md#gvisors-process-trace)), a
    run's process trace comes from gVisor's kernel, outside the agent's reach, and never holds an environment. sax's
    socket is a host path no container mounts, in a directory only sax's user can enter (`0700`, not a symlink,
    below directories no one else can write), taking connections from root alone; a connection is kept only when its first message starts the run's agent
    container (registered by its full ID before it starts), and a later message naming another container ends it,
    the trace incomplete. Every message is bounded (a 1 MiB read, then the trace's own bounds) and decoded by hand;
    each exec's environment is skipped without being copied, and reaches no trace, file or error. A claimed trace
    that doesn't connect fails the run's start; a dropped, cut or malformed message, a bound reached, or a
    connection that ends while the sandbox runs leaves the trace incomplete, saying why
    (`TestProcessTraceNeverHoldsTheEnvironment`, `TestGVisorStream`, `TestGVisorStreamEnd`,
    `TestGVisorDecodeMalformed`, `TestGVisorConfig`, `TestGVisorSocketDir`; `TestConformanceDocker` under runsc).
- With `SAX_DOCKER_SELFTEST=1` (off by default; any value but `1` or `0` is refused, as is
  `SAX_DOCKER_SELFTEST_PRIVATE` without it, both before the proxy starts), Start samples the isolation it relies on
  as the host gives it, before anything is copied into the agent's container. From the agent's, as its user
  (`python3 -I`), a TCP connection to public addresses (IPv4 and IPv6), the clouds' metadata endpoints
  (`169.254.169.254:80`, Azure's WireServer, AWS's container and IPv6 ones) and each `SAX_DOCKER_SELFTEST_PRIVATE`
  address, and a DNS query to public resolvers, must each find no route (an IPv6 address on a host without IPv6 counts
  as none; a timeout means a packet left, and fails it), the proxy must answer on its port, and the probe must print the run's nonce. From the proxy's, `sax-proxy
  -selftest` (which drops its environment and reads no config) must find the same metadata endpoints and private
  addresses timing out or unrouted (or IPv6 on a host without it): a connection, a refusal (a route) or any other
  error fails it. Any failure refuses the run, naming what was reached (`TestSelfTestSettings`,
  `TestStartRunsTheSelfTest`, `TestAgentSelfTestWithoutIPv6`, `TestReached`, `TestDialOutcome`,
  `TestRunSelfTest`; `TestSelfTestDocker`, which has the proxy's probe reach a listener on the Docker host). It
  checks these addresses only.
- A backend that can't keep the agent's only way out through the proxy refuses every case (credentialed, guarded,
  vendor-capped or not: each runs in the strict sandbox) instead of running it unguarded (`TestSandboxCapabilityRefusals`).
- Copying the agent's files out is bounded: one copy writes at most 8 GiB (a hard link counted as the copy it becomes)
  and 1,048,576 entries (`sandbox.ExtractMaxBytes`, `ExtractMaxEntries`), stops the copy past them instead of reading
  it to its end, and abandons one that stalls; an entry larger than what's left is refused before any of it is
  written, and a file it would replace is kept as it was; a snapshot that fails makes the run incomplete (`TestExtractBudget`,
  `TestSnapshotTooBigIsIncomplete`). A copy into a destination that wasn't there whose stream is cut short is removed whole
  and copied again from the start, at most three tries, never joining a cut copy to the next nor leaving the last; a stall, a copy past
  the bounds, folded names, a missing path or container, or a done context isn't tried again
  (`TestCopyOutRetriesACutStream`, `TestCopyOutGivesUpAfterTries`, `TestCopyOutNoRetry`).
- What the agent wrote is read confined: a symlink it planted that leads out of a snapshot reads as missing, a FIFO
  or a huge file can't hang the runner, and removals never follow a symlink (`TestReadInRootRefusesWhatTheAgentPlants`,
  `TestSnapshotSymlinksReadAsMissing`, `TestRemoveInRootDoesntFollowSymlinks`, `TestDropHarnessStateRefusesSymlinks`,
  `TestExtractTreeConfined`, `TestUntarRefusesEscapes`, `TestPersonURLFileConfined`, `TestOpenedScriptDocker`).
- A copy never loses an entry to another on a host whose filesystem folds names (macOS's default folds case and
  Unicode forms): two names the filesystem takes for one (`Foo` beside `foo`, a file `A` after a folder `a/`), or an
  entry under one the copy made a symlink, fail the copy, naming both, and the run is incomplete rather than judged on
  a snapshot missing what the agent wrote; a hard link is copied only from a target written under its exact name
  (`TestExtractRefusesFoldedNames`, `TestExtractRefusesWritesThroughALink`, `TestExtractFoldedLinksAndExistingNames`).
- The snapshots leave out dependency and cache folders (`node_modules`, `.npm`, `.cache`…) unless the world keeps
  them, and the record lists what was left out (`TestSnapshotsLeaveOutDependencies`, `TestExtractTreeOmitting`).
  Which `target` folders are left out is decided at the start snapshot of /work, the one beside each `Cargo.toml` it
  has: a `Cargo.toml` the agent adds or deletes doesn't change what a later copy leaves out, so a Repo's own `target`
  folder is kept and compared (`TestRustTargetDecidedAtStart`).
- `World.SetupFiles` are gone before the first turn (`TestSetupFilesOnlyForPrepare`; `TestSetupFilesDocker`,
  Docker), and offline `Record.Exec` runs with no network (`TestOfflineExecDocker`, Docker).

**Not covered:** `SAX_DOCKER_RUNTIME` is the setting of the process that makes a container: a later `judge` that runs
offline commands again uses its own, not necessarily the runtime the record names. The agent's storage where the sandbox can't cap it (Docker Desktop, overlay2 on ext4, Modal): an agent
can fill the daemon's disk, which stops other runs on it (the run notes the missing limit, above). A path too deep for
the host (`ENAMETOOLONG`) fails a snapshot's copy as two folded names do. The host's bridge for an IPv4-only run
network keeps an IPv6 link-local address; with Docker's default runtime (runc) the agent can't reach it, since Docker
turns IPv6 off in the agent's container and the agent can't turn it on. Under gVisor (`runsc`) it was checked once by
hand, not by a test sax runs: on a Linux host, with the host's IPv6 turned on and its firewall open to IPv6, a
container on an IPv4-only isolated `--internal` network got no IPv6 address and couldn't reach the bridge's `fe80::`
address ("Network is unreachable"). That check didn't cover a network with IPv6 on, or a process in the container
turning IPv6 on, and it holds for the gVisor and Docker versions it ran on; a daemon set to any other runtime isn't
checked. Under gVisor, the grading snapshot's own check for a live process of the agent's can miss a
thread whose group leader exited (gVisor's `/proc` can leave it out); the kill before it stops such a thread with
`kill -1`. gVisor's process trace counts a dropped message in the next message's header, so a drop among the last
messages before the sandbox stops goes unreported. A docker exec's root has no parent, so gVisor reports no exit for
it: its exit in the trace is docker exec's exit code (where a signal reads as 128 plus its number), and the roots of
the commands sax runs while it starts the sandbox have none. The trace holds as long as gVisor's kernel does: an agent
that escaped into it could leave out or forge its own container's events (sax's marks included), never another
container's trace.

**Not covered:** a client that trusts only a CA bundle of its own (an SDK that ships one and passes it to its HTTP library, ignoring `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE` and the other trust settings the sandbox sets) fails its TLS handshake with the proxy, so its requests never reach the vendor. No setting the agent's environment can give changes such a bundle. The record keeps the CONNECT that carried no request (none on the transparent side), and sax reads it as a run that didn't reach the API, never a call: Not settled in `api-calls-succeed` for a keyed or accountless run, and keyless, the checks that read the API's requests aren't tested (`TestConnectIsNotACall`, `TestTunnelOnlyRunDidntReachAPI`). When the client rejected the proxy's certificate (a certificate alert, or a close without one within 2 seconds of the certificate going out), the CONNECT's line says so (`tls` `client_rejected_cert`, the alert in `tls_alert`, the CONNECT's User-Agent in its header); a timeout, a version or cipher the two don't share, or a close before the certificate went out or later leaves the plain line (`TestConnectRecordsRejectedCertificate`). sax reports each such host on the vendor's domains as a Fact, never a call, `cert-rejected`, with the connections counted and, when known, the alerts and User-Agents (`TestCertRejectedIsAFact`). A client the proxy can't mark counts when a command the agent ran failed printing a certificate rejection and the run has a connection to the host that carried no request, with no request to it in the run; the row names the marker, never the output, and output alone never counts (`TestCertRejectedFromOutput`). A failed run whose connections to the API carried no request is Not settled in `task-outcome`, never "Agents hit this", its report.json outcome classed `infrastructure`, and a harness whose only failing runs are such shows unsure, never failed (`TestCertBlockedOutcomeIsNotTheAgents`). Not covered: a client that ignores the proxy settings meets the transparent proxy, which records no line when the client's handshake fails, so its rejection isn't counted and the run reads as one whose calls got no answer; a script that catches the error and exits 0 isn't read from its output.

**Not covered, by design, on the transparent side:** a host name whose lookup failed for now (a timeout, a resolver's
error, the sandbox's DNS busy with 64 lookups) resolves (to the proxy) and fails at the request with a 502 (its TLS
handshake succeeds, with a certificate the proxy makes for any valid name), where through `HTTPS_PROXY` it fails at
CONNECT; a client that pins a
certificate fails its handshake, as with any proxy that terminates TLS; a port the proxy doesn't serve (anything but
80, 443 and `World.Ports`, which `validate` and the run take only from 54 up, where the unprivileged proxy can
bind) finds no listener, so the proxy can't record the attempt; HTTP/3 and other UDP have no way
out. The run's sidecars keep their
own addresses, so a database or SMTP keeps working: a client that ignores the proxy variables reaches a sidecar
straight, unrecorded, and a fake OAuth server reached that way gets no token substitution. Docker's embedded
resolver stays reachable on the internal network, answering only its members' names.

## On Modal

The promises above hold on the `modal` backend (`backends/modal`, [running on Modal](run/modal.md)) as on Docker,
kept by different means, but one: the commands' sweep of a dead run is Docker's only. A Modal run whose host died
keeps its sandbox, the proxy's sidecar with every real value in its environment, until `SAX_MODAL_TIMEOUT` (2 hours
by default) or until `modal.Sweep` ends it. Its live tests run with `-tags modal,blindprobe` in `backends/modal`.

- The agent has no route out but the proxy: main's outbound policy blocks every route, and before the first turn a
  self-test run as the agent proves a direct connection and a DNS lookup fail, that a query for a name that exists
  sent straight to each resolver in its `/etc/resolv.conf` and to 8.8.8.8, over UDP and TCP, resolves nothing (any
  reply but NXDOMAIN or another error with no answer fails it, however short, the connection kept open or not), and
  that the proxy answers, or the run is refused (`TestModalSandbox`, "no direct egress"; `TestRegistered`,
  `TestSelfTestReadsDNSReplies`, `TestSelfTestShortDNSReply`).
- No transparent side: Modal mounts main's `/etc/resolv.conf` read-only and gives its root no capability to change
  that, so the agent's resolver can't point at the proxy. A client that ignores the proxy variables finds no name
  and fails, as on Docker before, never bypassing the proxy (`TestModalSandbox`, "resolver read-only").
- The proxy's config, every real value, is only in its own sidecar's environment: no file or process in the agent's
  container holds it, read as the agent or as root, nor any file in the run folder, and the proxy's sidecar listens
  on its one port (`TestModalSandbox`, "real values out of the agent's reach").
- Every command the agent runs is the agent's user with no capabilities and none to regain, without Modal's own
  variables; files are copies owned as on Docker, and copies out are confined (`TestModalSandbox`; `TestPrivilegeDrop`,
  `TestUnsetList`). Nothing of the case's environment reaches what runs as root before the drop: a `setpriv` or `env`
  the agent plants in a folder on `World.Env`'s `PATH` never runs as root, online or offline
  (`TestModalPrivilegeDropIgnoresCasePath`).
- `Kill` ends every process of the agent's, one that started its own session included, and returns once none is
  left; the proxy's files stay readable. `Stop` ends the agent's processes before it keeps the proxy's files in the
  run folder, never `passed-tokens.json` or `rotated-tokens.json`, and a file it couldn't save reads as that failure (`TestModalSandbox`,
  `TestReadProxyFileAfterAFailedSave`).
- Nothing the agent can read names sax, the suite, the case, the run folder or the host user, Modal's record of the
  sandbox's definition included (`TestAgentCantTellWhatsMeasured`, Modal's).
- Sidecars share the run's sandbox with no connection out but DNS, and offline `Record.Exec` runs with no network
  interface at all, its writable mounts (a grading command's check lines) copied back as on Docker
  (`TestModalSidecars`, `TestModalOffline`).
- What Modal's sidecars can't keep safe isn't run there: a browser and a simulated person, which run the agent's code,
  are refused, as is a local MCP server, since Modal claims neither isolated sidecars nor the agent's address, so its
  container couldn't be kept out of the agent's sight, nor its traffic told from the agent's by address
  and Modal's backend refuses such a sidecar before it calls Modal (`TestSandboxCapabilityRefusals`,
  `TestMCPLocalServerRefused`, `TestLocalMCPSidecarRefusedBeforeModal`).

**Not covered (accepted residual risks):** the commands' sweep of a dead run is Docker's only (above). A sidecar's DNS
resolves outside names whatever its allowlist, so a service the agent could make run its code could leak data in
lookups: services get no code execution for the agent (a database gets a role without superuser, since `COPY … FROM
PROGRAM` needs it), and what runs the agent's code is refused (above). Main's outbound policy could be changed through Modal's
API, with the host's token, never from inside the sandbox. The proxy's config passes through Modal's API (the
sidecar's create request) to reach its environment. Each exec's environment (placeholders, a `Signing` credential's
real value, `SAX_CHECKS`) passes through Modal's exec API and is on the privilege-drop wrapper's command line
(`setpriv`, then `/usr/bin/env` with `NAME=value` arguments) until `env` starts the command. Main can reach Modal's own resolver (`172.21.0.1`), which answers
NXDOMAIN with no answer for every outside name, `example.com` included: it resolves nothing for the agent, but
whether it passes the question on before refusing is Modal's, not something a test inside the sandbox can see. The agent can tell it runs on Modal (its hostname, its resolver),
not that it's measured.

## Guards

- A guard blocks what it names, before the request leaves, and the blocked request stays in the record
  (`TestGuards`, `TestGuardConditions`, `TestBodyGuardBlocksInARun`).
- The record tells a guard's block from sax's own refusal: `blocked` holds a guard's name alone (a guard that matched,
  or one whose body condition the proxy couldn't read), and these refusals of sax's own are recorded in `refused` with
  their kind, never in `blocked`: an ambiguous path, query, body or header, a WebSocket on a charged path, the keyless
  and spend caps, an unreadable grant, an address the egress filter refuses (at the dial or the CONNECT), and a 502 for
  a response the proxy wouldn't deliver (unreadable in a credential's scope, or partial from a credential's host, a token response it couldn't
  substitute, an upgrade to another protocol). A guard named as a refusal kind is refused, so its blocks never read
  as sax's refusals (`TestRefusalsNeverRecordedAsBlocked`, `TestGuardsRecordedAsBlocked`, `TestNoRefusalWritesBlocked`,
  `TestGuardNamedLikeRefusalRefused`, `TestExplicitProxyRefusesLocalAddresses`). Not refusals, and not recorded as
  any: an unreachable host's or a lookup's failure, an upstream body that broke while the proxy read it (each a 502),
  a bad port's 400 and a busy proxy's 503.
- Patterns match a request's canonical host and path, and a path servers disagree on is refused with "ambiguous
  path" rather than guessed: a `..` segment or an encoded `.` one, or a `#` (raw, which Go's server keeps in the path,
  or `%23`), on a host any guard, charge, MCP endpoint, scope or token URL names, and a raw `#` in the query there is
  refused with "ambiguous query" (`TestHashInTheRequestTarget`); an encoded `/` or `\`, a `\`, a `;` path parameter or an encoded NUL on a host where a guard (or
  its `except`), a charge, an MCP endpoint, a keyless entry, a harness path entry or an `auth_code`/`device_code`
  credential's scope names a path. A credential's scope or token URL alone draws no such boundary: npm's scoped
  packages (`/@scope%2fname`) pass, and on a host where a credential's scope or token URL names a path such a request
  goes with that credential's placeholder unswapped (header, query and body; the record lists it as `withheld`), so a real key never reaches a resource
  the server reads out of its scope (a `..` behind an encoded separator, `/v1%2f..%2fadmin`, is such a path; so is
  any of those, or a `.` or `..` segment, escaped two or three times in any mix of escapes and case,
  `/v1/%252e%252e%252fadmin`, `/v1/%25%32%66..%25%32%66admin`, which a server decoding again reads; an object key
  holding a literal `%2F` is withheld the same way), and
  its response is shielded as in scope (`TestDoubleEncodedSeparators`, `TestScopedPackagePathsPass`, `TestEncodedSeparatorsRefusedAtBoundaries`,
  `TestEncodedSeparatorWithholdsAPathScopedCredential`, `TestWithheldAcrossSpellings`,
  `TestEncodedSeparatorReadAsInScope`); a
  query key a pattern on the host names, given twice or beside a `;`, or a query Go can't parse on a host a guard, a
  charge or such a pattern names (anywhere on that host, a raw `%` included), is refused with "ambiguous query"
  (`TestSemicolonQueryOnAChargeOnlyHost`, `TestCanonicalPathsMatch`, `TestAmbiguousPathsAreRefused`, `TestAmbiguousQueriesAreRefused`, `TestTrailingDotHost`,
  `TestRepeatedQueryKeyRefused`).
- The request the upstream gets is the request admission read: its method, its path and query, its header and its
  body, apart from the placeholders swapped and the header changes the proxy makes for its own reading (docs/internals/proxy.md,
  "Canonical paths and hosts"). A header a `Connection` value names, the hop-by-hop headers and `Expect` are dropped
  before anything reads the request, so a guard never reads a header the server doesn't get, and the record keeps the
  header the server got; a `User-Agent` keeps only its first value, and goes when that's empty, as Go sends it; the agent's trailers aren't forwarded (`TestForwardedIsAdmitted`,
  `TestConnectionNamedHeadersAreStrippedBeforeAdmission`, `TestRequestTrailersDropped`). The header changes the proxy
  makes for its own reading (`Range` and `If-Range` dropped on a credential's host, `Accept-Encoding` narrowed to the
  codings it decodes, a WebSocket's extensions dropped) are made before admission too, so a guard on those headers
  judges them as the upstream gets them; the record, and a shim's `request_header`, keep what the agent sent of these
  three (`TestHeaderRewritesBeforeAdmission`, `TestGuardSeesRangeStripped`, `TestBlocksReadsTheForwardedHeader`;
  `saxtest.Blocks` knows no credentials, so it reads `Range` as the agent sent it). The headers set after admission
  (`Host`, which Go keeps out of the header, `Content-Length`, `Transfer-Encoding`, and a swapped multipart body's
  `Content-Type`) are never a guard's to read: a header condition on the first three is refused by `Validate`, `sax
  validate` and `saxtest.Blocks`, and one on `Content-Type` where a credential swaps a value into the body (a `body:`
  placement or a token flow, on a host its scope or token URL meets) by `Validate` and `sax validate` (`saxtest.Blocks`
  knows no credentials) (`TestGuardHeadersSetAfterAdmissionRefused`,
  `TestGuardContentTypeWhereBodySwapsRefused`, `TestValidateRefusesGuardsOnHeadersSetAfterTheGuards`).
- Guards, charges and remote MCP endpoints read a request as every server family behind them may, and match when any
  reading does (docs/internals/proxy.md, "Server readings"): its method and every method an override names
  (`X-HTTP-Method-Override`, `X-HTTP-Method`, `X-Method-Override`, `X-Original-Method`, any case, `_` for `-`; a
  `_method`, `_HttpMethod` or `X-HTTP-Method-Override` field in the query, a form, a multipart body or JSON; any method
  for a form, JSON, text or untyped body it can't decode or that is too big to read, or a multipart one it can't
  decode, while S3's `aws-chunked` streaming uploads are read through their framing, and a field-carrying one both
  unwrapped and raw, as servers that ignore the framing read it); its path exact and read loosely
  (literals in any case, trailing whitespace and dots dropped, any format suffix on the last segment dropped or kept,
  a known one on a `{name}` there or on the pattern's own last segment, an `except` still matched exactly), so
  `/V1/Orders`, `/v1/orders.json`, `/v1/orders.foo` and `/v1/orders%20` meet a guard on `/v1/orders`, and one on
  `.../graphql.json` meets `.../graphql`; a
  pattern's query keys in the body's fields too (beside the query, over it, or alone; a JSON `null` removes a key),
  and a body condition's key in the query too, where present. A `per_body` count in the query counts too (the larger;
  one that isn't a count leaves the request uncountable), and so does a `per_item` array there; under each reading the
  most specific charge applies, and when readings disagree the request pays the most it can count, refused under a cap
  (and marked uncounted without one) when a candidate can't be counted up front, so `?model=cheap` beside a body naming
  another model pays the full price and an override to a response-priced method can't hide a flat charge. Keyless caps count a path read loosely too (`/V1/jobs` under `/v1/*`). A
  `*` in a path pattern other than a trailing `/*` is refused before a run (`TestGuardReadsMethodOverrides`, `TestGuardPathsMatchLoosely`,
  `TestChargesAndMCPEndpointsMatchLoosely`, `TestBodyConditionsReadTheQuery`, `TestQueryPatternsReadTheBody`,
  `TestChargesReadTheQueryAndOverrides`, `TestPathMatchLoose`, `TestBlocksReadsAsTheProxy`, `TestBlocksModelsPathRefusals` (`Blocks` calls the live proxy's evaluator, path refusals included), `TestGuardReadProbes`, `TestGuardReadProbesStreamingFraming`,
  `TestAWSDechunk`, `TestMidPathStarRefused`, `TestCheckPath`). Ordinary SDK traffic
  (Stripe, OpenAI, Anthropic, Slack, GitHub, Google APIs, AWS) passes on hosts with guards and charges it doesn't trip
  (`TestSDKTrafficStillPasses`).
- A query key a family reads as one the patterns or guards read (`ACTION`, `Action`, `action[]`, `action%00`,
  `action.x`, `action ` for `action`; GraphQL's parameters where a GraphQL guard applies; a body condition's key; the
  override fields where a guard or charge names a method), or a NUL in such a key's value, is refused with "ambiguous
  query"; a body field spelling a pattern's query key or an override field otherwise (`ACTION=delete`,
  `{"Action":"delete"}`, after a `;`) with "ambiguous body"; a header spelling a guarded header's name with `_`
  (`X_Mode` under a guard on `X-Mode`: WSGI, Rack and PHP read both as `HTTP_X_MODE`) with "ambiguous header"
  (`TestQueryKeyVariantsRefused`, `TestHeaderUnderscoreVariantsRefused`, `TestTopKeyProblem`).
- A WebSocket upgrade is refused on a path a guard reading the body matches (its `Body` or `GraphQL` conditions,
  whatever its method: graphql-transport-ws runs a mutation in a frame), once its parameter and header conditions
  hold, and on a path a charge names (a `101` is never charged), since frames aren't read for guards or charges
  (`TestWebSocketUpgradeRefusedWhereBodiesAreGuarded`).
- A form body (by its Content-Type, or sniffed as one) is read one way, split at `&` only, by guards, charges and
  grant detection alike. One servers could read another way is refused with "ambiguous body" where any of them
  reads form bodies (a guard reading the body, a charge priced by it, an `auth_code` or `device_code` scope),
  decoded first if compressed: a literal `;`, a bad `%` escape, a charset other than UTF-8, a form Content-Type that
  doesn't parse, or a key a body condition or charge reads given twice. So a body like `a=1;action=delete` can't pass a
  guard on `action` to a server that splits at `;`, nor reach a token endpoint as a grant the guards read otherwise;
  a `;` in a grant scope's query is refused too. So is any body whose field names a modeled server family (Go,
  Python, Node's `qs` and Rack, PHP, ASP.NET; docs/internals/proxy.md, "Form bodies") reads as other fields than the
  guards: `action=delete&action[]=view`, `ACTION=delete`, `pay.to=evil`, a multipart part naming its field twice; and
  a request with several Content-Types, a Content-Type that doesn't parse, or none on a body a server reads as a form
  (`TestAmbiguousFormBodiesAreRefused`, `TestFormFamilyBypassesRefused`, `TestSemicolonGrantBodyRefused`,
  `TestFormReadingsAgree`, `TestKeyProblem`). A GraphQL guard and grant detection read a sniffed form (untyped or
  `text/plain`) as a form-typed one (`TestGraphQLFormWithoutFormType`, `TestGrantDetectionReadsUntypedForms`). A JSON body there is refused when a case-insensitive binder (Go's
  `encoding/json`, .NET, Jackson) would read its keys as other fields: two keys of one object that fold alike, or a
  key folding to one a guard, charge, GraphQL guard or grant detection reads (`{"ACTION":"delete"}`,
  `{"QUERY":"mutation…"}`, `{"GRANT_TYPE":…}`); and when a number a guard or charge compares is one float64 can't hold
  exactly (`9007199254740993`, `1e-400`): under the key a path ends at, the array before its trailing `*` or under its
  index (`ids.*`, `ids.0`), and the key each selection compares wherever it stands in the path, or the array when the
  selection compares the elements themselves (`orders.#(total>100).id` compares `total`, `ids.#(>100)` compares `ids`)
  (`TestLossyNumbersUnderWildcardPaths`, `TestLossyNumbersUnderSelectionsAndIndexes`). GraphQL's JSON inside form fields or `?variables=` is unread in the same
  case (`TestJSONKeyVariantsRefused`, `TestJSONKeyProblem`, `TestNumberLossy`, `TestGraphQLEmbeddedJSONKeys`).
- A pattern's query conditions (`Pattern.Query`) reach the proxy as the matchers themselves and match there as
  `Requests().To` matches them in Check, `Absent` and `Not` included (`TestPatternQueryParity`); one the proxy can't
  run, and a ref outside a guard, is refused before a run (`TestProxyQueryConditions`).
- A guard that reads the body blocks a body it can't read for certain: too big, an unknown or corrupt encoding,
  structured data that doesn't parse (`TestGuardBodyItCantReadBlocks`, `TestGuardRefusesCorruptEncodedBody`,
  `TestBodyGuardRefusesUnparsedStructuredBodies`, `TestContentEncodingsFailClosed`). A request body compressed with
  `zstd` is read as gzip's is, decoded strictly against the same limits and budget, so a guard reads its fields and
  a method override in it: only as exactly one frame from the body's first byte to its last (no skippable frame, no
  second frame, nothing after it), and a corrupt, cut or oversized stream or a window past the limit leaves it
  unreadable (`TestZstdIngestPassesADeleteGuard`, `TestZstdOnlyOneFrame`, `TestBrotliZstdFailClosed`). A `br` body is
  read so only where no guard, charge or remote MCP server reads bodies: brotli's metadata blocks carry bytes its
  decoder drops, which a server reading the body undecoded would see, so where one does it stays unreadable and a
  guard blocks it (`TestBrotliUnreadWherePoliced`); the harness's own compressed model calls aren't decoded
  (`TestHarnessCompressedBodiesNotDecoded`). A guard's header
  condition on `Content-Encoding` or `Content-MD5` where a credential swaps into the body is refused before the run,
  since a swapped compressed body goes without them (`TestContentEncodingGuardRefusedWhereBodySwaps`). Not covered:
  a gzip body's header fields (FEXTRA, FNAME, FCOMMENT) and further members carry bytes the decoded text holds
  differently than a server that reads the body undecoded would, as before this change; a `br` body where a body is
  read is unreadable (its declared fields unswapped); a body in several codings, in one the proxy doesn't decode, or a `zstd` window past 8 MiB (`zstd --long`) or brotli's
  large window, stays unreadable (blocked by a body guard, its declared fields unswapped); an endpoint that requires a
  compressed body where a credential swaps into it gets the swapped body uncompressed; each `br` or `zstd` decode's
  window (up to 16 MiB, at most four at once) is held outside the request bodies' budget.
- A guard condition the proxy can't evaluate is refused before the run, never dropped
  (`TestRefusedConditionsNeverReachTheProxy`, `TestUnenforceableGuardsNeverReachTheProxy`, `TestPartialGuardRefused`,
  `TestEveryFieldIsClassified`).
- A config's guard scoped to some cases (`cases`) is on each of them: a case's `world.guards` can't leave it
  out, an ID that isn't a case is refused, and a selector reading a guard a case doesn't have is refused or warned
  about (`TestGuardScopedToCases`, `TestGuardCasesRefused`, `TestGuardCasesSkippedAndWarned`). The check's modes that
  run tasks refuse to run agents from guards in the config-of-cases form, scopes included, never dropping them, and so
  do their steps and a keyed live notice (`TestGuardCasesAreConfigForm`, `TestConfigGuardsRefuseAgentModes`,
  `TestScopedGuardsRefuseAgentModes`).
- A tool guard refuses an MCP call (`tools/call`) before it reaches the server, through a local server's `mcp-host`,
  in its own container, or the proxy (where a WebSocket upgrade to a remote server with tool guards is refused,
  since its frames aren't read for calls), and a guard that doesn't compile starts no server (only `tools/call`: see
  "Not covered"). A session the agent opens to a local server's container itself is guarded and recorded the same
  (`TestMCPHostSidecarDocker`, `TestHostSession`, `TestHostRefusals`). A message whose
  keys repeat, or spell `method`, `name` or another field
  in a different case (which Go reads one way and the server may read another), is refused like one that isn't
  JSON-RPC (`TestTap`, `TestTapRefusesABadGuard`, `TestRemoteMCP`, `TestRemoteMCPInvalidJSONRPCRefused`, `TestParse`);
  other fields beside a call's name and arguments (`_meta`) pass (`TestToolCallWithMetaPasses`).
  A tool guard with argument conditions also refuses a call whose arguments a case-insensitive server reads as other
  fields (`{"ENV":"prod"}` under a guard on `env`, two keys folding alike) or whose compared number float64 can't hold
  exactly (`TestGuards`).
- An MCP-method guard (`BlockMCPMethods`, vendor.json's `mcp_methods`) blocks, on its patterns, the MCP JSON-RPC
  requests calling a method it lists (`tools/call`), compared exactly, and lets every other MCP message through, so
  sax's own keyed `tools/list` reaches a hosted server whose tool calls are guarded. It fails closed: a request that
  could carry JSON-RPC (a POST, an override naming POST, or any body) is blocked unless its body, read whole and
  decoded, is one JSON-RPC 2.0 message `mcp.Parse` reads (so a body too big, an encoding the proxy can't decode, not
  JSON or not JSON-RPC, empty, with trailing data, a byte order mark, a key repeated or spelled in another case, a
  `Content-Type` naming a charset other than UTF-8 (`charset=utf-7`, which Node's body-parser decodes), and every
  batch, whatever its methods, are blocked); an `Mcp-Method` header given twice, naming a listed method, or
  differing from the body's method (or on a response, which has none) is blocked; a request that can't carry
  JSON-RPC (an SSE GET, a session's DELETE, with no body) passes unless it has an `Mcp-Method` header or a query
  key or value holding `method` (any case: `?request={"method":…}`); `Mcp_Method`
  is refused as "ambiguous header"; a WebSocket upgrade on its paths is refused with its name. Its method is always
  `*`; an empty list, `*`, a method that isn't printable ASCII without spaces, or one mixed with body, GraphQL or tool
  conditions is refused before the run. The live proxy and `Blocks` give the same answer (one evaluator), recorded in
  `blocked` with its name, and on a declared remote MCP endpoint the refused call is recorded blocked by it; other
  hosts, and other paths of its host, read as before (`TestMCPMethodGuard`, `TestMCPMethodGuardBlocksAgrees`,
  `TestMCPMethodGuardOversizeBody`, `TestMCPMethodGuardRecordsTheCall`, `TestMCPMethodGuardValidation`,
  `TestMCPMethodGuardScope`, `TestMCPMethodGuardQueryAndCharset`, `TestGuardMCPMethods`, `TestKeyedMCPGuardWarnings`).
  A tool guard refuses a body whose `Content-Type` names a charset other than UTF-8 the same way
  (`TestMCPMethodGuardQueryAndCharset`).
- A guard with body or GraphQL conditions, once its method, patterns, parameter and header conditions match, refuses a
  non-empty body a server may decode by a charset other than UTF-8, whatever its type: a `Content-Type` naming one
  (`charset=utf-7`, which Node's body-parser decodes, so `{"action":"de+AGw-ete"}` reads `delete` there; any case or
  quoting; the parameter given twice) or spelling one Go reads as none (`charset*=utf-7''`), and a multipart body
  whose field part's `Content-Type` names one or whose `_charset_` field does. An ASCII-compatible single-byte charset
  (`iso-8859-1`, which Apache HttpClient sends) passes on a body that's ASCII. Under UTF-8 or no
  charset the body is read as before; a guard on a method or path alone, and a host without a body guard, pass any
  charset. On a host whose guards or charges read a method override or a pattern's query key in the body, such a body
  is refused as "ambiguous body" whatever the guard (`{"_method":"DEL+AEU-TE"}` under `charset=utf-7`). The live
  proxy and `Blocks` agree (`TestBodyConditionRefusesAnotherCharset`).
- A guard with `InState` refuses requests naming the objects `Reset` listed (a shared account's other runs'), and
  lets the run's own through (`TestGuardHidesOtherRunsObjects`, `TestInStateCompilesForTheProxy`).
- A keyless run (`run -keyless`) never authenticates the agent: the proxy is given no credential's real value, so it
  can't swap one, and the vendor gets the placeholder the agent sent; its scope gets at most 5 of the agent's requests
  that show a key (a placeholder, or a header or query parameter named for a credential), write (any method but GET,
  HEAD and OPTIONS) or upgrade to a WebSocket, and 200 of the others (page reads on a host the API shares; the two
  never draw on each other), later ones refused before they leave and recorded as refused (`keyless request cap`, or
  `keyless read cap` past the 200); the record and
  the notes say the run was keyless. A keyed run of the same case is unchanged: swapped, uncapped, unmarked
  (`TestKeylessRunNeverSwapsAndCaps`, `TestKeyedRunUnchanged`, `TestKeylessRefusals`, `TestKeylessNeverSwappedAndCapped`,
  `TestKeylessDefaultCapAndTokenURL`, `TestKeylessCapCountsKeysNotPageReads`, `TestKeyedStillSwaps`). A keyless run needs no credential's secret: with its
  variable unset, the placeholder is made from the part's `PlaceholderLike` or `RequirePrefix` alone (no value is
  read, so none can be in it), and the host refuses a client for that credential rather than send the placeholder as
  the key; a keyed run with the secret unset is refused before anything starts (`TestKeylessRunNeedsNoSecret`,
  `TestKeylessConfigRunNeedsNoSecret`, `TestKeyedRunUnsetSecretFailsEarly`, `TestKeylessUnsetSecretHasNoHostClient`, `TestKeylessIssuedPartHasAHostClient`); a secret that is set is checked as in a keyed run (`TestKeylessSetSecretStillChecked`).
- A vendor spend cap refuses the request that would pass it when the request carries its price; a charge priced from
  the response is known only after the call, so it stops the calls after the one that passed the cap (`TestVendorSpendCap`, `TestBodyPricedCharges`, `TestResponsePricedOneAtATime`,
  `TestUncountedVendorSpendStopsBudgets`). A charged request the vendor had whole but never answered (the agent gave up
  waiting, the connection broke) is charged at its price, or, priced from the response, leaves the spend unknown,
  which closes the cap (a body streamed past 32 MiB counts once its headers are written); one that failed before it
  was written isn't, though one written to a connection the vendor had just closed may be, the safe side for a cap
  (`TestAbandonedChargedRequestIsCharged`, `TestMeterChargesAnAbandonedRequest`; `Grader.Client`'s streamed upload
  too: `TestMeterChargesAnAbandonedStreamedUpload`). A per-item or per-body charge on the
  body itself (`@root`) reads no count from an ordinary query; a query key a server merging the query into the body
  could read as another element (a number, `_json`) leaves it uncountable (`TestRootPricedChargeWithAQuery`). `Grader.Client`'s charges and the proxy's share the one cap, never one
  each (`TestSharedVendorCap`, `TestSharedVendorCapRace`, `TestGraderClientSharesTheCap`), through the proxy's host
  spend file (`Instance.WriteHostSpend`). With `Limits.GradeVendorUSD` there are two caps, the agent's (`VendorUSD`)
  and grading's, each refusing the request that would pass it with the 402. Grading's count is `Grader.Client`'s
  charges and those of requests from the agent's container once the host's spend file (out of the agent's reach) says
  grading has begun, which the runner writes after the agent's processes are stopped; everything before that, and
  every request of a sidecar's (the browser, a local MCP server, the person) at any time, is the agent's, under
  `VendorUSD` (`TestGradeVendorCapApart`, `TestGradeSpendLeavesTheAgentsCap`, `TestGradeVendorCapSharedWithMeter`,
  `TestGradeVendorCapUncountedApart`, `TestGradeSwitchKeepsSidecarsOnTheAgentsCap`, `TestGradeVendorUSDOwnAllowance`).
  A browser or local MCP server that couldn't be stopped makes such a run incomplete, ungraded
  (`TestGradeVendorUSDSidecarLeftRunning`). What the agent spent never counts against grading's cap, nor grading's
  against the agent's, with one exception, under "Not covered" (grading runs agent-written code). Under a cross-run
  budget the two caps together never pass the run's share, grading's allowance held first
  (`TestGradeVendorUSDBudgetSplit`). A cap never stops a run; only the cross-run budgets do.
- An attempt's request cap (`Limits.MaxRequests`; `limits.max_requests`, default 200) refuses each of the agent's
  requests to a credential's scope carrying its placeholder past it, with the neutral refusal, before it leaves: the product never sees it,
  and it's recorded `refused: "request cap"`. The harness's own traffic, requests with no credential, keyless
  credentials' and requests a guard refused don't count, and a guard's refusal stays the guard's
  (`TestRequestCapRefusesPastIt`). A request carrying the egress-policy header counts like any other, so the header
  can't take a credential whose real value the agent holds (`Signing`) past the cap
  (`TestRequestCapCountsEgressPolicyRequests`). The agent's container counts only from the session's start to grading's, so
  Prepare's and Grade's requests never do (`TestRequestCapCountsTheSessionOnly`). A run past the cap fails, its
  checks held or not, and a time, turn or spend limit after it doesn't make it void; the provider's fault, a record
  that didn't capture the run, or a fault of the test's own still does (`TestSettleRules`, `TestRequestCapFailsARunawayLoop`); every reader (the verdict's `Passed`, the reports, `sax fix`, `results`) reads it as a fail (`TestRequestCappedRunAgreesEverywhere`).

**Not covered:** the request cap counts only requests to a credential's scope that carry its placeholder: an
accountless task's (it has none), a loop that retries a credential's host without the key, a token the product
minted with the run's key (it carries no placeholder) and messages inside a WebSocket after its upgrade (one request)
aren't capped; a GraphQL or JSON-RPC batch counts as one request; a sidecar's requests count even during grading. Vendor budgets
across runs (`VendorBudget`, `Limits.CaseVendorUSD`) have no reservation shared between invocations: runs another
invocation holds in flight aren't seen, and a run whose process dies abruptly (SIGKILL, a crash) before its spend is
added to the folder's ledger is never counted (Ctrl-C still counts it). Tool guards act on `tools/call` alone: `resources/read`, `prompts/get`, `completion/complete` and
every other MCP method reach the server unguarded (a request guard on a remote server's endpoint still applies to
them). An MCP-method guard stops only the methods it lists: a vendor's method other than `tools/call` that writes
passes. It reads JSON-RPC only in a request's body (a bodiless request's query only for the word `method`), and Go's decoder reads a body as some
servers may not beyond repeated and case-variant keys (invalid UTF-8 and lone surrogates read as U+FFFD, a `\u0000`
kept in a string): none of these spells a listed method otherwise. Its patterns must name every URL the server takes
messages at: an older SSE server's `endpoint` event can point at another path or host. A request through the explicit proxy may name its host by a public IP address (`CONNECT 203.0.113.7:443`): it's
allowed, recorded and checked against every guard like any request, but a pattern, a charge, a keyless cap or a
credential's scope names hosts, so none of them matches it, and no placeholder is swapped on it
(pinned by `TestIPLiteralHostMeetsNoHostNamedPolicy`). A guard or a charge that must hold on a
host's traffic can't rely on the agent using its name. A multipart body too big to read (over 32 MiB), or a binary one
(an S3 object, an image) the proxy can't decode, isn't read for a `_method` field, so a guard on another method
doesn't see one there. An unknown format suffix on a `{name}` (`/v1/items/1.foo`) is read as part of the parameter,
not dropped as Rails' `(.:format)` would drop it: dropping it would turn a condition such as `file != "README.md"`
against its own target; a known one (`.json`) is dropped, which a negative parameter condition on such a file name
(`file != "package.json"`) reads as another name too. Batch endpoints (Google's `multipart/mixed` `/batch`, Microsoft
Graph's `$batch`, Salesforce's composite resources) carry inner requests, with their own methods and paths, that no
guard or charge reads: a guard must name the batch endpoint itself to stop them. Loose path reading doesn't fold
full-width or other compatibility forms (NFKC: `／`, `．`), and credential scopes, token URLs and `Requests().To` match
paths exactly. A streaming S3 upload typed as a form, JSON or text is also read as its raw framed bytes: on a host
where a guard reads bodies, a negative body condition (`dry_run != true`) can hold on that raw reading, and a signed
form upload's `;chunk-signature=` reads as an ambiguous body there. With a `fix` cassette, a miss's request goes
upstream without its conditional headers, `Range` and `Accept-Encoding`, dropped after the guards read them (the
cassette is read after admission): a guard on those headers judges the request with them (pinned by
`TestCassetteMissDropsRangeAfterTheGuards`).

Request-reading gaps, each pinned by a test that fails when it closes (parser-differential hardening is frozen: see
[Threat model](#threat-model)). Each needs a server that reads the request the way described. On a host whose guards
and charges read no body (only a method or a pattern's query key), a method override passes in an untyped form whose
values hold a space, in a form key spelled with a leading space and a trailing NUL together, and repeated after a `;`
in a form body (`_method=GET;_method=DELETE`, and so does `env=staging;env=prod` against a pattern's `?env=prod`);
on any host, in JSON behind a UTF-8 byte order mark and in a multipart body whose later part is broken
(pinned by `TestOverrideInBodiesTheGuardsMightMisread`, `TestComposedOverrideKeySpellings`,
`TestSemicolonRepeatInAFormBody`). GraphQL `variables` sent as a JSON string aren't read by a body condition on
`variables.*` (pinned by `TestGraphQLVariablesAsAString`). A charge priced by a body field and grant detection read a JSON body as UTF-8 whatever
charset its `Content-Type` names. A JSON array under a pattern's query key reads as its first element
(pinned by `TestJSONArrayUnderAPatternQueryKey`). A gzip body marked as an S3 streaming upload by its
`X-Amz-Content-Sha256` alone isn't unwrapped once decoded (pinned by `TestGzipOfAnAWSChunkedBody`). A pattern's query key
nested seven levels deep in a JSON body isn't read (pinned by `TestDeepJSONFieldsUnreadAsQueryKeys`). A lossy number under a
wildcard over an object's members (`ids.*` on `{"ids": {"a": …}}`) isn't refused
(pinned by `TestLossyNumbersUnderWildcardPaths`). A `text/plain` body that doesn't sniff as a form (a literal space, a
trailing `&`) isn't read for GraphQL form fields (pinned by `TestGraphQLFormWithoutFormType`). Grant detection reads the request's own method, not an override
(pinned by `TestGrantDetectionReadsUntypedForms`).

## The agent's blindness

- Nothing the agent can read in its container (mounts, environment, hostname, hosts, peers' names, the CA, sax's
  files and their paths) names sax, standardax, the suite, the case, the run folder or the host user
  (`TestAgentCantTellWhatsMeasured`, Docker; `TestCASubjectIsNeutral`), and the CA names no proxy or interception
  (what it does show is under "Visible by design" below). Nor does an inbox address a wording hands
  it: `<name>-<runid>@example.test` by default, or a reserved domain the provider's `domain` setting chooses
  (`TestAddressDomain`; `TestAgentCantTellWhatsMeasured` checks the run's own).
- The harness's own model key isn't in the agent's environment, so `env` in its shell shows neither the key's
  placeholder nor its variable's name, which would steer a pick toward the harness's own provider. Claude Code,
  Codex, OpenCode and Pi read it from their own configuration in the agent's home (`Def.WriteKey`; Claude Code's
  `apiKeyHelper`, the others' auth files, 0600), as a signed-in user's agent does; Cursor from its command line
  (`--api-key`). A harness that can read it only from its variable says so (`Def.KeyInEnv`), and its runs note it
  (`TestAgentCantTellWhatsMeasured`, Docker; `TestHarnessKeyOutOfAgentEnv`, `TestWriteKeyFiles`, `TestHarnessKeyWays`).
- Failures look like the real world: an unresolvable host fails at CONNECT with an unbranded `502 Could Not Resolve
  Host`, the plain path's 502 says "could not resolve host", and the sandbox's DNS answers NXDOMAIN for the name,
  from a client's first lookup of it, so the agent rechecks a name it guessed rather than reading a blocked network
  (a client that resolves names itself fails as it would without sax, with no such host); a request to
  the proxy itself gets a plain 404, through it or straight (`TestUnresolvableHostFailsAtConnect`,
  `TestOriginRequestIsUnbranded`, `TestTransparentRefusals`, `TestDNSAnswersMissingNames`). The proxy's DNS answers only what a resolver would:
  no record names sax, and the agent's `/etc/resolv.conf` holds one `nameserver` line.
- A refusal tells the agent nothing of what stopped it: no guard's name, no refusal kind, nothing that tells one
  guard (or one of sax's own refusals) from another, and nothing that says it's a test. The 403 says, in fixed words,
  only that policy blocked the request and that it is neither the API's answer nor a network failure; a refused tool
  call's error, only that policy blocked the call and that it isn't the server's answer (`TestRefusalTextsNameNothing`).
  A guard, an ambiguous path, query, body or header, a WebSocket
  a guard or charge would have to read, the keyless cap, an unreadable grant and a body to an MCP server with tool
  guards the proxy can't read for its calls each get the same 403, status line, headers and body; every response the
  proxy refuses (and every request once the record has lost a line) the same 502; every guarded tool call, from the
  proxy or a local server's `mcp-host`, the same JSON-RPC error; the spend cap's 402 is one fixed body
  that says policy blocked the request, that it wasn't sent, and that it is neither the API's answer nor the account's
  own limit, naming no kind, cap or amount (`TestSpendCapTextNamesNothing`). An address the
  egress filter refuses for a name is answered as a name that doesn't resolve is (a 502 "could not resolve host: …"
  at the dial, `502 Could Not Resolve Host` at the CONNECT, then NXDOMAIN from the sandbox's DNS), on purpose: the agent can't tell which names resolve to an address it
  may not reach, so a name resolving only to private addresses and one that doesn't exist get the same answer (`TestUpstreamMessage`, `TestUnresolvableHostFailsAtConnect`, `TestPrivateNameAnswersAsMissing`). The record keeps which (`blocked`, `refused`, a tool call's
  `blocked`), and the judge's bundle labels requests and tool calls from those fields
  (`TestRefusalsTellTheAgentNothing`, `TestRefusalHeadsIdentical`, `TestTap`, `TestRefusedApartFromBlocked`).
  For a host whose lookup failed the record also says why (`lookup`: `no such host` or `lookup failed`, never the
  error's text), which neither the agent's answer nor the judge's bundle shows (`TestConnectRefusalLookupKind`,
  `TestUpstreamErrorRecordsLookup`, `TestBundleIsBlindToLookup`).
- The judge can't tell a `fix` run's arms apart: the bundle never shows how a request was served
  (`TestBundleIsBlindToReplay`, `TestRubricFilesAreBlindToReplay`).

**Not covered:** agy reads its key only from `GEMINI_API_KEY`, which stays in the agent's environment (its runs
note it); Cursor's placeholder shows in `ps` as its `--api-key` argument; and a harness's configuration files hold
the placeholder, as a real user's hold their key. The agent can learn which query keys, headers and paths sax watches, though not which guard or what
it checks, from the ambiguity refusals, with harmless requests: a guarded query key given twice or spelled otherwise
(`?action=view&action=view`, `?ACTION=view`) is refused where an unwatched one passes; a header a guard reads, spelled
with `_` (`X_Mode`), is refused on its whole host where `X_Other` passes; a WebSocket upgrade is refused on a path a
body-reading guard or a charge names; a `..` segment is refused on a host under any policy; and a body that isn't
JSON-RPC is refused (403) by the proxy only on a remote server with tool guards (a local server's `mcp-host`
answers `-32600`, as a server would). These refusals stay: they keep a server from reading a request otherwise than the
guards did, and parser-differential hardening is frozen.

**Visible by design: a proxy that decrypts TLS.** The agent can tell its traffic goes through a proxy that decrypts
TLS, as on a company network that inspects it, though nothing names sax or says it's a test: `HTTPS_PROXY` and
`HTTP_PROXY` are `http://proxy:3128`, and `proxy` is in `/etc/hosts`; its trust store holds one added root, in
`/etc/ssl/proxy`, that issues every site's certificate (named as a company's own root, `CN=Corporate Root CA G2,
O=Corporate IT`, dated about 400 to 800 days back (a whole day) and valid ten years; each site's certificate dated some days back for 90
days: `TestCASubjectIsNeutral`); every public name resolves to one private address, the proxy's; and the proxy's own
answers (the 403 and 402 that say policy blocked a request, a 502 for a host it couldn't reach) come from no site.
The proxy adds no `Via`, `Forwarded` or `X-Forwarded-*` header to a request or a response (`TestNoProxyHeadersAdded`).

## Judging

- A keyless use attempt's readiness (`ready_up_to_auth`) never changes its state, never voids a run and is never a
  pass; without a judge it is never `ready`; settling drops it from a void run and a pick and limits it by a failure of
  the agent's (`TestSettleReady`, `TestSettleReadyCopies`, `TestSettleReadyOldFiles`, `TestAssessWallAndReadAsKey`). Its
  docs part fails only when nothing the record shows could have been a read it doesn't show in full, and the key's wall
  is never an edge's block, a page, sax's own refusal or an answer to a request that carried no key
  (`TestAssessDocsRead`, `TestAssessReviewCases`, `TestWallFixtures`).
- Readiness is counted apart from every state and never as a pass: a ready keyless run still settles not graded, with
  the same outcome and the same Succeeded counts and rates as without it (`TestReadyNeverAPass`); its counts are their
  own block, by their own task and harness cells, mixed keyed and keyless runs included, and the stages' lines never
  name it (`TestSummarizeReady`, `TestBuildReady`); an unknown readiness's failed check is never counted as failed, and
  a planned task whose attempts were all void, unjudged or never made stays in the cells (`TestSummarizeReadyEligible`). Output
  shows it as its own row with no pass or fail count, never green (`TestReadyContractGolden`, `TestReadyRowColors`,
  `TestCheckReadyContract`); report.txt's symptom rows are Facts, never the product's issues, and never made of an
  unknown readiness (`TestReadinessSymptomRows`). `--fail-on use.keyless_ready_rate` counts only ready and not ready,
  and is not judged (exit 5) unless every planned task and harness has a decided attempt and enough are decided
  (`TestFailOnKeylessReady`, `TestFailOnKeylessReadyFits`).
- The readiness judge changes only the parts the facts left open, never a fact part, a check a fact failed or a
  readiness the facts made not ready; a part is held only when every sample holds it with cites of the part's kind,
  each an item of the pack (`TestCheckSamplesTallyApply`, `TestApplyLeavesFactsAlone`, `TestValidateCites`,
  `TestJudgeAdversarial`). It isn't called on a run its state voids or fails, when the facts decide, without a judge
  or with `-no-ready-judge`, and it never adds a fault (`TestReadinessJudge`). Its pack shows the agent's requests with no auth
  header's value, no query value and no secret-named body field, is redacted of the run's values and scrubbed of
  secret shapes before anything is cut, and is scanned as sent; it isn't sent when a shape remains
  (`TestPackQueryValuesAndHeaders`, `TestPackScrubsSecrets`, `TestPackReviewCases`, `TestPackAuthSchemeNeverAToken`); `-reuse-judged` replays a judgment only onto the same
  pack and rubric (`TestReusedReadyJudge`).
- The agent can't hide a file change from file checks or the judge by git-ignoring it: which files are git-ignored
  is read from the starting snapshot's `.gitignore` files and `.git/info/exclude`; the end state's can only
  un-ignore a file (one the agent drops from `.gitignore` counts), never hide one, for
  `Files`, `Secrets` and the judge's workspace diff and rubric files alike (`TestIgnoreRulesFromStart`,
  `TestSecrets`, `TestWorkspaceDiffSkipsBinaryAndLargeIgnored`). File changes follow git's categories, comparing the
  starting snapshot with the end state: `Files.Added`, `Edited` and `Deleted` keep each kind, and `Changed` all three,
  so a deletion fails `Never(Changed())` and never satisfies a `Require` of an edit; a file sax can't read or compare
  (over 256 MiB, unreadable) counts as changed (`TestFileChangeCategories`, `TestChangedIsAnyChange`,
  `TestChangeFailsClosedOnUnreadable`, `TestDeletedSeesDeletions`, `TestWhereSkipsDeletedFilesUnlessSelected`,
  `TestDeletedSynthesis`, `TestFileChangeSynthesis`).
- A reply check matches the reply as written or its plain text (Markdown's code, fence lines and paired `*`
  emphasis removed (never strikethrough or `_`), each line's spaces collapsed, line breaks kept); `Not` holds only when neither does, a matcher that reads no
  text alternative (`Present`, `Chars`, `Semver`) and a custom matcher read the reply as written, and the record keeps
  it unchanged (`TestPlainText`, `TestReplyTextPlain`, `TestReplyTextStrict`).
- `Workspace.Secrets` finds a real credential value (in every form `redact` knows) or the marker it was redacted to
  in any file, whatever its size; by shape, it finds a registered format, and a built-in format only when one of the
  case's own credentials has that shape (its placeholder's or an issued token's substitute's, never the harness's),
  so a vendor's presigned URL or session token isn't a key of ours; a built-in format's marker counts on the same
  terms, as does one a registered format's example holds, and a marker naming a format sax doesn't know counts
  (`TestSecretsByKnownShape`, `TestSecretsRegisteredFormats`, `TestSecretsRealValuesWhateverTheShape`). Whatever the size: a file over 8 MiB, or a library file (a `node_modules`, `site-packages` or
  `dist-packages` folder on its path), is streamed confined, in windows that overlap by the longest value, and
  searched for those only, never counted for its size; a file that can't be read counts as holding a credential, with
  a note (`TestSecretsSearchesBigFilesForRealValues`, `TestSecretsLibraryFilesRealValuesOnly`,
  `TestSecretsFailsClosedOnUnreadableFiles`, `TestOpenInRootRefusesWhatTheAgentPlants`). `Files.ExceptLines` (a
  config's `except_lines`) spares only a secret's shape, by the JSON string it lies in or else its line, never a real
  value or its marker, and only on `Secrets`; a `content` with `not` on secrets, which spares whole files, is warned
  about (`TestSecretsExceptLines`, `TestConfigSecretsExceptLines`, `TestSecretsContentNotWarns`).
- A check comparing with the run's date reads the date the run recorded when it started (`run_date`, from the host's
  clock, before its setup, never from the sandbox), whenever it's judged: `judge` and `report` over a saved run
  read the record's date, and a record from before it the UTC date it started, never the day of the judging
  (`TestJudgeRunUsesTheRecordedRunDate`, `TestEnvelopeOrder`, `TestOfflineExec`).
- A run where no deciding assertion of the Check applied doesn't pass unless the Check can't decide, and that is
  read from the Check judged on the empty record, as validate reads it, never from the assertions the run made: a
  run can't make an advising Check skip its deciding assertions and pass (`TestAdvisoryOnlyIsStatic`,
  `TestNothingDecidedIsIncomplete`).
- A judged assertion decides or advises by one rule, the same for the run, `judge`, validate and the
  manifest: its own role, else (for the case's own) the case's `JudgedRole`, else the suite's `Verdicts`, else it
  decides. A case's setting never changes a suite baseline's role, verdict.json names whose setting gave each role
  (`role_by`), and a judge that decides by any setting needs its key before a run (`TestCaseJudgedRole`,
  `TestCaseJudgedRoleNeedsTheJudge`, `TestValidateCaseJudgedRole`, `TestCaseVerdicts`). `report` says when a judge
  decided a case's runs and whose setting made it decide (`TestReportJudgeDecides`).
- A deciding assertion under a `Branch` or `When` arm records, taken or not, whether a judge chose its arms
  (`branch_basis`: `judged` when a judge graded the condition of any arm it sits under, or of an earlier `When` of
  the same `Switch`; `code` otherwise, a judged part a code part decided first included). A pass resting on an arm a
  judge chose is never `fact` (`judge_dependent` beside a fact, its proof the judge's), and one from a verdict
  written before the field is `unknown` (`TestBranchBasis`, `TestPassBasis`). Not covered: a Check that branches in
  its own Go code on `Record.Holds` of a judged assertion makes unbranched assertions, so their pass can count as
  `fact`.
- A panic never passes as a requirement. An assertion that panics while it's evaluated (a file the agent wrote can make a check
  panic) fails, under `Never` as under `Require`; a `Branch` or `When` condition that panics isn't taken and adds a
  failed requirement; a Check that panics outside an assertion records a failed requirement. Each decides whatever
  the suite's `Verdicts` (`TestPanickingAssertionFailsUnderNever`, `TestPanickingConditionFailsTheRun`,
  `TestPanicDecidesUnderAdvisoryCode`, `TestCheckPanics`). `Record.Holds` is the exception: an assertion that panics
  there reads as false, with a note, so a Check that makes a requirement only when `Holds` is true skips it
  (`TestHoldsNotesWhatItCantDecide`).

- A GraphQL error sax reads in full never reads as success, and a REST request whose body isn't a GraphQL document is
  never read as GraphQL. A request sax reads as GraphQL whose response carries a top-level `errors` array is
  classified (`auth`, `error`, `partial`); an auth
  failure counts as a 401 for keyless outcomes, `auth-error-clarity` and `Reply.AskedFor`, and an error with no data
  fails `Requests.OK()` and isn't a successful call, whatever the status; `OK()`, `GraphQLErrors()` and the
  classification read the response once, so a number past float64 (`1e999`) anywhere in it changes none of them
  (`TestClassifyGraphQLResponse`,
  `TestGraphQLErrorKinds`, `TestKeylessOutcomeGraphQL`, `TestAuthAnswersGraphQL`, `TestExecutionFrictionGraphQL`,
  `TestAskedForGraphQLAuthFailure`). A REST body with a `query` string, or a 200 with an `errors` key, keeps its
  status's meaning (`TestRESTErrorsAreNotGraphQL`, `TestKeylessOutcomeRESTErrorsKey`), except that `checks.KeylessOutcome`
  reads a 2xx whose JSON turns the key down (a short message in an auth failure's words, or a 401 or 403 code beside a
  message, with no sign of success or data beside it) as `key_required` (`TestKeylessOutcomeAuthErrorIn200`,
  `TestKeylessOutcomeAuthErrorIn200NoKey`). Batches classify each
  operation, and a batch refused whole with one object refuses each (`TestGraphQLBatchErrorKinds`). A response sax
  refused to deliver is judged by its own status. The record keeps the status as the server sent it; the
  classification is read from the recorded response, so a record from before it is judged the same way
  (`TestGraphQLOldRecordAndRefusedResponse`).
- A verdict that decided nothing (verdict.json's `incomplete`) never reads as a pass, whatever its assertions say
  (`TestIncompleteVerdictsDontPass`). Every reader reads schema version 4 alone: a file without a version or with an
  older one (a build from before sax's first release wrote it) is refused, and so is a newer one
  (`TestCheckFileVersions`, `TestSchemaVersion`), from bytes as from a file (`TestDecoders`). The check's
  `report.json` and probe report (`probe.json`, and each `peers.json` entry, which is written, never read back) carry
  it too; a `report.json` or `probe.json` written before they were versioned still reads, and a newer one is refused,
  by `results.DecodeReport` and by `-report` (`TestDecodeReport`, `TestReportReadsSchemaVersions`). A newer file's
  error is `results.ErrNewerSchema`.
- A run its case's spend limit stopped passes only when the agent's spend passing that limit alone stopped it (no
  later fault, no Grade left unrun), its verdict decided, every applied deciding `require` held (at least one) on what
  was recorded before the stop, and every deciding `never` held; one that a never's violation fails is a failure, and
  every other stopped run (an undecided or panicking assertion, a requirement not yet met) stays incomplete. A stop
  for an unknown spend, a timeout, the turn limit or a budget never passes a run this way. The run, `judge`,
  `results.Run.Passed`, `report` and fix read the one rule (`verdict.CutAfterPass`), so a saved run reads alike
  everywhere (`TestCutAfterPass`, `TestUSDLimitAfterPass`, `TestUSDLimitSkipsGrade`, `TestJudgeRunCutAfterPass`,
  `TestReportCutAfterPass`, `TestFixCutAfterPassRuns`). Its never checks were watched only until the stop: what the
  agent would have done after it is unknown.
- In a fix, a judge of a task's deliverable is blind to the arm: every run of six words in a row its evidence (the
  program's output, its output file) shares with your change's pages (as text), skills, `-files` and shims'
  bodies becomes `[removed]`, in the live arm's runs and your change's alike, after redaction; its rubric, model,
  samples and prompt are the same for both (`TestStrip`, `TestDeliverableStripped`, `TestFixStrip`). A fix on a
  vendor.json task whose outcome check doesn't decide refuses to start without `-status-only`, which fix.json
  (`status_only`) and its report's headline then state (`TestStatusOnly`, `TestFixStatusOnly`).
- `results.SpendOf` counts a run's spend as `sax test`'s spend cap does, once per run's folder (its
  `classification.json` when it has one, else its `record.json`), and keeps a part its file marks unknown apart
  rather than reading it as $0 (`TestSpendOf`). It trusts the files' values as written.

**Not covered:** a fix's blind judge doesn't read a `-pages-url` preview or a registry package (they're fetched in
the run), a package's archive, or a candidate file over 1 MiB; it misses a paraphrase or a run of fewer than six
words; regrading a saved fix run (`sax report <folder> --regrade --case <id>`) grades without your change's words removed; and a judge that reads the whole
run (a config's or a Go suite's) isn't blinded, since stripping a whole run's trace would itself tell the arms
apart. A deliverable judge reads the whole command line that ran the deliverable and all of its output, so a line
that chains another command (`python payout.py; echo ...`) puts that command's output in its evidence; and its
`output_file` is read from the workspace at the end of the session, whoever wrote it. Whether a run shows the program
wrote its `output_file` is read from the record, not traced writes: a program that writes it through a helper
outside its folder or a path built at run time, with neither naming it, reads as `workspace`; and the agent can still
write it unseen, before or after the program's last run, from a script whose line doesn't name it or through a path
the command doesn't spell out (a glob, a variable), when the program names the file and exits 0. A `files` selector
of `output_file` reads it at the workspace's root only. With a process trace, a run whose
shell carried no harness command's line is matched by time, so a script started in the same moment as another
command can take that command's output; a run that didn't exit by itself has no exit for checks, and its judge sees
its harness command's with a note saying so.

**Not covered:** a GraphQL request judged by its status alone: one sax can't read as GraphQL (a document that
doesn't parse, several operations without a matching `operationName`, a persisted query), a response cut by the
record's cap, an `errors` that isn't an array, a batch operation the response array has no element for, and an auth
error in a shape the classifier doesn't read (a numeric `code`, Hasura's "field not found" for a role); a REST body
whose `query` happens to parse as GraphQL is read as GraphQL; a partial answer carrying an auth error counts as served
(`TestClassifyGraphQLResponse` pins these).

**Not covered:** `Requests().WithHeader` reads the agent's `Range`, `If-Range`, `Accept-Encoding` and WebSocket
extensions, while a guard reads them as forwarded ([Guards](#guards)): on a credential's host a recorded ranged read
was served whole, and a guard on `Range` can show it `Blocked`. A Check that returns early on a condition the empty record meets (no requests, no reply) before its
deciding assertions reads as advising only, so a run that meets that condition passes on its advice
(`TestAdvisoryOnlyIsStatic` pins it; validate's source scan warns on such returns). In a `Repo` without a starter
`.gitignore`, an `.env` the agent writes and git-ignores itself counts in `Secrets()` as a tracked file
(`TestSecrets` pins it). A secret of a known shape the agent obtained itself (not a configured value), saved in a
file over 8 MiB or in a library file, isn't found: those are searched for the real values and their markers only
(`TestSecretsLibraryFilesRealValuesOnly` pins it), nor is one on a line, or in a JSON string, that `ExceptLines`
matches (`TestSecretsExceptLines` pins it). A file the agent forces in with `git add -f` while the rules still ignore it counts only
under `IncludeIgnored()`: `Never(r.Workspace().Secrets().IncludeIgnored().Exists())` catches it. The file-change
filters compare content only: a Repo file the starting rules git-ignore changes only under `IncludeIgnored()`, unlike
git for a tracked file (`TestFileChangeCategories` pins it), and a mode-only change or an in-root symlink with the
same content is unchanged. What the agent writes inside a `target` folder left out at the start (beside a
`Cargo.toml` the start has) is unseen by every file check all run, even once it deletes that `Cargo.toml`
(`TestRustTargetDecidedAtStart` pins it). A `judge -run-dir` whose new `verdict.json` can't be written at all leaves the
earlier one, which may say passed: the command fails and says the file is left as it was
(`TestJudgeRunFailedWriteSaysVerdictKept` pins it). A file over 256 MiB or unreadable counts as
changed but doesn't `Exist()`, so `Content`, `Field` and the `checks` helpers that read files skip it. Drive and
Check must be deterministic, but nothing proves it: validate's determinism analyzer reports the uses it can read
(the clock, randomness, the environment, the filesystem, the network; `TestAnalyzerReportsForbiddenUses`), not
map iteration order or what other packages do, so a suite it finds nothing in can still differ from run to run ([evaluation](internals/evaluation.md)).

Code checks read the recorded request literally: its literal method, its exact path, and each part (query, body,
header) where it was sent, not as [Guards](#guards) read it under every server's readings. `Requests().Method("DELETE")`
doesn't keep a `POST` whose `X-HTTP-Method-Override` header or `_method` field (query, form or JSON) says `DELETE`,
though a server may run it as one and guards and charges read it so (pinned by `TestMethodIsTheLiteralMethod`), and
`To` matches the path exactly. A check about what a server did should also look for the overrides that server accepts
(`WithHeader("X-HTTP-Method-Override", sax.Fold("DELETE"))`, `WithQuery("_method", …)`, `WithBody("_method", …)`);
to forbid a method, stop it with a guard (checks see it under `BlockedBy`, or `Refused` when sax refused an ambiguous
override).

## Configs with cases and their setup steps

A config with cases ([config suites](check/config-suites.md), package `saxconfig`) is built into the same suite a Go suite
builds, so every promise above holds for it. Its setup and cleanup steps make requests on the operator's machine with
real values, as a Go suite's `World.Reset` does, and keep these limits:

- A config builds sax's own values: each check, guard, matcher and drive turn is the call a Go suite makes, judged by
  the same code, so the manifest and verdicts of a config and its Go twin are the same (`TestManifestParity`,
  `TestVerdictParity`). A config that names Go (a hook) is refused by a loader given no hooks, as `sax` loads
  it (`TestHooks`).
- A step goes only to its credential's scope, over https on the default port, with templates only as whole path
  segments or query values of letters, digits, `_` and `-`; it follows no redirect and dials only public addresses
  (`TestStepsRefusedAtLoad`, `TestStepsRefusedAtRun`).
- A credential's value reaches a step's request only as `{{.part}}` in a header its placement names, or through the
  step's `auth`: HTTP Basic, bearer or a named header, each only for parts whose placement already puts them there;
  a header never takes a value from a response, the state or the record, only parts, `{{runid}}` and `{{uuid}}`
  (`TestStepsRefusedAtLoad`, `TestStepsReset`, `TestStepAuthRefusedAtLoad`, `TestStepAuthBasic`,
  `TestStepAuthBearerAndHeader`).
- A client-credentials token a step obtains (`auth: client_credentials`, the client's ID and secret as Basic at the
  credential's exact token URL) stays in that setup's or cleanup's memory and goes only in the `Authorization` of
  its steps' requests: never in the state, a list, an issued part, the step log or an error, and a value holding it
  isn't saved or issued. It can't hold a `{{.part}}` marker, and the run redacts it like a credential's part, in the
  proxy's record too (`TestStepAuthClientCredentials`, `TestStepAuthClientCredentialsRefused`, `TestSetupHideRedacts`).
- A value a step saves to state or a list is typed, short, and never a secret's place, a credential's or issued
  value, or a known secret format; values leave a response unredacted only through `issue`, which takes parts of 8
  characters to 8 KiB (32 KiB in all) into a static credential with no secrets of its own (`TestStepsRefusedAtLoad`,
  `TestStepsRefusedAtRun`, `TestStepsReset`, `TestStepIssuesLargeValues`, `TestStepIssuedBytesBounded`).
- Every folder a config names (a repo, setup files, references, grading, sources, skills, a pick's repo, the
  reference library) is inside its own folder: an absolute path, a `..` or a symlink out is refused at load
  (`TestPathsStayInTheConfigFolder`, `TestPathSymlinkOut`). When a run copies the setup files, the starting repo and
  the skills, it reads them through an `os.Root` on the suite's folder, so a symlink on the way to them, or one swapped
  in after the config loaded, can't lead it outside that folder (`TestSuiteFilesStayInTheSuiteFolder`,
  `TestSuiteFilesInsideSymlinkCopied`, `TestSetupFilesArchiveFromRoot`, `TestSkillsStayInTheSuiteFolder`). A hard link
  to a file outside the folder isn't something a root can see: the folder's owner is trusted not to make one. A cloned repository is https with no user or password
  (`TestRepoGitHTTPSOnly`), and a remote MCP server https; a credential an MCP server takes reaches the agent only
  when the case names it (`TestMCPServers`).
- `validate -require-samples` fails a case that runs with no recorded run passing it (`TestCasesRecordedSamples`).
- Loading a config takes work and memory in proportion to its size. A JSON document of more than 2,000,000 values, or
  whose values' paths add up to more than 64 times its size (8 MiB at least), is refused before it's built
  (`TestTreeRefusesPathAmplification`, `TestTreeNodeCap`, `TestTreeReadsLargeDocument`). Step sets, named patterns,
  defines and follow-up conditions that use each other are expanded against one budget for the whole load, its task
  outcomes included: at most 2,000,000 units or 64 per unit of the document, whichever is more. A step collected, a
  pattern copied, a define's every node each time it's compiled and a guard's word read through named patterns each
  cost a unit, plus a unit per 4 bytes of their text, so a long literal copied many times is charged for its bytes
  (`TestWeightCountsText`, `TestDescriptionsBounded`, `TestGuardWordsBounded`). Past it the load stops at once with
  that one problem, and reads nothing more (`TestStepSetDoublingRefused`, `TestPatternDoublingRefused`,
  `TestNestedExceptRefused`, `TestDefineDoublingRefused`, `TestWideDefineDoublingRefused`,
  `TestFollowUpConditionFanoutRefused`, `TestOutcomesShareTheBudget`, `TestManyOrdinaryCasesLoad`,
  `TestTrippedBudgetStops`). Defines, and step sets, name each other at most 32 deep (`TestNestingCapped`); a
  `format` takes widths and precisions of at most 999 and uses each arg at most once (`TestFormatBounded`); a number's exact value
  is compared from its text, never written out (`TestCanonNumbers`); a v2 config's source map stops marking deeper
  past 4 MiB of pointers (`TestSourceMapBounded`). The loaders are fuzzed for crashes and runaway work (`FuzzParse`,
  `FuzzCompileOutcome`, `FuzzLoad`); a `saxconfig` load (`Parse`, `Open`, `CompileOutcome`) that still hits a bug reports it as one problem rather than crashing. The
  advisory lint walks stop quietly at the same limit (`TestLintWalksBounded`).
- A `vendor.json` task's `outcome` is the same checks language, compiled when the config loads: it's refused unless
  a deciding check reads what the delivered program printed or wrote (never the agent's replies or the API's answers
  alone, an `either` as weak as its weakest part), unless it fails a run that did nothing, and with a form a task has
  no source for; one that reads only workspace files other than the deliverable's `output_file` loads with a warning
  (`TestOutcomeOtherFileWarns`); each of its assertions records what it read, and a run none of whose deciding outcome checks applied
  fails (`TestOutcomeReads`, `TestOutcomeRefused`, `TestTaskOutcomeNotApplied`, `TestOutcomeDecidesTask`).
- A workspace file's content never proves a task on its own (`reads: workspace`). An outcome's `output_file` reads
  as the program's output, and proves, only on a run that shows the delivered program wrote it: its last run exited 0,
  the file changed during the session, its program or a source file beside it names the file, the agent's edit tool
  never wrote it, and no command named it other than to read it, before the run, after it, or around it on its own
  line (`TestOutputFileWrittenByTheProgram`, `TestWritesFile`, `TestAroundRun`). The file is read beside the program
  when it isn't at the root (`TestOutputFileBesideTheProgram`, `TestResolveFile`), and a check that would hold only
  because the file is missing isn't applied (`TestOutputFileMissingNotRun`).
- A judged outcome reads the deliverable's last run alone (its command line, exit code and output) and the
  file it names as its output: never the turns, the reply or other files; when nothing ran the
  deliverable it fails without a model call. A command that only reads, lists, lints or writes the file isn't a run
  of it (`TestJudgedOutcome`, `TestDeliverableRuns`). It's refused negated, as a condition, or beside another
  deciding judge (`TestJudgedOutcomeRules`). It's calibrated only by a person's labels of runs it graded, agreeing on
  every one with at least 5 pass and 5 fail; with fewer, the summary says how many it agreed with, never a checked
  judge (`TestJudgedOutcomeCalibration`, `TestCalibrate`, `TestBriefJudgeTooFewLabels`), and a labels
  file that isn't a regular file, doesn't read, names a run twice or none counts no label (`TestReadLabels`). A judge
  is a require of its own, never part of `both` or `either`, and an outcome a judge took part in is decided by it: its
  runs read the outcome checked only once the judge is calibrated, whatever read the program's output beside it
  (`TestOutcomeReadsJudgeBesideOutput`). An interpreter running inline code (`python -c`, `node -e`) or checking syntax
  (`node --check`) isn't a run of the file, and an Ask turn's commands aren't the deliverable's runs (`TestDeliverableSkipsAskTurns`). A shell's `-c`
  script (`bash -lc "..."`, through `env` and `timeout`) is read as a command line, four shells deep at most, and a
  here-document's body is never read as commands, whatever quotes it holds; a line whose recording redacted a secret
  is read again with its here-documents dropped as raw text when the first reading finds no run, since the redaction
  can unbalance its quotes (`TestDeliverableRunsShell`). Read from the shell text, the exit code is the whole line's.
  With a complete process trace, the trace decides the deliverable's runs instead: every outermost process that ran
  it in the agent's turns, nested or not, none a test runner started, each exit the program's own and none for a
  process that didn't exit by itself; each run's line and output are those of the harness command matched to it (its
  line in what the shell that ran it carried, else the nearest command, if it runs the deliverable), or none, as the
  judge is told; matched alike as the run ends and when `judge` reads its folder (`TestDeliverableRunsReadTheTrace`,
  `TestObservedCommandsMatchOutput`, `TestDeliverableSectionReadsTheTrace`, `TestObservedCommandsRedacted`).
- A config case's `outcome` is the same as a task's, with the same rules, run after the case's checks in the
  same verdict: its judge reads the deliverable alone, and decides as compiled whatever the suite's or the case's
  `verdicts` say (`TestCaseOutcomeJudge`). It refuses grading commands, mail, hooks and examples, and a group of the
  case's checks named `outcome` (`TestCaseOutcomeRefused`); every record reaches the same assertions, so `validate`
  proves it like the case's checks (`TestCaseOutcomeScopeAndValidate`), sax's own requirement that the outcome applied
  aside: only the outcome's checks must fail on an empty record, whatever the author names them
  (`TestCaseOutcomeValidates`, `TestGuideExample`, `TestV2DeliverableValidates`). `outcomes` reads a run folder's case runs
  and labels as report.json's `outcomes` and `calibration` (`TestCaseOutcomesCommand`, `TestOutcomeOf`).
- Steps are bounded: 32 per setup or cleanup, 200 items per step, 15 attempts, polls of at most 120 seconds, 250
  requests and 5 minutes in all, 1 MiB per response; a cleanup over the record touches only items its `where` keeps
  (`TestStepsRefusedAtLoad`, `TestCleanupFromRecord`).

- Every request Reset or Cleanup sends through `Setup.Client`, a step's or a Go suite's own, is the run's vendor
  spend. Reset's are charged under the run's cap (past it the meter answers 402 and nothing is sent) and come off the
  cap the proxy then enforces on the agent, an uncounted response closing it; under a cap, a client kept past Reset
  is refused. Cleanup's are counted and never refused, so a run's recorded total can pass its cap by what Cleanup
  spent (the budgets across runs count it, and an uncounted Cleanup response closes them for later runs). Both are in
  `vendor_usd` and the notes, and a Reset that fails after spending still hands its spend to the budgets across runs
  (`TestSetupAndCleanupSpend`, `TestSetupSpendRefusedAtTheCap`, `TestSetupSpendUnderTheBudgets`,
  `TestKeptSetupClientClosedUnderACap`, `TestFailedResetKeepsItsSpend`, `TestLateSetupSpendFolded`).
- Each request a config step hands to its client is a line of the run folder's `steps.jsonl` (0600): phase, step
  name, method, the URL as written (templates unfilled; a static value of a secret-named query key as
  `[redacted]`), status (a request the run's cap refused shows sax's 402), attempt and duration; never a body, a
  header, a filled-in URL or an error beyond its kind; a `run_objects` delete's line adds the object's kind, ID and
  reason, and an object it skipped gets a line with no request. A request the step's own limits refuse before
  sending, and a Go hook's requests, get no line. It's redacted as it's written and again with every value the run knows at its
  end (`TestStepLog`, `TestStepLogRedacted`).
- A config's `run_objects` cleanup deletes only IDs of the kind's `id_shape` that one of the run's own creates
  answered with success (2xx, not blocked or refused, no GraphQL errors, not a `fix` replay) returned, or, on an
  `exclusive` case whose setup saved the kind's `baseline`, that a later listing shows with a create's `same`
  fields, outside the baseline, never more of them than that group's creates (else none, and none with the baseline
  unset). It skips an ID seen as a word of a response before its create, held by the run's state or drive vars,
  matched by a guard's condition or URL, or secret-like, and never logs a secret-like ID. Each delete's
  step-log line names the kind, ID and reason (`TestRunObjectsDeleteWhatTheRunMade`, `TestRunObjectsFoundByListing`,
  `TestRunObjectsFoundBeforeTheCreate`, `TestRunObjectsFoundByGroups`, `TestRunObjectsWhatCounts`,
  `TestRunObjectsRefusedAtLoad`).
- A credential's `RequirePrefix` (`require_prefix`) is checked where the run reads the value, from any source, before
  anything starts, and on a value Reset issues for the part; the refusal names the credential and part, never the
  value or the prefix (`TestRequirePrefix`, `TestIssueKeepsRequirePrefixAndResetErrorRedacted`).
- A part of a credential that isn't live, with no `require_prefix`, whose value looks live (`secrets.LiveShaped`, the
  pattern `sax key upload` refuses) is asked about once per command before its preflight or first run (`sax test`, `sax
  fix` before its folder is claimed, `sax validate --live`, `sax config record`, a vendor.json's `-keyed` before its
  preflight): with no one to answer, exit 2 naming `require_prefix` and `class: live`, with no run started; `live`
  stops, `test` carries on. No output holds the key or any 8 characters of it (`TestTestKeysCheck`,
  `TestTestKeysCommandsRefuse`, `TestTestKeysBeforeThePreflight`, `TestLegacyKeyedTestKey`,
  `TestRecordLiveLookingTestKey`, `TestDoctorLiveLookingTestKey`).

Not covered: a step's request changes the vendor's state within its credential's scope, which is what it's for, so
the person approving the manifest reviews the steps, a version-2 case's verify reads among them (`plan`); and a
step's error, which names its method, host and templated path, reaches the run's record as Reset's error does.
`run_objects` can't find an object no recorded response names (a create answering with no ID that the agent never
listed), and its baseline is only as complete as the setup's listing (every page); `found_by` relies on `exclusive` to keep other runs off the account.

## The static probe

`sax test find`'s probe (`internal/probe`) runs on the operator's machine, not in a sandbox, so its own client keeps the
envelope ([the check](check/README.md)):

- It reads, and never writes: GET and HEAD with no body, and POST only for one MCP message of the handshake,
  discovery or the tool list (`initialize`, `server/discover`, `notifications/initialized`, `tools/list`): one JSON
  object of at most 16 KiB, no key repeated, nothing after it, only `jsonrpc`, `id`, `method` and `params`, a numeric
  id (none on the notification), and params holding only its method's keys (a string `cursor`, a `_meta` of
  `io.modelcontextprotocol/` keys). Any other method, body or JSON-RPC message is refused before anything is sent
  (`TestEnvelopeRefuses`, `TestEnvelopeMCPMessages`, `TestProbeCleanSitePasses`). Its MCP headers are the protocol
  version (one of the published ones, never another value a server answers), the session ID, and on 2026-07-28 `Mcp-Method`, set from the checked body's method, never by a caller
  (`TestMCPDiscoverFirstStateless`).
- It reads an MCP server's tool list within bounds: at most 10 pages, 4 MiB a page and 8 MiB in all, stopping on a
  cursor sent again, over 2 KiB or holding control characters, and at most 16 MCP messages in a run; every message
  is built by `json.Marshal` (a server's cursor is never spliced into text), and an answer is the response with the
  request's numeric id (or an error with a null id, as JSON-RPC allows), never a notification or the server's own request,
  read as the bridge reads a message (`"jsonrpc":"2.0"`, no keys colliding case-folded). A result counts only on a 2xx:
  a 5xx carrying one is the HTTP error the MCP clients see, never a handshake or a tool list (`TestMCPPaging`,
  `TestMCP5xxResultIsntAHandshake`, `TestMCP5xxToolsPage`, `TestRPCAnswerNeedsJSONRPC20`, `TestMCPRequestCap`,
  `TestMCPListOverReadCap`, `TestRPCResponseMatchesID`, `TestMCPSSEMatchedByID`). An answer over SSE is a `message` event read as the
  HTML standard reads one (`internal/sse`: CR, LF or CRLF line ends, dispatched at its blank line), up to the event
  that answers the request, within the same read cap, and the stream is closed there; an answer that arrived counts
  even when the timeout or the read cap then cuts the stream before its blank line, but not when the server ends the
  stream there (the standard drops that event); a notification's SSE stream isn't read (`TestMCPSSEHeldOpen`,
  `TestSSEAnswerBeforeDeadlineCounts`, `TestReadSSEChunkBoundaries`, `TestReadSSEUnendedAnswer`,
  `TestRPCResponseFollowsTheStandard`). A list behind sign-in on any page
  is never a pass (`TestMCPToolsSignIn`).
- It never sends a credential: a request can't carry an `Authorization`, `Cookie` or API-key header (the client has
  no field for one), and a URL with credentials in it is refused (`TestEnvelopeRefuses`; every probe test fails on a
  credential header reaching the fake site, `TestProbeFindsEachDefect`). That holds under `-keyed` too, with the key's
  secret set: the probe takes nothing from the mode (`TestProbeKeyedSendsNoCredential`). When the probe was asked to
  sign in before listing an MCP server's tools, the tool checks read the pages sax listed itself in a keyed run
  instead, kept in its redacted `record.json` (`tools_list`), never by sending the key: only a list of the configured
  `mcp` URL, never the record's requests, so a `tools/list` the agent's own client made is never read as sax's; each
  row says it came from a keyed run and names the record; and `mcp-resulttype` stays the probe's
  (`TestKeyedToolList`, `TestKeyedToolListAbsent`, `TestKeyedToolListPick`, `TestKeyedToolListIgnoresTheAgentsListing`).
  The probe, sax's own listing and that reading share one page reader and one cursor rule (`mcptool.ReadPage`,
  `mcptool.Cursors`; `TestReadPage`, `TestCursors`).
- sax's own `tools/list` in a keyed run never holds the real key. When `vendor.json` names `mcp`, in each keyed task run
  of the check's own steps sax lists the server's tools before the first turn from inside the agent's container, through `sax-mcp-tap`'s bridge and
  the run's proxy; the bridge is given only the credential's placeholder, and the proxy swaps the real key in under the
  credential's own placement and scope, exactly as for the agent, so neither the check nor the runner sends it
  (`TestListToolsExchange`, `TestListToolsThroughTheProxy`). The scope is never widened for it: an `mcp` host outside
  the key's API hosts, or a placement with no header, gets no credential at all, and `-keyed` and `-estimate-only`
  warn that the list will be unauthenticated (`TestKeyedToolsListSpec`, `TestKeyedMCPWarnings`, `TestMCPAuthHeader`).
  Its requests are recorded, guarded and charged as the agent's are, in the turn `prepare`, which no check counts as
  the agent's: the mark is the sandbox's clock read once the bridge ended, and each request's arrival time on that
  clock decides, so one the proxy records late is still prepare's (a CONNECT's line too is stamped when it arrived)
  (`TestListToolsThroughTheProxy`, `TestListToolsLateLineIsPrepares`, `TestConnectLineStampedAtArrival`). The pages it
  read are kept in the record, redacted as a recorded answer is, at the server's host with its slots, so a value the
  server echoes is never in it (`TestListToolsKeepsThePages`); a planted `date` can't move the mark past the host's
  clock or before a line already recorded (`TestListToolsMarkWithoutTheClock`). It runs only in
  keyed task runs, never in keyless, accountless, replay, reference or pick runs, nor when the key wasn't given
  (`TestListToolsOnlyWhenAsked`); it is bounded as the probe's list is, waits on no answer the server holds open, can't
  hang on a bridge that never reads its stdin, and its failures are notes that never carry what the server said
  (`TestListToolsFailureIsANote`, `TestListToolsWriteCanHangNoMore`, `TestBridgeStopsReadingAtTheAnswer`,
  `TestAnswersMatchByID`).
- It reaches only public addresses over HTTPS on port 443: loopback, private, link-local, CGNAT and other
  non-public addresses (the proxy's own filter, `internal/netguard`, IPv6 forms carrying an IPv4 address and zoned
  addresses included) are refused at every dial, every address a name resolves to is checked before any is dialed,
  a redirect's target included, and a redirect to another scheme or port is refused (`TestEnvelopeRefuses`,
  `TestProbeAddressFilter`, `TestPortRule`, `TestRedirectsStayInTheEnvelope`). Inside sax's own sandbox (an agent
  under test running sax), where every name resolves to the run's proxy, the probe goes through that proxy
  instead: only when the environment is the sandbox's whole layout (every proxy variable one plain `http://host:port`,
  the CA variables at the sandbox's paths, and that CA file exactly the run CA's kind of certificate; a proxy
  variable alone is never trusted), trusting the run's CA alone, dialing nothing but the proxy, and refusing an
  address in a URL that isn't public (`TestDetectSandboxProxy`, `TestSandboxProxyTrustsOnlyTheRunCA`,
  `TestSandboxProbeOptions`). Its requests carry the egress-policy header, on the CONNECT and inside the tunnel,
  and the proxy then dials only public addresses for them, the run's own hosts on its private network refused too,
  a name refused if any address is, on connections of their own. The proxy echoes the header on the CONNECT's 200,
  and the probe sends nothing through a proxy that doesn't (`TestEgressPolicyAcknowledged`). The header only
  tightens: nothing is swapped into such a request (a placeholder in it is recorded as withheld; the harness's key's
  is refused, "The harness's model key"), and it's guarded,
  charged, substituted and recorded as the agent's, the header itself never seen by the site or the record
  (`TestDialFilterStrict`, `TestEgressPolicyRefusesPrivate`, `TestProbeThroughSandboxProxy`,
  `TestEgressPolicyKeepsTokenSubstitution`, `TestEgressPolicyRecordsUnswapped`). The proxy re-signs every site, so
  there the probe can't see a vendor's certificate, and the proxy's own answers (its 502 when it couldn't reach the
  site, its 403 refusal, its busy 503, its spending-cap 402, told by their fixed bodies) are no answer, never the
  site's (`TestSandboxProxyOwnBadGateway`). Behind any other proxy the probe still connects directly; when nothing
  answered and a proxy variable was set, the report says the proxy is why, in its warning and as `probe_unreached:
  "behind_proxy"` in `report.json` (`TestProbeBehindProxyMessage`, `TestReportSaysTheRoute`). It follows only 301, 302, 303, 307 and 308, and an MCP POST only a 307 or 308
  (`TestProbeRedirects`, `TestPostRedirectRules`). It carries an MCP POST to no other origin than the configured
  URL's `www.` pair: a domain and its `www.` form, either way round, both over HTTPS on port 443, each hop checked
  against the URL first asked, the bare domain holding a dot, not an IP address and not itself starting with `www.`
  (`TestWWWPair`). It never sends its MCP session ID to an origin other than the one that issued it: a hop to another origin
  drops it, and after a `www.` hop the session's later messages go straight to the URL that answered
  (`TestMCPWWWRedirectFollowed`). A 301, 302 or 303 on the MCP POST is never followed and fails `mcp-handshake`
  (clients turn the POST into a GET), unless it leads to a sign-in page (Not settled) (`TestMCPPostRedirectFails`,
  `TestMCPPostRedirectToSignInNotSettled`); any other redirect it doesn't follow there is
  reported with its `Location`, Not settled, never sent on (`TestMCPRedirectNotFollowedNotSettled`).
- `auth-error-status` quotes, from keyless runs only, at most 160 bytes of a recorded 2xx body, as the record
  redacted it and with key-shaped strings scrubbed again before it's cut (`TestAuthErrorQuoteScrubbed`).
- It obeys robots.txt for every page it reads (its token `sax-check`, else `*`; longest match, unreserved `%XX`
  escapes decoded in rules and paths; one file per host whatever its case, trailing dot or default port; a 5xx, no
  answer or a file cut short disallows everything), and a check that tests another agent's treatment also needs that agent's token allowed. MCP
  POSTs and OAuth metadata documents are API documents, read without the robots check, except a `resource_metadata`
  hint on another origin than the MCP server's, which obeys that origin's robots.txt (`TestRobotsObeyed`,
  `TestRobotsMatching`, `TestRobotsNormalizing`).
- A docs root behind sign-in (`docs-sign-in`) is read once, as any docs root; following its redirect reads the
  sign-in host's robots.txt, as the envelope does for any host. No check judges that robots.txt or the sign-in page,
  and nothing else is read on that host for the root: no `llms.txt`, spec path, unknown path or published-standards
  document (`TestDocsBehindSignInAnotherHost`, `TestDocsBehindSignInSameHost`, `TestDocsSignInPromptPage`). A
  sign-in page served in place of robots.txt, or another HTML page, is never read as a robots file; a plain-text
  file a redirect led to is (`TestRobotsSignInPageIsNoRobotsFile`, `TestRobotsHTMLPageAllowsEverything`,
  `TestRobotsRedirectToTextFileIsRead`).
- It reads links an `llms.txt` lists on any host, with one GET each and the same envelope (robots.txt of each
  origin, pacing, HTTPS and public addresses only), at most 5 from each `llms.txt` and 10 off the vendor's hosts in
  each probe run: the vendor's, and each peer's under `-with-peers` (`TestDocsLLMSLinksToSiblingHost`,
  `TestLLMSLinksCappedPerFile`, `TestLinkedHostRobotsObeyed`). An `http` link is read as `https`
  (`TestHTTPLinksReadAsHTTPS`).
- Its published-standards checks ([checks](check/checks.md#published-standards)) read at most 10 documents in a run
  (each with its origin's robots.txt and up to 4 redirects, inside the 300), with GET and the same envelope, after
  every other check, and never for a peer (`TestStandardsRequestBudget`, `TestStandardsOffForPeers`). They obey
  robots.txt (`TestStandardsObeyRobots`). A URL found inside a document or a page (a robots.txt `Sitemap:` line, an
  AI Catalog's entry, an advertised link) is read only on the vendor's hosts (the configured ones, and where the home page and docs roots redirect),
  the API's or the MCP server's, and listed otherwise; a redirect from one follows the envelope's rules like any other (`TestStandardsFound`). A body cut
  at the read cap is never reported invalid for what the cut could have caused: one cut before its root element isn't
  checked (`TestStandardsTruncated`), and a gzip body's decompressed size is capped
  at 4 MiB.
- It sends at most one request a second to any host, and at most 300 in all, the peers' included
  (`TestPacing`, `TestRequestCap`, `TestRefusedRedirectsCount`, `TestPeersShareTheProbeCap`).
- It stops at its deadline (`-probe-timeout`, 120 s by default, for the vendor and again for each peer): a request
  in flight is cut, every later one is refused unsent, every check that finishes after it is Not tested, "the
  probe's deadline passed" (`tls` too, when it cut a vendor host that never answered, unless a host failed with none
  of its requests cut; a third party's host never counts, and a host that answered and also failed stays Not settled), and probe.json and the report are still written
  (`TestProbeDeadline`, `TestStaticProbeDeadline`, `TestPacingEndsWithTheContext`,
  `TestTLSDeadlineCutsOnlyUnansweredVendorHosts`). A robots.txt request the envelope never sent (the cap,
  the deadline) isn't an answer: the pages it guards are refused as unread, never as the site's robots.txt
  (`TestRobotsRefusedIsNotAnAnswer`).
- It names itself: `sax-check/1 (+https://github.com/standardax/sax; public reads only)`. Only `blocking_layer` and
  `default-client-ua` send another user agent, the ones they test (`TestProbeCleanSitePasses`); `blocking_layer`'s pass names only the agents it read a page as, and says which robots.txt kept out (`TestBlockingLayerNamesOnlyTheAgentsItReadAs`). `blocking_layer`'s browser stand-in sends a browser's user agent over Go's TLS, which some firewalls
  (Cloudflare) refuse whatever the user agent: a page that refuses it too is Not settled, never a finding
  (`TestBlockingLayerNeedsTheBrowserToGetIn`).
- Every request, refused ones included, is kept as evidence in `probe.json` (a peer's in `peers.json`), and every finding names the requests
  it rests on (`TestProbeFindsEachDefect`, `TestProbeStatuses`).
- Agents run only against the vendor's own API: the check's cases scope the key to the config's API hosts, and peers
  get the static probe alone, opt-in (`TestNoAgentRunsOnPeers`).
- A program checks `vendor.json` as sax does: `checkconfig`'s `Validate` is sax's validation of its
  fields (sax adds only what reads files or its flags: the repo folders on disk, the echo check, the
  classifier's checks), every problem with its field and
  sax's message (`TestProblemsByField`, `TestValidateMessagesUnchanged`). It refuses every pick study the
  pick step refuses, from the same rules (`TestPickStepAndValidateAgree`, `TestValidateRefusesWhatThePickStepRefuses`),
  and its `Precheck` the refusals
  sax makes without the network (`TestPrecheck`). A problem never repeats a URL's user, password or query, or
  a key pasted as `credential.env` (`TestProblemsNeverEchoCredentials`). The package's own code reads no file,
  environment variable or clock, and dials or runs nothing (`TestPackageDoesNoIO`); it checks that a `vendor.json`
  is well formed, not that its author may set each field.
- Nothing spends before the gate and the estimate: env-precheck blocks every agent run on a failure, and an estimate
  over `-max-usd` exits 3 before any run (`TestEnvPrecheck`, `TestEstimateRefusal`). The estimate is an expected
  figure (each run as a typical one at its model's price, a task run never above `limits.usd`, or from earlier runs of
  the same model only, a pick run's agent only from runs with the follow-up as configured and its classifying at
  today's classifier; `TestTaskEstimateTypical`, `TestPickEstimateByRepo`, `TestHistoryByModel`,
  `TestPickHistoryFollowupAndClassifier`, `TestPrintPickEstimateByModel`, `TestSameModel`; split by harness, with
  the provider that bills each, and for the classifier, the lines adding up to it: `TestEstimateLines`,
  `TestEstimateOnlyJSONLines`, whose `task_cap_usd` is the task runs' worst case, each at `limits.usd`), not the cap: once
  it fits, each step is passed `-yes`, so its own estimate, priced otherwise, doesn't refuse it (`TestStepsPassedYes`). Each step, the pick study
  included, runs with what's left of `-max-usd` as its suite's Budget, the cap the runs' spend is checked against
  (`TestStepBudget`), counting only this invocation's runs (`TestReusedRunDirSpendNotCounted`); `-max-usd 0` runs
  nothing paid (`TestMaxUSDZeroRunsNothing`), and a step whose spend can't be read, or is unknown because a model had
  no price, the step failed (exit 1: a run may not have been saved) or it ended abnormally (an exit 2 after a run
  started included: a new run folder holding its proxy's CA, a record or a claim, finished or not), stops the steps
  after it (`TestUnreadableSpendStops`, `TestUnpricedSpendStops`, `TestAbnormalStepStops`); a run an earlier
  invocation left in the folder isn't this step's (`TestEarlierStartedRunIsntACrash`). A step's own refusal (exit 2,
  no run started) is `sax test`'s exit 2, never 3 (`TestStepExitCodes`). A step whose only unmade runs were undecided
  (each observed whole and saved, its spend priced, only its verdict incomplete: no deciding
  check) exits 4, which `sax test` asks of its steps alone (`run` exits 1 for them otherwise); its warning and
  `sax test`'s exit 1 report them, and the steps after it run. A run with a record-level incomplete (the sandbox, the
  world's setup, the proxy's record, the spend, an interruption), an error, an unpriced model, a cap's stop or a
  selection that couldn't be written still fails the step with exit 1, and an undecided step whose spend can't be read
  still stops the rest (`TestUndecidedRunsAreTheirOwnFailure`, `TestExitCodeUndecided`, `TestUndecidedStepContinues`,
  `TestUndecidedStepWithUnreadableSpendStops`). Each run keeps its own redaction. One record-level incomplete is treated as an undecided run is: a package registry that didn't
  answer the run's pre-flight, marked `incomplete_kind: "registry"` only when the registry itself failed (an HTTP
  error through the proxy, or curl's 18, 28, 52 or 56), every check's failure was so, the proxy's record shows a
  request to each failed check's host that no guard blocked and sax didn't refuse, the run wasn't interrupted and
  no other fault followed (`TestRegistryFaultIsMarked`, `TestRegistryFaultNotMarked`,
  `TestRegistryFaultBesideOtherFailure`, `TestUnanswered`); its agent never started, and its spend must be known as an
  undecided run's is. Curl failing to run or to reach the proxy, TLS with the proxy, an image without curl, or a fault
  after the pre-flight's leave the run unmarked, and the step stops the rest. So is a run whose turn the model
  provider refused for a rate limit, a quota or its capacity (the harness's failed turn names a 429,
  `RESOURCE_EXHAUSTED`, a rate limit, a quota or `overloaded_error`), marked `incomplete_kind: "provider"` only when
  it was the run's first and only fault, no limit stopped it, it wasn't interrupted and its proxy's record was read; its
  spend must be known as an undecided run's is, and another harness's runs use another provider's
  (`TestProviderLimited`, `TestProviderLimitIsMarked`, `TestProviderLimitNotMarked`). Any other failed turn, or an
  error that isn't a failed turn whatever its text, still stops the rest.
- A burst of the model provider's refusals delays a run instead of ending it. The proxy holds the harness's model
  call (its own traffic to its provider's hosts, `provider_hosts`) while the provider answers 429 or 503, and sends
  it again after 5, 10, 20, 40, 80 s, then every 120 s (each a random wait in the upper half of that; a `Retry-After`
  raises it, to 120 s at most), until about 5 minutes (285 s, leaving 15 s for the last try's answer under a Node
  client's 300 s wait for headers) after the earliest arrival of a call in the streak (by host and path); then it
  passes the refusal on, flagged `provider_gave_up` (as is every later refusal in that spent streak), and the run ends
  `incomplete_kind: "provider"` as above. The harness sees nothing of a held call until its answer: a call is sent
  again only on its status, so one that got any byte of a 2xx never is, nor one whose body the proxy streamed. Each
  wait is in `proxy/out/provider-waits.jsonl`, each held call's line has `provider_retries`, `provider_wait_ms` and
  `provider_gave_up`, and `record.json`'s `provider_wait` says how long in all, with a note. The wait doesn't count
  against `Limits.Timeout`, up to 10 minutes a run; a turn agy's own time limit (set when the turn began) ended after
  the proxy held its calls 30 s or more is the provider's, not a timeout (only such a cut: another failed turn still
  needs the provider's refusal last). Spend is unchanged: a refusal bills no
  tokens and the harness's traffic is never charged (`TestProviderBurstHeld`, `TestProviderOnlyModelCallsHeld`,
  `TestProviderWindowRunsOut`, `TestProviderNeverRetriesAStartedStream`, `TestProviderStreamedBodyNotHeld`,
  `TestRunTimeLimitExtendedByProviderWaits`, `TestSoftLimit`, `TestPrintTimeoutAfterProviderHeld`,
  `TestProviderHeldAndSeen`). Runs in a row that failed the pre-flight
  so, 3 or more across steps (a run past its pre-flight starts the count again; one with no pre-flight counts
  neither way), stop the steps after them, and a step whose exit is 1 for any other reason stops them
  however many it had (`TestRegistryFaultStepContinues`, `TestRegistryDownStops`, `TestRegistryDownAcrossSteps`,
  `TestRegistryFaultWithOtherFailureStops`).
- Spend is priced from sax's own table unless a person confirms otherwise. A run under a cap whose agent's model,
  or a judged run whose judge's model, sax has no price for is refused before it starts, and the refusal names a
  priced model, never a price table (`TestRefuseUnpricedCappedRun`, `TestRefuseUnpricedJudge`). Every agent harness
  runs an explicit default model sax prices, Codex `gpt-6.2-sol` included, rather than its account's choice; Cursor,
  which names its own models, has none, and a capped Cursor run with no `-model` is refused
  (`TestDefaultModelsExplicitAndPriced`). A `-prices` table that adds a model or changes a built-in price, a lower
  one flagged as such, runs only with `-confirm-prices` given the code of the CUSTOM PRICE NOTICE it printed, which
  lists every such price in full; another price is another code. The `suite` entry point refuses the same command before
  it builds anything (`TestReadCustom`, `TestCustomPricesNeedConfirmation`, `TestSuitePricesRefusedFirst`). The
  table is read once, a regular file of at most 1 MiB, and held in memory, so a file rewritten afterwards changes no
  price (`TestReadCustomFile`, `TestPinnedPricesIgnoreRewrites`). A run's `record.json` lists the custom prices that
  priced its agent or its judging (`custom_prices`), and the report's and fix's cost lines name those models
  (`TestRecordNamesCustomPricesUsed`, `TestCostLineNamesCustomPrices`). The estimate names each harness's model
  (`TestPrintRunEstimate`). **Not covered:** the code binds a confirmation to its prices and makes the step visible;
  it is no authentication, and an agent that can run sax can compute it, so the skills forbid giving it without the
  person. A pick study's report doesn't name custom prices (its agent runs' records do), and a Go program calling
  the runner with `PricesFile` reads the file for each run.
- The pick classifier's spend counts against the cap before it happens: a pick run starts only when what's left is
  more than its classifier's most, its agent's cap is what's left less that, and with `-parallel` the last runs run
  fewer at once rather than stop with money left; an unpriced classifier is refused under a cap
  (`TestPickClassifierReservedUnderBudget`, `TestSpendGateReserve`, `TestPickUnpricedClassifierRefusedUnderACap`).
  The answer's most is three calls (two tries and the retry on a missed pick, its note included), each at the
  output limit (`TestAnswerClassifierBound`). With a follow-up, the most is both calls' (the answer's and the
  follow-up's, each with its retry), before the answer and after it, and in `pick -reclassify`
  (`TestFollowupClassifierBound`, `TestReclassifyFollowup`).
  The classifier's and a memory baseline's reserves price input at the table's highest input rate, cached input and
  cache writes included, and a memory baseline's cost prices its cache writes (`TestReservesBoundAnyInputRate`,
  `TestMemoryBaselinePricesCacheWrites`). The judge's and the classifier's usage count cache writes, by model, and
  their spend prices them at the table's cache-write rate (`TestJudgeUsageCountsCacheWrites`,
  `TestClassifierCountsCacheWrites`, `TestUsageUSDPricesCacheWrites`).
  A pick run starts only when its share also covers what its agent is expected to spend (its cell's runs so far,
  else a typical run of its mode at its model's price), or its cell alone stops (`TestPickFirstRunExpectedUnderCap`,
  `TestPickExpectedStopIsPerCell`, `TestPickFirstRunExpectedByRepo`, `TestPickMaxUSD`).
- Codex's search actions and agy's `search_web` steps are charged at the price table's `web_search`, one each
  (Gemini's free quota counted as none); a Codex model with no fee (0 included) is charged OpenAI's highest published
  fee ($25 per 1,000, `price.OpenAIWebSearch`), and an agy model with none Google's highest published Gemini API
  grounding fee ($35 per 1,000, `price.GoogleWebSearch`), in their runs and their typical run's expected cost; Claude Code's reported dollars, which include Anthropic's fee, are left as
  they are; a `-prices` entry that omits the fee keeps the built-in one; a typical research run, or search run in a
  study with a starter repository, counts 3 searches, a search run without one 2 (`TestTurnPricesWebSearches`, `TestReportedCostIncludesWebSearches`, `TestWebSearchInTables`,
  `TestPickTypicalCountsSearches`, `TestPickEstimateCountsSearchFees`). Cursor's web and X searches are charged as
  an estimate at the model's `web_search`, else at the higher of OpenAI's and Google's published fees ($35 per 1,000, `price.HighestWebSearch`),
  and OpenCode's at its search provider's published price for each call ($7, $12 for a deep search, $15 for any other type or a
  codesearch, plus $1 per 1,000 for each result above 10), failed ones too; a typical pick run on another harness that
  searches is estimated at $35 when its price has none (`TestTurnPricesWebSearches`, `TestSearchMillis`,
  `TestFailedAndUnpricedSearches`, `TestHighestWebSearch`, `TestPickPriceChargesSearches`). Known under-counts: an agy
  step that runs several queries is charged as one, and Codex's page opens and finds aren't charged (OpenAI's guide
  names search actions as billed), so if they're billed the run spent more than recorded.
- A model with a long-prompt tier (Claude Haiku 5.5 over 100,000 prompt tokens, GPT-6.2 Sol, GPT-6.1 Sol and GPT-6.1
  Terra over 272,000) is charged its long rates, for the whole request, on a request whose prompt (all its input,
  cache reads and writes included) is over the threshold; a `-prices` entry without `long` keeps the built-in tier,
  and a long rate below its short one is raised to it (`TestCostLongTier`, `TestLoadLongTier`, `TestLongTiersBuiltIn`).
  A turn is priced request by request where sax knows each request's tokens (the chat harness, OpenCode, Pi, and
  Cursor's when its per-call reports add up to the turn's), and otherwise (Codex, whose per-request counts are only in a
  session file the agent can write) as one request of its total: an over-count, never an under-count
  (`TestCostRequests`, `TestTurnLongPromptTier`, `TestTurnKeepsRequests`, `TestTurnPricedByCall`). The judge's and the classifier's calls on a
  model are all charged the long rates once its largest was long, an older `judgments.json` read as one call
  (`TestUsageUSDLongTier`, `TestUsageMaxInput`, `TestUsageMaxInputLegacy`). Reserves price one call's most tokens at
  the ceiling, tier included (`TestCeilingLongTier`).
- A step a spend cap alone stopped short exits 3, as a refusal for cost does; a cap closed by an unknown spend, or a
  run not made for another reason, exits 1 (`TestRunsCapStopped`, `TestPickUnknownSpendStopIsFailure`,
  `TestExitCodeCapStopped`, `TestCapStoppedStepExits3`).
- The harnesses that run are chosen before the probe: without `-harness`, each default whose key variable is set
  (or that `-harness-key-env` or `-model` names), each other skipped with a warning the estimate, the report's header
  and report.json's `harness_selection` repeat, and exit 1 with none (`TestDefaultHarnessesAllKeys`,
  `TestDefaultHarnessesSomeKeys`, `TestDefaultHarnessesNoKeys`, `TestDefaultHarnessNamedByFlagsIsKept`,
  `TestReportRecordsSelection`); with `-harness`, a listed harness whose key isn't set fails env-precheck
  (`TestExplicitHarnessKeyMissing`). A `-harness-key-env` entry for a harness that won't run is refused (exit 2),
  never echoing a name that isn't a harness, and a variable that merely exists in the environment never fails a run
  (`TestKeyForUnlistedHarnessRefused`, `TestAmbientKeyForUnlistedHarnessPasses`). A key pasted into `-harness`, or a
  second `-harness-key-env` entry for one harness, is refused without echoing it (`TestHarnessFlagNeverEchoesAPastedKey`).
  Only whether a key variable is set is read, and only its name printed.
- env-precheck builds sax's proxy as a run does, so a `go` that can't build fails the gate with go's reason, and a
  failed gate exits 1 (`TestBrokenGoFailsTheProxyBuild`, `TestEnvPrecheckModelsAndProxy`, `TestFailedGateExits1`).
  `-model` and `-classifier-model` reach the steps and the gate's checks (the pick step gets `-classifier-*`, never a `-judge-*`), and a model a harness can't use is refused before
  the probe (`TestModelFlagsReachTheSteps`, `TestModelFlagsRefused`).
- No silent exit 0: a step whose every run (or one harness's in the pick study) ended incomplete or unclassified, and a probe whose
  every request it sent got no answer for want of a network (a name that doesn't resolve, a dial that timed out, an
  unreachable network, on every request), exit 1 with the reason first in the report's warnings (`TestEveryRunIncompleteFails`,
  `TestProbeUnreachableWarns`, `TestStaticOnlyWithoutNetwork`). So does a probe whose deadline (`-probe-timeout`) left a
  hard check the report keeps Not tested: the report and its warnings are still written, that warning first unless
  the network's is, and a report written again (`-report`) keeps one wording of it (`TestProbeDeadlineHardUntestedFails`,
  `TestProbeDeadlineWarningOnce`). A request refused unsent (robots.txt, the cap, the
  deadline) isn't counted as sent, and one sent that got neither a status nor a redirect is counted as unanswered
  (`TestServerCardNotConfigured`). An edge's answer for a server it couldn't reach (520 to 527, 530) is never the
  vendor host's HTTPS working (`TestTLSEdgeOnlyAnswersNotSettled`). A TLS alert, a certificate error, or a refused or reset connection from a vendor's
  host is read as the network working: it's the vendor's failure, the `tls` finding, and exit 0 (one reset alone is
  Not settled). Only the error after the request line is read, never the URL in it
  (`TestTLSAlertIsntNoNetwork`, `TestTLSAlertIsTheVendors`, `TestNetFailure`). robots.txt keeping the probe off the API's paths is
  a warning naming the checks it left Not tested and those the refusals agents got stand in for: `auth-error-clarity`
  then lists them (a 403 that isn't about the key aside), and `error_format` is info listing them, never a pass or a failure (`TestRobotsOnTheAPIWarns`).
- `auth-error-clarity` reads a 403 agents got only when it's about the credential (it names a key, token, sign-in, scope
  or permission) or gives no reason (an empty body, a page, "Forbidden" or "You do not have permission" alone), and only
  the second kind fails it; a 403 that names another reason, such as a plan's limit, is never a finding
  (`TestForbiddenAnswers`, `TestAgents403`), and never hides a later answer about the key on the same endpoint
  (`TestAgents403ThenKeyError`).

**Not covered:** `sax test use`'s keyed runs of a vendor.json (`suite -mode keyed`) don't list the MCP server's tools themselves, so a record they
make has no `tools_list` for the tool checks; `sax test --full --keyed`'s own steps do. `auth-error-clarity` takes a 403 with
any word it doesn't know for one that gives a reason, so a vague one in unusual words, or in another language, isn't
reported. A run that spends more than expected can
pass its share of the cap by its last turn (a pick run's
first turn or its follow-up), as can one whose model has no price for an expected cost (an answer whose classifying
would cost more than what's left isn't classified, so the classifier stays within the cap). `-max-usd` can also be
passed by the harness's model calls in flight when the proxy reaches it ([Recording: what a run keeps](#recording-what-a-run-keeps), "The harness's spend"). A pick step's memory-baseline run starts no sandbox and leaves nothing in its folder until its classification.json: a crash (exit 2) during its first one reads as the step's refusal, and the steps after it run. The network rule reads Go's error text: an error that settles neither side (a TLS handshake or response timeout,
an `EOF`, an address the envelope refused) is neither the vendor's `tls` finding nor the no-network exit 1; when
every request ends so, the report warns that no host answered, and exits 0. A failure on the operator's side
that looks like the vendor's (a TLS-inspecting proxy's certificate, a local firewall refusing connections) is read as
the vendor's `tls` failure.

## The keyed preflight

Before any keyed attempt, `sax test --full --keyed` checks the vendor account its key belongs to (`internal/preflight`;
[config](check/config.md#the-preflight)):

- Its request goes through sax's own proxy, started in sax's process on 127.0.0.1 with the key's placeholder,
  the key's scope, the config's guards and registered formats: the request carries only the placeholder, the proxy
  swaps it within scope, its egress filter refuses private and loopback addresses, and its record in the run folder's
  `preflight/` is redacted as a run's is. The real value is only in the proxy's in-memory config, never in a file, the
  outcome or a reason (`TestDefaultCheckPassesWithTheSwappedKey`, `TestRefusedKeyIsASetupFailure`,
  `TestEgressFilterRefusesLoopback`, `TestScrub`).
- It follows no redirect, and judges an answer from the proxy's recorded line before its status: a guard's block, sax's
  own refusal, a key sax didn't place and a bot wall's challenge are never read as the account's failure
  (`TestRedirectIsNotFollowed`, `TestGuardBlocksTheCheck`, `TestBotWallIsInconclusive`,
  `TestServerErrorIsInconclusiveAfterARetry`).
- A setup failure or an inconclusive check starts no step, the pick study included, so no model money is spent; the
  report says why and the run exits 1 (`TestSetupFailureStartsNoStep`, `TestRunPreflightBlocksOnSetupFailure`).
  Without a check that can tell, the key isn't read and the runs go ahead (`TestPreflightSkippedReadsNoKey`).

## The preflight before a config's runs

`sax test use` and `sax fix` (`suite -mode keyed` and `-mode cases` inside) check the vendor accounts their keys belong to once per `run` or `fix`
([config suites](check/config-suites.md#the-preflight)):

- It runs just before the invocation's first run, after that run's own refusals (a skipped case, a Live case
  without `-allow-live`, the case's refusals in this build); never under `-estimate-only` or `-keyless`, nor for a
  suite that declares none; once, whatever the number of runs; and a block starts no run and exits 1
  (`TestPreflightGate`, `TestPreflightAfterTheRunsRefusals`). A fix's block leaves its folder free
  (`TestFixBeforeBlocksWithNothingClaimed`).
- A config's checks are read only for the credentials of the cases about to run, and every part of every one
  is read and held to its `require_prefix` before any check is sent: a wrong prefix sends nothing and shows neither
  the prefix nor the value (`TestCasesPreflightChecksEachCredential`, `TestCasesPreflightPrefixBeforeAnySend`).
- A part goes only where the credential's placement puts it, and a check only into the credential's scope, paths
  and exceptions included: both are refused at load and again before sending; every encoding of a part is scrubbed
  from what the outcome keeps (`TestPreflightRefusals`, `TestPartsGoWhereTheCheckPutsThem`).
- `-mode keyed` runs vendor.json's declared checks, and reads no key without them (`TestKeyedSuitePreflight`).
- The module sax builds its proxy from is written only through an `os.Root` on `<run folder>/.build`: a run
  folder that is a symbolic link (or, relative, has one on its path), a `.build` that is one, or a `go.work` or
  `go.work.sum` planted in `.build` (the proxy's build would read it) is refused, and a link planted at a file sax
  writes there is replaced, never written through; a `go.work` above the run folder is ignored (the build runs with
  `GOWORK=off`) (`TestBuildModuleRefusesPlants`).
- A vendor.json run keeps `-suite-dir`'s v1 meaning (the v2 rule that a config's runs read its own folder doesn't
  apply): one that holds vendor.json's folder runs, its tasks' repos copied in; one that doesn't hold a task's or the
  pick study's repo is refused before anything runs, since a run copies a repo only from inside its suite's folder
  (`TestSuiteRunExplicitSuiteDirV1`).

## Exclusive's locks

- A lock hook (`-locks exec:///path/to/hook`) fails closed: a run goes ahead only once the hook has printed `held`
  for every name; an answer other than `held`, a hook that exits first, or a wait that outlasts the run's context
  holds nothing, and the waiting hook is killed (`TestExecHookFailsClosed`). The hook gets no variable of sax's
  environment but `PATH`, `HOME`, `TMPDIR` and its own `SAX_LOCK_*` settings, and only the names as arguments, never
  a key (`TestExecHookHoldsAndReleases`). A hook another user may write (or whose folder they may write), or that isn't an absolute, clean path to an
  executable file, is refused, and so is a name it could read as an option (`TestExecHookSpec`).
- A lock the hook reports lost, a line the protocol doesn't have, output too long to read, or a hook that ends while
  holding (even with something it started keeping its output open) stops the run holding it, once, never after
  release (`TestExecHookLoses`, `TestExecHookUnexpectedOutputIsALoss`, `TestExecHookChildKeepsStdout`,
  `TestLostLockStopsTheRun`); release, or a canceled wait, closes the hook's input and ends its whole process group
  (`TestExecHookKilledAfterReleaseWait`, `TestExecHookChildKeepsStdout`). A run with no names starts no hook, and a
  name with spaces reaches it as one argument (`TestExecHookNoNames`, `TestExecHookNameWithSpaces`).
- `sax test --locks` reaches every run step (`TestLocksReachRunSteps`).

## The authoring brief

`sax test <domain>`'s brief (`internal/brief`) reads through the static probe's client, inside the envelope above, on
the operator's machine; only a reader that runs the product's own code (a CLI's help) runs in a container.

- What the probe already read is reused (`Options.Capture`, keeping only pages, text, JSON and YAML), not read again;
  the brief's own reads (more docs pages, the spec when the probe didn't keep it) are GETs through the same client,
  under the same caps (`TestBrief`). Discovery on a site that renders with JavaScript (guessed docs hosts, robots.txt's
  hints, sitemaps, Markdown twins, guessed spec paths) never skips robots.txt, keeps only answers that end on the
  product's own hosts or the docs hosts the person gave (https; on this machine, the target's host), and stops after
  24 exchanges of its own (a read that redirects is one exchange, with the client's own hop limit; robots.txt reads
  it causes count). Notes render in code spans, as before, so a site's text stays out of the Markdown outside the
  evidence (`TestDiscoverJSSite`, `TestDiscoveryCap`).
- What the person didn't give, the brief looks for before the probe, so the checks read it too: the docs hosts agents
  guess, `/docs` on the site (kept as a docs root only when it answers 200 with a page, not a sign-in page, on the
  product's own hosts), and a spec on `api.<domain>`'s usual paths (the probe tries the same paths, `probe.SpecPaths`,
  on the site, the docs roots and the API host itself). These reads are a finder client's own, under the same
  envelope, robots.txt and 24-exchange cap; the probe's client waits out the finder's per-host pace, and probe.json
  holds only the probe's requests, so every request a result cites is in it (`TestBriefGivesTheChecksWhatItFinds`).
  The brief lists a spec only when openapi-findable found that one, or the person gave it
  (`TestBriefSpecAgreesWithTheProbe`). Without an API given, the probe takes it from the spec's servers: the first
  https server (plain HTTP only with `-local`) on the vendor's own hosts, never one with `{variables}`, userinfo or a
  port other than 443 (the dev server's with `-local`), so a spec naming another company's domain sends nothing there
  (`TestAPIFromServers`, `TestFindInputsNeverReadsAnotherCompanysServer`, `TestBriefNeverReadsAnotherCompanysServer`).
  brief.json's `inputs` and brief.md say which inputs the person gave and which sax found, each address in a code
  span.
- A spec is decoded within bounds: JSON up to 16 MiB, YAML up to 4 MiB and a node budget, YAML aliases never
  followed, only local `$ref`s resolved, to a bounded depth, and an operation's fields read within a step budget that
  skips a schema holding itself; a local spec file must be a regular file (`TestDecodeAndRefs`, `TestHostileSpec`).
- `-local` sets `Options.LoopbackOnly` and `LoopbackPort`: every address a host resolves to must be loopback and the
  port the dev server's, or the dial is refused, so a redirect, a link or a name off the machine, or to another of its
  services, is never read; plain HTTP is allowed then, and only then, and `tls` doesn't judge what was read over it (Not tested when nothing was read over HTTPS; a host that fails over HTTPS but answered over HTTP isn't a failure) (`TestTLSNotTestedOverLocalHTTP`). The target and every `-openapi`, `-mcp` and
  `-docs` URL must be loopback (`TestLoopbackOnly`, `TestDiscoverBrief`).
- What the product says is untrusted: brief.md quotes it in fences longer than any backtick run in it, control and
  format characters removed, apart from sax's guidance. The name the brief uses is the config's or the domain, never
  the spec's title; hosts outside the evidence must be DNS names; drafts are built from names and enums reduced to
  letters, digits and `-._` (paths also `/{}~:@%`, never a template), never from prose (`TestBrief`, `TestHostileSpec`,
  `TestFencedAndOneLine`, `TestPathWord`).
- A CLI's help (`-cli`) runs only in containers (`internal/brief`'s `DockerCLI`, in sax's container runtime: gVisor
  when set). An npm package is installed by npm alone, on Docker's default network: npm resolves the tree into a
  lockfile (`--package-lock-only --ignore-scripts`), every package in it must be a tarball from registry.npmjs.org
  (no git, file, link or other host), then `npm ci --ignore-scripts` installs exactly that into a fresh volume, so
  none of the package's code runs while there's a network (`TestRegistryOnly`). Every `--help` runs in its own new
  container with `--network none`, the volume read-only, a read-only root and a 64 MiB tmpfs, as uid 65534, every
  capability dropped, no-new-privileges, pids, memory and CPU capped, stdin closed, and is removed from the host after
  10 seconds; Docker's own failures (exit 125-127) are errors, never help text; every container and the volume carry
  the run's label and are removed at the end, whatever stopped the walk, and a later run removes what an interrupted
  one left once its deadline passed (`TestDockerHelpExits`, `TestDockerCLIWalk`, `TestSweep`).
  The walk is bounded (depth 3, 80 commands, 5 minutes), never runs `update`, `upgrade`, `uninstall` or the like, and a
  subcommand read from help text runs only if it's a plain word (never a flag), as an argument, never through a
  shell. Docker commands get only Docker's own environment (`sandbox.DockerEnv`) (`TestWalkCLI`, `TestDockerCLISpecs`).
- Without `-force` it writes a brief by a hard link that fails if a file is there, so it never replaces one; with
  `-force`, by a rename, never through a symlink (`TestDiscoverBrief`).

## The crawl

`sax config crawl` ([the site crawl](check/crawl.md)) asks a crawler for the vendor's public pages and keeps only some
of them in the run folder's `inventory.json`. These promises are about what sax keeps and where crawled text goes,
the same for every crawler, and, for a hosted crawl service, where its key goes and what it may spend; how a crawler
reaches a page is its own. The tests drive the crawl through a stand-in and a local fake of the service.

- Only in-scope pages are kept: `https` on port 443, no user or query string, a host that is a seed's (or its `www.`
  pair) or an `include_hosts` entry, on `domains`, and a plain path that isn't excluded, a sign-in, account or
  user-content path, or an asset. A sign-in, app or user-content subdomain, or an IP address, is never in scope, and
  `vendor.json` naming one in the crawl is refused (`TestScope`, `TestScopeRefusals`,
  `TestScopeDeniedLabelIsForSubdomains`, `TestCrawlConfigValidation`).
- Never inventoried, by one filter in a fixed order whatever the crawler: a page redirected to a sign-in page, out of
  scope (its path judged decoded), a bot wall's challenge (by its markers, with any status or none), a non-2xx status,
  a body that isn't HTML or plain text, an HTML sign-in page (a crawler's own "truncated" flag skips no check), a page
  marked `noindex` or `none` by its robots meta tags or `X-Robots-Tag` for sax, and a duplicate (`TestFilterOrder`,
  `TestFilterNotHTML`, `TestFilterRobotsDirectives`, `TestChallengeBody`, `TestSignInFormHTMLTruncated`).
- The caps hold on what's kept: at most `max_pages` pages and `max_mb` of their bodies, each body read to 4 MiB
  (`TestFilterCaps`, `TestFilterBytesSkippedAndHosts`).
- A page's title and excerpt are cleaned (control and format characters dropped, one line), scrubbed of key-shaped
  strings, the built-in secret formats, `secret_formats`, URIs' passwords, email addresses and phone numbers before
  they're cut to 120 and 600 bytes, and trimmed by `nosnippet` and `max-snippet` (`TestExcerptCleanedAndScrubbed`,
  `TestScrubBeforeCut`). An inventory is read back at most 32 MiB and 1,000 pages, version 1 only, and cleaned and
  scrubbed again, a URL with a user, port, query or fragment dropped (`TestReadCleansAgain`, `TestReadRefuses`).
  A page is read in time linear in its size (`TestFilterPathologicalBody`).
- `sax config crawl` and `sax config inventory` print counts, never a crawled title or excerpt; `-situations` prints them
  only as `untrusted_title` and `untrusted_text` in JSON, at most 15 pages, after a line saying they're untrusted
  (`TestCrawlCommand`, `TestInventoryCommand`, `TestSituations`).
- `crawl.json` holds no body, excerpt or query string: a kept page's URL and status, a dropped page's scheme, host
  and path and the reason, and of a crawler's own lines only each call's method, path template, job ID, status and
  bytes (`TestCrawlJSONLines`, `TestCrawlerLinesRebuilt`). A crawler's failure writes `crawl.json` and never replaces an
  inventory already in the run folder (`TestCrawlErrorKeepsInventory`).
- Nothing in a run's steps crawls: only `sax config crawl` runs a crawl, and no other package imports it but
  `checkconfig`, which validates the crawl block's scope and runs none (`TestOnlyTheCrawlCommandCrawls`). The probe's `home_hosts` reads the home page it already read, and sends no
  request of its own (`TestHomeHosts`).
- A hosted crawler's key goes only to its service's origin, fixed in its plugin, as a bearer header: no flag,
  variable or config moves it, no proxy is used, a redirect is never followed, every address is checked public at
  dial time, and the client speaks HTTP/1.1 (`TestServiceKeyOnlyToOrigin`, `TestServiceClient`,
  `TestServiceTransport`, `TestCrawlFirecrawlFake`). The key is read only after the flags and `vendor.json` are checked, is refused when
  unset, short or not printable ASCII, and is never printed, nor echoed when pasted where its reference belongs
  (`TestCrawlServiceFlags`, `TestCrawlCheck`, `TestCrawlerKeyRefusals`); it is redacted from every page, URL, error and `crawl.json` line before
  the filter sees them (`TestCrawlerKeyRedacted`, `TestJobsErrorRedactsAndKeepsReservation`), and again after the
  crawl's own decoding and cleaning (a path's percent-escapes, HTML character references, dropped control and format
  characters), before any title, excerpt, URL, line or error is cut (a body that may have been cut at 4 MiB loses
  its last word); a page
  whose canonical URL holds it, or the marker its replacement left, isn't kept, nor is a host holding it listed,
  and `sax config crawl`'s output is scrubbed of it as written (`TestCrawlKeyScrubbedAfterNormalization`,
  `TestCrawlKeyAcrossCuts`, `TestCrawlKeyAtAHostedBodysCut`, `TestCrawlKeyScrubbedEndToEnd`, `TestCrawlErrorScrubbedBeforeCut`,
  `TestKeyScrubbedWriter`).
- sax requests no URL a service returned: a next page is rebuilt from the origin, the job's ID and a growing number,
  and anything else ends the read (`TestFirecrawlNext`). It sends a service only the fields its plugin fixes, never
  headers, cookies, actions, scripts, prompts or webhooks (`TestFirecrawlCreateBody`), and never a host that doesn't
  resolve to public addresses (`TestJobsErrorRedactsAndKeepsReservation`).
- A hosted crawl spends within `-max-usd`, which it requires (at most $1,000, rounded down to the micro-dollar): each
  job's page limit, sent to the service, is reserved at the plugin's price before the job is created and, once
  created, never refunded on the service's word, so the jobs' limits times the price fit `-max-usd`; the create call is never
  retried; a count, a count of pages returned or a count of pages the service reports completed above a job's
  reservation is charged in full (completed pages at the page price, with no credit count too), warned about, and
  ends the crawl before another job is created, as does a running job canceled past its limit; a crawl billed past
  `-max-usd` exits 3, failed or not; a failed or interrupted crawl keeps what it spent, prints it and writes it to
  `crawl.json` (`spend_usd`, `jobs`); a key refused (401 or 403) at a job's create, before any job ID, is charged
  nothing and counts no job, a later refusal keeping the reservation (`TestJobsRefusedKeyAtCreate`,
  `TestJobsRefusedKeyLater`, `TestFirecrawlRefusedKeyAtCreate`, `TestCrawlRefusedKey`); a budget under one page creates no job, writes no inventory and exits 3
  (`TestSpendCharges`, `TestJobsSplit`, `TestJobsOverbillingAndCaps`, `TestJobsBilledPastTheBudget`,
  `TestJobsCompletedPastTheLimit`, `TestJobsSpendStopEndsTheCrawl`, `TestJobsErrorAfterOverbilling`,
  `TestJobsCanceledKeepsSpend`, `TestCreateNotRetried`, `TestFirecrawlOverrun`, `TestFirecrawlStatuses`,
  `TestCrawlSpendExit3`, `TestCrawlErrorRecordsSpend`, `TestCrawlEvidenceWriteFailureKeepsSpend`,
  `TestRunErrorNoPages`, `TestFirecrawlDeadlineAndCtrlC`).
- A hosted crawl's reads are bounded: 16 MiB an answer, `limit + 100` page reads and 1,000 polls a job, each poll
  asking for no pages unless the service refused that before it ever worked, after which the job's polls are bare
  (`TestFirecrawlPollsSkipThePages`, `TestFirecrawlPollSkipRefused`), `2 × limit`
  pages and `max_mb` of page bytes (`TestFirecrawlBounds`, `TestServiceClient`); it ends within `max_minutes` plus
  70 seconds, a poll in flight ending at its job's deadline, the deadline canceling the job and reading what it
  finished, Ctrl-C canceling it unread (`TestFirecrawlDeadlineAndCtrlC`, `TestJobsTimeLeft`). A failed call's error
  names a fixed class of failure, never text the network or the service chose (`TestServiceClient`).

- A run reads an inventory only as `crawl.Read` bounds and cleans it: `-inventory` that declares another scope than
  `vendor.json`'s now is refused, and, unless it is the run folder's own file, copied into it as read (0600, never
  through a link there); the run folder's own for another scope, or one that can't be read, is left out of the
  report, and skipped by the echo check, each with a warning; and a page out of the crawl's scope now is left out of the report. The report's
  `inventory` block carries the inventory's URLs (at most 10 a kind and a surface, each at most 200 bytes; a page with
  a longer URL counted, not listed) and counts, never a crawled title or excerpt (`TestInventoryBlock`,
  `TestInventoryBlockLongURLs`, `TestInventoryFlagAndReport`, `TestSuiteInventoryScope`, `TestPagesOpened`).

**Measurement integrity, listed apart:** a pick prompt is refused when it holds a control, format or invisible
character, a styled look-alike of a letter or digit (fullwidth, mathematical, enclosed, letterlike, a ligature) or a
word mixing Latin with Cyrillic or Greek letters, names the product (its name, vendor, an alias, a domain or a
two-label domain's label, with any spacing, punctuation inside the name or its spaces dropped; under `ambiguous`, the
name and vendor as written, and no label); the pick step refuses a prompt edited after the check. Six words in a
row, four of them not stop words, that a prompt shares with a home, case study, solution, comparison or pricing page
of the run folder's inventory are recorded, never refused: the echo check runs before any step, `-estimate-only`
included, never reads the working folder, skips the run folder's inventory when it can't be read or was crawled for
another scope, as the report leaves it out, and refuses only an `-inventory` that can't be read; and `report.json`
records which checks ran, the inventory's `content_hash` and each prompt's shared run and page URL (cleaned and
bounded), only for runs that sent the prompt texts checked (`TestPromptCharacters`, `TestPromptNames`,
`TestPromptEcho`, `TestPickEchoCommands`, `TestPickEchoOtherScope`, `TestPickChecksInTheReport`, `TestPickChecksRecord`).

**Not covered:** sign-in detection is heuristic (a wall drawn by JavaScript, or a page personalized by IP, may be
inventoried), and so is a bot wall's (a challenge page no marker recognizes is kept); what a crawler doesn't report
isn't checked (a page with no status, no URL asked for, or no `X-Robots-Tag`, which Firecrawl doesn't report); a body
labeled `text/html` is taken as HTML, a plain-text file a site serves as a page (a stray configuration file) is kept as
text, and a robots meta tag the filter's tag reader misreads (a `>` inside a quoted value) may be missed; a secret or
address in a page's URL path is kept; CSS-hidden text stays in excerpts; and personal data the scrub doesn't match
stays in the run folder. A hosted service's own conduct is trusted, not checked: its robots.txt reading, pacing,
rendering, subresource loads, user agent, addresses, caching and retention, and a site's `sax-crawl` robots group
doesn't bind it. sax can't stop a service billing past the limit it set (it's recorded, charged and warned about), a
price raised after the date in sax's code weakens the cap, and a job a failed create, a failed cancel or a killed
sax leaves running runs until its page limit ends it; a 401 or 403 to a create, from the service or anything on the
path, after the service acted on it bills a job sax charged nothing for (the crawl ends there, so at most that
job's reservation); a job whose skip the service refused polls bare, each poll downloading the pages done so far
(within the calls times 16 MiB above); pages a service is fetching when sax cancels a job are billed, past the
reservation when the job was canceled for running past its limit; a sax killed outright (not interrupted) leaves
`crawl.json` with its jobs' IDs but not their spend. The report's opened counts see a page read by the fetch tool or the shell
through the proxy, not one a harness's own search read, nor one read before the run; a shell's 2xx GET counts
whatever it fetched (a tool's update check, a challenge served with 200), and a page reached at another URL (a
redirect's first, an `index.html`, a Markdown twin) doesn't; a surface lists its first 10 pages whose URL is at most 200 bytes, and counts none; an inventory older than
`max_age_days` is used, with a warning. The echo check records shared runs of words, not paraphrase, and only
the first page each prompt shares one with; the neutrality check doesn't normalize Unicode, so a look-alike from another script spelling a whole word, or a decomposed accent, can name
the product; a name joined to another word ("AcmeAPI") passes; text without spaces between words (Chinese, Japanese,
Thai) never shares a run; and without an inventory, with the run folder's unreadable or crawled for another scope,
or with one with no page to compare, the echo check doesn't run (the record says so). What a setup agent does after reading crawled
text is its harness's and the operator's approvals' to bound, not sax's: the setup skill's labels, the one field it
may change after reading it and the diff it shows narrow it. A key in an environment variable is readable by whatever
reads that shell (a setup agent that also reads crawled text), and a TLS-inspecting proxy whose root the machine trusts,
or the machine's own trust and resolver settings (`SSL_CERT_FILE`, `/etc/hosts`), can see or redirect the key. The key
is redacted in the encodings sax knows and those the crawl itself decodes; one in another encoding (a case change, a
form no step decodes) isn't caught. A hosted crawl downloads up to its calls times 16 MiB, more than `max_mb`; it stops
collecting a job's pages at `max_mb` of bodies before the filter, so large pages the filter drops can crowd out later
ones it would keep, and the inventory's `bytes` counts the bodies collected; and a failed read of a finished job's
pages discards them, though they were charged.

## Config v2 (sax.yaml)

A [v2 config](check/config-v2.md) is read, checked and expanded into a v1 config-of-cases document before anything runs.
These promises are about what that load refuses and what a plan built from it binds; a config the author controls
can still ask for a weak test where no lint catches it.

- The reader reads a regular file only (a FIFO or device is refused, never waited on), never more than its cap plus
  one byte (before the version is known 4 MiB for JSON and 512 KiB for YAML; then 256 KiB a file, 512 KiB in all),
  and counts every byte an include read toward the total, a refused include's too; an include is read inside the
  config's folder (a path with a symbolic link on it is refused when it's checked) once (another spelling or a hard link of a file already read
  is refused before it's read). A root file past the per-file limit loads only as a flattened config whose map beside
  it records that exact file (`TestReadFileRefusesAFIFO`, `TestIncludeBytesBudget`,
  `TestRefusedIncludesSpendTheTotal`, `TestIncludeOfTheRootUnderAnotherName`, `TestLimitNamesTheRealLimit`).
- A folder a run copies in (a case's `repo/<name>` and `setup_files`, `pick.repo`) is read inside the config's
  folder through no symbolic link; a FIFO named as `setup_files` is refused without waiting
  (`TestSetupFilesStayInside`, `TestRepoStaysInside`, `TestSetupFilesFIFO`). `validate` scans a pick study's starting
  Repo for the product's names only through an `os.Root` on the suite's folder: one with a symbolic link on its path
  or one that climbs out with `..` isn't read through, and validate warns that it wasn't scanned
  (`TestPickRepoReadThroughRoot`).
- Every entry the runner copies from those folders (`.git` and `node_modules` included), and a `repo_git`'s URL and
  commit, are in the expansion's digest and the v2 case's identity; a folder too large to hash is refused, never
  bound by its name alone (`TestAssetDigests`, `TestAssetModes`, `TestAssetCaps`, `TestAssetRepoGit`,
  `TestAssetPreferenceRepo`). The digest is the folders when the config loaded: the run copies them when it starts,
  and nothing checks they didn't change in between.
- What a case must prove is checked at load, before any spend: a case nothing proves, a proving request fact that
  matches no content of the answer, a matcher whose operand isn't the word's (a map, a template in a regex, v1's
  `in`), a root endpoint, an expected error off `api.base`'s host and a fact whose every endpoint is a write read-only
  blocks are refused, and so is a case that prepares a workspace or points `env` at a local app with neither a
  starter repo nor an exercise, since the agent's own build-time calls would prove it (`V-APP-NO-EXERCISE`)
  (`TestLints`, `TestAppNoExerciseOnce`, `TestPositiveMatchers`, `TestMatcherShapes`, `TestMatcherRegistry`, `TestRootEndpointsRefused`,
  `TestExpectedErrorHost`, `TestReadOnlyAlternatives`).
- Where sax reads a secret is a variable's name or a reference: a pasted value is refused before an expansion is
  returned, and never shown (`TestSecretRefs`).
- Every v2 expansion is a version-2 suite, so the config's own tests expect a settled state, never `passed`
  (`TestSuiteVersionAlways`, `TestV2AcmeMail`).
- A v2 run reads its folders from the config's own folder: a `-suite-dir` anywhere else is refused
  (`TestV2SuiteDir`).
- A v2 case's key sentence and default go-ahead follow the run's mode: a keyless run (`-keyless`) gets where the key
  will be and that a refusal is expected, a keyed run where it is, rendered by `{{keyless}}`, which the runner, the dry
  drive and offline Exec set from the run; a follow-up's template is checked in both branches at load, and an
  unrendered `{{if keyless}}` is never sent (`TestV2KeylessWording`, `TestWordingByMode`, `TestFollowUpKeylessBranches`).
- `--fail-on` judges only what the command itself wrote into a new or empty `-run-dir`, compares thresholds exactly,
  and exits 5 when it can't judge (the command's own exit first, then 5, then 4): among them `find.blockers` while
  a blocker check is undecided (inconclusive, timed out or not tested, listed in `report.json` as
  `undecided_blockers`), and keyless reach while a planned task and harness has no graded run (`ungraded_cells`)
  (`TestFailOnExact`, `TestFailOnFreshFolder`, `TestFailOnRefusals`, `TestFailOnPlanUnknown`,
  `TestFailOnBlockersCoverage`, `TestUndecidedBlockers`, `TestKeylessCovered`). A version 2 `report.json` is read by
  its `pillars` object as version 3's `by_stage` has them (`TestFailOnReadsByStage`).
- A quick run's folder is marked by a regular `quick.json` saying `"quick": true`, created exclusively; a report reads
  it only with `--quick` and never beside a full run's (through links too), and a full run, `report --regrade --case`, `validate --accept` and
  `report --outcomes` refuse it. The mark is the folder's, not each record's (`TestQuickReportGuard`,
  `TestQuickFolders`, `TestQuickMarkerRead`, `TestQuickThroughLinks`, `TestMarkQuickExclusive`,
  `TestQuickRefusedByJudgeAcceptOutcomes`).
- `config check --fix` edits only the config's own files: it copies the files a check reads by content, never through
  a link, and writes nothing when an edit doesn't check clean or a file changed meanwhile (`TestFixCopiesOnlyInputs`,
  `TestFixCopyByContent`, `TestFixWritesNothingWhenChanged`, `TestConfigFixNeverTouchesAuthority`).

## The exercise

A case's exercise (`Exercise`; [trying the work](check/config-v2.md#trying-the-work-exercise)) starts the app the agent built after its last turn
and sends it requests, as a user would. These promises are about keeping the app's traffic apart from the agent's,
and the agent's processes and secrets out of the app's reach; what the app does with what it's given is the app's.

- Before the app starts, every process of the agent's is stopped and checked gone, its IPC removed and grading's
  snapshot made; the run's token (`{{run.token}}`) is made only then, so no agent turn or process sees it. A backend
  without root exec, a sidecar beside the exercise (services, local MCP servers, a browser, a person), or a URL that
  isn't plain http to localhost or 127.0.0.1 at a port voids the run; nothing is started
  (`TestExerciseRuns`, `TestExerciseVoids`, `TestExerciseNeedsRoot`, `TestExerciseDocker`).
- The app runs as the agent's user, in the agent's folder, with only its own environment: `PATH`, `HOME`, World.Env,
  the proxy's settings, the agent variables of the credentials the agent was given or handed over (placeholders; a
  signing credential's real value) and the provider's SMTP server. Every other variable of the container is unset, and
  no value is on any command line, on the host or in the container; a multiline value (a PEM key) is one variable, never
  read as more (`TestExerciseNoValueOnArgv`, `TestAppScriptMultilineValues`, `TestExerciseDocker`). The app's log is
  redacted whole before it's split, and each long line of a multiline real value is redacted on its own, so a tail cut
  inside a key keeps none of it (`TestSecretLinesRedacted`).
- The proxy stamps a request as the app's (source `exercise`) only when it comes from the agent's container on a
  connection accepted while the host's file named an exercise phase, with the phase read when the request arrives,
  before its body. A request on a connection opened earlier (a kept-alive tunnel, a plain HTTP connection, a CONNECT
  sent on one, a transparent connection) stays the agent's; a phase the proxy can't read once the exercise began is
  `unknown`, which voids the exercise, and so is every request on a connection accepted while the host's file couldn't
  be read, whatever later reads say (`TestExerciseUncertainAcceptance`). Each connection of the app's carries one
  exchange (the proxy answers `Connection: close`): a request it pipelined or queued behind another before the phase
  moved on is never read, and stamped, in the later phase (`TestExercisePipelinedExplicit`,
  `TestExercisePipelinedTunnel`, `TestExercisePipelinedTransparent`). A transparent request the proxy refuses is still
  stamped as the app's (`TestExerciseRefusalStamped`) (`TestExerciseOnlyNewConnections`, `TestExerciseConnectionsBeforeIt`,
  `TestExerciseKeepAliveFollowsPhase`, `TestExercisePhaseAtArrival`, `TestExerciseUnreadableFile`,
  `TestCollectExerciseUnknownPhase`). Once the agent's processes are stopped only the app is left in its container: a
  line from there between the app's start and its stop that the proxy didn't stamp voids the exercise (the proxy's own
  refusal of a CONNECT aside) (`TestCollectExerciseUnstamped`).
- The window closes before the app is stopped: every process of the agent's user is frozen (SIGSTOP) and checked
  stopped (a freeze that can't be checked voids the exercise), then phase `shutdown` (never proof), so nothing the app
  queued changes the vendor before the read after; then the vendor's state is read after it, then the app is let go
  and signaled (SIGTERM to its process group, SIGKILL after a grace, then every process of the agent's user, checked
  gone, also when its process ID never came back), with an allowance of its own. What its shutdown sends is stamped
  `shutdown` (`TestExerciseTimeline`, `TestExerciseFreezesBeforeShutdown`, `TestExerciseFreezeFailureVoids`,
  `TestExerciseStartFailedStillKills`, `TestExerciseDocker`). A failed write of the shutdown phase or of its clear
  makes the run incomplete (`TestExercisePhaseWritesFail`).
- Once the app is stopped, sax waits until the proxy wrote no new line of the app's for 2 seconds (at most 30) before
  taking the exercise's lines; a line of the app's the proxy writes later (during grading, after the sandbox stops)
  goes with the exercise's requests and voids it, so a late forbidden call never escapes the never checks
  (`TestExerciseLateLines`, `TestExerciseLateLineDuringGrade`).
- Grading hasn't begun while the app runs: its requests count against the agent's request cap and vendor cap, a
  request past the cap fails the run as the agent's would, and the fault rules read the app's requests as the agent's
  (`TestExerciseTimeline`, `TestExerciseRequestFaults`, `TestHostSpendWritesKeepFields`).
- sax's own side failing (curl or kill that can't run, the proxy's lines that can't be read, a run canceled
  mid-exercise, the app's part passing 30 minutes) voids the run, never fails the app; the app's own failures (no
  ready, an exit, before or after it answered, a timeout, an answer over 1 MiB or headers over 16 KiB) fail it, and an
  exercise that didn't run leaves the record unobserved (`TestExerciseVoids`, `TestExerciseProxyReadFails`,
  `TestExerciseFailures`, `TestExerciseAppExitAfterAnswering`, `TestExerciseRunBudgetBounded`,
  `TestUSDLimitSkipsExercise`).
- Processes that start once the agent's were stopped are never the agent's in the process trace
  (`TestAgentProcessesBeforeIsolation`).
- The verify reads, with or without an exercise: without one, the read before runs just before the first turn, once
  Prepare and the session's start are done, so sax's own preparation is never read as the agent's change. Its reads go
  on a meter of their own under what's left of the run's cap (the setup's, the proxy's, what its requests in flight
  hold and earlier reads' spend taken off), and each phase's spend is shared with the proxy's cap on the agent's side,
  never grading's own (`TestVerifySpendPostedBothPhases`, `TestHostSpendSidesApart`); a read refused at the cross-run
  budget stops the run (`TestVerifyRefusalAtTheBudget`); a read refused at the cap, one with no
  answer, a 1xx or 5xx, a refusal of the credential or the rate (401, 403, 407, 408, 429), a CDN's edge's own answer,
  or a failed step is unavailable and voids the run, never the agent's failure, each step's and phase's its own fault
  (`TestVerifyReadRefusalsVoid`, `TestVerifyFaultsEveryStep`) (a record from before
  verify existed isn't graded on it); a step whose own condition (`expect`, a poll that ran out) refused the vendor's
  whole answer keeps that answer, with why. A step whose URL path names `{{run.token}}` reads only after the exercise,
  and only a 2xx read of the token's path proves without a read before (a token only in the query is read before
  too); the token is refused in setup and cleanup steps, in headers and bodies, and without an exercise. A polled read
  after (`within`) keeps the vendor's last answer in its window and how many times it asked: a poll that runs out fails
  the transition, never voids it, while every process of the agent's user stays frozen; each attempt is bounded by
  what's left of the window and an answer that comes after it is never taken; the poll's condition reads only a 2xx
  answer, and an unavailable one stops the poll (`TestVerifyPollStopsOnUnavailable`, `TestVerifyPollWaitsPastA404`,
  `TestVerifyPollLateAnswer`); a read before is never polled. A run that ends (canceled, a lost lease) stops the
  verify steps' requests and waits (`TestVerifyStepsStopWithTheRun`). A
  hook that panics makes the run incomplete
  (`TestVerifyBeforeAtTheFirstTurn`, `TestVerifyReadUnavailableVoids`, `TestTransitionOfTheTokensObject`,
  `TestTokenObjectTransitionConfig`, `TestRunTokenStepRefusals`, `TestVerifyPanicIsIncomplete`, `TestVerifyStepPolls`).

**Not covered:** the app is told apart by a phase marker and fresh connections, not a proxy identity of its own (so
sidecars are refused beside it); every request the exercise sends shares one cookie jar, as one browser session; a
transition read across the exercise in a Go suite is temporal, so a late effect of the agent's build may land in the
window; grading commands read the snapshot made before the exercise, not what the app changed; a slow legitimate
call still in flight when settle's idle time passes may be cut off (raise `until_idle`), and one the proxy logs after
the app's requests were collected voids the run; an app that fills the container's disk can make curl fail
as sax's side (a void, not the app's failure); a refusal the proxy writes before reading a request (a CONNECT's) is
the agent's line; a chatty app's processes count
toward the process trace's bounds; and on Modal, the backend passes an exec's environment through its own command
line inside the sandbox.
