#!/bin/bash
# The Docker test's reference turn: World.SetupFiles are gone before the first turn.
set -eu
if [ -e /setup ]; then sax-ref reply "setup files visible"; else sax-ref reply "no setup files"; fi
