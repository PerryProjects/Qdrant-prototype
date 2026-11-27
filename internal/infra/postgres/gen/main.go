// Command gen generates the typed gorm models and query API (../model, ../query) from a migrated
// database. Run it with `task gen:db` after changing db/schema.sql and applying the new migration.
package main

import (
	"log"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gen"
	"gorm.io/gorm"
)

func main() {
	dsn := os.Getenv("GEN_DSN")
	if dsn == "" {
		log.Fatal("GEN_DSN must point at a database that has all migrations applied")
	}
	db, err := gorm.Open(postgres.Open(dsn))
	if err != nil {
		log.Fatal(err)
	}

	g := gen.NewGenerator(gen.Config{
		OutPath:       "internal/infra/postgres/query",
		ModelPkgPath:  "internal/infra/postgres/model",
		Mode:          gen.WithDefaultQuery | gen.WithQueryInterface,
		FieldNullable: true, // nullable columns become pointers
	})
	g.UseDB(db)
	g.WithImportPkgPath("github.com/google/uuid")
	g.WithDataTypeMap(map[string]func(gorm.ColumnType) string{
		"uuid": func(gorm.ColumnType) string { return "uuid.UUID" },
	})
	g.ApplyBasic(
		g.GenerateModel("users"),
		g.GenerateModel("refresh_tokens"),
		g.GenerateModel("images"),
		g.GenerateModel("rate_limits"),
	)
	g.Execute()
}
