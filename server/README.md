# server

The Go server of stremio-ncore-addon. It replaced the TypeScript server (v0.10 and earlier,
see the git history and tags).

## Layout

```
main.go            entry point (HTTP and HTTPS servers)
shutdown.go        graceful shutdown sequence
router.go          chi router, CORS; module routes mount under /api
internal/env/      environment config
internal/logging/  slog setup
internal/telemetry/ opt-in OpenTelemetry (spans, metrics, logs over OTLP/HTTP)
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
internal/web/      serves the built web UI (WEB_DIR), or proxies to a dev server (CLIENT_URL)
```

New packages go under `internal/`, one per module (`auth`, `config`, `manifest`, `ncore`, `stream`, `torbox`, `user`, `db`).

## Database

The Go server adopts a database created by the TypeScript server. The Drizzle
migration table is left untouched, so you can switch back to the TS server until the
first new goose migration is applied. A database first created by the Go server
cannot be opened by the TS server.

## Commands

Run these from `server/`:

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

The server does not embed the client. Every GET or HEAD path no route answers is served from the
built web UI in `WEB_DIR` (the image sets `/web`): a file that exists, else `index.html` for client-side
routes, except under `/assets/`, where a missing file is a plain 404. Content-hashed assets are cached
for a year, everything else is `no-cache`. Other methods get 405.

For development, set `CLIENT_URL` (an http or https URL) instead and every such path is proxied to
it (for example the Vite dev server), without the `Cookie` and `Authorization` headers. An
unreachable client gets 502 `web UI unavailable`. `WEB_DIR` wins when both are set. With neither
set, pages answer 503 `web UI not configured: set CLIENT_URL`.

Dev flow, in two terminals:

```sh
cd server && ADDON_DIR=./addon-dev CLIENT_URL=http://localhost:5173 go run .
cd client && pnpm dev
```

Open either `http://localhost:3000` (the Go server, proxying to Vite) or `http://localhost:5173`
(Vite, which proxies `/api` and the other server routes to Go on :3000).

### Differences from the TypeScript server (≤ 0.10)

