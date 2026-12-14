# Go Server Phase 2 (Search) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Go server answers Stremio's manifest and stream-list requests from nCore search results with the same streams, order and descriptions as the TS server, and serves `GET /api/config/issues`.

**Architecture:** Four layers, each its own package set and its own stacked PR on top of `go-rewrite`: (1) a Go port of the subset of `@ctrl/video-filename-parser` we use, checked against golden output produced by the JS library; (2) `.torrent` parsing plus an HTTP fetch stack (cache → retry → batch) for torrent downloads; (3) the nCore client (login, search, details, hit-and-run) and the nCore torrent model (searched file, language, resolution); (4) the stream and manifest routes, TorBox cache lookups and the config issues route.

**Tech Stack:** Go 1.27.5, chi v5, `github.com/dlclark/regexp2` (JS-style lookarounds), `github.com/anacrolix/torrent/metainfo`, `github.com/PuerkitoBio/goquery`, net/http.

**Spec:** Planning doc "Go server rewrite plan" (https://claude.ai/artifact/VYdYZE2AQtSawiBCAXJzax), Phase 2. The TS sources named in each task are the behavioural spec: when this plan and the TS code disagree on a status, message, ordering or string, the TS code wins.

## Global Constraints

- Go work lives in `src/server-go` (module `github.com/Whide1/stremio-ncore-addon/src/server-go`, `go 1.27.5`). Do not modify `src/server` or `src/client`.
- Reuse Phase 1 packages and conventions: `httpx.Error` / `httpx.Internal` / `httpx.Handle` / `httpx.WriteJSON`, `auth.Auth.RequireURLToken`, `config.Store`, `user.User`, `dbtest.Fixture` / `dbtest.Memory`. Validation failures are a plain-text 400; TS `AppError`/`HTTPException` messages are plain text; TS `c.json` bodies stay JSON.
- Never log or return the nCore password, nCore cookies, user API tokens or the TorBox key.
- nCore constants (from `src/server/app/ncore/ncore.constants.ts`): movie categories `xvid_hun,xvid,dvd_hun,dvd,dvd9_hun,dvd9,hd_hun,hd`; series categories `xvidser_hun,xvidser,dvdser_hun,dvdser,hdser_hun,hdser`; Hungarian categories are the seven `*_hun` ones; resolution labels `xvid`→`SD`, `dvd`→`DVD`, `dvd9`→`DVD9`, `hd`→`HD`.
- Torrent downloads: batch size 15, 200 ms delay between batches, 5 s timeout that starts at network dispatch and covers retries, 2 retries with 250 ms minimum and factor 2 on network errors and status 429/500/502/503/504 (honour `Retry-After`), GET only.
- HTTP cache: in memory (deliberate divergence from TS's SQLite cache file), 15 min TTL, GET/HEAD, 2xx responses only, keyed by method + URL. Used for nCore search pages, nCore details pages and torrent downloads.
- Stream URL query parameters are in this exact order: `type`, `imdbId`, `torrentSourceId`, `infoHash`, `filePath`, encoded like JS `URLSearchParams` (space as `+`, `/` as `%2F`). Do not use `url.Values.Encode` (it sorts keys).
- Golden data comes from the real JS libraries via `.mts` scripts run with `node --import tsx/esm` from the repo root (same pattern as `internal/db/testdata/gen-drizzle-fixture.mts`). Never hand-edit golden files.
- Each layer below ends on its own branch, stacked: `phase2/1-videoname` on `go-rewrite`, `phase2/2-torrent-fetch` on layer 1, `phase2/3-ncore` on layer 2, `phase2/4-streams` on layer 3.

## Review Focus

1. nCore answers with HTML instead of JSON (no results, logged out, maintenance): the stream list is empty, never a 500. (Task 6)
2. One torrent download fails or times out among many: the other torrents still become streams. (Tasks 4, 6)
3. Series requests: in a season pack the file for the requested episode is picked, a file whose own name is a full-season pack matches any episode of that season, sample files never match, and `series/tt123.json` without season/episode picks the biggest file. (Tasks 2, 5)
4. The request host equals the configured `remoteUrl` host versus the local address: stream URLs use the matching base. (Task 8)
5. nCore credentials are wrong: the stream list returns 500 text `Failed to get cookies from nCore`, and no password or cookie appears in the body or logs. (Tasks 6, 8)

---

## File Structure

```
src/server-go/internal/
  videoname/            port of @ctrl/video-filename-parser: resolution + season subset
    resolution.go  season.go  patterns.go  cleanup.go  videoname_test.go
    testdata/corpus.txt  testdata/golden.json  testdata/gen-golden.mts
  torrentfile/          .torrent parsing (info hash, name, files)
    torrentfile.go  torrentfile_test.go  testdata/*.torrent  testdata/golden.json  testdata/gen-golden.mts
  fetch/                HTTP transports + torrent fetcher
    cache.go  retry.go  batch.go  torrent.go  fetch_test.go
  media/                stream type + supported media extensions
    media.go  media_test.go
  ncore/                nCore client and torrent model
    client.go  search.go  details.go  torrent.go  ncore_test.go  testdata/*.html  testdata/*.json
  torbox/               + CheckCached, FinishedHashes          (modify)
  stream/               stream building + list route + Cinemeta
    order.go  describe.go  stream.go  cinemeta.go  routes.go  stream_test.go  routes_test.go
  manifest/             manifest routes
    manifest.go  manifest_test.go
  config/               + RequireConfigured middleware, issues route   (modify)
src/server-go/router.go, main.go, README.md                             (modify)
src/server-go/scripts/compare-streams.sh                                 parity check against the TS server
```

---

## Layer 1: `phase2/1-videoname`

### Task 1: Golden corpus and resolution parsing

**Files:**

- Create: `internal/videoname/testdata/corpus.txt`, `internal/videoname/testdata/gen-golden.mts`, `internal/videoname/testdata/golden.json`, `internal/videoname/resolution.go`, `internal/videoname/videoname_test.go`
- Spec: `node_modules/.pnpm/@ctrl+video-filename-parser@5.14.2/node_modules/@ctrl/video-filename-parser/dist/resolution.js`, `source.js`

**Interfaces:**

- Produces:
  - `type Resolution string` with `R2160P = "2160P"`, `R1080P = "1080P"`, `R720P = "720P"`, `R576P = "576P"`, `R540P = "540P"`, `R480P = "480P"`, `R360P = "360P"`.
  - `func ParseResolution(name string) (Resolution, bool)` — JS `parseResolution(name).resolution` (title patterns in order, then the DVD-source fallback to `480P`).
  - Golden record (one per corpus line): `{"name": string, "resolution": string|null, "season": null | {"seasons": int[], "episodeNumbers": int[], "fullSeason": bool}}`, where `season` is JS `filenameParse(name, true)` reduced to those three fields, or `null` when the result has no `seasons` key. Task 2 consumes the `season` field.

Corpus (`corpus.txt`, one file name per line, at least 300 lines, comments with `#` allowed):

- every file name inside `src/server/mocks/torrents/*/*.torrent` (list them with a throwaway node one-liner using `@ctrl/torrent-file`);
- the names under the repo's `downloads/` directory if present;
- names covering: `S01E02`, `s01e02`, `S01E01E02`, `S01E01-E03`, `S01E01-03`, `1x02`, `1x02-1x03`, `S01` packs, `Season 1`, `S01-S07 COMPLETE`, `Complete Series`, Hungarian `1. évad` / `1.evad`, daily dates `2024.03.15`, anime absolute numbers `- 012`, specials `S00E01`, `Sample`/`sample` files, extras; resolutions `2160p`, `4K`, `UHD`, `3840x2160`, `1080p`, `1080i`, `1920x1080`, `FHD`, `1440p`, `720p`, `960p`, `576p`, `540p`, `480p`, `640x480`, `360p`, `DVDRip`, `DVD9`, `DVD-R`, `XviD` with no resolution, and names with no resolution at all; nCore-style Hungarian release names (`HUN`, `.HUN.ENG.`, `hun.eng`).

- [ ] **Step 1:** Write `gen-golden.mts`: reads `corpus.txt` (path relative to the script), skips blank and `#` lines, writes `golden.json` (pretty-printed, stable key order) using `parseResolution` and `filenameParse(name, true)` imported from `@ctrl/video-filename-parser`. Write `corpus.txt` and run the script.
- [ ] **Step 2: Write the failing test** `TestResolutionGolden`: loads `testdata/golden.json`; for every record, `ParseResolution(name)` equals `resolution` (`ok == false` when null). Failure message prints the name and both values.
- [ ] **Step 3:** `go test ./internal/videoname/` → FAIL (undefined).
- [ ] **Step 4:** Implement `resolution.go` with `regexp2` (ECMAScript option plus IgnoreCase for `/i`). Port the DVD check from `source.js` only as far as `parseSource(...).includes(DVD)` needs.
- [ ] **Step 5:** `go test ./internal/videoname/` → PASS.
- [ ] **Step 6: Commit** `feat(server-go): port video filename resolution parsing with golden tests`.

### Task 2: Season parsing

**Files:**

- Create: `internal/videoname/season.go`, `internal/videoname/patterns.go`, `internal/videoname/cleanup.go`
- Modify: `internal/videoname/videoname_test.go`
- Spec: the same package's `season/index.js`, `season/patterns.js`, `season/common.js`, plus only the parts of `title/cleanup.js`, `title/patterns.js` and `extensions.js` that `parseSeason` reaches.

**Interfaces:**

- Consumes: `golden.json` from Task 1.
- Produces:
  - `type Season struct { Seasons []int; EpisodeNumbers []int; FullSeason bool }`
  - `func ParseSeason(name string) *Season` — nil exactly when JS `filenameParse(name, true)` has no `seasons` key.

Port rules: translate each regex literally into `regexp2` (ECMAScript + IgnoreCase where the JS has `/i`; if a pattern does not compile with ECMAScript, use `regexp2.None` for that pattern and leave a one-line comment). Keep pattern order. JS `String.replace` with a non-global regex replaces the first match only; `replaceAll`/`/g` replaces all. Do not port fields we don't return (series title, air date, remainder) beyond what control flow needs.

- [ ] **Step 1: Write the failing test** `TestSeasonGolden`: for every golden record, `ParseSeason(name)` is nil iff `season` is null, else `Seasons`, `EpisodeNumbers` and `FullSeason` equal the golden values (nil and empty slices compare equal). Print name, want, got on failure.
- [ ] **Step 2:** `go test ./internal/videoname/ -run Season` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/videoname/` → PASS, 0 mismatches.
- [ ] **Step 5: Commit** `feat(server-go): port video filename season parsing with golden tests`.

**Layer 1 done:** push `phase2/1-videoname` and open it as the first stack layer on `go-rewrite`.

---

## Layer 2: `phase2/2-torrent-fetch`

### Task 3: `.torrent` parsing

**Files:**

- Create: `internal/torrentfile/torrentfile.go`, `torrentfile_test.go`, `testdata/gen-golden.mts`, `testdata/golden.json`, `testdata/mentalist.torrent`, `testdata/one-battle.torrent` (byte copies of the two files in `src/server/mocks/torrents/`)
- Spec: `src/server/app/torrent/torrent-file.utils.ts` `parseTorrentBuffer`, `@ctrl/torrent-file` `files()` (v1 branch)

**Interfaces:**

- Produces:
  - `type File struct { Name string; Path string; Length int64; Offset int64 }`
  - `type Details struct { InfoHash string; Name string; Files []File }`
  - `func Parse(b []byte) (*Details, error)` — `InfoHash` lowercase hex SHA-1 of the bencoded info dict; `Name` prefers `name.utf-8`; each file's `Path` = `name` + path elements (prefer `path.utf-8`) joined with `/`, single-file torrents have `Path == Name`; `Name` = last path element; `Offset` = running sum of lengths.

- [ ] **Step 1:** `gen-golden.mts` runs `parseTorrentBuffer`'s logic (`info`, `hash`, `files` from `@ctrl/torrent-file`) over both testdata torrents and writes `golden.json` (`{file: {infoHash, name, files:[{name,path,length,offset}]}}`). Run it.
- [ ] **Step 2: Write failing tests** `TestParseGolden` (both torrents equal golden exactly, file order kept) and `TestParseInvalid` (`[]byte("not a torrent")` → error).
- [ ] **Step 3:** `go test ./internal/torrentfile/` → FAIL.
- [ ] **Step 4:** Implement with `github.com/anacrolix/torrent/metainfo` (`metainfo.Load`, `HashInfoBytes`, `UnmarshalInfo`).
- [ ] **Step 5:** `go test ./internal/torrentfile/` → PASS.
- [ ] **Step 6: Commit** `feat(server-go): parse .torrent files`.

### Task 4: HTTP fetch stack

**Files:**

- Create: `internal/fetch/cache.go`, `retry.go`, `batch.go`, `torrent.go`, `fetch_test.go`
- Spec: `src/server/utils/undici.ts`, `src/server/utils/batch-interceptor.ts`, `src/server/app/torrent/torrent-file.utils.ts` (`fetchTorrent`, `downloadAndParseTorrent`)

**Interfaces:**

- Consumes: `torrentfile.Parse`.
- Produces:
  - `func NewCache(next http.RoundTripper, ttl time.Duration) http.RoundTripper` — Global Constraints cache; the cached body is replayed as a fresh `io.ReadCloser` each hit.
  - `func NewRetry(next http.RoundTripper, maxRetries int, minWait time.Duration, factor float64) http.RoundTripper` — GET only; waits `minWait * factor^attempt` or `Retry-After` seconds; stops when the request context is done.
  - `func NewBatch(next http.RoundTripper, size int, delay time.Duration) http.RoundTripper` — up to `size` requests start together; the next batch starts `delay` after every request of the current batch has finished (first batch: no delay). A request whose context ends while queued leaves the queue with its context error. A request counts as finished when its response body is closed or the round trip errors.
  - `func WithDispatchTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)` — the batch transport arms the timer the first time the request is dispatched to the network; queue time does not count; retries do.
  - `type TorrentFetcher struct { Client *http.Client; Timeout time.Duration }`, `func NewTorrentFetcher() *TorrentFetcher` (cache 15 min → retry 2/250 ms/2 → batch 15/200 ms → `http.DefaultTransport`, timeout 5 s), `func (f *TorrentFetcher) Download(ctx context.Context, url string) ([]byte, *torrentfile.Details, error)` — non-2xx → error naming the status (never the full URL query: nCore download URLs carry a passkey; log/return only scheme+host+path).
  - `func NewCachedClient(ttl time.Duration) *http.Client` — cache only, used for nCore pages.

- [ ] **Step 1: Write failing tests** (all with `httptest.Server`):
  - `TestCacheHitsWithinTTL` (second GET not sent; body equal), `TestCacheSkipsNon2xx`, `TestCacheExpires` (injectable clock).
  - `TestRetryOn503ThenOK` (3 requests seen at most, final 200), `TestRetryHonoursRetryAfter` (`Retry-After: 1` → second request ≥ 1 s later; keep the test under 2 s), `TestNoRetryOnPOST`, `TestNoRetryOn404`.
  - `TestBatchLimitsConcurrency`: 40 requests, server records max in-flight → ≤ 15, and the gap between batches ≥ 200 ms.
  - `TestDispatchTimeoutExcludesQueueTime`: size-1 batch, first request holds 300 ms, second request has a 200 ms dispatch timeout and still succeeds.
  - `TestDownloadParses` (serves `../torrentfile/testdata/one-battle.torrent`, golden info hash), `TestDownloadErrorHidesQuery` (500 on `?key=secret` → error text lacks `secret`).
- [ ] **Step 2:** `go test ./internal/fetch/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test -race ./internal/fetch/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add cached, retrying, batched torrent fetching`.

**Layer 2 done:** push `phase2/2-torrent-fetch`, stacked on layer 1.

---

## Layer 3: `phase2/3-ncore`

### Task 5: Media helpers and nCore torrent model

**Files:**

- Create: `internal/media/media.go`, `media_test.go`, `internal/ncore/torrent.go`, `internal/ncore/torrent_test.go`
- Spec: `src/server/app/torrent/torrent.types.ts` (`TorrentDetails.getSearchedFile`, `getFileResolution`), `src/server/app/ncore/ncore-torrent-details.ts`, `ncore.constants.ts`, `src/server/utils/media-file-extensions.ts`, `src/server/app/ncore/tests/ncore-torrent-details.test.ts`

**Interfaces:**

- Consumes: `videoname.ParseResolution`, `videoname.ParseSeason`, `torrentfile.File`, `user.Language`.
- Produces:
  - `media`: `type Type string` (`Movie = "movie"`, `Series = "series"`), `func (t Type) Valid() bool`, `func IsSupported(path string) bool` (extensions `mkv avi mp4 wmv vp8 mov mpg m3u8 webm flac mp3 wav wma aac ogg`, case-insensitive).
  - `ncore.Category string`; `ncore.Torrent struct { SourceID, Name, InfoHash, ReleaseName string; Category Category; Seeders int; Files []torrentfile.File; IsSpeculated bool }`; `const SourceName = "ncore"`.
  - Methods: `Language() user.Language`; `FallbackResolution() videoname.Resolution` (`480P` for `xvid`, `xvid_hun`, `xvidser`, `xvidser_hun`, else `720P`); `FileResolution(fileName string) videoname.Resolution`; `DisplayResolution(r videoname.Resolution) string` (`"<label> (<r>)"`, e.g. `HD (1080P)`); `SearchedFile(t media.Type, season, episode string) (index int, ok bool)` — movie or empty season/episode → index of the largest file (first on ties); series → first file that is supported media, whose path does not contain `sample` (case-insensitive), whose parsed name has `season` in `Seasons` and (`episode` in `EpisodeNumbers` or `FullSeason`); `season`/`episode` that don't parse as integers never match; no files → not ok.
  - `func NewTorrent(r SearchResult, d *torrentfile.Details) *Torrent` (`Seeders` from `strconv.Atoi`, 0 on failure).

- [ ] **Step 1: Write failing tests** porting every case in `ncore-torrent-details.test.ts` (display resolution per category, language, release name, episode search incl. the sample-file case, movie largest file), plus `TestSearchedFileSeasonPack` (torrent `Show.S02.COMPLETE.1080p` with files `Show.S02E05.1080p.mkv`, `Show.S02E07.1080p.mkv`, `Show.S02E07.sample.mkv`: season `2` episode `7` → index of `Show.S02E07.1080p.mkv`; episode `9` → not ok — the torrent's name is never parsed, only each file's own name), `TestSearchedFileFullSeasonFile` (single file `Show.S02.Complete.1080p.mkv`: season `2`, any episode → index 0; season `3` → not ok), `TestSearchedFileNoSeasonForSeries` (series, empty season → largest file), `TestSearchedFileNonNumericEpisode` (`"x"` → not ok), `TestSearchedFileNoFiles`, `TestIsSupported`.
- [ ] **Step 2:** `go test ./internal/media/ ./internal/ncore/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/media/ ./internal/ncore/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add nCore torrent model and media helpers`.

### Task 6: nCore client

**Files:**

- Create: `internal/ncore/client.go`, `search.go`, `details.go`, `ncore_test.go`, `testdata/hitnrun.html`, `testdata/not-found.html`, `testdata/torrent-details.html` (copies of `src/server/app/ncore/tests/mocks/*`)
- Spec: `src/server/app/ncore/ncore.service.ts`, `ncore.utils.ts`, `ncore.types.ts`, `ncore.errors.ts`, `src/server/app/ncore/tests/ncore.service.test.ts`, `ncore.utils.test.ts`

**Interfaces:**

- Consumes: `fetch.TorrentFetcher`, `fetch.NewCachedClient`, `ncore.NewTorrent`, `media.Type`.
- Produces:
  - `type SearchResult struct` with the JSON fields of `NcoreTorrent` (`torrent_id`, `category`, `release_name`, `details_url`, `download_url`, `freeleech`, `imdb_id`, `imdb_rating`, `size`, `type`, `leechers`, `seeders`; numbers stay strings as nCore sends them).
  - `type Client struct { BaseURL, Username, Password string; HTTP *http.Client; Pages *http.Client; Torrents *fetch.TorrentFetcher; Now func() time.Time }` — `HTTP` must not follow redirects for login (`CheckRedirect` returns `http.ErrUseLastResponse`).
  - `func (c *Client) Cookies(ctx context.Context) (string, error)` — cached until the `pass` cookie's `Expires` is more than 1 s away (no `Expires` → not cached, like TS); login = POST multipart `set_lang=hu, submitted=1, nev, pass, ne_leptessen_ki=1` to `/login.php`; no `Set-Cookie` or `pass` missing or `deleted` → `*LoginError`; returns `name=value; …` of all set cookies. Every failure is wrapped as `*httpx.Error{Status: 500, Message: "Failed to get cookies from nCore"}`.
  - `func (c *Client) SearchByIMDb(ctx, imdbID string, t media.Type) ([]*Torrent, error)` and `SearchByTitle(ctx, title string, t media.Type) ([]*Torrent, error)` — query params `mire`, `miben` (`imdb` / `name`), `miszerint=seeders`, `kivalasztott_tipus` (categories for `t`), `tipus=kivalasztottak_kozott`, `jsons=true`, `oldal=<page>`; all pages per `getAllPages` (pages 2..N concurrently, failed pages logged and skipped); a non-JSON body is an empty page; then every result's torrent is downloaded via `Torrents.Download` concurrently, failures logged and skipped, order of successful results kept.
  - `func (c *Client) TorrentURLByID(ctx, id string) (string, error)` — details page via `Pages`, 5 s timeout; `*TorrentNotFoundError` when `.fobox_fej` contains `HIBA` and `.fobox_tartalom` matches `Nem található az adatbázisunkban \d+ azonosítójú torrent!`; else `BaseURL + "/" + href` of `.download > a`.
  - `func (c *Client) SeedRequiredIDs(ctx) ([]string, error)` and `SeedRequiredInfoHashes(ctx) ([]string, error)` per TS (rows `.hnr_all, .hnr_all2` whose `.hnr_ttimespent` text is not `-`; id from `.hnr_tname a` href query `id`; not-found torrents skipped with a warning).
  - `func (c *Client) IsAccessible(ctx) bool`.

- [ ] **Step 1: Write failing tests** with an `httptest.Server` playing nCore (login, `torrents.php` JSON pages, details pages, `hitnrun.php`, torrent downloads from `../torrentfile/testdata`): port every case in `ncore.service.test.ts` and `ncore.utils.test.ts`, plus `TestSearchHTMLBodyIsEmpty`, `TestSearchSkipsFailedDownload` (one of three downloads 500 → two torrents, in their original order), `TestCookiesWrongCredentialsMessage` (500 `Failed to get cookies from nCore`, error and logs contain neither the password nor any cookie value — capture slog), `TestSearchPagesConcurrently` (total_results 75, 25 per page → pages 2 and 3 requested, all 75 returned).
- [ ] **Step 2:** `go test ./internal/ncore/` → FAIL.
- [ ] **Step 3:** Implement; add `github.com/PuerkitoBio/goquery`.
- [ ] **Step 4:** `go test -race ./internal/ncore/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add nCore client`.

**Layer 3 done:** push `phase2/3-ncore`, stacked on layer 2.

---

## Layer 4: `phase2/4-streams`

### Task 7: TorBox cache lookups and stream building

**Files:**

- Modify: `internal/torbox/torbox.go`, `torbox_test.go`
- Create: `internal/stream/order.go`, `describe.go`, `stream.go`, `cinemeta.go`, `stream_test.go`
- Spec: `src/server/app/torbox/torbox.service.ts` (`checkCached`, `getFinishedHashes`, `listApiTorrents`, `toAppError`), `src/server/app/stream/stream.utils.ts`, `stream.constants.ts`, `src/server/utils/rate-list.ts`, `src/server/utils/bytes.ts`, `src/server/app/stream/tests/stream.utils.test.ts` and its `__snapshots__/stream.utils.test.ts.snap`

**Interfaces:**

- Consumes: `ncore.Torrent`, `media.Type`, `user.Language`, `user.Resolution`, `videoname.Resolution`.
- Produces:
  - `func (c *Client) CheckCached(ctx, key string, hashes []string) (map[string]bool, error)` — `GET /v1/api/torrents/checkcached?hash=<comma-joined chunk>&format=list`, chunks of 100, keys lowercased.
  - `func (c *Client) FinishedHashes(ctx, key string) (map[string]bool, error)` — `GET /v1/api/torrents/mylist`, entries with `download_finished`, hashes lowercased; error `ITEM_NOT_FOUND` / `NOT_OWNER` → empty map.
  - TorBox failures → 502 `*httpx.Error`: with a TorBox `error`/`detail` → `TorBox failed to <action>: <error>: <detail>` (empty parts dropped, `unknown error` if both empty); transport failure → `TorBox request failed while trying to <action>`. Actions: `check cached torrents`, `list torrents`.
  - `stream`: `type BehaviorHints struct { Filename string "filename"; BingeGroup string "bingeGroup"; VideoSize int64 "videoSize"; NotWebReady bool "notWebReady" }`, `type Stream struct { InfoHash string "infoHash,omitempty"; FileIdx *int "fileIdx,omitempty"; URL string "url"; Description string "description"; Name string "name"; BehaviorHints BehaviorHints "behaviorHints" }`.
  - `func Order(ts []*ncore.Torrent, lang user.Language, res []user.Resolution, t media.Type, season, episode string) []*ncore.Torrent` — stable sort by descending score: +3 language match, +2 when the searched file's resolution is in `res`.
  - `func FormatBytes(n int64) string` — port of `formatBytes` (`0 Bytes`, units `B KiB MiB GiB TiB PiB`, 2 decimals with trailing zeros dropped like `parseFloat(x.toFixed(2))`).
  - `type DescriptionInput struct { DisplayLanguage, TorrentLanguage user.Language; IsRecommended, IsSpeculated bool; FileName string; FileSize int64; Resolution string; Seeders int; TorboxStatus string /* "", "cached", "uncached" */ }`, `func Description(in DescriptionInput) string` — exact TS strings and line order.
  - `type FromTorrentInput struct { Torrent *ncore.Torrent; FileIndex int; Token, AddonURL, IMDbID string; Type media.Type; IsRecommended bool; PreferredLanguage user.Language; Torbox *bool /* nil = local mode, else isCached */ }`, `func FromTorrent(in FromTorrentInput) Stream` — URL per Global Constraints; local mode sets `InfoHash` and `FileIdx`; TorBox mode omits both and names cached streams `stremio-ncore-addon ⚡`; `BingeGroup` = `stremio-ncore-addon/ncore/<sourceId>`.
  - `type Cinemeta struct { BaseURL string; HTTP *http.Client }`, `func (c *Cinemeta) Name(ctx, t media.Type, imdbID string) (string, error)` — `GET <BaseURL>/meta/<type>/<imdbID>.json`, requires `meta.imdb_id`, `meta.name`, `meta.type`.

- [ ] **Step 1: Write failing tests:** TorBox: chunking (150 hashes → 2 calls), lowercase keys, `ITEM_NOT_FOUND` → empty, 502 messages. Stream: every snapshot in `stream.utils.test.ts.snap` as a table-driven `TestDescription` (copy expected strings verbatim), the `orderTorrents` case, `convertTorrentToStream` cases including the URL regex from `stream.routes.test.ts` (`filePath=The.Movie.2026.1080p.BluRay.x264%2FThe.Movie.2026.1080p.BluRay.x264.mkv`), TorBox cached/uncached/Hungarian cases, `TestFormatBytes` (`0`, `1023`, `1024`, `1234567890` → `1.15 GiB`, `1536` → `1.5 KiB`), `TestOrderIsStable`, Cinemeta OK / 404 / invalid JSON.
- [ ] **Step 2:** `go test ./internal/torbox/ ./internal/stream/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/torbox/ ./internal/stream/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): build Stremio streams and add TorBox cache lookups`.

### Task 8: Stream list route

**Files:**

- Create: `internal/stream/routes.go`, `routes_test.go`
- Modify: `internal/config/` (add `middleware.go` + test), `router.go`, `router_test.go`, `main.go`
- Spec: `src/server/app/stream/stream.routes.ts` (list route only), `stream.schema.ts`, `src/server/app/config/config.middleware.ts`, `src/server/utils/url.ts`, `src/server/app/stream/tests/stream.routes.test.ts` (list cases only)

**Interfaces:**

- Consumes: Task 7, `ncore.Client`, `auth.Auth.RequireURLToken`, `config.Store`.
- Produces:
  - `func (s *Store) RequireConfigured(status int) func(http.Handler) http.Handler` and `func From(ctx context.Context) *Config` in `config` — no config → `status` with text `Addon configuration is missing.`
  - `func RequestBase(r *http.Request, c *config.Config) string` in `stream` — `RemoteURL` when non-null and its host equals `r.Host`, else `LocalURL`.
  - `type Searcher interface { SearchByIMDb(ctx context.Context, imdbID string, t media.Type) ([]*ncore.Torrent, error); SearchByTitle(ctx context.Context, title string, t media.Type) ([]*ncore.Torrent, error) }`, `type TorboxLookup interface { CheckCached(…); FinishedHashes(…) }`, `type MetaLookup interface { Name(ctx, t media.Type, imdbID string) (string, error) }`.
  - `func Routes(a *auth.Auth, cfg *config.Store, s Searcher, tb TorboxLookup, meta MetaLookup) func(chi.Router)` — registers `GET /auth/{token}/stream/{type}/{imdbId}` (mounted under `/api`): `RequireURLToken(false)` → `RequireConfigured(500)` → validate (`type` valid; `imdbId` starts with `tt` and contains a match of `tt\d+(:\d+:\d+)?(\.json)?$`; strip a trailing `.json`) → split `id[:season[:episode]]` → IMDb search, keep torrents with a searched file; none → Cinemeta name → title search, same filter (both failures logged, not returned) → `Order` → TorBox mode: `CheckCached` and `FinishedHashes` concurrently, either failure logged, the other's result still used → `200 {"streams":[…]}` (`[]` when empty, never null).
  - `Deps` gains `Ncore *ncore.Client`, `Torbox` becomes `*torbox.Client` (still satisfying `config.KeyValidator`), `Cinemeta *stream.Cinemeta`; `main.go` builds them from env (`NcoreURL`, `NcoreUsername`, `NcorePassword`, `CinemetaURL`, `TorboxAPIURL`).

- [ ] **Step 1: Write failing tests** (fake `Searcher`, `TorboxLookup`, `MetaLookup`; fixture DB): 401 bad token; 500 `Addon configuration is missing.` on `dbtest.Memory` with a user and no config; the TS "valid request" case with its exact JSON; `.json` suffix and `series/tt1:2:3.json` parsing; bad type → 400; `tt12abc` → 400; IMDb search empty → title search used with the Cinemeta name and both failures tolerated; all five TorBox-mode cases from `stream.routes.test.ts`; `TestRequestBaseRemoteHost` / `TestRequestBaseLocal`; `TestSearchLoginFailure` (Searcher returns the 500 login `*httpx.Error` → 500 text `Failed to get cookies from nCore`); `TestEmptyStreamsIsArray`.
- [ ] **Step 2:** `go test ./internal/stream/ ./internal/config/ .` → FAIL.
- [ ] **Step 3:** Implement and wire.
- [ ] **Step 4:** `go test -race ./...` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add stream list route`.

