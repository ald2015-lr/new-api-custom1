package service

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The configured DSNs must point at isolated test databases. Each dialect runs
// the real reservation, settlement and log paths with the same billing cases.
func TestFixedPriceBillingDatabaseMatrix(t *testing.T) {
	for _, dialect := range []struct {
		name   common.DatabaseType
		env    string
		logEnv string
	}{
		{common.DatabaseTypeSQLite, "", ""},
		{common.DatabaseTypeMySQL, "TEST_FIXED_MYSQL_DSN", "TEST_FIXED_MYSQL_LOG_DSN"},
		{common.DatabaseTypePostgreSQL, "TEST_FIXED_POSTGRES_DSN", "TEST_FIXED_POSTGRES_LOG_DSN"},
	} {
		t.Run(string(dialect.name), func(t *testing.T) {
			var driver gorm.Dialector = sqlite.Open(filepath.Join(t.TempDir(), "billing.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
			if dialect.env != "" {
				dsn := os.Getenv(dialect.env)
				if dsn == "" {
					t.Skip(dialect.env + " is not configured")
				}
				if dialect.name == common.DatabaseTypeMySQL {
					driver = mysql.Open(dsn)
				} else {
					driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
				}
			}
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			logDB := db
			if logDSN := os.Getenv(dialect.logEnv); logDSN != "" || dialect.name == common.DatabaseTypeSQLite {
				var logDriver gorm.Dialector = sqlite.Open(":memory:")
				if dialect.name == common.DatabaseTypeMySQL {
					logDriver = mysql.Open(logDSN)
				} else if dialect.name == common.DatabaseTypePostgreSQL {
					logDriver = postgres.New(postgres.Config{DSN: logDSN, PreferSimpleProtocol: true})
				}
				logDB, err = gorm.Open(logDriver, &gorm.Config{})
				require.NoError(t, err)
				logSQL, err := logDB.DB()
				require.NoError(t, err)
				logSQL.SetMaxOpenConns(1)
				t.Cleanup(func() { require.NoError(t, logSQL.Close()) })
			}
			oldDB, oldLogDB := model.DB, model.LOG_DB
			oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
			model.DB, model.LOG_DB = db, logDB
			common.SetDatabaseTypes(dialect.name, dialect.name)
			t.Cleanup(func() { model.DB, model.LOG_DB = oldDB, oldLogDB; common.SetDatabaseTypes(oldMainType, oldLogType) })
			require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}))
			require.NoError(t, logDB.AutoMigrate(&model.Log{}))
			versionQuery := "select version()"
			if dialect.name == common.DatabaseTypeSQLite {
				versionQuery = "select sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database: %s", version)
			// Settlement must be identical with the passive observer off and
			// on. The off arm unregisters any observer, so it keeps its meaning
			// under FP_TEST_OBSERVER=1.
			for _, observed := range []bool{false, true} {
				t.Run(fmt.Sprintf("observer=%t", observed), func(t *testing.T) {
					var recorder *relayUsageRecorder
					if observed {
						recorder = &relayUsageRecorder{}
						useRelayUsageObserver(t, recorder, true)
					} else {
						useRelayUsageObserver(t, nil, false)
					}
					runFixedPriceAccountingCases(t, db, logDB, recorder)
					runNovelAIBillAccountingCases(t, db, logDB)
					runNovelAIDisabledLegacyCases(t, db, logDB)
				})
			}
			t.Run("settlement", runSettlementFailureCases)
			t.Run("wallet cache refill during commit", testWalletCacheRefillDuringCommit)
		})
	}
}

func testWalletCacheRefillDuringCommit(t *testing.T) {
	db := model.DB
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// A second connection can still read the pre-commit balance.
	sqlDB.SetMaxOpenConns(2)
	defer sqlDB.SetMaxOpenConns(1)
	user := model.User{Username: "wallet-refill", Quota: 900, AffCode: "refill"}
	require.NoError(t, db.Create(&user).Error)
	t.Cleanup(func() { require.NoError(t, db.Unscoped().Delete(&user).Error) })
	useIndependentAuthSessionRedis(t)
	previousBatch := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	t.Cleanup(func() { common.BatchUpdateEnabled = previousBatch })
	var before int
	t.Run("settle", func(t *testing.T) {
		hookSettlementCommit(t, func() error {
			var err error
			before, err = model.GetUserQuota(user.Id, false)
			return err
		}, nil)
		require.NoError(t, model.SettleWalletQuota(user.Id, 700, nil, 0))
	})
	require.Equal(t, 900, before)
	balance, err := model.GetUserQuota(user.Id, false)
	require.NoError(t, err)
	assert.Equal(t, 200, balance)
	ok, err := model.TryReserveUserQuota(user.Id, 600)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, 200, getUserQuota(t, user.Id))
}

// Control cache reads on either side of the real commit.
type settlementTestPool struct {
	*sql.DB
	beforeCommit func() error
	afterCommit  func() error
}

type settlementTestTx struct {
	*sql.Tx
	beforeCommit func() error
	afterCommit  func() error
}

func (p settlementTestPool) BeginTx(ctx context.Context, opts *sql.TxOptions) (gorm.ConnPool, error) {
	tx, err := p.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &settlementTestTx{tx, p.beforeCommit, p.afterCommit}, nil
}

func (tx settlementTestTx) Commit() error {
	if tx.beforeCommit != nil {
		if err := tx.beforeCommit(); err != nil {
			_ = tx.Tx.Rollback()
			return err
		}
	}
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if tx.afterCommit != nil {
		return tx.afterCommit()
	}
	return nil
}

func hookSettlementCommit(t *testing.T, before, after func() error) {
	t.Helper()
	db := model.DB
	sqlDB, err := db.DB()
	require.NoError(t, err)
	original := db.Statement.ConnPool
	t.Cleanup(func() { db.Statement.ConnPool = original })
	db.Statement.ConnPool = &settlementTestPool{sqlDB, before, after}
}

func loseSettlementAcknowledgement() error {
	return io.ErrUnexpectedEOF
}

func setupTokenSettlementDB(t *testing.T) {
	t.Helper()
	truncate(t)
	// Initialize the dialect-specific token key column on the in-memory DB.
	t.Setenv("LOG_SQL_DSN", "")
	master := common.IsMasterNode
	common.IsMasterNode = false
	t.Cleanup(func() { common.IsMasterNode = master })
	require.NoError(t, model.InitLogDB())
}

func TestSettlementAfterCacheReload(t *testing.T) {
	setupTokenSettlementDB(t)
	const id = 974
	const key = "reload-during-settlement"
	seedUser(t, id, 100)
	seedToken(t, id, id, key, 100)
	server, _, _, _ := useIndependentAuthSessionRedis(t)
	previousBatch := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	t.Cleanup(func() { common.BatchUpdateEnabled = previousBatch })
	_, err := model.GetUserCache(id)
	require.NoError(t, err)
	_, err = model.GetTokenByKey(key, false)
	require.NoError(t, err)
	hookSettlementCommit(t, nil, func() error {
		server.FlushAll()
		_, err := model.GetUserCache(id)
		if err != nil {
			return err
		}
		_, err = model.GetTokenByKey(key, false)
		return err
	})
	require.NoError(t, model.SettleWalletQuota(id, 30, &model.SettlementToken{ID: id, Key: key}, 0))
	user, err := model.GetUserCache(id)
	require.NoError(t, err)
	token, err := model.GetTokenByKey(key, false)
	require.NoError(t, err)
	assert.Equal(t, 70, user.Quota)
	assert.Equal(t, 70, token.RemainQuota)
	assert.Equal(t, 30, token.UsedQuota)
}

func TestWalletRefillWithConcurrentBatchSettlement(t *testing.T) {
	truncate(t)
	const id = 975
	seedUser(t, id, 100)
	useIndependentAuthSessionRedis(t)
	previousBatch := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	t.Cleanup(func() { common.BatchUpdateEnabled = previousBatch })

	// A batch writer sharing this Redis settles against the freshly loaded
	// balance before the direct writer gets its COMMIT acknowledgement.
	hookSettlementCommit(t, nil, func() error {
		if _, err := model.GetUserCache(id); err != nil {
			return err
		}
		common.BatchUpdateEnabled = true
		defer func() { common.BatchUpdateEnabled = false }()
		return model.SettleWalletQuota(id, 60, nil, 0)
	})
	require.NoError(t, model.SettleWalletQuota(id, 10, nil, 0))
	common.BatchUpdateEnabled = true
	t.Cleanup(func() { assert.NoError(t, model.SettleWalletQuota(id, -60, nil, 0)) })
	assert.Equal(t, 90, getUserQuota(t, id))
	balance, err := model.GetUserQuota(id, false)
	require.NoError(t, err)
	assert.Equal(t, 30, balance)
}

func TestSettlementWithIndependentRedis(t *testing.T) {
	setupTokenSettlementDB(t)
	const id = 973
	const key = "independent-settlement"
	seedUser(t, id, 100)
	seedToken(t, id, id, key, 100)
	_, first, _, second := useIndependentAuthSessionRedis(t)
	_, err := model.GetUserCache(id)
	require.NoError(t, err)
	_, err = model.GetTokenByKey(key, false)
	require.NoError(t, err)
	common.RDB = second
	ok, err := model.TryReserveUserQuota(id, 20)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = model.TryReserveTokenQuota(id, key, 20, false)
	require.NoError(t, err)
	require.True(t, ok)
	common.RDB = first
	require.NoError(t, model.SettleWalletQuota(id, 30, &model.SettlementToken{ID: id, Key: key}, 0))
	assert.Equal(t, 50, getUserQuota(t, id))
	assert.Equal(t, 50, getTokenRemainQuota(t, id))
	// Each independent cache only receives its own delta until reloaded.
	user, err := model.GetUserCache(id)
	require.NoError(t, err)
	assert.Equal(t, 70, user.Quota)
	common.RDB = second
	token, err := model.GetTokenByKey(key, false)
	require.NoError(t, err)
	assert.Equal(t, 80, token.RemainQuota)
	// The other instance has committed its charge. A stale local balance
	// cannot authorize a new reservation against the shared wallet.
	ok, err = model.TryReserveUserQuota(id, 60)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, 50, getUserQuota(t, id))
	user, err = model.GetUserCache(id)
	require.NoError(t, err)
	assert.Equal(t, 50, user.Quota)
	ok, err = model.TryReserveUserQuota(id, 50)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Zero(t, getUserQuota(t, id))
}

func TestRealtimeSettlement(t *testing.T) {
	setupTokenSettlementDB(t)
	const id = 975
	const initial = 100_000
	seedUser(t, id, initial)
	seedChannel(t, id)
	seedToken(t, id, id, "realtime-settlement", initial)
	ctx := newBillingTestContext(t)
	info := &relaycommon.RelayInfo{
		UserId: id, TokenId: id, TokenKey: "realtime-settlement", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: id},
		OriginModelName: "realtime-settlement", UsingGroup: "default", UserGroup: "default", StartTime: time.Now(), RelayFormat: types.RelayFormatOpenAIRealtime,
		PriceData: hosttypes.PriceData{ModelRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
	}
	info.UserSetting.BillingPreference = "wallet_only"
	info.UserSetting.QuotaWarningEnabled = common.GetPointer(false)
	require.Nil(t, PreConsumeBilling(ctx, 5, info))
	// Both answers so far cost what the usage log says, each charged once.
	for _, tokens := range []int{20, 40} {
		usage := &dto.RealtimeUsage{TotalTokens: tokens, InputTokens: tokens, InputTokenDetails: dto.InputTokenDetails{TextTokens: tokens}}
		quota, err := PreWssConsumeQuota(ctx, info, usage)
		require.NoError(t, err)
		require.Equal(t, tokens, quota)
		require.Equal(t, tokens, getTokenUsedQuota(t, id))
		require.Equal(t, initial-tokens, getUserQuota(t, id))
	}
	total := &dto.RealtimeUsage{TotalTokens: 45, InputTokens: 45, InputTokenDetails: dto.InputTokenDetails{TextTokens: 45}}
	PostWssConsumeQuota(ctx, info, total, nil)
	assert.Equal(t, initial-45, getUserQuota(t, id))
	assert.Equal(t, 45, getTokenUsedQuota(t, id))
	firstLog := getLastLog(t)
	require.NotNil(t, firstLog)
	assert.Equal(t, 45, firstLog.Quota)
	assert.Equal(t, info.OriginModelName, firstLog.ModelName)

	// A second session loses the acknowledgement of its first answer. It goes on,
	// and its settlement does not charge the answer again.
	info.Billing = nil
	require.Nil(t, PreConsumeBilling(ctx, 5, info))
	usage := &dto.RealtimeUsage{TotalTokens: 20, InputTokens: 20, InputTokenDetails: dto.InputTokenDetails{TextTokens: 20}}
	t.Run("lost acknowledgement", func(t *testing.T) {
		hookSettlementCommit(t, nil, loseSettlementAcknowledgement)
		_, err := PreWssConsumeQuota(ctx, info, usage)
		require.NoError(t, err)
	})
	PostWssConsumeQuota(ctx, info, usage, nil)
	assert.Equal(t, initial-65, getUserQuota(t, id))
	assert.Equal(t, 65, getTokenUsedQuota(t, id))
	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Equal(t, 20, log.Quota)
}

func TestAudioPerRequestSettlement(t *testing.T) {
	truncate(t)
	oldUnit := common.QuotaPerUnit
	common.QuotaPerUnit = 500_000
	t.Cleanup(func() { common.QuotaPerUnit = oldUnit })
	const id = 977
	const initial = 20_000
	const charge = 7_500 // 0.02 USD per request × 500,000 quota/USD × 0.75 group ratio
	seedUser(t, id, initial)
	seedToken(t, id, id, "audio-flat", initial)
	seedChannel(t, id)
	ctx := newBillingTestContext(t)
	info := &relaycommon.RelayInfo{
		UserId: id, TokenId: id, TokenKey: "audio-flat", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: id},
		OriginModelName: "tts-1", StartTime: time.Now(),
		PriceData: hosttypes.PriceData{UsePrice: true, ModelPrice: 0.02, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 0.75}},
	}
	info.UserSetting.BillingPreference = "wallet_only"
	info.UserSetting.QuotaWarningEnabled = common.GetPointer(false)
	require.Nil(t, PreConsumeBilling(ctx, charge, info))
	usage := &dto.Usage{CompletionTokens: 17, TotalTokens: 17}
	usage.CompletionTokenDetails.AudioTokens = 17
	PostAudioConsumeQuota(ctx, info, usage, nil)
	assert.Equal(t, initial-charge, getUserQuota(t, id))
	assert.Equal(t, charge, getTokenUsedQuota(t, id))
	assert.EqualValues(t, charge, getChannelUsedQuota(t, id))
	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Equal(t, charge, log.Quota)
}

func TestRealtimePerRequestSettlement(t *testing.T) {
	truncate(t)
	const id = 976
	seedUser(t, id, 20_000)
	seedToken(t, id, id, "realtime-flat", 20_000)
	seedChannel(t, id)
	ctx := newBillingTestContext(t)
	info := &relaycommon.RelayInfo{
		UserId: id, TokenId: id, TokenKey: "realtime-flat", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: id},
		OriginModelName: "realtime-flat", StartTime: time.Now(),
		PriceData: hosttypes.PriceData{UsePrice: true, ModelPrice: 0.01, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
	}
	info.UserSetting.BillingPreference = "wallet_only"
	info.UserSetting.QuotaWarningEnabled = common.GetPointer(false)
	require.Nil(t, PreConsumeBilling(ctx, 5_000, info))
	// The price is for the session, once the upstream has answered.
	usage := &dto.RealtimeUsage{TotalTokens: 20, InputTokens: 20, InputTokenDetails: dto.InputTokenDetails{TextTokens: 20}}
	charged, err := PreWssConsumeQuota(ctx, info, usage)
	require.NoError(t, err)
	assert.Zero(t, charged)
	usage.OutputTokens, usage.TotalTokens = 5, 25
	charged, err = PreWssConsumeQuota(ctx, info, usage)
	require.NoError(t, err)
	assert.Equal(t, 5_000, charged)
	PostWssConsumeQuota(ctx, info, usage, nil)
	assert.Equal(t, 15_000, getUserQuota(t, id))
	assert.Equal(t, 5_000, getTokenUsedQuota(t, id))
	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Equal(t, 5_000, log.Quota)
}

