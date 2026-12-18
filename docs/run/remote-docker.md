# Running on a remote Docker host

Read this to run a suite's cases on another machine's Docker daemon, a bigger box than your laptop, with the default
`docker` backend. sax runs where you start it (the suite's command, the judge, the run folder); only the containers
run on the remote daemon.

## Set up once

1. **Point the docker CLI at the daemon.** Either over ssh, which the CLI handles itself:

   ```
   export DOCKER_HOST=ssh://you@bigbox
   ```

   or through a socket you forward yourself (keep the ssh session open while runs go):

   ```
   ssh -nNT -L "$HOME/bigbox-docker.sock:/var/run/docker.sock" you@bigbox &
   export DOCKER_HOST="unix://$HOME/bigbox-docker.sock"
   ```

   `docker version` should show the remote daemon's version and architecture. A Docker context
   (`docker context use`) works too.

2. **Build the images on that daemon.** A run never builds or pulls the harness images: they must be on the daemon
   that runs them, built for its architecture. With `DOCKER_HOST` set, `make -C images` builds them there (the build
   context goes over the connection; the build itself runs on the remote machine), or run `make` on the machine
   itself. The proxy base, each harness you run, and the browser and fake OAuth server when a case uses them:

   ```
   make -C images proxy-base claude-code codex agy
   ```

   `sax.lock`'s images, or `-image`, name the tags that must be there. Mailpit and services' images are pulled by
   the daemon as usual.

Nothing else changes: `run`, `pick`, `fix` and `validate -live` take the same flags, and the run folder is written on
your machine as with local Docker.

## The runtime and the proxy's image

Two variables, for a local daemon as for a remote one:

- **`SAX_DOCKER_RUNTIME`** names the runtime every container sax makes runs under (a name in the daemon's `runtimes`,
  such as `runsc` for gVisor): the proxy, the agent, each sidecar, an offline command, the kill helper, and the
  image checks of `sax test`'s precheck and `sax config pin`. Each is created with `--runtime <name>`, and each the run keeps
  (all but the kill helper and the image checks, which run once with `--rm`) is read back before it runs anything; a
  daemon that doesn't list the runtime, or a container it put under another, stops the run. Unset,
  sax passes no `--runtime` and the daemon's default applies. Either way, `record.json`'s `sandbox_runtime` says
  which one the run's containers ran under.
- **`SAX_PROXY_IMAGE`** is the image the proxy runs in, in place of `sax/proxy-base:3`, pinned by digest
  (`registry.example/sax/proxy-base:3@sha256:<64 hex digits>`; anything else is refused). The daemon pulls it if it
  doesn't have it, through the docker CLI's usual credentials, before the proxy is created; the proxy's container is
  then created by digest alone with `--pull never`, since the CLI's environment at that point holds the run's real
  credentials. The pull's own docker CLI gets only what it needs (where the daemon and the CLI's config are, and what a
  credential helper reads to find its own), none of sax's environment.

### gVisor

sax runs under gVisor's `runsc` with Docker 28.0 or later. Register it in the daemon's `daemon.json` with the flags
that write a container's files through to the host, which `docker cp` needs (sax refuses a gVisor runtime without
them), then restart the daemon:

```json
{
  "runtimes": {
    "runsc": {
      "path": "/usr/local/bin/runsc",
      "runtimeArgs": ["--overlay2=none", "--file-access=shared", "--file-access-mounts=shared"]
    }
  }
}
```