### Task 9: Manifest, config issues, parity check

**Files:**

- Create: `internal/manifest/manifest.go`, `manifest_test.go`, `src/server-go/scripts/compare-streams.sh`
- Modify: `internal/config/handlers.go` (issues route), `config_test.go`, `router.go`, `router_test.go`, `README.md`
- Spec: `src/server/app/manifest/*.ts`, `src/server/app/manifest/tests/manifest.routes.test.ts`, `src/server/app/config/config.routes.ts` (`/config/issues`)

**Interfaces:**

- Consumes: `stream.RequestBase`, `config.Store`, `config.KeyValidator`, `auth.Auth`.
- Produces:
  - `manifest.Routes(a *auth.Auth, cfg *config.Store) func(chi.Router)` mounted at the root: `GET /manifest.json` (no config → 500 text `Server configuration missing`) and `GET /api/auth/{token}/manifest.json` (`RequireConfigured(500)` → `RequireURLToken(false)`). Manifest JSON per `getManifest`: id `detarkende/stremio-ncore-addon`, version `0.9.0`, name `nCore`, `catalogs: []`, `resources: ["stream"]`, `types: ["movie","series"]`, `idPrefixes: ["tt"]`, `logo: <base>/stremio-ncore-addon-logo-rounded.png`, `baseUrl`, `behaviorHints {adult:false, configurable: !user, configurationRequired: !user}`, description with `\nLogged in as <username>.` when authenticated.
  - `type NcoreChecker interface { IsAccessible(ctx context.Context) bool }` and `func IssuesRoute(a *auth.Auth, s *Store, kv KeyValidator, nc NcoreChecker) func(chi.Router)` in `config` — `GET /config/issues` (any session) → `{"isNcoreOk": bool, "isTorboxOk": bool|null}`; `isTorboxOk` is null unless the target is `torbox`; key missing → false; validator error → false.
  - `compare-streams.sh <ts-base-url> <go-base-url> <token> <id>...` — for each `type:id` argument (e.g. `movie:tt1375666`, `series:tt0903747:1:2`) fetches `/api/auth/<token>/stream/<type>/<id>.json` from both servers, normalises the URL host with `jq`, prints `OK <id>` or a `diff -u`; exit code 1 on any difference.

- [ ] **Step 1: Write failing tests:** the three manifest cases from `manifest.routes.test.ts` with exact JSON; issues: local target → `isTorboxOk` null; torbox with valid / invalid / erroring validator; nCore checker false → `isNcoreOk` false; unauthenticated → 401.
- [ ] **Step 2:** `go test ./internal/manifest/ ./internal/config/ .` → FAIL.
- [ ] **Step 3:** Implement, wire, write the script (`bash -n` clean, `shellcheck` if installed), add a README "Parity check" section describing how to run both servers on copies of one `sna.db`.
- [ ] **Step 4:** `go test -race ./...` → PASS; `gofmt -l .` empty; `go vet ./...` clean.
- [ ] **Step 5: Commit** `feat(server-go): add manifest and config issues routes, stream parity script`.

**Layer 4 done:** push `phase2/4-streams`, stacked on layer 3.

**Phase 2 gate (manual, needs real nCore credentials, run by the user):** run the TS and Go servers on copies of the same `sna.db`, then `scripts/compare-streams.sh` for at least five movies and five episodes (one season pack, one Hungarian-only title, one title found only through the Cinemeta fallback). All `OK` closes Phase 2.
