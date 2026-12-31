package model

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// forEachOptionSaveDatabase runs test on SQLite and, when TEST_MYSQL_DSN and
// TEST_POSTGRES_DSN are set, on MySQL and PostgreSQL, with empty tables and
// without any price in force.
func forEachOptionSaveDatabase(t *testing.T, test func(t *testing.T, db *gorm.DB)) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			previousOptions, previousMemory := common.OptionMap, common.MemoryCacheEnabled
			previousPrices := map[string]string{
				"ModelRatio": ratio_setting.ModelRatio2JSONString(), "ModelPrice": ratio_setting.ModelPrice2JSONString(),
				"CompletionRatio": ratio_setting.CompletionRatio2JSONString(), "CacheRatio": ratio_setting.CacheRatio2JSONString(),
				"CreateCacheRatio": ratio_setting.CreateCacheRatio2JSONString(), "ImageRatio": ratio_setting.ImageRatio2JSONString(),
				"AudioRatio": ratio_setting.AudioRatio2JSONString(), "AudioCompletionRatio": ratio_setting.AudioCompletionRatio2JSONString(),
			}
			exported := config.GlobalConfig.ExportAllConfigs()
			for _, key := range modelPricingOptionKeys {
				if value, ok := exported[key]; ok {
					previousPrices[key] = value
				}
			}
			previousPause := saveRetryPause
			t.Cleanup(func() {
				common.OptionMap, common.MemoryCacheEnabled = previousOptions, previousMemory
				saveRetryPause = previousPause
				for key, value := range previousPrices {
					require.NoError(t, applyModelPricingOption(key, value))
				}
				InvalidatePricingCache()
			})
			db := useInviteTestDatabase(t, dialect, "", &Option{}, &SystemTask{}, &SystemTaskLock{}, &Channel{}, &Ability{}, &Model{}, &Vendor{}, &PasskeyCredential{})
			t.Cleanup(WaitForChannelReloads)
			common.OptionMap, common.MemoryCacheEnabled = map[string]string{}, false
			saveRetryPause = func(int) {}
			for key := range previousPrices {
				require.NoError(t, applyModelPricingOption(key, "{}"))
				require.NoError(t, db.Create(&Option{Key: key, Value: "{}"}).Error)
			}
			InvalidatePricingCache()
			test(t, db)
		})
	}
}

// countStatements counts the statements by table until the test ends.
func countStatements(t *testing.T, db *gorm.DB) (reads, writes map[string]int) {
	t.Helper()
	reads, writes = map[string]int{}, map[string]int{}
	const name = "option_save_test:count"
	count := func(statements map[string]int) func(*gorm.DB) {
		return func(tx *gorm.DB) { statements[tx.Statement.Table]++ }
	}
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(name, count(reads)))
	require.NoError(t, db.Callback().Row().After("gorm:row").Register(name, count(reads)))
	require.NoError(t, db.Callback().Create().After("gorm:create").Register(name, count(writes)))
	require.NoError(t, db.Callback().Update().After("gorm:update").Register(name, count(writes)))
	return reads, writes
}

func priceChange(t *testing.T, name string, pricing PricingValues) ModelPricingChange {
	t.Helper()
	snapshot, err := GetModelPricingSnapshot([]string{name})
	require.NoError(t, err)
	return ModelPricingChange{ModelName: name, ExpectedVersion: snapshot.Entries[0].Version, Pricing: pricing}
}

func storedOption(t *testing.T, key string) string {
	t.Helper()
	value, err := GetStoredOptionValue(key)
	require.NoError(t, err)
	return value
}

func storedSyncTaskCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var count int64
	require.NoError(t, db.Model(&SystemTask{}).Count(&count).Error)
	return count
}

// lateCommitPool breaks the connection during the first COMMIT, which reaches
// the database only once somebody has looked for the save and it starts again.
type lateCommitPool struct {
	*sql.DB
	underWay *sql.Tx
	broken   bool
}

type lateCommitTx struct {
	*sql.Tx
	pool *lateCommitPool
}

func (pool *lateCommitPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	if pool.underWay != nil {
		if err := pool.underWay.Commit(); err != nil {
			return nil, err
		}
		pool.underWay = nil
	}
	// Not ctx, whose end would roll the late transaction back.
	tx, err := pool.DB.BeginTx(context.Background(), opts)
	return &lateCommitTx{tx, pool}, err
}

func (tx *lateCommitTx) Commit() error {
	if tx.pool.broken {
		return tx.Tx.Commit()
	}
	tx.pool.broken, tx.pool.underWay = true, tx.Tx
	return driver.ErrBadConn
}

// useSavePool makes the saves of run go through pool.
func useSavePool(pool gorm.ConnPool, run func()) {
	previous := DB
	defer func() {
		WaitForChannelReloads()
		DB = previous
	}()
	DB = DB.Session(&gorm.Session{Context: context.Background()}) // has its own Statement
	DB.Statement.ConnPool = pool
	run()
}

