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
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/stream"
	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/torbox"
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
	srv := &http.Server{
		Addr: fmt.Sprintf(":%d", cfg.Port),
		Handler: newRouter(Deps{
			Auth:  &auth.Auth{Users: users, Sessions: &auth.Sessions{DB: database}},
			Users: users,
			Config: &config.Store{
				DB:              database,
				Users:           users,
				HTTPSPort:       cfg.HTTPSPort,
				LocalIPHostname: cfg.LocalIPHostname,
			},
			Torbox:   &torbox.Client{BaseURL: cfg.TorboxAPIURL},
			Ncore:    ncore.New(cfg.NcoreURL, cfg.NcoreUsername, cfg.NcorePassword),
			Cinemeta: &stream.Cinemeta{BaseURL: cfg.CinemetaURL, HTTP: &http.Client{Timeout: 10 * time.Second}},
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

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
