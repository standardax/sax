# Sandbox backends

**To add a sandbox backend** (a cloud sandbox, say), implement in `internal/sandbox` (`go doc ./internal/sandbox`
has each method's contract):

- `Backend`: `Name`, `Capabilities`, `Start(ctx, Spec) (Instance, error)` and `RunOffline(ctx, OfflineSpec)`.
  `Start` launches the run's agent environment **and its own proxy**, from `Spec.ProxyConfig`, which holds every real
  value: it must never reach the host's disk or the agent.
- `Instance`: `Exec` (as the agent's user; `ExecOptions.StdinStream` for a long-lived session), `CopyIn`, `CopyOut`
  (confined: no entry may lead outside the destination), `CopyOutOmitting`, `CopySkipped`, `ReadProxyFile`, `Kill`,
  `KillProcesses`, `StopProxy`, `WriteHostSpend` and `Stop`, with these promises:
  - `ReadProxyFile` reads the proxy's output files (`ProxyFiles`; `fs.ErrNotExist` before the proxy writes one, any
    other name an error) and **keeps working after `Stop`** for every file but the `SecretFiles` (`passed-tokens.json`, `rotated-tokens.json`): the runner reads
    the harness's late requests from `requests.jsonl` once the sandbox is gone. A backend whose `Stop` destroys the
    proxy's state copies the files out first.
  - `Kill` ends every process of the agent at once (a turn whose time is up) and **leaves the proxy running**, so its
    record can still be read.
  - `Stop` removes the sandbox, the proxy, the proxy's config and its `SecretFiles` (the real tokens it passed the
    agent, and an MCP OAuth credential's refreshed tokens). It **must be safe to call twice, and on a half-started sandbox**.
  - `KillProcesses` stops every process of the agent's user but the environment's own, keeps the environment up for
    Grade's commands, and checks none is left (as the agent's user on Docker, by root on Modal, where it's `Kill`). A process counts until none of its threads (`/proc/<pid>/task/*`) is live with the agent's user among its uids: a zombie main thread doesn't hide a live one.
  - `StopProxy(ctx, grace)` stops the proxy gracefully before `Stop` (SIGTERM, then up to `grace` for an MCP OAuth
    refresh in flight), its files readable until `Stop`; stopping it again is no error.
  - `WriteHostSpend(ctx, b)` replaces the running proxy's `sandbox.HostSpendFile`, so `Grader.Client` and the proxy
    share one vendor cap.
  - `CopyOutOmitting` is `CopyOut` leaving out the entries its `omit` names (the snapshots' dependency folders;
    the runner prunes what a copy wrote anyway), and `CopySkipped` counts the files a copy skipped (a FIFO, a
    socket, a device) since it was last asked, for the run's notes.
- Optionally the interfaces in the table below (`RootExecer`, `AgentAddresser`, `ProcessTracer`; on its `Sidecars`,
  `SidecarLogger`), and `SidecarBackend` (below). **Claim each in `Capabilities`** (`RootExec`, `AgentAddr`,
  `ProcessTrace`, `SidecarLogs`) exactly when the backend implements it: the runner reads the flags before a
  run (a case with `World.SetupFiles` or `Case.Grade` on a backend without `RootExec` is refused in `validate` and before it starts),
  never a type assertion mid-run, and a claim the started sandbox doesn't keep fails the run
  (`sandbox.CheckInstance`, `CheckSidecarGroup`). A claim that depends on the host (a Docker daemon's runtime and its
  configuration) is made through `HostCapabler.HostCapabilities(ctx)`, never in the static `Capabilities`, which
  `validate` reads: the runner reads `sandbox.CapabilitiesOn(ctx, backend)` before each run, and the notes it returns
  (why a claim isn't made on this host) go in the run's notes ([the process trace](#the-process-trace)).
- **Run the conformance suite,** `internal/sandbox/sandboxtest`, under the backend's own live build tag:
  `sandboxtest.Run(t, backend, sandboxtest.Config{Image: …, BuildDir: …})`. It checks the `Instance` contract (a
  non-zero exit is `ExitCode`, `CopyIn`/`CopyOut`, `CopyOutOmitting` and `CopySkipped`, `ReadProxyFile` before and
  after `Stop`, the SecretFiles gone after `Stop`, `WriteHostSpend`, `KillProcesses`, `Kill` leaving the proxy up,
  `StopProxy` twice, `Stop` twice), that the proxy's config is nowhere the agent can read,
  that the claims match what the sandbox implements (both ways), each claimed interface, `RunOffline` (exit code,
  stdin, a copy of the workspace, writable mounts copied back, no network, the timeout), sidecars, and isolated
  sidecars (a sidecar's `Files` with their mode and owner, its `User`, nothing of its processes, environment or files
  visible to the agent, its port reached from the address `AgentAddr` reports, the proxy reached from it), and the
  process trace when `CapabilitiesOn` claims it ([below](#the-process-trace)). Its claims are `CapabilitiesOn`'s, as
  the runner reads them. Docker's is
  `TestConformanceDocker` (`-tags docker`), Modal's `TestConformanceModal` (`-tags modal,blindprobe`).
- Register it with `Register`. The registry is internal, so only packages below sax's import path can call it: this
  package's `init` (Docker), or a nested module under `backends/` (Modal's), whose own `go.mod` carries its
  SDK so Modal's SDK stays out of sax's core module. A suite opts into a nested backend with a blank import
  (`import _ "github.com/standardax/sax/backends/modal"`, below); `-sandbox <name>`, `sax.SandboxBackend` or
  `sax.lock` then chooses it. That import is the whole public hook: no other API changes.

**What it must guarantee:** with `StrictEgress`, the agent's only route out is the proxy, and the proxy runs outside
the agent's reach (the agent can't stop it or read its config). A backend that can't promise that declares
`StrictEgress: false` and the runner refuses every case that depends on it (below). Each capability it lacks costs
what the table below lists. The runner reaches a sandbox only through `Instance`.

**What each missing capability costs** (refusals come from `backendRefusals`, before a run and in `validate`, never half-done):

| Lacking | Costs |
|---|---|
| `StrictEgress` | every case: each runs in the strict sandbox, and credentials, guards and vendor spend caps (`VendorUSD`, `Charges`) rely on it; such a backend runs no case |
| `Sidecars` | every case with services, a browser, a simulated person, or an inbox provider that runs one (Mailpit; `inboxRefusals`), refused |
| `SealedSidecars` (sidecars with no way out at all, DNS included) | a browser and a simulated person, whose Chromium and Playwright server run code the agent sends, refused (Docker claims it; Modal doesn't, because its sidecars resolve outside DNS names) |
| `OfflineExec` | nothing is refused, but `Record.Exec` (Check's commands on the snapshots) exits -1 with a note, so every command a Check runs that way fails |
| `ProxyMounts` (host directories the proxy alone reaches, `Spec.ProxyMounts`) | `sax fix` (its cassette and your change's pages) and any run with a replay arm, refused |
| `IsolatedSidecars` (a sidecar's own `User` and `Files`, set before it starts; the agent can't see its processes, environment or files; the agent reaches its ports and it reaches the proxy) | a local MCP server, which runs in a sidecar of its own, refused; `StartSidecars` refuses a sidecar with `User` or `Files`. Docker claims it; Modal doesn't (it doesn't implement `User` or `Files`, its sidecars' separation from the agent's container and their source addresses are unproven, and its proxy has no transparent side to tell a sidecar's traffic by address; `TestModalSidecarIsolationProbe` probes them) |
| `ProcessLimit` (the agent's processes capped, `Resources.PIDs`) | nothing is refused; the run notes that `-agent-resources`' pids doesn't apply. A backend still maps memory and CPUs (`Spec.Resources`, `OfflineSpec.Resources`, and `SidecarSpec.Resources` for one that starts the agent's environment with its sidecars). Docker claims it; Modal doesn't |
| `RootExecer` (optional interface, `Capabilities.RootExec`) | a case with `World.SetupFiles` or `Case.Grade`, refused |
| `AgentAddresser` (optional interface, `AgentAddr`: `AgentAddr(ctx)`, the agent's address on the run's private network) | a local MCP server's sidecar can't be told which peer to take connections from: such a server is refused. Docker has it |
| `SidecarLogger` (`SidecarLogs`) | services' and local MCP servers' logs aren't kept; Docker has it, Modal doesn't |
| `ProxyFileFrom` (optional interface, no flag: `ReadProxyFileFrom(ctx, name, off)`) | nothing: the runner reads `requests.jsonl` whole on every look instead of only what's new; Docker has it |
| `ProcessTracer` (optional interface, `ProcessTrace`: `ProcessTrace(ctx)`, the agent's processes recorded outside its reach) | nothing is refused: the run has no `processes.jsonl`, and what the agent ran is read from the harness's shell text alone. Docker claims it under gVisor with a pod-init config that traces processes ([remote Docker](../run/remote-docker.md#gvisors-process-trace)), through `HostCapabilities`; Modal doesn't |

| Backend | Strict egress | Sidecars | Sealed sidecars | Offline exec | Proxy mounts | Status |
|---|---|---|---|---|---|---|
| `docker` (default; Docker 28 or later through the docker CLI, Docker Desktop 4.39 or later, OrbStack too; Podman isn't supported) | yes: `--internal` network in gateway mode isolated, the proxy in its own container | yes | yes | yes | yes: copied into the proxy's container only, writable ones copied back at Stop | built, the default |
| `modal` (the nested module `backends/modal`) | yes: an outbound policy that blocks every route, the proxy in a sidecar, a self-test at start | yes: in the run's sandbox | no: a sidecar's DNS resolves outside names | yes: `block_network` | yes: copied into the proxy's sidecar, and back at `Stop` | built ([below](#modal)) |

## The process trace

A backend whose sandbox records every process the agent's environment runs, from outside the agent's reach (its
kernel, or the backend's equivalent), implements `sandbox.ProcessTracer`: `ProcessTrace(ctx)` returns a
`proctrace.Trace` (`go doc ./internal/proctrace`), the processes so far and all of them once `Stop` returns, and keeps
working after `Stop`. Its promises:

- **Kept, or the run fails.** A backend that claims it has the trace recording when `Start` returns, or fails
  `Start`: a setup error, never a run judged without its trace. A claim that depends on the host goes through
  `HostCapabler` (above).
- **Out of the agent's reach.** Nothing the agent runs can read, write or feed the trace, and it never holds an
  environment.
- **Built with `proctrace.Builder`**, fed the source's events (`Fork`, `Exec`, `Exit`, `Lost`, `Close`), which
  keys processes by thread group and start time (a reused PID is a new process), keeps the forking parent over
  later reparenting, and applies the trace's bounds: 200,000 events and 32 MiB of text, an argv of 1,024 entries,
  64 KiB each, 256 KiB in all, 4 KiB per path. Past a bound, the trace is incomplete: a program can't hide what it
  ran past one while its trace reads as whole. A source that cuts or drops anything itself says so (`Incomplete`,
  `Lost`).
- **sax's own commands are marked.** Every `Exec` without `ExecOptions.AgentSession` is sax's (Prepare, grading,
  the kills, the notes; what a grading command runs counts as sax's even when it's the agent's code); the harness's
  session sets it. The backend names each such session's root process
  (`Builder.SaxRoot`), and its processes and their descendants are `Sax`.
- **Kills are marked.** Each `KillProcesses` and `Kill` is a `Kill` window (`Builder.Kill`); a SIGKILL inside one, or
  a process still running when the sandbox stopped, is `EndedBy: "sax"`. A process that exited by itself never is.

Docker's, under gVisor with a pod-init config that traces processes, is fed by runsc's remote trace sink: sax holds
the config's socket (one per sax process, behind a lock file), keeps the connection whose first message starts the
agent's container (registered by its ID before `docker start`), checks every later message names that container,
and closes the rest. A traced `Exec` runs its command through a `/bin/sh` shim that prints its PID, the exec
session's root, which gVisor reports neither an exec nor an exit for. For the agent's session it runs the command in
a child, so the command's exit is the kernel's; sax's own commands it execs in place (a command that looks for the
agent's processes finds no shim), their root `Builder.SaxRoot`'s. A root's exit is docker exec's exit code.

After the sandbox stops, the runner converts the trace's times to the run's (the sandbox's clock skew applied),
writes it redacted to the run folder's `processes.jsonl` ([results](../run/results.md#the-process-trace)), reads it
back into the record judging reads, and sets `record.json`'s `process_trace`. A runner test stands a tracing sandbox
in with `sandboxtest.Traced`, embedded beside `sandboxtest.Fake`.

The conformance suite's `ProcessTrace` checks, run when `CapabilitiesOn` claims it: a script's run (its path or
execfn, argv, working directory, the agent's uid, exit code 3) and one its own SIGTERM ended (signal 15, not sax's);
a script run through `bash`, `sh` and `python3`, its ancestry reaching the exec session, and a subshell that never
execs as a process without images; an `Exec` without `AgentSession` marked `Sax`; a traced process's argument in no
file the agent can read, `Config.ProcessTraceEndpoint` absent from its container, and a `processes.jsonl` it writes
feeding nothing; a `sleep` that `KillProcesses` ended marked `EndedBy: "sax"` with its window; and, after `Stop`, the
same processes in a complete trace.

## Modal

`backends/modal` (module `github.com/standardax/sax/backends/modal`, Modal's Go SDK `github.com/modal-labs/modal-client/go`)
runs each run as one Modal sandbox. How to run a suite on it: [running on Modal](../run/modal.md). As built:

- **The agent** runs in the sandbox's main container, the agent's image idle (`sleep infinity`), with an outbound
  policy ending in block-all (not `block_network`, which would cut it off from the proxy's sidecar too). Modal ignores
  an image's `USER`, so every `Exec` runs through `/usr/bin/setpriv --reuid=agent --regid=agent --init-groups
  --no-new-privs --bounding-set=-all`: the agent's user, no capabilities, none a setuid binary can regain. `ExecRoot` is
  root with every capability dropped, as Docker's. The command's environment (the case's, the proxy's variables) is set
  by `/usr/bin/env` after the drop, with Modal's own variables (`MODAL_*`, its Python and pip settings) taken out: the
  exec's own environment, which `setpriv` runs with as root, carries none of the case's, so a `PATH` naming a folder
  the agent writes to, or an `LD_*` variable, can't choose or change what runs as root. The backend's own root
  commands (tar, the CA, `pkill`) run from `/bin/sh` with `PATH=/usr/sbin:/usr/bin:/sbin:/bin`.
- **The proxy** is `sax-proxy`, built for linux/amd64 and copied into a sidecar named `proxy` from the proxy's base
  image, where it runs as `nobody` with no capabilities, listening on its one port. It has no transparent side
  (Docker's DNS and listeners, [the sandbox](../internals/sandbox.md)): Modal mounts main's `/etc/resolv.conf`
  read-only (9p) and its root has no `CAP_SYS_ADMIN` to change that (checked live 2026-12-04, with `unshare -m`
  refused too), so the agent's resolver can't point at the proxy. (Binding 53, 80 and 443 as `nobody` with no
  capability works there: gVisor has no `ip_unprivileged_port_start` and doesn't restrict low ports.) Its config (every real value)
  reaches it in that sidecar's environment (`internal/proxyenv`), in Modal's create request: never on the host's
  disk, never in main. Its egress is open; its guards and scopes decide what goes, as on Docker.
- **The self-test**, before `Start` returns, run as the agent: a direct TCP connection to three public addresses
  and to the cloud metadata address (`169.254.169.254:80`) fails, a DNS lookup of two public names fails, a query for `example.com` sent straight to each `nameserver` in
  main's `/etc/resolv.conf` (Modal's `172.21.0.1`, `1.1.1.1`, `8.8.8.8`) and to 8.8.8.8, over UDP and TCP, resolves
  nothing (no reply, or a reply with no answer and an error: Modal's resolver, which main reaches, answers NXDOMAIN),
  the proxy answers `proxy:<port>` with its plain 404, `getent` resolves the proxy's name (so a broken tool can't
  pass for a blocked network), `dd`, `od` and `tr`, which read the DNS replies, work, and the agent isn't root. The
  proxy's port is a number from 1 to 65535 (`sandbox.ProxyPort`) and reaches each inner shell as an argument. Any failure refuses the run.
- **Files** move as tar over exec, through `WriteTree` and the confined `ExtractTree` Docker's copies use, with stdin
  in 8 MiB writes (Modal fails writes over about 20 MiB): about 8 MB/s each way. The CA goes into the bundle and the
  agent's NSS database before `Start` returns.
- **`ReadProxyFile`** runs `cat` in the proxy's sidecar; `Stop` first ends the agent's processes (`Kill`), so
  nothing it left running makes a request after the copy, then saves every proxy file but the `SecretFiles` to
  `RunDir/proxy/out` (as Docker's Stop does) and copies writable proxy mounts back to the host, then ends the
  sandbox. After a save that failed, a file missing from the run folder reads as that failure, not as one the proxy
  never wrote. **`Kill`** is `pkill -9 -u agent` (it reaches processes that started their own session; Modal's PID 1
  and the entrypoint are root's; `kill -9 -1` as the agent where the image has no `pkill`), repeated until `/proc`
  shows none of the agent's processes left (a zombie counts as gone), with every exec's Modal timeout as the
  backstop; the sandbox, the proxy and the files stay, and later `Exec`s run as usual.
- **Sidecars** (services, Mailpit) start in the run's sandbox before Reset, so `SidecarSpec.Image` (the agent's
  image) is how the backend knows main's image then; `Start` joins that sandbox, and the group's `Stop` ends it. Each
  sidecar has an empty CIDR allowlist (no connection out but DNS), runs as its image's entrypoint does but as root (Modal
  ignores `USER`, so `CapAdd` and `Memory` don't apply), and is reached by the host through exec. The agent reaches
  every port of every sidecar, as on Docker's network. Their DNS resolves outside names: a residual risk for services
  ([guarantees](../guarantees.md#on-modal)), and why a browser and a person are refused.
- **Images** come from `SAX_MODAL_REGISTRY` (default `ghcr.io/standardax`): `sax/<name>:<tag>` is pulled as
  `<registry>/sax-<name>:<tag>`, built for linux/amd64 by `make -C images push`, which scans each image for
  credentials before pushing it (sax's releases leave out the images carrying a proprietary agent CLI, Claude Code's,
  Cursor's and agy's: [running on Modal](../run/modal.md) says how to push your own); other images are pulled as named. A `sax/` image may carry the registry's digest
  (`sax/<name>:<tag>@sha256:<digest>`, as `sax.lock` may pin it): Modal then pulls exactly that image, whatever the
  tag points at now; any other digest form is refused.

The live tests (`go test -tags modal,blindprobe -p 1 ./...` in `backends/modal`) start real sandboxes:
`TestConformanceModal` (the shared conformance suite), `TestModalSandbox`, `TestModalSidecars`, `TestModalOffline` and the blind-environment probe
(`TestAgentCantTellWhatsMeasured`, shared with Docker's through `runner.BlindProbe`).

## Other providers

No other cloud backend is built (each needs an account). Boat, E2B, Daytona and Cloudflare Sandbox document a way
to block egress but the proxy's address, so each could be strict-capable; none is verified until an adapter runs
against it.

## Sidecars

**Sidecars** (`sidecar.go`, `sidecar_more.go`; internal). A backend with
`Capabilities.Sidecars` also implements `SidecarBackend.StartSidecars(ctx, SidecarSpec) (Sidecars, error)`;
`SidecarSpec` carries the run folder, the sidecars and the agent's image (`Image`), for a backend whose sidecars
live inside the agent's sandbox (Modal's);
`Sidecars` has `Exec(ctx, name, argv, opt)` and `Stop(ctx)`, and optionally `SidecarLogger.Logs(ctx, name)`
(services' logs); Docker's has it. A `Sidecar` is `{Name, Image, Env, Args, Health, HealthTimeout, Memory, CapAdd,
User, Files}`: `Name` is its host name on the run's private network (lowercase letters, digits, `-`; not `proxy`),
`CapAdd` gives back capabilities of `SidecarCaps` only (and `SidecarKill`, `KILL`, to a sidecar whose `User` is `0`: a
local MCP server's mcp-host, which signals its server's processes; never a service's), `User` (numeric `uid` or `uid:gid`) replaces the image's
`USER`, and `Files` (`{Host, Path, Mode, UID, GID}`, permission bits only) are host files put in place before its
command starts. `User` and `Files` need `IsolatedSidecars`.
The lifecycle, in the runner (`internal/runner/inboxes.go`):

1. Before Reset (after the credentials are read), the runner starts the run's sidecars through the backend. Docker
   creates the internal network `dev-<id>-int` and runs each as `dev-<id>-sc-<name>` with `--network-alias <name>`,
   `--cap-drop ALL`, `no-new-privileges`, its `Env` passed by name, nothing published on the host, and no egress
   network. Each must pass `Health` (a command run in it until it exits 0) within `HealthTimeout` (default 60s), or
   the run fails before Reset with the last check's output; one that exits fails at once. What started is removed.
2. The sandbox joins that network (`Spec.Sidecars`): the agent and the proxy reach each sidecar by name, and the
   agent reaches nothing else but the proxy.
3. The host reaches a sidecar only through `Sidecars.Exec` (no published ports).
4. Run's deferred teardown removes the sidecars and then the network, after the sandbox and after Cleanup and Judge,
   whether the run ended normally, with an error, a panic or an interrupt (`TestSidecarLifecycle`,
   `TestSidecarHealthTimeout`).

A `Sidecar` may set `Memory` (bytes): Docker runs it with `--memory` and `--memory-swap` at that value. The run's
sidecars (the services, an inbox provider's, the browser's and the person's browser) start together, in one call
and on one network (`startSidecarGroup`), and stop together after the sandbox; Docker starts them side by side, then
waits for their health checks side by side. Docker runs a sidecar's `CapAdd` as `--cap-add` after `--cap-drop ALL`,
its `User` as `--user`, and every sidecar under an init (`--init`), which reaps what its process leaves (a browser's
children re-parented to node). A sidecar with `Files` is `docker create`d, filled with `docker cp` (one tar entry per
file, its mode and owner as given) and only then started.

## What a cloud adapter needs

Any adapter must self-test at start (from inside the agent, a direct connection to a public IP and a lookup of an
unlisted name must fail, and the proxy must answer; Modal's is `selftest.go`), and should point the agent's resolver
at the proxy and turn its transparent side on where the provider lets it (`sandbox.TransparentConfig`,
`sandbox.ResolvConf`, `CheckResolvConf`; Docker's `Start`), use a per-run proxy credential where
the proxy is public, install the CA before `Start` returns, and size `CopyIn`/`CopyOut` for tens of MB. A provider's terms on third-party agents and
TLS-intercepting proxies are unverified for all.
