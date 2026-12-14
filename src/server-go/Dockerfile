# Build from the repo root (the client build needs the root package.json):
#   docker build -f src/server-go/Dockerfile -t stremio-ncore-addon-go .
# Multi-arch:
#   docker buildx build --platform linux/amd64,linux/arm64 -f src/server-go/Dockerfile -t <tag> .
# The build context is filtered by src/server-go/Dockerfile.dockerignore.

# The client build is platform independent, so it runs once on the build host.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim AS client
WORKDIR /app

# The packageManager version from package.json.
RUN npm install -g pnpm@11.5.1

# .pnpmfile.cjs is recorded in pnpm-lock.yaml, so the frozen install needs it.
COPY package.json pnpm-lock.yaml .npmrc pnpm-workspace.yaml .pnpmfile.cjs ./
COPY ./patches ./patches
# No install scripts: the client build only needs prebuilt packages, not the
# TS server's native modules.
RUN pnpm install --frozen-lockfile --ignore-scripts

COPY tsconfig.json tsconfig.app.json tsconfig.test.json vite.client.config.ts vite.shared.ts ./
COPY src/server-go/openapi.yaml ./src/server-go/openapi.yaml
COPY src/client ./src/client
RUN pnpm build:client

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
WORKDIR /src

COPY src/server-go/go.mod src/server-go/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY src/server-go ./
# The embedded client (internal/web, //go:embed all:dist).
COPY --from=client /app/src/server-go/internal/web/dist ./internal/web/dist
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
