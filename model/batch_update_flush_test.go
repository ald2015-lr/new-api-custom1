package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// usageTables are the tables this node's usage ends up in.
var usageTables = []any{
	&User{}, &Token{}, &Channel{}, &SubscriptionPlan{}, &UserSubscription{}, &SubscriptionPreConsumeRecord{},
	&ChannelQuotaLimit{}, &BonusGrant{}, &QuotaData{}, &AuditLog{},
}

// useUsageDB points DB and LOG_DB at a new database of dialect with empty
// usageTables, opened the way the server opens it: SQLite in a temporary file,
// a database beside the one TEST_MYSQL_DSN names, or a schema in the one
// TEST_POSTGRES_DSN names. It is dropped after the test.
func useUsageDB(t *testing.T, dialect string) {
	t.Helper()
	const envName = "TEST_USAGE_DSN"
	name := "usage_test_" + strings.ToLower(common.GetRandomString(8))
	switch dialect {
	case "sqlite":
		previousPath := common.SQLitePath
		common.SQLitePath = filepath.Join(t.TempDir(), "usage.db") + "?_pragma=busy_timeout(5000)"
		t.Cleanup(func() { common.SQLitePath = previousPath })
		t.Setenv(envName, "local")
	case "mysql":
		dsn := os.Getenv("TEST_MYSQL_DSN")
		if dsn == "" {
			t.Skip("TEST_MYSQL_DSN is not configured")
		}
		runOnServer(t, dsn, "CREATE DATABASE "+name, "DROP DATABASE "+name)
		config, err := mysql.ParseDSN(dsn)
		require.NoError(t, err)
		config.DBName = name
		t.Setenv(envName, config.FormatDSN())
	case "postgres":
		dsn := os.Getenv("TEST_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("TEST_POSTGRES_DSN is not configured")
		}
		runOnServer(t, dsn, "CREATE SCHEMA "+name, "DROP SCHEMA "+name+" CASCADE")
		address, err := url.Parse(dsn)
		require.NoError(t, err)
		query := address.Query()
		query.Set("search_path", name)
		address.RawQuery = query.Encode()
		t.Setenv(envName, address.String())
	}
	db, dbType, err := chooseDB(envName, false)
	require.NoError(t, err)
	useAsUsageDB(t, db, dbType)
}

// runOnServer runs before on the server of dsn now and after once the test and
// its later cleanups are done.
func runOnServer(t *testing.T, dsn string, before string, after string) {
	t.Helper()
	t.Setenv("TEST_USAGE_SERVER_DSN", dsn)
	server, _, err := chooseDB("TEST_USAGE_SERVER_DSN", false)
	require.NoError(t, err)
	require.NoError(t, server.Exec(before).Error)
	t.Cleanup(func() {
		assert.NoError(t, server.Exec(after).Error)
		pool, err := server.DB()
		if assert.NoError(t, err) {
			assert.NoError(t, pool.Close())
		}
	})
}

func useAsUsageDB(t *testing.T, db *gorm.DB, dbType common.DatabaseType) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	previousDB, previousLogDB, previousType, previousLogType := DB, LOG_DB, common.MainDatabaseType(), common.LogDatabaseType()
	DB, LOG_DB = db, db
	common.SetDatabaseTypes(dbType, dbType)
	initCol()
	resetBatchUpdateTestState(t)
	common.BatchUpdateEnabled = true
	resetChannelQuotaLimitSnapshot()
	t.Cleanup(func() {
		resetChannelQuotaLimitSnapshot()
		DB, LOG_DB = previousDB, previousLogDB
		common.SetDatabaseTypes(previousType, previousLogType)
		initCol()
		assert.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(usageTables...))
	require.NoError(t, getSubscriptionPlanCache().Purge())
}

// dbFaults makes a SQLite connection fail the way a database across the
// network does. A fault is asked before each step ("connect", "ping", "begin",
// "commit" or the text of a statement) and again after it: an error before
// means that the step never happened, one after it that only the answer was
// lost.
type dbFaults struct {
	mu    sync.Mutex
	fault func(step string, done bool) error
	steps []string
}

func (f *dbFaults) set(fault func(step string, done bool) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fault, f.steps = fault, nil
}

// ran returns the statements that contain part and reached the database.
func (f *dbFaults) ran(part string) (statements []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, step := range f.steps {
		if strings.Contains(step, part) {
			statements = append(statements, step)
		}
	}
	return statements
}

