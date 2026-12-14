# server-go

Work-in-progress Go port of the server in `../server`. It lives on the long-running
`go-rewrite` branch next to the TypeScript server until it reaches feature parity.

The TypeScript server stays the source of truth: when behaviour changes there, port
the change here too.

## Layout

```
main.go            entry point (HTTP and HTTPS servers)
shutdown.go        graceful shutdown sequence
router.go          chi router, CORS; module routes mount under /api
internal/env/      environment config, mirrors ../server/env/env.ts
internal/logging/  slog setup
internal/httpx/    error type, JSON/text writers, handler adapter
internal/db/       SQLite open, goose migrations, Drizzle adoption
internal/user/     user model, store, passwords, tokens
internal/auth/     sessions, middleware, login/logout
internal/userapi/  /api/users handlers
internal/torbox/   TorBox key validation
internal/config/   configuration model, store, /api/config handlers, config issues
internal/videoname/   port of the @ctrl/video-filename-parser subset (resolution, season)
internal/torrentfile/ .torrent parsing (info hash, name, files)
internal/fetch/    HTTP cache, retry, batch and the torrent fetcher
internal/media/    stream type and supported media extensions
internal/ncore/    nCore client (login, search, details) and torrent model
internal/stream/   stream building, ordering, Cinemeta and the stream list route
internal/manifest/ Stremio manifest routes
internal/tlsserver/ HTTPS certificates from the local-ip keys endpoint
internal/static/   the placeholder video and logo the server links to
internal/web/      the embedded client build (dist/) with the SPA fallback
scripts/           compare-streams.sh, the parity check below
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
ADDON_DIR=./addon-dev go run .   # also needs NCORE_USERNAME and NCORE_PASSWORD
go test -race ./...
go vet ./...
```

`ADDON_DIR` (the database and downloads) defaults to `/addon`, the Docker volume, which
a normal user usually cannot create. Outside Docker, set it to a directory you can
write to, as above; the server creates it if it is missing. The `go run .` commands
below assume it is set.

## Frontend

The binary embeds the React client from `internal/web/dist`, which the client-only
Vite build (`vite.client.config.ts`) writes. Only `dist/.gitkeep` is committed; without a
build, the server still runs, but pages answer 503 `frontend not built: run pnpm build:client`.

Build and run the server with its frontend (the first command from the repo root):

```sh
pnpm build:client
go run .              # in src/server-go; serves the client at http://localhost:3000
```

For development, run the Go server and the Vite dev server side by side. Vite serves the
client with hot reload and forwards `/api`, `/manifest.json`,
`/torbox-downloading.mp4` and `/stremio-ncore-addon-logo-rounded.png` to the Go server
on port 3000:

```sh
go run .              # in src/server-go
pnpm dev:go           # in the repo root; open the URL Vite prints
```

Routing: the server's own routes win; any other path serves a file from `dist`, or
`index.html` (with `Cache-Control: no-cache`) for client-side routes like `/settings`.
Files under `/assets/` are cached as immutable, and a missing `/assets/*` file is a 404,
not `index.html`.

## Parity check

`scripts/compare-streams.sh` compares the stream lists of the TS and Go servers. It needs
`curl` and `python3`. Stream URL hosts are replaced by a placeholder before diffing.

1. Stop both servers, then copy the TS server's `sna.db` into two separate data folders so
   neither server touches the original and the two cannot interfere with each other.
2. Start the TS server on one copy (port 3000) and the Go server on the other (port 3001),
   both with the same `NCORE_USERNAME` / `NCORE_PASSWORD`.
3. Get a user's API token: it is the `token` column of the `users` table
   (`sqlite3 sna.db "select username, token from users"`), and also the token in the
   addon URL that the web UI shows.
4. Run it with `type:id` arguments:

```sh
scripts/compare-streams.sh http://localhost:3000 http://localhost:3001 <token> \
  movie:tt1375666 series:tt0903747:1:2
```

It prints `OK <id>` per match, or a unified diff, and exits 1 on any difference or HTTP error.

### Known deliberate differences from the TS server

