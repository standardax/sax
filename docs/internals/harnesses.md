# The harness drivers

How each harness is driven and how its output becomes the record's events. To add a harness, read [extend/harnesses.md](../extend/harnesses.md) first; to choose one for a run, [run/harnesses.md](../run/harnesses.md).

Every driver reads its harness's output a line at a time through `internal/harness/lineio`, each line at most 32 MiB
(`lineio.MaxLine`; a longer one is cut, ended with a newline so the next event isn't glued to it, so it no longer
parses, and skipped like any bad line), as the chat harness reads its MCP servers' messages; the turn's transcript
kept for the run folder is at most 64 MiB (`lineio.MaxTranscript`, kept by a `lineio.Transcript`), every line still parsed, and the run's notes say
when a line or the transcript was cut. Codex's rollout files for a thread are read under 64 MiB together
(`RolloutCap`). A command's output kept in an `ExecResult` is at most 64 MiB each of stdout and stderr
(`sandbox.ExecOutputCap`, held in a `sandbox.CapBuffer` by Docker's and Modal's exec, offline commands and the
person's tee of a turn's output; `Truncated` says it was cut, and Grade notes it), so nothing the agent writes makes
the host hold it all.

Each harness is one package under `internal/harness/<name>`: its driver, and its `register.go`, which registers its
`Def` in `internal/harness`'s registry (`internal/harness/builtin` links them all). The `Def` is everything sax
knows about the harness: its defaults, key, hosts and state, its traits (`harness.Of`), and what it does for a run
(`WriteHome`, `WriteMCP`, `NewSession`). Its session is the driver's own `Session`, whose `Turn` gives a
`harness.TurnResult`: the driver's parser fills an unexported `turn` (the `TurnResult` and the driver's own
accounting), whose `result` gives the turn its usage and notes once the turn ends. The runner applies every harness's
turn notes alike (`noteTurn`: the cut note first, then the notes in order, each once-only one the first time). Each harness runs the conformance suite
(`harnesstest.Run`, its `TestHarnessContract`).

What every driver does alike is in `internal/harness/common`, one copy for all: running a turn's command and
reading its output line by line as it arrives, kept as received and cut where it's too long (`RunTurn`), the
CLI's version read once per session (`Version`), a turn's usage from a running total (`UsageDelta`), a path under `/work` recorded
relative to it, cleaned (`/work` itself is `.`; any other absolute path stays absolute: `RelPath`), a command line
split into words (`SplitArgs`), the URLs in a search's output (`URLsIn`), the price of a `provider/model`
(`LookupPrice`), and the tail of a failed command's output (`Tail`).

## Where each harness reads its key