func (f *dbFaults) at(step string, done bool) error {
	f.mu.Lock()
	fault := f.fault
	f.mu.Unlock()
	if fault != nil {
		if err := fault(step, done); err != nil {
			return err
		}
	}
	if done {
		f.mu.Lock()
		f.steps = append(f.steps, step)
		f.mu.Unlock()
	}
	return nil
}

func withFaults[T any](f *dbFaults, step string, run func() (T, error)) (T, error) {
	var none T
	if err := f.at(step, false); err != nil {
		return none, err
	}
	value, err := run()
	if err != nil {
		return none, err
	}
	if err := f.at(step, true); err != nil {
		return none, err
	}
	return value, nil
}

type unreliableConnector struct {
	driver driver.Driver
	dsn    string
	faults *dbFaults
}

func (c *unreliableConnector) Driver() driver.Driver { return c.driver }

func (c *unreliableConnector) Connect(context.Context) (driver.Conn, error) {
	return withFaults(c.faults, "connect", func() (driver.Conn, error) {
		conn, err := c.driver.Open(c.dsn)
		return &unreliableConn{Conn: conn, faults: c.faults}, err
	})
}

type unreliableConn struct {
	driver.Conn
	faults *dbFaults
	lost   bool // its connection was lost: the pool drops it, as with MySQL
}

func (c *unreliableConn) IsValid() bool { return !c.lost }

// broken notes a lost connection.
func (c *unreliableConn) broken(err error) error {
	c.lost = c.lost || errors.Is(err, mysql.ErrInvalidConn) || errors.Is(err, driver.ErrBadConn)
	return err
}

func (c *unreliableConn) Ping(context.Context) error {
	_, err := withFaults(c.faults, "ping", func() (any, error) { return nil, nil })
	return c.broken(err)
}

func (c *unreliableConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := withFaults(c.faults, query, func() (driver.Result, error) { return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args) })
	return result, c.broken(err)
}

func (c *unreliableConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := withFaults(c.faults, query, func() (driver.Rows, error) {
		return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	})
	return rows, c.broken(err)
}

func (c *unreliableConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := withFaults(c.faults, "begin", func() (driver.Tx, error) {
		tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
		return &unreliableTx{Tx: tx, conn: c}, err
	})
	return tx, c.broken(err)
}

type unreliableTx struct {
	driver.Tx
	conn *unreliableConn
}

func (t *unreliableTx) Commit() error {
	_, err := withFaults(t.conn.faults, "commit", func() (any, error) { return nil, t.Tx.Commit() })
	if err != nil {
		_ = t.Tx.Rollback() // as the server does when COMMIT never arrives; no effect after it
	}
	return t.conn.broken(err)
}

// useFaultyDB is useUsageDB with a SQLite database whose connections fail as
// the returned faults say.
func useFaultyDB(t *testing.T) *dbFaults {
	t.Helper()
	faults := &dbFaults{}
	plain, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	require.NoError(t, plain.Close())
	pool := sql.OpenDB(&unreliableConnector{
		driver: plain.Driver(), faults: faults,
		dsn: filepath.Join(t.TempDir(), "faulty.db") + "?_pragma=busy_timeout(5000)&_txlock=immediate",
	})
	db, err := gorm.Open(&sqlite.Dialector{Conn: pool}, &gorm.Config{})
	require.NoError(t, err)
	useAsUsageDB(t, db, common.DatabaseTypeSQLite)
	return faults
}

// failOnce fails the first step that contains part, before it happens or, with
// lostAnswer, after it.
func failOnce(part string, lostAnswer bool, err error) func(string, bool) error {
	return func(step string, done bool) error {
		if err == nil || done != lostAnswer || !strings.Contains(step, part) {
			return nil
		}
		failure := err
		err = nil
		return failure
	}
}

type lockedLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

// captureSystemLog returns the server log lines written while run runs.
func captureSystemLog(t *testing.T, run func()) string {
	t.Helper()
	log := &lockedLog{}
	swap := func(out, err io.Writer) (io.Writer, io.Writer) {
		common.LogWriterMu.Lock()
		defer common.LogWriterMu.Unlock()
		previousOut, previousErr := gin.DefaultWriter, gin.DefaultErrorWriter
		gin.DefaultWriter, gin.DefaultErrorWriter = out, err
		return previousOut, previousErr
	}
	previousOut, previousErr := swap(log, log)
	defer swap(previousOut, previousErr)
	run()
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.text.String()
}

