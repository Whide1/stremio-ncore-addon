# server-go

Work-in-progress Go port of the server in `../server`. It lives on the long-running
`go-rewrite` branch next to the TypeScript server until it reaches feature parity.

The TypeScript server stays the source of truth: when behaviour changes there, port
the change here too.

## Layout

```
main.go          entry point (HTTP server, graceful shutdown)
router.go        chi router; module routes mount under /api
internal/env/    environment config, mirrors ../server/env/env.ts
```

New packages go under `internal/`, one per module of the TS server
(`auth`, `config`, `manifest`, `ncore`, `stream`, `torbox`, `torrent`, `user`, `db`).

`internal/torbox` uses the official TorBox Go SDK; go.mod needs `replace torbox-sdk-go => github.com/TorBox-App/torbox-sdk-go v1.0.6` because the SDK declares module path `torbox-sdk-go`.

## Commands

Run these from `src/server-go`:

```sh
go run .              # needs NCORE_USERNAME and NCORE_PASSWORD
go test ./...
go vet ./...
```
