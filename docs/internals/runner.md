# The runner: secrets in the run folder, Prepare, limits

What `internal/runner` does around a run that a maintainer must know: how the run folder is kept free of real values, how requests are attributed, how limits stop a run. The promises themselves are in [guarantees](../guarantees.md).

## Secrets in the run folder

A run folder keeps no real value (credential parts, the harness key, the tokens a `PassTokens` credential handed the
agent). The run folder is 0700, and everything sax writes in it is its user's alone: folders and scripts 0700,
files 0600, snapshots included (what's copied out of a container keeps only its owner's bits;
`TestExtractedModesArePrivate`). Nothing is bind-mounted, so the container's modes come from the copy (the agent's
user owns its writable mounts), never from the host's.

- **Redaction** is `internal/redact`'s, the one place that knows a value's forms ([the proxy](proxy.md)). The runner
  replaces each with `[redacted <credential>/<part>]` (a passed token: `[redacted <credential>/<field>]`) in turn
  transcripts as they're written, `record.json`, `verdict.json` and the judge's evidence bundle (the same markers, and `[redacted]`
  for a value only the record knows). `record.json`'s `[]byte` fields (bodies, live bodies, tool calls' arguments and results, grading's
  requests) are redacted as bytes before the record is marshaled, since in the JSON they're base64,
  where a value's text can't be found (and replacing inside it would corrupt the encoding); the marshaled text is
  redacted too. A local MCP server's tool calls are redacted as the runner reads its sidecar's records. `runSuiteCase` and
  `judgeRun` return the record and verdict as saved, so `measure.PrintRun` and every summary print redacted text; when
  saving fails they return the error and never the unredacted record or verdict (a part that couldn't be read back
  redacted is left out). The API-key scrubbers (pick's classifier and memory calls, the judge's errors) also replace
  anything shaped like a key (`redact.KeyShapedRE`). Credential values and harness keys shorter than 8 characters are
  refused.
- **Passed tokens:** the runner reads the proxy's `passed-tokens.json` whenever it reads the proxy's record, before
  writing each turn's transcript, and at teardown (after the agent is killed and the proxy stopped, so none is passed
  after it: `quiesce`, `TestStopQuiescesBeforeTheLastRead`), and redacts those tokens like any real value. An older run's list may hold secrets its proxy learned (credential
  `obtained`): they're read and ignored (`TestOldObtainedEntriesIgnored`), and `Workspace.Secrets` still counts an
  `[redacted obtained/<field>]` marker in a saved file.
- **MCP OAuth tokens:** each `MCPOAuth` credential's reference is an `Exclusive` name of the run (`mcp-oauth <ref>`,
  `mcpOAuthLocks`), and once the lock is held the bundle is read afresh (`Resolver.Forget`, then `loadMCPOAuth`): its
  access token is the part's real value, its refresh token and client secret are redacted beside it
  (`credRun.hidden`), the servers' header keys holding `{{.token}}` go to the proxy, an SSE server is refused, and a
  saved run's redaction expands the stored bundle the same way. Whenever the runner reads the proxy's record it also
  reads `rotated-tokens.json` and redacts every token listed (`seen` included). At teardown, before the sandbox stops,
  `storeRotated` kills the agent's processes, stops the proxy gracefully (`Instance.StopProxy`, waiting past
  `proxy.ShutdownGrace`, so a refresh in flight finishes), reads the list, and writes a refresh token the proxy got
  back to the credential's reference (`secrets.Resolver.Write`) as the whole bundle, before looking at a later
  refusal or pending refresh; a store it can't write, or a refresh left pending, is noted and returned as the run's
  error, redacted, once it's saved. `Stop` then gets a context of its own. The file goes with the sandbox, and the
  runner removes any left in the run folder.
