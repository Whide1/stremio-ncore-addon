-- +goose Up
-- A torrent whose seeding the addon stopped to make room for a download, and
-- must resume: a torrent left stopped is a hit and run.

-- When it was stopped, in ms. NULL: it is not paused.
ALTER TABLE `torbox_torrents` ADD COLUMN `seed_paused_at` integer;
-- The info hash (lowercase) of the download it made room for.
ALTER TABLE `torbox_torrents` ADD COLUMN `seed_paused_for` text;
-- The TorBox id of the torrent that was stopped. torbox_id is reset by a new
-- upload, which may turn out to be of a torrent that is still there.
ALTER TABLE `torbox_torrents` ADD COLUMN `seed_paused_id` integer;

-- +goose Down
ALTER TABLE `torbox_torrents` DROP COLUMN `seed_paused_id`;
ALTER TABLE `torbox_torrents` DROP COLUMN `seed_paused_for`;
ALTER TABLE `torbox_torrents` DROP COLUMN `seed_paused_at`;
