# Build from src/server-go:
#   docker build -t stremio-ncore-addon-go src/server-go
# Multi-arch:
#   docker buildx build --platform linux/amd64,linux/arm64 -t <tag> src/server-go

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG TARGETOS
ARG TARGETARCH
# Pure-Go SQLite (modernc), so the binary is fully static.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/server .

# The addon directory must exist and belong to the nonroot user, so a fresh
# named volume mounted at /addon inherits that ownership.
RUN mkdir -p /out/addon/config

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/server /server
COPY --from=build --chown=nonroot:nonroot /out/addon /addon

ENV ADDON_DIR=/addon
VOLUME /addon
EXPOSE 3000 3443 6881/tcp 6881/udp

USER nonroot:nonroot
ENTRYPOINT ["/server"]
