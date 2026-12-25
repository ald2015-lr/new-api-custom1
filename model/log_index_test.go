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
			initCol()
			t.Cleanup(func() {
				LOG_DB = previousLogDB
				common.SetLogDatabaseType(previousLogType)
				initCol()
			})
			progress := func(time.Duration) {}

			// One of them is there, as after a run that was stopped.
			require.NoError(t, db.Exec("CREATE INDEX idx_logs_time_usage ON logs (created_at)").Error)
			if dialect == "postgres" {
				// A build that failed leaves an index that is never read.
				require.NoError(t, db.Exec("INSERT INTO logs (id, request_id) VALUES (1, 'a'), (2, 'a')").Error)
				require.Error(t, db.Exec("CREATE UNIQUE INDEX CONCURRENTLY idx_logs_user_empty ON logs (request_id)").Error)
				require.True(t, db.Migrator().HasIndex(&Log{}, "idx_logs_user_empty"))
			}
			plan, err := PlanLargeLogIndexes()
			require.NoError(t, err)
			assert.Equal(t, []string{"idx_logs_user_empty", "idx_logs_user_usage"}, plan.Missing)
			var built []string
			started := func(name string) { built = append(built, name) }
			require.NoError(t, BuildLargeLogIndexes(started, progress))
			assert.Equal(t, plan.Missing, built)
			plan, err = PlanLargeLogIndexes()
			require.NoError(t, err)
			assert.Empty(t, plan.Missing)
			require.NoError(t, BuildLargeLogIndexes(started, progress))
			assert.Len(t, built, 2, "nothing is built twice")

			require.NoError(t, db.AutoMigrate(&Log{}))
			assert.True(t, db.Migrator().HasIndex(&Log{}, "idx_logs_user_usage"), "a start keeps them")
		})
	}
}
