// Command gen regenerates the gorm/gen query layer in
// internal/api/repository from the models. Run it after changing a model:
//
//	make gen
package main

import (
	"context"
	"log/slog"
	"os"

	"gorm.io/gen"

	"gosync/internal/config"
	"gosync/internal/database"
	"gosync/internal/models"
)

func main() {
	if err := config.Load(); err != nil {
		slog.Error("loading config", "err", err)
		os.Exit(1)
	}

	db, err := database.Open(context.Background(), config.Get().DatabaseURL())
	if err != nil {
		slog.Error("connecting to database", "err", err)
		os.Exit(1)
	}
	defer database.Close(db)

	g := gen.NewGenerator(gen.Config{
		OutPath:           "internal/api/repository",
		Mode:              gen.WithDefaultQuery | gen.WithQueryInterface,
		FieldNullable:     true,
		FieldCoverable:    true,
		FieldWithIndexTag: true,
		FieldWithTypeTag:  true,
	})
	g.UseDB(db)

	g.ApplyBasic(
		models.User{},
		models.RefreshToken{},
		models.Library{},
		models.LibraryMember{},
		models.Device{},
		models.DeviceSyncState{},
		models.Directory{},
		models.File{},
		models.FileHead{},
		models.FileVersion{},
		models.FileVersionParent{},
		models.Event{},
		models.Blob{},
		models.LibraryBlob{},
		models.VersionChunk{},
	)

	g.Execute()
}
