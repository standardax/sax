#!/bin/sh
# Waits for a part of the free test to finish. Safe to stop and to run again.
limit=${1:-540} all= gap=2 link= accept=@read.h
if [ "$limit" = link ]; then # a test picked up later, read at its report's address
  link=$(cat sax/report-link.txt 2>/dev/null)
  case $link in
    '') echo "no saved address: sax/report-link.txt isn't here"; exit 1 ;;
    *[!A-Za-z0-9._~:/?=%\&-]*) link= ;;
  esac
  case $link in https://?*|http://?*) ;; *) echo "sax/report-link.txt doesn't hold one address"; exit 1 ;; esac
  printf "The person's report is at this address. Give it to them, in full:\n%s\n" "$link"
  limit=${2:-1500} all=1 gap=60 accept='Accept: application/json'
fi
cd "$(dirname "$0")" || exit 1
umask 077
command -v jq >/dev/null 2>&1 || python3 -c 'import json' 2>/dev/null || { echo "can't wait: this needs jq or python3"; exit 1; }
next=next.$$.json # its own, so two waits at once don't mix their reads
parse() { # the version, state, key state and parts of a read, on one line
  if command -v jq >/dev/null 2>&1; then
    jq -r '.data | [.version, .state, (.key.state // "none"), (.status | tojson)] | map(tostring) | join(" ")' "$next"
  else python3 -c 'import json, sys
d = json.load(open(sys.argv[1]))["data"]
print(d["version"], d["state"], (d.get("key") or {}).get("state"), json.dumps(d["status"], separators=(",", ":")))' "$next"
  fi 2>/dev/null
}
cited() { # the files a read points at, one on a line
  if command -v jq >/dev/null 2>&1; then
    jq -r '.data.cases[]?.evidence[]? | .transcript // .file | strings | sub("#.*"; "")' "$next.read"
  else python3 -c 'import json, sys
for c in json.load(open(sys.argv[1]))["data"].get("cases") or []:
  for e in c.get("evidence") or []: print((e.get("transcript") or e.get("file") or "").split("#")[0])' "$next.read"
  fi 2>/dev/null
}
signed() { # the download link in an answer, as a line of curl's own config
  if command -v jq >/dev/null 2>&1; then jq -er '.url | strings | select(startswith("https://")) | "url = " + tojson' "$next"
  else python3 -c 'import json, sys
u = json.load(open(sys.argv[1]))["url"]
print("url = " + json.dumps(u) if u.startswith("https://") else sys.exit(1))' "$next"
  fi 2>/dev/null
}
fetch() { # saves each cited file once in cited/, while there's time (one can be 5 MB); the report's address gives none
  [ -z "$link" ] || return 0
  cited | while IFS= read -r name; do
    to=cited/$(printf %s "$name" | LC_ALL=C sed 's/[^A-Za-z0-9._-]/_/g')
    [ -n "$name" ] && [ ! -s "$to" ] || continue
    [ "$(left)" -gt 20 ] && mkdir -p cited || break
    curl -sS -m 9 -G -H @read.h --data-urlencode "name=$name" -o "$next" "$(cat url)/files" 2>/dev/null
    signed | curl -gfsS -m $(($(left) > 65 ? 60 : $(left) - 5)) -o "$next.file" -K - 2>/dev/null && mv "$next.file" "$to"
    rm "$next" "$next.file" 2>/dev/null
  done
}
saved() { n=$(cat "$1" 2>/dev/null); case $n in ''|*[!0-9]*) n=0 ;; esac; echo "$n"; }
left() { echo $((end - $(date +%s))); }
pause() { [ "$(left)" -gt $(($1 + 15)) ] && sleep "$1"; } # fails when no time is left for another read
[ -z "$link" ] || echo "Its newest results go in $PWD/report.json"
[ "$limit" = all ] && limit=1500 all=1 # goes on after each part
code=none parts= bad=0 end=$(($(date +%s) + limit))
while l=$(left); [ "$l" -gt 15 ]; do
  hold=$((l - 10)); [ "$hold" -gt 50 ] && hold=50
  at=${link:-$(cat url)?wait=$hold&since=$(saved since)}
  code=$(printf 'url = "%s"\n' "$at" | curl -sS -m $((hold + 9)) -H "$accept" -o "$next" -w '%{http_code}' -K - 2>/dev/null)
  set -- none
  [ "$code" = 200 ] && set -- $(parse)
  case $1 in ''|*[!0-9]*) set -- none ;; esac
  case "$1 $2 $4" in
    [0-9]*" running {"*|[0-9]*" done {"*|[0-9]*" failed {"*) bad=0 parts=$4 ;;
    *) # busy, refused, unreachable, cut short or another page
      bad=$((bad + 1))
      case $code in 401|403|404|410) bad=3 ;; esac
      [ "$bad" -ge 3 ] && { parts=; break; }
      pause 20 && continue
      break ;; # out of time: one bad read after a good one is still running
  esac
  mv "$next" "$next.read"; fetch; mv "$next.read" report.json; echo "$1" > since # never names a file still to come
  was=$(cat keystate 2>/dev/null); echo "$3" > keystate
  fin=$(($(printf '%s' "$parts" | grep -oE '"(done|failed)"' | wc -l)))
  ended=$(($(printf '%s' "$parts" | grep -oE '"(done|failed|not_run)"' | wc -l))) # a part can end without running
  case $2 in done|failed) echo 0 > since; echo "the test ended: $parts. Next, before you open report.json, print results.md down to its last line, End of results.md, with an output limit of at least 10,000 tokens: cat \"\$D/results.md\""; exit 0 ;; esac
  # Nothing more comes without the key when they said skip, or when this session didn't show them the page.
  [ "$3" = awaiting ] && [ "$ended" -ge 2 ] && { [ "$link" ] || [ -e skip ]; } && { echo "only the key is missing: $parts. Next: \"When only the key is missing\""; exit 0; }
  news=
  case $was,$3 in sealed,*|deleted,*) ;; *,sealed|*,deleted) news=1; echo "the key arrived: $parts" ;; esac
  [ "$fin" -gt "$(saved parts)" ] && { news=1; echo "$fin" > parts; echo "a part finished: $parts"; }
  [ -z "$news" ] || [ "$all" ] || exit 0
  pause $gap || break
done
[ -n "$parts" ] || { echo "can't read the test: HTTP $code"; exit 1; }
echo "still running: $parts"
