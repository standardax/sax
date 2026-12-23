# Step 5: run the free test

You come here once the person said yes to the plan and to the ownership question. SKILL.md's hard rules hold here too.

1. **Start it** with the one command below, so the person approves the start once and sees what it sends. The request body is the plan they approved, word for word, as "The request" in plan.md lays it out: with `attestation`, the key's fields if they chose a test key, or else `key_prefix` when step 1.3 found one. Your temp folder is step 1's (a fresh one if step 6.4 removed it; never in the project).

```sh
(cd "<your temp folder>" && umask 077 || exit 1
cat > request.json <<'END_OF_REQUEST'
<the request body, as JSON>
END_OF_REQUEST
base="<base URL>"
if command -v jq >/dev/null 2>&1; then
  get() { jq -er ".$1 | strings | select(length > 0)" start.json; }
  show() { jq 'del(.token, .write_token, .key_upload_url, .key_upload_command, .report_url)' start.json; }
elif python3 -c 'import json' 2>/dev/null; then
  get() { python3 -c 'import json, sys; print(json.load(open("start.json")).get(sys.argv[1]) or sys.exit(1))' "$1"; }
  show() { python3 -c 'import json
d = json.load(open("start.json"))
for k in "token", "write_token", "key_upload_url", "key_upload_command", "report_url": d.pop(k, None)
print(json.dumps(d))'; }
else echo "not started: this needs jq or python3"; exit 1; fi
code=$(curl -sS -o start.json -D start.h -w '%{http_code}' -H 'Content-Type: application/json' --data-binary @request.json "$base/v1/tests") ||
  { echo "no whole answer: curl exit $?"; rm start.json 2>/dev/null; exit 1; }
echo "HTTP $code"
if [ "$code" = 201 ]; then
  r=$(get token) && w=$(get write_token) && id=$(get test_id) || { echo "incomplete answer"; rm start.json; exit 1; }
  printf 'Authorization: Bearer %s\n' "$r" > read.h
  printf 'Authorization: Bearer %s\n' "$w" > write.h
  echo "$base/v1/tests/$id" > url
fi
show)
```

   **Start and wait in one command** when your shell tool hands back a command that's still running and lets you read it later (Codex): the person then approves the whole run once. First `cp "$D/wait.sh" "$TMP/"` (item 4). Then add these lines to the end of the command above, without the `git` line when the plan doesn't have you read a copy of public code:

