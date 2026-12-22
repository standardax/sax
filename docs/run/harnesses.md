# Harnesses, keys, models and prices

`-harness` picks the agent a run drives (default `claude-code` in Go suites, `claude-code,codex,agy` in `sax test`;
several, comma-separated, run each case on each, and a subset skips harnesses whose keys you don't hold):

| Harness | What it is | Key variable (default) | Model (default) |
|---|---|---|---|
| `claude-code` | Claude Code CLI in the sandbox | `ANTHROPIC_API_KEY` | `claude-sonnet-5-5` |
| `codex` | OpenAI's Codex CLI in the sandbox | `CODEX_API_KEY` | `gpt-6.2-sol` |
| `agy` | Google's Antigravity CLI on the Gemini API | `GEMINI_API_KEY` | `gemini-4-neon-medium` (pick studies: `gemini-helium-medium`) |
| `opencode` | OpenCode (npm's `opencode-ai`) in the sandbox | the model's provider's | `anthropic/claude-sonnet-5-5` |
| `pi` | Pi (npm's `@earendil-works/pi-coding-agent`) in the sandbox | the model's provider's | `anthropic/claude-sonnet-5-5` |
| `cursor` | the Cursor CLI (`cursor-agent`) in the sandbox | `CURSOR_API_KEY` | Cursor's own (the account's default) |
| `chat` | a chat client's agent: the world's MCP servers only, no shell, no files | the model's provider's | `claude-sonnet-5-5` |

Each harness runs in its image, which you build from `images/` on the machine whose Docker runs it:
`make -C images proxy-base claude-code codex agy opencode pi cursor chat` builds them all (name only the ones you
run). sax publishes no image of Claude Code, Cursor or agy, whose CLIs are proprietary; on Modal, push your own
([running on Modal](modal.md)).

`sax.lock` (written by `pin`) pins each harness's image, version and model ([lock](lock.md)). How each harness is
driven and turned into the record is in [the harness drivers](../internals/harnesses.md); adding one is in
[extend/harnesses.md](../extend/harnesses.md).

## Keys

Each harness reads its API key from a variable on the host: `ANTHROPIC_API_KEY` for Claude Code, `CODEX_API_KEY`
for Codex, `GEMINI_API_KEY` for agy, the model's provider's for chat, OpenCode and Pi (`ANTHROPIC_API_KEY`,
`OPENAI_API_KEY`), `CURSOR_API_KEY` for Cursor (a Cursor user API key). `-harness-key-env <var>` names another (or a
secret reference, `op://…`, `gcpsm://…`); with several harnesses, `harness=VAR,…`. The judge's key is
`-judge-key-env` (default: the harness key for an Anthropic judge of Claude Code, else the judge provider's own
variable, `ANTHROPIC_API_KEY` for Anthropic's: a Codex or agy key never goes to another provider). Keys stay on the host and in the proxy; the agent and the run folder only ever see placeholders.

## Models

`-model` (or `sax.lock`'s, from `pin`), else Claude Code and chat use `claude-sonnet-5-5`, OpenCode and Pi
`anthropic/claude-sonnet-5-5`, agy `gemini-4-neon-medium` (`gemini-4-neon`, `gemini-4-hydrogen` and `gemini-helium` thinking
variants are all in the built-in price table; agy's pick-study runs default to `gemini-helium-medium`, at half
Neon's token prices, unless `-model` or sax.lock names a model, or a `pick -runners` pair names its own), Codex
`gpt-6.2-sol` (asked for explicitly, so it never runs its account's default), and Cursor its own (the account's default
model). The judge is `claude-opus-5-5` unless `-judge-model` says otherwise.

## Prices

sax has a built-in price table (`internal/price/default.json`, each price's source in `internal/price/PRICES.md`) for
those models and the default judge. Claude Code reports its cost in dollars; Codex, agy, OpenCode, Pi, Cursor and chat report
tokens, priced from the table (Cursor's has no entries: give its models in `-prices`, confirmed as below). `-prices <file>` lays a JSON table over it, model by model, in
US dollars per million tokens:

```json
{"gpt-6.3": {"input": 2.50, "cached_input": 0.25, "output": 12.00, "web_search": 10.00}}
```

`input` is the price of uncached input tokens, `cached_input` of input read from the model's cache, `cache_write` of
input written to it (5-minute writes; left out, `input`), and `output` of output tokens, reasoning included. `long`
is a long-prompt tier (`above`: a prompt over that many tokens, cache reads and writes included, is billed entirely at
its `input`, `cached_input`, `cache_write` and `output`). `web_search` is the provider's fee per 1,000 web searches, charged for Codex's,
agy's and Cursor's searches ([web search fees](../check/spend.md#web-search-fees)); a model without one pays OpenAI's
highest published fee ($25 per 1,000) on Codex, which always searches with OpenAI's tool, Google's highest ($35 per
1,000) on agy, which always searches with Google's, and the higher of OpenAI's and Google's ($35 per 1,000) on
Cursor; a `web_search` of 0 counts as none. OpenCode's searches are charged at its search
provider's price, whatever the entry says. An entry
replaces the built-in one for its model whole, but for `web_search` and `long`, which it keeps unless the entry gives
them: when you change a built-in model's prices, give its `cached_input` and `cache_write` again, or cached tokens and
cache writes pay `input`. A run with a spend cap
(`Limits.USD`, a budget) whose model the table lacks is refused rather than counted as $0 (`Limits.VendorUSD` counts
the product's charges, which need no price), and so is a judged run whose judge's model it lacks.

A `-prices` table that adds a model or changes a built-in price is a choice for the person paying, not the agent
running sax: the command prints a CUSTOM PRICE NOTICE listing each such price (and the built-in one it replaces,
marked when it's lower) and a code, and refuses to run until it's given `-confirm-prices <code>`. `-estimate-only`
prints the notice with the estimate. A table that only repeats built-in prices needs no code. The table is read once,
so editing the file afterwards changes nothing, and each run's `record.json` lists the custom prices it used
(`custom_prices`), which the report's cost line names. A turn
that ends before the harness reports what it spent (killed by a time limit, a crash, a cut stream) is counted by the
usage streamed during it, which may undercount, or, when the time limit cut it with nothing streamed, at what was
left of the run's cap; the turn's `spend` in `record.json` says which ([guards and spending](../author/guards-and-spending.md)).

## OpenCode and Pi

`-harness opencode` and `-harness pi` run two open-source coding agents that work with many model providers. Their
model is `<provider>/<model ID>`: the provider (`anthropic`, `openai`, or one of the open-model providers below), then
the model's ID as the provider's API names it, e.g. `anthropic/claude-sonnet-5-5` (the default) or
`openai/gpt-6.2-sol`. A model naming another provider is refused before the run. The key variable defaults to the provider's (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`), and
the agent sees it under that name, as a placeholder the proxy swaps only on that provider's API. Each tool knows the
models of its own catalog: OpenCode 1.19.6 has `openai/gpt-6.1-sol` but not `gpt-6.2-sol` (a model its catalog
lacks fails the turn: "Model not found"), Pi 1.8.0 has both.

What each records, and what neither has:

- **Web search:** neither has one (OpenCode's `websearch` is on only for its own provider), so a pick study's
  plain and search modes are the same on them (`WebSearch` is "off"). OpenCode's `webfetch` is a page read
  (`fetches`); Pi has no web tool, so its agent reads pages with `curl`, a command (the proxy records the request
  either way).
- **Skills:** both load `World.Skills` (and `fix -skill`) from `~/.claude/skills`. OpenCode's `skill` tool is a skill
  load; Pi loads a skill by reading its `SKILL.md`, recorded as a read and a skill load.
- **MCP servers:** both take the world's servers (stdio and streamable HTTP; Pi refuses an SSE server). Pi's agent
  calls them from `codemode` scripts, its default; the calls are recorded by the server's `mcp-host` (a local server) or the proxy (a remote one),
  as for any harness.
- **Cost:** tokens per model response, priced from the table (cache writes at the model's `cache_write` price, its
  input price without one). OpenCode's title for a new session (one short request on the provider's small model,
  `claude-haiku-5-5` for Anthropic) isn't in its output, but the proxy meters it with the rest of the harness's model
  calls, and the run's spend is the more of the two figures
  ([guarantees](../guarantees.md#recording-what-a-run-keeps), "The harness's spend"). OpenCode's web searches, when its search is on, are charged at
  the search provider's published price for each call ([web search fees](../check/spend.md#web-search-fees)).

### Open models

OpenCode and Pi also run the open models that OpenRouter, Fireworks, Baseten and Together serve, and any model behind
an OpenAI- or Anthropic-compatible API. The model is still `<provider>/<model ID>`, the model ID exactly as the
provider's API and model pages name it, so it can be copied from the provider's documentation:

| Provider | `-model` | Key variable | The key may reach |
|---|---|---|---|
| OpenRouter | `openrouter/<vendor>/<model>`, e.g. `openrouter/qwen/qwen3-coder-next` | `OPENROUTER_API_KEY` | `openrouter.ai/api/*` |
| Fireworks | `fireworks/accounts/fireworks/models/<model>`, e.g. `fireworks/accounts/fireworks/models/kimi-k3` | `FIREWORKS_API_KEY` | `api.fireworks.ai/inference/*` |
| Baseten | `baseten/<org>/<Model>`, e.g. `baseten/zai-org/GLM-5.4` | `BASETEN_API_KEY` | `inference.baseten.co/*` |
| Together | `together/<org>/<Model>`, e.g. `together/moonshotai/Kimi-K3.1-Pro` | `TOGETHER_API_KEY` | `api.together.xyz/*` |
| any OpenAI-compatible API | `openai-compatible/<model>` with `-provider-url https://host/v1` | `MODEL_API_KEY` | the URL's host, under its path |
| any Anthropic-compatible API | `anthropic-compatible/<model>` with `-provider-url https://host` | `MODEL_API_KEY` | the URL's host, under its path |

Why this naming: the part after the provider is the ID the provider's API takes and its pages show, so it's never a
translation sax maintains; the provider in front chooses the key, the hosts it may reach and the price, and is the
same form both tools use (`provider/model`). sax turns its provider names into each tool's (OpenCode calls Fireworks
`fireworks-ai` and Together `togetherai`; Pi `fireworks` and `together`). A model the provider serves that the tool's
catalog doesn't list yet still runs: sax writes it under its provider in OpenCode's configuration, and Pi runs an
unlisted ID as a custom model. For a
compatible API it writes the provider itself (OpenCode's `opencode.json` provider with `@ai-sdk/openai-compatible` or
`@ai-sdk/anthropic` and the base URL; Pi's `models.json` provider with `openai-completions` or `anthropic-messages`),
reading the key from `MODEL_API_KEY`. `-provider-url` must be `https://` on the API's public host name, with no
credentials, query, fragment, escapes, dot segments, `;` or `*`; an IP address in any spelling and `localhost` are
refused, so the key never goes to this machine, a private network or a cloud metadata service by address. It's
refused for any other model on OpenCode and Pi.

The key is the run's harness key, as for every harness: `-harness-key-env` names the host variable (default the
provider's variable above), and the agent sees a placeholder under the provider's variable that the proxy swaps only
on the provider's API.

**Models served and priced** (checked 2026-12-05 and, for OpenRouter's hosts, 2026-12-06: OpenRouter's model list
and each model's hosts, `openrouter.ai/api/v1/models/<id>/endpoints`, and the pricing pages `fireworks.ai/pricing`, `baseten.co/pricing`, `together.ai/pricing`; prices in US dollars per
million tokens, input / cached input / output, a dash where the provider lists no cached price, which sax then prices
at the input price). Each is in sax's built-in table under its full `-model` name; `-prices` overrides any.

| Family | OpenRouter | Fireworks | Baseten | Together |
|---|---|---|---|---|
| Qwen coder | `qwen/qwen3-coder-next` 0.12 / 0.07 / 0.80 | not served | not served | not served |
| DeepSeek | `deepseek/deepseek-v4.1-flash` 0.30 / 0.006 / 1.20 | `accounts/fireworks/models/deepseek-v4p1-flash` 0.30 / 0.006 / 1.20 | `deepseek-ai/DeepSeek-V4.1-Flash` 0.30 / 0.007 / 1.20 | `deepseek-ai/DeepSeek-V4.1-Flash` 0.30 / 0.006 / 1.20 |
| Kimi | `moonshotai/kimi-k3.1-pro` 2.00 / 0.20 / 10.00; `moonshotai/kimi-k2.7-code` 0.95 / 0.19 / 4.00 | `accounts/fireworks/models/kimi-k3p1-pro` 2.00 / 0.20 / 10.00 | `moonshotai/Kimi-K3.1-Pro` 2.00 / 0.20 / 10.00 | `moonshotai/Kimi-K3.1-Pro` 2.00 / 0.20 / 10.00 |
| GLM | `z-ai/glm-5.4` 1.40 / 0.26 / 4.40 | `accounts/fireworks/models/glm-5p3` 1.40 / 0.26 / 4.40 | `zai-org/GLM-5.4` 1.40 / 0.18 / 4.40 | `zai-org/GLM-5.3` 1.40 / 0.26 / 4.40 |
| gpt-oss | `openai/gpt-oss-120b` 0.15 / – / 0.60 | listed on its pricing page (0.15 / 0.015 / 0.60), ID not confirmed | `openai/gpt-oss-120b` 0.10 / – / 0.50 | `openai/gpt-oss-120b` 0.15 / – / 0.60 |
| Llama | `meta-llama/llama-4-maverick` 0.35 / 0.17 / 1.00 | not served | not served | not served |

"Not served" means the provider's pricing page and model list showed none of that family on 2026-12-05. OpenRouter
routes each request to one of a model's hosts, which charge different prices, and its model list shows only one of
them, often the cheapest. So sax prices an OpenRouter model at its hosts' most common price (the higher of two that tie),
not the list's: Kimi K3.1 Pro's list shows 0.253 / 0.18 / 8.10, but most of its hosts, Moonshot among them, charge
2.00 / 0.20 / 10.00. A request routed to a cheaper host costs less than sax counts, one routed to a dearer host more,
and the prices move often. The newest Kimi is
K3; the K2 line's latest is `kimi-k2.7-code`, on OpenRouter only.

**Run live** on 2026-12-05 and 2026-12-06 (the example suite's `use/create-note`, 2 runs each): OpenCode and Pi on
OpenRouter (`qwen/qwen3-coder-next`) and on Fireworks (`deepseek-v4p1-flash`). Turns, tool calls, tokens and cost
matched each tool's own per-step usage, the cost matched the table above, and on OpenRouter it matched what OpenRouter
billed for each request. Pi asks for the model's whole output limit as `max_tokens`, and OpenRouter refuses a request
(402) whose largest possible cost is more than the account's credit: on a nearly empty account, OpenCode runs and Pi
doesn't. Baseten and Together are tested offline only: the runner's
configuration, keys and scopes in unit tests, and both tools against a stand-in OpenAI-compatible API
(`TestOpenModelProviderStandIn`, docker).

How they're driven and turned into the record is in [the harness drivers](../internals/harnesses.md#the-opencode-driver-internalharnessopencode).

## Cursor

`-harness cursor` runs the Cursor CLI, `cursor-agent` (the image pins 2026.12.04-3564be9), headless. Its key is a
Cursor user API key in `CURSOR_API_KEY`; the agent sees a placeholder, swapped only on the one request that exchanges
it for a session token (the token Cursor sends back is redacted from the record's `Authorization` headers, as a secret slot's value).

- **Models and spend:** `-model` is a model as Cursor's `--model` names it (`cursor-agent --list-models` lists the
  account's); without one, Cursor runs the account's default. Cursor routes and bills models on the account's own plan
  and reports tokens per turn, not dollars, and sax has no Cursor prices: give the model's price in `-prices` (with `-confirm-prices`), under
  the name passed to `-model` (or, with no `-model`, the name Cursor's stream gives the model, e.g. `Auto`, which the
  run's notes show). A run with a spend cap and no `-model` is refused before it starts; with a model the table
  lacks, too. A turn Cursor reports no tokens for leaves the run's spend unknown, which stops a capped run (`Stopped`
  "usd limit"). The pinned version's stream counts input tokens apart from cache reads and writes, as Anthropic's
  API does, and sax reads them that way; cache writes are priced at the entry's `cache_write` (its `input` without one). Its web and X searches are charged at the
  entry's `web_search`, else $35 per 1,000. Cursor bills on the account's plan, so treat a Cursor run's cost as an
  estimate at the prices you give.
- **Web search:** Cursor has its own web search and page fetch, recorded as `searches` and `fetches`, and no switch a
  run can turn off, so a pick study's plain mode keeps them (`WebSearch` is "on", as for agy).
- **Skills:** Cursor loads `World.Skills` (and `fix -skill`) from `~/.claude/skills` as well as its own folders; it
  loads a skill by reading its `SKILL.md`, recorded as a read and a skill load.
- **MCP servers:** stdio, streamable HTTP and SSE, from `~/.cursor/mcp.json`, approved at start.
- **The account's setup:** Cursor fetches the account's and its team's plugins, hooks, skills and commands into
  every run, so run it on an account with none enabled; a plugin's traffic is recorded as the agent's (`shell`).
- **What it can't do:** a message over 128 KiB (Cursor takes it as one command-line argument) fails the turn; a pick
  study's memory baseline isn't run for Cursor (its models are reached only through `cursor-agent`), and the cell
  says so.

How it's driven and turned into the record, and what's not yet checked against a live run, is in
[the harness drivers](../internals/harnesses.md#the-cursor-driver-internalharnesscursor).

## The chat harness

`-harness chat` is a chat client's agent: it has only the world's MCP servers, no shell and no files, the way
Claude.ai's and ChatGPT's connectors give a model tools. Consumer chat apps' terms bar scripting them, so sax runs
its own small agent loop on the host against a model provider's tool-use API (`llm.ToolModel`: [model providers](../extend/judges.md)).
Use it for cases about an MCP server as a chat user meets it; a case that needs a workspace runs on a coding harness.

**The model.** `-model` names it, and its name names the provider: `claude-…` is Anthropic (the default,
`claude-sonnet-5-5`), `gpt-…`, `chatgpt-…` and `o<digit>…` are OpenAI (the Responses API), `gemini-…` is Gemini; or
explicitly `anthropic:<model>`, `openai:<model>`, `gemini:<model>` (`llm.ProviderOf`). Another name is refused before
the run. The key variable defaults to the provider's (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`;
`-harness-key-env` overrides, and may be a secret reference). The runner resolves it as any harness key (it's in the
redactor) but never puts it in the sandbox or the proxy's config: only the host calls the model.

### What it refuses

**What it refuses** (`supportedFor(c, "chat")`, `harnessUnsupported` in `lower.go`), before a run and in `validate`
for each harness the suite runs on (`-harness`, default the harnesses `sax.lock` pins): `World.Repo`,
`World.RepoGit`, `World.Prepare`, `World.SetupFiles`, `World.Skills`, `World.Browser`,
`World.Services`, `World.Person` and `Case.Grade`. `World.Person` is refused deliberately: the person answers what
a client opens with `$BROWSER` or prints, and chat's MCP bridge runs no OAuth and prints nothing, so an `AuthCode`
MCP server could never be signed in; and in chat, Drive is the person (`s.Say`). `Give` and `Handover` are Drive's, so a credential none of the world's MCP servers
holds is refused when the run gives it: the run is incomplete ("the chat harness's agent has no shell, only the world's
MCP servers…"). Checks that read `Commands()` or `Edits()` aren't refused: a case may read them only in a `Branch` on
the harness, and on chat the sets are empty, so a check that needs them fails as it should. `World.Env` reaches local
servers (they inherit the container's environment).

**Limits.** No web search or fetch tool of its own (Claude.ai's and ChatGPT's built-in tools aren't emulated), no
attachments, no MCP resources, prompts, sampling or elicitation, no tool approval prompts (every call runs), and a
fixed iteration cap and output limit.

How its loop, tools, system prompt and record work is in [the harness drivers](../internals/harnesses.md#the-chat-harness-internalharnesschat).
