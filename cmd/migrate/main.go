// Command migrate applies the database schema migrations.
//
//	migrate [up|down|status|version|redo|reset]   (default: up)
//
// It reads the same POSTGRES_* settings as the server.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"gosync/internal/config"
	"gosync/internal/database"
)

func main() {
	if err := run(); err != nil {
		slog.Error("migrate failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := config.Load(); err != nil {
		return err
	}

	db, err := database.Open(ctx, config.Get().DatabaseURL())
	if err != nil {
		return err
	}
	defer database.Close(db)

	command, args := "up", []string(nil)
	if len(os.Args) > 1 {
		command, args = os.Args[1], os.Args[2:]
	}
	return database.RunMigrations(ctx, db, command, args...)
}
