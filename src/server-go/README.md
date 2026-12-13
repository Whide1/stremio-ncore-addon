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
