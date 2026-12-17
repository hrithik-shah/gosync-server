// Package setup builds what the server and the indexer both need from the
// configuration: the log and content storage.
package setup

import (
	"log/slog"
	"os"
	"strings"

	"gosync/internal/config"
	"gosync/internal/storage"
)

// Logger is the log the configuration asks for: text or JSON on stdout.
func Logger(cfg config.Config) (*slog.Logger, error) {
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

// Storage opens the configured content storage: one local directory,
// or a pool of S3 buckets (PROTOCOL.md §14.5).
func Storage(cfg config.Config) (storage.Storage, error) {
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