// Inject the error after the SQL update but before the transaction commits.
func failSettlementTokenWrites(t *testing.T, once bool) error {
	t.Helper()
	writeErr := errors.New("token write failed")
	const callback = "fail_settlement_token"
	updates := model.DB.Callback().Update()
	failed := false
	require.NoError(t, updates.After("gorm:update").Before("gorm:commit_or_rollback_transaction").Register(callback, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Model.(*model.Token); ok && (!once || !failed) {
			failed = true
			tx.AddError(writeErr)
		}
	}))
	t.Cleanup(func() {
		require.NoError(t, updates.Remove(callback))
		assert.True(t, failed)
	})
	return writeErr
}

func runSettlementFailureCases(t *testing.T) {
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.UserSubscription{}, &model.SubscriptionPlan{}))
	const initial, reserved = 50_000, 5_000
	for _, tc := range []struct {
		name         string
		actual       int
		subscription bool
		overflow     int // what the wallet pays when the plan allows that
		lostCommit   bool
		batch        bool
		noSession    bool
	}{
		{name: "wallet charge", actual: 15_000},
		{name: "wallet refund", actual: 2_000},
		{name: "capped subscription", actual: 15_000, subscription: true},
		{name: "subscription and wallet", actual: 15_000, subscription: true, overflow: 3_000},
		{name: "commit acknowledgement lost", actual: 15_000, lostCommit: true},
		{name: "batch subscription acknowledgement lost", actual: 9_000, subscription: true, batch: true, lostCommit: true},
		{name: "without session", actual: 15_000, noSession: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := model.User{Username: "settlement-failure", Quota: initial}
			require.NoError(t, db.Create(&user).Error)
			t.Cleanup(func() { require.NoError(t, db.Unscoped().Delete(&user).Error) })
			token := model.Token{UserId: user.Id, Key: "settlement-failure", RemainQuota: initial}
			require.NoError(t, db.Create(&token).Error)
			t.Cleanup(func() { require.NoError(t, db.Unscoped().Delete(&token).Error) })

			ctx := newBillingTestContext(t)
			info := &relaycommon.RelayInfo{UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ForcePreConsume: true}
			info.UserSetting.BillingPreference = "wallet_only"
			info.UserSetting.QuotaWarningEnabled = common.GetPointer(false)
			if tc.noSession {
				info.BillingSource = BillingSourceWallet
			} else if tc.subscription {
				sub := model.UserSubscription{UserId: user.Id, AmountTotal: 12_000, AmountUsed: reserved, Status: "active", EndTime: time.Now().Add(time.Hour).Unix(), AllowWalletOverflow: tc.overflow > 0}
				require.NoError(t, db.Create(&sub).Error)
				t.Cleanup(func() { require.NoError(t, db.Delete(&sub).Error) })
				require.NoError(t, PreConsumeTokenQuota(info, reserved))
				session := &BillingSession{
					relayInfo: info, preConsumedQuota: reserved, tokenConsumed: reserved,
					funding: &SubscriptionFunding{userId: user.Id, subscriptionId: sub.Id, preConsumed: reserved},
				}
				session.syncRelayInfo()
				info.Billing = session
			} else {
				require.Nil(t, PreConsumeBilling(ctx, reserved, info))
			}

			if tc.lostCommit {
				previousBatch := common.BatchUpdateEnabled
				common.BatchUpdateEnabled = tc.batch
				t.Cleanup(func() { common.BatchUpdateEnabled = previousBatch })
				t.Run("lost acknowledgement", func(t *testing.T) {
					hookSettlementCommit(t, nil, loseSettlementAcknowledgement)
					require.ErrorIs(t, SettleBilling(ctx, info, tc.actual), model.ErrSettlementCommitUnknown)
				})
				require.ErrorIs(t, info.Billing.Settle(tc.actual), model.ErrSettlementCommitUnknown)
				assert.False(t, info.Billing.NeedsRefund())
				if tc.subscription {
					assert.EqualValues(t, tc.actual, getSubscriptionUsed(t, info.SubscriptionId))
					assert.Equal(t, initial, getUserQuota(t, user.Id))
					return
				}
				assert.Equal(t, initial-tc.actual, getUserQuota(t, user.Id))
				assert.Equal(t, tc.actual, getTokenUsedQuota(t, token.Id))
				return
			}

			t.Run("write failure", func(t *testing.T) {
				writeErr := failSettlementTokenWrites(t, false)
				require.ErrorIs(t, SettleBilling(ctx, info, tc.actual), writeErr)
			})
			if tc.noSession {
				assert.Equal(t, initial, getUserQuota(t, user.Id))
				assert.Zero(t, getTokenUsedQuota(t, token.Id))
				return
			}
			assert.False(t, info.Billing.NeedsRefund())
			assert.Zero(t, info.SubscriptionPostDelta)
			assert.Zero(t, info.SubscriptionWalletOverflow)
			assert.Equal(t, initial-reserved, getTokenRemainQuota(t, token.Id))
			assert.Equal(t, reserved, getTokenUsedQuota(t, token.Id))
			if tc.subscription {
				assert.EqualValues(t, reserved, getSubscriptionUsed(t, info.SubscriptionId))
				assert.Equal(t, initial, getUserQuota(t, user.Id))
			} else {
				assert.Equal(t, initial-reserved, getUserQuota(t, user.Id))
			}

			info.Billing.Refund(ctx)
			require.Error(t, info.Billing.Settle(reserved))
			require.NoError(t, info.Billing.ReserveBeforeSubmit(tc.actual+reserved))
			assert.Equal(t, reserved, info.Billing.GetPreConsumedQuota())
			done := make(chan error, 1)
			go func() { done <- info.Billing.Settle(tc.actual) }()
			err := info.Billing.Settle(tc.actual)
			require.NoError(t, <-done)
			require.NoError(t, err)
			assert.Equal(t, initial-tc.actual, getTokenRemainQuota(t, token.Id))
			assert.Equal(t, tc.actual, getTokenUsedQuota(t, token.Id))
			if tc.subscription {
				assert.EqualValues(t, 12_000, getSubscriptionUsed(t, info.SubscriptionId))
				assert.EqualValues(t, 7_000, info.SubscriptionPostDelta)
				assert.EqualValues(t, tc.overflow, info.SubscriptionWalletOverflow)
				assert.Equal(t, initial-tc.overflow, getUserQuota(t, user.Id))
			} else {
				assert.Equal(t, initial-tc.actual, getUserQuota(t, user.Id))
			}
		})
	}
}

// runFixedPriceAccountingCases settles every fixed-price case; recorder, when
// set, is the registered passive observer, which must see exactly the text
// replies that reach PostTextConsumeQuota.
func runFixedPriceAccountingCases(t *testing.T, db, logDB *gorm.DB, recorder *relayUsageRecorder) {
	t.Helper()
	const mixed = `len <= 32000 ? tier("short", fixed(0.01)) : tier("long", p * 2)`
	const flat = `tier("request", fixed(0.01))`
	const startingQuota = 2_000_000
	const imageExpression = `tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)`
	imageUsage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100,
		PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 300, ImageTokens: 600, CachedTokensDetails: &dto.CachedTokenDetails{ImageTokens: common.GetPointer(200)}}}
	operation_setting.SetToolPriceForTest("fixed_billing_tool", 4)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("fixed_billing_tool") })
	for index, tc := range []struct {
		name, expression                          string
		estimate                                  int
		usage                                     *dto.Usage
		audio, stream, refund, insufficient, tool bool
		realtime, reserveInsufficient             bool
		wallet, outboundImages, retryReservation  int
		groupRatio                                float64
		want                                      int
		unit                                      billingexpr.BillingUnit
		requestedImages, actualImages             int
		transientFailure, persistentFailure       bool
	}{
		{name: "missing usage charges once", expression: flat, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "zero usage charges once", expression: flat, usage: &dto.Usage{}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "stream charges once", expression: flat, stream: true, usage: &dto.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "audio zero usage charges once", expression: flat, audio: true, usage: &dto.Usage{}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "audio missing usage charges once", expression: flat, audio: true, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "token reservation refunds to fixed price", expression: mixed, estimate: 50000, usage: &dto.Usage{PromptTokens: 100, TotalTokens: 100}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "fixed reservation settles token fallback", expression: mixed, estimate: 100, usage: &dto.Usage{PromptTokens: 50000, TotalTokens: 50000}, want: 50000, unit: billingexpr.BillingUnitToken},
		{name: "missing usage uses estimated token fallback", expression: mixed, estimate: 50000, want: 50000, unit: billingexpr.BillingUnitToken},
		{name: "evaluation error retains fixed reservation metadata", expression: `p == 50 ? tier("error", param("missing") * p + img_cr * 2) : tier("request", fixed(0.01))`, estimate: 100, usage: &dto.Usage{PromptTokens: 50, TotalTokens: 50}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "explicit zero remains free", expression: `tier("free", fixed(0))`, usage: &dto.Usage{PromptTokens: 100, TotalTokens: 100}, unit: billingexpr.BillingUnitRequest},
		{name: "multipliers and separate tool surcharge", expression: flat + ` * (param("fast") == true ? 2 : 1)`, groupRatio: 1.5, tool: true, want: 18000, unit: billingexpr.BillingUnitRequest},
		{name: "failed request refunds exactly once", expression: flat, refund: true},
		{name: "insufficient wallet never reserves tokens", expression: flat, insufficient: true},
		{name: "image cache stream settles usage and refunds unused reservation", expression: imageExpression, estimate: 10000, usage: imageUsage, stream: true, want: 4113, unit: billingexpr.BillingUnitToken},
		{name: "audio settlement records image cache billing inputs", expression: imageExpression, estimate: 10000, usage: imageUsage, audio: true, want: 4113, unit: billingexpr.BillingUnitToken},
		{name: "realtime records actual expression inputs", expression: imageExpression, estimate: 10000, usage: imageUsage, realtime: true, want: 4000, unit: billingexpr.BillingUnitToken},
		{name: "image cache insufficient wallet never reserves tokens", expression: imageExpression, estimate: 10000, insufficient: true},
		{name: "image quantity refunds missing images", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, actualImages: 2, want: 40000, unit: billingexpr.BillingUnitRequest},
		{name: "transient token failure recovers before logging", expression: flat + " * image_count", requestedImages: 1, actualImages: 3, transientFailure: true, want: 15000, unit: billingexpr.BillingUnitRequest},
		{name: "rolled back charge logs only the reservation", expression: flat + " * image_count", requestedImages: 1, actualImages: 3, persistentFailure: true, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity keeps request when actual missing", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, want: 60000, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity zero price stays free", expression: `tier("image", fixed(0)) * image_count`, requestedImages: 3, actualImages: 2, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity failure refunds reservation", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, refund: true},
		{name: "image quantity exceeds one-image wallet before submission", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 4, wallet: 20000, insufficient: true},
		{name: "image override reserves extra quantity", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 1, outboundImages: 4, want: 80000, unit: billingexpr.BillingUnitRequest},
		{name: "image override cannot exceed remaining wallet", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 1, outboundImages: 4, wallet: 40000, reserveInsufficient: true, refund: true},
		{name: "task retry holds a pricier channel and refunds all of it", expression: flat, retryReservation: 40000, refund: true},
		{name: "task retry cannot exceed remaining wallet", expression: flat, retryReservation: 40000, wallet: 20000, reserveInsufficient: true, refund: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quota := startingQuota
			if tc.insufficient {
				quota = 1
			}
			if tc.wallet > 0 {
				quota = tc.wallet
			}
			user := model.User{Username: fmt.Sprintf("fixed_billing_%d", index), Quota: quota, Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{UserId: user.Id, Key: fmt.Sprintf("fixed-billing-test-%d", index), Name: "fixed-billing", RemainQuota: startingQuota, Status: common.TokenStatusEnabled}
			require.NoError(t, db.Create(&token).Error)
			channel := model.Channel{Name: "fixed-billing", Key: "unused", Status: common.ChannelStatusEnabled}
			require.NoError(t, db.Create(&channel).Error)
			t.Cleanup(func() {
				require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
				require.NoError(t, db.Unscoped().Delete(&token).Error)
				require.NoError(t, db.Unscoped().Delete(&user).Error)
				require.NoError(t, db.Unscoped().Delete(&channel).Error)
			})
			group := tc.groupRatio
			if group == 0 {
				group = 1
			}
			request := &billingexpr.RequestInput{Body: []byte(`{"fast":true}`)}
			if tc.requestedImages > 0 {
				request.ImageCount = &tc.requestedImages
			}
			cost, trace, err := billingexpr.RunExprWithRequest(tc.expression, billingexpr.TokenParams{P: float64(tc.estimate), Len: float64(tc.estimate)}, *request)
			require.NoError(t, err)
			reservation, err := billingexpr.QuotaRoundStrict(cost / 1_000_000 * common.QuotaPerUnit * group)
			require.NoError(t, err)
			snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: tc.expression, ExprHash: billingexpr.ExprHashString(tc.expression), QuotaPerUnit: common.QuotaPerUnit, GroupRatio: group, EstimatedTier: trace.MatchedTier, EstimatedBillingUnit: trace.BillingUnit, EstimatedFixedPrice: trace.FixedPrice, EstimatedQuotaAfterGroup: reservation}
			snapshot.EstimatedImageCount = trace.ImageCount
			info := &relaycommon.RelayInfo{UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id}, OriginModelName: "fixed-test", UsingGroup: "default", UserGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}, ForcePreConsume: true, StartTime: time.Now(), IsStream: tc.stream, RelayFormat: types.RelayFormatOpenAI, PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: group}}, TieredBillingSnapshot: snapshot, BillingRequestInput: request}
			info.SetEstimatePromptTokens(tc.estimate)
			// Text cases carry the chat request the passive observer snapshots;
			// image and audio cases are not text replies to it.
			textCase := tc.requestedImages == 0 && tc.expression != imageExpression && !tc.audio && !tc.realtime
			if textCase {
				info.Request = &dto.GeneralOpenAIRequest{Model: info.OriginModelName}
				info.RelayMode = relayconstant.RelayModeChatCompletions
			}
			if recorder != nil {
				recorder.take()
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			if tc.expression == imageExpression {
				ctx.Request.URL.Path = "/v1/images/generations"
				info.RelayMode = relayconstant.RelayModeImagesGenerations
			}
			apiErr := PreConsumeBilling(ctx, reservation, info)
			if tc.insufficient {
				require.NotNil(t, apiErr)
				assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
			} else {
				require.Nil(t, apiErr)
				held, err := model.GetUserQuota(user.Id, true)
				require.NoError(t, err)
				assert.Equal(t, quota-reservation, held)
				if tc.outboundImages > 0 {
					reserveErr := PrepareImageBillingForRequest(ctx, info, tc.outboundImages)
					if tc.reserveInsufficient {
						require.NotNil(t, reserveErr)
						assert.Equal(t, types.ErrorCodeInsufficientUserQuota, reserveErr.GetErrorCode())
						assert.Equal(t, reservation, info.Billing.GetPreConsumedQuota())
					} else {
						require.Nil(t, reserveErr)
						assert.Equal(t, tc.want, info.Billing.GetPreConsumedQuota())
					}
				}
				if tc.retryReservation > 0 {
					retryErr := PreConsumeBilling(ctx, tc.retryReservation, info)
					if tc.reserveInsufficient {
						require.NotNil(t, retryErr)
						assert.Equal(t, types.ErrorCodeInsufficientUserQuota, retryErr.GetErrorCode())
						assert.Equal(t, reservation, info.Billing.GetPreConsumedQuota())
					} else {
						require.Nil(t, retryErr)
						assert.Equal(t, tc.retryReservation, info.Billing.GetPreConsumedQuota())
					}
				}
				if tc.refund {
					refunded := make(chan struct{}, 1)
					const callback = "fixed_billing_refund_observed"
					require.NoError(t, db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register(callback, func(tx *gorm.DB) {
						if tx.Statement.Table == "tokens" && tx.Error == nil {
							select {
							case refunded <- struct{}{}:
							default:
							}
						}
					}))
					t.Cleanup(func() { require.NoError(t, db.Callback().Update().Remove(callback)) })
					info.Billing.Refund(ctx)
					info.Billing.Refund(ctx)
					select {
					case <-refunded:
					case <-time.After(5 * time.Second):
						t.Fatal("refund did not finish")
					}
				} else {
					info.UpdateImageCount(int64(tc.actualImages))
					if tc.transientFailure || tc.persistentFailure {
						failSettlementTokenWrites(t, tc.transientFailure)
					}
					if tc.tool {
						info.ResponsesUsageInfo = &relaycommon.ResponsesUsageInfo{BuiltInTools: map[string]*relaycommon.BuildInToolInfo{"fixed_billing_tool": {CallCount: 1}}}
					}
					if tc.realtime {
						PostWssConsumeQuota(ctx, info, &dto.RealtimeUsage{
							InputTokens: tc.usage.PromptTokens, OutputTokens: tc.usage.CompletionTokens, TotalTokens: tc.usage.TotalTokens,
						}, nil)
					} else if tc.audio {
						PostAudioConsumeQuota(ctx, info, tc.usage, nil)
					} else {
						PostTextConsumeQuota(ctx, info, tc.usage, nil)
					}
					if !tc.persistentFailure {
						require.NoError(t, info.Billing.Settle(tc.want), "a repeated settlement must not charge again")
					}
					var log model.Log
					require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&log).Error)
					assert.Equal(t, tc.want, log.Quota)
					assert.Equal(t, tc.stream, log.IsStream)
					assert.NotContains(t, log.Content, "nothing was charged")
					var other map[string]any
					require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
					if tc.persistentFailure || tc.transientFailure {
						assert.EqualValues(t, tc.want, getChannelUsedQuota(t, channel.Id))
						admin, ok := other["admin_info"].(map[string]any)
						require.True(t, ok)
						if tc.persistentFailure {
							assert.Equal(t, map[string]any{"quota": 15000.0, "charged": 5000.0}, admin["settlement_failure"])
						} else {
							assert.NotContains(t, admin, "settlement_failure")
						}
					}
					assert.Equal(t, string(tc.unit), other["billing_unit"])
					if tc.requestedImages > 0 {
						count := tc.actualImages
						if count == 0 {
							count = tc.requestedImages
							if tc.outboundImages > 0 {
								count = tc.outboundImages
							}
						}
						assert.Equal(t, float64(count), other["image_count"])
						assert.Equal(t, tc.requestedImages, *request.ImageCount, "actual count must not mutate the frozen request")
					}
					if tc.expression == imageExpression {
						billable, ok := other["billing_tokens"].(map[string]any)
						require.True(t, ok)
						if tc.realtime {
							assert.Equal(t, float64(0), other["image_cache_tokens"])
							assert.Equal(t, float64(1000), billable["p"])
							assert.Equal(t, float64(0), billable["cr"])
							assert.Equal(t, float64(0), billable["img"])
						} else {
							if !tc.audio {
								assert.Equal(t, float64(300), other["cache_tokens"])
							}
							assert.Equal(t, float64(200), other["image_cache_tokens"])
							assert.Equal(t, float64(300), billable["p"])
							assert.Equal(t, float64(100), billable["cr"])
							assert.Equal(t, float64(400), billable["img"])
						}
					} else {
						assert.NotContains(t, other, "billing_tokens")
						assert.NotContains(t, other, "image_cache_tokens")
					}
					if tc.unit == billingexpr.BillingUnitRequest {
						assert.Contains(t, other, "fixed_price")
					} else {
						assert.NotContains(t, other, "fixed_price")
					}
				}
			}
			require.NoError(t, db.First(&user, user.Id).Error)
			require.NoError(t, db.First(&token, token.Id).Error)
			assert.Equal(t, quota-tc.want, user.Quota)
			assert.Equal(t, startingQuota-tc.want, token.RemainQuota)
			assert.Equal(t, tc.want, user.UsedQuota)
			assert.Equal(t, tc.want, token.UsedQuota)
			if !tc.refund && !tc.insufficient {
				assert.Equal(t, 1, user.RequestCount)
			}
			if recorder != nil {
				observed := recorder.take()
				if textCase && !tc.refund && !tc.insufficient {
					require.Len(t, observed, 1)
					assert.Equal(t, info.OriginModelName, observed[0].PublicModel)
					assert.Equal(t, channel.Id, observed[0].ChannelID)
				} else {
					assert.Empty(t, observed)
				}
			}
		})
	}
}

