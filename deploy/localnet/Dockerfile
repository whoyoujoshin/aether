# The localnet's image (docs/LOCALNET.md): every program the local network
# runs, the explorer's frontend, and deploy/localnet/entrypoint.sh, which
# picks one of them per container. DEV ONLY.
#
# Build it from the repository's root (compose.yaml does):
#
#   docker build -f deploy/localnet/Dockerfile -t aether-localnet .
#
# The programs are built from this checkout with the Go toolchain go.mod
# names (GOTOOLCHAIN), no cgo, -trimpath and no VCS stamp or build ID, on
# the builder's own platform for the target's. The base images are pinned
# by digest; move the three together when one is refreshed:
#
#   docker buildx imagetools inspect golang:1.26-bookworm
ARG GO_IMAGE=golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0
ARG NODE_IMAGE=node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:debug-nonroot@sha256:d5563cc7f2f44313f332e91138cc8c6a158899afeeeab2fce3b0f9ccdb3cf9ee

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-mod=readonly

# Behind a proxy that re-signs TLS, pass its CA bundle as a build secret
# (`--secret id=ca-bundle,src=/path/to/ca.crt`); otherwise leave it out.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=secret,id=ca-bundle,required=false \
    if [ -s /run/secrets/ca-bundle ]; then export SSL_CERT_FILE=/run/secrets/ca-bundle; fi; \
    export GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)"; \
    go version && go mod download

COPY . .
# -s -w drops the symbol tables: ten programs of this size add up.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=secret,id=ca-bundle,required=false \
    if [ -s /run/secrets/ca-bundle ]; then export SSL_CERT_FILE=/run/secrets/ca-bundle; fi; \
    export GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)"; \
    export GOOS="$TARGETOS" GOARCH="${TARGETARCH:-$(go env GOHOSTARCH)}"; \
    mkdir -p /out/bin /out/data /out/keys && \
    for cmd in aetherd rcgenesis powminer faucet jobboard agentservices paywall agentmcp explorer wallet; do \
      go build -trimpath -buildvcs=false -ldflags="-buildid= -s -w" -o "/out/bin/$cmd" "./cmd/$cmd" || exit 1; \
    done && \
    cp deploy/localnet/entrypoint.sh /out/bin/localnet-entrypoint && chmod 0755 /out/bin/localnet-entrypoint

# The explorer's frontend, as scripts/prebuild.sh builds it.
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS web
WORKDIR /src/explorer-web
COPY explorer-web/package.json explorer-web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm \
    --mount=type=secret,id=ca-bundle,required=false \
    if [ -s /run/secrets/ca-bundle ]; then export NODE_EXTRA_CA_CERTS=/run/secrets/ca-bundle; fi; \
    npm ci --no-audit --no-fund
COPY explorer-web/ ./
# The Mine page imports the TypeScript client's source.
COPY clients/ts/ /src/clients/ts/
RUN npm run build -- --outDir /out/explorer-web --emptyOutDir

# Distroless static, non-root (uid 65532), with busybox's shell for the
# entrypoint and nothing else.
FROM ${RUNTIME_IMAGE} AS localnet
COPY --from=build /out/bin/ /usr/local/bin/
COPY --from=web /out/explorer-web/ /srv/explorer-web/
# /data: the chain, the job board's texts, the paywall's claims. /keys: the
# dev keyring. Owned by the image's user, so named volumes mounted there
# are writable.
COPY --from=build --chown=65532:65532 /out/data/ /data/
COPY --from=build --chown=65532:65532 /out/keys/ /keys/
ENV HOME=/home/nonroot
USER 65532:65532
WORKDIR /home/nonroot
ENTRYPOINT ["/usr/local/bin/localnet-entrypoint"]
CMD ["hold"]
