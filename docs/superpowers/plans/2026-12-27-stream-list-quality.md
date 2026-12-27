# Stream list quality: four fixes

Branch: `fix/stream-list-quality`. Server only (`server/`), no API contract or database change.
Write the failing test first for each fix, then the code.

## 1. Mark title-search results as speculated

When the IMDb search gives nothing usable, `lister.list` searches by title, which can return a
different film or show. The TS server marked those results `isSpeculated` until commit `a14984f`
lost the line, and the Go port copied the omission. `Description` already handles the flag.

- `internal/ncore`: `Client.SearchByTitle` sets `IsSpeculated = true` on every torrent it returns.
  `SearchByIMDb` must keep returning `false`. The torrents are built per call by `NewTorrent`; check
  that no `*Torrent` is shared through a cache before you set the field.
- Document on the `Searcher` interface that `SearchByTitle` returns speculated torrents.
- Tests: an `ncore` client test for both searches. In `internal/stream/routes_test.go`,
  `TestListTitleFallback` currently asserts the bug (`⭐️ Recommended`): make its fake return
  speculated torrents and expect the `⚠️ Speculated source ⚠️` prefix and no `Recommended`.

Do not drop results whose `imdb_id` differs: uploaders can enter a wrong ID, and the warning is enough.

## 2. `bingeGroup` that carries over between single-episode torrents

Stremio auto-plays the next episode's first stream with an equal `bingeGroup`. Ours is the torrent ID,
so it only ever matches inside one season pack.

New rule, in a small helper in `internal/stream/stream.go`:

- (Changed after the branch review.) Speculated results, files with several episodes (whole season or
  `S01E02E03`), names without an episode and movies: keep `stremio-ncore-addon/ncore/<SourceID>`. With a shared
  group, auto-play could jump to another show or start a multi-episode file from its beginning.
- Torrent with more than one playable video file (`media.IsSupported(path)` and no "sample" in the
  lowercased path, the filter `SearchedFile` uses): keep `stremio-ncore-addon/ncore/<SourceID>`.
  The next episode then stays in the same pack, and does not start another nCore download.
  The rule must not depend on the requested episode, or the last episodes of a pack would not match.
- Otherwise: `stremio-ncore-addon/ncore/<language>/<resolution>`, for example
  `stremio-ncore-addon/ncore/hu/1080p`, from `t.Language()` and `t.FileResolution(file.Name)`.

Share the playable-file filter with `SearchedFile` instead of copying it (for example an unexported
helper plus an exported method on `Torrent`). Do not change what `SearchedFile` returns.

Tests: two single-episode torrents with different IDs and the same language and resolution are equal;
different language or resolution differ; two episodes of one pack are equal, including the last one; a
pack and a single episode differ; an episode plus a sample file counts as single; speculated, whole-season
and double-episode files get their own ID. Update the existing expectations.

## 3. Rank TorBox-cached torrents first among equals

- `Order` takes one more argument, the lowercased hashes available on TorBox (nil in local mode).
- Sort by preference score as today (+3 language, +2 resolution), then available before not available,
  then the input order (stable). Availability must not beat a preference: a naive +1 would tie a cached
  resolution match (3) with an uncached language match (3).
- `lister.list` calls `torboxHashes` before `Order`. If the lookup fails, the order is today's.
- Info hashes are compared lowercased.

Tests: tie broken by availability; an available torrent with a worse score stays below; nil map keeps
today's order; one route test in TorBox mode where the second search result is cached and becomes the
first stream with `⚡ TorBox` and `⭐️ Recommended`.

## 4. Manifest version

`internal/manifest` hardcodes `0.9.0`, while `client/package.json`, the release version, says `0.10.0`.

- Add `const Version = "0.10.0"` with a comment naming `client/package.json`, and use it in `New`.
- Add a test that reads `../../../client/package.json` and fails when the versions differ, so CI catches
  the next missed bump. Use a plain constant, not `-ldflags`: `go run` and every build then agree.
- Update the two expected manifests in `manifest_test.go`.

## Docs

Add a "Stream list" group to "Differences from the TypeScript server" in `server/README.md` with fixes 1
to 4, one short bullet each, in the style of the existing bullets.

## Checks

From `server/`: `gofmt -l .` (empty), `go vet ./...`, `go test -race ./...`.
No live nCore, tracker or TorBox requests: tests use the existing fakes only.
