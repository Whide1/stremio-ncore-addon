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
migration table is left untouched, so you could switch back to the TS server until the
first new goose migration was applied. Migration `00002_torbox_cleanup.sql` (TorBox
cleanup) is that migration: it adds columns to `torbox_torrents` and `configuration`, so
the first start of a server with it **ends the rollback to the TS image**. Keep a copy
of `addon/config/` before upgrading if you may want to go back. The migration has a
Down (it drops the new columns), but nothing runs it automatically. A database first
created by the Go server cannot be opened by the TS server.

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
- What TorBox answers for the list (which torrents are cached, which downloads are finished) is remembered in memory. For 1 minute it is used as it is, up to 10 minutes it is used while a refresh runs in the background, and after that the list waits for TorBox again. So the "cached" mark and the order can be slightly out of date. The exception is a torrent that TorBox was still downloading, or had in the queue, when somebody wanted to play it: until TorBox lists it as finished (for at most 24 hours), every list asks TorBox for the finished downloads, so it shows as ready as soon as it is. Those requests bypass TorBox's own cache. Playback always asks TorBox. The TS server asked on every list.
- Each stream list, nCore search and TorBox redirect writes one INFO line with timings in milliseconds (`Stream list`, `nCore search`, `TorBox playback`), to show where the time goes. They hold no URL, token, key or search text.

Phase 3 (playback, cleanup, HTTPS):

