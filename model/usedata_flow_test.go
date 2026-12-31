package model

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func seedFlowQuotaData(t *testing.T, quotaData QuotaData) {
	t.Helper()
	require.NoError(t, DB.Create(&quotaData).Error)
}

func seedFlowLookupData(t *testing.T) {
	t.Helper()
	require.NoError(t, DB.Create(&Channel{Id: 1, Name: "east"}).Error)
	require.NoError(t, DB.Create(&Channel{Id: 2, Name: "west"}).Error)
	require.NoError(t, DB.Create(&Token{Id: 11, UserId: 1, Key: "sk-primary", Name: "primary"}).Error)
	require.NoError(t, DB.Create(&Token{Id: 22, UserId: 2, Key: "sk-backup", Name: "backup"}).Error)
	require.NoError(t, DB.Delete(&Token{Id: 11}).Error)
}

func TestGetFlowQuotaDataUsesQuotaDataRoleSpecificDimensions(t *testing.T) {
	truncateTables(t)
	seedFlowLookupData(t)

	seedFlowQuotaData(t, QuotaData{
		UserID:    1,
		Username:  "alice",
		NodeName:  "node-a",
		TokenID:   11,
		UseGroup:  "vip",
		ModelName: "gpt-a",
		ChannelID: 1,
		CreatedAt: 1000,
		Count:     2,
		Quota:     100,
		TokenUsed: 40,
	})
	seedFlowQuotaData(t, QuotaData{
		UserID:    1,
		Username:  "alice",
		NodeName:  "node-a",
		TokenID:   11,
		UseGroup:  "vip",
		ModelName: "gpt-a",
		ChannelID: 1,
		CreatedAt: 1100,
		Count:     1,
		Quota:     50,
		TokenUsed: 20,
	})
	seedFlowQuotaData(t, QuotaData{
		UserID:    1,
		Username:  "alice",
		NodeName:  "node-a",
		TokenID:   11,
		UseGroup:  "vip",
		ModelName: "gpt-a",
		ChannelID: 2,
		CreatedAt: 1200,
		Count:     1,
		Quota:     25,
		TokenUsed: 10,
	})
	seedFlowQuotaData(t, QuotaData{
		UserID:    2,
		Username:  "bob",
		NodeName:  "node-b",
		TokenID:   22,
		UseGroup:  "default",
		ModelName: "gpt-b",
		ChannelID: 1,
		CreatedAt: 1300,
		Count:     3,
		Quota:     70,
		TokenUsed: 30,
	})
	seedFlowQuotaData(t, QuotaData{
		UserID:    1,
		Username:  "alice",
		ModelName: "legacy",
		CreatedAt: 1400,
		Count:     99,
		Quota:     999,
		TokenUsed: 999,
	})

	rootRows, err := GetFlowQuotaData(900, 2000, "", 0, common.RoleRootUser, true)
	require.NoError(t, err)
	require.Len(t, rootRows, 3)
	// Token 11 was soft-deleted, so its name is intentionally left empty for the
	// frontend to render a localized "deleted (id)" label instead.
	require.Equal(t, FlowQuotaData{
		UserID:      1,
		Username:    "alice",
		NodeName:    "node-a",
		TokenID:     11,
		TokenName:   "",
		UseGroup:    "vip",
		ChannelID:   1,
		ChannelName: "east",
		ModelName:   "gpt-a",
		TokenUsed:   60,
		Count:       3,
		Quota:       150,
	}, *rootRows[0])
	// A token that still exists resolves to its current name.
	require.Equal(t, 22, rootRows[1].TokenID)
	require.Equal(t, "backup", rootRows[1].TokenName)

	adminRows, err := GetFlowQuotaData(900, 2000, "alice", 0, common.RoleAdminUser, false)
	require.NoError(t, err)
	require.Len(t, adminRows, 2)
	require.Equal(t, 0, adminRows[0].TokenID)
	require.Empty(t, adminRows[0].TokenName)
	require.Empty(t, adminRows[0].NodeName)
	require.Equal(t, "alice", adminRows[0].Username)
	require.Equal(t, "vip", adminRows[0].UseGroup)
	require.Equal(t, "east", adminRows[0].ChannelName)
	require.Equal(t, 150, adminRows[0].Quota)

	selfRows, err := GetFlowQuotaData(900, 2000, "", 1, common.RoleCommonUser, false)
	require.NoError(t, err)
	require.Len(t, selfRows, 1)
	require.Empty(t, selfRows[0].Username)
	require.Equal(t, 0, selfRows[0].ChannelID)
	require.Empty(t, selfRows[0].ChannelName)
	require.Empty(t, selfRows[0].TokenName)
	require.Equal(t, "vip", selfRows[0].UseGroup)
	require.Equal(t, 175, selfRows[0].Quota)
}

