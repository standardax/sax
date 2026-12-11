# Builds sax's images: `make -C images` builds them all. Override a harness's version with
# `make -C images claude-code CLAUDE_CODE_VERSION=2.1.336`, `make -C images codex CODEX_VERSION=0.173.0`
# `make -C images agy AGY_VERSION=1.5.24`, `make -C images opencode OPENCODE_VERSION=1.19.6`,
# `make -C images pi PI_VERSION=1.8.0` or `make -C images cursor CURSOR_VERSION=2026.12.04-3564be9`.
CLAUDE_CODE_VERSION ?= 2.1.336
CODEX_VERSION ?= 0.173.0
AGY_VERSION ?= 1.5.24
# OpenCode is npm's opencode-ai (the 1.x line its default install gives); Pi is npm's
# @earendil-works/pi-coding-agent.
OPENCODE_VERSION ?= 1.19.6
PI_VERSION ?= 1.8.0
# The Cursor CLI is Cursor's own release tarball, per platform, checked against its SHA-256: the
# sums below are for CURSOR_VERSION's default. For another version, give CURSOR_SHA256 (the
# build's platform's) yourself.
CURSOR_VERSION ?= 2026.12.04-3564be9
CURSOR_SHA256_x64 = 49a6a2d2c1aa87ad1156d1e639bdefc679c698e90191f7ef591803824063bc68
CURSOR_SHA256_arm64 = 53792978c23e6fdd50f7153908a3e0a4afa41d861026c16fd745959eaaf5ee44
CURSOR_ARCH ?= $(subst amd64,x64,$(AGY_ARCH))
CURSOR_SHA256 ?= $(CURSOR_SHA256_$(CURSOR_ARCH))
# agy's tarball for AGY_PINNED_VERSION, per platform: its URL and SHA-512, committed here (from the
# auto-updater's manifest when the version was pinned), so a build never takes the checksum from
# where it takes the file, and the pinned version still builds once the manifest moves on.
# `make -C images latest-agy` prints the manifest's current values to pin. For another version,
# give AGY_URL and AGY_SHA512 yourself.
AGY_PINNED_VERSION = 1.5.24
AGY_URL_amd64 = https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.24-5270640559783936/linux-x64/cli_linux_x64.tar.gz
AGY_SHA512_amd64 = 00366289579d1e30e65a8b98ffff59ede938f3c2faf0b216701e2c78f0e9b71406026a93fced86aec98746e52f4c509cf7f5a2a96831d0441de1f34da1e20fe4
AGY_URL_arm64 = https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.24-5270640559783936/linux-arm/cli_linux_arm64.tar.gz
AGY_SHA512_arm64 = 5349ccec3d7bafc36cbdd06237a190717c24df57288cbcc26636fec4b9d2f366ff7337cc1c64c50e028ad251de2a48e1b83baaa0682fba7921e5e3149936186c
AGY_MANIFESTS ?= https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests
AGY_ARCH ?= $(shell case "$$(docker info --format '{{.Architecture}}' 2>/dev/null)" in \
	(x86_64|amd64) echo amd64 ;; (aarch64|arm64) echo arm64 ;; esac)
