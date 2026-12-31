# TorBox: one click, one download, and automatic cleanup

Status: approved on 2026-12-30, in progress. Work happens on `main`, uncommitted, and becomes one commit once everything works.
Where "Design" at the end differs from the phases, the design counts.

## What happens today (evidence from 2026-12-28 to 2026-12-30)

1. **Listing streams adds nothing.** Only `GET /api/auth/{token}/stream` uploads to TorBox, one torrent per request.
2. **All 5 active torrents on the account are finished nCore torrents that are seeding** (`uploading (no peers)`).
   TorBox's ETA puts the end of seeding about 14 days after the download. The plan appears to have 5 slots, so new torrents are queued.
3. **A queued torrent is treated as a failure.** `createtorrent` then answers without a `torrent_id`.
   `torbox.CreateTorrent` reads that as id 0, `torboxstore.resolve` stores the 0, `GetTorrent(0)` finds nothing, and the player gets a 502.
4. **The player then requests the next release, 1 to 2 seconds later, down the whole list.** Each one is queued too.
   On 2026-12-30, one attempt at Digger requested all 6 releases, twice.
5. **Retrying never recovers.** The stored id 0 leads to a new upload, which fails with `DIFF_ISSUE: Download already queued`.
   `FindTorrentByHash` only searches `mylist`, not the queue.
6. **Slow answers may cause the same hopping.** On 2026-12-28 at 22:35:50 a request was cancelled after about 10 s, and the next releases followed.
   Just before that, the player had been sent the placeholder video. So returning the placeholder may not stop the hopping by itself.
7. **The hit'n'run cleanup only handles local torrents.** It also runs only at 02:00 container time.
   The container restarted on the mornings of 12-29 and 12-30, so that run is probably missed when the PC is off.

Unknown: which part of Nuvio requests the next release. NuvioTV's documented fallback is Usenet-only. The fix must not depend on the answer.

## Phase 1: stop the flood (no migration)

- `torbox.CreateTorrent` returns a result that is either an active torrent id or a queued id. An answer with neither is an error.
- New client calls: `GET /v1/api/queued/getqueued`, `POST /v1/api/queued/controlqueued` (start, delete), `POST /v1/api/torrents/controltorrent`.
- `Ensure` returns a "queued" state instead of a 502. Playback answers it with the placeholder video.
  Id 0 is never stored, and existing rows with 0 count as "look it up by hash, in `mylist` and in the queue".
- `Download already queued` is a success: find the queue entry by hash.
- **First click wins.** After a user's play request starts a new upload for a title (IMDb id, season and episode),
  requests by that user for *other* releases of that title upload nothing for 20 s. Each request, also a blocked one, restarts the 20 s when it starts and when it ends, up to 5 minutes after the first one, so a long list or a slow answer cannot outlast it.
  - The guard is claimed before the upload starts, and holds while a request for the title is running, so a slow or cancelled first request is covered too.
  - Blocked requests get the placeholder. Releases already on the TorBox account still play.
  - Cost: after a wrong click, the user waits 20 s before another release of the same title can start.
- Tests: replay the 12-30 sequence against a fake TorBox with full slots, and expect exactly 1 upload. Also the slow first request, two users, two episodes, and already-queued.

## Phase 2: free slots with the hit'n'run list (one goose migration)

- Migration: add the nCore id to `torbox_torrents`. Fill it for existing rows by resolving the hit'n'run rows to info hashes once.
- **Make the hit'n'run parser safe first.** `SeedRequiredIDs` ignores the HTTP status, and a page without rows means "nothing needs seeding".
  A login or maintenance page would therefore make everything deletable. Require a 2xx and the page's own title (`Seed kötelezett torrentek`), else abort.
  This also protects the existing local cleanup.
- A torrent's slot may be freed only when **all** of these hold:
  - the addon added it (it has a `torbox_torrents` row), so other addons' torrents are never touched
  - TorBox finished it at least 24 h ago
  - nCore **lists** it with `-` as the remaining time. A torrent missing from the page is left alone, because the page may lag
- Freeing means `stop_seeding`, or delete (decision 1).
- Queue: delete the addon's queued entries that nobody requested in the last 24 h. They never started, so they should carry no seeding duty. Keep the newest clicked one.
- When it runs: at startup, every hour, and right after a play request gets queued. In the last case, the clicked torrent is started once a slot is free.
- It is controlled by the existing "delete after hit'n'run" setting. Errors change nothing and are logged.

If all 5 torrents still owe seeding, nothing can be freed safely and the new film waits.

## Phase 3: show it in the UI

- Torrents page in TorBox mode: state (downloading, queued, seeding with the time still owed, free to remove), slots in use, and a working delete button.
- Stream list: mark releases that would be queued because all slots are taken.
- Update `openapi.yaml`, the generated client types, and `server/README.md` (behaviour differences, end of the TS rollback path).

## Decisions (owner, 2026-12-30)

1. Films: **delete** the torrent from TorBox once it is past hit'n'run, to free space.
   Series: once past hit'n'run, **stop seeding** (frees the slot, keeps the files), and delete after 14 days without a play.
   These periods are **settings**, not constants; the values here are the defaults.
