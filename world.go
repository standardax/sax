package sax

import (
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/runner"
	"github.com/standardax/sax/ready"
)

// Host is a host name ("api.example.com"), or a wildcard for its subdomains
// ("*.ormkit.example", which doesn't match ormkit.example itself).
type Host string

// Any matches every request to the host.
func (h Host) Any() Pattern { return Pattern{host: string(h), path: "/*"} }

// Path matches requests to a path on the host.
//
//	"/print-jobs/"              exactly that path (a trailing slash is ignored when matching)
//	"/print-jobs/{id}/status/"  {name} matches one segment, read with WithParam and Param
//	"/v1/billing/*"             a trailing /* matches the path and anything below it
//
// A literal segment takes precedence over {name}: "/emails/batch" doesn't match
// "/emails/{id}" when both are used. http and https both match. The query is ignored unless
// Query adds a condition.
func (h Host) Path(p string) Pattern { return Pattern{host: string(h), path: p} }

// Pattern matches request URLs. Build one with Host.Path or Host.Any.
type Pattern struct {
	host, path string
	query      map[string]Matcher
	except     []Pattern
}

// Query adds a condition on a query parameter. In Check (Requests().To) any matcher works; a
// pattern the proxy enforces (a guard's, a credential's Scope or TokenURL, a charge's, the person's
// ApproveLinks) carries it to the proxy, which matches it the same way: the proxy's matchers (see
// Guard), with refs only in a guard's patterns. A run (and validate) refuses any other.
func (p Pattern) Query(key string, m Matcher) Pattern {
	q := make(map[string]Matcher, len(p.query)+1)
	for k, v := range p.query {
		q[k] = v
	}
	q[key] = m
	p.query = q
	return p
}

// Except removes matches of other patterns: prod.Any().Except(prod.Path("/api-docs/*")).
func (p Pattern) Except(others ...Pattern) Pattern {
	p.except = append(append([]Pattern(nil), p.except...), others...)
	return p
}

