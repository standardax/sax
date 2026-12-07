# The base image the sandbox runs sax-proxy in: Debian slim plus the system CA roots the proxy
# needs for its upstream TLS. The binary isn't baked in: the sandbox copies the linux build of
# cmd/sax-proxy into the proxy's container as it starts, so one image serves every proxy build.
#
#   docker build -t sax/proxy-base:2 images/proxy
FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/*
# The sandbox runs the proxy as nobody (65534) whatever the image says; the image says so too.
USER 65534:65534
LABEL org.opencontainers.image.title="sax/proxy-base"