// novelAITestEstimator registers an estimator returning *usd and recording
// the image counts it was asked for; the table is enabled with its defaults.
func novelAITestEstimator(t *testing.T, usd *float64, counts *[]int) {
	t.Helper()
	previous := RegisterNovelAIBillEstimator(func(_ *gin.Context, _ *relaycommon.RelayInfo, imageCount int) (float64, bool) {
		*counts = append(*counts, imageCount)
		return *usd, *usd > 0
	})
	billing_setting.LoadNovelAIPricing(`{"enabled":true,"min_group_ratio":0.8}`)
	t.Cleanup(func() {
		RegisterNovelAIBillEstimator(previous)
		billing_setting.ResetNovelAIPricingForTest()
	})
}

type novelAIBillTestAccount struct {
	user    model.User
	token   model.Token
	channel model.Channel
}

func newNovelAIBillTestAccount(t *testing.T, db, logDB *gorm.DB, name string, quota int) *novelAIBillTestAccount {
	t.Helper()
	account := &novelAIBillTestAccount{
		user:    model.User{Username: name, AffCode: name, Quota: quota, Status: common.UserStatusEnabled},
		channel: model.Channel{Name: name, Key: "unused", Status: common.ChannelStatusEnabled},
	}
	require.NoError(t, db.Create(&account.user).Error)
	account.token = model.Token{UserId: account.user.Id, Key: name + "-key", Name: name, RemainQuota: quota, Status: common.TokenStatusEnabled}
	require.NoError(t, db.Create(&account.token).Error)
	require.NoError(t, db.Create(&account.channel).Error)
	t.Cleanup(func() {
		require.NoError(t, logDB.Where("user_id = ?", account.user.Id).Delete(&model.Log{}).Error)
		require.NoError(t, db.Unscoped().Delete(&account.token).Error)
		require.NoError(t, db.Unscoped().Delete(&account.user).Error)
		require.NoError(t, db.Unscoped().Delete(&account.channel).Error)
	})
	return account
}

func (a *novelAIBillTestAccount) relayInfo(modelName string, channelType int, request dto.Request, groupRatio, specialRatio float64) *relaycommon.RelayInfo {
	return &relaycommon.RelayInfo{UserId: a.user.Id, TokenId: a.token.Id, TokenKey: a.token.Key,
		ChannelMeta: &relaycommon.ChannelMeta{ChannelId: a.channel.Id, ChannelType: channelType}, OriginModelName: modelName,
		UsingGroup: "default", UserGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}, ForcePreConsume: true,
		StartTime: time.Now(), RelayFormat: types.RelayFormatOpenAI, Request: request,
		PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: groupRatio, GroupSpecialRatio: specialRatio}}}
}

// balances returns the user's and the token's remaining quota.
func (a *novelAIBillTestAccount) balances(t *testing.T, db *gorm.DB) (int, int) {
	t.Helper()
	var user model.User
	var token model.Token
	require.NoError(t, db.First(&user, a.user.Id).Error)
	require.NoError(t, db.First(&token, a.token.Id).Error)
	return user.Quota, token.RemainQuota
}

// The NovelAI price table replaces the model's price through the provider
// bill: the reservation covers the bill, the settlement charges the items at
// the floored group ratio, and the consume log shows the bill.
func runNovelAIBillAccountingCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	const startingQuota = 1_000_000
	v5Image := billing_setting.NovelAIBillItem(billing_setting.NovelAIItemV5LongImage, 1, 0.012, 0)
	extraImages := billing_setting.NovelAIBillItem(billing_setting.NovelAIItemExtraImage, 2, 0.045, 20)
	classified := []relaycommon.ProviderBillItem{v5Image, extraImages} // $0.102
	usage := &dto.Usage{PromptTokens: 20, CompletionTokens: 3870, TotalTokens: 3890, PromptTokensDetails: dto.InputTokenDetails{TextTokens: 20}}
	for index, tc := range []struct {
		name                        string
		wallet                      int
		groupRatio, specialRatio    float64
		estimate, raise, retry      float64
		items                       []relaycommon.ProviderBillItem
		chat, preChannel, refund    bool
		insufficient, noSettlement  bool
		reserved, want              int
		billedRatio, userGroupRatio float64
		overReserved                bool
		content                     string
	}{
		{name: "classified bill settles below the reservation", groupRatio: 1, specialRatio: -1, estimate: 0.2, items: classified,
			reserved: 100000, want: 51000, billedRatio: 1, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "group floor raises a cheaper group", groupRatio: 0.5, specialRatio: -1, estimate: 0.2, items: classified,
			reserved: 80000, want: 40800, billedRatio: 0.8, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "user group ratio above the floor is kept", groupRatio: 1.5, specialRatio: 1.5, estimate: 0.2, items: classified,
			reserved: 150000, want: 76500, billedRatio: 1.5, userGroupRatio: 1.5, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "floored user group ratio is not shown as the ratio billed", groupRatio: 0.5, specialRatio: 0.5, estimate: 0.2, items: classified,
			reserved: 80000, want: 40800, billedRatio: 0.8, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "free group stays free", groupRatio: 0, specialRatio: -1, estimate: 0.2, items: classified,
			billedRatio: 0, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "unsettled bill charges the reservation", groupRatio: 1, specialRatio: -1, estimate: 0.2, noSettlement: true,
			reserved: 100000, want: 100000, billedRatio: 1, userGroupRatio: -1},
		{name: "bill above the reservation is charged in full", groupRatio: 1, specialRatio: -1, estimate: 0.05, items: classified,
			reserved: 25000, want: 51000, billedRatio: 1, userGroupRatio: -1, overReserved: true, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "adaptor raises the reservation before sending", groupRatio: 1, specialRatio: -1, estimate: 0.05, raise: 0.2, items: classified,
			reserved: 100000, want: 51000, billedRatio: 1, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "retry starts a new bill and keeps the reservation", groupRatio: 1, specialRatio: -1, estimate: 0.2, retry: 0.06,
			items: []relaycommon.ProviderBillItem{v5Image}, reserved: 100000, want: 6000, billedRatio: 1, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1"},
		{name: "chat reserves its images whatever the model price", groupRatio: 1, specialRatio: -1, estimate: 0.2, chat: true, items: classified,
			reserved: 100000, want: 51000, billedRatio: 1, userGroupRatio: -1, content: "V5 image (24 steps or more) ×1, Extra image ×2"},
		{name: "pre-channel estimate settles an attempt without a bill", groupRatio: 1, specialRatio: -1, estimate: 0.1, preChannel: true,
			reserved: 50000, want: 50000, billedRatio: 1, userGroupRatio: -1},
		{name: "failure refunds the reservation", groupRatio: 1, specialRatio: -1, estimate: 0.2, refund: true, reserved: 100000},
		{name: "insufficient balance blocks the reservation", wallet: 50000, groupRatio: 1, specialRatio: -1, estimate: 0.2, insufficient: true},
	} {
		t.Run("novelai/"+tc.name, func(t *testing.T) {
			estimate := tc.estimate
			var counts []int
			novelAITestEstimator(t, &estimate, &counts)
			quota := cmp.Or(tc.wallet, startingQuota)
			account := newNovelAIBillTestAccount(t, db, logDB, fmt.Sprintf("novelai_bill_%d", index), quota)
			var request dto.Request = &dto.ImageRequest{Model: "nai-diffusion-5-full", Prompt: "cat", N: common.GetPointer(uint(3))}
			if tc.chat || tc.preChannel {
				request = &dto.GeneralOpenAIRequest{Model: "nai-diffusion-5-full"}
			}
			channelType := constant.ChannelTypeNovelAI
			if tc.preChannel {
				channelType = constant.ChannelTypeOpenAI
			}
			info := account.relayInfo("nai-diffusion-5-full", channelType, request, tc.groupRatio, tc.specialRatio)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/ai/generate-image", nil)

			var apiErr *types.NewAPIError
			switch {
			case tc.preChannel:
				apiErr = PreConsumeNovelAIEstimate(ctx, info, tc.estimate)
			case tc.chat:
				apiErr = PrepareChatImageBilling(ctx, info, 3)
			default:
				apiErr = PrepareImageBillingForRequest(ctx, info, 3)
			}
			if tc.insufficient {
				require.NotNil(t, apiErr)
				assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
				userQuota, tokenQuota := account.balances(t, db)
				assert.Equal(t, quota, userQuota)
				assert.Equal(t, quota, tokenQuota)
				return
			}
			require.Nil(t, apiErr)
			if !tc.preChannel {
				assert.Equal(t, []int{3}, counts, "the estimate is asked for the images the attempt sends")
				require.NotNil(t, info.ProviderBill)
			}
			if tc.raise > 0 {
				require.Nil(t, ReserveNovelAIBill(ctx, info, tc.raise))
				require.Nil(t, ReserveNovelAIBill(ctx, info, tc.raise/2), "a lower amount keeps the reservation")
			}
			if tc.retry > 0 {
				info.SettleProviderBill(classified, map[string]any{"attempt": 1})
				common.SetContextKey(ctx, constant.ContextKeyChannelId, account.channel.Id)
				common.SetContextKey(ctx, constant.ContextKeyChannelType, constant.ChannelTypeNovelAI)
				info.InitChannelMeta(ctx)
				assert.Nil(t, info.ProviderBill, "a new attempt starts without the previous bill")
				estimate = tc.retry
				require.Nil(t, PrepareImageBillingForRequest(ctx, info, 3))
			}
			if tc.reserved > 0 {
				require.NotNil(t, info.Billing)
				assert.Equal(t, tc.reserved, info.Billing.GetPreConsumedQuota())
				userQuota, _ := account.balances(t, db)
				assert.Equal(t, quota-tc.reserved, userQuota)
			}
			if tc.refund {
				info.Billing.Refund(ctx)
				require.Eventually(t, func() bool {
					userQuota, tokenQuota := account.balances(t, db)
					return userQuota == quota && tokenQuota == quota
				}, 5*time.Second, 10*time.Millisecond)
				var logs int64
				require.NoError(t, logDB.Model(&model.Log{}).Where("user_id = ?", account.user.Id).Count(&logs).Error)
				assert.Zero(t, logs)
				return
			}
			if !tc.noSettlement && !tc.preChannel {
				assert.True(t, info.SettleProviderBill(tc.items, map[string]any{"class": "v5_long"}))
			}
			PostTextConsumeQuota(ctx, info, usage, nil)

			userQuota, tokenQuota := account.balances(t, db)
			assert.Equal(t, quota-tc.want, userQuota)
			assert.Equal(t, quota-tc.want, tokenQuota)
			if !tc.overReserved {
				assert.GreaterOrEqual(t, tc.reserved, tc.want, "the reservation covers the bill")
			}
			var log model.Log
			require.NoError(t, logDB.Where("user_id = ?", account.user.Id).Take(&log).Error)
			assert.Equal(t, tc.want, log.Quota)
			assert.Equal(t, tc.content, log.Content)
			assert.NotContains(t, log.Content, "Anlas")
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, "novelai", other["provider_bill"])
			assert.Equal(t, float64(0), other["model_ratio"])
			assert.Equal(t, float64(0), other["completion_ratio"])
			assert.Equal(t, tc.billedRatio, other["group_ratio"])
			assert.Equal(t, tc.userGroupRatio, other["user_group_ratio"])
			assert.NotContains(t, other, "image_ratio")
			adminInfo, ok := other["admin_info"].(map[string]any)
			require.True(t, ok, log.Other)
			bill, ok := adminInfo["provider_bill"].(map[string]any)
			require.True(t, ok, log.Other)
			assert.Equal(t, "novelai", bill["provider"])
			assert.Equal(t, 0.8, bill["min_group_ratio"])
			assert.Equal(t, tc.groupRatio, bill["group_ratio"])
			assert.Equal(t, tc.billedRatio, bill["billed_group_ratio"])
			assert.Equal(t, float64(tc.want), bill["quota"])
			if tc.overReserved {
				assert.Equal(t, true, bill["over_reserved"])
			} else {
				assert.NotContains(t, bill, "over_reserved")
			}
			switch {
			case tc.noSettlement || tc.preChannel:
				assert.Equal(t, false, bill["settled"])
				assert.Equal(t, tc.estimate, other["model_price"])
				assert.Equal(t, tc.estimate, bill["actual_usd"])
			default:
				assert.Equal(t, true, bill["settled"])
				items, ok := bill["items"].([]any)
				require.True(t, ok)
				assert.Len(t, items, len(tc.items))
				assert.Equal(t, map[string]any{"class": "v5_long"}, bill["detail"])
				actual := relaycommon.SumProviderBillUSD(tc.items)
				assert.Equal(t, actual, other["model_price"])
				assert.Equal(t, actual, bill["actual_usd"])
			}
			if tc.retry > 0 {
				assert.Equal(t, tc.retry, bill["reserved_usd"])
			}
			if tc.reserved == 0 {
				assert.Nil(t, info.Billing, "a free group reserves nothing")
				return
			}
			assert.NoError(t, info.Billing.Settle(tc.want), "a repeated settlement must not charge again")
			userQuota, _ = account.balances(t, db)
			assert.Equal(t, quota-tc.want, userQuota)
		})
	}
}

