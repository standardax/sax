# Running cases

How `run` chooses cases, repeats them, spends and refuses. Every flag is in [flags](flags.md); results are read
from [the run folder](results.md).

`<suite> -version` prints the sax version and commit the suite was built with, and exits 0, as `sax -version`
does for `sax`.

## Defaults and the cost estimate

The judge's provider flags are `-judge-provider <anthropic|openai|openai-decisions|jev|gemini|gemini-decisions>`,
`-judge-escalate <provider>[:<model>][,threshold=<above 0, at most 1>][,on-fail]` (it replaces sax.lock's and the suite's escalation whole; `none` turns it off) and
`-judge-escalate-key-env <ref>`; a `-judge-key-env` (and `-harness-key-env`) may be a secret reference. `-sandbox`, `-inbox`, `-store` and `-locks` choose
the sandbox backend, the inbox provider, run storage and where `Exclusive` is held. All are in [extend](../extend/README.md).

`run` and `pick` print a cost estimate before anything runs, as `fix` does. `run`'s
(`measure.PrintRunEstimate`): the most runs (cases × harnesses × `-n`), each case and harness priced
at the median `CostUSD` of its priced runs on that harness (and `-model`, when given) under `-history`, else the
case's `Limits.USD`, else unknown (listed), and the suite's `Budget`, which stops the runs. History's `CostUSD`
includes judging; `Limits.USD` caps only the agent's turns, so a case priced at it leaves out its judging
(`JudgeUSD`: judged assertions and `Session.PersonaReply`). `pick`'s, per study:
the runs its cells may make (MinRuns each when their picks agree, MaxRuns at most), priced at the median `cost_usd`
of the study's runs on that harness, mode and model under `-history`, else unknown, and its caps (`MaxUSD`, the suite's
`Budget`).

## Refused for cost

`run`, `fix` and `pick` print an estimate, what their runs are expected to cost, and refuse to start when it's over
the cap: `-max-usd`, or the suite's `Budget` when that's lower (with neither, nothing is refused): they print
`refused: the estimate, about $X, is over -max-usd $Y; nothing was run …` and exit 3, before any folder is claimed or
sandbox started. `-max-usd 0` lets nothing paid run, `-yes` or not (`refused: -max-usd 0 lets nothing paid run …`).
Otherwise `-yes` starts anyway. `-estimate-only` prints the estimate and exits 0 without running anything, cap or
none, and needs no `-run-dir` (`run`, `fix` and `pick` alike). On a terminal (stdin and stderr both) the person is
asked `Start anyway? [y/N]` instead; without one nothing waits for an answer, so an agent always gets the exit code.

Each run is priced at what it's expected to cost: the median of like runs in the history (the case's, on the same
harness and model, keyless or not as this one, complete, priced and not stopped by a budget's share; `-history`, and
for `run` the run folder's own earlier runs), else a typical task run at its model's price (`priced from a typical
run at the model's price`), never above the case's `Limits.USD`; a model with no price counts at `Limits.USD`. `run`'s
figure is that times `-n` for every case and harness; `fix`'s is `1 + 2n` runs (fix stops sooner once the e-value
reaches 20); `pick`'s is every cell's `MaxRuns`, from the history, else a typical run of its mode (a memory baseline:
its one call at its most) with a typical classification. The worst case, every run at its `Limits.USD`, isn't the
estimate: fix.json's `estimate.worst_case_usd` has it for `fix`. A part that can't be priced (a model with no price and
no `Limits.USD`, or a classifier with no price) can't be checked, so under a cap it's refused (`refused: part of the
estimate is unknown …`, exit 3), whatever else bounds the runs: run a model sax prices, set `Limits.USD`, pass
`-history`, or `-yes` (`measure.CostCheck`).

The cap also stops the runs as they spend: `-max-usd` lowers the suite's `Budget` for the command, so no run starts once
the runs' spend reaches it, runs at once share what's left, and a run of `run` or `fix` starts only on a share that
covers what it's expected to cost (as a pick run's does). Each run's spend is checked after each turn, and the proxy
refuses the harness's model calls once what it metered of them reaches the run's share (Cursor's, which it doesn't
meter, aside), so a run in flight can pass its share by its last turn, by the calls in flight then (at most 4), and by
its judging after it; with `-parallel`, each run in flight can.