- nCore login, search and hit-and-run requests have a 10 s deadline and details requests a 5 s deadline. The TS server has none.
- Search result pages use an in-memory cache with a 15-minute lifetime and a usability predicate (unusable results are not reused). The parsed details of each torrent (see the stream list below) are also kept on disk.
- JSON bodies escape `&` as `\u0026` (Go's `encoding/json`); the decoded content is identical.
- Unknown `/api/*` paths return a plain-text 404 (`404 page not found`), where the TS server
  returns `index.html` for GETs.
- Invalid requests that the TS server answers with a 400 get a plain-text 400 body.
- 500 bodies for unexpected internal errors carry the Go error text. The TS server returns generic messages such as `fetch failed`.

Stream list:

- Results of the title search, used when the IMDb search gives nothing usable, are marked as speculated, so they get the warning and are never "Recommended". The TS server lost this in commit `a14984f`.
- `bingeGroup` is the language and resolution (`stremio-ncore-addon/ncore/hu/1080p`) for a torrent with exactly one episode, so Stremio's auto-play carries over between episodes that are separate torrents. Packs, files with several episodes, speculated results and movies keep the torrent ID, as in the TS server.
- Among equally preferred torrents, those TorBox has cached or finished come first. Availability never beats a language or resolution preference.
- The manifest version is the constant `manifest.Version`, checked against `client/package.json` by a test. The TS server's manifest said `0.9.0`.
- The info hash, name and file list of each nCore torrent ID are kept on disk, one JSON file per ID in `cache/torrents/v1/` under `ADDON_DIR` (files 0600, folder 0700, files older than 90 days dropped at startup). A later search, also after a restart, downloads only the torrents it has not seen. The raw `.torrent` and its download URL carry the nCore passkey and are never stored. A missing or corrupt file is downloaded again, and every `.torrent` downloaded by ID for playback or upload overwrites the file of its ID, so a replaced `.torrent` corrects the next list. Details whose name or paths are not valid UTF-8 are not stored. The TS server kept parsed torrents in memory for 15 minutes only.
- A series search skips the `.torrent` download of a result whose release name clearly names another episode (a single `SxxEyy`) or another season (a single `Sxx`). Ranges, lists (`S01E01_02`, `S01E01 to 08`), several markers and names without a marker are kept, and a season pack (`S01`) is kept when specials (season 0) are requested. The TS server downloaded every result.
- What TorBox answers for the list (which torrents are cached, which downloads are finished) is remembered in memory. For 1 minute it is used as it is, up to 10 minutes it is used while a refresh runs in the background, and after that the list waits for TorBox again. So the "cached" mark and the order can be slightly out of date. Playback always asks TorBox. The TS server asked on every list.
- Each stream list, nCore search and TorBox redirect writes one INFO line with timings in milliseconds (`Stream list`, `nCore search`, `TorBox playback`), to show where the time goes. They hold no URL, token, key or search text.

Phase 3 (playback, cleanup, HTTPS):

- The hit-and-run cleanup job is also scheduled at startup from the saved configuration. The TS server only schedules it after a configuration save.
- The cleanup job (and `GET /api/torrents/unnecessary`) skips a torrent that is being streamed, even when its latest view is older than 2 hours. A player keeps one range request open for a whole film, so the view recorded when it started can age out while it plays. Each torrent is also checked again just before it is deleted, so one viewed or opened after the list was made is skipped. The TS server only looks at the view times.
- Cron expressions must be exactly 5 fields with no `@` descriptors, like the TS `isValidCron`. A step too large for the cron library (for example `*/99999999999999999999`) passes validation as in TS, but the scheduler logs it and schedules nothing.
- An HTTPS handshake for a hostname that is not under `LOCAL_IP_HOSTNAME` (or with no SNI) fails immediately. The TS server never answers the SNI callback, so such handshakes hang.
- Local streaming reads in responsive mode, so the player may get bytes before their piece is verified. A piece that then fails its hash check is downloaded again. The TS server (WebTorrent) waits for verified pieces.
- Before uploading a torrent from nCore to TorBox, the info hash of the downloaded `.torrent` is compared with the requested one. When they differ (the `.torrent` was replaced on nCore), nothing is uploaded or mapped and the play fails. The TS server uploaded whatever it got.
- TorBox playback is unchanged: the placeholder video while TorBox downloads, then a 302 to the CDN link.
- `Range` headers are parsed exactly like `range-parser` 2.0.0 (416 for unsatisfiable ranges, the first range of a multi-range header, huge values treated as range-parser treats them).
- Shutdown handles SIGINT, SIGTERM, SIGHUP and SIGQUIT and also runs when a listener fails (for example a port already in use). It first ends in-flight streams and requests waiting for a torrent, so the servers drain at once. It is bounded by 8 s, not the 10 s of the TS server, because `docker stop` sends SIGKILL 10 s after SIGTERM by default: the servers get up to 3.5 s before their connections are force-closed, and the torrent client and the database are still closed with the rest of the budget, so the bitfields are flushed. When telemetry is on, its flush runs last and gets what is left of the budget (at least the last 1 s, and at most its own limit of 2 s), so a collector that does not answer cannot hold the shutdown longer. It exits 1 only when a step fails or a server had to be force-closed. With `docker stop -t` below 9 s the process may be killed before it finishes.

## Observability

Off by default. To see where the time of a stream list or a play goes, run the Grafana
LGTM container (Grafana, Prometheus, Tempo and Loki in one) from the repo root and point
the server at it:

```sh
docker compose --profile observability up -d lgtm
```

- In Docker, set `OTEL_EXPORTER_OTLP_ENDPOINT=http://lgtm:4318` in `.env` and recreate the
  `server` service. With `go run .`, use `OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318`.
  Unset, nothing is exported and no exporter or goroutine starts. `OTEL_SDK_DISABLED=true` (any case) turns it off as well. The other standard
  `OTEL_EXPORTER_OTLP_*` variables (headers, timeout) work too; the sampler, protocol,
  service name and exporter-choice variables (`OTEL_TRACES_SAMPLER`,
  `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_SERVICE_NAME`, `OTEL_*_EXPORTER`) are not honoured. An endpoint that is not
  an http(s) URL stops the server at startup, like any other invalid variable.
- Grafana is at <http://localhost:3001> (login `admin` / `admin`), published on this
  machine only. The home dashboard shows the time of stream lists, nCore searches and
  TorBox plays by step, where torrent details came from, the slowest recent requests as
  traces, and warnings and errors. Traces open from the table; log lines carry the trace ID.
- The graphs read the timings in the `Stream list`, `nCore search` and `TorBox playback`
  log lines, so every single request shows, and they need `LOG_LEVEL` `info` or `debug`.
  The Prometheus metrics are there for your own queries, but `rate()` and `increase()`
  miss the first request after a restart, which matters with little traffic.
- Recorded: spans `stream.list`, `ncore.search`, `ncore.login`, `ncore.page`,
  `ncore.torrent`, `cinemeta.lookup`, `torbox.availability`, `torbox.checkcached`,
  `torbox.mylist`, `torbox.play`, `torbox.ensure`, `torbox.link` and `local.open`, with
  counts, durations, booleans, HTTP status codes, the media type, the target and the nCore
  torrent ID; the metrics `addon.stream_list.duration`, `addon.ncore.duration`,
  `addon.torbox.duration`, `addon.play.duration`, `addon.torrent_details` and
  `addon.torrent_skipped`; and every log line the server writes to stderr, at the same
  log level. Not recorded: URLs, tokens, cookies, the passkey, the TorBox key, CDN links,
  usernames and IP addresses. Spans and metrics also hold no search text or torrent names,
  but some log lines name a torrent, as they do on stderr. There is no
  automatic HTTP instrumentation, incoming `traceparent` headers are ignored and none is
  sent to nCore, TorBox or Cinemeta.
- A collector that is down or slow never delays a request or makes the shutdown fail, and
  delays the shutdown by at most 2 s: the final flush gives up after that. Export errors are logged to stderr, at most one a minute.
- Data lives in the `lgtm-data` volume: metrics and logs for 30 days, traces for 14. To delete it, stop the
  container and remove that volume (`docker compose --profile observability rm -sf lgtm`,
  then `docker volume rm <project>_lgtm-data`).

## Docker

The image is a static binary and the web UI build on `gcr.io/distroless/static-debian13:nonroot`.
`server/Dockerfile` builds the client with pnpm and the server with Go in two stages, so its build
context is the repo root, filtered by `server/Dockerfile.dockerignore`. Build it from the repo root:

```sh
docker build -f server/Dockerfile -t stremio-ncore-addon:local .
```

To run the whole addon, use Compose, which reads `.env`. Compose bind-mounts the
downloads directory from the host (`DOWNLOADS_HOST_DIR`, `./downloads` by default), and
Docker creates a missing one as root, which uid 65532 cannot write to. On a new install,
create it for uid 65532 first:

```sh
mkdir -p downloads && sudo chown 65532:65532 downloads   # or your DOWNLOADS_HOST_DIR
docker compose up -d --build
```

`compose.yaml` has one service, `server` (published ports 3000, 3443 and 42069→6881 tcp/udp). It uses the `addon-data` volume of the old TypeScript
compose file. `docker buildx bake --file docker-bake.hcl` in the repo root builds the release image (add `--set '*.platform=linux/amd64' --load` for a local single-platform build).

Ports:

| Port         | Env var        | Use                                               |
| ------------ | -------------- | ------------------------------------------------- |
| 3000         | `PORT`         | HTTP                                              |
| 3443         | `HTTPS_PORT`   | HTTPS with the `local-ip` certificate             |
| 6881 tcp/udp | `TORRENT_PORT` | BitTorrent peers and DHT (publish it for seeding) |

It runs as the distroless `nonroot` user (uid 65532) and stores its data in `/addon`
(`config/sna.db`, `downloads/`, `cache/`). At startup it checks that it can write to
`/addon`, `/addon/config` and `/addon/downloads`; if not, it exits 1 with an error naming
the directory, its uid and the `chown` command below.

### Upgrading from 0.10

0.10 was the last TypeScript release: one container run as root. Its compose service was named
`stremio-ncore-addon`; it is now `server`, so a plain `docker compose up` would leave the old
container running as an orphan that holds ports 3000 and 3443. Stop the old stack first. The new
stack takes over the same `addon-data` volume and downloads directory once they belong to uid
65532. The commands use the Compose volume name; `docker volume ls` shows yours
(`<project>_addon-data`, where the project is the folder name, for example
`stremio-ncore-addon_addon-data`).

If you installed from an install guide instead of a git clone (Docker Hub image or CasaOS), the
steps are the same except for the code: replace your single-service compose file or app with the
two-service sample from [the advanced guide](../docs/installation-guides/advanced/advanced.md)
(or the [beginners guides](../docs/installation-guides/beginners/local-only.md)), chown your data
and downloads directories to 65532, and expect the service to be renamed to `server`.

1. Stop the old stack, before pulling the new code (it flushes the torrent bitfields to the
   database on shutdown):

   ```sh
   docker compose down --remove-orphans
   ```

   `--remove-orphans` stops the old `stremio-ncore-addon` container even from the new checkout. If you
   already ran `git pull`, `git rev-parse HEAD@{1}` (or `git reflog`) gives the previous commit; record
   that one in step 4 instead of the current one.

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

4. Record your current commit (the rollback needs it), pull the new code and start both
   containers. Existing torrents resume from their stored bitfields without re-verification.

   ```sh
   git rev-parse HEAD > ../sna-before-upgrade.txt
   git pull
   docker compose up -d --build
   ```

5. To roll back, stop the stack, check out the commit you recorded, give the files
   back to root and start the old stack again:

   ```sh
   docker compose down --remove-orphans
   docker run --rm -v stremio-ncore-addon_addon-data:/addon busybox chown -R 0:0 /addon
   sudo chown -R 0:0 <DOWNLOADS_HOST_DIR>
   git checkout "$(cat ../sna-before-upgrade.txt)"
   docker compose up -d --build
   ```

   The TS image reads the same database, because goose leaves Drizzle's migration table
   alone. This holds until the Go server applies its first new goose migration (see
   Database).
