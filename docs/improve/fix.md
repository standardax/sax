# fix in detail

The recipes and the stopping rule are in [improve](README.md). This is every detail.

`fix` runs one case against the **live** surface and against **your change**: pages served in place of
live ones (`-pages <url-prefix>=<dir>`, repeatable), shims over an API's answers (`-shim <file>`, repeatable), package
versions (`-package`, repeatable), agent skills (`-skill <dir>`, repeatable) and files placed in the agent's environment
(`-files <host-path>=<dest>`, repeatable: a CLI wrapper, an `AGENTS.md`), in your change's arm only (a `-package`'s released
version goes in the live runs, [below](#packages)). The agent's reads of the vendor's pages are recorded once and replayed identically to both arms. It's
`internal/measure`'s `Fix` with thin wiring in `internal/cli/fix.go`; the cassette and overlays are `internal/proxy`'s
(`replay.go`), the shims its `shim.go`, reached through `runner.Spec.Replay` and the sandbox's proxy mounts.

## The cassette

**The cassette** (`-cassette`, default `<run-dir>/cassette`, 0700): a folder of files, one per recorded response,
named by a hash of its key, mounted read-write into the proxy's container only (`/sax/mnt/cassette`); the agent never
sees it. What's recorded: `GET` and `HEAD` requests to the **vendor's hosts and your change's** (the product's
`Domains`, its docs root's host, and each `-pages` prefix's and `-pages-url` origin's host; a host covers its
subdomains, a domain with a path only that path) that aren't harness traffic, are outside every credential's scope
and token URL (whichever source may use it) and every keyless credential's, aren't to a local service (a loopback, private or link-local address, `localhost`, a single-label name,
`.local`, `.internal`, `.localhost`, or `replay.services`) and aren't to a package registry (`proxy.DefaultRegistries`:
npm, Yarn, PyPI and its files host, the Go module proxy and checksum database, crates.io, RubyGems, Maven Central,
Gradle plugins, Packagist, NuGet, Debian, Ubuntu and Alpine mirrors). Everything else is live and never stored: a
third party's page, and a request catcher or other endpoint the agent made, so a webhook delivered to it is seen.
Within one run, a page is served from the cassette once: the same key read again (the agent polling a job's status
page, say) is live and not stored, in the recording run and in both arms (a read with `Range` doesn't count). Guards apply first: a
blocked request is never served from anywhere. A page served from the cassette or a `-pages` folder isn't charged
against the vendor cap; a miss fetched live is.

- **Key:** method, canonical URL (lowercase scheme and host, the default port dropped, the escaped path, the query
  sorted by key) and an Accept class (`markdown` for `text/markdown`/`text/x-markdown`, `json` for `application/json`
  or `+json`, else `default`). Other headers are ignored.
- **Recording a miss:** the outgoing request loses `If-None-Match`, `If-Modified-Since`, `If-Match`,
  `If-Unmodified-Since`, `If-Range`, `Range` and `Accept-Encoding`, so a body-less 304 or a slice is never stored. The
  response is stored decoded (up to 32 MiB), redacted like the record, without `Content-Encoding`,
  `Transfer-Encoding`, `Content-Length`, `Set-Cookie`, hop-by-hop headers and those its `Connection` names; `Vary` is
  kept for diagnostics. A 5xx, a 304 or 206, a 408, 425 or 429, a response with `Retry-After`, an oversized or
  undecodable response goes to the agent live and isn't stored, and so does a stream (server-sent events, NDJSON, or a
response of unknown length that isn't a document: text, JSON, XML or JavaScript), as it streams. Writes take the folder's
  `.lock` (`flock`, shared by every proxy on the same cassette) and the first entry stored for a key wins: a later
  run's miss of the same key is served the stored one, so both arms see the same page. An entry is linked into place,
  never renamed over another, so the first stays even where the lock doesn't reach every proxy (a pair's two runs at
  once in two gVisor sandboxes): two runs that miss the same page at once both fetch it live, and each is served the
  entry stored first. The agent gets the miss as
  replay would serve it, the stored copy redacted like the record (a docs page's example password reads
  `[redacted …]` in a fix run, on the miss as on every hit, so both arms see one page); if the cassette can't be written, it gets the live response as it came (logged), and a later
  run misses again.
