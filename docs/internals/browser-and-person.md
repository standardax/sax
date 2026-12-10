# The browser and the simulated person

The mechanics of `World.Browser` and `World.Person`. How a suite uses them is in [worlds](../author/worlds.md).

## The browser (`World.Browser`; `internal/runner/browser.go`, `images/browser`)

A case with `World.Browser` gets a headless Chromium driven through a Playwright server, as the sidecar `browser`:

- **The image** `sax/browser:6` (`make -C images browser`; `runner.BrowserImage`): `node:22-bookworm-slim` pinned by
  digest, Debian's `chromium` at a pinned version installed from a pinned snapshot of Debian's security archive
  (`CHROMIUM_SNAPSHOT`, snapshot.debian.org: the live archive keeps only the current build; `make -C images
  latest-browser` takes the current one with a snapshot of now; the image's labels name both) and `playwright-core` 1.65.2 (no dependencies), installed at build time: nothing is
  downloaded at runtime. It runs as the non-root user `browser`. About 370 MB to pull, 1.4 GB unpacked. Microsoft's
  Playwright image would do, but carries Firefox and WebKit too (about 2.5 GB unpacked). Chromium is started as its
  binary (`/usr/lib/chromium/chromium`), not Debian's wrapper, which exports Debian's Google API keys.
- **Its container**: the sidecar mechanism's (`--cap-drop ALL`, `no-new-privileges`, the internal network only,
  nothing published), capped at 1.5 GiB (`runner.BrowserMemory`, swap included).
- **Start.** The sidecar starts with the run's others, before Reset, and idles (healthy once its server process
  is up). The sandbox's proxy makes the run's CA when it starts, after Reset, so once the sandbox is up and before
  Prepare the runner reads `ca.pem` and hands the sidecar, on stdin (`browser.js init`), the CA, `proxy:3128`, its
  proxy user and password, the port and the path; then it waits for the server (`browser.js wait`, 90 s). A browser
  that doesn't start makes the run incomplete. The sidecar then imports the CA into the NSS database
  (`certutil -d sql:$HOME/.pki/nssdb -A -t C,, -n proxy -i /etc/browser-ca/ca.pem`: Chromium on Linux ignores
  `SSL_CERT_FILE`) and launches Chromium through Playwright's `launchServer`.
- **Chromium's flags**: `--no-sandbox` (Chromium's own sandbox needs user namespaces, which means `SYS_ADMIN`; the
  container drops every capability instead), `--disable-dev-shm-usage`, `--proxy-server=http://127.0.0.1:3129`,
  `--proxy-bypass-list=<-loopback>` (loopback goes through the proxy too, so a page can't reach the sidecar's own
  DevTools port or Playwright server), `--remote-debugging-port=9222` (127.0.0.1 only), `--disable-background-networking`, `--disable-component-update`,
  and Playwright's own. A managed policy refuses `file://` and `chrome://` pages (`chrome://version` would show the command line and
  paths, none of which names sax: `/opt/browser`, `/etc/browser-ca`, `CHROMIUM_PATH`, NSS nickname `proxy`) and turns off updates, sign-in, sync, metrics, safe
  browsing and prediction.
- **Its proxy.** Chromium can't send proxy credentials before a 407, and the proxy never asks, so its proxy is a relay
  on 127.0.0.1:3129 in the sidecar that adds the browser's proxy user to every request and CONNECT it forwards to
  `proxy:3128`. The proxy stamps them `browser` (`"browser"` in the proxy's config, above): recorded, guarded, swapped and charged like
  the agent's, cookies left out. The relay refuses Chromium's update and clock requests (`update.googleapis.com`,
  `clients2.google.com/time`), which neither flags nor policy turn off; its sign-in check
  (`accounts.google.com/ListAccounts?…source=ChromiumBrowser`) shares a host with pages an agent may open and stays,
  stamped `browser`. The internal network is the backstop: a client's launch or context options can't route
  around the proxy, and a request that skips the relay (a context pointed at `proxy:3128` itself) carries no proxy
  user but comes from the sidecar's address, which the proxy also knows (`host` in its config): it's still stamped
  `browser`, its cookies left out (`TestSourceByAddress`). The person's sidecar is known the same way.
- **The agent** reaches the server at `BROWSER_WS_ENDPOINT` (`ws://browser:3000/playwright-1.65.2`, the client version
  in the path; reference scripts and grading also get it as `SAX_BROWSER_WS`), also `{{browser}}` in wordings and
  World.Env:
  `chromium.connect(url)` in `playwright-core` or `playwright` 1.65. The server listens on 127.0.0.1:3001 behind
  a front on port 3000, which holds back a client's close (its WebSocket close frame or the end of its
  connection) for 1.5 s, so the page it just loaded is screenshotted before the server closes it.