func usersByID(t *testing.T) map[int]User {
	t.Helper()
	var users []User
	require.NoError(t, DB.Find(&users).Error)
	byID := make(map[int]User, len(users))
	for _, user := range users {
		byID[user.Id] = user
	}
	return byID
}

// queueUsage queues one request of quota for each of the users and their
// tokens and channel, which it creates with the same ids.
func queueUsage(t *testing.T, users int, quota int) {
	t.Helper()
	for id := 1; id <= users; id++ {
		require.NoError(t, DB.Create(&User{Id: id, Username: "flush-user-" + common.GetRandomString(8), Quota: 1000, AffCode: common.GetRandomString(12)}).Error)
		require.NoError(t, DB.Create(&Token{Id: id, UserId: id, Key: common.GetRandomString(40), RemainQuota: 1000}).Error)
		require.NoError(t, DecreaseUserQuota(id, quota, false))
		UpdateUserUsedQuotaAndRequestCount(id, quota)
		require.NoError(t, DecreaseTokenQuota(id, "", quota))
	}
	require.NoError(t, DB.Create(&Channel{Id: 1, Name: "flush", Key: "k"}).Error)
	UpdateChannelUsedQuota(1, users*quota)
}

// A flush charges everything once on every supported database, also when the
// refunds in it cross a bonus settlement, and leaves nothing behind.
func TestFlushBatchUpdatesDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			useUsageDB(t, dialect)
			queueUsage(t, 30, 100)
			// User 1 settled a bonus after the refunded charge: the flush books the
			// refund under the account lock.
			now := common.GetTimestamp()
			require.NoError(t, DB.Model(&User{}).Where("id = 1").Updates(map[string]any{"bonus_settled_at": now, "bonus_settled_from": now - 1000, "bonus_settled_paid": 80}).Error)
			require.NoError(t, RefundUserQuota(1, 50, now-100))
			require.NoError(t, RefundUserQuota(2, 50, now))

			FlushBatchUpdates()
			FlushBatchUpdates()

			users := usersByID(t)
			require.Len(t, users, 30)
			for id, user := range users {
				quota, spent, settledPaid := 900, int64(100), int64(0)
				switch id {
				case 1:
					quota, settledPaid = 950, 30
				case 2:
					quota, spent = 950, 50
				}
				assert.Equal(t, quota, user.Quota, "user %d", id)
				assert.Equal(t, 100, user.UsedQuota)
				assert.Equal(t, 1, user.RequestCount)
				assert.Equal(t, spent, user.WalletSpentQuota, "user %d", id)
				assert.Equal(t, settledPaid, user.BonusSettledPaid, "user %d", id)
				assert.NotZero(t, user.WalletUsedAt)
			}
			var tokens []Token
			require.NoError(t, DB.Find(&tokens).Error)
			for _, token := range tokens {
				assert.Equal(t, [2]int{900, 100}, [2]int{token.RemainQuota, token.UsedQuota})
			}
			var channel Channel
			require.NoError(t, DB.First(&channel, 1).Error)
			assert.EqualValues(t, 3000, channel.UsedQuota)
			assert.False(t, usageUnsaved())
		})
	}
}

