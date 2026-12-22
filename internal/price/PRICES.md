# sax's built-in prices

USD per million tokens, and web search per 1,000 searches: the sources of `default.json`, sax's built-in price table (`TestPricesDocumentsDefault` keeps
this table and it the same: change both together). Runs need no `-prices`; `-prices <file>` lays another table over it,
model by model. Codex, agy, OpenCode, Pi, Cursor and chat report tokens, not dollars; Claude Code reports dollars, but the pick studies' memory
baseline calls Claude models directly and needs their prices, and a run's judging is priced by the judge's model
(`claude-opus-5-5` by default). A run with a spend cap whose model isn't in the table is refused.

| Model | Input | Cached input | Output | Cache write | Web search | Source, checked |
|---|---|---|---|---|---|---|
| gpt-6.2-sol | 2.00 | 0.10 | 10.00 | – | 10.00 | OpenAI's API pricing docs (developers.openai.com/api/docs/pricing), Standard tier, 2026-12-03; web search: the built-in tools table, $10.00 per 1,000 calls for the web search tool, and its web search guide (developers.openai.com/api/docs/guides/tools-web-search): search actions incur it, 2026-12-08 |
| gpt-6.1-sol | 2.00 | 0.10 | 10.00 | – | 10.00 | priced as gpt-6.2-sol, not checked separately |
| gpt-6.1-terra | 1.00 | 0.05 | 5.00 | – | 10.00 | OpenAI's API pricing docs (developers.openai.com/api/docs/pricing), Standard tier, short context, checked 2026-12-09; web search: the built-in tools table, $10.00 per 1,000 calls for the web search tool, as for gpt-6.2-sol, 2026-12-09 |
| claude-sonnet-5-5 | 2.00 | 0.10 | 10.00 | 2.50 | 10.00 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing): cache hits as cached input, 5-minute cache writes as cache write; first-party API, checked 2026-12-08; web search $10 per 1,000 searches, 2026-12-08 |
| claude-opus-5-5 | 4.00 | 0.20 | 20.00 | 5.00 | 10.00 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing): cache hits as cached input, 5-minute cache writes as cache write; first-party API, checked 2026-12-08; web search $10 per 1,000 searches, 2026-12-08 |
| claude-opus-5-6 | 4.00 | 0.20 | 20.00 | 5.00 | 10.00 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing): cache hits as cached input, 5-minute cache writes as cache write; first-party API, checked 2026-12-21; web search $10 per 1,000 searches, 2026-12-21 |
| claude-sonnet-5-6 | 2.00 | 0.10 | 10.00 | 2.50 | 10.00 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing): cache hits as cached input, 5-minute cache writes as cache write; first-party API, checked 2026-12-21; web search $10 per 1,000 searches, 2026-12-21 |
| claude-haiku-5-5 | 0.10 | 0.01 | 0.50 | 0.125 | 10.00 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing): its rates for prompts up to 100,000 tokens; cache hits as cached input, 5-minute cache writes as cache write; first-party API, checked 2026-12-10; web search $10 per 1,000 searches, 2026-12-10 |
| gemini-4-hydrogen, and agy's -low, -medium, -high, -xhigh | 1.50 | 0.075 | 7.50 | – | 14.00 | Google AI Studio pricing (aistudio.google.com/docs/pricing), Gemini API paid tier, Standard; output includes thinking; cached is implicit caching; checked 2026-12-08; web search: Grounding with Google Search, $14 per 1,000 search queries, its free monthly quota counted as none, checked 2026-12-08 |
| gemini-helium, and agy's -low, -medium, -high, -xhigh | 1.50 | 0.075 | 7.50 | – | 14.00 | Google AI Studio pricing (aistudio.google.com/docs/pricing), Gemini API paid tier, Standard; output includes thinking; cached is implicit caching; checked 2026-12-22; web search: Grounding with Google Search, $14 per 1,000 search queries, its free monthly quota counted as none, checked 2026-12-22 |
| gemini-4-neon, and agy's -low, -medium, -high, -xhigh, -max | 3.00 | 0.15 | 15.00 | – | 14.00 | Google AI Studio pricing (aistudio.google.com/docs/pricing), Gemini API paid tier, Standard; output includes thinking; cached is implicit caching; checked 2026-12-03; web search: Grounding with Google Search, $14 per 1,000 search queries, its free monthly quota counted as none, checked 2026-12-08 |
| gemini-3.1-flash-lite | 0.25 | 0.025 | 1.50 | – | 14.00 | Google AI Studio pricing (aistudio.google.com/docs/pricing), Gemini API paid tier, Standard, Gemini 3.1 Flash-Lite (text input); output includes thinking; cached is context caching; checked 2026-12-20; web search: Grounding with Google Search, $14 per 1,000 search queries, its free monthly quota counted as none, checked 2026-12-20. agy calls it (as gemini-3.1-flash-lite-preview) for its own side calls, which the proxy meters |
| gemini-3.1-flash-lite-preview | 0.25 | 0.025 | 1.50 | – | 14.00 | priced as gemini-3.1-flash-lite, its preview name |
| gpt-6-luna | 0.10 | 0.10 | 0.00 | – | – | the OpenAI Decisions judge's default: input only, cached input included, as docs/extend/judges.md states; not checked against a pricing page |
| gemini-decision-2 | 0.10 | 0.10 | 0.00 | – | – | the Gemini Decisions judge's default: Google AI Studio's model page (aistudio.google.com/docs/models/gemini-decision-2), paid tier, Standard: input $0.10, 0 output tokens, no context caching (cached input priced as input); checked 2026-12-16 |
| gemini-decision-1 | 0.10 | 0.10 | 0.00 | – | – | Google AI Studio's model page (aistudio.google.com/docs/models/gemini-decision-1), paid tier, Standard: input $0.10, 0 output tokens, no context caching (cached input priced as input); checked 2026-12-16 |
| openrouter/qwen/qwen3-coder-next | 0.12 | 0.07 | 0.80 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: one host |
| openrouter/deepseek/deepseek-v4.1-flash | 0.30 | 0.006 | 1.20 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: the most common price of its 33 hosts (its list shows the cheapest, 0.0503 / 0.018 / 0.48; OpenRouter routes to dearer ones) |
| openrouter/moonshotai/kimi-k3.1-pro | 2.00 | 0.20 | 10.00 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: the most common price of its 34 hosts, also Moonshot's own (its list shows the cheapest, 0.253 / 0.18 / 8.10; OpenRouter routes to dearer ones) |
| openrouter/moonshotai/kimi-k2.7-code | 0.95 | 0.19 | 4.00 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: Moonshot's own price, the most common of its 6 hosts (its list shows 0.63 / 0.15 / 3.50) |
| openrouter/z-ai/glm-5.4 | 1.40 | 0.26 | 4.40 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: the most common price of its 9 hosts, also Z.AI's own |
| openrouter/openai/gpt-oss-120b | 0.15 | 0.15 | 0.60 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: the higher of its two most common prices among 21 hosts (its list shows 0.09 / – / 0.36); no cached-input price, so cached input is priced as input |
| openrouter/meta-llama/llama-4-maverick | 0.35 | 0.17 | 1.00 | – | – | OpenRouter's hosts for the model (openrouter.ai/api/v1/models/<id>/endpoints), checked 2026-12-06: one host |
| fireworks/accounts/fireworks/models/deepseek-v4p1-flash | 0.30 | 0.006 | 1.20 | – | – | Fireworks' pricing page (fireworks.ai/pricing), checked 2026-12-05 |
| fireworks/accounts/fireworks/models/kimi-k3p1-pro | 2.00 | 0.20 | 10.00 | – | – | Fireworks' pricing page (fireworks.ai/pricing), checked 2026-12-05 |
| fireworks/accounts/fireworks/models/kimi-k3 | 3.00 | 0.30 | 15.00 | – | – | Fireworks' pricing page (fireworks.ai/pricing), checked 2026-12-05 |
| fireworks/accounts/fireworks/models/glm-5p3 | 1.40 | 0.26 | 4.40 | – | – | Fireworks' pricing page (fireworks.ai/pricing), checked 2026-12-05 |
| fireworks/accounts/fireworks/models/glm-5p3-flash | 0.15 | 0.03 | 0.50 | – | – | Fireworks' pricing page (fireworks.ai/pricing), checked 2026-12-05 |
| baseten/deepseek-ai/DeepSeek-V4.1-Flash | 0.30 | 0.007 | 1.20 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05 |
| baseten/moonshotai/Kimi-K3.1-Pro | 2.00 | 0.20 | 10.00 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05 |
| baseten/moonshotai/Kimi-K3 | 3.00 | 0.30 | 15.00 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05 |
| baseten/zai-org/GLM-5.4 | 1.40 | 0.18 | 4.40 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05 |
| baseten/zai-org/GLM-5.3 | 1.40 | 0.14 | 4.40 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05 |
| baseten/openai/gpt-oss-120b | 0.10 | 0.10 | 0.50 | – | – | Baseten's pricing page (baseten.co/pricing), checked 2026-12-05; no cached-input price listed, so cached input is priced as input |
| together/deepseek-ai/DeepSeek-V4.1-Flash | 0.30 | 0.006 | 1.20 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05 |
| together/moonshotai/Kimi-K3.1-Pro | 2.00 | 0.20 | 10.00 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05 |
| together/moonshotai/Kimi-K3 | 3.00 | 0.30 | 15.00 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05 |
| together/zai-org/GLM-5.3 | 1.40 | 0.26 | 4.40 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05 |
| together/zai-org/GLM-5.3-Flash | 0.15 | 0.03 | 0.50 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05 |
| together/openai/gpt-oss-120b | 0.15 | 0.15 | 0.60 | – | – | Together's pricing page (together.ai/pricing), checked 2026-12-05; no cached-input price listed, so cached input is priced as input |

