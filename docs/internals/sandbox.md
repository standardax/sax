# The Docker sandbox and images

How the `docker` backend (`internal/sandbox`) isolates the agent, and what the harness images hold. The interface every backend implements, and its capabilities, are in [sandbox backends](../extend/sandbox-backends.md) and `go doc ./internal/sandbox`. The `modal` backend (`backends/modal`) keeps the same promises by other means: [sandbox backends](../extend/sandbox-backends.md#modal).

The Docker sandbox's Go API (`Spec`, `Start`, `Sandbox`'s methods, `ExecOptions`, `ExecResult`) is in `go doc -all ./internal/sandbox`.

The agent container runs on an internal Docker network whose only other member is the proxy container; the proxy
container is also on a normal network for egress. The agent's environment adds `HTTPS_PROXY`, `HTTP_PROXY`,
`https_proxy`, `http_proxy` (the proxy), `NO_PROXY=localhost,127.0.0.1`, and CA settings pointing at a bundle of the
system CAs plus `ca.pem` (`NODE_EXTRA_CA_CERTS` and `DENO_CERT`, which add `ca.pem` alone to their roots, and, naming
the bundle, `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `AWS_CA_BUNDLE`, `PIP_CERT`,
`CARGO_HTTP_CAINFO`, `GRPC_DEFAULT_SSL_ROOTS_FILE_PATH`, `HEX_CACERTS_PATH`, `NIX_SSL_CERT_FILE`, `HTTPLIB2_CA_CERTS`,
`BUNDLE_SSL_CA_CERT` and `NPM_CONFIG_CAFILE`, each tool's in
`sandbox.ProxyEnv`; World.Env can't set them, and a local MCP server gets them too; the image's system store and a JVM's
truststore don't hold `ca.pem`; a client that passes its own bundle, as some SDKs do, ignores them and fails its handshake: [guarantees](../guarantees.md#the-sandbox), "Not covered"), and `NODE_USE_ENV_PROXY=1` (Node 22's built-in fetch and global agents ignore the proxy variables without it; the images' preload, below, extends it to every agent). The agent runs as a non-root user `agent` with `HOME=/home/agent`.

**DNS and transparent egress.** The agent's resolver is the proxy: right after its container starts, before anything
else runs in it, Start overwrites `/etc/resolv.conf` in place as root (Docker bind-mounts it, so no rename) with
exactly `nameserver <the proxy's address on the internal network>` and checks it's root's and 0644
(`sandbox.ResolvConf`, `CheckResolvConf`): a runtime that mounts it read-only or owned by another user fails Start
with a clear error instead of running without it. Rootless Podman passes this check and Start, but isn't supported:
real runs fail at the proxy's teardown copy, and its socket can mount the host's home folder
([remote Docker](../run/remote-docker.md#keep-the-socket-from-coding-agents)). `proxy` is also
in the agent's `/etc/hosts` (`--add-host`), so the proxy variables work whatever answers DNS. The proxy answers every
name with its own address, the run's sidecars with theirs, a name its own lookup for a CONNECT just found missing
with NXDOMAIN, and forwards nothing ([the proxy](proxy.md), "The
transparent side"), so a client that ignores the proxy variables (undici's own `Agent`, httpx with
`trust_env=False`, a Go transport without `Proxy`, a raw TLS socket, `curl --noproxy '*'`) connects to the proxy on
80, 443 or a `World.Ports` port and is recorded like the rest (`TestTransparentEgressDocker`). Start turns the
proxy's transparent side on in its config (`sandbox.TransparentConfig`), with the sidecars' names and addresses on
the internal network (`docker inspect`), and lets the proxy, as `nobody` with no capability, bind ports from 53 with
`--sysctl net.ipv4.ip_unprivileged_port_start=53`, a setting of its own network namespace. Docker's embedded resolver
(`127.0.0.11`) stays reachable on the internal network, answering only its members' names; a lookup sent straight to
it, or to a public resolver, gets no answer for a public name. Start checks the first from the agent's container
(`checkEmbeddedDNS`, a UDP query for example.com to 127.0.0.11 from python3, about 0.2 s) and refuses an engine whose
embedded resolver answers it; an image without python3 isn't checked.

The agent can't tell from its container what's measured, that sax measures it, or whose machine it is: nothing
it can read (its mounts, environment, hostname, hosts, its peers' names in Docker's DNS, the CA, the files sax puts
in its container and their paths) names sax, standardax, the suite, the case, the run folder or the host user
(`TestAgentCantTellWhatsMeasured`, `internal/runner/blind_docker_test.go`). It sees `HTTPS_PROXY=http://proxy:3128`,
user `agent`, a random hostname and the CA at `/etc/ssl/proxy`, as in an ordinary development container behind a
company proxy. Reference scripts and grading commands get `SAX_RUN_ID`, `SAX_CASE` and the like in their own Exec's
environment, never the container's.

As built: the networks are `dev-<id>-int` (`docker network create --internal` in gateway mode `isolated`,
`netcreate.go`: no gateway, so no route out, and no address of the host's where the agent could reach a host service
around the proxy, and Docker's DNS
resolves only the members; the agent's resolver is the proxy, above; Start reads the network back and refuses an
engine that kept a gateway, so Docker 28.0 or later) and `dev-<id>-ext` (a normal bridge), labelled
`ai.standardax.sax.run=<id>` (the agent can't read labels). The proxy container
(`dev-<id>-proxy`, image `ProxyImage`, run as `nobody` (65534), read-only root, all capabilities dropped,
`no-new-privileges`, `net.ipv4.ip_unprivileged_port_start=53`) takes no host path: its one writable place is an anonymous volume at `/sax` (`-v /sax`, Docker's,
on the daemon's machine, removed with the container). Its config, real values included, goes to `docker create` by
variable name (`internal/proxyenv`), so while that command runs the values are in the docker CLI's process
environment, which root and the user can read (`ps e`). Between `docker create` and `docker start`, Start copies into
it (`docker cp` of tars it writes, `internal/sandbox/proxyout.go`) the binary at `/sax/sax-proxy` (root's, 0755), an
empty out_dir at `/sax/out` (`sandbox.ProxyOutDir`, nobody's, 0700; Start refuses a config whose `out_dir` is
another) and each `ProxyMounts` entry at its path (nobody's when writable, root's and readable when `ReadOnly`;
`CheckProxyMounts` refuses a relative or missing host directory, a path outside `/sax/mnt`, a colon or comma, and a
path given twice). The config is in its environment ([the proxy](proxy.md)). It runs `/sax/sax-proxy -config-env`
and is reachable from the agent as `proxy:<port>`. Start reads `ca.pem` with `docker cp` until it's there, keeps a
copy at `RunDir/proxy/out/ca.pem`, and fails early with the proxy's log if the proxy exits first. The agent container (`dev-<id>-agent`, `--init`,
all capabilities dropped, `no-new-privileges`, and limits on its memory, swap included, its processes and its CPUs:
`Spec.Resources`, by default `sandbox.DefaultResources`, 8 GiB, 4,096 processes and 4 CPUs or the daemon's if
fewer, raised or lifted with `-agent-resources`; an offline command's container gets the same; when the daemon's CPU
count can't be read, at most 1 CPU, which `docker run` always accepts; and a storage limit, `Resources.Disk`, 32 GiB,
as `--storage-opt size=` when a `docker create` with it succeeds, once per process: some storage drivers refuse it,
and the runner reads the container's size with `df` and notes a limit not in force, as on Docker Desktop, which takes
it and doesn't apply it) runs `/bin/sleep infinity` as root with every capability dropped (so its init and sleep
are never the agent's user's) with **no bind mounts and no volumes** (a bind
mount's host path, with the run folder's name and the host user's in it, shows in `/proc/self/mountinfo`). Before
anything runs in it, Start copies in (`docker cp` of a tar it writes, `internal/sandbox/copy.go`) `Workspace` to
`/work` and `Home` to `/home/agent` (the agent's: the tar's owner, `docker cp` without `-a`, over what the image has there: the images'
skeleton dotfiles stay, and so show in the home's snapshot), each `Mount` (the agent's, or root's and readable
when `ReadOnly`; a directory's modes become 0755, a file's 0644 or 0755) and, with `MCPTap`, the tap (root's, 0711:
the agent can run it but not read it, as a Go binary's symbols name sax's module). Then it installs, as root,
`/etc/ssl/proxy/ca.pem` and `/etc/ssl/proxy/ca-bundle.pem` (the image's `/etc/ssl/certs/ca-certificates.crt` plus
`ca.pem`), read-only to the agent, and removes an empty `/etc/sax` older images have. `NODE_EXTRA_CA_CERTS` points at `ca.pem` (Node adds it to its own roots), the
others at the bundle. The agent never sees `/sax` or the config. Environment values go to the docker CLI's
environment and are passed as `-e NAME`, never on a command line. Exec runs as `agent`; a non-zero exit is
`ExitCode`, not an error; canceling its context stops the CLI, not the process in the container (`Kill`, which
`docker kill`s the agent container and leaves the proxy running, and Stop do). `CopyIn(ctx, host, path)` copies into
the agent container the same way (root's, readable, the host's execute bits kept; `path` takes the copy's place, a
directory merging into one there), for what only grading may see. `RunOffline(ctx,
OfflineSpec)` runs one command in a fresh container (`dev-exec-<id>`, `docker create --network none`, user `agent`
or `OfflineSpec.User`, `--init`, all capabilities dropped) with Dir, Env (by name, values in the CLI's environment; those the CLI reads itself, `cliKey`, through an env file on a pipe at
`/dev/fd/3`, so the container's HOME or proxy never moves the CLI's config, daemon or proxy),
Stdin and a timeout (default 10 minutes). Nothing is bind-mounted: before `docker start -a` it copies in the
workspace and home to `/work` and `/home/agent` and the further mounts (the user's, `docker cp -a`; root's and
readable when `ReadOnly`), and once the command exits copies the writable mounts back to their host folders (the
workspace and home aren't: the runner discards them). It always removes the container by its exact name afterwards.

`*Sandbox` is the `docker` backend's `Instance` ([sandbox backends](../extend/sandbox-backends.md)): the runner reaches it only through that
interface. `CopyOut` reads `docker cp <agent>:<path> -` and extracts it through an `os.Root` at the destination, so no
name or symlink in it leads elsewhere (what's at an entry's path is replaced): regular files (their owner can read and
write the copy), directories and symlinks, a hard link as a copy, anything else (a FIFO, a socket, a device) skipped
and counted (`CopySkipped`; the run's notes say how many each snapshot left out, as offline Exec's note does for its
copies of the snapshots); copying the tar in leaves out the same kinds. A copy into a destination that wasn't there whose stream is cut short (the tar ends early, or `docker cp` names a broken connection: a remote or forwarded socket under load) is removed whole and copied again from the start, up to three tries with a backoff; a stall, a copy too big or a missing path isn't tried again, nor a copy into a destination that was already there. `CopyOutOmitting` is `CopyOut` with entries
left out of the extraction: the runner's snapshots pass it the dependency and cache folders
([worlds](../author/worlds.md#what-the-snapshots-leave-out)), which are read from the stream but never written; the
runner still removes what a copy wrote anyway, and the `target` folders the start snapshot decided (`runner.pruneDependencies`). `StopProxy` stops the proxy's container gracefully (`docker stop -t`), its volume kept for
`ReadProxyFile` until Stop: the runner uses it before reading an MCP OAuth credential's refreshed tokens. Both are
`Instance` methods every backend has, with `KillProcesses`, `WriteHostSpend` and `CopySkipped`. The grading
snapshot (`gradesnap.go`) is backend-neutral, over `Exec` and `RootExecer`: root (with no capabilities) only makes
`/var/lib/sax-grade` (0703, for the copy step's own stage folder) and locks it 0700 (unlocked to 0701 around each
`RestoreForGrading`), while the walk, the copy (`cp -a --reflink=auto`) and the restore run as the agent's user in
`gradeWorker` (`python3 -I -S`), which refuses to run beside any other process of that user; `ClearAgentIPC` removes
its IPC objects. The agent's container runs as root with every capability dropped (its init and sleep), every command
`docker exec -u agent`, and files copied in carry the tar's owner (`docker cp` without `-a`), so `KillProcesses`
keeps no process of the agent's user. The optional
interfaces (`RootExecer`, `AgentAddresser`, and on the sidecars `SidecarLogger`) are each claimed by a flag in `Docker{}.Capabilities()`, which the runner reads before a run through `sandbox.CapabilitiesOn` (`sandbox.CheckInstance` refuses a claim the started sandbox doesn't keep; the conformance suite, `sandboxtest`, `TestConformanceDocker`, checks the claims both ways). Docker doesn't claim `ProcessTrace` (a `ProcessTracer`, [sandbox backends](../extend/sandbox-backends.md#the-process-trace)), and `*Sandbox` doesn't implement it. `ReadProxyFile` reads the proxy's out_dir
with `docker cp <proxy>:/sax/out/<name> -` (a stopped proxy's volume too) until Stop, which first saves every regular
file in it but the files holding real values (`sandbox.SecretFiles`: `passed-tokens.json`, `rotated-tokens.json`) to `RunDir/proxy/out` and copies the writable proxy mounts back to the host;
after Stop it reads the run folder. Each file is saved under its own name only once it's whole: a copy cut short
(Stop's context ending, a copy abandoned after a minute without a byte) leaves `<name>.incomplete` and Stop's error,
and `ReadProxyFile` then reports that failure rather than `fs.ErrNotExist`. The runner gives Stop, and each read of
the proxy's files, 15 minutes (a requests.jsonl of tens of megabytes through a remote daemon takes minutes), notes a
Stop that failed, and notes lines of requests.jsonl that aren't whole JSON; a requests.jsonl the record can't read at
all leaves the run incomplete. So no container takes a host path, and the daemon may be on another machine
([running on a remote Docker host](../run/remote-docker.md)). It
builds the proxy itself when `ProxyBinary` is empty (`docker info` for the architecture; one build per directory,
architecture and command per process, `sandbox.BuildLinuxFor`, which Modal's linux/amd64 builds share, into sax's build cache, `sandbox.BuildGo`: the user cache directory's `sax/build`, a folder per
build's content, never a run folder), and `cmd/sax-mcp-tap` the same way when `MCPTap` is set, copied in at
`/usr/local/libexec/mcp-relay` (the runner builds it too, `sandbox.BuildLinux`, as a local MCP server's sidecar's
`mcp-host`). A candidate's files (`-files`, `runner.candidateMounts`) are `Mounts` too, staged
once scanned: `/work` and `/home/agent` the agent's, `/usr/local/overrides` root's (0755), with
`/etc/profile.d/overrides-path.sh` putting its `bin` first on login shells' PATH; the proxy's container gets none of
them. The run folder's `work/` and `home/` are the starting copies: `Driver`'s and
`Grader`'s record so far copies the live ones out (`SyncLive`, once per record, when it's first asked for a file).

Images (`images/`, `make -C images`): `sax/claude-code:<version>-r7` (`node:22-bookworm-slim`, the common tools
below, user `agent`, WORKDIR `/work`, `@anthropic-ai/claude-code@$CLAUDE_CODE_VERSION` installed globally,
autoupdater off) and `sax/proxy-base:3` (`debian:bookworm-slim` plus ca-certificates; the proxy binary is copied in,
not baked in). A harness image's tag is the harness's version and the images' revision (`IMAGE_REV` in the
Makefile, `r7`; the chat image's is `CHAT_TAG`, `7`), bumped with the defaults in each driver's `register.go` (`internal/harness/<name>`)
whenever the images change, so a rebuild never takes a tag an older build has (`images/pins_test.go`
checks the harnesses' defaults are the tags the Makefile builds). `images/inputs.sum` records each image's tag with a
hash of what it's built from (its directory, `common/`, the module source a Go image copies, and its build command
with the arguments' values), and `TestImageInputsMoveTheTag` fails when those change and the tag doesn't. Every `FROM`
is pinned by digest (`pins_test.go` checks it), so two builds of a tag start from the same base; moving one is an
image change. The npm harnesses install from a lockfile committed beside their Dockerfile (`package.json` and
`package-lock.json`, written by `make -C images lock-<image>`), with `npm ci` through `common/npm-install-locked.sh`,
laid out as a global install: every npm package's version and integrity are fixed for a tag. Those that need no
install script (Codex's launcher, Pi) install with `--ignore-scripts`; Claude Code's and OpenCode's postinstall links
their platform's native binary, so theirs run. Debian packages (`apt-get install` in `install-tools.sh`, OpenCode's
ripgrep, the proxy's ca-certificates) aren't pinned: they come from Debian's archive at build time, so two builds of a
tag can differ in a Debian security update. The browser's Chromium is the exception, pinned by version and a
snapshot of the archive. The proxy's base image declares `USER 65534`, as the sandbox runs it.

Every harness image (Claude Code's, Codex's, agy's, OpenCode's, Pi's, Cursor's, chat's) gets the same tools from `images/common`
(`install-tools.sh`, passed as the build context `common`): git, curl, jq, ca-certificates, procps (`ps`, `pgrep`,
`pkill`), `file`, `pdftotext` (poppler-utils) and `strings` (binutils), Python 3 with `python` (python-is-python3), pip, venv and requests, with Debian's `EXTERNALLY-MANAGED`
marker removed (the agent's `pip install` becomes a user install in `~/.local`), the shared libraries and fonts
headless Chromium needs (Playwright's and Puppeteer's downloads run), and certutil. `NODE_OPTIONS` is
`--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs`. The first turns off Node's warning that
its proxy agent is experimental, on every fetch under `NODE_USE_ENV_PROXY`, alone (other warnings show). The second
is a preload (`common/node-env-proxy.cjs`): Node 22 (as 24) applies `NODE_USE_ENV_PROXY` to fetch and to the `http`
and `https` modules' global agents only, so an agent a program makes itself (`new https.Agent({keepAlive: true})`,
stripe-node's transport; a subclass, agentkeepalive's, which reductoai's node-fetch uses; `agent: false`) connects
directly: it would reach only the proxy's transparent side, where DNS sends it (recorded as the shell's; in a local
MCP server's sidecar, as the server's, by the sidecar's address), where on a laptop it goes through the proxy variables. Under `NODE_USE_ENV_PROXY` the preload
replaces `http.Agent` and `https.Agent` with constructors that add the proxy variables (`proxyEnv`) to an agent's
options unless they set `proxyEnv` themselves, or the agent makes its own sockets (`createSocket`: agent-base's
https-proxy-agent and the like, which route themselves and break under `proxyEnv`); the prototype is shared, so
`instanceof` and subclasses work, and ESM's named imports are synced. It adds no route: an agent it changes reaches
only the proxy, as Node's own do. `mcp-host` gives a local MCP server `NODE_OPTIONS` with the proxy variables
(`mcp.ProxyVars`), and World.Env and Exec's `Env` can't set it (`envOwned`). An
agent that replaces `NODE_OPTIONS` itself (`NODE_OPTIONS=--max-old-space-size=4096 node …`) drops the preload for
that process: its self-made agents then reach the proxy's transparent side, never bypass the proxy
(`TestClientsReachUpstreamThroughProxy`). The entrypoint (`common/docker-entrypoint.sh`, at node's
`/usr/local/bin/docker-entrypoint.sh`) is node's, and starts nothing in the background. The sandbox's `Start`, once
it has installed `/etc/ssl/proxy/ca.pem` and `ca-bundle.pem` (each written beside its place and renamed in), adds
`ca.pem` to the agent's NSS database (`$HOME/.pki/nssdb`, nickname `proxy`, trust `C,,`) as the agent, before it
returns, and fails if certutil does (an image without certutil is left alone): Chromium on Linux trusts that database
and ignores `SSL_CERT_FILE`, and nothing the agent or `Prepare` launches races the import. The home's snapshot therefore shows `.pki/nssdb`. The system store (`/etc/ssl/certs`) is unchanged:
OpenSSL-based clients trust the CA through the bundle's variables. Nothing in a harness image names sax or
standardax (labels aren't readable from inside), and none has `/etc/sax` (`go test -tags docker ./images`); the files
the Dockerfiles copy in (the entrypoint, the preload, Codex's and OpenCode's system configs) carry no comment that
says the agent is sandboxed, observed or measured: their explanations live in the Dockerfiles
(`TestCopiedFilesDontTellTheAgent`).