- **What's recorded.** The browser's requests, with source `browser`, never its cookies or local storage (the
  profile stays in the sidecar, which is removed). Its top-level navigations are also `rec.Fetch` events with
  source `browser` (`Fetches().By(Source("browser"))`): a request with `Sec-Fetch-Mode: navigate` and
  `Sec-Fetch-Dest: document`, or, over plain HTTP, where Chromium sends no `Sec-Fetch-*`, a GET or POST asking
  for HTML with `Upgrade-Insecure-Requests: 1`; a 3xx is a hop, not a page. When Drive returns, before the record
  is collected, `snap/browser/final.png` is a screenshot of the last page open, or, with none open, the last
  frame a page that had navigated somewhere painted (the sidecar watches every page over the debugging port: a
  screencast, a screenshot at each load, and one when it attaches to a page that had already navigated, whose
  navigation can commit before the watcher is listening). Screenshots aren't redacted: the redaction notes say so,
  and run storage never uploads them (`Result.Unredacted`). With no page ever shown, a note says there's no screenshot.
  Then every page in the sidecar is closed (`browserclose.js`, run as `node -` through the debugging port) before
  the record is read: the agent's processes are stopped by then, but the 1.5 s its client's goodbye is held back
  would let a page still loading make requests after the record was read. A close that fails is noted.
- **Refusals.** A backend without `SealedSidecars` (sidecars with no way out at all, DNS included) refuses the case,
  since Chromium runs code the agent sends (`backendRefusals`).

## The simulated person (`World.Person`; `internal/runner/person.go`, `cmd/fake-oauth`)

`World.Person` stands in for the human on authorization-code, device-code and sign-up pages, and opens
`Person.ApproveLinks`. The `AuthCode` and `DeviceCode` flows need it.