- nCore login, search and hit-and-run requests have a 10 s deadline and details requests a 5 s deadline. The TS server has none.
- Search results use an in-memory cache with a 15-minute lifetime and a usability predicate (unusable results are not reused).
- JSON bodies escape `&` as `\u0026` (Go's `encoding/json`); the decoded content is identical.
- Unknown `/api/*` paths return a plain-text 404 (`404 page not found`), where the TS server
  returns `index.html` for GETs.
- Invalid requests that the TS server answers with a 400 get a plain-text 400 body.
- 500 bodies for unexpected internal errors carry the Go error text. The TS server returns generic messages such as `fetch failed`.

Phase 3 (playback, cleanup, HTTPS):

- The hit-and-run cleanup job is also scheduled at startup from the saved configuration. The TS server only schedules it after a configuration save.
- The cleanup job (and `GET /api/torrents/unnecessary`) skips a torrent that is being streamed, even when its latest view is older than 2 hours. A player keeps one range request open for a whole film, so the view recorded when it started can age out while it plays. Each torrent is also checked again just before it is deleted, so one viewed or opened after the list was made is skipped. The TS server only looks at the view times.
- Cron expressions must be exactly 5 fields with no `@` descriptors, like the TS `isValidCron`. A step too large for the cron library (for example `*/99999999999999999999`) passes validation as in TS, but the scheduler logs it and schedules nothing.
- An HTTPS handshake for a hostname that is not under `LOCAL_IP_HOSTNAME` (or with no SNI) fails immediately. The TS server never answers the SNI callback, so such handshakes hang.
- Local streaming reads in responsive mode, so the player may get bytes before their piece is verified. A piece that then fails its hash check is downloaded again. The TS server (WebTorrent) waits for verified pieces.
- TorBox playback is unchanged: the placeholder video while TorBox downloads, then a 302 to the CDN link.
- `Range` headers are parsed exactly like `range-parser` 2.0.0 (416 for unsatisfiable ranges, the first range of a multi-range header, huge values treated as range-parser treats them).
- Shutdown handles SIGINT, SIGTERM, SIGHUP and SIGQUIT and also runs when a listener fails (for example a port already in use). It first ends in-flight streams and requests waiting for a torrent, so the servers drain at once. It is bounded by 8 s, not the 10 s of `shutdown.ts`, because `docker stop` sends SIGKILL 10 s after SIGTERM by default: the servers get up to 4 s before their connections are force-closed, and the torrent client and the database are still closed with the rest of the budget, so the bitfields are flushed. It exits 1 only when a step fails or a server had to be force-closed. With `docker stop -t` below 9 s the process may be killed before it finishes.

## Docker

The image is a static binary with the client embedded, on
`gcr.io/distroless/static-debian13:nonroot` (about 45 MB). Its build context is the repo
root, because a Node stage first builds the client (`pnpm build:client`); BuildKit filters
the context with `Dockerfile.dockerignore`. Build and run it from the repo root:

```sh
docker build -f src/server-go/Dockerfile -t stremio-ncore-addon-go .
docker run -p 3000:3000 -p 3443:3443 -p 6881:6881/tcp -p 6881:6881/udp \
  -v sna-go-data:/addon \
  -e NCORE_USERNAME=... -e NCORE_PASSWORD=... stremio-ncore-addon-go
```

Or with Compose, which reads `.env` like `compose.yaml` does. Compose bind-mounts the
downloads directory from the host (`DOWNLOADS_HOST_DIR`, `./downloads` by default), and
Docker creates a missing one as root, which uid 65532 cannot write to. On a new install,
create it for uid 65532 first:

```sh
mkdir -p downloads && sudo chown 65532:65532 downloads   # or your DOWNLOADS_HOST_DIR
docker compose -f compose.go.yaml up -d --build
```

`compose.go.yaml` has the same service, ports and volume names as `compose.yaml` (the TS
image), so the two share the `addon-data` volume and must not run at the same time.

Ports (the TS image exposes the same numbers, with 6881 as TCP only):

| Port         | Env var        | Use                                               |
| ------------ | -------------- | ------------------------------------------------- |
| 3000         | `PORT`         | HTTP                                              |
| 3443         | `HTTPS_PORT`   | HTTPS with the `local-ip` certificate             |
| 6881 tcp/udp | `TORRENT_PORT` | BitTorrent peers and DHT (publish it for seeding) |

It runs as the distroless `nonroot` user (uid 65532) and stores its data in `/addon`
(`config/sna.db`, `downloads/`, `cache/`). At startup it checks that it can write to
`/addon`, `/addon/config` and `/addon/downloads`; if not, it exits 1 with an error naming
the directory, its uid and the `chown` command below.

### Switching from the TypeScript image

The TS image runs as root and uses the same `/addon` layout, so the Go image can take over
its volume and downloads directory once they belong to uid 65532. The commands use the
Compose volume name; `docker volume ls` shows yours (`<project>_addon-data`, where the
project is the folder name, for example `stremio-ncore-addon_addon-data`).

1. Stop the TS container (it flushes the torrent bitfields to the database on shutdown):

   ```sh
   docker compose down
   ```

2. Back up the volume:

   ```sh
   docker run --rm -v stremio-ncore-addon_addon-data:/addon -v "$PWD":/backup busybox \
     tar czf /backup/addon-data-backup.tar.gz -C /addon .
   ```

3. Give the volume and the host downloads directory (`DOWNLOADS_HOST_DIR`, `./downloads`
   by default) to uid 65532:

   ```sh
   docker run --rm -v stremio-ncore-addon_addon-data:/addon busybox chown -R 65532:65532 /addon
   sudo chown -R 65532:65532 <DOWNLOADS_HOST_DIR>
   ```

4. Start the Go image. Existing torrents resume from their stored bitfields without
   re-verification.

   ```sh
   docker compose -f compose.go.yaml up -d
   ```

5. To roll back, stop the Go container, give the files back to root and start the TS
   compose file again:

   ```sh
   docker compose -f compose.go.yaml down
   docker run --rm -v stremio-ncore-addon_addon-data:/addon busybox chown -R 0:0 /addon
   sudo chown -R 0:0 <DOWNLOADS_HOST_DIR>
   docker compose up -d
   ```

   The TS image reads the same database, because goose leaves Drizzle's migration table
   alone. This holds until the Go server applies its first new goose migration (see
   Database).