// A price save writes the rows it changes with one statement, however many
// models it changes. The price list is not built from the database again, but
// the next request sees the new prices. The same request sent again finds them
// stored and writes nothing.
func TestModelPricingSaveWritesOnlyWhatChangedAndShowsAtOnce(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		channel := Channel{Name: "one", Type: constant.ChannelTypeOpenAI, Key: "sk", Status: common.ChannelStatusEnabled, Group: "default", Models: "first,second"}
		require.NoError(t, db.Create(&channel).Error)
		for _, name := range []string{"first", "second"} {
			require.NoError(t, db.Create(&Ability{Group: "default", Model: name, ChannelId: channel.Id, Enabled: true}).Error)
		}
		_, err := SaveModelPricing([]ModelPricingChange{
			priceChange(t, "first", PricingValues{"ModelRatio": 1.0}),
			priceChange(t, "second", PricingValues{"ModelRatio": 1.0}),
		})
		require.NoError(t, err)
		require.Len(t, GetPricing(), 2)

		changes := []ModelPricingChange{
			priceChange(t, "first", PricingValues{"ModelPrice": 0.5}),
			priceChange(t, "second", PricingValues{"ModelPrice": 0.25}),
		}
		tasks := storedSyncTaskCount(t, db)
		reads, writes := countStatements(t, db)
		entries, err := SaveModelPricing(changes)
		require.NoError(t, err)
		listed := pricingByModel(GetPricing())
		abilities, options, syncTasks := reads["abilities"], writes["options"], writes["system_tasks"]
		assert.Zero(t, abilities, "neither the save nor the next price list reads the abilities")
		assert.Equal(t, 1, options, "ModelPrice and ModelRatio change with one statement")
		assert.Equal(t, 1, syncTasks)
		assert.Equal(t, tasks+1, storedSyncTaskCount(t, db))
		assert.Equal(t, 0.5, listed["first"].ModelPrice)
		assert.Equal(t, 0.25, listed["second"].ModelPrice)
		assert.JSONEq(t, `{"first":0.5,"second":0.25}`, storedOption(t, "ModelPrice"))
		require.Len(t, entries, 2)
		assert.Equal(t, PricingValues{"ModelPrice": 0.5}, entries[0].Configured)
		assert.Equal(t, priceChange(t, "first", nil).ExpectedVersion, entries[0].Version)

		again, err := SaveModelPricing(changes)
		require.NoError(t, err, "the answer to the first request may have got lost")
		assert.Equal(t, entries, again)
		assert.Equal(t, options, writes["options"], "nothing is written for prices that are stored already")
		assert.Equal(t, tasks+1, storedSyncTaskCount(t, db))
	})
}

// A save whose COMMIT got no answer is looked up before anybody is told that it
// failed, and one that lost its connection earlier, or was stopped by another
// transaction, runs again.
func TestModelPricingSaveSurvivesDatabaseTrouble(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, UpdateModelPricing([]ModelPricingChange{priceChange(t, "model", PricingValues{"ModelPrice": 1.0})}))
		tasks := storedSyncTaskCount(t, db)

		sqlDB, err := db.DB()
		require.NoError(t, err)
		pools := []gorm.ConnPool{lostCommitPool{sqlDB}}
		if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			// The look for the save needs a connection beside the late one.
			sqlDB.SetMaxOpenConns(3)
			pools = append(pools, &lateCommitPool{DB: sqlDB})
		}
		for i, pool := range pools {
			price := 10 * float64(i+1)
			change := priceChange(t, "model", PricingValues{"ModelPrice": price})
			useSavePool(pool, func() { _, err = SaveModelPricing([]ModelPricingChange{change}) })
			require.NoError(t, err)
			assert.JSONEq(t, fmt.Sprintf(`{"model":%v}`, price), storedOption(t, "ModelPrice"))
			inForce, _ := ratio_setting.GetModelPrice("model", false)
			assert.Equal(t, price, inForce, "the saved price is in force")
			tasks++
			assert.Equal(t, tasks, storedSyncTaskCount(t, db), "the save is not stored twice")
		}

		var trouble error
		const name = "option_save_test:trouble"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if trouble != nil && tx.Statement.Table == "system_tasks" {
				_ = tx.AddError(trouble)
				trouble = nil
			}
		}))
		for i, err := range []error{driver.ErrBadConn, &mysql.MySQLError{Number: 1213}, &mysql.MySQLError{Number: 1205}} {
			trouble = err
			price := float64(3 + i)
			require.NoError(t, UpdateModelPricing([]ModelPricingChange{priceChange(t, "model", PricingValues{"ModelPrice": price})}))
			assert.Nil(t, trouble)
			inForce, _ := ratio_setting.GetModelPrice("model", false)
			assert.Equal(t, price, inForce)
			assert.Equal(t, tasks+1+int64(i), storedSyncTaskCount(t, db), "the first attempt is rolled back")
		}

		// The saves before it on this node took all of its time.
		late, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		_, err = saveModelPricing(late, []ModelPricingChange{priceChange(t, "model", PricingValues{"ModelPrice": 9.0})})
		var message *common.Message
		require.ErrorAs(t, err, &message)
		assert.Contains(t, message.Error(), "Nothing was saved")
		assert.JSONEq(t, `{"model":5}`, storedOption(t, "ModelPrice"))
	})
}

