# The addon image: the Go server plus the web UI it serves (WEB_DIR=/web).
# The build context is the repo root, because the image needs both server/ and
# client/ (filtered by server/Dockerfile.dockerignore). From the repo root:
#   docker build -f server/Dockerfile -t stremio-ncore-addon .
# Multi-arch, or both release tags: `docker buildx bake` (docker-bake.hcl).

# The web UI build is static files, so it runs once on the build host.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim AS web
WORKDIR /app/client

# The packageManager version from client/package.json.
RUN npm install -g pnpm@11.5.1

# .pnpmfile.cjs is recorded in pnpm-lock.yaml, so the frozen install needs it.
COPY client/package.json client/pnpm-lock.yaml client/.npmrc client/pnpm-workspace.yaml client/.pnpmfile.cjs ./
# Skip package install scripts: the build does not need them.
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile --ignore-scripts

COPY client/tsconfig.json client/tsconfig.app.json client/tsconfig.test.json client/vite.config.ts ./
COPY client/src ./src
COPY client/public ./public
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS build
WORKDIR /src

COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY server/ ./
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
COPY --from=web /app/client/dist /web

ENV ADDON_DIR=/addon \
    WEB_DIR=/web
VOLUME /addon
EXPOSE 3000 3443 6881/tcp 6881/udp

USER nonroot:nonroot
ENTRYPOINT ["/server"]
