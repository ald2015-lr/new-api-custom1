package model

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func withoutSchemaMigrationPause(t *testing.T) {
	previousPause := schemaMigrationPause
	schemaMigrationPause = 0
	t.Cleanup(func() { schemaMigrationPause = previousPause })
}

// Of two nodes that update at the same moment the slower one can meet every
// single change right after the other one has made it. It starts all the same.
func TestSlowerNodeOfAnUpdateStarts(t *testing.T) {
	migrations := map[string]func() error{"main database": migrateDB, "log database": migrateLOGDB}
	indexes := []string{"idx_logs_request_id", "idx_logs_ip", "idx_logs_token_name", "idx_logs_username", "idx_logs_model_name"}
	columns := []string{"user_agent", "method", "route", "content"}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		for name, migrate := range migrations {
			t.Run(dialect+"/"+name, func(t *testing.T) {
				useSchemaTestDB(t, dialect)
				withoutSchemaMigrationPause(t)
				require.NoError(t, migrateDB())
				for _, index := range indexes {
					require.NoError(t, DB.Migrator().DropIndex(&Log{}, index))
				}
				for _, column := range columns {
					require.NoError(t, DB.Migrator().DropColumn(&AuditLog{}, column))
				}
				sqlDB, err := DB.DB()
				require.NoError(t, err)
				require.NoError(t, DB.Callback().Raw().Before("gorm:raw").Register("test:faster_node", func(tx *gorm.DB) {
					statement := tx.Statement.SQL.String()
					if strings.HasPrefix(statement, "CREATE ") || strings.HasPrefix(statement, "ALTER ") {
						_, err := sqlDB.Exec(statement, tx.Statement.Vars...)
						assert.NoError(t, err, statement)
					}
				}))
				require.NoError(t, migrate())
				for _, index := range indexes {
					assert.True(t, DB.Migrator().HasIndex(&Log{}, index), index)
				}
				for _, column := range columns {
					assert.True(t, DB.Migrator().HasColumn(&AuditLog{}, column), column)
				}
			})
		}
	}
}

func TestColumnAddedWhileMySQLIsAskedForTheColumns(t *testing.T) {
	recorder := useSchemaTestDB(t, "mysql")
	require.NoError(t, migrateLOGDB())
	require.NoError(t, DB.Migrator().DropColumn(&AuditLog{}, "route"))
	added := false
	require.NoError(t, DB.Callback().Row().Before("gorm:row").Register("test:faster_node", func(tx *gorm.DB) {
		if !strings.Contains(tx.Statement.SQL.String(), "FROM information_schema.columns") || !slices.Contains(tx.Statement.Vars, any("audit_logs")) || added {
			return
		}
		added = true
		assert.NoError(t, DB.Migrator().AddColumn(&AuditLog{}, "route"))
		recorder.reset()
	}))
	require.NoError(t, migrateLOGDB())
	assert.True(t, added)
	assert.Empty(t, recorder.schemaMutations())
}

// Without a version of its own a changed program is only known by its models.
func TestChangedModelIsChecked(t *testing.T) {
	useSchemaTestDB(t, "sqlite")
	type owner struct{ ID int }
	// The variants of the model differ in nothing but what their name says.
	base := func() any {
		type item struct {
			ID, Amount, OwnerID int
			Note                string
		}
		return &item{}
	}
	changed := map[string]func() any{
		"column": func() any {
			type item struct {
				ID, Amount, OwnerID int
				Note                string
				Added               string
			}
			return &item{}
		},
		"type": func() any {
			type item struct {
				ID, Amount, OwnerID int
				Note                string `gorm:"type:varchar(32)"`
			}
			return &item{}
		},
		"index": func() any {
			type item struct {
				ID      int
				Amount  int `gorm:"index:idx_items_amount,sort:desc"`
				OwnerID int
				Note    string
			}
			return &item{}
		},
		"check constraint": func() any {
			type item struct {
				ID      int
				Amount  int `gorm:"check:amount >= 0"`
				OwnerID int
				Note    string
			}
			return &item{}
		},
		"foreign key": func() any {
			type item struct {
				ID, Amount, OwnerID int
				Note                string
				Owner               *owner
			}
			return &item{}
		},
		"action of the foreign key": func() any {
			type item struct {
				ID, Amount, OwnerID int
				Note                string
				Owner               *owner `gorm:"constraint:OnDelete:CASCADE"`
			}
			return &item{}
		},
		"column that is not migrated": func() any {
			type item struct {
				ID, Amount, OwnerID int
				Note                string `gorm:"-:migration"`
			}
			return &item{}
		},
	}
	require.NoError(t, DB.AutoMigrate(&owner{}, base()))
	t.Cleanup(func() { _ = DB.Migrator().DropTable(base(), &owner{}) })
	checked := func(model any) bool {
		t.Helper()
		ran := false
		require.NoError(t, checkSchema(DB, []any{model}, func() error { ran = true; return nil }))
		return ran
	}
	require.True(t, checked(base()))
	for name, model := range changed {
		assert.False(t, checked(base()), "nothing changed before: %s", name)
		assert.True(t, checked(model()), "to: %s", name)
		assert.False(t, checked(model()), "nothing changed after: %s", name)
		assert.True(t, checked(base()), "from: %s", name)
	}
}