The agent's shell doesn't see the harness's key or its variable (guarantees.md, "The agent's blindness"): `env` in it
would steer a pick toward the harness's own provider. A driver says how its harness reads the key (`Def.WriteKey`,
`Def.KeyOnCommandLine` or `Def.KeyInEnv`, exactly one; `harnesstest` checks it), and the runner puts the variable in
the agent's environment only for `KeyInEnv`, noting it in the run. `WriteKey` runs after the credentials are loaded
(the placeholder is made there) and writes 0600 files (`Files.WriteSecret`): Claude Code's `~/.claude/api-key`, read
by `apiKeyHelper` (`/bin/cat`) in `~/.claude/settings.json`; Codex's `~/.codex/auth.json` (what `codex login
--with-api-key` writes); OpenCode's `~/.local/share/opencode/auth.json` and Pi's `~/.pi/agent/auth.json`, by
provider, or a compatible provider's `apiKey` literal in their configuration. Cursor takes `--api-key` on its command
line; agy reads only `GEMINI_API_KEY`.

Where the key goes: only into its CLI's calls (`Def.KeyCalls`, a provider's `Calls`, a compatible provider's from its
base URL: `harness.CompatibleCalls`), each a method, a host of the key's scope and an exact path (or one `{param}`
segment), as recorded from the CLIs' runs; the proxy refuses any other request carrying the key's placeholder
(guarantees.md, "The harness's model key"). Claude Code: `POST /v1/messages` and `/v1/messages/count_tokens`, and
its own `POST /api/event_logging/v2/batch`, `POST /api/claude_code/metrics`, `GET
/api/claude_code/organizations/metrics_enabled`, `GET /api/claude_cli/bootstrap`, `GET /api/claude_code/settings`,
`GET /api/claude_code/policy_limits`, `GET /api/claude_code_penguin_mode` and `POST /api/eval/{key}` (none bills;
kept so it behaves as for a user with a key). The providers of OpenCode and Pi: Anthropic's two Messages calls,
OpenAI's `POST /v1/responses` and `/v1/chat/completions`, OpenRouter's `POST /api/v1/chat/completions`, Fireworks'
`/inference/v1/chat/completions` and its Messages API (`/inference/v1/messages`), Together's and Baseten's `POST
/v1/chat/completions`; a compatible provider's `base/chat/completions` and `base/responses` (OpenAI's API) or
`base/messages` and `base/messages/count_tokens`, or the same under `base/v1` (Anthropic's). Codex, agy and Cursor are in their sections. A new
harness, provider or CLI version that sends the key somewhere new needs its call added (`TestHarnessKeyCalls`).

## How web searches and page reads are recorded

Every driver turns the agent's own web tools into record events: a web search is a `rec.Search` (record.json's
`searches`), a page read a `rec.Fetch` (`fetches`). Searches that run at the model's vendor never appear as
requests. Where each driver reads them: Claude Code's `WebSearch` and `WebFetch` (its section below); Codex's
`web_search` items, replaced by the fuller events of its rollout (`rollout.go`); agy's `search_web` and
`read_url_content`; OpenCode's `webfetch` (and `websearch`, when it's on); Cursor's `webSearchToolCall` (and its X search)
and `webFetchToolCall`. Pi has no web tool (its agent reads pages
with commands) and the chat harness none; the proxy records the requests either way.

## The Claude Code driver (`internal/harness/claudecode`)

The driver's Go API (`New`, `Session.Turn` giving a `harness.TurnResult`, `Parse`, `ErrNoResult`, `common.TurnError`, `Events`) is in `go doc -all ./internal/harness/claudecode`.

It runs `claude -p --output-format stream-json --verbose --dangerously-skip-permissions --model <model>` (plus
`--disallowedTools=WebSearch` with `NoWebSearch`, and `--resume <id>` after the first turn) in `/work` (or `SessionEnv.WorkDir`'s directory: `/work/<Folder>` for a `World.RepoGit`) through `Sandbox.Exec`, with the message on stdin, and parses the
stream. `--dangerously-skip-permissions` is acceptable only because the sandbox is the boundary.

Mapping: Bash → `rec.Command` (Line, Argv split simply with quotes, Output = the tool result text, ExitCode from
its leading `Exit code N` line, which is stripped, else 1 when `is_error`, else 0, and -1 when its result never came; TopLevel true; IDs unique
across the session). Write/Edit/MultiEdit/NotebookEdit → `rec.Edit` only when the result isn't an error, Path as
the agent gave it (absolute, e.g. `/work/x.js`), Op `create` when `tool_use_result.type` is `create`,
`originalFile` is null, or the text says "File created successfully", else `modify`; an edit whose result never
arrived is recorded as `modify`. WebFetch → `rec.Fetch` (Status from `tool_use_result.code`, else 200, or 0 on
error). WebSearch → `rec.Search` (Results from `tool_use_result.results[].content[].url`, else `"url"`s in the
text; Text = the answer the agent read, without its `Web search results for query:` header and `Links: [...]` line,
capped at `rec.TextCap` (8 KiB) and redacted with the record; Domains = the results' hosts, lowercased, without
`www.`). Skill → `rec.Skill` (Name = `input.skill`, Args = `input.args`; listed at the call: Claude Code's bundled
skills, such as `claude-api`, are loaded this way). Read → `rec.Read` (Path = `file_path`, or `notebook_path`, as
the agent gave it). The turn's cost is the result's `total_cost_usd`, which already includes Anthropic's web search fee
(a model's `costUSD` is its tokens plus $0.01 for each of its `webSearchRequests`, `TestReportedCostIncludesWebSearches`),
so nothing is added for searches. Usage: the `result`'s `modelUsage`, every model's tokens summed (the main model's and the one
WebSearch runs on), is the conversation's running total across `--resume` (checked on a two-turn run: the second
result's `modelUsage` is the first's plus its own, while its `usage` is the turn's own, main model only), so a turn's
Usage is the total less the previous turn's (the total as it is, if it's below); with no `modelUsage`, the result's
`usage`. In `rec.Usage`'s accounting Input is `inputTokens` + cache reads + cache writes, Cached the reads,
CacheWrite the writes, Output `outputTokens`, Reasoning `thinkingTokens`. `mcp__<server>__<tool>` → `rec.ToolCall` (Args = input JSON; Result = `structuredContent`, else
`{"text": ...}`). Each non-blank text block of the main conversation → `rec.Narration` (Text, At when its line
arrived). Subagents' tool calls (`parent_tool_use_id` set) count; their text doesn't make the reply or a narration.
Events are listed in the order the agent called the tools, At = when the call's line arrived. Unknown message
types, fields and non-JSON lines are ignored; with several `result` messages, the last wins.

## The Codex driver (`internal/harness/codex`)

The same shape as Claude Code's: `New(sb, model)` (the driver's `newSession` sets the run's work folder and price table
from `harness.SessionEnv`), `Session.Turn`, `Parse`, `ErrNoResult`, `*common.TurnError`, `Events` (Commands, Edits, Fetches, Searches, ToolCalls,
Narrations; Skills and Reads always empty).
`Session.Turn` gives a `harness.TurnResult`: Reply, CostUSD, `Usage` (this turn's tokens, when `turn.completed`
reported them: Codex reports the thread's running total, restored on resume, so it's the delta; the session keeps the
total), Version (`codex --version`, once per session: the stream doesn't carry it), Model (the one asked for, or the
one a `model rerouted: a -> b` warning names), Events, Raw; `SessionID()` is Codex's thread ID. Codex reports no cost:
CostUSD is computed only from a `Prices` entry for the model (the runner gives it sax's built-in table, with `-prices`
over it): the tokens, and each `rec.Search` at the entry's `WebSearch`, else `price.OpenAIWebSearch` (OpenAI's
highest published per-call fee; `Price.SearchFeeOr`), since Codex always searches with OpenAI's tool (a search
action; counted after the rollout, so its searches count too; page opens aren't charged); without one it's 0, the tokens are in Usage and the turn is unpriced (`NoPrice`). The runner records the
turn's tokens as `rec.Turn.Usage` (the report still reads a `codex turn <name>: … tokens` note, which a record from
before `Usage` has in its place).
Prices are looked up by the model the turn used (asked for, rerouted to, or read from the session files).

After each turn the session reads Codex's rollout: `(*Session).Rollouts(copyOut, home)` (set by the driver's `newSession`, `mcp.go`: the
instance's `CopyOut` and `/home/agent`) copies `$CODEX_HOME/sessions` out to a new temporary folder, reads the thread's rollout files
there through `sandbox.ReadInRoot` (no link out, regular files, at most `RolloutCap`, 64 MiB, together) and removes the
copy (`sandbox.ReadOutDir`), so no copy outlives the turn; what it keeps goes into the record, redacted with it.
A session's `home` field reads a host folder instead (tests). The rollout gives the model Codex used when none was asked
for, since the `exec --json` stream doesn't carry it (`thread.started` has only the thread ID), and the turn's web
reads (below). The files are
`sessions/**/rollout-<timestamp>-<thread id>[_<rollout id>].jsonl`, one JSON line per item (`{"timestamp", "type",
"payload"}`), where each turn writes a `turn_context` item whose payload has `model` (codex-rs
`history/src/rollout_payload.rs`, `RolloutItem::TurnContext`/`TurnContextItem.model`; file name from
`rollout/src/rollout_file_name.rs`; checked at `rust-v0.173.0` and main). The last `turn_context` wins
(`ModelFromSessions`).
 Codex compresses rollouts older than a week to `.jsonl.zst`, which isn't read (never the case
for a fresh run). When the model can't be read, a note (once per session) says why and Model stays empty; when the
rollout can't be read at all, a note (once per session) says the turn's web reads are the stream's alone. `price.Load(path)`
(`internal/price`, shared with agy, chat, the judge and the memory baseline) reads a price table: `{"<model>": {"input": …, "cached_input": …, "output": …, "web_search": …}}` in USD per million tokens, `web_search` per 1,000 searches (`Tokens.Searches`); `input`
and `output` are required, `cached_input` defaults to `input` (an upper bound), `web_search` to none, unknown fields are refused.
`price.Default()` is sax's built-in table (`internal/price/default.json`, sourced in
`internal/price/PRICES.md` and kept equal to it by `TestPricesDocumentsDefault`), and `price.Table(path)` is it with the table at
path laid over it, model by model (an entry without `web_search` keeps the built-in fee): what every run, `fix`, `pick` and the judge price with.

**Unreported spend.** A turn's spend is reported only when the harness's own end-of-turn accounting came. Otherwise
Claude Code's, Codex's and agy's drivers count it by the usage streamed during the turn when there was some and the
price table has its models (`TurnResult.Streamed`, `Spend` `harness.SpendStreamed`, `harness.StreamedNote`): Claude
Code's assistant messages' `usage` by message ID (each field's largest across a message's lines, each message priced
as one request; their `output_tokens` is the count when the message started, so this undercounts output), Codex's
last `token_count` in its rollout (`info.total_token_usage`, less the previous turn's total), agy's steps' usage.
With nothing streamed (and always for the other drivers) the driver calls `TurnResult.Unreported` (`Unpriced` set,
`Spend` `harness.SpendUnreported`, `harness.UnreportedNote`: "<harness>: turn <name> ended before its spend was
reported: the run's cost is unknown"); when the run's time limit cut the turn under a cap, the runner
(`countUnreported`) counts it at what was left of the run's cap (`usdCap` less `AgentUSD`, or the driver's own count
when more), an upper bound, as `harness.SpendCap` with `harness.CapNote` in place of the driver's note. Otherwise (no
cap, or a turn that ended another way) the spend stays unknown (`rec.Record.AgentUnpriced`), never a known $0. Each
turn's basis is `rec.Turn.Spend`, and `rec.Record.SpendEstimated` keeps such runs out of cost estimates. The accounting each needs: Claude Code's result line
with `total_cost_usd` (a reported $0 is known); Codex's `turn.completed` with usage
(`turn.failed` has none); agy's result with its total (at agy's own print timeout, a total the turn added to: a model call in flight at the cut may be missing, which a note says); Cursor's result with
tokens; OpenCode's step that finished the turn, every step's tokens (a subagent's too), no error, and every
subagent's session read; Pi's settled turn, not aborted, with no response stopped by an error and no retries given up; chat's model calls, a failed one counting as spent unless the provider refused it (a 4xx other than 408)
or it was never sent (no key). `harnesstest.Run`'s `Spend` case cuts a fixture whose turn reported its spend before its
last line and after its first, with no price table: both must say the spend is unreported. A turn whose spend is
still unknown (no price for its model) stops a capped run (`checkSpend`), unless the run's time limit or an interrupt
cut it, which stop it themselves; the measure commands' gates stop starting runs after it either way.

Each turn runs `codex exec --json --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox --cd <dir>
[--model <model>] [-c web_search="disabled"] [resume <thread id>] -` (the `-c` with `NoWebSearch`) in `/work` (or `SessionEnv.WorkDir`'s directory) with the message on stdin. The bypass
turns off Codex's approvals and its own sandbox, acceptable only because the Docker sandbox is the boundary. Sessions
live in `$CODEX_HOME` (`/home/agent/.codex`, the run's home), so resume works across execs.

Mapping (`item.*` events of the JSONL stream, `codex-rs/exec/src/exec_events.rs`): `command_execution` →
`rec.Command` (Codex's command is its argv shell-joined, `/bin/bash -lc '<script>'`: Line is the script, Argv its
simple split; Output = `aggregated_output`; ExitCode = `exit_code`, else 1 when failed or declined; listed when
started; IDs unique across the session). Codex redacts recognizable secrets in the command (`Bearer
[REDACTED_SECRET]`, `sk-…`, `KEY=…`), not in the output. `file_change` with status `completed` → one `rec.Edit` per
path (`add` create, `update` modify, `delete` delete; a rename is reported as an update of the old path), Path
relative to `/work` (others stay absolute); a failed change records nothing, one left in progress is recorded.
`web_search` → `rec.Search` (every query of the batch: Queries, and Query with one per line; the item's own `query`
is a shortened summary, used only without an action; Results = every `"url"` in `results`), or `rec.Fetch` for
actions `open_page` and `find_in_page` (URL, Status 200 when it completed; Codex reports none; a find whose URL the
stream doesn't give is kept, URL "" and a Note). Codex's searches run at OpenAI, so they never appear as requests.

The stream says little more (no results, only the first find of a call, without its page); the rollout has the rest,
and replaces the stream's web events with fuller ones (`rollout.go`). A turn's lines are those from its
`event_msg` `task_started` on; only turns not read before count, so a resumed thread's earlier searches aren't
attributed again. Each code-mode call (`response_item` `custom_tool_call`, its `input` JavaScript calling
`tools.web__run({search_query: [{q}], open: [{ref_id | url}], find: [{ref_id, pattern}]})`, read as object
literals, not parsed as JavaScript) makes a `rec.Search` per `search_query` (every `q`; Hits = each result's URL,
title and excerpt, at most 1 KiB, from its output; Results their URLs; Domains their hosts) and a `rec.Fetch` per
open and find (URL and Title from the output block whose `Source: open(...)`/`find(...)` names it, Status 200; else
its ref: a ref that is a URL is that page, any other is resolved through the refs every output names, kept across
the session's turns, with a Note; unresolved, URL "" and a Note). The output's blocks are the record of what was
read: a `view` block no open or find in the code names is still a page read, and the code only says which queries
each search sent and which opens and finds came back empty. Several finds in one page in a turn are one read of
it (the stream's item for a repeated find goes too). The output (`custom_tool_call_output`) is blocks separated by
a line of dashes: `Title (URL)` (or `Title (URL ; rewritten summary of URL)`, the first URL counting), then
`\ue200cite\ue202turn<N><kind><M>\ue201` and what the agent saw; N numbers the `web__run` calls, so a call's runs and
Ns pair in order, `view` blocks are pages read and the other kinds (`search`, `news`, `youtube`…) results. Output
the model wrapped in JSON (`JSON.stringify(r)`, perhaps cut by `.slice`; a `Promise.allSettled` array printed whole
or item by item) is unescaped, as often as it was wrapped, before its blocks are read. The
`event_msg` `item_completed` items of kind `web.search` made during a call carry the stream items' IDs: each claims
the first event of its kind (a search, or a page read) the call made, which then takes the stream event's place and
time (and its status, when the output didn't show the read); events no item claims (a second find, an open
beside a search) are added at the claimed one's time. Stream
events the rollout doesn't have stay as they were, and with no readable rollout (none, compressed, over its cap) the
stream's events stand. `mcp_tool_call` → `rec.ToolCall` (Args = `arguments`; Result = `structured_content`, else
`{"text": <text blocks>}`, else `{"text": <error message>}`; IsError when failed). Each non-blank `agent_message`
→ `rec.Narration`; the last is the reply. `turn.completed` ends a turn; `turn.failed` is a `*common.TurnError`; neither (killed, interrupted, truncated) is
`ErrNoResult`, wrapped with the last `error` event's message. Reasoning, todo lists, collab (subagent) calls, unknown
types and non-JSON lines are ignored. Subagents' own actions aren't in the parent's stream.

Image `sax/codex:<version>-r7` (`images/codex`, `make -C images codex CODEX_VERSION=…`): as Claude Code's, with
`@openai/codex@$CODEX_VERSION`, and `/etc/codex/config.toml` turning off the update check, analytics, OTel export and
feedback (the run's home is copied over `/home/agent`, so the config is the system layer).

What the runner does differently for Codex (confirmed by a keyless probe through the proxy, every host blocked,
`go test -tags codexprobe ./internal/harness/codex`):

- Auth: the placeholder in `~/.codex/auth.json` (never `CODEX_API_KEY` in the agent's environment). Codex
  doesn't check the key's format; it sends `Authorization: Bearer <placeholder>`.
- Proxy and CA: Codex honors `HTTPS_PROXY` and trusts the sandbox's `SSL_CERT_FILE` bundle (it reads
  `CODEX_CA_CERTIFICATE`, else `SSL_CERT_FILE`).
- Hosts: `api.openai.com` (`/v1/responses`, first as a WebSocket, `GET` with `Upgrade: websocket`, then `POST`
  over HTTPS if that fails) and `chatgpt.com` (`/backend-api/codex/models?client_version=…`, the model catalog,
  sent the same Bearer key). Both are harness traffic; the key goes only into Codex's calls (`KeyCalls`: the
  Responses API's WebSocket `GET` and `POST /v1/responses`, its web search `POST /v1/alpha/search`, and
  `GET chatgpt.com/backend-api/codex/models`, as recorded from 0.17x runs); the credential's scope is `api.openai.com/*`, plus
  `chatgpt.com/backend-api/codex/models` to behave as for a user with a key (without it the catalog call fails and
  Codex uses its bundled one). The curated plugin sync also calls `github.com/openai/plugins.git` (by `git`),
  `api.github.com/repos/openai/plugins` and `chatgpt.com/backend-api/plugins/export/curated`, with no key; host-level
  `harness_hosts` can't separate these from the agent's own GitHub use (`features.plugins = false` turns it off).
- State: `~/.codex/.tmp` (Codex's staging directory, including its curated plugin marketplace git clone), omitted from
  the home snapshot and removed from the run's home before the run folder is kept.

## The agy driver (`internal/harness/agy`)

agy is Google's Antigravity CLI, run on the Gemini API with a key. The same shape as Codex's: `New(sb, model)`
(work folder and price table set by `newSession`), `Session.Turn`, `Parse`, `ErrNoResult`,
`ErrPrintTimeout`, `*common.TurnError`, `Events`. `Session.Turn` gives a `harness.TurnResult`: Reply, CostUSD, `Usage`
(this turn's tokens, in Codex's form; the session keeps agy's running total), Version (`agy --version`, once per
session), Model (the `init` event's, else the one asked for), Events, Raw; `ConversationID()` is agy's conversation.
A model the table lacks is unpriced (`NoPrice`); a turn without agy's total (no result with usage, or a
`print_timeout` result whose usage the turn added nothing to, or one sax set no print timeout for) is unreported. A priced turn's cost is its tokens and each `search_web` step (failed
ones too) at the entry's `WebSearch`, else `price.GoogleWebSearch` (Google's highest published Gemini API grounding
fee; `Price.SearchFeeOr`), since agy always searches with Google's grounding.

Each turn runs `agy --model <m> --output-format stream-json --input-format stream-json
--dangerously-skip-permissions --settings '{"modelProvider":"gemini"}' [--print-timeout <d>] [--conversation <id>]
-p=` in `/work` (or `SessionEnv.WorkDir`'s directory). The message goes on stdin as one stream-json input line
(`{"event":"user","message":{"role":"user","content":…}}`): `-p` takes the prompt as its value, so a message on the
command line could be read as a flag. `--dangerously-skip-permissions` approves every tool (in `-p`, a tool needing
approval is otherwise refused, and the turn may end with nothing); agy's own terminal sandbox is off unless
`--sandbox` is given, so commands run in the Docker sandbox, which is the boundary (confirmed: a probe's `python3`
command ran under `--cap-drop ALL`). `--settings` applies settings for the run only, never saved: `modelProvider`
`gemini` makes agy use `GEMINI_API_KEY` instead of starting a Google sign-in, with nothing written to the agent's
home. With an API key agy's own model list lacks Gemini Helium (`--model gemini-helium-medium` is refused), so sax
passes `--model gemini-api://gemini-helium --effort <level>` for it, and records the model asked for in place of that
URL. Later turns pass `--conversation` with the first turn's ID. `--print-timeout` is the run's remaining time
(`SessionEnv.Deadline`, the run's limit as the provider's waits have moved it, else the turn context's deadline)
less a tenth of it, at most 15 s, so agy ends a turn `Limits.Timeout` is about to cut
with its events flushed and exits 3 (or 0, with a `SUCCESS` result whose `finished_reason` is `print_timeout`): that's
`ErrPrintTimeout`, which wraps `harness.ErrTimeLimit`, and the runner stops the run as a timeout, naming the cut.
The flag is fixed when agy starts, so a wait for the provider during the turn can't move it: when the proxy held the
turn's model calls 30 s or more (`SessionEnv.ProviderWait`), the cut is the provider's instead, a failed turn worded
as its rate limit (`TestPrintTimeoutAfterProviderHeld`), and the runner marks it `incomplete_kind: "provider"` from the
held time in the record (`providerHeld`). Without a deadline the flag
is left out (agy waits for the turn, background tasks included).

Gemini refuses a project's calls to a model in bursts of minutes (an instant 429 `RESOURCE_EXHAUSTED` with no
`RetryInfo`). The proxy holds agy's model call through them for about 5 minutes ([the proxy](proxy.md), "Holding
model calls"), so agy sees a slow answer, not a refusal; only once the proxy gives up does agy see the 429.
agy retries a model call its provider refused on its own, about 9 times over 2
minutes, and its stream shows each try only as an `error_message` step. At the turn's first `error_message` step before
any `agent_response` or `tool` step, the session reads the proxy's record (`SessionEnv.ProviderRefused`, the runner's
`providerRefused`: `providerSeen`'s rule, live, with the sandbox's clock corrected) up to 3 times, 500 ms apart. When
the last of agy's key-carrying model calls since the turn began was answered 429 or 529 (or a 503 the proxy gave up
on), and sax didn't refuse or
block it, the session stops the agent's processes (`KillProcesses`), ends the exec, and fails the turn as the
provider's rate limit, with a known $0 spend (no model step ran). The runner then reads it as any failed turn
(`common.ProviderLimited`, then `providerSeen` on the full record), so the run is `incomplete_kind: "provider"`.
Anything else (a 403, an error after the model answered, the turn's own context ending) is left to agy.

Mapping (`step_update` events, by `step_index`; a tool step is `ACTIVE`, then `DONE` or `ERROR`): `run_command` →
`rec.Command` (Line = `CommandLine`; ExitCode and Output from the output's `Command exited with code N.` and
`Command output:`, `\r\n` made `\n`; 1 on `ERROR` without a code; listed when started; IDs unique across the
session). `write_file` → `rec.Edit` create, or modify when the session wrote the path before (agy doesn't say whether
the file existed); `edit_file` (and `replace_file_content`, `multi_replace_file_content`, `sed_file`,
`notebook_edit`) → modify; an `ERROR` step wrote nothing; one left in progress is recorded. Paths (`Path`) relative
to `/work`. `read_file` (and `view_file`) → `rec.Read` (Path as given, `Path`; listed when started). `search_web` →
`rec.Search` (Query; its searches run at Google, never as requests, and the stream leaves its output empty). The
results are in agy's own transcript of the conversation, `~/.gemini/antigravity-cli/brain/<conversation>/
.system_generated/logs/transcript_full.jsonl`, a JSON line per step (`step_index`, `type`, `content`) whose tool
steps' indexes are the stream's: after a turn that searched, `(*Session).Transcripts(copyOut, home)` (set by the driver's `newSession`, `mcp.go`) copies that
file out to a temporary folder, reads it confined (`sandbox.ReadOut`: `ReadInRoot`, at most `TranscriptCap`, 64
MiB) and removes the copy. A search step's content is `The search for "<q>" returned the following summary:`, the
summary (Text, capped at 8 KiB, the `Created At`/`Completed At` lines dropped), then `Sources:` and a line per source,
`[n] [<domain>](<grounding redirect URL>)`: Hits and Results are the redirect URLs, Domains the labels. A transcript
that can't be read leaves the stream's search, and a note (once per session) says why. URL reads (`read_url_content`) → `rec.Fetch` (Status 200 when done) and
`call_mcp_tool` → `rec.ToolCall` (Server, Tool, Args = `Arguments`; Result = the output if it's a JSON object, else
`{"text": …}`): neither was seen in a recorded run, so their parameter names are a guess. Listings aren't
events. An `agent_response` step's `text_delta`s, joined, → one `rec.Narration` (At = its first delta), added when
the step is `DONE` or `ERROR`, or at the end of the stream for a step left in progress. The `result` event ends a turn: its `response` joins the turn's agent responses, so the reply is the last non-blank one when the response ends with it (else the response), and every one stays a narration; status other than `SUCCESS` is a `*common.TurnError`
(with `finished_reason`). No result (killed, cut, refused arguments, an empty stream) is `ErrNoResult` with the exit
code and stderr's tail, the reply then the last agent response's text so far; a result with no reply after a turn
that did nothing is `ErrNoResult` too, never a silent empty reply. A successful result from a non-zero exit is a
`*common.TurnError`.

Usage: each `agent_response` step reports its own tokens; the result reports the conversation's running total
across `--conversation` resumes (checked: a resumed turn's result is the first's plus its own), so a turn's Usage is
the total less the previous turn's (the total as it is, if it's below), or with no result the sum of its steps.
`input_tokens` excludes `cache_read_tokens`, and `output_tokens` includes `thinking_tokens` (`total_tokens` is input
plus output; a turn replying `PONG` reports 15 output with 12 thinking). It's priced (`Usage.Tokens`) as input + cache
reads with the reads at the cached price, and output at the output price, thinking included, plus each `search_web`
step (a failed one too) at the entry's `WebSearch`, Google's grounding fee: one query each, though a step may run more. The runner records each
turn's tokens as `rec.Turn.Usage` (Input including cache reads, Output including thinking, Reasoning the thinking);
the report still reads an `agy turn <name>: … tokens` note, which a record from before `Usage` has in its place.

Image `sax/agy:<version>-r7` (`images/agy`, `make -C images agy AGY_VERSION=…`, default 1.5.24): `node:22-bookworm-slim`,
user `agent`, the common tools. agy is one binary per platform, a tarball whose URL and SHA-512 the updater's
manifest lists (`…/manifests/linux_<amd64|arm64>.json`, the latest version only). The Makefile commits both for the
pinned version and each platform (`AGY_URL_<arch>`, `AGY_SHA512_<arch>`; `make -C images latest-agy` prints the
manifest's current ones to pin), so a build never takes the checksum from where it takes the file; another version
needs `AGY_URL` and `AGY_SHA512`. The build checks the SHA-512 (`sha512sum -c`), fails on a mismatch, and installs
`/usr/local/bin/agy`. No install script, no updater: `AGY_CLI_DISABLE_AUTO_UPDATE=true`.

What the runner does for agy (from a probe run):

- Auth: `GEMINI_API_KEY=<placeholder>` (`GOOGLE_API_KEY` is ignored), in the agent's environment, the one harness
  whose key stays there: agy reads it nowhere else (`KeyInEnv`; its runs note it). agy sends it in the `X-Goog-Api-Key` header,
  never the URL; the credential's scope is `generativelanguage.googleapis.com/*`, and the key goes only into its calls
  (`KeyCalls`): `POST /v1beta/models/{model}:streamGenerateContent`, `:generateContent` and `:countTokens` (its own side
  calls go to `gemini-3.1-flash-lite-preview:generateContent`, which the price table carries so the proxy can meter
  them under a cap). A Google
  key's placeholder keeps its `AIza` prefix.
- Proxy and CA: agy is a Go binary and honors `HTTPS_PROXY` and `SSL_CERT_FILE`.
- Hosts: `generativelanguage.googleapis.com` (`/v1beta/models/<model>:streamGenerateContent`) and its Clearcut
  telemetry, `play.googleapis.com/log`, both harness traffic. The updater isn't called.
- State: agy keeps its conversations (SQLite), summaries and protobuf files, logs and unpacked helpers under
  `~/.gemini/antigravity-cli/`. The harness declares that directory its state: it's removed from `snap/home` once
  copied and from the run's `home/` before the run folder is kept, since redaction can't clean binary files. The
  transcript (`turns/<n>-<name>.jsonl`, redacted) is the record of the turn, with the searches' results read from
  agy's own transcript before it goes. `~/.gemini/config/` (text) stays.

## The OpenCode driver (`internal/harness/opencode`)

OpenCode is npm's `opencode-ai` (1.x, what its default install gives). The same shape as agy's: `New(sb, model)`
(`newSession` sets the work folder, the price table, `(*Session).MCPServers(names...)` and the model's name in the
record and the table when the CLI's differs), `Session.Turn`, `Parse(transcript, servers...)`, `ErrNoResult`,
`*common.TurnError`, `Events`. `Session.Turn` gives a `harness.TurnResult`: Reply, CostUSD, `Usage` (this turn's tokens),
Version (`opencode --version`, once per session), Model (the one asked for: the stream doesn't name it), Events, Raw;
`SessionID()` is OpenCode's session.

Each turn runs `opencode run --format json --auto [--model <provider/model>] [--session <id>]` in `/work` (or
`SessionEnv.WorkDir`'s directory) with the message on stdin, which `run` reads when its command line has no message. `--auto`
approves every permission OpenCode would ask for (in `run` an ask is refused); OpenCode has no sandbox of its own, so
the Docker sandbox is the boundary. The first event's `sessionID` is resumed with `--session`.

Mapping (one JSON object per line: `{"type", "timestamp", "sessionID", "part"}`; a tool part arrives once, completed
or failed; At is the line's arrival less the part's own duration, `time.end - time.start`, so the sandbox's clock is
only used for differences): `bash` → `rec.Command` (Line = `input.command`, ExitCode = `metadata.exit`, else 1 when
failed; Output = `state.output`, OpenCode's `(no output)` made ""; IDs unique across the session). `write` →
`rec.Edit` create when `metadata.exists` is false, else modify; `edit` and `multiedit` → modify; `apply_patch` (what
OpenAI models edit with) → one edit per `metadata.files[]` (`add` create, `update` modify, `delete` delete, `move` a
delete and a create), else per the patch's `*** Add/Update/Delete File:` and `*** Move to:` lines; a failed edit
records nothing. Paths relative to `/work`. `read` → `rec.Read` (`filePath` as given). `webfetch` → `rec.Fetch`
(Status 200 when completed). `websearch` and `codesearch` (on only for OpenCode's own provider or with
its hosted search switched on) → `rec.Search` (Query, Text = the output capped at 8 KiB, Results = its URLs, Domains their
hosts). `skill` → `rec.Skill` (`input.name`). `invalid` (OpenCode's stand-in for a call to an unknown tool or with bad
arguments) → `rec.RejectedCall` (Tool = `input.tool`, Error = `input.error`). A tool named `<server>_<tool>` for a
configured MCP server (`MCPServers`; the server's name with characters other than letters, digits, `_` and `-` made
`_`, the longest match) → `rec.ToolCall` (Server, Tool, Args = input, Result = `{"text": output}`); any other unknown
tool is a ToolCall with Server "". `glob`, `grep`, `list`, todo lists, `question` and plan mode aren't events. Each
non-blank `text` part → `rec.Narration`; the last is the reply.

**Subagents.** A `task` call runs a subagent in a session of its own, whose parts aren't in the parent's stream. After
the turn the session runs `opencode export <metadata.sessionId>` in the sandbox for each one (each with 30 s of its own) and adds its tool parts'
events (At = the task's start plus the part's offset from it) and its steps' tokens, never its text; a subagent's own
tasks are read in turn. An export that fails, or that can't account for its spend (a step without its tokens, a last
step that didn't finish the session), leaves a note (once per session), none of its parts, and the turn's spend unknown.

**The end of a turn.** A `step_finish` with a reason other than `tool-calls` (`stop`, `length`…) finishes the turn;
an `error` event (the provider refused the key, a model not in OpenCode's catalog: `Model not found`) is a
`*common.TurnError`; a stream that ends after a `tool-calls` step or with nothing (killed, cut) is `ErrNoResult`, with the
exit code and stderr's tail; a finished turn with no reply and no action is `ErrNoResult` too. A finished turn from a
non-zero exit is a `*common.TurnError`.

**Usage.** Each `step_finish` (one model response) reports its own tokens, never a running total (checked on a resumed
turn and against `opencode export`): `input` excludes `cache.read` and `cache.write`, and `output` excludes `reasoning`
(OpenCode prices reasoning on top of output: a step's own `cost` matches only that way). A turn's Usage is its steps'
sum in `rec.Usage`'s accounting (Input = input + cache reads + cache writes, Cached the reads, CacheWrite the writes,
Output = output + reasoning, Reasoning), priced from the table by `provider/model`, else the model ID alone, plus
each `websearch` or `codesearch` (failed ones too, subagents' included) at the search provider's published price for its arguments
(`searchMillis`: $7 per 1,000 for `type` `auto`, `fast` or none, $12 for `deep`, $15 otherwise and for codesearch, plus
$1 per 1,000 for each `numResults` above 10, rounded up, at most 100, one that isn't a number as 100; OpenCode's default is 8), summed in thousandths of a dollar; only when the
turn is priced. The table's `web_search` isn't used. OpenCode's
own `cost` isn't used. The title OpenCode generates for a new session (one short request on the provider's small
model, `claude-haiku-5-5` for Anthropic) isn't in its output; the proxy meters it with the harness's other model
calls, and the run's spend is the more of the two figures.

Image `sax/opencode:<version>-r7` (`images/opencode`, `make -C images opencode OPENCODE_VERSION=…`, default 1.19.6):
as Codex's, with `opencode-ai@$OPENCODE_VERSION` and Debian's `ripgrep` (OpenCode's grep and glob tools use the `rg`
on PATH; without one it downloads one from GitHub at the first search, which the record would count as the agent's).
`/etc/opencode/opencode.json` (named by `OPENCODE_CONFIG`, the layer under the user's config) turns off
auto-update and session sharing; `OPENCODE_DISABLE_AUTOUPDATE` the launcher's update.

What the runner does for OpenCode (from probes and live runs):

- Auth: a placeholder in `auth.json`, under OpenCode's name for the provider (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`,
  `OPENROUTER_API_KEY`, `FIREWORKS_API_KEY`, `BASETEN_API_KEY`, `TOGETHER_API_KEY` and `MODEL_API_KEY` only name it;
  none is in the agent's environment); the credential's
  scope is the provider's API (`api.anthropic.com/*`, `api.openai.com/*`, `openrouter.ai/api/*`,
  `api.fireworks.ai/inference/*`, `inference.baseten.co/*`, `api.together.xyz/*`, or the `-provider-url`'s host
  under its path). The open-model providers' APIs are harness hosts.
- Model: `Def.CLIModel` turns sax's provider name into OpenCode's (`ProviderNames`: `fireworks-ai`, `togetherai`); `writeHome` adds
  an Anthropic or open model under its provider in `~/.config/opencode/opencode.json` (`provider.<name>.models.<id>`,
  so a model OpenCode's catalog lacks still runs: 1.19.6's built-in one has no `claude-sonnet-5-6`, and a turn can start
  before the current one is downloaded; the models it lacks are written with their limits and inputs, `newAnthropic`), and a compatible API as a provider of its own (`npm`
  `@ai-sdk/openai-compatible` or `@ai-sdk/anthropic`, `options.baseURL`, and `options.apiKey`, the placeholder).
  Tested against a stand-in OpenAI-compatible API (`TestOpenModelProviderStandIn`), and live on OpenRouter and
  Fireworks (2026-12-05): a step's `tokens.input` there leaves out `cache.read` and its `output` leaves out
  `reasoning`, and the driver's sums add them back, matching OpenCode's own `cost`. OpenCode is a Bun binary and honors `HTTPS_PROXY`
  and `NODE_EXTRA_CA_CERTS`.
- Hosts: the provider's API and OpenCode's model catalog, `models.opencode.ai`, both harness traffic.
- Home (`opencodeHome`): at every start OpenCode installs `@opencode-ai/plugin` (what plugins written in its
  configuration folder import) with npm into `~/.config/opencode`, in the background, unless the folder has a
  `node_modules` and a `package-lock.json` listing it (`Npm.install`, checked at v1.19.6); the run's home replaces that
  folder each run, so dozens of npm downloads reached the record as the agent's own. The runner writes the marker
  (an empty `node_modules`, a `package.json` and `package-lock.json` naming the package); a run gives OpenCode no
  plugins, so the package is never imported.
- Skills: OpenCode loads `~/.claude/skills` itself (its Claude Code compatibility), where `World.Skills` go.
- State: OpenCode keeps its sessions (SQLite), logs and the catalog it caches under `~/.local/share/opencode` and
  `~/.cache/opencode`, both declared its state: removed from `snap/home` and the run's `home/`.

## The Pi driver (`internal/harness/pi`)

Pi is npm's `@earendil-works/pi-coding-agent`. The same shape: `New(sb, model)` (`newSession` sets the
work folder, the price table and the model's name), `Session.Turn`, `Parse`, `ErrNoResult`, `*common.TurnError`, `Events`.
`Session.Turn` gives a `harness.TurnResult`: Reply, CostUSD, `Usage`, Version (`pi --version`, once), Model
(`provider/model`, as the assistant messages name it), Events, Raw; `SessionID()` is Pi's session.

Each turn runs `pi --mode json -p --session-id <id> --provider <provider> --model <model ID>` in `/work` (or `SessionEnv.WorkDir`'s
directory) with the message on stdin, which print mode reads as the prompt. The session's ID is a random UUID chosen
when the session starts: `--session-id` creates the session on the first turn (Pi warns on stderr that it's new) and
resumes it after. `--provider` and `--model` are given apart because a model ID may hold slashes of its own. Pi asks
no approval for its tools and has no sandbox of its own.

Mapping (the session header, then session events, `docs/json.md` in Pi's package): `tool_execution_start` and
`_end` pair by `toolCallId`; At is the start's arrival. `bash` → `rec.Command` (Line = `args.command`; Output and
ExitCode from the result's `structuredContent` `{output, exit_code}`, else its text less Pi's `Command exited with code
N` trailer, else 1 when `isError`). `write` → `rec.Edit` create, or modify when the session read or wrote the path
before (Pi doesn't say whether the file existed); `edit` → modify; a failed edit records nothing. `read` → `rec.Read`
(`args.path` as given); a read of a skill's `SKILL.md` in a folder Pi loads skills from (`~/.claude/skills`,
`~/.pi/agent/skills`, `~/.agents/skills`) is also a `rec.Skill` (Pi loads a skill by reading it). `mcp__<server>__<tool>`
(the result's `details` name both) → `rec.ToolCall` (Args = args; Result = the CallToolResult's `structuredContent`,
else `{"text": …}`). Pi's MCP tools are reached from `codemode` scripts by default: each call inside a script is a
`tool_execution` of its own (with `parentToolCallId`), recorded as above, and the script itself isn't an event; a
`bash` call from a script is a command like any other. `grep`, `find`, `ls`, `tool_search` and the MCP resource tools
aren't events; another tool (an extension's) is a ToolCall with Server "". Each assistant `message_end` with text →
one `rec.Narration` (its text blocks joined, At = its `message_start`); the turn's last is the reply. Calls still
running when the stream ends are recorded as they were (a command with exit code 1).

**The end of a turn.** `agent_settled` ends it. An assistant message that stopped with `error` or `aborted` (its
`errorMessage`), retries that gave up (`auto_retry_end` with `success` false) or an aborted run is a `*common.TurnError`; no
`agent_settled` is `ErrNoResult`, and so is a turn that settled with no reply and no action.

**Usage.** Each assistant `message_end` reports that response's own tokens: `input` excludes `cacheRead` and
`cacheWrite`, and `output` includes `reasoning` (`totalTokens` is input + output + both cache counts). A turn's Usage is
their sum (Input = input + cacheRead + cacheWrite, Cached, CacheWrite, Output, Reasoning), priced from the table like
OpenCode's; Pi's own `cost` isn't used.

Image `sax/pi:<version>-r7` (`images/pi`, `make -C images pi PI_VERSION=…`, default 1.8.0): as Claude Code's, with
`@earendil-works/pi-coding-agent@$PI_VERSION`, `PI_SKIP_VERSION_CHECK=1` and `PI_TELEMETRY=0`. Pi's model catalog
refresh (`pi.dev`) stays on, as for users.

What the runner does for Pi:

- Auth and hosts: as OpenCode's (Pi is a Node program and honors the proxy through the images' preload and
  `NODE_EXTRA_CA_CERTS`); `pi.dev` is harness traffic.
- Model: Pi's names for the open-model providers are sax's; a compatible API is a provider in
  `~/.pi/agent/models.json` (`baseUrl`, `api` `openai-completions` or `anthropic-messages`, `apiKey`
  the placeholder, the model). An ID Pi's catalog lacks runs as a custom model (Pi warns). Pi asks for the catalog's
  whole output limit as `max_tokens`, which OpenRouter refuses (402) on an account whose credit can't cover it.
- Home (`piHome`): `~/.pi/agent/settings.json` gets `"skills": ["~/.claude/skills"]` (kept beside anything there), so
  Pi loads `World.Skills`; its own folders are `~/.pi/agent/skills` and `~/.agents/skills`.
- State: none to remove. Pi's sessions are JSON Lines under `~/.pi/agent/sessions`, redacted with the home.

## The Cursor driver (`internal/harness/cursor`)

The Cursor CLI is Cursor's own release, `cursor-agent` (`agent` is the same program). The same shape as the others:
`New(sb, model)` (`newSession` sets the work folder, the price table and the key), `Session.Turn`, `Argv`, `Parse`, `ErrNoResult`,
`*common.TurnError`, `Events`, `MaxMessage`, `StateDirs`. `Session.Turn` gives a `harness.TurnResult`: Reply, CostUSD,
`Usage` (nil when Cursor reported no tokens), Version (`cursor-agent --version`, once), Model (the one asked for, else
Cursor's display name for the one it chose, which a note names once per session), Events, Raw; `SessionID()` is the
chat. A model the table lacks is unpriced (`NoPrice`) only for a turn with tokens.

Each turn runs `cursor-agent -p --output-format stream-json --force --trust --approve-mcps --sandbox disabled
--disable-auto-update [--model <model>] [--resume <chat>] -- <message>` in `/work` (or `SessionEnv.WorkDir`'s directory). Print
mode takes the prompt only as an argument, never from stdin, so the message follows `--` (a message starting with a
dash is never a flag) and one over `MaxMessage` (128 KiB less a byte, Linux's cap on one argument) is refused before
anything runs. The first turn's `system` `init` line names the chat (`session_id`), which later turns `--resume`.
`--force` runs every tool without asking, and with it Cursor approves its own web search and fetch; `--trust` skips
the workspace prompt; `--approve-mcps` starts the configured servers; `--sandbox disabled` keeps Cursor's command
sandbox off (sax's Docker sandbox is the boundary); `--disable-auto-update` (a flag `--help` doesn't list) keeps the
pinned version, and the background switch to another install that the updater starts.

Mapping (the stream's lines: `system`, `user`, `thinking`, `assistant`, `tool_call` `started` and `completed`,
`usage`, `interaction_query`, `retry`, `connection`, `result`). A tool call is protobuf JSON (`agent.v1.ToolCall`, its
defaults written out): one field names the tool (`shellToolCall`, `readToolCall`, …) and holds `args` and, once
completed, `result`, whose one field names the outcome (`success`, `failure`, `error`, `rejected`, …). Started and
completed pair by `call_id`; At is the start's arrival. `shellToolCall` → `rec.Command` (Line = `args.command`;
Output = `interleavedOutput`, else `stdout` then `stderr`; ExitCode = `exitCode`, at least 1 for a `failure`, 124 for
a `timeout`, 1 for `rejected`, `spawnError` or `permissionDenied`, with its error as the output, and 1 for no outcome). `readToolCall` →
`rec.Read` (`args.path` as given); a successful read of a skill's `SKILL.md` in a folder Cursor loads skills from
(`~/.cursor/skills`, `~/.claude/skills`, `~/.agents/skills`, `~/.codex/skills`, `~/.grok/skills`) is also a
`rec.Skill`. `editToolCall` (Cursor's writes and edits are one tool) → `rec.Edit` when it succeeded: create when the
result has no `beforeFullFileContent` and the session hadn't read or written the path, else modify;
`deleteToolCall` → delete. `webSearchToolCall` → `rec.Search` (Query = `args.searchTerm`). Its `references` are a
listing with no URL (`Links:`, a numbered list of markdown links, then `Synthesis:`, a summary) and the pages Cursor
read in full, each with its URL and, as its chunk, where it saved the page's text under
`~/.cursor/projects/<project>/agent-tools/`: the listing's links are Hits and Results in order, its summary Text,
and each page read a Hit, its URL a Result unless listed already; Domains from the Results. `xSearchToolCall` (Cursor's X
search) → a `rec.Search` with the answer as Text. `webFetchToolCall` and `fetchToolCall` → `rec.Fetch` (Status 200 on
success, or `statusCode` where the result has one; a failure has Status 0 and a Note with Cursor's error).
`mcpToolCall` → `rec.ToolCall` (Server = `args.providerIdentifier`, else `serverIdentifier`; Tool = `args.toolName`;
Args = `args.args`; Result = the result's `structuredContent`, else `{"text": …}` of its text content; IsError from
`isError`, a failed outcome, or no outcome when the stream ended). `taskToolCall` (a subagent): the calls among its result's `conversationSteps` are
recorded as above, at the task's start. Listings and searches of the workspace (`grep`, `glob`, `ls`, `semSearch`),
the todo list, plans, questions, mode switches, waits, MCP listings and lint reads aren't events; any other tool is
a `rec.ToolCall` with Server "" and the tool's name less `ToolCall`. Each run of `assistant` lines between tool calls
is one `rec.Narration` (the segments joined, At = the first's arrival); the reply is the text after the last tool
call, else (a turn that ended in a tool call, or a stream cut off) the last narration, else the result's `result`.
The result's text is every text delta of the turn run together, earlier narrations included with no break between
them (seen live, and so in the print loop's code), so it stands in only for a stream with no text of its own. Calls still running when the stream
ends are recorded as they were (a command with exit code 1).

**The end of a turn.** The `result` line ends it; one with `is_error` (or a subtype other than `success`) is a
`*common.TurnError` with its text. When the CLI fails it writes the error to stderr and exits 1 with no result: that, a
killed run and a turn with no reply and no action are `ErrNoResult`, with stderr's tail (an invalid key reads "The
provided API key is invalid").

**Usage.** The result's `usage` (`inputTokens`, `outputTokens`, `cacheReadTokens`, `cacheWriteTokens`,
`reasoningTokens`) is the turn's; without it, or when the `usage` lines (one per model call) sum to more, their sum is used; without either,
the turn has no tokens and its session leaves the run's spend unknown (`Unpriced`, `UnreportedNote`), whatever the
table holds; so does a turn with no result, whose model calls' sum leaves out a call in flight. Input is read as
excluding the cache's reads and writes (Usage.Input = input + cache reads + cache writes), as the Anthropic API counts
them. Cost is priced from the table by Model, with each `rec.Search` (web and X, failed ones too) at the entry's
`WebSearch`, else `price.HighestWebSearch` (the higher of OpenAI's and Google's published fees, above every built-in one; `Price.SearchFeeOr`); Cursor reports no dollars, and its billing
is the account's plan.

**Checked against live runs** (2026-12-06, `sax/cursor:2026.12.04-3564be9-r7`, `-model claude-sonnet-5-5-medium`;
the `live_*.jsonl` fixtures are those streams, trimmed): the shell, read, edit (create and modify), web search, web
fetch, MCP and MCP-listing calls' field names; a second turn resuming the chat (`--resume`, the same `session_id`);
`inputTokens` excluding the cache's reads and writes (6 input tokens beside 21,797 read and 5,014 written); the
result's usage covering every model call of the turn (its cache reads grow with the calls); the agent's connection
over HTTP/1.1; `providerIdentifier` naming the server as `mcp.json` does; and `init`'s model, Cursor's display name
(`Claude Sonnet 5.5 300K Medium` for `claude-sonnet-5-5-medium`). The pinned version wrote no `usage` lines, only the
result's. Cursor saves a fetched page, and each page its search read, to a file under `~/.cursor/projects/`, which
the agent then reads (a `rec.Read`). Not yet seen live: subagents, deletes, X search, skill loads, and failed calls,
whose fixtures are still hand-written from the release's schemas.

Cursor brings the account's own setup into every run: the plugins, hooks, skills and commands Cursor's servers list
for the account and its team are fetched at start. The plugin marketplace's clone from GitHub
(`github.com/cursor/plugins`) is harness traffic; a plugin's own traffic (an account's Gmail plugin's MCP server and
its OAuth discovery, in the live runs) and the TypeScript language server Cursor installs from npm at start aren't
told apart from the agent's and are recorded as `shell`. Run Cursor on an account with no plugins enabled.

Image `sax/cursor:<version>-r7` (`images/cursor`, `make -C images cursor CURSOR_VERSION=…`, default
2026.12.04-3564be9; `latest-cursor` prints the version Cursor's installer fetches and its sums, to pin): node:22
(pinned by digest) with images/common, and
Cursor's tarball for the build's platform (`downloads.cursor.com/lab/<version>/linux/<x64|arm64>/agent-cli-package.tar.gz`,
the one `https://cursor.com/install` fetches) checked against its SHA-256 (the Makefile has both platforms' sums for
the default version; Cursor publishes none, so `latest-cursor` computes them from the download, and a build never
does), unpacked under
`/opt/cursor-agent/<version>` and linked as `cursor-agent` and `agent`. It brings its own Node (24.x), which reads the
image's `NODE_OPTIONS` and `NODE_EXTRA_CA_CERTS`. `AGENT_CLI_CREDENTIAL_STORE=memory` keeps the session token in
the process, never in a file under the home. The build removes the log folder `cursor-agent --version` leaves in `/tmp`.

What sax does for Cursor (its `Def` in `internal/harness/cursor`):

- Auth and hosts: `--api-key` holds a placeholder (`CURSOR_API_KEY`, which every command would see, isn't set); the key's scope is only
  `api2.cursor.sh/auth/exchange_user_api_key`, where the CLI sends it as a bearer token, so the placeholder is
  swapped nowhere else. The exchange is harness traffic (its body isn't recorded); the session token it answers with
  reaches the record only as the bearer token of later requests, redacted in their `Authorization` header (a secret
  slot). Harness traffic: `*.cursor.sh` (its API, agent and
  repository services), `*.statsigcdn.com`, `downloads.cursor.com`, Statsig's and Sentry's own hosts
  (`statsig.com`, `*.statsig.com`, `*.sentry.io`), and its plugin marketplace's clone (`github.com/cursor/plugins/*`,
  `github.com/cursor/plugins.git/*`). A placeholder for a key starting `key_` or `crsr_` keeps that prefix.
- Home (`writeHome`): `~/.cursor/cli-config.json` gets `network.useHttp1ForAgent: true` (Cursor's setting for users
  behind a proxy: the proxy speaks HTTP/1.1 to the agent, so the agent's streaming connection can't use HTTP/2) and
  `approvalMode: "unrestricted"`, kept beside anything there, with the keys its settings require (`version`,
  `editor`, `permissions`) filled in when missing.
- MCP (`writeMCP`): `~/.cursor/mcp.json`, `{"mcpServers": {name: {"command", "args"} or {"url", "headers"}}}`.
- State: `~/.cursor/chats` (its chats, SQLite) and `~/.cache/cursor-compile-cache` (Node's compile cache), removed
  from the run folder. Its per-project files under `~/.cursor/projects` are text, redacted with the home.
- Spend: no default model and no prices, so a capped run needs `-model` and its price (`refuseUnpriced`); a turn
  without tokens, or without its result, is `Unpriced`. A pick study's memory baseline is refused for Cursor.

## The chat harness (`internal/harness/chat`)

`-harness chat` is a chat client's agent: it has only the world's MCP servers, no shell and no files, the way
Claude.ai's and ChatGPT's connectors give a model tools. Consumer chat apps' terms bar scripting them, so sax runs
its own small agent loop on the host against a model provider's tool-use API (`llm.ToolModel`: "Model providers").
Use it for cases about an MCP server as a chat user meets it; a case that needs a workspace runs on a coding harness. Choosing it, its model and what it refuses are in [harnesses](../run/harnesses.md#the-chat-harness).

**A turn** is one user message. The model may answer or call tools; the calls of one response run in parallel and all
their results go back together in the next request. A turn stops when a response calls no tools, or at its cap of
25 model responses (`chat.DefaultMaxIterations`): the cap's results are kept and go with the next turn's message, and
the transcript (`iteration_cap`) and the notes say it was hit. A response that stops for another reason (its output
limit, a refusal) ends the turn with a note. Each response's output limit is 8192 tokens (Gemini's plus its
thinking room, as `Complete`'s). The conversation is kept across turns; each provider's own form of an assistant
message (Anthropic's content blocks, OpenAI's output items with their reasoning, Gemini's content with its thought
signatures) is sent back as it came. On Anthropic, each request marks three prompt-caching breakpoints (`cache_control`
`ephemeral`, the 5-minute cache): the system prompt (which caches the tools before it; the last tool when there's no
system prompt) and the last block of the last two user messages (never a blank text block, an empty tool result or
replayed assistant content), so each request reads what the previous one sent and writes only what it adds, even
after a turn of many parallel tool calls. OpenAI and Gemini cache on their own. The turn's usage counts cache reads
(`cached`) and writes (`cache_write`), and its cost prices writes at the table's `cache_write`
([prices](../../internal/price/PRICES.md)).

**Tools.** On the first turn each server's session starts (`initialize` at protocol `2025-06-18`, client
`sax-chat`, no client capabilities; `notifications/initialized`; every page of `tools/list`, at most 100: a server still paging is refused), in parallel. Each tool
goes to the model with its description and full `inputSchema` (`{"type":"object"}` when it has none; OpenAI's
`strict` off, Gemini's `parametersJsonSchema`). With more than one server a tool is named `<server>__<tool>`;
characters the providers refuse become `_`, names are cut at 64 and a repeated name gets `_2`. A server that can't be
started is left out, as a chat client leaves out a broken connector, with a note. A server's requests to the client
get "method not found" (`ping` excepted). A result is its content as text (text items in order; images and audio as
`[image: <mime>]`; an embedded resource's text; a resource link as `[resource link: <name> <uri>]`;
`structuredContent` when there's no content), cut at 64 KiB on a character boundary with `\n[truncated]`. A tool's
`isError`, a JSON-RPC error (a `BlockTool` refusal from the tap or the proxy: `mcp.BlockedMessage`, naming no guard), an
unknown tool and a timeout (5 minutes per request) go back as errors: Anthropic's `is_error`, Gemini's
`{"error": …}` response, and for OpenAI, which has no flag, the output prefixed `Error: `.

**The servers are reached only through the agent's container.** Each server's stdio session is one long-lived
command run through `Instance.Exec` (`ExecOptions.StdinStream`): a local server is `/usr/local/libexec/mcp-relay
--server <name> -- <Cmd...>`, as for every harness; a remote one is `mcp-relay --server <name> --remote <url> [--header
'Name: value']...` (the headers with the credential's placeholders), the tap's relay (`mcp.Bridge`) to streamable
HTTP (each message POSTed; JSON or event-stream answers, the events read as the HTML standard reads them,
`internal/sse`: one the stream ends inside is never relayed, and one over 64 MiB, its data lines together, fails the request; `Mcp-Session-Id` and `MCP-Protocol-Version` from
`initialize`; requests after `initialize` in parallel; a `DELETE` at the end) or, for a URL ending in `/sse`, the SSE
transport (its endpoint must be on the server's own origin; the URL must be absolute http(s)). Over streamable HTTP
the bridge never opens the standalone `GET` stream, so a server's own messages (`notifications/tools/list_changed`,
sampling and elicitation requests) don't reach the chat client; over SSE they do. The relay runs in the container, so its requests go through the proxy, which records and guards the
server's tool calls and swaps its placeholders as for any client; the relay itself records nothing. So recording,
guards, placeholder swapping and the `mcp:<name>` sources are those of "MCP servers" below and [the proxy](proxy.md). The sessions are closed
when the session ends, before the agent's leftover processes are stopped and `collect` reads the record, so a
session's closing request (its `DELETE`) is in it.

**The system prompt** (`internal/harness/chat/prompt.go`, with its source) is modeled on MCPJam's open host templates
(github.com/MCPJam/inspector, Apache-2.0, commit `b47157df`): its first line is MCPJam's default for a chat with MCP
servers (`DEFAULT_SYSTEM_PROMPT` in `mcpjam-inspector/client/src/components/chat-v2/shared/chat-helpers.ts`, "You are a
helpful assistant with access to MCP tools."; MCPJam's host templates seed no prompt of their own). Ours adds which
servers the user connected, that the model has no shell, file system or code execution and acts only through these
tools, and the date:

```
You are a helpful assistant with access to MCP tools.

Your tools come from the MCP server the user connected: notes. You have no shell, no file system and no way to run
code: you act only through these tools. Use them when they help answer the user, and tell the user what you did.

The current date is Friday, December 4, 2026.
```

(one line in the prompt where this wraps; with several servers it names them and says each tool starts with its
server's name and two underscores). It never says the conversation is a test.

**The record.** `Reply` is the model's last text in the turn, and each response's non-blank text is a
`rec.Narration` (At from the turn's start); the tool calls are the local servers' sidecars' and the proxy's, as for any
harness (the loop reports none of its own); there are no commands, edits, fetches or searches. The transcript
(`turns/<n>-<name>.jsonl`): `system` (the prompt) and `tools` (each name with its server and tool) on the first turn,
`user`, `assistant` per response (text, tool calls, `stop_reason` normalized as `end_turn`, `tool_use`,
`max_tokens`, `refusal` or `other`, `raw_stop`, `usage`), `tool_result` per call (`server`, `tool`, `is_error`,
`truncated`, the content), `iteration_cap`, `server_error`, `error`. Usage is priced with the price table (`internal/price`:
input including cached, output including reasoning; without the model's price the cost is $0 and noted, once a model
response came), and each turn's tokens are recorded as `rec.Turn.Usage` (the report still reads a `chat turn <name>:
… tokens` note, which a record from before `Usage` has in its place).

**Image** `sax/chat:7` (`images/chat`, `make -C images chat`): `node:22-bookworm-slim` with the common tools,
user `agent`, no harness CLI: what local servers run on (`npx`, `python3`). `pin` records its image and model with no
version probe. The tap is copied in whenever the world has servers.

## MCP servers (`World.MCP`), `BlockTool` and tool calls

**Configuration, per harness**, written before the sandbox starts (the harness's `WriteMCP`, given the servers
`internal/runner/mcp.go` renders), outside `/work`. A local server's entry runs the tap: `/usr/local/libexec/mcp-relay --server <name> -- <Cmd...>`.
A remote one is its URL, with `Header`'s `{{.part}}` replaced by the credential's placeholders.
- Claude Code: `/etc/mcp/servers.json` (read-only, `{"mcpServers": {name: {"type": "stdio", "command", "args"} or {"type":
  "http"|"sse", "url", "headers"}}}`), passed on every turn as `claude -p ... --mcp-config /etc/mcp/servers.json`.
- Codex: `[mcp_servers.<name>]` tables appended to `$CODEX_HOME/config.toml` in the run's home (`command`, `args`, or
  `url` and `http_headers`).
- agy: `~/.gemini/config/mcp_config.json` in the run's home, the file `agy mcp add` writes and agy reads at start
  (`{"mcpServers": {name: {"command", "args"} or {"serverUrl", "headers"}}}`; agy protects it from the agent's
  edits). Not `--settings`, which refuses `mcpServers` ("unknown setting"). agy speaks stdio and streamable HTTP
  only, so an SSE server is refused.
- OpenCode: `"mcp"` in `~/.config/opencode/opencode.json` in the run's home (`{name: {"type": "local", "command":
  [cmd, args...]} or {"type": "remote", "url", "headers"}}`); its remote servers speak streamable HTTP, falling back to
  SSE.
- Pi: `~/.pi/agent/mcp.json` in the run's home (`{"mcpServers": {name: {"command", "args"} or {"url", "headers"}}}`);
  Pi refuses SSE, so an SSE server is refused. A harness with no `mcp` hook refuses a world with MCP servers (the run is
  incomplete).
- chat: no configuration file; its loop starts each server's session itself, through the tap (a remote one through
  the tap's `--remote` relay): "The chat harness".

**The tap** (`cmd/sax-mcp-tap`, `internal/mcp/tap.go` and `relay.go`; `mcp-relay` in the agent's container, and in
its messages). The runner writes `RunDir/mcp/etc/relay.json` (copied in read-only as `/etc/mcp-relay/relay.json`):
per local server, only `addr`, its sidecar (`mcp-<name>:7300`). The tap relays each stdio session there: one TCP
connection per session, framed both ways as `[type:1][length:4][payload]` (hello, ready, stdin, stdin-EOF, stdout,
exit), so the harness still sees raw stdio and the server's output can't pass for the protocol, and exits with the
server's code. Nothing of the server (its environment, proxy user, guards or record) is in the agent's container.

**A local server's sidecar** (`internal/mcp`'s `Host`, `HostInit`; the runner's `mcpSidecars`, `initMCP`, `stopMCP`,
`hostRecords`). Each local server runs in the sidecar `mcp-<name>`, started with the run's others before Reset: the
agent's image as root (`sandbox.Sidecar.User` `"0"`, `HostCaps`, 1 GiB), the same binary copied in as
`/usr/local/libexec/mcp-host` (`Sidecar.Files`), on a backend with `IsolatedSidecars` and `AgentAddr` (others refuse
a local server, before the run and in validate). `mcp-host serve` waits on a root-only control socket
(`/run/mcp-host/ctl.sock`, its health check) and takes no connection until `mcp-host init`, which the runner execs
after the start snapshot and before the session (`startSandbox`'s `initMCP` step), with a tar on stdin: the
`HostConfig` (the server's command; its environment, `World.Env` then its credential's agent variables, placeholders,
then `MCPServer.Env`; the proxy and CA variables, which that environment can't replace; its proxy user and password;
its tool guards; the agent's address; the proxy as its resolver), the run's CA and the start snapshot as `/work`.
init installs the CA where the agent has it, puts `/work` in place owned by the image's `agent` user (confined: no
entry below a symlink), points `/etc/resolv.conf` at the proxy (looked up by name first) and hands the configuration
to serve over the socket: it is never written to disk. serve then takes connections from the agent's address alone
(`AgentAddresser`), each opening with the relay's hello (anything else is closed unanswered), and starts one fresh
server per connection, as `agent` in its own process group (so with no capabilities), its stdio relayed line by line
as JSON-RPC (a message or a batch; other lines pass through): a `tools/call` a guard names never reaches the server
(the client gets the same JSON-RPC error as from the proxy; a batch refused whole), and every call is recorded, as
the proxy records them, in `/var/lib/mcp-host/<name>-<n>.tool-calls.jsonl` (root's, 0700). A session's record
holds a started line once the server first answers the client's `initialize` or the tap forwards it a `tools/call`
(`{"t", "started": "initialize"|"tools/call"}`, before that call's line), and ends with an end line however the
session ends (`{"t", "end": {"lost", "unread", "error", "how", "code", "began", "canceled", "asked"}}`, `mcp.SessionEnd`; a session that
never got its ready frame leaves no record): `how` is `client_closed` (the relay's connection went), `stopped`
(`mcp-host stop`), `exited` (the server ended on its own; `code` its exit code, none for a signal), `start_failed`
(it never ran: its command couldn't, or a guard didn't validate) or `kill_failed` (stop couldn't end it, and ended
the record for it); `began` and `canceled` say when the session began and when its client went or stop came, and `asked` that the
client sent `initialize`. A
session whose client goes (or is stopped) has its server's process group sent SIGTERM, then SIGKILL after 2 s. Its
stderr goes in the sidecar's log (kept as `snap/services/mcp-<name>.log`), at most 32 sessions at once. The sidecar
gets back `KILL` beside the capabilities it needs to hand `/work` over and drop to `agent` (`mcp.HostCaps`; only a
sidecar run as root may, `sandbox.SidecarKill`): root without it can't signal the server, which runs as another
user. At `collect`, once the agent's processes are stopped, `mcp-host stop` sends the servers SIGTERM, then SIGKILL
(and stops and kills every process of their user until none is left) after 2 s, and takes no more sessions; a
signal that fails, or a session still running after, fails it, a host fault that makes the run incomplete; `mcp-host records` prints the records framed (`WriteHostRecords`, at most 64
MiB; `ReadHostRecords`), which the runner reads (also at `Now`) and redacts. A read that fails, or is cut, makes the
run incomplete, as does, at `collect` (`mcp.ParseSession`), a record line that doesn't read, a last line with no
newline, a session record with no end line, or an end line counting lines it couldn't write or lines it forwarded unread (a line
that isn't JSON-RPC, on a server without tool guards). Then `mcpStarts` reads
how each local server's sessions went: a `kill_failed` end makes the run incomplete, as does a `start_failed` one
when no session of the server started (else it's noted); a server none of whose sessions started or made a call,
each ended saying how, fails the run (`rec.Record.Failures`: "MCP server <name> didn't start before the client gave
up (31s)", by its longest session whose client sent `initialize`; none such, no rule), unless the proxy refused or a guard
blocked a request of the server's own (`mcp:<name>`), which makes it incomplete: sax may be why it didn't start. An
end line without `how` (an older record) is read as before. The proxy attributes the sidecar's traffic to `mcp:<name>` by its address, on the explicit and the
transparent side, and never dials it ([the proxy](proxy.md)).

**A test's stand-in** for the sandbox (`Launcher.Start`) runs the same sidecars through `Launcher.Sidecars`:
`internal/mcp/mcptest` runs the real `mcp.Host` in the test's process (init's tar unpacked into a temporary folder, the
configuration given the test's command, proxy and CA), and its `Relay` is the agent's `sax-mcp-tap`. A local server
never runs in the agent's container: `relay.json` names each server's sidecar address and nothing else, and the
relay refuses a server it has no address for.

What a suite declares, the servers' credentials and how calls are recorded are in [worlds](../author/worlds.md#mcp-servers).