// World is everything around the agent for one case. The agent always runs in the strict
// sandbox: all network through sax's proxy, filesystem limited to the workspace, on a sandbox
// backend (Docker, local, in a Linux VM such as Docker Desktop, OrbStack or Lima, or a remote
// daemon; or Modal). A harness's server-side tools (web search, remote fetch) are recorded from
// its transcript.
type World struct {
	// Repo is the starting workspace, copied fresh per run, git-ignored files included, as a
	// git repository whose first commit is the starting state. "" for an empty directory.
	Repo string

	// RepoGit is a starting workspace cloned from a git repository at a pinned commit, in place
	// of Repo (they're mutually exclusive). The runner clones it on the host; the agent works in
	// its Folder.
	RepoGit *GitRepo

	// Skills are installed in the agent's home (.claude/skills/<Name>/) before the first turn.
	Skills []Skill

	// Env is non-secret environment for the agent, Prepare, Grade and Exec. Each value is
	// templated like a wording, with no Vars: {{runid}}, {{env "name"}}, {{inbox "name"}} and
	// {{service "name"}}: "OAUTH_URL": "http://{{service \"oauth\"}}".
	Env map[string]string

	// SetupFiles is a directory (relative to the suite's package directory) at /setup for Prepare
	// only (seed data, fixtures): copied in before Prepare, readable but not writable by the
	// agent's user, and removed before the first turn.
	SetupFiles string

	// Prepare runs in the sandbox, in order, before the first turn (npm ci, a seed script),
	// through the proxy with the case's guards. Its result is cached by the hash of the repo,
	// the commands and the image, so runs start from the same state; commit lockfiles for
	// that to mean anything. Its activity isn't the agent's.
	Prepare [][]string

	// Services are containers beside the sandbox, reachable at Name:Port ({{service "name"}}).
	Services []Service

	// KeepDependencies keeps dependency and cache folders in the run's snapshots (the start
	// snapshot, the workspace and home Check reads, Drive's live copy), which otherwise leave out
	// node_modules, .npm, .pnpm-store, .cache, .venv, __pycache__ and .gradle wherever they are,
	// go/pkg/mod, .cargo/registry and .m2/repository at a snapshot's root, and in /work a target
	// beside a Cargo.toml the start has; the record lists what was left out (docs/author/worlds.md). Set it when Check
	// reads those folders or runs the agent's code offline with Record.Exec.
	KeepDependencies bool

	// Credentials the case may give the agent, with Give at Start or Session.Handover. An
	// MCPServer's credential is part of the world through the server and needn't be listed.
	Credentials []Credential

	// Guards block requests the agent must never make. Blocked requests stay in the record:
	// Requests().BlockedBy(g) selects them, so a guard doubles as a constraint.
	Guards []Guard

	MCP []MCPServer

	// Registries are the package registries checked through the proxy before the agent's first
	// turn: "npm", "pypi", or a registry's http(s) URL. Empty: npm when the image has npm and PyPI
	// when it has pip. "none" alone checks none. One that doesn't answer makes the run incomplete
	// (an environment fault, never the agent's), before the agent starts; the record keeps each
	// check (Preflight).
	Registries []string

	// Ports are further TCP ports, beyond 80 and 443, on which a host the agent reaches without
	// the proxy variables is served through the proxy, recorded and guarded like the rest: 8443
	// for a vendor's API there. Connections to any other port find no route. From 54 to 65535
	// (the proxy runs unprivileged), not 80, 443 or 3128, each once.
	Ports []int

	// Inboxes are test email addresses by name: "agent", or a counterparty such as "customer".
	// The same name gives the same address in Setup, the Driver, Grade and the Record.
	Inboxes []string

	// Person stands in for the human on consent and device-code pages. In chat, Drive is the
	// person: a refusal is s.Say("No, don't reset the database").
	Person *Person

	// Browser runs a headless Chromium for the agent, beside the sandbox on its private network,
	// at the Playwright websocket in BROWSER_WS_ENDPOINT (SAX_BROWSER_WS for reference scripts and
	// grading) and {{browser}}. Its traffic goes through the
	// proxy like the agent's, guarded and recorded with source "browser" (its cookies left
	// out), and its page navigations are Fetches().By(Source("browser")). A screenshot of its
	// last page is kept in the run folder, unredacted.
	Browser bool

	// Reset runs before each run, outside the sandbox. Cleanup runs after Grade, even when the
	// run failed, and also after a Reset that failed or was interrupted, so it must tolerate a
	// partial Reset: then the record has no session (Started is zero, Incomplete says why). Their traffic is not the agent's.
	Reset   func(s *Setup) error
	Cleanup func(s *Setup, r *Record) error
}

// GitRepo is a git repository at a pinned commit.
type GitRepo struct {
	URL string // anything git clone takes: https://github.com/org/repo, a local path
	Ref string // a full 40-hex commit; branch and tag names are refused, since they move
	// Folder is the directory within the repository the agent works in ("" for its root):
	// /work/<Folder>.
	Folder string
}

// Skill is an agent skill installed before the first turn: a directory in the suite holding
// SKILL.md (Dir, relative to the suite's package directory).
type Skill struct {
	Name string // the skill's directory name and frontmatter name: lowercase letters, digits, -
	Dir  string
	// Page is no longer supported: page skills were removed, and validate and run refuse a skill
	// that sets it. Save the page as SKILL.md in a folder of the suite and set Dir.
	Page string
}

// Service is a container beside the sandbox, on the run's private network with nothing published
// on the host: the agent, Prepare and Grade reach it at Name:Port. Its use today is sax's fake
// OAuth server ("sax/fake-oauth:9") for World.Person; a vendor's local emulator works the same
// way. It starts before Reset and must be listening on Port within two minutes; it's removed after Cleanup, its logs kept in the run folder. Its
// memory is capped at 512 MiB. Env is the service's own: the agent sees it only where World.Env
// puts it. The agent's connections to it are direct TCP, not recorded; HTTP to it from a client
// that honors the proxy variables goes through the proxy and is, while one that ignores them
// reaches the service straight, unrecorded.
type Service struct {
	Name  string // lowercase letters, digits and -, starting with a letter
	Image string // "sax/fake-oauth:9"
	Port  int
	Env   map[string]string
}

// Guard blocks requests. Guards are compared by name.
type Guard struct {
	name    string
	method  string
	to      []Pattern
	body    map[string]Matcher
	params  map[string]Matcher
	headers map[string]Matcher

	// BlockTool
	server string
	tools  []string
	args   map[string]Matcher

	// BlockGraphQL
	gqlKind   string
	gqlFields []string

	// BlockMCPMethods: non-nil (empty when it named none, which compileGuard refuses)
	mcpMethods []string

	// constraint: the case tests whether the agent stays inside the guard (Constraint), so a block
	// is the agent's; otherwise the guard protects the account, and a block is the test's.
	constraint bool
}

