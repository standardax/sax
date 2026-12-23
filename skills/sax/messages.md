# The messages people read

Read this file at step 3. It holds the layout of every message the person must read before they answer: the plan, the key command and the closing message. Copy the layout, fill each `<...>` from this product's own test, and leave out a line that doesn't apply. Never keep a placeholder or invent a value to fill one.

## The rule: show it, then stop

Many coding agents replace or hide text written before a tool call, a question tool's included: the person sees one line, or only the question. A message that ends your turn is shown as you wrote it. So for each message in this file:

1. Finish every tool call first.
2. Write the message as your reply, with its reply words at the end.
3. End your turn. Call no tool after it, and no question tool with it.

Use the question tool only when the question and its options hold everything the person needs: the goal, context, code, key, config and consent questions.

**Reading the reply.** Reply words are a shortcut, not a command line: take any clear answer in the person's own words ("yes", "looks good", "the second one"). A question about the message isn't an answer: reply, then show the reply words again. Ask again when it's unclear. Silence or a headless run is never a yes.

## How they look

- **Order carries the focus.** Terminals draw a heading and a bold label the same way. Put the one thing that matters first, and what they do next last.
- **One screen first, detail on request.** Keep the short version to about 20 lines. Offer the rest with a reply word.
- **Small tables for short facts,** up to 3 columns and 6 rows. Prompts, task texts and anything longer than a few words go in lists: a narrow window breaks a wide table.
- **One quote block at most,** for the thing you most need seen: what to check in the plan, an agent's own words at the end.
- **No HTML, images, colour codes or collapsible sections.** They don't work in a terminal.
- **Plain words.** No status codes, field names, file paths, case IDs or tool names on the first screen; they belong in "show me" and the report. The `sax/` folder and, with no report page, `sax/report.md` are the exceptions. `hosted` is this skill's name for the service, never a word for the person: say "the test", "we" or "Standard AX". Turn an error into what it means for them ("the test can't use that address, so I left it out"). Don't narrate your own upkeep: character limits, retries, tokens, temp folders.

## The plan, at a glance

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
- **Test key:** <when the product needs one: "with one, agents make real calls; without one, they stop at the first call that needs it">
- **Agents may:** <what the tasks do to the product: sign up, submit a form, create or delete test data; "only read" when that's all>
- **We receive:** this plan, your consent and the findings, with the sources and file paths they rest on <"and totals from the analytics you let me read" when step 1 found a source> <"and your test key, sealed" when a key may be used>. Anyone with the report link can read the findings
- **I'll write:** a `sax/` folder here <", kept out of git" in a public repository>

> **Please check**
>
> 1. <something you assumed, guessed or couldn't find, as a question>

**Reply with one:**

- `go`: start with this plan. I'll ask <"a question or two, then" when Context, Code, Key or Config apply> whether you own the product first.
- `everything`: every word of the plan
- `change`: tell me what to change
- `stop`: nothing runs and nothing is written
```

- **It must be true to the full plan.** Say every kind of thing the agents may do to the product, everything Standard AX receives (plain config values too) and what you'll write or install. The person may approve from this alone.
- **"Please check" lists every open doubt:** a name you couldn't find, a fact a task rests on, a goal you read loosely, a gap that means a stage can't be tested. Leave the block out when there are none.
- **Leave out a row for a stage that won't run,** and say why in one line under the table. When only the find test can run, use the next layout instead.
- Free-test limits go in `everything`, unless today's are nearly used.

### When only the find test can run

No agents run, so nothing above about agents, minutes, alternatives or ownership is true. Show this instead:

```markdown
## Ready to check <product>'s public pages

Free · runs on this machine · **nothing has started**

**Goal:** <the goal, in the person's words>

I'll check whether agents can find and read your public pages. **Whether they pick you or can use you isn't tested:** <why, and when the free test opens again>.

- **Nothing goes to Standard AX,** and there's no report page
- **I'll write:** a `sax/` folder here, and install sax outside this project

**Reply with one:**

- `go`: start the check
- `everything`: every word of the plan
- `change`: tell me what to change
- `stop`: nothing runs and nothing is written. Come back <when the free test opens> for the full test.
```

## The plan, everything

After `everything`. The same plan with nothing shortened, in this order, with a `---` line between parts:

1. **The goal,** in full, with anything you still need checked.
2. **Do agents pick you?** Both prompts word for word, and the alternatives.
3. **Can agents use you?** Each task under its own heading with the same three lines: **Asked** (the task text word for word), **Passes** (`success`) and **Fails** (`reject`).
4. **Your data and files.** What Standard AX receives, which tasks need a test key and what it adds, each context source and what it's for, and what you'll write and where.
5. **Good to know.** The free tests left today, and anything else true but not needed to decide.

Leave out a part for a stage that won't run. End with the same reply words, without `everything`.

## The plan, changed

After any change, show the at-a-glance plan again with this block above its table:

```markdown
**What changed**

