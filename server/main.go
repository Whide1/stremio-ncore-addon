// The server command is the Go server of stremio-ncore-addon.
// See server/README.md.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Whide1/stremio-ncore-addon/server/internal/auth"
	"github.com/Whide1/stremio-ncore-addon/server/internal/config"
	"github.com/Whide1/stremio-ncore-addon/server/internal/db"
	"github.com/Whide1/stremio-ncore-addon/server/internal/env"
	"github.com/Whide1/stremio-ncore-addon/server/internal/logging"
	"github.com/Whide1/stremio-ncore-addon/server/internal/manifest"
	"github.com/Whide1/stremio-ncore-addon/server/internal/ncore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/playback"
	"github.com/Whide1/stremio-ncore-addon/server/internal/scheduler"
	"github.com/Whide1/stremio-ncore-addon/server/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/server/internal/telemetry"
	"github.com/Whide1/stremio-ncore-addon/server/internal/tlsserver"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torbox"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torboxstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentengine"
	"github.com/Whide1/stremio-ncore-addon/server/internal/torrentstore"
	"github.com/Whide1/stremio-ncore-addon/server/internal/user"
	"github.com/Whide1/stremio-ncore-addon/server/internal/web"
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
	if err := env.CheckWritable(cfg.AddonDir); err != nil {
		return fmt.Errorf("addon directory check failed: %w", err)
	}

	// Off without an endpoint. A broken setup only costs the telemetry: the
	// server still starts.
	tel, telErr := telemetry.Setup(telemetry.Config{Enabled: cfg.OtelEndpoint != "" && !cfg.OtelDisabled, Version: manifest.Version})
	slog.SetDefault(logging.NewWith(cfg.LogLevel, os.Stderr, tel.LogHandler()))
	if telErr != nil {
		slog.Warn("Telemetry is off: setup failed", "error", telErr)
	}

	ctx, stop := signal.NotifyContext(context.Background(),
		syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()

	database, err := db.Open(ctx, db.PathFor(cfg.AddonDir))
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	// Until the shutdown sequence takes over, startup failures close what
	// was opened (deferred calls run last-in first: engine, then database).
	handedOff := false
	defer func() {
		if !handedOff {
			_ = tel.Shutdown()
		}
	}()
	defer func() {
		if !handedOff {
			_ = database.Close()
		}
	}()

	users := &user.Store{DB: database}
	ncoreClient := ncore.New(cfg.NcoreURL, cfg.NcoreUsername, cfg.NcorePassword)
	ncoreClient.UseDetailsDir(cfg.TorrentCacheDir)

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
	defer func() {
		if !handedOff {
			_ = engine.Close()
		}
	}()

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
	// Canceled as the first shutdown step: streams and the adds they wait
	// for end at once, so the servers can drain within the budget.
	stopping, stopStreams := context.WithCancel(context.Background())
	defer stopStreams()

	// Shares the store's nCore source: one nCore client per process. The
	// cleanup reads nCore's hit'n'run page through the same client.
	tbStore := &torboxstore.Store{DB: database, Torbox: torboxClient, Config: configStore, Ncore: store.Ncore, Hitnrun: ncoreClient}
	// Runs at startup, hourly and when a play finds its torrent queued, and
	// resumes torrents it paused to make room; it stops, and is waited for,
	// before the database closes.
	cleanup := tbStore.StartCleanup(context.Background())
	// Works on after a canceled play; waited for like the cleanup.
	finisher := playback.NewFinisher()

	handler := newRouter(Deps{
		Auth:           &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: database}},
		Users:          users,
		Config:         configStore,
		Torbox:         torboxClient,
		Ncore:          ncoreClient,
		Cinemeta:       &stream.Cinemeta{BaseURL: cfg.CinemetaURL, HTTP: &http.Client{Timeout: 10 * time.Second}},
		Torrents:       store,
		OnConfigChange: sched.Apply,
		TorboxStore:    tbStore,
		OnQueued:       cleanup.OnQueued,
		Finisher:       finisher,
		Stopping:       stopping,
		Web:            webHandler(cfg),
	})
	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	certs := &tlsserver.Certs{Hostname: cfg.LocalIPHostname, KeysURL: cfg.LocalIPKeysURL}
	httpsSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.HTTPSPort),
		Handler:           handler,
		TLSConfig:         &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 10 * time.Second,
		// Handshake failures (scanners, other hostnames) are routine; the
		// certificate fetch logs its own errors.
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}

	// Startup background work stops on shutdown, not only on a signal.
	bgCtx, cancelBackground := context.WithCancel(context.Background())
	defer cancelBackground()
	bgDone := make(chan struct{})
	go func() {
		defer close(bgDone)
		if err := store.LoadExisting(bgCtx); err != nil && bgCtx.Err() == nil {
			slog.Error("Failed to load existing torrents", "error", err)
		}
	}()

	serveErr := make(chan error, 2)
	serve := func(name string, srv *http.Server, serveOn func(net.Listener) error) {
		ln, err := net.Listen("tcp", srv.Addr)
		if err == nil {
			slog.Info(name+" server started", "port", ln.Addr().(*net.TCPAddr).Port)
			err = serveOn(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("%s server: %w", name, err)
		}
	}
	go serve("HTTP", httpSrv, httpSrv.Serve)
	go serve("HTTPS", httpsSrv, func(ln net.Listener) error { return httpsSrv.ServeTLS(ln, "", "") })

	var listenErr error
	select {
	case listenErr = <-serveErr:
		slog.Error("Server listener failed; shutting down", "error", listenErr)
	case <-ctx.Done():
		slog.Info("Received shutdown signal; beginning graceful shutdown.")
	}
	stop() // a second signal kills the process the default way

	handedOff = true
	l := &lifecycle{
		stopStreams:      stopStreams,
		cancelBackground: cancelBackground,
		stopScheduler:    sched.Stop,
		stopCleanup:      cleanup.Stop,
		stopFinisher:     finisher.Stop,
		servers:          []server{httpSrv, httpsSrv},
		background:       bgDone,
		closeEngine:      engine.Close,
		closeDB:          database.Close,
		flushTelemetry:   tel.Shutdown,
	}
	if err := l.shutdown(shutdownTimeout); err != nil {
		return errors.Join(listenErr, fmt.Errorf("graceful shutdown did not complete cleanly: %w", err))
	}
	if listenErr != nil {
		return listenErr
	}
	slog.Info("Graceful shutdown complete.")
	return nil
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

// webHandler answers every path no route matches: the built web UI from
// WEB_DIR, else a proxy to the CLIENT_URL dev server, else 503.
func webHandler(cfg *env.Env) http.Handler {
	if cfg.WebDir != "" {
		return web.Static(cfg.WebDir)
	}
	return web.Handler(cfg.ClientURL, slog.Default())
}
