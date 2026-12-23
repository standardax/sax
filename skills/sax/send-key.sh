#!/bin/bash
# Asks for a test key in a private box, or at a hidden prompt, and sends it straight to Standard AX.
# It never shows or saves the key.
set +axveu
unset K out answer link
here=$(CDPATH= cd "$(dirname "$0")" && pwd)
again="In your own terminal window, run: bash \"$here/send-key.sh\""
link=$(cat "$here/runs/key-link.txt" 2>/dev/null)
link=${link%$'\r'}
shape='^https://share(\.staging)?\.standardax\.com/keys/[0-9a-f-]{36}/[A-Za-z0-9_-]{16,128}$'
[[ $link =~ $shape ]] || { echo "Nothing sent: there's no upload link from Standard AX here. Ask your coding agent for a new one."; exit 1; }
out=$(osascript -e 'with timeout of 3600 seconds' -e 'try' \
  -e 'return "K:" & text returned of (display dialog "Paste a test or sandbox key for your product. Never a production key." & return & return & "It goes straight to Standard AX. Your coding agent never sees it." with title "Standard AX" default answer "" with hidden answer buttons {"Cancel", "Send"} default button "Send" cancel button "Cancel")' \
  -e 'on error number -128' -e 'return "closed"' -e 'end try' -e 'end timeout' 2>/dev/null)
case $out in
  K:*) K=${out#K:} ;;
  closed) echo "Nothing sent: you closed the box. Run this again when you have the key."; exit 1 ;;
  *) # No box here (not a Mac, or no screen): ask in the terminal.
    read -rsp "Paste your test key (it stays hidden), then press Enter: " K || { echo; echo "Nothing sent: this window can't hide what you type. $again"; exit 1; }
    echo ;;
esac
case $K in
  '') echo "Nothing sent: no key was entered. Run this again when you have it."; exit 1 ;;
  *[!A-Za-z0-9._:/+=~@%,-]*) echo "Nothing sent: the key has a space or symbol this can't send. Copy it again without spaces, or use sax key upload."; exit 1 ;;
esac
answer=$(printf '{"class":"test","value":"%s"}' "$K" |
  curl -q -sS --proto =https --tlsv1.2 --max-time 30 --noproxy '*' -X PUT -H 'Content-Type: application/json' --data-binary @- -w '\n%{http_code}' "$link" 2>/dev/null)
unset K out
nl=$'\n'
code=${answer##*"$nl"}
case $answer in
  *'"sealed":true'*200) echo "Your test key arrived. If your coding agent doesn't carry on by itself, reply: done" ;;
  *live_key_refused*) echo "Refused, and not kept: that looks like a production key. Run this again with a test key."; exit 1 ;;
  *not_found*) echo "Not sent: this link was already used, or its hour is over. Tell your coding agent."; exit 1 ;;
  *"$nl"000|'') echo "Couldn't reach Standard AX. $again"; exit 1 ;;
  *) echo "That didn't work (HTTP $code). Run this again."; exit 1 ;;
esac