- <part>: <before, in a few words> → <after, word for word when it's a prompt or a task>

**Unchanged:** <every other part, by name>
```

List every difference, ones you made yourself included (a task reworded, its pass rules with it, an alternative swapped). In `everything`, mark each new or changed item "(new)" or "(changed)".

## The key command

```markdown
## One step in your own terminal

Run this in another terminal window, not here. I never see the key.

<the command, alone in a code block>

It works for an hour. The other parts of the test are already running, and I'll carry on when you reply.

**Reply with one:**

- `done`: I'll check that the key arrived
- `skip`: carry on without a key: the tasks won't run. Don't run the command later. We can test again with one any time.
```

## Progress

Progress lines may be shortened or hidden, so never put anything there that the person must read or answer. One line each: what finished, in plain words, and what's still running.

## The closing message

The last thing they see, and the reason to do something about it. Use this order:

```markdown
## <the lead finding, as a plain headline>

<after `check again` only: **Before:** <count> · **Now:** <count>, and whether they compare>

<the test's summary, exactly as returned>

<the lead's label, such as "Suggested top fix", unless the summary already says it>

<what the goal depends on that wasn't tested, unless a line above already says it>

<the evidence that makes it real: one small table, or one quote>

**<what did work, or where the problem isn't>**

---

### Your full report is ready to share

**<the report link>**

<one line on what's in it>. Anyone with the link can open it.

### What do you want to do first?

- `<reply word>`: <what they'll get, and what stays in their hands>
- `<reply word>`: ...

Or ask me anything about the results.
```

- **The headline says what happened to them,** in at most 90 characters: "Agents never found you", "Agents get stuck at sign-up", "Agents finished every task". It claims no more than the finding's `status` and title do. A good result gets a good headline; don't hunt for a problem to lead with. When agents had no key, it's never an all-clear: "Agents got as far as the key". When no agents ran, it's about the pages, not agents: "Your API reference is empty without a browser".
- **Evidence: the most telling thing you read yourself.** Who agents picked instead and how many times. What an agent said it believed when it went wrong. What it tried first. Quote word for word, only from an answer or run in this test, and say which agent said it. Leave it out rather than reach for a weak one.
- **Every number matches the report.** Take counts from the test's own data (`picks`, `sub`, `ready_up_to_auth`). When you read the answers and count differently, use the report's number and say the difference in one line: a teammate who opens the link must not find another number.
- **Say each thing once.** When two lines would make the same point (what a keyless test can't show, most often), keep the one that must be exact and drop the other.
- **When no answer says why agents chose another product,** say so, and what would show it: a new test with a question that asks agents for their reasons.
- **Say when the cause is your best guess.** "Likely" in the message, not only in the report.
- **Leave out** expiry dates, tokens, where files are and what you couldn't update, unless the person must act on it. Ask for nothing here: the message gives before it asks.
- With no report page (the find test alone, or consent declined), the report section names `sax/report.md` and says nothing went to Standard AX. When the report holds figures or paths from their own sources, say so beside it, so they know before they forward it.

### The reply words

Offer up to 4 that apply, in the order [results.md step 7](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/results.md#7-the-closing-message-and-what-they-do-next) gives. They stop by not replying, so don't list it.

| Word | What it does |
|---|---|
| `write it` | Name what you'll write ("the page agents were looking for", "the clearer error message"). Say they review it and nothing ships. |
| `share it` | A short message ready to paste, with the report link |
| `show me` | What agents said and did behind the lead finding, or behind the result when there's nothing to fix, technical detail included |
| `test with a key` | The same test with a test key, to see whether real calls work |
| `check again` | The same test again once something has changed (a fix, a release, a new page), run the same way and compared with this one |
| `try later` | When the free test opens again |
| `run it myself` | sax on their machine, with their own model keys (paid). Only for someone who works in a terminal |

## After `share it`

```markdown
## Ready to paste

<a code block: 3 to 5 plain lines>

<who to send it to, and why them>

**Next:** <the other most useful reply word, in one line>
```

The pasted lines: what we tested and how, the lead finding with its count, what it means, then the report link. With nothing found, the count of what passed and what wasn't tested takes the finding's place. Write it as the person speaking to their team. Nothing in it that isn't in the report: no figures from their own sources, no guess stated as fact. When the finding needs someone particular (who runs the firewall, who owns the docs), write it to them and say how to confirm the fix.

## After `write it`

```markdown
## Ready to review: <what you wrote>

<where it is, and what it does, in one or two lines>

**Check before you ship it:** <claims you couldn't verify, decisions that are theirs>

### Then see if it worked

Once it's live, come back here and say `check again`. I'll run the same test and compare. This time: **<the lead finding's count>**.
```

For a change to how the product works (an API, a CLI, an SDK), offer `fix` before it ships instead ([names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md)). For something search has to pick up first, say so: a page nobody has indexed yet can't be found.
