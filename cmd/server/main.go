// Command server runs the gosync API server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gosync/internal/api/router"
	"gosync/internal/api/service"
	"gosync/internal/config"
	"gosync/internal/database"
)

// shutdownTimeout bounds how long in-flight requests get to finish after
// SIGINT/SIGTERM.
const shutdownTimeout = 15 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := config.Load(); err != nil {
		return err
	}
	cfg := config.Get()

	logger, err := newLogger(cfg)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	if err := cfg.ValidateForServer(); err != nil {
		return err
	}

	db, err := database.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer database.Close(db)

	libraries := service.NewLibraryService(db)
	handler := router.New(router.Deps{
		DB: db,
		Auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  cfg.JWTSecret(),
			AccessTTL:  cfg.AccessTokenTimeout(),
			RefreshTTL: cfg.RefreshTokenTimeout(),
		}),
		Devices:   service.NewDeviceService(db, libraries),
		Libraries: libraries,
		JWTSecret: cfg.JWTSecret(),
		Logger:    logger,
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: the sync watch stream (Phase 1) is long-lived.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("server listening", "addr", srv.Addr, "env", cfg.Environment())
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	slog.Info("shutting down", "timeout", shutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	slog.Info("server stopped")
	return nil
}

func newLogger(cfg config.Config) (*slog.Logger, error) {
	level, err := config.ParseLogLevel(cfg.LogLevel())
	if err != nil {
		return nil, err
	}
	opts := &slog.HandlerOptions{Level: level}
	if strings.EqualFold(cfg.LogFormat(), "json") {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts)), nil
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts)), nil
}