func TestLogQuotaDataSplitsRowsByUseGroupTokenChannelAndNode(t *testing.T) {
	truncateTables(t)
	CacheQuotaDataLock.Lock()
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()

	LogQuotaData(QuotaDataLogParams{
		UserID:    1,
		Username:  "alice",
		ModelName: "gpt-a",
		CreatedAt: 3661,
		UseGroup:  "vip",
		TokenID:   11,
		ChannelID: 1,
		NodeName:  "node-a",
		Quota:     100,
		TokenUsed: 40,
	})
	LogQuotaData(QuotaDataLogParams{
		UserID:    1,
		Username:  "alice",
		ModelName: "gpt-a",
		CreatedAt: 3700,
		UseGroup:  "vip",
		TokenID:   11,
		ChannelID: 1,
		NodeName:  "node-a",
		Quota:     50,
		TokenUsed: 20,
	})
	LogQuotaData(QuotaDataLogParams{
		UserID:    1,
		Username:  "alice",
		ModelName: "gpt-a",
		CreatedAt: 3700,
		UseGroup:  "default",
		TokenID:   11,
		ChannelID: 1,
		NodeName:  "node-a",
		Quota:     25,
		TokenUsed: 10,
	})

	SaveQuotaDataCache()

	var rows []QuotaData
	require.NoError(t, DB.Order("quota DESC").Find(&rows).Error)
	require.Len(t, rows, 2)
	require.Equal(t, int64(3600), rows[0].CreatedAt)
	require.Equal(t, "vip", rows[0].UseGroup)
	require.Equal(t, 11, rows[0].TokenID)
	require.Equal(t, 1, rows[0].ChannelID)
	require.Equal(t, "node-a", rows[0].NodeName)
	require.Equal(t, 2, rows[0].Count)
	require.Equal(t, 150, rows[0].Quota)
	require.Equal(t, 60, rows[0].TokenUsed)
	require.Equal(t, "default", rows[1].UseGroup)
	require.Equal(t, 25, rows[1].Quota)
}

// quotaDataTestDB is a database with an empty quota_data table that DB points
// at during a test. It records the statements run on it and can stop one
// before it runs until the test lets it go on.
type quotaDataTestDB struct {
	mu         sync.Mutex
	statements []quotaDataStatement
	hold       *quotaDataHold
}

type quotaDataStatement struct {
	SQL           string // with its values filled in
	InTransaction bool
}

// quotaDataHold stops the next statement of its kind: "query", "update",
// "create", or "" for any.
type quotaDataHold struct {
	kind    string
	reached chan struct{}
	release chan struct{}
}

// useQuotaDataTestDB opens dialect's database the way the server opens it:
// SQLite in a temporary file, or the database TEST_MYSQL_DSN or
// TEST_POSTGRES_DSN names, which must not have a quota_data table because the
// test drops the one it creates.
func useQuotaDataTestDB(t *testing.T, dialect string) *quotaDataTestDB {
	t.Helper()
	envName := "TEST_" + strings.ToUpper(dialect) + "_DSN"
	if dialect == "sqlite" {
		previousPath := common.SQLitePath
		common.SQLitePath = filepath.Join(t.TempDir(), "quota-data.db")
		t.Cleanup(func() { common.SQLitePath = previousPath })
		envName = "TEST_QUOTA_DATA_SQLITE_DSN"
		t.Setenv(envName, "local")
	}
	if os.Getenv(envName) == "" {
		t.Skipf("%s is not configured", envName)
	}
	db, _, err := chooseDB(envName, false)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, sqlDB.Close()) })
	var version string
	versionQuery := "SELECT version()"
	if dialect == "sqlite" {
		versionQuery = "SELECT sqlite_version()"
	}
	require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
	t.Logf("database version: %s", version)
	require.False(t, db.Migrator().HasTable(&QuotaData{}), "%s must name a database without a quota_data table", envName)
	require.NoError(t, db.AutoMigrate(&QuotaData{}, &User{}))
	t.Cleanup(func() { assert.NoError(t, db.Migrator().DropTable(&QuotaData{}, &User{})) })

	testDB := &quotaDataTestDB{}
	callbacks := db.Callback()
	require.NoError(t, callbacks.Query().Before("gorm:query").Register("test:hold_quota_data", testDB.holdBefore("query")))
	require.NoError(t, callbacks.Update().Before("gorm:update").Register("test:hold_quota_data", testDB.holdBefore("update")))
	require.NoError(t, callbacks.Create().Before("gorm:create").Register("test:hold_quota_data", testDB.holdBefore("create")))
	// Recorded before gorm's default transaction, if any, commits.
	require.NoError(t, callbacks.Query().After("gorm:query").Register("test:record_quota_data", testDB.record))
	require.NoError(t, callbacks.Update().After("gorm:update").Before("gorm:commit_or_rollback_transaction").Register("test:record_quota_data", testDB.record))
	require.NoError(t, callbacks.Create().After("gorm:create").Before("gorm:commit_or_rollback_transaction").Register("test:record_quota_data", testDB.record))
	require.NoError(t, callbacks.Delete().After("gorm:delete").Before("gorm:commit_or_rollback_transaction").Register("test:record_quota_data", testDB.record))
	require.NoError(t, callbacks.Row().After("gorm:row").Register("test:record_quota_data", testDB.record))
	require.NoError(t, callbacks.Raw().After("gorm:raw").Register("test:record_quota_data", testDB.record))

	previousDB := DB
	DB = db
	t.Cleanup(func() {
		DB = previousDB
		CacheQuotaDataLock.Lock()
		CacheQuotaData = make(map[string]*QuotaData)
		CacheQuotaDataLock.Unlock()
	})
	return testDB
}

// reset empties quota_data, the dashboard cache and the statement record.
func (d *quotaDataTestDB) reset(t *testing.T) {
	t.Helper()
	require.NoError(t, DB.Exec("DELETE FROM quota_data").Error)
	CacheQuotaDataLock.Lock()
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()
	d.takeStatements()
}

func (d *quotaDataTestDB) record(tx *gorm.DB) {
	_, inTransaction := tx.Statement.ConnPool.(gorm.TxCommitter)
	statement := quotaDataStatement{
		SQL:           tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...),
		InTransaction: inTransaction,
	}
	d.mu.Lock()
	d.statements = append(d.statements, statement)
	d.mu.Unlock()
}

