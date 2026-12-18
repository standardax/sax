# sax.lock, pin and accept

`sax.lock` (JSON, 0644, committed; unknown fields refused; a value shaped like a key is refused on write):

```json
{
  "harnesses": {"claude-code": {"image": "sax/claude-code:2.1.336-r7", "version": "2.1.336 (Claude Code)", "model": "claude-sonnet-5-5"},
                "codex": {"image": "sax/codex:0.173.0-r7", "version": "codex-cli 0.173.0"}},
  "judge": {"model": "claude-opus-5-5"},
  "mcp": {},
  "accepted": [{"case": "docs/plans", "run_id": "…", "source_hash": "sha256:…", "basis": "manifest+source", "date": "2026-12-03"}]
}
```

- **Image digests (Modal):** a harness's `image` may carry the registry's digest,
  `sax/codex:0.173.0-r7@sha256:<64 hex>` (read it with `docker buildx imagetools inspect
  ghcr.io/standardax/sax-codex:0.173.0-r7`, or from your own registry): the Modal backend then pulls exactly that image, never what the tag
  has moved to. Docker runs the local build of the tag, which has no registry digest, so a lock with digests is for
  Modal (`"sandbox": "modal"`).
- **Extension points:** `judge` may also hold `"provider"` (omitted for anthropic) and `"escalate": {"provider",
  "model", "threshold", "on_fail"}`, and the lock `"sandbox"` (omitted for docker) and `"inbox"` (the inbox provider
  spec, omitted for mailpit), all only when chosen: a lock that never chose them doesn't change. `pin` writes them
  from `-judge-provider`, `-judge-escalate…` (`-judge-escalate none` removes the escalation), `-sandbox` and
  `-inbox`; `validate` reports an unknown provider or a threshold not above 0 and at most 1; a new
  provider drops the old provider's model; a provider without a default model needs `-judge-model`. `lockNotes` says
  when a run's judge provider, model or escalation differs.
- **The pick classifier** (`"classifier": {"model", "provider"}`, both optional, the provider omitted for anthropic)
  is written by hand: `pin` keeps it as it is and writes none. `pick`, `pick -reclassify` and `sax test` use it when
  no `-classifier-*` flag chooses (its model only for its own provider), else `llm.DefaultClassifierModel`; the
  `judge` entry never chooses the classifier. `validate` reports an unknown provider, or one that only decides.
- **`pin`** (`pinLock`) runs `docker run --rm --network none <image> <claude|codex|agy|opencode|pi|cursor-agent> --version` (the docker CLI gets a
  minimal environment, no keys; chat, with no CLI, is pinned with no version) for each harness (default: the lock's, else claude-code), and writes the image,
  the first line of the output and the model (flag, else the lock's, else the built-in default; "" for Codex's
  own), and the judge model. A harness's model in the lock is its pick runs' too: a pinned agy runs its pick
  studies on the pinned model, not its cheaper pick default (`pick -model agy=gemini-4-hydrogen-medium` for that,
  or a `-runners` pair, a config's `pick.runners`, which the lock's model never overrides). That `docker run` is local whatever the lock's sandbox: `pin` needs the docker CLI and
  a daemon (`DOCKER_HOST`), which pulls the image if it isn't there, even for a suite that runs only on Modal. It
  runs no image, and needs no Docker, for a harness whose version it's given (`-version <v>`, or
  `harness=version,...`, as the CLI prints it on one line; refused for chat, which has none) or whose image the lock
  already pins with a version, unless `-image` names it again: then `pin -judge-model …`, `-model`, `-sandbox` or
  `-inbox` alone runs nothing. The version is what a run's reported version is compared with ("differs from
  sax.lock"), so a wrong one shows up as that note on every run. It keeps `accepted`, `mcp` and harnesses it didn't pin. `mcp` is reserved
  for MCP servers' pinned tool lists: `pin` writes none yet, so it stays empty.