// Taking a model out of the channels needs the more time the more channels
// there are, so nothing cuts it off while the database answers: a limit would
// do that in every attempt. Trouble with the database is handled as in the
// other saves, and the result stays that of the run that removed the model.
func TestModelDeletionFromChannelsIsNotCutOff(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		sqlDB, err := db.DB()
		require.NoError(t, err)
		attempts, limited, trouble := 0, false, ""
		const name = "option_save_test:deletion"
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table != "channels" {
				return
			}
			attempts++
			_, limited = tx.Statement.Context.Deadline()
			if trouble == "slow line" {
				wait := map[string]string{"mysql": "SELECT SLEEP(0.4)", "postgres": "SELECT pg_sleep(0.4)"}[tx.Name()]
				for range 4 {
					_ = tx.AddError(tx.Session(&gorm.Session{NewDB: true}).Exec(wait).Error)
				}
			}
		}))
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if trouble == "deadlock" && tx.Statement.Table == "system_tasks" {
				_ = tx.AddError(&mysql.MySQLError{Number: 1213})
				trouble = ""
			}
		}))
		for _, tc := range []struct {
			trouble  string
			pool     gorm.ConnPool
			attempts int
			sqlite   bool
		}{
			{trouble: "none", pool: sqlDB, attempts: 1, sqlite: true},
			{trouble: "deadlock", pool: sqlDB, attempts: 2, sqlite: true},
			{trouble: "lost commit", pool: lostCommitPool{sqlDB}, attempts: 1, sqlite: true},
			{trouble: "late commit", pool: &lateCommitPool{DB: sqlDB}, attempts: 1},
			{trouble: "slow line", pool: sqlDB, attempts: 1},
		} {
			t.Run(tc.trouble, func(t *testing.T) {
				if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
					if !tc.sqlite {
						t.Skip("SQLite runs in this process")
					}
				} else {
					sqlDB.SetMaxOpenConns(3)
				}
				limit := saveAnswerLimit
				t.Cleanup(func() { saveAnswerLimit = limit })
				metadata := Model{ModelName: "gone", Status: 1}
				require.NoError(t, metadata.Insert())
				channel := Channel{Name: "one", Type: constant.ChannelTypeOpenAI, Key: "sk", Status: common.ChannelStatusEnabled, Group: "default", Models: "gone,kept"}
				require.NoError(t, db.Create(&channel).Error)
				require.NoError(t, UpdateModelPricing([]ModelPricingChange{
					priceChange(t, "gone", PricingValues{"ModelPrice": 1.0}), priceChange(t, "kept", PricingValues{"ModelPrice": 2.0}),
				}))

				attempts, trouble = 0, tc.trouble
				if trouble == "slow line" {
					saveAnswerLimit = time.Second
				}
				var result ModelDeleteResult
				useSavePool(tc.pool, func() { result, err = DeleteModelMetadata([]int{metadata.Id}, true, true) })
				require.NoError(t, err)
				assert.Equal(t, ModelDeleteResult{DeletedCount: 1, UpdatedChannels: 1}, result)
				assert.Equal(t, tc.attempts, attempts)
				assert.False(t, limited, "the transaction has a deadline")
				require.NoError(t, db.First(&channel, channel.Id).Error)
				assert.Equal(t, "kept", channel.Models)
				assert.JSONEq(t, `{"kept":2}`, storedOption(t, "ModelPrice"))
				_, priced := ratio_setting.GetModelPrice("gone", false)
				assert.False(t, priced)
				require.NoError(t, db.Delete(&channel).Error)
			})
		}
	})
}

// silentPool gives no answer to the first statement that writes to table. The
// statement reaches the database when arrive is called, on the connection that
// is closed by then: a transaction that began on it is rolled back.
type silentPool struct {
	*sql.DB
	table  string
	held   chan func() error // the statement, once its answer is given up
	forced chan struct{}     // ends the wait of a statement without a limit
}

type silentTx struct {
	*sql.Tx
	pool *silentPool
	lost bool
}

func newSilentPool(t *testing.T, db *gorm.DB, table string) *silentPool {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
		sqlDB.SetMaxOpenConns(4)
	}
	limit := saveAnswerLimit
	saveAnswerLimit = 500 * time.Millisecond
	pool := &silentPool{DB: sqlDB, table: table, held: make(chan func() error, 1), forced: make(chan struct{})}
	t.Cleanup(func() { saveAnswerLimit = limit })
	return pool
}

func (pool *silentPool) silent(ctx context.Context, query string, arrive func() error) bool {
	if pool.table == "" || !strings.HasPrefix(query, "INSERT INTO") || !strings.Contains(query, pool.table) {
		return false
	}
	pool.table = ""
	select {
	case <-ctx.Done():
	case <-pool.forced:
	}
	pool.held <- arrive
	return true
}