func (d *quotaDataTestDB) takeStatements() []quotaDataStatement {
	d.mu.Lock()
	defer d.mu.Unlock()
	statements := d.statements
	d.statements = nil
	return statements
}

func (d *quotaDataTestDB) holdBefore(kind string) func(*gorm.DB) {
	return func(*gorm.DB) {
		d.mu.Lock()
		hold := d.hold
		if hold != nil && hold.kind != "" && hold.kind != kind {
			hold = nil
		}
		if hold != nil {
			d.hold = nil
		}
		d.mu.Unlock()
		if hold != nil {
			close(hold.reached)
			<-hold.release
		}
	}
}

// holdNext stops the next statement of kind before it runs: reached is closed
// when one is stopped, and release lets it run.
func (d *quotaDataTestDB) holdNext(t *testing.T, kind string) (reached <-chan struct{}, release func()) {
	hold := &quotaDataHold{kind: kind, reached: make(chan struct{}), release: make(chan struct{})}
	d.mu.Lock()
	d.hold = hold
	d.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			d.mu.Lock()
			if d.hold == hold {
				d.hold = nil
			}
			d.mu.Unlock()
			close(hold.release)
		})
	}
	t.Cleanup(release)
	return hold.reached, release
}

// quotaDataStepDone reports whether done is closed within a time only a
// deadlock exceeds.
func quotaDataStepDone(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-time.After(10 * time.Second):
		return false
	}
}

// saveQuotaDataCacheUpstream is upstream's saveQuotaDataCache, kept unchanged
// but for the context and the log lines as the reference for the rows
// SaveQuotaDataCache writes: for each cached key an UPDATE adding the cached
// values to every row with that key, or an INSERT when there is none, each in
// gorm's default transaction.
func saveQuotaDataCacheUpstream() {
	CacheQuotaDataLock.Lock()
	pending := CacheQuotaData
	CacheQuotaData = make(map[string]*QuotaData)
	CacheQuotaDataLock.Unlock()
	for _, quotaData := range pending {
		result := DB.Table("quota_data").
			Where("user_id = ? and username = ? and model_name = ? and created_at = ? and use_group = ? and token_id = ? and channel_id = ? and node_name = ?",
				quotaData.UserID, quotaData.Username, quotaData.ModelName, quotaData.CreatedAt, quotaData.UseGroup, quotaData.TokenID, quotaData.ChannelID, quotaData.NodeName).
			Updates(map[string]any{
				"count":                 gorm.Expr("count + ?", quotaData.Count),
				"quota":                 gorm.Expr("quota + ?", quotaData.Quota),
				"token_used":            gorm.Expr("token_used + ?", quotaData.TokenUsed),
				"cache_read_tokens":     gorm.Expr("cache_read_tokens + ?", quotaData.CacheReadTokens),
				"cache_creation_tokens": gorm.Expr("cache_creation_tokens + ?", quotaData.CacheCreationTokens),
			})
		if result.Error == nil && result.RowsAffected == 0 {
			DB.Table("quota_data").Create(quotaData)
		}
	}
}

// quotaDataDashboard is what the dashboard reads from quota_data and the rows
// themselves, without their ids, each list in a fixed order.
type quotaDataDashboard struct {
	Rows       []QuotaData
	ByModel    []QuotaData
	ByUsername []QuotaData
	ByUserID   []QuotaData
	ByUser     []QuotaData
}

func sortedQuotaData(rows []*QuotaData) []QuotaData {
	sorted := make([]QuotaData, 0, len(rows))
	for _, row := range rows {
		value := *row
		value.Id = 0
		sorted = append(sorted, value)
	}
	slices.SortFunc(sorted, func(a, b QuotaData) int {
		return strings.Compare(fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b))
	})
	return sorted
}

const quotaDataTestHour int64 = 1_800_000_000