```sh
T="<your temp folder>"
if [ -s "$T/url" ]; then
  git clone -q --depth 1 "<repository>" "$T/src"
  sh "$T/wait.sh" all
fi
```

   Its reason names all of it: "Send this plan to Standard AX to start the free test, copy your public code to a temporary folder, wait for the results and download the files they cite, transcripts included" (without the copy when there's none). Leave it running. As soon as it prints `HTTP 201`, check `stored` as below (on a mismatch, stop the command first), do items 2 and 3, and show item 4's message; then go on with item 5.

   The start prints the answer without its tokens and the report's address (`key_page_url`, on a test with a key, is there for the person), and leaves each token in a header file only you can read: every later call passes `-H @"$TMP/read.h"` (`write.h` for `post-findings`). These are the test's own tokens, not the secrets the hard rules mean, but never show them either: never `-H "Authorization: Bearer $(…)"` (a token in a command's arguments is visible to other processes) and never shell tracing (`set -x`). The service offers the same calls as MCP tools (`start_free_test`): use this command instead, which keeps the tokens out of sight. On `no whole answer` or `incomplete answer` the test may have started: halt and tell the person, never silently retry (curl exit 5, 6 or 7 sent nothing: run it again once). Check `stored` echoes your `product_url` (normalizing scheme/host case and trailing slash), `task_count`, `pick_prompt_count`, `config_names`, `key_env_names`, and any `api_url`/`mcp_url` (different display name is fine); if not, stop, remove your temp folder (print files.md: it has the command), and show the mismatch rather than starting another test. **Never write `token` or `write_token` to `sax/AGENTS.md` or any project file, `report_url` to any but `sax/report-link.txt` (except `sax/runs/earlier-reports.txt` for an earlier test), or `key_upload_url` to any but `sax/runs/key-link.txt`, while the key is awaited.**
2. **Save what's shown once.** Print files.md whole, then at once, in this order: `sax/`'s ignore rules, an earlier test's link out of the way (it's shown once, so never write over it), `sax/report-link.txt` holding only the `report_url` (`(umask 077 && jq -er .report_url "$TMP/start.json" | tee sax/report-link.txt)`, or the same with `python3` under `umask 077`; it prints the address for items 3 and 4), `sax/AGENTS.md` from the template there, whole, with `test_id` and status `in progress`, and `sax/last-test.json`, what this test asked.
3. **The key, on a test with one** (the answer has `key_page_url`). Print key.md whole: the person sends the key on a private page, never through you, while you wait as item 4 says. `find` and `pick` are running, and `use` waits up to an hour for the key. Whatever they say and however late, read the test first and go by what it says, not by their word or the clock (`curl -sS -H @"$TMP/read.h" -o "$TMP/report.json" "$(cat "$TMP/url")"` answers at once, and `data.key.state` is the key's): a key `sealed` or already `deleted` arrived, so go on (straight to step 6 when the test is done); `awaiting` after `done` means it hasn't, so say so and show the page again; `expired` means `use` wasn't tested. **`skip`** means no key this time: `touch "$TMP/skip"`, so that `wait.sh` ends once find and pick have (let one that's running end first), then report `use` as not tested.
4. **Say it has started, then wait.** `cp "$D/wait.sh" "$TMP/"` first (you downloaded it at step 1, and needn't read it). Then show "While it runs" below (key.md's message while a key is awaited), with the report's address, right before the one command that waits, `wait.sh` (when that's the start itself, right after it prints `HTTP 201`).

   It ends when a part finishes, when the key arrives, when the test ends, or after 9 minutes (with `all`, only when the test ends or after 25), and leaves the newest results in `$TMP/report.json` and the files they cite, transcripts included, in `$TMP/cited/`. Stopping it loses nothing. Run the same command again until it says the test ended. When it says it can't read the test, wait a minute first, and after 3 times in a row print closed.md and go by it:

   - **Your harness starts a new turn by itself when a background command ends** (Claude Code and Antigravity do): do the work in item 5 first, then run `sh "$TMP/wait.sh"` in the background, with the longest time limit your tool takes, and end your turn on that message again: before a tool call it may have been hidden. The person gets their session back, and you're woken for each part. Never do this when you aren't sure you'll be woken: the test would finish with nobody told.
   - **Otherwise, when your shell tool hands back a command that's still running and lets you read it later** (Codex), stay in the turn: the wait is already part of the start (item 1); if it stopped, run `sh "$TMP/wait.sh" all` once more. Do item 5 while it runs, and read its output every 2 minutes or so (an empty `write_stdin` in Codex, which needs no approval; never a `sleep` between reads), so the person sees a line for each part.
   - **When your shell tool stops a command at a time limit,** run it in the foreground with that limit less a few seconds, at most 170, the same number every time (it always ends by then) (`sh "$TMP/wait.sh" 100`): a command that never changes is one the person can approve for good.

   Each time it ends or a part finishes, say so in one line. `still running` needs a line only in the foreground, naming what's still running. Show `not_run` once as `"not tested"`. If every case says a host didn't answer, allow hosts and re-read before showing. If a stage contradicts step 1, show it as-is and say step 6 checks it. On "stop", or after about 25 minutes (counted again from when a key arrives), go on with the stages that landed. But at that time limit, with a key still awaited and no `skip`, post nothing yet. When you're woken for each part, keep waiting, since the test ends by itself when the key's hour is over. Otherwise end your turn on key.md's message, with "reply `done` once you've sent it" in place of the promise to carry on by yourself, and go on when they reply.
5. **Meanwhile,** read what the plan said you'd read: the code, and the totals from each source it named. Hold their data in memory only: write none to files, print no raw records or personal data.
6. **When it ended,** go on to step 6: print results.md whole, before you open `report.json`.
7. **When only the key is missing** (or a stage hadn't finished at the time limit or on "stop"), write and post findings for the landed stages (`stages_covered` lists only landed stages; note `use: awaiting test key upload` or any missing/timed-out stage in `not_tested`). Unless they said `skip`, say in the closing message that the results aren't final yet, and leave the test `in progress` (step 6.4). If they come back after uploading, read the test again and update `sax/findings.json` and `sax/report.md` to match, and say that the findings on the report page are the earlier ones.

## While it runs

Once the test has started without a key (with one, key.md's message takes its place):

```markdown
**Your test has started.** It usually takes about 15 minutes. Your report will be at this address, and it's yours to keep:

<the address, in full: https://...>

I'll post each part here as it finishes, then the result. <when you can be woken: "You can keep working with me in the meantime, or leave."; otherwise: "You can leave this open and come back."> Say `stop` to end here.
```

Then one line as each part finishes, in plain words with its count, and what's still running: "**Find is done:** 7 of 9 checks on your public pages passed. Pick and use are still running." Say what the counts mean, never the service's own shorthand ("10 facts", "3 void"). Lines like these may be shortened or hidden, so never put anything there that the person must read or answer. If they ask for other work meanwhile, do it: the test runs without you.

## When the start is refused

- **`400`, `413` or `415`:** say in plain words what was refused, then fix that field and retry once, only when the fix leaves the approved test as it was (a format, a missing `[]`, a limit on a name). When it changes what is tested or sent (a target, a task, a prompt, a config value, a key's scope), show the plan again with what changed and wait for their yes. Their answer about owning the product still holds (step 4).
- **`429` or `503`:** nothing started. Print closed.md whole and go by it.

End of run.md
