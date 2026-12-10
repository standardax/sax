#!/bin/bash
# The Docker test's reference turn: a scripted OAuth client against the world's fake OAuth server,
# in the mode the run's vars give (authcode or device). It replies with what it got.
set -eu
mode=$(sax-ref var mode)
out=$(python3 /reference/client.py "$mode" 2>/dev/null) || true
sax-ref reply "$out"