// runQuotaDataSaveRounds starts from the same quota_data rows each time, logs
// billed requests in rounds, saves with save after each round and returns
// what the dashboard then reads.
func runQuotaDataSaveRounds(t *testing.T, testDB *quotaDataTestDB, save func()) quotaDataDashboard {
	t.Helper()
	testDB.reset(t)
	const hour = quotaDataTestHour
	require.NoError(t, DB.Create(&[]QuotaData{
		// A key that has a row.
		{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: hour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Count: 5, Quota: 500, TokenUsed: 50, CacheReadTokens: 5, CacheCreationTokens: 1},
		// A key with two rows: each save adds to both.
		{UserID: 2, Username: "bob", ModelName: "model-b", CreatedAt: hour, UseGroup: "default", TokenID: 22, ChannelID: 2, NodeName: "node-b", Count: 1, Quota: 10, TokenUsed: 1},
		{UserID: 2, Username: "bob", ModelName: "model-b", CreatedAt: hour, UseGroup: "default", TokenID: 22, ChannelID: 2, NodeName: "node-b", Count: 2, Quota: 20, TokenUsed: 2},
		// A row from before group, token, channel and node were recorded.
		{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: hour, Count: 9, Quota: 90, TokenUsed: 9},
	}).Error)

	alice := QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: hour + 10, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Quota: 100, TokenUsed: 10, CacheReadTokens: 3, CacheCreationTokens: 2}
	bob := QuotaDataLogParams{UserID: 2, Username: "bob", ModelName: "model-b", CreatedAt: hour + 60, UseGroup: "default", TokenID: 22, ChannelID: 2, NodeName: "node-b", Quota: 30, TokenUsed: 3}
	legacy := QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: hour + 5, Quota: 7, TokenUsed: 1}
	carol := QuotaDataLogParams{UserID: 3, Username: "carol", ModelName: "model-c", CreatedAt: hour + 3700, UseGroup: "vip", TokenID: 33, ChannelID: 3, NodeName: "node-a", Quota: 15, TokenUsed: 5, CacheCreationTokens: 6}
	otherChannel := alice
	otherChannel.ChannelID, otherChannel.Quota = 2, 40
	nextHour := alice
	nextHour.CreatedAt, nextHour.Quota, nextHour.CacheReadTokens = hour+3601, 60, -4
	otherNode := alice
	otherNode.NodeName, otherNode.Quota = "node-b", 70
	otherToken := alice
	otherToken.TokenID, otherToken.Quota = 12, 80
	otherGroup := alice
	otherGroup.UseGroup, otherGroup.Quota = "default", 90
	for _, round := range [][]QuotaDataLogParams{
		{alice, alice, bob, legacy, otherChannel, nextHour, otherNode, otherToken, otherGroup},
		{otherChannel, bob, carol},
		{},
		{alice, nextHour, carol, carol},
	} {
		for _, params := range round {
			LogQuotaData(params)
		}
		save()
	}

	var rows []*QuotaData
	require.NoError(t, DB.Table("quota_data").Find(&rows).Error)
	end := hour + 2*3600
	byModel, err := GetAllQuotaDates(hour, end, "")
	require.NoError(t, err)
	byUsername, err := GetAllQuotaDates(hour, end, "alice")
	require.NoError(t, err)
	byUserID, err := GetQuotaDataByUserId(1, hour, end)
	require.NoError(t, err)
	byUser, err := GetQuotaDataGroupByUser(hour, end)
	require.NoError(t, err)
	return quotaDataDashboard{
		Rows:       sortedQuotaData(rows),
		ByModel:    sortedQuotaData(byModel),
		ByUsername: sortedQuotaData(byUsername),
		ByUserID:   sortedQuotaData(byUserID),
		ByUser:     sortedQuotaData(byUser),
	}
}