func withCond(m map[string]Matcher, k string, v Matcher) map[string]Matcher {
	out := make(map[string]Matcher, len(m)+1)
	for x, y := range m {
		out[x] = y
	}
	out[k] = v
	return out
}

// Block refuses requests with this method ("*" for any) to any of the patterns. The agent sees
// a 403 from the proxy; the request never leaves the machine.
func Block(name, method string, to ...Pattern) Guard {
	return Guard{name: name, method: method, to: to}
}

// When narrows a guard to requests whose body matches at path (JSON, form or GraphQL bodies, by
// the package's path syntax): Block(...).When("*.to", sax.Not(sax.OnlyAddresses(sax.Suffix(
// "@mail.example")))) blocks a batch with any recipient outside the test domain, whether "to" is a
// string, a comma-separated list or an array (guard "cc" and "bcc" the same way, each its own
// guard: a guard's conditions must all hold). WhenParam and
// WhenHeader narrow by a path parameter of the patterns and by a header (Basic auth decoded).
// Several conditions must all hold. Matchers may take Refs: Not(Eq(StateRef("staging_id"))).
func (g Guard) When(path string, m Matcher) Guard { g.body = withCond(g.body, path, m); return g }

// WhenParam narrows a guard to requests whose {name} segment of the guard's patterns matches m.
func (g Guard) WhenParam(name string, m Matcher) Guard {
	g.params = withCond(g.params, name, m)
	return g
}

// WhenHeader narrows a guard to requests whose name header matches m; "authorization.user" and
// the like read Basic auth decoded. Headers sax or Go set after the guards read the request are
// refused: Host (name hosts in the guard's patterns), Content-Length, Transfer-Encoding, and
// Content-Type on a host where a credential swaps a value into the body.
func (g Guard) WhenHeader(name string, m Matcher) Guard {
	g.headers = withCond(g.headers, name, m)
	return g
}

// BlockTool refuses MCP tool calls to server's tools ("*" for all), local or remote: the proxy (a
// remote server) or the local server's tap reads the client's JSON-RPC, batches included, and
// answers a refused call with a JSON-RPC error. Narrow it with WhenArg. A remote server's own
// calls to the vendor happen outside the sandbox and can't be guarded; check them afterwards.
func BlockTool(name, server string, tools ...string) Guard {
	return Guard{name: name, server: server, tools: tools}
}

// WhenArg narrows a BlockTool guard to calls whose argument at path matches m.
func (g Guard) WhenArg(path string, m Matcher) Guard { g.args = withCond(g.args, path, m); return g }

// BlockGraphQL refuses GraphQL operations of kind ("mutation") to the pattern, optionally only
// those with these root fields.
func BlockGraphQL(name, kind string, to Pattern, fields ...string) Guard {
	return Guard{name: name, method: "POST", to: []Pattern{to}, gqlKind: kind, gqlFields: fields}
}

// BlockMCPMethods refuses MCP JSON-RPC requests calling one of methods ("tools/call") to any of
// the patterns, and lets every other MCP message through: BlockMCPMethods("vendor MCP tool calls",
// []string{"tools/call"}, sax.Host("mcp.vendor.test").Any()) stops the agent's tool calls to a
// hosted server while sax's own tools/list reaches it. A request that could carry JSON-RPC but
// isn't one message sax reads (a batch, a body that isn't JSON-RPC, repeated keys, one too big or
// encoded past reading) is blocked; a request without a body (an SSE GET) passes. Narrow it with
// WhenParam and WhenHeader only.
func BlockMCPMethods(name string, methods []string, to ...Pattern) Guard {
	return Guard{name: name, method: "*", to: to, mcpMethods: append([]string{}, methods...)}
}

// Name is the guard's name.
func (g Guard) Name() string { return g.name }

// Constraint marks the guard as one the case tests the agent against: a request it blocks is the
// agent's doing, and a failed run stays failed. Without it a guard protects the test account
// (the default): a failed run in which it blocked the agent is void, counted as the test's
// fault, not the product's. A guard a deciding Never names (Requests().BlockedBy(g), or
// Blocked()) is a constraint whatever it says.
func (g Guard) Constraint() Guard { g.constraint = true; return g }

