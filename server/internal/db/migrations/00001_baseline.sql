-- +goose Up
-- Baseline: the schema the TypeScript server's 9 Drizzle migrations end at.
-- Every statement is IF NOT EXISTS so it is a no-op on a database the TS server already migrated.

CREATE TABLE IF NOT EXISTS `configuration` (
	`id` INTEGER PRIMARY KEY AUTOINCREMENT,
	`local_ip` TEXT NOT NULL,
	`remote_url` TEXT,
	`delete_after_hitnrun` INTEGER NOT NULL DEFAULT 0,
	`delete_after_hitnrun_cron` TEXT NOT NULL DEFAULT '0 2 * * *',
	`download_target` text DEFAULT 'local' NOT NULL,
	`torbox_api_key` text
);

CREATE TABLE IF NOT EXISTS `users` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`username` text NOT NULL,
	`password_hash` text NOT NULL,
	`role` text NOT NULL,
	`preferred_resolutions` text NOT NULL,
	`preferred_language` text NOT NULL,
	`token` text DEFAULT '' NOT NULL,
	`token_rotated_at` integer DEFAULT 1 NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS `users_username_unique` ON `users` (`username`);

CREATE TABLE IF NOT EXISTS `sessions` (
	`id` text PRIMARY KEY NOT NULL,
	`user_id` integer NOT NULL,
	`expires_at` integer NOT NULL,
	FOREIGN KEY (`user_id`) REFERENCES `users`(`id`) ON UPDATE cascade ON DELETE cascade
);

CREATE TABLE IF NOT EXISTS `torrents` (
	`info_hash` text PRIMARY KEY NOT NULL,
	`type` text NOT NULL,
	`name` text NOT NULL,
	`bitfield` blob NOT NULL,
	`torrent_file` blob NOT NULL,
	`imdb_id` text NOT NULL
);

CREATE TABLE IF NOT EXISTS `users_torrents` (
	`user_id` integer NOT NULL,
	`torrent_info_hash` text NOT NULL,
	`created_at` integer DEFAULT (unixepoch('subsec') * 1000) NOT NULL,
	`updated_at` integer DEFAULT (unixepoch('subsec') * 1000) NOT NULL,
	CONSTRAINT `users_torrents_pk` PRIMARY KEY(`user_id`, `torrent_info_hash`),
	CONSTRAINT `users_torrents_user_id_users_id_fk` FOREIGN KEY (`user_id`) REFERENCES `users`(`id`) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS `torbox_torrents` (
	`info_hash` text PRIMARY KEY,
	`torbox_id` integer NOT NULL,
	`created_at` integer DEFAULT (unixepoch('subsec') * 1000) NOT NULL
);

-- +goose Down