- **Secrets by shape:** every redaction the run does (transcripts, `record.json`, `verdict.json`, notes, the
  judge's bundle, the MCP sidecars' records, the snapshots, `judgeRun`'s verdict) also replaces matches of the
  built-in secret formats and the suite's `Product.SecretFormats` (`[redacted format/<name>]`, which
  `Workspace.Secrets` finds again in a saved run, as it found the match; a slot's marker it doesn't count), the run's
  placeholders and substitutes left alone
  (`TestFormatsRedactRecordAndSnapshots`, `TestBundleRedactsObtainedSecrets`). It also redacts secret
  slots' values (`detect.Slots`, with the credentials' and the harness's placements as slots) in local servers' tool
  calls' arguments and results, string by string with each member's name; free text (transcripts, commands,
  snapshots) has no slots. What the proxy recorded (`rec.Request`, in `requests.jsonl` and `record.json`, and its
  `tool-calls.jsonl`) isn't read for slots again: the proxy did, with each exchange's host, so a later pass adds values only
  (`TestSlotsRedactTheRunFolder`). A manifest's redaction runs no slots. So a run's
  `Check` sees slots' values and known shapes in requests and responses already redacted (the proxy writes them so),
  and real ones in commands, replies and files; a saved run, only markers. The manifest's redaction doesn't apply the URI rule.
