# Credentials

**To give the agent a vendor's API key without it ever seeing the real value:** declare a `sax.Credential` in
`World.Credentials` and give it in Drive with `d.Start(sax.Give(cred))`. The agent gets a placeholder in the variable
`AgentEnv` names; the proxy swaps the placeholder for the real value only on requests to the credential's `Scope`,
over HTTPS, and only where `Placement` says the part goes. Every runnable example has one:
[`examples/notes`](../../examples/notes/suite.go).

```go
var acme = sax.Credential{
	Name:      "acme-notes",
	Secrets:   map[string]string{"key": "ACME_NOTES_KEY"},                 // where the real value is on the host: a reference
	AgentEnv:  map[string]string{"key": "ACME_NOTES_KEY"},                 // the variable the agent sees, holding a placeholder
	Placement: map[string][]string{"key": {"header:Authorization"}},      // where the key goes: "Bearer <key>"
	Scope:     []sax.Pattern{sax.Host("api.notes.example").Any()},
}
```

## Placement: where each part goes

Every part named in `Secrets`, `AgentEnv`, an `AgentTemplate` or a remote MCP server's `Header` (`{{.part}}`) says
where its value may go in a request, a part only your grader's client sends included (every part gets a placeholder,
and the host clients swap by the same placements), one or more of:

| Placement | Swapped |
| --- | --- |
| `header:<Name>` | inside that header's value, anywhere (`Bearer <key>`, `Token token=<key>`); the name is case-insensitive |
| `basic:user`, `basic:password` | that component of `Authorization: Basic …`, when it's exactly the placeholder (raw, or form-escaped as OAuth's `client_secret_basic` sends it) |
| `query:<key>` | the value of that query key, when it's exactly the placeholder |
| `body:<field>` | the value of that top-level field of a form, a JSON object or a multipart text part, when it's exactly the placeholder |

Infer it from how the vendor's SDK sends the key: `Authorization: Bearer` is `header:Authorization`, Stripe's
`curl -u sk_test_…:` is `basic:user`, Supabase's `apikey` header is `header:apikey`, an OAuth client's
`client_secret` is `basic:password` and `body:client_secret`. A part may have several.

A placeholder anywhere else (another header, the path, another field, a note the vendor stores and would serve back)
goes upstream as the agent sent it, and the request's record lists it in `unswapped`: the credential, the part, where
it was (`header:X-Note`, `query:q`, `path`, `body:content`) and why (`undeclared`; `partial` when a declared query
key, field or Basic component held more than the placeholder; `ambiguous` when the declared place could be read more
than one way: a key given twice or beside a look-alike, several `Content-Type`s, a body without an explicit form,
JSON or multipart type, a multipart part whose `Content-Disposition` is anything but `form-data; name="…"` with at
most a plain `filename` (no `name*`, no other parameter, no `;`, `\` or `"` inside a value) or with any header but
that and a `Content-Type`, a multipart `Content-Type` with anything but one plain `boundary`; `unread` for a declared field in a body the proxy can't read whole (past 32 MiB, encoded in a way it doesn't decode, or compressed inside an S3 streaming upload); `withheld` on a path
with an encoded separator). It never holds a value (an agent-chosen name is cut to 128 bytes between whole characters, its control bytes and bidi controls escaped as
`\x00`, `\u202e`). A swapped multipart body goes out re-framed under a fresh boundary, its `Content-Type` rewritten
to `multipart/form-data; boundary=<new>`. It lists
what the proxy left on a request it swaps on: the agent's, over HTTPS or to this machine and the run's services. A
placeholder the agent sends over plain HTTP elsewhere, or one in the simulated person's traffic, is never swapped and
isn't listed. A vendor answering 401 to a request whose record lists
`unswapped` is a placement to add (or an agent sending the key somewhere odd). A path can't be placed: an API
reading its key from the path (`/bot<token>/`) can't take a swapped key.

`validate` (and `run`) refuse a part without one:

```
use/create-note: credential acme-notes part key has no Placement: say where its value goes, e.g. Placement: map[string][]string{"key": {"header:Authorization"}} (or "basic:user", "query:api_key", "body:api_key"); placeholders are swapped only there
```

