# syntax=docker/dockerfile:1.28
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# The base tag is rebuilt rarely; take the package fixes released since.
RUN apk upgrade --no-cache

# apk normally hits the network on every build. Persist /var/cache/apk
# across builds so a no-op rebuild is ~3s instead of ~12s. We keep
# --no-cache off the apk call (the buildkit mount handles caching) so
# the layer doesn't pin a specific apk index snapshot.
RUN --mount=type=cache,target=/var/cache/apk \
    apk add \
      bash \
      ca-certificates \
      curl \
      jq \
      kubectl

COPY entrypoint.sh /entrypoint.sh
RUN chmod +x /entrypoint.sh

ENTRYPOINT ["/entrypoint.sh"]
