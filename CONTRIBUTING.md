# Contributing to sax

Thanks for helping. Read [docs/architecture.md](docs/architecture.md) first, then the part of
[docs/internals](docs/internals/README.md) for what you're changing. Report a vulnerability as [SECURITY.md](.github/SECURITY.md)
says, never in a public issue.

## License of contributions

sax is licensed under the [Apache License 2.0](LICENSE). By contributing, you agree that your contribution is
licensed under it too (its section 5), and that you have the right to submit it under that license. Don't submit
code you can't license that way, such as code copied from a project under an incompatible license.

## Set up

- macOS or Linux: sax builds and runs only on them (it uses Unix-only system calls), not on Windows.
- Go 1.27 or later. The module (`go.mod`) has three dependencies, the proxy's decoders for request bodies compressed
  with `br` and `zstd` (`github.com/andybalholm/brotli`, `github.com/klauspost/compress`; Go has neither) and the
  YAML parser config v2 reads `sax.yaml` with (`gopkg.in/yaml.v3`, used only to build a node tree that
  `internal/configv2` validates before any value is read), and takes no other without the maintainers' approval (`TestSaxDependencies`): the Modal backend's SDK lives in its own
  nested module, `backends/modal`. A build of the proxy from a checkout or a release carries them (sax's
  build module and the blind probe's vendor suite require them, with their `go.sum` lines: `saxmod.Checkout`). A
  change to them also needs their lines in `backends/modal/go.work.sum`, which a build through that workspace adds
  without failing: CI's "every module's sums are committed" step fails until they're committed.
- Docker 28 or later (Docker Desktop 4.39 or later), for the Docker-tagged tests and real runs: older
  engines can't create the run's network in gateway mode isolated, and sax refuses them. Build the images the tests need with
  `make -C images proxy-base claude-code` (or `make -C images` for all of them).
- `git` and `/bin/sh`: `go test ./...` uses both.
- To build the images, Docker 23 or later (BuildKit) is enough (real runs and the Docker-tagged tests need 28, above): the images' Makefile builds with `--build-context`, and `make` to run it (the
  offline tests run `make -n` too, to check the images' tags). `make push` and the release workflow use
  `docker buildx build --load`; the `latest-*` targets use `npm` (and `latest-agy` `curl` and `jq`).

## Test

From the repository's root:

```bash
gofmt -l .            # must print nothing
go vet ./...
go test ./...         # offline: no Docker, no keys, no network
```

`.github/workflows/ci.yml` runs on every pull request, on main and nightly, in two tiers. The **fast** jobs (about two
minutes) run gofmt, `go vet` with and without the docker tag,
the API golden, actionlint and `go test -short ./...` in parallel shards. A test may skip under `-short` only for
waiting out real time, saying so in its skip; a test `docs/guarantees.md` names never does
(`TestGuaranteeTestsDontSkipShort`). The **full** jobs run every test under the race detector, govulncheck for
both modules and the Modal backend's module's tests, and build every image to run the Docker tests (failing if
one skips for a missing image).

A merge waits for `merge-gate` on the pull request's exact head, the check `main` requires. It passes once `fast`
has and, when the pull request changes a security-sensitive path, every full job (`full-test`, `full-docker` and
`full-docker-runsc`) has too: on a pull request the full jobs run only then (the `changes` job decides), and they run
on every push to `main`, nightly and before a release. The
security-sensitive paths are the root `go.mod` and `go.sum`, and these directories with everything under them:
`images/`, `backends/`, `.github/workflows/`, `internal/proxy/`, `internal/proxyenv/`, `internal/sandbox/`,
`internal/secrets/`, `internal/redact/`, `internal/netguard/`, `internal/hostnet/`, `internal/mcpauth/`,
`internal/gcp/`, `internal/proctrace/` and `internal/nocall/`. A full job's failure on `main` is a bug to fix all the
same.

The Docker tests carry the `docker` build tag. Run them one package at a time and one test at a time, since each
starts containers:

```bash
go test -tags docker -p 1 -run TestTransparentEgressDocker ./internal/sandbox
go test -tags docker -p 1 ./images     # checks the built images
```

To run them on another machine's daemon, set `DOCKER_HOST` (`ssh://you@bigbox`, or a forwarded socket) and build the
images there first: [remote Docker](docs/run/remote-docker.md). The Modal backend's tests run from `backends/modal`
(`go test ./...`); its live tests need a Modal account ([running on Modal](docs/run/modal.md)).

Every fix comes with a test that fails without it. A known hole a change leaves, or finds and doesn't fix, goes in
the matching "Not covered" list of [guarantees](docs/guarantees.md) in the same pull request. Some tests hold made-up
values shaped like real keys (`sk_live_…`, `ghp_…`, `sk-ant-api03-…`); a secret-scanning alert on one is expected: dismiss it as used in tests. A
new test builds such a value at run time (as `images/secretscan`'s do) so it isn't flagged.

## Rules the code keeps

- **The internal packages never import `sax`.** `go list -deps ./internal/...` must not list
  `github.com/standardax/sax`. The I/O half writes `record.json`; the judging half reads it
  ([docs/architecture.md](docs/architecture.md)).
- **Every exported identifier has a doc comment.** `TestExportedIdentifiersDocumented` checks the public packages and
  the extension points [docs/extend](docs/extend/README.md) names (`internal/sandbox`, `inbox`, `llm`, `lock`,
  `secrets`, `store`, `harness`). A symbol's contract lives in its doc comment; flows that cross packages live in [docs/internals](docs/internals/README.md), each fact in one
  place.
- **Generated files stay generated.** `docs/run/flags.md`, `docs/run/schemas.md` and the size and import list at the end
  of `docs/internals/packages.md` come from `go generate ./...`.
  Edit the source, then regenerate: a test fails when they drift.
- **Guarantees name their tests.** Every promise in [docs/guarantees.md](docs/guarantees.md) names at least one test
  that holds it, and `TestGuaranteesNameRealTests` fails when a named test doesn't exist. A change that weakens a
  promise changes the promise's text in the same pull request; a new promise comes with its test. Changes to the
  proxy, credentials, redaction or the sandbox's egress are security-sensitive: say so in the pull request.
- **The docs are a router.** `TestDocs` checks every relative link and anchor, every API name they use, the commands
  they run, and the word budgets (1,300 for this repository's `README.md`, 1,500 for each section's `README.md`).
  Update the docs and [docs/architecture.md](docs/architecture.md) in the same pull request as the behavior they describe.
- **No private names.** `TestNoPrivateNames` fails on a tracked file holding a path in a macOS home folder. Maintainers
  can also keep a list of names the published files must not hold, outside this repository, and point the test at it
  with `SAX_PRIVATE_NAMES=<file>`; without the variable the test checks home folders only and skips. CI runs it
  without a list, so check names locally before you push: `SAX_PRIVATE_NAMES=<file> go test -run TestNoPrivateNames
  ./internal/repocheck/`. The list's format is in `internal/repocheck/publishable_test.go`.
- **Refuse, never ignore.** What sax can't provide or enforce on a harness or backend is refused before a run and
  reported by `validate`, never silently skipped.

## Images

An image's tag never names two builds. When what an image is built from changes (its Dockerfile, a file it copies,
`images/common`, an npm lockfile, a pinned version or build argument in `images/Makefile`), move its tag in the same
pull request: `IMAGE_REV` for the harness images, else the image's own tag variable, with the default that names it
(the harness's `register.go` under `internal/harness`, `person.go`, `internal/sandbox`). Then run
`go test ./images -run TestImageInputsMoveTheTag -update`, which records the new tag and inputs in `images/inputs.sum`;
without the move that test fails. A harness version moves with its lockfile: `make -C images
lock-<image> <VERSION_VAR>=<version>` (`latest-<image>` does both). Debian packages aren't pinned
([sandbox](docs/internals/sandbox.md)).

## Releasing

A release is a tag on a commit of `main` whose CI (both jobs) passed, and which pins its own binaries, so that
`install-sax-check.sh` in a checkout of the tag installs that release:

1. **The release's own commit.** On main's head, whose CI passed, with go.mod's `toolchain`:
   `go run ./tools/release prepare vX.Y.Z`. It builds the eight binaries (`sax` and, for one release, `sax-check`, its old name, each for darwin and linux, amd64 and arm64) stamped `vX.Y.Z` and that commit (`sax-check -version` prints both; a build at the tag stamps the commit `SAX_REF` pins, the same one, and `BUILDINFO` names it as `source`), then, in a fresh
   worktree of the commit, adds their sums to `skills/sax-setup/release-sums` (`<tag> <sha256> <binary>`) and pins
   every `SAX_REF` of the CI example to the commit, and builds again there with fresh caches. Only when both builds
   give the same sums (the build is reproducible, and neither file is in the binary) does it write the two files
   and commit them. Push that commit to a `release/` branch first (`git push origin HEAD:release/vX.Y.Z`) and wait
   for its `merge-gate`: main takes a commit pushed to it only once that check passed on it. Then push it to main as
   it is, a fast-forward (`git push origin HEAD:main`; never squash or rebase it). If main moved first, start again
   on its new head.
2. Tag sax `vX.Y.Z` on that commit and the Modal backend `backends/modal/vX.Y.Z` with `go run ./tools/release`, which
   pushes nothing. `root` refuses a commit whose `release-sums` doesn't pin `vX.Y.Z`'s eight binaries as the highest
   release (at or above its `min`), or whose files changed since the commit `SAX_REF` pins other than those two. It
   then makes the backend's second commit (its `go.mod` requiring sax `vX.Y.Z`): the procedure, and what
   `release-guard.yml` checks when the backend's tag is pushed, are in [running on Modal](docs/run/modal.md#releasing).
3. **Publish the binaries** right after the tag. At the tag, `go run ./tools/release binaries vX.Y.Z dist -reproduce`
   builds them twice and refuses sums other than the ones the tag pins (`release-images` below does the same on CI).
   Make the `vX.Y.Z` GitHub release with the eight binaries and `SHA256SUMS` in one step. Until they're published,
   `install-sax-check.sh` on main exits 3 (the download fails) and setup builds from source. Then, at the tag, `go run
   ./tools/release published vX.Y.Z` downloads `SHA256SUMS` and all eight binaries and checks each against its pin,
   and `sh skills/sax-setup/install-sax-check.sh .` in a fresh checkout of the tag prints `installed sax-check
   vX.Y.Z`. Never replace a pinned release's assets or move its tag: every install of it would then stop on a
   checksum mismatch. Raise `release-sums`' `min` when the skills come to need a newer release (`TestReleaseSums`
   checks the file's shape).
4. With both tags pushed, start `release-images` by hand on the `vX.Y.Z` tag (Actions, release-images, Run workflow).
   It runs `ci.yml` on the tag's commit first and builds nothing unless that passes; then it builds, scans
   (`images/secretscan`) and pushes every image in `PUBLISH_IMAGES` for linux/amd64 and linux/arm64 to
   `ghcr.io/standardax`: `PUSH_IMAGES` but Claude Code's, Cursor's and agy's, whose CLIs are proprietary and which
   users build (`make -C images claude-code cursor agy`, or `make -C images push REGISTRY=…` for Modal) until a
   license review allows publishing them ([release bar](docs/guarantees.md)). A lookup the registry denies stops the
   release: only not found reads as unpublished. The images' tags are the Makefile's, which moved with their inputs (above), never the
   release's, and each is published once: a tag already in the registry is checked (`tools/imageindex`: both
   platforms, annotated with this repository as its source, which anyone with write access to the package could
   also write: a shape check, not a signature) and reused, never rebuilt, and a new one is made from the
   digests this run pushed. So an image whose inputs changed needs its tag moved, or the release keeps the old build.
   Releases run one at a time; GitHub keeps one waiting, so start a third only once the first has finished. A tag
   pushed without the annotations (by hand, or before this check) fails the check: move its tag. A new package is
   made public once, by a person, in the organization's settings.
5. Fixes go to the latest release only ([SECURITY.md](.github/SECURITY.md)).

## Issues and pull requests

Everything in this repository—issues, pull request descriptions, comments and commit messages—is written for a public
open-source audience. Automated tests (`TestNoPrivateNames`, `TestNoProcessNotes`, `TestNoRealIDs`) check tracked
files only, so apply the same boundary when writing on GitHub:

- **Stand alone for an outside reader.** State the problem and the change in plain words. Do not link to or name
  private repositories, internal issues, internal research notes, or private mirrors or exports.
- **No internal environments or setups.** Do not name internal machines, worktrees, hosting accounts, private helper
  scripts, or private CI or test configuration not tracked here. Report verification using this repository's own
  commands (`gofmt`, `go vet`, `go test`).
- **No internal process labels or review tool names.** Do not include plan numbers, phase numbers, internal note or
  finding codes, review rounds, or internal review tool and persona names. Write design trade-offs and rejected
  review suggestions by their technical substance (what was raised and why it was kept or changed), not which tool or
  review pass raised them.
- **No unpublished third-party results.** Do not include unpublished measurements, pick rates, or vendor-specific
  findings from private runs. Use the made-up example vendors under `examples/` or describe behavior generically
  (documenting a public API's standard protocol or error format is fine).
- **No secrets, real run IDs, or local paths.** Never paste keys, tokens, real session or run UUIDs, or local
  home-directory paths. Report vulnerabilities as [SECURITY.md](.github/SECURITY.md) says, never in a public issue or pull
  request.

Keep each pull request to one change. Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/)
(`fix(proxy): …`, `feat: …`, `docs: …`). In the description, explain why the change is needed, what changed, how it's
tested, any change to the public API (`go doc -all .`) or `Main`'s flags, and whether it touches security-sensitive
paths (the proxy, credentials, redaction, or sandbox egress). CI also checks that the public API is the one recorded
(`testdata/cli-golden/api.txt`), and the whole API each of `checkconfig`, `results` and `scan` reaches, internal types'
fields and tags included (`<package>/testdata/surface.golden`, `go test ./internal/repocheck -run TestSurface -update`); `TestCLIGolden` pins what the command prints and writes (`go test -run TestCLIGolden
-update` rewrites it once a change is intended).
