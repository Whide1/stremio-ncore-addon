package config

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
)

type Store struct {
	DB              *sql.DB
	Users           *user.Store
	HTTPSPort       int
	LocalIPHostname string
}

const selectConfig = `SELECT id, local_ip, remote_url, delete_after_hitnrun, delete_after_hitnrun_cron,
	download_target, torbox_api_key IS NOT NULL AND torbox_api_key != '',
	torbox_cleanup_film_keep_hours, torbox_cleanup_series_keep_days, torbox_cleanup_queue_keep_hours,
	torbox_cleanup_stop_seeding_series FROM configuration ORDER BY id LIMIT 1`

// Get returns nil, nil when there is no configuration row.
func (s *Store) Get(ctx context.Context) (*Config, error) {
	var c Config
	var remote sql.NullString
	err := s.DB.QueryRowContext(ctx, selectConfig).Scan(&c.ID, &c.LocalIP, &remote,
		&c.DeleteAfterHitnrun, &c.DeleteAfterHitnrunCron, &c.DownloadTarget, &c.HasTorboxAPIKey,
		&c.TorboxCleanup.FilmKeepHours, &c.TorboxCleanup.SeriesKeepDays, &c.TorboxCleanup.QueueKeepHours,
		&c.TorboxCleanup.StopSeedingSeries)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if remote.Valid {
		c.RemoteURL = &remote.String
	}
	c.LocalURL = LocalURL(c.LocalIP, s.HTTPSPort, s.LocalIPHostname)
	return &c, nil
}

// TorboxAPIKey is server-only: never return it in a response. It returns ""
// when none is stored.
func (s *Store) TorboxAPIKey(ctx context.Context) (string, error) {
	var key sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT torbox_api_key FROM configuration ORDER BY id LIMIT 1`).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key.String, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ErrAlreadyConfigured is returned by Setup when a configuration row exists.
var ErrAlreadyConfigured = errors.New("config already exists")

// Setup inserts the configuration row and the admin user in one transaction.
func (s *Store) Setup(ctx context.Context, req SetupRequest) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM configuration`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadyConfigured
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO configuration (local_ip, remote_url, delete_after_hitnrun, delete_after_hitnrun_cron, download_target, torbox_api_key,
		 torbox_cleanup_film_keep_hours, torbox_cleanup_series_keep_days, torbox_cleanup_queue_keep_hours,
		 torbox_cleanup_stop_seeding_series)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		req.LocalIP, nullable(req.RemoteURL), req.DeleteAfterHitnrun.Enabled, req.DeleteAfterHitnrun.Cron,
		req.DownloadTarget, nullable(req.TorboxAPIKey),
		req.TorboxCleanup.FilmKeepHours, req.TorboxCleanup.SeriesKeepDays, req.TorboxCleanup.QueueKeepHours,
		req.TorboxCleanup.StopSeedingSeries)
	if err != nil {
		return err
	}
	if _, err := s.Users.Create(ctx, tx, req.Admin, user.RoleAdmin); err != nil {
		return err
	}
	return tx.Commit()
}

// Update changes row 1. An empty TorboxAPIKey keeps the stored key.
func (s *Store) Update(ctx context.Context, req UpdateRequest) (*Config, error) {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE configuration SET local_ip = ?, remote_url = ?, delete_after_hitnrun = ?,
		 delete_after_hitnrun_cron = ?, download_target = ?, torbox_api_key = COALESCE(?, torbox_api_key),
		 torbox_cleanup_film_keep_hours = ?, torbox_cleanup_series_keep_days = ?,
		 torbox_cleanup_queue_keep_hours = ?, torbox_cleanup_stop_seeding_series = ?
		 WHERE id = 1`,
		req.LocalIP, nullable(req.RemoteURL), req.DeleteAfterHitnrun.Enabled, req.DeleteAfterHitnrun.Cron,
		req.DownloadTarget, nullable(req.TorboxAPIKey),
		req.TorboxCleanup.FilmKeepHours, req.TorboxCleanup.SeriesKeepDays, req.TorboxCleanup.QueueKeepHours,
		req.TorboxCleanup.StopSeedingSeries)
	if err != nil {
		return nil, err
	}
	return s.Get(ctx)
}