Not priced by sax: `jev-latest` (Jev's price isn't published; its judging is unpriced: counted as $0 without a cap,
and with one it stops further runs), OpenAI's cache writes (per million, a 30-minute write $2.50 on gpt-6.2-sol and $1.25 on gpt-6.1-terra, a 12-hour one $5.00 and $2.50; priced as input), and Anthropic's
1-hour cache writes (twice input; sax's own calls write 5-minute ones, and a harness's count isn't split by duration, so
all are priced as 5-minute writes). Cache write is the price of an input token written to the cache, which chat,
OpenCode, Pi and Cursor count apart; "–" prices it as input. Recheck the prices when a model changes.

## Long prompts

Two providers bill a request whose prompt is long at higher rates, for the whole request. A request's prompt is all
its input tokens, cache reads and writes included. The model's `long` entry in `default.json` (`"long": {"above",
"input", "cached_input", "cache_write", "output"}`, USD per million tokens; cached input and cache write default to its
input) prices them; `TestPricesDocumentsDefault` keeps this table and it the same.

| Model | Prompt tokens | Input | Cached input | Output | Cache write | Source, checked |
|---|---|---|---|---|---|---|
| claude-haiku-5-5 | over 100,000 | 0.50 | 0.05 | 2.50 | 0.625 | Anthropic's pricing page (platform.claude.com/docs/en/about-claude/pricing), "for prompts over 100,000 tokens" and "Long context pricing": a prompt counts all its input tokens, cache reads and writes included, and each request is priced on its own; checked 2026-12-10 |
| gpt-6.2-sol | over 272,000 | 4.00 | 0.20 | 15.00 | – | OpenAI's API pricing docs (developers.openai.com/api/docs/pricing), Standard tier, long context (over 272K input tokens), checked 2026-12-10 |
| gpt-6.1-sol | over 272,000 | 4.00 | 0.20 | 15.00 | – | OpenAI's API pricing docs (developers.openai.com/api/docs/pricing), Standard tier, long context, checked 2026-12-10 |
| gpt-6.1-terra | over 272,000 | 2.00 | 0.10 | 7.50 | – | OpenAI's API pricing docs (developers.openai.com/api/docs/pricing), Standard tier, long context, checked 2026-12-10 |

OpenAI's page doesn't say whether a long request pays the long rates on all its tokens or only on those past 272K:
sax charges all of them, the higher figure. A turn is priced request by request where sax knows each request's
tokens (the chat harness, OpenCode, Pi, and Cursor when its model calls' reports add up to the turn's): only a request
over the threshold is long. Where it knows only a turn's total (Codex, Cursor otherwise, agy), the total is taken as one request's prompt: more than the provider
bills when the turn's requests were each under the threshold, never less. The judge's and the classifier's usage is
kept by model with its largest call's prompt: when that is over the threshold, all that model's calls in the run
folder are charged the long rates (an upper bound), and a `judgments.json` written before sax kept it is taken as
one call. A long rate below its short one (a `-prices` entry that raises a model's short rates) is raised to it.
A `-prices` entry without `long` keeps the built-in model's tier, so changing a model's short prices never drops
it; to price a model flat, give `long` its short rates. The estimates of a typical run price its turn's tokens as
one request, so a typical task run, research pick run, or search pick run in a study with a starter repository, on
Claude Haiku 5.5 (over 100,000 tokens each) is estimated at the long rates. A `-prices` entry keyed by a harness's
full model name (`anthropic/claude-haiku-5-5`) inherits its model ID's tier.

Web search is the fee a provider bills per search apart from tokens; the search results' tokens are in the turn's
tokens already. sax charges it for Codex's searches (each web search call that searched: OpenAI's guide names search
actions as billed and is silent on page opens, which sax doesn't charge) and agy's (each `search_web` step, failed
ones too). Google bills each query a grounded request runs, and agy doesn't say how many a step ran, so a step that
runs several costs more than sax records. Gemini's free monthly quota (5,000 search requests across Gemini 3 and
newer) is counted as none: every search is charged, so a cap never assumes a quota another run may have used. Claude
Code's reported dollars already include Anthropic's fee (a turn's `costUSD` is its tokens plus $0.01 a search), so
sax adds nothing to them; the Claude rows' fee prices Claude Code's typical run in estimates.

Codex always searches with OpenAI's own web search tool, which OpenAI bills per call, so a model whose entry has no
`web_search` (`gpt-6-luna`, or a model given in `-prices` without one; a `web_search` of 0 counts as none) is charged
OpenAI's highest published web search fee: $25 per 1,000 calls, web search preview for non-reasoning models (OpenAI's
API pricing docs, the built-in tools table, read 2026-12-09; `price.OpenAIWebSearch`). A typical pick run on Codex is
estimated the same way.

agy always searches with Google's grounding (Grounding with Google Search on the Gemini API), which Google bills, so
an agy model whose entry has no `web_search` (or 0) is charged Google's highest published Gemini API grounding fee for
Google Search: $35 per 1,000 grounded prompts, Gemini 2.5 models (Google AI Studio pricing,
aistudio.google.com/docs/pricing, read 2026-12-09; Gemini 3 and newer pay $14 per 1,000 requests;
`price.GoogleWebSearch`). A typical pick run on agy is estimated the same way.

Two harnesses search outside the model's provider, and sax charges their searches at an estimate that never
undercounts. OpenCode's `websearch` (on only with OpenCode's own provider or its hosted search switched
on) runs at one of two hosted search providers, free without the user's key and billed at the
provider's API price with one. Each call is charged at the dearer provider's published price for its own arguments, failed ones
too, whichever provider ran it: its search API (the provider's published price, read 2026-12-09), per 1,000 requests with up to 10
results, $7 for `auto` (the default) and `fast`, $12 for `deep`, $15 (`deep-reasoning`, its highest) for any other
type and for the older `codesearch`, whose price isn't published for OpenCode's call, and $1 per 1,000 for each result
above 10 (counted up to 100; OpenCode asks for 8 by default). The base price includes the results' page contents; the provider lists no charge for live crawling. The other provider's search API (its published price, read 2026-12-09) is $1 or
$5 per 1,000 with 10 results and the same $1 for each extra, below the first's for any call OpenCode makes. The table's
`web_search` doesn't apply to OpenCode. Cursor runs its web and X searches on the account's plan, at no published
fee: each is charged at the model's `web_search`, else at the higher of OpenAI's and Google's fees above, and above every fee in this table ($35 per
1,000, Google's above; `price.HighestWebSearch`), as an estimate. A typical pick run on any other harness that searches
is estimated the same way.
