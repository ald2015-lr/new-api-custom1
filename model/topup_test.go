package model

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// Manual completion credits the same quota as each provider's own callback:
// Creem stores raw quota in Amount, Stripe credits Money, others credit Amount units.
func TestManualCompleteTopUpCreditsProviderQuota(t *testing.T) {
	truncateTables(t)
	previousQuotaPerUnit := common.QuotaPerUnit
	common.QuotaPerUnit = 500000
	t.Cleanup(func() { common.QuotaPerUnit = previousQuotaPerUnit })

	cases := []struct {
		name      string
		userId    int
		topUp     TopUp
		wantQuota int
	}{
		{
			name:      "creem amount is raw quota",
			userId:    901,
			topUp:     TopUp{Amount: 500000, Money: 1, PaymentMethod: PaymentMethodCreem, PaymentProvider: PaymentProviderCreem},
			wantQuota: 500000,
		},
		{
			name:      "legacy creem row without provider",
			userId:    902,
			topUp:     TopUp{Amount: 250000, Money: 0.5, PaymentMethod: PaymentMethodCreem},
			wantQuota: 250000,
		},
		{
			name:      "stripe credits money",
			userId:    903,
			topUp:     TopUp{Amount: 10, Money: 12, PaymentMethod: PaymentMethodStripe},
			wantQuota: 12 * 500000,
		},
		{
			name:      "epay credits amount units",
			userId:    904,
			topUp:     TopUp{Amount: 50, Money: 365, PaymentMethod: "alipay", PaymentProvider: PaymentProviderEpay},
			wantQuota: 50 * 500000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, DB.Create(&User{Id: tc.userId, Username: tc.name[:6] + common.GetRandomString(6), Status: common.UserStatusEnabled, AffCode: common.GetRandomString(8)}).Error)
			topUp := tc.topUp
			topUp.UserId = tc.userId
			topUp.TradeNo = "manual-" + common.GetRandomString(10)
			topUp.Status = common.TopUpStatusPending
			require.NoError(t, DB.Create(&topUp).Error)

			require.NoError(t, ManualCompleteTopUp(topUp.TradeNo, "127.0.0.1"))
			quota, err := GetUserQuota(tc.userId, true)
			require.NoError(t, err)
			assert.Equal(t, tc.wantQuota, quota)

			// Completing again is a no-op: no second credit and no log for user 0.
			require.NoError(t, ManualCompleteTopUp(topUp.TradeNo, "127.0.0.1"))
			quota, err = GetUserQuota(tc.userId, true)
			require.NoError(t, err)
			assert.Equal(t, tc.wantQuota, quota)
			var orphanLogs int64
			require.NoError(t, DB.Model(&Log{}).Where("user_id = ?", 0).Count(&orphanLogs).Error)
			assert.Zero(t, orphanLogs)
		})
	}
}

// settleTopUpForTest completes a pending order through one settlement path.
type settleTopUpForTest func(tradeNo string) error

var (
	settleByEpay = func(tradeNo string) error {
		_, err := RechargeEpay(tradeNo, "", "127.0.0.1")
		return err
	}
	settleByStripe       = func(tradeNo string) error { return Recharge(tradeNo, "", "127.0.0.1") }
	settleByWaffo        = func(tradeNo string) error { return RechargeWaffo(tradeNo, "127.0.0.1") }
	settleByWaffoPancake = func(tradeNo string) error { return RechargeWaffoPancake(tradeNo) }
	settleByAdmin        = func(tradeNo string) error { return ManualCompleteTopUp(tradeNo, "127.0.0.1") }
)

func createTopUpPromotionUser(t *testing.T, userId int) {
	t.Helper()
	require.NoError(t, DB.Create(&User{Id: userId, Username: "promo" + common.GetRandomString(8), Status: common.UserStatusEnabled, AffCode: common.GetRandomString(8)}).Error)
}

