# Running on Modal

Read this to run a suite's cases in [Modal](https://modal.com) sandboxes instead of local Docker: no Docker
daemon needed for the runs, and as many in parallel as your Modal account allows. The backend is the nested module
`backends/modal`; how it's built and what it guarantees are in [sandbox backends](../extend/sandbox-backends.md#modal)
and [guarantees](../guarantees.md#on-modal).

## Set up once

1. **Opt the suite in.** Add a blank import to the suite's command, and require the module at the version of sax
   the suite uses ([versions](#versions)):

   ```go
   import _ "github.com/standardax/sax/backends/modal"
   ```

   ```
   go get github.com/standardax/sax/backends/modal@vX.Y.Z
   ```

   With a checkout of sax instead of a release, replace both: `replace github.com/standardax/sax => ../sax` and
   `replace github.com/standardax/sax/backends/modal => ../sax/backends/modal`.
   `backends/modal/cmd/notes` is the example suite with the import, for trying it.
2. **Give it a Modal token.** `SAX_MODAL_TOKEN_ID` and `SAX_MODAL_TOKEN_SECRET` each hold a secret reference: a
   variable's name (`MY_MODAL_TOKEN_ID`), `op://…` or `gcpsm://…`, resolved on the host only. With neither set,
   Modal's own `MODAL_TOKEN_ID`, `MODAL_TOKEN_SECRET` or `~/.modal.toml` is used. The token never enters a sandbox.
3. **Make the images pullable.** Modal pulls sax's images, built for linux/amd64, from `SAX_MODAL_REGISTRY` (default
   `ghcr.io/standardax`): `sax/codex:0.173.0-r7` becomes `ghcr.io/standardax/sax-codex:0.173.0-r7`.
   `make -C images push` builds, scans and pushes every image a run on Modal uses (the harnesses, `proxy-base`,
   `fake-oauth`); `REGISTRY=…` pushes to your own. sax's releases publish the default registry's images, for
   linux/amd64 and linux/arm64, through `.github/workflows/release-images.yml`, which a maintainer starts by hand on
   a release tag. The packages must be public, or Modal can't pull them. Releases publish `codex`, `opencode`, `pi`,
   `chat`, `proxy-base` and `fake-oauth` only: Claude Code's, Cursor's and agy's images carry their vendors'
   proprietary CLIs and aren't published. To run those on Modal, build and push every image to a registry of your
   own and point sax at it, since one registry serves them all:

   ```
   make -C images push REGISTRY=ghcr.io/<you>
   export SAX_MODAL_REGISTRY=ghcr.io/<you>
   ```

   Images
   that aren't sax's (Mailpit, a service's) are pulled as named. A tag a sax release published is never published
   again with another build; a third party's tag, or one you push yourself, can move. To pull exactly one build,
   pin its registry digest in `sax.lock` ([image digests](lock.md)).

## Versions

The backend is a module of its own (`github.com/standardax/sax/backends/modal`), so Modal's SDK stays out of
sax's core module, and it uses sax's internal packages, so the two move in lockstep: `backends/modal` vX.Y.Z requires
sax vX.Y.Z, and a suite uses the same version of both. Working in the repository, `backends/modal/go.work` builds
the backend against the sax around it; a module that requires the backend ignores that file.

## Releasing

A release is two commits, because the backend's `go.sum` must hold the lines of a sax tag that already exists:

1. **Tag sax.** On the release commit, on a clean tree: `go run ./tools/release root vX.Y.Z` (a tag `vX.Y.Z`,
   signed when git has `user.signingkey`, else annotated; refused unless the commit is on `origin/main` and the
   version is above every `v*` tag), then `git push origin vX.Y.Z`. The release commit is the one
   `go run ./tools/release prepare vX.Y.Z` made and you pushed to main ([CONTRIBUTING.md](../../CONTRIBUTING.md#releasing)):
   `root` refuses unless the CI example's `SAX_REF` (`examples/ci/sax-check.yml`) is a full commit already on main,
   in the release's history, nothing but `skills/sax-setup/release-sums` and the example changed since it, and
   `release-sums` pins `vX.Y.Z`'s four `sax-check` binaries as its highest release.
2. **Tag the backend, one commit later.** `go run ./tools/release modal vX.Y.Z`: in `backends/modal` it runs
   `go mod edit -require=github.com/standardax/sax@vX.Y.Z` and `GOWORK=off go mod tidy` (which fetches sax vX.Y.Z
   and writes its `go.sum` lines; for a private fork, set `GOPRIVATE` to its module path), checks
   the result, commits `backends/modal/go.mod` and `go.sum`, and tags that commit `backends/modal/vX.Y.Z`. Push
   the commit to `release/backends/modal/vX.Y.Z` first and wait for its `merge-gate` (main takes a commit only once
   that check passed on it), then both: `git push origin HEAD:main backends/modal/vX.Y.Z` (the tagged commit must
   be main's: never squash it). If
   the tidy or the check fails, `go.mod` and `go.sum` are put back as they were.

The root module's zip leaves out the nested `backends/modal`, so both commits hold the same sax vX.Y.Z; the tool
refuses a second commit that changed anything outside `backends/modal`, a file moved into it included. It never pushes.

On a pushed `backends/modal/v*` tag, `.github/workflows/release-guard.yml` runs `go run ./tools/release check vX.Y.Z`:
`release-sums` pins `vX.Y.Z`'s binaries, nothing but the pins and `backends/modal` changed since the commit `SAX_REF`
pins, `go.mod` requires sax vX.Y.Z (never the `v0.0.0` placeholder) and has no `replace`, `go.sum` holds sax vX.Y.Z's
lines, nothing outside `backends/modal` changed since `vX.Y.Z`, and the module builds without the workspace from its
`go.mod` and `go.sum` alone (what `go install …/backends/modal/cmd/…@vX.Y.Z` needs), and `cmd/sax-proxy` builds
from a module requiring sax vX.Y.Z with the `go.sum` lines sax writes (what a `sax` installed from the
release builds before its agent runs). If it fails, delete the tag
before anyone fetches it, fix, and tag again. In every pull request, `TestGoModRequiresAReleasedSax` checks the
same of the committed `go.mod` and `go.sum`; until sax's first release `go.mod` requires `v0.0.0`, which CI allows
with `SAX_MODAL_UNRELEASED=1` (drop it once the first release's second commit is on main). The release images
(`release-images.yml`) are started by hand on the `vX.Y.Z` tag, as above.

## Run

```
go run ./cmd/notes test -suite-dir ../../examples/notes -case use/create-note -sandbox modal -harness codex -n 1 -run-dir runs/modal-first
```

`-harness codex` runs on a published image; the default harness, Claude Code, needs your own registry (step 3).

`-sandbox modal`, `sax.SandboxBackend("modal")` or `sax.lock` (`pin -sandbox modal`) chooses it; everything else
(flags, the run folder, reports) is as on Docker. `pin` itself still reads each harness's version with a local
`docker run` of its image ([sax.lock](lock.md)), so pinning needs the docker CLI and a daemon even for Modal. A run's sandbox starts in about 10–15 seconds and ends with the run.

| Variable | Default | |
|---|---|---|
| `SAX_MODAL_REGISTRY` | `ghcr.io/standardax` | where sax's images are pulled from |
| `SAX_MODAL_APP` | `sandboxes` | the Modal app the sandboxes belong to |
| `SAX_MODAL_TIMEOUT` | `2h` | a sandbox's longest life (1m to 24h): ends one a crashed host left; a run whose own deadline is later gets until then, at most 24h |
| `SAX_MODAL_CPU`, `SAX_MODAL_MEMORY_MIB` | `1`, `4096` | the agent container's request (at most `-agent-resources`' limits) |

## What differs from Docker

- **Limits:** `-agent-resources`' memory and CPUs are the sandbox's hard limits (Modal's `MemoryLimitMiB` and
  `CPULimit`), as on Docker, and without the flag so are Docker's defaults (8 GiB, 4 CPUs): a
  `SAX_MODAL_MEMORY_MIB` or `SAX_MODAL_CPU` above them is cut to them unless `-agent-resources` raises them
  (`none` sets no limit). Processes aren't capped on Modal: the run notes that `pids` doesn't apply, and
  `validate -sandbox modal` warns. Nor is storage (`disk=`): the run notes that too.

- **Refused:** a case with a browser (`World.Browser`) or a simulated person: Modal's sidecars aren't sealed (their
  DNS resolves outside names), and those two run code the agent sends. A case with a local MCP server (`Cmd`): it
  runs in a container of its own, out of the agent's reach, which Modal's sidecars can't yet be shown to keep (give
  the server a URL, or run the case on Docker). `validate -sandbox modal` lists them.
- **No transparent egress:** on Docker a client that ignores the proxy variables (undici's own `Agent`, httpx with
  `trust_env=False`, a Go transport without `Proxy`) still goes through the proxy, because the agent's resolver is
  the proxy. Modal mounts the agent's `/etc/resolv.conf` read-only, so there such a client finds no name and fails
  (never bypassing the proxy), and `World.Ports` changes nothing. Measure a vendor whose SDK ignores the proxy
  variables on Docker.
- **Proxy mounts** (`fix`'s cassette) are copied into the proxy's sidecar at start and back at the end, not shared
  live: a run reads the cassette as it was when it started, and what it records lands when it ends.
- **The agent can tell it's on Modal** (its hostname is `modal`, `/etc/resolv.conf` says so), never that sax measures
  it ([guarantees](../guarantees.md#the-agents-blindness)).
- **Cost:** about $0.06 of Modal time for a 15-minute run at the defaults (Modal's prices, read 2026-12-03), on top
  of the agent's and judge's spend.
  A host that dies mid-run leaves its sandbox until `SAX_MODAL_TIMEOUT`; `modal.Sweep` (or Modal's dashboard) ends
  every sandbox the backend started in the app from this host and user, and no other (a colleague's runs in a shared
  app go on); `modal.SweepAll` ends every one the backend started there, whoever started it.
