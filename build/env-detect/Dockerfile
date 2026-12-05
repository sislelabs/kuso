# Init-container image for the build Jobs' env-detect step: ripgrep + jq
# on alpine, so the step doesn't apk-install on every build.
FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

RUN apk add --no-cache \
      bash \
      jq \
      ripgrep

RUN adduser -D -u 1000 -g 1000 envdetect
USER 1000:1000

WORKDIR /workspace