// createTopUpPromotionOrder stores an order of the given provider (epay
// unless set) with a promotion snapshot and returns it.
func createTopUpPromotionOrder(t *testing.T, userId int, order TopUp, applied *operation_setting.AppliedTopUpPromotion) *TopUp {
	t.Helper()
	order.UserId = userId
	order.TradeNo = "promo-" + common.GetRandomString(12)
	if order.Status == "" {
		order.Status = common.TopUpStatusPending
	}
	if order.PaymentProvider == "" {
		order.PaymentProvider = PaymentProviderEpay
		order.PaymentMethod = "alipay"
	}
	order.SetPromotion(applied)
	require.NoError(t, DB.Create(&order).Error)
	return &order
}

func bonusOffer(id string, bonusQuota int, oncePerUser bool, newUsersOnly bool) *operation_setting.AppliedTopUpPromotion {
	return &operation_setting.AppliedTopUpPromotion{
		ActivityId: "aaaaaaaaaaaaaaaa", ActivityName: "Double 12", BonusQuota: bonusQuota,
		Offer: operation_setting.TopUpPromotionOffer{Id: id, Kind: operation_setting.TopUpPromotionKindBonus, MinAmount: 1, Bonus: 1, OncePerUser: oncePerUser, NewUsersOnly: newUsersOnly},
	}
}

func discountOffer(id string, rateBp int, oncePerUser bool, newUsersOnly bool) *operation_setting.AppliedTopUpPromotion {
	return &operation_setting.AppliedTopUpPromotion{
		ActivityId: "aaaaaaaaaaaaaaaa", ActivityName: "First top-up", RateBp: rateBp,
		Offer: operation_setting.TopUpPromotionOffer{Id: id, Kind: operation_setting.TopUpPromotionKindDiscount, MinAmount: 1, Rate: float64(rateBp) / 10000, OncePerUser: oncePerUser, NewUsersOnly: newUsersOnly},
	}
}

func setTopUpPromotionTestQuota(t *testing.T, quotaPerUnit float64) {
	t.Helper()
	previousQuotaPerUnit := common.QuotaPerUnit
	previousDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	common.QuotaPerUnit = quotaPerUnit
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	t.Cleanup(func() {
		common.QuotaPerUnit = previousQuotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = previousDisplayType
	})
}