// SaveQuotaDataCache writes the same quota_data rows as upstream's version,
// with one UPDATE for a key that has rows and an UPDATE and an INSERT for a
// new key, none of them in a transaction; and LogQuotaData, which every billed
// request calls when it finishes, does not wait while a save waits for the
// database. TEST_MYSQL_DSN and TEST_POSTGRES_DSN run it on MySQL and
// PostgreSQL too.
func TestSaveQuotaDataCacheDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			testDB := useQuotaDataTestDB(t, dialect)

			t.Run("rows match upstream", func(t *testing.T) {
				upstream := runQuotaDataSaveRounds(t, testDB, saveQuotaDataCacheUpstream)
				require.Len(t, upstream.Rows, 10)
				var bobCounts []int
				for _, row := range upstream.Rows {
					if row.Username == "bob" {
						bobCounts = append(bobCounts, row.Count)
					}
				}
				assert.ElementsMatch(t, []int{3, 4}, bobCounts)
				assert.Equal(t, upstream, runQuotaDataSaveRounds(t, testDB, SaveQuotaDataCache))
			})

			t.Run("statements per key", func(t *testing.T) {
				testDB.reset(t)
				existing := QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-existing", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Quota: 10, TokenUsed: 1}
				created := existing
				created.ModelName = "model-new"
				require.NoError(t, DB.Create(&QuotaData{UserID: 1, Username: "alice", ModelName: "model-existing", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Count: 1, Quota: 5}).Error)
				LogQuotaData(existing)
				LogQuotaData(created)
				testDB.takeStatements()

				SaveQuotaDataCache()

				statements := testDB.takeStatements()
				verbs := map[string][]string{}
				for _, statement := range statements {
					assert.False(t, statement.InTransaction, "ran in a transaction: %s", statement.SQL)
					verb, _, _ := strings.Cut(strings.TrimSpace(statement.SQL), " ")
					for _, modelName := range []string{"model-existing", "model-new"} {
						if strings.Contains(statement.SQL, modelName) {
							verbs[modelName] = append(verbs[modelName], strings.ToUpper(verb))
						}
					}
				}
				assert.Len(t, statements, 3)
				assert.Equal(t, map[string][]string{"model-existing": {"UPDATE"}, "model-new": {"UPDATE", "INSERT"}}, verbs)
				var rows []*QuotaData
				require.NoError(t, DB.Table("quota_data").Order("model_name").Find(&rows).Error)
				require.Len(t, rows, 2)
				assert.Equal(t, [2]int{2, 15}, [2]int{rows[0].Count, rows[0].Quota})
				assert.Equal(t, [2]int{1, 10}, [2]int{rows[1].Count, rows[1].Quota})
			})

			t.Run("billed requests do not wait for a save", func(t *testing.T) {
				testDB.reset(t)
				params := QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Quota: 10, TokenUsed: 1}
				LogQuotaData(params)
				reached, release := testDB.holdNext(t, "")
				saved := make(chan struct{})
				go func() {
					SaveQuotaDataCache()
					close(saved)
				}()
				t.Cleanup(func() {
					release()
					quotaDataStepDone(saved)
				})
				require.True(t, quotaDataStepDone(reached), "the save did not reach the database")

				logged := make(chan struct{})
				go func() {
					LogQuotaData(params)
					close(logged)
				}()
				require.True(t, quotaDataStepDone(logged), "LogQuotaData waited for a save that waits for the database")
				release()
				require.True(t, quotaDataStepDone(saved), "the save did not finish")

				// The request logged during the save is in the next one.
				SaveQuotaDataCache()
				var rows []*QuotaData
				require.NoError(t, DB.Table("quota_data").Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.Equal(t, [2]int{2, 20}, [2]int{rows[0].Count, rows[0].Quota})
			})

			// A failed UPDATE, a lost connection for example, may have missed a
			// row that exists, so the key is not inserted then: its values are
			// dropped, as upstream drops them when its UPDATE fails.
			t.Run("failed update does not insert", func(t *testing.T) {
				testDB.reset(t)
				require.NoError(t, DB.Create(&QuotaData{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Count: 1, Quota: 5}).Error)
				LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Quota: 10, TokenUsed: 1})
				const failUpdate = "test:fail_quota_data_update"
				require.NoError(t, DB.Callback().Update().Before("gorm:update").Register(failUpdate, func(tx *gorm.DB) {
					_ = tx.AddError(mysql.ErrInvalidConn)
				}))
				logs := captureSystemLog(t, SaveQuotaDataCache)
				require.NoError(t, DB.Callback().Update().Remove(failUpdate))
				assert.Contains(t, logs, "user 1, model model-a, hour "+fmt.Sprint(quotaDataTestHour)+", requests 1, quota 10, tokens 1")

				var rows []*QuotaData
				require.NoError(t, DB.Table("quota_data").Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.Equal(t, [2]int{1, 5}, [2]int{rows[0].Count, rows[0].Quota})
				SaveQuotaDataCache()
				require.NoError(t, DB.Table("quota_data").Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.Equal(t, [2]int{1, 5}, [2]int{rows[0].Count, rows[0].Quota})
			})

			// A second save, the one at shutdown for example, starting after the
			// first one's UPDATE found no row for a new key but before its INSERT
			// would also find no row and insert a second one, which every later
			// save adds to as well. So the first save keeps other saves out from
			// its UPDATE through its INSERT: it is stopped at each of them in turn.
			t.Run("saves write one at a time", func(t *testing.T) {
				testDB.reset(t)
				params := QuotaDataLogParams{UserID: 1, Username: "alice", ModelName: "model-a", CreatedAt: quotaDataTestHour, UseGroup: "vip", TokenID: 11, ChannelID: 1, NodeName: "node-a", Quota: 10, TokenUsed: 1}
				LogQuotaData(params)
				saveCanStart := func() bool {
					if quotaDataSaveLock.TryLock() {
						quotaDataSaveLock.Unlock()
						return true
					}
					return false
				}
				updateReached, releaseUpdate := testDB.holdNext(t, "update")
				firstSaved, secondSaved := make(chan struct{}), make(chan struct{})
				go func() {
					SaveQuotaDataCache()
					close(firstSaved)
				}()
				t.Cleanup(func() {
					releaseUpdate()
					quotaDataStepDone(firstSaved)
				})
				require.True(t, quotaDataStepDone(updateReached), "the first save did not reach its UPDATE")
				require.False(t, saveCanStart(), "a second save could start while the first one runs its UPDATE")

				createReached, releaseCreate := testDB.holdNext(t, "create")
				releaseUpdate()
				require.True(t, quotaDataStepDone(createReached), "the first save did not reach its INSERT")
				require.False(t, saveCanStart(), "a second save could start between the first one's UPDATE that found no row and its INSERT")

				params.Quota = 20
				logged := make(chan struct{})
				go func() {
					LogQuotaData(params)
					close(logged)
				}()
				require.True(t, quotaDataStepDone(logged), "LogQuotaData waited for the first save")
				go func() {
					SaveQuotaDataCache()
					close(secondSaved)
				}()
				t.Cleanup(func() { quotaDataStepDone(secondSaved) })
				releaseCreate()
				require.True(t, quotaDataStepDone(firstSaved), "the first save did not finish")
				require.True(t, quotaDataStepDone(secondSaved), "the second save did not finish")

				var rows []*QuotaData
				require.NoError(t, DB.Table("quota_data").Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.Equal(t, [2]int{2, 30}, [2]int{rows[0].Count, rows[0].Quota})
			})
		})
	}
}