// Every way a flush can fail either charges an amount exactly once or logs it:
// what certainly did not run is written by the next flush, and what may have
// run is not written again.
func TestFlushBatchUpdatesFailures(t *testing.T) {
	deadlock := &mysql.MySQLError{Number: 1213, Message: "Deadlock found"}
	const updateUsers, updateTokens = "UPDATE `users`", "UPDATE `tokens`"
	for _, tc := range []struct {
		name  string
		fault func(step string, done bool) error
		// uncharged and untouchedTokens are the rows the failure leaves out for
		// good, because it may have written them: one that was not written.
		uncharged, untouchedTokens int
		firstUsers                 int // users charged by the first flush
		log                        string
	}{
		{name: "the database refuses a row", fault: failOnce(updateUsers, false, deadlock), firstUsers: 2, log: "not written and kept for the next flush: user "},
		{name: "a pooled connection was closed", fault: failOnce(updateUsers, false, driver.ErrBadConn), firstUsers: 2, log: "not written and kept for the next flush: user "},
		{name: "a dead connection is found by the ping", fault: failOnce("ping", false, mysql.ErrInvalidConn), firstUsers: 3},
		{name: "the answer is lost", fault: failOnce(updateUsers, true, mysql.ErrInvalidConn), firstUsers: 3, log: "it is not written again, please check: user "},
		{name: "the statement is lost", fault: failOnce(updateUsers, false, mysql.ErrInvalidConn), uncharged: 1, firstUsers: 2, log: "it is not written again, please check: user "},
		{name: "a statement for a token is lost", fault: failOnce(updateTokens, false, mysql.ErrInvalidConn), untouchedTokens: 1, firstUsers: 3, log: "it is not written again, please check: token "},
		{name: "the database cannot be reached", fault: func(step string, done bool) error {
			if step == "connect" || step == "ping" {
				return mysql.ErrInvalidConn
			}
			return nil
		}, log: "7 rows are kept for the next flush"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults := useFaultyDB(t)
			queueUsage(t, 3, 100)
			charged := func() (users, tokens int) {
				for _, user := range usersByID(t) {
					if user.Quota == 900 && user.UsedQuota == 100 && user.RequestCount == 1 && user.WalletSpentQuota == 100 {
						users++
						continue
					}
					assert.Equal(t, [4]int{1000}, [4]int{user.Quota, user.UsedQuota, user.RequestCount, int(user.WalletSpentQuota)}, "user %d is charged in part or twice", user.Id)
				}
				var rows []Token
				require.NoError(t, DB.Find(&rows).Error)
				for _, token := range rows {
					if token.RemainQuota == 900 {
						tokens++
					}
				}
				return users, tokens
			}
			faults.set(tc.fault)
			logs := captureSystemLog(t, FlushBatchUpdates)
			faults.set(nil)
			users, _ := charged()
			assert.Equal(t, tc.firstUsers, users)
			assert.Contains(t, logs, tc.log)

			FlushBatchUpdates()
			FlushBatchUpdates()
			users, tokens := charged()
			assert.Equal(t, 3-tc.uncharged, users)
			assert.Equal(t, 3-tc.untouchedTokens, tokens)
			assert.False(t, usageUnsaved())
		})
	}
}

// Deltas that go back to the stores meet those queued in the meantime: amounts
// add up, while the charge time of the refunds stays the earliest.
func TestFlushedDeltasReturnToTheStores(t *testing.T) {
	faults := useFaultyDB(t)
	require.NoError(t, DB.Create(&User{Id: 1, Username: "put-back", Quota: 1000, AffCode: "putback"}).Error)
	require.NoError(t, DecreaseUserQuota(1, 300, false))
	require.NoError(t, RefundUserQuota(1, 40, 5000))
	queuedMeanwhile := false
	faults.set(func(step string, done bool) error {
		if strings.Contains(step, "UPDATE `users`") && !queuedMeanwhile {
			queuedMeanwhile = true
			assert.NoError(t, DecreaseUserQuota(1, 10, false))
			assert.NoError(t, RefundUserQuota(1, 5, 9000))
			return &mysql.MySQLError{Number: 1205, Message: "Lock wait timeout"}
		}
		return nil
	})
	flushUserBatchedDeltas(1)
	faults.set(nil)

	lockBatchedUserStores()
	deltas := userDeltasOf(batchUpdateStores, 1)
	unlockBatchedUserStores()
	assert.Equal(t, batchedUserDeltas{quota: -265, walletSpent: 310, walletUses: 2, refund: 45, refundAt: 5000}, deltas)
	FlushBatchUpdates()
	assert.Equal(t, 735, usersByID(t)[1].Quota)
}

// The shutdown writes the usage at once, again what the last requests add, and
// logs what it could not write.
func TestSaveUsageDuringShutdown(t *testing.T) {
	faults := useFaultyDB(t)
	previousInterval := shutdownSaveInterval
	shutdownSaveInterval = time.Millisecond
	t.Cleanup(func() { shutdownSaveInterval = previousInterval })
	queueUsage(t, 1, 100)
	LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "u", ModelName: "m", CreatedAt: common.GetTimestamp(), Quota: 100})

	finish := SaveUsageDuringShutdown()
	require.Eventually(t, func() bool { return usersByID(t)[1].Quota == 900 }, 10*time.Second, time.Millisecond, "the usage waits for the last request")
	require.NoError(t, DecreaseUserQuota(1, 50, false))
	finish(10 * time.Second)
	assert.Equal(t, 850, usersByID(t)[1].Quota)
	var dashboard QuotaData
	require.NoError(t, DB.First(&dashboard).Error)
	assert.Equal(t, 100, dashboard.Quota)

	require.NoError(t, DecreaseUserQuota(1, 70, false))
	faults.set(func(step string, _ bool) error {
		if step == "connect" || step == "ping" {
			return mysql.ErrInvalidConn
		}
		return nil
	})
	finish = SaveUsageDuringShutdown()
	logs := captureSystemLog(t, func() { finish(20 * time.Millisecond) })
	assert.Contains(t, logs, "not written, please correct it: user 1: balance -70, used quota +0, requests +0, wallet usage +70, wallet refunds 0")
	assert.False(t, usageUnsaved(), "an amount that was logged must not be written after that")
}