- **Replay:** a hit is served with `Content-Length` recomputed; a single satisfiable `Range` on a 200 gets a 206 slice
  (`Content-Range`), an unsatisfiable one a 416; a `HEAD` gets headers only, from the recorded `GET` of the same page
when no `HEAD` was recorded. Redirects are recorded and replayed hop
  by hop, each with its `Location`. With `-strict-replay`, a miss after the recording run is a 504
  `upstream_timeout` ("timed out connecting to <host>") and nothing goes out for it; reads the cassette doesn't
  serve (off its hosts, or a page read again) are live, as API calls are.

## Packages

`-package npm:<name>@<version or tarball>` or `pip:<name>@<version or wheel or sdist>` (a scoped npm
name keeps its `@`: `npm:@acme/sdk@6.1.0`). What follows the last `@` is a file when it holds a `/` or ends in
`.tgz`, `.tar.gz`, `.whl`, `.zip` or `.tar.bz2` (it must exist), else a version or tag (letters, digits, `.`, `_`,
`+`, `-`). In your change's arm, after Prepare and before the start snapshot (so the change isn't the agent's), each is
installed in order in the agent's working folder, as the agent's user: `npm install --no-audit
--no-fund <name>@<version>` (saved to `package.json`, as a release would be) or `python3 -m pip install
--disable-pip-version-check --no-input <name>==<version>` (the Python first on the agent's PATH); a file is copied
first to `/opt/packages/<i>/<file name>` (root's, readable) and installed from there, so a saved `package.json` names
that path. A pip file is installed with `--force-reinstall --no-deps` (so a patched wheel replaces the release Prepare
installed at the same version, and nothing else is reinstalled), then once more without them, for any dependency it
adds (`TestPipArchiveReplacesSameVersionDocker`). Its requests are Prepare's. An install that fails fails the
run (its output's last 2 KB, redacted, in the error), which stops fix; the run's notes list each package installed.
This is for a fix that lives in the vendor's SDK itself (an error's wording, a default), which no shim reaches. An
agent that installs the package again by name gets the registry's version, not your change's.

**Both sides get the package.** The live runs (the recording run and every baseline) install each package's released
version the same way, at the same point, so the pair differs only in the version: otherwise `better` could mean "it was
already installed". Before anything runs, sax asks the public registry from this machine for the latest release (npm's
`dist-tags` `latest`, PyPI's `info.version`, which skips prereleases) and pins it for every run, whether your change is a
version or a file; the plan prints both, and `fix.json`'s `packages[].released` keeps the live one. `-live-package
npm:<name>@<version>` (or `pip:`) names it instead, with no lookup: a backport line (`5.3.1` against `5.3.0`, not the
latest major), or a package the public registry doesn't have (a private registry); a tag is refused there. An npm tag
your change names (`next`) is pinned to the version it points at then, so neither side moves mid-fix. The live runs'
records list the package as `-live-package` in `candidates`, so `accept` refuses them (sax installed it, not the agent).
Refused before anything runs: a package named twice, a lookup that fails (exit 2, naming both flags), a tag the registry doesn't have, your
change's version equal to the live one (npm's without a leading `v`; pip's as PEP 440 compares `3.4` and `3.4.0`), a
`-live-package` no `-package` names (pip names compared as PyPI normalizes them) or that names a file. **`-no-live-package`** starts the live runs without the
packages, as a case that tests whether agents find the package at all wants: no lookup, `manifest.no_live_package` in
`fix.json`, and a note (shown as a warning in the result) that a better result may only mean the package was there for
your change.

## Skills

`-skill <dir>`, a folder holding `SKILL.md`, named by the folder (lowercase letters, digits and `-`), is
installed like a `World.Skills` skill in your change's arm's `~/.claude/skills/<name>/`, which Claude Code, OpenCode, Pi and Cursor load (fix
refuses it on every other harness); a name `World.Skills` or another `-skill` already has is refused.

## Files

`-files <host-path>=<dest>` places a folder's contents (or one file) at `dest` in your change's arm's agent
environment as it starts, before Prepare, so they're part of the starting workspace (`start/`), not the agent's edits.
`dest` is under `/work`, `/home/agent` or `/usr/local/overrides/bin`. The last is for executables: root's, mode 0755,
read-only to the agent, and first on its PATH (in login shells too, through `/etc/profile.d`; after sax's own
`/opt/sax/bin` in a reference run and in grading, so sax's helpers can't be shadowed), so a wrapper there runs
in place of the CLI of the same name. The PATH entry is there only when your change puts files there; with a custom
`-image` whose PATH isn't Debian's, set `World.Env`'s `PATH`, which the folder goes before. Refused before anything
runs: any other destination, `..`, a symlink, FIFO, socket or device, a `.git` folder or file (or a destination
inside one), a file over 32 MiB, two files
for one path, and a file holding a value shaped like a key; at the run, before the sandbox starts, a file holding one
of the run's real values (any encoding the redactor knows) or of one of the product's `SecretFormats`, one replacing a
file the harness's setup put in the home, and one landing on the run's own mounts. Files never reach the proxy's
container. fix.json's manifest lists each file with its hash, and the frozen-cases rule counts the folder (a lone file's
folder) as your change's folder. A walkthrough with a CLI wrapper is in [a CLI wrapper as your change](cli-wrapper.md).

## Page overlays

Under a prefix (the longest first, then shorter ones that also cover the path), the proxy serves your change's file in place of the live page,
after guards and before the cassette: the path below the prefix, unescaped and cleaned, resolved inside the folder
with `os.Root` (no `..`, absolute path or symlink leaves it); a path ending in `/`, or naming a folder, gets
`index.html` or `index.md`. A path no covering overlay has a file for falls through to the cassette (the live page). The type is
`text/markdown` for `.md`/`.markdown`/`.mdx`, `text/plain` for `.txt`, else `mime.TypeByExtension`, else sniffed. Each
folder is mounted read-only into the proxy only (`/sax/mnt/pages/<i>`).

**A public preview (`-pages-url <origin>=<preview>`)** stands for a built folder when the docs are deployed to a
preview: the agent's reads under the origin (a GET or HEAD outside every credential's scope, as above) are fetched
live from the same path under the preview, with the same query (`proxy.URLOverlay`, after `-pages`' files and before
the cassette; a path below the prefix holding `..` or an encoded `/` isn't previewed, so it can't leave the
preview's prefix). The record keeps the origin's URL, with `replay` `"overlay"`; nothing from the preview is stored in the
cassette; a redirect to the preview is told back as the origin, so the agent's next read goes through the overlay.
The preview is dialed through the proxy's filter like any upstream, so only a public address is reached. `fix` (and
`run`) refuse, before anything runs and with exit 2, a preview on this machine or a private network: by address
(loopback, RFC 1918, link-local, unspecified), by name (`localhost`, `*.localhost`, `host.docker.internal`, `.local`,
`.internal`, a single label) or after resolving it: `-pages-url: http://localhost:3000 is on this machine, and runs
can't reach it (the sandbox's proxy only reaches public addresses). Build the docs to static files and pass the folder
instead: -pages https://docs.vendor.com=./out. Or deploy a public preview and pass its URL`. A preview has no folder,
so the frozen-cases rule doesn't apply to it; the manifest lists it (`page_urls`).

## Shims

A shim file is a JSON array (unknown fields refused) of

```json
{"name": "ground-levels",
 "match": {"method": "POST", "pattern": {"host": "api.sandbox.acmeprint.example", "path": "/print-job-cost-calculations/"},
           "status": 400, "body_contains": "No shipping option found for GROUND", "request_body_contains": "\"GROUND\"",
           "request_header": {"name": "Acme-Version", "contains": "2019"}},
 "respond": {"status": 400, "body": "text", "body_json": <JSON>, "body_template": "text/template",
             "headers": {"X-Name": "value"}}}
```

`match.request_header` matches a header of the request as the agent sent it (placeholders, never real values): the
name in any case present and, with `contains`, one of its values holding that text (an old API version, a client's
user agent). `respond`'s fields are optional: the status defaults to the live one; `body` (text), `body_json` or
`body_template` (one of them) replaces the body, none keeps the live one; `headers` are set over the live ones, the
live `Content-Type` staying unless one is given. `body_template` is a Go `text/template` rendered for each response
it replaces: `{{.LiveBody}}` is the live body, decoded (so a shim can keep the vendor's text and add to it),
`{{.Request "line_items.0.pod_package_id"}}` a value in the request's body as the agent sent it (the path language
of `Body.Get`; text as it is, any other value as JSON), `{{.RequestJSON "path"}}` the value as JSON, and `json` a
function giving its argument as JSON (`{{json .LiveBody}}`, inside a JSON body). A path the request's body lacks,
or a rendered body over 1 MiB, fails the render; a shim whose render fails serves the live response untouched, the
request's `shim_error` says why, and the run's notes repeat it (`shim <name>: the body template failed, …`). **Refused** (`proxy.CheckShims`, before a run and in the proxy's config): a `match.method` that
isn't one literal method (empty, `*`, a list or `CONNECT`), a pattern whose host isn't literal or isn't inside a
declared credential's scope, a missing `match.status` (it's required: a shim matches one live status) or one that's
2xx (it would change a 2xx response) or 101, a `respond.status` that's 2xx (a live failure turned into a 2xx), headers the proxy computes
(`Content-Length`, `Content-Encoding`, `Transfer-Encoding`, `Connection`, `Set-Cookie`), invalid JSON, a body
given twice, a template that doesn't parse, and a `request_header` without a name. They hook
into the response after token substitution and skip token URLs, harness traffic, 101s and anything out of scope; a
blocked request never reaches them, and they never rewrite a request. Method, pattern and status are checked before
the body is read; then `request_body_contains` (in the request's first 32 MiB, decoded) and `request_header` against the
request as the agent sent it (placeholders, not real values), and the live body decoded up to `max_body` for `body_contains`; a body that matches no shim is restored
untouched, compressed bytes included. On a hit, the live status, headers and body are redacted and kept in the
record; the response gets the new status, body and headers, without `Content-Encoding` and `Transfer-Encoding`, with
`Content-Length` recomputed.

## Record fields

**Record fields** (`rec.Request`): `replay` is `"hit"`, `"miss"`, `"overlay"` or `"shimmed"` ("" outside fix);
`live_status`, `live_resp_header` and `live_resp_body` are the response a shim replaced, redacted; `status`,
`resp_header` and `resp_body` are what the agent got; `shim_error` is why a matching shim's template didn't render. The runner's notes add `replay: <n> hit, <n> miss, …` and a
`replay miss: <method> <url> (fetched live and added to the cassette)` line per miss (`(answered 504
(-strict-replay))` with it). **The judge's bundle (`internal/bundle`, a rubric's files section included) never shows
`replay`, `shim_error` or the Live fields**, so judges can't tell the arms apart (`TestBundleIsBlindToReplay`,
`TestRubricFilesAreBlindToReplay`).