// quota_data.model_name held 64 characters, fewer than a channel may list, so
// MySQL and PostgreSQL refused the usage of such a model at every save. A start
// widens the column once and keeps the rows, the default and the indexes, also
// those of BuildLargeIndexes; a new database has it wide.
func TestQuotaDataKeepsLongModelNames(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			recorder := useSchemaTestDB(t, dialect)
			withoutSchemaMigrationPause(t)
			long := strings.Repeat("m", AbilityModelMaxLength)
			save := func(user int) {
				t.Helper()
				LogQuotaData(QuotaDataLogParams{UserID: user, Username: "alice", ModelName: long, CreatedAt: quotaDataTestHour, Quota: 10, TokenUsed: 1})
				SaveQuotaDataCache()
				var rows []QuotaData
				require.NoError(t, DB.Where("user_id = ?", user).Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.Equal(t, long, rows[0].ModelName)
			}
			modelNameColumn := func() gorm.ColumnType {
				t.Helper()
				columns, err := DB.Migrator().ColumnTypes(&QuotaData{})
				require.NoError(t, err)
				return columns[slices.IndexFunc(columns, func(column gorm.ColumnType) bool { return column.Name() == "model_name" })]
			}
			require.NoError(t, migrateDB())
			save(1)
			if dialect == "sqlite" {
				return // it keeps no length
			}

			require.NoError(t, DB.Where("1 = 1").Delete(&QuotaData{}).Error)
			narrow := "ALTER TABLE quota_data MODIFY COLUMN model_name varchar(64) DEFAULT ''"
			if dialect == "postgres" {
				narrow = "ALTER TABLE quota_data ALTER COLUMN model_name TYPE varchar(64)"
			}
			require.NoError(t, DB.Exec(narrow).Error)
			old := QuotaData{UserID: 2, Username: "bob", ModelName: strings.Repeat("模", 64), CreatedAt: quotaDataTestHour, Count: 3, Quota: 30}
			require.NoError(t, DB.Create(&old).Error)
			require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, func(string, time.Duration) {}))
			indexes, err := tableIndexes(DB, common.MainDatabaseType(), "quota_data")
			require.NoError(t, err)

			recorder.reset()
			require.NoError(t, migrateDB())
			mutations := recorder.schemaMutations()
			require.Len(t, mutations, 1)
			assert.Contains(t, mutations[0], "model_name")
			recorder.reset()
			t.Setenv("FORCE_SCHEMA_CHECK", "true")
			require.NoError(t, migrateDB())
			assert.Empty(t, recorder.schemaMutations())

			var kept QuotaData
			require.NoError(t, DB.First(&kept, old.Id).Error)
			assert.Equal(t, old, kept)
			after, err := tableIndexes(DB, common.MainDatabaseType(), "quota_data")
			require.NoError(t, err)
			assert.Equal(t, indexes, after)
			column := modelNameColumn()
			length, _ := column.Length()
			assert.EqualValues(t, AbilityModelMaxLength, length)
			value, hasDefault := column.DefaultValue()
			assert.True(t, hasDefault)
			assert.Empty(t, value)
			save(3)

			// MySQL would copy a table of this character set. It is left alone,
			// and so the start neither waits nor fails.
			if dialect == "mysql" {
				require.NoError(t, DB.Where("1 = 1").Delete(&QuotaData{}).Error)
				require.NoError(t, DB.Exec("ALTER TABLE quota_data CONVERT TO CHARACTER SET utf8mb3").Error)
				require.NoError(t, DB.Exec(narrow).Error)
				recorder.reset()
				require.NoError(t, migrateDB())
				mutations := recorder.schemaMutations()
				require.Len(t, mutations, 1)
				assert.Contains(t, mutations[0], "ALGORITHM=INPLACE")
				length, _ := modelNameColumn().Length()
				assert.EqualValues(t, 64, length)
			}
		})
	}
}

// seedDashboardUsage stores three days of usage of 60 users: more than the
// users tab tells apart. User 1 was renamed after the first day, user 60 is
// gone, model names differ in case only, and the rows of an old version have no
// group.
func seedDashboardUsage(t *testing.T, db *gorm.DB) {
	t.Helper()
	users := make([]User, 0, 59)
	for id := 1; id <= 59; id++ {
		users = append(users, User{Id: id, Username: fmt.Sprintf("user-%d", id), AffCode: fmt.Sprint(id)})
	}
	users[0].Username = "renamed"
	require.NoError(t, db.Create(&users).Error)
	require.NoError(t, db.Delete(&User{Id: 2}).Error)
	var rows []QuotaData
	for hour := range int64(72) {
		for i := range 15 {
			user := (int(hour)*7+i*11)%60 + 1
			row := QuotaData{
				UserID: user, Username: fmt.Sprintf("user-%d", user), CreatedAt: quotaDataTestHour + hour*3600,
				ModelName: []string{"chat-a", "Chat-A", "chat-b", "image", ""}[(i+int(hour))%5], UseGroup: []string{"default", "vip", ""}[i%3],
				TokenID: user * 10, ChannelID: i%4 + 1, NodeName: "node", Count: i%3 + 1, Quota: user * (i + 1), TokenUsed: (i % 4) * 100,
				CacheReadTokens: int64(i), CacheCreationTokens: int64(user),
			}
			if user == 1 && hour >= 24 {
				row.Username = "renamed"
			}
			rows = append(rows, row)
		}
	}
	require.NoError(t, db.CreateInBatches(&rows, 200).Error)
}