2. The migration is accepted. It ends the rollback path to the TS image.
3. The owner cleans up the current queue. Do not touch the real TorBox account during development: tests use fakes only.
   Do not restart the running container either: once deployed, the cleanup deletes real torrents, so the owner decides when.

## Design

### A. Play path (`internal/torbox`, `internal/torboxstore`, `internal/playback`)

- `torbox_torrents.torbox_id = 0` means "added by the addon, TorBox id not known yet (queued)". Existing 0 rows already fit.
  Never call `GetTorrent` with 0. Resolve such a row by info hash: first `mylist`, then the queue. Store the real id once known.
- `CreateTorrent` without a `torrent_id` means queued. Take `queued_id` when present, otherwise look the hash up in the queue.
  `already queued` errors mean queued as well. An answer that is in neither list is an error.
- `Ensure(ctx, infoHash, sourceID, allowUpload)`. With `allowUpload` false it only looks things up and never uploads.
  Runs are shared per (hash, allowUpload), so an upload is never skipped because a lookup-only run was joined.
- Click guard, in memory, keyed by (user id, IMDb id including season and episode):
  - Every TorBox play request passes it before anything else. No live claim: this release claims the title. Same release: allowed.
    Another release: `allowUpload` is false. Every request extends the claim when it starts and when it ends: it lasts while a request
    for the title is running and 20 s after the last one ended, up to 5 minutes after it was made. Extending it only at the start let
    another release through when the first request took longer than 20 s.
    (60 s was too short: a player that takes 10 s per release got to upload several.)
  - It holds whatever the first request ends in: finished, downloading, queued, failed, slow or cancelled.
  - A click whose request is cancelled before TorBox has answered is finished in the background, because the upload goes on anyway and the player
    may not ask for that release again: wait for the upload, store the last video, report a queued entry with the time of the click. No view.
    At most 3 minutes; shutdown cancels it and waits for it before the database closes.
  - A blocked release that is not on the account gets the placeholder, and records no view.
- Queued: placeholder, plus a background "make room" run (B) that then asks TorBox to start this queue entry.
  It always asks, also when the run freed nothing, failed, or cleanup is off, because TorBox does not say how many slots are free.
  Refused entries are remembered (in memory, at most 100) and tried again on every later run, the newest request first,
  until they have started, left the queue, or were not requested for `queueKeepHours`. An entry nobody clicked is never started.
  - An entry that is missing from the queue is forgotten only when its click is 5 minutes old: TorBox's list can lag behind the upload.
  - The start comes after the cleanup, or before it when a slot is known to be free, because the nCore lookups can take minutes.
    Known means: TorBox refused a start earlier, and fewer torrents are active now than then. A start that TorBox may have carried out
    is sent once per run. An early one refused for want of a slot is repeated after the cleanup only when that freed a slot.

### B. Cleanup (`internal/torboxstore`, `internal/ncore`, `internal/scheduler`, `main.go`)

- Migration `00002` on `torbox_torrents`, nullable unless noted. A new upload of the same hash resets `seed_done_at`.
  - `ncore_id` text: written on upload, after the .torrent's hash matched. Never taken from a play request alone, because it decides what may be deleted.
    The cleanup finds missing ids by hash.
  - `last_video_id` text: the IMDb id last played, with `:season:episode` for series. It gives the kind and the last played episode.
  - `last_played_at` integer (ms): when a user last played it. The views go when their user is deleted; this stays.
  - `seed_done_at` integer (ms): when nCore first listed the torrent with `-`. Later deletes rely on it, because the page drops old torrents.
  - `added_by_addon` integer not null default 1. Existing rows get 2, "not settled": the old release wrote a row right after its upload, but also
    for a torrent that was on the account already, and never refreshed `created_at`. Settled once, before the torrent is listed, stopped or deleted,
    and before a row with id 0 takes an id (which moves `created_at`): TorBox's `created_at` (never `cached_at`) more than 10 minutes before the row's,
    missing or unreadable means 0, else 1. A torrent that is not on the account stays 2 and is left alone.
  - Down first deletes the rows with `added_by_addon` 0. After another Up they would count as the addon's.
- Ownership: a row alone does not prove that the addon added the torrent. Before an upload, look the hash up in `mylist` and the queue, in parallel.
  - Found: no upload. A new row gets `added_by_addon` 0; an existing row for the same copy keeps its value.
  - Same copy means the same TorBox id. A row with an id whose torrent is on the account under another id, or in the queue, is stale:
    somebody else added that copy, so it gets `added_by_addon` 0. A row with id 0 takes the id it finds and keeps its value:
    TorBox has started the queued torrent. Both set `created_at` to now and clear `seed_done_at`.
  - A row with id 0 takes any copy, also one added by hand after the queue entry was removed by hand. So it is dropped after two runs at least 1 h apart
    that read both lists and found the torrent in neither. A sighting, a request or a new upload starts this over.
  - Not found: write the row with id 0 and `added_by_addon` 1 *before* uploading, so an upload whose answer is lost still counts as the addon's.
  - An "already exists" or "already queued" answer to that upload means someone else added it in between: set 0, unless the row was 1 with id 0 before this run.
    Only TorBox's error code and detail decide this, never the message with the torrent's name.
  - Undo the row only when TorBox itself refused the upload (an error code and a status below 500). After anything else TorBox may have the torrent.
  - Wherever section B or C says "the addon added it" or "a row exists", it means `added_by_addon` = 1. Nothing else is ever stopped or deleted.
