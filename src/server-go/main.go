// The server-go command is the Go port of the stremio-ncore-addon server.
// It is a work in progress on the go-rewrite branch; see src/server-go/README.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/config"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/db"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/env"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/logging"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/scheduler"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

func main() {
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := env.LoadFromOS()
	if err != nil {
		return fmt.Errorf("environment variables validation failed:\n%w", err)
	}

	slog.SetDefault(logging.New(cfg.LogLevel, os.Stderr))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, db.PathFor(cfg.AddonDir))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = database.Close() }()

	users := &user.Store{DB: database}
	ncoreClient := ncore.New(cfg.NcoreURL, cfg.NcoreUsername, cfg.NcorePassword)

	// The engine reports bitfields through the store, which needs the engine.
	store := &torrentstore.Store{
		DB:           database,
		Ncore:        torrentstore.NewNcoreSource(ncoreClient),
		DownloadsDir: cfg.DownloadsDir,
	}
	engine, err := torrentengine.New(torrentengine.Config{
		DownloadsDir:   cfg.DownloadsDir,
		ListenPort:     cfg.TorrentPort,
		UTP:            cfg.UTPEnabled,
		PreloadTorrent: cfg.PreloadTorrentThreshold,
		PreloadFile:    cfg.PreloadTorrentFileThreshold,
		OnBitfield:     func(infoHash string, bf torrentengine.Bitfield) { store.SaveBitfield(infoHash, bf) },
	})
	if err != nil {
		return fmt.Errorf("start torrent engine: %w", err)
	}
	store.Engine = engine
	// Closing the engine flushes bitfields through the store, so it must
	// happen before the database closes (deferred calls run last-in first).
	defer func() { _ = engine.Close() }()

	configStore := &config.Store{
		DB:              database,
		Users:           users,
		HTTPSPort:       cfg.HTTPSPort,
		LocalIPHostname: cfg.LocalIPHostname,
	}
	sched := scheduler.New(func(ctx context.Context) {
		// DeleteUnnecessary logs each deletion and failure itself.
		if _, err := store.DeleteUnnecessary(ctx); err != nil {
			slog.Error("Failed to clean up unnecessary torrents", "error", err)
		}
	})
	if err := applyStoredConfig(ctx, configStore, sched); err != nil {
		slog.Error("Failed to schedule hit-and-run cleanup", "error", err)
	}
	torboxClient := &torbox.Client{BaseURL: cfg.TorboxAPIURL}

	srv := &http.Server{
		Addr: fmt.Sprintf(":%d", cfg.Port),
		Handler: newRouter(Deps{
			Auth:           &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: database}},
			Users:          users,
			Config:         configStore,
			Torbox:         torboxClient,
			Ncore:          ncoreClient,
			Cinemeta:       &stream.Cinemeta{BaseURL: cfg.CinemetaURL, HTTP: &http.Client{Timeout: 10 * time.Second}},
			Torrents:       store,
			OnConfigChange: sched.Apply,
			// Shares the store's nCore source: one nCore client per process.
			TorboxStore: &torboxstore.Store{DB: database, Torbox: torboxClient, Config: configStore, Ncore: store.Ncore},
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("HTTP server started", "port", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	go func() {
		if err := store.LoadExisting(ctx); err != nil {
			slog.Error("Failed to load existing torrents", "error", err)
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)

	// Let a running cleanup finish (it is canceled first) before the engine
	// and database close under it, but never past the shutdown timeout.
	select {
	case <-sched.Stop().Done():
	case <-shutdownCtx.Done():
		slog.Warn("cleanup job still running at shutdown")
	}
	return err
}

// applier receives the stored configuration at startup.
type applier interface{ Apply(*config.Config) }

// applyStoredConfig schedules jobs from the saved configuration; with none
// saved yet, Apply gets nil.
func applyStoredConfig(ctx context.Context, s *config.Store, a applier) error {
	c, err := s.Get(ctx)
	if err != nil {
		return err
	}
	a.Apply(c)
	return nil
}