// The dashboard, the rankings and the model square read what the statements of
// before read, without the indexes and with them.
func TestUsageReadsKeepTheirResultsDatabaseMatrix(t *testing.T) {
	const day = int64(24 * 3600)
	start, end := quotaDataTestHour+day+1800, quotaDataTestHour+3*day
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			db := useInviteTestDatabase(t, dialect, "", &QuotaData{}, &User{}, &Token{}, &Channel{}, &Log{})
			previousLogDB, previousLogType := LOG_DB, common.LogDatabaseType()
			LOG_DB = db
			common.SetLogDatabaseType(common.DatabaseType(dialect))
			initCol()
			t.Cleanup(func() {
				LOG_DB = previousLogDB
				common.SetLogDatabaseType(previousLogType)
				initCol()
			})
			seedDashboardUsage(t, db)
			// Names equal under MySQL's collation are one model, under either of them.
			modelName := func(name string) string {
				if dialect == "mysql" {
					return strings.ToLower(name)
				}
				return name
			}
			before := func(groups string, condition string, args ...any) []QuotaData {
				var rows []*QuotaData
				require.NoError(t, db.Table("quota_data").Select(groups+", "+quotaDataSums).
					Where("created_at >= ? and created_at <= ?", start, end).Where(condition, args...).Group(groups).Find(&rows).Error)
				for _, row := range rows {
					row.ModelName = modelName(row.ModelName)
				}
				return sortedQuotaData(rows)
			}
			read := func(rows []*QuotaData, err error) []QuotaData {
				require.NoError(t, err)
				for _, row := range rows {
					row.ModelName = modelName(row.ModelName)
				}
				return sortedQuotaData(rows)
			}
			for _, indexed := range []bool{false, true} {
				if indexed {
					sqlDB, err := db.DB()
					require.NoError(t, err)
					if dialect != "sqlite" {
						sqlDB.SetMaxOpenConns(4)
					}
					nothing := func(string, time.Duration) {}
					require.NoError(t, BuildLargeIndexes(func(string) {}, func(time.Duration) {}, nothing))
				}
				all := before("model_name, created_at", "1 = 1")
				require.NotEmpty(t, all)
				assert.Equal(t, all, read(GetAllQuotaDates(start, end, "")))
				perUser := "user_id, username, model_name, created_at"
				assert.Equal(t, before(perUser, "user_id = 7"), read(GetQuotaDataByUserId(7, start, end)))
				assert.Equal(t, before(perUser, "user_id = 7"), read(GetAllQuotaDates(start, end, "user-7")))
				assert.Equal(t, before(perUser, "user_id = 60"), read(GetAllQuotaDates(start, end, "user-60")), "an account that is gone")
				var renamed []*QuotaData
				require.NoError(t, db.Table("quota_data").Where("user_id = 1").Find(&renamed).Error)
				byNewName, err := GetAllQuotaDates(0, end, "renamed")
				require.NoError(t, err)
				assert.Len(t, byNewName, len(renamed), "also what the account used under its old name")
				byOldName, err := GetAllQuotaDates(0, end, "user-1")
				require.NoError(t, err)
				assert.NotEmpty(t, byOldName, "nobody has this name now: what was used under it")
				assert.Less(t, len(byOldName), len(renamed))

				var totals []ModelUsageTotal
				require.NoError(t, db.Table("quota_data").Select("model_name, sum(count) as requests, sum(token_used) as tokens").
					Where("model_name <> '' AND created_at >= ? AND created_at <= ?", start, end).Group("model_name").Find(&totals).Error)
				usage, err := GetModelUsageTotals(start, end)
				require.NoError(t, err)
				for _, rows := range [][]ModelUsageTotal{totals, usage} {
					for i := range rows {
						rows[i].ModelName = modelName(rows[i].ModelName)
					}
				}
				assert.ElementsMatch(t, totals, usage)

				tokensBefore := func(selected string, groups string, from int64, to int64) (rows []RankingQuotaBucket) {
					require.NoError(t, db.Table("quota_data").Select(selected+", sum(token_used) as tokens").
						Where("model_name <> '' AND created_at >= ? AND created_at <= ?", from, to).Group(groups).Having("sum(token_used) > 0").Find(&rows).Error)
					for i := range rows {
						rows[i].ModelName = modelName(rows[i].ModelName)
					}
					return rows
				}
				bucket := "(created_at / 86400) * 86400"
				if dialect == "mysql" {
					bucket = "FLOOR(created_at / 86400) * 86400"
				}
				previousStart := start - day
				quota, err := GetRankingQuota(previousStart, start, end, 86400)
				require.NoError(t, err)
				for i := range quota.Buckets {
					quota.Buckets[i].ModelName = modelName(quota.Buckets[i].ModelName)
				}
				assert.ElementsMatch(t, tokensBefore("model_name, "+bucket+" as bucket", "model_name, "+bucket, start, end), quota.Buckets)
				for _, period := range []struct {
					want []RankingQuotaBucket
					got  []RankingQuotaTotal
				}{{tokensBefore("model_name", "model_name", start, end), quota.Totals}, {tokensBefore("model_name", "model_name", previousStart, start-1), quota.PreviousTotals}} {
					require.NotEmpty(t, period.want)
					got := make([]RankingQuotaBucket, len(period.got))
					for i, total := range period.got {
						got[i] = RankingQuotaBucket{ModelName: modelName(total.ModelName), Tokens: total.TotalTokens}
						assert.True(t, i == 0 || total.TotalTokens <= period.got[i-1].TotalTokens, "most used first")
					}
					assert.ElementsMatch(t, period.want, got)
				}

				// The users tab: the first 50 by quota, everybody else in one row an hour.
				byUser, err := GetQuotaDataGroupByUser(start, end)
				require.NoError(t, err)
				var wantTotal, gotTotal QuotaData
				quotas := map[string]int{}
				hours := map[int64]bool{}
				for _, row := range before("user_id, created_at", "1 = 1") {
					addUsage(&wantTotal, row)
					hours[row.CreatedAt] = true
					name := fmt.Sprintf("user-%d", row.UserID)
					if row.UserID == 1 {
						name = "renamed"
					}
					quotas[name] += row.Quota
				}
				ranked := slices.SortedFunc(maps.Values(quotas), func(a, b int) int { return b - a })
				require.Greater(t, len(ranked), QuotaDataTopUsers)
				shown, gotHours := map[string]int{}, map[int64]bool{}
				for _, row := range byUser {
					addUsage(&gotTotal, *row)
					gotHours[row.CreatedAt] = true
					if row.Others {
						assert.Empty(t, row.Username)
						assert.Positive(t, row.Count)
						continue
					}
					shown[row.Username] += row.Quota
				}
				assert.Equal(t, wantTotal, gotTotal, "nothing is left out")
				assert.Equal(t, hours, gotHours)
				assert.Len(t, shown, QuotaDataTopUsers)
				for name, quota := range shown {
					assert.Equal(t, quotas[name], quota, name)
					assert.GreaterOrEqual(t, quota, ranked[QuotaDataTopUsers-1], name)
				}

				// The flow tab: the rows with the highest quota, the others in one.
				for _, viewer := range []struct {
					username string
					userId   int
					role     int
					root     bool
					groups   string
					where    string
				}{
					{"", 0, common.RoleRootUser, true, "user_id, username, node_name, token_id, use_group, model_name, channel_id", "1 = 1"},
					{"", 0, common.RoleAdminUser, false, "user_id, username, use_group, model_name, channel_id", "1 = 1"},
					{"renamed", 0, common.RoleAdminUser, false, "user_id, username, use_group, model_name, channel_id", "user_id = 1"},
					{"user-60", 0, common.RoleAdminUser, false, "user_id, username, use_group, model_name, channel_id", "username = 'user-60'"},
					{"", 7, common.RoleCommonUser, false, "token_id, use_group, model_name", "user_id = 7"},
				} {
					var want []FlowQuotaData
					require.NoError(t, db.Table("quota_data").Select(viewer.groups+", sum(count) as count, sum(quota) as quota, sum(token_used) as token_used").
						Where("use_group <> '' and created_at >= ? and created_at <= ?", start, end).Where(viewer.where).Group(viewer.groups).Find(&want).Error)
					require.NotEmpty(t, want)
					flow := func() (rows []FlowQuotaData) {
						got, err := GetFlowQuotaData(start, end, viewer.username, viewer.userId, viewer.role, viewer.root)
						require.NoError(t, err)
						for i, row := range got {
							assert.True(t, row.Others || i == 0 || row.Quota <= got[i-1].Quota, "highest quota first")
							row.ChannelName, row.TokenName = "", ""
							row.ModelName = modelName(row.ModelName)
							rows = append(rows, *row)
						}
						return rows
					}
					var sum FlowQuotaData
					for i := range want {
						want[i].ModelName = modelName(want[i].ModelName)
						sum.Count, sum.Quota, sum.TokenUsed = sum.Count+want[i].Count, sum.Quota+want[i].Quota, sum.TokenUsed+want[i].TokenUsed
					}
					assert.ElementsMatch(t, want, flow())
					if len(want) < 4 {
						continue
					}
					limit := FlowQuotaDataRows
					FlowQuotaDataRows = 3
					limited := flow()
					FlowQuotaDataRows = limit
					require.Len(t, limited, 4)
					assert.Subset(t, want, limited[:3])
					others := limited[3]
					assert.True(t, others.Others)
					for _, row := range limited[:3] {
						others.Count, others.Quota, others.TokenUsed = others.Count+row.Count, others.Quota+row.Quota, others.TokenUsed+row.TokenUsed
					}
					assert.Equal(t, FlowQuotaData{Count: sum.Count, Quota: sum.Quota, TokenUsed: sum.TokenUsed, Others: true}, others)
				}
			}
		})
	}
}

