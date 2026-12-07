# Running on Docker in a local VM

Read this to let a coding agent drive sax on your machine without handing it your machine. On Linux, the local
Docker socket (the `docker` group's) is root on the host without a password: whoever can use it can start a
container that mounts `/` or your home folder. Run Docker in a small VM that shares no folders with your machine
instead, and point the docker CLI at it with `DOCKER_HOST`. Whoever holds that socket is root in the VM, not on your
machine. sax works unchanged: no container mounts a folder of your machine, so the daemon needn't see your files.

The same setup works on macOS, where Docker always runs in a VM but the usual ones share your files by default.

## Set up once

1. **Install [Lima](https://lima-vm.io/docs/installation/).** On Linux it runs QEMU: install it too
   (`qemu-base` on Arch, `qemu-system-x86 qemu-utils` on Debian and Ubuntu) and check that `/dev/kvm` exists and
   you can open it. On macOS, `brew install lima`; it uses Apple's Virtualization framework.

   On Arch, Lima isn't in the official repositories: install it with [mise](https://mise.jdx.dev/)
   (`mise use -g lima` installs it and puts `limactl` on the `PATH` of shells where mise is active;
   `mise install lima` alone only downloads it), or from the AUR (`lima` or `lima-bin`).

   Lima keeps its VMs (disks, sockets, logs) in `LIMA_HOME`, by default `~/.lima`. To keep them elsewhere, set it
   before the first `limactl` command, and in every shell that runs `limactl` after that: one without it looks in
   `~/.lima` and doesn't find the VM.

2. **Start a VM with rootful Docker and no host folders.** `--mount-none` matters: Lima's default mounts your home
   folder read-only into the VM.

   On Linux:

   ```
   limactl start --name=sax --mount-none --cpus=8 --memory=8 template:docker-rootful
   ```

   On macOS, also cut the VM off from your Mac's own services (`localhost`), which only `vz` can do (Lima 2.3 or
   later):

   ```
   limactl start --name=sax --mount-none --cpus=8 --memory=8 \
     --set '.networkOpts.hostLoopback = false' template:docker-rootful
   ```

   The first start downloads an Ubuntu image and installs Docker (under a minute on a home connection). The
   agent's container gets up to 4 CPUs (the VM's, if fewer) and 8 GiB of memory by default
   ([`-agent-resources`](README.md#recipes)), so give the VM more memory for heavy builds.

3. **Point the docker CLI at it,** in the shell (or the agent's environment) that runs sax:

   ```
   export DOCKER_HOST=$(limactl list sax --format 'unix://{{.Dir}}/sock/docker.sock')
   ```

   `docker info` should show the VM's name and CPUs. Lima makes the socket readable by your user only. A Docker
   context (`docker context create lima-sax --docker "host=$DOCKER_HOST"`) works too: it's what
   `template:docker-rootful` suggests when the VM starts (`docker context create lima-sax …`, then
   `docker context use lima-sax`). `docker context use` points the docker CLI at the VM in every shell, not just
   this one; a `DOCKER_HOST` that is set wins over the context.

4. **Build the images in the VM:** `make -C images proxy-base claude-code` (add the harnesses you run), as for any
   daemon ([remote Docker](remote-docker.md#set-up-once)).

Stop the VM with `limactl stop sax` and start it again with `limactl start sax`; the images stay. `limactl delete sax`
removes it.

## What it keeps out, and what it doesn't

- **Your files and root on your machine** stay out of reach of whoever holds the socket: `docker run -v /:/host`
  mounts the VM's disk.
- **The agent under test** is isolated as with any Docker daemon: on an internal network with the proxy as its only
  way out ([the Docker sandbox](../internals/sandbox.md)).
- **On Linux, your machine's `localhost` is reachable from the VM.** QEMU's user networking forwards
  `host.lima.internal` (`192.168.5.2`) to the host's loopback, and Lima can't turn that off with QEMU. A coding agent
  holding the socket can start a container on Docker's default network and reach services you bound to
  `127.0.0.1` (a database, a dev server, a local admin UI). The agent under test can't: its network is internal.
  Keep nothing on localhost you'd mind that agent using, or run sax from a machine where that holds.
- **Your machine's other addresses** (its LAN IP) are reachable from the VM on both platforms, like any machine on
  your network.
- **Run keys:** whoever holds the socket can read a run's real keys with `docker inspect` while the run lasts, as on
  any daemon ([remote Docker](remote-docker.md#what-crosses-the-network)).

## Other VM tools

| Tool | Status |
|---|---|
| Colima | Wraps Lima and sets a Docker context for you; `colima start --mount=none`. Not verified with sax. |
| Docker Desktop | Runs a VM but shares host folders by default (`/Users` on macOS): remove them under Settings → Resources → File sharing before an agent gets the socket. |
| OrbStack | Its Docker VM always mounts your Mac's files (`/mnt/mac`). Not a fit. |
| Podman machine | A VM, but Podman isn't supported ([remote Docker](remote-docker.md#keep-the-socket-from-coding-agents)). |

Checked on Linux (Arch, QEMU 11.1 with KVM) with Lima 2.3.0 and Docker 29.10.1 in the VM. The macOS steps
follow Lima's documented options and weren't run.