// Each settlement path credits the order's snapshot: base + bonus for an
// applied bonus, the base for an applied discount, and the fallbacks when
// the offer is no longer available. Only a top-up with an amount makes a
// user non-new; a subscription mirror row does not.
func TestTopUpPromotionSettlement(t *testing.T) {
	cases := []struct {
		name         string
		quotaPerUnit float64
		earlier      []TopUp
		order        TopUp
		offer        *operation_setting.AppliedTopUpPromotion
		settle       settleTopUpForTest
		wantQuota    int
		wantStatus   string
		wantLogPart  string
	}{
		{
			name:  "epay bonus applied",
			order: TopUp{Amount: 10, Money: 73}, offer: bonusOffer("b000000000000001", 500000, false, false), settle: settleByEpay,
			wantQuota: 5_500_000, wantStatus: TopUpPromotionStatusApplied, wantLogPart: "Promotion Double 12: includes a bonus of ＄1.000000",
		},
		{
			name:  "waffo discount applied credits the regular amount",
			order: TopUp{Amount: 10, Money: 8, PaymentProvider: PaymentProviderWaffo, PaymentMethod: PaymentMethodWaffo}, offer: discountOffer("d000000000000001", 8000, false, true), settle: settleByWaffo,
			wantQuota: 5_000_000, wantStatus: TopUpPromotionStatusApplied, wantLogPart: "Promotion First top-up: 20% off",
		},
		{
			name:    "subscription mirror does not make the user non-new",
			earlier: []TopUp{{Amount: 0, Money: 9.9, PaymentMethod: "alipay", Status: common.TopUpStatusSuccess}},
			order:   TopUp{Amount: 10, Money: 10, PaymentProvider: PaymentProviderWaffoPancake, PaymentMethod: PaymentMethodWaffoPancake}, offer: bonusOffer("b000000000000002", 500000, false, true), settle: settleByWaffoPancake,
			wantQuota: 5_500_000, wantStatus: TopUpPromotionStatusApplied, wantLogPart: "Promotion Double 12: includes a bonus of ＄1.000000",
		},
		{
			name:    "new-users-only bonus after another success credits the base",
			earlier: []TopUp{{Amount: 5, Money: 36.5, PaymentProvider: PaymentProviderEpay, PaymentMethod: "alipay", Status: common.TopUpStatusSuccess}},
			order:   TopUp{Amount: 10, Money: 10, PaymentProvider: PaymentProviderStripe, PaymentMethod: PaymentMethodStripe}, offer: bonusOffer("b000000000000003", 500000, false, true), settle: settleByStripe,
			wantQuota: 5_000_000, wantStatus: TopUpPromotionStatusForfeitedNotNew, wantLogPart: "Promotion Double 12 not applied: the account already had a successful top-up, so no bonus was added",
		},
		{
			name:         "forfeited discount credits what the money buys, floored",
			quotaPerUnit: 7,
			earlier:      []TopUp{{Amount: 5, Money: 36.5, PaymentProvider: PaymentProviderEpay, PaymentMethod: "alipay", Status: common.TopUpStatusSuccess}},
			order:        TopUp{Amount: 1, Money: 5.84}, offer: discountOffer("d000000000000002", 8000, false, true), settle: settleByEpay,
			wantQuota: 5, wantStatus: TopUpPromotionStatusForfeitedNotNew, wantLogPart: "Promotion First top-up not applied: the account already had a successful top-up, so the payment was credited at the regular price",
		},
		{
			name:         "forfeited discount credits at least 1",
			quotaPerUnit: 1,
			earlier:      []TopUp{{Amount: 5, Money: 5, PaymentProvider: PaymentProviderEpay, PaymentMethod: "alipay", Status: common.TopUpStatusSuccess}},
			order:        TopUp{Amount: 1, Money: 0.5}, offer: discountOffer("d000000000000003", 5000, false, true), settle: settleByAdmin,
			wantQuota: 1, wantStatus: TopUpPromotionStatusForfeitedNotNew,
		},
		{
			name:  "manual completion applies the snapshot",
			order: TopUp{Amount: 20, Money: 146}, offer: bonusOffer("b000000000000004", 2_500_000, true, false), settle: settleByAdmin,
			wantQuota: 12_500_000, wantStatus: TopUpPromotionStatusApplied, wantLogPart: "Promotion Double 12: includes a bonus of ＄5.000000",
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			truncateTables(t)
			quotaPerUnit := tc.quotaPerUnit
			if quotaPerUnit == 0 {
				quotaPerUnit = 500000
			}
			setTopUpPromotionTestQuota(t, quotaPerUnit)
			userId := 9100 + i
			createTopUpPromotionUser(t, userId)
			for _, earlier := range tc.earlier {
				createTopUpPromotionOrder(t, userId, earlier, nil)
			}
			order := createTopUpPromotionOrder(t, userId, tc.order, tc.offer)
			require.NoError(t, tc.settle(order.TradeNo))

			quota, err := GetUserQuota(userId, true)
			require.NoError(t, err)
			assert.Equal(t, tc.wantQuota, quota)
			stored, err := GetTopUpByTradeNo(order.TradeNo)
			require.NoError(t, err)
			assert.Equal(t, common.TopUpStatusSuccess, stored.Status)
			assert.Equal(t, tc.wantStatus, stored.PromotionStatus)
			if tc.wantLogPart != "" {
				var log Log
				require.NoError(t, DB.Where("user_id = ? AND type = ?", userId, LogTypeTopup).Take(&log).Error)
				assert.True(t, strings.HasSuffix(log.Content, ", "+tc.wantLogPart), log.Content)
			}
		})
	}
}

