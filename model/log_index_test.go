package model

import (
	"fmt"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildLargeIndexes(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useInviteTestDatabase(t, dialect, "", &Log{}, &QuotaData{})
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
			plan, err := PlanLargeIndexes()
			require.NoError(t, err)
			assert.Equal(t, []string{"idx_logs_user_empty", "idx_logs_user_usage", "idx_quota_data_time_usage", "idx_quota_data_user_usage"}, plan.Missing)
			var built, waited []string
			started := func(name string) { built = append(built, name) }
			waiting := func(query string, _ time.Duration) { waited = append(waited, query) }
			if dialect == "mysql" {
				// Every query of the logs would wait behind a build that begins now.
				go db.Exec("SELECT SLEEP(5) FROM (SELECT COUNT(*) FROM logs) AS counted")
				time.Sleep(3500 * time.Millisecond)
				patience := largeIndexPatience
				largeIndexPatience = 0
				err = BuildLargeIndexes(started, progress, waiting)
				largeIndexPatience = patience
				assert.ErrorContains(t, err, "SLEEP(5)")
				built = nil
			}
			require.NoError(t, BuildLargeIndexes(started, progress, waiting))
			assert.Equal(t, plan.Missing, built)
			assert.Equal(t, dialect == "mysql", len(waited) > 0)
			plan, err = PlanLargeIndexes()
			require.NoError(t, err)
			assert.Empty(t, plan.Missing)
			require.NoError(t, BuildLargeIndexes(started, progress, waiting))
			assert.Len(t, built, 4, "nothing is built twice")

			require.NoError(t, db.AutoMigrate(&Log{}, &QuotaData{}))
			assert.True(t, db.Migrator().HasIndex(&Log{}, "idx_logs_user_usage"), "a start keeps them")
			assert.True(t, db.Migrator().HasIndex(&QuotaData{}, "idx_quota_data_user_usage"), "a start keeps them")

			// Usage logs in ClickHouse need none, the dashboard data does.
			require.NoError(t, db.Migrator().DropIndex(&QuotaData{}, "idx_quota_data_time_usage"))
			LOG_DB = nil
			common.SetLogDatabaseType(common.DatabaseTypeClickHouse)
			plan, err = PlanLargeIndexes()
			require.NoError(t, err)
			assert.Equal(t, []string{"idx_quota_data_time_usage"}, plan.Missing)
			require.NoError(t, BuildLargeIndexes(started, progress, waiting))
			assert.True(t, db.Migrator().HasIndex(&QuotaData{}, "idx_quota_data_time_usage"))
		})
	}
}

// formerLog is Log with the indexes that versions before made.
type formerLog struct {
	Id        int    `gorm:"index:idx_created_at_id,priority:2;index:idx_user_id_id,priority:2"`
	UserId    int    `gorm:"index:idx_logs_user_id;index:idx_user_id_id,priority:1"`
	CreatedAt int64  `gorm:"bigint;index:idx_created_at_id,priority:1;index:idx_created_at_type"`
	Type      int    `gorm:"index:idx_created_at_type"`
	Username  string `gorm:"index:idx_logs_username;index:index_username_model_name,priority:2;default:''"`
	TokenName string `gorm:"index:idx_logs_token_name;default:''"`
	ModelName string `gorm:"index:idx_logs_model_name;index:index_username_model_name,priority:1;default:''"`
	ChannelId int    `gorm:"index:idx_logs_channel_id"`
	Group     string `gorm:"index:idx_logs_group"`
}

func (formerLog) TableName() string { return "logs" }