func (pool *silentPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if pool.silent(ctx, query, func() error { _, err := pool.DB.Exec(query, args...); return err }) {
		return nil, driver.ErrBadConn
	}
	return pool.DB.ExecContext(ctx, query, args...)
}

func (pool *silentPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if pool.silent(ctx, query, func() error { _, err := pool.DB.Exec(query, args...); return err }) {
		return nil, driver.ErrBadConn
	}
	return pool.DB.QueryContext(ctx, query, args...)
}

func (pool *silentPool) BeginTx(_ context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	// Not the context, whose end would roll back what is still to arrive.
	tx, err := pool.DB.BeginTx(context.Background(), opts)
	return &silentTx{Tx: tx, pool: pool}, err
}

func (tx *silentTx) arrive(query string, args []any) func() error {
	return func() error {
		_, err := tx.Tx.Exec(query, args...)
		return errors.Join(err, tx.Tx.Rollback())
	}
}

func (tx *silentTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if tx.pool.silent(ctx, query, tx.arrive(query, args)) {
		tx.lost = true
		return nil, driver.ErrBadConn
	}
	return tx.Tx.ExecContext(ctx, query, args...)
}

func (tx *silentTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if tx.pool.silent(ctx, query, tx.arrive(query, args)) {
		tx.lost = true
		return nil, driver.ErrBadConn
	}
	return tx.Tx.QueryContext(ctx, query, args...)
}

func (tx *silentTx) Rollback() error {
	if tx.lost {
		return nil
	}
	return tx.Tx.Rollback()
}

// A statement that was given up can reach the database long after, when
// something on the way still delivers it. By then a newer value may be stored,
// which stays.
func TestLateStatementDoesNotUndoANewerOptionSave(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			t.Skip("SQLite runs in this process")
		}
		previousLink := common.TopUpLink
		t.Cleanup(func() { common.TopUpLink = previousLink })
		require.NoError(t, UpdateOption("TopUpLink", "old"))
		tasks := storedSyncTaskCount(t, db)

		pool, late := newSilentPool(t, db, "options"), make(chan error, 1)
		go func() {
			arrive := <-pool.held
			time.Sleep(saveAnswerLimit / 2)
			late <- arrive()
		}()
		useSavePool(pool, func() {
			require.NoError(t, UpdateOption("TopUpLink", "second"), "the attempt after the one without an answer")
			require.NoError(t, UpdateOption("TopUpLink", "newer"))
		})
		require.NoError(t, <-late)
		assert.Equal(t, "newer", storedOption(t, "TopUpLink"))
		assert.Equal(t, "newer", common.TopUpLink)
		assert.Equal(t, tasks+2, storedSyncTaskCount(t, db))
	})
}

// What a save writes beside the settings does not hold up the request without
// end either: the task for the other nodes, and the row of the audit log.
func TestNothingBesideASaveWaitsWithoutEnd(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		previousRetries, previousAddress, previousPolicy := common.RetryTimes, system_setting.ServerAddress, requestPolicySnapshot.Load()
		previousPasskey, previousLogDB := *system_setting.GetPasskeySettings(), LOG_DB
		t.Cleanup(func() {
			common.RetryTimes, system_setting.ServerAddress, LOG_DB = previousRetries, previousAddress, previousLogDB
			*system_setting.GetPasskeySettings() = previousPasskey
			requestPolicySnapshot.Store(previousPolicy)
		})
		for _, test := range []struct {
			name, table string
			transaction bool
			run         func() error
			check       func(t *testing.T)
		}{
			{"a request policy setting", "system_tasks", true, func() error { return UpdateOption("RetryTimes", "4") }, func(t *testing.T) {
				assert.Equal(t, "4", storedOption(t, "RetryTimes"))
				assert.Equal(t, 4, CurrentRequestPolicy().RetryTimes)
			}},
			{"the website address", "system_tasks", true, func() error { return UpdateOption("ServerAddress", "https://a.example.com") }, func(t *testing.T) {
				assert.Equal(t, "https://a.example.com", storedOption(t, "ServerAddress"))
				assert.Equal(t, "https://a.example.com", system_setting.ServerAddress)
			}},
			{"the task of a stored change", "system_tasks", false, func() error { BumpSyncTopic(SyncTopicOptions); return nil }, nil},
			{"the audit log", "audit_logs", false, func() error {
				LOG_DB = DB
				RecordAuditLog(nil, AuditLog{Username: "root", ActorRole: common.RoleRootUser})
				return nil
			}, nil},
		} {
			t.Run(test.name, func(t *testing.T) {
				if test.transaction && common.UsingMainDatabase(common.DatabaseTypeSQLite) {
					t.Skip("SQLite runs in this process")
				}
				pool := newSilentPool(t, db, test.table)
				endless := time.AfterFunc(10*time.Second, func() {
					t.Error("it still waits after 10 seconds")
					close(pool.forced)
				})
				go func() {
					// The connection closes, and nothing is left of the statement.
					if arrive := <-pool.held; test.transaction {
						_ = arrive()
					}
				}()
				useSavePool(pool, func() { require.NoError(t, test.run()) })
				endless.Stop()
				if test.check != nil {
					test.check(t)
				}
			})
		}
	})
}

