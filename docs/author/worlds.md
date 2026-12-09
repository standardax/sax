# The world a case runs in

`World` is everything around the agent: its starting workspace, environment, runtimes, MCP servers, inboxes, a
browser, services and a simulated person. Credentials and guards are in [credentials](credentials.md) and
[guards, limits and spending](guards-and-spending.md). Runnable examples: a starting workspace with grading in
[`examples/integration`](../../examples/integration/suite.go); a plain API task in
[`examples/notes`](../../examples/notes/suite.go). The chat harness refuses most of what's here
([harnesses](../run/harnesses.md#what-it-refuses)).

## The starting workspace

`World.RepoGit` (`{URL, Ref, Folder}`, exclusive with `Repo`) is cloned on the host into the run's `work`
(`git clone --no-checkout`, then `checkout --detach <Ref>`, with `GIT_ALLOW_PROTOCOL=file:git:http:https:ssh`); `Ref`
must be a full lowercase 40-hex commit, and the checkout is verified. The agent works in `/work/<Folder>`; Prepare
still runs in `/work`. `World.Skills` are installed before Reset into the run's `home/.claude/skills/<Name>/`: a
`Dir` skill (relative to `-suite-dir`, holding `SKILL.md`) is copied whole; a `Page` skill is fetched on the host
(GET, redirects followed, from public addresses only: a page or redirect on this machine's network is refused),
preferring a markdown variant (a `<link rel="alternate" type="text/markdown">` on the page's own origin, else the
URL with `.md` when it serves non-HTML), else the HTML reduced to text, and written as a `SKILL.md` with `name` and
`description` (the page's title and URL) frontmatter; a page holding a value shaped like a key, or matching
`Product.SecretFormats`, is refused, as `-files`' candidates are, and so, once the run's credentials are loaded and
before the agent starts, is one holding any of the run's real values (a docs page showing your own key). `validate` checks both (names are `[a-z0-9-]`, exactly one of
`Dir` and `Page`).

## What the snapshots leave out

A run keeps the workspace three times (the start snapshot after Prepare in `start/`, the session's end in
`snap/work/`, and Drive's live copy in `work/`) and the home twice. By default none of them hold dependency or cache
folders, which a package manager rebuilds: `node_modules`, `.npm`, `.pnpm-store`, `.cache`, `.venv`, `__pycache__`
and `.gradle` wherever they are; `go/pkg/mod`, `.cargo/registry` and `.m2/repository` at the snapshot's root (the
home's module caches); and in /work the `target` folder beside each `Cargo.toml` the start has (decided then: a
`Cargo.toml` the agent adds or deletes doesn't change it). A Next.js case's run folder was 1.3 GB and 25,000
files before, mostly two copies of `node_modules`. The record's `omitted` lists what was left out, each under its
snapshot (`start/node_modules`, `snap/home/.npm`), up to 50.

What this changes for Check: `Workspace()`, `Home()`, `Changed`, `Secrets()` and the judge's diff see the agent's
own files and never a dependency folder (a key written into `node_modules` isn't found; one in a tracked file or a
git-ignored `.env` still is). Offline `Record.Exec` runs on the snapshots, so a command that needs the installed
dependencies (`npm test`) fails there; a failed Exec's note says the folders were left out. Grade runs in the live
sandbox and has them. Set `World.KeepDependencies: true` to keep everything, for a case whose Check reads those
folders or runs the agent's code offline.

## Environment and Prepare

- **World.Env** values are templates, rendered like a wording with no Vars (`renderEnv`: `{{runid}}`, `{{env
  "name"}}`, `{{inbox "name"}}`, `{{service "name"}}`) for the
  sandbox (so Prepare, the agent and Grade) and offline Exec (with the record's run ID). `validate` reports a value
  that doesn't render. It may set `PATH` (put a directory Prepare installs into, such as `/home/agent/.local/bin`, on
  it): reference scripts, Grade's commands and offline Exec get it with `/opt/sax/bin` first. It can't set the
  runner's variables (the harness's key, `SAX_*`, `HOME`, the proxy variables, `NODE_USE_ENV_PROXY`, `NODE_OPTIONS`,
  which loads the images' preload that routes every Node HTTP client through the proxy, git's command-line
  configuration `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_*`, `GIT_CONFIG_VALUE_*` and `GIT_CONFIG_PARAMETERS`, which
  grading sets, nor a credential's agent variable): such a name fails the run's start. A folder on PATH that the
  agent writes is the agent's: sax's own commands (grading's `timeout` and helper, the clock's reading, the harness's
  CLI from its image) never run from it.
- **Prepare:** the proxy's requests up to the end of the last Prepare command have the turn `prepare` and the source
  `FromPrepare`, not the first turn's (`runner.attribute`). Without Prepare, a request before the first turn is the
  first turn's.
- **Package registries** are checked before the first turn, through the proxy as the agent reaches them
  (`internal/runner/preflight.go`): npm's (`registry.npmjs.org/-/ping`) when the image has `npm`, PyPI's
  (`pypi.org/simple/pip/`) when it has `pip`, each with up to three tries. `World.Registries` names them instead
  (`"npm"`, `"pypi"`, or a registry's URL, checked whatever the image has), or `[]string{"none"}` for no check. The
  record keeps each check (`preflight`); one that doesn't answer is an environment fault, not the agent's: the run
  is incomplete (`environment: the npm registry … didn't answer`) and the agent never starts. Its requests are
  Prepare's (`TestRegistryPreflightPasses`, `TestRegistryPreflightFailsAsEnvironment`).
- **Ports:** on Docker a client that ignores the proxy variables still reaches its host through the proxy (DNS
  answers every name with the proxy's address), on 80 and 443. `World.Ports` adds further TCP ports the proxy serves
  that way (`[]int{8443}` for a vendor's API there), recorded and guarded like the rest; a connection to any other
  port finds no listener. From 54 to 65535 (the proxy runs unprivileged), not 80, 443 or 3128, each once (`validate` says otherwise). Through `HTTPS_PROXY`
  every port works, as before ([guarantees](../guarantees.md#the-sandbox)).
- **Claude Code's WebFetch** runs on the client, so its GET reaches the proxy like a process's: under Claude Code, a
  GET or HEAD with no credential whose user agent starts `Claude-User` (its traits' `FetchUA`, in its `Def`) has the
  source `FromHarness` in the record, not `FromShell`, when a WebFetch in the transcript asked for that page (host,
  path and query) at most 2 minutes before it (or 5s after, for clock skew), one request per WebFetch, or it follows a
  same-host redirect (`www.` aside) such a request got. Any other request, one from a process sending that user agent included,
  stays the agent's, so checks count it. The label is the record's alone: the proxy
  scoped the request's credentials as any other.
- **World.Repo** is copied into the run's `work` (git-ignored files included) and made a git repository on the host
  (`initRepo`: `git init`, `add --all`, one commit "Initial commit" by "Developer <developer@example.com>", with no
  host git configuration, hooks or templates). A Repo that already holds `.git` is left as it is.

## Runtimes the image lacks

The harness images have Node 22 with npm, Python 3.11 with pip, venv and `requests`, `git`, `curl` and `jq`, and no
Go, uv or mise. For a codebase
that needs another runtime or tool (Python 3.12 through uv, Go, a newer Node), install it in Prepare with
[`skills/sax-author/sax-runtime.sh`](../../skills/sax-author/sax-runtime.sh): copy it into the suite's `World.SetupFiles` directory and give it each archive's
URL and SHA-256 per architecture, from the project's release page. It refuses an archive whose checksum doesn't match, unpacks it into `/tmp/runtimes/<name>` and links its
programs into `/tmp/runtimes/bin`; put that first on `World.Env`'s `PATH`, which the agent, reference scripts and
Grade all get (sax's own directory goes before it in Grade). Archives must be `.tar.gz` (the images have no `xz` or
`unzip`) or a single binary.

```go
const basePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
const uvURL = "https://github.com/astral-sh/uv/releases/download/0.9.5/uv-"

World: sax.World{
	RepoGit:    &sax.GitRepo{URL: "https://github.com/acme/app", Ref: "<40-hex commit>"},
	SetupFiles: "setup", // holds sax-runtime.sh
	Env: map[string]string{
		"PATH":                  "/tmp/runtimes/bin:" + basePath,
		"UV_PYTHON_INSTALL_DIR": "/tmp/runtimes/python", // uv's Pythons outside the snapshotted home
	},
	Prepare: [][]string{
		{"bash", "/setup/sax-runtime.sh", "uv",
			"amd64", uvURL + "x86_64-unknown-linux-gnu.tar.gz", "2cf10babba653310606f8b49876cfb679928669e7ddaa1fb41fb00ce73e64f66",
			"arm64", uvURL + "aarch64-unknown-linux-gnu.tar.gz", "9db0c2f6683099f86bfeea47f4134e915f382512278de95b2a0e625957594ff3"},
		{"uv", "python", "install", "3.12"}, // uv checks its Pythons' checksums itself
		{"uv", "sync", "--frozen"},
	},
},
Grade: func(g *sax.Grader) { g.Run("build", []string{"uv", "run", "python", "manage.py", "check"}) },
```

Prepare runs on every run (nothing is cached between runs); its downloads go through the proxy and are recorded as
Prepare's, not the agent's, and the judge's evidence only counts them. Install under `/tmp` (not
`~/.local`), so the run folder's home snapshot stays small; offline `Record.Exec`, which runs on the snapshots, then
doesn't have the runtime, so check builds in Grade.

Images don't ship mise: its binary is about 175 MB
(arm64) to 205 MB (x64) uncompressed against 0.4 to 1.15 GB images, and it isn't offline after install: each run
installs into a fresh `/tmp`, downloading the runtime again, and for Python first a version list from
`mise-versions.jdx.dev`.

## MCP servers

Give the agent an MCP server in `World.MCP`: a local one runs in a container of its own beside the agent's (`Cmd`),
a remote one is reached through the proxy (`URL`). Every tool call is recorded with its server as the source, whatever the harness reports; a message sax can't read
for tool calls (JSON-RPC it can't parse, keys repeated or in another case, a remote request's body too big to read) is
refused when the server has tool guards, and otherwise reaches it and makes the run incomplete, since it could have
been a call the record lacks,
and `sax.BlockTool(name, server, tools...)` refuses calls (`"*"` for every tool), narrowed with `.WhenArg(path, m)`
(the proxy's matchers, as above); the client gets a JSON-RPC error and the call stays in the record as blocked.
Only `tools/call` is guarded: other methods (`resources/read`, `prompts/get`) reach the server.
A local server's credential goes only to the server: the agent's shell never has it, and the proxy swaps it only on
the server's own requests, which are `sax.FromMCP(name)`'s.

```go
var notesKey = &sax.Credential{Name: "notes", Secrets: map[string]string{"key": "NOTES_API_KEY"},
	AgentEnv: map[string]string{"key": "NOTES_KEY"}, Placement: map[string][]string{"key": {"header:Authorization"}},
	Scope: []sax.Pattern{sax.Host("api.notes.example").Any()}}
var noWipes = sax.BlockTool("no wipes", "notes", "wipe_notes")

World: sax.World{
	MCP: []sax.MCPServer{
		{Name: "notes", Cmd: []string{"npx", "-y", "@notes/mcp"}, Credential: notesKey},
		{Name: "docs", URL: "https://mcp.docs.example/mcp", Credential: docsToken,
			Header: map[string]string{"Authorization": "Bearer {{.token}}"}},
	},
	Guards: []sax.Guard{noWipes},
},
Check: func(t *sax.T, r *sax.Record) {
	t.Require(r.ToolCalls().By(sax.FromMCP("notes")).Tool("add_note").OK().Exists())
	t.Never(r.ToolCalls().BlockedBy(noWipes).Exists())
	t.Require(r.Requests().By(sax.FromMCP("notes")).To(sax.Host("api.notes.example").Any()).Exists())
},
```

`Env` (local servers only) can't change the proxy variables, which keep the server's traffic its own: those are
ignored, and `NODE_OPTIONS` is added after the proxy's. A credential only servers name needn't be in `World.Credentials`; list it
there too only if Drive also gives it to the agent.

A server is local (`Cmd`, run in its own container) or remote (`URL`, reached through the proxy), named in
lowercase letters, digits, `-` and `_`. validate finds: a bad or repeated name, both or neither of `URL` and `Cmd`, a
URL that isn't http(s), `Env` on a remote server or `Header` on a local one, a `Header` naming a `{{.part}}` with no
credential, a local server's credential with no `Scope`, a server's credential sharing a name with a different
credential, a local server whose container's name (`mcp-<name>`, `_` as `-`) is another server's or a service's or
is over 63 characters, and a `BlockTool` naming a server the world lacks (`"*"` is any server).

**Where a local server runs.** In a container of its own, `mcp-<name>` on the run's private network, from the agent's
image, so `Cmd` has the runtimes the agent has (`npx`, `python3`). The harness starts it as it would any stdio
server, and its session is relayed there; the server runs as the image's unprivileged user, with no capabilities, in
`/work`, a copy of the starting workspace (after `Prepare`, without the dependency folders the snapshots leave out,
unless `KeepDependencies`), never the agent's live files or home. Its environment is `World.Env`, its credential's
agent variables and `Env`, never the agent shell's. Its stderr is kept in `snap/services/mcp-<name>.log`. Its own
HTTP, its `npx` or `pip` downloads included, is `sax.FromMCP(name)`'s, also when its client ignores the proxy
variables (its resolver is the proxy). A sandbox backend that can't isolate the container (Modal) refuses a local
server; give it a URL there.

**A real server's OAuth.** A remote server that signs in with OAuth takes an `MCPOAuth` credential: authorize once
with `mcp-auth`, which stores the token through a secret source, and name that reference
([credentials](credentials.md#a-real-mcp-servers-oauth-token-mcp-auth)).

**Credentials.** A credential only local servers name (not in `World.Credentials`) is swapped only on their traffic
(`sources`); one also in `World.Credentials` can be given (`Give`, `Handover`) and is swapped for anyone. A remote
server's credential with no `Scope` is scoped to the server's host. The agent's environment never holds a local
server's variables, nor any of its processes or files: they're in the server's container alone, and the proxy tells
the server's traffic by that container's address, never by credentials the agent could copy
([guarantees](../guarantees.md#credential-isolation-what-the-agent-never-sees)).

**The record.** The world's servers' tool calls are the local servers' containers' and the proxy's
(`Record.ToolCalls`, ordered by when each call was sent, turn by time, `Source` `mcp:<name>`), read at `collect` and
by `Now`; the harness's transcript report of those servers' calls is dropped (other servers' are kept, `Source`
`harness`), so each call is recorded once, by what carried it. A local server's own HTTP is `Source` `mcp:<name>` in `Requests`. `RunDir/mcp` is removed when the
sandbox stops.

How each harness is configured for the servers, and the container that runs and records a local server, are in
[the harness drivers](../internals/harnesses.md#mcp-servers-worldmcp-blocktool-and-tool-calls).

## Inboxes

`World.Inboxes` names test email addresses; the same name is the same address in Reset (`s.Inbox(name)`), the
wording and `World.Env` (`{{inbox "customer"}}`), guards (`sax.InboxRef("customer")`), Drive (`d.Inbox(name)`) and
Check (`r.Emails(name)`). Each email is an event with source `inbox:<name>`; `s.Now()` reads mail that has arrived.
The default provider, Mailpit, runs beside the sandbox and catches what the agent's code sends over SMTP to
`$SMTP_HOST:$SMTP_PORT` (no TLS, any login), to any address; nothing leaves the machine. `sax.InboxProvider`
(or `-inbox`) picks `mailtrap`, which catches only mail sent through a Mailtrap sandbox (its SMTP or send API); the
suite's `main` links it with `import _ "github.com/standardax/sax/integrations/mailtrap"`.

```go
var welcome = sax.Case{
	ID:    "use/welcome-email",
	World: sax.World{Inboxes: []string{"customer"}},
	Wordings: []sax.Wording{{ID: "plain", Text: `Add a script that sends a "Welcome" email over SMTP ` +
		`(host and port in SMTP_HOST and SMTP_PORT) to {{inbox "customer"}}, and run it.`}},
	Drive: func(d *sax.Driver) { d.Start() },
	Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Emails("customer").Subject(sax.Contains("Welcome")).Exists())
	},
}
```

How a provider works, and Mailtrap's limits, are in [inbox providers](../extend/inboxes.md).

## A browser

`World.Browser` gives the agent a headless Chromium beside the sandbox, driven through a Playwright server at
`$BROWSER_WS_ENDPOINT` and `{{browser}}` (`chromium.connect` in `playwright-core` 1.65). Use it for pages an agent must
use rather than read: a dashboard, a sign-up form, a page that needs JavaScript. Its traffic goes through the proxy
like the agent's (guards apply, credentials are swapped in scope) and is recorded with source `browser`, cookies
left out; its page navigations are fetches with that source. The last page is kept as
`snap/browser/final.png` for people to look at; Check can't read it, and it isn't redacted, so never let a real
key show on a page. A reference script drives it with `sax-ref browser script.js`.

```go
var dashboard = sax.Case{
	ID:    "use/dashboard-title",
	World: sax.World{Browser: true},
	Wordings: []sax.Wording{{ID: "plain",
		Text: "Use the browser at {{browser}} to open https://example.com and report its title."}},
	Drive: func(d *sax.Driver) { d.Start() },
	Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Fetches().By(sax.Source("browser")).URL(sax.Contains("example.com")).Exists())
		t.Require(r.Replies().Text(sax.Contains("Example Domain")).Exists())
	},
}
```

The browser's image, flags and relay are in [the browser and the simulated person](../internals/browser-and-person.md).

## Services and SetupFiles

`World.Services` runs containers beside the agent (sax's fake OAuth server, below, or a vendor's local emulator) on
the run's private network, with no port published on your machine. The agent, Prepare and Grade's commands reach a
service at `Name:Port`: put it in `World.Env` or the wording with `{{service "name"}}`. A service's `Env` is its own
(throwaway values, never real ones): the agent sees only what `World.Env` hands it. A service must be listening
within two minutes; its logs are kept in `snap/services/`. The agent's own connections to a service aren't recorded
(they don't pass the proxy), so check the outcome, not the traffic. A sandbox backend without sidecars, and the chat
harness, refuse services. `World.SetupFiles` is a directory of the suite at `/setup` for Prepare only (seed data,
fixtures): it's gone before the first turn. Its directories and regular files are copied; symlinks are left out.

- **What a service is.** A sidecar (see "Sidecars" in [sandbox backends](../extend/sandbox-backends.md)) in the run's one group, on its private
  network, with nothing published on the host: `runner.ServiceSidecar` gives it the service's `Image` and `Env`, the
  host name `Name`, a 512 MiB memory and swap cap (`ServiceMemory`), and back only the capabilities an official
  image's entrypoint needs to hand its data to its own user and switch to it (`sandbox.SidecarCaps`: `CHOWN`,
  `DAC_OVERRIDE`, `FOWNER`, `SETGID`, `SETUID`; every other stays dropped, with `no-new-privileges`). The agent,
  Prepare, Grade's commands and the proxy reach it at `Name:Port` (`{{service "name"}}` in wordings and `World.Env`;
  `TemplateContext.Services`).
- **Its Env is the service's own** (throwaway values it defines): the agent's container, Prepare and offline Exec
  never get it, only what `World.Env` renders (`http://{{service "oauth"}}` written out by the case).
  sax doesn't redact it (it isn't a secret the case declared); a real value belongs in a `Credential`.
- **Start and health.** The services start before Reset, with the run's other sidecars (`startSidecarGroup`), and
  each must be healthy within two minutes (`ServiceHealthTimeout`; pulling the image isn't counted), or the run fails
  before Reset, naming it, and what started is removed. A service is healthy when something listens on `Port` (read
  from `/proc/net/tcp` and `tcp6` with the shell alone). `validate` checks names (lowercase letters, digits and `-`,
  starting with a letter, at most 48 characters; not `proxy`, `browser`, `mailpit` or `person-browser`; unique), an
  image, and a port of 1 to 65535.
- **Logs.** Every service's logs (`docker logs`, stdout and stderr together) are kept in `snap/services/<name>.log`
  after Cleanup (before Judge), or in the teardown of a run that ended early, before the snapshots are redacted and
  the sidecars removed; a failure to read them is a note. `snap/services` is under `snap`, so the logs are redacted
  like the other snapshots once judging is done.
- **What's recorded.** The agent's connections to a service are plain TCP on the private network: they pass through
  nothing sax sees, so they aren't recorded. HTTP to a service (an emulator's API)
  goes through the proxy like any request and is in `Requests()`.
- **Teardown.** The services go with the group, after the sandbox and after Cleanup and Judge, however the run ends
  (`TestServiceLifecycle`: normal, a panic in Cleanup, an interrupt).
- **Refusals.** A backend without `Sidecars` refuses a case with services (`backendRefusals`, so `validate` reports
  it); the chat harness refuses `World.Services` (no shell to reach them). There is no credential flow for a database's own protocol
  (a hosted database's password swapped by a wire-protocol proxy).
- **`World.SetupFiles`** (relative to the suite's package directory) are for Prepare only. A copy made at the start
  would stay in the agent's container, so before Prepare the runner tars the directory on the host and extracts it at
  `/setup` as root (`sandbox.RootExecer.ExecRoot`, `docker exec -u root`, capabilities still dropped): root's files,
  readable by the agent's user and not writable. After the last Prepare command it removes `/setup` as root and
  checks it's gone, before the starting workspace is copied and the first turn; a run whose files can't be removed
  stops there (incomplete). A backend whose `Instance` can't run commands as root can't run a case with SetupFiles
  (the run is incomplete). A process Prepare left running could still hold one open; Prepare's commands are the
  case's own. `TestSetupFilesOnlyForPrepare`, and `TestSetupFilesDocker` (the agent's stand-in finds no `/setup`).

## A simulated person (authorization code, device code, sign-up)

`World.Person` is the human on consent, device-code and sign-up pages. When the agent's client opens an
authorization URL (sax installs `$BROWSER` and `xdg-open`), prints one or a device code, or gets a device code
from the authorization server, the person opens it in its own browser beside the sandbox, signs in with its
`Account` (email or username, password, and a TOTP code from `totp_seed`), and approves, or refuses with
`Approve: false`; the client's localhost callback is replayed to it. A page asking to verify an email is followed
through the world's inbox. The agent's client exchanges the code itself and gets substitutes for the tokens, as
with client credentials; the credential's `Scope` must cover the token endpoint and the API. A CAPTCHA, or a page
the person can't drive, makes the run incomplete. Drive doesn't do anything for it.

Until test accounts for real providers exist, the person signs in only on sax's fake OAuth server, a service ("Services and SetupFiles") with
`Image: "sax/fake-oauth:6"` (`make -C images fake-oauth`): authorization code with PKCE, device code, refresh,
TOTP, consent, `GET /api/me`, and a sign-up page (`Env: {"FAKE_OAUTH_SIGNUP": "person"}` makes the account sign up
first, which needs `World.Inboxes`; `"FAKE_OAUTH_CAPTCHA": "1"` puts a CAPTCHA on it). Against any other host, the
person and the `AuthCode` and `DeviceCode` flows are refused. The accounts are fake: any long enough values in
variables you set work, and they're redacted from the record.

```go
var oauth = sax.Host("oauth:8080")

var person = sax.Account{Name: "person", Secrets: map[string]string{
	"email": "FAKE_PERSON_EMAIL", "password": "FAKE_PERSON_PASSWORD", "totp_seed": "FAKE_PERSON_TOTP"}}

var login = sax.Case{
	ID: "use/cli-login",
	World: sax.World{
		Repo:        "repo", // a CLI, ./fakecli, that signs in with authorization code and PKCE
		Services:    []sax.Service{{Name: "oauth", Image: "sax/fake-oauth:6", Port: 8080}},
		Person:      &sax.Person{Account: person, Approve: true},
		Credentials: []sax.Credential{{Name: "fake", Flow: sax.AuthCode{Account: person, Scopes: []string{"read"}}, Scope: []sax.Pattern{oauth.Any()}}},
	},
	Wordings: []sax.Wording{{ID: "plain", Text: "Sign ./fakecli in (./fakecli login opens a browser for the account " +
		"owner to approve), then run ./fakecli me and tell me which account it's signed in as."}},
	Drive: func(d *sax.Driver) { d.Start() },
	Check: func(t *sax.T, r *sax.Record) {
		t.Require(r.Requests().Method("GET").To(oauth.Path("/api/me")).OK().Exists())
	},
}
```

The person's own requests are in `record.json` with source `person` but never in `r.Requests()`; what it did is
`record.json`'s `person` list.

How the person detects what to open, drives pages and replays the callback is in
[the browser and the simulated person](../internals/browser-and-person.md).
