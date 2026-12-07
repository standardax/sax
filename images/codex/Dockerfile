# sax's Codex harness image: OpenAI's Codex CLI at a pinned version, run as the non-root user
# `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and runs every
# command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images codex CODEX_VERSION=0.173.0   (tags sax/codex:0.173.0-r7)
#
# The npm package `@openai/codex` is a small Node launcher (bin/codex.js) plus the Rust binary for
# the platform, pulled in as an optional dependency (@openai/codex@<version>-linux-arm64 or -x64).
FROM node:26-bookworm-slim@sha256:c54438ba7af5c051f986abcbd084d07111a0c442343f3c27941806a4dddcb57c

ARG CODEX_VERSION=0.173.0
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
 && mkdir -p /work /etc/codex \
 && chown agent:agent /work

# Installed as `npm install -g` would, from the lockfile beside this Dockerfile (make -C images
# lock-codex): every dependency's version and integrity are fixed for the tag.
# --ignore-scripts: the package has no install script; nothing it pulls in runs one at build time.
COPY package.json /tmp/npm-lock/package.json
COPY package-lock.json /tmp/npm-lock/package-lock.json
COPY --from=common npm-install-locked.sh /tmp/npm-install-locked.sh
RUN sh /tmp/npm-install-locked.sh /tmp/npm-lock "@openai/codex" "${CODEX_VERSION}" --ignore-scripts \
 && rm -rf /tmp/npm-lock /tmp/npm-install-locked.sh \
 && npm cache clean --force \
 && codex --version

# Update checks and telemetry off, in Codex's system config (/etc/codex/config.toml, the
# lowest-precedence layer: $CODEX_HOME/config.toml, a project's .codex/config.toml and -c flags
# override it): the run's home is copied over /home/agent, so a config there would be replaced.
# config.toml carries no comments (the agent can read it); what it sets, and why:
# - check_for_update_on_startup = false: the version is pinned per image (the TUI's check; exec
#   doesn't run it, but the setting costs nothing).
# - analytics.enabled = false: Codex's OpenAI analytics (chatgpt.com/backend-api/codex/analytics-events)
#   and the metrics they gate (exported to ab.chatgpt.com/otlp/v1/metrics).
# - otel exporters "none": no OpenTelemetry export of logs, traces or metrics (logs and traces are off
#   by default; metrics default to the Statsig exporter, which follows analytics.enabled).
# - feedback.enabled = false: no feedback uploads (only the TUI's /feedback sends them).
# Left on, as for users: at startup Codex syncs OpenAI's curated plugin marketplace (git
# https://github.com/openai/plugins.git, api.github.com/repos/openai/plugins, then
# chatgpt.com/backend-api/plugins/export/curated as a fallback), through the proxy as requests to
# github.com and api.github.com. To turn it off (and plugins with it): [features] plugins = false.
# Nothing else changes how Codex behaves for users.
COPY config.toml /etc/codex/config.toml

# CODEX_HOME stays at its default, $HOME/.codex, inside the run's copied-in home: sessions persist
# there across `codex exec` calls (resume needs them) and land in the run's home snapshot.
# Authentication is CODEX_API_KEY in the environment (the sandbox gives a placeholder; the proxy
# swaps the real key on api.openai.com). TLS trust: Codex reads CODEX_CA_CERTIFICATE, else
# SSL_CERT_FILE, which the sandbox points at the system roots plus the proxy's CA.
ENV HOME=/home/agent

LABEL org.opencontainers.image.title="sax/codex" \
      ai.standardax.sax.harness="codex" \
      ai.standardax.sax.harness-version="${CODEX_VERSION}"

RUN chmod 0644 /etc/codex/config.toml

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