// A save whose answer got lost is looked up before anybody is told that it
// failed.
func TestOptionSaveWithoutAnAnswerIsLookedUp(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		previousLink := common.TopUpLink
		t.Cleanup(func() { common.TopUpLink = previousLink })
		sqlDB, err := db.DB()
		require.NoError(t, err)
		onSQLite := common.UsingMainDatabase(common.DatabaseTypeSQLite)
		if !onSQLite {
			sqlDB.SetMaxOpenConns(3)
		}
		silent := "" // the table whose reads get no answer
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("option_save_test:answers", func(tx *gorm.DB) {
			if silent != "" && tx.Statement.Table == silent {
				_ = tx.AddError(driver.ErrBadConn)
			}
		}))
		for _, test := range []struct {
			name, silent    string
			pool            gorm.ConnPool
			failure, stored string
		}{
			{name: "the database is back for the look", pool: lostCommitPool{sqlDB}, stored: "new"},
			{name: "the save arrives after the look", pool: &lateCommitPool{DB: sqlDB}, stored: "new"},
			{name: "the database stays away", silent: "system_tasks", pool: lostCommitPool{sqlDB}, failure: "it is not known whether the change was stored", stored: "new"},
			{name: "nothing was sent", silent: "options", pool: sqlDB, failure: "Nothing was saved", stored: "old"},
		} {
			t.Run(test.name, func(t *testing.T) {
				if _, late := test.pool.(*lateCommitPool); late && onSQLite {
					t.Skip("SQLite runs in this process")
				}
				require.NoError(t, UpdateOption("TopUpLink", "old"))
				tasks := storedSyncTaskCount(t, db)
				silent = test.silent
				useSavePool(test.pool, func() { err = UpdateOption("TopUpLink", "new") })
				silent = ""
				assert.Equal(t, test.stored, storedOption(t, "TopUpLink"))
				if test.failure != "" {
					var message *common.Message
					require.ErrorAs(t, err, &message)
					assert.Contains(t, message.Error(), test.failure)
					assert.Equal(t, "old", common.TopUpLink)
					err = UpdateOption("TopUpLink", "new")
				}
				require.NoError(t, err)
				assert.Equal(t, "new", common.TopUpLink)
				assert.Equal(t, tasks+1, storedSyncTaskCount(t, db), "the other nodes are told once")
			})
		}
		if onSQLite {
			return
		}

		// Somebody holds the row and does not let go of it.
		require.NoError(t, UpdateOption("TopUpLink", "old"))
		limit := saveAnswerLimit
		t.Cleanup(func() { saveAnswerLimit = limit })
		saveAnswerLimit = 300 * time.Millisecond
		holder := db.Begin()
		require.NoError(t, holder.Error)
		require.NoError(t, lockForUpdate(holder).First(&Option{}, &Option{Key: "TopUpLink"}).Error)
		err = UpdateOption("TopUpLink", "new")
		require.NoError(t, holder.Rollback().Error)
		require.ErrorContains(t, err, "Nothing was saved")
		assert.Equal(t, "old", storedOption(t, "TopUpLink"))
	})
}

// The website address decides on the Passkey domain, and the one before stays
// usable. A save that is stored although its answer got lost must not be run
// against its own result, which would drop the domain that it keeps.
func TestPasskeyDomainSaveWithoutAnAnswerKeepsItsResult(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		settings, previousAddress := system_setting.GetPasskeySettings(), system_setting.ServerAddress
		previous := *settings
		t.Cleanup(func() { *settings, system_setting.ServerAddress = previous, previousAddress })
		sqlDB, err := db.DB()
		require.NoError(t, err)
		pools := []gorm.ConnPool{lostCommitPool{sqlDB}}
		if !common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			sqlDB.SetMaxOpenConns(3)
			pools = append(pools, &lateCommitPool{DB: sqlDB})
		}
		for _, pool := range pools {
			require.NoError(t, db.Where(map[string]any{"key": []string{"ServerAddress", "passkey.rp_id", "passkey.legacy_rp_ids", "passkey.origins"}}).Delete(&Option{}).Error)
			settings.RPID, settings.LegacyRPIDs, settings.Origins = "", "", ""
			system_setting.ServerAddress = "https://www.example.com"
			tasks := storedSyncTaskCount(t, db)
			var change *PasskeyDomainChange
			useSavePool(pool, func() {
				change, err = UpdatePasskeyDomainOptions(map[string]string{"ServerAddress": "https://example.com"}, false, "")
			})
			require.NoError(t, err)
			assert.Equal(t, "www.example.com", change.PreviousRPID)
			assert.Equal(t, "www.example.com", change.LegacyRPIDs)
			assert.Equal(t, "https://example.com", storedOption(t, "ServerAddress"))
			assert.Equal(t, "www.example.com", storedOption(t, "passkey.legacy_rp_ids"))
			assert.Equal(t, []string{"example.com", "www.example.com"}, system_setting.PasskeySettingsSnapshot().RelyingPartyIDs())
			assert.Equal(t, tasks+1, storedSyncTaskCount(t, db), "the save is stored once")
		}
	})
}

