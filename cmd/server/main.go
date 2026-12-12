// Command server runs the gosync API server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"gosync/internal/api/middleware"
	"gosync/internal/api/router"
	"gosync/internal/api/service"
	"gosync/internal/config"
	"gosync/internal/database"
	"gosync/internal/storage"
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

	store, err := newStorage(cfg)
	if err != nil {
		return err
	}
	if err := store.Ping(ctx); err != nil {
		return fmt.Errorf("content storage: %w", err)
	}
	blobs := service.NewBlobService(db, store, cfg.MaxFileSize(), cfg.LibraryQuota())

	libraries := service.NewLibraryService(db, cfg.LibraryQuota())
	broker := service.NewBroker()
	syncSvc := service.NewSyncService(db, broker)
	trusted, err := middleware.ParseTrustedProxies(cfg.TrustedProxies())
	if err != nil {
		return fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	trusted.Resolve(ctx, 30*time.Second) // hostnames: container addresses change
	if len(cfg.TrustedProxies()) > 0 {
		logger.Info("trusting X-Forwarded-For from proxies", "proxies", cfg.TrustedProxies())
	}
	if !cfg.CookieSecure() {
		logger.Warn("COOKIE_SECURE=false: browser session cookies may be sent over plain HTTP")
	}

	handler := router.New(router.Deps{
		DB: db,
		Auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  cfg.JWTSecret(),
			AccessTTL:  cfg.AccessTokenTimeout(),
			RefreshTTL: cfg.RefreshTokenTimeout(),
		}),
		Devices:     service.NewDeviceService(db, libraries),
		Libraries:   libraries,
		Directories: service.NewDirectoryService(db, broker),
		Files:       service.NewFileService(db, broker),
		Stars:       service.NewStarService(db),
		Sync:        syncSvc,
		Blobs:       blobs,
		JWTSecret:   cfg.JWTSecret(),
		Logger:      logger,

		InsecureCookies: !cfg.CookieSecure(),
		DownloadLinkTTL: cfg.DownloadLinkTTL(),
		TrustedProxies:  trusted,
	})

	go syncSvc.RunPruner(ctx, cfg.EventPruneInterval(), cfg.EventRetentionCount(), cfg.EventRetentionAge())
	go blobs.RunGC(ctx, cfg.BlobGCInterval(), cfg.BlobGCGrace())

	srv := &http.Server{
		Addr:              ":" + cfg.Port(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// Uploads extend their own read deadline as data arrives, and
		// downloads their write deadline (config.TransferIdleTimeout).
		ReadTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute,
		// No WriteTimeout: the sync watch stream is long-lived.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// Shutdown waits for handlers to finish, and watch streams never do
	// on their own: closing the broker ends them.
	srv.RegisterOnShutdown(broker.Close)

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

// newStorage opens the configured content storage.
func newStorage(cfg config.Config) (storage.Storage, error) {
	if cfg.StorageBackend() == "s3" {
		slog.Info("content storage: s3", "endpoint", cfg.S3Endpoint(), "bucket", cfg.S3Bucket())
		return storage.NewS3(storage.S3Config{
			Endpoint:        cfg.S3Endpoint(),
			Region:          cfg.S3Region(),
			Bucket:          cfg.S3Bucket(),
			AccessKeyID:     cfg.S3AccessKeyID(),
			SecretAccessKey: cfg.S3SecretAccessKey(),
			Prefix:          cfg.S3Prefix(),
		})
	}
	slog.Info("content storage: local", "dir", cfg.StorageDir())
	return storage.NewLocal(cfg.StorageDir())
}
