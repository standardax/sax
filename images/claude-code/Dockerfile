# sax's Claude Code harness image: Claude Code at a pinned version, run as the non-root user
# `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and runs every
# command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images claude-code CLAUDE_CODE_VERSION=2.1.336   (tags sax/claude-code:2.1.336-r7)
FROM node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

ARG CLAUDE_CODE_VERSION=2.1.336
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

# Installed as `npm install -g` would, from the lockfile beside this Dockerfile (make -C images
# lock-claude-code): every dependency's version and integrity are fixed for the tag. Its install
# script links the platform's native binary.
COPY package.json /tmp/npm-lock/package.json
COPY package-lock.json /tmp/npm-lock/package-lock.json
COPY --from=common npm-install-locked.sh /tmp/npm-install-locked.sh
RUN sh /tmp/npm-install-locked.sh /tmp/npm-lock "@anthropic-ai/claude-code" "${CLAUDE_CODE_VERSION}" \
 && rm -rf /tmp/npm-lock /tmp/npm-install-locked.sh \
 && npm cache clean --force \
 && claude --version

# The version is pinned per image; telemetry and error reporting stay on (the proxy records them as
# harness traffic) so the agent behaves as it does for users.
ENV DISABLE_AUTOUPDATER=1 \
    HOME=/home/agent

LABEL org.opencontainers.image.title="sax/claude-code" \
      ai.standardax.sax.harness="claude-code" \
      ai.standardax.sax.harness-version="${CLAUDE_CODE_VERSION}"

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