// With the price table disabled, or for a request it does not price, the
// hook changes nothing: the same request bills and logs exactly as with no
// NovelAI estimator at all.
func runNovelAIDisabledLegacyCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	const startingQuota = 1_000_000
	type outcome struct {
		quota, logQuota int
		content         string
		other           map[string]any
	}
	run := func(t *testing.T, name, modelName string, channelType int, chat bool) outcome {
		account := newNovelAIBillTestAccount(t, db, logDB, name, startingQuota)
		var request dto.Request = &dto.ImageRequest{Model: modelName, Prompt: "cat", N: common.GetPointer(uint(2))}
		if chat {
			request = &dto.GeneralOpenAIRequest{Model: modelName}
		}
		info := account.relayInfo(modelName, channelType, request, 1.5, -1)
		info.PriceData.UsePrice = true
		info.PriceData.ModelPrice = 0.04
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/images/generations", nil)
		if chat {
			require.Nil(t, PreConsumeBilling(ctx, 30000, info))
			require.Nil(t, PrepareChatImageBilling(ctx, info, 2))
		} else {
			require.Nil(t, PrepareImageBillingForRequest(ctx, info, 2))
		}
		assert.Nil(t, info.ProviderBill)
		// An adaptor raising or recording a bill the attempt does not have
		// changes nothing.
		held := info.Billing.GetPreConsumedQuota()
		require.Nil(t, ReserveNovelAIBill(ctx, info, 5))
		assert.Nil(t, info.ProviderBill)
		assert.Equal(t, held, info.Billing.GetPreConsumedQuota())
		assert.False(t, info.SettleProviderBill([]relaycommon.ProviderBillItem{{Kind: "x", Count: 1, UnitUSD: 1}}, nil))
		assert.False(t, info.AddProviderBillItems(relaycommon.ProviderBillItem{Kind: "x", Count: 1, UnitUSD: 1}))
		info.UpdateImageCount(2)
		PostTextConsumeQuota(ctx, info, &dto.Usage{PromptTokens: 20, CompletionTokens: 2580, TotalTokens: 2600}, nil)
		userQuota, _ := account.balances(t, db)
		var log model.Log
		require.NoError(t, logDB.Where("user_id = ?", account.user.Id).Take(&log).Error)
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		delete(other, "frt")
		return outcome{quota: startingQuota - userQuota, logQuota: log.Quota, content: log.Content, other: other}
	}
	for index, tc := range []struct {
		name        string
		model       string
		channelType int
		chat        bool
		enabled     bool
		declines    bool
	}{
		{name: "disabled table on a NovelAI channel", model: "nai-diffusion-4-5-full", channelType: constant.ChannelTypeNovelAI},
		{name: "disabled table on NovelAI chat", model: "nai-diffusion-4-5-full", channelType: constant.ChannelTypeNovelAI, chat: true},
		{name: "enabled table, other model and channel", model: "gpt-image-1", channelType: constant.ChannelTypeOpenAI, enabled: true},
		{name: "enabled table, estimator gives no amount", model: "nai-diffusion-4-5-full", channelType: constant.ChannelTypeNovelAI, enabled: true, declines: true},
		{name: "enabled table, chat estimator gives no amount", model: "nai-diffusion-4-5-full", channelType: constant.ChannelTypeNovelAI, chat: true, enabled: true, declines: true},
	} {
		t.Run("novelai legacy/"+tc.name, func(t *testing.T) {
			previous := RegisterNovelAIBillEstimator(nil)
			t.Cleanup(func() {
				RegisterNovelAIBillEstimator(previous)
				billing_setting.ResetNovelAIPricingForTest()
			})
			baseline := run(t, fmt.Sprintf("novelai_legacy_base_%d", index), tc.model, tc.channelType, tc.chat)
			assert.Equal(t, 60000, baseline.quota, "0.04 USD x 2 images x group 1.5")
			assert.Equal(t, baseline.quota, baseline.logQuota)

			RegisterNovelAIBillEstimator(func(*gin.Context, *relaycommon.RelayInfo, int) (float64, bool) { return 1, !tc.declines })
			billing_setting.LoadNovelAIPricing(fmt.Sprintf(`{"enabled":%t}`, tc.enabled))
			hooked := run(t, fmt.Sprintf("novelai_legacy_hook_%d", index), tc.model, tc.channelType, tc.chat)
			assert.Equal(t, baseline, hooked)
			assert.NotContains(t, hooked.other, "provider_bill")
		})
	}
}

func TestCalculateTextQuotaSummaryUnifiedForClaudeSemantic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	usage := &dto.Usage{
		PromptTokens:     1000,
		CompletionTokens: 200,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         100,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
	}

	priceData := hosttypes.PriceData{
		ModelRatio:           1,
		CompletionRatio:      2,
		CacheRatio:           0.1,
		CacheCreationRatio:   1.25,
		CacheCreation5mRatio: 1.25,
		CacheCreation1hRatio: 2,
		GroupRatioInfo: hosttypes.GroupRatioInfo{
			GroupRatio: 1,
		},
	}

	chatRelayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData:               priceData,
		StartTime:               time.Now(),
	}
	messageRelayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatClaude,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData:               priceData,
		StartTime:               time.Now(),
	}

	chatSummary := calculateTextQuotaSummary(ctx, chatRelayInfo, usage)
	messageSummary := calculateTextQuotaSummary(ctx, messageRelayInfo, usage)

	require.Equal(t, messageSummary.Quota, chatSummary.Quota)
	require.Equal(t, messageSummary.CacheCreationTokens5m, chatSummary.CacheCreationTokens5m)
	require.Equal(t, messageSummary.CacheCreationTokens1h, chatSummary.CacheCreationTokens1h)
	require.True(t, chatSummary.IsClaudeUsageSemantic)
	require.Equal(t, 1488, chatSummary.Quota)
}

func TestCalculateTextQuotaSummaryUsesSplitClaudeCacheCreationRatios(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      1,
			CacheRatio:           0,
			CacheCreationRatio:   1,
			CacheCreation5mRatio: 2,
			CacheCreation1hRatio: 3,
			GroupRatioInfo: hosttypes.GroupRatioInfo{
				GroupRatio: 1,
			},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 0,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedCreationTokens: 10,
		},
		ClaudeCacheCreation5mTokens: 2,
		ClaudeCacheCreation1hTokens: 3,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// 100 + remaining(5)*1 + 2*2 + 3*3 = 118
	require.Equal(t, 118, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesAnthropicUsageSemanticFromUpstreamUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      2,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo: hosttypes.GroupRatioInfo{
				GroupRatio: 1,
			},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     1000,
		CompletionTokens: 200,
		UsageSemantic:    "anthropic",
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         100,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, "anthropic", summary.UsageSemantic)
	require.Equal(t, 1488, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesClaudeBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      2,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo:       hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{
			InputTokens:              70,
			CacheReadInputTokens:     30,
			CacheCreationInputTokens: 20,
			OutputTokens:             7,
			CacheCreation: &dto.ClaudeCacheCreationUsage{
				Ephemeral5mInputTokens: 12,
				Ephemeral1hInputTokens: 8,
			},
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticAnthropic, summary.UsageSemantic)
	require.Equal(t, 70, summary.PromptTokens)
	require.Equal(t, 7, summary.CompletionTokens)
	require.Equal(t, 30, summary.CacheTokens)
	require.Equal(t, 20, summary.CacheCreationTokens)
	require.Equal(t, 12, summary.CacheCreationTokens5m)
	require.Equal(t, 8, summary.CacheCreationTokens1h)
	require.Equal(t, 118, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesGeminiBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gemini-2.5-flash",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			CacheRatio:      0.1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewGeminiChatBillingUsage(&dto.GeminiUsageMetadata{
			PromptTokenCount:        100,
			ToolUsePromptTokenCount: 5,
			CandidatesTokenCount:    20,
			ThoughtsTokenCount:      3,
			TotalTokenCount:         128,
			CachedContentTokenCount: 7,
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.False(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticGemini, summary.UsageSemantic)
	require.Equal(t, 105, summary.PromptTokens)
	require.Equal(t, 23, summary.CompletionTokens)
	require.Equal(t, 7, summary.CacheTokens)
	require.Equal(t, 128, summary.TotalTokens)
	require.Equal(t, 145, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesOpenAIBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "gpt-4o",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{
			PromptTokens:     80,
			CompletionTokens: 9,
			TotalTokens:      89,
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.False(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticOpenAI, summary.UsageSemantic)
	require.Equal(t, 80, summary.PromptTokens)
	require.Equal(t, 9, summary.CompletionTokens)
	require.Equal(t, 89, summary.TotalTokens)
	require.Equal(t, 98, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesOpenAIResponsesInputTokenDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gpt-4o",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			CacheRatio:      0.25,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	responsesUsage := &dto.Usage{
		InputTokens:  100,
		OutputTokens: 10,
		TotalTokens:  110,
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens: 40,
		},
	}
	convertedUsage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 10,
		TotalTokens:      110,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 40,
		},
		BillingUsage: dto.NewOpenAIResponsesBillingUsage(responsesUsage),
	}

	effectiveUsage := effectiveBillingUsage(convertedUsage)
	require.Equal(t, 40, effectiveUsage.PromptTokensDetails.CachedTokens)
	require.Zero(t, convertedUsage.BillingUsage.OpenAIUsage.PromptTokensDetails.CachedTokens)

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveUsage)
	require.Equal(t, 40, summary.CacheTokens)
	// 60 uncached input + 40*0.25 cached input + 10*2 output = 90.
	require.Equal(t, 90, summary.Quota)
}

func TestUsageFromOpenAIBillingUsageNormalizesCacheDetailsWithoutOverwritingCanonicalValues(t *testing.T) {
	responsesUsage := &dto.Usage{
		InputTokens:          100,
		OutputTokens:         10,
		PromptCacheHitTokens: 55,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 8,
			TextTokens:   12,
		},
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens:         40,
			CachedCreationTokens: 5,
			CacheWriteTokens:     6,
			TextTokens:           60,
			ImageTokens:          7,
			AudioTokens:          9,
		},
	}

	billingUsage := dto.NewOpenAIResponsesBillingUsage(responsesUsage)
	usage := effectiveBillingUsage(&dto.Usage{BillingUsage: billingUsage})

	require.Equal(t, 8, usage.PromptTokensDetails.CachedTokens)
	require.Equal(t, 5, usage.PromptTokensDetails.CachedCreationTokens)
	require.Equal(t, 6, usage.PromptTokensDetails.CacheWriteTokens)
	require.Equal(t, 12, usage.PromptTokensDetails.TextTokens)
	require.Equal(t, 7, usage.PromptTokensDetails.ImageTokens)
	require.Equal(t, 9, usage.PromptTokensDetails.AudioTokens)
	require.Zero(t, billingUsage.OpenAIUsage.PromptTokensDetails.CachedCreationTokens)
}

func TestUsageFromOpenAIBillingUsageFallsBackToPromptCacheHitTokens(t *testing.T) {
	usage := effectiveBillingUsage(&dto.Usage{
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{
			PromptTokens:         100,
			CompletionTokens:     10,
			PromptCacheHitTokens: 35,
		}),
	})

	require.Equal(t, 35, usage.PromptTokensDetails.CachedTokens)
}

func TestCalculateTextQuotaSummaryNormalizesOpenAIResponsesBillingUsageDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "gpt-5.6-sol",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    2,
			CacheRatio:         0.5,
			CacheCreationRatio: 2,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	responsesDetails := dto.InputTokenDetails{
		CachedTokens:     80,
		CacheWriteTokens: 10,
		TextTokens:       100,
	}
	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		BillingUsage: dto.NewOpenAIResponsesBillingUsage(&dto.Usage{
			InputTokens:        100,
			OutputTokens:       10,
			TotalTokens:        110,
			InputTokensDetails: &responsesDetails,
		}),
	}

	effectiveUsage := effectiveBillingUsage(usage)
	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveUsage)

	require.Equal(t, dto.BillingUsageSourceOAIResponses, effectiveUsage.UsageSource)
	require.Equal(t, responsesDetails, effectiveUsage.PromptTokensDetails)
	require.Equal(t, 100, summary.PromptTokens)
	require.Equal(t, 10, summary.CompletionTokens)
	require.Equal(t, 80, summary.CacheTokens)
	require.Equal(t, 10, summary.CacheCreationTokens)
	// (100-80-10) + 80*0.5 + 10*2 + 10*2 = 90
	require.Equal(t, 90, summary.Quota)
}

func TestUsageBillingPathForLog(t *testing.T) {
	require.Equal(t, usageBillingPathAnthropic, usageBillingPathForLog(true, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	}))
	invalidBillingUsage := &dto.Usage{
		PromptTokens: 1,
		BillingUsage: &dto.BillingUsage{
			Source:   dto.BillingUsageSourceClaudeMessages,
			Semantic: dto.BillingUsageSemanticAnthropic,
		},
	}
	require.Equal(t, usageBillingPathLocal, usageBillingPathForLog(true, invalidBillingUsage))
	require.Equal(t, usageBillingPathUpstream, usageBillingPathForLog(false, invalidBillingUsage))
	require.Equal(t, usageBillingPathUpstream, usageBillingPathForLog(false, &dto.Usage{}))
	require.Equal(t, usageBillingPathOpenAI, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{PromptTokens: 1}),
	}))
	require.Equal(t, usageBillingPathAnthropic, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	}))
	require.Equal(t, usageBillingPathGemini, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewGeminiChatBillingUsage(&dto.GeminiUsageMetadata{PromptTokenCount: 1}),
	}))
	require.Equal(t, usageBillingPathGeminiEstimated, usageBillingPathForLog(true, &dto.Usage{
		BillingUsage: dto.NewEstimatedGeminiChatBillingUsage(&dto.Usage{PromptTokens: 1}),
	}))
}

