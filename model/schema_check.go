package model

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"

	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// SchemaCheck remembers a check of the tables that found nothing to change:
// what the program wanted them to be (wantedSchema) and what they were
// (foundSchema). As long as both stay the same, a start need not look at every
// column and index again, which takes hundreds of round trips. The row lives
// in the database it describes, so that a restored backup brings its own.
type SchemaCheck struct {
	Name      string `gorm:"type:varchar(32);primaryKey"`
	Wanted    string `gorm:"type:varchar(64)"`
	Found     string `gorm:"type:varchar(64)"`
	CheckedAt int64  `gorm:"bigint"`
}

const (
	mainSchemaCheck = "main"
	// schemaCheckers is how many tables are checked at the same time. The
	// tables do not depend on each other.
	schemaCheckers = 16
	// schemaMigrationAttempts is how often a migration may fail while nobody
	// changes the tables.
	schemaMigrationAttempts = 3
)

// schemaMigrationPause is the pause between the attempts. Tests lower it.
var schemaMigrationPause = 3 * time.Second

// errSchemaIncomplete reports that a step of migrateTables failed that a start
// goes on without. The next start tries again.
var errSchemaIncomplete = errors.New("a schema migration step failed")

// migrationSource is what the schema migrations do. A changed step makes the
// next start check the tables, without anybody having to remember that.
//
//go:embed main.go migration_dialector.go token_migration.go prefill_group_migration.go option_primary_key_migration.go audit_log.go schema_check.go
var migrationSource embed.FS

// checkSchema runs migrate, which brings tables up to date, unless the last
// check of the same tables by the same program found nothing to change and the
// tables still are as it found them. That covers another version of the program
// that ran in between and changes by hand. FORCE_SCHEMA_CHECK=true always runs
// it.
func checkSchema(db *gorm.DB, tables []any, migrate func() error) error {
	begin := time.Now()
	// Without the table there was no check yet. It is created before the tables
	// are looked at, or it would count as a change.
	var last SchemaCheck
	silent := db.Session(&gorm.Session{Logger: logger.Discard})
	lastErr := silent.Where("name = ?", mainSchemaCheck).Take(&last).Error
	if lastErr != nil && !errors.Is(lastErr, gorm.ErrRecordNotFound) {
		if err := db.AutoMigrate(&SchemaCheck{}); err != nil && !db.Migrator().HasTable(&SchemaCheck{}) {
			return err
		}
	}
	wanted, wantedErr := wantedSchema(db, tables)
	before, foundErr := foundSchema(db, tables)
	if err := errors.Join(wantedErr, foundErr); err != nil {
		common.SysError(common.LogText("failed to read the database schema, checking all tables: %v", err))
	}
	known := wantedErr == nil && foundErr == nil
	if known && lastErr == nil && last.Wanted == wanted && last.Found == before && !common.GetEnvOrDefaultBool("FORCE_SCHEMA_CHECK", false) {
		common.SysLog(common.LogText("database schema unchanged since the last check, not checking %d tables again (FORCE_SCHEMA_CHECK=true checks them)", len(tables)))
		return nil
	}

	err := migrateBesideOtherNodes(db, tables, migrate)
	incomplete := errors.Is(err, errSchemaIncomplete)
	if err != nil && !incomplete {
		return err
	}
	common.SysLog(common.LogText("checked the schema of %d tables in %s", len(tables), time.Since(begin).Round(time.Millisecond)))
	if !known || incomplete {
		return nil
	}
	// Another node, perhaps with another version, may be changing the same
	// tables right now. Only a check during which nothing changed proves that
	// they are as wanted; after a change the next start checks once more.
	after, err := foundSchema(db, tables)
	if err == nil && after == before {
		err = db.Clauses(clause.OnConflict{UpdateAll: true}).
			Create(&SchemaCheck{Name: mainSchemaCheck, Wanted: wanted, Found: after, CheckedAt: common.GetTimestamp()}).Error
	}
	if err != nil {
		common.SysError(common.LogText("failed to remember the schema check, the next start checks all tables again: %v", err))
	}
	return nil
}

// migrateBesideOtherNodes runs migrate again when it fails. Usually another node
// that started at the same moment has just added the same column or index, and
// the slower node can lose that race once for each change of the update. So only
// failures without a change of the tables since the last one use up the attempts.
// Every step of migrate looks first what is missing, so it may run again.
func migrateBesideOtherNodes(db *gorm.DB, tables []any, migrate func() error) error {
	// A state that was there before is no progress, or two nodes with different
	// versions that undo each other's change would never end.
	seen := map[string]bool{}
	for failures := 1; ; failures++ {
		err := migrate()
		if err == nil || errors.Is(err, errSchemaIncomplete) {
			return err
		}
		if found, foundErr := foundSchema(db, tables); foundErr == nil && !seen[found] {
			seen[found] = true
			failures = 1
		}
		if failures == schemaMigrationAttempts {
			return err
		}
		common.SysError(common.LogText("changing the database schema failed, trying again (attempt %d of %d since the schema last changed): %v", failures+1, schemaMigrationAttempts, err))
		time.Sleep(schemaMigrationPause)
	}
}