// Dashboard data that certainly was not written is written by the next save.
func TestSaveQuotaDataCacheKeepsRefusedRows(t *testing.T) {
	faults := useFaultyDB(t)
	log := func() {
		LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "u", ModelName: "m", CreatedAt: common.GetTimestamp(), Quota: 100})
	}
	log()
	faults.set(failOnce("INSERT INTO `quota_data`", false, &mysql.MySQLError{Number: 1213}))
	SaveQuotaDataCache()
	faults.set(nil)
	log()
	SaveQuotaDataCache()
	var rows []QuotaData
	require.NoError(t, DB.Find(&rows).Error)
	require.Len(t, rows, 1)
	assert.Equal(t, [2]int{2, 200}, [2]int{rows[0].Count, rows[0].Quota})
}

// FlushBatchUpdates, which the shutdown calls, writes every delta the batch
// updater holds: the user's quota, used quota and request count, the token's
// remaining and used quota and the channel's used quota get every queued
// change, and the stores are left empty.
func TestFlushBatchUpdatesWritesEveryQueuedDelta(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	common.BatchUpdateEnabled = true

	user := createReserveTestUser(t, 1000)
	token := createReserveTestToken(t, 500)
	channel := Channel{Name: "flush-channel", Key: "flush-key", Status: common.ChannelStatusEnabled}
	require.NoError(t, DB.Create(&channel).Error)

	require.NoError(t, DecreaseUserQuota(user.Id, 300, false))
	require.NoError(t, IncreaseUserQuota(user.Id, 50, false))
	UpdateUserUsedQuotaAndRequestCount(user.Id, 300)
	UpdateUserUsedQuotaAndRequestCount(user.Id, 20)
	require.NoError(t, DecreaseTokenQuota(token.Id, token.Key, 200))
	UpdateChannelUsedQuota(channel.Id, 320)
	require.Equal(t, 1000, getUserQuotaFromDB(t, user.Id), "the deltas wait for the next flush")

	FlushBatchUpdates()

	var flushedUser User
	require.NoError(t, DB.First(&flushedUser, user.Id).Error)
	assert.Equal(t, 750, flushedUser.Quota)
	assert.Equal(t, 320, flushedUser.UsedQuota)
	assert.Equal(t, 2, flushedUser.RequestCount)
	flushedToken := getTokenFromDB(t, token.Id)
	assert.Equal(t, 300, flushedToken.RemainQuota)
	assert.Equal(t, 200, flushedToken.UsedQuota)
	var flushedChannel Channel
	require.NoError(t, DB.First(&flushedChannel, channel.Id).Error)
	assert.EqualValues(t, 320, flushedChannel.UsedQuota)
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
		assert.Empty(t, batchUpdateStores[i], "store %d", i)
		batchUpdateLocks[i].Unlock()
	}

	// Nothing is written twice.
	FlushBatchUpdates()
	assert.Equal(t, 750, getUserQuotaFromDB(t, user.Id))
}

// A flush the periodic updater is running finishes before FlushBatchUpdates
// returns, so the exit right after it cannot cut those writes short.
func TestFlushBatchUpdatesWaitsForARunningFlush(t *testing.T) {
	resetBatchUpdateTestState(t)
	batchFlushMu.Lock()
	done := make(chan struct{})
	go func() {
		FlushBatchUpdates()
		close(done)
	}()
	select {
	case <-done:
		batchFlushMu.Unlock()
		t.Fatal("FlushBatchUpdates returned while another flush was running")
	case <-time.After(50 * time.Millisecond):
	}
	batchFlushMu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("FlushBatchUpdates did not return after the running flush ended")
	}
}