func TestAppendUsageBillingPathForLogWritesAdminInfo(t *testing.T) {
	other := model.NewLogOther()
	appendUsageBillingPathForLog(other, true, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	})

	adminInfo, ok := other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, usageBillingPathAnthropic, adminInfo["usage_billing_path"])

	other = model.NewLogOther()
	appendUsageBillingPathForLog(other, true, nil)
	adminInfo, ok = other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, usageBillingPathLocal, adminInfo["usage_billing_path"])
}

func TestCacheWriteTokensTotal(t *testing.T) {
	t.Run("split cache creation", func(t *testing.T) {
		summary := textQuotaSummary{
			CacheCreationTokens:   50,
			CacheCreationTokens5m: 10,
			CacheCreationTokens1h: 20,
		}
		require.Equal(t, 50, cacheWriteTokensTotal(summary))
	})

	t.Run("legacy cache creation", func(t *testing.T) {
		summary := textQuotaSummary{CacheCreationTokens: 50}
		require.Equal(t, 50, cacheWriteTokensTotal(summary))
	})

	t.Run("split cache creation without aggregate remainder", func(t *testing.T) {
		summary := textQuotaSummary{
			CacheCreationTokens5m: 10,
			CacheCreationTokens1h: 20,
		}
		require.Equal(t, 30, cacheWriteTokensTotal(summary))
	})
}

func TestCalculateTextQuotaSummaryHandlesLegacyClaudeDerivedOpenAIUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      5,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo:       hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     62,
		CompletionTokens: 95,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 3544,
		},
		ClaudeCacheCreation5mTokens: 586,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// 62 + 3544*0.1 + 586*1.25 + 95*5 = 1624.9 => 1624
	require.Equal(t, 1624, summary.Quota)
}

func TestCalculateTextQuotaSummaryBillsOpenAICacheWriteTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gpt-5.1",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    2,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	t.Run("uncached remainder stays positive", func(t *testing.T) {
		usage := &dto.Usage{
			PromptTokens:     1473,
			CompletionTokens: 19,
			PromptTokensDetails: dto.InputTokenDetails{
				CacheWriteTokens: 1470,
			},
		}

		summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

		require.Equal(t, 1470, summary.CacheCreationTokens)
		// (1473-0-1470) + 1470*1.25 + 19*2 = 3 + 1837.5 + 38 = 1878.5 => 1879
		require.Equal(t, 1879, summary.Quota)
	})

	t.Run("uncached remainder clamps to zero", func(t *testing.T) {
		// Real OpenAI payload shape: cached_tokens + cache_write_tokens exceeds
		// prompt_tokens because both are unadjusted prefix counts. The negative
		// remainder must clamp to zero, never turn into a negative base charge.
		usage := &dto.Usage{
			PromptTokens:     3619,
			CompletionTokens: 36,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:     2921,
				CacheWriteTokens: 3616,
			},
		}

		summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

		require.Equal(t, 3619, summary.PromptTokens)
		require.Equal(t, 3616, summary.CacheCreationTokens)
		// max(3619-2921-3616, 0) + 2921*0.1 + 3616*1.25 + 36*2 = 4884.1 => 4884
		require.Equal(t, 4884, summary.Quota)
	})
}

func TestCalculateTextQuotaSummaryBillsCacheCreationInputTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "cache-creation-input",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	t.Run("creation tokens billed at creation ratio", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":300}}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Equal(t, 1510, summary.PromptTokens)
		assert.Equal(t, 1200, summary.CacheTokens)
		assert.Equal(t, 300, summary.CacheCreationTokens)
		assert.Zero(t, summary.CacheCreationTokens5m)
		assert.Zero(t, summary.CacheCreationTokens1h)
		// (1510-1200-300) + 1200*0.1 + 300*1.25 + 20 = 525
		assert.Equal(t, 525, summary.Quota)
	})

	t.Run("missing creation field stays in prompt price", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Zero(t, summary.CacheCreationTokens)
		// (1510-1200) + 1200*0.1 + 20 = 450
		assert.Equal(t, 450, summary.Quota)
	})

	t.Run("cache write and creation scalar take the larger count", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200,"cache_write_tokens":100,"cache_creation_input_tokens":300}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Equal(t, 300, summary.CacheCreationTokens)
		assert.Zero(t, summary.CacheCreationTokens5m)
		assert.Zero(t, summary.CacheCreationTokens1h)
		assert.Equal(t, 525, summary.Quota)
	})
}

// OpenAI 12h cache writes bill at twice the write price and keep their own
// count in the consume log, with ratio and expression pricing alike.
func TestPostTextConsumeQuotaBillsOpenAI12hCacheWrites(t *testing.T) {
	truncate(t)
	const userID, channelID = 63, 63
	seedUser(t, userID, 1_000_000)
	seedChannel(t, channelID)
	gin.SetMode(gin.TestMode)
	// The OpenAI prompt caching guide example at gpt-6-astra prices: $10 input,
	// $1 cached, $12.50 30m write and $25 12h write per 1M tokens.
	usage := &dto.Usage{PromptTokens: 12000, TotalTokens: 12000, PromptTokensDetails: dto.InputTokenDetails{
		CachedTokens: 4000, CacheWriteTokens: 7000,
		CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: 3000, TTL12hTokens: 4000},
	}}
	for _, tc := range []struct {
		name     string
		price    hosttypes.PriceData
		expr     string
		ratio12h float64
	}{
		{"ratio", hosttypes.PriceData{ModelRatio: 5, CompletionRatio: 5, CacheRatio: 0.1, CacheCreationRatio: 1.25, CacheCreation12hRatio: 2.5}, "", 2.5},
		{"expression without cc12h", hosttypes.PriceData{}, `tier("standard", p * 10 + c * 50 + cr * 1 + cc * 12.5)`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			tc.price.GroupRatioInfo = hosttypes.GroupRatioInfo{GroupRatio: 1}
			info := &relaycommon.RelayInfo{
				UserId:          userID,
				OriginModelName: "gpt-6-astra",
				UsingGroup:      "default",
				StartTime:       time.Now(),
				RelayFormat:     types.RelayFormatOpenAIResponses,
				ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channelID},
				PriceData:       tc.price,
			}
			if tc.expr != "" {
				info.TieredBillingSnapshot = makeSnapshot(tc.expr, 1, 0, 0)
			}

			before := getUserQuota(t, userID)
			PostTextConsumeQuota(ctx, info, usage, nil)

			log := getLastLog(t)
			require.NotNil(t, log)
			// 1000 input + 4000 cached + 3000 30m + 4000 12h writes = $0.1515.
			assert.Equal(t, 75750, log.Quota)
			assert.Equal(t, before-75750, getUserQuota(t, userID))
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, float64(7000), other["cache_creation_tokens"])
			assert.Equal(t, float64(7000), other["cache_write_tokens"])
			assert.Equal(t, float64(4000), other["cache_creation_tokens_12h"])
			assert.Equal(t, tc.ratio12h, other["cache_creation_ratio_12h"])
		})
	}
}

func TestCalculateTextQuotaSummarySeparatesOpenRouterCacheReadFromPromptBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "openai/gpt-4.1",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 2432,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// OpenRouter OpenAI-format display keeps prompt_tokens as total input,
	// but billing still separates normal input from cache read tokens.
	// quota = (2604 - 2432) + 2432*0.1 + 383 = 798.2 => 798
	require.Equal(t, 2604, summary.PromptTokens)
	require.Equal(t, 798, summary.Quota)
}

func TestCalculateTextQuotaSummarySeparatesOpenRouterCacheCreationFromPromptBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "openai/gpt-4.1",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedCreationTokens: 100,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// prompt_tokens is still logged as total input, but cache creation is billed separately.
	// quota = (2604 - 100) + 100*1.25 + 383 = 3012
	require.Equal(t, 2604, summary.PromptTokens)
	require.Equal(t, 3012, summary.Quota)
}

func TestCalculateTextQuotaSummaryKeepsPrePRClaudeOpenRouterBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "anthropic/claude-3.7-sonnet",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 2432,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// Pre-PR PostClaudeConsumeQuota behavior for OpenRouter:
	// prompt = 2604 - 2432 = 172
	// quota = 172 + 2432*0.1 + 383 = 798.2 => 798
	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, 172, summary.PromptTokens)
	require.Equal(t, 798, summary.Quota)
}

func TestComposeTieredTextQuotaKeepsToolCallSurcharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	// 11 $/1K => 0.011 per completed image output, matching the prior fixed low-tier charge.
	operation_setting.SetToolPriceForTest(dto.BuildInToolImageGeneration, 11.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {
					CallCount: 1,
				},
				dto.BuildInToolFileSearch: {
					CallCount: 2,
				},
				dto.BuildInToolImageGeneration: {
					CallCount: 1,
				},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	quota := composeTieredTextQuota(relayInfo, summary, 1000, &billingexpr.TieredResult{
		ActualQuotaBeforeGroup: 1000,
		ActualQuotaAfterGroup:  1000,
	})

	require.Equal(t, int64(13000), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 14000, quota)
}

func TestComposeTieredTextQuotaFallbackKeepsToolCallSurcharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1.25},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 2},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1.25,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	quota := composeTieredTextQuota(relayInfo, summary, 1250, nil)

	require.Equal(t, int64(12500), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 13750, quota)
}

func TestComposeTieredTextQuotaErrorFallbackUsesPreConsumedQuota(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1.25},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 2},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1.25,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// tieredResult=nil simulates a settlement error where TryTieredSettle
	// falls back to FinalPreConsumedQuota (2000), which differs from
	// EstimatedQuotaBeforeGroup * GroupRatio (1250).
	preConsumedFallback := 2000
	quota := composeTieredTextQuota(relayInfo, summary, preConsumedFallback, nil)

	require.Equal(t, int64(12500), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 14500, quota)
}

// TestTryTieredSettleRecordsClampOnOverflow guards that an oversized tiered
// settlement both saturates the quota and records the clamp on RelayInfo, so
// every consume path (text, audio, WSS) can surface it under admin_info.
func TestTryTieredSettleRecordsClampOnOverflow(t *testing.T) {
	// exprOutput = p * 1e12; quotaBeforeGroup = p*1e12 / 1e6 * 5e5 far exceeds
	// the supported single-request range and must saturate.
	exprStr := `tier("base", p * 1000000000000)`
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "overflow-model",
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   exprStr,
			ExprHash:     billingexpr.ExprHashString(exprStr),
			GroupRatio:   1,
			QuotaPerUnit: 500_000,
		},
	}

	ok, quota, result := TryTieredSettle(relayInfo, billingexpr.TokenParams{P: 1_000_000_000})

	require.True(t, ok)
	require.NotNil(t, result)
	require.Equal(t, common.MaxQuota, quota, "oversized settlement must clamp, never wrap negative")
	require.NotNil(t, relayInfo.QuotaClamp, "clamp must be recorded on RelayInfo for admin auditing")
	require.Equal(t, common.QuotaClampOverflow, relayInfo.QuotaClamp.Kind)
}

// TestTryTieredSettleNoClampInRange confirms an in-range settlement leaves
// RelayInfo.QuotaClamp nil.
func TestTryTieredSettleNoClampInRange(t *testing.T) {
	exprStr := `tier("base", p * 2 + c * 10)`
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "in-range-model",
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   exprStr,
			ExprHash:     billingexpr.ExprHashString(exprStr),
			GroupRatio:   1,
			QuotaPerUnit: 500_000,
		},
	}

	ok, _, result := TryTieredSettle(relayInfo, billingexpr.TokenParams{P: 1000, C: 500})

	require.True(t, ok)
	require.NotNil(t, result)
	require.Nil(t, relayInfo.QuotaClamp, "in-range settlement must not record a clamp")
}

func TestCalculateTextQuotaSummaryFixedPriceAppliesImageCountOnceAndAllowsOverride(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	priceData := hosttypes.PriceData{
		ModelPrice: 0.12,
		UsePrice:   true,
		GroupRatioInfo: hosttypes.GroupRatioInfo{
			GroupRatio: 1,
		},
	}
	priceData.AddOtherRatio("n", 3)
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "dall-e-3",
		PriceData:       priceData,
		StartTime:       time.Now(),
	}
	usage := &dto.Usage{PromptTokens: 1, TotalTokens: 1}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	require.Equal(t, 180000, summary.Quota)

	// An adaptor-reported actual count replaces the requested count rather
	// than multiplying it a second time.
	relayInfo.PriceData.AddOtherRatio("n", 2)
	summary = calculateTextQuotaSummary(ctx, relayInfo, usage)
	require.Equal(t, 120000, summary.Quota)
}

func TestCalculateTextToolCallSurchargeGeneralizedBuiltInTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("my_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("my_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 2},
				"my_fn":                         {CallCount: 3},
				"unpriced":                      {CallCount: 5},
			},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  "o1",
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat((10.0*2 + 5.0*3) / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 2)
	assert.Equal(t, "my_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 3, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 5.0, summary.ToolSurchargeItems[0].Price)
	assert.Equal(t, dto.BuildInToolWebSearchPreview, summary.ToolSurchargeItems[1].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[1].Count)
	assert.Equal(t, 10.0, summary.ToolSurchargeItems[1].Price)
}

func TestCalculateTextToolCallSurchargeKeepsSearchPreviewFallbackWithCustomFunctions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("my_fn", 5)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("my_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		RelayMode:       relayconstant.RelayModeChatCompletions,
		OriginModelName: "gpt-4o-search-preview",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				"my_fn": {CallCount: 1},
			},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  relayInfo.OriginModelName,
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

	require.Len(t, summary.ToolSurchargeItems, 2)
	assert.Equal(t, "my_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, dto.BuildInToolWebSearchPreview, summary.ToolSurchargeItems[1].Name)
	expected := decimal.NewFromFloat((5.0 + 25.0) / 1000).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
}

func TestCalculateTextToolCallSurchargeDoesNotInferSearchForResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	relayInfo := &relaycommon.RelayInfo{
		RelayMode:       relayconstant.RelayModeResponses,
		OriginModelName: "gpt-4o-search-preview",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  relayInfo.OriginModelName,
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

	assert.True(t, surcharge.IsZero())
	assert.Empty(t, summary.ToolSurchargeItems)
}

// Every BuiltInTools count is bounded by MaxBillableToolCallCount at
// settlement, whatever recorded it (upstream-reported counts and per-item
// counts alike).
func TestCalculateTextToolCallSurchargeClampsCallCount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	for recorded, billed := range map[int]int{5: 5, 10_000: 10_000, 10_005: 10_000} {
		relayInfo := &relaycommon.RelayInfo{
			OriginModelName: "claude-3-7-sonnet",
			ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
				BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
					dto.BuildInToolWebSearch: {CallCount: recorded},
				},
			},
		}
		summary := &textQuotaSummary{ModelName: relayInfo.OriginModelName, GroupRatio: 1}

		surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

		assert.Equal(t, []ToolSurchargeItem{{Name: dto.BuildInToolWebSearch, Count: billed, Price: 10}}, summary.ToolSurchargeItems, recorded)
		expected := decimal.NewFromFloat(10.0 * float64(billed) / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
		assert.True(t, expected.Equal(surcharge), "recorded %d: got %s want %s", recorded, surcharge, expected)
	}
}

func TestMergeToolSurchargeItemsSaturatesCountOverflow(t *testing.T) {
	items := []ToolSurchargeItem{
		{Name: "custom_fn", Count: math.MaxInt, Price: 5},
		{Name: "custom_fn", Count: 1, Price: 5},
	}

	merged := mergeToolSurchargeItems(items)

	require.Len(t, merged, 1)
	assert.Equal(t, math.MaxInt, merged[0].Count)
}

