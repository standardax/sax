# sax's fake OAuth server (cmd/fake-oauth), a service a case runs on its private network
# (World.Services, Image "sax/fake-oauth:5"): authorization code with PKCE, device code, refresh,
# sign-in with a password and TOTP, consent, sign-up with email verification. Built from the
# module's source, with the standard library only:
#
#   make -C images fake-oauth
FROM golang:1.27@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd/fake-oauth ./cmd/fake-oauth
COPY internal/fakeoauth ./internal/fakeoauth
COPY internal/netguard ./internal/netguard
RUN CGO_ENABLED=0 go build -trimpath -o /fake-oauth ./cmd/fake-oauth

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
COPY --from=build /fake-oauth /usr/local/bin/fake-oauth
RUN useradd -u 1000 -M -s /usr/sbin/nologin oauth
USER oauth
ENTRYPOINT ["fake-oauth"]
CMD ["serve"]
LABEL org.opencontainers.image.title="sax/fake-oauth"
