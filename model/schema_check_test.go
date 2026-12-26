package model

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// useSchemaTestDB makes an empty database of the dialect the main database, as
// InitDB does. A server database must be named new_api_migration_test*.
func useSchemaTestDB(t *testing.T, dialect string) *migrationSQLRecorder {
	t.Helper()
	dsn := "local"
	switch dialect {
	case "sqlite":
		previousPath := common.SQLitePath
		common.SQLitePath = filepath.Join(t.TempDir(), "schema.db")
		t.Cleanup(func() { common.SQLitePath = previousPath })
	case "mysql":
		dsn = os.Getenv("TEST_MYSQL_DSN")
	case "postgres":
		dsn = os.Getenv("TEST_POSTGRES_DSN")
	}
	if dsn == "" || dialect != "sqlite" && !strings.Contains(dsn, "new_api_migration_test") {
		t.Skip("no disposable test database is configured")
	}
	t.Setenv("SCHEMA_TEST_DSN", dsn)
	t.Setenv("LOG_SQL_DSN", "")
	db, dbType, err := chooseDB("SCHEMA_TEST_DSN", false)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	recorder := &migrationSQLRecorder{}
	db = db.Session(&gorm.Session{Logger: recorder})
	drop := func() {
		for _, table := range append(mainTables(), &SubscriptionPlan{}, &SchemaCheck{}) {
			_ = db.Migrator().DropTable(table)
		}
	}
	drop()

	previousDB, previousLogDB, previousMigrated := DB, LOG_DB, migratedDB
	previousType, previousLogType := common.MainDatabaseType(), common.LogDatabaseType()
	previousMaster, previousVersion := common.IsMasterNode, common.Version
	DB, LOG_DB, common.IsMasterNode, common.Version = db, db, true, "test-1"
	common.SetMainDatabaseType(dbType)
	common.SetLogDatabaseType(dbType)
	initCol()
	t.Cleanup(func() {
		drop()
		_ = sqlDB.Close()
		DB, LOG_DB, migratedDB = previousDB, previousLogDB, previousMigrated
		common.IsMasterNode, common.Version = previousMaster, previousVersion
		common.SetMainDatabaseType(previousType)
		common.SetLogDatabaseType(previousLogType)
		initCol()
	})
	return recorder
}

// A restart checks the tables only when the program or the tables changed since
// the last check that found nothing to do. What repairs rows always runs.
func TestRestartChecksTheTablesOnlyAfterAChange(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			recorder := useSchemaTestDB(t, dialect)
			// start reports whether the tables were checked: then there is at
			// least one statement for each of them.
			start := func() bool {
				t.Helper()
				recorder.reset()
				require.NoError(t, migrateDB())
				return len(recorder.all()) > len(mainTables())
			}
			require.True(t, start(), "creates the tables")
			// As after an update from a version without schema_checks.
			require.NoError(t, DB.Migrator().DropTable(&SchemaCheck{}))
			require.True(t, start(), "the first check that finds nothing to do")
			mutations := recorder.schemaMutations()
			require.Len(t, mutations, 1)
			require.Contains(t, mutations[0], "schema_checks")
			require.False(t, start())
			assert.LessOrEqual(t, len(recorder.all()), 12, "round trips: %v", recorder.all())
			for _, statement := range recorder.all() {
				// It would lock every row of users, and the balances with them.
				assert.False(t, strings.HasPrefix(statement, "UPDATE") && strings.Contains(statement, "auth_version"), statement)
			}

			// A node with an older version writes such rows at any time.
			users := []User{
				{Username: "old", AffCode: "a1", TelegramId: "4711"},
				{Username: "new", AffCode: "a2"},
			}
			require.NoError(t, DB.Create(&users).Error)
			require.NoError(t, DB.Model(&User{}).Where("id = ?", users[0].Id).UpdateColumn("auth_version", 0).Error)
			target := FpAuditTarget{ModelKey: "m", PublicName: "m"}
			require.NoError(t, DB.Create(&target).Error)
			require.NoError(t, DB.Exec("UPDATE fp_audit_targets SET quick_check = NULL").Error)
			legacyAccessTokenRetireAt.Store(0)
			require.False(t, start())
			var versions []int64
			require.NoError(t, DB.Model(&User{}).Order("id").Pluck("auth_version", &versions).Error)
			assert.Equal(t, []int64{1, 1}, versions)
			require.NoError(t, DB.First(&target).Error)
			assert.True(t, target.QuickCheck)
			assert.Positive(t, LegacyAccessTokenRetireAt(), "without the deadline every legacy token is refused")
			var claim ExternalIdentityClaim
			require.NoError(t, DB.Where("subject = ?", "4711").First(&claim).Error)
			assert.Equal(t, users[0].Id, claim.UserId)

			// Something else changed a table: another version, or somebody by hand.
			require.NoError(t, DB.Migrator().DropIndex(&Log{}, "idx_logs_model_name"))
			require.NoError(t, DB.Migrator().DropColumn(&Vendor{}, "icon"))
			require.True(t, start())
			assert.True(t, DB.Migrator().HasIndex(&Log{}, "idx_logs_model_name"))
			assert.True(t, DB.Migrator().HasColumn(&Vendor{}, "icon"))
			require.True(t, start(), "the check before this one changed something")
			require.False(t, start())

			common.Version = "test-2"
			require.True(t, start(), "another version of the program")
			require.False(t, start())
			t.Setenv("FORCE_SCHEMA_CHECK", "true")
			require.True(t, start())
		})
	}
}

func TestSchemaCheckIsRememberedOnlyWhenItProvedTheTables(t *testing.T) {
	useSchemaTestDB(t, "sqlite")
	require.NoError(t, migrateDB())
	previousPause := schemaCheckRetryPause
	schemaCheckRetryPause = 0
	t.Cleanup(func() { schemaCheckRetryPause = previousPause })
	tables := []any{&Vendor{}}
	remembered := func() bool {
		var count int64
		require.NoError(t, DB.Model(&SchemaCheck{}).Where("name = ?", mainSchemaCheck).Count(&count).Error)
		require.NoError(t, DB.Where("1 = 1").Delete(&SchemaCheck{}).Error)
		return count > 0
	}
	require.NoError(t, checkSchema(DB, tables, func() error { return nil }))
	assert.True(t, remembered())

	refused := errors.New("the database refused")
	attempts := 0
	require.ErrorIs(t, checkSchema(DB, tables, func() error { attempts++; return refused }), refused)
	assert.Equal(t, schemaCheckAttempts, attempts)
	assert.False(t, remembered())

	// Another node has just added the same column.
	attempts = 0
	require.NoError(t, checkSchema(DB, tables, func() error {
		if attempts++; attempts == 1 {
			return errors.New("Duplicate column name")
		}
		return nil
	}))
	assert.Equal(t, 2, attempts)
	assert.True(t, remembered())

	require.NoError(t, checkSchema(DB, tables, func() error { return errSchemaIncomplete }), "a start goes on without that step")
	assert.False(t, remembered())

	// Another node with another version changes the same table meanwhile.
	require.NoError(t, checkSchema(DB, tables, func() error {
		return DB.Migrator().DropColumn(&Vendor{}, "icon")
	}))
	assert.False(t, remembered())

	// Without this setting a start has to look at the columns itself.
	t.Setenv("SKIP_64BIT_QUOTA_SCHEMA_CHECK", "true")
	require.NoError(t, migrateDB())
	require.NoError(t, migrateDB())
	assert.False(t, remembered())
}
