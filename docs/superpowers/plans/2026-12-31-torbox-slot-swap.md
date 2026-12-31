# TorBox: pause a seeding torrent to make room for a new download

Status: implemented and reviewed. `resume` has not been tried on the real account yet.

## The request (owner, 2026-12-31)

When somebody plays a film while every TorBox slot is taken: stop seeding the addon's torrent with the most
seeding time left, start the download, and resume the old torrent's seeding when the download has finished.

## Facts (read-only look at the account and TorBox's API, 2026-12-31)

- `controltorrent` has `stop_seeding` and `resume`. `resume` has not been tried on a stopped torrent yet.
- `mylist` has `eta` in seconds. For a finished torrent it is TorBox's seeding time left (about 14 days at first).
  It is frozen while the state is `stopped seeding` (`active` false, `download_finished` true).
- Downloading and seeding torrents both hold a slot. **So a finished download keeps the slot it got**, and there may be
  no slot for the old torrent at that moment.
- TorBox looks at its own queue every 3 hours only, and a forced start takes effect at once, so a freed slot is ours.

## Rules

1. The swap happens only after TorBox refused to start a clicked queue entry with `ACTIVE_LIMIT`, after the cleanup had its chance to free
   a slot. It works whether or not "delete after hit'n'run" is on, but only when the target is TorBox.
2. Candidates: the addon's own torrents (`added_by_addon` = 1 after `settleOwners`, same TorBox id), finished and active.
   Never a torrent that somebody else added, that is still downloading, or that is a clicked one.
   One past its hit'n'run (`seed_done_at`, refreshed from nCore's page when there is a choice) goes before all others (owner's decision, 2026-12-31).
   Then the one with the largest `eta` is paused; equal or unknown `eta`: the newest one. Unknown sorts last.
3. A click pauses one torrent at most: while some row has `seed_paused_for` = its hash, no other is stopped for it. A pause from before the
   clicked row's `created_at` was for an earlier copy and does not count. When TorBox refuses a stop for a reason that can lie in that torrent
   (`torbox.RefusedItem`), the next candidate is tried. A torrent that is stored as paused is never a candidate.
4. The pause is stored **before** `stop_seeding` is sent, so a crash or a lost answer cannot make the addon forget it. It is undone only when
   TorBox itself refused (`torbox.Refused`). `seed_paused_id` keeps the TorBox id of the stopped torrent: a new upload resets `torbox_id`, but the
   pause ends only when another id shows up.
5. The old torrent is resumed once the download it was paused for has finished, failed or is gone, or 24 hours after the pause. If TorBox refuses because
   every slot is taken, it is tried again when fewer torrents are active, or after an hour. **Nothing is stopped to make room for a resume**: the new torrent owes seeding too.
6. Clicked queue entries go before resumes.
7. A pause is over only when two looks in a row, at least 2 minutes apart, find the torrent active, or when it has been missing for 7 days. While no resume was
   sent (or not refused), "active" counts only an hour (`slotGrace`) after the stop. An empty list never counts as missing.
8. Any doubt (error, odd list) changes nothing, and the pause stays stored.
9. When another click is started in the slot, the pause is handed over to it (`seed_paused_for`), so that the waiting click may have another torrent paused.
10. Resuming works with any download target while a TorBox API key is stored. Everything else (pausing, starting, cleaning up) needs the target TorBox.
11. A series past its hit'n'run that the cleanup would stop again keeps its pause and is not resumed while those settings hold.
12. Before a torrent is stopped, the start is tried once more after the cleanup, or 3 times when the cleanup freed a slot.

The sections below are the original plan. Where they differ from these rules (after a review), the rules and the code count.

## A. Server (`server/`)

### Migration `internal/db/migrations/00003_torbox_seed_pause.sql`

Up: `ALTER TABLE torbox_torrents ADD COLUMN seed_paused_at integer` (ms, NULL = not paused) `ADD COLUMN seed_paused_for text`
(lowercase info hash of the download it made room for) and `ADD COLUMN seed_paused_id integer` (TorBox id of the stopped torrent). Down drops all three. Update `latestVersion` and the migration tests in `db_test.go`.

### `internal/torbox/torbox.go`

- `Torrent.SeedLeft time.Duration` from `eta` (seconds), 0 when missing, negative or not a number. Decode `eta` as `any`: an odd value must not fail the list.
- `ResumeTorrent(ctx, key, id)`: `controltorrent` with `resume`, like `StopSeeding`. Never send `all`.

### `internal/torboxstore`

