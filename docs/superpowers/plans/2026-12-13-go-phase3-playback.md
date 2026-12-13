# Go Server Phase 3 (Playback) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Go server plays streams the way the TS server does — local torrents streamed with HTTP range requests while seeding, or TorBox redirects — and runs the torrent admin API, the hit-and-run cleanup job and the HTTPS listener.

**Architecture:** A `torrentengine` package wraps `anacrolix/torrent` (one client per process, file storage laid out like WebTorrent's, piece completion persisted in the existing `torrents.bitfield` column in WebTorrent's bitfield format). A `torrentstore` package owns the torrent rows, the engine and nCore lookups. The play route and the torrent admin routes sit on top; TorBox gets its own store; a cron scheduler and an HTTPS server with local-ip certificates complete the server. Four layers, each its own stacked PR on `go-rewrite`.

**Tech Stack:** Go 1.27.5, chi v5, `github.com/anacrolix/torrent` (+ `storage`, `metainfo`), `github.com/robfig/cron/v3`, net/http + crypto/tls.

**Spec:** Planning doc "Go server rewrite plan" (https://claude.ai/artifact/VYdYZE2AQtSawiBCAXJzax), Phase 3. The TS sources named in each task are the behavioural spec; when this plan and the TS code disagree on a status, message, header or JSON shape, the TS code wins — except where a Global Constraint names a deliberate difference.

## Global Constraints

- Go work lives in `src/server-go` (module `github.com/Whide1/stremio-ncore-addon/src/server-go`, `go 1.27.5`). Do not modify `src/server` or `src/client`.
- Reuse earlier packages: `httpx` (Error, Internal, Handle, WriteJSON, DecodeJSON, PathParam), `auth`, `config` (Store, RequireConfigured, From, KeyValidator), `user`, `db`/`dbtest`, `fetch` (TorrentFetcher, RedactURL), `torrentfile`, `ncore` (Client: TorrentURLByID, SeedRequiredInfoHashes; Torrents *fetch.TorrentFetcher), `torbox.Client`, `media`, `stream`.
- One shared `ncore.Client` and its `Torrents` fetcher for the whole process (batching and caching depend on it). One `torrentengine.Engine` per process.
- Never log or return the nCore password/cookies, download passkeys (torrent announce URLs carry them too), user API tokens or the TorBox key. anacrolix logs go to slog at Warn and above through a handler that replaces every `http(s)://…` URL with `fetch.RedactURL(url)`. TorBox `requestdl` puts the key in the query string: never log that URL.
- Downloads live in `<ADDON_DIR>/downloads` (`env.DownloadsDir`) with WebTorrent's layout: `<downloads>/<torrent name>/<file path>` for multi-file torrents, `<downloads>/<file name>` for single-file ones. No part files, no renames (`UsePartFiles: false`), mmap disabled.
- `torrents.bitfield` format (WebTorrent `bitfield` package): bit for piece `i` is byte `i>>3`, mask `0x80 >> (i&7)`; length `ceil(pieces/8)`; an empty blob means nothing verified. Existing rows written by the TS server must resume without re-verification.
- Env values used here (already parsed in `internal/env`): `TORRENT_PORT` (default 6881), `UTP_ENABLED` (default false), `PRELOAD_TORRENT_THRESHOLD` (0.9), `PRELOAD_TORRENT_FILE_THRESHOLD` (0.2), `HTTPS_PORT` (3443), `LOCAL_IP_HOSTNAME`, `LOCAL_IP_KEYS_URL`.
- Deliberate differences from TS (document them in the README parity notes): the cleanup job is also scheduled at startup (TS only schedules after a config save); cron expressions are validated as exactly 5 fields with no `@` descriptors (matches TS `isValidCron`); an HTTPS handshake for a hostname that is not the local-ip host fails immediately (TS never answers the SNI callback).
- Each layer ends on its own stacked branch: `phase3/1-engine` on `go-rewrite`, `phase3/2-playback`, `phase3/3-torbox`, `phase3/4-ops`.

## Review Focus

1. Concurrent GETs for the same not-yet-added torrent (Stremio opens several range requests at once): the torrent is downloaded from nCore and added exactly once, and every request streams. (Task 3)
2. A torrent row whose files were deleted from disk but whose bitfield says complete: playback must not serve zeros or hang forever — the engine re-verifies on read failure or the request fails with an error. (Task 2)
3. A Range beyond the file size, a multi-range header, or no Range header at all: 416 with `Content-Range: bytes */<size>`, first range served, and 206 from byte 0 respectively — exactly like TS. (Task 4)
4. The client disconnects mid-stream: the reader is closed, no goroutine leaks, the torrent keeps seeding. (Task 4)
5. The cleanup job runs while a user is streaming a torrent viewed within the last 2 hours: that torrent is not deleted. (Tasks 3, 8)

---

## File Structure

```
src/server-go/internal/
  torrentengine/     anacrolix client wrapper, bitfield completion, preload, log redaction
    engine.go  completion.go  bitfield.go  preload.go  logging.go  engine_test.go  bitfield_test.go
  torrentstore/      torrent rows + engine + nCore: add/get/delete/stats/unnecessary/load
    store.go  stats.go  cleanup.go  store_test.go
  playback/          play route (local + TorBox), torrent admin routes, mime table, range parsing
    play.go  rangeheader.go  mime.go  admin.go  play_test.go  admin_test.go
  torboxstore/       TorBox mapping table + ensureTorrent + stats
    store.go  store_test.go
  static/            embedded copies of the two public files the server must serve
    static.go  static_test.go  torbox-downloading.mp4  stremio-ncore-addon-logo-rounded.png
  scheduler/         hit-and-run cleanup cron + TorBox seed-limit job
    scheduler.go  scheduler_test.go
  tlsserver/         HTTPS listener with local-ip certificates
    tlsserver.go  tlsserver_test.go
  torbox/            + CreateTorrent, GetTorrent, FindTorrentByHash, ListTorrents, DownloadLink   (modify)
  config/            cron validation tightened                                                    (modify)
src/server-go/main.go, router.go, Dockerfile, README.md                                           (modify)
```

---

## Layer 1: `phase3/1-engine`

### Task 0: Fix the CI formatting check (`pnpm fmt:check`)

CI's `oxfmt --check` fails on the Go test fixtures and plan documents added in Phases 1–2:
- Syntax errors on the copied nCore HTML pages in `src/server-go/internal/ncore/testdata/*.html` (`unexpected end tag </body>`). The same files are already excluded on the TS side through `'**/mocks/**'`.
- Unformatted files: `docs/superpowers/plans/2026-12-13-go-phase{1-foundations,2-search,3-playback}.md`, `src/server-go/internal/db/testdata/gen-drizzle-fixture.mts`, `src/server-go/internal/torrentfile/testdata/gen-golden.mts`, `src/server-go/internal/videoname/testdata/gen-golden.mts`, `src/server-go/internal/videoname/testdata/golden.json`.

**Files:**
- Modify: `oxfmt.config.ts` (repo root), the three plan documents

**Steps:**
- [ ] **Step 1:** From the repo root (node: `~/.nvm/versions/node/v24.24.0/bin`), run `pnpm fmt:check` and confirm it fails as above.
- [ ] **Step 2:** In `oxfmt.config.ts` add `'**/testdata/**'` to `ignorePatterns`, next to `'**/mocks/**'`. Golden files are generated by scripts and must stay byte-identical to what the scripts write, and the HTML fixtures are copies of real nCore pages. The generator scripts sit in the same folders and are covered too.
- [ ] **Step 3:** Run `pnpm exec oxfmt docs/superpowers/plans/` to format the plan documents. Check `git diff` changes only whitespace and markdown layout, never the wording.
- [ ] **Step 4:** `pnpm fmt:check` and `pnpm lint:check` both pass. Also run `go test ./...` in `src/server-go` to confirm the golden tests are untouched.
- [ ] **Step 5: Commit** `chore: exclude Go testdata from oxfmt and format plan docs`.

### Task 1: WebTorrent-compatible bitfield and piece completion

**Files:**
- Create: `internal/torrentengine/bitfield.go`, `completion.go`, `bitfield_test.go`
- Spec: WebTorrent stores `torrent.bitfield.buffer` (npm `bitfield`) on every `verified` event (src/server/app/torrent/torrent.store.ts `onVerified`)

**Interfaces:**
- Produces:
  - `type Bitfield []byte`; `func NewBitfield(pieces int) Bitfield`; `func (b Bitfield) Get(i int) bool` (out of range → false); `func (b *Bitfield) Set(i int, v bool)` (grows as needed); `func (b Bitfield) Count() int`.
  - `type Completion struct` implementing `storage.PieceCompletion` (`Get(metainfo.PieceKey) (storage.Completion, error)`, `Set(metainfo.PieceKey, bool) error`, `Close() error`), concurrency-safe, holding one `Bitfield` per info hash.
  - `func NewCompletion(onChange func(infoHash string, bf Bitfield)) *Completion` — `onChange` receives a copy after every `Set` that changes a bit.
  - `func (c *Completion) Load(infoHash string, bf Bitfield)` — seeds state for a torrent before it is added.
  - `Get` for an unknown torrent or piece returns `Completion{Ok: true, Complete: false}`.

- [ ] **Step 1: Write failing tests:** `TestBitfieldLayout` (set pieces 0, 7, 8, 15 in a 16-piece field → bytes `0x81 0x81`; `NewBitfield(9)` has length 2), `TestBitfieldFromWebTorrentBytes` (bytes `0xA0` → pieces 0 and 2 set, 1 and 3 unset), `TestCompletionLoadGetSet` (load, read, set, onChange called once per real change with the new bytes; setting an already-set bit does not call it), `TestCompletionConcurrent` (100 goroutines setting different pieces, run with `-race`).
- [ ] **Step 2:** `go test ./internal/torrentengine/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/torrentengine/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add WebTorrent-compatible piece completion`.

### Task 2: Torrent engine

**Files:**
- Create: `internal/torrentengine/engine.go`, `preload.go`, `logging.go`, `engine_test.go`
- Spec: `src/server/app/torrent/torrent.client.ts` (add with `deselect`, `storeCacheSlots: 0`, existing bitfield; preload listeners), `src/server/app/torrent/torrent.store.ts` (`mapWebtorrentToResponse`)

**Interfaces:**
- Consumes: Task 1.
- Produces:
  - `type Config struct { DownloadsDir string; ListenPort int; UTP bool; PreloadTorrent, PreloadFile float64; OnBitfield func(infoHash string, bf Bitfield) }`.
  - `func New(cfg Config) (*Engine, error)` — anacrolix client with `Seed: true`, `DisableUTP: !UTP`, `ListenPort`, file storage per Global Constraints using Task 1's `Completion`, `Slogger` = redacting Warn+ handler.
  - `func (e *Engine) Add(ctx context.Context, torrentFile []byte, bf Bitfield) (*Torrent, error)` — waits for info (from the metainfo, so immediate); no data is requested until something reads; idempotent for the same info hash; starts the preload watcher.
  - `func (e *Engine) Get(infoHash string) (*Torrent, bool)`, `func (e *Engine) List() []*Torrent`, `func (e *Engine) Drop(infoHash string)`, `func (e *Engine) Close() error`.
  - `type Torrent struct` with `InfoHash() string`, `Name() string`, `Length() int64`, `BytesCompleted() int64`, `Progress() float64` (0–1), `Files() []File`.
  - `type File struct` with `Name() string`, `Path() string` (torrent-name-prefixed like `torrentfile.File.Path`), `Length() int64`, `Progress() float64`, `NewReader(ctx context.Context) io.ReadSeekCloser` (responsive reader with read-ahead, priority set while open).
  - Preload: every 2 s while a torrent is active — `Progress() >= PreloadTorrent` → download the whole torrent and stop watching; else any file with `Progress() >= PreloadFile` → download that whole file (once).
  - Bitfield persistence: `Completion` changes call `Config.OnBitfield`, debounced per torrent to at most once per 2 s, with a final flush on `Close`.

- [ ] **Step 1: Write failing tests** (no internet: two engines on 127.0.0.1, DHT off, no trackers; build a small multi-file torrent in `t.TempDir()` with `metainfo` helpers; add the seeder's address to the leecher with `AddPeers`):
  - `TestStreamFromPeer`: leecher `Add`s with an empty bitfield, opens the second file's reader, `Seek`s to the middle, reads 64 KiB → bytes equal the source; files appear under `<downloads>/<name>/…`.
  - `TestResumeFromBitfield`: seeder engine created with the full bitfield (via `Config` + `Add(…, fullBitfield)`) over pre-written files serves data without a verification pass (assert it serves before any `OnBitfield` call).
  - `TestOnBitfieldPersists`: after the leecher reads a whole file, `OnBitfield` was called with a bitfield whose set bits cover that file's pieces.
  - `TestPreloadFileThreshold`: with `PreloadFile: 0.2`, reading the first 30 % of a file leads to the whole file completing without further reads (wait ≤ 10 s).
  - `TestMissingFilesWithFullBitfield`: data files removed but full bitfield loaded → reading returns an error or correct data within 10 s; never zero bytes presented as data.
  - `TestLogRedaction`: the slog handler turns `failed announce to https://tracker.example/announce.php?passkey=SECRET` into text without `SECRET`.
- [ ] **Step 2:** `go test ./internal/torrentengine/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/torrentengine/` → PASS (keep the package under ~30 s).
- [ ] **Step 5: Commit** `feat(server-go): add anacrolix torrent engine`.

### Task 3: Torrent store

**Files:**
- Create: `internal/torrentstore/store.go`, `stats.go`, `cleanup.go`, `store_test.go`
- Spec: `src/server/app/torrent/torrent.store.ts`, `torrent.utils.ts` (`getOrAddTorrent`, `getTorrentFileSizes`), `torrent.db.utils.ts`, `torrent.types.ts`, `src/server/utils/files.ts` (`getHighestCommonDir`), and the TS tests `src/server/app/torrent/tests/torrent.store.test.ts`, `torrent.utils.test.ts`

**Interfaces:**
- Consumes: `torrentengine.Engine`, `ncore.Client` (`TorrentURLByID`, `SeedRequiredInfoHashes`, `Torrents.Download`), `torrentfile.Parse`, `media.Type`.
- Produces:
  - `type Store struct { DB *sql.DB; Engine *torrentengine.Engine; Ncore NcoreSource; DownloadsDir string; Now func() time.Time }` with `type NcoreSource interface { TorrentURLByID(ctx, id string) (string, error); SeedRequiredInfoHashes(ctx) ([]string, error); Download(ctx, url string) ([]byte, *torrentfile.Details, error) }` (wire `Download` to `ncore.Client.Torrents.Download`).
  - `func (s *Store) GetOrAdd(ctx, userID int64, imdbID string, t media.Type, sourceID, infoHash string) (*torrentengine.Torrent, error)` — existing torrent → upsert the user view and return; else add exactly once across concurrent callers (singleflight keyed by info hash): nCore URL → download → insert `torrents` row (bitfield empty) + user view in one transaction → `Engine.Add`.
  - `func (s *Store) FileSizes(ctx, infoHash, sourceID string) (map[string]int64, error)` — from the engine if present, else by downloading and parsing the torrent (no row, no engine add).
  - `func (s *Store) RecordView(ctx, userID int64, infoHash string) error` — `users_torrents` upsert: insert, or on conflict set `updated_at = unixepoch('subsec')*1000`.
  - `func (s *Store) LoadExisting(ctx) error` — add every row to the engine with its stored bitfield; log and skip failures.
  - `func (s *Store) SaveBitfield(infoHash string, bf torrentengine.Bitfield)` — for `Config.OnBitfield`.
  - `func (s *Store) Delete(ctx, infoHash string) error` — remove `<downloads>/<highest common dir of the torrent's file paths>` recursively, drop from the engine, delete the row; error message `Failed to delete torrent: "<infoHash>"` as a 500 `httpx.Internal`.
  - `type Viewer struct { UserID int64 "userId"; Username string "username"; FirstWatchedAt int64 "firstWatchedAt"; LastWatchedAt int64 "lastWatchedAt" }` (ms timestamps as stored).
  - `type FileSummary struct { Name, Path string; Size int64; Progress float64 }`, `type Summary struct { InfoHash, Name string; Progress float64; Size, Downloaded int64; Path string; Files []FileSummary; Viewers []Viewer; Source string "source,omitempty" }` with JSON names `infoHash, name, progress, size, downloaded, path, files[{name,path,size,progress}], viewers, source`.
  - `func (s *Store) Stats(ctx) ([]Summary, error)` — rows ordered by `min(users_torrents.created_at) DESC`, viewers ordered by `updated_at DESC` (`[]` when none), only torrents present in the engine; `Path` = `DownloadsDir`.
  - `type Unnecessary struct { InfoHash string "infoHash"; Name string "name" }`, `func (s *Store) Unnecessary(ctx) ([]Unnecessary, error)` — rows whose latest view is null or ≤ now − 2 h, minus nCore seed-required hashes.
  - `type DeleteResult struct { Deleted []Unnecessary "deleted"; Failed []DeleteFailure "failed" }`, `type DeleteFailure struct { Torrent Unnecessary "torrent"; Error struct{ Message string "message" } "error" }`, `func (s *Store) DeleteUnnecessary(ctx) (DeleteResult, error)`.

- [ ] **Step 1: Write failing tests** (fake `NcoreSource`, real engine on temp dirs, `dbtest.Memory`/`Fixture`, the testdata torrents from `internal/torrentfile/testdata`): port every case in `torrent.store.test.ts` and `torrent.utils.test.ts` that applies, plus `TestGetOrAddConcurrent` (20 goroutines, fake download counts → exactly 1 download, 1 row, 1 engine add, 20 successes), `TestRecordViewUpsert` (second call bumps `updated_at`, keeps `created_at`), `TestStatsShape` (JSON keys exactly as above, viewers `[]` not null), `TestUnnecessaryRespectsRecentViews` (viewed 1 h ago → kept; 3 h ago → listed; seed-required → kept), `TestDeleteRemovesFiles` (files under the common dir removed, row gone, engine dropped), `TestLoadExistingUsesBitfield` (row written with the TS bitfield format resumes without verification), `TestFileSizesWithoutAdding`.
- [ ] **Step 2:** `go test ./internal/torrentstore/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/torrentstore/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add torrent store`.

**Layer 1 done:** stack branch `phase3/1-engine` on `go-rewrite` and open its PR.

---

## Layer 2: `phase3/2-playback`

### Task 4: Play route (local mode)

**Files:**
- Create: `internal/playback/play.go`, `rangeheader.go`, `mime.go`, `play_test.go`
- Spec: `src/server/app/stream/stream.routes.ts` (`GET /auth/:token/stream` and HEAD), `stream.schema.ts` (`playStreamParamsSchema`), `src/server/utils/parse-range-header.ts` (uses npm `range-parser` with `combine`), `hono/utils/mime` for content types, test `src/server/app/stream/tests/stream.routes.test.ts` (HEAD and GET cases)

**Interfaces:**
- Consumes: `torrentstore.Store` (GetOrAdd, FileSizes), `config.Store.RequireConfigured`, `auth.RequireURLToken`, `auth.UserFrom`, `httpx.PathParam`.
- Produces:
  - `func ParseRange(header string, size int64) (start, end int64, err error)` — empty header = `bytes=0-`; port `range-parser` semantics with `combine: true` and take the first combined range; malformed → `*httpx.Error` 416; unsatisfiable → 416; both with body `Malformed range header` / `Unsatisfiable range header` / `No valid ranges found in range header` and header `Content-Range: bytes */<size>` (return a typed error the handler renders).
  - `func ContentType(path string) string` — Hono's mime mapping for the extension (copy the entries from `node_modules/hono/dist/utils/mime.js` for every extension in `media.IsSupported` plus `iso`, `srt`, `sub`), else `application/octet-stream`.
  - `type PlayDeps struct { Auth *auth.Auth; Config *config.Store; Torrents *torrentstore.Store }` (Task 7 adds a TorBox field), `func Routes(d PlayDeps) func(chi.Router)` registering `GET` and `HEAD /auth/{token}/stream` under `/api`, guards in TS order `RequireConfigured(500)` → `RequireURLToken(false)`, query validation per `playStreamParamsSchema` (plain-text 400s).
  - HEAD: `FileSizes` → 200 empty body with `Content-Length` and `Content-Type`; unknown file → 404 text `Could not find requested file "<path>" in torrent "unknown" (<infoHash>)`. HEAD never adds a torrent.
  - GET (local mode): `GetOrAdd` → file by exact path → 404 text `Could not find requested file "<path>" in torrent "<name>" (<infoHash>)` → `ParseRange` → **206** always, headers `Content-Range: bytes <start>-<end>/<size>`, `Content-Length`, `Content-Type`, `Accept-Ranges: bytes`, body = reader from `start`, exactly `end-start+1` bytes; reader closed when the request ends.

- [ ] **Step 1: Write failing tests:** `TestParseRange` table (no header; `bytes=0-`; `bytes=100-199`; `bytes=-500`; `bytes=500-`; `bytes=0-0,5-9` combined; `bytes=5000-` on size 1000 → 416; `bytes=abc` → 416 malformed; `items=0-1` → 416), compare against `range-parser` by generating a golden with a `.mts` script (`internal/playback/testdata/gen-range-golden.mts`); `TestContentType` (mkv, mp4, avi, iso, unknown); HEAD and GET route cases from `stream.routes.test.ts` (HEAD doesn't add, GET adds once for concurrent requests), `TestGetStreamsRange` (fake store returning an engine torrent from a local seeder as in Task 2, `Range: bytes=100-199` → 206, 100 bytes, correct headers), `TestClientDisconnectClosesReader` (cancel mid-body → reader `Close` called, no goroutine left after 1 s via `runtime.NumGoroutine` delta ≤ 2).
- [ ] **Step 2:** `go test ./internal/playback/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/playback/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): stream local torrents with range requests`.

### Task 5: Torrent admin routes and engine wiring

**Files:**
- Create: `internal/playback/admin.go`, `admin_test.go`
- Modify: `router.go`, `router_test.go`, `main.go`
- Spec: `src/server/app/torrent/torrent.routes.ts`, tests `src/server/app/torrent/tests/torrent.routes.test.ts`

**Interfaces:**
- Consumes: `torrentstore.Store`, Task 4 `Routes`.
- Produces:
  - `func AdminRoutes(a *auth.Auth, cfg *config.Store, s *torrentstore.Store) func(chi.Router)` (Task 7 adds a TorBox stats parameter) under `/api`, all `RequireSession(auth.AdminOnly)`: `GET /torrents` (local: `Stats`), `GET /torrents/unnecessary` (local: `Unnecessary`; TorBox target: `[]`), `DELETE /torrents/unnecessary` (`DeleteUnnecessary`, failures carry `{message}`), `DELETE /torrents/{infoHash}` (`Delete` → `{"message":"Successfully deleted torrent."}`).
  - `main.go`: build the engine from env (`Config.OnBitfield = store.SaveBitfield`), `store.LoadExisting` in the background after startup, close the engine on shutdown after the HTTP server stops; `Deps` gains `Torrents *torrentstore.Store`.

- [ ] **Step 1: Write failing tests:** every case in `torrent.routes.test.ts`, 403 for non-admin, `TestTorrentsJSONShape` through `newRouter`.
- [ ] **Step 2:** `go test ./internal/playback/ .` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** `go test -race ./...` → PASS; start the binary with a temp `ADDON_DIR` and `TORRENT_PORT=0` → `GET /api/health` 200, shutdown within 10 s.
- [ ] **Step 5: Commit** `feat(server-go): add torrent admin routes and start the engine`.

**Layer 2 done:** stack `phase3/2-playback`.

---

## Layer 3: `phase3/3-torbox`

### Task 6: TorBox torrent operations

**Files:**
- Modify: `internal/torbox/torbox.go`, `torbox_test.go`
- Spec: `src/server/app/torbox/torbox.service.ts` (`createTorrent`, `getTorrent`, `findTorrentByHash`, `listTorrents`, `getDownloadLink`, `mapTorrent`), `torbox.types.ts`, tests `src/server/app/torbox/tests/torbox.service.test.ts`

**Interfaces:**
- Produces:
  - `type File struct { ID int64; Name, ShortName string; Size int64 }`, `type Torrent struct { ID int64; Hash, Name string; DownloadFinished bool; Progress float64; DownloadState string; Files []File }` (`mapTorrent`: hash lowercased, `download_state` default `unknown`, progress default 0, files null → empty).
  - `CreateTorrent(ctx, key string, torrentFile []byte, name string) (id int64, hash string, err error)` — multipart `POST /v1/api/torrents/createtorrent` with `file` (`<name>.torrent`), `name`, `seed=2`, `allow_zip=false`; 30 s timeout; action `add torrent "<name>"`; null data → 502 `TorBox failed to add torrent "<name>"`.
  - `GetTorrent(ctx, key string, id int64) (*Torrent, error)` — `GET /v1/api/torrents/mylist?id=<id>&bypass_cache=true`; not-found codes or null → nil.
  - `ListTorrents(ctx, key) ([]Torrent, error)` (bypass cache), `FindTorrentByHash(ctx, key, hash string) (*Torrent, error)`.
  - `DownloadLink(ctx, key string, torrentID, fileID int64, userIP string) (string, error)` — `GET /v1/api/torrents/requestdl?token=<key>&torrent_id=…&file_id=…[&user_ip=…]`; empty data → 502 `TorBox failed to create a download link`. The URL with the key is never logged or put in an error.

- [ ] **Step 1: Write failing tests** with `httptest.Server`: port every applicable case in `torbox.service.test.ts`; multipart field names and values; `requestdl` error text never contains the key.
- [ ] **Step 2:** `go test ./internal/torbox/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/torbox/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add TorBox torrent operations`.

### Task 7: TorBox store, TorBox playback and static files

**Files:**
- Create: `internal/torboxstore/store.go`, `store_test.go`, `internal/static/static.go`, `static_test.go`, `internal/static/torbox-downloading.mp4`, `internal/static/stremio-ncore-addon-logo-rounded.png` (byte copies of `src/client/public/*`)
- Modify: `internal/playback/play.go`, `admin.go`, tests, `router.go`, `main.go`
- Spec: `src/server/app/torbox/torbox.store.ts`, `torbox.utils.ts`, `torbox.constants.ts`, stream route TorBox branch in `stream.routes.ts`, tests `src/server/app/torbox/tests/torbox.store.test.ts`, `torbox.utils.test.ts`, and the TorBox cases in `stream.routes.test.ts`

**Interfaces:**
- Produces:
  - `torboxstore.Store{ DB *sql.DB; Torbox *torbox.Client; Config *config.Store; Ncore torrentstore.NcoreSource }` with `Ensure(ctx, infoHash, sourceID string) (*torbox.Torrent, error)` (singleflight per hash; mapping row → `GetTorrent`; gone → re-upload; upload = nCore URL → download → `CreateTorrent`; error message matching `/exist|duplicate/i` → `FindTorrentByHash`; upsert mapping; re-read or 502 `TorBox torrent <id> for <hash> could not be found`), `Stats(ctx) ([]torrentstore.Summary, error)` (per `getStoreStats`, `source: "torbox"`, `viewers: []`), `APIKey(ctx) (string, error)` (missing → 500 `TorBox is selected but no API key is configured.`).
  - In `playback`: `type TorboxPlayer interface { Ensure(ctx, infoHash, sourceID string) (*torbox.Torrent, error); APIKey(ctx) (string, error) }` and `type TorboxStats interface { Stats(ctx) ([]torrentstore.Summary, error) }`, both satisfied by `*torboxstore.Store`; `PlayDeps` gains `Torbox TorboxPlayer` and `TorboxClient *torbox.Client`, `AdminRoutes` gains a `tb TorboxStats` parameter; `FindFile(files []torbox.File, filePath string, size int64) *torbox.File` per `findTorboxFile`; `ClientIP(r *http.Request) string` (first `X-Forwarded-For` entry, else `RemoteAddr` host).
  - TorBox GET branch (target `torbox`): record view → `Ensure` → state matching `^(failed|error)` (case-insensitive) → 502 `TorBox could not download "<name>": <state>` → not finished → 302 to `<RequestBase>/torbox-downloading.mp4` → file not found → 404 (TS message) → `DownloadLink` → 302 to it.
  - `static.Routes() func(chi.Router)` serving `GET /torbox-downloading.mp4` (`video/mp4`, Range support via `http.ServeContent`) and `GET /stremio-ncore-addon-logo-rounded.png` at the root.
  - `AdminRoutes`: TorBox target → `GET /torrents` uses `torboxstore.Stats`.

- [ ] **Step 1: Write failing tests:** port the TS store/utils cases and the six TorBox route cases (`redirects to TorBox CDN when download finished`, `redirects to placeholder while downloading`, `returns 502 when the TorBox download failed`, `returns 404 when no TorBox file matches`, `records the user view in torbox mode`, `never exposes the key`, `HEAD does not upload to TorBox`); `TestEnsureConcurrent` (one upload for 10 callers); `TestStaticFilesMatchClient` (embedded bytes equal `../../../client/public/<file>`); static route serves 206 for a Range.
- [ ] **Step 2:** `go test ./internal/torboxstore/ ./internal/playback/ ./internal/static/` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): play through TorBox and serve placeholder assets`.

**Layer 3 done:** stack `phase3/3-torbox`.

---

## Layer 4: `phase3/4-ops`

### Task 8: Cleanup scheduler

**Files:**
- Create: `internal/scheduler/scheduler.go`, `scheduler_test.go`
- Modify: `internal/config/config.go` (cron validation), `config_test.go`, `main.go`, `router.go`
- Spec: `src/server/app/config/config.schedule.ts`, `config.routes.ts` (reschedule after POST/PUT), `src/server/schemas/config.schema.ts` (`isValidCron` from `cron-validator`, default options), test `src/server/app/config/tests/config.schedule.test.ts`

**Interfaces:**
- Produces:
  - Cron validation: exactly 5 space-separated fields, standard ranges and syntax (`*`, `,`, `-`, `/`, names `JAN-DEC`/`SUN-SAT` as `cron-validator` allows), no `@` descriptors, no seconds — generate a golden table from `cron-validator`'s `isValidCron` with a `.mts` script (`internal/config/testdata/gen-cron-golden.mts`) over ~60 expressions and test against it.
  - `type Scheduler struct`, `func New(job func(context.Context)) *Scheduler`, `func (s *Scheduler) Apply(c *config.Config)` (nil → no change; disabled → stop; enabled → (re)schedule with `c.DeleteAfterHitnrunCron` in `time.Local`), `func (s *Scheduler) Stop()`; never runs two jobs at once (skip if still running).
  - Wiring: `config.Routes(..., onChange)` gets `sched.Apply`; at startup `sched.Apply(store.Get())`; the job calls `torrentstore.Store.DeleteUnnecessary` and logs each deletion/failure; `Stop` on shutdown.

- [ ] **Step 1: Write failing tests:** cron golden; `TestApplyEnabledRuns` (injectable cron runner or a `@every`-free spec with a fake clock — use robfig's `cron.WithParser` + manual `Entry` inspection to assert next run, and a test hook that triggers the job), `TestApplyDisabledStops`, `TestReapplyReplaces`, `TestNoOverlap`, `TestStartupSchedule` (main wiring via `newRouter`/a small exported start helper).
- [ ] **Step 2:** `go test ./internal/scheduler/ ./internal/config/` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): schedule hit-and-run cleanup`.

### Task 8b: TorBox seeding limit (user request)

The user wants TorBox to seed every torrent the addon adds for 10 days, then stop. TorBox has no per-torrent or account setting for a seeding duration; it has `seed=2` (always seed) on create, which the addon already sends, and a `stop_seeding` control operation. The addon enforces the limit itself. This is new behaviour; the TS server has no equivalent.

**Files:**
- Modify: `internal/env/env.go` (+ test), `internal/torbox/torbox.go` (+ test), `internal/torboxstore/store.go` (+ test), `main.go`, `README.md`

**Interfaces:**
- Consumes: `torbox.Client.ListTorrents`, `torboxstore.Store`, `scheduler` package from Task 8.
- Produces:
  - Env `TORBOX_SEED_DAYS` (integer ≥ 0, default `10`; `0` disables the limit) → `Env.TorboxSeedDays int`.
  - `func (c *Client) StopSeeding(ctx, key string, torrentID int64) error` — `POST /v1/api/torrents/controltorrent` JSON `{"torrent_id": <id>, "operation": "stop_seeding"}`; action `stop seeding torrent <id>` in error messages; key only in the Authorization header.
  - `torbox.Torrent` gains `Seeding bool` (true while TorBox reports it uploading/seeding — check the real `download_state` values in TorBox's API docs, e.g. `uploading`, `seeding`, and the `active` flag) and `FinishedAt *time.Time` if the mylist response carries a completion timestamp (e.g. `cached_at`/`updated_at` — use only a field that clearly means "download finished"; otherwise nil).
  - `func (s *torboxstore.Store) EnforceSeedLimit(ctx context.Context, days int, now time.Time) (stopped []string, err error)` — if the target is not `torbox`, there is no key, or `days == 0`: do nothing. Otherwise one `ListTorrents` call; for each torrent whose hash is in `torbox_torrents` and is `Seeding`, with age measured from `FinishedAt` when known else the mapping's `created_at`, older than `days*24h` → `StopSeeding`; log each stop (name + id, never the key); one failure does not stop the rest (collect, log, return a joined error).
  - Scheduling: run once at startup (after 1 min) and then every 24 h via the Task 8 scheduler package (a separate entry from the cleanup cron); stopped on shutdown.

- [ ] **Step 1: Write failing tests:** env default 10, `0` accepted, negative rejected; `StopSeeding` request shape via `httptest`; `EnforceSeedLimit` with a fake TorBox: torrent added 11 days ago and seeding → stopped; 9 days → kept; not in the mapping table → never touched; already not seeding → no call; `FinishedAt` 9 days ago but mapping 11 days ago → kept; local target → no API calls; one `StopSeeding` failure → the others still stopped and an error returned.
- [ ] **Step 2:** `go test ./internal/env/ ./internal/torbox/ ./internal/torboxstore/` → FAIL.
- [ ] **Step 3:** Implement and wire; README documents `TORBOX_SEED_DAYS` and that TorBox may stop earlier if the plan's own limit is shorter.
- [ ] **Step 4:** `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): stop TorBox seeding after TORBOX_SEED_DAYS`.

### Task 9: HTTPS listener, graceful shutdown, Docker

**Files:**
- Create: `internal/tlsserver/tlsserver.go`, `tlsserver_test.go`
- Modify: `main.go`, `Dockerfile`, `README.md`
- Spec: `src/server/app/https/https.service.ts`, `https.constants.ts`, `src/server/shutdown.ts`, test `src/server/app/https/tests/https.service.test.ts`

**Interfaces:**
- Produces:
  - `type Certs struct { Hostname, KeysURL string; HTTP *http.Client; Now func() time.Time }` with `GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error)` — SNI containing `Hostname` → keys from `KeysURL` (`{privkey, cert, chain, fullchain}`, cert = `cert + "\n" + chain`), cached 1 h counted from the fetch start, failed fetch → error (logged with the URL host only); other SNI → error.
  - `main.go`: HTTP and HTTPS servers with the same handler; on SIGINT/SIGTERM/SIGHUP/SIGQUIT: shut down both servers, stop the scheduler, close the engine (flushes bitfields), close the DB; whole sequence bounded by 10 s, exit code 1 if anything failed or timed out (per `shutdown.ts`).
  - Dockerfile: `EXPOSE 3000 3443 6881/tcp 6881/udp`; README: ports, the TS→Go volume handover, and the Phase 3 parity notes (startup cleanup schedule, 5-field cron, non-local-ip SNI fails).

- [ ] **Step 1: Write failing tests:** port `https.service.test.ts` cases; `TestCertsCacheOneHour` (fake clock: second call within 1 h → no fetch; after → fetch); `TestOtherSNIFails`; `TestHandshakeWithLocalIPCert` (self-signed cert served by a fake keys endpoint, real TLS handshake against a listener using `GetCertificate`).
- [ ] **Step 2:** `go test ./internal/tlsserver/` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** `go test -race ./...` → PASS; run the binary with temp `ADDON_DIR`, `curl -k --resolve 192-168-1-10.local-ip.medicmobile.org:<port>:127.0.0.1 https://…/api/health` is attempted (network may block the keys fetch — then assert a clean handshake error), send SIGTERM → exits within 10 s, code 0; `docker build` the image.
- [ ] **Step 5: Commit** `feat(server-go): add HTTPS listener and graceful shutdown`.

**Layer 4 done:** stack `phase3/4-ops`.

**Phase 3 gate (manual, needs Stremio and the user's consent before any real torrent download — downloading from nCore creates hit-and-run seeding obligations):** with the Go server in Docker on a copy of the data, play one movie and one episode in local mode (seeking works, torrent appears in `/api/torrents`, keeps seeding after playback) and one title in TorBox mode (placeholder while downloading, then the CDN redirect).
