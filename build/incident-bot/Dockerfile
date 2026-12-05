# syntax=docker/dockerfile:1.28
#
# Build the standalone Discord incident-bridge bot. This module is NOT in the
# root go.work, so the build context is just this directory and we build with
# the workspace disabled (GOWORK=off) against the module's own go.mod/go.sum.
#
#   docker build -t ghcr.io/sislelabs/kuso-incident-bot:vX.Y.Z build/incident-bot
FROM golang:1.26.11-alpine@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS build
ENV CGO_ENABLED=0 GOWORK=off
WORKDIR /src

# Module graph first so dependency downloads cache across source-only changes.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/incident-bot .

# Minimal runtime: static binary + CA roots for the HTTPS Discord gateway and
# the (possibly TLS) kuso API.
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN --mount=type=cache,target=/var/cache/apk apk add ca-certificates
COPY --from=build /out/incident-bot /usr/local/bin/incident-bot
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/incident-bot"]