## The run

1. **Refusals:** no change (none of `-pages`, `-pages-url`, `-shim`, `-package`, `-skill`, `-files`); a `-files`
   the section above refuses; a `-pages-url` preview
   on this machine or a private network (above); `-n` under 1; a `-package` or
   `-skill` that can't be installed (above); a `-package` whose released version can't be read, or matches your change's
   (above); `-no-live-package` or `-live-package` without `-package`, or both; a `-run-dir` already holding `record`, `baseline`, `candidate` or
   `fix.json`; a shim `CheckShims` refuses; a prefix that isn't an http(s) URL; a missing folder; a sandbox backend
   without `ProxyMounts`; and the frozen-cases rule: git shows uncommitted (untracked included) or branch changes (since the
   merge base with `-base`, default `main`, else `master`) in both the suite's folder and your change's folder (a
   `-pages` folder, a `-skill` folder, a `-files` folder, or the folder of a `-package` or `-files` file). When the suite's folder isn't in a git
   repository (or, with the suite changed, your change's folder isn't), the check can't be made: fix says so before
   it starts (`note: the frozen-cases check was skipped: …`) and keeps it in fix.json's `notes`.
2. **The estimate**, printed before anything runs: what a run is expected to cost (the median `CostUSD` of like runs
   of the case, harness and model under `-history`, else a typical run at the model's price, never above
   `Limits.USD`; `Limits.USD` for a model with no price; else "unknown") and what all `1 + 2n` runs would then cost
   (`expected: $X if all 41 runs are made`; fix stops sooner once the e-value reaches 20). fix.json's `estimate` has
   both, and `worst_case_usd`, every run at `Limits.USD`. The manifest is printed too. When the expected cost is
   over `-max-usd` (or the suite's `Budget`, the lower), or unknown under it, fix stops here, exit 3, with nothing run and no
   folder claimed (with `-estimate-only`, exit 0), unless `-yes` (or a person answers yes on a terminal): [refused for cost](../run/running.md#refused-for-cost).
   `-max-usd` also stops the runs once they've spent it.
3. **The recording pass:** one live run (`<run-dir>/record/0`), misses allowed, fills the cassette. A recording run
   that can't be made, or is incomplete (its cassette may lack what it didn't reach), stops fix with an error.
4. **Pairs:** live (`baseline/<i>`) and your change (`candidate/<i>`) **at the same time**, so neither goes first
   (what a first run leaves behind, a warm cache, objects in the test account, a rate limit used up, would otherwise
   count for or against your change), and a fix takes about half as long; one pair at a time, the next only once both runs of
   the last have ended, under the scheduler's spend gate (the suite's `Budget`, each run's `Limits.USD`), the same
   wording for both runs of a pair (`-wording`, else rotated by `i`). The two runs share the test account and the
   product's key while they run: a case whose runs can't (its `Reset` empties the account, or sweeps what other runs
   made: [per-run vendor state](../author/vendor-state.md)) names its resources `Exclusive`. A case whose runs never
   overlap (it names `Exclusive` resources, or uses a stored MCP OAuth token: the runner's locks), and any fix given
   `-serial-pairs` (which a config's `limits.parallel` of 1 passes), runs each pair's two runs one after the other
   instead, the first chosen at random for each pair, so neither side goes first by rule either; the plan
   line says which (`each pair's baseline and candidate at once`, or `… one at a time in a random order (…)`), and
   `fix.json` records it (`pairs_ran`: `together` or `one_at_a_time`; each pair's `ran`: `together`, `live_first` or
   `change_first`). Under a budget, a run is expected to cost the estimate until fix has made a complete, priced run,
   then the average of those; a pair starts only when what's left covers twice that, else fix stops (`a pair of runs
   (baseline and candidate) is expected to cost …`) rather than start a pair it would drop; under a vendor budget,
   likewise, only when what's left of it covers twice what its runs have spent on the product on average. Run at once, each of a
   pair's runs is capped at half of what the pair was given (at most its `Limits.USD`), and so is its share of a
   vendor budget, and the spend of both counts; run one at a time, the second gets what's left after the first, as
   any run does.
   A run a case limit stopped (`Stopped` "turn limit", "timeout" or "usd limit") counts as a failure, not an
   incomplete run: the agent needed more than the case allows, which your change may change (an agent that stops to
   ask runs past a one-turn case). A run the spend limit stopped after every deciding requirement held keeps its
   verdict instead (`cut_after_pass`; [results](../run/results.md#a-runs-outcome-cost-and-stop)): a pass, or a
   failure when it broke a never check before the stop, so a pair whose arm passed before the stop counts that arm
   as a pass, unless a fault of the test's own (below) voids the stop as it voids any failure. A pair with another incomplete side (stopped by "suite budget" or "vendor budget", a run sax
   couldn't observe) or a failed-to-run side is dropped, both its runs left out of both arms' rates (so the arms compare the
   same pairs, on the same wordings); run at once, both runs are made either way; run one at a time, an incomplete first run's partner
   isn't run (the pair is dropped whatever it would do), whichever side went first. A run that settles **void** (the test's own fault, not the agent's: the vendor rate-limited the shared key,
   a guard blocked a request, the stand-in key wasn't swapped, a stale replay, the vendor spend cap, the sandbox,
   a killed process, sax itself or the config; [states](../check/output.md)) decides nothing either: its pair is
   dropped the same way (run one at a time, a void first run's partner isn't run). Each arm is counted as `sax test` counts it: a run
   that settles `fail` is a failure even when its checks held (the agent asked for the key it was given, or never
   made a call with it), while a run that's only `not_graded` (nothing proved the task) passes or fails on the case's
   own checks, as both arms meet the same checks. A run that can't be made stops fix, and so does a vendor spend ledger that can't be written (recorded in
   `selection.json`'s stops, as a spend cap's). A run whose
   partner never ran (a stop between a pair's runs made one at a time; the partner listed without its folder) is
   listed as `unpaired` and left out of both arms' rates. Making
   `<run-dir>/record` claims the folder, so a second fix started on it at once is refused. After each pair,
   the paired Beta-Binomial mixture e-value on discordant pairs, `E = 2^m / ((m+1) · C(m, W))` (W pairs only your
   change passed, L only live, m = W + L), decides: fix stops once E ≥ 20, or after `-n` pairs. Stopping at
   E ≥ 20 keeps the false-positive rate at or under 5% however often it's checked (all wins stops at the 8th pair).
5. **The report and `fix.json`** (0600; `report <fix-dir>` prints the report again, `-json` the file): both arms' pass rates over complete runs with Wilson 95% intervals (marked
   descriptive when fix stopped early), the difference (your change minus live) with a Newcombe-Wilson 95% interval,
   the wins, losses, e-value and `p = min(1, 1/E)`, the pairs dropped as void (`void_pairs`, and `void_reasons`: the
   pairs by what made a run void, the live run's when both were; each void run's `void` in `pairs[]`), each assertion's rate and each metric by arm, every miss URL after
   the recording run, every pair's runs, outcome and how it ran (`ran`; `pairs_ran` for the fix), the recording run's
   replay counts, the cost, and the manifest.
   The printed report starts with **What changed** (`changes` in `fix.json`, `measure.AssertionDelta`): Passed, then
   each assertion whose rate moved, live then your change, as `baseline k/n → candidate k/n` (the text prints no points or intervals;
   `fix.json` keeps the difference and its Newcombe-Wilson interval, and `settled` and `p_adjusted`: Fisher's exact
   test of the row, Holm-adjusted over the `changes_compared` rows with runs in both arms, settled at 5%, so a
   chance difference among many rows isn't called; descriptive only, reading the pairs as independent runs; no
   direction word: fix's verdict is its paired e-value, below), with a count of the unchanged; then a checklist like `report`'s (columns `Baseline`, live, and
   `Candidate`, your change, the same sections, rows and short names), then the pairs' outcomes (the dropped ones with
   how many were void and why: `12 dropped (9 void: 6 rate limit, 3 guard)`; when fix didn't settle and at least half
   the pairs it ran were dropped, a line says so: not settled then says nothing about the change), the difference in passes
   (`Difference: Passed 2/10 → 9/10`), the e-value, the misses, and the `Cost:` and `Sample:` footer. The manifest holds
   the cassette's folder, each overlay and skill with every file's SHA-256 (`pages`, `skills`), every shim whole, and
   each package (`packages`: `manager`, `name`, `version` or `file`, a file's `sha256`, and `released`, the live runs'
   version; `no_live_package` with `-no-live-package`), and each preview
   (`page_urls`). Your change's arm's records list its inputs (`candidates`), so `accept` refuses them.
   `direction` says fix's verdict in a word: `better` or `worse` once the e-value reached 20 (by the wins against
   the losses), `not_testable` when `candidate_pages.not_testable` is set (whatever the e-value), else `not_settled`.
6. **Partial saves.** After the recording run and after every pair (every run, when a pair's runs are made one at a
   time), fix saves `fix.partial.json` beside
   where `fix.json` will be (written whole: a file beside it, then a rename): what `fix.json` would hold so far, with
   `"partial": true`, the pairs finished, each run whose partner hasn't run listed as `unpaired`, the wins,
   losses, e-value, both arms, the difference, `candidate_pages`, `direction` and the stop, if any (`stopped` is empty
   while none has). `fix.json` is written only once fix ends (its presence says the fix finished, a cap's or an
   interruption's stop included), and `fix.partial.json` is removed then. A fix killed before it ends leaves
   `fix.partial.json` and no `fix.json`: `report <fix-dir>` prints it, marked partial with the pairs finished.

## Did your change's pages reach the runs?

The proxy serves your change's pages, so only a read that passes through it can see them: a fetch tool that runs in the
sandbox (Claude Code's WebFetch), the browser, or a process (curl, a script). Every harness's web search, and Codex's
fetch, run on the model provider's side and read the live pages. With `-pages` or `-pages-url`, fix.json's
`candidate_pages` says, over your change's runs of the counted pairs (`runs`), on the pages' `hosts`:

- `fetched`: the runs that got one of your change's pages from the proxy (a request with `replay` `"overlay"`);
- `exposed`: those runs' pairs compared apart (`pairs`, `baseline_passed`, `candidate_passed`, `wins`, `losses`), what
  the pages did where they were read. The report prints both (`Candidate pages (docs.acme.example) fetched through
  sax's proxy: 7 of 16 candidate runs on Codex`, `In those 7 pairs: Passed 2/7 → 4/7`);
- `web_tools`: the runs whose own provider-side web tools touched the hosts, each run's evidence in its pair's
  `candidate.web_tools` (up to 5, `search "<query>"` or `fetch <url>`): a `site:` operator on a host or the domain
  it's under, a result on a host, a result labelled only with the hosts' domain (agy's), or a provider-side fetch on a
  host.
- `not_testable`: set when no counted run of your change fetched one of its pages and the change is pages only (no
  `-shim`, `-package`, `-skill` or `-files`). The comparison then measured noise: the report says `Not testable:` with
  the reason under the pairs' line, and the e-value line says it isn't about the pages. fix still exits as before (a
  result, not a failure). Beside other inputs of your change it's a `note` instead. To get a testable proof, make the
  pages reachable: a case or wording that leads the agent to the page, or a harness whose reads go through
  the proxy.

`report <fix-dir>` reads `candidate_pages` from a fix.json written before it was counted, from your change's runs'
records (`-json` still prints the file as written).

Known limits: server-side web search doesn't pass through the proxy, so fix can't test the pick or the finding of
new pages; a page your change adds is reached only by a URL the agent already has.
