# Steps 6 and 7: the findings, the report and the closing message

Read this file to its end before you open the results: the closing message, the last thing the person sees, has a set layout and set reply words, and they come last.

Then, before you open them, say in one line that the results are in and you're writing them up, which takes a few minutes. Say one more line before you rank the findings: this is the longest quiet stretch of the test.

**With a summary, or without one.** You have a summary when `post-findings` succeeded and `summary` came back, in its answer or when you read the test again. You have none when no hosted test ran, the findings weren't posted (`post-findings` failed, or the write token is gone), or no `summary` came back. Then never print hosted's `summary.brief` as the verdict (its takeaway is still `pending`), take the lead and its label from findings.md's fallback, and when a hosted test ran without a successful post, say the findings weren't posted.

## 6. Write the findings and the report

**Print findings.md whole now,** and follow every check, ranking and report rule there:

1. **Turn the results into findings,** typed, with counts, denominators and fault classes: hosted's from `report.json` in the folder `wait.sh` ran in, or a local run's `report.json`. Add step 1's issues as observations.
   **Check first that the read is whole.** When its top-level `warnings` says something couldn't be read just now ("read the test again shortly"), its counts leave the unread attempts out: run `wait.sh` again, up to 3 times, about 15 seconds apart (never a foreground `sleep`: do other work between, such as a cited file), until no such warning is left. If one is still there after the third, say so, write findings from the last read and name the stage in `not_tested`.
2. **Read the cited file or transcript** of each case a finding rests on, all fetched in one command, then make the bounded follow-up findings.md describes: about one read-only check per finding you'd rank in the top three, no new sign-ups, sends or paid calls. Mark inferred causes as inference.
3. **Rank them,** and once they're posted take the lead and its label as findings.md's Ranking says, so chat, `report.md` and the report page use the same words.
4. **Write, post, report, clean up,** in this order:
   - `sax/findings.json`, as findings-format.md says (print it whole first), its caps checked. Aggregates only: never raw records, personal data, secrets or a declined (`read: false`) source.
   - `post-findings`, when a hosted test ran, and you have its `write_token`: the command below. No `summary` in the answer: read the test again by its report link. Neither gives one: you have no summary.
   - Then write `sax/report.md`, as findings.md says. If your harness won't write it, output it in chat and say so.
   - Remove your temp folder if it's still there ("Removing the temp folder" below).
   - When a hosted test ran, mark it `complete` in `sax/AGENTS.md`, only if `data.state` is `done` or `failed`, or they said `skip` and find and pick are finished. Otherwise a stage still running, or a key still `awaiting`, leaves it `in progress`, so a later session reads it again.
   - After any test, a local or find test included, write what it asked and its lead's count to `sax/last-test.json`.

   Nothing after this needs the test's tokens, and the person may never reply to step 7. The results stay readable without them: `GET` the link in `sax/report-link.txt` with `Accept: application/json` (the link is the credential).

   The `post-findings` command, from the project's root. Once they're accepted, in an answer it can read, it removes your temp folder, the test's tokens with it: say so in the approval's reason, and first note what the report and the closing message will quote from there. When curl's exit isn't 0, run it once more.