PROXY_BASE_TAG ?= 3
# The browser sidecar (World.Browser): its tag is internal/runner's BrowserImage; bump both when
# Chromium or Playwright moves.
BROWSER_TAG ?= 6
CHROMIUM_VERSION ?= 156.0.8078.114-1~deb12u1
# The snapshot of Debian's security archive (snapshot.debian.org) that holds CHROMIUM_VERSION: the
# live archive drops a version once the next one is out.
CHROMIUM_SNAPSHOT ?= 20261129T000000Z
PLAYWRIGHT_VERSION ?= 1.65.2
# The chat harness's image has no harness CLI to version; its tag moves when its Dockerfile or common/ does.
CHAT_TAG ?= 7
# The fake OAuth server (cmd/fake-oauth): its tag is internal/runner's FakeOAuthImage.
FAKE_OAUTH_TAG ?= 7
# The agent's ids in the harness images. The sandbox copies the workspace and home in (nothing is
# bind-mounted), so the defaults work on any host.
AGENT_UID ?= 1000
AGENT_GID ?= 1000
# The harness images' revision, after the harness's version in their tags
# (sax/claude-code:2.1.336-r7): bump it when the harness images change (common/ or a Dockerfile),
# with the defaults in internal/harness/<name>/register.go (Defaults.Image; CHAT_TAG with
# internal/harness/chat's Image), so a new build never takes a tag an older one has. images/inputs.sum records each
# image's tag with a hash of what it's built from, and TestImageInputsMoveTheTag fails when one
# changes without the other.
IMAGE_REV ?= r7
# Every harness image takes common/ (the shared tools and entrypoint) as the build context `common`.
COMMON = --build-context common=common
# How images are built and named: `docker build` and sax/<name>:<tag> for the Docker backend. `push`
# builds them for a cloud backend (Modal) instead.
BUILD ?= docker build
PREFIX ?= sax/
# push: linux/amd64 builds named $(REGISTRY)/sax-<name>:<tag>, each scanned for credentials
# (secretscan) before it's pushed. `make -C images push` pushes every image a cloud backend runs;
# `make -C images push-claude-code` one. SCAN_VALUES names variables whose values must appear in no
# image (a vault's keys), read from the environment.
REGISTRY ?= ghcr.io/standardax
PLATFORM ?= linux/amd64
SCAN_VALUES ?=
# Files packages ship with key-shaped test data, not ours: test fixtures, and GnuTLS's FIPS
# self-test keys, built into the library (the exact values are searched for everywhere all the same).
# The harnesses' own published binaries (OpenAI's codex, Google's agy) hold strings shaped like an OpenAI key and
# a private key (embedded examples); they skip the shape check only. The exact-value check (SCAN_VALUES) still
# covers them, and anything else in those images. The AWS SDK's type declarations (in Pi's image) quote AWS's documented
# example key ID, AKIAIOSFODNN7EXAMPLE.
SCAN_ALLOW ?= (/node_modules/@aws-sdk/.*\.d\.ts$$|/test/|/tests/|/testdata/|/fixtures/|/__tests__/|/spec/|\.test\.|_test\.|/libgnutls\.so\.|^usr/local/lib/node_modules/@openai/codex/node_modules/@openai/codex-linux-(x64|arm64)/vendor/(x86_64|aarch64)-unknown-linux-musl/bin/codex$$|^usr/local/bin/agy$$)
PUSH_IMAGES = claude-code codex agy opencode pi cursor chat proxy-base fake-oauth
# What sax's releases publish to ghcr.io/standardax (.github/workflows/release-images.yml): PUSH_IMAGES but
# claude-code, agy and cursor, whose agent CLIs are proprietary. They aren't published until a license review
# allows redistributing them (docs/guarantees.md, "Release bar"): users build them, `make -C images claude-code`
# for local Docker or `make -C images push REGISTRY=…` for their own registry.
PUBLISH_IMAGES = codex opencode pi chat proxy-base fake-oauth

.PHONY: all claude-code codex agy opencode pi cursor chat proxy-base browser fake-oauth latest-claude-code latest-codex latest-agy latest-opencode latest-pi latest-cursor latest-browser push

all: claude-code codex agy opencode pi cursor chat proxy-base browser fake-oauth

claude-code:
	$(BUILD) \
		--build-arg CLAUDE_CODE_VERSION=$(CLAUDE_CODE_VERSION) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)claude-code:$(CLAUDE_CODE_VERSION)-$(IMAGE_REV) claude-code

codex:
	$(BUILD) \
		--build-arg CODEX_VERSION=$(CODEX_VERSION) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)codex:$(CODEX_VERSION)-$(IMAGE_REV) codex

# agy: the committed URL and SHA-512 for the build platform (AGY_PINNED_VERSION's), unless AGY_URL
# and AGY_SHA512 are given; another AGY_VERSION needs them. The Dockerfile checks the SHA-512.
agy:
	@test -n "$(AGY_ARCH)" || { echo "can't tell the Docker host's platform: give AGY_ARCH=amd64 or arm64" >&2; exit 1; }
	@set -e; url="$(AGY_URL)"; sum="$(AGY_SHA512)"; \
	if [ -z "$$url" ] || [ -z "$$sum" ]; then \
		if [ "$(AGY_VERSION)" != "$(AGY_PINNED_VERSION)" ]; then \
			echo "agy $(AGY_VERSION) isn't pinned (the Makefile pins $(AGY_PINNED_VERSION)): give AGY_URL and AGY_SHA512 for it (make latest-agy prints the manifest's)" >&2; exit 1; \
		fi; \
		url="$(AGY_URL_$(AGY_ARCH))"; sum="$(AGY_SHA512_$(AGY_ARCH))"; \
	fi; \
	$(BUILD) \
		--build-arg AGY_VERSION=$(AGY_VERSION) --build-arg AGY_URL="$$url" --build-arg AGY_SHA512="$$sum" \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)agy:$(AGY_VERSION)-$(IMAGE_REV) agy

opencode:
	$(BUILD) \
		--build-arg OPENCODE_VERSION=$(OPENCODE_VERSION) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)opencode:$(OPENCODE_VERSION)-$(IMAGE_REV) opencode

pi:
	$(BUILD) \
		--build-arg PI_VERSION=$(PI_VERSION) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)pi:$(PI_VERSION)-$(IMAGE_REV) pi

