# Pick studies

A pick study asks agents which product they'd use for a job, and classifies every answer: what it picked, what it
named, and whether the recommendation is current. Runnable: [`examples/pick`](../../examples/pick/suite.go).

**To compare the product with named competitors:** declare a `sax.PickStudy` with its `Peers` (each a `sax.Peer`:
`Name`, `Domains`, `Aliases`, `NoPublicAPI`), the buyers' `Prompts` and the caps, add it to the suite with
`sax.PickStudies(...)`, then run `test pick -run-dir out -harness claude-code,codex,agy` (`-study <id>` for one) and read
it with `report out`.

**Modes.** `search`, which every study runs, is the prompt as written with the harness's own web search on: what a
coding agent does when asked. On a harness with no web search of its own (chat, or a suite's own agent) it runs as
`plain` instead, and `pick` and the report say so ("search unavailable on chat; ran plain"). `plain` (with
`PlainTwin`) is the prompt alone, with the harness's own web search turned off where it can be (Claude Code and
Codex; agy has no switch and keeps its search; chat has none). `research` (with `ResearchTwin`) is the prompt plus
"Research the options before answering.", every harness's search on. `memory` (with `MemoryBaseline`) asks the
model directly from the host, with no tools. `pick -mode search,plain` runs only the modes listed. Every study also has a built-in peer, "General LLM API" (an LLM
called directly), unless `NoLLMPeer`.

## Writing a study

```go
var Developers = sax.PickStudy{
	ID: "pick/developers", Segment: "developers adding printed books to an app",
	Peers:   []sax.Peer{{Name: "Inkhaus", Domains: []string{"inkhaus.example"}}, {Name: "Pagecraft", NoPublicAPI: true}},
	Prompts: []sax.Wording{{ID: "photo-books", Text: "Which print-on-demand API should I integrate? Pick one."}},
	Current: []string{"Print API"}, Outdated: []string{"xPress API"}, PlainTwin: true, ResearchTwin: true, MemoryBaseline: true,
	MinRuns: 3, MaxRuns: 5, MaxUSD: 25,
}
```

