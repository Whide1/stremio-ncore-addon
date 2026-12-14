# The Go server image. Build from the repo root with `docker buildx bake server`,
# or from this directory:
#   docker build -t stremio-ncore-addon server
# Multi-arch:
#   docker buildx build --platform linux/amd64,linux/arm64 -t <tag> server
# The build context is filtered by server/.dockerignore. The web UI is a
# separate image (client/Dockerfile) that this server proxies to (CLIENT_URL).

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . ./
ARG TARGETOS
ARG TARGETARCH
# Pure-Go SQLite (modernc), so the binary is fully static.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/server .

# The addon directory and the downloads directory (a bind mount in compose)
# must exist and belong to the nonroot user, so a fresh named volume mounted at
# /addon inherits that ownership.
RUN mkdir -p /out/addon/config /out/addon/downloads

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/server /server
COPY --from=build --chown=65532:65532 /out/addon /addon

ENV ADDON_DIR=/addon
VOLUME /addon
EXPOSE 3000 3443 6881/tcp 6881/udp

USER nonroot:nonroot
ENTRYPOINT ["/server"]
