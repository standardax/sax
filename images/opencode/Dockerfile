# sax's OpenCode harness image: OpenCode (npm's opencode-ai) at a pinned version, run as the
# non-root user `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and runs
# every command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images opencode OPENCODE_VERSION=1.19.6   (tags sax/opencode:1.19.6-r7)
#
# The npm package `opencode-ai` is a small Node launcher plus the binary for the platform, pulled in
# as an optional dependency (opencode-linux-arm64 or -x64).
FROM node:22-bookworm-slim@sha256:be979e5523c76fa4d5ca4ebd3099078f220aa47ec39c48ad5b5df9314debd6eb

ARG OPENCODE_VERSION=1.19.6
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
 && mkdir -p /work /etc/opencode \
 && chown agent:agent /work

# ripgrep from Debian: OpenCode's grep and glob tools use the rg on PATH, where it would otherwise
# download one from GitHub at the first search (traffic the record would count as the agent's).
RUN apt-get update && apt-get install -y --no-install-recommends ripgrep && rm -rf /var/lib/apt/lists/*

# `opencode --version` run as root makes /tmp/opencode, OpenCode's scratch folder, which the agent
# then couldn't write to: it's removed. Installed as `npm install -g` would, from the lockfile
# beside this Dockerfile (make -C images lock-opencode): every dependency's version and integrity
# are fixed for the tag. Its install script links the platform's native binary.
COPY package.json /tmp/npm-lock/package.json
COPY package-lock.json /tmp/npm-lock/package-lock.json
COPY --from=common npm-install-locked.sh /tmp/npm-install-locked.sh
RUN sh /tmp/npm-install-locked.sh /tmp/npm-lock "opencode-ai" "${OPENCODE_VERSION}" \
 && rm -rf /tmp/npm-lock /tmp/npm-install-locked.sh \
 && npm cache clean --force \
 && opencode --version \
 && rm -rf /tmp/opencode

# OpenCode's system layer (OPENCODE_CONFIG names a config file merged under the user's
# ~/.config/opencode/opencode.json and a project's): no auto-update and no session sharing. The
# run's home is copied over /home/agent, so a config there would be replaced. Nothing else changes
# how OpenCode behaves for users. OPENCODE_DISABLE_AUTOUPDATE says the same for the launcher.
COPY opencode.json /etc/opencode/opencode.json
RUN chmod 0644 /etc/opencode/opencode.json

# Authentication is the provider's key variable in the environment (ANTHROPIC_API_KEY,
# OPENAI_API_KEY; the sandbox gives a placeholder, the proxy swaps the real key
# on the provider's API). TLS trust: OpenCode runs on Bun, which reads NODE_EXTRA_CA_CERTS and
# SSL_CERT_FILE, which the sandbox points at the system roots plus the proxy's CA.
ENV HOME=/home/agent \
    OPENCODE_CONFIG=/etc/opencode/opencode.json \
    OPENCODE_DISABLE_AUTOUPDATE=true

LABEL org.opencontainers.image.title="sax/opencode" \
      ai.standardax.sax.harness="opencode" \
      ai.standardax.sax.harness-version="${OPENCODE_VERSION}"

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