// autoMigrateTables is db.AutoMigrate for tables without relations to each
// other, several at a time: each takes some round trips even when nothing
// changed. SQLite has one writer and no way to go.
func autoMigrateTables(db *gorm.DB, tables ...any) error {
	if db.Dialector.Name() == "sqlite" {
		return db.AutoMigrate(tables...)
	}
	group, ctx := errgroup.WithContext(context.Background())
	group.SetLimit(schemaCheckers)
	for _, table := range tables {
		group.Go(func() error {
			if ctx.Err() != nil {
				return nil // another table failed, and the start with it
			}
			return db.AutoMigrate(table)
		})
	}
	return group.Wait()
}

// wantedSchema identifies what a check makes of tables: the fields of the
// models with everything their tags tell GORM (columns, indexes, constraints),
// the code of the migration steps, the database and the version of the program.
func wantedSchema(db *gorm.DB, tables []any) (string, error) {
	hash := sha256.New()
	fmt.Fprintln(hash, db.Dialector.Name(), common.Version)
	sources, err := fs.ReadDir(migrationSource, ".")
	if err != nil {
		return "", err
	}
	for _, source := range sources {
		text, err := migrationSource.ReadFile(source.Name())
		if err != nil {
			return "", err
		}
		hash.Write(text)
	}
	migrator := db.Migrator()
	for _, table := range tables {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(table); err != nil {
			return "", err
		}
		for _, field := range stmt.Schema.Fields {
			column := "" // a relation, which may be a foreign key, has none
			if field.DBName != "" {
				column = migrator.FullDataTypeOf(field).SQL
			}
			// GORM reads some settings from the tag itself and some from the
			// parsed one, which also has those of an embedding field.
			fmt.Fprintf(hash, "%q %q %q %q %q %q %q\n", stmt.Table, field.Name, field.DBName, column, field.FieldType, field.Tag.Get("gorm"), field.TagSettings)
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

// foundSchema identifies the columns, indexes and constraints tables have in
// the database.
func foundSchema(db *gorm.DB, tables []any) (string, error) {
	names := make([]string, len(tables))
	for i, table := range tables {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(table); err != nil {
			return "", err
		}
		names[i] = stmt.Table
	}
	var queries []string
	switch db.Dialector.Name() {
	case "mysql":
		queries = []string{
			"SELECT table_name, column_name, ordinal_position, column_type, is_nullable, column_default, extra, column_key, collation_name, column_comment FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name IN ?",
			"SELECT table_name, index_name, seq_in_index, column_name, non_unique, sub_part, index_type FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name IN ?",
			"SELECT table_name, constraint_name, constraint_type FROM information_schema.table_constraints WHERE table_schema = DATABASE() AND table_name IN ?",
		}
	case "postgres":
		const inSchema = " JOIN pg_catalog.pg_namespace AS n ON n.oid = t.relnamespace WHERE n.nspname = current_schema() AND t.relname IN ?"
		queries = []string{
			"SELECT t.relname, a.attname, a.attnum, format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid), col_description(t.oid, a.attnum) FROM pg_catalog.pg_attribute AS a JOIN pg_catalog.pg_class AS t ON t.oid = a.attrelid AND a.attnum > 0 AND NOT a.attisdropped AND t.relkind IN ('r', 'p') LEFT JOIN pg_catalog.pg_attrdef AS d ON d.adrelid = a.attrelid AND d.adnum = a.attnum" + inSchema,
			"SELECT t.relname, pg_get_indexdef(i.indexrelid), i.indisvalid FROM pg_catalog.pg_index AS i JOIN pg_catalog.pg_class AS t ON t.oid = i.indrelid" + inSchema,
			"SELECT t.relname, c.conname, pg_get_constraintdef(c.oid), c.convalidated FROM pg_catalog.pg_constraint AS c JOIN pg_catalog.pg_class AS t ON t.oid = c.conrelid" + inSchema,
		}
	default:
		queries = []string{"SELECT tbl_name, type, name, sql FROM sqlite_master WHERE tbl_name IN ?"}
	}
	var lines []string
	for i, query := range queries {
		found, err := queryLines(db, query, names)
		if err != nil {
			return "", err
		}
		for _, line := range found {
			lines = append(lines, fmt.Sprint(i, line))
		}
	}
	slices.Sort(lines)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, "\n")))), nil
}

// queryLines returns each row of a query as one text.
func queryLines(db *gorm.DB, query string, args ...any) ([]string, error) {
	rows, err := db.Raw(query, args...).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]sql.NullString, len(columns))
	targets := make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	var lines []string
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		var line strings.Builder
		for _, value := range values {
			fmt.Fprintf(&line, " %t %q", value.Valid, value.String)
		}
		lines = append(lines, line.String())
	}
	return lines, rows.Err()
}
