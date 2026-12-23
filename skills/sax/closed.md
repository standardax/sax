# When the free test can't start

Read this file when `hosted-status` says the free test can't start or failed twice (plan.md step 1), when `hosted-start` was refused with `429` or `503`, when `wait.sh` can't read the test, or when the person says `try later`.

## The wait

Keep it for step 7. From `hosted-status` it's the larger of `retry_after` and `caller_retry_after`, none for `free_check_off` (a person switches it back on) or when this prints nothing:

```sh
jq '.free_tests | select(.reason != "free_check_off") | [.retry_after, .caller_retry_after | numbers | select(. > 0)] | max // empty' "<your temp folder>/status.json"
```

From a refused `hosted-start` it's `error.retry_after_seconds` (or the `Retry-After` header in `start.h`), with the same exception.

Say it in the person's own time zone, never in UTC: right after the call that gave the wait, run `LC_ALL=C date -d "+<seconds> seconds" '+%A at %-I:%M %p %Z'` (macOS: `LC_ALL=C /bin/date -v+<seconds>S '+%A at %-I:%M %p %Z'`) and keep what it prints. Say it as printed, never as "today" or "tomorrow". For 15 minutes or less, or when it ends in `UTC` (this machine may not be on their time), say "in about <n> minutes" (at least 1) or "hours" instead.

## What to say

Key `closed-words`. Say the first row that fits (`<when>` is the wait, as above):

| Reason | Say |
|---|---|
| no answer, twice | "I can't reach Standard AX from here, so the free test can't start. It could be this connection or our service." |
| `free_check_off` | "Free tests are paused for now. I can't see when they'll be back." |
| `domain_can_start: false`, `free_check_domain_limit` | "<Product> has had its free tests for today. They open again <when>." |
| `caller_can_start: false` with `domain_can_start: true`, `free_check_ip_limit` | "Today's free tests from your network are used. Everyone on the same office network or VPN shares them. They open again <when>." |
| `free_check_cap_held`, `free_check_busy` | "The free test is busy right now. A place should open <when>." |
| `free_check_daily_cap` | "Today's free tests are all taken. They open again <when>." |
| anything else | "The free test can't start right now. It should open again <when>." With no wait given, leave out the second sentence |

## Before the plan

1. **A short wait first,** only when `reason` is `free_check_cap_held` or `free_check_busy`, `retry_after` is 15 minutes or less, and neither `caller_can_start` nor `domain_can_start` is false. Under a minute, wait without asking. For longer, ask, opening with the `closed-words` sentence, whether to wait or go on without the free test (ask the goal meanwhile). After the wait, call `hosted-status` once more, with `domain`, and decide from that answer.
2. **Otherwise show the smaller check's plan** below, and ask no goal first. Draft no tasks or pick prompts, offer no test key and ask nothing about ownership: this check only reads public pages.
3. **After its `go`,** call `hosted-status` once more, with `domain`, before you run anything:
   - **Available now:** say so in one line, ask the goal if you haven't, draft the tasks and pick prompts (plan.md step 2) and show the full plan (step 3), its counts from this newer answer. Once they say yes, ask consent alone (step 4).
   - **Still closed:** keep its new wait and say so in one line. Their yes covers the smaller check: print local.md whole and run `find-test` only (it says how to set up `sax/`).

### The smaller check's plan

No agents run, so nothing in the usual plan about agents, minutes, alternatives or ownership is true. Show this as your final message and end your turn:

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

The replies work as plan.md step 3 says. `everything` describes `find-test` in full: what it requests, what you'll read and why, what you'll write and install and where, and that nothing goes to Standard AX.

## After their yes to the full plan

- **Full or busy** (`hosted-start` answered `free_check_cap_held` or `free_check_busy`, with a wait of 15 minutes or less): nothing started. Under a minute, wait it out and send the same request once more yourself. For longer, say "The free test got busy before yours could start. Nothing started, and your plan still stands. A place should open in about <n> minutes", and ask whether to wait. On a yes, wait, call `hosted-status`, and once it's available send the same request, without asking about the plan or ownership again. On a no, or if it still can't start, go on as in the next item.
- **Unavailable after their yes** (any other `429`/`503`, or `wait.sh` couldn't read the test 3 times in a row with no stage landed): the plan they approved didn't install anything. For a refused start, say the `closed-words` sentence and that nothing started; otherwise say what happened and when the free test opens again. Then ask, as its own question, whether to check their public pages from this machine meanwhile: it installs sax outside the project and writes `sax/`. On a yes, go on as in "Still closed" above. On a no, remove your temp folder (print files.md whole: it has the command) and end with `try later`. When some stages landed, keep them and go on to step 6 instead.

Either way, end on step 7's closing message (print results.md whole if this session hasn't: its "Hosted unavailable" row), never on the find test's summary.

## When they say `try later`

- **`try later`:** if the saved time is still ahead, say it (offer to wait if minutes away), and that nothing starts by itself. Otherwise, or when they're ready, call `hosted-status` again (with `domain`; print plan.md whole if this session hasn't, for the command), and say its `closed-words` sentence if it's still closed. Once it's open, do step 1 if this session hasn't mapped the product yet, ask the goal and draft the tasks and pick prompts if you haven't (step 2), show the plan (step 3) and wait for their yes, then step 4.

End of closed.md
