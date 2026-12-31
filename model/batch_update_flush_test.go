package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgproto3"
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
	useUsageDBVia(t, dialect, func(server string) string { return server })
}

// useUsageDBVia is useUsageDB, but the connections go to via(address of the
// server).
func useUsageDBVia(t *testing.T, dialect string, via func(server string) string) {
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
		config.DBName, config.Addr = name, via(config.Addr)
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
		address.RawQuery, address.Host = query.Encode(), via(address.Host)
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
		assert.Eventually(t, func() bool { return len(openUnknownPreConsumes()) == 0 }, 10*time.Second, time.Millisecond, "a charge is still being looked up")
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

// answerProxy stands between the program and a real database server and can
// lose the answer to one statement: the server has executed it, and the
// connection ends.
type answerProxy struct {
	server string
	mu     sync.Mutex
	lose   string // the statement, in lower case and without quotes; "" for none
	away   bool   // the server cannot be reached
	leave  bool   // it is away once the answer is lost
}

// useUsageDBWithProxy is useUsageDB with an answerProxy in between.
func useUsageDBWithProxy(t *testing.T, dialect string) *answerProxy {
	t.Helper()
	proxy := &answerProxy{}
	useUsageDBVia(t, dialect, func(server string) string {
		proxy.server = server
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				client, err := listener.Accept()
				if err != nil {
					return
				}
				go proxy.serve(client)
			}
		}()
		return listener.Addr().String()
	})
	return proxy
}

// loseAnswerTo loses the answer to the next statement that contains statement.
// With leave the server cannot be reached after that, until set back.
func (p *answerProxy) loseAnswerTo(statement string, leave bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lose, p.leave, p.away = statement, leave, false
}

// lost reports whether the answer was lost.
func (p *answerProxy) lost() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lose == ""
}

func (p *answerProxy) serve(client net.Conn) {
	defer client.Close()
	p.mu.Lock()
	away := p.away
	p.mu.Unlock()
	if away {
		return
	}
	server, err := net.Dial("tcp", p.server)
	if err != nil {
		return
	}
	defer server.Close()
	var losing atomic.Bool
	go func() {
		defer server.Close()
		buffer := make([]byte, 1<<20) // a statement arrives in one piece
		for {
			n, err := client.Read(buffer)
			if err != nil {
				return
			}
			p.mu.Lock()
			if p.lose != "" && strings.Contains(strings.ToLower(strings.NewReplacer("`", "", `"`, "").Replace(string(buffer[:n]))), p.lose) {
				p.lose, p.away = "", p.leave
				losing.Store(true)
			}
			p.mu.Unlock()
			if _, err := server.Write(buffer[:n]); err != nil {
				return
			}
		}
	}()
	buffer := make([]byte, 64<<10)
	for {
		n, err := server.Read(buffer)
		if err != nil || losing.Load() {
			return
		}
		if _, err := client.Write(buffer[:n]); err != nil {
			return
		}
	}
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

			require.NoError(t, FlushBatchUpdates())
			require.NoError(t, FlushBatchUpdates())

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
			logs := captureSystemLog(t, func() { assert.Equal(t, tc.log != "", FlushBatchUpdates() != nil) })
			faults.set(nil)
			users, _ := charged()
			assert.Equal(t, tc.firstUsers, users)
			assert.Contains(t, logs, tc.log)

			require.NoError(t, FlushBatchUpdates())
			require.NoError(t, FlushBatchUpdates())
			users, tokens := charged()
			assert.Equal(t, 3-tc.uncharged, users)
			assert.Equal(t, 3-tc.untouchedTokens, tokens)
			assert.False(t, usageUnsaved())
		})
	}
}

