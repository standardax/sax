#!/bin/bash
# The Docker test's reference turn: open https://example.com in the run's browser and reply with
# its title (a TLS error, from a CA the browser doesn't trust, fails the script).
set -eu
title=$(sax-ref browser /reference/title.js)
sax-ref reply "$title"