# cursor: the build fails unless the tarball matches CURSOR_SHA256 (the Dockerfile checks it).
cursor:
	@test -n "$(CURSOR_ARCH)" || { echo "can't tell the Docker host's platform: give CURSOR_ARCH=x64 or arm64" >&2; exit 1; }
	@test -n "$(CURSOR_SHA256)" || { echo "no SHA-256 for Cursor $(CURSOR_VERSION) on $(CURSOR_ARCH): give CURSOR_SHA256" >&2; exit 1; }
	$(BUILD) \
		--build-arg CURSOR_VERSION=$(CURSOR_VERSION) --build-arg CURSOR_ARCH=$(CURSOR_ARCH) --build-arg CURSOR_SHA256=$(CURSOR_SHA256) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)cursor:$(CURSOR_VERSION)-$(IMAGE_REV) cursor

chat:
	$(BUILD) \
		--build-arg AGENT_UID=$(AGENT_UID) --build-arg AGENT_GID=$(AGENT_GID) $(COMMON) \
		-t $(PREFIX)chat:$(CHAT_TAG) chat

proxy-base:
	$(BUILD) -t $(PREFIX)proxy-base:$(PROXY_BASE_TAG) proxy

browser:
	$(BUILD) \
		--build-arg CHROMIUM_VERSION=$(CHROMIUM_VERSION) --build-arg CHROMIUM_SNAPSHOT=$(CHROMIUM_SNAPSHOT) \
		--build-arg PLAYWRIGHT_VERSION=$(PLAYWRIGHT_VERSION) \
		-t $(PREFIX)browser:$(BROWSER_TAG) browser

# Built from the module's source (the build context is the module root).
fake-oauth:
	$(BUILD) -f fake-oauth/Dockerfile -t $(PREFIX)fake-oauth:$(FAKE_OAUTH_TAG) ..

# The npm harnesses install from a lockfile committed beside their Dockerfile (<image>/package.json
# and package-lock.json), so a rebuild of a tag installs the same dependencies.
# `make -C images lock-codex CODEX_VERSION=0.174.0` writes both for a version, resolved in the
# images' node base image; commit them with the version (and IMAGE_REV) they're for.
NPM_claude-code = @anthropic-ai/claude-code
NPM_codex = @openai/codex
NPM_opencode = opencode-ai
NPM_pi = @earendil-works/pi-coding-agent
NPM_browser = playwright-core
NPM_VERSION_claude-code = $(CLAUDE_CODE_VERSION)
NPM_VERSION_codex = $(CODEX_VERSION)
NPM_VERSION_opencode = $(OPENCODE_VERSION)
NPM_VERSION_pi = $(PI_VERSION)
NPM_VERSION_browser = $(PLAYWRIGHT_VERSION)
NODE_IMAGE = $(shell sed -n 's/^FROM //p' claude-code/Dockerfile)

lock-%:
	@test -n "$(NPM_$*)" || { echo "no npm harness image $*" >&2; exit 1; }
	printf '{\n  "name": "harness",\n  "private": true,\n  "dependencies": {\n    "%s": "%s"\n  }\n}\n' '$(NPM_$*)' '$(NPM_VERSION_$*)' > $*/package.json
	docker run --rm -i --entrypoint sh $(NODE_IMAGE) -c 'mkdir /w && cd /w && cat > package.json && \
		npm install --package-lock-only --install-strategy=shallow --ignore-scripts --no-audit --no-fund >&2 && \
		cat package-lock.json' < $*/package.json > $*/package-lock.json.new
	mv $*/package-lock.json.new $*/package-lock.json

# Builds the image for the release npm currently tags latest (its lockfile made first).
latest-claude-code:
	v=$$(npm view @anthropic-ai/claude-code version) && $(MAKE) lock-claude-code claude-code CLAUDE_CODE_VERSION=$$v

latest-codex:
	v=$$(npm view @openai/codex version) && $(MAKE) lock-codex codex CODEX_VERSION=$$v

# OpenCode's 1.x line (npm's latest for opencode-ai), and Pi's latest.
latest-opencode:
	v=$$(npm view opencode-ai version) && $(MAKE) lock-opencode opencode OPENCODE_VERSION=$$v

latest-pi:
	v=$$(npm view @earendil-works/pi-coding-agent version) && $(MAKE) lock-pi pi PI_VERSION=$$v