// A connection to a real server ends after a statement was executed and before
// its answer arrives. Whatever the driver makes of that, the statement counts
// once, and the error does not claim that nothing happened.
func TestLostAnswersDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			previousPauses := unknownPreConsumePauses
			t.Cleanup(func() { unknownPreConsumePauses = previousPauses })
			proxy := useUsageDBWithProxy(t, dialect)
			seedUsageSubscriptions(t, SubscriptionResetNever)
			losing := func(statement string, run func()) (logs string) {
				t.Helper()
				proxy.loseAnswerTo(statement, false)
				logs = captureSystemLog(t, run)
				assert.True(t, proxy.lost(), "no answer was lost")
				return logs
			}

			// Settlement of a request, up and down: the server undoes it when the
			// answer to the UPDATE is lost, so it runs again; it stays when only
			// the answer to the COMMIT is lost, so it must not.
			charge := func() error { _, err := ConsumeUserSubscriptionUpTo(11, 100); return err }
			giveBack := func() error { return PostConsumeUserSubscriptionDelta(11, -30) }
			var err error
			losing("update user_subscriptions", func() { err = RepeatFailedWrite(charge) })
			require.NoError(t, err)
			assert.EqualValues(t, 100, usedOf(t, 11))
			losing("commit", func() { err = RepeatFailedWrite(giveBack) })
			assert.True(t, IsWriteResultUnknown(err), "%v", err)
			assert.EqualValues(t, 70, usedOf(t, 11))

			// The charge before a request finds what the lost COMMIT left.
			losing("commit", func() { _, err = PreConsumeUserSubscription("found", 1, "m", 0, 100) })
			require.NoError(t, err)
			assert.EqualValues(t, 170, usedOf(t, 11))
			// When it cannot look, the charge is given back later.
			unknownPreConsumePauses = []time.Duration{100 * time.Millisecond}
			proxy.loseAnswerTo("commit", true)
			logs := captureSystemLog(t, func() { _, err = PreConsumeUserSubscription("given-back", 1, "m", 0, 100) })
			proxy.loseAnswerTo("", false)
			require.Error(t, err)
			assert.Contains(t, logs, "the charge will be looked up and given back")
			assert.Eventually(t, func() bool { return usedOf(t, 11) == 170 }, 10*time.Second, 10*time.Millisecond)

			// The batch flush: one statement, and a refund that crosses a bonus
			// settlement, which is a transaction.
			require.NoError(t, DB.Create(&User{Id: 1, Username: "lost-answer", Quota: 1000, AffCode: "lostanswer"}).Error)
			require.NoError(t, DecreaseUserQuota(1, 100, false))
			logs = losing("update users", func() { assert.True(t, IsWriteResultUnknown(FlushBatchUpdates())) })
			assert.Contains(t, logs, "it is not written again, please check: user 1: balance -100")
			require.NoError(t, FlushBatchUpdates())
			assert.Equal(t, 900, usersByID(t)[1].Quota)
			now := common.GetTimestamp()
			require.NoError(t, DB.Model(&User{}).Where("id = 1").Updates(map[string]any{"bonus_settled_at": now, "bonus_settled_from": now - 1000, "bonus_settled_paid": 80}).Error)
			require.NoError(t, RefundUserQuota(1, 50, now-100))
			logs = losing("commit", func() { assert.True(t, IsWriteResultUnknown(FlushBatchUpdates())) })
			assert.Contains(t, logs, "it is not written again, please check: user 1: balance +50")
			require.NoError(t, FlushBatchUpdates())
			assert.Equal(t, 950, usersByID(t)[1].Quota)

			// Limited channels.
			require.NoError(t, DB.Create(&ChannelQuotaLimit{ChannelId: 1, LimitQuota: 1000}).Error)
			AddChannelQuotaLimitUsage(1, 100, 1)
			losing("update channel_quota_limits", FlushChannelQuotaLimitUsage)
			FlushChannelQuotaLimitUsage()
			assert.EqualValues(t, 100, channelQuotaLimitRow(t, 1).UsedQuota)

			// Dashboard data, a new row and an existing one.
			for _, statement := range []string{"insert into quota_data", "update quota_data"} {
				LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "u", ModelName: "m", CreatedAt: now, Quota: 100})
				losing(statement, SaveQuotaDataCache)
				SaveQuotaDataCache()
			}
			var dashboard []QuotaData
			require.NoError(t, DB.Find(&dashboard).Error)
			require.Len(t, dashboard, 1)
			assert.Equal(t, 200, dashboard[0].Quota)

			// A save of channels reads the same errors, but looks what is stored
			// (runSave): the channel is there once, under the id it is given.
			require.NoError(t, DB.AutoMigrate(&Channel{}, &Ability{}, &SystemTask{}, &SystemTaskLock{}))
			t.Cleanup(WaitForChannelReloads)
			for _, statement := range []string{"insert into channels", "commit"} {
				added := []Channel{{Name: statement, Models: "m1", Group: "default"}}
				losing(statement, func() { err = BatchInsertChannels(added) })
				require.NoError(t, err)
				WaitForChannelReloads()
				var stored []Channel
				require.NoError(t, DB.Where("name = ?", statement).Find(&stored).Error)
				require.Len(t, stored, 1)
				assert.Equal(t, stored[0].Id, added[0].Id)
			}

			// A failed drawing and its refund.
			require.NoError(t, DB.AutoMigrate(&Midjourney{}))
			drawing := &Midjourney{UserId: 1, MjId: "drawing", Status: "IN_PROGRESS", Progress: "10%", Quota: 50}
			require.NoError(t, drawing.Insert())
			drawing.Status, drawing.Progress = "FAILURE", "100%"
			var ended bool
			losing("commit", func() { ended, _, err = drawing.FailWithRefund("IN_PROGRESS") })
			require.NoError(t, err)
			assert.True(t, ended)
			ended, _, err = drawing.FailWithRefund("IN_PROGRESS")
			require.NoError(t, err)
			assert.False(t, ended)
			assert.Equal(t, 1000, usersByID(t)[1].Quota)
		})
	}
}

