# Build from the repo root (the client build needs client/):
#   docker build -f server/Dockerfile -t stremio-ncore-addon-go .
# Multi-arch:
#   docker buildx build --platform linux/amd64,linux/arm64 -f server/Dockerfile -t <tag> .
# The build context is filtered by server/Dockerfile.dockerignore.

# The client build is platform independent, so it runs once on the build host.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim AS client
# client/ sits one level below /app so the build output path
# (../../server/internal/web/dist) lands in /app/server.
WORKDIR /app/client

# The packageManager version from client/package.json.
RUN npm install -g pnpm@11.5.1

# .pnpmfile.cjs is recorded in pnpm-lock.yaml, so the frozen install needs it.
COPY client/package.json client/pnpm-lock.yaml client/.npmrc client/pnpm-workspace.yaml client/.pnpmfile.cjs ./
# Skip package install scripts: the client build does not need them.
RUN pnpm install --frozen-lockfile --ignore-scripts

COPY client/tsconfig.json client/tsconfig.app.json client/tsconfig.test.json client/vite.config.ts ./
COPY client/src ./src
COPY client/public ./public
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
WORKDIR /src

COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY server ./
# The embedded client (internal/web, //go:embed all:dist).
COPY --from=client /app/server/internal/web/dist ./internal/web/dist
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
