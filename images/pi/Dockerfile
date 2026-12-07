# sax's Pi harness image: Pi (npm's @earendil-works/pi-coding-agent) at a pinned version, run as
# the non-root user `agent` inside sax's sandbox (internal/sandbox). The sandbox starts it idle and
# runs every command with `docker exec`; all of its network traffic goes through the run's proxy.
#
#   make -C images pi PI_VERSION=1.8.0   (tags sax/pi:1.8.0-r7)
FROM node:26-bookworm-slim@sha256:c54438ba7af5c051f986abcbd084d07111a0c442343f3c27941806a4dddcb57c

ARG PI_VERSION=1.8.0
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
# lock-pi): every dependency's version and integrity are fixed for the tag.
# --ignore-scripts: the package has no install script; nothing it pulls in runs one at build time.
COPY package.json /tmp/npm-lock/package.json
COPY package-lock.json /tmp/npm-lock/package-lock.json
COPY --from=common npm-install-locked.sh /tmp/npm-install-locked.sh
RUN sh /tmp/npm-install-locked.sh /tmp/npm-lock "@earendil-works/pi-coding-agent" "${PI_VERSION}" --ignore-scripts \
 && rm -rf /tmp/npm-lock /tmp/npm-install-locked.sh \
 && npm cache clean --force \
 && PI_OFFLINE=1 pi --version

# The version is pinned per image: no latest-version check, and no install telemetry. Pi's model
# catalog refresh (pi.dev) stays on, as for users; the proxy records it as harness traffic.
# Authentication is the provider's key variable in the environment (ANTHROPIC_API_KEY,
# OPENAI_API_KEY; the sandbox gives a placeholder, the proxy swaps the real key
# on the provider's API). TLS trust: Pi is a Node program and reads NODE_EXTRA_CA_CERTS, which the
# sandbox points at the proxy's CA.
ENV HOME=/home/agent \
    PI_SKIP_VERSION_CHECK=1 \
    PI_TELEMETRY=0

LABEL org.opencontainers.image.title="sax/pi" \
      ai.standardax.sax.harness="pi" \
      ai.standardax.sax.harness-version="${PI_VERSION}"

# Node warns that its proxy support (NODE_USE_ENV_PROXY) is experimental on every fetch; that
# warning alone is turned off (others still show). node-env-proxy.cjs gives the proxy settings to
# every http/https agent a program makes, not only Node's global ones (stripe-node, agentkeepalive).
ENV NODE_OPTIONS="--disable-warning=UNDICI-EHPA --require=/usr/local/lib/node-env-proxy.cjs"

USER agent
WORKDIR /work
CMD ["sleep", "infinity"]