// The key of the submitting account is a new column of an existing table. What
// ends a task writes the whole row and must keep it.
func TestMidjourneyKeyIsAddedToAnExistingTable(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			recorder := useSchemaTestDB(t, dialect)
			require.NoError(t, migrateDB())
			require.NoError(t, DB.Migrator().DropColumn(&Midjourney{}, "channel_key"))
			user := User{Username: "painter", Quota: 100}
			require.NoError(t, DB.Create(&user).Error)
			before := Midjourney{UserId: user.Id, MjId: "before", Prompt: "a cat", Status: "IN_PROGRESS", Progress: "10%", ChannelId: 3, Quota: 50, SubmitTime: 1700000000000}
			require.NoError(t, DB.Omit("ChannelKey").Create(&before).Error)

			for _, common.Version = range []string{"test-2", "test-3"} {
				recorder.reset()
				require.NoError(t, migrateDB())
				changed := slices.ContainsFunc(recorder.schemaMutations(), func(statement string) bool { return strings.Contains(statement, "midjourneys") })
				assert.Equal(t, common.Version == "test-2", changed, "%v", recorder.schemaMutations())
			}

			tasks := GetAllUnFinishTasks()
			require.Len(t, tasks, 1)
			assert.Equal(t, before, *tasks[0])
			after := Midjourney{UserId: user.Id, MjId: "after", Status: "", Progress: "0%", ChannelId: 3, Quota: 20, ChannelKey: strings.Repeat("k", 5000)}
			require.NoError(t, after.Insert())
			started := after
			started.Status = "IN_PROGRESS"
			won, err := started.UpdateWithStatus("")
			require.NoError(t, err)
			assert.True(t, won)
			for _, task := range []Midjourney{before, started} {
				task.Status, task.Progress = "FAILURE", "100%"
				ended, _, err := task.FailWithRefund("IN_PROGRESS")
				require.NoError(t, err)
				assert.True(t, ended)
			}
			var stored []Midjourney
			require.NoError(t, DB.Order("id").Find(&stored).Error)
			require.Len(t, stored, 2)
			assert.Empty(t, stored[0].ChannelKey)
			assert.Equal(t, "a cat", stored[0].Prompt)
			assert.Equal(t, after.ChannelKey, stored[1].ChannelKey)
			require.NoError(t, DB.First(&user, user.Id).Error)
			assert.Equal(t, 170, user.Quota)
		})
	}
}

func TestSchemaCheckIsRememberedOnlyWhenItProvedTheTables(t *testing.T) {
	useSchemaTestDB(t, "sqlite")
	withoutSchemaMigrationPause(t)
	require.NoError(t, migrateDB())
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
	assert.Equal(t, schemaMigrationAttempts, attempts)
	assert.False(t, remembered())

	// Two nodes undo each other's change: that is no progress.
	attempts = 0
	require.ErrorIs(t, checkSchema(DB, tables, func() error {
		if attempts++; attempts%2 == 1 {
			require.NoError(t, DB.Migrator().DropIndex(&Vendor{}, "idx_vendors_deleted_at"))
		} else {
			require.NoError(t, DB.Migrator().CreateIndex(&Vendor{}, "idx_vendors_deleted_at"))
		}
		return refused
	}), refused)
	assert.Equal(t, 1+schemaMigrationAttempts, attempts)
	assert.False(t, remembered())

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