A token the proxy obtains for the agent (`ClientCredentials`, `AuthCode`, `DeviceCode`) is a substitute swapped back
in `Authorization` only; a refresh token's substitute also in a `refresh_token` body field, only on a request to the
endpoint that issued it. This is a change: substitutes used to be swapped anywhere. An API that takes its access token
as `?access_token=`, in a `token=` revoke or introspect body, or in another header can't get it swapped: no
placement reaches a substitute (`Placement` names the credential's own parts), and the request goes with the
substitute, listed in `unswapped` (part `token`), so the vendor answers 401. `Signing` and `MCPOAuth` credentials take no `Placement` (the first is never swapped; the
second goes in its server's `Header`). Neither does a credential the agent is never given, whose parts only
`s.Issue` sets (Mailtrap's SMTP passwords): it's redacted and shielded, never swapped. The harness's own key goes in
`Authorization`, `X-Api-Key` or `X-Goog-Api-Key`.

What the agent can and can't see, and the test behind each promise, is in [guarantees](../guarantees.md). How the
proxy swaps, substitutes tokens and redacts is in [the proxy](../internals/proxy.md).

## Flows and placeholders

The agent never holds a real secret unless the case says so. A credential's `Name` and its parts' names are its markers'
(`[redacted <name>/<part>]`): letters, digits, `.`, `_` and `-`, and the name never `format`, `slot` or `unrecognized`. A `sax.Credential` names the variables holding
real values on the machine running sax (`Secrets`), the variables the agent sees (`AgentEnv`), where the value
is valid (`Scope`) and its `Flow`: nil or `sax.StaticKey{}` (a key in a header or query),
`sax.ClientCredentials{TokenURL: ...}` (the proxy swaps the client's parts at the token URL and hands back a
substitute token), `sax.Signing{}` (the agent gets the real secret, for HMAC; records redact it), or `sax.MCPOAuth{}`
(a real MCP server's OAuth token, from `mcp-auth`: [below](#a-real-mcp-servers-oauth-token-mcp-auth)). `AuthCode`
and `DeviceCode` need a simulated person ([worlds](worlds.md#a-simulated-person-authorization-code-device-code-sign-up)).
A placeholder keeps the real value's type prefix and shape: the rest is random, with the same length, separators and
character classes, and differs from the real value in at least half of its letters and digits. The proxy swaps
placeholders only on `Scope`; anywhere else they're useless.

Without `PlaceholderLike`, the type prefix is at most three segments, each letters (and at most two digits after
them) ending in `_` or `-`: up to 8 characters of any letters (`sk_test_`, `rk_live_`, `fc-`, `re_`, `npg_`), or up
to 16 when every segment is lowercase and the first is at most 8 (`sb_secret_`, `sb_publishable_`, `sk-ant-api03-`).
It's never a hex run longer than 4 (a UUID or hex key keeps nothing), and never most of the value: at least 8
letters and digits, and half the value, must be left to randomize (16 past 8 characters), so a short password that
starts with a word (`password_12345678`) keeps nothing.

A key whose type prefix isn't lowercase segments ending in `_` or `-` (`EZTK` before the random part, or a
deployment-scoped key's `dev:<deployment>|`, which names the API's host) needs it declared:
`PlaceholderPrefix: map[string]string{"key": "EZTK"}` keeps it as written (`RequirePrefix` doesn't: it may be much of
a key). It's kept only when the real value starts with it (a placeholder never claims a type the key isn't), it's less
than half the value, and at least 8 letters and digits are left to randomize (16 past a prefix over 8 characters);
past it the placeholder is shaped like the `PlaceholderLike` example (when the example leaves that room too), else
the real value. When the real value doesn't fit, the verdict's notes say so (naming its variable, never the value),
and when it doesn't start with the prefix the record lists the part (`prefix_unfit`), so the judge doesn't void a
run for the placeholder's missing prefix. A declared prefix over 64 characters, empty, or with a control character
is refused. With no declared prefix, a real value whose start up to a `:` or `|` in its first half looks structured
(`dev:<deployment>|`) is noted in the verdict: sax doesn't keep such text on its own, since only the author knows
it isn't secret.

When an SDK checks a key's format, give `PlaceholderLike` an example (made up, never the real key) for the part:
`PlaceholderLike: map[string]string{"key": "sb_secret_MadeUpExample-NotAReal_SampleK1"}`. It's authoritative: the
placeholder has the example's length and shape, and keeps the example's whole type prefix, its leading segments of
lowercase letters (each at most 16, with at most two digits after them) ending in `_` or `-`, however many and however
long (`sb_secret_`, `sk_test_`, `re_`, `fc-`), after a leading HTTP auth scheme word and its space when the example starts
with one (`JWT `, `Api-Key `: a letter, then 1 to 19 letters, digits or `-`, not a hex run). The limits that still hold: a hex run longer than 4 ends the prefix,
and at least 8 letters and digits must be left to randomize, or the prefix keeps fewer segments. A mixed-case prefix
(`Bearer_`) follows the rule above. The placeholder never equals the real value, and where it shares the real
value's prefix and length it differs from it in at least half the rest's letters and digits.

## Secret references

A `Secrets` value is a reference, resolved on the host when the run starts and never put in the agent's
environment: a variable name (`"ACME_CLIENT_SECRET"`), a 1Password item (`"op://Vault/Acme sandbox/password"`,
read with the `op` CLI, one prompt per run), a Google Secret Manager secret (`"gcpsm://my-project/acme-secret"`,
optionally `/3` for a version; Application Default Credentials) or a file (`"file:///home/me/.secrets/acme"`: an
absolute path to a file of yours, mode 0600, not a symlink, outside every git working tree). `validate` checks a reference's syntax without
reading it, and the manifest shows it as written, so write the reference, never the value. `op://` and `gcpsm://`
are integrations: the suite's `main` links them with `import _ "github.com/standardax/sax/integrations/onepassword"`
and `import _ "github.com/standardax/sax/integrations/gcp"`; without the import, `validate` and the run refuse the
reference and name the line to add. `awssm://`, `azkv://`
and `vault://` are refused. `-harness-key-env` and `-judge-key-env` take references too. The sources themselves are
in [secret sources](../extend/secrets.md). Credential values shorter than 8 characters are refused: they can't be
redacted reliably.

## Secret formats

Everything a run keeps is redacted of the credentials' real values and of secrets of a known shape: the built-in
formats (prefixed keys, access key IDs, JWTs, PEM private keys, URIs' passwords, `PGPASSWORD=` values) and the shapes the suite registers
in `Product.SecretFormats`, each as `[redacted format/<name>]`; `Workspace.Secrets` finds them too. Register a
shape when the agent can create or read keys of it through your API, or meet them elsewhere:

```go
sax.Product{Name: "Acme", SecretFormats: []sax.SecretFormat{
	{Name: "secret-key", Pattern: `acme_sk_[a-f0-9]{32}`, Example: "acme_sk_0123456789abcdef0123456789abcdef"},
}}
```

A pattern holds only letters, digits and `_-+=~`, starts with a fixed prefix of 3 or more characters and matches 8
or more, so a match can never take whitespace, a quote, a shell metacharacter, a host or a path; `validate` refuses
another. `Product.NotSecrets`
spares values a built-in format would take for a secret (a public key of a known shape, a local database URI such as
`postgres://postgres:postgres@localhost`); it never spares a real value or a registered format. A check reading the
record sees a marker where a built-in format matched (a docs example token, a JWT that isn't a credential), unless
`NotSecrets` spares it.

A secret slot's value is redacted where it stands, as `[redacted slot/<name>]`, whatever its shape: a header, a JSON
or form field or a URL's query parameter whose name says it holds a secret (`Authorization`, `X-Api-Key`,
`client_secret`, `access_token`, `password`; the list is `internal/detect/formats.json`'s `slots`), and any place a
credential's `Placement` names, the whole value. Slots exist only in those structured places: free text (commands,
transcripts, text files) is redacted of real values and known shapes only. A check reading the record
sees the marker there; `Workspace.Secrets` doesn't count it.

`SecretFormat.In` scopes a format to slots (`"header:X-Session"`, `"field:session"`, `"query:key"`),
matched against the slot's whole value, where its pattern may use any printable ASCII but quotes, `\`, `[`, `]` and
whitespace; each name becomes a slot. `SecretFormat.Host` scopes it to one host's traffic: its headers, URLs, bodies, fields and query values (and free text, which has no host),
and with `In: []string{"path"}` to that host's URL path segments (a webhook URL's secret segment). `NotSecret.In`
(with an optional `Host`) names slots whose values aren't secrets (a trace token); `validate` refuses one naming
`Authorization` or a credential's placement.

```go
sax.Product{Name: "Acme",
	SecretFormats: []sax.SecretFormat{{Name: "session", Pattern: `[A-Za-z0-9_-]{48}`, In: []string{"header:X-Session"}}},
	NotSecrets:    []sax.NotSecret{{In: []string{"header:X-Trace-Token"}}},
}
```

## Templates

For a value the agent gets whole, `AgentTemplate` builds a variable in which only the parts are placeholders:
`"DATABASE_URL": "postgresql://app:{{.password}}@db.example.com/app"` (only `{{.part}}` is allowed). It reaches the
proxy as nothing new: the agent's value holds the part's placeholder inside real text, and the proxy swaps it where
the part is placed: inside a declared header's value (Neon's serverless driver sends the whole URL in
`Neon-Connection-String`: `header:Neon-Connection-String`), or a Basic password (userinfo sent as Basic auth:
`basic:password`). A query key or body field swaps only a value that is exactly the placeholder, so a whole URL there
goes unswapped (`partial`). A template's variables are the runner's (World.Env can't set them)
and `{{env "name"}}` in a wording names them. `validate` reports a template holding anything but `{{.part}}` (or no
part), and a variable another credential or part already gives the agent.

## Clients on the host

`s.Client(cred)` in Reset and Cleanup (and `g.Client(cred)` in Grade) is an HTTP client on the host that swaps, on
the credential's `Scope`, its placeholders and substitutes only where its parts' `Placement` says (as the proxy does:
data your grader took from the agent may carry them), and the markers `{{.part}}` (`"Bearer {{.api_key}}"`) in any
header and in the URL's userinfo, your code's explicit choice, but not in the path, query or body (write the key in
a header, or put the placeholder, `r.Placeholder`, in a placed field). A credential whose parts only `s.Issue` sets
swaps only its markers. Its requests aren't the agent's and aren't recorded; its errors never carry a real value. A request over plain HTTP
(other than to loopback), or a body over 32 MiB or with a `Content-Encoding` the proxy doesn't decode, is sent
unswapped. A request body compressed with `gzip`, `deflate`, `br` or `zstd` is swapped in its decoding, by the proxy
and the host clients alike: unchanged it goes as it came, and with a value swapped in it goes decoded, without its
`Content-Encoding` (or a `Content-MD5`), with its new length. A `br` body is read, and swapped, only on a host where no guard, charge or remote MCP server reads bodies.
Servers accept uncompressed bodies; an endpoint that
demands a compressed one isn't supported where a credential swaps into the body, and a guard's header condition on
`Content-Encoding` or `Content-MD5` there is refused, as one on `Content-Type` is.

## Handing a credential over later

`s.Handover(cred)` gives the agent credentials declared in the world from the next turn on, for cases where the
agent should ask first: each turn's harness command (and a reference script) runs with their agent variables in its
environment, as `docker exec -e` names, nothing written into the container; placeholders as with `Give` (a Signing
credential's real value), redacted as usual. record.json's `handovers` lists `{"credentials", "from_turn"}` and the notes say
"handover: X given to the agent from turn N". An undeclared credential, or a Handover before Start, makes the run
incomplete. The manifest says "handed over from turn N".

## Live credentials

Mark a credential that spends real money or touches real data `Live: true`. `-allow-live` is the person's own permission to use it: a coding agent never adds it on its own initiative. `run` and `fix` refuse its cases unless
given `-allow-live` (passed on to a selection's and repeats' runs), and `validate -live` runs such a case only with
`-allow-live` too;
without it the case is `refused` ("its credentials X are Live (real money or real data); validate -live runs such a
case only with -allow-live"), nothing of it runs, and validate fails. The manifest marks the credential LIVE. Through `sax-check suite`, `-allow-live` also needs the code of the [live-key notice](../check/config.md#the-key) sax-check prints; a Go suite's own command doesn't check one.

To keep a live key out of a case written for test mode, give the part a prefix its real value must start with:
`RequirePrefix: map[string]string{"key": "sk_test_"}`. The run checks it where it reads the value, from any source (a
variable, `op://`, `gcpsm://`, `file://`), before anything starts, and refuses otherwise (exit 2), naming the
credential and part but never the value or the prefix. A prefix for a part without a secret, or an empty one, is a
`validate` finding.

## MCP servers' credentials

A credential only a local MCP server names goes to the server alone: the agent's shell never has it, and the proxy
swaps it only on that server's own requests, where its parts are placed. A remote server's `Header` carrying
`{{.part}}` needs that header in the part's `Placement` (`validate` names one that doesn't). See
[worlds](worlds.md#mcp-servers).

## A real MCP server's OAuth token (mcp-auth)

**To give the agent a real remote MCP server that signs in with OAuth (a vendor's hosted MCP server):** authorize once on
your machine with `mcp-auth`, then declare an `MCPOAuth` credential that names where it stored the token.

```sh
go run ./cmd/<suite> mcp-auth -out op://Private/Trackwell\ MCP/token https://mcp.trackwell.example/mcp
```

It opens your browser on the server's sign-in page; you sign in and approve, and it stores the token. Then:

```go
var trackwell = sax.Credential{Name: "trackwell", Flow: sax.MCPOAuth{},
	Secrets: map[string]string{"token": "op://Private/Trackwell MCP/token"}}

// in World:
MCP: []sax.MCPServer{{Name: "trackwell", URL: "https://mcp.trackwell.example/mcp", Credential: &trackwell,
	Header: map[string]string{"Authorization": "Bearer {{.token}}"}}},
```

`-out` is where the token goes, and the only places it may go: an `op://` item field, a `gcpsm://` secret (a new
version is added; not one pinned to a version; old versions stay until you destroy them), or a file outside every
git working tree (an absolute path, or `file:///path`; Unix only), written 0600, in an existing folder only you can
write (not `/tmp`). A variable can't be written, so it's refused before the browser opens, as are a missing or
shared folder and a repository's; an `op://` field and a `gcpsm://` secret must already exist, and are checked
online (op signed in, the secret reachable) before the browser opens too. What's stored is one secret, a JSON bundle: the server's URL, the token endpoint,
the client, the access and refresh tokens and their expiry. Never commit it, never paste it; the manifest shows only
the reference.

The flow, on your machine only (every flag is in [flags](../run/flags.md#mcp-auth)):

- It finds the server's authorization server from its protected resource metadata (RFC 9728), which must name its
  resource (the server's URL or one above it), and that server's metadata (RFC 8414), whose issuer must be exactly
  the one named. Every URL must be HTTPS and reach a public address, connected to directly: `HTTPS_PROXY` and the
  like are ignored, since the address dialed is what's checked; a 401's pointer to the metadata is followed
  only on the server's own origin. A server that doesn't offer PKCE with S256 is refused.
- The client: without `-client-id`, it registers one (dynamic client registration). With `-client-id <https URL>`,
  that's a client ID metadata document you host (its `redirect_uris` list `http://127.0.0.1/callback`), for a server
  that takes them. Any other `-client-id` is a client you registered with the server; a confidential one's secret is
  `-client-secret-env <reference>`, never the value.
- It listens on `127.0.0.1` at a port the system picks, at most two minutes (`-timeout`), for the callback: the
  first GET whose `state` (128 random bits, compared in constant time) matches and that repeats no parameter. Any
  other request is answered 400 and doesn't count, so nothing else can end the flow; after the callback, nothing
  listens. Its `iss` must be the authorization server's when the callback carries one or the server advertises it
  (RFC 9207); otherwise it's refused and nothing is exchanged. The code is exchanged with its PKCE verifier.
- It prints nothing secret: the authorization URL (no secret in it) and, once stored, the reference and the
  declaration to paste. `-no-browser` prints the URL without opening the browser. It refuses to run inside a run
  (`SAX_RUN_ID` set).

In a run, the agent's MCP client gets a placeholder in the header. The proxy swaps the real access token in only in
that header (the `Header` keys whose value holds `{{.token}}`; `Authorization` when no server names the credential),
never in a body, the URL or any other header, and only on requests to exactly the server's URL: its host, with any
port it names, its path as written (escaped, no doubled or trailing slash, nothing below it) and its query when it
has one, over HTTPS. A placeholder sent anywhere else stays a placeholder. An SSE server (its URL ends in `/sse`)
can't take an `MCPOAuth` credential: its messages go to another URL.

The proxy refreshes the token at the endpoint stored when you authorized (never one a response names), one refresh
at a time: before a request to the server when it expires within a minute, or after the server answered a request
that carried it with a 401 (not one saying `insufficient_scope`; at most three such refreshes a run). A refresh that
fails isn't tried again in the run: the server may have rotated the refresh token it spent. The new tokens are
redacted from everything the run keeps and replaced by the placeholder in anything the server echoes back, like any
real value. Runs that share a stored token never overlap (its reference is an `Exclusive` name of each), and each
reads it afresh.

Many servers rotate the refresh token on every refresh and revoke the old one. When the run stops, the agent is
killed and the proxy shut down gracefully (a refresh in flight finishes), then a refresh token the proxy got is
written back where the token came from (the run's notes say so), even if a later refresh failed. If it can't be (a
variable, a pinned Secret Manager version, a failed write), or a refresh got no answer (a timeout or a server
error), the run fails after it's saved, with an error that names the credential and says to run `mcp-auth` again. A
server that refuses a refresh (the token was revoked) is a note saying the same.

A run never authorizes: a token that expired with no refresh token stops the run before it starts, as does an MCP
server whose `URL` isn't the token's. `s.Client` and `s.Issue` refuse an `MCPOAuth` credential: only the proxy holds
the token. Leave `Scope` empty (it's the server's URL); `validate` reports a credential with another part, a `Scope`,
no remote server naming it, or an SSE server.