// A zero-token request (e.g. /v1/alpha/search returns no usage) must still
// bill a tool-call surcharge. Regression for the TotalTokens==0 gate zeroing
// out the surcharge quota.
func TestCalculateTextQuotaSummaryZeroTokensStillBillsToolSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.GroupRatioInfo.GroupRatio = 1

	usage := &dto.Usage{} // zero tokens, mirrors alpha search
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.Equal(t, 0, summary.TotalTokens)
	assert.False(t, summary.ToolCallSurchargeQuota.IsZero(), "surcharge should be computed")
	assert.Greater(t, summary.Quota, 0, "quota must not be zeroed out for a zero-token web search request")
	expected := common.QuotaFromDecimal(summary.ToolCallSurchargeQuota)
	assert.Equal(t, expected, summary.Quota)
}

func TestClaudeCacheOnlyUsageRemainsBillable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		usage     dto.ClaudeUsage
		wantQuota int
	}{
		{name: "one-hour cache write", usage: dto.ClaudeUsage{CacheCreationInputTokens: 20000, CacheCreation: &dto.ClaudeCacheCreationUsage{Ephemeral1hInputTokens: 20000}}, wantQuota: 100000},
		{name: "five-minute cache write", usage: dto.ClaudeUsage{CacheCreationInputTokens: 100, CacheCreation: &dto.ClaudeCacheCreationUsage{Ephemeral5mInputTokens: 100}}, wantQuota: 313},
		{name: "cache read", usage: dto.ClaudeUsage{CacheReadInputTokens: 100}, wantQuota: 25},
		{name: "no usage", usage: dto.ClaudeUsage{}, wantQuota: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{
				RelayFormat:     types.RelayFormatClaude,
				OriginModelName: "claude-opus-4-8",
				PriceData: hosttypes.PriceData{
					ModelRatio: 2.5, CompletionRatio: 5, CacheRatio: 0.1,
					CacheCreationRatio: 1.25, CacheCreation5mRatio: 1.25, CacheCreation1hRatio: 2,
					GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
				},
			}
			usage := &dto.Usage{UsageSemantic: dto.BillingUsageSemanticAnthropic, BillingUsage: dto.NewClaudeMessagesBillingUsage(&tc.usage)}
			summary := calculateTextQuotaSummary(ctx, info, effectiveBillingUsage(usage))
			assert.Zero(t, summary.PromptTokens)
			assert.Zero(t, summary.CompletionTokens)
			assert.Equal(t, tc.wantQuota, summary.Quota)
			assert.Equal(t, tc.wantQuota > 0, summary.hasBillableUsage())
			t.Logf("input=%d output=%d quota=%d", summary.PromptTokens, summary.CompletionTokens, summary.Quota)
		})
	}
}

func TestCalculateTextQuotaSummaryDoesNotApplyRequestMultipliersToToolSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.AddOtherRatio("n", 3)

	summary := calculateTextQuotaSummary(ctx, relayInfo, &dto.Usage{})

	expected := decimal.NewFromFloat(10.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(summary.ToolCallSurchargeQuota))
	assert.Equal(t, common.QuotaFromDecimal(expected), summary.Quota)
}

func TestCalculateTextToolCallSurchargeGeminiGoogleSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gemini-3.7-flash",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolGoogleSearch: {ToolName: dto.BuildInToolGoogleSearch, CallCount: 1},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gemini-3.7-flash", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(14.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolGoogleSearch, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 1, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 14.0, summary.ToolSurchargeItems[0].Price)
}

func TestCalculateTextToolCallSurchargeGeminiFunctionCall(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("gemini_surcharge_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("gemini_surcharge_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gemini-2.5-flash",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				"gemini_surcharge_fn": {CallCount: 2},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gemini-2.5-flash", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(5.0 * 2 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, "gemini_surcharge_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 5.0, summary.ToolSurchargeItems[0].Price)

	other := model.NewLogOther()
	appendToolSurchargeLogInfo(other, summary.ToolSurchargeItems)
	assert.Equal(t, summary.ToolSurchargeItems, other.Snapshot()["tool_surcharges"])
}

func TestCalculateTextToolCallSurchargeImageGenerationDefaultPrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 2},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gpt-5.1", GroupRatio: 1.5}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(150.0).
		Mul(decimal.NewFromInt(2)).
		Div(decimal.NewFromInt(1000)).
		Mul(decimal.NewFromFloat(1.5)).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolImageGeneration, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 150.0, summary.ToolSurchargeItems[0].Price)
}

func TestCalculateTextToolCallSurchargeImageGenerationExplicitZeroDisables(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	operation_setting.SetToolPriceForTest(dto.BuildInToolImageGeneration, 0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 3},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gpt-5.1", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	assert.True(t, surcharge.IsZero())
	assert.Empty(t, summary.ToolSurchargeItems)
}

func TestCalculateTextQuotaSummaryImageGenerationUsesStructuredSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.GroupRatioInfo.GroupRatio = 1
	relayInfo.PriceData.ModelRatio = 1
	relayInfo.PriceData.CompletionRatio = 1

	usage := &dto.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolImageGeneration, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 1, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 150.0, summary.ToolSurchargeItems[0].Price)

	expectedSurcharge := decimal.NewFromFloat(150.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expectedSurcharge.Equal(summary.ToolCallSurchargeQuota),
		"got %s want %s", summary.ToolCallSurchargeQuota, expectedSurcharge)
	assert.Greater(t, summary.Quota, 0)
}

func TestAppendToolSurchargeLogInfoWritesOnlyStructuredFields(t *testing.T) {
	items := []ToolSurchargeItem{
		{Name: dto.BuildInToolWebSearch, Count: 2, Price: 10},
		{Name: dto.BuildInToolImageGeneration, Count: 1, Price: 150},
	}
	other := model.NewLogOther()

	appendToolSurchargeLogInfo(other, items)

	fields := other.Snapshot()
	assert.Equal(t, items, fields["tool_surcharges"])
	assert.NotContains(t, fields, "web_search")
	assert.NotContains(t, fields, "web_search_call_count")
	assert.NotContains(t, fields, "web_search_price")
	assert.NotContains(t, fields, "file_search")
	assert.NotContains(t, fields, "image_generation_call")
	assert.NotContains(t, fields, "image_generation_call_price")
}

// A request whose upstream returns no usage is logged without a charge. The
// reason is stored as content_parts, which the web console renders in the
// viewer's language; content keeps the English text.
func TestPostTextConsumeQuotaLogsMissingUsageAsStructuredContent(t *testing.T) {
	truncate(t)
	const userID, channelID = 62, 62
	seedUser(t, userID, 10_000)
	seedChannel(t, channelID)
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{
		UserId:          userID,
		OriginModelName: "missing-usage-model",
		UsingGroup:      "default",
		StartTime:       time.Now(),
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channelID},
		PriceData:       hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
	}

	PostTextConsumeQuota(ctx, info, &dto.Usage{}, nil)

	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Zero(t, log.Quota)
	assert.Equal(t, "Upstream returned no usage, so nothing was charged (possibly an upstream timeout)", log.Content)
	var other map[string]any
	require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
	assert.Equal(t, []any{
		map[string]any{"key": "Upstream returned no usage, so nothing was charged (possibly an upstream timeout)"},
	}, other["content_parts"])
}

// relayUsageRecorder is a RelayUsageObserver for tests: it samples every
// reply and wants its texts unless skip is set, can panic in either method,
// and keeps what it observed.
type relayUsageRecorder struct {
	skip     bool
	panicIn  string // "sample" or "observe"
	mu       sync.Mutex
	observed []relaycommon.UsageObservation
}

func (r *relayUsageRecorder) Sample(string) (bool, bool) {
	if r.panicIn == "sample" {
		panic("observer sample failure")
	}
	return !r.skip, !r.skip
}

func (r *relayUsageRecorder) Observe(s relaycommon.UsageObservation) {
	if r.panicIn == "observe" {
		panic("observer observe failure")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observed = append(r.observed, s)
}

func (r *relayUsageRecorder) take() []relaycommon.UsageObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	observed := r.observed
	r.observed = nil
	return observed
}

// useRelayUsageObserver registers o (nil: none) with the observation switch
// set to enabled for one test, then restores the observer and switch it
// replaced, so a FP_TEST_OBSERVER observer survives the test.
func useRelayUsageObserver(t *testing.T, o RelayUsageObserver, enabled bool) {
	t.Helper()
	previous := RegisterRelayUsageObserver(o)
	previousEnabled := relaycommon.UsageObservationEnabled()
	relaycommon.SetUsageObservationEnabled(enabled)
	t.Cleanup(func() {
		RegisterRelayUsageObserver(previous)
		relaycommon.SetUsageObservationEnabled(previousEnabled)
	})
}

// relayUsageBillingOutcome is everything one settlement writes. Only identity
// and timing are cleared: the log id, creation and use time, the request
// policy's elapsed milliseconds, and the dashboard row's hour.
type relayUsageBillingOutcome struct {
	Log         model.Log
	OtherRaw    string
	Other       map[string]any
	User        [3]int // quota, used quota, request count
	Token       [2]int // remain quota, used quota
	ChannelUsed int64
	QuotaData   []model.QuotaData
	UsageAfter  *dto.Usage
	InfoAfter   relayUsageInfoBillingFields
	CtxKeys     map[string]any
}

type relayUsageInfoBillingFields struct {
	FinalPreConsumedQuota   int
	PerformanceOutputTokens int64
	QuotaClamp              *common.QuotaClamp
	BillingSource           string
	SubscriptionPostDelta   int64
	FirstResponseTime       time.Time
	IsStream                bool
	ResponseModel           *relaycommon.ResponseModel
	BillingImageCount       *int
	Request                 dto.Request
}

var relayUsageElapsedMS = regexp.MustCompile(`"elapsed_ms":-?\d+`)

func collectRelayUsageBillingOutcome(t *testing.T, ctx *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage, userID, tokenID, channelID int) relayUsageBillingOutcome {
	t.Helper()
	outcome := relayUsageBillingOutcome{UsageAfter: usage}
	require.NoError(t, model.LOG_DB.Where("user_id = ?", userID).Order("id desc").First(&outcome.Log).Error)
	outcome.OtherRaw = relayUsageElapsedMS.ReplaceAllString(outcome.Log.Other, `"elapsed_ms":0`)
	require.NoError(t, common.UnmarshalJsonStr(outcome.OtherRaw, &outcome.Other))
	outcome.Log.Id, outcome.Log.CreatedAt, outcome.Log.UseTime, outcome.Log.Other = 0, 0, 0, ""
	var user model.User
	require.NoError(t, model.DB.First(&user, userID).Error)
	outcome.User = [3]int{user.Quota, user.UsedQuota, user.RequestCount}
	var token model.Token
	require.NoError(t, model.DB.First(&token, tokenID).Error)
	outcome.Token = [2]int{token.RemainQuota, token.UsedQuota}
	var channel model.Channel
	require.NoError(t, model.DB.First(&channel, channelID).Error)
	outcome.ChannelUsed = channel.UsedQuota
	model.CacheQuotaDataLock.Lock()
	for _, data := range model.CacheQuotaData {
		row := *data
		row.CreatedAt = 0
		outcome.QuotaData = append(outcome.QuotaData, row)
	}
	model.CacheQuotaDataLock.Unlock()
	slices.SortFunc(outcome.QuotaData, func(a, b model.QuotaData) int { return strings.Compare(a.ModelName, b.ModelName) })
	outcome.InfoAfter = relayUsageInfoBillingFields{
		FinalPreConsumedQuota:   info.FinalPreConsumedQuota,
		PerformanceOutputTokens: info.PerformanceOutputTokens,
		QuotaClamp:              info.QuotaClamp,
		BillingSource:           info.BillingSource,
		SubscriptionPostDelta:   info.SubscriptionPostDelta,
		FirstResponseTime:       info.FirstResponseTime,
		IsStream:                info.IsStream,
		ResponseModel:           info.ResponseModel,
		BillingImageCount:       info.BillingImageCount,
		Request:                 info.Request,
	}
	outcome.CtxKeys = make(map[string]any, len(ctx.Keys))
	for key, value := range ctx.Keys {
		switch v := value.(type) {
		case *model.RecordConsumeLogParams:
			params := *v
			// Other is the log's Other, compared as OtherRaw.
			params.UseTimeSeconds, params.Other = 0, nil
			value = params
		case *RequestPolicyState:
			events := v.Events()
			for i := range events {
				events[i].ElapsedMS = 0
			}
			value = []any{v.FinalLogged, v.Attempts, v.SelectedGroup, v.SessionMode, v.SessionModeSource, v.RuleName, v.Successful, v.OutcomeRecorded, events}
		}
		outcome.CtxKeys[key] = value
	}
	return outcome
}