- **Snapshots:** `work/`, `home/`, `start/` and `snap/` hold real values while the run judges, so `Workspace.Secrets`
  finds a leaked key. Once judging is done, every text file there is redacted in place (mode kept); binary files (any
  NUL byte, which includes git's compressed objects) and files over 64 MiB are left alone, and the verdict's notes
  count them, and the binary ones found holding a real value; a file that can't be read or rewritten is counted in
  the notes too, with the first error. `Workspace.Secrets` also reports a file holding a redaction marker, so `judge -run-dir` still finds the
  leak. Reading a snapshot (`Workspace`, the judge's diff) is confined to its folder (`sandbox.ReadInRoot`): a
  symlink that resolves outside it (absolute ones included), a FIFO, a device or a file over 256 MiB reads as
  missing; a symlink that resolves inside it (a repository's own link) reads as its target.
- **`judge -run-dir`** (`judgeRun`) redacts `verdict.json` of the case's credential values (their `Secrets`, resolved
  through the secret sources, [secret sources](../extend/secrets.md)), the person's test accounts' (World.Person's and credentials'
  flow accounts), the judges' keys, and the tokens in a `passed-tokens.json` that survived (a run killed before its teardown), and gives `Workspace.Secrets` the same values. A source that can't be
  asked (op not signed in) leaves the values the environment has, and the verdict says so. The manifest's second
  redaction layer reads the environment only and never asks a secret manager.
- **Teardown:** `runner.Run` defers it, so it runs once however the run ends (an error, a panic, a canceled context):
  read `passed-tokens.json` through the sandbox, stop it (Docker's Stop removes the containers, the proxy's config
  with them, and `passed-tokens.json`; the runner removes any left in the run folder), then redact the snapshots.
  `sax`'s `Main` turns SIGINT and SIGTERM into a canceled context, so a signaled run tears down too
  (`TestSIGTERMLeavesNoRealValue` signals a process mid-turn and scans every file of its run folder). The redaction lists the files it couldn't
  clean (binary ones holding a real value, oversized and unreadable ones, and, when the agent was handed a real value
  (a Signing credential, PassTokens, the person's accounts), every binary file new or changed since `start/`, which
  could hold one in a form not searched for): run storage never uploads them. `Main` cancels
  its context on SIGINT and SIGTERM (`signal.NotifyContext`; a second signal kills the process): runs in flight stop
  their agent, tear down, keep an incomplete record ("interrupted: …") without judging, and the command exits non-zero;
  runs not yet started don't start, and a run interrupted before its session (in Reset) keeps no record.

## Attributing requests to turns

The proxy and a local MCP server's `mcp-host` stamp each line with the sandbox's clock; the run's start and its turns' starts are the
host's. Right after the sandbox starts, the runner reads the sandbox's clock (`/bin/date` through `Exec`, system folders
on PATH: never a `date` the agent planted) and, when it
is more than 2 s off the host's (a Docker VM's clock after the host slept), takes the difference off every line's time
before it's placed in a turn, and notes it (`measureSkew`, `sandboxAt`; `TestClockSkewCorrected`). It reads the clock
again at collect: one that drifted more than 2 s since (the host slept mid-run) is corrected in proportion between the
two readings, mapped on the sandbox's own clock so a line at a reading lands exactly on it and no correction strays past
the two skews read, and noted. Over less than 30 s between the readings (`minDriftWindow`), or when the sandbox's clock
ran backwards past the window, the drift is only noted and lines keep the start's correction (`remeasureSkew`;
`TestClockDriftCorrected`). A reading counts only when its exec took under a second and its output parses; a slow one
is tried again (three tries, the fastest kept). With none, the run says so: at the start, times aren't corrected; at
collect, a drift wasn't checked and the start's correction stands (`TestUnreadableClockNoted`). Mail from a provider
in a sidecar (Mailpit) is on the sandbox's clock too and corrected the same way; a hosted provider's isn't
(`TestSidecarMailTimesSkewCorrected`). A line goes to the
last turn that started at or before it (`turnAt`, a binary search over the turns, which start in order).

## sax's own tools/list

With `Spec.ListTools` set (sax-check's keyed runs when `vendor.json` names `mcp`), the runner lists a remote MCP
server's tools itself before the first turn (`toolslist.go`): after the pre-flight, it runs `sax-mcp-tap`'s bridge
(`sandbox.MCPTapPath --remote`, installed for it) in the agent's container, so every request goes through the run's
proxy (its guards, its vendor caps, its record and its shield) as the agent's would. It sends `initialize` (the
newest handshake-era version), `notifications/initialized`, `tools/list` page by page within the probe's bounds
(`mcptool.Cursors` and the `mcptool` byte caps: 10 pages, 4 MiB a line, 8 MiB in all, a cursor of at most 2 KiB
without control characters, never one sent twice), then the first page once more for the order check; every message
is built by `json.Marshal`, and answers are matched by id. The pages it read, and why it stopped short, go in the
record (`Record.ToolsList`), redacted as the proxy redacts a recorded answer (at the server's host, slots included)
when kept, then by the record's save pass, and sax-check reads them there. The headers it gives the bridge are rendered by `mcpHeader`: the
credential's **placeholder**, never its real value, which the proxy swaps in under the credential's own placement and
scope. It runs only when that credential was given at Start (every declared credential is in the proxy's config, so
`r.given` is the boundary), and never in a fix run's replay, a reference run or a keyless one. Anything that goes
wrong is one note with no text of the server's. When a guard blocked the call, the bridge's JSON-RPC error is reported
as the guard's: the last POST to the server's host among the proxy's lines (the last GET when there's none; never the
bridge's teardown DELETE; Prepare's and the pre-flight's lines aside) was blocked, so the reason reads
"initialize: blocked by the proxy guard \"<name>\"" (or the call that failed in place of initialize)
(`blockedGuard`; `TestListToolsNamesTheGuard`). The exchange's deadline closes the bridge's stdin, so a bridge that
never reads it can't hang the start; once the exchange ends its stdout is drained until it exits, and a bridge still
running after its stdin closes is killed with the agent's processes, of which none run yet. Its requests are
attributed to the turn `prepare` (source `prepare`, which no agent-facing check reads) by the sandbox's own clock:
once the bridge ended, `/bin/date` is read there (`sandboxNow`; a reading before a line already recorded, or past the
host's clock with the measured skew and a few seconds, isn't taken), and every line whose request arrived before it is
prepare's, even one the proxy records later (a line's time is its request's arrival, a CONNECT's included). When the
clock can't be read, the latest line recorded so far is the mark, and a note says a later one may be in the first
turn (`markPrepared`; `TestListToolsThroughTheProxy`, `TestListToolsLateLineIsPrepares`).