// The same without a PostgreSQL server: a write whose connection ends before
// the answer is sent once and leaves the result open, while a read is sent
// again on another connection.
func TestPostgresSendsAWriteWithoutAnswerOnce(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	received := make(chan string, 100)
	unanswered := make(chan string, 1) // the statement that ends its connection
	serve := func(conn net.Conn) {
		defer conn.Close()
		backend := pgproto3.NewBackend(conn, conn)
		if _, err := backend.ReceiveStartupMessage(); err != nil {
			return
		}
		backend.Send(&pgproto3.AuthenticationOk{})
		backend.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
		backend.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
		for {
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
			message, err := backend.Receive()
			query, ok := message.(*pgproto3.Query)
			if err != nil || !ok {
				return
			}
			received <- query.String
			select {
			case statement := <-unanswered:
				if query.String == statement {
					return
				}
				unanswered <- statement
			default:
			}
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("UPDATE 1")})
		}
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	pool, err := openPostgres("postgres://u@" + listener.Addr().String() + "/d?sslmode=disable")
	require.NoError(t, err)
	defer pool.Close()
	exec := func(statement string) error { _, err := pool.Exec(statement); return err }
	query := func(statement string) error {
		rows, err := pool.Query(statement)
		if err == nil {
			err = errors.Join(rows.Close(), rows.Err())
		}
		return err
	}
	for _, tc := range []struct {
		statement string
		run       func(statement string) error
		sent      int
	}{
		{statement: "UPDATE t SET n = n + 1", run: exec, sent: 1},
		{statement: "INSERT INTO t VALUES (1) RETURNING id", run: query, sent: 1},
		{statement: "commit", sent: 1, run: func(string) error {
			tx, err := pool.Begin()
			require.NoError(t, err)
			return tx.Commit()
		}},
		{statement: "SELECT 1", run: query, sent: 2},
	} {
		unanswered <- tc.statement
		err := tc.run(tc.statement)
		sent := 0
		for len(received) > 0 {
			if <-received == tc.statement {
				sent++
			}
		}
		assert.Equal(t, tc.sent, sent, tc.statement)
		if tc.sent > 1 {
			assert.NoError(t, err)
			continue
		}
		require.Error(t, err)
		assert.True(t, IsWriteResultUnknown(err), "%s: %v", tc.statement, err)
		assert.True(t, databaseUnreachable(err), "%s: %v", tc.statement, err)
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

	batchUpdateMu.Lock()
	delta := batchUpdateStores[batchRow{BatchUpdateTypeUserQuota, 1}]
	batchUpdateMu.Unlock()
	assert.Equal(t, batchDelta{quota: -265, walletSpent: 310, walletUses: 2, refund: 45, refundAt: 5000}, delta)
	require.NoError(t, FlushBatchUpdates())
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
	<-finish(10 * time.Second)
	assert.Equal(t, 850, usersByID(t)[1].Quota)
	var dashboard QuotaData
	require.NoError(t, DB.First(&dashboard).Error)
	assert.Equal(t, 100, dashboard.Quota)

	require.NoError(t, DecreaseUserQuota(1, 70, false))
	LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "u", ModelName: "late", CreatedAt: 7200, Quota: 30, TokenUsed: 5})
	channelQuotaLimitMu.Lock()
	addChannelQuotaPendingLocked(9, 0, channelQuotaUsage{quota: 40, count: 2}, time.Hour)
	addChannelQuotaPendingLocked(9, 86400, channelQuotaUsage{quota: 5, count: 1}, time.Hour)
	channelQuotaLimitMu.Unlock()
	faults.set(func(step string, _ bool) error {
		if step == "connect" || step == "ping" {
			return mysql.ErrInvalidConn
		}
		return nil
	})
	finish = SaveUsageDuringShutdown()
	var ended <-chan struct{}
	logs := captureSystemLog(t, func() { ended = finish(20 * time.Millisecond) })
	assert.Contains(t, logs, "not written, please correct it: user 1: balance -70, used quota +0, requests +0, wallet usage +70, wallet refunds 0")
	assert.Contains(t, logs, "is not written again: user 1, model late, hour 7200, requests 1, quota 30, tokens 5")
	assert.Contains(t, logs, "limited channel 9: quota +45, requests +3")
	assert.False(t, usageUnsaved() || quotaDataUnsaved(), "an amount that was logged must not be written after that")
	faults.set(nil)
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("it goes on writing after it gave up")
	}
	assert.Equal(t, 850, usersByID(t)[1].Quota)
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

	require.NoError(t, FlushBatchUpdates())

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
	assert.False(t, usageUnsaved())

	// Nothing is written twice.
	require.NoError(t, FlushBatchUpdates())
	assert.Equal(t, 750, getUserQuotaFromDB(t, user.Id))
}