// A snapshot that cannot be credited fails settlement and leaves the order
// pending.
func TestTopUpPromotionInvalidSnapshotStaysPending(t *testing.T) {
	truncateTables(t)
	setTopUpPromotionTestQuota(t, 500000)
	createTopUpPromotionUser(t, 9201)
	order := createTopUpPromotionOrder(t, 9201, TopUp{Amount: 10, Money: 73}, bonusOffer("b000000000000005", 0, false, false))

	_, err := RechargeEpay(order.TradeNo, "", "127.0.0.1")
	require.ErrorIs(t, err, ErrInvalidTopUpQuota)
	stored, err := GetTopUpByTradeNo(order.TradeNo)
	require.NoError(t, err)
	assert.Equal(t, common.TopUpStatusPending, stored.Status)
	assert.Equal(t, TopUpPromotionStatusPending, stored.PromotionStatus)
	quota, err := GetUserQuota(9201, true)
	require.NoError(t, err)
	assert.Zero(t, quota)
}

// Two pending orders of a once-per-user offer: the first to settle gets the
// bonus, the second the base only. Cumulative recharge counts both bases and
// never the bonus, and the user's history marks the offer used.
func TestOncePerUserPromotionAppliesOnce(t *testing.T) {
	truncateTables(t)
	setTopUpPromotionTestQuota(t, 500000)
	const userId = 9301
	createTopUpPromotionUser(t, userId)
	offer := bonusOffer("b000000000000006", 5_000_000, true, false)
	first := createTopUpPromotionOrder(t, userId, TopUp{Amount: 100, Money: 730}, offer)
	second := createTopUpPromotionOrder(t, userId, TopUp{Amount: 100, Money: 730}, offer)

	history, err := GetTopUpPromotionHistory(userId)
	require.NoError(t, err)
	assert.Empty(t, history.UsedOfferIds, "pending orders are no usage")
	assert.False(t, history.HasSuccessfulTopUp)

	require.NoError(t, settleByEpay(second.TradeNo))
	require.NoError(t, settleByEpay(first.TradeNo))

	quota, err := GetUserQuota(userId, true)
	require.NoError(t, err)
	assert.Equal(t, 2*50_000_000+5_000_000, quota)
	for tradeNo, status := range map[string]string{second.TradeNo: TopUpPromotionStatusApplied, first.TradeNo: TopUpPromotionStatusForfeitedUsed} {
		stored, err := GetTopUpByTradeNo(tradeNo)
		require.NoError(t, err)
		assert.Equal(t, status, stored.PromotionStatus)
	}

	history, err = GetTopUpPromotionHistory(userId)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"b000000000000006": true}, history.UsedOfferIds)
	assert.True(t, history.HasSuccessfulTopUp)

	recharge, err := GetUsersRechargeQuota([]int{userId})
	require.NoError(t, err)
	assert.Equal(t, int64(2*50_000_000), recharge[userId])
	total, err := GetUserTopupTotal(userId, false)
	require.NoError(t, err)
	assert.Equal(t, "200", total.String())
	var qualifying int64
	require.NoError(t, qualifyingTopUps().Where("user_id = ?", userId).Count(&qualifying).Error)
	assert.Equal(t, int64(2), qualifying)
}

// The top-up list JSON of an order without a promotion is unchanged.
func TestTopUpJSONOmitsEmptyPromotion(t *testing.T) {
	data, err := common.Marshal(TopUp{Id: 1, UserId: 2, Amount: 10, Money: 7.3, TradeNo: "t", Status: common.TopUpStatusSuccess})
	require.NoError(t, err)
	assert.Equal(t, `{"id":1,"user_id":2,"amount":10,"money":7.3,"trade_no":"t","payment_method":"","payment_provider":"","create_time":0,"complete_time":0,"status":"success"}`, string(data))

	order := TopUp{Id: 1}
	order.SetPromotion(discountOffer("d000000000000004", 8000, true, true))
	data, err = common.Marshal(order)
	require.NoError(t, err)
	assert.Contains(t, string(data), `"promotion_activity_id":"aaaaaaaaaaaaaaaa","promotion_offer_id":"d000000000000004","promotion_name":"First top-up","promotion_kind":"discount","promotion_rate_bp":8000,"promotion_status":"pending"}`)
}

