// Command gen generates the typed gorm models and query API (../model, ../query) from a migrated
// database. Run it with `task gen:db` after changing db/schema.sql and applying the new migration.
package main

import (
	"log"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gen"
	"gorm.io/gen/field"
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
	g.WithImportPkgPath("github.com/google/uuid", "gorm.io/datatypes")
	g.WithDataTypeMap(map[string]func(gorm.ColumnType) string{
		"uuid": func(gorm.ColumnType) string { return "uuid.UUID" },
	})
	g.ApplyBasic(
		g.GenerateModel("users"),
		g.GenerateModel("refresh_tokens"),
		g.GenerateModel("images"),
		g.GenerateModel("email_templates",
			gen.FieldType("categories", "datatypes.JSONSlice[string]"),
			gen.FieldType("tags", "datatypes.JSONSlice[string]"),
			gen.FieldType("tonality", "datatypes.JSONSlice[string]"),
		),
		g.GenerateModel("template_groups"),
		g.GenerateModel("boards"),
		g.GenerateModel("board_items"),
		// gen cuts the column default at the "::" of its cast; GORM only needs to know that there is one (it then
		// leaves a zero window_start out of the INSERT, so the database clock picks the window).
		g.GenerateModel("rate_limits", gen.FieldGORMTag("window_start", func(tag field.GormTag) field.GormTag {
			return tag.Set("default", "date_trunc('minute', now())")
		})),
	)
	g.Execute()
}
