#!/bin/sh
# What every harness image gives the agent besides its harness, installed as root at build time
# (make -C images passes this directory as the build context `common`).
#
# - Python as developers have it: `python` and `python3`, pip, venv and requests. Debian marks its
#   Python externally managed (PEP 668), so a plain `pip install` would refuse; without the marker
#   the agent's `pip install` falls back to a user install (~/.local).
# - procps: ps, pgrep, pkill (agents stop the servers they start).
# - file, pdftotext (poppler-utils) and strings (binutils): what agents reach for to look at a
#   document or a binary before sending it anywhere.
# - The shared libraries headless Chromium needs (Playwright's and Puppeteer's downloads) and its
#   fonts, and certutil (libnss3-tools), with which the sandbox adds the proxy's CA to the
#   agent's NSS database: Chromium on Linux trusts that database, not SSL_CERT_FILE.
set -eu
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends \
  git curl jq ca-certificates procps file poppler-utils binutils \
  python3 python-is-python3 python3-pip python3-venv python3-requests \
  libnss3-tools libnss3 libnspr4 libasound2 libatk-bridge2.0-0 libatk1.0-0 libatspi2.0-0 libcairo2 \
  libcups2 libdbus-1-3 libdrm2 libgbm1 libglib2.0-0 libpango-1.0-0 libx11-6 libxcb1 libxcomposite1 \
  libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 libxshmfence1 libfontconfig1 libfreetype6 \
  fonts-liberation
rm -rf /var/lib/apt/lists/*
rm -f /usr/lib/python3*/EXTERNALLY-MANAGED
# A `!` command never stops `set -e`: the check fails the build with an explicit exit.
if ls /usr/lib/python3*/EXTERNALLY-MANAGED /usr/local/lib/python3*/EXTERNALLY-MANAGED >/dev/null 2>&1; then
  echo "Python's EXTERNALLY-MANAGED marker is still there" >&2
  exit 1
fi
python -c 'import requests, venv, ensurepip'