// The passive observer only reads: settlement with no observer, with the
// observation switched off, sampling nothing, sampling everything, or
// panicking in either observer method writes the same consume log, quota
// rows, dashboard data, relay-info billing fields and context keys, field
// by field, and leaves usage and request untouched.
func TestPostTextConsumeQuotaRelayUsageObserverIsBillingNeutral(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const userID, tokenID, channelID = 64, 64, 64
	const tokenKey = "observer-neutral-token"
	previousExport := common.DataExportEnabled
	common.DataExportEnabled = true
	t.Cleanup(func() { common.DataExportEnabled = previousExport })
	t0 := time.Now().Add(-3 * time.Second)
	ratio := hosttypes.PriceData{ModelRatio: 1.5, CompletionRatio: 4, CacheRatio: 0.1, CacheCreationRatio: 1.25, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}}
	const systemText, userText = "You answer in one word.", "Name a prime number."
	newFixture := func() (*relaycommon.RelayInfo, *gin.Context) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		ctx.Set(common.RequestIdKey, "observer-neutral-request")
		return &relaycommon.RelayInfo{
			UserId: userID, TokenId: tokenID, TokenKey: tokenKey, UsingGroup: "default", UserGroup: "default",
			OriginModelName: "observer-neutral", StartTime: t0, FirstResponseTime: t0.Add(-time.Second),
			RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeChatCompletions,
			ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channelID},
			PriceData:   ratio,
			Request:     &dto.GeneralOpenAIRequest{Model: "observer-neutral", Messages: []dto.Message{{Role: "user", Content: userText}}},
		}, ctx
	}
	stream := func(info *relaycommon.RelayInfo, mark func(*relaycommon.StreamStatus)) {
		info.IsStream = true
		info.FirstResponseTime = t0.Add(250 * time.Millisecond)
		info.StreamStatus = relaycommon.NewStreamStatus()
		mark(info.StreamStatus)
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	}
	for _, tc := range []struct {
		name  string
		build func(*relaycommon.RelayInfo, *gin.Context) *dto.Usage
		// What the sampling observer records.
		state, outcome, skip string
		check                *relaycommon.TokenCheckInput
	}{
		{name: "nil usage OpenAI non-stream", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.SetEstimatePromptTokens(120)
			return nil
		}, state: relaycommon.UsageStateMissingOther, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "zero usage OpenAI non-stream", build: func(*relaycommon.RelayInfo, *gin.Context) *dto.Usage {
			return &dto.Usage{}
		}, state: relaycommon.UsageStateMissingOther, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "zero usage from a Claude upstream to an OpenAI client", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.FinalRequestRelayFormat = types.RelayFormatClaude
			return &dto.Usage{}
		}, state: relaycommon.UsageStateMissingClaudeNonStream, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "Claude cache-only usage", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.RelayFormat, info.FinalRequestRelayFormat, info.RelayMode = types.RelayFormatClaude, types.RelayFormatClaude, relayconstant.RelayModeUnknown
			info.Request = &dto.ClaudeRequest{Model: "observer-neutral"}
			return &dto.Usage{UsageSemantic: "anthropic", PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 500}}
		}, state: relaycommon.UsageStateReported, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "OpenAI stream with cache and reasoning", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			stream(info, (*relaycommon.StreamStatus).MarkCompleted)
			info.Request = &dto.GeneralOpenAIRequest{Model: "observer-neutral", ReasoningEffort: "high", Messages: []dto.Message{{Role: "system", Content: systemText}, {Role: "user", Content: userText}}}
			return &dto.Usage{PromptTokens: 1500, CompletionTokens: 200, TotalTokens: 1700,
				PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 1024}, CompletionTokenDetails: dto.OutputTokenDetails{ReasoningTokens: 64}}
		}, state: relaycommon.UsageStateReported, outcome: relaycommon.UsageOutcomeCompleted,
			check: &relaycommon.TokenCheckInput{Effort: "high", Messages: []relaycommon.TokenCheckMessage{{Role: "system", Text: systemText}, {Role: "user", Text: userText}}}},
		{name: "Responses non-stream zero usage", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.RelayFormat, info.RelayMode = types.RelayFormatOpenAIResponses, relayconstant.RelayModeResponses
			info.Request = &dto.OpenAIResponsesRequest{Model: "observer-neutral"}
			return &dto.Usage{}
		}, state: relaycommon.UsageStateMissingResponsesNonStream, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "failed stream zero usage", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			stream(info, func(status *relaycommon.StreamStatus) { status.MarkFailed("server_error", "", 0) })
			return &dto.Usage{}
		}, state: relaycommon.UsageStateFailed, outcome: relaycommon.UsageOutcomeFailed},
		{name: "locally counted usage", build: func(_ *relaycommon.RelayInfo, ctx *gin.Context) *dto.Usage {
			common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true)
			return &dto.Usage{PromptTokens: 300, CompletionTokens: 40, TotalTokens: 340}
		}, state: relaycommon.UsageStateEstimated, outcome: relaycommon.UsageOutcomeNonStream},
		{name: "prompt filled with the estimate", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.SetEstimatePromptTokens(300)
			return &dto.Usage{PromptTokens: 300, CompletionTokens: 40, TotalTokens: 340}
		}, state: relaycommon.UsageStateReported, outcome: relaycommon.UsageOutcomeNonStream, skip: relaycommon.TokenSkipFillSuspect},
		{name: "eligible OpenAI chat", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.Request = &dto.GeneralOpenAIRequest{Model: "observer-neutral", Messages: []dto.Message{
				{Role: "system", Content: systemText},
				{Role: "user", Content: []any{map[string]any{"type": "text", "text": userText}}},
			}}
			return &dto.Usage{PromptTokens: 31, CompletionTokens: 2, TotalTokens: 33}
		}, state: relaycommon.UsageStateReported, outcome: relaycommon.UsageOutcomeNonStream,
			check: &relaycommon.TokenCheckInput{Messages: []relaycommon.TokenCheckMessage{{Role: "system", Text: systemText}, {Role: "user", Text: userText}}}},
		{name: "tiered fixed price without usage", build: func(info *relaycommon.RelayInfo, _ *gin.Context) *dto.Usage {
			info.SetEstimatePromptTokens(80)
			info.TieredBillingSnapshot = makeSnapshot(`tier("request", fixed(0.01))`, 1, 80, 0)
			return nil
		}, state: relaycommon.UsageStateMissingOther, outcome: relaycommon.UsageOutcomeNonStream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcomes := map[string]relayUsageBillingOutcome{}
			for _, mode := range []struct {
				name     string
				register bool
				enabled  bool
				skip     bool
				panicIn  string
			}{
				{name: "none"},
				{name: "disabled", register: true},
				{name: "rate0", register: true, enabled: true, skip: true},
				{name: "rate1", register: true, enabled: true},
				{name: "panic_sample", register: true, enabled: true, panicIn: "sample"},
				{name: "panic_observe", register: true, enabled: true, panicIn: "observe"},
			} {
				t.Run(mode.name, func(t *testing.T) {
					truncate(t)
					seedUser(t, userID, 1_000_000)
					seedToken(t, tokenID, userID, tokenKey, 1_000_000)
					seedChannel(t, channelID)
					model.CacheQuotaDataLock.Lock()
					model.CacheQuotaData = make(map[string]*model.QuotaData)
					model.CacheQuotaDataLock.Unlock()
					recorder := &relayUsageRecorder{skip: mode.skip, panicIn: mode.panicIn}
					if mode.register {
						useRelayUsageObserver(t, recorder, mode.enabled)
					} else {
						useRelayUsageObserver(t, nil, false)
					}
					info, ctx := newFixture()
					usage := tc.build(info, ctx)
					untouchedInfo, untouchedCtx := newFixture()
					untouchedUsage := tc.build(untouchedInfo, untouchedCtx)

					PostTextConsumeQuota(ctx, info, usage, nil)

					outcomes[mode.name] = collectRelayUsageBillingOutcome(t, ctx, info, usage, userID, tokenID, channelID)
					assert.Equal(t, untouchedUsage, usage, "settlement input usage must not change")
					assert.Equal(t, untouchedInfo.Request, info.Request, "the request DTO must not change, not even a parse cache")
					observed := recorder.take()
					if mode.name != "rate1" {
						assert.Empty(t, observed)
						return
					}
					require.Len(t, observed, 1)
					assert.Equal(t, channelID, observed[0].ChannelID)
					assert.Equal(t, "observer-neutral", observed[0].PublicModel)
					assert.Equal(t, tc.state, observed[0].UsageState)
					assert.Equal(t, tc.outcome, observed[0].Outcome)
					assert.Equal(t, tc.skip, observed[0].TokenSkip)
					assert.Equal(t, tc.check, observed[0].TokenCheck)
				})
			}
			require.Contains(t, outcomes, "none")
			for name, outcome := range outcomes {
				assert.Equal(t, outcomes["none"], outcome, "mode %s changed settlement", name)
			}
		})
	}
}

// buildUsageObservation snapshots only whitelisted text replies, classifies
// usage, outcome and requested reasoning from read-only fields, and copies
// numbers and categories only.
func TestBuildUsageObservation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	start := time.UnixMilli(1_800_000_000_000)
	now := start.Add(1500 * time.Millisecond)
	streamStatus := func(mark func(*relaycommon.StreamStatus), end relaycommon.StreamEndReason) func(*relaycommon.RelayInfo, *gin.Context) {
		return func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.IsStream = true
			info.StreamStatus = relaycommon.NewStreamStatus()
			if mark != nil {
				mark(info.StreamStatus)
			}
			info.StreamStatus.SetEndReason(end, nil)
		}
	}
	incomplete := func(reason string) func(*relaycommon.StreamStatus) {
		return func(status *relaycommon.StreamStatus) { status.MarkIncomplete(reason) }
	}
	rejected := func(reason string) func(*relaycommon.RelayInfo, *gin.Context) {
		return func(_ *relaycommon.RelayInfo, c *gin.Context) {
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, reason)
		}
	}
	request := func(req dto.Request) func(*relaycommon.RelayInfo, *gin.Context) {
		return func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.Request = req
			switch req.(type) {
			case *dto.ClaudeRequest:
				info.RelayFormat, info.RelayMode = types.RelayFormatClaude, relayconstant.RelayModeUnknown
			case *dto.OpenAIResponsesRequest:
				info.RelayFormat, info.RelayMode = types.RelayFormatOpenAIResponses, relayconstant.RelayModeResponses
			case *dto.GeminiChatRequest:
				info.RelayFormat, info.RelayMode = types.RelayFormatGemini, relayconstant.RelayModeGemini
			}
		}
	}
	reasoning := func(value int8) func(*relaycommon.UsageObservation) {
		return func(s *relaycommon.UsageObservation) { s.ReasoningRequested = value }
	}
	format := func(f types.RelayFormat, value int8) func(*relaycommon.UsageObservation) {
		return func(s *relaycommon.UsageObservation) {
			s.ClientFormat, s.FinalFormat, s.ReasoningRequested = f, f, value
			if f == types.RelayFormatClaude {
				s.Semantic = "anthropic"
			}
		}
	}
	outcome := func(value string) func(*relaycommon.UsageObservation) {
		return func(s *relaycommon.UsageObservation) { s.Stream, s.Outcome = true, value }
	}
	estimatedBilling := dto.NewOpenAIChatBillingUsage(&dto.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120})
	estimatedBilling.Estimated = true
	for _, tc := range []struct {
		name        string
		setup       func(*relaycommon.RelayInfo, *gin.Context)
		usage       *dto.Usage
		noUsage     bool
		notObserved bool
		want        func(*relaycommon.UsageObservation)
	}{
		{name: "chat completions"},
		{name: "completions", setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.RelayMode = relayconstant.RelayModeCompletions }},
		{name: "embedding request", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.Request, info.RelayMode = &dto.EmbeddingRequest{Model: "observed-model"}, relayconstant.RelayModeEmbeddings
		}},
		{name: "chat request on another route", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.RelayMode = relayconstant.RelayModeEmbeddings }},
		{name: "responses compaction", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.Request, info.RelayMode = &dto.OpenAIResponsesCompactionRequest{Model: "observed-model"}, relayconstant.RelayModeResponsesCompact
		}},
		{name: "responses request on another route", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.Request, info.RelayMode = &dto.OpenAIResponsesRequest{Model: "observed-model"}, relayconstant.RelayModeResponsesCompact
		}},
		{name: "no request", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.Request = nil }},
		{name: "channel test", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.IsChannelTest = true }},
		{name: "reserved image quantity", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.ImageRequestCount = 2 }},
		{name: "settled image quantity", notObserved: true, setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.BillingImageCount = common.GetPointer(1) }},

		{name: "missing usage on a Claude stream", setup: func(info *relaycommon.RelayInfo, c *gin.Context) {
			info.FinalRequestRelayFormat = types.RelayFormatClaude
			info.IsStream = true
		}, noUsage: true, want: func(s *relaycommon.UsageObservation) {
			s.FinalFormat, s.Stream, s.Outcome, s.Semantic = types.RelayFormatClaude, true, relaycommon.UsageOutcomeUnknown, "anthropic"
			s.UsageState, s.PromptTokens, s.CompletionTokens = relaycommon.UsageStateMissingOther, 0, 0
		}},
		{name: "estimated billing usage", usage: &dto.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, BillingUsage: estimatedBilling},
			want: func(s *relaycommon.UsageObservation) { s.UsageState = relaycommon.UsageStateEstimated }},
		{name: "cache write only usage", usage: &dto.Usage{PromptTokensDetails: dto.InputTokenDetails{CacheWriteTokens: 300}}, want: func(s *relaycommon.UsageObservation) {
			s.PromptTokens, s.CompletionTokens, s.CacheCreateTokens = 0, 0, 300
		}},
		{name: "Responses input cache only usage", usage: &dto.Usage{InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 64}}, want: func(s *relaycommon.UsageObservation) {
			s.PromptTokens, s.CompletionTokens = 0, 0
		}},
		{name: "token details", usage: &dto.Usage{PromptTokens: 100, CompletionTokens: 20, PromptCacheHitTokens: 40,
			ClaudeCacheCreation5mTokens: 10, ClaudeCacheCreation1hTokens: 20, PromptTokensDetails: dto.InputTokenDetails{CachedCreationTokens: 25},
			CompletionTokenDetails: dto.OutputTokenDetails{ReasoningTokens: 12}}, want: func(s *relaycommon.UsageObservation) {
			s.CacheReadTokens, s.CacheCreateTokens, s.ReasoningTokens = 40, 30, 12
		}},
		{name: "cached tokens win over the hit count", usage: &dto.Usage{PromptTokens: 100, CompletionTokens: 20, PromptCacheHitTokens: 40,
			PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 40}}, want: func(s *relaycommon.UsageObservation) { s.CacheReadTokens = 40 }},
		{name: "request id class", setup: func(_ *relaycommon.RelayInfo, c *gin.Context) {
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestIDClass, "request-id:req_:b62:29")
		}, want: func(s *relaycommon.UsageObservation) { s.RequestIDClass = "request-id:req_:b62:29" }},

		{name: "content filter", setup: rejected("openai_finish_reason=content_filter"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedContentFilter }},
		{name: "refusal from an openai upstream", setup: rejected("openai_finish_reason=refusal"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedRefusal }},
		{name: "zhipu safety check", setup: rejected("openai_finish_reason=sensitive"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedContentFilter }},
		{name: "gemini content filter", setup: rejected("gemini_finish_reason=SAFETY"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedContentFilter }},
		{name: "refusal", setup: rejected("claude_stop_reason=refusal"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedRefusal }},
		{name: "blocked", setup: rejected("gemini_block_reason=SAFETY"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedBlocked }},
		{name: "other rejection", setup: rejected("gemini_empty_candidates"), want: func(s *relaycommon.UsageObservation) { s.Outcome = relaycommon.UsageOutcomeRejectedOther }},
		{name: "stream without status", setup: func(info *relaycommon.RelayInfo, _ *gin.Context) { info.IsStream = true }, want: outcome(relaycommon.UsageOutcomeUnknown)},
		{name: "completed stream timing", setup: func(info *relaycommon.RelayInfo, c *gin.Context) {
			streamStatus((*relaycommon.StreamStatus).MarkCompleted, relaycommon.StreamEndReasonDone)(info, c)
			info.FirstResponseTime = start.Add(200 * time.Millisecond)
		}, want: func(s *relaycommon.UsageObservation) {
			s.Stream, s.Outcome, s.TTFTMillis, s.GenMillis = true, relaycommon.UsageOutcomeCompleted, 200, 1300
		}},
		{name: "incomplete at the output limit", setup: streamStatus(incomplete("max_output_tokens"), relaycommon.StreamEndReasonDone), want: outcome("incomplete:max_output_tokens")},
		{name: "incomplete with an unsafe reason", setup: streamStatus(incomplete("Content-Filter"), relaycommon.StreamEndReasonDone), want: outcome("incomplete:other")},
		{name: "incomplete with a long reason", setup: streamStatus(incomplete(strings.Repeat("a", 25)), relaycommon.StreamEndReasonDone), want: outcome("incomplete:other")},
		{name: "incomplete without a reason", setup: streamStatus(incomplete(""), relaycommon.StreamEndReasonDone), want: outcome("incomplete:other")},
		{name: "failed stream", setup: streamStatus(func(status *relaycommon.StreamStatus) { status.MarkFailed("", "", 500) }, relaycommon.StreamEndReasonDone),
			want: func(s *relaycommon.UsageObservation) {
				s.Stream, s.Outcome, s.UsageState = true, relaycommon.UsageOutcomeFailed, relaycommon.UsageStateFailed
			}},
		{name: "cancelled stream", setup: streamStatus((*relaycommon.StreamStatus).MarkCancelled, relaycommon.StreamEndReasonDone), want: outcome(relaycommon.UsageOutcomeCancelled)},
		{name: "stream done", setup: streamStatus(nil, relaycommon.StreamEndReasonDone), want: outcome(relaycommon.UsageOutcomeEnded)},
		{name: "stream eof", setup: streamStatus(nil, relaycommon.StreamEndReasonEOF), want: outcome(relaycommon.UsageOutcomeEnded)},
		{name: "stream handler stop", setup: streamStatus(nil, relaycommon.StreamEndReasonHandlerStop), want: outcome(relaycommon.UsageOutcomeEnded)},
		{name: "client gone", setup: streamStatus(nil, relaycommon.StreamEndReasonClientGone), want: outcome(relaycommon.UsageOutcomeClientGone)},
		{name: "ping failure", setup: streamStatus(nil, relaycommon.StreamEndReasonPingFail), want: outcome(relaycommon.UsageOutcomeClientGone)},
		{name: "timeout", setup: streamStatus(nil, relaycommon.StreamEndReasonTimeout), want: outcome(relaycommon.UsageOutcomeInterrupted)},
		{name: "scanner error", setup: streamStatus(nil, relaycommon.StreamEndReasonScannerErr), want: outcome(relaycommon.UsageOutcomeInterrupted)},
		{name: "stream panic", setup: streamStatus(nil, relaycommon.StreamEndReasonPanic), want: outcome(relaycommon.UsageOutcomeInterrupted)},
		{name: "stream without end", setup: streamStatus(nil, relaycommon.StreamEndReasonNone), want: outcome(relaycommon.UsageOutcomeUnknown)},

		{name: "chat effort from relay info wins", setup: func(info *relaycommon.RelayInfo, _ *gin.Context) {
			info.ReasoningEffort = "high"
			info.Request = &dto.GeneralOpenAIRequest{Model: "observed-model", ReasoningEffort: "none"}
		}, want: reasoning(relaycommon.ReasoningRequestedYes)},
		{name: "chat effort minimal", setup: request(&dto.GeneralOpenAIRequest{ReasoningEffort: "minimal"}), want: reasoning(relaycommon.ReasoningRequestedNo)},
		{name: "chat effort none", setup: request(&dto.GeneralOpenAIRequest{ReasoningEffort: "none"}), want: reasoning(relaycommon.ReasoningRequestedNo)},
		{name: "responses without reasoning", setup: request(&dto.OpenAIResponsesRequest{}), want: format(types.RelayFormatOpenAIResponses, relaycommon.ReasoningRequestedUnknown)},
		{name: "responses without effort", setup: request(&dto.OpenAIResponsesRequest{Reasoning: &dto.Reasoning{Summary: "auto"}}), want: format(types.RelayFormatOpenAIResponses, relaycommon.ReasoningRequestedUnknown)},
		{name: "responses effort none", setup: request(&dto.OpenAIResponsesRequest{Reasoning: &dto.Reasoning{Effort: "none"}}), want: format(types.RelayFormatOpenAIResponses, relaycommon.ReasoningRequestedNo)},
		{name: "responses effort xhigh", setup: request(&dto.OpenAIResponsesRequest{Reasoning: &dto.Reasoning{Effort: "xhigh"}}), want: format(types.RelayFormatOpenAIResponses, relaycommon.ReasoningRequestedYes)},
		{name: "claude without thinking", setup: request(&dto.ClaudeRequest{}), want: format(types.RelayFormatClaude, relaycommon.ReasoningRequestedNo)},
		{name: "claude thinking disabled", setup: request(&dto.ClaudeRequest{Thinking: &dto.Thinking{Type: "disabled"}}), want: format(types.RelayFormatClaude, relaycommon.ReasoningRequestedNo)},
		{name: "claude thinking enabled", setup: request(&dto.ClaudeRequest{Thinking: &dto.Thinking{Type: "enabled", BudgetTokens: common.GetPointer(2048)}}), want: format(types.RelayFormatClaude, relaycommon.ReasoningRequestedYes)},
		{name: "claude thinking adaptive", setup: request(&dto.ClaudeRequest{Thinking: &dto.Thinking{Type: "adaptive"}}), want: format(types.RelayFormatClaude, relaycommon.ReasoningRequestedYes)},
		{name: "claude thinking of an unknown type", setup: request(&dto.ClaudeRequest{Thinking: &dto.Thinking{Type: "auto"}}), want: format(types.RelayFormatClaude, relaycommon.ReasoningRequestedUnknown)},
		{name: "gemini without thinking config", setup: request(&dto.GeminiChatRequest{}), want: format(types.RelayFormatGemini, relaycommon.ReasoningRequestedUnknown)},
		{name: "gemini thinking budget 0", setup: request(&dto.GeminiChatRequest{GenerationConfig: dto.GeminiChatGenerationConfig{ThinkingConfig: &dto.GeminiThinkingConfig{ThinkingBudget: common.GetPointer(0)}}}),
			want: format(types.RelayFormatGemini, relaycommon.ReasoningRequestedNo)},
		{name: "gemini thinking level minimal", setup: request(&dto.GeminiChatRequest{GenerationConfig: dto.GeminiChatGenerationConfig{ThinkingConfig: &dto.GeminiThinkingConfig{ThinkingLevel: "minimal"}}}),
			want: format(types.RelayFormatGemini, relaycommon.ReasoningRequestedNo)},
		{name: "gemini thinking budget", setup: request(&dto.GeminiChatRequest{GenerationConfig: dto.GeminiChatGenerationConfig{ThinkingConfig: &dto.GeminiThinkingConfig{ThinkingBudget: common.GetPointer(1024)}}}),
			want: format(types.RelayFormatGemini, relaycommon.ReasoningRequestedYes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{
				OriginModelName: "observed-model", StartTime: start, FirstResponseTime: start.Add(-time.Second), RetryIndex: 1,
				RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeChatCompletions,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 9},
				Request:     &dto.GeneralOpenAIRequest{Model: "observed-model"},
			}
			if tc.setup != nil {
				tc.setup(info, c)
			}
			usage := tc.usage
			if usage == nil && !tc.noUsage {
				usage = &dto.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}
			}

			s, ok := buildUsageObservation(c, info, usage, effectiveBillingUsage(usage), false, now)

			if tc.notObserved {
				assert.False(t, ok)
				return
			}
			require.True(t, ok)
			want := relaycommon.UsageObservation{
				EndUnixMilli: now.UnixMilli(), ChannelID: 9, PublicModel: "observed-model",
				ClientFormat: types.RelayFormatOpenAI, FinalFormat: types.RelayFormatOpenAI, RetryIndex: 1,
				TTFTMillis: -1, GenMillis: -1, TotalMillis: 1500,
				UsageState: relaycommon.UsageStateReported, Semantic: "openai", PromptTokens: 100, CompletionTokens: 20,
				Outcome: relaycommon.UsageOutcomeNonStream, ReasoningRequested: relaycommon.ReasoningRequestedUnknown,
			}
			if tc.want != nil {
				tc.want(&want)
			}
			assert.Equal(t, want, s)
		})
	}
}

