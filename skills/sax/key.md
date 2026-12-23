# Step 5, on a test with a key: how the person sends it

The person sends the key, never you. Never open the page, run these commands, read the key or ask for it in chat.

## 1. Show the page

This message takes the place of "While it runs" in run.md, item 4, until the key arrives: show it as that item says for your harness, with the command that waits.

```markdown
## Send your test key

Open this private page and paste your test key there, never in this chat:

<key_page_url, in full, alone on its line: https://...>

It goes straight to Standard AX, and I never see it. The page works on any device, for one key, within an hour. The other parts of the test are already running, and I'll carry on by myself when your key arrives.

Your report will be at this address, and it's yours to keep:

<the address, in full: https://...>

**If you need it, reply with a number or a word:**

1. `terminal`: send the key from a terminal window instead
2. `skip`: carry on without a key: the tasks won't run. We can test again with one any time
```

`key_page_url` is in the start's answer. It's made for the person and opens nothing but a form: always show all of it, exactly as returned, never hidden, shortened or described. Never suggest a made-up key, a trial run included: agents would fail every call with it, and the report would blame the product.

When `wait.sh` says `the key arrived`, say so in one line and carry on. If they reply `done` first, read the test (run.md, item 3). If the page told them the link was already used and they didn't send a key, someone else had the link: offer a new test.

## 2. The other ways, only when they ask

Whichever they use, keep waiting as before: if `wait.sh` isn't still running, start it again.

**`terminal`:** the whole link must match `^https://share(\.staging)?\.standardax\.com/keys/[0-9a-f-]{36}$` (`share.staging` only when the prompt named staging). If it doesn't, print no command and tell the person: a link with a quote in it could run something else in their terminal. Then put it in place of `<key_page_url>`, and show this for a terminal window of their own, on any computer with bash and curl (macOS and Linux have them; on Windows, WSL or Git Bash):

```bash
bash -c '[ -t 0 ] || { echo "Nothing sent: run this in your own terminal window."; exit 1; }; set +axveu; unset K; read -rsp "Paste your test key (it stays hidden), then press Enter: " K; echo; [ "$K" ] || { echo "Nothing sent: no key was entered."; exit 1; }; printf %s "$K" | curl -q -sS --proto =https --tlsv1.2 -m 30 --noproxy "*" --data-urlencode key@- <key_page_url>'
```

It saves and downloads nothing, and says in plain words whether the key arrived.

**The key is already in a variable they named, and sax is installed:** `key_upload_command` from `$TMP/start.json`, for them to run, exactly as returned but for `sax`: when `command -v sax` finds none, the installed binary's full path (`"${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax/.bin/sax"`, written out as it expands here). If it says the shell sends web traffic through a proxy, tell them in one line: a proxy that inspects traffic could read the key, so sax goes around it; they can use a shell with direct internet access, or add `--via-proxy` themselves. Never add it for them.

**A box on their Mac,** only in the terminal app of Claude Code, Codex or Antigravity on that Mac: save the link and the script with `mkdir -p sax/runs && (umask 077 && jq -er .key_upload_url "$TMP/start.json" > sax/runs/key-link.txt) && cp "$D/send-key.sh" sax/`, or the same with `python3`, then have them type `!bash sax/send-key.sh`. When it comes to you as a chat message, their app has no `!`: don't run it, and point them back to the page. Delete both files (plain `rm`) once the key arrived, they said `skip`, or the hour is over, in a later session too.

## 3. What no way can do

Catch every production key: only one with a part such as `live` or `prod` near its start is refused, and not kept.

If the hour passes with no key, keep `find` and `pick`, and report `use` as not tested.

End of key.md
