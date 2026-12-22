# Packages and files

## The five types to know

| Type | Where | What it is |
|---|---|---|
| `Case` | `sax.go` | A task: `World` (sandbox, repo, credentials, guards…), `Limits`, `Wordings`, and three functions: `Drive` runs the session, `Grade` runs live checks after it, `Check` judges. |
| `rec.Record` | `internal/rec` | Plain data: everything that happened in one run (turns with their token usage, requests, commands, edits, fetches, searches, skill loads, file reads, …, narrations, snapshot paths, grade results). JSON as `record.json`. The contract between the I/O half and the judging half. |
| `Record` | `record.go` | `rec.Record` wrapped for judging: typed sets (`Requests()`, `Commands()`…), the workspace, values, and the hooks the runner provides (offline Exec, the judge). |
| `Assertion` | `check.go` | A statement about a record that describes itself: `eval` (does it hold?), `synth`/`lose` (how to build a record where it holds or fails, for validation), plus judge and role metadata. |
| `verdict.Run` | `internal/verdict` | Plain data: each assertion's kind, description, source (code or judged), role (decides or advises), whether it held and passed, and the events it matched. JSON as `verdict.json`. |

Everything else serves one of these.

## Packages

| Package | Responsibility |
|---|---|
| `sax` (root) | Public API, evaluation engine, which assertions are judged and the evidence bundle's glue, validation, and the lowering to `internal/suite` (`lower.go`: a suite as plain data, and the engine: a case's refusals, its runner `Spec` and `Hooks`, Check over a record, validate, the manifest's model, a case's hash). `Main` is `cli.Main` over the lowered suite. |
| `internal/rec` | Record data types, and small helpers (`Usage.Add`, `Cap`, `URLDomains`, `USD`, `FactsOf`), and `JSONValue`, how a tool call's JSON is written (embedded where it reads back byte for byte). No behavior. |
| `internal/proctrace` | A sandbox's process trace, outside the agent's reach (`Trace`: processes, their programs, exits, sax's kill windows, whether it's complete): the `Builder` a tracing backend feeds from its source's events (keyed by thread group and start time, the forking parent kept over reparenting, the size bounds, what sax ended), and `processes.jsonl` (`Encode`, with a redaction hook; `Decode`). Dependency-free: the sandbox builds traces, the runner writes them, `rec` and the readers carry them. |
| `internal/verdict` | Verdict data types, the few functions that read them (`Decides`, `Judged`, `Passed`, `AssertionID`, `AssertionOutcome`), and `CheckFile`, the check every reader of a run folder's files makes before decoding one (null, `schema_version`). |
| `internal/runfiles` | The run folder's other files, as plain data: `judgments.json` (`JudgmentsFile`, the judge's `Usage` and `Tokens`), `selection.json`, `classification.json`, `pick.json`, `fix.json`, `vendor-spend.json`, report `-runs`' lines and `processes.jsonl` (`LoadTrace`), sax-check's `report.json` (`Report`); and which folders are committed runs (`CommittedRuns`, `LocalRunFiles`), the one rule every reader finds runs by, and which runs started, finished or not (`StartedRuns`, `LocalStartedRuns`, sax-check's crash test), with `ReadRegular`. A leaf, so `results` names them without linking `llm` or `measure`, which keep their old names as aliases. |
| `internal/hostnet` | What sax reads about the network its containers' host gives them: `Resolver`, a DNS resolver's address as `SAX_DOCKER_DNS` and the proxy's `nameservers` name one (an IP with an optional port; never a name, loopback, unspecified, multicast or zoned); `Reached`, which of some addresses a raw TCP connection reaches (connected, or refused: a route), for `sax-proxy -selftest`. |
| `internal/netguard` | Which addresses sax may dial on a URL someone else chose: `Special` (never: loopback, link-local, reserved and special-use ranges in every IPv4-in-IPv6 spelling, zoned) and `Public` (`Special` or private). Shared by the proxy's dial filter, mcp-auth's client, the fake OAuth server and the probe. |
| `internal/nocall` | `Phrase`: wording that says a task needs no call to the vendor's API (a local dev server, an offline handler, a dry run), for validate's warnings when such a task isn't `key_optional`. |
| `internal/pattern` | Host and path patterns (`{id}`, `/*`, `*.host`, query values and matchers, Except), shared by the proxy and the evaluation so they agree on what matches; and `CanonHost`, the one form the proxy, the runner, `mcpauth`, `probe` and `endpoint` compare hosts in. |
| `internal/query` | Reading requests as Check does, shared with the proxy's guards: bodies by content type (JSON, forms with bracket keys, multipart, GraphQL with its operation kind and root fields, batched JSON-RPC), splitting a request into its events (`Split`), headers (Basic decoded), the path language, value equality, form and JSON reading (`FormProblem`, `FormKeys`, `KeyProblem`, `JSONKeyProblem`, `LenientForm`: the bodies the proxy refuses as ambiguous, and the lenient reading grant and token detection use), and `Matcher`, the serializable matcher subset the proxy evaluates. |
| `internal/conffmt` | Configuration files an agent writes, read as Check does: JSON with comments and trailing commas, YAML and TOML subsets, `.env`. Used by the evaluation and the runner (Codex's `config.toml`); the proxy doesn't link it. |
| `internal/configv2` | Config v2 (`sax.yaml`, `sax.json` and their includes), expanded into a v1 config-suite document that `saxconfig` and sax load as any `vendor.json` (`Document`, which keeps a v1 document as it is). A strict, bounded reader of JSON and of YAML through `gopkg.in/yaml.v3`, with a validation layer that refuses anchors, aliases, merge keys, tags, several documents, duplicate keys and keys that aren't text before any value is read; includes merged inside the config's folder; the schema's tables; the expander (product facts, keys, guards and presets, limits, tasks and templates, the go-ahead, short-form steps, typed facts, the standard checks) with a source map and origins; the lints of what proves a case; diagnostics with codes, places and fixes. Constructs the engine can't run yet are refused (`V-NEEDS-ENGINE`). |
| `internal/mcp` | MCP traffic, for the proxy and the tap alike: JSON-RPC messages and batches, tool calls and their results (`Tracker`, response streams read as they pass, event streams through `sse`), `BlockTool`'s guards (`Guard`, through `query`'s matchers) and their JSON-RPC refusals, `Tap` (a local server behind a recording, guarding stdio relay, as mcp-host runs each session; the server's environment), `Bridge`, the agent's stdio relay to a remote server for the chat harness, and a local server in its own sidecar: `Host` (mcp-host: the control socket, init's tar, one guarded, recorded server per connection from the agent's address, stop and the records' stream) and `Relay`, the agent's framed relay to it (`TapConfig`: each server's sidecar address, all the agent's container holds). |
| `internal/sse` | One reader of `text/event-stream`, the HTML standard's event stream interpretation (`Parser`: CR, LF or CRLF line ends, a leading BOM dropped, `data`, `event`, `id` and `retry`, an event dispatched only at its blank line), with optional caps on a line and an event's data; `Pending`, the event a stream ended inside, for a caller that keeps it by choice. The recorder, `Bridge` and the probe read with it. |
| `internal/appfile` | The rule for an exercise's app_state files (`Check`, `MaxFiles`): a relative path in the app's folder, no pattern, never a credentials file. The v2 expander, the v1 loader, a Go suite's validation and the runner check it. Imports `saxasset` for its path rule. |
| `internal/refpatch` | A build case's reference, `app.patch`: `Check` (every path in its headers stays inside the starter repo: no `..`, `.git`, absolute path, symbolic link or submodule) and `Files` (what it creates, changes and deletes, the run's edits). Imports `saxasset` for its path rule. |
| `internal/redact` | The one place that knows a secret's encoded forms (raw, escaped, base64 in four alphabets and at every alignment inside a longer base64 text, which `OwnBase64` leaves out for the proxy's shield, Basic pairs) and replaces them: the proxy's record, the runner's files, `Workspace.Secrets`' needles, the judge's bundle, the API-key scrubbers. The minimum secret length (8). |
| `internal/detect` | Secret detection by known shape, which every redactor of the record uses: the `Detector` interface, `Set` (runs detectors in order and merges their spans: markers, kept values and `NotSecrets` spared, candidates known spans cover dropped, loud candidates reported as a `Finding`), the built-in formats (`formats.json`, ids by shape), registered formats (`Format`, `NotSecret`, with `in` and `host` scopes) and their validator (the token alphabet, a fixed prefix, a minimum length), the slot detector (`Slots`: the slot list in `formats.json`, structured positions, whole bodies and URLs; free text has none), the randomness test (`Random`), and `TrimCut` for a body cut short. Standard library only. |
| `internal/standin` | The values the agent holds in place of real ones, one implementation with two prefix policies: a credential's placeholder (`Like`, `For`: the key's or a `PlaceholderLike` example's type prefix, no marker) and the substitute for a real OAuth token (`Token`: a stricter prefix, `SubMarker`, a JWT's header and claims kept). Never the real value, never containing it, at least half its letters and digits new. Used by the runner and the proxy. |
| `internal/llm` | The model side: `JudgeProvider`, `TextModel` and `ToolModel` (the chat harness's tool use: Anthropic, OpenAI Responses, Gemini), a registry of adapters (Anthropic, the default; OpenAI Responses; OpenAI Decisions; Gemini; and what integrations register, as jev), the `Escalating` judge, the engine (samples, majority, the run folder's `judgments.json`, keyed by provider and model), reading a judge's reply, scrubbing keys from errors, and reading usage. |
| `internal/llm/jev` | TypeSafe's decision-only judge (`-judge-provider jev`), registered by `integrations/jev`. |
| `internal/mention` | How a reply mentions a term: case-folded, on letter and digit word boundaries, any run of spaces (Unicode's too), `-` and `_` alike; a term of only separators matches nothing. The one rule for a version-2 config's literal reply terms (`internal/configv2`) and sax's `mention` matcher. |
| `internal/optin` | The integrations a suite links by choice (`integrations/<name>`): `Error`, a name an unlinked integration provides (`gcpsm://`, `jev`, `mailtrap`) refused with the import line that links it, and `Usage`, a flag's help naming what's linked and what each unlinked integration adds. |
| `internal/secrets` | Secret references and their sources: the environment (the default), the schemes integrations register (`RegisterScheme`: 1Password, Secret Manager), files (`file://`: 0600, outside git); writing back through the sources that can be written (`Writer`: `mcp-auth`'s token, a rotated refresh token); a per-invocation cache; offline syntax checks; AWS, Azure and Vault refused by name. |
| `internal/secrets/gcpsm` | The Google Secret Manager source (`gcpsm://`, read and added through the REST API with Application Default Credentials), registered by `integrations/gcp`. |
| `internal/secrets/onepassword` | The 1Password source (`op://`, read with `op inject`, written with `op item edit`), registered by `integrations/onepassword`. |
| `internal/mcpauth` | OAuth to real MCP servers: `Authorize` (the host flow `mcp-auth` runs: discovery, registration or a client ID metadata document, PKCE, the one loopback callback, state and iss checks), the stored `Bundle`, and `Exchange`/`Refresh` at the pinned token endpoint (the proxy's refresh). |
| `internal/endpoint` | Endpoint patterns (`METHOD /path`, `{param}`, a trailing `/*`) matched against request paths as sent, and the exercise fields package sax and the config loader both validate: expected errors, local URLs the exercise reaches, the headers a step or an exercise sets. Standard library only. |
| `internal/fakeoauth` | sax's fake OAuth 2.1 server, run as `cmd/fake-oauth` and in-process by tests: authorization code with PKCE and RFC 9207's `iss`, dynamic client registration, client ID metadata documents, device code, refresh with rotation, grants issued ahead of time, sign-in with TOTP, consent, sign-up with an emailed link, a protected API and MCP endpoint; `Approve`, a test's browser. |
| `internal/store` | Run storage: `Store` (`PutRun`, `List`, `RunFiles`, `ReadFile`, `FetchRun`, `PutFile`), local (the default) and the schemes integrations register (`Register`), and what a run never uploads. |
| `internal/store/gcs` | Run storage in a Cloud Storage bucket (`gs://bucket/prefix`), registered by `integrations/gcp`; an upload's claim is its commit point. |
| `internal/lock` | Case.Exclusive's `Locker`: local `flock` files (the default) and the schemes integrations register (`Register`). |
| `internal/spendplan` | A plan's spend cap (`-plan`, `-plan-usd`): the plan file (what it was approved for, each command's hold and spend), `Peek` and `Reserve` under its lock, and `Settle`; the hard stops a command is refused for. Used by `internal/cli` and sax-check only. |
| `internal/lock/gcslease` | A Cloud Storage lease (`gs://bucket/prefix`: conditional writes, TTL, renewal, takeover), registered by `integrations/gcp`. |
| `internal/gcp` | Google Cloud with the standard library only: Application Default Credentials (refresh token, service-account JWT, metadata server, gcloud) and a Cloud Storage JSON API client with generation preconditions; `gcptest`, its stand-in. Imported only by the gcp integration's packages (`gcpsm`, `gcs`, `gcslease`). |
| `internal/gcp/gcptest` | A stand-in for Cloud Storage's JSON API (the parts `gcp.Bucket` uses, with generation preconditions) and the token endpoint, for the store's, the lock's and gcp's own tests. |
| `internal/runner` | The run's whole envelope (`Run`): credentials and placeholders (through `internal/secrets`), Reset, the sandbox (only through `sandbox.Instance`), proxy and harness lifecycle (the harnesses' registered `Def`s, in `internal/harness`: defaults, keys, hosts, sessions, home and MCP configuration; the runner gives each its files and session environment and drops the harness state a run folder never keeps), MCP servers, Handover, turns and their attribution, limits, Grade, Cleanup, judging through a hook, snapshot redaction (and the files it couldn't clean), the Exclusive lock (through `lock.Locker`), offline Exec (`NewOffline`, also `judgeRun`'s, on the backend's `RunOffline`), saved redaction, references, `World.Repo` as a git repository, `World.RepoGit`, skills, the run's sidecars, World.Services and World.SetupFiles, and World.Browser's. Takes plain data (`Spec`) and the case's functions (`Hooks`); never imports `sax`. |
| `internal/measure` | Measurement: selection (labels, tags, pages, `-changed`), running cases once or repeatedly under the budget (`sched.go`), `fix` (the Improve loop: the recording pass, alternating arms, the paired e-value and its stopping rule, the estimate, the frozen-cases rule, `fix.json` and the `fix.partial.json` it saves as runs finish), pick studies (catalog and mentions, the classifier and memory baseline as `llm.TextModel`s, the runs, aggregation), stats, and reports (loading through a `store.Store`, aggregating, rendering). Takes plain data and run callbacks; never imports `sax`. |
| `internal/manifest` | `sax config manifest`'s model of a suite (`Manifest`, `Case` and the structured credential, guard and limit forms), its JSON and the accepted snapshot (`sax.manifest.json`: `ReadSnapshot`, `EncodeSnapshot`, `AcceptedSnapshot`, `ReadFrom`), the summary (`PrintSummary`), the full text (`PrintFull`) and what changed since an accepted version (`Compare`, `PrintDiff`). The root builds the model, with the plain-text parts from here: where a function is (`FuncWhere`, `RelWhere`), a grading command and its source (`CommandText`, `GradeScript`), what the manifest can't show (`Case.AddCantShow`); never imports `sax`. |
| `internal/saxlock` | `sax.lock`: the file (`Read`, `Write`), validate's findings about it (`Findings`, `AcceptanceState`), how a run differs from it (`Notes`), the case's hash (`CaseHash`, over the manifest's view of the case, its source and its files), `sax config pin` (`Pin`) and `sax validate --accept`'s checks and file updates (`Accept`; the case's hash, judging the run again and the manifest are callbacks the root gives). Never imports `sax`. |
| `internal/cli` | `sax.Main`: the commands (`Main`, `Commands`) and their flags, and what they do around the engine (`internal/suite`): choosing the judge, the sandbox backend, the inbox provider, run storage and locks; a run's options and its runner `Spec` (`RunSuiteCase`), judging a saved run (`JudgeRun`), `fix`'s and `pick`'s orchestration, the cost refusal, `validate -live`, `accept`, `pin` and `mcp-auth`. Never imports `sax`. |
| `internal/suite` | The contract between `sax` and its command: a suite as plain data (`Suite`, `CaseInfo`, `Options`) and `Engine`, the seven things only `sax` can do because they read its unexported types (a case's refusals, whether its Check judges, its runner `Spec` and `Hooks`, Check over a record, validate, the manifest's model, a case's hash). Never imports `sax`. |
| `internal/bundle` | The evidence bundle a judge reads (`New`, `Shared`, `RubricFiles`, `Cuts`): shared by every rubric, the turns, the run's trace (a labeled timeline of actions and narrations, a command's output kept at its head and tail), the final reply and the workspace diff; then, per rubric, the numbered final content of the files it names and of small changed files; every field redacted before it's cut, and the sections cut to fit named (`Cut`, `SectionNames`). The bundle keys the judge's cache, so the same run gives the same bytes (`TestBundleGolden`). Narrations are bundle-only: no `Check` set reads them. The root gives it the record, the run's redaction and the workspace (`Input`, `FS`). |
| `internal/gradetrust` | validate's grading-trust warnings: why a grading command trusts code the agent could write (`Reasons`), read from its text (the argv, its Env and World.Env, an inline `-c` or a script under the case's Grading, evals up to 8 deep): a program in a place the agent writes, PATH folders the agent writes, the project's own runners, loader variables, dotfiles a tool reads. The root gives it each command (`Command`) from Grade played dry. A leaf. |
| `internal/srcscan` | The suite's Go source, read without building it (`Load`): the case literals sax collects, the determinism analyzer (`Analyze`, `Determinism`: validate's), Drive's branches and follow-up turns for the manifest, the source hashes an acceptance and a run's `suite_rev` cover (`SourceHash`, `SuiteSourceHash`, `DepsHash`, `HashDir`), the suite's git revision (`GitRev`, `Revs`), and pick prompts that name the product (`PickLeaks`). Takes a directory and plain data; never imports `sax`. |
| `internal/harness` | What a harness is and gives the runner. The registry: each driver's `Def`, with what it does for a run (`WriteHome`, `WriteMCP` on `Files`, `NewSession` with a `SessionEnv`) (`Register`, refusing an agent with no session or a behavior on a non-agent, hosts that match too much, a key scope off its hosts, state outside the home), and the lookups every caller uses (`Agents`, `AgentList`, `CLI`, `DefaultsOf`, `PriceModel`, `KeyEnv`, `WebSearch`, `APIModel`, `CheckModel`, `CheckProviderURL` (a compatible provider's `-provider-url`), `ToolsOnly`, `KeyVars`, `Def.Key` with `ProviderScope`), which panic with nothing registered and give copies (`Lookup`, `All`). `Session` (`Turn`, `Close`) and `TurnResult`, its notes (`NoteOnce`, `Cut`, applied by the runner's `noteTurn`), and the notes every driver writes alike (`NoPrice`, `Unreported`; `Reported` for a turn's usage). Each harness's `Traits` (its title, whether it keeps its working directory, its fetch user agent, its models' provider, whether a memory baseline can run, its state variables), read by name (`Of`, `StateVars`). |
| `internal/harness/builtin` | Links sax's harnesses: a blank import of each driver, whose `init` registers its `Def`, and the reference scripts' entry. The runner imports it. |
| `internal/harness/harnesstest` | The conformance suite every harness runs from its own tests (`Run`): its `Def` (an agent with a session, defaults, a CLI unless tools-only, where its key goes, its hosts), each recorded turn played through `NewSession` (the transcript as printed unless cut, no negative usage or offset), a turn that printed nothing (an error, no usage), the version read at most once a session, `Close` twice; a tools-only harness's turns on a scripted model. |
| `internal/harness/common` | What every driver does alike, one copy: running a turn's command (`RunTurn`), its CLI's version read once (`Version`), a running total's delta (`UsageDelta`), a failed turn's error (`TurnError`), the working folder (`WorkDir`) and paths under `/work` (`RelPath`), command lines (`SplitArgs`), URLs in a search's output, the price of a `provider/model`, a command's output tail. |
| `internal/harness/lineio` | Splitting a harness's (or an MCP server's) output into lines of at most `MaxLine` bytes, so no output can make the host hold an unbounded line. |
| `internal/proxy` | The TLS-intercepting forward proxy: per-run CA, recording, credential swap (placeholders → real values within scope, and a local MCP server's credential only on its own traffic), token substitution, guards and their conditions (`guard.go`, through `query`), vendor spend caps (`spend.go`: charges per request, per item and per response; `Meter`, the same count on the host for `Grader.Client`), remote MCP servers' tool calls and tool guards and the proxy users of local servers, World.Browser and World.Person, which stamp their traffic's source (`mcp.go`, `person.go`, through `mcp`), the person's `auth_code` and `device_code` flows (`person.go`, and token responses in `tokens.go`), redaction (through `redact`), keyless credentials (`keyless.go`: placeholders never swapped, a per-run cap on their scope's requests), and `fix`'s web cassette, page overlays and API shims (`replay.go`, `shim.go`). An `mcp_oauth` credential's exact-URL swap and its refreshes (`mcpoauth.go`). Runs as `cmd/sax-proxy` inside the proxy container. Also `SwapTransport`, the same swap on the host for `Setup.Client` and `Grader.Client`. |
| `internal/sandbox` | `Backend` (with `Capabilities`) and the transport-neutral `Instance` (`Exec`, `CopyIn`, `CopyOut`, `CopyOutOmitting`, `CopySkipped`, `ReadProxyFile`, `Kill`, `KillProcesses`, `StopProxy`, `WriteHostSpend`, `Stop`), a registry, and Docker, the default backend, via the CLI: networks, the proxy (built and launched by the backend) and agent containers, offline containers, the proxy-only mounts (`Spec.ProxyMounts`); the agent's container has no bind mounts: `copy.go` copies the workspace, home, helpers and the tap in, and `CopyOut` extracts `docker cp`'s tar through an `os.Root`. Sidecars (`sidecar.go`, `sidecar_more.go`): containers on the run's private network, started before the sandbox and health-checked, reached by the host only through `Sidecars.Exec`, optionally read for their logs (`SidecarLogger`), with their own user and files put in before they start (`Sidecar.User`, `Sidecar.Files`: `IsolatedSidecars`), started side by side; an `Instance` may run commands as root (`RootExecer`, for World.SetupFiles) and report the agent's address on the private network (`AgentAddresser`), each optional interface claimed by a `Capabilities` flag; `sandboxtest`, the conformance suite every backend runs; `SweepContainers`, which removes a dead run's containers and networks by their owner and deadline labels; `runtime.go`, the Docker runtime every container runs under (`SAX_DOCKER_RUNTIME`, checked before each starts), the proxy's image (`SAX_PROXY_IMAGE`), and gVisor's differences (its flags checked, the proxy's resolvers from `SAX_DOCKER_DNS`, the sidecars' fixed addresses); `gvtrace.go`, `gvwire.go` and `gvlisten_linux.go`, gVisor's process trace (Docker's `HostCapabilities`, the pod-init config's check, the trace's socket, the hand-written decoder, the shim that names each exec's root). |
| `internal/mcp/mcptest` | Local MCP servers' sidecars for a test's stand-in for the sandbox (`runner.Launcher.Sidecars`): each the real `mcp.Host` in the test's process, init's tar unpacked and the configuration rewritten for the test's host; `Relay`, the agent's side. |
| `internal/sandbox/sandboxtest` | The conformance suite every sandbox backend runs under its live build tag (`Run`): the `Instance` contract, that `Capabilities` claims exactly the optional interfaces the sandbox implements, the claimed ones' behavior, and isolated sidecars (their own user and files, nothing of them visible to the agent); `Fake`, the do-nothing `Instance` tests' stand-ins embed. |
| `internal/proxyenv` | The proxy's config, every real value, carried in the proxy container's environment in chunks (`CountVar`, `PartVar`) rather than a file, so a run killed before teardown leaves none in its folder; and what the agent's side of the sandbox shares with the proxy and the probe (the CA paths and subject, the egress-policy header), none of it naming sax. |
| `internal/inbox` | Test inboxes: the `Driver`/`Provider` registry, Mailpit (a sidecar, the default) and the providers integrations register (Mailtrap), refused providers by name, and parsing raw RFC 5322 mail (bodies, headers, attachments by hash). The runner opens a provider before Reset and turns messages into `rec.Email` events (`internal/runner/inboxes.go`). |
| `internal/inbox/mailtrap` | Mailtrap's Email Sandbox inbox provider (`-inbox mailtrap`), registered by `integrations/mailtrap`. |
| `internal/harness/claudecode` | Drives `claude -p --output-format stream-json` and parses its stream into events (Skill calls and Read as their own; WebSearch with its answer's text and domains) and the turn's tokens (`modelUsage`, a running total). |
| `internal/harness/codex` | Drives `codex exec --json`, parses its events, and after each turn reads its rollout (`rollout.go`: copied out of the sandbox, read confined, removed) for the turn's web reads in full (every query, each result, every open and find, refs resolved across turns or read as URLs, output the model wrapped in JSON unwrapped, repeated finds in a page one read) and the model; prices tokens. |
| `internal/harness/agy` | Drives `agy -p` (stream-json in and out) on the Gemini API, parses its step events (read_file as file reads), reads its own conversation transcript after a turn that searched for the searches' results (`transcript.go`, copied out and removed), prices tokens; names agy's state directory. |
| `internal/harness/opencode` | Drives `opencode run --format json` (the message on stdin, `--session` to resume), parses its tool, text and step-finish parts (apply_patch as edits, MCP tools split by server name), reads its subagents' sessions with `opencode export`, prices tokens and its searches (at the search provider's price); names OpenCode's state directories. |
| `internal/harness/pi` | Drives `pi --mode json -p` (the message on stdin, `--session-id` chosen up front), parses its tool executions (codemode scripts' inner calls included) and assistant messages, prices tokens. |
| `internal/harness/cursor` | Drives `cursor-agent -p --output-format stream-json` (the message as its one argument after `--`, `--resume` with the chat the first turn's stream named), parses its tool calls (protobuf JSON: shell, read, edit, delete, web search and fetch, MCP, a subagent's steps) and text segments, the turn's tokens, prices them and its searches by the model; names Cursor's state directories. |
| `internal/harness/chat` | The chat harness: an agent loop on the host over an `llm.ToolModel` (parallel calls, the iteration cap, truncation, `<server>__<tool>` names), an MCP client whose stdio sessions are commands in the agent's container (`Execer`, the tap), the system prompt and its source, the JSONL transcript, each response's text as a narration, pricing. |
| `internal/price` | The price table for harnesses that report tokens (Codex, agy, OpenCode, Pi, Cursor, chat), the judge and the memory baseline: per million tokens, and per 1,000 web searches the provider bills apart (`WebSearch`, `Tokens.Searches`), and long-prompt tiers (`LongAbove`; `CostRequests` prices a turn request by request); the built-in table (`Default`, `default.json`, embedded; `PRICES.md` beside it gives each price's source), `-prices` laid over it (`Table`, which keeps a built-in search fee an entry omits), `Load`, `Price.Cost`, and `SearchFeeOr` with `OpenAIWebSearch` (Codex's searches when the model has no fee), `GoogleWebSearch` (agy's) or `HighestWebSearch` (the highest of them: searches outside the model's provider). |
| `internal/prebuilt` | The Linux helpers (`cmd/sax-proxy`, `cmd/sax-mcp-tap`, amd64 and arm64) a release `sax` binary carries, embedded under the `saxprebuilt` tag from `bin/` (written by `tools/release binaries`, never committed): `Available`, `Extract` (into the build cache under the helper's sum, checked against `SHA256SUMS`; a mismatch is an error, never a reason to build), `Gzip` (deterministic). `sandbox.BuildLinuxFor` uses them before `go build`, so a release binary runs agents with no Go toolchain. |
| `internal/saxmod` | The module a released sax builds its own commands from: `Released` writes a `go.mod` requiring sax at a version and the two `go.sum` lines a `-mod=readonly` build needs, from `go mod download -json` (checked against the binary's own sum). sax-check's proxy build and `tools/release check` use it. |
| `internal/saxhook` | Typed factories package `sax` sets in its init: `Suite` (a suite lowered as `Main` does, for `cli.JudgeRun` in the tests of `checks` and `cmd/internal/saxcmd`, and `saxtest.Findings`) and `Case` (one case as `saxtest` reaches it: judging, Drive, guards), so `saxtest` reaches unexported evaluation without growing the public API; and for `saxconfig` and `checks`: `At` (a config's JSON place for validate), `Builtin` (a built-in check's assertion), `InScope`, `StepClient`, `HoldsSecret`, `EmptyRecord` and `FollowUps`. |
| `saxtest` | Running checks, validation, guards (`Blocks`, `BlocksCall`) and Drive (`Drive`) under `go test`, and the manifest a suite's golden test pins (`Manifest`). |
| `ready` | Keyless readiness: what an attempt did before a working key would have mattered. `Wall` says whether an answer was the product turning the key down (401 or 403, a 400 or 422 naming the key, a GraphQL, JSON-RPC or MCP auth error, a 2xx that refuses it, or a `Refusal` the credential declares), never an edge's block, a page or sax's own refusal. Reads records (`rec`) without importing package `sax`, so the grader and readers of run folders (hosted) share it. |
| `ready/words` | How a keyless attempt's readiness up to auth is said to people: the stage line (`StageLine`, `Counts`: "Use, without a key: N of M agent runs did everything up to the key. K got stuck before it. J couldn't be told."), each attempt's words (`Attempt`: "Got to the key", "Stuck before the key", "Can't tell") and what a keyless run leaves untested (`NotTested`). Imports nothing of sax, so sax's text output and the hosted report share one copy. |
| `results` | The run folder's files as public, read-only types (aliases of `rec`, `verdict` and `runfiles`', the check's `report.json` included), `Load`, `Walk` and `LoadSelection`, decoders from bytes (`DecodeRecord`, `DecodeReport`…, `ErrNewerSchema`), the run-folder rules (`CommittedRuns`, `Skipped`, `ReadRegular`) `SpendOf`, and `SummarizeAttempts` (the summary's Succeeded block for runs with no `report.json`): for a program that runs sax as a child process, or reads a stored run folder, and reads what it left. |
| `scan` | Secrets of a known shape in a run folder's files, for a program that reads them as bytes (`New`, `Scanner.Scan`, `Scanner.Redact`, `Substitute`): `internal/detect`'s built-in and declared formats over each text raw, escaped (`redact.EachUnescaped`) and in its base64 runs decoded, twice deep; a `.json` file string by string with each string's path, a `.jsonl` file line by line; spared values in their escaped spellings; findings that name a file, line, path (only `rec`'s member names shown) or offset and a format, at most `MaxFindings` a file. Pure: bytes in, no network, environment, file or process (`TestScanIsPure`). |
| `saxasset` | A folder a config names (a starter repo, a reference, setup files, grading commands) as a digest-bound archive (`Pack`, `Extract`, `Caps`, `CheckPath`, `NestedArchive`): a deterministic tar.gz of plain files and folders, modes normalized, no `.git`, no case-fold collisions, caps per kind checked while reading, every file scanned by `scan`. `sax-check config pack` writes them; a hosted service extracts and re-packs uploads with it. Imports `scan` alone. |
| `checkconfig` | `vendor.json` for programs (docs/check/config.md): its types, `Decode` from bytes, `Validate` with a `Problem` per field (`Field`, `Code`, the message sax prints), and the pick prompts' character and name checks (`neutral.go`), the precheck's offline refusals (`Precheck`: a guard blocking the docs or home page, what a harness refuses, entries expired by a given day, a key of unknown shape). `Estimate`: the cold estimate (or from `HistoryOf` earlier runs), a line per harness with its provider and one for the classifier, given the harnesses, models, classifier and prices. No file, environment, clock, network or program of its own (`TestPackageDoesNoIO`); `cmd/internal/saxcmd` wraps its `Config`. |
| `saxconfig` | A config of cases, a config suite in the code (docs/check/config-suites.md): `Load`/`Open`/`Parse` build a `vendor.json`'s cases into a `*sax.Suite` with sax's own values (no second evaluator), every problem a JSON Pointer (`Problem`); `Hooks` for the Go a config names, refused when none are given; setup and cleanup steps (`steps.go`) run through a credential's `Setup.Client` within their bounds; `Config.RunTests` and `RunGuardTests` for a config's own tests; `Schema`, generated from the loader's tables (`TestSchema`). |
| `apianswer` | Reads an API's answer to a request, from its status, headers and body alone: whether a CDN's or WAF's edge gave it in the API's place (`EdgeBlockOf`), whether a JSON body turns the key down (`AuthRejectionShaped`), and whether a JSON-RPC answer is an auth error (`RPCAuthError`). Imports nothing of sax, so `checks` (which imports no internal package) and `ready` share it. |
| `checks` | The check pack: ready-made questions about a record that take judgment of their own, over its public events (`DocsRead`: pages opened on the docs hosts that sax's proxy saw, fetched, shell GETs answered with a page, installed SDK docs, each page once with every way read; `DocsFound`, `DocsSearches` and `SiteHosts`: what the agent's own web tools on the model provider's side found, kept apart; `DocsSeen`: search results shown; `UsedDocs`: doc-only facts in the agent's work, and whether cited pages were read; `FirstRequests` and the keyless measures; `Deprecated` and `Missing` over a vendor's `Rule`s; `Misses`, `Redirects`, `Installs`, `ManifestDeps`, `AuthAnswers`, `EdgeBlocks` (and `EdgeBlockOf`), `DotfileReads`, `KeyInFiles`, `ExecutionFriction`, `LastCalls` and `LastCallsConfirmingDeletes`; and the smaller readers `Text`, `Pattern`, `NoSuchHosts`, `AuthErrorBodies`, `FirstRequestOf`, `FirstRequestsTo`, `KeyEnvVars`, `KeylessOutcome`, `PlaceholderHosts`, `FetchToolReads`, `EmptyTunnels` and `EndpointMatches`). Kept out of `Record`. |
| `integrations/onepassword` | A suite's opt-in to 1Password secret references (`op://`): its init registers `internal/secrets/onepassword`. Imported for its side effect. |
| `integrations/gcp` | A suite's opt-in to Google Cloud: Secret Manager references (`gcpsm://`), `gs://` run storage and `gs://` leases; its init registers `internal/secrets/gcpsm`, `internal/store/gcs` and `internal/lock/gcslease`. |
| `integrations/jev` | A suite's opt-in to the jev judge; its init registers `internal/llm/jev`. |
| `integrations/mailtrap` | A suite's opt-in to the Mailtrap inbox provider; its init registers `internal/inbox/mailtrap`. |
| `internal/authoring` | The guidance for writing a v2 config that `sax help <topic>` prints: a topic at a time (`Topics`, `Text`, `Index`), with a passing and a failing example of each case shape (`Example`, `FailsWith`) that `config check` must pass or refuse by the code the example names (`TestExamplesCheck`), and the worked examples' references (`Reference`, `References`). Embedded text, no I/O. |
| `internal/checkcatalog` | Every check sax's report holds, in report order: its ID (as constants the probe and `cmd/internal/saxcmd` name checks by), readable name, stage, sources (probe, agents, pick, gate), kind (hard blocker, finding or fact) and the outside requirements it answers (`Ref`, runfiles' `CheckRef`: AgentReady's `AR-*` IDs, docs/check/standards.md), and one plain sentence on why it matters (`WhyItMatters`, which the summary's issues carry); `Lookup`. Plain data. |
| `internal/summary` | `report.json`'s summary (docs/run/results.md, "The summary"): Picked, Succeeded and Readiness kept apart, the same in version 2's `pillars` object (every pass by its basis) and by stage, find, pick and use (`by_stage`, `runfiles.ByStageOf`), a line per stage, the issues ranked by their evidence, what the run didn't measure and a fixed brief, from a finished report and each attempt's settled state (`AttemptOf`, `Succeeded`, `Build`). Pure: no I/O, no model; every outside string made one line before it enters the brief. The Succeeded block itself (`SummaryAttemptOf`, `SummarizeSucceeded`) is in `internal/runfiles`, so `results.SummarizeAttempts` links only the run folder's leaves. |
| `internal/mcptool` | An MCP server's tool list as a client meets it (`Tool`, `Annotations` with the spec's defaults, `Parse`) the pages it's read in (`Page`, `ReadPage`, and `Cursors` with the list's bounds, which the probe, sax's own listing in a keyed run and sax-check share), and the checks on it (`Check`, `CheckOrder`): the spec's tool shape, names, descriptions, titles and hints, the list's size and order, catch-all tools and steering wording, with server text cleaned to one line (`Clean`; `CleanMax` cuts at a byte count instead, for the crawl's titles and excerpts). Pure; the probe feeds it. |
| `internal/textfmt` | What every human-readable report shares: the marks with one meaning each (`Glyphs`, `For`, plain ASCII under `NO_COLOR`), display widths, wrapping at 100 columns, k/n cells, the two-line header and footer, dollar amounts that never round a small spend to $0.00 (`Money`), and model IDs as a person reads them (`ModelName`). |
| `internal/stats` | The interval arithmetic reports share: `Wilson` (one proportion's 95% interval) and `Newcombe` (the Newcombe-Wilson interval for a difference of two, its squares converted so they aren't fused), with `Z95`. A standard-library leaf, so `internal/measure` and `internal/clicontract` compute the same numbers without importing each other. |
| `internal/clicontract` | The command forms' output contract (docs/check/output.md): one model of what a command did (`Output`: the header, stages, cases, pairs and the other tables, the result, not tested, next), its JSON `Envelope`, and `Render`, which prints it as compact text, `-v` text (facts and evidence indented below each row) or one JSON object; `Validate`, and the error-code registry (`Codes`, `NewError`; docs/check/errors.md). Does no I/O and detects no terminal (the caller passes a `Style`); never imports `sax` or `internal/measure`. |
| `internal/refusal` | The typed record of a refusal that needs a person's answer or that a hard cap made (`Record`: kind, code, the exact notice, the flags that answer it), written atomically to the file `SAX_REFUSAL_FILE` names when it is set (it crosses into child processes) and nothing otherwise, and read back by the command that set it (`Write`, `WriteFile`, `Read`). Written by `measure.CostCheck.Allow` (the spend question, or a hard cap's refusal), `cli`'s exits on a cap's stop or a spend plan's money, `-prices` without its code, and `saxcmd`'s live-key notice (`checkLive`), `config record`'s approval (never its code), its own estimate over `-max-usd` and its caps. A standard-library leaf. |
| `internal/outrec` | The typed records of what a command planned or checked, for the new forms' output (docs/check/output.md): an estimate by stage (`Estimate`, its cases and what it is priced from), the key a plan would use (`Key`, a name, never a value), a `validate --live` reference run and a `validate` finding (`Item`), appended as JSON lines to the file `SAX_OUTPUT_RECORDS` names when it is set (it crosses into child processes) and nothing otherwise (`Write`, `Append`, `Read`). Written by `measure`'s run, pick and fix estimates, `cli`'s validate and `validate -live`, and `saxcmd`'s check estimate, live-key notice and unsampled cases. A standard-library leaf. |
| `internal/saxrev` | The revision of sax a binary was built from (`Rev`): a link-time `Stamp`, else the build info (the commit when sax is the main module, the version or pseudo-version's commit when it's a dependency), else the commit of the git checkout its source was compiled from (`go test`, `go run`, a `replace`), else `unknown`; `Label` is the header's `sax 1a2b3c4d` or `sax (unknown revision)`. Recorded as `sax_rev`. `Version` is what `-version` prints (`Info.Line`): the version and full commit, a release's from its link-time `Stamp` and `Commit`. |
| `internal/crawl` | The site crawl `sax config crawl` runs: what a crawler is asked for and returns (`Job`, `Page`, `Result`, the `Crawler` interface), the crawl's scope (`Scope`: hosts on `domains`, a sign-in, app or user-content host or path never in it), the one filter every crawler's pages go through (`Filter`: sign-in, scope, a bot wall's challenge, status, HTML, a sign-in form, `noindex`, duplicates, the caps), and `inventory.json` (`Inventory`, `Entries`: each page's kind, surfaces, title and excerpt, cleaned and scrubbed; `Read`, which cleans again; `Situations`) with `crawl.json` (`Evidence`); and what every hosted crawl service shares (`service.go`, `jobs.go`): its key (`Key`, `ResolveKey`), a client that reaches only its fixed origin (`ServiceClient`: no proxy, no redirect, public addresses at dial time, HTTP/1.1, 16 MiB an answer), and `Service`, the `Crawler` that runs one job per seed host within the pages, time and micro-dollar budget left, checks the hosts' addresses first and redacts the key from what a job returns. |
| `internal/crawl/firecrawl` | The Firecrawl crawler (`-crawler firecrawl`): crawl jobs on Firecrawl's v2 API, its origin, request body, price and parsing fixed in code; creates a job once, polls it, cancels it at its deadline, on Ctrl-C or past its limit, and reads its pages, rebuilding each next page's request from the origin. |
| `internal/preflight` | `sax test --full --keyed`'s preflight: before any keyed attempt, one read-only request per check through an in-process `internal/proxy` (127.0.0.1, the key's placeholder swapped within its scope, guards and the egress filter on, recorded and redacted in the run folder's `preflight/`), no redirect followed, one retry for a GET or HEAD; each answer judged from the recorded line (a guard's block, sax's refusal, an unswapped key, a bot wall) before its status; results `pass`, `setup_failure`, `inconclusive` or `skipped`, and the conditions on a JSON answer (`Cond`, `Holds`). |
| `internal/brief` | `sax test <domain>`'s brief: readers over what the static probe's client reads (`NewClient`, `Run`): the OpenAPI spec (servers, security schemes, operations through local `$ref`s), the MCP server's tools, `llms.txt` and docs pages, and where agents look when the docs render with JavaScript (`discover.go`); the drafts derived from the spec's structure, the author's checklist, and brief.md and brief.json (`Markdown`, `JSON`). |
| `internal/probe` | sax's static probe (`sax test find`): `Client`, an HTTP client with the probe's envelope (GET, HEAD and the MCP handshake's POST only, no credential headers, HTTPS and public addresses only at every dial, robots.txt obeyed, one request a second per host, a request cap, every request kept as evidence), and the checks over a vendor's public surfaces (`Run`: robots.txt, blocking layers, text without JavaScript, redirects, OpenAPI discovery and parsing, pricing text, honest 404s and error formats, the API's unauthenticated answer and user-agent treatment, the MCP handshake (`server/discover` first on 2026-07-28), OAuth discovery and the tool list, paged within bounds and judged by `mcptool`), and the published-standards checks (well-known documents and page markup an outside standard names, observed only); `home_hosts`, the hosts on `domains` the home page links to; what was observed as structured values (`observed_state` on `pricing_text` and `openapi-findable`, the report's `llms_txt`, `sax_rev` and `target`: `observed.go`); and what the crawl's filter reads of a body with no status (`ChallengeBody`, `SignInFormHTML`). |
| `internal/repocheck` | Tests only: the repository's own checks (the docs' links, names and word budgets, publishable names, function lengths, doc comments, this table, what the public packages and the core link), run from the module's root. |
| `cmd/internal/saxcmd` | The `sax` command's code (`Main`): the check pack from a `vendor.json` (docs/check): the config and its validation, a suite per mode built from it and run through `sax.Main`'s `cli.Main` (child process for `sax test --full`, whose keyed runs also list the `mcp` server's tools, `keyedlist.go`; in-process for the `suite` entry point the other commands lower to), env-precheck, the estimate, the static probe, the site crawl (`crawl.go`: `sax config crawl` and `sax config inventory`), and the report: every catalog check's result (`results.go`) and the text and JSON that list them. A new form whose translation names a builder in `contractCommands` (`contractdispatch.go`) prints the output contract (docs/check/output.md): `runContract` runs its lowered operation with that operation's stdout captured and discarded (its `contractCommand.folder` a temporary folder when the form saves nothing), its `build` makes a `clicontract.Output` from what it wrote (`contractfind.go`: `sax test find` and `sax test <domain>` from `probe.json`), and `emitContract` prints it once; a build that fails prints the operation's own stdout, with a warning. A later command joins by setting `translation.contract` and adding its `contractCommand`. |
| `cmd/sax` | The `sax` command: `saxcmd.Main("sax")`. |
| `cmd/sax-check` | `sax` under its old name for one release: `saxcmd.Main("sax-check")`, which says the new name in a note. |
| `cmd/sax-proxy` | The proxy's entry point (cross-compiled for Linux), and `-selftest`, the start self-test's probe from the proxy's container. |
| `cmd/sax-mcp-tap` | The relay's entry point, cross-compiled for Linux like the proxy and copied into the agent's container as `/usr/local/libexec/mcp-relay` (runnable, not readable): `sax-mcp-tap --server <name> -- <cmd>` relays the session to the server's sidecar its configuration names (a server without one is refused), and for the chat harness `--remote <url>` (`mcp.Bridge`). In a local server's sidecar it is `mcp-host` (`serve`, `init`, `records`, `stop`). |
| `cmd/fake-oauth` | The fake OAuth server's command (image `sax/fake-oauth:9`), a service for the simulated person's tests and cases: `serve`, `init` (each init replaces the configuration), `health`. |
| `tools/gendocs` | Writes the generated reference, `docs/run/flags.md` and `docs/run/schemas.md` (`go generate`, `sax.go`). |
| `tools/release` | Tags a release: sax's `vX.Y.Z`, then the Modal backend's `backends/modal/vX.Y.Z` one commit later, its `go.mod` requiring that sax and its `go.sum` holding its lines; `check` is the release guard's (docs/run/modal.md, "Releasing"). Never pushes. |
| `tools/imageindex` | Checks the image indexes `release-images.yml` publishes: a published version is reused only if it holds exactly linux/amd64 and linux/arm64 and is annotated with this repository as its source (a shape check, not a signature); a new one must hold the digests the run pushed, each image's configuration built for the platform it's published under. |

Two directions are fixed: the internal packages never import `sax` (`go list -deps ./internal/...` shows it), and
the leaves import nothing of ours: `verdict`, `pattern`, `redact`, `query`, `conffmt`, `gcp`, `price`,
`netguard`, `proxyenv`, `saxmod`, `optin`, `checkcatalog`, `mcptool`, `textfmt`, `saxrev`, `sse`, `gradetrust` and `harness/lineio`; `rec` imports only `proctrace`, itself a leaf, for the run's process trace. Above them (the [generated list](#sizes-and-imports) has the whole list,
checked by `TestPackagesDoc`): `fakeoauth` imports only `netguard`, and `mcpauth` `netguard`, `pattern` (for `CanonHost`) and `redact` (`ShownURL`, for its errors), as `endpoint` does `pattern`; `probe` those two, `checkcatalog`, `mcptool`, `query` (for the JSON-RPC 2.0 envelope its answers are read by) and `sse`; `crawl` `probe`, `mcptool`, `redact`, `detect`, `netguard` and `secrets`, and only `crawl/firecrawl`, `cmd/internal/saxcmd` and `checkconfig` (the crawl block's scope, never a crawl) import it; `scan` imports `detect`, `redact`, `rec` (the member names a path shows) and `standin` (for its substitute marker); `mcp` only `query`,
`rec` (its owner redacts a tool call's arguments, `Tracker.JSON`) and `sse`; `store` and `lock` only `optin`, and `secrets` `optin` and `redact`; `llm` imports `optin`, `redact`, `secrets` and
`verdict`; `sandbox` only `proxyenv`, and `inbox` only `optin` and `sandbox` (for `Sidecar`). An integration's internal
packages (`secrets/onepassword`, `secrets/gcpsm`, `store/gcs`, `lock/gcslease`, `llm/jev`, `inbox/mailtrap`) import the
registry they join and leaves (`gcp` is imported by the gcp integration's three alone), and only `integrations/*`
imports them: the core links none (`TestCoreLinksNoIntegration`). `measure` imports `llm`, `lock` (the
vendor ledger's file lock), `store`, `harness` (for its traits) and leaves, and no harness driver (the root gives it each
harness's API model name, `HarnessDefaults.APIModel`, from the harness registry); `proxy` imports `mcp`, `mcpauth` and
leaves; the drivers import `harness` (registering their `Def`), `sandbox`, `rec`, `harness/lineio` and, all but the chat harness,
`harness/common` (the chat harness also `llm`, Codex `conffmt` for its `config.toml`); `runner` imports the drivers and `harness/builtin` and nearly everything below it. The evaluation shares
`pattern`, `query`, `rec` and `redact` with the proxy. `sax` imports `proxy` for its guard, condition, charge and
shim types and the checks it runs on the host (`Blocks` and `BlocksCall` for `saxtest`, `LoadShims` and `CheckShims`
for `fix`, `SpendCapBlock`), `inbox` for the providers' names and parsing, and `mcp` for a tool call's source.

The table lists every package of the module but those under `examples/` (each example suite, [examples](../../examples)),
`images/` and `backends/`, which `TestPackagesDoc` skips:

- `images` holds only tests of the images: the pins, tags and inputs offline (`pins_test.go`), what an agent finds in
  a built image under the `docker` tag (`images_docker_test.go`).
- `images/secretscan` is the command `make -C images scan-<image>` and the release workflow run on each image before
  it's pushed: it reads `docker save`'s tar and names every file holding a credential's shape or a vault's value, never
  the match. Standard library only.
- `backends/modal` is a module of its own (the Modal SDK's dependencies stay out of the root's `go.mod`): the Modal
  sandbox backend, registered as `"modal"` ([running on Modal](../run/modal.md)).

## The root package, file by file

**Public API (what suite authors read):** `sax.go` (package docs, `Suite`, `Case`, `Product`, `PickStudy`,
options, and `Main`, one line: `cli.Main(os.Args[1:], s.lower())`, with the `go generate` lines that write docs/run's
generated reference through `tools/gendocs` and this file's size and import list), `world.go` (`World`, `Credential` and flows, `Guard`, `Pattern`),
`drive.go` (`Driver`, `Session`, `Reply` and the "asked" rules, and `Driver`/`Session`/`Grader`/`Setup`, thin wrappers
over the runner's handles), `check.go` (`T`, `Assertion`, matchers' signatures, and the judging state below), `record.go`
and `workspace.go` (`Record`'s and `Workspace`'s methods, with their docs).
`activity.go` holds the event sets, their common filters and value readers (`TestSetsAreUniform` keeps the
common filters uniform), and the event types; each set's own filters are in `filters.go`.

**Evaluation engine (pure: a record in, verdicts out):**
- `values.go`: `Val` (a value with where it came from), `Vals`, refs, equality and number rules, and a thin adapter
  over `internal/query`, which holds the path language (`a.b`, `items.*.to`, `#`, `#(k==v)`): sax keeps `matchPath`
  (its matchers at a path) and `setPath` (for synthesis).
- `matchers.go`: every matcher, each with `Match`, `Describe` and `Example` (the example drives synthesis).
- `sets.go`, `filters.go`: the generic set machinery. Each filter (`filt[E]`) carries its three parts: its words
  (a `phrase`: the text and where it goes), its evaluation (a Go closure that filters the events right away) and
  its synthesis (stored untyped in `filt[E]`, a function over any draft; a per-kind constructor such as `reqFilt`
  types it against its kind's draft, so a filter made through one without words or synthesis doesn't compile). Applying a filter adds a node to the set's `setSpec`;
  `Or` starts a new spec holding both sides, each with its own base, so a spec is a small tree. Evaluation never
  reads the spec. It describes the set in words ("a PUT to … in the turn "cancel" … happened") and tells
  synthesis what event to build. The filters every set has (`Since`, `In`, `Within`, `By`, `Earliest`…) are
  written once, generically.
- `record.go`: `Record` over `rec.Record`, turns and replies, values from state and vars, and request bodies through
  `internal/query` (by content type: JSON, forms with bracket keys, multipart, GraphQL, batched JSON-RPC, shared with
  the proxy's guards) and `internal/conffmt` (the file formats: JSON with comments, YAML and TOML subsets, `.env`).
- `workspace.go`: snapshots, globs, `.gitignore` (the starting snapshot's rules), the file-change categories (`Added`, `Edited`, `Deleted`, `Changed`), `Secrets`.
- `check.go`: `T` and the judging state: requirements, constraints, Branch and Switch arms, groups,
  metrics, the verdict roles, disagreement notes; `judgeCase` is the entry point, and `staticDecides` its static
  view (the Check judged on the empty record) of whether a run that decided nothing is advisory only. Then
  `Judge(rubric)`: which assertions are judged and whether a case's judges decide (`hasDecidingJudges`) and
  `judgeOutcome`.
- The evidence bundle a model reads is `internal/bundle`'s; `check.go` holds its glue (`Record.bundler`,
  `bundleInput`: the record, the run's redaction and the workspace as plain values). The model side (the Messages
  API call, samples, majority, the cache in `judgments.json`, keyed on the bundle with the rubric's files) is
  `internal/llm`'s `Engine`, which `Record.judge` holds.

**Validation (proving checks before spending on agents):** `fake.go` (hand-built records for `ProvedBy`),
`synth.go` (building records from a set's filters and matchers' examples, including the events a referenced value
needs; an `Or` is built from its left side, or from its right when the left can't be, each try starting from the
state before it; then one draft type per kind, `reqDraft`, `cmdDraft`, `fileDraft`…, each with the
`finish` that adds its event to the fake), `validate.go` (every requirement fails on an empty record, every constraint can be broken,
every branch is reachable, judged assertions listed or graded with `-judges`; it also sets `saxhook`'s factories
(`Suite`, `Case`) for `saxtest`, and holds the manifest's `dryHandle`, Drive and Grade played dry, and the warnings for
grading commands that run what the agent wrote, read by `internal/gradetrust`).

**Lowering (the command is `internal/cli`; the I/O half is `internal/runner`):**
- `lower.go`: `Suite.lower` (the suite as `suite.Suite`: each case's `CaseInfo`, the pick studies, budgets and
  options) and the engine (`suite.Engine`), which reads a copy of the suite per `-suite-dir`: `Refusals` (what this
  build can't run, `supported`, `-allow-live` for Live credentials, the sandbox backend's `backendRefusals`, the inbox
  provider's, `worldFindings`), `Judged`, `RunSpec` (the case's world, limits, wording and functions completing the
  `runner.Spec` the command built), `Judge` (Check over a live run's record or a saved one's, with offline Exec),
  `Validate`, `Manifest` and `CaseHash`; `caseOf` makes a pick study's one-turn case. In the same file, in turn: the
  wiring (credentials as `runner.CredentialSpec` and their templates' findings, the charges as the proxy's,
  offline Exec's config, and `installExec`, which gives `Record.Exec` the runner's offline Exec);
  `backendRefusals` and validate's sandbox findings; what a harness can't give its agent (the chat harness's
  refusals, `harnessUnsupported`, behind `supportedFor(c, harness)`, and validate's per-harness findings);
  `supported` and `liveAllowed`; the case's half of `sax.lock` (`internal/saxlock` holds the file: `caseHash` over the
  manifest's view of the case, whether an acceptance stands, and validate's lock findings); and the wording and
  World.Env templates.
- `lower_world.go`: the world's parts for the runner, with their findings: World.MCP (`mcpSpecs`, the credentials
  its servers bring, `worldCredentials`: a credential only local servers name is swapped only on their traffic, and
  validate's findings for servers and `BlockTool`; `guards.go`'s `compileToolGuard` compiles `BlockTool`);
  World.Services (`serviceSpecs`, `{{service "name"}}` through `withServices`); World.Person (`personSpec`,
  `accountSpec`, its refusals, `personUnsupported`); World.Inboxes (`InboxProvider`, `Inbox.Messages` and the emails'
  events, the provider's refusals, `inboxRefusals`).
- `guards.go`: guards as the proxy enforces them: `compileGuard` turns a guard's conditions into `internal/query`
  matchers, refs resolved when the sandbox starts (`proxyGuards`), and refuses what the proxy can't evaluate, for both
  `supported` (`guardUnsupported`) and the run.

**In `internal/cli` (the command):**
- `main.go`: `Main` and its commands (`Commands`; cancelled on SIGINT/SIGTERM); `mcpauth_cmd.go`, `mcp-auth`
  (through `internal/mcpauth` and `internal/secrets`). `run.go`: `RunSuiteCase` and `runCase`, which build a run's
  options' half of `runner.Spec`, ask the engine for the case's refusals and the rest, add the judge as `Hooks.Judge`,
  hand `runner.Run` the result and store the finished run (`putRun`).
- `judgerun.go`: `JudgeOptions` and `JudgeRun` (judging a saved run again: fetching a stored run first, writing its
  verdict back).
- `fix.go`: `fix`'s flags, the candidate's pages and shims checked against the case (`proxy.CheckShims` over its
  credentials' scopes, `CaseInfo.CredScopes`), its packages and skills read and checked, each arm's `runner.Replay`
  (the recording run, the baseline, the candidate), and the call into `measure.Fix`.
- `candidates.go`: the candidate flags `run` and `fix` share (`CandidateArgs`: `-pages`, `-pages-url`, `-shim`,
  `-package`, `-skill`, `-files`), checked against the case (`-files` through `runner.CheckFiles`); the record's list with each input's hash (`rec.Candidate`);
  `-pages-url`'s refusal of a preview on this machine or a private network; `run`'s trial settings
  (`WithCandidates`). `cost.go`: `-max-usd`, `-yes` and `-estimate-only` (`CostFlags`), the terminal's question, and `ExitCode`: 3 (refused for cost),
  0 (`-estimate-only`), 2 for a refusal before anything ran (`measure.Refused`, `runner.Refusal`), 1 for runs that
  couldn't be made once started (`measure.RunFailed`).
- `live.go`: `validate -live` (each case's Reference run in place of an agent) and printing failed requests.
- `providers.go`: the judge's, sandbox backend's and inbox provider's flags and their resolution (flag, then
  sax.lock, then the suite's option, then the default: `ResolveJudge`, `resolveSandbox`, `ResolveInbox`), the judge
  engine they make, and opening run storage and locks. `accept.go`: `accept` (through `saxlock.Accept`, with the
  engine's case hash and manifest) and a run's options from `sax.lock`.
- `measure.go`: the translation to `internal/measure` (below).

**In `internal/runner`:**
- `runner.go`: `Spec`, `Hooks`, `Run` (the envelope, its teardown deferred), credentials and placeholders, `collect`,
  `stop`. `Run`'s phases, each in a file named for it: `folder.go` (`openFolder`), `locks.go` (`acquireLocks`),
  `seed.go` (`seedWorkspace`: the starting repo, skills, the harness's home), `world.go` (`startWorld`: credentials,
  sidecars, inboxes, services), `reset.go` (`reset`, `cleanupOnce`), `session.go` (`sessionPhase`) and `conclude.go`
  (`conclude`: notes, Cleanup, Judge, redaction, save).
- `handles.go`: `Handle`, `SetupHandle`, `GradeHandle`, `JudgeHandle` and the run's implementations; `turn`.
- `start.go`: the sandbox's start (the proxy's build and config, the agent's environment, Prepare), reading the
  proxy's record and attributing its requests to turns; `Launcher.Start`, the stand-in for tests.
- `toolslist.go`: sax's own `tools/list` of a remote MCP server (`Spec.ListTools`, `sax test --full --keyed`'s runs), made
  before the first turn through `sax-mcp-tap`'s bridge in the agent's container, so it goes through the proxy.
- `harness.go`: the run's harness from the registry (`lookupHarness`), its session (`harnessSession`: the session
  environment, the chat harness's tool model through `llm.NewToolModel` or `Launcher.ToolModel` in tests), the files
  it writes its configuration to, its turns' notes (`play`, `noteTurn`), and its hosts and key scope.
- `chat.go`: the refusal of Give and Handover of a credential no MCP server holds, for a tools-only harness.
- `harnessstate.go`: removing a harness's own state (agy's binary stores) from the home snapshot and the run folder.
- `limits.go`: the timeout watcher and kill, turn and spend limits, what stopped a run.
- `grade.go`: Grade's commands in the agent's container and what only grading sees, each command's requests its own
  (`start.go`'s `newRequests` takes the proxy's lines in the order written, from where the record last took them;
  the harness's late traffic joins the record's, during grading or after the sandbox stops: `lateRequests`).
  `start.go`'s `attribute` labels Claude Code's WebFetch the harness's: a GET or HEAD with user agent `Claude-User` (`fetchUA`) and no credential for exactly the URL a transcript WebFetch asked for (host lower-cased, without a trailing dot or the scheme's default port; path and query as written; an http ask also matches its https upgrade: `fetchKeys`) at most 5s after and 2 minutes before it (one request per ask), or a same-host redirect such a request got leads to (`fetchPages.claims`, at most 10 hops; only for the session's requests), never the user agent alone; and so a CONNECT with no headers (a tunnel that never opened), never one whose client rejected the proxy's certificate (`tls`), when the harness fetched its host within 10s before it and the agent started no command in that time (`fetchTunnel`; only for the session's requests, never grading's). A command started earlier and still running isn't seen, since commands carry their start only.
- `mcp.go`: World.MCP in a run: the servers as each harness's configuration names them (`mcpEntries`, written by
  its `WriteMCP`: Claude Code's `--mcp-config`, Codex's `[mcp_servers]`, agy's `mcp_config.json`), the tap's
  configuration and mounts, the proxy's part, and the world's
  servers' tool calls read from the taps and the proxy (the harness's report of them dropped). `handover.go`:
  `Session.Handover` (each turn's environment, `turnSandbox`).
- `credentials.go`: `CredentialSpec`, the run's real values and the redactor over them, the passed-tokens list,
  `SavedRedactor`, `WriteRedactedJSON`; `template.go`, credentials' `AgentTemplate`s; `spend.go`, the run's vendor
  spend (the proxy's count after Grade plus `Grader.Client`'s meter, `rec.Record.VendorUSD`, the note; grading's own
  count and cap with `Spec.GradeVendorUSD`, `rec.Record.GradeVendorUSD`) and the cross-run vendor budget's cap and stop
  (`Spec.VendorLeft`). `start.go`'s `client` is `SetupHandle.Client`'s and `GradeHandle.Client`'s host-side swapping transport.
- `mcpoauth.go`: an `MCPOAuth` credential's bundle read into the run (scope, placeholder, redaction), and at
  teardown the proxy's refreshed tokens redacted and a rotated refresh token stored back, or the run's error.
- `runredact.go`: the snapshots' redaction once judging is done.
- `offline.go`: offline Exec (`NewOffline`) in a fresh `--network none` container on snapshot copies; the grading helper (`sax-grade`).
- `reference.go`: reference scripts as a harness (`sax-ref`).
- `browser.go`: World.Browser's sidecar (`BrowserSidecar`, `sax/browser`): handing it the proxy's CA and its proxy
  user once the sandbox is up, waiting for it, `BROWSER_WS_ENDPOINT`, the final screenshot, its navigations as fetches,
  and the `playwright-core` copy for `sax-ref browser`. `inboxes.go` starts the run's sidecars, the services, the
  inbox provider's, the browser's and the person's browser, in one group before Reset (`startSidecarGroup`).
- `services.go`: World.Services as sidecars (`ServiceSidecar`: health, memory cap, capabilities) and their logs
  (`SidecarLogger`). `setupfiles.go`: World.SetupFiles at `/setup`,
  put in and removed as root around Prepare (`sandbox.RootExecer`).
- `person.go`, `person_detect.go`, `person.js`: World.Person: its browser sidecar (`person-browser`, driven by exec
  alone), the fake OAuth server's init (a World.Services entry), `sax-open`, the accounts' secrets, detection during
  each turn (`watchPerson`), the tasks and the callback replayed in the agent's container.
- `replay.go`: `fix`'s arm (`Spec.Replay`): the proxy's replay config, the proxy-only mounts (the cassette read-write,
  candidate pages read-only, below `/sax/mnt`), the candidate's packages (installed after Prepare, before the start
  snapshot) and the replay notes (counts, every miss, a shim whose template failed). The candidate's skills are
  installed beside World.Skills (`runner.go`). A run with candidates and no cassette (`run -pages`) uses the same
  `Replay`; `Spec.Candidates` goes into the record.
- `candfiles.go`: a candidate's files (`Replay.Files`, `-files`): the destinations allowed (`FileRoots`), each file
  read through an `os.Root`, scanned for key shapes, `SecretFormats` and the run's real values, staged, and placed in
  the agent's container alone as `sandbox.Spec.Mounts` (the overrides folder root's, with `/etc/profile.d`'s PATH
  line), before Prepare. `persona.go`: `Handle.Persona`, a simulated user's next message from `Spec.Persona` over
  the redacted conversation.
- `keyless.go`: a keyless run (`Spec.Keyless`, `run -keyless`): the flows it refuses, each credential handed to the
  proxy as a `proxy.Keyless` (scope, token URL, placeholders, cap; never a real value) in place of a
  `proxy.Credential`, and the record's `keyless` counts and note after the session.
- `snapshot.go`: the snapshots leave out dependency and cache folders (`DependencyDirs`, `DependencyPaths`, a
  `target` beside each `Cargo.toml` of the start snapshot of /work, `startTargets`) through `Instance.CopyOutOmitting`, and what a copy wrote anyway removed after; the record's
  `Omitted`; `Spec.KeepDependencies` keeps them.
- `gitrepo.go`, `skills.go`: `World.Repo` as a git repository, `World.RepoGit` and `World.Skills`.
- `Case.Exclusive`'s locks are `internal/lock`'s; `Spec.Locks` chooses (nil: local files).

**Tooling (for the people who approve and maintain suites):** `manifest.go` builds the manifest's model
(`internal/manifest`) of every case in plain words, from its fields, from Check run on an empty record, and from
Drive run dry, through a `dryHandle` in `validate.go`, or a reference run's turns, with what that can't show
(`manifest.Case.AddCantShow`), and words the World and its structured forms. `internal/manifest` prints it: `text.go` the summary a
person approves (scope and safeguards, what cases share, checks by name as the report names them, through `measure.RowNames`),
`print.go` the full text (`-v`), `diff.go` what changed since `sax.manifest.json`; `Render` chooses. Drive's
follow-up turns are read from the source by `internal/srcscan` (`followups.go`). `internal/saxlock` is `sax.lock`
(pinned images, versions and models, `pin`, `accept` with a hash of the case as collected: its literal's source,
or, for a case built from config, the code that builds the suite's cases). `internal/srcscan` reads the suite's
source: `analyze.go` (the suite's source as collected), `determinism.go` (the determinism analyzer, which also roots
at case literals built in a loop and at `c.Drive = ...` on a `sax.Case`), `sourcehash.go` (the hashes `accept`
records), `suiterev.go` (the suite's revision every run records, `suite_rev`: the case's hash, as `accept`'s, and
the suite directory's git commit and whether it's modified; the command passes it to the runner in
`Spec.SuiteRev`, and `selection.json` gets it through `measure.Suite.Revision`) and `pickleak.go` (validate's
warning for a pick study whose prompts name the product).
The authoring skill for agents is `skills/sax-author/`; the example suite it starts from is
`examples/notes` (one case, validated offline by its own tests).

**Measurement** (`internal/cli`'s `measure.go`; the rest in `internal/measure`): `measure.go` translates. It gives
measurement the suite's case metadata (`measured`), the pick studies and product as plain data, and each harness's
defaults resolved from flags and `sax.lock`. It also makes the runs measurement asks for: `caseRuns` turns a
`measure.RunReq` into a `RunSuiteCase` call, and `PickAgent` turns a `measure.AgentReq` into a one-turn case the suite
doesn't list (the engine's `caseOf`). `PickOptions` is translated to `measure.PickConfig`. In `internal/measure`:
`suite.go` (the plain data and callbacks), `sched.go` (one scheduler for repeats and picks: parallel slots under
spend caps and the vendor budgets, each run holding its share), `vendor.go` (the run folder's vendor spend ledger
across invocations, for repeats, selections and fix), `repeat.go` (`run -n`), `selection.go` (choosing cases
by label, tag, page, `-changed`; one run per case), `stats.go` (Wilson intervals, summaries), `report_load.go`,
`report.go` and `report_text.go` (loading saved runs, aggregating them, and `PrintRun`), the checklist
(`report_check.go`, its table and rows; `report_block.go`, a case's block, its header, footer and the totals;
`report_verbose.go`, what `report -v` adds; `report_names.go`, its row names: the suite's
`Assertion.As` names, else their descriptions, unique in a block and fitted to the label column; `report_pick.go` and
`report_fix.go`, the same for pick studies and fix), `report_runs.go` (`report -runs`: each run as a line of JSON,
the raw values behind the checklist's averages), `report_failures.go` (`report -failures`: each failing assertion's
evidence, bounded and redacted; `report_failures_text.go`, its text, by assertion), `report_compare.go` (what changed between two sets of runs: fix's "What changed"
and `report -compare`), `estimate.go` (the estimates and `CostCheck`, the refusal past `-max-usd`), and pick
studies in five files: `pick_catalog.go` (the products an answer may name: the product with its vendor's own
products, siblings, peers and the built-in general LLM API peer; and name, alias and domain matching),
`pick_classify.go` (the model classifier, which decides what an answer picks and names, each name's type and role, so
libraries, benchmarks and the like and absent mentions never count; matching only flags where it disagrees),
`pick_listmatch.go` (the study's `Current` and `Outdated` entries against the recommendation: words and versions,
SDK entries, a more precise `Current` entry over an `Outdated` one),
`pick_run.go` (search mode, every study's, falling back to plain on a harness without web search of its own; plain
mode with the harness's own web search off where it can be, research and memory modes, the
memory baseline's clients by harness or model, the findings) and `pick_aggregate.go` (cells split by web search,
a prompt's totals and the Named rows' folding threshold).
`pick_regress_test.go` (build tag `pickregress`) classifies saved answers again, live, to compare rule changes.

## Sizes and imports

Each package's lines of Go outside tests and its imports from the module (internal/ dropped), written from the code by
`go generate ./...`: `TestPackagesDoc` fails when they drift. A size is rewritten only once it's off by more than a quarter,
and each entry stands apart, so pull requests that change different packages don't collide here. A new package
needs its row in the table, by hand.

<!-- generated: begin (go generate ./... writes this list; don't edit it) -->

- `sax` (root): ~21k lines; imports apianswer, appfile, bundle, cli, conffmt, detect, endpoint, gradetrust, harness, inbox, llm, manifest, mcp, measure, mention, netguard, pattern, proctrace, proxy, query, ready, rec, redact, runfiles, runner, sandbox, saxhook, saxlock, secrets, srcscan, standin, suite, verdict.

- `apianswer`: 300 lines; imports nothing from the module.

- `checkconfig`: 3.1k lines; imports checkcatalog, checks, crawl, detect, harness, harness/builtin, llm, mcptool, measure, pattern, price, proxy, ready, redact, results, secrets, srcscan, standin, textfmt.

- `checks`: 2.7k lines; imports apianswer, sax.

- `cmd/fake-oauth`: 240 lines; imports fakeoauth.

- `cmd/internal/saxcmd`: ~27k lines; imports authoring, brief, checkcatalog, checkconfig, checks, cli, clicontract, configv2, crawl, crawl/firecrawl, detect, harness, integrations/gcp, integrations/jev, integrations/mailtrap, integrations/onepassword, llm, lock, mcptool, measure, nocall, outrec, pattern, prebuilt, preflight, price, probe, proxy, ready/words, rec, redact, refusal, results, runfiles, runner, sandbox, sax, saxasset, saxconfig, saxhook, saxmod, saxrev, secrets, spendplan, srcscan, standin, suite, summary, textfmt, verdict.

- `cmd/sax`: 10 lines; imports cmd/internal/saxcmd.

- `cmd/sax-check`: 10 lines; imports cmd/internal/saxcmd.

- `cmd/sax-mcp-tap`: 150 lines; imports mcp.

- `cmd/sax-proxy`: 130 lines; imports hostnet, proxy, proxyenv.

- `integrations/gcp`: 20 lines; imports lock/gcslease, secrets/gcpsm, store/gcs.

- `integrations/jev`: 10 lines; imports llm/jev.

- `integrations/mailtrap`: 10 lines; imports inbox/mailtrap.

- `integrations/onepassword`: 10 lines; imports secrets/onepassword.

- `internal/appfile`: 30 lines; imports saxasset.

- `internal/authoring`: 330 lines; imports nothing from the module.

- `internal/brief`: 2.2k lines; imports checkcatalog, mcptool, probe, sandbox.

- `internal/bundle`: 3.1k lines; imports detect, llm, proctrace, rec, redact.

- `internal/checkcatalog`: 380 lines; imports runfiles.

- `internal/cli`: 5.9k lines; imports bundle, detect, harness, inbox, llm, lock, manifest, mcpauth, measure, netguard, optin, outrec, price, proxy, ready, rec, redact, refusal, runfiles, runner, sandbox, saxlock, saxrev, secrets, spendplan, srcscan, store, suite, textfmt, verdict.

- `internal/clicontract`: 1.8k lines; imports ready/words, stats, textfmt.

- `internal/conffmt`: 1.2k lines; imports nothing from the module.

- `internal/configv2`: 7.9k lines; imports appfile, mention, pattern, redact, refpatch, saxasset, saxrev, secrets.

- `internal/crawl`: 1.9k lines; imports detect, mcptool, netguard, probe, redact, secrets.

- `internal/crawl/firecrawl`: 440 lines; imports crawl, mcptool.

- `internal/detect`: 1.8k lines; imports nothing from the module.

- `internal/endpoint`: 120 lines; imports nothing from the module.

- `internal/fakeoauth`: 1.4k lines; imports netguard.

- `internal/gcp`: 680 lines; imports redact.

- `internal/gcp/gcptest`: 270 lines; imports nothing from the module.

- `internal/gradetrust`: 390 lines; imports nothing from the module.

- `internal/harness`: 960 lines; imports llm, pattern, price, rec, sandbox.

- `internal/harness/agy`: 1.1k lines; imports harness, harness/common, price, rec, sandbox.

- `internal/harness/builtin`: 20 lines; imports harness, harness/agy, harness/chat, harness/claudecode, harness/codex, harness/cursor, harness/opencode, harness/pi.

- `internal/harness/chat`: 980 lines; imports harness, harness/lineio, llm, price, rec, sandbox.

- `internal/harness/claudecode`: 830 lines; imports harness, harness/common, price, rec, sandbox.

- `internal/harness/codex`: 1.8k lines; imports conffmt, harness, harness/common, price, rec, sandbox.

- `internal/harness/common`: 310 lines; imports harness, harness/lineio, price, sandbox.

- `internal/harness/cursor`: 910 lines; imports harness, harness/common, price, rec, sandbox.

- `internal/harness/harnesstest`: 310 lines; imports harness, llm, rec, sandbox, sandbox/sandboxtest.

- `internal/harness/lineio`: 150 lines; imports nothing from the module.

- `internal/harness/opencode`: 1000 lines; imports harness, harness/common, price, rec, sandbox.

- `internal/harness/pi`: 750 lines; imports harness, harness/common, price, rec, sandbox.

- `internal/hostnet`: 80 lines; imports nothing from the module.

- `internal/inbox`: 710 lines; imports optin, sandbox.

- `internal/inbox/mailtrap`: 340 lines; imports inbox, sandbox, secrets.

- `internal/llm`: 2.5k lines; imports optin, redact, runfiles, secrets, verdict.

- `internal/llm/jev`: 130 lines; imports llm, verdict.

- `internal/lock`: 680 lines; imports optin.

- `internal/lock/gcslease`: 440 lines; imports gcp, lock.

- `internal/manifest`: 2.6k lines; imports measure, redact, saxrev, srcscan, textfmt.

- `internal/mcp`: 3.3k lines; imports query, rec, sse.

- `internal/mcp/mcptest`: 280 lines; imports mcp, sandbox.

- `internal/mcpauth`: 1k lines; imports netguard, pattern, redact.

- `internal/mcptool`: 730 lines; imports nothing from the module.

- `internal/measure`: ~13k lines; imports detect, harness, llm, lock, outrec, price, proctrace, rec, redact, refusal, runfiles, saxrev, stats, store, textfmt, verdict.

- `internal/mention`: 50 lines; imports nothing from the module.

- `internal/netguard`: 70 lines; imports nothing from the module.

- `internal/nocall`: 20 lines; imports nothing from the module.

- `internal/optin`: 70 lines; imports nothing from the module.

- `internal/outrec`: 190 lines; imports nothing from the module.

- `internal/pattern`: 470 lines; imports query.

- `internal/prebuilt`: 220 lines; imports nothing from the module.

- `internal/preflight`: 660 lines; imports detect, pattern, proxy, query, rec, redact, runfiles, verdict.

- `internal/price`: 510 lines; imports nothing from the module.

- `internal/probe`: 5.3k lines; imports checkcatalog, mcptool, netguard, pattern, proxyenv, query, rec, saxrev, sse, verdict.

- `internal/proctrace`: 860 lines; imports nothing from the module.

- `internal/proxy`: ~17k lines; imports detect, hostnet, mcp, mcpauth, netguard, pattern, price, proxyenv, query, rec, redact, sse, standin.

- `internal/proxyenv`: 90 lines; imports nothing from the module.

- `internal/query`: 2.9k lines; imports nothing from the module.

- `internal/rec`: 1.3k lines; imports proctrace.

- `internal/redact`: 1.2k lines; imports detect.

- `internal/refpatch`: 260 lines; imports saxasset.

- `internal/refusal`: 170 lines; imports nothing from the module.

- `internal/repocheck`: 0 lines; imports nothing from the module.

- `internal/runfiles`: 3.6k lines; imports proctrace, ready/words, rec, verdict.

- `internal/runner`: ~15k lines; imports appfile, conffmt, detect, harness, harness/builtin, harness/common, inbox, llm, lock, mcp, mcpauth, mcptool, pattern, price, proctrace, proxy, rec, redact, refpatch, runfiles, sandbox, saxrev, secrets, standin, verdict.

- `internal/sandbox`: 5.7k lines; imports hostnet, prebuilt, proctrace, proxyenv.

- `internal/sandbox/sandboxtest`: 980 lines; imports proctrace, proxy, sandbox.

- `internal/saxhook`: 160 lines; imports bundle, preflight, rec, srcscan, suite.

- `internal/saxlock`: 850 lines; imports harness, harness/builtin, inbox, llm, manifest, optin, rec, redact, runfiles, sandbox, srcscan, verdict.

- `internal/saxmod`: 160 lines; imports nothing from the module.

- `internal/saxrev`: 240 lines; imports nothing from the module.

- `internal/secrets`: 1k lines; imports detect, optin, redact.

- `internal/secrets/gcpsm`: 240 lines; imports gcp, secrets.

- `internal/secrets/onepassword`: 280 lines; imports secrets.

- `internal/spendplan`: 360 lines; imports lock.

- `internal/srcscan`: 2.5k lines; imports rec.

- `internal/sse`: 120 lines; imports nothing from the module.

- `internal/standin`: 380 lines; imports nothing from the module.

- `internal/stats`: 100 lines; imports nothing from the module.

- `internal/store`: 360 lines; imports optin, runfiles.

- `internal/store/gcs`: 380 lines; imports gcp, runfiles, store.

- `internal/suite`: 230 lines; imports bundle, detect, llm, manifest, measure, pattern, rec, redact, runner, sandbox, srcscan, verdict.

- `internal/summary`: 920 lines; imports checkcatalog, ready/words, runfiles, verdict.

- `internal/textfmt`: 320 lines; imports nothing from the module.

- `internal/verdict`: 1.1k lines; imports nothing from the module.

- `ready`: 3.7k lines; imports apianswer, detect, pattern, query, redact, results, scan, sse, verdict.

- `ready/words`: 110 lines; imports nothing from the module.

- `results`: 780 lines; imports proctrace, rec, runfiles, verdict.

- `saxasset`: 510 lines; imports scan.

- `saxconfig`: ~14k lines; imports appfile, bundle, checkconfig, checks, configv2, detect, endpoint, netguard, nocall, preflight, proxy, query, ready, rec, redact, runfiles, sax, saxhook, saxrev, secrets, srcscan, verdict.

- `saxtest`: 340 lines; imports manifest, results, sax, saxhook, suite, verdict.

- `scan`: 590 lines; imports detect, rec, redact, standin.

- `tools/gendocs`: 650 lines; imports cli, results, sax.

- `tools/imageindex`: 280 lines; imports nothing from the module.

- `tools/release`: 970 lines; imports prebuilt, saxmod.

<!-- generated: end -->