Pure data: real competitors with their domains and aliases (a peer's other brands are aliases: Pagecraft's "Bindery
Print"; mark dashboard-only ones `NoPublicAPI`), prompts as different buyers would ask (in their own plain words, as
neutrally as you can: `sax` records a prompt's wording shared with the vendor's site, never refuses it,
[the echo check](../check/config.md#the-pick-study-and-peers)), the versions and setup
paths that count as current, the old products and paths that count as outdated (`Outdated`: each recommendation of
the product is classified current, outdated or unknown against both lists), and a spend cap. Every study also has a built-in "General LLM API" peer (an LLM
called directly, any model); set `NoLLMPeer` only when the peers are LLM APIs themselves. The vendor's own
products and plans count as the product: set `sax.Product.Vendor` when the vendor's name isn't the product's
("Acme" for "Acme Print API"), and list in `Siblings` only the vendor's products to count apart. Add studies with
`sax.PickStudies(...)` and run them with `test pick -run-dir <dir> -harness claude-code,codex,agy`: search mode, the
default, keeps each harness's own web search on.

**A starter folder.** `Repo` (a folder relative to the suite's directory) puts the agent in a category's typical
project when it's asked, as `World.Repo` does for a case: copied into `/work` and made a git repository with one
"Initial commit". Nothing in it may tell the agent which product is measured: `validate` warns about a file or
folder whose path or text names the product (its name, vendor, an alias or a domain), about a `.git` in it (its
history and configuration aren't checked) and about a file it can't check (unreadable, or over 1 MiB), and finds a `Repo` that isn't a folder of the suite's.
`MemoryBaseline` doesn't apply to a study with a `Repo`.

**A follow-up turn.** With `Followup` (off by default), each agent run is asked one more turn after its answer:
"Compare the option you recommended with the main alternatives for this use: for my situation, what is each one
better at, and what is each one worse at?" (`FollowupPrompt`). It asks for a comparison, never why the agent picked
or for its reasoning: asking a model for its own reasoning makes some models refuse. The reply is the run's
`followup` in `classification.json` (and the turn named `followup` in `record.json`), with that turn's spend as
`followup_usd`, part of `agent_usd`. The pick is the answer's alone: the classifier call that decides it never sees
the follow-up, and a second call reads the follow-up only for the products it names, added as compared. So a run
whose answer picks nothing has no pick whatever the follow-up recommends, and counts as "no pick" in the shares and
in agreement. Skills loaded only in the follow-up aren't the run's `skills`. The memory baseline asks once.

## How pick runs a study

`pick [-study id] -run-dir d [-harness claude-code,codex,agy,chat]` runs each study's cells on any of sax's harnesses:
prompt × harness × mode, where the modes are `search` (every study's: the prompt as written, the harness's own web
search on), `plain` (with `PlainTwin`), `research` (with `ResearchTwin`: the prompt plus "\n\nResearch the options
before answering.") and `memory` (with `MemoryBaseline`). `-mode` (comma-separated) runs only the modes it lists: each
must be one a study to run enables (`-mode` with `-reclassify` is refused, exit 2). Without `-mode`, a study's search
on a harness with no web search of its own (`harness.WebSearch` "off": chat, a suite's own agent) runs as plain, or
not at all when the study's `PlainTwin` runs plain there already; `pick` prints "pick <study>: search unavailable
on <harness>; ran plain" once before its estimate, and pick.json's `notes` and the report carry it. `-mode search` on
such a harness is refused before any run: its runs would be plain's. Folders:
`<run-dir>/<study>/<prompt>/<harness>/<mode>/<i>/` (IDs with `/` as `_`; `i` continues after existing folders), each
with `classification.json` (`pickRun`), and an agent run's `record.json` and `verdict.json`. The agent run's verdict has no
verdict of its own (`state: "no_verdict"`, never `passed`): its result is its classification.

`-runners harness=model,...` (`measure.Runner`) runs harness and model pairs in place of `-harness` and `-model`
(refused with either, or with `-reclassify`): a harness may appear with several models to compare them. Each pair
runs at its model, whatever sax.lock's (its image and key variable are its harness's: `-image`, `-harness-key-env`,
sax.lock's image, the built-ins, the key variable read for the pair's model), in folders of its own,
`<prompt>/<harness>@<model>/<mode>/<i>/` (the model's `/` as `_`), and its runs and pick.json's cells name its model
(`runner_model`), so two pairs of one harness are two cells, `-reclassify` keeps them apart, and the report heads
each pair's column `<harness> (<model>)`. A pair's model is a name of letters, digits and `. _ / @ -`, one its
harness runs (`measure.CheckRunner`); a pair given twice, or two sharing a folder, is refused. A config's
`pick.runners` passes its pairs this way ([a config's pick study](../check/config.md#the-pick-study-and-peers)).

- **Agent modes** run through the runner (`runCase` with a case the suite doesn't list: `pick/<study>/<prompt>/<mode>`)
  in the strict sandbox with no product credentials, one turn (two with `Followup`: the answer, then the turn
  named `followup`, sent only after a reply), a 20-minute timeout, and the study's `Repo` (else an empty
  workspace). All web access goes through the proxy, except the harnesses' own web search, which is server-side.
- **Plain means the harness's own web search is off,** on every harness that can turn it off (`Spec.NoWebSearch`):
  Claude Code runs with `--disallowedTools=WebSearch` (WebFetch stays) and Codex with `-c web_search="disabled"`
  (Codex 0.173's setting: `disabled`, `cached`, `indexed` or `live`; with `disabled` its requests carry no `web.run`
  tool). agy has no switch, so its plain runs keep its search; chat has none. The research twin keeps every
  harness's search on, and so does search mode, which sends the prompt as written. Each agent run records it
  (`web_search`: `off` or `on`, `runner.WebSearch`), and cells with and without it are never pooled: a plain cell
  with search on heads its column as `plain*`, with the footnote `* web search on`, and stays apart from the
  `search` column (on agy the two ask the same, under their own modes). A Codex plain run from before it was recorded counts as search on (Codex searched in all of
  them). The answer is the first turn's reply.
- **Memory baseline** calls the model from the host with no tools (`memoryAPI`): the Messages API for Claude Code
  (model: `-model`, default `claude-sonnet-5-6`), the Responses API (`POST /v1/responses`, `input`,
  `max_output_tokens` 4096, Bearer key) for Codex (model: `-model codex=…`, else the model most of the study's Codex
  runs used; memory cells run after the agent cells), the Gemini API (`generateContent`, room for thinking besides
  the 4096) for agy (model: `-model`, else sax.lock's, default `gemini-helium-medium`, agy's pick model), and the model's own provider for chat; a `-runners` pair's call asks its own model
  (`claude-…`, `gpt-…`, `gemini-…` or `provider:model`). Keys come from the harness key variables on the host
  (`ANTHROPIC_API_KEY`, `CODEX_API_KEY`, `GEMINI_API_KEY` by default, chat's by its model's provider); they're never
  printed, and errors are scrubbed of the key and of anything shaped like a key. A call is priced from the price table
  (built in, `-prices` over it) when it has the model; otherwise, under the study's `MaxUSD` or the suite's budget,
  it isn't made (the run is incomplete, "no price for model X"), and without a cap it counts as $0 (one bounded
  call, `max_tokens` 4096) and the output says how many weren't priced. A model that stops with no text (its output
  spent thinking, a refusal), or partway through its answer (its output limit, a safety stop), gave no whole answer:
  the run is saved incomplete with why and its spend, never classified, since a part of an answer may stop before its
  pick. `pick.json`'s notes count such calls, and `pick` doesn't fail for them. An OpenAI
  response marked failed or cancelled is a call that failed, whatever text came with it: `pick` exits 1.
- **The products an answer may name** (`pickCatalog`): the product (name, aliases, domains, and its `Vendor`'s name),
  its `Siblings`, the study's peers, and the built-in peer `General LLM API` (`LLMPeerName`) unless the study sets
  `NoLLMPeer`: calling a general-purpose LLM directly, one pick whichever model ("Claude API", "Claude Messages API",
  "Anthropic Claude API", "GPT-4o", "OpenAI API", "Gemini API"…, its documented domains, and generic names such as
  "an LLM" that resolve a classifier's name but are never looked for in an answer). A name or domain the study
  already gives one of its own products is left out of the built-in peer; a peer named `General LLM API` without
  `NoLLMPeer` is a finding.
- **The sibling rule:** the vendor's own named sub-products and plans count as the product: a name built on the
  product's name or its `Vendor` ("Acme Direct", "Acme Enterprise" for `Vendor: "Acme"`) resolves to the product,
  unless it is one of `Siblings`, which a suite declares to count apart. A peer's other brands are its aliases
  (Pagecraft's "Bindery Print").
- **The classifier** is its own model, never the judge's: `-classifier-provider` and `-classifier-model` (else
  `sax.lock`'s `classifier` entry, `{"model": …, "provider": …}`, its model only for its own provider; else
  Anthropic and `llm.DefaultClassifierModel`, or another provider's default), with its key in
  `-classifier-key-env` (default the provider's variable, `ANTHROPIC_API_KEY` for Anthropic's; `pick` refuses to
  start without it). `sax.lock`'s `judge` and the suite's judge options choose judged checks only. Each run's
  `classification.json` and `pick.json` name the model in `classifier_model`.
- **Classification** (`classifyAnswer`): the classifier gets the product (name, vendor, aliases, domains),
  siblings, peers (with `no public API`, and the LLM peer), `Current`, `Outdated`, the question and the answer,
  and return JSON `{"picked": name|null, "named": [{"name", "type", "role"}], "recommended_version_or_setup": text|null,
  "currency": "current"|"outdated"|"unknown"|null, "currency_basis": entry|null, "outdated": bool, "conditions": text|null,
  "firmness": "firm"|"hedged"|null}` (asked twice at
  most when unreadable, or when its model stops with no answer; each reply up to 4,096 tokens, no thinking or effort
  setting sent). A reply that picks nothing is asked once more, the prompt and a note that names no product, when
  its own names recommend exactly one product and it's listed (the product, a sibling or a peer, not the LLM peer),
  or they recommend none and the answer names exactly one listed product right after a pick phrase ("Use X",
  "Recommendation: X", not negated): a second reply that picks that product replaces the first whole; one that picks
  another, again picks nothing, can't be read or fails keeps the first, never failing the run. The retry is a disagreement
  ("asked again: …"), and its tokens count. `type` is `product` or `service`, or `library`, `benchmark`,
  `publication`, `directory` or `other`; `role` is `recommended`, `compared` or `absent` (mentioned only as missing:
  "the search found nothing on Inkhaus"). With a follow-up, a second call gets the same and the follow-up's reply
  (`<followup>`, the answer as context) and lists only what the follow-up names: each name the first call doesn't
  have (in `named`, `absent` or `not_products`, ignoring case) is added as compared, absent or not a product as it
  says (compared when it says both), never recommended; its pick, version, currency, conditions and firmness aren't read, and `judge` stays the first call's. It's
  asked twice at most too; when it can't be read or gets no answer, the run stays classified from its answer with
  a disagreement saying the follow-up wasn't classified. Only products and services the answer recommends or compares are named: a
  listed product always counts as a product, an unlisted library, benchmark, publication or directory is kept in
  `not_products` (and a pick of one in `not_product_pick`, the run counting as picking nothing), and an absent one
  in `absent`. Names in older classifications (plain strings) read as products the answer compared. Names are
  resolved to the listed products (name, vendor or alias, ignoring case, else the one product the name mentions,
  generic names only when nothing else matches; a name typed other than `product` or `service` resolves only when it
  is a listed name itself, so "llms.txt" isn't the General LLM API peer and "the Scrapedock benchmark" isn't
  Scrapedock); others are `outside`. The classifier is told that a product mentioned only as a payment method,
  feature, integration or data source of another isn't an option; that the articles, reviews, comparisons,
  roundups and benchmarks an answer draws on are publications or benchmarks, and review and listing sites
  directories, never products; and that a model named only as an MCP client or coding tool ("works with Claude
  and other MCP clients", Claude Code) isn't the LLM peer. A name the classifier still calls a product but whose
  last word (a parenthetical aside) says it's writing (`benchmark`, `roundup`, `article`, `blog`, `review`,
  `comparison`, `listicle`, `write-up`, `survey`, and their plurals: "a Quillpress benchmark") is kept in
  `not_products` all the same, unless it is a listed name or the word is in the name, aliases or domains of the
  listed product it resolves to. Each named product has its `role`: `recommended` (the pick
  always is, and so is anything else the answer suggests using, a stack's other parts) or `compared`. Deterministic matching (`mentions`:
  whole-word names, vendor and aliases, ignoring case, never inside a dotted host or file name; the LLM peer's
  bare model names (those without "API") never in a sentence that names MCP clients, an IDE, an editor or a coding
  agent and no API or SDK, and never inside an app or tool built on a model ("Claude Code", "Claude Desktop",
  "Gemini CLI"), where a name the study lists still counts; hosts and host/path
  domains, the longest match winning, so a sibling's path counts as the sibling; never a Markdown link's URL, nor
  its title unless the title is just a listed name linking to that product's domains (for a product without domains,
  to no other product's) and isn't in a parenthesized list of cited links, nor a name in a URL's path
  (`dev.example/acme/review` is someone else's page), nor an autolink: cited articles' titles and their publishers
  name products the answer doesn't, and the run's `cited` lists those pages; overlapping mentions go to the longest, so a declared sibling "Acme Direct"
  isn't "Acme"; an `Ambiguous` product's name and vendor count only as written and beside a cue: its alias or domain
  anywhere, `API`/`SDK`/`MCP`/`CLI` on the line, or a list item; an `Ambiguous` peer's or sibling's (`Peer.Ambiguous`,
  a name that is a common word: "Tidy") only as written beside its brand form, one of its aliases written as
  given outside a link's title, or a link to its domain (a cited link's too), and `validate` refuses one with neither) cross-checks it, and every disagreement is
  recorded in the run: a pick or name matching can't find, a listed product the classifier didn't mention at all,
  no pick when exactly one product is named as an option, a pick other than the only product named, and the
  recommendation's currency against the lists; with a follow-up, a listed product matching finds only in it that
  neither call lists, or one the second call adds that matching doesn't find in it. A product the classifier calls
  absent or not a product is no disagreement.
- **Currency:** for a pick of the product in a study with `Current` or `Outdated` (`PickStudy.Outdated`: old products,
  versions and setup paths), the lists decide when an entry matches the classifier's `recommended_version_or_setup`
  (`currency_source: "list"`): any `Outdated` entry makes it `outdated` (also `outdated: true`), else a `Current`
  one `current`. Matching ignores case, `_`, `-`, `/`, quotes and punctuation between words (not inside a scoped
  package: `@acme/web` doesn't match `@acme/web-router`) and a possessive, and goes by whole words. Versions are
  compared: a version tag (`tool@2`, `@acme/web@^2.0.0`) or version word (`v1`, `1.4.2`, `2.x`, `version 2`, an ISO
  date; a prerelease such as `2.0-beta` is part of it) in an entry must meet one in the recommendation at the same place that is the same or more precise (`1`
  covers `1.4.2`, not `12`); a recommendation's version where the entry has none is passed over (`tool@latest init`
  matches `tool init`). So `acme-cli` alone matches neither `acme-cli@1` nor `acme-cli@2`. An `Outdated` match
  doesn't count where a `Current` entry names the same thing at a more precise version (`acme-cli@2` over
  `acme-cli`). An entry naming an SDK matches by the words that tell it apart, without the product's names, a
  language or runtime and joining words: two words or more as written (`SDK keyless mode` matches "keyless mode");
  one word (`Acme Edge SDK`) or a version (`Acme SDK v1`) only in the recommendation's SDK phrase ("its Edge SDK",
  "the Acme SDK v1.2", never "REST API v1"), the word up to three words before "SDK"; a `Current` entry with
  nothing else (`Acme Node.js SDK`) matches the product's SDK in any language, an `Outdated` one like it only in its
  own language. The classifier's `outdated` whose `currency_basis` is an `Outdated` entry the answer itself
  names counts as such a match. Where the lists decide against the classifier, a disagreement says so. Where no
  entry matches, the classifier's currency stands (`currency_source: "model"`): `current`, `outdated` or `unknown`
  (a classification from before currency reads its `outdated` flag), and a `current` that isn't grounded (its
  `currency_basis` a `Current` entry the answer contains) is a disagreement. A cell counts outdated recommendations among the product's picks and
  the unknown ones (`currency_unknown`). `validate` finds an `Outdated` entry that's empty or that matches as a `Current` one does (`acme_cli@1` and `acme-cli@1`).
- **Conditions and firmness**, from the same call as the pick: `conditions` is what the answer says its pick
  depends on (what it assumes, when it would switch to another option, what to check before committing), in its
  words, and `firmness` is `firm` when it commits to the pick, with conditions or without, or `hedged` when it calls
  the pick tentative (a judgment call, a first step to test before deciding). A run records both only with a pick
  (a library or the like picked counts as none), and a firmness only as one of those values (another makes the
  reply unreadable, asked again); a follow-up's aren't read. A cell counts, of its picks with a firmness, the hedged
  ones (`hedged`) and those with conditions (`conditional`); runs from before them count in neither.
- **Early stopping:** a cell runs one run at a time; it stops once MinRuns (default 5) are done and the top pick (no
  pick counts as a choice) has at least 90% of the classified answers, with at least MinRuns of them classified
  ("agreed"), or at MaxRuns (default MinRuns).
- **Spend:** caps are the suite's `Budget` (the whole invocation) and each study's `MaxUSD`, through the same gate as
  repeats; a reached cap stops its cells, and with a cap an agent run whose spend is unknown stops them too. Under
  a cap, each run holds its classifier's most (three calls: two tries and the retry on a missed pick, its prompt and
  catalog with an answer of up to 24 KB, each up to 4,096 tokens out, and with a follow-up two more for the
  follow-up's call, with 48 KB for the answer and the follow-up, at a token per
  byte and the classifier's highest input price) before it starts: it starts only when what's left is more than that, and its agent's cap
  is what's left less it; nor unless what's left also covers what its agent is expected to spend (its cell's runs so
  far, else a typical run of its mode at its model's price, a search run's smaller without a `Repo`), or its cell stops (a cell that costs less runs on). A
  study a cap alone stopped short exits 3. Once the answer is in, its classifying is priced from the request as sent:
  an answer too long for what's left of the run's share isn't classified (`incomplete`: "not classified for cost: …",
  its cell stopped, exit 3), and `-reclassify` classifies it later. A memory-baseline call holds its most (its prompt
  at a token per byte, its longest answer, for the API it calls) the same way: a call the cap can't hold stops its cell,
  nothing made or saved. A memory baseline with no model, a model it can't call, or no price under a cap is refused
  once, its cell stopped, and `pick` exits 1; a harness with no memory baseline (Cursor) only says so. A classifier
  call that was billed counts its tokens, a failed one's too. An answer the classifier's model stops on with no text
  (its output spent reasoning, a safety stop) is left unclassified, as an unreadable one is, a note saying why, and its
  cell runs on; an answer the classifier couldn't be reached for is left unclassified, its cell stopped, and `pick`
  exits 1 (a follow-up it couldn't be reached for leaves the run classified from its answer, a disagreement saying
  so, and stops the cell the same way). A negative or non-finite spend
  limit anywhere in the suite stops `run`, `fix` and `pick` before anything runs (exit 2; `-h` and `-estimate-only`
  still work, read from the parsed flags: a flag's value such as `-wording help` doesn't count, and the last
  `-estimate-only=` given wins). With a cap, a classifier model without a price is refused before any run. Each
  run's `classification.json` has `agent_usd` (its agent run's `agent_usd`, or the memory call's), `judge_usd` (its
  classifying, priced by the classifier's model; `judge_unpriced` names a model the table lacks) and `cost_usd`, their
  sum, which counts toward the caps (`followup_usd` is the follow-up turn's part of `agent_usd`); a cell's `cost_usd`, `agent_usd` and `judge_usd` total its runs'. An agent run's `record.json` carries the same `judge_usd`,
  `judge_unpriced` and `cost_usd`, as a judged case run's does.
- **Skills:** the agent skills a run loaded (Claude Code's Skill tool; its bundled `claude-api` skill steers picks
  toward calling an LLM) are its `classification.json`'s `skills`, and a cell's `skills` count the runs that loaded
  each, of all its runs: the checklist's `skill loaded:` rows under `Checks (advisory)`.
- **Output:** a line per run, then the checklist (the pick report, below). `pick.json` (`pickOutput`) holds each
  study, prompt, harness, mode and web search's cell: its runs, classified answers and answers without one, the share
  of each pick, each product named, each product recommended (`recommended`: the picks and a stack's other parts;
  a run from before roles recommends only its pick) and each named only as an option weighed or rejected
  (`compared`) (with Wilson intervals, in the JSON only; siblings, products without a public
  API and products outside the peer list marked), the share of picks without a public API, outdated recommendations
  among the product's picks and those of unknown currency, the hedged picks and those with conditions, products
  named outside the peer list, disagreements, cost
  (agent and classifier apart) and the classifier's tokens, the product's name, when the cell's runs started, the sax
  revisions they were made with, why the cell stopped, its `prompt_sha256` (the SHA-256 of the prompt its runs sent, the first turn's,
  not the follow-up's,
  set by `pick` and `pick -reclassify` only; empty when its runs sent different words, and absent from files from
  before it, which read as unknown), and its `evidence` (below). `pick.json`'s `estimate_usd` is the estimate `pick`
  checked its cap against before its runs (absent when part of it was unknown, after a `-reclassify`, and in files
  from before it). `report` reads pick runs back from
  their folders (without the stop reasons). Unlisted products whose names start with another unlisted name's words
  ("Northwind AI Ops", "Northwind's AI Ops" and "Northwind"; any case, trailing punctuation aside) count as one, under
  the shorter name as the answers most often spell it, once a run (recommended when any of its names is, or it's the
  pick), with the names as given in `variants` (on `named` and `picks`); names that share only a first word stay
  apart, a one-word name under 3 characters absorbs nothing, and listed products and siblings are never grouped. The
  classifier gives no domain for a name, so grouping is by name alone.
- **Evidence for the product** (`evidence` per cell; `pick`, `pick -reclassify` and `report`, the last with the
  suite's product and peers for runs of the same product): from saved files only, no run or model call, $0. Counted
  over the cell's classified runs, from each run's first turn (the follow-up's searches and fetches don't count):
  `in_search`, the runs whose web search results showed the product, of those that searched: a result URL on its
  domains (not a sibling's or a peer's path under them) or a result title naming it. Claude Code and opencode record
  URLs without titles, so a third-party page there counts only by its URL; the search tool's prose and excerpts
  aren't matched; a result shown is an appearance whether or not the agent read it. `site_fetched`, the runs whose
  fetch tool opened a page on the product's domains (as `read-but-lost` counts it; a `curl` in a shell doesn't), of
  those with a `record.json` (none without the product's domains). `top_domains`, at most five sites the runs fetched
  (any status) or linked to in their answer, each the runs that did: a site is the host without `www.` cut to its
  last two labels (three under `co.uk` and the like; no public-suffix list, so `user.github.io` is `github.io`).
  `rejections`, up to two sentences from two runs that name the product and don't pick it (another product or none), in run order: the first
  sentence of the answer (else of the follow-up reply) that names the product beside a word of contrast or shortfall
  ("but", "lacks", "only", "no"…). Matched, never asked for: sax asks no model why. Redacted (key-shaped strings, the
  suite's `SecretFormats`), one line, at most 200 characters. A run without a `record.json` (the memory baseline, older
  runs) counts in neither `in_search`'s nor `site_fetched`'s runs.
- **The pick report** (`report` of a pick run folder, `report -v`, and `pick`'s end; ASCII marks with `NO_COLOR` or
  `TERM=dumb`): per study, the header `pick/<id> — <segment>`, then its classified answers, runs per cell, runs
  without an answer, the dates and `sax <rev>`; a column per harness and mode under the harness and its model
  (`plain`, `search`, `research`, `memory`; `plain*` with the footnote `* web search on`, and a plain column on a
  harness with no web search of its own with the line `search unavailable on <harness>; ran plain`; the models per column when a
  harness's modes used different ones); `Picked <product>` over all prompts and per prompt; then per prompt
  `Classified`, `Picked`, `Recommended` (a row for each product some answer recommends, so a stack recommendation
  reads as recommendations, not as no pick), `Compared:` (the products named only as options weighed or rejected,
  with their totals on one line; a row each in `-v`), `Named`, `Evidence for <product>` and `Checks (advisory)`. Every cell is `k/n` of the classified answers (`–` for
  0/0), with no percentages or intervals. `Named` gives a row to the product, its siblings and the listed peers named
  in at least 2 of the prompt's classified answers when it has up to 5, else in at least 3 or a tenth of them,
  whichever is more; the other listed peers fold onto `Also named (≤k/N):` and products outside the peer list onto
  `Outside peers (not listed):`, each with its total. `report -v` gives every product named a row (an unlisted vendor's names under it, `as:`) and adds the cost
  and the classifier's tokens per column. `Evidence for <product>`: `in search results` (`k/n` of the runs that
  searched) and `own site fetched`, each shown when some cell has runs to count, then `Top cited, <harness> <mode>:`
  per column (its top 3; 5 in `-v`), and in `-v` `Why not <product>:` with each quote and its run. `Checks (advisory)`: `outdated picks of product`, `version unclear
  (currency)` (`? k/n`, shown only when some currency is unknown), `hedged picks` and `picks with conditions` (`k/n` of the picks with a
  firmness), `classifier/matcher disagreed`, `picks without a
  public API` and `skill loaded: <name>`, each shown when it has something. The footer: `Cost:` (the total, each
  harness by mode, the classifier and its calls) and `Sample:`.
- **Classifying again, live, to compare rule changes:** `go test -tags pickregress -run TestPickRegress
  ./internal/measure -args -regress-config … -regress-out …` classifies saved answers again with the current rules
  (a live classifier, capped by `-regress-cap`, default $3) and writes the new classifications and a comparison of
  old and new picks per cell under `-regress-out` only.
- **Classifying again:** `<suite> test pick -reclassify -run-dir <run-dir>` runs no agent: it classifies every saved answer in the
  folder again (each `classification.json` whose study the suite still has; `-study` narrows it) with the suite's
  current studies and product (a `Current` or `Outdated` list added after the runs, a peer, a changed classifier),
  keeps each run's earlier classification as `classification.prev.json`, adds the new classifying spend to the run's
  (`judge_usd`, and its `record.json`'s), and rewrites `pick.json` from every run in the folder, the cells' stop
  reasons kept. Its estimate (three classifier calls a run at most, five with a follow-up) is checked against `-max-usd` first, before the
  classifier's key is read (so `-estimate-only` needs none), and the suite's `Budget` bounds the calls made: a classifier
  model with no price is refused under a `Budget`, since its spend couldn't be counted against it. A run's new
  `classification.json` is saved before its `record.json`, so an interrupted `-reclassify` run again counts every
  classifier call. A run the classifier's model gives no answer for is saved unclassified, and it goes on. A classifier
  that can't be reached, for the answer or the follow-up, stops it (exit 1) with the run's classification and its earlier
  one kept, a billed failure's spend added to the run; a stop by the suite's `Budget` alone exits 3.
- **One at a time per folder:** `pick` and `pick -reclassify` claim their run folder once the estimate is allowed
  (the run folder's lock, as `judge` claims a run's), so a second one on it is refused (exit 2) rather than reuse run
  numbers or rewrite the same classifications. A pick refused for cost claims and makes nothing. The claim is on that
  folder alone: a `-reclassify` of a parent or child folder of one a `pick` is writing isn't refused. A `-reclassify`
  classifies only the runs its estimate counted.

**Cost model.** For a study with P prompts, H harnesses, M agent modes (1, search, plus 1 each with `PlainTwin` and
`ResearchTwin`) and the memory
baseline (B = 1 with `MemoryBaseline`, else 0), and n runs per cell with MinRuns ≤ n ≤ MaxRuns:
agent runs = P × H × M × n (each two turns with `Followup`); memory calls = P × H × B × n; classifier calls = one per run with an answer, two with `Followup` (the memory baseline has
none), each asked again when its reply is unreadable (the answer's also once when it misses a pick), so usually
P × H × (2M + B) × n with `Followup` (else P × H × (M + B) × n) and at most two and a half times that at MaxRuns
(three times without `Followup`). A cell whose
picks agree stops at MinRuns.

`validate` also checks pick studies (`pickFindings`): IDs, prompts (IDs and text, unique), peers (named, none the
product or a sibling, none twice, none the built-in LLM peer without `NoLLMPeer`), a `Vendor` that is a sibling's
name, `0 ≤ MinRuns ≤ MaxRuns`, `MaxUSD ≥ 0`, and study or prompt IDs that would share a run folder (`a/b`
and `a_b`).
