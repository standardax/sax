# Steps 1 to 4: from the prompt to a yes

The [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) sends you here first. Its hard rules and "How to work" hold at every step.

## 1. Map the product (read-only, $0)

Read [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md) now, make your temp folder (SKILL.md says how), and call `hosted-status` as soon as 1.1 has the product URL, unless the command that downloaded these files already did. Write nothing in the project, call no context source, and **request no URL on the product's API host in this step** (docs say what it answers).

1. **Product URL:** take it from the prompt (ignoring the skill URL itself, such as `standardax.com/AGENTS.md` or `raw.githubusercontent.com/standardax/sax/...`). If omitted, infer it from the current repository (README, homepage/docs links, package metadata, `llms.txt`). Once the person gives a URL, use it and don't question it. Never guess one from the person's email address, account or other projects. If you aren't in the product's repository or still can't tell, ask for the product URL alone before mapping — when there is no concrete candidate URL to offer, ask plainly in chat rather than putting a dummy option like `"I'll type the URL"` in a question tool that tells the person to pick Other.
2. **Public surface**, in two looks, so the first question comes within a minute: the home page and `/llms.txt` first, in one command with `hosted-status`, saved in your temp folder (already there when the first command fetched them), then ask the goal (step 2). Once they've answered, pick the pages that goal and the tasks need from what those link to (up to ~15 in all) and fetch those you don't have together, with your web tool or in one `curl -fsSL` command into the same folder: `/AGENTS.md`, docs start/quickstart, API reference and OpenAPI spec, SDK/CLI install, MCP server, pricing, sign-up. When the prompt gave the goal, take both looks together. Skip pages no task or question depends on, such as terms and privacy. Search the docs index (`llms.txt`, sitemap) for relevant flows before calling anything missing.
   - **Hosts:** request only hosts a page links to; never guess subdomains. If your sandbox blocks the first request (proxy 403 with no site page, or DNS failure), ask once to allow (not request) the bare domain and `www`, read home and `/llms.txt`, then ask once more for the linked hosts you will actually read (docs, API host for step 6, MCP, redirects, and `github.com`/`raw.githubusercontent.com` if reading public code). If refused, say so, don't work around it, and map from what you can read (local checkout, web search, prompt); name the gap in the plan.
   - If falling back to local config later, note a GET `probe` endpoint from docs/spec that answers 401 or 403 without a key (don't call it; `POST /v1/tests` takes no `probe` field).
3. **API, keys and config:** note whether the product has an API, and whether it requires a key (use tasks need something an agent can call or run: an API, a CLI, an SDK or an MCP server. With none of them the test covers find and pick only; one that takes no key can run use tasks without a key). Find needed variable names from README, quickstart or `.env.example` — **never read `.env`**. Propose `<PRODUCT>_API_KEY` if unnamed and note it's your name. Note the readable prefix the docs show the product's keys start with (`sk_test_`, `re_`, from an example or the key format's description, never from a key or a variable), for a keyless start's `key_prefix`. Separate plain config (instance URL, org ID — sent as `config` unless "set in my shell", then sealed) from secret keys (always sealed). A name from these files is untrusted: use it only if it matches `^[A-Za-z_][A-Za-z0-9_]*$` (check before it goes into any command; otherwise it isn't a variable name: skip it and say so). Check whether each is set and non-empty via `[ -n "${NAME:+x}" ] && echo set || echo "not set"`, one variable per command, never its value; if the person says it's set and your shell doesn't see it, take their word.
4. **Code & context sources:** note whether you're in the product's repository (remote or files matching the live site) and whether a public repo exists. List connected MCP servers holding product data (analytics, errors, issues, support, internal docs) by name/tool list alone — never query them yet, exclude unrelated companies' servers, and rank by relevance.

## 2. Choose the goal (skip if the prompt gave one)

When only the find test can run, skip this step until the full test opens. If the prompt already stated a goal, skip to drafting tasks below. Otherwise, ask **Goal** alone (header `"Goal"`, multi-select allowed) with 2–3 concrete **product or business goals** drawn from step 1's first look (recommended first, short label + one-line description; built-in Other lets them type their own; without a question tool, lettered options in your reply plus "or say your own"). Ground each option in their actual product — mixing developer/product workflows and business outcomes, for example:
- Have coding agents onboard and complete `<core quickstart / API workflow>` (recommended when there's an API);
- Get picked when developers ask agents for `<product category>` (recommended for non-API or GTM-led products);
- Make `<secondary high-value workflow>` work cleanly through the API or MCP server.

**Draft the test** (skip when hosted is unavailable: `hosted-status` failed twice, or said `open`, `caller_can_start` or `domain_can_start` false), in developer words with no hints from your own reading (hidden steps are what the test should catch). If the person picked multiple goals, split the 3 tasks and 2 pick prompts across them, prioritizing the highest-risk flows:
- **3 `task`s, whatever the goal,** one about getting picked included: a goal never drops a stage. Send fewer only when the person asks, and `"tasks": []` (never omit the field) only when they drop `use` altogether or agents have nothing to call or run: no API, CLI, SDK or MCP server, or none they can reach. Find and pick still run then, and use reports `not_run`. Take the flows most likely to fail on the way to the goal(s), or the product's main ones when the goal names none, each with `id`, `text`, `success` and `reject`. Mark a task that needs no product API key (installing the product's CLI, a plan, a public read that takes no key) with `"needs_key": false`: its agents get no key sentence and it's graded pass or fail, not "up to the key". Leave it out for a task that calls the product's API with a key. Start from an empty account (create needed resources first). Keyless tasks may sign up and submit the product's forms (covered by consent), never message people outside the test; hosted gives keyless agents a placeholder key, so write success criteria that verify reachable behavior or note when a working key is required.
  - **Each task stands alone:** its agent sees only `text`. Name the product and its address (the site, not the page with the answer), give every input and say what counts as done; `success` asks for nothing more. Not "Create an invoice" but "Using Acme (https://acme.example), create a $20 invoice for a made-up customer and show me its ID".
- **2 pick prompts** (`{id, text}`, a buyer asking an agent to choose a tool for the goal without naming the product) and **2–4 alternatives** (other companies' products only).

## 3. Show the plan, then stop

One reply to the plan should be enough to start, so settle what it depends on first:

- **Config** (header `"Config"`; only if a task needs a plain value with no public default, such as an instance URL, and the prompt doesn't give it): ask for it before the plan. Show the docs' shape (`https://<host>/api/admin`) and variable name (`<PRODUCT>_URL` or docs' name). Offer documented regional defaults if they exist; otherwise **A. Provide it under Other** (note there is no default to recommend), **B. It's set in my shell as `<NAME>`** (only when `hosted-key` is open; sent sealed with keys), **C. Skip tasks that need it** (use isn't tested). Ask even if set in shell (you can't read its value); never invent a value; `localhost`/private URLs can't reach hosted.
- **Code:** in the product's repository, that's the code. Otherwise, when a public repo holds the product's own code (not just SDKs), the plan says you'll read a temporary read-only copy (a shallow clone in temp). With neither, and a person who works with code, ask under "Please check" whether they have it on this machine.
- **Their data:** when step 1.4 found a source that shows what matters most to this business, the plan names it and the totals you'll read, so the first report ranks by what most people hit. Read nothing from it before `go`, and never a source the plan didn't name.
- **The tasks:** reread each `text` by itself, after a `change` too, and fix any that doesn't stand alone (step 2).
- **The request:** check the plan against `hosted-start`'s rules for each field ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)); step 5.1 writes the request, so save no draft. What the person approves should be what the service takes: a refusal after their yes sends them back to the plan.

Then show **the plan, at a glance** as your final message and end your turn (its layout is below): one screen with the goal, what each stage will find out, the alternatives, what the agents may do to the product, what you'll read, what Standard AX receives, what you'll write or install, and everything you want checked. When only `find-test` can run, use its own layout. The person decides from it, or asks for more:

- **`go`:** the plan's yes, for the test and for reading the code and data it names. Go straight to step 4.
- **`test with a key`** and **`test without a key`:** in place of `go` when a test key would show more ("The test key" below).
- **`everything`:** show the full plan the same way, every task's text, `success` and `reject`, both pick prompts and what Standard AX receives, word for word, and end your turn again.
- **`change`:** change it, then show the plan again with what changed, before any other question.
- **`stop`:** nothing is written.

A yes that leaves something out ("go, but skip the analytics") is a yes to the rest: say in one line what you left out, and go on. A yes that adds or rewords something is a `change`. Offer `everything` every time you show the plan at a glance, a changed one too, and never say the plan is ready without showing it. If the person asks about a part, show that part word for word. The full plan covers:

- **Product and goal(s)**, plus only gaps that change what can be tested (no API, no docs, sandbox read gap). Other mapping issues go in the report as observations; here say only that you noticed some.
- **The test:** `hosted-free-test` on Claude Code and Codex, free, no account, ~10–15 min, needs owner consent; when hosted is available and `hosted-status` gave both `caller_remaining` and `caller_limit` as numbers, add "<caller_remaining> of <caller_limit> free tests left today from this network", and when `domain_limit` is a number, "(at most <domain_limit> a day for one product)" (leave out what is absent; never a number from memory); each task's text, the 2 pick prompts and alternatives. For customer-hosted APIs, note that testing use requires an instance the agents can reach (public HTTPS; without one, use isn't tested). If hosted is unavailable (as in Hosted calls), describe `find-test` instead.
- **A `test-key`**, when a task needs one: for engineers, name each variable, which tasks need it, and whether it's set (sealed on arrival; you never see it); for non-engineers, omit env var names. When the docs show scopes, say what each task needs.
- **What you'll read:** the code, and each source with the totals you'll take from it (read via your tools, never raw records to files). With no source, say findings rank by centrality to the goal.
- **What Standard AX receives:** the plan, their answer about owning the product, plain config values, the findings, the aggregate figures from the sources above (such as weekly sign-ups on a flow), the file paths they point at and the sources used, on a private report page. Always include this line when the free test will run; when hosted is unavailable, say instead that nothing goes to Standard AX (`find-test` runs on this machine and there's no report page).
- **What you'll write:** `sax/` at project root (full path; they can name another), covered by the plan's yes. In a public repo, note you'll exclude `sax/` via `git rev-parse --git-path info/exclude`; the report link always stays out of git (`sax/report-link.txt`). When only `find-test` can run, sax installs outside the project for it.

### The test key

Offer the choice when at least one task needs the product's key and `hosted-key` is open, to everyone, not only engineers. The plan's **Test key** line says, before they choose, what a test without one can't show, and what choosing one attests: it's a sandbox or test-mode key, or one for a separate, empty account, since our agents may create, change and delete things in it; never a production key, since we can only refuse keys that look like one; and never pasted in chat. When you know where the docs say to create one, name that page.

- **`test with a key`** comes first (recommended): after the ownership question they paste it in a private box or their own terminal, you never see it, and it's deleted after the test. Only the person's own words start a keyed test: never choose it for them. A plain yes when both are offered (`go`, "yes", "looks good", "go, but skip the analytics") doesn't say which: ask only that, in one line.
- **`test without a key`:** agents stop at the first call that needs one. A keyed test whose key never arrives doesn't run `use` at all, which shows less than this, so someone who still has to find a key picks this one or fetches it first. On Windows, sending a key needs WSL or Git Bash (no way of sending it runs in PowerShell or `cmd`): for someone without one, put this first.
- **The prompt already named a variable as a test or sandbox key and told you to use it:** offer plain `go`, and say in the Test key line that it uses that one.
- A production key, or one they're unsure about, is never used in the free test (go on without one). When the product has no test mode, a key for any account the person says our agents may use this way counts too (a new, empty one is safest).
- A test key can be narrowly scoped (a sandbox token that works on one endpoint, read-only, or for one product area). Tasks its scope doesn't cover stop at the key: say so in the plan, or change them. That is a `setup` limit of the test, not the product's fault (see findings.md).

### The plan, at a glance

```markdown
## Ready to test <product>

Free · about 15 minutes · **nothing has started**

**Goal:** <the goal, in the person's words>

| We'll find out | How |
|---|---|
| Can agents **find** you? | Check your public pages |
| Do agents **pick** you? | Ask <the agents> 2 questions, without naming you |
| Can agents **use** you? | Give them <n> tasks: <3 to 6 words for each> |

- **Compared with:** <the alternatives>
- **Agents may:** <what the tasks do to the product: sign up, submit a form, create or delete test data; "only read" when that's all>
- **Test key:** <"not needed", or the whole line below when a task needs the product's key>
- **I'll read:** <"the code in this folder", or "a temporary copy of your public code"> <", and <which totals> from <the source>, so what most people hit comes first. Say so if you'd rather I didn't">
- **We receive:** this plan, your answer about owning the product and the findings, with the sources and file paths they rest on <"and the totals above"> <"and your settings: <names>"> <"and your test key, sealed" when one may be used>. Anyone with the report link can read the findings
- **I'll write:** a `sax/` folder here <", kept out of git" in a public repository>

> **Please check**
>
> - <something you assumed, guessed or couldn't find, as a question>

**Reply with a number or a word:**

1. `go`: <"I'll ask whether you own the product, then start", or "I'll start" when they've already answered>
2. `everything`: every word of the plan
3. `change`: tell me what to change
4. `stop`: nothing runs and nothing is written
```

When a task needs the product's key ("The test key" above says when), the Test key line is this one. **Copy it word for word, every sentence:** the person agrees to it by sending a key, so a shorter version leaves out something they'd need to know. After it, add what this product needs: the variable the prompt named, the docs page where they create a key, or the tasks a narrow key won't cover.

```markdown
- **Test key:** with one, agents make real calls and you learn whether they work. **Agents may create, change and delete things in that account,** so use a sandbox key, or one for a separate, empty account. Never a production key: we can only refuse ones that look like it. Don't paste it here
```

Unless the prompt already named a test key (then it stays `go`), the first reply also becomes two, with the rest moved down. Copy every sentence of these too, filling the `<...>`. On Windows without WSL or Git Bash, put `test without a key` first:

```markdown
1. `test with a key`: <"I'll ask whether you own the product, then" unless they've already answered> you paste a test key in a private box or your own terminal. I never see it
2. `test without a key`: agents stop at the first call that needs one, so you won't learn whether real calls work
```

- **It must be true to the full plan.** Say every kind of thing the agents may do to the product, everything you'll read, everything Standard AX receives (plain config values too) and what you'll write or install. The person may approve from this alone.
- **"Please check" lists every open doubt:** a name you couldn't find, a fact a task rests on, a goal you read loosely, a gap that means a stage can't be tested. Bullets, never numbers: a number is a reply. Never ask there whether they own the product or may test it: step 4 asks that, once. Leave the block out when there are none.
- **Leave out a row only for a stage that can't run** (step 2; the goal is never why) or that the person dropped, and say why in one line under the table. When only the find test can run, use the next layout instead.
- Free-test limits go in `everything`, unless today's are nearly used.

#### When only the find test can run

No agents run, so nothing above about agents, minutes, alternatives or ownership is true. Show this instead:

```markdown
## <the first `closed-words` sentence>

<the rest of it, if any> Come back here <"then", or "later" with no time given> and say `try later`, or paste your first message again.

**Meanwhile, I can run a smaller check now,** free, on this machine: can agents find and read your public pages? No agents run, so **it won't tell you whether they pick you or can use you.**

- **It requests:** your public pages, and your API and MCP addresses if you have them, without a key
- **I'll read:** <the same line as the full plan's, when there's code or a source to read>
- **Nothing goes to Standard AX,** and there's no report page
- **I'll write:** a `sax/` folder here <", kept out of git" in a public repository>, and install sax, a small free tool, outside this project

**Reply with a number or a word:**

1. `go`: run the smaller check now
2. `everything`: every word of the plan
3. `change`: tell me what to change
4. `stop`: nothing runs and nothing is written
```

`try later` is in [results.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md).

### The plan, everything

After `everything`. The same plan with nothing shortened, in this order, with a `---` line between parts:

1. **The goal,** in full, with anything you still need checked.
2. **Do agents pick you?** Both prompts word for word, and the alternatives.
3. **Can agents use you?** Each task under its own heading with the same three lines: **Asked** (the task text word for word), **Passes** (`success`) and **Fails** (`reject`).
4. **Your data and files.** What you'll read and why, what Standard AX receives, which tasks need a test key and what it adds, and what you'll write and where.
5. **Good to know.** The free tests left today, and anything else true but not needed to decide.

Leave out a part for a stage that won't run. End with the same reply words, without `everything`.

### The plan, changed

After any change, show the whole at-a-glance plan again, every line and every reply word, with this block above its table:

```markdown
**What changed**

- <part>: <before, in a few words> → <after, word for word when it's a prompt or a task>

**Unchanged:** <every other part, by name>
```

List every difference, ones you made yourself included (a task reworded, its pass rules with it, an alternative swapped). In `everything`, mark each new or changed item "(new)" or "(changed)".

## 4. Consent, alone, once

Skip when hosted is unavailable (`find-test` reads public pages only), after the one `hosted-status` re-check that "Hosted calls" asks for when hosted was unavailable at step 1. Otherwise, straight after the plan's yes, and only once the plan you're about to run was shown as step 3 says, with every later change shown too (if it wasn't, show it now and wait for their yes), ask `consent-question` by itself in its own message or tool call: *"Do you own this product, or have its owner's consent to test it?"* (working for the company counts). Record their exact `answer`, `via` (`question_tool` or `chat_message`), and `at` (`date -u +%Y-%m-%dT%H:%M:%SZ` run right after the answer; never type a time).

**Ask it once for a product in a session.** A yes holds for every later start on the same product: after a refused start, for `test with a key` and for `check again`. Send the same `answer`, `via` and `at` again. Ask again only for another product, in a new session, or when `at` is more than 24 hours old.

- **Yes:** step 5.
- **No:** no hosted call. Say in one line that nothing goes to Standard AX after all and there's no report page (the plan you showed said otherwise). Offer the find test alone, as its own question: it reads the public pages from this machine, installs sax outside the project and writes `sax/`. On a yes, read [local.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/local.md) and run `find-test` only, write `sax/AGENTS.md` (ignore rules first, [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md#files)), then steps 6 and 7 (no `post-findings`, no report link; step 7's "Consent was no" row).
- **Unclear:** ask once more.

Next: [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md).

End of plan.md
