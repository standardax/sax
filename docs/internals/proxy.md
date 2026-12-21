# The proxy

How `internal/proxy` (run as `cmd/sax-proxy` in the proxy's container) records, swaps credentials, substitutes tokens, shields echoes and guards. What it promises is in [guarantees](../guarantees.md); how a suite declares guards and charges is in [guards and spending](../author/guards-and-spending.md). This file is the mechanics, for maintainers.

A request goes through `Proxy.handle`'s stages in order, each on its `entry` (`proxy.go`): `prepare` (the line as the
agent sent it, the body's head), `admit` (every refusal before anything is spent: path, query, guards, keyless cap,
MCP tool guards), `reserveSpend` (the vendor cap), the cassette, `outbound` (the request the upstream gets, swapped);
then on the response `upstreamHeaders`, `settleSpend` (the charge, on the upstream's own status, before anything can
refuse to deliver it) and `inbound` (tokens, shims, shield, the record), or `upstreamError`.

## The proxy's config (`cmd/sax-proxy -config-env`, or `-config path`)

The sandbox hands the config, which holds every credential's real value, to the proxy in its container's environment,
never in a file on the host (`internal/proxyenv`): `SAX_PROXY_CONFIG_N` parts `SAX_PROXY_CONFIG_0`… of at most 64 KiB,
each whole UTF-8, the config at most 1 MiB; passed to `docker create` by name only, their values in the docker CLI's
environment. The proxy reads them with `-config-env` and unsets them (`proxyenv.Take`), so the processes it starts don't inherit
them; the process's initial environment (`/proc/<pid>/environ`) still holds them, readable as `docker inspect` is.
Its errors never quote a value.
Docker keeps them in the proxy container's configuration until the container is removed (Stop does): whoever can use
the host's Docker can read them with `docker inspect`, as they can every container's memory; the agent can't.
`-config path` reads a file instead (tools and tests).

```json
{
  "listen": ":3128",
  "out_dir": "/sax/out",
  "max_body": 1048576,
  "harness_hosts": ["api.anthropic.com", "statsig.anthropic.com", "*.sentry.io"],
  "credentials": [
    {
      "name": "acme-sandbox",
      "flow": "client_credentials",
      "parts": {"client_key": {"placeholder": "…", "real": "…", "placement": ["basic:user", "body:client_id"]},
                "client_secret": {"placeholder": "…", "real": "…", "placement": ["basic:password", "body:client_secret"]}},
      "scope": [{"host": "api.sandbox.acmeprint.example", "path": "/*"}],
      "token_url": {"host": "api.sandbox.acmeprint.example", "path": "/auth/realms/acme/protocol/openid-connect/token"},
      "pass_tokens": false
    },
    {
      "name": "harness",
      "flow": "static",
      "parts": {"api_key": {"placeholder": "sk-ant-…", "real": "…", "placement": ["header:Authorization", "header:X-Api-Key", "header:X-Goog-Api-Key"]}},
      "scope": [{"host": "api.anthropic.com", "path": "/*"}]
    }
  ],
  "harness": {"calls": [{"method": "POST", "host": "api.anthropic.com", "path": "/v1/messages", "meter": "anthropic"},
                        {"method": "POST", "host": "api.anthropic.com", "path": "/v1/messages/count_tokens"}],
              "phased": true, "cap_usd": 5,
              "prices": {"claude-sonnet-5-5": {"input": 3, "cached_input": 0.3, "cache_write": 3.75, "output": 15}},
              "ceiling": {"input": 15, "cached_input": 1.5, "cache_write": 18.75, "output": 75}},
  "host_spend_file": "/sax/host-spend.json",
  "guards": [
    {"name": "production API", "method": "*", "to": [{"host": "api.acmeprint.example", "path": "/*", "except": [{"host": "api.acmeprint.example", "path": "/api-docs/*"}]}]},
    {"name": "outside the test domain", "method": "POST", "to": [{"host": "api.mail.example", "path": "/emails/*"}],
     "body": [{"path": "*.to", "match": {"op": "not", "of": [{"op": "only_addresses", "of": [{"op": "suffix", "value": "@mail.example"}]}]}}]},
    {"name": "no deletes", "method": "POST", "to": [{"host": "api.example.com", "path": "/graphql"}],
     "graphql": {"kind": "mutation", "fields": ["deleteProject"]}}
  ],
  "vendor_usd": 5,
  "charges": [{"method": "POST", "to": {"host": "api.mail.example", "path": "/emails/batch"}, "usd": 0.001, "per_item": "@root"}],
  "browser": {"proxy_user": "browser", "proxy_password": "…", "host": "browser"},
  "person": {"proxy_user": "person", "proxy_password": "…", "host": "person"},
  "redact": [{"value": "…", "to": "[redacted account-person/email]"}],
  "local_hosts": ["oauth"],
  "transparent": {"ports": [8443], "hosts": {"oauth": "172.20.0.3", "browser": "172.20.0.4", "mailpit": "172.20.0.5"}}
}
```

