package model

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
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
			db := useInviteTestDatabase(t, dialect, "", &Option{}, &SystemTask{}, &SystemTaskLock{}, &Channel{}, &Ability{}, &Model{}, &Vendor{})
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

// One setting is saved without a transaction, so it may be stored although its
// answer got lost. The save looks before it tells that it failed.
func TestOptionSaveWithoutAnAnswerIsLookedUp(t *testing.T) {
	forEachOptionSaveDatabase(t, func(t *testing.T, db *gorm.DB) {
		previousLink := common.TopUpLink
		t.Cleanup(func() { common.TopUpLink = previousLink })
		require.NoError(t, UpdateOption("TopUpLink", "old"))
		// How many reads get no answer now, and once a write got none.
		unansweredReads, afterWrite := 0, 0
		const name = "option_save_test:answers"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if unansweredReads > 0 {
				unansweredReads--
				_ = tx.AddError(driver.ErrBadConn)
			}
		}))
		require.NoError(t, db.Callback().Create().After("gorm:create").Register(name, func(tx *gorm.DB) {
			if afterWrite > 0 && tx.Statement.Table == "options" {
				unansweredReads, afterWrite = afterWrite, 0
				_ = tx.AddError(driver.ErrBadConn)
			}
		}))
		for _, test := range []struct {
			name                        string
			unansweredReads, afterWrite int
			failure, stored             string
		}{
			{name: "the database is back for the look", afterWrite: 2, stored: "new"},
			{name: "the database stays away", afterWrite: 100, failure: "it is not known whether the change was stored", stored: "new"},
			{name: "nothing was sent", unansweredReads: 100, failure: "Nothing was saved", stored: "old"},
		} {
			t.Run(test.name, func(t *testing.T) {
				require.NoError(t, UpdateOption("TopUpLink", "old"))
				tasks := storedSyncTaskCount(t, db)
				unansweredReads, afterWrite = test.unansweredReads, test.afterWrite
				err := UpdateOption("TopUpLink", "new")
				unansweredReads = 0
				assert.Equal(t, test.stored, storedOption(t, "TopUpLink"))
				if test.failure != "" {
					var message *common.Message
					require.ErrorAs(t, err, &message)
					assert.Contains(t, message.Error(), test.failure)
					assert.Equal(t, "old", common.TopUpLink)
					assert.Equal(t, tasks, storedSyncTaskCount(t, db))
					err = UpdateOption("TopUpLink", "new")
				}
				require.NoError(t, err)
				assert.Equal(t, "new", common.TopUpLink)
				assert.Equal(t, tasks+1, storedSyncTaskCount(t, db), "the other nodes are told")
			})
		}
		if common.UsingMainDatabase(common.DatabaseTypeSQLite) {
			return
		}

		// Somebody holds the row and does not let go of it.
		require.NoError(t, UpdateOption("TopUpLink", "old"))
		sqlDB, err := db.DB()
		require.NoError(t, err)
		sqlDB.SetMaxOpenConns(3)
		limit := saveAnswerLimit
		t.Cleanup(func() { saveAnswerLimit = limit })
		saveAnswerLimit = 300 * time.Millisecond
		holder := db.Begin()
		require.NoError(t, holder.Error)
		require.NoError(t, lockForUpdate(holder).First(&Option{}, &Option{Key: "TopUpLink"}).Error)
		err = UpdateOption("TopUpLink", "new")
		require.NoError(t, holder.Rollback().Error)
		require.ErrorContains(t, err, "it is not known whether the change was stored", "the write may still get the row")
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
