# Stream list speed

Branch: `fix/stream-list-quality`, on top of the uncommitted work of
`2026-12-27-stream-list-quality.md`. Server only (`server/`), no API contract change, no database
migration (a migration would end the documented rollback to the TS image).
Write the failing test first for each part.

## Why the list is slow

`ncore.Client.search` gets the result pages, then downloads the `.torrent` of every result before it
returns. `fetch.NewBatch` runs them 15 at a time in lock step: the next batch starts 200 ms after the
slowest request of the previous one, and one request can take 5 s. The parsed files are kept in memory
for 15 minutes only. For a series, the search is by show, so the torrents of all other episodes are
downloaded and then thrown away by `SearchedFile`.

Keep the batch size, delay, timeout and retries as they are: they are how gently we treat nCore.

## 1. Timing logs

One INFO line each, with durations in whole milliseconds:

- `ncore`: "nCore search": `login_ms`, `pages_ms`, `torrents_ms`, `results`, `skipped`, `from_disk`,
  `downloaded`, `failed`, `slowest_ms` (the longest single `.torrent` fetch, queue time included).
- `stream`: "Stream list": `total_ms`, `ncore_ms` (searches and Cinemeta), `torbox_ms`, `streams`.
- `playback`: "TorBox playback" when it redirects to a CDN link: `ensure_ms`, `link_ms`, `range` (the
  raw `Range` header; it shows whether a player comes back to us when it seeks).

Never log a URL, token, passkey, cookie, API key or CDN link. No search text either.

## 2. Parsed torrent details on disk

The info hash, name and file list of an nCore torrent ID do not change, so they are kept across
restarts.

- New type in `internal/ncore` (for example `detailsStore`), one JSON file per torrent:
  `<ADDON_DIR>/cache/torrents/v1/<nCore ID>.json`, holding only `torrentfile.Details`. `v1` changes
  when the format or the parser changes.
- Never store the raw `.torrent` or the download URL: both carry the user's passkey.
- The ID comes from nCore and becomes a file name: accept only `^[0-9]{1,20}$`, otherwise skip the store.
- Write to a temporary file in the same directory, then rename. Files 0600, directory 0700.
- A missing, unreadable, corrupt or incomplete file (no info hash or no files) is a miss: download and
  overwrite. A failed write is logged once per search as a warning, and the list still works.
- Drop files whose modification time is older than 90 days, once at startup, in the background; a hit
  does not have to refresh the time.
- `Client.download` asks the store first and downloads only the misses, then saves them. Hits must not
  enter the batch queue. Playback still needs the raw file and keeps using `TorrentFetcher` unchanged.
- Wiring: the directory comes from `env` (next to `HTTPCacheDir`, which is unused: replace it if nothing
  else reads it) and is set on the client in `main.go`. An empty directory setting disables the store, so
  existing tests that build a `Client` keep working.

## 3. Skip the torrents of other episodes

- Pass the requested season and episode down to `SearchByIMDb` and `SearchByTitle` (both strings, empty
  for movies and for series requests without them; then nothing is skipped).
- Before the downloads, drop a result only when its `ReleaseName` clearly names something else:
  - exactly one explicit `SxxEyy` in the name, a single episode, with another season or episode; or
  - exactly one explicit season `Sxx` without an episode, with another season.
- Keep everything else: no marker, ranges (`S01-S05`, `S01-05`, `S01E01-E10`, `S01E01-10`), several
  markers (`S01E02E03`, `S01.S02`), and anything ambiguous. When in doubt, keep: a wrongly skipped torrent
  is a missing stream, a wrongly kept one costs a download.
- Do not use `videoname.ParseSeason` for this: it reads a year such as 2026 as S20E26. Use a small
  explicit matcher in `internal/ncore` with a table test.
- `SearchedFile` stays the final check.

## Docs

`server/README.md`: add to the "Stream list" differences (disk store and its folder, skipping other
episodes, timing lines), and correct any text that says search results are cached only in memory.

## Checks

From `server/`: `gofmt -l .` (empty), `go vet ./...`, `go test -race -count=1 ./...`.
Tests use the existing fakes and local servers only: no live nCore, tracker, TorBox or Cinemeta
requests.
Tests must cover: a second search after a new `Client` on the same directory downloads nothing; the
stored file contains neither the passkey nor the download URL; a corrupt file is a miss and is replaced;
an ID that is not numeric is never written; an unwritable directory still gives a full list; the skip
table; a series search downloads only the matching results; order is kept with mixed hits and misses.

## Not in this phase

Sliding-window downloads instead of batches, returning before slow torrents finish, TorBox link reuse:
decide them from the timing logs.
