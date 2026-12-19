# Model providers (judges, the classifier, the chat harness's model)

**To add a provider,** implement in `internal/llm` (`go doc ./internal/llm` has each contract): `JudgeProvider`
(`Name`, `Model`, `Grade(ctx, rubric, bundle) verdict.Sample`, which never returns an error: a failed call is an
undecided sample saying why; `CheckAuth`), `TextModel` (`Complete`, for pick's classifier (its own provider and model, `-classifier-*`) and memory baseline, and `Session.PersonaReply`'s simulated user, from the judge's provider and model) and
`ToolModel` (`Chat`, for the chat harness), then register an `llm.Provider` (internal: the provider lives in sax's module), built in from
`internal/llm`'s `init`, or as an integration: a package with an idempotent `Register()` that a public
`integrations/<vendor>` package calls from its `init` (`internal/llm/jev`, linked by `integrations/jev`;
[extending sax](README.md)). A provider an unlinked integration provides is refused, by `validate`, the flags and
`sax.lock`, with the import line that links it. `NewJudge`, `NewText` and `NewToolModel` build one from a `Config` (provider, model, key reference,
endpoint). A suite chooses it with `sax.JudgeWith(name, model)`, a run with `-judge-provider`.

Providers report each call's tokens through the context (`WithUsage`), which the engine adds to `judgments.json`.
Every key is a secret reference (a variable name, or a URI: "Secret sources"), held in memory only, scrubbed from
errors.

**Calls, retries and the cache.** Each call has a 5-minute timeout and is retried once: a 429 after its
`Retry-After` (seconds or an HTTP date, at most 30 seconds; 2 seconds without one), a 5xx, a 408 or a network error
after 2 seconds, an answer that can't be read at once; any other 4xx isn't retried. A 401, or a 400 or 403 whose
Google reason is `API_KEY_INVALID` or `API_KEY_EXPIRED` (`KeyRefused`), refuses the key for the rest of the process: every later sample and rubric with it is undecided ("the judge's key was refused earlier")
without a call. There is no deadline across samples and rubrics beyond the run's own context. Generative judges
get room to think besides the answer's 2,048 tokens (Gemini's thinking and OpenAI's reasoning, 16,384 each); an
answer cut short says so (Anthropic's `max_tokens` stop, OpenAI's `incomplete` status and its reason, Gemini's
finish reason) rather than reading as an unparsable reply. The cache key holds the rubric, the bundle, the provider
and model, the endpoint when it isn't the provider's own, and every judge's framing.

| Provider | Kind | Key (default) | Model (default) | Endpoint | Verified live |
|---|---|---|---|---|---|
| `anthropic` (default) | generative | `ANTHROPIC_API_KEY` | `claude-opus-5-5` | Messages API, as before | yes (unchanged) |
| `openai` | generative | `OPENAI_API_KEY` | none: `-judge-model` | Responses API (`instructions` + `input`, the same prompt and JSON answer) | no (stand-in) |
| `openai-decisions` | decision-only | `OPENAI_API_KEY` | `gpt-6-luna` | `POST /v1/decisions` | **yes** |
| `jev` (with `integrations/jev`) | decision-only | `JEV_API_KEY` | `jev-latest` | `POST $JEV_ENDPOINT` (default `https://api.typesafe.ai/v1/systemone`; https only, or http on loopback) | **yes** |
| `gemini` | generative | `GEMINI_API_KEY` | none: `-judge-model` | `generativelanguage.googleapis.com/v1beta/models/<model>:generateContent`, key in `x-goog-api-key` | no (stand-in) |
| `gemini-decisions` | decision-only | `GEMINI_API_KEY` | `gemini-decision-2` | `POST generativelanguage.googleapis.com/v1beta/decisions`, key in `x-goog-api-key` | **yes** |

- **OpenAI Decisions:** body `{model, input: <the bundle>, questions: [{type: "predicate", name: "meets_rubric",
  instructions: <framing + the rubric>}]}`. The answer `{answers: [{type: "predicate", name, probability}]}` passes when
  the probability is ≥ 0.5, with `confidence` max(p, 1-p) and no reason; `{type: "refusal"}` is an undecided sample
  ("the judge refused: …"). Usage is `usage.input_tokens` (cached input included); only input is charged ($0.10 per
  million).
- **Jev:** body `{model, state: <the bundle>, questions: {"meets_rubric": {type: "noul", instructions: <framing + the
  rubric>}}}`, `Authorization: Bearer`. The answer's `answers.meets_rubric.noul` is the probability the answer is yes:
  it passes when ≥ 0.5, with `confidence` max(p, 1-p) and no reason; a missing answer or one out of 0..1 is undecided.
  Usage is `usage.input_tokens` and `usage.output_tokens` when sent.
- **Gemini Decisions:** body `{model, input: <the bundle>, questions: {"meets_rubric": {type: "noul",
  instructions: <framing + the rubric>}}}`, OpenAI Decisions' framing. The answer's `answers.meets_rubric.noul` (0..1, type `noul`)
  passes when ≥ 0.5, with `confidence` max(p, 1-p) and no reason; a missing answer or one out of 0..1 is undecided.
  Blocked input (`prompt_feedback.block_reason`, or a 400 whose `error.code` is `safety`, `prohibited_content`,
  `blocklist`, `image_safety` or `content_blocked`) is an undecided sample ("the judge refused: …"), not retried. Usage
  is `usage.total_input_tokens` (and `total_cached_tokens`); only input is charged ($0.10 per million). The Gemini
  Developer API only, with an API key: Google doesn't serve it on Vertex AI. An endpoint given in its place must be
  https (or http on loopback).
- **Decision-only providers have no `TextModel`:** `pick` refuses one as its classifier, and `Session.PersonaReply` writes nothing with one as the judge.
- **Tool use** (`ToolModel`, for the chat harness): `anthropic` (Messages API `tools` with `input_schema`, `tool_use`
  and `tool_result` blocks, `is_error`), `openai` (Responses API `function` tools, not strict, `function_call` and
  `function_call_output` items, the conversation sent whole each time) and `gemini` (`functionDeclarations` with
  `parametersJsonSchema`, `functionCall` and `functionResponse` parts; a call without an ID gets one). A
  `ChatRequest` is the system prompt, the messages (user text or tool results; assistant messages with their
  provider's own form in `Raw`, replayed as it came), the tools (name, description, full input schema) and an output
  limit; a `ChatResponse` the assistant message, the stop reason (`end_turn`, `tool_use`, `max_tokens`, `refusal`,
  `other`, and `RawStop`) and usage (`Tokens`, input including cached). Built against stand-ins; Anthropic and OpenAI
  verified live through the chat harness. `JudgeProvider` and `TextModel` don't change.
- **Escalation** (`Escalating{Fast, Fallback, Threshold, OnFail}`, from `EscalateJudge`, sax.lock or `-judge-escalate
  provider[:model][,threshold=…][,on-fail]`, each replacing the one before whole; `-judge-escalate none` turns it
  off, and `pin -judge-escalate none` removes sax.lock's): the fast judge grades a rubric's n samples; they stand
  when every one is decided, agrees and is at least `Threshold` confident (default 0.9, used when none is given; a
  threshold must be above 0 and at most 1, and `validate` reports the suite's or sax.lock's otherwise, so a sample
  without a confidence never stands). Otherwise the suite's judge grades n
  samples of its own and those are the judgment, each `escalated` and carrying the fast `confidence`: a majority never
  mixes the two. With `OnFail` (`on-fail` in the flag), a fast answer that would fail a deciding assertion (a
  requirement judged false, a `Never` judged true, a `Branch` or `When` condition judged false) always goes to the
  fallback, for a reason. Each provider's samples are
  cached under its own key, so changing the threshold reuses both. `CheckAuth` needs both keys. A composed judge (`Not`,
  `Any`) escalates as its own polarity, not the composition's.
