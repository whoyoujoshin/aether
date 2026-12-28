# The seller kit's image: `paywall`, with `aetherd` (for `keys add`) and
# `wallet` (for `open-account`) beside it. See deploy/seller/README.md.
#
# Build it from the repository's root:
#
#   docker build -f deploy/seller/Dockerfile -t aether-paywall .
#
# The programs are built as the releases are: the Go toolchain go.mod names
# (GOTOOLCHAIN), no cgo, -trimpath, no VCS stamp and an empty build ID. They
# are compiled on the builder's own platform for the target's, so a
# multi-arch build needs no emulation.
ARG GO_IMAGE=golang:1.26-bookworm
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:debug-nonroot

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
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=secret,id=ca-bundle,required=false \
    if [ -s /run/secrets/ca-bundle ]; then export SSL_CERT_FILE=/run/secrets/ca-bundle; fi; \
    export GOTOOLCHAIN="go$(awk '$1 == "go" { print $2; exit }' go.mod)"; \
    export GOOS="$TARGETOS" GOARCH="${TARGETARCH:-$(go env GOHOSTARCH)}"; \
    mkdir -p /out/bin /out/data/claims /out/keys && \
    for cmd in paywall wallet aetherd; do \
      go build -trimpath -buildvcs=false -ldflags="-buildid=" -o "/out/bin/$cmd" "./cmd/$cmd" || exit 1; \
    done && \
    cp deploy/seller/entrypoint.sh /out/bin/seller-entrypoint && chmod 0755 /out/bin/seller-entrypoint

# Distroless static, non-root (uid 65532), with busybox's shell for the
# entrypoint and nothing else: no package manager, no libc.
FROM ${RUNTIME_IMAGE}
COPY --from=build /out/bin/ /usr/local/bin/
# /data holds the settlement claims; /keys is where a keyring is mounted for
# `aetherd keys add`, `paywall preflight --key` and `paywall list`. Both are
# owned by the image's user, so a named volume mounted there is writable.
COPY --from=build --chown=65532:65532 /out/data/ /data/
COPY --from=build --chown=65532:65532 /out/keys/ /keys/
ENV HOME=/home/nonroot
USER 65532:65532
WORKDIR /home/nonroot
VOLUME ["/data"]
EXPOSE 8402
ENTRYPOINT ["/usr/local/bin/seller-entrypoint"]
CMD ["serve"]
