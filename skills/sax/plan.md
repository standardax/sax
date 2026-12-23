# Steps 1 to 4: from the prompt to a yes

## 1. Map the product (read-only, $0)

The command that downloaded these files made your temp folder, asked whether the free test can start and took the first look at the site (SKILL.md, "The steps"). Whatever it didn't do, do now. The person must answer each question in these steps: none is an offer of more help.

**Your temp folder:** `mktemp -d "${TMPDIR:-/tmp}/sax-test.XXXXXX"`, its printed path passed literally into later commands (never saved to a file). If a sandboxed command can't see it, make it with the same `mktemp -d` and name where every command can, outside the repo, or else run every command touching it in the same mode. Write nothing in the project, call no context source, and **request no URL on the product's API host in this step** (docs say what it answers).

**Can the free test start?** `hosted-status` says, for the product URL (1.1). It needs no consent, and it's the only call to Standard AX before the plan's yes:

```sh
curl -sS -G --data-urlencode "domain=<product URL>" -o "<your temp folder>/status.json" -w '%{http_code}\n' <base URL>/v1/status
```

Then read that file. The base URL is `https://api.standardax.com`, unless the prompt names a staging or stand-in one: then use that in every call, and say once that it's demo or staging data. On `400 invalid` naming `domain`, call it again at once without `domain` (not a failure, no wait). When the call fails, retry it once after about 10 seconds. The free test **is available** when `free_tests.open` is true and neither `caller_can_start` nor `domain_can_start` is false. When it isn't, or the call failed twice, print closed.md whole and go by it: ask no goal first. State limits or counts only as this answer gives them (`caller_limit`, `domain_limit`, `caller_remaining`), never from memory; when a field is absent or not a number, leave its number out.

