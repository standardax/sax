# sax's browser sidecar: Debian's Chromium behind a Playwright server (playwright-core), both at
# pinned versions, run as the non-root user `browser` on a run's private network
# (internal/runner/browser.go). Nothing is downloaded at runtime: playwright-core is installed
# here and drives the system Chromium. browser.js says how a run starts it. Nothing in the image
# names sax: the agent drives this browser (chrome://version would show its paths, were chrome://
# pages not blocked).
#
#   make -C images browser
#
# Microsoft's Playwright image would fit too, but it carries Firefox and WebKit as well (about
# 2.5 GB unpacked); this one carries Chromium alone.
FROM node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

# Debian's security archive keeps only the current Chromium, so the pin is installed from a
# snapshot of it (snapshot.debian.org, at CHROMIUM_SNAPSHOT), where it stays; apt checks the
# snapshot's signature as it does the live archive's (Valid-Until aside: a snapshot's has
# passed). `make -C images latest-browser` takes the current one, with a snapshot of now.
ARG CHROMIUM_VERSION=156.0.8078.114-1~deb12u1
ARG CHROMIUM_SNAPSHOT=20261129T000000Z
ARG PLAYWRIGHT_VERSION=1.65.2

ENV DEBIAN_FRONTEND=noninteractive
RUN echo "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/${CHROMIUM_SNAPSHOT} bookworm-security main" \
      > /etc/apt/sources.list.d/chromium-snapshot.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      "chromium=${CHROMIUM_VERSION}" "chromium-common=${CHROMIUM_VERSION}" \
      libnss3-tools fonts-liberation fonts-noto-color-emoji ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && chromium --version

RUN if getent passwd node >/dev/null; then userdel -r node; fi \
 && useradd -m -d /home/browser -s /usr/sbin/nologin -u 1000 browser \
 && mkdir -p /etc/browser-ca /opt/browser \
 && chown browser:browser /etc/browser-ca

WORKDIR /opt/browser
# From the lockfile beside this Dockerfile (make -C images lock-browser): playwright-core's version
# and integrity are fixed for the tag (it has no dependencies). The check refuses a PLAYWRIGHT_VERSION
# the lockfile isn't for.
COPY package.json package-lock.json /opt/browser/
RUN npm ci --omit=dev --no-audit --no-fund --ignore-scripts \
 && npm cache clean --force \
 && test "$(node -p 'require("playwright-core/package.json").version')" = "${PLAYWRIGHT_VERSION}"
COPY browser.js /opt/browser/browser.js
# The managed policy: Chromium refuses file:// pages (the agent drives this browser, and the
# container's files, its proxy user while it starts, aren't the agent's to read) and chrome://
# pages (chrome://version shows the command line and paths), and its own background traffic
# (updates, sign-in, safe browsing, metrics) is off.
COPY policy.json /etc/chromium/policies/managed/policy.json

# The binary itself, not Debian's wrapper script, which exports Debian's Google API keys (sign-in
# and sync traffic) and its own flags.
ENV CHROMIUM_PATH=/usr/lib/chromium/chromium PLAYWRIGHT_VERSION=${PLAYWRIGHT_VERSION}
USER browser
ENTRYPOINT ["node", "/opt/browser/browser.js"]
CMD ["serve"]
LABEL org.opencontainers.image.title="sax/browser" \
      ai.standardax.sax.playwright="${PLAYWRIGHT_VERSION}" \
      ai.standardax.sax.chromium="${CHROMIUM_VERSION}" \
      ai.standardax.sax.chromium-snapshot="${CHROMIUM_SNAPSHOT}"
