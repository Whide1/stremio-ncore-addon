package db

import (
	"context"
	"database/sql"
	"fmt"
)

// drizzleMigrations lists the TS server's Drizzle migration folders (≤ 0.10), in order.
// The list is frozen: the TypeScript server is gone.
// The baseline goose migration corresponds to the end state of all of them.
var drizzleMigrations = []string{
	"20241215160334_setup-db",
	"20250219162023_make-addon-url-optional",
	"20250322102143_--name=store-local-ip-in-db",
	"20250914142910_remove-device-tokens",
	"20251013172811_update-session-user-cascade-rules",
	"20251129205408_add-torrent-table",
	"20260111194153_config-addon-location-splitting",
	"20261116183033_add-updated-at-to-user-torrents",
	"20261212220120_torbox-target",
}

const upgradeHint = "update to the latest TypeScript server version, start it once, then start this server again"

// checkLegacyDrizzle fails if the database was last migrated by an older TS
// release. It only reads __drizzle_migrations; it never writes to it.
func checkLegacyDrizzle(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='__drizzle_migrations'`).Scan(&n); err != nil {
		return fmt.Errorf("check drizzle table: %w", err)
	}
	if n == 0 {
		return nil
	}
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM pragma_table_info('__drizzle_migrations') WHERE name='name'`).Scan(&n); err != nil {
		return fmt.Errorf("inspect drizzle table: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("database was migrated by an older TypeScript server release (no migration names recorded): %s", upgradeHint)
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM __drizzle_migrations WHERE name IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("read drizzle migrations: %w", err)
	}
	defer rows.Close()
	applied := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("read drizzle migrations: %w", err)
		}
		applied[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read drizzle migrations: %w", err)
	}
	for _, want := range drizzleMigrations {
		if !applied[want] {
			return fmt.Errorf("database is missing migration %q: %s", want, upgradeHint)
		}
	}
	return nil
}