Then set `SAX_DOCKER_RUNTIME=runsc`, and `SAX_DOCKER_DNS` to resolvers the Docker host's bridges reach, such as
`1.1.1.1,8.8.8.8`: gVisor's containers don't see Docker's embedded DNS, so the proxy asks these alone (it's required
under gVisor). Prefer public resolvers to a cloud's metadata server (`169.254.169.254`), which also answers the cloud
network's private names. On a host whose isolation rests on its firewall (a VM that runs other people's checks), set
`SAX_DOCKER_SELFTEST=1` too: each run then first tries, from the agent's container, a few public addresses, the clouds'
metadata endpoints and each `ip:port` in `SAX_DOCKER_SELFTEST_PRIVATE` (which must be live listeners, such as the
cloud's database), each of which must find no route, and the proxy, which must answer; and from the proxy's
container the same metadata endpoints and private addresses, which must time out or find no route. It refuses to run
otherwise. It samples these addresses; it doesn't prove nothing else is reachable. What differs under gVisor (the process and memory limits stop the whole container, among
others) is in the [guarantees](../guarantees.md#the-sandbox).

### gVisor's process trace

Under gVisor, sax can record every process the agent runs (each program's path, argv and working directory, and how
it exited) from gVisor's own kernel, outside the agent's reach, and keep it in the run folder's `processes.jsonl`
([results](results.md#the-process-trace)). Turn it on with a pod-init config in runsc's `runtimeArgs`
(`"--pod-init-config=/etc/sax-proctrace.json"` beside the flags above), holding:

```json
{
  "trace_session": {
    "name": "Default",
    "ignore_missing": false,
    "points": [
      {"name": "container/start", "context_fields": ["time", "group_id", "container_id"]},
      {"name": "sentry/clone", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "credentials", "parent_thread_group_id", "is_exec_session"]},
      {"name": "sentry/execve", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "credentials", "cwd", "parent_thread_group_id", "is_exec_session"]},
      {"name": "sentry/exit_notify_parent", "context_fields": ["time", "group_id", "thread_group_start_time", "container_id", "parent_thread_group_id"]}
    ],
    "sinks": [
      {"name": "remote", "ignore_setup_error": true,
       "config": {"endpoint": "/run/sax-proctrace/trace.sock", "retries": 8, "backoff": "50us", "backoff_max": "5ms"}}
    ]
  }
}
```

- **The socket's directory** (`/run/sax-proctrace` here) must be owned by the user sax runs as, mode `0700`, below
  directories no other user can write, and the config file readable by it. sax listens on the endpoint; runsc, as root, connects to it as each container starts.
  `ignore_setup_error` lets other containers on the host start while no sax listens.
- **sax runs on the daemon's host,** on Linux: `DOCKER_HOST` unset or `unix:///var/run/docker.sock` (or
  `unix:///run/docker.sock`), and no other context. For a local daemon at another socket, set
  `SAX_PROCESS_TRACE_LOCAL=1`. runsc must run as root (a rootless daemon's connections are refused).
- **One sax process per host traces.** The endpoint is the daemon's, so a second sax process on the host fails its
  runs' starts, saying another holds the socket. `SAX_PROCESS_TRACE=off` runs a sax process untraced.
- **Raise the send buffer.** runsc's sink sends each exec's message (its argv and environment) in one write, with
  the host's default socket buffer: raise `net.core.wmem_default` (and `net.core.wmem_max` with it), such as
  `sysctl -w net.core.wmem_max=4194304 net.core.wmem_default=4194304`. A message that doesn't fit is dropped, and the
  trace says it's incomplete.

With the config in place, each run's start waits (up to 10 seconds) for the agent's container's trace, and fails if
it doesn't arrive. Without it, or when one of the above doesn't hold, runs aren't traced and say why in their notes
("process trace off: …"). gVisor sends each exec's environment over the socket; sax reads past it without keeping
it, and never writes it anywhere.

## Keep the socket from coding agents

On Linux, the local daemon's socket (the `docker` group's) is root on your machine without a password: whoever can
use it can start a container that mounts `/` or your home folder. Don't hand it to a coding agent, including one
that drives sax for you. Run Docker in a local VM that shares no folders with your machine
([local VM](local-vm.md)), or on a remote daemon as above: the agent then holds a socket into that VM or machine,
not yours, so keep nothing there you'd mind it reading. Whoever holds it can also read a run's real keys while the
run lasts (below).

Podman isn't supported. Rootless Podman starts the sandbox and isolates the agent, but real runs fail (copying the
proxy's record out when it stops fails with "device or resource busy", and an agent at its process limit can't be
cleaned up), and its socket can still mount your home folder.

## What crosses the network

- **Build contexts**, when you build the images against the remote daemon.
- **The proxy and the tap**, built on your machine for the daemon's architecture (sax asks the daemon for it), and
  copied into the proxy's and the agent's containers.
- **The proxy's config**, with every credential's real value, in the proxy container's environment, as with local
  Docker: it's never written to a file, here or there, and the agent's container never has it. Whoever can use the
  remote daemon can read it with `docker inspect` while the run lasts, as they can any container's.
- **The agent's files**: the workspace, home and helpers copied in, and the snapshots copied out.
- **The record**: the proxy's files (`requests.jsonl`, `issued.json`…) are read from its container during the run and
  copied to `proxy/out` in the run folder when the sandbox stops (a copy that doesn't finish leaves
  `requests.jsonl.incomplete` and a note in the verdict, never a `requests.jsonl` cut short); the list of real tokens the proxy passed the agent
  (`passed-tokens.json`), and an MCP OAuth credential's refreshed tokens (`rotated-tokens.json`), are read but never
  copied to disk. Offline Exec's commands copy their snapshots in and their
  checks back out.
- **Every exec's input and output**, through the docker CLI, as with a local daemon.

## Differences from local Docker

- Each copy and each read of the proxy's files is a round trip: starting a sandbox takes a few seconds longer over
  ssh than locally (about 5 s against 1.5 s for the sandbox's own test on a home network).
- A run killed with SIGKILL leaves its containers on the remote daemon, labelled `ai.standardax.sax.run=<id>` with
  their owner and deadline, until the next `run`, `pick`, `fix` or `validate -live` on any machine sweeps them: from
  the machine that started them at once (the process is gone), from another once their deadline has passed, and
  those with no deadline once they're 12 hours old. A live run's containers aren't swept, but for the cases
  [guarantees](../guarantees.md#recording-what-a-run-keeps-never-contains) lists (another state folder, a laptop that slept).
- Host paths never reach the daemon: no container mounts a folder of your machine, so the daemon needn't share a
  filesystem, a user or paths with it.