`-plan <file>` (created with `-plan-usd`) caps `run`, `fix` and `pick` at what's left of one number for several
commands, and refuses what the person must decide (a model with no price, a model, judge or classifier the plan
wasn't approved for, a live key, a changed suite or price table): [a plan's cap](../check/spend.md#a-plans-cap).

## A trial run with your change

`run -case <id>` takes `fix`'s change flags (`-pages`, `-pages-url`, `-shim`, `-package`, `-skill`, `-files`; the shared
`candidateArgs`, checked against the case as `fix` checks them) for a cheap smoke test before a paid `fix`: one run
(or `-n`) with your change alone, live, with no cassette. A selection with a change is refused (they're tried on
one case). The record lists each input (`candidates`: its flag, its value with paths made absolute, and the SHA-256
of its file or folder), so the run isn't mistaken for one of the live product: `report` marks such runs
(`Candidates: 1 of 3 runs made with candidate inputs …`, `candidate_runs` in `-json`), `accept` refuses them, and a
the arm of `fix` that runs your change records them too. `-pages-url <origin>=<preview>` fetches the agent's reads under the origin
from a public preview at the same path ([fix in detail](../improve/fix.md#page-overlays)).

`-judge-model`, `-image` and `-model` default to `sax.lock`'s (in `-suite-dir`), else the built-in defaults (the harnesses table in [harnesses](harnesses.md)).
The judge's provider and escalation, and the sandbox backend, default to `sax.lock`'s, else the suite's options
(`JudgeWith`, `EscalateJudge`, `SandboxBackend`), else Anthropic, none and Docker.

## Keyless runs

`run -keyless` gives the agent every credential as a placeholder the proxy never swaps: the vendor answers
unauthenticated, with its own 401 or 403, and each credential's scope gets 5 of the agent's requests per run (later
ones refused and recorded as refused, `keyless request cap`). It takes a case or `-n` and several harnesses like any
run; pair it with the case's keyless wording (`-wording keyless`) and keep its runs in their own folder. The record's
`keyless` and a note say what reached the scope. Refused with candidate inputs, and for a case with no credential, a
`Signing` one, or the person's flows ([keyless runs](../author/keyless.md)).

## Selecting cases

A selection is `-label k=v`, `-tag t` and `-page p` (each repeatable) and `-changed <base>` (`measure.Selection`,
`Suite.Choose`). Repeating a kind widens (OR): any `-tag` value, any `-page` value, and for each label key any of its
values (`-label suite=smoke -label suite=deep`). Kinds narrow (AND): a case matches every kind given, each label key
counting as its own kind, and `-changed`. A `-label`, `-tag` or `-page` value no case of the suite matches is a
warning on standard error ("warning: -tag nope matches no case"), not an error; the other values still select.
`run -all` selects every case of the suite (a `Skip` case is still skipped), and stands alone: with `-case` or another
selection flag it's refused. `list` and `manifest` show every case without a selection, so they have no `-all`.
`-changed` reads, in the repository holding `-suite-dir` (`list` takes `-suite-dir` too) or `-repo <dir>`, found with
`git rev-parse --show-toplevel`, `git diff --name-only <base>...HEAD`, `git diff --name-only HEAD` and untracked files
(`git ls-files --others --exclude-standard --full-name`), every path relative to the repository's root, wherever
the command runs. A case is selected when one of its `Pages` is affected (a changed file maps to it through
`PageSources`, or the file's path is the page's: equal, or ending in `/<page>`) or one of its `Sources` changed.
`Case.Sources` are paths relative to the suite's package directory, files or directories (any file under it), turned
into paths from the repository's root; one outside the repository is never selected by a change. Pages are normalized
before comparing: a URL under `Product.Docs` becomes its path below the docs root (as does a path starting with the
docs root's own path), any other URL `host/path`; `.md`, `.mdx`, `.html`, a trailing `/index`, the query and slashes
are dropped. `run` with a selection runs each case in turn in `<run-dir>/<case ID with / as _>` (two IDs that would share
a folder, `a/b` and `a_b`, are refused before anything runs, and `validate` names them) and prints a summary,
grouped by the `-group` label's value. Skipped cases (`Case.Skip`) are listed with their reason and never run
(`run -case` refuses one); `validate` still validates them. `list` prints `id<TAB>summary`, and
`<TAB>(skipped: reason)` for skipped cases.

`Case.Sources` also join `accept`'s hash (`caseHash`: every file under each, path and content; the basis gains
`sources`), and the manifest lists them under `sources`, apart from `pages`. `validate` finds a source that's empty,
absolute or missing from the suite's package directory (`sourceFindings`).

`validate` warns (`warning: pick …`, never a finding) about a pick study that tells the agent what's measured
(`pickLeakWarnings`): a prompt naming the product. A mention is a domain from `Product.Domains` (its host, case-insensitive, without `www.`), the name,
`Product.Vendor` or an alias as a whole word (case-insensitive; an `Ambiguous` name and vendor only as written).

## Repeated runs (`run -n`, several harnesses, parallel)

`run` repeats when `-n` is given at all (even `-n 1`: `Plan.Nest`, from `explicitN`), with several
`-harness` values (`claude-code,codex`), or with `-parallel` > 1 (`Plan.Repeats`), for `-case` or a selection; otherwise
it behaves as before: a plain `run -case x -run-dir d` writes the run into `d` itself, as scripts expect. Each case and harness (a
cell) runs in `<run-dir>/<case ID with / as _>/<harness>/<i>`; `i` continues after the numbered folders already
there (`nextIndex`), so a second invocation adds runs and never overwrites, and the run index (wording rotation) is
`i`. `-model`, `-image` and `-harness-key-env` take one value for a single harness, or `harness=value,...`
(`perHarness`; a bare value with several harnesses is refused). The judge's key defaults to the harness key for
an Anthropic judge of Claude Code, else to the judge provider's own variable (`ANTHROPIC_API_KEY` for Anthropic's): a
Codex or agy key never goes to another provider.

- **Fixed:** `-n N` runs per cell.
- **Parallel:** `-parallel P` (default 1) runs at most P runs at once (each is a sandbox: two containers and two
  networks). The scheduler (`internal/measure/sched.go`) is shared with pick studies: a `jobSource` offers jobs, a `spendGate`
  admits them. A job whose cap has no headroom left while runs in flight hold it (a case's vendor budget, a pick
  study's `MaxUSD`) is set aside until a run ends, and jobs that don't count toward that cap start meanwhile. The
  proxy binary is built once per process (`proxyBuilds`).
- **Budget:** the suite's `Budget` holds across every run of the invocation. A run starting gets as its cap
  (`budgetLeft`) the smaller of its case's `Limits.USD` and an equal share of what's left (budget − spent − what runs
  in flight hold, divided by the free slots), and holds that until it ends, so runs in flight can't together be
  given more than the budget (with one slot, a run gets all that's left, as before). Once the spend reaches the
  budget, or with a budget a run's spend is unknown (a Codex turn had no price), no new run starts; the rest are
  `NOT RUN` and the invocation exits 3 (1 when a run's spend was unknown or another run failed: [exit codes](README.md#exit-codes)). Without a budget, unpriced runs are counted as $0 and the summary says how many.
- **Output:** with a selection or repeats, the cases that won't run first (`SKIPPED`), then a line per run as it
  ends (`PASSED`, `FAILED`, `INCOMPLETE`, `ERROR`; `REFUSED` and `NOT RUN` cases in place), then the checklist
  ([reports](reports.md)) over this invocation's runs (blocks grouped by `-group`), and the spend;
  a selection ends with its tally (`k of n passed`, and how many were incomplete, couldn't be made, didn't run, were
  skipped or refused). `run -case` prints its one run in full: each assertion by the checklist's name (`PASS`,
  `FAIL`, `UNDC` undecided, `n/a`; a failed one's full description under it), metrics and notes, as `judge` does. Exit 1 when a run couldn't be made (an error, incomplete for a reason other than its
  case's limits or a budget); exit 3 when a budget alone stopped runs or left them unmade, every spend known; failed
  runs are results, not errors
  ([exit codes](README.md#exit-codes)).

## Refused cases

What this build can't provide or enforce is refused before a run (`supported`) and reported by offline `validate` as a
finding per case (`unsupportedFindings`), never silently ignored: a
simulated person and the `AuthCode` and `DeviceCode` flows against anything but sax's fake OAuth server (an MCP
server's credential included; [the simulated person](../author/worlds.md#a-simulated-person-authorization-code-device-code-sign-up)), and guard conditions (`When`, `WhenParam`, `WhenHeader`, `WhenArg`) the proxy can't evaluate
(`compileGuard`: [guard conditions](../author/guards-and-spending.md#guard-conditions-in-detail)). `proxyGuards`, which compiles the guards for the runner when the sandbox
starts, refuses the same guards. `TestEveryFieldIsClassified` lists every field of `World`, `Guard`, `Limits`,
`Credential` and `Case` as supported or refused, and fails on a new one until it's classified;
`TestRefusedConditionsNeverReachTheProxy` covers the refused matchers. `World.Inboxes` is supported, and refused
when the chosen inbox provider can't serve it (`inboxRefusals`: [inbox providers](../extend/inboxes.md)). What a harness can't give
its agent is refused for that harness (`supportedFor(c, harness)`; `validate` per harness, `harnessFindings`): the
chat harness's list is in [harnesses](harnesses.md#what-it-refuses).

`Credential.Live` cases need `-allow-live` ([credentials](../author/credentials.md#live-credentials)). `validate` also
reports `Limits.VendorUSD`, `Limits.CaseVendorUSD` or `Limits.GradeVendorUSD` without `Charges` (or negative),
`GradeVendorUSD` on a case without `Grade`, a charge without a pattern,
with a negative cost or priced more than one way (`PerItem`, `PerBody`, `PerResponse`), and bad templates.

## Exclusive

`Case.Exclusive` is enforced: a run takes a lock file per name in the user's cache folder's `sax/exclusive/` (on
macOS `~/Library/Caches/sax/exclusive/`, on Linux `$XDG_CACHE_HOME` or `~/.cache`; a folder another user owns or may
write to is refused) (`flock`, Unix hosts only)
from before Reset until after its teardown, waiting while another run of this user on this machine, in this
invocation or another, holds it, and saying so once on stderr (`sax: waiting for Exclusive "<name>", held by another
sax process (pid N)`; the holder writes its process ID in the lock file). A waiting run holds its scheduler slot.
Two invocations sharing a `-run-dir` don't wait for each other: each run takes its own folder's lock, refused at once
if another holds it, and the folder's vendor ledger counts both. With `-locks gs://bucket/prefix` (the suite
linking `integrations/gcp`) the names
are leases in the bucket instead, respected by every host that shares it ([storage](../extend/storage.md)). With `-locks exec:///path/to/hook`, a command of yours holds them
([a lock hook](../extend/storage.md#a-lock-hook)). A run
whose lease another host takes over (this one stalled past the lease's minute) is stopped at once: it isn't judged,
Cleanup still runs, and its record's `incomplete` and the error say it "lost its lock".

A sandbox backend without a capability a case needs refuses the case the same way (`backendRefusals`, [sandbox backends](../extend/sandbox-backends.md)); `validate` reports it per case for the suite's backend (`-sandbox`, else sax.lock's, else
`SandboxBackend`'s, else docker), and Docker refuses nothing more.

## Authorizing with an MCP server (`mcp-auth`)

`mcp-auth -out <reference> [flags] <mcp-server-url>` signs sax in to a real remote MCP server once, in your browser,
and stores the token where `-out` says: `op://vault/item/field`, `gcpsm://project/name`, or a file outside every git
working tree (an absolute path or `file:///path`, written 0600). Run it by hand on your machine: it refuses to run
inside a run, and `run` never starts it. A case then gives the server an `MCPOAuth` credential naming the reference
([credentials](../author/credentials.md#a-real-mcp-servers-oauth-token-mcp-auth)); runs refresh the token in the proxy
and store a rotated refresh token back. Run `mcp-auth` again when a run says so: the token expired with no refresh
token, the server refused a refresh, or a rotated refresh token couldn't be stored.

`-scope` asks for a scope (default: those the server's metadata lists); `-client-id` names a client the server knows
(its ID, or the https URL of a client ID metadata document you host) instead of registering one, with
`-client-secret-env <reference>` for a confidential client's secret; `-no-browser` prints the URL without opening the
browser; `-timeout` (default `2m0s`) bounds the wait. The flags are in [flags](flags.md#mcp-auth).
The URL is on stderr and on the browser launcher's command line, so on a shared machine other users can see it
(`ps`); PKCE means a code they get can't be redeemed without sax's verifier.
