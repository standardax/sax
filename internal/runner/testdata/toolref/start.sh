#!/bin/bash
# The Docker test's reference turn: the tool Prepare installed in ~/.local/bin is on the agent's
# PATH (World.Env's), and so is sax-ref.
set -eu
sax-ref reply "$(sax-tool-probe)"
