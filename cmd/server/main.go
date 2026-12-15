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
	"gosync/internal/push"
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
	blobs.SetUserQuota(cfg.UserQuota())
	if pool, ok := store.(*storage.Pool); ok {
		n, err := blobs.AdoptLegacyKeys(ctx, pool.LegacyPrefix())
		if err != nil {
			return fmt.Errorf("recording content's bucket: %w", err)
		}
		if n > 0 {
			slog.Info("recorded the bucket of content stored before bucket pooling", "count", n, "bucket", pool.Legacy())
		}
	}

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

	pushes := service.NewPushService(db)
	if cfg.PushEnabled() {
		apns, err := push.New(push.Config{
			KeyPEM: cfg.APNSKey(), KeyID: cfg.APNSKeyID(), TeamID: cfg.APNSTeamID(), Topic: cfg.APNSTopic(),
		})
		if err != nil {
			return fmt.Errorf("APNS_KEY: %w", err)
		}
		pushes.SetSender(apns, cfg.PushInterval())
		slog.Info("push notifications: on", "topic", cfg.APNSTopic(), "interval", cfg.PushInterval().String())
	} else {
		slog.Info("push notifications: off (APNS_KEY is not set)")
	}
	if cfg.OpenRegistration() {
		slog.Info("sign-up: open to anyone (OPEN_REGISTRATION=true)")
	} else {
		slog.Info("sign-up: by invitation from an admin")
	}

	files := service.NewFileService(db, broker)
	files.SetVersionRules(cfg.MinVersionInterval(), cfg.MaxSquashWindow())

	handler := router.New(router.Deps{
		DB: db,
		Auth: service.NewAuthService(db, service.AuthConfig{
			JWTSecret:  cfg.JWTSecret(),
			AccessTTL:  cfg.AccessTokenTimeout(),
			RefreshTTL: cfg.RefreshTokenTimeout(),

			OpenRegistration: cfg.OpenRegistration(),
		}),
		Devices:       service.NewDeviceService(db, libraries),
		Libraries:     libraries,
		Directories:   service.NewDirectoryService(db, broker),
		Files:         files,
		Stars:         service.NewStarService(db),
		Sync:          syncSvc,
		Blobs:         blobs,
		Pushes:        pushes,
		UserQuota:     cfg.UserQuota(),
		InvitationTTL: cfg.InvitationTTL(),
		Limits:        service.NewRateLimits(db),
		JWTSecret:     cfg.JWTSecret(),
		Logger:        logger,

		InsecureCookies: !cfg.CookieSecure(),
		DownloadLinkTTL: cfg.DownloadLinkTTL(),
		TrustedProxies:  trusted,
	})

	go service.ListenHeads(ctx, cfg.DatabaseURL(), db, broker)
	go syncSvc.RunPruner(ctx, cfg.EventPruneInterval(), cfg.EventRetentionCount(), cfg.EventRetentionAge())
	go blobs.RunGC(ctx, cfg.BlobGCInterval(), cfg.BlobGCGrace())
	go blobs.RunVerifier(ctx, cfg.ContentVerifyInterval(), cfg.ContentVerifyRate())
	if cfg.PushEnabled() {
		go pushes.RunSender(ctx, cfg.PushPollInterval())
	}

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

// newStorage opens the configured content storage: one local directory,
// or a pool of S3 buckets (PROTOCOL.md §14.5).
func newStorage(cfg config.Config) (storage.Storage, error) {
	if cfg.StorageBackend() == "s3" {
		slog.Info("content storage: s3", "endpoint", cfg.S3Endpoint(),
			"buckets", cfg.S3Buckets(), "read_only_buckets", cfg.S3ReadOnlyBuckets())
		var members []storage.Member
		add := func(bucket string, writable bool) error {
			s, err := storage.NewS3(storage.S3Config{
				Endpoint:        cfg.S3Endpoint(),
				Region:          cfg.S3Region(),
				Bucket:          bucket,
				AccessKeyID:     cfg.S3AccessKeyID(),
				SecretAccessKey: cfg.S3SecretAccessKey(),
				Prefix:          cfg.S3Prefix(),
			})
			members = append(members, storage.Member{Name: bucket, Store: s, Writable: writable})
			return err
		}
		for _, b := range cfg.S3Buckets() {
			if err := add(b, true); err != nil {
				return nil, err
			}
		}
		for _, b := range cfg.S3ReadOnlyBuckets() {
			if err := add(b, false); err != nil {
				return nil, err
			}
		}
		return storage.NewPool(members)
	}
	slog.Info("content storage: local", "dir", cfg.StorageDir())
	return storage.NewLocal(cfg.StorageDir())
}
