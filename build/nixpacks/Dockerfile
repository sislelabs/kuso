# Init-container image for strategy=nixpacks builds: bakes the nixpacks
# binary so each build doesn't fetch it from GitHub Releases. Tagged
# with the nixpacks version (see hack/release.sh).
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# The base tag is rebuilt rarely; take the package fixes released since.
RUN apk upgrade --no-cache

ARG NIXPACKS_VERSION=1.41.0
# Set by buildx; release.sh builds amd64, the sandbox builds host-native.
ARG TARGETARCH

RUN apk add --no-cache \
      bash \
      ca-certificates \
      curl \
      git \
      tar \
      xz

# The checksums are NIXPACKS_VERSION's: a bump changes all three.
RUN case "${TARGETARCH}" in \
      amd64) triple=x86_64-unknown-linux-musl sum=0f55de7874507b9cf7502113120bd96f2ab6979f78d10eaf2eb2ade9207b3af6 ;; \
      arm64) triple=aarch64-unknown-linux-musl sum=912bd02dd2bb6f9c3a9ed965fe8a68b4aa318dc7a2546e2eca6f2806a894ba39 ;; \
      *) echo "unsupported TARGETARCH: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
 && curl -fsSLo /tmp/nixpacks.tar.gz "https://github.com/railwayapp/nixpacks/releases/download/v${NIXPACKS_VERSION}/nixpacks-v${NIXPACKS_VERSION}-${triple}.tar.gz" \
 && echo "${sum}  /tmp/nixpacks.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/nixpacks.tar.gz -C /usr/local/bin nixpacks \
 && rm /tmp/nixpacks.tar.gz \
 && chmod +x /usr/local/bin/nixpacks \
 && /usr/local/bin/nixpacks --version

WORKDIR /workspace
