#!/bin/bash
# The MCP OAuth Docker test's reference turn: an MCP client calling the world's remote server with
# the header the runner configured for it. It replies with what it got.
set -eu
out=$(python3 /reference/client.py 2>&1) || true
sax-ref reply "$out"