// A pricing row that is not JSON, or one price of a type no price can have,
// keeps nobody from saving other prices. Both are reported, stay stored until
// somebody repairs them, and never turn into a price of 0.
func TestDamagedPricesDoNotBlockTheOthers(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, UpdateModelPricing([]ModelPricingChange{
			priceChange(t, "kept", PricingValues{"ModelRatio": 1.0, "CompletionRatio": 4.0}),
		}))
		const damaged, mixed = `{"kept":4,"lost":`, `{"broken":"x","priced":1}`
		require.NoError(t, db.Save(&Option{Key: "CompletionRatio", Value: damaged}).Error)
		require.NoError(t, db.Save(&Option{Key: "ModelPrice", Value: mixed}).Error)

		require.NoError(t, LoadOptionsFromDatabase())
		assert.Equal(t, 4.0, ratio_setting.GetCompletionRatio("kept"), "the last known prices stay in force")
		_, priced := ratio_setting.GetModelPrice("broken", false)
		assert.False(t, priced, "a value that is no price does not make the model free")
		price, _ := ratio_setting.GetModelPrice("priced", false)
		assert.Equal(t, 1.0, price)

		// A node that starts now has never known the prices of the damaged row.
		loaded := maps.Clone(modelPricingLoaded)
		delete(modelPricingLoaded, "CompletionRatio")
		require.Error(t, updateOptionMap("CompletionRatio", damaged))
		assert.Equal(t, "{}", ratio_setting.CompletionRatio2JSONString(), "it does not take the built-in ones instead")
		modelPricingLoaded = loaded

		snapshot, err := GetModelPricingSnapshot(nil)
		require.NoError(t, err)
		require.Len(t, snapshot.Problems, 2)
		assert.Equal(t, "CompletionRatio", snapshot.Problems[0].Key)
		assert.NotEmpty(t, snapshot.Problems[0].Error)
		assert.Equal(t, ModelPricingProblem{Key: "ModelPrice", Models: []string{"broken"}}, snapshot.Problems[1])

		require.NoError(t, UpdateModelPricing([]ModelPricingChange{priceChange(t, "other", PricingValues{"ModelPrice": 2.0})}))
		assert.JSONEq(t, `{"broken":"x","priced":1,"other":2}`, storedOption(t, "ModelPrice"))
		assert.Equal(t, damaged, storedOption(t, "CompletionRatio"))

		err = UpdateModelPricing([]ModelPricingChange{priceChange(t, "other", PricingValues{"ModelRatio": 1.0, "CompletionRatio": 2.0})})
		var refused *ModelPricingRefusedError
		require.ErrorAs(t, err, &refused)
		require.Len(t, refused.Models, 1)
		assert.Equal(t, ModelPricingRefusedDamaged, refused.Models[0].Code)
		assert.Contains(t, refused.Models[0].MessageKey, "whose stored value is damaged", "the console translates it")
		assert.Equal(t, map[string]any{"model": "other", "key": "CompletionRatio"}, refused.Models[0].MessageParams)
		assert.Contains(t, err.Error(), "CompletionRatio")

		require.NoError(t, UpdateModelPricing([]ModelPricingChange{priceChange(t, "broken", PricingValues{"ModelPrice": 3.0})}))
		assert.JSONEq(t, `{"broken":3,"priced":1,"other":2}`, storedOption(t, "ModelPrice"))
		require.NoError(t, UpdateOption("CompletionRatio", `{"kept":5}`), "the whole row can be replaced")
		assert.Equal(t, 5.0, ratio_setting.GetCompletionRatio("kept"))
		snapshot, err = GetModelPricingSnapshot(nil)
		require.NoError(t, err)
		assert.Empty(t, snapshot.Problems)

		// Saving a whole row checks the models it changes, not every stored one.
		const invalid = `{"stale":"tier("}`
		require.NoError(t, db.Save(&Option{Key: "billing_setting.billing_expr", Value: invalid}).Error)
		require.NoError(t, UpdateOption("billing_setting.billing_expr", `{"stale":"tier(","new":"tier(\"base\", p * 1)"}`))
		assert.Error(t, UpdateOption("billing_setting.billing_expr", `{"stale":"tier((","new":"tier(\"base\", p * 1)"}`))
		expression, _ := billing_setting.GetBillingExpr("new")
		assert.Equal(t, `tier("base", p * 1)`, expression)
	})
}

