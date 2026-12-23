# Step 5, on a test with a key: how the person sends it

The [sax skill](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/SKILL.md) sends you here from step 5.3, when `hosted-start` returned a `key_upload_url`. The person sends the key, never you: never run these commands yourself, never read the key, and never ask for it in chat.

## 1. Save the script

Save the link without printing it (`mkdir -p sax/runs && (umask 077 && jq -er .key_upload_url "$TMP/start.json" > sax/runs/key-link.txt)`, or the same with `python3`): `sax/runs/` is already kept out of git. Then write this to `sax/send-key.sh`, exactly. It holds no secret:

```bash
#!/bin/bash
# Asks for a test key in a private box, or at a hidden prompt, and sends it straight to Standard AX.
# It never shows or saves the key.
unset K
here=$(cd "$(dirname "$0")" && pwd)
again="In your own terminal window, run: bash \"$here/send-key.sh\""
link=$(cat "$here/runs/key-link.txt" 2>/dev/null)
shape='^https://share(\.staging)?\.standardax\.com/keys/[0-9a-f-]{36}/[A-Za-z0-9_-]{16,128}$'
[[ $link =~ $shape ]] || { echo "Nothing sent: there's no upload link from Standard AX here. Ask your coding agent for a new one."; exit 1; }
box() {
  osascript -e 'display dialog "Paste a test or sandbox key for your product. Never a production key." & return & return & "It goes straight to Standard AX. Your coding agent never sees it." with title "Standard AX" default answer "" with hidden answer buttons {"Cancel", "Send"} default button "Send" cancel button "Cancel"' -e 'text returned of result' 2>&1
}
if ! K=$(box); then
  case $K in *-128*) echo "Nothing sent: you closed the box. Run this again when you have the key."; exit 1 ;; esac
  # No box here (not a Mac, or no screen): ask in the terminal.
  read -rsp "Paste your test key (it stays hidden), then press Enter: " K || { echo; echo "Nothing sent: this window can't hide what you type. $again"; exit 1; }
  echo
fi
case $K in
  '') echo "Nothing sent: no key was entered. Run this again when you have it."; exit 1 ;;
  *[!A-Za-z0-9._:/+=~@%,-]*) echo "Nothing sent: the key has a space or symbol this can't send. Copy it again without spaces, or use sax key upload."; exit 1 ;;
esac
answer=$(printf '{"class":"test","value":"%s"}' "$K" |
  curl -q -sS --proto =https --tlsv1.2 --max-time 30 --noproxy '*' -X PUT -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}' "$link" 2>/dev/null)
unset K
case $answer in
  *'"sealed":true'*200) echo "Your test key arrived. Tell your coding agent: done" ;;
  *live_key_refused*) echo "Refused, and not kept: that looks like a production key. Run this again with a test key."; exit 1 ;;
  *not_found*) echo "Not sent: this link was already used, or its hour is over. Tell your coding agent."; exit 1 ;;
  *000|'') echo "Couldn't reach Standard AX. $again"; exit 1 ;;
  *) echo "That didn't work (HTTP ${answer##*$'\n'}). Run this again."; exit 1 ;;
esac
```

## 2. Show the key command

Show this as your final message and end your turn. Pick the first command that fits, and leave the others out:

- **On a Mac, in Claude Code, Codex or Antigravity's own terminal app:** `!bash sax/send-key.sh`. Their `!` runs a command as the person, and the script opens a private box. Say both lines of the layout, since the box needs the Mac's own screen.
- **Anywhere else on the person's own machine** (Linux, WSL or Git Bash, or an app or editor whose chat has no `!`): only the terminal line, `cd <the project's full path> && bash sax/send-key.sh`, quoting a path with a space. A `!` line there has no hidden prompt.
- **You run on another machine than theirs** (a remote or cloud session, a VM): the file isn't on their computer. Use the long command below.
- **They named a variable that already holds the key, and sax is installed:** the returned `key_upload_command`, with `sax` replaced by the installed binary's full path when `command -v sax` finds none (the default install's `"${XDG_DATA_HOME:-$HOME/.local/share}/standardax/sax/.bin/sax"`, written out as it expands on this machine). Its `--test`, `--env` and `--url` stay exactly as returned.

```markdown
## Send your test key

Type this here, with the `!`, and press Enter:

<in a code block, alone: !bash sax/send-key.sh>

A private box opens: paste your test key there, never in this chat. It goes straight to Standard AX, and I never see it.

No box? Run this in a terminal window instead:

<in a code block, alone: cd <the project's full path> && bash sax/send-key.sh>

You have an hour. The other parts of the test are already running, and I'll carry on when you reply.

**Reply with a number or a word:**

1. `done`: I'll check that the key arrived
2. `skip`: carry on without a key: the tasks won't run. We can test again with one any time
```

With only the terminal line, say "Run this in a terminal window:" and that it asks for the key without showing it. When the person sends you `!bash sax/send-key.sh` as a chat message, their app has no `!`: don't run it, show the terminal line. Never suggest a made-up key, a trial run included: agents would fail every call with it, and the report would blame the product.

Delete `sax/send-key.sh` and `sax/runs/key-link.txt` once the key arrived, they said `skip`, or the hour is over.

## The long command, when you run on another machine

`key-paste` needs only bash and curl on their computer (macOS and Linux have them; Windows needs WSL or Git Bash). It holds the link, so check `key_upload_url` first. The whole link must match
`^https://share(\.staging)?\.standardax\.com/keys/[0-9a-f-]{36}/[A-Za-z0-9_-]{16,128}$` (`share.staging` only when the prompt named staging). If it doesn't, print no command and tell the person: a link with a quote in it could run something else in their terminal. Then put it in place of `<key_upload_url>`, exactly as returned:

```bash
bash -c 'unset K; while [ -z "$K" ]; do read -rsp "Paste your test key (it stays hidden), then press Enter: " K ||
{ echo; echo "Nothing sent: run this in your own terminal window and paste the key there."; exit 1; }; echo; done
case "$K" in *[!A-Za-z0-9._:/+=~@%,-]*) echo "Nothing sent: the key has a space or symbol this command cannot send. Paste it again without spaces, or use sax key upload."; exit 1;; esac
printf "{\"class\":\"test\",\"value\":\"%s\"}" "$K" |
curl -q -sS --proto =https --tlsv1.2 --max-time 30 --noproxy "*" -X PUT -H "Content-Type: application/json" --data-binary @- -w "\nHTTP %{http_code}\n" "$1"' _ '<key_upload_url>'
```

For them to run in their own terminal window. It prints the service's answer: `"sealed":true` means it arrived, `live_key_refused` that it looks like a production key and wasn't kept, `not_found` that the link was used or has expired.

## What no command can do

- **Catch every production key.** Only a key with a part such as `live` or `prod` near its start is refused: by `sax key upload` before sending, and by the service on arrival, which doesn't keep it.
- **Send every key.** One with a space, a quote or another unusual symbol goes with `sax key upload`. So does one behind a proxy that is the only way out, with `--via-proxy` as `hosted-key` in [names.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/names.md) says.

The key is never in the chat, the shell's history or a command's arguments.

Then go back to step 5.3 in [run.md](https://raw.githubusercontent.com/standardax/sax/main/skills/sax/run.md).

End of key.md