- **Defaults:** `runOptions.withHarnessDefaults` applies the lock (`applyLock`: image, model, judge model where
  empty), then the built-in defaults (`builtinDefaults`). `validate` and `judge` take the judge's provider and
  model from the lock too (`resolveJudge`: the flag, else the lock's, else the suite's, else the provider's). `runCase` refuses an unreadable lock and adds notes where the run differed from it:
  the image, the version the harness reported (compared by x.y.z), the model (a date suffix such as `-20261101` is the same model; `claude-sonnet-5-5` isn't `claude-sonnet-5`),
  and the judge model when the case has judged assertions (`lockNotes`; not version or model for reference runs).
- **`accept`** (`accept`) prints what changed since the last acceptance (`manifest -diff accepted`'s text; or
  that there's none to compare with), then records a reviewed run (its `record.json` must be the case's,
  complete, and its `verdict.json` passing; when it recorded `suite_rev.case_hash`, that must match the case's hash
  now; and it must pass the case's current Check, judged again as the suite's `judge` does, with the same judge flags,
  rewriting its `verdict.json`) as the case's accepted reference, and writes `sax.manifest.json`
  (JSON, 0644, committed; a value that looks like a key refuses the acceptance before either file is written,
  and a lock that can't be written puts the snapshot back):
  the manifest as `-json` prints it, with this
  case as it is now, every other case as it was last accepted (a case never accepted isn't in it) and the
  suite-level parts and pick studies as they are now, and `suite_rev` the revision it was written at. The lock
  entry replaces an earlier one: the run ID, the date (UTC)
  and `caseHash`: a sha256 over the case's manifest without positions (fields, assertions, dry turns, Grade's
  commands), the source of its literal and every package-level declaration it reaches when the literal is found
  in the suite's source (by ID; file names relative to the suite, so moving code doesn't change it), and the files
  of its Repo, Grading, SetupFiles and skill directories, then of its `Sources` (basis part `sources`: an edit to
  the eval file a case is loaded from makes its acceptance stale). `basis` says which parts it covers. A case with no
  literal of its own (built from config in a loop, `sax.Case{ID: check.ID, …}`, or two literals with its ID) is
  hashed over the code that builds the suite's cases instead, basis `source(suite)`: each package-level
  declaration holding a `sax.NewSuite` or `sax.Cases` call, each case literal without a constant ID and its Drive,
  Check and Grade (in the literal, or assigned to a `sax.Case`), and every declaration they reach. That's coarse
  (an edit to any of it makes every such case's acceptance stale) and safe; the manifest already hashes what the
  config gives each case (wordings, rubrics, repository). `accept` says so when it records one. When the suite's
  source is read, the hash also covers what the suite's package builds from beyond its own declarations (basis part
  `imports`, `depsHash`): the files its `//go:embed` patterns name, and each package of the suite's own module it
  imports, directly or through another such package, whole (its Go and native source files for every platform and
  build tag, without tests, and its embedded files), so an acceptance made on a laptop reads the same on Linux CI.
  When the suite's package has a Go file only some platforms or build tags build (a `_linux.go` or `_darwin.go`
  name, a `//go:build` line, cgo), which declarations a case reaches would depend on the platform, so the hash
  covers every Go file of the package whole instead (basis part `source(files)`): an edit to any of them makes
  every case's acceptance stale. A module `go.mod` replaces with a local directory (`replace example.com/lib =>
  ../lib`) counts as the suite's own; other modules aren't hashed, but the versions `go.mod` names are (basis part
  `modules`: each `require`, indirect ones too, and each `replace` by another version), so upgrading sax or a
  dependency makes the acceptances stale; nor is a nested module hashed; in sax's own module, sax's packages
  aren't either. The hash starts with its own version, so a change to what it covers makes every acceptance stale
  once. Left out by design: the harness's image and model and the judge's model (`validate` notes their drift
  from sax.lock separately). A
  directory that is a symbolic link is hashed through it, and a link below it by its target. Not covered: a method
  the case reaches only through an interface (declarations are followed by name). An acceptance whose basis has grown since (a new import, a new Repo) is stale.
- **`validate -live`:** a case without a Reference but with an accepted run whose hash (over the same basis) still
  matches is verified (`✅ 1/1`, `accepted run …` under its row) with no run; a changed case is unverified
  (`unverified: stale acceptance …`). Neither
  fails the invocation (unverified never did).
- **`validate`** (offline) reports, as findings, a lock that doesn't parse, a harness with no image, and an
  acceptance for a case the suite doesn't have; as warnings, on the docker backend, a harness image not present
  locally (`docker image inspect` of its name and tag, a digest left off, 20 seconds at most) or that docker couldn't
  be asked, and stale acceptances. A digest that isn't `sha256:` and 64 hex digits is a finding.
  Another backend (Modal) pulls its images, so none is looked for locally.