// A reload of the options reads the table before it changes the memory. A save
// of this node in between stays in force.
func TestOptionReloadKeepsSavesItOverlaps(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		previousLink := common.TopUpLink
		t.Cleanup(func() { common.TopUpLink = previousLink })
		require.NoError(t, UpdateOption("TopUpLink", "https://old.example.com"))
		require.NoError(t, UpdateModelPricing([]ModelPricingChange{priceChange(t, "model", PricingValues{"ModelPrice": 1.0})}))
		change := priceChange(t, "model", PricingValues{"ModelPrice": 2.0})

		loading := true
		const name = "option_save_test:overlap"
		require.NoError(t, db.Callback().Query().After("gorm:after_query").Register(name, func(tx *gorm.DB) {
			if !loading {
				return
			}
			loading = false
			require.NoError(t, UpdateOption("TopUpLink", "https://new.example.com"))
			require.NoError(t, UpdateModelPricing([]ModelPricingChange{change}))
		}))
		require.NoError(t, LoadOptionsFromDatabase())
		require.False(t, loading)
		assert.Equal(t, "https://new.example.com", common.TopUpLink)
		price, _ := ratio_setting.GetModelPrice("model", false)
		assert.Equal(t, 2.0, price)
	})
}

// Options are stored together or not at all. Only the ones that differ are
// written, and a value that no node could load is refused before that.
func TestOptionSavesWriteOnlyDifferencesAndNothingUnloadable(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		previousLink, previousFooter := common.TopUpLink, common.Footer
		t.Cleanup(func() { common.TopUpLink, common.Footer = previousLink, previousFooter })
		require.NoError(t, UpdateOptionsBulk(map[string]string{"TopUpLink": "one", "Footer": "one"}))
		assert.Equal(t, "one", storedOption(t, "TopUpLink"))
		tasks := storedSyncTaskCount(t, db)
		_, writes := countStatements(t, db)

		require.NoError(t, UpdateOptionsBulk(map[string]string{"TopUpLink": "one", "Footer": "one"}))
		require.NoError(t, UpdateOption("Footer", "one"))
		assert.Empty(t, writes, "unchanged values write nothing")

		require.NoError(t, UpdateOptionsBulk(map[string]string{"TopUpLink": "two", "Footer": "two"}))
		assert.Equal(t, map[string]int{"options": 1, "system_tasks": 1}, writes)
		assert.Equal(t, tasks+1, storedSyncTaskCount(t, db))
		assert.Equal(t, "two", common.Footer)

		for key, value := range map[string]string{
			"UserUsableGroups": `{"default":`, "GroupRatio": `{"default":"x"}`, "GroupGroupRatio": `{"default":1}`,
			"TopupGroupRatio": `[]`, "AutoGroups": `{}`, "Chats": `{}`, "group_ratio_setting.group_special_usable_group": `{"a":"b"}`,
			"fetch_setting.allowed_ports": `["80","9000-8000"]`,
		} {
			assert.Error(t, UpdateOption(key, value), key)
			assert.Empty(t, storedOption(t, key), "%s is not stored", key)
			assert.Error(t, UpdateOptionsBulk(map[string]string{"Footer": "three", key: value}), key)
		}
		assert.Error(t, UpdateOptionsBulk(map[string]string{"Footer": "three", "ModelPrice": `{}`}), "prices have a transaction of their own")
		assert.Equal(t, "two", storedOption(t, "Footer"))
		assert.Equal(t, "two", common.Footer)
	})
}

// The settings page used to store the allowed ports of server side fetches as
// numbers. They stay in force as the ports they name, and a list with
// anything but ports and port ranges is not stored.
func TestAllowedPortsAreTheOnesStored(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		const key = "fetch_setting.allowed_ports"
		setting := system_setting.GetFetchSetting()
		previous := *setting
		t.Cleanup(func() { *setting = previous })
		allows := func(port int) bool {
			protection, err := common.NewSSRFProtectionFromFetchSetting(false, false, false, nil, nil, setting.AllowedPorts, false)
			require.NoError(t, err)
			return protection.ValidateNetworkTarget("images.example.com", port) == nil
		}

		setting.AllowedPorts = []string{"80", "443", "8080", "8443"}
		require.NoError(t, db.Create(&Option{Key: key, Value: "[443,3000]"}).Error)
		require.NoError(t, LoadOptionsFromDatabase())
		assert.EqualValues(t, []string{"443", "3000"}, setting.AllowedPorts)
		assert.Equal(t, []bool{false, true, true}, []bool{allows(80), allows(443), allows(3000)})

		require.NoError(t, UpdateOption(key, `["443","8000-9000"]`))
		assert.EqualValues(t, []string{"443", "8000-9000"}, setting.AllowedPorts)
		assert.Equal(t, []bool{false, true, true}, []bool{allows(3000), allows(443), allows(8500)})

		for _, value := range []string{`["http"]`, `["80-90-100"]`, `["9000-8000"]`, `["65536"]`, `[0]`, `[443.5]`, `[true]`, `[null]`, `"443"`, `443`, ``} {
			assert.Error(t, UpdateOption(key, value), value)
		}
		assert.Equal(t, `["443","8000-9000"]`, storedOption(t, key))
		assert.EqualValues(t, []string{"443", "8000-9000"}, setting.AllowedPorts)

		// A list no version of the page could store must not open every port.
		require.NoError(t, updateOptionMap(key, `[true]`))
		assert.EqualValues(t, []string{"443", "8000-9000"}, setting.AllowedPorts)

		require.NoError(t, UpdateOption(key, `[]`))
		assert.True(t, allows(1), "an empty list allows every port")
		require.NoError(t, UpdateOption(key, `[443]`))
		assert.Equal(t, []bool{false, true}, []bool{allows(80), allows(443)}, "after an empty list the next one is in force")
	})
}

