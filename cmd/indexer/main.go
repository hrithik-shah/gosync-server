// Command indexer reads the text of stored files, so search can look
// inside them (api/PROTOCOL.md §20.3). Run one or more beside the server,
// with the same database and content storage settings, and the INDEX_*
// settings in .env.example. PDFs need poppler's pdftotext.
//
//	indexer        read content until stopped
//	indexer once   read everything waiting, then exit
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"gosync/internal/api/service"
	"gosync/internal/config"
	"gosync/internal/database"
	"gosync/internal/indexer"
	"gosync/internal/setup"
)

func main() {
	if err := run(); err != nil {
		slog.Error("indexer failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	once := false
	switch args := os.Args[1:]; {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "once":
		once = true
	default:
		return errors.New("usage: indexer [once]")
	}

	if err := config.Load(); err != nil {
		return err
	}
	cfg := config.Get()
	logger, err := setup.Logger(cfg)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)
	if err := cfg.ValidateForIndexer(); err != nil {
		return err
	}

	db, err := database.Open(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer database.Close(db)
	store, err := setup.Storage(cfg)
	if err != nil {
		return err
	}
	if err := store.Ping(ctx); err != nil {
		return fmt.Errorf("content storage: %w", err)
	}

	x := &indexer.Extractor{
		MaxFileSize: cfg.IndexMaxFileSize(),
		MaxText:     int(cfg.IndexMaxText()),
		PDFToText:   pdfToText(cfg.IndexPDFToText()),
	}
	ix := indexer.New(db, service.NewBlobService(db, store, cfg.MaxFileSize(), 0), x, cfg.IndexTimeout())

	if once {
		if _, err := ix.Prepare(ctx); err != nil {
			return err
		}
		if _, _, err := ix.Sweep(ctx); err != nil {
			return err
		}
		n, err := ix.Drain(ctx)
		slog.Info("read the content that was waiting", "count", n)
		return err
	}
	slog.Info("indexer running", "workers", cfg.IndexWorkers(), "max_file_size", cfg.IndexMaxFileSize(),
		"max_text", cfg.IndexMaxText(), "timeout", cfg.IndexTimeout().String())
	ix.Run(ctx, cfg.IndexWorkers(), cfg.IndexPollInterval(), cfg.IndexSweepInterval())
	slog.Info("indexer stopped")
	return nil
}

// pdfToText finds the pdftotext command, or says PDFs won't be read.
func pdfToText(name string) string {
	if name == "" {
		slog.Info("PDFs: not read (INDEX_PDFTOTEXT=none)")
		return ""
	}
	path, err := exec.LookPath(name)
	if err != nil {
		slog.Warn("PDFs: not read, pdftotext isn't installed; install poppler-utils, or set INDEX_PDFTOTEXT", "command", name)
		return ""
	}
	slog.Info("PDFs: read with pdftotext", "command", path)
	return path
}