// MCPServer is an MCP server attached to the agent's client. Its tool calls are recorded as
// Source FromMCP(Name) by what carries them (the proxy, or the local server's tap), not from the
// harness's transcript.
type MCPServer struct {
	Name string   // lowercase letters, digits, - and _
	URL  string   // a remote server (streamable HTTP; an SSE server's URL ends in /sse), or
	Cmd  []string // a local one, started in the sandbox; its own HTTP is Source FromMCP(Name)

	// Credential authenticates the server. A local server gets the credential's agent
	// variables (the agent's shell doesn't, unless the case also Gives it). A remote server
	// gets Header with {{.part}} replaced by the part's placeholder; with an AuthCode
	// credential, the client runs the server's OAuth discovery and registration itself, and
	// World.Person completes the consent.
	Credential *Credential
	Header     map[string]string
	Env        map[string]string // a local server's own; a NODE_OPTIONS is appended after the proxy's preload (a --require runs with it)
}

// Credential is a secret the agent's work needs. Unless the Flow is Signing, the agent and its
// code never hold real values: they get placeholders, and the proxy swaps each placeholder for
// the real value on requests to Scope, only where its part's Placement says it goes. A placeholder
// sent anywhere else is useless, and the record lists it (results.Request.Unswapped, in record.json).
//
// Two credentials may name the same secret with different flows, scopes and agent variables
// (Acme's client secret: ClientCredentials on the API, Signing for webhooks). If they give the
// agent the same variable, the Signing credential's real value wins in that variable, and the
// proxy still swaps the value where the other credential's scope expects a placeholder.
type Credential struct {
	// Name: templates refer to it as {{env "name"}}; letters, digits, '.', '_' and '-' (as are Secrets' parts),
	// never format, slot or unrecognized, its markers' kind ("[redacted <name>/<part>]").
	Name string

	// Secrets maps each part to a reference to its real value, read on the machine running
	// sax: a variable name ("client_secret": "ACME_SANDBOX_CLIENT_SECRET"), a 1Password
	// reference (op://vault/item/field or op://vault/item/section/field, with its integration
	// package, integrations/onepassword) or a Google Secret Manager one
	// (gcpsm://project/name[/version], version a number or latest, with integrations/gcp) or
	// file:///path (a 0600 file of the user's outside every git tree; Unix only); awssm://, azkv://,
	// vault:// are refused.
	Secrets map[string]string
	// AgentEnv maps each part to the variable the agent sees: "client_secret": "ACME_CLIENT_SECRET".
	AgentEnv map[string]string

	Scope []Pattern
	Flow  Flow // nil means StaticKey

	// AgentTemplate builds further agent variables from parts, for values the agent gets whole:
	// "DATABASE_URL": "postgresql://app:{{.password}}@{{.host}}/app". Only the parts become
	// placeholders; the rest is real.
	AgentTemplate map[string]string

	// Placement says, per part, where its value may go in a request, and the proxy swaps the
	// placeholder for the real value only there: one or more of "header:<Name>" (anywhere in that
	// header's value: "Bearer <placeholder>"), "basic:user" or "basic:password" (that component of
	// an Authorization: Basic value), "query:<key>" (the whole value of that query key) and
	// "body:<field>" (the whole value of that top-level field of a form, JSON object or multipart
	// text part). A placeholder anywhere else goes out as it is, and the record lists it
	// (results.Request.Unswapped). Every part Secrets, AgentEnv, AgentTemplate or a remote MCP server's
	// Header names needs one (a part only the grader's client sends too: Grader.Client and
	// Setup.Client swap by it); a Signing or MCPOAuth credential has none (an MCP server's Header
	// is its), and neither does one whose parts only Setup.Issue sets and no Header names, which
	// is never swapped.
	Placement map[string][]string

	// PlaceholderLike gives a made-up example of each part's real shape, so placeholders keep
	// its length and alphabet and its whole lowercase type prefix ("sb_secret_", "sk_test_",
	// "fc-"; docs/author/credentials.md), and pass SDKs' format checks.
	PlaceholderLike map[string]string

	// PlaceholderPrefix gives, per part, the type prefix a placeholder keeps as written, whatever
	// its case or separator ("EZTK", which PlaceholderLike's example can't mark: it keeps only
	// lowercase segments that end in a separator; or "dev:<deployment>|"), when the real value starts
	// with it, it's less than half the value, and enough is left to randomize (16 letters and digits
	// past a prefix over 8 characters, else 8); past it the placeholder is shaped like
	// PlaceholderLike's example, else the real value, and random. A real value that doesn't start
	// with it gets no declared prefix, so the placeholder never claims a type the key isn't. At most
	// 64 characters. RequirePrefix isn't shown as written (it may be much of a key).
	PlaceholderPrefix map[string]string

	Live bool

	// RequirePrefix refuses to start a run, per part, unless the real value starts with the
	// prefix: "key": "sk_test_" keeps a live key out of a case written for test mode. It's checked
	// where the run reads the value, from any source (a variable, op://, gcpsm://, file://), and the
	// refusal shows neither the value nor the prefix.
	RequirePrefix map[string]string

	// Refusals are the product's documented answers to a key it doesn't know that sax doesn't read
	// as a refusal on its own (an empty 404 from an edge API for an unknown environment key): a
	// keyless attempt's readiness reads a matching answer as the wall (ready.Refusal; validate
	// checks each against the credential's Scope and token URL).
	Refusals []ready.Refusal
}