// The indexes of the filters get more columns under the same names, each beside
// the one there is, and a start builds none of them: neither of this version
// before that, nor of an older one after it.
func TestLogIndexesAreBuiltAgainUnderTheirNames(t *testing.T) {
	rebuilt := []string{"idx_logs_channel_id", "idx_logs_model_name", "idx_logs_group", "idx_logs_token_name", "idx_logs_username", "index_username_model_name", "idx_created_at_type"}
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useLogPageDatabase(t, dialect, &Log{}, &User{}, &QuotaData{})
			if dialect != "sqlite" {
				sqlDB, err := db.DB()
				require.NoError(t, err)
				sqlDB.SetMaxOpenConns(4)
			}
			indexes := func() map[string]string {
				found, err := tableIndexes(LOG_DB, common.LogDatabaseType(), "logs")
				require.NoError(t, err)
				return found
			}
			wanted := indexes()
			plan, err := PlanLargeIndexes()
			require.NoError(t, err)
			assert.Empty(t, plan.Outdated, "a new table has them")

			require.NoError(t, LOG_DB.Migrator().DropTable(&Log{}))
			require.NoError(t, LOG_DB.AutoMigrate(&formerLog{}))
			former := indexes()
			assert.Equal(t, "channel_id", former["idx_logs_channel_id"])
			require.NoError(t, LOG_DB.AutoMigrate(&Log{}))
			for name, columns := range former {
				assert.Equal(t, columns, indexes()[name], "a start leaves it as it is")
			}
			assert.False(t, usableLogIndexes()["idx_logs_channel_id"])
			assert.Empty(t, LogFilter{Channel: 1}.pageIndex(0), "the former index does not know the times")
			require.NoError(t, LOG_DB.Create(&[]Log{{UserId: 1, ChannelId: 1, CreatedAt: 1}, {UserId: 1, ChannelId: 1, CreatedAt: 2}}).Error)

			plan, err = PlanLargeIndexes()
			require.NoError(t, err)
			assert.Equal(t, rebuilt, plan.Outdated)
			assert.Greater(t, plan.Free, plan.Bytes)
			if dialect != "sqlite" {
				// A run that stopped before the change of names, and what another
				// version left behind.
				require.NoError(t, LOG_DB.Exec("CREATE INDEX idx_logs_channel_id_new ON logs (channel_id, created_at, id, type)").Error)
				require.NoError(t, LOG_DB.Exec("CREATE INDEX idx_logs_username_new ON logs (username, id)").Error)
			}
			buildLogIndexes(t)
			built := indexes()
			for name, columns := range wanted {
				if name != "idx_logs_user_id" { // idx_logs_user_usage has more
					assert.Equal(t, columns, built[name], name)
				}
			}
			for name := range built {
				assert.NotContains(t, name, "_new")
			}
			plan, err = PlanLargeIndexes()
			require.NoError(t, err)
			assert.Empty(t, append(plan.Missing, plan.Outdated...))
			assert.True(t, usableLogIndexes()["idx_logs_channel_id"], "the pages notice")
			assert.Equal(t, "idx_logs_channel_id", LogFilter{Channel: 1}.pageIndex(0))

			for _, version := range []any{&formerLog{}, &Log{}} {
				require.NoError(t, LOG_DB.AutoMigrate(version))
				assert.Equal(t, built, indexes(), "nothing is built at a start")
			}
		})
	}
}

func TestLogPagesEndSearchesThatTakeTooLong(t *testing.T) {
	db := useInviteTestDatabase(t, "mysql", "", &Log{}, &User{}, &AuditLog{})
	previousLogDB, previousLogType, previousTimeout := LOG_DB, common.LogDatabaseType(), logPageTimeout
	LOG_DB = db
	common.SetLogDatabaseType(common.DatabaseTypeMySQL)
	t.Cleanup(func() {
		LOG_DB, logPageTimeout = previousLogDB, previousTimeout
		common.SetLogDatabaseType(previousLogType)
	})
	logs := make([]Log, 20_000)
	for i := range logs {
		logs[i] = Log{UserId: 1, Username: "u", Type: LogTypeConsume, ModelName: "chat-model", Quota: 1, CreatedAt: int64(i + 1)}
	}
	require.NoError(t, db.CreateInBatches(logs, 2000).Error)
	audits := make([]AuditLog, 20_000)
	for i := range audits {
		audits[i] = AuditLog{EventId: fmt.Sprint(i), UserId: 1, CreatedAt: int64(i + 1), Ip: "192.0.2.1"}
	}
	require.NoError(t, db.Omit("other").CreateInBatches(audits, 2000).Error)

	filter := LogFilter{ModelName: "%other%"}
	_, total, _, err := GetAllLogs(filter, 0, 10)
	require.NoError(t, err)
	assert.Zero(t, total)
	stat, err := SumUsedQuota(1, 0, 0, 0, "", "", "", 0, "")
	require.NoError(t, err)
	assert.Equal(t, 20_000, stat.Quota)

	unknownIp := AuditLogFilter{Ip: "192.0.2.2"}
	_, total, _, err = GetAuditLogs(unknownIp, 0, 10, common.RoleRootUser)
	require.NoError(t, err)
	assert.Zero(t, total)

	logPageTimeout = time.Millisecond
	_, _, _, err = GetAuditLogs(unknownIp, 0, 10, common.RoleRootUser)
	assert.ErrorIs(t, err, ErrLogSearchTooLong)
	_, _, _, err = GetAllLogs(filter, 0, 10)
	assert.ErrorIs(t, err, ErrLogSearchTooLong)
	_, _, _, err = GetUserLogs(1, filter, 0, 10)
	assert.ErrorIs(t, err, ErrLogSearchTooLong)
	_, err = SumUsedQuota(1, 0, 0, 0, "%other%", "", "", 0, "")
	assert.ErrorIs(t, err, ErrLogSearchTooLong)
}