- Settings, new columns on `configuration` in the same migration, with defaults. In the API they are one object, `torboxCleanup`:
  | Field | Default | Allowed |
  |---|---|---|
  | `filmKeepHours` | 12 | 6 to 720 (the addon cannot see that a film is still playing) |
  | `seriesKeepDays` | 14 | 1 to 365 |
  | `queueKeepHours` | 24 | 1 to 720 |
  | `stopSeedingSeries` | true | true, false |
  Read from the stored configuration at the start of every run, so a change needs no restart. The server validates the ranges.
  The periods named below are these settings. Not configurable, because they protect against a hit'n'run: the 24 h minimum age and "nCore lists it with `-`".
- Kind: series when `last_video_id` has a season and episode, film when it has none. Unknown (NULL) is treated as a series, the rule that keeps more.
- `ncore.SeedStatus`: nCore id to "still owes seeding", from `hitnrun.php`. Non-2xx, or a page that is not the hit'n'run page, is an error.
  It reads both views (`showall=false` and `showall=true`, same title): only the second has the finished torrents. Owing in either wins.
  A row that owes seeding but has no usable id is an error.
  `SeedRequiredIDs` uses the same check on `showall=false`, so the local cleanup is protected as well.
- Seeding is done only when all hold: the addon added it, TorBox reports the torrent finished, it was added at least 24 h ago,
  and nCore lists it with `-`. Missing from the page, unknown nCore id or any error: not done.
  - The 24 h count from the latest of the row's `created_at` and TorBox's `created_at` and `cached_at`. Present but unreadable: keep.
  - The result is stored in `seed_done_at` as soon as it is seen, whether or not anything is due.
  - A run that is about to stop or delete a torrent checks the page again. Owing now: clear `seed_done_at` and keep it.
    Not listed: the stored value counts. Page unreadable: no stop and no torrent delete in this run; the queue is still handled.
- With seeding done:
  - Film: delete once nobody requested it for `filmKeepHours` (the player streams from the CDN, so the addon cannot see that a film is still playing).
  - Series: with `stopSeedingSeries`, `stop_seeding` at once if TorBox still has it active, even while it is being watched.
    Delete once nobody requested any episode for `seriesKeepDays`.
  - No recorded view counts from the time the torrent was added.
- `stop_seeding` is an operation of the public API: its INVALID_OPTION message lists it. If it fails, log it and keep the torrent. Never fall back to deleting.
- Right before each step the row is read again. The step is dropped when the row's `created_at` changed (uploaded again) or `seed_done_at` is gone,
  and a delete also when there was a play. The row of a deleted torrent is dropped only if it is still the same. `all: true` is never sent to TorBox.
- Queue entries are deleted when the addon added them and nobody requested them for `queueKeepHours`.
- nCore's page is read at most once per run, and only when a finished torrent older than 24 h has no `seed_done_at` or something is about to be stopped or deleted.
  Missing nCore ids are looked up by hash, the newest first, at most 30 per run. A failed lookup is tried again by a later run, after the ids that have not failed, unless the torrent is gone from nCore.
  The on-disk details store answers first and keeps what was fetched, so restarts do not repeat the lookups.
- Runs at startup, hourly and after a queued play, never twice at once, and stops at shutdown. Only when the target is TorBox and `delete_after_hitnrun` is on.
  The local cleanup keeps its cron schedule.

### C. API and UI

- Admin list in TorBox mode: a state per torrent (downloading, queued, seeding, finished), including queued entries,
  and the last played episode with its date ("S02E05, 3 days ago").
- Not included: how far into an episode the user got. TorBox streams go past the addon; Trakt could supply it later.
- `/torrents/unnecessary` (GET, DELETE) and `DELETE /torrents/{infoHash}` act on TorBox in TorBox mode, only for torrents the addon added (another copy of such a torrent is a 404).
  The UI warns that a manual delete can cause a hit'n'run.
- Settings form (and setup, with the defaults filled in): the four `torboxCleanup` fields, shown when the target is TorBox and
  cleanup after hit'n'run is on. Update `openapi.yaml` and the generated client types.
- Dropped: slots in use, and marking releases that would be queued. The API reports no slot count, so both would be guesses.

## Before the commit is pushed

1. All server and client checks pass, and an independent review of the whole diff is done.
2. The owner starts the new build and plays one uncached film with the slots full: exactly one queue entry.
3. `stop_seeding` works on one real series torrent: the slot frees up and an episode still plays.

Result on 2026-12-31, on the owner's account: `stop_seeding` was accepted for three torrents, their
slots came free and the files stayed. One click added one torrent, which downloaded and played. Not yet
seen for real: a click with all slots full (queue entry, then start once a slot is free).
