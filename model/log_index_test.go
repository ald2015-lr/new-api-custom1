package model

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildLargeLogIndexes(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useInviteTestDatabase(t, dialect, "", &Log{})
			sqlDB, err := db.DB()
			require.NoError(t, err)
			if dialect != "sqlite" { // every connection to ":memory:" is another database
				sqlDB.SetMaxOpenConns(4)
			}
			previousLogDB, previousLogType := LOG_DB, common.LogDatabaseType()
			LOG_DB = db
			common.SetLogDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				LOG_DB = previousLogDB
				common.SetLogDatabaseType(previousLogType)
			})
			progress := func(time.Duration) {}

			// One of them is there, as after a run that was stopped.
			require.NoError(t, db.Exec("CREATE INDEX idx_logs_time_usage ON logs (created_at)").Error)
			built, err := BuildLargeLogIndexes(progress)
			require.NoError(t, err)
			assert.Equal(t, []string{"idx_logs_user_usage", "idx_logs_user_empty"}, built)
			for _, index := range largeLogIndexes {
				assert.True(t, db.Migrator().HasIndex(&Log{}, index.name), index.name)
			}
			built, err = BuildLargeLogIndexes(progress)
			require.NoError(t, err)
			assert.Empty(t, built)

			require.NoError(t, db.AutoMigrate(&Log{}))
			assert.True(t, db.Migrator().HasIndex(&Log{}, "idx_logs_user_usage"), "a start keeps them")
		})
	}
}