// Older versions of the payment page also stored decimal top-up amounts, which
// no order can have. The list stays in force without them, the log names them
// when the list changes, and they do not keep the page from being saved.
func TestTopUpAmountsInForceAreTheWholeNumbersStored(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		const key = "payment_setting.amount_options"
		setting := operation_setting.GetPaymentSetting()
		previous, previousFooter, previousWriter := setting.AmountOptions, common.Footer, gin.DefaultErrorWriter
		t.Cleanup(func() {
			setting.AmountOptions, common.Footer, gin.DefaultErrorWriter = previous, previousFooter, previousWriter
		})
		var logged bytes.Buffer
		gin.DefaultErrorWriter = &logged
		logLines := func() []string {
			lines := slices.Collect(strings.Lines(logged.String()))
			logged.Reset()
			return lines
		}

		setting.AmountOptions = []int{10, 20, 50}
		require.NoError(t, db.Create(&Option{Key: key, Value: "[5,9.9,30]"}).Error)
		require.NoError(t, LoadOptionsFromDatabase())
		assert.EqualValues(t, []int{5, 30}, setting.AmountOptions)
		lines := logLines()
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "9.9")

		require.NoError(t, LoadOptionsFromDatabase())
		assert.EqualValues(t, []int{5, 30}, setting.AmountOptions)
		assert.Empty(t, logLines(), "a periodic reload of the same list")

		saved := `[5,9.9,30,1e2,"7",null,0.5]`
		require.NoError(t, UpdateOptionsBulk(map[string]string{key: saved, "Footer": "saved with the amounts"}))
		assert.Equal(t, saved, storedOption(t, key))
		assert.Equal(t, "saved with the amounts", common.Footer)
		assert.EqualValues(t, []int{5, 30, 100}, setting.AmountOptions)
		lines = logLines()
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], `9.9, "7", null, 0.5`)

		require.NoError(t, UpdateOption(key, `[5,30]`))
		require.NoError(t, UpdateOption(key, ``), "the page sends this for an emptied field")
		assert.EqualValues(t, []int{5, 30}, setting.AmountOptions)
		assert.Empty(t, logLines())
	})
}

// Settings that need each other are checked with the values saved together.
func TestOptionsSavedTogetherAreCheckedTogether(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, _ *gorm.DB) {
		resend := map[string]string{"EmailProvider": "resend", "ResendApiKey": "re_test", "ResendFrom": "mail@example.com"}
		assert.Error(t, UpdateOption("EmailProvider", "resend"), "without a key")
		require.NoError(t, UpdateOptionsBulk(resend))
		incomplete := maps.Clone(resend)
		incomplete["ResendApiKey"] = ""
		assert.Error(t, UpdateOptionsBulk(incomplete))
		assert.Equal(t, "re_test", storedOption(t, "ResendApiKey"))

		// The website address goes with the Passkey domains, which have a
		// transaction of their own. The other settings are checked all the same.
		previousAddress, previousRetries, previousPolicy := system_setting.ServerAddress, common.RetryTimes, requestPolicySnapshot.Load()
		previousPasskey := *system_setting.GetPasskeySettings()
		t.Cleanup(func() {
			system_setting.ServerAddress, common.RetryTimes = previousAddress, previousRetries
			*system_setting.GetPasskeySettings() = previousPasskey
			requestPolicySnapshot.Store(previousPolicy)
		})
		const address = "https://a.example.com"
		assert.Error(t, UpdateOptionsBulk(map[string]string{"ServerAddress": address, "RetryTimes": "abc"}))
		assert.Error(t, UpdateOptionsBulk(map[string]string{"ServerAddress": address, "ModelPrice": `{}`}))
		assert.Empty(t, storedOption(t, "ServerAddress"))
		assert.Empty(t, storedOption(t, "RetryTimes"))
		assert.Equal(t, previousRetries, common.RetryTimes)
		require.NoError(t, UpdateOptionsBulk(map[string]string{"ServerAddress": address, "RetryTimes": "4"}))
		assert.Equal(t, address, storedOption(t, "ServerAddress"))
		assert.Equal(t, 4, common.RetryTimes)
		assert.Equal(t, 4, CurrentRequestPolicy().RetryTimes, "the new policy is in force")
	})
}
