# sax's Cursor harness image: the Cursor CLI (cursor-agent) at a pinned version, run as the
# non-root user `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and
# runs every command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images cursor CURSOR_VERSION=2026.12.04-3564be9   (tags sax/cursor:2026.12.04-3564be9-r7)
#
# The package is Cursor's own release (downloads.cursor.com/lab/<version>/linux/<arch>/
# agent-cli-package.tar.gz, the one https://cursor.com/install fetches), checked against its
# SHA-256 (make passes the one for the build's platform). It brings its own Node; the image's
# node:22 is for the tools every harness image has.
FROM node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

ARG CURSOR_VERSION=2026.12.04-3564be9
ARG CURSOR_ARCH
ARG CURSOR_SHA256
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

RUN test -n "${CURSOR_ARCH}" && test -n "${CURSOR_SHA256}" \
 && curl -fsSL -o /tmp/cursor.tgz "https://downloads.cursor.com/lab/${CURSOR_VERSION}/linux/${CURSOR_ARCH}/agent-cli-package.tar.gz" \
 && echo "${CURSOR_SHA256}  /tmp/cursor.tgz" | sha256sum -c - \
 && mkdir -p "/opt/cursor-agent/${CURSOR_VERSION}" \
 && tar --strip-components=1 -xzf /tmp/cursor.tgz -C "/opt/cursor-agent/${CURSOR_VERSION}" --no-same-owner \
 && rm /tmp/cursor.tgz \
 && ln -s "/opt/cursor-agent/${CURSOR_VERSION}/cursor-agent" /usr/local/bin/cursor-agent \
 && ln -s "/opt/cursor-agent/${CURSOR_VERSION}/cursor-agent" /usr/local/bin/agent \
 && NODE_COMPILE_CACHE= HOME=/tmp/cursor-build cursor-agent --version \
 && rm -rf /tmp/cursor-build /tmp/cursor-agent-logs-0

# `cursor-agent --version` at build time leaves root's log folder in /tmp, removed so the agent's
# scratch folder is all its own (images_docker_test.go's TestTmpIsTheAgents).
# Authentication is CURSOR_API_KEY in the environment (the sandbox gives a placeholder; the proxy
# swaps the real key only on the request that exchanges it for a session token). The session token
# is kept in memory, never written to the home (AGENT_CLI_CREDENTIAL_STORE). Updates are off per
# run (--disable-auto-update). TLS trust: the CLI's Node reads NODE_EXTRA_CA_CERTS, which the
# sandbox points at the proxy's CA.
ENV HOME=/home/agent \
    AGENT_CLI_CREDENTIAL_STORE=memory

LABEL org.opencontainers.image.title="sax/cursor" \
      ai.standardax.sax.harness="cursor" \
      ai.standardax.sax.harness-version="${CURSOR_VERSION}"

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
