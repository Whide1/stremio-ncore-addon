# server-go

Work-in-progress Go port of the server in `../server`. It lives on the long-running
`go-rewrite` branch next to the TypeScript server until it reaches feature parity.

The TypeScript server stays the source of truth: when behaviour changes there, port
the change here too.

## Layout

```
main.go            entry point (HTTP server, graceful shutdown)
router.go          chi router, CORS; module routes mount under /api
internal/env/      environment config, mirrors ../server/env/env.ts
internal/logging/  slog setup
internal/httpx/    error type, JSON/text writers, handler adapter
internal/db/       SQLite open, goose migrations, Drizzle adoption
internal/user/     user model, store, passwords, tokens
internal/auth/     sessions, middleware, login/logout
internal/userapi/  /api/users handlers
internal/torbox/   TorBox key validation
internal/config/   configuration model, store, /api/config handlers
```

New packages go under `internal/`, one per module of the TS server
(`auth`, `config`, `manifest`, `ncore`, `stream`, `torbox`, `torrent`, `user`, `db`).

## Database

The Go server adopts a database created by the TypeScript server. The Drizzle
migration table is left untouched, so you can switch back to the TS server until the
first new goose migration is applied. A database first created by the Go server
cannot be opened by the TS server.

## Commands

Run these from `src/server-go`:

```sh
go run .              # needs NCORE_USERNAME and NCORE_PASSWORD
go test -race ./...
go vet ./...
```

## Docker

The image is a static binary on `gcr.io/distroless/static-debian13:nonroot` (about 25 MB). Build it from this folder:

```sh
docker build -t stremio-ncore-addon-go src/server-go          # from the repo root
docker run -p 3000:3000 -v sna-go-data:/addon \
  -e NCORE_USERNAME=... -e NCORE_PASSWORD=... stremio-ncore-addon-go
```

It runs as the distroless `nonroot` user (uid 65532) and stores its data in `/addon`. The TS image runs as root, so to reuse its existing volume, give that volume to uid 65532 once:

```sh
docker run --rm -v <volume>:/addon busybox chown -R 65532:65532 /addon
```

Only HTTP (port 3000) is served for now; HTTPS and the torrent port come with Phase 3.