# Prints the version Cursor's installer fetches now, and each platform's tarball SHA-256 (computed
# from the download: Cursor publishes no checksums), to pin in CURSOR_VERSION and
# CURSOR_SHA256_<arch> above. Builds nothing.
latest-cursor:
	@set -e; v=$$(curl -fsSL https://cursor.com/install | sed -n 's|.*downloads.cursor.com/lab/\([^/]*\)/.*|\1|p' | head -n 1); \
	test -n "$$v" || { echo "can't read the version from Cursor's installer" >&2; exit 1; }; \
	echo "CURSOR_VERSION ?= $$v"; \
	for a in x64 arm64; do \
		echo "CURSOR_SHA256_$$a = $$(curl -fsSL "https://downloads.cursor.com/lab/$$v/linux/$$a/agent-cli-package.tar.gz" | sha256sum | cut -d' ' -f1)"; \
	done

# Builds the image for the version agy's manifest lists now.
# Prints the auto-updater's current agy version, and each platform's URL and SHA-512, to pin in
# AGY_PINNED_VERSION, AGY_URL_<arch> and AGY_SHA512_<arch> above (with AGY_VERSION). Builds nothing.
latest-agy:
	@set -e; for a in amd64 arm64; do \
		curl -fsSL "$(AGY_MANIFESTS)/linux_$$a.json" | jq -r --arg a "$$a" \
			'"version \(.version)\nAGY_URL_\($$a) = \(.url)\nAGY_SHA512_\($$a) = \(.sha512)"'; \
	done

# Builds the browser with the Chromium Debian's security archive has now, from a snapshot of the
# archive taken now (pin both in the defaults above to keep it), asked in the browser's own base
# image, by digest.
latest-browser:
	@set -e; snap=$$(date -u +%Y%m%dT%H%M%SZ); \
	ver=$$(docker run --rm $(shell sed -n 's/^FROM //p' browser/Dockerfile) sh -c \
		"echo 'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/$$snap bookworm-security main' \
		> /etc/apt/sources.list.d/s.list && apt-get update -qq >/dev/null && apt-cache policy chromium" | awk '/Candidate:/ {print $$2}'); \
	echo "Chromium $$ver from the snapshot $$snap"; \
	$(MAKE) browser CHROMIUM_VERSION=$$ver CHROMIUM_SNAPSHOT=$$snap

# Each image's name and tag after its prefix, as its target makes it.
TAG_claude-code = claude-code:$(CLAUDE_CODE_VERSION)-$(IMAGE_REV)
TAG_codex = codex:$(CODEX_VERSION)-$(IMAGE_REV)
TAG_agy = agy:$(AGY_VERSION)-$(IMAGE_REV)
TAG_opencode = opencode:$(OPENCODE_VERSION)-$(IMAGE_REV)
TAG_pi = pi:$(PI_VERSION)-$(IMAGE_REV)
TAG_cursor = cursor:$(CURSOR_VERSION)-$(IMAGE_REV)
TAG_chat = chat:$(CHAT_TAG)
TAG_proxy-base = proxy-base:$(PROXY_BASE_TAG)
TAG_browser = browser:$(BROWSER_TAG)
TAG_fake-oauth = fake-oauth:$(FAKE_OAUTH_TAG)

# Each image for $(PLATFORM), loaded and scanned (scan-<image>: secretscan reads `docker save`'s
# tar, every layer and the image's config, so a file a later layer deletes and an ENV or LABEL are
# searched too), then pushed: what's pushed is what was scanned.
push: $(addprefix push-,$(PUSH_IMAGES))

# scan-<image> makes no file: make mustn't treat it as an intermediate one to remove.
.PRECIOUS: scan-% push-allowed-%

# tag-<image> prints the image's name and tag after its prefix (the release workflow reads it).
tag-%:
	@test -n "$(TAG_$*)" || { echo "no image $*" >&2; exit 1; }
	@echo $(TAG_$*)

# An image outside PUBLISH_IMAGES is never pushed to sax's own registry, by hand or otherwise: push it to yours
# (REGISTRY=…). Checked first, so a serial make builds nothing; under -j the build may run, but the push never does.
push-%: push-allowed-% scan-%
	docker push $(REGISTRY)/sax-$(TAG_$*)

push-allowed-%:
	$(if $(and $(filter ghcr.io/standardax,$(patsubst %/,%,$(REGISTRY))),$(filter-out $(PUBLISH_IMAGES),$*)),$(error $* isn't published to ghcr.io/standardax (its agent CLI is proprietary): push it to your own registry with REGISTRY=…))
	@:

scan-%:
	@test -n "$(TAG_$*)" || { echo "no image $*" >&2; exit 1; }
	$(MAKE) $* BUILD="docker buildx build --platform $(PLATFORM) --load" PREFIX=$(REGISTRY)/sax- \
		AGY_ARCH=$(lastword $(subst /, ,$(PLATFORM)))
	bash -o pipefail -c 'docker save $(REGISTRY)/sax-$(TAG_$*) | (cd .. && go run ./images/secretscan -values "$(SCAN_VALUES)" -allow '"'"'$(SCAN_ALLOW)'"'"')'
