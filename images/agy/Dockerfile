# sax's agy harness image: Google's Antigravity CLI (agy) at a pinned version, run as the non-root
# user `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and runs every
# command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images agy AGY_VERSION=1.5.24   (tags sax/agy:1.5.24-r7)
#
# agy is one static binary per platform, published as a tarball whose URL and SHA-512 the
# auto-updater's manifest lists (linux_<amd64|arm64>.json, the latest version only). The Makefile
# reads the manifest for the build platform and passes both here; the build fails unless the
# download matches the SHA-512. No install script and no updater run.
FROM node:26-bookworm-slim@sha256:c54438ba7af5c051f986abcbd084d07111a0c442343f3c27941806a4dddcb57c

ARG AGY_VERSION=1.5.24
ARG AGY_URL
ARG AGY_SHA512
# The agent's uid and gid. The sandbox copies the run's workspace and home into the container
# (nothing is bind-mounted), owned by this user, so any ids work on any host.
ARG AGENT_UID=1000
ARG AGENT_GID=1000

# Python (python, pip, venv, requests), procps, Chromium's libraries and certutil (with which the
# sandbox adds the proxy's CA to the agent's NSS database), and node's entrypoint: images/common, shared by every
# harness image (make passes it as the build context `common`).
COPY --from=common install-tools.sh /tmp/install-tools.sh
RUN sh /tmp/install-tools.sh && rm /tmp/install-tools.sh
COPY --from=common docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
COPY --from=common node-env-proxy.cjs /usr/local/lib/node-env-proxy.cjs

# node:22 ships a `node` user at 1000:1000; move it out of the way so `agent` can take the ids.
RUN if getent passwd node >/dev/null; then userdel -r node; fi \
 && if getent group node >/dev/null; then groupdel node; fi \
 && groupadd -g "${AGENT_GID}" agent \
 && useradd -m -d /home/agent -s /bin/bash -u "${AGENT_UID}" -g agent agent \
 && mkdir -p /work \
 && chown agent:agent /work

# The tarball holds one file, `antigravity`, installed as agy.
RUN test -n "${AGY_URL}" && test -n "${AGY_SHA512}" \
 || { echo "AGY_URL and AGY_SHA512 are required (make -C images agy gives the pinned ones)" >&2; exit 1; } \
 && curl -fsSL -o /tmp/agy.tar.gz "${AGY_URL}" \
 && echo "${AGY_SHA512}  /tmp/agy.tar.gz" | sha512sum -c - \
 && mkdir /tmp/agy \
 && tar -xzf /tmp/agy.tar.gz -C /tmp/agy \
 && install -m 0755 /tmp/agy/antigravity /usr/local/bin/agy \
 && rm -rf /tmp/agy /tmp/agy.tar.gz \
 && test "$(agy --version)" = "${AGY_VERSION}"

# No background updates (agy checks its Cloud Run updater at every start and replaces itself).
# The harness passes the rest of agy's settings on its command line (--settings), so nothing is
# written to the run's home, which is copied over /home/agent. Authentication is GEMINI_API_KEY
# in the environment (the sandbox gives a placeholder; the proxy swaps the real key on
# generativelanguage.googleapis.com). TLS trust: agy is a Go binary and reads SSL_CERT_FILE,
# which the sandbox points at the system roots plus the proxy's CA.
ENV HOME=/home/agent \
    AGY_CLI_DISABLE_AUTO_UPDATE=true

LABEL org.opencontainers.image.title="sax/agy" \
      ai.standardax.sax.harness="agy" \
      ai.standardax.sax.harness-version="${AGY_VERSION}"

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
