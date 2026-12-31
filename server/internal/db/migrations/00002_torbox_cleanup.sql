-- +goose Up
-- TorBox cleanup: what the addon needs to know about the torrents it added,
-- and the cleanup settings. This ends the rollback path to the TS server's image:
-- its Drizzle code does not know these columns.

ALTER TABLE `torbox_torrents` ADD COLUMN `ncore_id` text;
ALTER TABLE `torbox_torrents` ADD COLUMN `last_video_id` text;
ALTER TABLE `torbox_torrents` ADD COLUMN `seed_done_at` integer;
-- When a user last played it. The views in users_torrents say the same per user,
-- but go with the user.
ALTER TABLE `torbox_torrents` ADD COLUMN `last_played_at` integer;
-- 1: the addon added the torrent. 0: it was already on the account. 2: a row
-- from before this migration, which can be either. The addon settles it by
-- TorBox's created_at when it next sees the torrent, and until then leaves the
-- torrent alone.
ALTER TABLE `torbox_torrents` ADD COLUMN `added_by_addon` integer NOT NULL DEFAULT 1;
UPDATE `torbox_torrents` SET `added_by_addon` = 2;

ALTER TABLE `configuration` ADD COLUMN `torbox_cleanup_film_keep_hours` integer NOT NULL DEFAULT 12;
ALTER TABLE `configuration` ADD COLUMN `torbox_cleanup_series_keep_days` integer NOT NULL DEFAULT 14;
ALTER TABLE `configuration` ADD COLUMN `torbox_cleanup_queue_keep_hours` integer NOT NULL DEFAULT 24;
ALTER TABLE `configuration` ADD COLUMN `torbox_cleanup_stop_seeding_series` integer NOT NULL DEFAULT 1;

-- +goose Down
-- Without added_by_addon, and after another Up, a torrent somebody else added
-- would read as the addon's own.
DELETE FROM `torbox_torrents` WHERE `added_by_addon` = 0;

ALTER TABLE `configuration` DROP COLUMN `torbox_cleanup_stop_seeding_series`;
ALTER TABLE `configuration` DROP COLUMN `torbox_cleanup_queue_keep_hours`;
ALTER TABLE `configuration` DROP COLUMN `torbox_cleanup_series_keep_days`;
ALTER TABLE `configuration` DROP COLUMN `torbox_cleanup_film_keep_hours`;

ALTER TABLE `torbox_torrents` DROP COLUMN `added_by_addon`;
ALTER TABLE `torbox_torrents` DROP COLUMN `last_played_at`;
ALTER TABLE `torbox_torrents` DROP COLUMN `seed_done_at`;
ALTER TABLE `torbox_torrents` DROP COLUMN `last_video_id`;
ALTER TABLE `torbox_torrents` DROP COLUMN `ncore_id`;