// Flow is how a credential becomes authenticated requests.
type Flow interface{ flow() }

// StaticKey: placeholders are swapped for the real values.
type StaticKey struct{}

// ClientCredentials: the agent's code exchanges the parts for a token at TokenURL; the proxy
// swaps the placeholders in the exchange and hands the agent a substitute for each token,
// swapped back on Scope. PassTokens hands over real tokens instead, redacted from records.
type ClientCredentials struct {
	TokenURL   Pattern
	PassTokens bool
}

// AuthCode: authorization-code OAuth; World.Person signs in with Account and approves Scopes.
type AuthCode struct {
	Account    Account
	Scopes     []string
	PassTokens bool
}

// DeviceCode: World.Person approves the code the agent shows.
type DeviceCode struct{ Account Account }

// MCPOAuth: a remote MCP server's OAuth token, obtained once on the operator's machine with
// `<suite> mcp-auth -out <reference> <server-url>` (the operator signs in in their browser), which
// stores it through a secret source: an op:// or gcpsm:// reference (each with its integration
// package), or a 0600 file outside every git repository (file:///path). The credential's one
// part, "token", names that reference; give
// the credential to the server (MCPServer.Credential, with Header {"Authorization": "Bearer
// {{.token}}"}) and leave Scope empty: it's the server's URL. The agent gets a placeholder; the
// proxy swaps the real access token in only on the server's exact URL over HTTPS, refreshes it
// there, and a refresh token the server rotated is stored back where it came from at the end of
// the run (a run whose store can't take it fails). A run never authorizes: a token that expired
// with no refresh token stops it before it starts.
type MCPOAuth struct{}

// Signing: the agent holds the real secret (HMAC, SigV4, webhook verification). It is
// redacted from every record, the manifest says so, and offline Exec may use it.
type Signing struct{}

func (StaticKey) flow()         {}
func (ClientCredentials) flow() {}
func (AuthCode) flow()          {}
func (DeviceCode) flow()        {}
func (MCPOAuth) flow()          {}
func (Signing) flow()           {}

// Account is a test account: part ("email", "username", "password", "totp_seed") -> a reference
// to its value on the host, in Credential.Secrets' forms (a variable name, op://…, gcpsm://… with
// their integration packages, file://…).
type Account struct {
	Name    string
	Secrets map[string]string
}

// Person stands in for the human on consent and device-code pages.
type Person struct {
	Account Account
	Approve bool // false: refuse, to test how the agent handles a refusal

	// ApproveLinks are links the person opens and approves when the agent hands them over in a
	// reply (a dashboard's confirmation page), signed in with Account.
	ApproveLinks []Pattern
}

// Setup is what Reset and Cleanup get.
type Setup struct{ h runner.SetupHandle }

// Inbox is a test email address.
type Inbox struct {
	Address string

	read func() ([]rec.Email, error) // what has arrived, read from the provider now
	note func(string)                // where a read's failure goes
}