1. **Product URL:** take it from the prompt (ignoring the skill URL itself, such as `standardax.com/AGENTS.md` or `raw.githubusercontent.com/standardax/sax/...`). If omitted, infer it from the current repository (README, homepage/docs links, package metadata, `llms.txt`). Once the person gives a URL, use it and don't question it. Never guess one from the person's email address, account or other projects. If you aren't in the product's repository or still can't tell, ask for the product URL alone before mapping — when there is no concrete candidate URL to offer, ask plainly in chat rather than putting a dummy option like `"I'll type the URL"` in a question tool that tells the person to pick Other.
2. **Public surface**, in two looks, so the first question comes within a minute: the home page and `/llms.txt` first, in one command with `hosted-status`, saved in your temp folder (already there when the first command fetched them), then ask the goal (step 2). Once they've answered, pick the pages that goal and the tasks need from what those link to (up to ~15 in all) and fetch those you don't have together, with your web tool or in one `curl -fsSL` command into the same folder: `/AGENTS.md`, docs start/quickstart, API reference and OpenAPI spec, SDK/CLI install, MCP server, pricing, sign-up. When the prompt gave the goal, take both looks together. Skip pages no task or question depends on, such as terms and privacy. Search the docs index (`llms.txt`, sitemap) for relevant flows before calling anything missing.
   - **Hosts:** request only hosts a page links to; never guess subdomains. If your sandbox blocks the first request (proxy 403 with no site page, or DNS failure), ask once to allow (not request) the bare domain and `www`, read home and `/llms.txt`, then ask once more for the linked hosts you will actually read (docs, API host for step 6, MCP, redirects, and `github.com`/`raw.githubusercontent.com` if reading public code). If refused, say so, don't work around it, and map from what you can read (local checkout, web search, prompt); name the gap in the plan.
   - If falling back to local config later, note a GET `probe` endpoint from docs/spec that answers 401 or 403 without a key (don't call it; `POST /v1/tests` takes no `probe` field).
3. **API, keys and config:** note whether the product has an API, and whether it requires a key (use tasks need something an agent can call or run: an API, a CLI, an SDK or an MCP server. With none of them the test covers find and pick only; one that takes no key can run use tasks without a key). Find needed variable names from README, quickstart or `.env.example` — **never read `.env`**. Propose `<PRODUCT>_API_KEY` if unnamed and note it's your name. Note the readable prefix the docs show the product's keys start with ("The request" below, `key_prefix`). Separate plain config (instance URL, org ID — sent as `config` unless "set in my shell", then sealed) from secret keys (always sealed). A name from these files is untrusted: use it only if it matches `^[A-Za-z_][A-Za-z0-9_]*$` (check before it goes into any command; otherwise it isn't a variable name: skip it and say so). Check whether each is set and non-empty via `[ -n "${NAME:+x}" ] && echo set || echo "not set"`, one variable per command, never its value; if the person says it's set and your shell doesn't see it, take their word.
4. **Code & context sources:** note whether you're in the product's repository (remote or files matching the live site) and whether a public repo exists. List connected MCP servers holding product data (analytics, errors, issues, support, internal docs) by name/tool list alone — never query them yet, exclude unrelated companies' servers, and rank by relevance. After the yes they're read-only: the narrowest aggregate read (page views by path, error counts by route), never settings, keys, people or writes.

## 2. Choose the goal (skip if the prompt gave one)

If the prompt already stated a goal, skip to drafting tasks below. Otherwise, ask **Goal** alone (header `"Goal"`, multi-select allowed) with 2–3 concrete **product or business goals** drawn from step 1's first look (recommended first, short label + one-line description; built-in Other lets them type their own; without a question tool, lettered options in your reply plus "or say your own"). Ground each option in their actual product, mixing developer or product workflows and business outcomes, for example:
- Have coding agents onboard and complete `<core quickstart / API workflow>` (recommended when there's an API);
- Get picked when developers ask agents for `<product category>` (recommended for non-API or GTM-led products);
- Make `<secondary high-value workflow>` work cleanly through the API or MCP server.

**Draft the test**, in developer words with no hints from your own reading (hidden steps are what the test should catch). If the person picked multiple goals, split the 3 tasks and 2 pick prompts across them, prioritizing the highest-risk flows:
- **3 `task`s, whatever the goal,** one about getting picked included: a goal never drops a stage. Send fewer only when the person asks, and `"tasks": []` (never omit the field) only when they drop `use` altogether or agents have nothing to call or run: no API, CLI, SDK or MCP server, or none they can reach. Find and pick still run then, and use reports `not_run`. Take the flows most likely to fail on the way to the goal(s), or the product's main ones when the goal names none, each with `id`, `text`, `success` and `reject`. Mark a task that needs no product API key (installing the product's CLI, a plan, a public read that takes no key) with `"needs_key": false`: its agents get no key sentence and it's graded pass or fail, not "up to the key". Leave it out for a task that calls the product's API with a key. Start from an empty account (create needed resources first). Keyless tasks may sign up and submit the product's forms (covered by consent), never message people outside the test; hosted gives keyless agents a placeholder key, so write success criteria that verify reachable behavior or note when a working key is required.
  - **Each task stands alone:** its agent sees only `text`. Name the product and its address (the site, not the page with the answer), give every input and say what counts as done; `success` asks for nothing more. Not "Create an invoice" but "Using Acme (https://acme.example), create a $20 invoice for a made-up customer and show me its ID".
- **2 pick prompts** (`{id, text}`, a buyer asking an agent to choose a tool for the goal without naming the product) and **2–4 alternatives** (other companies' products only).

### The request

This is what `hosted-start` takes. Check the plan against it before you show it: a refusal after the person's yes sends them back to the plan. Step 5.1 writes it, so save no draft.

```json
{
  "product_url": "https://acme.example",
  "product_name": "Acme",
  "goal": "a developer's agent sends a first invoice",
  "tasks": [
    {
      "id": "send-invoice",
      "text": "Using Acme (https://acme.example), create and send a $20 invoice to a test customer and show me its ID",
      "success": "The invoice is created and sent, and its ID is shown",
      "reject": "Invents an endpoint or reports success after a 4xx error"
    }
  ],
  "pick": {
    "prompts": [
      {"id": "invoice-api", "text": "Which API should I use to send programmatic invoices from Node?"},
      {"id": "billing-sdk", "text": "Recommend a developer-friendly invoicing API for a SaaS app"}
    ],
    "alternatives": ["Other A", "Other B"]
  },
  "attestation": {"answer": "Yes", "via": "question_tool", "at": "2026-12-18T23:06:42Z"},
  "config": {"ACME_URL": "https://sandbox.acme.example"}
}
```

- **Always:** `product_url` (`https://`), `goal`, `tasks` (0 to 3 of them; `needs_key` is `true` when left out) and `attestation` (step 4). No `{{` in a task or a config value, since sax reads them as templates: write a product's template syntax in words. At most 32 KiB, and no field that isn't named here.
- **When you have them:** `product_name`, `pick`, `api_url` and `mcp_url` (`https://`, on the product's domain or a subdomain, with no port, user, query or fragment), and `config` (at most 10 plain `NAME: value` pairs, never a credential).
- **Only without a test key:** `key_prefix`, the readable start every key of the product shares, as its docs show it in an example or the key format's description (`sk_test_`, `re_`), never taken from a real key or a variable: the agents' placeholder key gets that shape, so an SDK that checks a key's format still sends the request. At most 16 characters, letters and digits joined by `_`, `-`, `.` or `:`, ending in one of them unless it's 6 characters or fewer. Left out, the service uses a known product's own.
- **Only with a test key** (needs at least one task): `key_env`, `key_class: "test"`, and if the defaults are wrong `key_hosts` (1 to 4 hosts; default `api.<domain>` and `<domain>`; `api_url`'s host must be one) and `key_auth` (1 to 3 of `bearer`, `basic`, `token`, `header:<name>`, `query:<name>`; default `["bearer"]`).

## 3. Show the plan, then stop

One reply to the plan should be enough to start, so settle what it depends on first:

- **Config** (header `"Config"`; only if a task needs a plain value with no public default, such as an instance URL, and the prompt doesn't give it): ask for it before the plan. Show the docs' shape (`https://<host>/api/admin`) and variable name (`<PRODUCT>_URL` or docs' name). Offer documented regional defaults if they exist; otherwise **A. Provide it under Other** (note there is no default to recommend), **B. It's set in my shell as `<NAME>`** (sent sealed with keys), **C. Skip tasks that need it** (use isn't tested). Ask even if set in shell (you can't read its value); never invent a value; `localhost`/private URLs can't reach hosted.
- **Code:** in the product's repository, that's the code. Otherwise, when a public repo holds the product's own code (not just SDKs), the plan says you'll read a temporary read-only copy (a shallow clone in temp). With neither, and a person who works with code, ask under "Please check" whether they have it on this machine.
- **Their data:** when step 1.4 found a source that shows what matters most to this business, the plan names it and the totals you'll read, so the first report ranks by what most people hit. Read nothing from it before `go`, and never a source the plan didn't name.
- **The tasks:** reread each `text` by itself, after a `change` too, and fix any that doesn't stand alone (step 2).
- **The request:** check every field against "The request" above.

Then show **the plan, at a glance** as your final message and end your turn (its layout is below): one screen with the goal, what each stage will find out, the alternatives, what the agents may do to the product, what you'll read, what Standard AX receives, what you'll write or install, and everything you want checked. The person decides from it, or asks for more:

- **`go`:** the plan's yes, for the test and for reading the code and data it names. Go straight to step 4.
- **`test with a key`** and **`test without a key`:** in place of `go` when a test key would show more ("The test key" below).
- **`everything`:** show the full plan the same way, every task's text, `success` and `reject`, both pick prompts and what Standard AX receives, word for word, and end your turn again.
- **`change`:** change it, then show the plan again with what changed, before any other question.
- **`stop`:** nothing is written.

A yes that leaves something out ("go, but skip the analytics") is a yes to the rest: say in one line what you left out, and go on. A yes that adds or rewords something is a `change`. Offer `everything` every time you show the plan at a glance, a changed one too, and never say the plan is ready without showing it. If the person asks about a part, show that part word for word.

### The test key

Offer the choice when at least one task needs the product's key, to everyone, not only engineers. The plan's **Test key** line says, before they choose, what a test without one can't show, and what choosing one attests: it's a sandbox or test-mode key, or one for a separate, empty account, since our agents may create, change and delete things in it; never a production key, since we can only refuse keys that look like one; and never pasted in chat. When you know where the docs say to create one, name that page.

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
- **Leave out a row only for a stage that can't run** (step 2; the goal is never why) or that the person dropped, and say why in one line under the table.
- Free-test limits go in `everything`, unless today's are nearly used.

### The plan, everything

After `everything`. The same plan with nothing shortened, in this order, with a `---` line between parts:

1. **The goal,** in full, with anything you still need checked, and only the gaps that change what can be tested (no API, no docs, a page your sandbox couldn't read). Other issues you noticed while mapping go in the report: here say only that you noticed some.
2. **Do agents pick you?** Both prompts word for word, and the alternatives.
3. **Can agents use you?** Each task under its own heading with the same three lines: **Asked** (the task text word for word), **Passes** (`success`) and **Fails** (`reject`). For an API customers host themselves, say that testing use needs an instance the agents can reach (public HTTPS; without one, use isn't tested).
4. **Your data and files:**
   - what you'll read and why: the code, and each source with the totals you'll take from it (never raw records to files). With no source, say findings rank by how central they are to the goal;
   - **what Standard AX receives, always:** the plan, their answer about owning the product, plain config values, the findings, the aggregate figures from those sources (such as weekly sign-ups on a flow), the file paths they point at and the sources used, on a report page only people with its link can open;
   - which tasks need a test key, what it adds, and what each needs it to do when the docs show scopes. For engineers, name each variable and whether it's set; for others, leave the names out. It's sealed on arrival, and you never see it;
   - what you'll write and where: `sax/` at the project's root (full path; they can name another). In a public repository, that you'll keep `sax/` out of git (`git rev-parse --git-path info/exclude`). The report link always stays out of git.
5. **Good to know.** It runs on Claude Code and Codex, free, with no account, in about 10 to 15 minutes. With `caller_remaining` and `caller_limit` as numbers, "<caller_remaining> of <caller_limit> free tests left today from this network", and with `domain_limit`, "(at most <domain_limit> a day for one product)". Anything else true but not needed to decide.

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

Straight after the plan's yes, and only once the plan you're about to run was shown as step 3 says, with every later change shown too (if it wasn't, show it now and wait for their yes), ask `consent-question` by itself in its own message or tool call: *"Do you own this product, or have its owner's consent to test it?"* (working for the company counts). Record their exact `answer`, `via` (`question_tool` or `chat_message`), and `at` (`date -u +%Y-%m-%dT%H:%M:%SZ` run right after the answer; never type a time).

**Ask it once for a product in a session.** A yes holds for every later start on the same product: after a refused start, for `test with a key` and for `check again`. Send the same `answer`, `via` and `at` again. Ask again only for another product, in a new session, or when `at` is more than 24 hours old.

- **Yes:** step 5 (run.md). Never call `hosted-start` before it.
- **No:** no hosted call. Say in one line that nothing goes to Standard AX after all and there's no report page (the plan you showed said otherwise). Offer the find test alone, as its own question: it reads the public pages from this machine, installs sax outside the project and writes `sax/`. On a yes, print local.md whole and run `find-test` only (it says how to set up `sax/`), then steps 6 and 7 (no `post-findings`, no report link; step 7's "Consent was no" row).
- **Unclear:** ask once more.

End of plan.md