- **Known providers only, for now.** The person drives pages generically (below), but no real provider's pages have
  been checked: until real providers' pages are tested, a person, an `AuthCode` or `DeviceCode` credential (an MCP
  server's included) and its scope must be on sax's fake OAuth server, a `World.Services` entry with `Image`
  `runner.FakeOAuthImage` (`sax/fake-oauth:7`; other services may run beside it, but aren't providers). Anything else
  is refused before a run and by `validate` (`personUnsupported` in the root package's `lower_world.go`): an unknown provider, a flow without
  `World.Person`, a flow with no scope. A backend without `SealedSidecars` refuses the person (its
  Playwright server runs code the agent sends), and one without `Sidecars` services too (`backendRefusals`). `validate` also checks the accounts (a name, a password and an email or username; parts are
  `email`, `username`, `password`, `totp_seed`); `person-browser` is a reserved service name.
- **The fake OAuth server** (`cmd/fake-oauth`, `make -C images fake-oauth`, standard library only) is a small, real
  OAuth 2.1 server: authorization code with PKCE (S256, required), dynamic client registration, the device
  authorization grant, refresh with rotation, RFC 8414 and 9728 metadata, sign-in with a password then a TOTP code for
  an account with a seed, a consent page with Approve and Refuse, `GET /api/me` (the bearer token's account), and a
  sign-up page that mails a verification link through the inbox provider's SMTP server (Mailpit). Any client ID is a
  public client that may redirect to a loopback address on any port (RFC 8252); other redirects must be registered.
  It runs as a service ([services](../author/worlds.md#services-and-setupfiles): its sidecar, memory cap and health check), on its `Port`
  (`FAKE_OAUTH_PORT`, which the runner sets), reached at `http://<Name>:<Port>` through the proxy. Its
  config (its URL, every account of the world, the SMTP server) comes on stdin (`fake-oauth init`) before Reset,
  since the accounts' secrets are read on the host; its environment (`Service.Env`) takes `FAKE_OAUTH_CAPTCHA=1` (a
  CAPTCHA marker on the sign-up page, which then refuses every sign-up) and `FAKE_OAUTH_SIGNUP=<account>,...`
  (accounts that don't exist until they sign up). Its pages are plain HTML with the usual labels: nothing in it
  signals the runner.
- **Its own browser.** The sidecar `person-browser` runs the `sax/browser` image, never `World.Browser`'s sidecar,
  idle: its server waits for an init it never gets, so nothing listens on the run's network
  (`TestPersonDocker` reads its sockets throughout a run: nothing but loopback). The runner drives it only through
  `Sidecars.Exec`, one task at a time: `node -` with `person.js` on stdin, the task in `SAX_PERSON_JOB` and the
  account's parts it reads (`email`, `username`, `password`, `totp_seed`; no other name reaches it, so no part can
  stand in for the proxy password) and the proxy password in that exec's environment alone (`SAX_PERSON_<PART>`),
  never written to disk. For the task's length a relay on 127.0.0.1 (an ephemeral port) adds the proxy user `person`, and Chromium
  runs with `--proxy-bypass-list=<-loopback>`; each account has its own profile, which stays in the sidecar between
  tasks, so the person stays signed in and one account's cookies never sign another in. Capped at 1 GiB (`runner.PersonMemory`).
- **Detection**, the same for any vendor, during each turn (`watchPerson`, started by the runner's turn and stopped
  when it returns, with a last look at every signal): `sax-open`, a script copied in read-only as `$BROWSER`
  (`/usr/local/bin/browser-open`) and `/usr/local/bin/xdg-open` in the agent's container (World.Env can't set
  `BROWSER`), writes each URL it's given to `/run/browser-open/urls` (read in the agent's container by absolute paths, a regular
  file only, from where the last read stopped, at most 4 MiB in all; past that the run notes it, and a failed read is noted too) and says on stderr that it opened it; the person acts on an authorization URL, a
  verification URL carrying `user_code`, or another page on a fake OAuth server's host (a CLI's own sign-in page),
  and leaves any other page alone; the proxy's record gives device authorization responses (`device_code`, `user_code`,
  `verification_uri[_complete]`, or GitHub's `verification_url`) not the person's own; the turn's live output (the
  harness's stream, its JSON escapes undone) gives authorization URLs (`response_type=code` and a `client_id`),
  verification URLs carrying `user_code`, and a device page (a path with `device` or `activate`) with a code like
  `ABCD-EFGH` near it (at most 4 MiB of it held between two looks; past that the oldest is dropped and noted); and the
  reply, once the turn returns, gives URLs matching `Person.ApproveLinks`. Once the turn has returned the person does
  at most 3 tasks, within 6 minutes: more left makes the run incomplete. Each
  authorization (by host, client, state and redirect), device code and link is handled once per run. The agent
  controls most of these signals, so the person opens an authorization or device page only on one of the world's
  sign-in hosts (its fake OAuth servers, `signInHosts`), checked before anything is opened: any other host ends
  the run as incomplete (`person: the authorize page is at "<host>", which isn't one of the world's sign-in
  hosts`). In the browser, the relay refuses every other host (a redirect's and a page's resources included), and
  a main-frame navigation to one ends the task the same way; only `ApproveLinks`, which the suite names, may be
  elsewhere. The proxy never swaps a credential's placeholder on the person's traffic.
- **Driving a page** (`person.js`): fill the fields it recognizes (the account's email or username, its password, a
  TOTP code from `totp_seed`, the device's user code, a required checkbox) and submit; after a failed sign-in, a wrong
  password ends the task, and an account that doesn't exist follows a "Sign up"/"Create an account" link once; on a
  consent page press Approve (or Refuse: `Person.Approve` false), and for an authorization URL refuse too when it asks
  for scopes outside `AuthCode.Scopes` (when set). It types the account's secrets only on the world's fake OAuth
  servers' hosts, and checks the page's host again before each field it fills (a page that navigated is read again).
  A page saying to check one's email makes the runner read the inbox provider for the account's email, only mail
  that arrived since the task began, and give the person the verification link, one to a sign-in host (`SignedUp`
  in the record); without `World.Inboxes` that's
  incomplete. The account used is the flow's whose scope covers the URL's host, else the person's own.
- **The localhost callback.** A main-frame navigation or redirect to 127.0.0.1 or localhost (the agent's client's
  callback, which the person's sidecar can't reach; never an image, fetch or iframe a page points there) is caught in the browser (`route`, and the 3xx's `Location`), never loaded, and replayed
  exactly inside the agent's container: `curl -sS -o /dev/null -w %{http_code} --max-time 30 --noproxy * -- <url>`
  (only a loopback http(s) URL is ever replayed). The client gets its code, or its `access_denied`.
- **Tokens.** The agent's client exchanges the code itself; the proxy substitutes the tokens (`auth_code`,
  `device_code` above) unless `AuthCode.PassTokens`, and swaps them back on the credential's scope.
- **Incomplete.** A CAPTCHA (a known widget, `data-captcha`, or the words), a page where nothing the person knows
  applies, one that doesn't change, more than 30 steps, a sign-in host outside the fake servers, or a missing
  account part ends the run as incomplete with `person: <reason>`; the agent, perhaps waiting on a callback that
  won't come, is stopped.
- **What's recorded.** `rec.Record.Person`: each task (`kind` authorize, device or link; the `signal`; its URL and
  user code; the account; `outcome` approved, refused or incomplete with its `reason`; `signed_up`; the replayed
  callback's status). The person's requests, with source `person`, without cookies or request bodies, in
  `record.json` but left out of `Record.Requests()`. The accounts' secrets are redacted (`[redacted
  account-<name>/<part>]`) by the runner and by the proxy (`redact`), bodies included, and are among
  `Workspace.Secrets`' values.
- **`chat`** refuses `World.Person` (and services): its MCP bridge runs no OAuth and prints nothing, and in chat
  Drive is the person ("The chat harness", What it refuses).