func addUsage(sum *QuotaData, row QuotaData) {
	sum.Count += row.Count
	sum.Quota += row.Quota
	sum.TokenUsed += row.TokenUsed
	sum.CacheReadTokens += row.CacheReadTokens
	sum.CacheCreationTokens += row.CacheCreationTokens
}

// Without the limit a read of a long period goes on in MySQL after its page was
// closed, and the console starts it again.
func TestUsageReadsThatTakeTooLongEnd(t *testing.T) {
	db := useInviteTestDatabase(t, "mysql", "", &QuotaData{}, &User{})
	rows := make([]QuotaData, 20_000)
	for i := range rows {
		// User 1 has half of them.
		rows[i] = QuotaData{UserID: max(1, i%100-48), Username: "u", ModelName: fmt.Sprint("chat-", i%90), CreatedAt: int64(i+1) * 3600, UseGroup: "default", Count: 1, Quota: 1, TokenUsed: 1}
	}
	require.NoError(t, db.CreateInBatches(rows, 2000).Error)
	const end = int64(20_000 * 3600)
	reads := map[string]func() error{
		"chart":    func() error { _, err := GetAllQuotaDates(0, end, ""); return err },
		"own":      func() error { _, err := GetQuotaDataByUserId(1, 0, end); return err },
		"username": func() error { _, err := GetAllQuotaDates(0, end, "u"); return err },
		"users":    func() error { _, err := GetQuotaDataGroupByUser(0, end); return err },
		"flow":     func() error { _, err := GetFlowQuotaData(0, end, "", 0, common.RoleRootUser, true); return err },
		"own flow": func() error { _, err := GetFlowQuotaData(0, end, "", 1, common.RoleCommonUser, false); return err },
		"rankings": func() error { _, err := GetRankingQuota(0, end/2, end, 3600); return err },
		"square":   func() error { _, err := GetModelUsageTotals(0, end); return err },
	}
	for name, read := range reads {
		require.NoError(t, read(), name)
	}
	previous := quotaDataTimeout
	quotaDataTimeout = time.Millisecond
	t.Cleanup(func() { quotaDataTimeout = previous })
	for name, read := range reads {
		assert.ErrorIs(t, read(), ErrQuotaDataTooLong, name)
	}
}
