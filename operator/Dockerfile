# helm-operator built from the same upstream commit as the base image below,
# with operator/patches applied. A bump changes HELM_OPERATOR_COMMIT and both
# FROM/version lines; a patch that no longer applies fails the build.
FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS build
ARG TARGETARCH
ENV HELM_OPERATOR_VERSION=v1.42.3 \
    HELM_OPERATOR_COMMIT=2016cae87253bef07444dd47c463bdbb27c44c48 \
    KUBERNETES_VERSION=v1.33.1 \
    GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0
WORKDIR /src
RUN git init -q . && \
    git fetch -q --depth 1 https://github.com/operator-framework/operator-sdk.git "$HELM_OPERATOR_COMMIT" && \
    git checkout -q FETCH_HEAD
COPY patches /patches
RUN git apply --check /patches/*.patch && git apply /patches/*.patch && go mod download
RUN V=github.com/operator-framework/operator-sdk/internal/version && \
    GOOS=linux GOARCH="$TARGETARCH" go build -trimpath -tags=containers_image_openpgp \
      -ldflags "-s -w -X $V.Version=$HELM_OPERATOR_VERSION -X $V.GitVersion=$HELM_OPERATOR_VERSION-kuso -X $V.GitCommit=$HELM_OPERATOR_COMMIT -X $V.KubernetesVersion=$KUBERNETES_VERSION -X $V.ImageVersion=$HELM_OPERATOR_VERSION" \
      -o /helm-operator ./cmd/helm-operator
# Apache-2.0 asks for the licences and for a note that we changed it.
COPY notices.sh /notices.sh
RUN GOOS=linux GOARCH="$TARGETARCH" sh /notices.sh > /THIRD_PARTY_NOTICES

FROM quay.io/operator-framework/helm-operator:v1.42.3@sha256:80e0787ff36e85129d7983dc219736ba8a61e69857fbe46ec7389fddcbbf92f1 AS base
# Copying our binary over the upstream one would still ship the upstream
# one (~44 MB compressed) in the layer below. Remove it and flatten.
USER 0
RUN rm /usr/local/bin/helm-operator
# The base tag is rebuilt rarely; take the package fixes released since.
RUN microdnf upgrade -y --refresh && microdnf clean all

FROM scratch
COPY --from=base / /
# The upstream image's config, which FROM scratch does not inherit.
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    container=oci \
    USER_NAME=helm \
    USER_UID=1001
USER 1001
ENTRYPOINT ["/usr/local/bin/helm-operator", "run", "--watches-file=./watches.yaml"]

# Annotate the image so GitHub auto-links the published package back to
# the source repo on the repository sidebar. Without these the package
# shows up under the org-wide /packages page only.
LABEL org.opencontainers.image.source="https://github.com/sislelabs/kuso"
LABEL org.opencontainers.image.description="kuso operator — helm-operator with the KusoProject/Service/Environment/Addon/Build CRDs"
LABEL org.opencontainers.image.licenses="AGPL-3.0"

ENV HOME=/opt/helm
COPY --from=build /helm-operator /usr/local/bin/helm-operator
COPY --from=build /THIRD_PARTY_NOTICES /licenses/THIRD_PARTY_NOTICES
COPY watches.yaml ${HOME}/watches.yaml
COPY helm-charts  ${HOME}/helm-charts
WORKDIR ${HOME}
