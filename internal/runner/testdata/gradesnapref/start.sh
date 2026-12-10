#!/bin/bash
# The Docker test's reference turn: the agent's answer, which grading must read as the agent left
# it whatever the grading commands do.
set -eu
printf "the agent's answer\n" > /work/answer.txt
sax-ref reply done