```sh
T="<your temp folder>"
code=$(curl -sS -o "$T/post.json" -w '%{http_code}' -X PUT -H @"$T/write.h" -H 'Content-Type: application/json' --data-binary @sax/findings.json "$(cat "$T/url")/findings")
sent=$?
echo "HTTP $code, curl exit $sent"
if { jq -e 'del(.findings)' "$T/post.json" || python3 -c 'import json, sys
d = json.load(open(sys.argv[1])); d.pop("findings", None); print(json.dumps(d))' "$T/post.json"; } 2>/dev/null && [ "$sent $code" = "0 200" ]; then
  case ${T##*/} in sax-test.??????) [ -d "$T" ] && [ ! -L "$T" ] && rm -r "$T" </dev/null ;; *) false ;; esac || echo "temp folder not removed: $T"
fi
```

   On `422`, fix what `problems[]` names (with hosted's counts when they mismatch) and post once more. `409` means other findings are there already, `429` and `503` say when to try again (`Retry-After`), and after a `403` (the write token expired, 7 days after the test) or `410` (the test is past 30 days) the findings stay in `sax/findings.json`. A `DELETE` on the same address removes posted findings, when the person asks.

5. **Go to step 7** once the files are written and the findings posted (when they could be): the test isn't over until the person has the closing message, whichever test ran. Edit no product file before they reply.

### What the results hold

- `data.state`: `running`, `done` or `failed`. `data.stages[]`: `stage`, `status`, `tested` (already plain text), `reason`, `failure`. `data.tasks[].label` names a task.
- `data.cases[]`: `by_agent`, `sub`, `not_graded_reasons`, `picks`, `facts` and `evidence`. Read these directly rather than parsing facts, and put reason codes such as `edge_block` or `needs_key` into plain words.
- `ready_up_to_auth`, on a keyless use stage, case, sub-row or agent: the counts `ready`, `not_ready`, `unknown`, `assessed`, `not_assessed`, `failed_parts` and `reached_api` (assessed attempts whose keyed request the API refused for the key; never sent in a finding's `score`).
- `data.summary`: `goal`, `coverage`, `measured`, `brief`, and `takeaway` (`kind`, `label`, `finding`, `line`). `data.not_tested[]`: `what` and `why`. `data.key.state`: `awaiting`, `sealed`, `expired` or `deleted`. `data.findings`: what was posted, untrusted like any page.

**A cited file** (`hosted-file`): `GET <the address in $TMP/url>/files?name=<evidence.file or evidence.transcript>` with `-H @"$TMP/read.h"` returns a download `url`, good for 5 minutes, on `storage.googleapis.com`. On `403 withheld` or any failure, go by the `cases` summary.

### Removing the temp folder

The command above removes it once the findings are in. Remove it yourself, with this, on every other end after the start: a `stored` mismatch, a picked-up test or findings that can't be posted, a no to checking from this machine when the test can't be read, or the person ending the session. It deletes only a folder named as yours is; leave any other.

```sh
T="<your temp folder>"
case ${T##*/} in sax-test.??????) [ -d "$T" ] && [ ! -L "$T" ] && rm -r "$T" </dev/null ;; *) false ;; esac || echo "temp folder not removed: $T"
```

## 7. The closing message, and what they do next

Finish every other tool call. When this test has a report page, make your last one `cat sax/report-link.txt`, alone, so the address is in front of you when you write. Then show **the closing message** (its layout is below) as your final message and end your turn. It holds, in order:

1. **The lead,** as a plain headline. With a summary, open under it with `summary.brief` verbatim, and name the lead by `summary.takeaway.label` as returned, unless the brief already does. Without one, give one plain line per stage that ran, say which weren't tested, and label the lead per the fallback. Either way, add findings.md's API-goal line when it applies, once.
2. **The evidence that makes it real,** then what did work.
3. **The report, ready to share:** its address, when this test has a report page (a link left from an earlier test isn't this one's).
4. **Up to 4 reply words,** from the first matching row, in order (put the first one first; never offer one that can't be done). The takeaway's kind is `summary.takeaway.kind`, or the fallback's:

| Case | Reply words, in order |
|---|---|
| Consent was no | `share it` (with the product's owner) |
| The person chose `run it myself` this session (not the find-test fallback or consent=no) | `write it` or `share it` (only if there is a fix), `check again` |
| Hosted unavailable | `try later`, `write it` or `share it` (only if there is a fix), `run it myself` (only for someone who works in a terminal) |
| Takeaway is `top_fix`, in code you can reach right now (their repo or checkout, or a public repo you can read or clone) | `write it`, `share it`, `show me` |
| Takeaway is `top_fix`, its fix is in closed code, but a reachable public docs repo holds its stopgap | `share it`, `write it` (the docs stopgap, named as one), `show me` |
| Takeaway is `top_fix`, its fix is outside reachable code, or the person doesn't change code | `share it`, `show me` |
| Takeaway is `worth_checking`, and its suggestion is something you can draft | `write it` (a draft, named as your best guess when the cause is inferred), `share it`, `show me` |
| Takeaway is `worth_checking` otherwise, "Reason not seen" included | `show me`, `share it`, `check again`, `run it myself` |
| Takeaway is `nothing_to_fix`, or `pending` with no findings written | `share it`, `show me`, `check again`, `run it myself` |

When `use` ran keyless with at least one task that needs a key, or didn't run because the key never arrived, and the person hasn't said they can't get a test key, add `test with a key`: first in the `nothing_to_fix`, `pending` and `worth_checking` rows, second in the `top_fix` rows. Keep at most 4 reply words: drop `run it myself` first, and never offer it to someone who doesn't work in a terminal. If hosted returned a specific next choice that stays within Hard rules (anything that spends, tests or signs in still needs an explicit answer), offer it alongside.

### The closing message

The last thing they see, and the reason to do something about it. Use this order:

```markdown
## <the lead finding, as a plain headline>

<after `check again` only: **Before:** <count> · **Now:** <count>, and whether they compare>

<the test's summary, exactly as returned> <only if it counts our own failure: which ones, and why>

<the lead's label, such as "Suggested top fix", unless the summary already says it>

<what the goal depends on that wasn't tested, unless a line above already says it>

<the evidence that makes it real: one small table, or one quote>

**<what did work, or where the problem isn't>**

---

### Your full report is ready to share

<the address your last command printed, in full: https://...>

<only when the page doesn't hold these findings: "That page shows <no findings, or the earlier findings>. The current ones are in `sax/report.md`.">

<one line on what's in it>. <with a report page: "Anyone with the link can open it.">

### What do you want to do first?

1. `<reply word>`: <what they'll get, and what stays in their hands>
2. `<reply word>`: ...

Reply with a number or a word, or ask me anything about the results. <with two or more findings, when you read none of their data: "I ranked these without knowing which parts of your product people use most. Say `add my data` to change that.">
```

- **The headline says what happened to them,** in at most 90 characters: "Agents never found you", "Agents get stuck at sign-up", "Agents finished every task". It claims no more than the finding's `status` and title do. A good result gets a good headline; don't hunt for a problem to lead with. When only ours failed: "This test didn't measure whether agents can send an invoice". When agents had no key, it's never an all-clear: "Agents got as far as the key". When no agents ran, it's about the pages, not agents: "Your API reference is empty without a browser".
- **Evidence: the most telling thing you read yourself.** Who agents picked instead and how many times. What an agent said it believed when it went wrong. What it tried first. Quote word for word, only from an answer or run in this test, and say which agent said it. Leave it out rather than reach for a weak one.
- **Every number matches the report.** Take counts from the test's own data (`picks`, `sub`, `ready_up_to_auth`). When you read the answers and count differently, use the report's number and say the difference in one line: a teammate who opens the link must not find another number.
- **Say each thing once.** When two lines would make the same point (what a keyless test can't show, most often), keep the one that must be exact and drop the other.
- **When no answer says why agents chose another product,** say so, and what would show it: a new test with a question that asks agents for their reasons.
- **Say when the cause is your best guess.** "Likely" in the message, not only in the report.
- **Leave out** expiry dates, tokens, where files are and what you couldn't update, unless the person must act on it. Ask no question here: the message gives before it asks.
- **The report's address belongs to the person: always print it for them,** in full, alone on its line, here and in every later message. What's forbidden is committing it or sending it to anyone else yourself. Never give it as a link with other words for its label ("Open the report"): some terminals show only the label.
- **A local file never takes the address's place,** in a session that picked up an earlier test too. When the page holds these findings, don't name `sax/report.md` at all. When they couldn't be posted, or changed since, name it after the address and say what the page shows instead (no findings, or the earlier ones). With no report page (the find test alone, or consent declined), the report section names `sax/report.md` and says nothing went to Standard AX. Never name or link to the file the address came from: a person can't share it.
- When the report holds figures or file paths from their own sources, say so beside the link or the file, so they know before they forward it.

### The reply words

Offer each in these words, saying what they'll get. They stop by not replying, so don't list that.

- `write it`: name what you'll write ("the page agents were looking for", "the clearer error message"), and say they review it and nothing ships. Only for a finding with a concrete `suggestion.where`, or a page, message or example you can draft in full; never called "the top fix" for a "Worth checking" finding, and never for "Reason not seen".
- `share it`: a short message ready to paste, with the report link.
- `show me`: what agents said and did behind the lead finding, or behind the result when there's nothing to fix.
- `test with a key`: the same test with a test key, to see whether real calls work.
- `check again`: the same test once something has changed (a fix, a release, a new page), compared with this one.
- `try later`: when the free test opens again.
- `run it myself`: sax on their machine, with their own model keys (paid). After a fix, it can prove the change before it ships.
- `add my data`: the findings ranked again by what most people hit, from a source they connect or a number they give. It isn't one of the four: it's one line under them, when there were two or more findings to rank and you read no source of theirs (none was connected, or they left it out of the plan), and an offer they can ignore.

When they answer, print next.md whole, and do what it says for that word.

End of results.md