// legacyTopUp is the top_ups table as released before the promotion columns.
type legacyTopUp struct {
	Id              int
	UserId          int `gorm:"index"`
	Amount          int64
	Money           float64
	TradeNo         string `gorm:"unique;type:varchar(255);index"`
	PaymentMethod   string `gorm:"type:varchar(50)"`
	PaymentProvider string `gorm:"type:varchar(50);default:''"`
	CreateTime      int64
	CompleteTime    int64
	Status          string
}

func (legacyTopUp) TableName() string { return "top_ups" }

// Startup adds the promotion columns to an existing top_ups table, keeps its
// rows (with the column defaults), and a second startup alters nothing. Runs
// on SQLite and, when TEST_MYSQL_DSN / TEST_POSTGRES_DSN are set, on MySQL and
// PostgreSQL (the test drops their top_ups table).
func TestTopUpPromotionColumnsMigration(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
			}
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				db.Exec("DROP TABLE IF EXISTS top_ups")
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				assert.NoError(t, sqlDB.Close())
			})
			require.NoError(t, db.Exec("DROP TABLE IF EXISTS top_ups").Error)
			require.NoError(t, db.AutoMigrate(&legacyTopUp{}))
			require.NoError(t, db.Create(&legacyTopUp{UserId: 7, Amount: 10, Money: 73, TradeNo: "legacy-1", Status: common.TopUpStatusSuccess}).Error)

			var statements []string
			require.NoError(t, db.Callback().Raw().Before("gorm:raw").Register("test:record_ddl", func(tx *gorm.DB) {
				statements = append(statements, tx.Statement.SQL.String())
			}))
			startup := func() {
				require.NoError(t, addTopUpPromotionColumns())
				require.NoError(t, db.AutoMigrate(&TopUp{}))
			}

			startup()
			assert.True(t, slices.ContainsFunc(statements, func(statement string) bool {
				return strings.HasPrefix(strings.ToUpper(statement), "ALTER TABLE")
			}), "the first startup adds the columns")
			for _, column := range topUpPromotionColumns {
				assert.True(t, db.Migrator().HasColumn(&TopUp{}, column.name), column.name)
			}
			var stored TopUp
			require.NoError(t, db.Where("trade_no = ?", "legacy-1").Take(&stored).Error)
			assert.Equal(t, int64(10), stored.Amount)
			assert.Empty(t, stored.PromotionKind)
			assert.Zero(t, stored.PromotionBonusQuota)
			assert.Empty(t, stored.PromotionStatus)
			// A server database refuses a status longer than its column, which
			// would leave a paid order uncredited.
			for _, status := range []string{
				TopUpPromotionStatusPending, TopUpPromotionStatusApplied,
				TopUpPromotionStatusForfeitedUsed, TopUpPromotionStatusForfeitedNotNew,
			} {
				require.NoError(t, db.Model(&stored).Update("promotion_status", status).Error, status)
				require.NoError(t, db.Where("trade_no = ?", "legacy-1").Take(&stored).Error)
				assert.Equal(t, status, stored.PromotionStatus)
			}

			statements = nil
			startup()
			for _, statement := range statements {
				upper := strings.ToUpper(strings.TrimSpace(statement))
				assert.False(t, strings.HasPrefix(upper, "ALTER") || strings.HasPrefix(upper, "CREATE"), "second startup ran %s", statement)
			}
		})
	}
}