- `cleanupRow` and `loadRows` get `pausedAt sql.NullInt64`, `pausedFor sql.NullString`.
- `claim` (its ON CONFLICT part) and `relink` set both columns to NULL: they are about another copy.
- New file `pause.go`:
  - `(s *Store) pauseSeeding(ctx, clicked string, wanted map[string]bool) (paused bool, err error)`, under `cleanMu`: rules 2 to 4. Reads rows, `ListAll`, `ListQueued`
    fresh. The UPDATE of the row is conditional on `info_hash`, `torbox_id` and `created_at`, and nothing is stopped unless it changed exactly one row.
    Logs INFO with the names' torrent and "paused seeding to make room".
  - `(s *Store) resumeSeeding(ctx, isWanted func(hash string) bool, st *resumeState)`, under `cleanMu`. First a DB query for paused rows: none means no TorBox call at all.
    Settings with another target: return. Then `ListAll` and `ListQueued` (an error: log at WARN, return). For each paused row, those without `seed_done_at` first, then the longest paused:
    1. Its torrent is not on the account (`row.active` finds none): clear the pause.
    2. Paused less than `clickGrace` ago: skip. TorBox's list can lag, so `active` may still be the old value.
    3. Active: clear the pause, log INFO "Seeding again".
    4. A clicked entry (`isWanted`) is in the queue: skip, slots are for clicks first.
    5. The download `pausedFor` is on the account, active, unfinished and not failed: skip.
    6. The cleanup would stop it again at once (cleanup enabled, `StopSeedingSeries`, not a film, `seed_done_at` set): clear the pause, log it.
    7. Else `ResumeTorrent`. Do not repeat a resume that was accepted or refused within `resumeRetry` (1 hour), except after an `ACTIVE_LIMIT` refusal when fewer
       torrents are active now than at the refusal. After `ACTIVE_LIMIT`, stop trying others in this run.
       This memory (`resumeState`) is in memory only; after a restart one extra try is harmless.
- `runner.go`:
  - `job`: cleanup and starts as today. When the start is refused for a full account (`early.full` with nothing freed, or `late.full`), call the new `makeRoom`.
  - `makeRoom`: for each clicked entry still in the queue, the newest first: `pauseSeeding`; when it paused one, `startWanted`, and while that is still `full`, wait
    `slotWait` (5 s, a field so that tests can set it to 0; ends with ctx) and try again, 3 tries in all. Stop when nothing can be paused or ctx ends. A start that TorBox may have carried out is still sent once per run
    (the `skip`/`sent` map). Keep `fullAt` right: it is the number of active torrents at the refusal, before the pause.
  - A second `runner` with a 2 minute interval runs `startEarly` + `resumeSeeding`, only while there are paused rows. It must not read nCore. `startEarly` is there so that a click whose
    slot came free late is started without waiting for the hourly run.
  - The two jobs never overlap: one mutex on `Cleanup`, because a resume must not take the slot between a stop and the start. Entering must not block shutdown.
  - `Stop` cancels both runners, and its context is done when both have ended.
- `Stats`: state `paused` for a finished, inactive torrent with `seed_paused_at` set.

### Tests (fakes only, never the real account)

The fake TorBox gets `eta` and `resume` (refused with `ACTIVE_LIMIT` when `slots` are full, else active). At least:
the most seeding time left is chosen; foreign, unfinished, inactive and unsettled-foreign torrents never; unknown eta; nothing to pause; the cleanup freed a slot, so no pause;
cleanup switched off; one pause per click; two clicks; slot released late; stop refused (pause undone) and stop answer lost (pause kept); the row is written before the stop;
not resumed while downloading; resumed when finished, failed or gone; refused resume repeated only after a slot is free or an hour; accepted resume that never becomes active;
clicked entry before resume; restart (new `Cleanup`) still resumes; re-upload and relink clear the pause; done series is not resumed; no TorBox call without paused rows; no nCore call by the 2 minute job;
local target; shutdown during `slotWait`; `Stats` state. Existing tests keep passing; change one only when the new rule makes its expectation wrong, and say which.

## B. API and UI

- `openapi.yaml`: `state` enum gets `paused`; the `Summary.State` comment as well. Regenerate `schema.gen.ts` with `pnpm api:types`.
- `torrent-row.tsx`: badge `paused` → label "Seeding paused", variant `warning`. Test it next to the other states.

## C. Docs

- `server/README.md`: the TorBox cleanup list of differences (a new item for the pause; migration 00003 where 00002 is described, if needed). `README.md`: one line in "How it works" of TorBox.

## Before relying on it

The owner checks once on the real account, with all slots full: play an uncached film, one torrent becomes "Seeding paused", the film downloads, and the old
torrent seeds again when a slot is free. Unproven until then: that `resume` restarts a stopped torrent, and what TorBox answers to it when every slot is taken.
