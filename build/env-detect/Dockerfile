# Init-container image for the build Jobs' env-detect step: ripgrep + jq
# on alpine, so the step doesn't apk-install on every build.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# The base tag is rebuilt rarely; take the package fixes released since.
RUN apk upgrade --no-cache

RUN apk add --no-cache \
      bash \
      jq \
      ripgrep

RUN adduser -D -u 1000 -g 1000 envdetect
USER 1000:1000

WORKDIR /workspace