// Usage from before a wallet reward is in the database when the reward is
// granted, also when the periodic flush had already taken it out of the queue.
// Later it would count as use of the new reward.
func TestUsageBeingFlushedIsWrittenBeforeAReward(t *testing.T) {
	faults := useFaultyDB(t)
	queueUsage(t, 1, 100)
	started, answer := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	faults.set(func(step string, done bool) error {
		if !done && strings.Contains(step, "UPDATE `users`") && once.CompareAndSwap(false, true) {
			close(started)
			<-answer
		}
		return nil
	})
	flushed := make(chan error, 1)
	go func() { flushed <- FlushBatchUpdates() }()
	<-started
	time.AfterFunc(50*time.Millisecond, func() { close(answer) })
	flushUserBatchedDeltas(1)
	assert.EqualValues(t, 100, usersByID(t)[1].WalletSpentQuota)
	require.NoError(t, <-flushed)
	assert.EqualValues(t, 100, usersByID(t)[1].WalletSpentQuota)
}

// Writes of the periodic updaters that get no answer do not hold up what the
// last requests cost. The shutdown waits for them in the end, and they count
// once.
func TestShutdownSavesBesideHangingWrites(t *testing.T) {
	for _, tc := range []struct {
		statement string
		save      func()
	}{
		{"UPDATE `users`", func() { assert.NoError(t, FlushBatchUpdates()) }},
		{"INSERT INTO `quota_data`", SaveQuotaDataCache},
	} {
		t.Run(tc.statement, func(t *testing.T) { testShutdownBesideHangingWrite(t, tc.statement, tc.save) })
	}
}

func testShutdownBesideHangingWrite(t *testing.T, statement string, save func()) {
	faults := useFaultyDB(t)
	previousInterval := shutdownSaveInterval
	shutdownSaveInterval = time.Millisecond
	t.Cleanup(func() { shutdownSaveInterval = previousInterval })
	queueUsage(t, 1, 100)
	log := func() {
		LogQuotaData(QuotaDataLogParams{UserID: 1, Username: "u", ModelName: "m", CreatedAt: common.GetTimestamp(), Quota: 100})
	}
	log()
	hanging, answer := make(chan struct{}), make(chan struct{})
	var hangs atomic.Bool
	faults.set(func(step string, done bool) error {
		if done && strings.Contains(step, statement) && hangs.CompareAndSwap(false, true) {
			close(hanging)
			<-answer
		}
		return nil
	})
	saved := make(chan struct{})
	go func() {
		save()
		close(saved)
	}()
	<-hanging
	log() // belongs to the next save

	require.NoError(t, DB.Create(&User{Id: 2, Username: "last-request", Quota: 1000, AffCode: "lastrequest"}).Error)
	require.NoError(t, DecreaseUserQuota(2, 70, false))
	finish := SaveUsageDuringShutdown()
	require.Eventually(t, func() bool { return usersByID(t)[2].Quota == 930 }, 10*time.Second, time.Millisecond, "the usage waits for the hanging write")
	ended := make(chan struct{})
	go func() {
		<-finish(10 * time.Second)
		close(ended)
	}()
	select {
	case <-ended:
		t.Fatal("the shutdown does not wait for the write that is still open")
	case <-time.After(50 * time.Millisecond):
	}
	close(answer)
	<-ended
	<-saved
	assert.Equal(t, 900, usersByID(t)[1].Quota)
	var dashboard []QuotaData
	require.NoError(t, DB.Find(&dashboard).Error)
	require.Len(t, dashboard, 1)
	assert.Equal(t, [2]int{2, 200}, [2]int{dashboard[0].Count, dashboard[0].Quota})
	assert.False(t, usageUnsaved() || quotaDataUnsaved())
}
