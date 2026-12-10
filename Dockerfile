# The Go stages run on the builder's platform and cross-compile for the
# target's (TARGETOS, TARGETARCH): no emulation for another platform. Their
# module and build caches are cache mounts, kept by BuildKit between builds
# and never part of a layer: a build adds only its binaries.
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:b54b2639de8c1bfe538ec5ffc45f29b1932235ac5f6d63c059853646677112d9 AS build
ARG VERSION=dev
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/jorlaru/stargaite/internal/cli.Version=${VERSION}" \
      -o /out/stargaite ./cmd/stargaite \
 && mkdir -m 0700 /out/data

# The console (docs/design/phase-7.md section 3): setup.sh exports it to bin/ with
# docker build --target console --output type=local,dest=bin . ; never run as an image.
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:b54b2639de8c1bfe538ec5ffc45f29b1932235ac5f6d63c059853646677112d9 AS console-build
ARG VERSION=dev
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/stargaite-console ./cmd/stargaite-console

FROM scratch AS console
COPY --from=console-build /out/stargaite-console /stargaite-console

# Both binaries of one platform, for make dist and the release:
# docker build --platform <os>/<arch> --target binaries --output type=local,dest=<dir> .
FROM scratch AS binaries
COPY --from=build /out/stargaite /stargaite
COPY --from=console-build /out/stargaite-console /stargaite-console

# distroless static, non-root (uid 65532): CA bundle, no shell.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329
COPY --from=build /out/stargaite /stargaite
COPY --from=build --chown=65532:65532 /out/data /data
ENV STARGAITE_DATA_DIR=/data
USER 65532:65532
ENTRYPOINT ["/stargaite"]
CMD ["serve"]
