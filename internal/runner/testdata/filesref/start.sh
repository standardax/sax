#!/bin/bash
# The Docker test's reference turn: a candidate's CLI wrapper runs from the agent's PATH, in a
# plain and a login shell, root's and read-only; its other files are the agent's.
set -eu
a=$(vendor one)
b=$(bash -lc 'vendor two')
c=$(stat -c '%U:%a' /usr/local/overrides /usr/local/overrides/bin /usr/local/overrides/bin/vendor | tr '\n' ' ')
d=$(stat -c '%U' /work/AGENTS.md /home/agent/.config/vendor/config.toml | tr '\n' ' ')
if touch /usr/local/overrides/bin/x 2>/dev/null; then f=writable; else f=read-only; fi
sax-ref reply "$a|$b|$c|$d|$f"