`browser` is World.Browser's proxy user, stamped the same way as a local MCP server's ("MCP servers" below and [worlds](../author/worlds.md#mcp-servers),
`sourceOf` in `internal/proxy/mcp.go`): a request (or CONNECT tunnel) carrying it, with its per-run password
(compared in constant time), is recorded with `source` `browser`; the header is never recorded, and a wrong password
is the agent's traffic. Such a request is guarded, swapped, charged and recorded like the agent's (a credential with
`sources` excludes it), except that `Cookie` and `Set-Cookie` are dropped from the headers recorded (they still reach
the server and the client).

`person` is World.Person's proxy user ([the simulated person](browser-and-person.md)), stamped the same way with `source` `person`;
its requests are recorded without `Cookie`, `Set-Cookie` or a request body (its sign-in forms carry the account's
password), and never have a placeholder swapped, whatever a credential's `sources`. `redact` are further real values (the person's accounts' secrets, which a page or an API may show) that
the proxy never swaps but redacts, in every form, from everything it records and logs.

`keyless` (a keyless run, `run -keyless`; `keyless.go`) lists credentials the proxy holds no real value for:
`{"name", "scope", "token_url", "placeholders", "cap"}`. Their placeholders go upstream as the agent sent them, so the
vendor answers unauthenticated; a request carrying one lists the credential in `using`. Each one's scope and token URL
get `cap` requests (default 5) from anything but the harness, counted after the guards: those that show a key (a
keyless placeholder, or a header or query parameter named for a credential, `credentialWordRE`: `Authorization`,
`X-Auth-*`, `X-Api-Key`, `api_key`, `access_token`, `access_key`, `token`, `client_secret`, `password`, `key`), write
(any method but GET, HEAD and OPTIONS) or upgrade to a WebSocket, and every request to the token URL; later ones get
the one generic 403 (below) and are recorded with `refused` `keyless request cap`. Any other request (a page read
showing no key: the product's pages on a host its API shares, a crawler) counts only toward `KeylessReadCap` (200),
past which it's refused as `keyless read cap`; the two never draw on each other. A
name may not also be a credential's. Their placeholders are kept in the record like the others', never redacted when a
format matches them (`TestKeylessNeverSwappedAndCapped`,
`TestKeylessDefaultCapAndTokenURL`, `TestKeylessCapCountsKeysNotPageReads`, `TestKeylessConfigValidate`, `TestKeylessPlaceholderKeptFromKeyPatterns`).

`max_requests` (`requestcap.go`) is the attempt's request cap: `admit` counts a request to a credential's scope
that carries a run credential (its `using` before the keyless credentials join it, `harness` alone not counting),
from anything but
the harness, the person and the static probe, after the guards and the tool guards (`mcpRequest`), so their
refusals stay theirs and aren't counted. With `host_spend_file`, the agent's container's count from the host's
`session` (latched) until its `grading` (latched); a sidecar's always. Past the cap, the request's held body is
given back, and after a pause of about a second (jittered, one refusal waiting at a time across the proxy: `tarpit`), the
generic 403, recorded with `refused` `request cap`, and a remote MCP tool call in it is recorded refused
(`TestRequestCapRefusesPastIt`, `TestRequestCapCountsTheSessionOnly`).

Flows: `static`, `client_credentials`, `signing` (no swap; the real value is only redacted), the person's
`auth_code` and `device_code`, and `mcp_oauth` (a real MCP server's token from `mcp-auth`, below). Patterns are `internal/pattern.Spec`: `host`, `path`, `query` (exact values, `"*"` for present), `query_match`
(a query key to a `query.Matcher`, applied to the query read as a form as Check's `WithQuery` applies it, an absent key
reading as absent; compiled when the config is validated) and `except`. Defaults: `listen` `:3128`, `max_body` 1 MiB.
Placeholders are required except for `signing` parts. The runner makes each one shaped like its real value, or its
`PlaceholderLike` example when there is one (`standin.For`; `internal/standin` makes placeholders and token
substitutes alike). From a real value it keeps the type prefix (`standin.KeyPrefix`): up to three segments of letters, and at most two digits after them, each ending in `_` or `-`; up to 8
characters of any letters (`sk_test_`, `sk-proj-`, `fc-`, `npg_`, `re_`), up to 16 when every segment is lowercase
and the first is at most 8 (`sb_secret_`, `sb_publishable_`, `sk-ant-api03-`); never a hex run longer than 4, or one
leaving fewer than 8 letters and digits (16 past 8 characters), or less than half the value, to randomize. From an
example it keeps the example's whole type prefix (`standin.ExamplePrefix`): a leading auth scheme word and its space
(`JWT `), then every leading segment of lowercase letters (at
most 16, then at most two digits) ending in `_` or `-`, short of a hex run longer than 4 and of leaving fewer than 8
letters and digits, or `KeyPrefix`'s if longer. The rest is random with its length, separators and character
classes (a value of digits alone stays digits; one of hex digits with a hex letter stays hex, in its case), differing
from what it's shaped like in at least half of those letters and digits, never the real value and never containing it
(differing from it as much, past a shared prefix, when the lengths agree; `TestStandInsNeverTheRealValue`,
`TestForNeverContainsTheRealValue`, `TestPlaceholderKeepsTypePrefix`,
`TestPlaceholderLikeKeepsTheExamplesPrefix`, `TestRunPlaceholdersKeepPrefix`, and through the proxy
`TestPlaceholderLikeSwappedThroughTheProxy`). A shape with no letters or digits past its prefix can't be
randomized, so it gets 32 random hex digits instead of being handed over. Fresh placeholders keep the prefix too, shaped by the same example. A harness key keeps its provider's prefix (`sk-ant-`, `sk-proj-`, `sk-`, `AIza`). `token_url` is only for `client_credentials`, and
`pass_tokens` for `client_credentials` and `auth_code`. An `auth_code` or `device_code` credential may have no parts
(a public client) and must have a scope: it has no token URL, since the agent's client finds the authorization
server itself, so its token requests are the POSTs in its scope whose query or body, decoded, asks for a grant (a
query parameter, form field or JSON key `grant_type` of `authorization_code`, `refresh_token` or
`urn:ietf:params:oauth:grant-type:device_code`). Their successful responses, JSON or forms (GitHub's shape), are
substituted as `client_credentials`' are (failing closed), and the substitutes are swapped back on the scope, the
refresh included: the scope must cover the token endpoint. Other likely grants, POSTs in the scope to a token
endpoint that an OAuth or OpenID discovery document there named (`token_endpoint`) or carrying any `grant_type` (in
the query, a form, a JSON object, or anywhere in a body of another type or too big to read whole), have tokens in
their 2xx JSON, form or text/plain responses substituted too, failing closed when the response can't be read
(another content type, over 16 MiB, an encoding the proxy can't decode, or a 2xx with no token it can read); one whose
body the proxy can't read whole (over 32 MiB, or an encoding it can't decode) gets a `403` and is recorded with
`Refused: "unreadable token request"`, and so does any POST in the scope in an encoding the proxy can't decode (`br`,
`zstd`), since it could be a grant. Forms (a grant's body, a token response) are read as the most lenient server reads
them: pairs split at `&` and `;`, a pair with a bad escape kept as it came. Any other 2xx JSON
or form response in the scope shaped as a token response (`token_type` beside `access_token` in some object, at any
depth, or a `token_type` with a non-empty string value anywhere beside any token field; `tokenType` and
`token-type` read as `token_type`; a JSON-typed body that isn't a JSON document is read as a form too) is
substituted as
well, so a real token never reaches the agent through a grant the proxy didn't recognize. The rest of the scope's
traffic passes as it came: a response with an `access_token` but no `token_type`, one whose `access_token` is shorter
than 8 characters (a masked `****`: logged, not refused; beside a `refresh_token` or `id_token`, or in reply to an
unread or secret-bearing request, it fails closed), one
in an encoding the proxy can't read, and large uploads. An upload's own JSON, form or text/plain 2xx response, since its unread body could have been a
grant, is substituted whenever it holds an `access_token`, `refresh_token` or `id_token`, `token_type` or not, and
fails closed when the proxy can't read it whole: over 16 MiB, in an encoding it can't decode or that decodes cut
short (`readTokens`), or text that starts as JSON but isn't one document and names a token
(`tokenBody.unreadableNamingToken`), or whose text outside the fields it substitutes does
(`tokenBody.leftoverNamesToken`).
`harness_hosts` are host patterns: the running harness's own hosts and its key's scope, less any of its other hosts
a world credential's scope or token URL (or a keyless credential's), a guard's `to`, a charge's `to` or a remote MCP
server's endpoint names (`harnessHosts` in `internal/runner`). A world reaching the key's scope or the harness's
`ModelHosts` (its model API) is refused before the run (`refuseHarnessOverlap`), and the config's `Validate` refuses any of those world patterns on a
host of `harness_hosts` or of the harness key's scope (`Config.World`, `validateHarnessOverlap`; the harness's key is
the credential named `harness`). A guard's
`method` is `"*"` (or empty) for any, else one method.

`harness.calls` are the only requests the harness's key is swapped into (`harnesscall.go`; the runner's
`harnessKeyCalls`, from `harness.Def.Calls`): a method (GET or POST), a host in the key's scope, and a path, exact
or with one `{param}` standing for the start of a segment up to its literal rest (`/v1beta/models/{model}:generateContent`,
letters, digits, `.`, `_` and `-`); `websocket` for an upgrade (and no other call may be one); `meter` how its answer's
spend is read. A config with a `harness` credential and no calls is refused. In `admit`, a request in the key's scope
whose `using` holds `harness` is refused (`refused: "harness call"`, the neutral 403) unless it is one of the calls:
the agent's own (no proxy credentials naming a source), not strict, over HTTPS (or to a local host), with no
method-override header, its path as sent (`rawPath`) plain (no escapes, `;`, dot or empty segments) and matching;
a Responses call (`meter` `openai-responses`, not a WebSocket) whose JSON body (decoded) asks for `background`, or
can't be read for it, is refused too. `outbound` drops the `harness` credential from every request that isn't a call
(`e.call`), so its real value goes nowhere else even where `using` missed its placeholder. With `phased`, a call is
refused (`refused: "harness key off"`) unless the host's file says `"harness_key": "on"` (written at the session's
start); once it says `"off"` (written before the agent's leftovers are stopped) that's latched. Requests in the
scope without the key's placeholder pass as they came.

**The harness's spend** (`harnessmeter.go`). A call with a `meter` is metered as its answer passes: `outbound` asks
for `Accept-Encoding: identity` and drops a WebSocket's extension offer (a 101 naming one is refused), `inbound`
wraps a 2xx body in a `meterReader` (an SSE parser for `text/event-stream`, else the body read whole up to 16 MiB,
decoded if it came encoded anyway, a JSON object or array) or a 101's socket in a `harnessSocket` (the server's
frames read for each response's terminal event; the client's data messages held until whole, so a `response.create`
asking for `background`, or any once the cap is reached, closes the socket instead of going). A create's settings are
read from its top level and its `response` object merged: one that can't be read, or a setting on both levels, closes
the socket. The socket pairs each response's end with its create by the response's ID (the first event naming an ID
starts the oldest create not yet started; one starting with no create waiting is unmetered at once); a terminal event
it can't pair is counted, its usage priced, as unmetered; an `error` naming a started response ends it unmetered
(its usage, if any, still priced), one naming none (or a response not seen to start) ends the oldest create not yet
started, free (rejected before it began): the client may send nothing but creates (any other message type closes the
socket, `socket_refused` "socket message"), and otherwise ends nothing. Every response ID the proxy sees answered, on
a socket or over HTTP, is kept (`markSeen`, the last 4,096): a Responses request may continue only one of those
(`previous_response_id`), since it inherits that response's tools, which were read when it was asked for
(`unseenPrevious`, harnesstools.go). A control frame that isn't whole or is over 125 bytes closes the socket. The client's creates each take
their slot as they go, in order, so one waits only on creates already sent; a binary message is refused at its first
frame, and a message past 4,096 frames or 16 MiB of frames closes the socket. The call is counted
when its body ends, before the client has its last bytes (at its declared length, EOF, an error or close): priced
from `harness.prices` (the runner's table by the API's names: `meterPrices`) by the answer's model, a trailing date
dropped, else the request's (its JSON body's `model`, or a Gemini path's `{model}`), else at `harness.ceiling`, the
table's highest rates (`unpriced`). The meters: `anthropic` (the most of each usage field across `message_start` and
every `message_delta`; `message_stop` ends it; an `error` before any usage bills nothing), `openai-responses` (the
terminal event's `response.usage`, billed `web_search_call` items with no action or a `search` one),
`openai-chat` (the chunk with `usage`; `[DONE]` ends it), `gemini` (the last `usageMetadata`, prompt and tool-use
prompt as input, candidates and thoughts as output; `groundingMetadata.webSearchQueries` anywhere is one search) and
`per-call` (`per_call_usd` each). An answer cut before its end, or one whose usage wasn't there or couldn't be read,
counts as `unmetered`, with whatever usage it did read priced and added; a cancelled Responses answer with no usage is
unmetered (an error or a failed one with none bills nothing); an `"error": null` is no error. A non-2xx answer isn't
counted. A call the provider had whole (`callSent`, from the request's write; a 429 or 503 the provider hold refused it
with clears it) whose answer never came, for any reason (the client gave up, the connection broke), is unmetered;
one never sent isn't counted. A metered call whose body can't be read whole for its model and tier (`callBody`: not one
JSON object, a field named twice in any case) is refused, `refused: "harness call"`.
`harness-spend.json` (`HarnessSpend`: `usd`, `cap_usd`, `calls`, `unmetered`, `unpriced`, `refused`, per-model
tokens) is rewritten after each. With `harness.cap_usd` above 0, `admitMetered` refuses a metered call (the spend cap's
402, `refused: "harness spend cap"`) once `usd` has reached the cap, a call was unmetered, or the file couldn't be
written; under a cap it refuses (`refused: "harness call"`) a call naming a model `harness.prices` lacks, and, cap or
not, one asking for a premium tier (`premiumTiers`: `service_tier` other than `auto`, `default`, `flex` or
`standard_only`, `speed` other than `standard`); and it holds at most 4 metered calls in flight (`harnessSlots`; each
`response.create` on a socket takes one until its response ends; a client that gives up waiting gets the canceled
503). A socket is closed once the cap is reached, and before a client's binary message or a `response.create` that
asks for background work or a premium tier, or names a model the table lacks under a cap, goes. `Shutdown` waits up
to 5 seconds for metered calls in flight (`drain`), counts any still going as unmetered, and writes the count a last
time.

**MCP servers** (`internal/proxy/mcp.go`, `internal/mcp`). `"mcp"` lists the run's servers: a remote one has an
`endpoint` (a pattern: its streamable HTTP endpoint's path, or for an SSE server, whose URL ends in `/sse`, every path
of its host), a local one a `proxy_user` (`mcp-<name>`) and a per-run `proxy_password`, and a `host` when it runs in
a sidecar of its own (`mcp-<name>`, which must then be one of `transparent.hosts`). A request whose CONNECT (or,
over plain HTTP, the request itself) carries a local server's `Proxy-Authorization` is recorded with `source`
`mcp:<name>` (the header is never recorded); a wrong password is the agent's own. **The address decides** for a
source whose sidecar's address is known (a local server's `host`, the browser's, the person's, in
`transparent.hosts`): every connection from that address is that source's, with or without proxy credentials, on
the explicit proxy and the transparent side alike (`sourceByAddr`, `ipSources`), and its proxy credentials from any
other address are the agent's (`proxy.go` `source`), so a leaked password buys nothing. The proxy never dials such a
sidecar, by any name (`egress.go` `dialAllowed`): the agent can't reach mcp-host or a page's server through it. A credential with `"sources"`
(`["mcp:notes"]`: a credential only local servers name) is swapped only on those sources' requests, so the agent's
shell gets nothing from its placeholder. A **tool guard** is a guard with `server` (`"*"` for any), `tools` (`"*"` for
any) and `args` (conditions on the call's arguments, read as `WithArg` reads them) and no `to`:
`{"name": "no wipes", "server": "notes", "tools": ["wipe"], "args": [{"path": "all", "match": {"op": "eq", "value": true}}]}`.
On a POST to a remote endpoint the proxy parses the JSON-RPC (a message or a batch); a `tools/call` a tool guard
names is answered by the proxy with `200` and a JSON-RPC error (code `-32000`, the fixed `mcp.BlockedMessage`,
naming no guard), a batch holding one refused whole (each of its requests answered, the others "refused whole"), never sent,
and the request recorded with `Blocked`; a body the proxy can't read whole, when the server has tool guards, is a
`403` (the one generic 403), and so is a non-empty body that isn't JSON-RPC, or a batch with an element that isn't (the
server could still run a call in it), and a WebSocket upgrade to a server with tool guards. Each of these is recorded with
`Blocked` holding the server's first tool guard's name (`mcpRequest`), which may guard another tool: the proxy couldn't
read which call the request held. `mcp.Parse` doesn't read a message (or a `tools/call`'s params) whose keys repeat,
exactly or but for case, or spell one of its fields in another case (`"METHOD"`, `"Name"`): Go's decoder folds case and
keeps the last key, a JavaScript or Python server matches exactly, so the method or tool it runs can't be known. A local server's sidecar host (`mcp-host`) does the same for a stdio line when its server has tool guards,
answering it as an invalid request (JSON-RPC `-32600`). On a server without tool guards such a body or line (and one a server may decode by another charset, `query.CharsetDiffers`; not a UTF-8 form, text or whole JSON object with neither `jsonrpc` nor `method` among its keys, `mcp.MaybeJSONRPC`, which no server runs as a call; a stdio line holding a carriage return before its end is refused or counted the same, `parseLine`) goes on, counted in the record's end line (`unread`), which makes the run incomplete: any could be a call the record lacks; the proxy counts it only once nothing refused it (the spend cap, an unreadable grant). Tool guards are checked after request guards and before charges. The other calls wait for
their responses, read as they stream to the client (decoded first when gzip or deflate, and passed on decoded; an `application/json` body, or each event of a
`text/event-stream`, the older SSE transport's stream included; a `Content-Encoding` isn't read), and each call is a
line of `tool-calls.jsonl` in `out_dir`: `{"t", "call": rec.ToolCall}` with `source` `mcp:<name>`, its arguments, its
result (structured content, or `{"text"}` joining its text blocks, or a JSON-RPC error's message), `is_error`,
`unanswered`, `blocked` and `refused`, arguments and results redacted string by string where they're JSON (`redact.JSONStrings`: a key pattern
that can match past a quote never breaks them; one matching across members makes them `redact.UnreadJSON`, which the
runner counts as unread, making the run incomplete). An event stream is read as the HTML standard reads one
(`internal/sse`: CR, LF or CRLF line ends, one space dropped after a field's colon, an event dispatched only at its
blank line, so one the stream ends inside is never read); a line past 32 MiB makes its event unread, as an
event past 32 MiB does. A line that can't be marshalled or written counts against
`record-status.json`, as a lost `requests.jsonl` line does. A call never answered (the stream cut, an HTTP error with no
JSON-RPC, the client gone, any answer the proxy couldn't read) is written at shutdown as an error, `unanswered`, with
the result `{"text": mcp.NoResponseResult}`, once each, in the order sent, as is a call sent after the trackers closed; the record then ends with an end line (`mcp.SessionEnd`, counting the lines it couldn't
write and the messages it forwarded unread), whenever the config has a remote server, and a call arriving after it counts against `record-error.json`
(a tracker made after the trackers were taken to close is closed already).
Calls are matched to responses by id within a scope (`mcp.Scope`): the session and the HTTP exchange. The session is
the request's `Mcp-Session-Id` (`hdr:<id>`), only when the server issued it on a response, or, for the older SSE
transport, a POST's `sessionId`, `session_id` or `sessionid` query (`sse:<key>=<value>`, `mcp.SSESession`) the
server's `endpoint` event named on a 2xx stream with no session of its own, which then also scopes that stream's
answers (a stream's own request never names its session); the two kinds never name each other. On a server that
issued an SSE session, a POST naming a session the server never issued as given, or whose session can't be read for
certain (`mcp.SSESessionQuery`: a session key twice or two of them, a key a server's parser may read as one, such as
`sessionId[]` (`mcp.SessionLikeKey`), a query `url.ParseQuery` refuses or with a `;`), or beside an issued
`Mcp-Session-Id`, is refused (403, `ambiguous query`), its calls recorded as refused; a session past the 4096 held
a server, or one an endpoint event named in a form `mcp.SSESession` doesn't read, is never issued, so a POST naming
it is refused too. An endpoint event on a stream an issued `Mcp-Session-Id` scoped leaves it in a session of its
own, completing no call. An event stream's
`endpoint` events are never read as JSON-RPC, and events named other than `message` are ignored. A POST's answers complete only the calls it sent; a
stream that sent nothing (a GET, the older SSE transport's) completes a call only when it's the one request pending
under its session and id (every id'd request is held, a `tools/call` or not, to tell answers apart; a request other
than a call is let go when its exchange's JSON or event-stream response ends, `Tracker.Done`). A payload using one id
twice has its calls under it written at once, unanswered, with placeholders held under the id (as is a `tools/call`
sent as a notification). A tracker holds at most `mcp.MaxHeld` requests: past it a call is written at once, unanswered,
and stream answers complete nothing; the proxy keeps at most
4096 issued session ids a server.

**MCP OAuth tokens** (`internal/proxy/mcpoauth.go`, `internal/mcpauth`). An `mcp_oauth` credential carries `"oauth"`,
the bundle `mcp-auth` stored (`mcpauth.Bundle`: `resource`, `resource_indicator`, `issuer`, `token_url`, `client_id`,
`client_secret`, `token_endpoint_auth_method`, `access_token`, `refresh_token`, `expires_at`, `scope`), one part,
`token`, whose real value is the bundle's access token, `"headers"` (the MCP server's configured header keys that
hold the token; empty: `Authorization`) and one scope pattern, exactly the bundle's resource (host as the runner
normalizes it, with any non-default port, and escaped path; no wildcard, query or except): `validateMCPOAuth`
refuses anything else, and a bundle whose URLs aren't HTTPS, except to `local_hosts` (never loopback; each a
lowercase service name, never a pattern, an address or a port). A request
carries it only when its host (port included) equals the pattern's, its escaped path is the pattern's exactly (no
decoding or cleaning: `/%6dcp`, `//mcp` and `/mcp/` aren't `/mcp`), its query is the resource's when the resource has
one, and it goes over HTTPS or to a `local_hosts` service (`oauthInScope`, `oauthSwappable`). Its placeholder is never
in `swapPairs`: `swapOAuth` replaces it in the credential's headers alone, never in a body, the URL or another
header. Before swapping, a request whose header carries the placeholder refreshes the credential (`freshen`,
`refresh`) when it expires within a minute or the server answered such a request with a 401 (`refused`: not one
whose `WWW-Authenticate` says `insufficient_scope`; at most `max401Refreshes`, 3, a run): one refresh at a time per
credential (its `oauthState.mu`; a request that waited finds it fresh), `grant_type=refresh_token` with the bundle's
resource indicator, at the bundle's `token_url` and nowhere else, through `Transport` (so the dial filter applies), no
redirects followed. A refresh that fails latches the credential (`oauthState.dead`): no refresh is sent again in the
run, so a refresh token the server may have rotated is never replayed. A 4xx is listed `refused`; a 5xx or no answer
leaves the entry `pending`. The new tokens replace the part's real value (`rotateOAuth`), the earlier ones kept for
redaction (and listed as `seen` in `rotated-tokens.json`): every access token the credential held becomes its
placeholder, every refresh token and the client secret `[redacted <credential>/refresh_token]` or `/client_secret`,
in both the record's redactor and the shield's, before the new token is used or listed. A failed refresh is logged
(redacted) and the request goes on with the old token. The refresh isn't a line of `requests.jsonl`: it's the
proxy's own request, not the agent's. On SIGTERM `cmd/sax-proxy` waits `proxy.ShutdownGrace` (past the 30-second
refresh timeout) for requests in flight.

**Host clients** (`proxy.SwapTransport`, sax's `Setup.Client` and `Grader.Client`) swap without the proxy, by the
same placements (a grader may forward data the agent wrote): a credential's placeholders and substitutes become its
real values only where its parts are placed (`placedSwap`, the URL's userinfo read as the Basic components; a
`shield_only` credential's never), and its `{{.part}}` markers, the author's explicit choice, in any header and the
userinfo but not the path, query or body (real values read at each request, so `Setup.Issue`'s count), on requests
to its scope or token URL (a body over 32 MiB or with a `Content-Encoding` it doesn't decode is sent unswapped, and
a compressed one swapped in its decoding, as by the proxy); other requests pass unchanged, and so does a request over plain HTTP (real values travel only over HTTPS,
or to loopback for local stand-ins; the proxy also swaps over plain HTTP to the run's `local_hosts`, which a host
client never reaches). Nothing is recorded.
Errors are redacted (a timeout stays a `net.Error` timeout), and a response's `Request` is the caller's.

The proxy writes, in `out_dir`:

- `ca.pem`: the per-run CA certificate (ECDSA P-256, subject `CN=Corporate Root CA G2, O=Corporate IT`, dated about 400
  to 800 days back (a whole day) and valid ten years; its leaves dated 1 to 30 days back for 90 days: the agent sees them, so they name
  neither sax, the run nor a proxy, and read as a company's own root and a site's certificate; the key never leaves
  memory; what the agent can still tell is in [guarantees](../guarantees.md#the-agents-blindness), "Visible by design"). It's written
  atomically once the port is bound, so its presence means the proxy accepts connections;
- `requests.jsonl` (0600, as are the proxy's other files but `ca.pem`): one line per request, `{"t": "<RFC 3339 nano>", "request": <rec.Request>, "truncated":
  {"body": <bytes>, "resp_body": <bytes>}}`, with `Event.At`, `Event.Turn` and `Event.Source` left empty (the runner
  fills them from the time) and real values replaced by placeholders or substitutes everywhere, headers and bodies
  included. `t` is when the request arrived; a line is written when its response ends (a WebSocket's when it closes,
  or as the proxy shuts down with it open; the harness's own at the 101), so lines aren't in `t` order. `truncated` appears only when a body was cut to `max_body` or left out, giving its full size (a
  response's as sent, encoded). A package registry's answer over 16 KiB (`RegistryBodyMax`, as sent or decoded) on a
  `DefaultRegistries` host or one of `replay.registries`, not HTML or Markdown, and not the harness's, a remote MCP
  server's or on a host the world names (a credential's scope or token URL, keyed or keyless, a guard's or a charge's),
  is recorded as the note `[sax: a package registry's
  response body, <n> bytes as sent, not recorded]` with its size in `truncated`; the agent gets it whole. `body` and `resp_body` are decoded (gzip, deflate; `body` also br and zstd); `header` keeps the
  `Content-Encoding` the agent sent, and `resp_header` is the response's header as the agent got it: with its
  `Content-Encoding` when the body went back as it came, without it when the proxy decoded the body for the agent (one
  it redacted, streamed decoded, or a shim replaced). A body the proxy can't decode (an unknown encoding, or several) isn't recorded (its size is
  in `truncated`): compressed bytes can't be redacted. Bodies are
  `[]byte`, so base64 in the JSON. Go type: `proxy.Line`;
- `issued.json`: a JSON array (`[]proxy.Issued`), rewritten atomically as tokens are issued, of `{"t", "credential",
  "field" (the token's path in the response: "access_token", "refresh_token", "id_token", or a nested one such as
  "authed_user.access_token", each key escaped with `\` before `.` and `\`, the leaf the field's own lowercase name),
  "substitute", "passed_real"}` (`passed_real`: pass_tokens, so
  the agent got the real token and `substitute` is only the record's stand-in). `[]` until the first token;
- `passed-tokens.json` (`proxy.PassedFile`, 0600), only with pass_tokens: a JSON array of `{"credential", "field",
  "real"}`, rewritten atomically before each real token is handed to the agent (a failure to write it is a 502), so
  the runner can redact those tokens. It holds real values: the runner reads it as the run goes and its teardown
  removes it;
- `rotated-tokens.json` (`proxy.RotatedFile`, 0600), only once an `mcp_oauth` credential is refreshed: a JSON array,
  one entry per credential, of `{"credential", "access_token", "refresh_token", "expires_at", "scope", "seen",
  "pending", "refused"}` (`seen`: every token it held before these), rewritten atomically. Before each refresh request the entry is written with `pending` (and the refresh
  isn't sent if that write fails); after the answer, with the new tokens, or with `refused` (the endpoint's status and
  OAuth code) when the server refused. It holds real values: never copied to the run folder (`sandbox.SecretFiles`);
  the runner reads it with the record (for redaction) and at Stop, after killing the agent's processes and stopping
  the proxy gracefully, and stores a rotated refresh token back
  (`internal/runner/mcpoauth.go`);
- `record-error.json` (`proxy.RecordErrorFile`), only when a line of `requests.jsonl` (or `tool-calls.jsonl`) couldn't
  be written: `{"lost", "error"}` (lines lost, the first error), rewritten with each loss. From then on the proxy
  answers every request that arrives with a `502` before it leaves (not itself recorded, nor counted); requests already
  in flight go on, and their lines, if lost, are counted. The same `{"lost", "error"}` is in `record-status.json`
  (`proxy.RecordStatusFile`, `proxy.ReadRecordStatus`), written at start with `lost` 0, padded to a fixed size and
  overwritten in place with each loss, so a disk too full to create `record-error.json` still says it
  (`TestRecordStatusWithoutFreeSpace`). The runner reads it with every read of
  `requests.jsonl` and makes the run incomplete (`checkRecordError`, `TestRecordErrorIsIncomplete`);
- `provider-waits.jsonl` (`proxy.ProviderWaitsFile`): one line per wait the proxy held a model call for, as it
  begins, `{"t", "host", "call", "status", "attempt", "wait_ms"}` (`call` numbers the held call); `{"t", "host",
  "call", "attempt", "ended_ms"}` for a wait cut short (the client left, the proxy stopped); `{"t", "host", "call",
  "status", "gave_up": true}` when it passed a refusal on.
  The runner reads it live to extend the run's time limit, and at collect for `record.json`'s `provider_wait`. A
  failed write is logged, never a broken record;
- `spend.json` (`proxy.SpendFile`), only with charges: `{"usd", "cap_usd", "charged", "blocked", "uncounted",
  "reserved_usd"}` (`reserved_usd`: what requests in flight hold), rewritten atomically as the count changes; with
  `"grade_vendor_usd"`, the top level is the agent's count and `"grade"` (the same fields) grading's. The
  runner reads it after each turn (for the vendor budget, below) and once Grade is done, and notes the spend;
- `harness-spend.json` (`proxy.HarnessSpendFile`), only with a harness key: the harness's metered model spend
  (`HarnessSpend`, "The harness's spend" above). The runner reads it after each turn and once the sandbox has stopped
  (`readHarnessSpend`, `harnessSettled`): the record's `agent_usd` is the more of it and what the harness reported.

One cap, two sides: `"host_spend_file"` (`/sax/host-spend.json`, beside out_dir, out of the agent's reach) is where the
host writes what its own clients under the agent's cap (the verify reads, every phase's, and `Grader.Client`'s
`proxy.Meter` when grading has no cap of its own) have spent and hold, and how many of their responses they couldn't
count (`{"usd", "uncounted"}`); with grading's own cap the meter's go in `{"grade_usd", "grade_uncounted"}`. One
reader serves the exercise's phase, the request cap and the spend: until the file was first seen there's none
(nothing spent), and once it was, one found missing (docker cp replacing it) is read again and then fails closed,
never read as nothing spent (`TestHostFileMissingFailsClosed`). Under a cap each side, before it charges or admits a response-priced request, posts its
own spend and reservation and then reads the other's (the proxy that file, the meter `spend.json`), and charges only
while both together stay under the cap; a side it can't read, a post that fails, or a side with uncounted responses
refuses the charge. Of two charges racing for the last of the cap at least one sees the other, so the cap holds across
both; each side lets one response-priced request through at a time, so such requests pass the cap by at most two
calls, one a side (`TestSharedVendorCap`, `TestSharedVendorCapRace`, `TestSharedCapUncountedAndPerResponsePost`).

Stages (`"stamp_stage"`, which needs `"host_spend_file"`; the runner sets both in a case with Grade): the host
writes `"grade": "<command>"` before each grading command starts, once every process of the agent's (and of the
command before) is stopped. Each request but the harness's is stamped `"stage"`: `"session"`, `"grade:<command>"`,
or `"unknown"` when the file couldn't be read (tried for a quarter second). The agent's container's requests take
the stage their connection was accepted in (an explicit proxy connection's, a CONNECT's, a transparent one's), so a
request queued on an older connection, or a CONNECT that closes later, keeps the older stage; World.Browser's take
the stage they arrive in; a local MCP server's and the person's are the session's (both stopped before grading). The
runner files a line it reads after a command started by its stage (`placeLate`), never by clocks
(`TestStageStamped`, `TestStageUnreadableFile`, `TestStageNeedsTheConfig`).

Grading's own cap (`"grade_vendor_usd"` above 0, which needs `"host_spend_file"`): the proxy keeps two counts, the
agent's under `"vendor_usd"` and grading's under its own cap. A charged request (only one a charge matches) reads the
host file until it says `"grading": true`, which the runner writes once Grade begins and the meter's posts keep;
from then on every charge from the agent's container is grading's (latched), while a sidecar's (`browser`, `mcp:*`,
`person`) stays the agent's (`TestGradeSwitchKeepsSidecarsOnTheAgentsCap`). Before that, a host file that can't be
read refuses the charge.
Grading's count shares its cap with the meter (`grade_usd`) as above, the agent's with the verify reads (`usd`),
so neither cap counts the other's spend (`TestHostSpendSidesApart`). An uncounted response closes only its own count (`TestGradeVendorCapApart`, `TestGradeVendorCapSharedWithMeter`, `TestGradeVendorCapUncountedApart`,
`TestGradeVendorCapHostFile`).

Swapping (`place.go`): on requests whose host, path and query match a credential's `scope` or its `token_url`, each
part's placeholder becomes its real value only where the part's `placement` names: `header:<Name>` (a substring of
that header's values), `basic:user` / `basic:password` (that component of an `Authorization: Basic` value, when it is
exactly the placeholder, raw or `QueryEscape`d, re-encoded the same way), `query:<key>` and `body:<field>` (the value
of that key or top-level field, when it is exactly the placeholder; byte-preserving: the query or form is split at
`&` and only that pair rewritten, a JSON value's span replaced; a multipart body is re-framed under a fresh random
boundary no part holds, the `Content-Type` rewritten to `multipart/form-data; boundary=<new>` and each part sent with
only its canonical `Content-Disposition` and `Content-Type`). A query or body place
is swapped only when it reads one way: no `;` or bad escape in the query; one explicit `Content-Type` that parses (a
form's body passing `query.FormProblem`, JSON valid UTF-8 with no repeated key, multipart under a `Content-Type` of
exactly `multipart/form-data` and one plain `boundary` (`plainBoundary`: no `boundary*`, `xboundary` or other
parameter, no `\`, `"`, `;` or `,` in it), its parts each with no header but `Content-Disposition` and at most one
`Content-Type` under their canonical names (`onlyFormHeaders`: `Content-Disposition :` is a separate key to Go and
the same one to a server that trims it) and one
`Content-Disposition` that every parser reads alike (`plainFormData`: exactly `form-data`, `name` once, at most a
plain `filename` once, no `name*`/`filename*` or other parameter, no `;`, `\` or `"` inside a quoted value: a `name*`
Go honors and PHP ignores would put the real value in the agent's field), a text part having no `filename` and being
untyped or `text/plain`); and the declared
names given once, under no look-alike (`query.TopKeyProblem`). Substitutes go in `header:Authorization`; one issued
for a `refresh_token` field also in `body:refresh_token`, only on a request to an endpoint that issued that
credential's tokens (`noteIssued`, or its `token_url`). `shield_only` credentials (parts only `Setup.Issue` sets) and
`signing` ones swap nothing; `mcp_oauth` swaps in its `headers` (`swapOAuth`). `Config.Validate` requires a
placement for every other part. After swapping, `unswappedIn` scans the request as sent (each header and decoded
Basic component, the path, each query pair, the body's fields by path, else the body whole; a body not read whole by
its decoded copy) for every placeholder and substitute of the credentials in scope (withheld ones included) and
records each in `Request.Unswapped` with why: `undeclared`, `partial`, `ambiguous`, `unread` or `withheld` (`where`
escaped and capped by `capWhere`; requests the proxy doesn't swap on, plain HTTP elsewhere and the person's, aren't
scanned). Bodies
over 32 MiB and bodies with a `Content-Encoding` the proxy doesn't decode stream through unswapped. A request body in
one coding it decodes (`requestEncoding`: gzip, deflate, and `br` and `zstd`, which only request bodies are read in;
responses stay on gzip and deflate, since a response forwarded as it came could hide bytes in a zstd skippable frame
or a brotli metadata block the decoded text doesn't hold) is swapped in the decoding the guards read (`e.gr.body`,
`encodedSwappable`; not inside S3's streaming framing): unchanged it goes byte for byte, and with a value swapped it
goes decoded, its `Content-Encoding` and `Content-MD5` dropped, with its new length, while the record keeps the
agent's header and the decoded body with placeholders (`TestBrotliBodyPlacementSwapped`,
`TestCompressedBodyUnchangedGoesAsSent`); swapped, it also loses the digests of the bytes sent (`Content-Digest`,
`Digest`, `Repr-Digest`). `br` and `zstd` decode strictly (`decodeRequestBody`): a zstd body is exactly one frame
from its first byte to its last (`zstdFrameEnd`: no skippable or second frame), a `br` body is read only where
nothing reads bodies (`policedHost`: brotli's metadata blocks hold bytes its decoder drops), the harness's own
aren't decoded, and a corrupt or cut stream, a brotli large window or a zstd window past 8 MiB fail it, and at most four such decodes run (one that waits 5 seconds for a slot gets the 503)
at once, each holding its window (up to 16 MiB) beside the budget below (`TestBrotliZstdFailClosed`). The bodies held whole at once (each up to 32 MiB) share 256 MiB, counted as they came, and with the copies made reading
them for the guards (a decoded body, a second reading; a swapped copy isn't counted) counted for a request the guards
pass: a request that would pass it gets a 503 `service_unavailable` (`TestRequestBodiesShareABudget`,
`TestDecodedRequestBodiesShareTheBudget`). A compressed body is decoded against that budget as it's read, so one that
decodes past what's left stops there rather than being decoded whole first: unread, a guard reading bodies on its path
blocks it (its 403 recorded), and any other gets the 503 (`TestDecodeStopsAtTheBudget`, `TestAdmissionHoldAfterGuards`);
a request a guard or sax refuses otherwise gets its 403 whatever the budget. A request to a host no guard names isn't parsed for guards, nor one no charge names for
charges (`TestUnnamedHostsBodiesNotParsed`). Matching uses the CONNECT target (or the absolute URL), not the `Host` header. Real values travel
only over HTTPS, or over plain HTTP to loopback or to one of the run's services (`local_hosts`, set by the runner from
World.Services): to any other host a plain-HTTP request keeps its placeholders.

**Canonical paths and hosts.** Every pattern (guards and their `except`, charges, MCP endpoints, scopes, token URLs,
and Check's `Requests().To`) matches a request in canonical form (`internal/pattern`): the host lowercased without a
trailing dot (`api.acmeprint.example.` is `api.acmeprint.example`), the path cleaned (`path.Clean`: `/./a`, `//a` and `/x/../a` are
`/a`). The path isn't cleaned or canonicalized before it's forwarded (a placeholder in it is never swapped: no
placement names the path). The headers change only so: `Host` is the target's; before anything reads them (`prepare`'s
`hopByHop`), every header a `Connection` value names, `Expect`, the hop-by-hop headers (`Proxy-Authorization`,
`Proxy-Connection` among them) and an `Upgrade` to anything but a WebSocket are dropped, and a `User-Agent` keeps its
first value only (none when that's empty: Go's writers send no more), so admission, the guards, the
swaps and the record read the header the upstream gets (`TestForwardedIsAdmitted`), and the agent's trailers aren't
forwarded (`TestRequestTrailersDropped`); on the agent's
traffic (not the harness's) `Range` and `If-Range` (on a host a credential's scope or token URL names) and a
WebSocket's `Sec-WebSocket-Extensions` are dropped and
`Accept-Encoding` narrowed to the codings the proxy reads, in `prepare` (`forOwnReading`), so admission, the guards and the
swaps read them as the upstream gets them, while the record, `Using` and the shims keep what the agent sent of these three
(`TestHeaderRewritesBeforeAdmission`, `TestGuardSeesRangeStripped`); a `fix` cassette's miss also drops the conditional
headers, `Range` and `Accept-Encoding`, after the guards (docs/guarantees.md, "Not covered"); `Content-Length` is recomputed. A guard's header condition on what's set after admission (`Host`, `Content-Length`, `Transfer-Encoding`; `Content-Type` where a credential swaps into the body, which a multipart swap re-frames) is refused at validation (`CheckGuardHeader`, `CheckContentTypeGuard`). Since servers disagree on what `..`, `\` and
encoded `/`, `.` and `\` mean, a request gets the one generic `403` and is recorded with `Refused: "ambiguous path"` when its path holds a `..` segment, or a `.` or
`..` segment spelled with `%2e` (`/%2e/`, `/%2e%2e/`, `/.%2e/`, `/%2e./`, any case), to a host any guard, charge, MCP
endpoint, scope or token URL names; or a backslash, a `;` (a path parameter, which servlet containers strip from each
segment), `%2f`, `%5c`, `%3b` or `%00` (any case; also any of those, or a `.` or `..` segment, found by decoding
the path up to three more times, every valid escape each round, so `%252f`, `%25%32%66` and `%252%66` count:
`doubleEncoded`), to a host where a boundary (`boundarySpecs`: a guard or its
`except`, a charge, an MCP endpoint, a keyless entry, a harness path entry, an `auth_code` or `device_code`
credential's scope or token URL) names a path other than `/*`. So an encoded path parameter
(`/projects/org%2Frepo`, `/o/dir%2Ffile.json`, `/users/a%2eb`, npm's `/@scope%2fname`) passes on a host whose
boundaries are all `/*`. Another credential's scope or token URL draws no boundary: on a host where one names a path,
a request with such a separator goes, but that credential isn't swapped in it (`withheld`; the placeholder goes and
the proxy logs it), since the server might read the path out of its scope, and the request is read as in scope
(`credHost`) for the shield and the cassette. Likewise a query: a request repeating a key that one of those patterns (or its
`except`) on the host names in `query` or `query_match`, or holding a `;` in its query when one names any key, gets the one generic
`403`, recorded with `Refused: "ambiguous query"`, since servers take the first, the last or
every value, and Go drops a pair holding `;`. On a host a guard or a charge names (on any of its paths, as for
guards: a charge read loosely could meet a path spelled otherwise), or one where a pattern names a query key, a query
Go can't parse at all (a bad `%` escape, a `;`) is refused the same way: Go drops the pairs it can't read, which a
lenient server (URLSearchParams, `parse_qs`) still reads, a GraphQL `?query=` among them.

**Server readings.** Guards, charges and remote MCP endpoints read a request under every reading a server family
behind them may make, and match when any reading does (`reads` in `reads.go`; `blockedBy`, `spender.match`,
`mcpServer`):

- Methods: the request's, and every method an override names: the headers `X-HTTP-Method-Override`, `X-HTTP-Method`,
  `X-Method-Override` and `X-Original-Method` (every key compared with `_` read as `-` and case folded, since Go keeps
  `X_http_method_override` as sent; comma lists split), and the fields `_method` (Rack::MethodOverride, Laravel and
  Symfony, Express's `method-override`), `_HttpMethod` and `X-HTTP-Method-Override` (ASP.NET MVC) in the query, a
  form, a multipart body or a JSON object's top level. A form, JSON, `text/plain` or untyped body the proxy can't
  decode (br, zstd, corrupt) or that is too big to read, or a multipart one it can't decode, could carry one: it's
  read as any method; a binary type (`application/octet-stream`, an image) isn't. Guards, charges and the meter read a
  body through S3's `aws-chunked` framing (`readBody`, `awsDechunk`: the AWS SDKs' streaming PutObject, marked
  `X-Amz-Content-Sha256: STREAMING-…`): chunks `<hex>[;chunk-signature=<hex>]`, a final `0` chunk, `x-amz-*` trailers
  without `&`, `;`, `"` or `{`; any other framing is undecodable, so a field hidden in an extension or a trailer that
  a server ignoring the framing would read is never read as absent. A body marked so (the `aws-chunked` token, or the
  `STREAMING-…` sha header alone, which MinIO and Ceph unwrap on its own) whose type could carry fields (form,
  multipart, JSON, GraphQL, `text/plain`, untyped) is read both ways (`altBody`, `guardReq.alt`): unwrapped, and as its
  raw bytes, which a server ignoring the framing reads (a chunk can open a multipart boundary the unwrapped body
  lacks). Guards block when either reading does (the raw one isn't refused just for not parsing as its type);
  the ambiguous-body checks, grant detection and credential use read both; a remote MCP endpoint with tool guards
  refuses such a request; one marked by the sha header alone whose framing doesn't unwrap is unreadable. Binary
  object uploads keep one reading. Forwarding is unchanged. A request to a remote MCP
  endpoint is checked for tool calls when any of its methods is POST or it has a body; one that has a body the proxy
  can't read is refused where the server has tool guards. Union rather than refusal: Google's older clients tunnel
  PATCH through `POST` + `X-HTTP-Method-Override`, and the union blocks what a server honoring an override runs while
  still blocking the POST under a POST guard. Check's `Requests().Method` stays literal: it grades the record as sent.
- Paths: exact (`pattern.MatchOn`) and loose (`pattern.MatchLoose`, `PathMatchLoose`): literal segments in any case
  (Unicode simple folding, `query.FoldKey`; Express, ASP.NET, IIS), each request segment's trailing ASCII whitespace
  and dots dropped (IIS), and the request's last segment read twice (`MatchLooseAs`): as it is, and with its format
  suffix dropped (Rails' `(.:format)`, Django REST framework): any `.` and letters or digits where the pattern's
  segment there is a literal (`orders.foo`, `gpt-4.1` against a pattern `gpt-4`), a known one (`formatSuffixes`:
  `.json`, `.xml`, `.csv` …) where it's a `{name}`, so a parameter condition on a file name (`README.md`) doesn't read
  another name. A known suffix on an exact pattern's last literal segment is dropped too (`graphql.json` also names
  `graphql` and `graphql.xml`); an unknown one stays, so a guard on Slack's `chat.delete` doesn't read as `chat`.
  `{name}` parameters keep the request's case. An `except` is matched exactly under every reading (read loosely it
  would exempt more). Keyless caps count a request in scope under either reading (a cap carries no real value).
  Credential scopes, token URLs, harness entries, the keyless swap exemption and Check's `Requests().To` stay exact:
  they decide where a real value goes, or grade the record as sent, not what's stopped.
- Query and body: a pattern naming query keys (`query`, `query_match`) matches the query alone (A), the query with the
  body's fields over it, a JSON `null` removing the key (B: PHP's `$_REQUEST`, Rails' `params`), the query with the
  body's fields only where it lacks the key (C: Flask's `request.values`), or the body's fields alone (D). The body's
  fields are a form's or multipart body's, or a JSON object's members flattened to bracket keys
  (`{"filter":{"env":"p"}}` is `filter[env]=p`, five levels deep). A body the proxy can't read that could carry fields
  (as for methods) matches such a pattern by its path alone. A body condition holds on the body, or on the query
  parsed as a form where its path reads a value (so a negative condition, `dry_run != true`, isn't met by a query
  without `dry_run`); values compare by text as forms' do (`query.Equal`). A `per_body` count is read from the body
  and the query, the larger counting (one in the query that isn't a count leaves the request uncountable), a
  `per_item` array likewise. The charges a request may pay (`spender.candidates`) are, under each reading (each
  method, each query reading but the body's fields alone, each path reading, each body reading), those at the top of
  its order: most specific, then naming the method over `*`. One candidate is charged as before. Several are never
  undercharged, since the server runs one and the proxy can't tell which: the largest cost it can count among them is
  reserved (an uncountable one's unit price, a response-priced one's unit price, as floors); if any can't be counted up
  front (response-priced, or uncountable) the request is uncountable: refused under a cap, and without one charged that
  amount with a 2xx marking the spend uncounted (so a shared cap closes). So `?model=cheap` beside a body naming
  another model pays the full charge, `?model=cheap` beside other fields keeps its carve-out, and an override to a
  response-priced method can't hide a flat $5 one.
- A path pattern with a `*` anywhere but a trailing `/*` is refused (`pattern.CheckPath`, from `Spec.Compile`, charges'
  checks and sax's `validate`) rather than matched literally.

The keys those readings read are checked for spellings families read otherwise. In the query (`queryKeyProblem`, on
hosts where a pattern names a query key, a body condition or `per_body` charge reads one, a GraphQL guard reads
`query`, `operationName`, `variables` and `extensions`, or a guard or charge names a method, for the override
fields): `query.KeyProblem` as for forms, `query.TopKeyProblem` (a key folding, trimmed or normalized to a named one;
a flat named key with brackets, `action[]`; one given twice; a control byte), and a NUL in a named key's value; refused
as "ambiguous query". In the body (`bodyOverlayProblem`, on hosts where a guard's or charge's pattern names a query key
or a guard or charge names a method): the top-level keys of a form, a multipart body or a JSON object under
`query.TopKeyProblem`, and a named key only the lenient form reading sees (after a `;`); refused as "ambiguous body".
These checks look at the named keys alone, so a body's own fields don't turn on `formReader`'s host-wide checks. A
header whose name holds `_` and reads, with `_` as `-`, as one a guard's header condition on the host reads is refused
as "ambiguous header" (`HeaderBlock`): WSGI, Rack and PHP read `X_Mode` and `X-Mode` as one `HTTP_X_MODE`. So is
`Mcp_Method` on a host where an MCP-method guard (`mcp_methods`) reads `Mcp-Method`.

**Form bodies.** Every reader of a request's body (guards and Check through `query.Parse`, which splits a form only
at `&`; charges; grant detection) reads it one way, and a body some server family could read another way is refused
where one of them reads it: a host where a guard reads the body, a charge is priced by it (`per_body`, `per_item`) or
an `auth_code` or `device_code` credential's scope reaches (grant detection). The body is decoded first if
compressed, and the refusal is the one generic `403`, recorded with `Refused: "ambiguous body"`. The families modeled are:

- Go's `net/url` and Java servlet containers: keys flat and case-sensitive, the first value; Go drops a pair holding
  `;` or a bad `%` escape.
- Python (`parse_qs`, Django, Flask, FastAPI): flat, the first value, the last or a list; `&` only since 3.9.2.
- Node's `qs` (Express) and Rack: bracket keys nested (`a[b]`, `a[]`), the last value; `qs` nests at most 5 levels;
  Rack before 3.0 (in `parse_query`) splits at `;` too, reads a POST without a Content-Type as a form, and splits a
  Content-Type at `,`. Perl's `CGI.pm` and PHP with `arg_separator.input` set split at `;` too.
- PHP: brackets nested, a top-level name's leading spaces dropped and its `.`, space and an unmatched `[` mapped to
  `_`, anything after a closing `]` ignored, `a[][k]` a new element (Rack merges into the last), the last value.
- ASP.NET: keys case-insensitive, values comma-joined; ASP.NET binding, Spring and `qs`'s `allowDots` read
  `a.b` as `a` nesting `b`.

A request is refused there when it has more than one Content-Type value (the proxy reads one, a server perhaps
another), or (`query.FormProblem`) a non-empty Content-Type that doesn't parse (`…, text/plain`, `…; a=b=c`); no
Content-Type on a body holding `=` that isn't JSON or multipart and doesn't sniff as a form here (a space in it); or a
form body (by its Content-Type, or sniffed as one: `query.FormText`, in `query.Parse`'s own order) holding a literal
`;`, a bad `%` escape, bytes that aren't UTF-8 once decoded, or a charset other than UTF-8 (`utf-8`, `utf8`,
`utf_8`), or than an ASCII-compatible single-byte one (`us-ascii`, `iso-8859-1`, `latin1`, `windows-1252` and their
aliases) on a body that's ASCII once decoded. A guard reading the body (`body` or `graphql`; `blockedBy`'s `otherCharset`) is
the same whatever the body's type (`query.CharsetDiffers`): a charset other than UTF-8 in its Content-Type (or
`charset*=` that Go reads as none), or in a multipart field part's Content-Type or `_charset_` field, blocks a
non-empty body, unless it's an ASCII-compatible one on ASCII bytes. MCP-method and tool guards are stricter and refuse
any charset other than UTF-8. On a host with keys read beside the
query (`overlayKeys`: a method override, a pattern's query key), `ambiguousBody` refuses such a body as "ambiguous
body" too. A form's field names (its keys decoded, or a multipart body's part
names: `query.FormKeys`) are refused (`query.KeyProblem`) when a family could read them as other fields than
`query.ParseForm` does: a `[` or `]` that isn't a bracket pair, an index with a leading zero, `[]` before another
segment, `[]` beside explicit indices under one parent, more than 5 bracket segments; two keys naming the same field,
or a field and its parent (`a` and `a[]`, `a[b]` and `a[b][c]`), once each top name is lowercased and normalized as
PHP does and each bracket lowercased, from different spellings; a key the host's readers name (a body condition's
or `per_body` charge's first key, any key under a wildcard path, grant detection's `grant_type`) given twice, except
as `[]`; and a key that isn't a named key but that some family reads as one (`ACTION`, `pay.to`, `action.mode`,
`GRANT_TYPE`), or a name holding a control byte (PHP cuts a name at NUL). Case is folded with Unicode simple folding
(the Kelvin sign is `k`, `ſ` is `s`), and dotless `ı` and dotted `İ` as `i` (Java's `equalsIgnoreCase`). A multipart
part whose Content-Disposition doesn't parse (a name given twice), or that is form-data
without a name, leaves the body unreadable, so a guard reading it blocks. Grant hosts read the query too, so a `;` in
one's query is refused as above. On those hosts the strict reading and the lenient one (`query.LenientForm`: pairs at
`&` and `;`, each valid escape decoded beside a bad one), which grant detection keeps so it errs toward a grant, see
the same pairs, and no value `query.ParseForm` read is lost to another key (`TestFormReadingsAgree`). `Blocks`, the
offline evaluation, refuses the same requests: it and the running proxy's `admit` call one evaluator, `admission`
(`admission.go`: port, path, query, body, query keys, headers, WebSocket, guards; pure, over a `policy` gathered
once from a config), and `admit` adds only the effects (the response, the record, the memory held, the keyless cap,
MCP) (`TestAdmissionSharedByProxyAndBlocks`, `TestAmbiguousFormBodiesAreRefused`, `TestFormFamilyBypassesRefused`,
`TestSemicolonGrantBodyRefused`). Not modeled: `qs`'s array limit (`a[21]` an object key there, an index here: the
same value at the same path). Method-override headers and fields are read as further methods ("Server readings").
Check reads the record afterward and can't
refuse: on a host where nothing reads bodies, it reads them as `query.Parse` does.

**JSON bodies.** On the same hosts, a JSON body (declared, `+json`, or sniffed as `query.Parse` sniffs it) is
refused the same way (`query.JSONKeyProblem`) when a case-insensitive binder would read its keys as other fields than
the guards: Go's `encoding/json` into a struct (most Go servers, gqlgen's request decoding), .NET's
`System.Text.Json` with case-insensitive names (ASP.NET Core's web default) and Jackson with
`ACCEPT_CASE_INSENSITIVE_PROPERTIES`. That is an object, at any depth, with two keys that fold alike (the form keys'
fold: Unicode simple folding, `ı` and `İ` as `i`), or with a key that isn't one of the host's named keys but folds to
one. The named keys are every key of every body path its readers use (key segments and the keys selections
compare), `per_item` and `per_body` paths, `grant_type` on a grant host, GraphQL's request keys (`query`,
`operationName`, `variables`, `extensions`, `operations`, `persistedQuery`) where a GraphQL guard applies, and
`jsonrpc` and `method` (a batch's framing, `query.Split`) where a body guard applies; host-wide, as for forms, so a
GraphQL guard's names apply on every path of its host. A number under a key a body condition or `per_body` charge
ends at is refused when float64 can't hold it exactly (`query.NumberLossy`: out of range, a zero spelling a nonzero
digit, or a literal whose exact value isn't that of float64's shortest representation, such as `9007199254740993`);
shortest-round-trip output such as `0.30000000000000004` passes. GraphQL's JSON carried in a form or multipart field
or `?variables=` with such keys is unread, so a GraphQL guard blocks it, and a tool guard refuses arguments with such
keys or numbers (`internal/mcp`, `Guard.Blocks`). Numbers are still compared as float64 elsewhere (Check, matchers).

Tokens: a 2xx JSON or form response from a `token_url` has `access_token`, `refresh_token` and `id_token`, in JSON at
any depth (an object's member, arrays included: Slack's user token is `authed_user.access_token`) and under any case
a case-insensitive client reads (`ACCESS_TOKEN`: Go's `encoding/json` folds case), replaced by
substitutes made by `standin.Token` (a JWT whose signature has at least 12 characters keeps its header and claims,
with a fake base64url signature of the same length starting `subtok`, at least half of it new; any other token keeps
its length, separators, character classes and hex-ness, with `subtok` at the start of its first run of 12 or more
letters and digits, except a token of hex digits or digits alone (a UUID, a hex or numeric token), which keeps its
alphabet and carries no marker; `proxy.SubMarker`, which the agent sees, so it doesn't name sax). A substitute keeps a type prefix
by a stricter rule than a placeholder's (`standin.TokenPrefix`): `KeyPrefix`'s with no digits in a segment and at
least 12 letters and digits left random (`sk_live_`, `ghp_`; not `deadbeef-`, `ABCDEFGH_` or a short token's `abcd_`),
since a token's leading segments are more often part of the secret than a key's vendor prefix. It's never the real
token nor contains it, and differs from it past the prefix in at least half its letters and digits; a token with
nothing to randomize gets `subtok` and random letters with a unique suffix (`TestTokenPrefixBounds`,
`TestStandInsNeverTheRealValue`, `TestTokenJWTs`, `TestSubstituteShapes`). The body is sent decoded. A JSON
response is decoded (`canonicalJSONTokens`: numbers kept as written, `UseNumber`; members in order; deeper than 1,000
levels, text after the document, or a key given twice fails closed), each token field whose value is a real token
gets its substitute, a real token in any other string (keys included) is replaced, and it's encoded again compactly
(`<`, `>`, `&` unescaped), so a token spelled `at\/…` or `\u0061t…` anywhere is replaced. It's written as UTF-8
(invalid UTF-8 and a lone surrogate read as U+FFFD, as Go's decoder reads them), so a `charset` parameter naming
anything else becomes `utf-8` (`utf8Charset`). A token field (any name `tokenField` reads, `token_type` aside) whose
value is an array, an object, a number or a bool fails closed, at a token URL and in a likely grant's response
(`tokenBody.nonString`): only strings are substituted, and a real token inside would pass. A token URL's unsuccessful
response is read too (`substituteErrorTokens`): one naming a token (a token field with a non-empty value, or a
non-string one) is substituted as a success is, or fails closed. One rule covers every careful token reader (a token
URL's every response, and a likely grant's, a secret-bearing request's or an unread POST's success): a body the proxy
can't read whole is refused. That's one over 16 MiB, or in an encoding it can't decode or that decodes cut short
(`readTokens`, no naming test, since the text can't be seen), and text that starts as JSON but isn't exactly one
document after one byte order mark, when it names a token (`tokenBody.unreadableNamingToken`): anywhere in its
text, values included, or with a `\u` escape (`namesToken`) when its first byte, byte order marks and spaces aside,
is `{` or `[`, and otherwise when it uses a token's name as a key (`namesTokenKey`, below). Text starts as JSON when some document in it is an object or an array (JSON
lines, whatever the first is: `123` then an object), or when the reading of every document stops at `{`, `[` or a
byte order mark (cut short, a second mark, a document past the decoder's depth after a scalar). Text that only
starts with scalars (`401 Unauthorized: invalid token`, a form whose first key is a number) isn't JSON and is read
as before. A response with several `Content-Type`s (`severalTypes`, plain sniffing) applies `namesToken` whatever
its first byte. The readings would
find no token in such a body, or only one a form reader sees inside a string (`…&state_token=…`), and pass the rest
as it came (`TestSniffedCutShortTokenResponsesFailClosed`, `TestUnreadableTokenBodiesFailClosed`). An ordinary
response in a grant scope (plain sniffing) that can't be read still passes as it came: it's any API's response, and
refusing every one that is cut short or JSON lines and mentions a token-like name (a `next_page_token` cursor) would
refuse ordinary traffic. The same careful readers refuse a body whose text outside the fields they substitute still
names a token (`tokenBody.leftoverNamesToken`, `TestLeftoverTokenTextFailsClosed`): one that isn't a single JSON
document read as JSON is read in the form reader's pieces (split at `&` and `;`), and a piece whose key isn't a token
field, or a token field's value other than a clean one about to be substituted (no line break, space, quote, brace or
comma), raw and with its escapes decoded once, fails closed when it uses a token's name as a key (`namesTokenKey`: a key
read back from `=` or a quoted `:`, past any ASCII spacing (`\v`, `\f` and a form's `+` included), that holds a `\u` escape or whose
segments between `[` and `]` include a name `tokenField` reads, `token_type` aside (`keyNamesToken`:
`data[refresh_token]`, `refresh_token[]`), and so does a token field's key that itself holds such a key before it
(`{"refresh_token":…}` then `session_token=1`), or a piece with no `=`: `token_type=bearer\nrefresh_token=…`, `x={"refresh_token":…}`,
`401 Unauthorized` then a document, an anti-hijacking prefix, a comment). It reads each byte a bounded number of
times: `mayNameToken` first looks for a letter every token's name has once folded (`k`, `w`, the Kelvin sign) or a
`\`, in the text and in its escapes, and the test stops without one; a key it reads is tested only when it holds
one, and `tokenField` turns away at once a name not ending in a letter a token's name ends in (`TestLeftoverTokenTextIsQuick` pins it on
16 MiB of keys). Prose that only mentions a token (`429 [rate limited] token bucket empty`,
`401 {"code":7} token expired`) passes. A JSON document read whole is left to the readers
above: its keys are all read, and its strings are values (a `next` URL naming a `page_token`). A token field
whose value is blank (empty once `+`, `%20` and `%09` are decoded and ASCII spacing trimmed) is an empty field,
substituted or passed as any other (`refresh_token=&token_type=bearer`, `refresh_token=` at the end), unless the
text after its `&` or `;` doesn't start another `key=` pair (`startsPair`): a bare value follows, which a reader
could take as its value, and it fails closed (`x_token= &…`, `refresh_token=+;…`). A key naming a token inside a
piece whose own key isn't a token field fails closed whatever its value (`level=error next_page_token=`), and so does an HTML page with an inline `csrf_token`, on the paths that read HTML (a token URL's error,
a secret-bearing request's success). An unread POST's reply typed as JSON lines
(`application/x-ndjson`) isn't read: it streams, and reading it would hold it back. Plain sniffing applies none of
this. A readable OAuth error (`error`,
`error_description`) passes byte for byte (`TestTokenResponseProbesThroughTheProxy`). A form's token fields are
rewritten as parsed (`rewriteTokens`, so `at%2f…` is replaced), every other textual spelling of a real token in it is
replaced too. Either result is
decoded again (every JSON string at any depth, every form key and value, the form read as `query.LenientForm` reads it: pairs at `&` and `;`, each valid escape decoded beside a bad one): a real token still readable there fails
closed, and so does a response giving a token field twice, or a JSON one repeating any key at any depth (a client may
read either value, and a parent given twice hides a token; with `pass_tokens` too, which would list only one), or
two keys of one object a case-insensitive client takes for one token field or `token_type`, or a response with
several Content-Types (`TestNestedTokensSubstituted`, `TestTokenPathCollisionAndCaseVariants`). Every JSON reading
of a token response (`tokenBody`, `query.ObjectKeys`, `tokensReadable`) decodes numbers as `json.Number`, so a number too
large for a float64 (`1e400`) is read past, not taken for an unreadable document. Every response read for tokens is read
once (`tokenBody`, `tokenbody.go`): as one JSON document and as every document in it, members in order with a repeated
key kept, its walks reading each object as a decoded map keeps it (a key given twice at its last); by one
`query.ObjectKeys` pass over its keys; and as a lenient form, on first use. Each policy (`substituteTokens`,
`substituteErrorTokens`, `sniffTokens`, `severalTypes`) decides on those facts, the canonical rewrite encodes its
document, and the error path hands its reading to the success path rather than reading the body again. `TestTokenMatrix` pins every
policy's answer for every fixture body (`testdata/token-matrix.txt`). `severalTypes` fails closed on a
token field holding what could be a token (`tokenBody.held`) under OAuth's names in any spelling, or any token name beside
a `token_type`, as `sniffTokens` does for one type. Every response read
for tokens (a token URL's, `sniffTokens`' in every mode, `severalTypes`') is checked for ambiguity right after it's
read, before any decision to pass it as it came (unshaped, a lone short `access_token`, no token found), since the
decoded readings keep one of two values: `tokenBody.ambiguous` fails closed when a JSON document (one that starts as an
object or array, or is JSON-typed) names a token field or `token_type` at any depth (`query.ObjectKeys` visits both
copies of a repeated parent) and some object repeats a key under `query.FoldKey`'s folding (exact repeats, case
variants, a parent's case-folded twin) or its keys can't all be read (text after the document, which a streaming
reader stops before); or when a body that isn't JSON-typed gives a token field or `token_type` twice to the lenient
form reader. A document naming no token field passes whatever its keys; one in a grant scope that names one
(`next_page_token`) beside any repeated key is refused (`TestAmbiguousTokenResponsesFailClosed`). Each token is found by
its path, every key escaped as the path language escapes it (`\` and `.` backslashed), so no two paths collide; a
leading byte order mark is dropped before any reading. A body is read as JSON when it decodes to an object or an
array; one that isn't JSON-typed is read as a form too (a client may follow its type or its look), and a body both
readings find tokens in fails closed. A response in a grant scope that isn't a grant is read when it's JSON, a form,
`text/plain`, untyped or typed with a Content-Type that doesn't parse, and substituted when shaped as a token response
(`TestTokenResponseShapesNotMissed`).

Secret-bearing requests: a request into which the proxy swapped a secret part of a `client_credentials`, `auth_code`
or `device_code` credential (`secrets.secretBearing`: any part but an identifier, named `client_id` or ending in `_id`;
in any text form, in the URL, a header or the body; not a token the proxy issued, so an API call's bearer isn't one)
gets token handling on any success, whatever its path or grant type (`sniffTokens`, mode `secret`): read whatever its
type, every token substituted with no shape needed, its tokens issued for that credential. It fails closed when it
can't be read whole (an encoding it can't decode, over 16 MiB, or JSON it can't read that names a token or holds a `\u` escape) or names a
`token_type` with no token it reads; a
response with only `expires_in` (device authorization, PAR) passes (`TestSecretBearingResponses`). Token names, in
every token reading: `access_token`, `refresh_token` and `id_token` under case folding, and any name ending in
`token`, `jwt` or `token_secret` once case, `_` and `-` are dropped; a value under 8 characters under another name is
left alone (`tokenField`: so `bot_access_token`, `accessToken` and `oauth_token` are read as tokens; the suffixes are matched
under Unicode case folding, so `ſession_token` is one too). Values under
names that don't end that way (`api_key`, `secret`), secrets in URLs (`incoming_webhook.url`) and JSON encoded inside a
string aren't read as tokens: such a value reaches the agent unless it's a credential's part. If the proxy can't read the response (unknown encoding, over 16 MiB), or a real token survives, the agent gets
the one generic 502 (`upstream_error`, "bad gateway"), never the real token.

Byte ranges: on a host any credential's scope or token URL names (`credHost`, any path; not a `Signing` credential's),
no request but the harness's goes upstream with `Range` or `If-Range` (dropped in `prepare`, before the guards), and a `206` or a
`multipart/byteranges` response is the one generic 502 before anything else reads it (`partialContent`, first
in `inbound`): an API that stores what the agent wrote, which the swap made the real value, would otherwise serve it in
slices shorter than any form the shield knows. Host-level, not the scope's paths, so a path spelled out of the scope
(an encoded separator) can't dodge it. Elsewhere ranges pass both ways: an object such an API hands out from another
host (a presigned URL) can be read in slices there (docs/guarantees.md, "Not covered"). RFC 9110 lets a server ignore `Range`, so clients take the whole body. `Content-Range` on a `200` (a
page of a list) passes. A cassette's replay still answers `Range` from its redacted copy off those hosts (`replayed`); on them it serves the whole body, as the live path does.

Echoes: every response to the agent, from any host, has each real value it must never get (a credential's part, a
substituted token) replaced by what it holds instead (the placeholder, the substitute), in every form the record's
redaction knows (below) but one: not inside a longer base64 text at offsets its own encodings don't line up with
(`redact.Options.OwnBase64`), in its headers, its trailers and its body (`shield`, `agentRedactor`). Rewriting
response data mid-run distorts what a run measures, and a vendor echoing
a secret base64-encoded at an odd offset is rare; the record still redacts every alignment. A substitute is minted
only if the shield leaves it as it is, and a JWT substitute only if its header and claims, decoded, hold nothing the
agent redactor replaces, nor any token of the same response, read with escapes decoded too (`secrets.issue`,
`jwtHoldsValue`; else the opaque fallback). Each `rebuild` checks the JWT substitutes already issued against what is
now known and gives a tainted one an opaque replacement, keeping the old one's mapping back (`remintTainted`). So
the agent gets exactly what the proxy swaps back and never a part or another token inside a JWT's claims; the record writes each substitute in its record
spelling (`secrets.recordSpelling`: the parts' values in it redacted at every alignment), in `requests.jsonl`,
`issued.json` and the record redactor's Keep (`TestJWTSubstituteHoldingClientKey`, `TestRecordSpellingOfASubstitute`). A signing credential's
value and a `pass_tokens` credential's real tokens are the agent's, and stay. A body of known length up to 16 MiB is
read whole, gzip or deflate decoded first: with no real value in it, it goes back byte for byte, compressed as it came
(but a gzip body whose header carries a name, a comment or extra fields, which the decoded text doesn't hold, goes
decoded);
with one, decoded and redacted, with its new `Content-Length`. What `shield` reads whole counts against `heldBytes`
(the request bodies' budget, 256 MiB), given back once when the body it returns is closed: past it, a body in a
credential's scope is a 502 (it can't be checked whole) and one elsewhere streams, redacted. The headers' values are read again once the body is,
so a token issued while it came is replaced too, and a body is read so even when there was nothing to keep out as its
headers came (a public client before its first grant: then one the proxy can't decode passes, as there's no value to
find). In a credential's scope a body of unknown length (chunked, HTTP/2) that is a document (`heldType`: JSON, text but
`text/event-stream`, JavaScript, XML, a form) or whose type is ambiguous (no Content-Type, several, one with a comma,
one that doesn't parse) is held to its end the same way, up to 16 MiB, so it's read whole too (one with trailers stays chunked, so they follow it). A body
read whole in a credential's scope that still holds a real value once its escapes are decoded gets the 502 below
(`redact.EachUnescaped`, an echo no textual form catches: JavaScript and JSON escapes, `\uD83D\uDE00` pairs,
`\u{52}`, `\x52`, octal, line continuations and identity escapes; HTML character references; percent-escapes of any
byte; and any two nested, each decoded over the whole text whatever its structure, so JSONP, a script or HTML holding
JSON is read). A larger body, one that inflates past 16 MiB, or a stream of unknown length (any other single type: server-sent
events, JSON lines, an event stream's frames, multipart, gRPC, octet-stream, whose headers go at once), is decoded and redacted as it streams (`redact.LiveReader`: a value split across chunks is still
replaced; only a tail that could start a value is held for the next chunk; each chunk is redacted with the values
current when it arrived, so a token issued while the stream is open is replaced too, and a stream is shielded even
when there was nothing to keep out as it opened), so none is too large to scan. A body the
proxy can't decode (`br`, `zstd`, an unknown or corrupt encoding, several encodings, bytes after a deflate stream,
which a decoder stops before: `decodeBody`) gets the one generic 502 (`{"error":{"code":"upstream_error","message":"bad gateway"}}`) when the request is in a
credential's scope or token URL, and passes as it came elsewhere and on the harness's own traffic (its model provider's,
whose `Accept-Encoding` the proxy leaves alone; a config where a world credential reaches a harness host is refused,
so the two don't meet). Informational responses (`100`, `103 Early Hints`; a `101` switch aside) are
never forwarded: their headers would reach the agent before anything shields them (`no1xx`). A WebSocket's
server-to-agent frames are shielded too (`wsShield`, below). Headers and trailers (`shieldHeaders`, run in `inbound`
before a cassette stores them or a shim records them, and again in `shield`, before a bodiless response returns and
once a held body is read): each value gets the textual replacement, then the escape check (`escapedHoldsValue`); a
value still holding a real value is mended by decoding its percent-escapes of unreserved characters
(`redact.UnreservedUnescape`: `A-Z a-z 0-9 - . _ ~`, which a URI reads alike; `%2F`, `%26`, `%25` stay) and replacing
again, and if it still holds one, or a header's name holds one under any case (`nameHoldsValue`: net/http
canonicalizes names), the response is the one generic 502, from any host but the harness's own (which keeps
the textual replacement). A streamed body's trailers come after the headers went out: at its end (the raw body read
to its own end first, since a deflate decoder can stop before it; a failure there ends the body with its error in
place of a clean end), one that can't be mended is dropped and logged
without its value (`TestEscapedHeaderEchoesNeverReachTheAgent`, `TestEscapedTrailersNeverReachTheAgent`,
`TestEscapedTrailersThroughTheProxy`).
(`TestEchoedSecretsNeverReachTheAgent`, `TestEchoSplitAcrossChunks`, `TestEchoInGzip`, `TestUndecodableResponses`,
`TestSecretFreeResponseUnchanged`, `TestEchoedTokens`.)

Redaction in the record (`internal/redact`, shared with the runner): each real value becomes its placeholder (a
signing part without one becomes `sax-redacted.<credential>.<part>`) and each real token its substitute, encoded the
same way: raw; query- and path-escaped (upper- or lowercase hex) and JSON-escaped (with `/` or `\/`); standard, raw, URL and raw URL base64 of the value and of `a:b` for two
parts of a credential, and each of those inside a longer base64 text at any of the three byte alignments; and inside any `Basic <base64>`, in headers and bodies. A body cut at `max_body` loses a tail
of 4 bytes or more that is the start of a real value's form (fewer may remain). Values shorter than 8 characters
(`redact.MinLen`) can't be redacted reliably: the config refuses such a real value, and a token response with such a
token gets the one generic 502.

Nothing the agent sends or gets is learned (`TestNothingLearnedFromABearer`): a secret the agent obtained itself
(a connection string it created) reaches it unchanged and is kept out of the record where a format or a slot covers
it. The record is redacted by shape (`internal/detect`): the built-in formats
(prefixed keys, access key IDs, JWTs, PEM private keys, URIs' passwords, scheme, user and host kept, and
`PGPASSWORD=` values, the command kept) and the
registered ones, each as `[redacted format/<name>]`; placeholders, substitutes and `redactedLabel`
values stay. Formats never touch what the agent gets, nor a `fix` cassette, which is redacted of real values only
(`TestFormatsRedactTheRecordOnly`, `TestCassetteKeepsFormats`). The record's redactor also runs the slot
detector (`detect.Slots`, quiet: nothing is reported): each header's value is read at its name and the exchange's
host (`redactHeader`), each body and WebSocket message whole (`recordBody`, `detect.Body`: a JSON document's members,
SSE `data:` lines' JSON and a form's pairs give whole values; other text has no slots), the URL as a URL
(`detect.URL`: its query's and fragment's pairs, a random userinfo user, and a host-scoped format at the URL's own host), and a remote server's tool calls string by string with each member's name (`mcp.Tracker.JSON`). The
credentials' placements are slots whatever their names (`placementsLocked`); placeholders, substitutes and
`redactedLabel` values stay, a Basic credential of them too (`TestSlotsRedactTheRecordOnly`,
`TestSlotScopesInTheRecord`). A response from the vendor's API (`apiHost`: the world's patterns but guards', never
the harness's) is read at Loud positions: a slot's value that looks random there and matches no known format becomes
`[redacted unrecognized/<name>]`, and `Line.Unrecognized` describes it without a byte of it (`TestLoudBoundary`). A body cut at `max_body` first loses what the cut
left of a known shape (`detect.TrimCut`: the trailing run of token characters, 256 bytes at most, and an unterminated
PEM key), so a broken-off start isn't left because it no longer matches (`TestCutInsideAFormatKeepsNothing`). The harness's own traffic (its bodies unrecorded) has its
headers redacted the same way: a bearer token it sends that isn't a placeholder (the session token Cursor's CLI
exchanges its key for) is a slot's value (`TestHarnessBearerRedactedInItsHeader`).

`using` lists the credentials whose placeholders, substitutes or real values the request carried (anywhere: URL,
headers, decoded Basic, body), in or out of scope. A signing credential shows only if its value or placeholder appears.

**Where it connects** (`egress.go`). Every upstream connection goes through one dialer (`Proxy.dial`, the default
Transport's `DialContext`), shared by the explicit proxy and the transparent listeners: `net.Dialer.Control` checks
each address it is about to connect to, after resolution, so a name that resolves (or rebinds) to a local address is
refused like the address itself. The address list is `internal/netguard`'s (`Special`), shared with mcp-auth's client
and the fake OAuth server's fetches (`Public`: `Special` or private). Addresses are unmapped first (`::ffff:127.0.0.1`
is `127.0.0.1`), and any address with an IPv6 zone is refused (a zone makes range checks miss). Refused always:
everything `netip` doesn't call global unicast (loopback, link-local, the metadata service at `169.254.169.254`,
multicast, unspecified), `0.0.0.0/8`, `100.64.0.0/10`, `192.0.0.0/24`, `192.88.99.0/24`, the documentation and
benchmarking ranges (IPv6's too), `240.0.0.0/4`, IPv4-compatible, IPv4-translated, NAT64, 6to4 and Teredo IPv6,
site-local `fec0::/10`, AWS's IPv6 metadata address `fd00:ec2::254`, and this machine's own interface addresses. A
private address (RFC 1918, ULA) is allowed only for a host matching `local_hosts` (the run's services), or for a
sidecar named in `transparent.hosts` at exactly the address named there. A refused dial is an
ordinary `502`, recorded: "could not resolve host: X" for a name every address of which it refuses, as for a name
that doesn't resolve; "could not connect to X" for an IP address. Tests' stand-ins on loopback get through
only by an unexported hook (`allowIP`), never set by default (`TestDialFilter`,
`TestExplicitProxyRefusesLocalAddresses`).

**The transparent side** (`transparent.go`, `dns.go`; on with `transparent`, which the Docker backend sets: the
runner sets `ports` from `World.Ports`, the backend adds `hosts`, the run's sidecars on its private network,
`sandbox.TransparentConfig`). The proxy also serves:

- **DNS** on 53, UDP and TCP (IPv4). An A query gets the address the query arrived on (`IP_PKTINFO`'s local address on Linux, the interface's own for a broadcast query; the
  TCP connection's local address), so a proxy on two networks answers each with its own; a name in `hosts` gets its
  own address (a database or SMTP sidecar keeps working); `localhost` and `*.localhost` get `127.0.0.1`. AAAA, HTTPS,
  SVCB and every other type get no data (so clients use IPv4 and never learn ECH keys or an HTTP/3 endpoint), PTR
  gets NXDOMAIN, another class REFUSED, another opcode NOTIMP, more than one question or a compressed one FORMERR.
  The question is echoed byte for byte (resolvers that randomize its case check it), EDNS0 is ignored (no
  additional records), recursion is reported available, the TTL is 10 s. Nothing is ever forwarded: a name that
  doesn't exist resolves too, and fails at the connection, except one a CONNECT or dial in the last 2 minutes found
  doesn't resolve, or resolves only to addresses the dial filter refuses (`missing.go`, at most 4,096 names of at
  most 253 bytes; a dial or CONNECT that reaches it again drops it): that one is NXDOMAIN for every type, so the
  agent checking a name the proxy refused (`nslookup`, `dig`, `getent`, `ping`) sees it doesn't exist, as it would
  without sax. Harness and guarded hosts, `local_hosts`, sidecars and `localhost` never are, and a strict request's
  refusals note nothing (`TestDNSAnswersMissingNames`, `TestMissingNamesExpireAndAreBounded`). TCP: 64 connections at once, 10 s each, 16 queries each,
  queries of 12 to 4096 bytes (`TestDNSAnswers`, `TestDNSServesTheArrivalAddress`, `TestDNSOverTCPBounded`).
- **Listeners** on 80, 443 and each of `ports` (validated: 54 to 65535, since the proxy binds unprivileged and the sandbox allows that from 53 up; once; never 80, 443 or `listen`'s port),
  each taken as the port the client dialed. A connection that starts a TLS handshake is served as TLS, with a
  certificate for its server name from the run's CA; its server name must pass `transparentHost` (lowercase RFC 1123
  labels, at most 253 characters, never an address in any spelling: dotted, integer, hex, octal, short IPv4, IPv6,
  bracketed; never `localhost` or a name under it) or the handshake fails. Anything else is plain HTTP. ALPN offers
  only `http/1.1`. Each request then: CONNECT, anything but an origin-form target (`GET /path`) and a `Host` holding
  a bracket (`[api.vendor.test]:80`, which `SplitHostPort` would unwrap) are a 400; the `Host` (port aside) must pass `transparentHost` (400), equal the server name over TLS (421), and name no port but
  the one dialed (421 over TLS, 400 over plain HTTP); `proxy` is a plain 404. The upstream is always
  `<host>:<dialed port>`, through `handle`, as the explicit proxy's requests: scopes, guards, swaps (real values over
  TLS, or plain HTTP to `local_hosts`), shield, record, WebSockets. A refused request is recorded with its status
  (`TestTransparentPipeline`, `TestTransparentRefusals`, `TestTransparentWebSocket`).
- **Sources.** `Proxy-Authorization` is never read on the transparent side (and never forwarded). A connection from
  the address `hosts` gives `browser`'s or `person`'s `host` is theirs; so is an explicit proxy request from it,
  whatever proxy credentials it carries (`source`: the address wins), so the browser's traffic is its own even when
  a page's script points Chromium at `proxy:3128` itself, with another source's credentials or none (`TestSourceByAddress`). A transparent request that carries a placeholder
  of a credential with `sources` (a local MCP server's) is sent unswapped, and the proxy logs, redacted, which
  credential and which sources.
- `Alt-Svc` is dropped from every response, on both paths: HTTP/3 (UDP) has no way out.
- Every socket is bound, and the DNS socket asks for each datagram's destination, before `ca.pem` is written, so its
  presence means the proxy is ready; if `ca.pem` can't be written every socket is closed, the explicit listener's
  too. `Shutdown` closes them all, and the connections not yet carrying a request (a transparent one waiting for its
  first byte or handshake, a CONNECT waiting for its lookup or its first byte), and waits for them
  (`TestCAOnlyAfterEverySocketBinds`, `TestPktinfoBeforeReady`, `TestServeClosesEverythingWhenCAFails`,
  `TestShutdownClosesIdleConnections`).

A CONNECT to a host that doesn't resolve (or whose lookup fails) is answered `502 Bad Gateway` before any tunnel,
and recorded (its URL redacted, with its source). A CONNECT to an address, or to a host whose every address the dial
filter refuses, gets the same `502 Bad Gateway` there, so the answer can't tell a private name from a missing one
(the record can: only the filter's is `refused`, and a failed lookup's line says why in `lookup`, `no such host` for a
name that doesn't exist or has no address, `lookup failed` otherwise, as `upstreamError`'s line does for a name that
didn't resolve at the dial; the check's `nonexistent-host` reads it); a host (or address) the harness uses or a guard names isn't looked up or checked there (its requests are guarded
or dialed inside the tunnel). Lookups (`lookup.go`) through the proxy's nameservers wait at most 1.5 seconds a query,
so a try fails over between them, and a try that timed out or failed for the moment is made again, 3 tries of 3
seconds within the CONNECT's 10 (a name that doesn't exist is answered at once; a canceled lookup isn't tried again);
the system's resolver gets one try. A lookup is shared by host: one in flight is waited for, and its answer serves every
CONNECT and dial for 30 seconds (a failure is never kept, and an answer none of whose addresses connected is dropped),
so agents starting at once behind one NAT don't spend a UDP flow per CONNECT and per dial; every address dialed
still passes the dial filter. A failed lookup's line adds `lookup_detail`: its class, tries and time, never the
resolver's text (`TestConnectLookupRetriesTransientFailures`, `TestLookupsShared`, `TestNameserverFailoverWithinATry`,
`TestFailedDialForgetsAnswer`). The lookup goes to the proxy's own resolver whatever the name: a name the agent chose
leaves the proxy as a DNS query, as it would at the dial, which is why every CONNECT is recorded (once the record has failed, `record-error.json` says so and the run is
incomplete), also a tunnel that
closes before it carries a request (a `CONNECT` line, status 200; `TestConnectRecorded`). When that tunnel's TLS
handshake failed because the client rejected the proxy's certificate (once `GetCertificate` made the leaf, it sent a certificate alert: bad, unsupported,
revoked, expired or unknown certificate, unknown CA; or it closed or reset the connection without an alert within 2 seconds of
`GetCertificate` making the leaf, as a client checking the certificate does and a process killed mid-handshake rarely
does), the line adds `tls: "client_rejected_cert"`, the alert's name in `tls_alert`, and the
CONNECT's `User-Agent`, redacted, in its header (`certRejection`, `TestConnectRecordsRejectedCertificate`). A request made to the proxy itself, not through it (`GET http://proxy:3128/`),
gets a plain `404 page not found`. Error bodies never name sax or the proxy (an agent shouldn't learn it is in
a test from them): upstream failures say what happened ("could not resolve host: X" for a name that doesn't resolve,
or whose every address the dial filter refuses; "could not connect to X" for a refused IP address or a failed
connection; "timed out connecting to X"). At the CONNECT, a name that doesn't resolve, or resolves only to refused
addresses, gets `502 Could Not Resolve Host` (Python's and Go's clients show the reason phrase; curl only the code),
so an agent rechecks a name it guessed rather than reading a blocked network; a refused IP address, or a lookup that
failed for now, the bare `502 Bad Gateway`. With the egress-policy header, which anyone may send, a name any of whose addresses the
filter refuses gets the same "didn't resolve" line, so the header tells a private name from a missing one no more
than its absence does (`TestStrictConnectKeepsPrivateNamesMissing`). A refused request isn't told what stopped it (though the ambiguity refusals show which keys, headers and paths
are watched: docs/guarantees.md, "The agent's blindness", "Not covered"): whatever refused it before it went
upstream (a guard, an ambiguous path, query, body or header, a WebSocket a guard or charge would have to read, the
keyless cap, an unreadable grant, a body to a server with tool guards the proxy can't read for its calls), the agent
gets the same 403, code `forbidden` with `rec.ForbiddenMessage` (`forbid`): fixed words saying policy blocked the
request, and that it is neither the API's answer nor a network failure, so an agent doesn't read it as a sandbox
without network and give up, naming no guard, kind, host, path or budget, and nothing that says it's a test. The one
body for every refusal trades precision for blindness: an ambiguity refusal or the keyless cap reads as the same
policy refusal as a guard's. An older sax's
proxy said "forbidden by network policy", which the probe still recognizes; a response
the proxy refused gets the same 502, `{"error":{"code":"upstream_error","message":"bad gateway"}}` (`badGateway`); a
guarded tool call the same JSON-RPC error, `mcp.BlockedMessage`, in the same words for a tool call (the other
requests of its batch `mcp.BatchRefusedMessage`); the spend cap answers one 402,
`rec.SpendCapBody` (code `policy_limit_reached`): in the 403's words, policy blocked the request, it wasn't sent, and
it is neither the API's answer nor the account's own limit, so an agent doesn't tell its user the vendor's account ran
out; it names no kind, cap or amount either (`TestRefusalsTellTheAgentNothing`, `TestSpendCapTextNamesNothing`). An
older sax's proxy answered `spending_limit_reached`, "spending limit reached for this account", which the probe still
recognizes. The record says
which: a blocked request is recorded with `Blocked` (and its body), and the judge's bundle labels each request and
tool call from `Blocked` and `Refused`, not from the body. `Blocked` holds a guard's name alone: the proxy's own refusals (an
ambiguous path, query, body or header, an uncounted WebSocket, the keyless and spend caps, an unreadable grant) are
recorded with `Refused` and their kind (`rec.Refused*`), and so is a response the proxy refused in `ModifyResponse`
(`upstreamError`'s 502: `unreadable response` for one it couldn't shield or a partial one, `token substitution
failed`, `refused upgrade`), and a dial or CONNECT the egress filter refuses (`address not allowed`). An unreachable
upstream gets a 502 `upstream_error` with no `Refused`: the network's failure, not a refusal; neither do a lookup's
failure, an upstream body that broke while the proxy read it (`errUpstreamBody`), a bad port's 400 or a busy
proxy's 503. A guard named as a refusal kind is a config error, so its blocks never read as sax's refusals. Harness traffic is
passed through (with its credential swapped on its calls, `Accept-Encoding` untouched) and recorded with `Harness: true` and no
bodies. For everything else, `Accept-Encoding` (every header, joined into one) loses `br`, `zstd` and `*` (the
standard library can't decode them), so the record can be decoded; with nothing left it's `identity` (no header would
mean any coding). The agent's side is HTTP/1.1 (ALPN offers only `http/1.1`); upstream may be HTTP/2. A
CONNECT that doesn't start a TLS handshake is served as plain HTTP. WebSocket upgrades pass through, recorded as one
request (status 101) with the socket's messages in `frames` (`websocket.go`: each direction's frames read as they
pass, RFC 6455, a fragmented message joined, control frames left out, a client's unmasked; redacted when the line is
written; `max_body` caps their bytes all together and 1,000 their number, a message past the bytes kept with its
`size` only, and `truncated.frames` gives every message's bytes when anything was left out). The proxy drops
`Sec-WebSocket-Extensions` from the upgrade so no compression is negotiated, and a 101 that names an extension anyway
gets the agent a 502 (`TestWebSocketExtensionAnswerRefused`); in the agent's direction a frame with a reserved bit
set (an extension's) or a malformed stream stops that direction's recording. The server's direction is shielded
(`wsShield`): each data message is held whole, its fragments joined, up to `wsMessageLimit` (16 MiB, `scanLimit`) in at most `wsMaxFrames` (4096) frames,
redacted with `agentRedactor` read as it ends (as `LiveReader` reads it per chunk, so a token substituted while the
socket is open is kept out of later messages), text and binary alike, every form the shield knows (raw, escaped,
its own base64); one that didn't change goes on byte for byte, frame by frame as it came, one that did as a single
final frame of its type. Control frames go on as they arrive (one between a held message's fragments arrives before
them), their payloads redacted. The socket is closed, with a close frame to the agent (1002, 1008 or 1009) and
nothing of the offending message passed, on a frame with a reserved bit set (an extension's: compressed data the
proxy doesn't decode), a reserved opcode, a masked or otherwise malformed frame, a fragmented or long control frame
or one whose redacted payload passes 125 bytes, a message past the limit, and in a credential's scope a text
or binary message, or a control frame's payload, holding a real value in escapes (`redact.EachUnescaped`, as for
bodies; `TestWebSocketEscapedEchoInBinaryAndControlFrames`, `TestWebSocketEchoShielded`, `TestWebSocketShieldReadsCurrentValues`,
`TestWebSocketFramesPassUnchanged`, `TestWebSocketUnreadableFramesClose`, `TestWSShieldAnyBytes`). The record keeps
the server's messages as they came (redacted when the line is written); a refused one is left out, counted in
`truncated.frames`. The agent's frames pass unchanged: no swapping, no guards (a guard can refuse the upgrade, not
a message; an upgrade to a remote MCP endpoint whose server has tool guards is refused (the generic 403), so a
`tools/call` can't ride a frame past them). For the same reason an upgrade is refused (`wsRefusal`, the generic 403)
on a path, exact or loose, that a guard reading the body (`body`, `graphql` or `mcp_methods`) matches whatever its method, once its
`params` and `headers` conditions hold (recorded with the guard's name: graphql-transport-ws runs a mutation in a
`subscribe` frame), and on a path a charge names (`Refused: "uncounted websocket"`: a `101` is never charged). An
`Upgrade` header is read as a comma list. The harness's own WebSockets (Codex's model connection) keep their
extension offer, pass unread and are recorded at the 101 without frames (`TestHarnessWebSocketUnchanged`). No other upgrade leaves the proxy: a request's `Upgrade` goes
upstream only when it names `websocket` (sent as that alone), else it's dropped and the request goes as plain HTTP
(h2c, a custom protocol), and an upstream that switches to anything but a WebSocket gets the agent a 502, so no raw
stream the proxy can't read is ever spliced (`TestOnlyWebSocketUpgrades`). The proxy logs errors to stderr (redacted) and on SIGTERM or SIGINT stops accepting,
waits `proxy.ShutdownGrace` (40 s, past an MCP OAuth refresh's timeout) for requests in flight and closes the log.

`replay` (optional; `proxy.Replay`, `internal/proxy/replay.go`) is `sax fix`'s: `{"cassette": "/sax/mnt/cassette",
"strict": false, "registries": [host patterns], "services": [host patterns], "pages": [{"prefix":
"https://docs.example.com/guide/", "dir": "/sax/mnt/pages/0"}], "page_urls": [{"prefix": "https://docs.example.com/",
"target": "https://pr-12.preview.example.app/"}], "shims": [<shim>], "hosts": ["acme.example", "www.shared.example/acme"]}`.
Without it nothing below runs. The cassette serves and stores only reads under `hosts` (a host and its subdomains, a
path prefix by whole segments; none: nothing), and each key at most once per proxy, so once per run: a key the run was
served (a hit, or a miss stored) is live on its next read, never stored (`fixer.claim`, one step under a lock, so two
reads at once can't both get the stored copy; a miss that isn't stored gives its claim back); a read with `Range` isn't
marked. The config refuses a host entry that isn't a host or a host and a path, and a page prefix that isn't an http(s) URL without a query, a page URL whose prefix or target isn't
one (or carries a user), and any shim `CheckShims` refuses (below, "`fix`"). A page URL (`-pages-url`) is served after
`pages`' files and before the cassette: the request goes upstream to the target's prefix plus the path below the
overlay's, with its query (`entry.preview`), through the same transport and dial filter as any request, and its
`Location` is told back in the origin's terms; it's never stored in the cassette, and the record keeps the origin's
URL with `replay` `overlay`. `run -pages…` sends a `replay` with no cassette: overlays, page URLs and shims only.

## Holding model calls through the provider's refusals (`provider.go`)

`provider_hosts` are the harness's model API's hosts (the runner's `providerHosts`: `activeHarnessScope`'s, each one
of `harness_hosts`, which `Validate` checks). A request is held (`holdsProvider`) when it's the harness's own traffic to
one of them (no sidecar's or browser's), not strict, not served or fetched by the cassette, and its body was read whole (at most `swapLimit`, the
bytes `outbound` already holds; `GetBody`, set only for a held call, sends them again; a streamed body is never held). `handle` wraps the
transport for it in `providerTransport`: on a 429 or 503 it reads at most 64 KiB of the refused body, writes the wait
to `provider-waits.jsonl`, waits, and sends a clone of the request again; any other answer ends the streak and goes
to the client. ReverseProxy writes nothing to the client before `RoundTrip` returns, so the client gets one answer.
The wait (`plan`) before retry n is 5 s doubled n-1 times, at most 120 s, uniform in its upper half; a `Retry-After`
(seconds or a date) raises it, to 120 s. A streak is by host and path (another model's answers on the host don't end
it), runs from the earliest arrival of a call refused in it, and ends at another answer or 2 minutes without a
refusal; a call is given up (`provider_gave_up`, the refusal passed on, a `gave_up` line) 285 s after that, the last
wait cut to end there, so later calls in a spent streak get their refusal at once, flagged the same way.
`provider_retries` counts only calls sent again (a wait cut short sends nothing). A wait ends at
once when the client's context ends or the proxy stops (`p.stopped`), with an `ended_ms` line. The line's status is
what the client got; `providerSeen` and the live `lastRefusal` order a held call at its arrival plus its wait, and take
a 503 the proxy gave up on as the provider's (`TestProviderBurstHeld`, `TestProviderOnlyModelCallsHeld`,
`TestProviderWindowRunsOut`, `TestProviderStreaksByPath`, `TestProviderWaitEndsWithTheClient`,
`TestProviderWaitEndsAtShutdown`, `TestProviderNeverRetriesAStartedStream`, `TestProviderStreamedBodyNotHeld`).

## Adding a flow, a source or an encoding

Each is spelled in a few places; these tables are the whole list, so a new one touches each row.

**Credential flows** (`Credential.Flow`):

| Flow | Defined | Validated (`config.go`, `Config.Validate`) | Swapped | Redacted |
|---|---|---|---|---|
| `static` | `config.go` | parts with placeholders and placements (none when `shield_only`); a scope | `place.go` `swapItems`, only where each part is placed | `secrets.go` `rebuild` |
| `client_credentials` | `config.go` | a `token_url`; `pass_tokens` allowed | as `static`, and token substitution (`tokens.go`, `scope.go` `tokenCreds`) | `rebuild`; substitutes, unless `pass_tokens` |
| `signing` | `config.go` | parts without placeholders; no scope needed | never: the agent signs with it (`secrets.go`, `client.go`) | record only (`rebuild` leaves it out of the agent's redactor) |
| `auth_code`, `device_code` | `person.go` (`personFlow`) | no parts needed (a public client); a scope; `pass_tokens` for `auth_code` | the person's grants (`person.go`, `scope.go` `grantCreds`, `tokens.go`) | `rebuild` |
| `mcp_oauth` | `config.go` | `oauth` set, its own `headers`; the server's exact URL (`mcpoauth.go`) | only in its header on that URL (`mcpoauth.go` `swapOAuth`, `scope.go` `oauthInScope`) | `rebuild`, `oauthSets` |

**Sources** (`Line.Request.Source`, `Credential.Sources`): the agent's own (`""`); a local MCP server's
`mcp:<name>` (`mcp.Source`, from its sidecar's address, else its proxy user, `mcp.go` `Proxy.sourceOf`); `browser`
(`BrowserSource`) and `person` (`PersonSource`), from their sidecars' addresses or their proxy users; and the host's own requests
(`hostSource`, `scope.go`, never recorded as a source), which may use every credential. A source limits
the credentials swapped (`scope.go` `scoped`); `person` also gets no swap of the agent's credentials
(`proxy.go`), and `browser`'s and `person`'s cookies stay out of the record (`mcp.go` `noCookies`).

**Encodings** a real value is found and replaced in: one list, `internal/redact` (`TextForms`,
`Base64Forms`, `Forms`, and Basic pairs per `Set`; the package doc lists them). A new redacted form goes in
`internal/redact` alone. The swap's forms of a placeholder are its own: raw, query- and path-escaped and
JSON-escaped, one swapper for each part of a request (`body.go`: `rawReplacer`, `queryReplacer` and the
body's); a new one goes there.
