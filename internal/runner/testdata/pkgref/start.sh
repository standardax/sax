#!/bin/bash
# The Docker test's reference turn: the candidate's package is installed in the working folder,
# and its skill is in the agent's skills.
set -eu
sax-ref reply "$(node -p "require('probe-pkg/package.json').version") $(ls "$HOME/.claude/skills")"