// Only an OpenAI pure-text chat whose upstream prompt the token framing can
// model gets its texts copied; every other sampled reply of a framed model
// names the reason. The copy never changes the request DTO.
func TestRelayUsageTokenCheckEligibility(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const systemText, userText = "You answer in one word.", "Name a prime number."
	globalSettings := model_setting.GetGlobalSettings()
	previousPassThrough := globalSettings.PassThroughRequestEnabled
	t.Cleanup(func() { globalSettings.PassThroughRequestEnabled = previousPassThrough })
	plain := []relaycommon.TokenCheckMessage{{Role: "system", Text: systemText}, {Role: "user", Text: userText}}
	type fixture struct {
		info  *relaycommon.RelayInfo
		req   *dto.GeneralOpenAIRequest
		ctx   *gin.Context
		usage *dto.Usage
		want  bool // wantTexts from Sample
	}
	message := func(f *fixture) *dto.Message { return &f.req.Messages[len(f.req.Messages)-1] }
	for _, tc := range []struct {
		name   string
		setup  func(*fixture)
		skip   string
		check  *relaycommon.TokenCheckInput
		global bool // PassThroughRequestEnabled
	}{
		{name: "string contents", check: &relaycommon.TokenCheckInput{Messages: plain}},
		{name: "one text part", setup: func(f *fixture) { message(f).Content = []any{map[string]any{"type": "text", "text": userText}} },
			check: &relaycommon.TokenCheckInput{Messages: plain}},
		{name: "one media text part", setup: func(f *fixture) { message(f).Content = []dto.MediaContent{{Type: dto.ContentTypeText, Text: userText}} },
			check: &relaycommon.TokenCheckInput{Messages: plain}},
		{name: "developer and assistant turns", setup: func(f *fixture) {
			f.req.Messages = []dto.Message{{Role: "developer", Content: systemText}, {Role: "user", Content: userText}, {Role: "assistant", Content: "7"}, {Role: "user", Content: userText}}
		}, check: &relaycommon.TokenCheckInput{Messages: []relaycommon.TokenCheckMessage{{Role: "developer", Text: systemText}, {Role: "user", Text: userText}, {Role: "assistant", Text: "7"}, {Role: "user", Text: userText}}}},
		{name: "request effort", setup: func(f *fixture) { f.req.ReasoningEffort = "low" }, check: &relaycommon.TokenCheckInput{Effort: "low", Messages: plain}},
		{name: "relay info effort wins", setup: func(f *fixture) { f.req.ReasoningEffort, f.info.ReasoningEffort = "low", "high" },
			check: &relaycommon.TokenCheckInput{Effort: "high", Messages: plain}},
		{name: "plain text modality and response format", setup: func(f *fixture) {
			f.req.Modalities, f.req.ResponseFormat = []byte(`["text"]`), &dto.ResponseFormat{Type: "text"}
		}, check: &relaycommon.TokenCheckInput{Messages: plain}},
		{name: "explicit null tool calls", setup: func(f *fixture) { message(f).ToolCalls = []byte(`null`) }, check: &relaycommon.TokenCheckInput{Messages: plain}},
		{name: "text at the size limit", setup: func(f *fixture) {
			f.req.Messages = []dto.Message{{Role: "user", Content: strings.Repeat("x", relaycommon.TokenCheckMaxTextBytes)}}
		}, check: &relaycommon.TokenCheckInput{Messages: []relaycommon.TokenCheckMessage{{Role: "user", Text: strings.Repeat("x", relaycommon.TokenCheckMaxTextBytes)}}}},

		{name: "no framing", setup: func(f *fixture) { f.want = false }},
		{name: "estimated usage", setup: func(f *fixture) { common.SetContextKey(f.ctx, constant.ContextKeyLocalCountTokens, true) }},
		{name: "zero prompt", setup: func(f *fixture) { f.usage.PromptTokens = 0 }},
		{name: "prompt equals the estimate", setup: func(f *fixture) { f.info.SetEstimatePromptTokens(f.usage.PromptTokens) }, skip: relaycommon.TokenSkipFillSuspect},

		{name: "claude client", setup: func(f *fixture) {
			f.info.RelayFormat, f.info.RelayMode, f.info.Request = types.RelayFormatClaude, relayconstant.RelayModeUnknown, &dto.ClaudeRequest{}
		}, skip: relaycommon.TokenSkipNotOpenAIChat},
		{name: "completions", setup: func(f *fixture) { f.info.RelayMode = relayconstant.RelayModeCompletions }, skip: relaycommon.TokenSkipNotOpenAIChat},
		{name: "claude upstream", setup: func(f *fixture) { f.info.FinalRequestRelayFormat = types.RelayFormatClaude }, skip: relaycommon.TokenSkipNotOpenAIChat},
		{name: "chat via responses", setup: func(f *fixture) {
			f.info.RequestConversionChain = []types.RelayFormat{types.RelayFormatOpenAIResponses, types.RelayFormatOpenAI}
		}, skip: relaycommon.TokenSkipNotOpenAIChat},
		{name: "channel pass-through", setup: func(f *fixture) { f.info.ChannelSetting.PassThroughBodyEnabled = true }, skip: relaycommon.TokenSkipPassthrough},
		{name: "global pass-through", global: true, skip: relaycommon.TokenSkipPassthrough},
		{name: "channel system prompt", setup: func(f *fixture) { f.info.ChannelSetting.SystemPrompt = "Be brief." }, skip: relaycommon.TokenSkipPromptRewritten},
		{name: "param override", setup: func(f *fixture) { f.info.ParamOverride = map[string]any{"temperature": 0} }, skip: relaycommon.TokenSkipPromptRewritten},
		{name: "request plugin", setup: func(f *fixture) { f.info.RequestPluginSteps = []relaycommon.RequestPluginStep{{Name: "rewrite"}} }, skip: relaycommon.TokenSkipPromptRewritten},

		{name: "tools", setup: func(f *fixture) { f.req.Tools = []dto.ToolCallRequest{{Type: "function"}} }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "tool choice", setup: func(f *fixture) { f.req.ToolChoice = "none" }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "functions", setup: func(f *fixture) { f.req.Functions = []byte(`[]`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "function call", setup: func(f *fixture) { f.req.FunctionCall = []byte(`"none"`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "audio", setup: func(f *fixture) { f.req.Audio = []byte(`{"voice":"alloy"}`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "prediction", setup: func(f *fixture) { f.req.Prediction = []byte(`{"type":"content","content":"x"}`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "web search options", setup: func(f *fixture) { f.req.WebSearchOptions = &dto.WebSearchOptions{} }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "web search", setup: func(f *fixture) { f.req.WebSearch = []byte(`{"enable":true}`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "audio modality", setup: func(f *fixture) { f.req.Modalities = []byte(`["text","audio"]`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "json response format", setup: func(f *fixture) { f.req.ResponseFormat = &dto.ResponseFormat{Type: "json_object"} }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "no messages", setup: func(f *fixture) { f.req.Messages = nil }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "tool message", setup: func(f *fixture) { message(f).Role = "tool" }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "named participant", setup: func(f *fixture) { message(f).Name = common.GetPointer("alice") }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "assistant tool calls", setup: func(f *fixture) { message(f).ToolCalls = []byte(`[{"id":"call_1"}]`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "tool call id", setup: func(f *fixture) { message(f).ToolCallId = "call_1" }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "message tools", setup: func(f *fixture) { message(f).Tools = []byte(`[]`) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "reasoning content", setup: func(f *fixture) { message(f).ReasoningContent = common.GetPointer("thought") }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "reasoning", setup: func(f *fixture) { message(f).Reasoning = common.GetPointer("thought") }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "prefix", setup: func(f *fixture) { message(f).Prefix = common.GetPointer(true) }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "two text parts", setup: func(f *fixture) {
			message(f).Content = []any{map[string]any{"type": "text", "text": "a"}, map[string]any{"type": "text", "text": "b"}}
		}, skip: relaycommon.TokenSkipNotPlainText},
		{name: "text part with cache control", setup: func(f *fixture) {
			message(f).Content = []any{map[string]any{"type": "text", "text": userText, "cache_control": map[string]any{"type": "ephemeral"}}}
		}, skip: relaycommon.TokenSkipNotPlainText},
		{name: "image part", setup: func(f *fixture) {
			message(f).Content = []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}}
		}, skip: relaycommon.TokenSkipNotPlainText},
		{name: "media image part", setup: func(f *fixture) {
			message(f).Content = []dto.MediaContent{{Type: dto.ContentTypeText, Text: userText, ImageUrl: "https://example.com/a.png"}}
		}, skip: relaycommon.TokenSkipNotPlainText},
		{name: "empty text", setup: func(f *fixture) { message(f).Content = "" }, skip: relaycommon.TokenSkipNotPlainText},
		{name: "text over the size limit", setup: func(f *fixture) {
			f.req.Messages = []dto.Message{{Role: "system", Content: "s"}, {Role: "user", Content: strings.Repeat("x", relaycommon.TokenCheckMaxTextBytes)}}
		}, skip: relaycommon.TokenSkipTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			globalSettings.PassThroughRequestEnabled = tc.global
			newFixture := func() *fixture {
				ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
				req := &dto.GeneralOpenAIRequest{Model: "framed-model", Messages: []dto.Message{{Role: "system", Content: systemText}, {Role: "user", Content: userText}}}
				f := &fixture{
					info: &relaycommon.RelayInfo{
						OriginModelName: "framed-model", StartTime: time.UnixMilli(1_800_000_000_000),
						RelayFormat: types.RelayFormatOpenAI, RelayMode: relayconstant.RelayModeChatCompletions,
						ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 3}, Request: req,
					},
					req: req, ctx: ctx, usage: &dto.Usage{PromptTokens: 31, CompletionTokens: 2, TotalTokens: 33}, want: true,
				}
				if tc.setup != nil {
					tc.setup(f)
				}
				return f
			}
			f, untouched := newFixture(), newFixture()

			s, ok := buildUsageObservation(f.ctx, f.info, f.usage, f.usage, f.want, time.UnixMilli(1_800_000_001_000))

			require.True(t, ok)
			assert.Equal(t, tc.skip, s.TokenSkip)
			assert.Equal(t, tc.check, s.TokenCheck)
			assert.Equal(t, untouched.info.Request, f.info.Request, "the request DTO must not change, not even a parse cache")
			if s.TokenCheck == nil {
				return
			}
			if text, ok := f.req.Messages[0].Content.(string); ok {
				assert.NotSame(t, unsafe.StringData(text), unsafe.StringData(s.TokenCheck.Messages[0].Text), "texts are cloned off the request buffer")
			}
			for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
				printed := fmt.Sprintf(verb, s)
				for _, m := range s.TokenCheck.Messages {
					assert.NotContains(t, printed, m.Text, "verb %s", verb)
				}
			}
		})
	}
}