- The hit-and-run cleanup job is also scheduled at startup from the saved configuration. The TS server only schedules it after a configuration save.
- The hit-and-run page is validated: a non-2xx answer, or a page whose title is not nCore's `Seed kötelezett torrentek`, is an error (a login or maintenance page no longer reads as "nothing to seed"), and a row that owes seeding but has no numeric torrent ID is an error too, for the local and the TorBox cleanup. A missing time-spent cell counts as owing. The TS server parsed whatever came back.
- The cleanup job (and `GET /api/torrents/unnecessary`) skips a torrent that is being streamed, even when its latest view is older than 2 hours. A player keeps one range request open for a whole film, so the view recorded when it started can age out while it plays. Each torrent is also checked again just before it is deleted, so one viewed or opened after the list was made is skipped. The TS server only looks at the view times.
- Cron expressions must be exactly 5 fields with no `@` descriptors, like the TS `isValidCron`. A step too large for the cron library (for example `*/99999999999999999999`) passes validation as in TS, but the scheduler logs it and schedules nothing.
- An HTTPS handshake for a hostname that is not under `LOCAL_IP_HOSTNAME` (or with no SNI) fails immediately. The TS server never answers the SNI callback, so such handshakes hang.
- Local streaming reads in responsive mode, so the player may get bytes before their piece is verified. A piece that then fails its hash check is downloaded again. The TS server (WebTorrent) waits for verified pieces.
- Before uploading a torrent from nCore to TorBox, the info hash of the downloaded `.torrent` is compared with the requested one. When they differ (the `.torrent` was replaced on nCore), nothing is uploaded or mapped and the play fails. The TS server uploaded whatever it got.
- TorBox playback answers with the placeholder video while TorBox downloads, then with a 302 to the CDN link, as in TS. A torrent that TorBox queues because every slot is taken also gets the placeholder. It is stored with `torbox_id` 0, meaning that the real ID is not known yet, and is then looked up by info hash, among the active torrents and in the queue, until it has one. The TS server took a queued torrent for a failure (502), and every retry failed as well.
- One click uploads one torrent to TorBox. Some players request the next releases of the list by themselves when a film does not start. So once a user has requested a release of a title (the IMDb ID with season and episode), their requests for other releases of that title upload nothing while a request for the title is running and for 20 s after the last one ended, up to 5 minutes after the first one began. The other releases still play when they are on the TorBox account already, else they get the placeholder and record no view. After a wrong click, wait 20 s before choosing another release. The claims are kept in memory only. When the player gives up on the clicked release before TorBox has answered, the server finishes the click in the background (for at most 3 minutes; a shutdown ends it): it waits for the upload, stores the last played video, and has the torrent started if it was queued. It records no view of its own. The TS server uploaded every requested release.
- TorBox cleanup (new, TorBox target only). The addon records which TorBox torrents it added itself (`torbox_torrents.added_by_addon` 1; a torrent that was on the account already is only recorded, as 0, never touched), the last video played from each and when, and when nCore said its seeding was done. At startup, hourly, and when a play finds its torrent in the TorBox queue, a single run (runs never overlap; triggers during a run cause one more run) does the following, when the target is TorBox and "delete after hit'n'run" is on:
  - A row is about one copy of a torrent: the one with its TorBox ID. When the account has the same torrent under another ID, or in the queue although the row has an ID, somebody else added that copy, and the addon gives it up. The one exception is a row whose torrent was stopped to make room: a queue entry does not change it, so that the pause is not lost when the stopped copy turns up again, and the addon gives the entry up only once it is a torrent with an ID. Only a row without an ID (`torbox_id` 0, a queued torrent that TorBox has started since) takes the ID it finds, and its age counts from then. Such a row is dropped once two runs at least an hour apart found its torrent neither active nor queued, with no sighting, request or new upload in between, so a copy that somebody adds by hand after that is not taken for the addon's. The first of the two is kept in memory only.
  - Rows from before this version (`added_by_addon` 2) can also be of torrents that were on the account already: the old release wrote a row for those too. They are told apart, once, by TorBox's `created_at`, before the torrent is listed, stopped or deleted: more than 10 minutes older than the row, missing or unreadable means that it is not the addon's. A torrent that is not on the account is left undecided.
  - A torrent counts as past its hit'n'run only when the addon added it, TorBox has finished it, it was added at least 24 hours ago (fixed), and nCore's `hitnrun.php` lists it with `-` (no seeding owed). The age counts from the latest of the row's time and TorBox's `created_at` and `cached_at`; one of these that is present but unreadable means the torrent is kept. The page is read in both of its views (`showall=false` and `showall=true`, because only the second lists finished torrents), and owing in either wins. Not listed, listed with a time, or either view unreadable all mean it is kept.
  - A `-` is stored right away (`seed_done_at`), also when there is nothing to stop or delete yet, because the page drops old torrents. A run that is about to stop or delete a torrent reads the page again: when nCore now lists the torrent as owing, the stored answer is cleared and the torrent stays; when it is no longer listed, the stored answer counts. When the page cannot be read, that run stops and deletes no torrent, and only removes and starts queue entries. A run reads the page at most once, and not at all when every torrent has a stored answer and nothing is due.
  - nCore IDs that are not stored yet are found by comparing the info hashes of the page's torrents, the newest first and at most 30 per run. Each is fetched once per process; one that failed for another reason than "not found" is tried again by a later run, after those that have not failed. The details kept on disk (`cache/torrents/v1/`) answer first, and what is fetched is stored there, so a restart does not repeat the lookups.
  - A film (the last video has no season and episode) is deleted when nobody requested it for `filmKeepHours` (12). A series (a season and episode, or nothing stored) first stops seeding on TorBox (`stop_seeding`, once; when TorBox refuses, the torrent stays untouched), when `stopSeedingSeries` is on (true), and is deleted after `seriesKeepDays` (14) without a play. A play recorded between the decision and the step cancels a delete, but not a stop: a series is stopped even while it is being watched, which keeps its files. A new upload of the torrent in between cancels both. The last play is also kept with the torrent (`last_played_at`), so deleting a user does not make what they watch look unused.
  - An addon-added torrent still in the TorBox queue is removed after `queueKeepHours` (24) without a request.
  - A play that finds its torrent queued asks TorBox to start that entry (`controlqueued` "start"), whether or not the run freed a slot, and also when the cleanup is off or failed. A refusal is logged; the entry stays queued and is tried again on every later run, until it has started, left the queue (which counts only once the request is 5 minutes old, because TorBox's list can lag), or was not requested for `queueKeepHours`. Entries are started after the cleanup, or before it when a slot is already free, because the nCore lookups can take minutes. TorBox does not say how many slots there are, so that is known only after it has refused a start: a slot is free while fewer torrents are active than at that refusal. A start that TorBox may have carried out is sent once per run. One refused for want of a slot before the cleanup is tried once more after it, and up to 3 times, 5 seconds apart, when the cleanup freed a slot. The newest request goes first. Entries that nobody requested are never started. The requests (at most 100 torrents) are kept in memory only, and one torrent causes at most one run per minute.
  - When TorBox still refuses to start a clicked entry because every slot is taken, the addon stops seeding one of its own finished torrents, and tries the start up to 3 times, 5 seconds apart. This works whatever "delete after hit'n'run" says, but only while the download target is TorBox. If TorBox refuses the stop for a reason that can lie in that torrent, the next one is tried. One click stops one torrent at most.
    - A torrent past its hit'n'run (nCore shows `-`) is stopped before all others. Among those, or when there is none, the one with the most seeding time left on TorBox (`eta`) goes. When there is more than one torrent to choose from, the hit'n'run page is read for this, also when "delete after hit'n'run" is off. If that fails, or a torrent's nCore ID is not known, the last stored answer counts. A torrent younger than 24 hours is not newly marked as done.
    - The pause is stored before the stop is sent (`seed_paused_at`, `seed_paused_for`, `seed_paused_id`, migration `00003`), so a restart does not forget it. If another clicked torrent gets the slot, the pause is handed over to it, and another torrent may be stopped for the click that still waits. Uploading the paused torrent again ends the pause only when TorBox gives it another ID.
    - Every 2 minutes while something is paused, the addon looks whether the download has finished, failed or is gone, and then resumes the old torrent. After 24 hours it no longer waits for the download. A finished download seeds as well and keeps its slot, so TorBox can refuse the resume: it is then tried again once fewer torrents are active, or after an hour. Nothing is stopped to make room for a resume, and clicked entries go first. This job never asks nCore.
    - The pause ends when two looks in a row, at least 2 minutes apart, find the torrent active. Without a resume before, that counts only an hour after the stop, because a stop can show late. It also ends when TorBox has not listed the torrent for 7 days. An empty list does not count for that, but the list of another account does: a key of another account that stays for 7 days makes the addon forget the pause. A restart starts the 7 days again.
    - With another download target, paused torrents are still resumed as long as a TorBox API key is stored. Without a key the pause stays stored.
    - A series that the cleanup would stop again at once is not resumed. It stays paused until the cleanup deletes it, or nCore lists it as owing again.
  - `GET /api/torrents/unnecessary` and `DELETE /api/torrents/unnecessary` use the same rules in TorBox mode (the delete never stops seeding and works whatever the switch says; both fail when the hit'n'run page cannot be read), `DELETE /api/torrents/{infoHash}` removes one torrent or queue entry the addon added (404 otherwise, also for somebody else's copy), and `GET /api/torrents` lists them with `state` (`paused`: stopped to make room, to be resumed), `lastVideoId` and `lastPlayedAt`. A TorBox failure is a 502. In every doubtful case (error, missing data, unreadable date) nothing is changed. Every stop and delete is logged at INFO with the torrent name and the rule. The TS server had none of this.
  - The periods are the `torboxCleanup` object of the configuration (all required, validated: films 6 to 720 hours, queue 1 to 720 hours, series 1 to 365 days). Films have the higher minimum because the addon sees a film start, not that it is still playing.
  - Three cases remain in which a torrent added by hand can be taken for the addon's: a queued torrent of the addon that was removed by hand and added again by hand before two runs an hour apart missed it (the cleanup may be off, or the server down); an old row that the old release reused for a copy added by hand later, or within 10 minutes of the row; and a torrent added by hand that TorBox's lists missed at a play, when the answer to the upload that followed was lost. Such a torrent is still deleted, or stopped for good, only after nCore's `-`. It can be paused before that to make room for a clicked torrent, and is then resumed later; one that is still queued can be removed from the queue, before anything was downloaded.
- An upload counts as "already on the account" by TorBox's error code and text only, not by the torrent's name. When an upload fails without a clear refusal by TorBox (no answer, a gateway error, a 5xx, or a code for an error of TorBox's own), the torrent still counts as added by the addon, because TorBox may have taken it.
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
   alone. This only holds for a Go server older than migration `00002` (TorBox cleanup):
   the first start of a newer one changes the database, so after that, roll back with a
   copy of `addon/config/` taken before the upgrade (see Database).
