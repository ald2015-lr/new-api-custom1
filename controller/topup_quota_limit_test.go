package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stripe/stripe-go/v81"
	"github.com/stripe/stripe-go/v81/webhook"
	"github.com/waffo-com/waffo-go/config"
	"github.com/waffo-com/waffo-go/core"
	"gorm.io/gorm"
)

func TestTopUpQuotaValidation(t *testing.T) {
	oldQuotaPerUnit := common.QuotaPerUnit
	oldDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	common.QuotaPerUnit = 500000
	t.Cleanup(func() {
		common.QuotaPerUnit = oldQuotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplayType
	})

	testCases := []struct {
		name        string
		displayType string
		amount      int64
		wantQuota   int
		wantErr     bool
	}{
		{
			name:        "currency amount below limit",
			displayType: operation_setting.QuotaDisplayTypeUSD,
			amount:      4294,
			wantQuota:   2_147_000_000,
		},
		{
			name:        "currency amount above limit",
			displayType: operation_setting.QuotaDisplayTypeUSD,
			amount:      4295,
			wantQuota:   2_147_500_000,
		},
		{
			name:        "token amount preserves settlement truncation",
			displayType: operation_setting.QuotaDisplayTypeTokens,
			amount:      2_147_500_000,
			wantQuota:   2_147_500_000,
		},
		{
			name:        "token amount above legacy int32 range",
			displayType: operation_setting.QuotaDisplayTypeTokens,
			amount:      4_294_500_000,
			wantQuota:   4_294_500_000,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.GetGeneralSetting().QuotaDisplayType = tc.displayType
			quota, err := getTopUpQuota(tc.amount)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantQuota, quota)
		})
	}
}

func TestValidateTopUpQuotaReturnsMaximumAmount(t *testing.T) {
	oldQuotaPerUnit := common.QuotaPerUnit
	oldDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	t.Cleanup(func() {
		common.QuotaPerUnit = oldQuotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplayType
	})

	maxAmount := decimal.NewFromInt(common.MaxWalletQuota).
		Div(decimal.NewFromFloat(common.QuotaPerUnit)).
		Floor().IntPart()

	_, err := validateTopUpQuota(maxAmount)
	require.NoError(t, err)
	_, err = validateTopUpQuota(maxAmount + 1)
	require.EqualError(t, err, fmt.Sprintf("Top-up amount cannot exceed %d", maxAmount))
}

func TestRequestAmountRejectsTopUpThatCannotBeSettled(t *testing.T) {
	oldQuotaPerUnit := common.QuotaPerUnit
	oldDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	t.Cleanup(func() {
		common.QuotaPerUnit = oldQuotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplayType
	})

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	maxAmount := decimal.NewFromInt(common.MaxWalletQuota).
		Div(decimal.NewFromFloat(common.QuotaPerUnit)).
		Floor().IntPart()
	ctx.Request = httptest.NewRequest(
		http.MethodPost,
		"/api/user/amount",
		strings.NewReader(fmt.Sprintf(`{"amount":%d}`, maxAmount+1)),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")

	RequestAmount(ctx)

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.JSONEq(t, fmt.Sprintf(`{"message":"error","data":"Top-up amount cannot exceed %d","message_key":"Top-up amount cannot exceed {{max}}","message_params":{"max":%d}}`, maxAmount, maxAmount), recorder.Body.String())
}

func TestRequestAmountRejectsTopUpThatWouldOverflowWallet(t *testing.T) {
	oldQuotaPerUnit := common.QuotaPerUnit
	oldDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	oldDB := model.DB
	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}))
	model.DB = db
	t.Cleanup(func() {
		common.QuotaPerUnit = oldQuotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = oldDisplayType
		model.DB = oldDB
		sqlDB, dbErr := db.DB()
		if dbErr == nil {
			require.NoError(t, sqlDB.Close())
		}
	})

	require.NoError(t, model.DB.Create(&model.User{
		Id:       42,
		Username: "topup_capacity_user",
		Quota:    common.MaxWalletQuota - 100_000,
		Status:   common.UserStatusEnabled,
	}).Error)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", 42)
	ctx.Request = httptest.NewRequest(
		http.MethodPost,
		"/api/user/amount",
		strings.NewReader(`{"amount":1}`),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")

	RequestAmount(ctx)

	assert.Equal(t, http.StatusOK, recorder.Code)
	assert.JSONEq(t, `{"message":"error","data":"Top-up quota limit exceeded","message_key":"Top-up quota limit exceeded"}`, recorder.Body.String())
}

func TestValidateCreditedQuotaRejectsOverflow(t *testing.T) {
	_, err := validateCreditedQuota(decimal.NewFromInt(int64(common.MaxWalletQuota / 2)))
	require.NoError(t, err)
	_, err = validateCreditedQuota(decimal.Zero)
	require.EqualError(t, err, "Top-up quota must be greater than 0")
	_, err = validateCreditedQuota(decimal.NewFromInt(common.MaxWalletQuota + 1))
	require.EqualError(
		t,
		err,
		"Top-up quota exceeds the range the system can represent",
	)
}

func TestStripeCreditedQuotaIncludesGroupRatio(t *testing.T) {
	oldQuotaPerUnit := common.QuotaPerUnit
	oldTopupGroupRatio := common.TopupGroupRatio2JSONString()
	common.QuotaPerUnit = 500000
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"vip":2}`))
	t.Cleanup(func() {
		common.QuotaPerUnit = oldQuotaPerUnit
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(oldTopupGroupRatio))
	})

	_, err := validateCreditedQuota(getStripeCreditedQuota(2147, "vip"))
	require.NoError(t, err)
	_, err = validateCreditedQuota(getStripeCreditedQuota(2148, "vip"))
	require.NoError(t, err)
	_, err = validateCreditedQuota(getStripeCreditedQuota(int64(common.MaxWalletQuota), "vip"))
	require.Error(t, err)

	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"free":0}`))
	assert.True(t, decimal.NewFromInt(500000).Equal(getStripeCreditedQuota(1, "free")))
}

const (
	topUpPromotionTestUser = 42
	// One live activity: 8 折 for new users from 10, and "top up 50, get 55".
	topUpPromotionTestActivities = `[{"id":"aaaaaaaaaaaaaaa1","name":"Double 12","enabled":true,"starts_at":0,"ends_at":4102444800,"offers":[` +
		`{"id":"bbbbbbbbbbbbbbb1","kind":"discount","min_amount":10,"max_amount":0,"rate":0.8,"bonus":0,"once_per_user":false,"new_users_only":true},` +
		`{"id":"bbbbbbbbbbbbbbb2","kind":"bonus","min_amount":50,"max_amount":0,"rate":0,"bonus":5,"once_per_user":false,"new_users_only":false}]}]`
)

// setupTopUpPromotionTest gives user 42 (group default, no top-ups) a fresh
// database, configures every amount-based gateway with fixed prices (Epay 7,
// Stripe 8, Waffo and Waffo Pancake 1 per unit, no fee pass-through), and
// loads the given promotions. Everything is restored afterwards.
func setupTopUpPromotionTest(t *testing.T, promotions string) *gorm.DB {
	t.Helper()
	paymentSetting := operation_setting.GetPaymentSetting()
	previous := struct {
		quotaPerUnit                                              float64
		displayType                                               string
		price                                                     float64
		payAddress, epayId, epayKey                               string
		stripeSecret, stripePrice                                 string
		stripeUnitPrice, waffoUnitPrice, pancakeUnitPrice         float64
		waffoEnabled, pancakeFeePassThrough                       bool
		waffoMinTopUp, pancakeMinTopUp                            int
		pancakeMerchant, pancakeKey, pancakeProduct, pancakeStore string
		complianceConfirmed                                       bool
		complianceTermsVersion                                    string
		amountDiscount                                            map[int]float64
		topupGroupRatio                                           string
		db                                                        *gorm.DB
	}{
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType, operation_setting.Price,
		operation_setting.PayAddress, operation_setting.EpayId, operation_setting.EpayKey,
		setting.StripeApiSecret, setting.StripePriceId,
		setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoPancakeUnitPrice,
		setting.WaffoEnabled, setting.WaffoPancakeFeePassThrough,
		setting.WaffoMinTopUp, setting.WaffoPancakeMinTopUp,
		setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey, setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID,
		paymentSetting.ComplianceConfirmed, paymentSetting.ComplianceTermsVersion,
		paymentSetting.AmountDiscount, common.TopupGroupRatio2JSONString(), model.DB,
	}
	t.Cleanup(func() {
		common.QuotaPerUnit = previous.quotaPerUnit
		operation_setting.GetGeneralSetting().QuotaDisplayType = previous.displayType
		operation_setting.Price = previous.price
		operation_setting.PayAddress, operation_setting.EpayId, operation_setting.EpayKey = previous.payAddress, previous.epayId, previous.epayKey
		setting.StripeApiSecret, setting.StripePriceId = previous.stripeSecret, previous.stripePrice
		setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoPancakeUnitPrice = previous.stripeUnitPrice, previous.waffoUnitPrice, previous.pancakeUnitPrice
		setting.WaffoEnabled, setting.WaffoPancakeFeePassThrough = previous.waffoEnabled, previous.pancakeFeePassThrough
		setting.WaffoMinTopUp, setting.WaffoPancakeMinTopUp = previous.waffoMinTopUp, previous.pancakeMinTopUp
		setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = previous.pancakeMerchant, previous.pancakeKey
		setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID = previous.pancakeProduct, previous.pancakeStore
		paymentSetting.ComplianceConfirmed, paymentSetting.ComplianceTermsVersion = previous.complianceConfirmed, previous.complianceTermsVersion
		paymentSetting.AmountDiscount = previous.amountDiscount
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(previous.topupGroupRatio))
		operation_setting.LoadTopUpPromotions("[]")
		model.DB = previous.db
	})

	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	operation_setting.Price = 7
	operation_setting.PayAddress, operation_setting.EpayId, operation_setting.EpayKey = "https://pay.example.invalid", "1000", "synthetic-epay-key"
	setting.StripeApiSecret, setting.StripePriceId = "sk_test_synthetic", "price_synthetic"
	setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoPancakeUnitPrice = 8, 1, 1
	// Waffo has no API key, so its SDK refuses before any request; Pancake has
	// no store, so the checkout session fails before any request. Both store
	// the order first.
	setting.WaffoEnabled, setting.WaffoPancakeFeePassThrough = true, false
	setting.WaffoMinTopUp, setting.WaffoPancakeMinTopUp = 1, 1
	setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = "synthetic-merchant", "synthetic-key"
	setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID = "synthetic-product", ""
	paymentSetting.ComplianceConfirmed, paymentSetting.ComplianceTermsVersion = true, operation_setting.CurrentComplianceTermsVersion
	paymentSetting.AmountDiscount = map[int]float64{100: 0.9}
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1}`))
	operation_setting.LoadTopUpPromotions(promotions)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}))
	previousLogDB, previousMainType, previousLogType := model.LOG_DB, common.MainDatabaseType(), common.LogDatabaseType()
	previousRedisEnabled := common.RedisEnabled
	t.Cleanup(func() {
		model.LOG_DB = previousLogDB
		common.SetDatabaseTypes(previousMainType, previousLogType)
		common.RedisEnabled = previousRedisEnabled
		assert.NoError(t, sqlDB.Close())
	})
	common.RedisEnabled = false
	model.DB = db
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	t.Setenv("LOG_SQL_DSN", "")
	// Sets the dialect's column names (the users group column) as startup does.
	require.NoError(t, model.InitLogDB())
	require.NoError(t, db.Create(&model.User{Id: topUpPromotionTestUser, Username: "promo_user", Group: "default", Status: common.UserStatusEnabled}).Error)
	return db
}

// topUpPromotionRequest runs a top-up handler for user 42.
func topUpPromotionRequest(handler gin.HandlerFunc, method string, body string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Set("id", topUpPromotionTestUser)
	ctx.Request = httptest.NewRequest(method, "/api/user/topup", strings.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	handler(ctx)
	return recorder
}

// A quote and the order created from the same request agree: on Epay, Waffo
// and Waffo Pancake the order stores the quoted pay money and the applied
// offer; Stripe takes bonus offers only and stores money = amount × ratio.
func TestTopUpPromotionQuoteMatchesOrder(t *testing.T) {
	stripeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cs_test_synthetic","object":"checkout.session","url":"https://checkout.example.invalid/cs_test_synthetic"}`))
	}))
	t.Cleanup(stripeServer.Close)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(stripeServer.URL), MaxNetworkRetries: stripe.Int64(0)}))
	t.Cleanup(func() { stripe.SetBackend(stripe.APIBackend, nil) })

	cases := []struct {
		name           string
		quote, pay     gin.HandlerFunc
		payBody        string
		wantData       string
		wantRegular    string
		wantOffer      string
		wantRate       float64
		wantRateBp     int
		wantBonusQuota int
		wantMoney      float64
	}{
		{name: "epay", quote: RequestAmount, pay: RequestEpay, payBody: `{"amount":100,"payment_method":"alipay"}`,
			wantData: "560.00", wantRegular: "700.00", wantOffer: "bbbbbbbbbbbbbbb1", wantRate: 0.8, wantRateBp: 8000, wantMoney: 560},
		{name: "waffo", quote: RequestWaffoAmount, pay: RequestWaffoPay, payBody: `{"amount":100}`,
			wantData: "80.00", wantRegular: "100.00", wantOffer: "bbbbbbbbbbbbbbb1", wantRate: 0.8, wantRateBp: 8000, wantMoney: 80},
		{name: "waffo pancake", quote: RequestWaffoPancakeAmount, pay: RequestWaffoPancakePay, payBody: `{"amount":100}`,
			wantData: "80.00", wantRegular: "100.00", wantOffer: "bbbbbbbbbbbbbbb1", wantRate: 0.8, wantRateBp: 8000, wantMoney: 80},
		{name: "stripe takes the bonus, not the bigger discount", quote: RequestStripeAmount, pay: RequestStripePay, payBody: `{"amount":100,"payment_method":"stripe"}`,
			wantData: "800.00", wantRegular: "800.00", wantOffer: "bbbbbbbbbbbbbbb2", wantBonusQuota: 2_500_000, wantMoney: 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)

			recorder := topUpPromotionRequest(tc.quote, http.MethodPost, `{"amount":100}`)
			var quote struct {
				Message   string              `json:"message"`
				Data      string              `json:"data"`
				Promotion topUpPromotionQuote `json:"promotion"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &quote), recorder.Body.String())
			require.Equal(t, "success", quote.Message, recorder.Body.String())
			assert.Equal(t, tc.wantData, quote.Data)
			wantKind, wantBonus := operation_setting.TopUpPromotionKindDiscount, 0.0
			if tc.wantBonusQuota > 0 {
				wantKind, wantBonus = operation_setting.TopUpPromotionKindBonus, 5
			}
			assert.Equal(t, topUpPromotionQuote{
				ActivityId: "aaaaaaaaaaaaaaa1", ActivityName: "Double 12", OfferId: tc.wantOffer, Kind: wantKind,
				Rate: tc.wantRate, Bonus: wantBonus, BonusQuota: tc.wantBonusQuota, NewUsersOnly: wantKind == operation_setting.TopUpPromotionKindDiscount,
				EndsAt: 4102444800, RegularMoney: tc.wantRegular,
			}, quote.Promotion)

			recorder = topUpPromotionRequest(tc.pay, http.MethodPost, tc.payBody)
			// Waffo and Waffo Pancake fail after storing the order (no API key, no store).
			if tc.name == "epay" || tc.wantBonusQuota > 0 {
				assert.Contains(t, recorder.Body.String(), `"message":"success"`)
			}
			var order model.TopUp
			require.NoError(t, db.Where("user_id = ?", topUpPromotionTestUser).Take(&order).Error)
			assert.Equal(t, tc.wantMoney, order.Money)
			if tc.wantBonusQuota == 0 {
				assert.Equal(t, quote.Data, strconv.FormatFloat(order.Money, 'f', 2, 64), "the order charges what the quote showed")
			}
			assert.Equal(t, "aaaaaaaaaaaaaaa1", order.PromotionActivityId)
			assert.Equal(t, tc.wantOffer, order.PromotionOfferId)
			assert.Equal(t, "Double 12", order.PromotionName)
			assert.Equal(t, wantKind, order.PromotionKind)
			assert.Equal(t, tc.wantRateBp, order.PromotionRateBp)
			assert.Equal(t, int64(tc.wantBonusQuota), order.PromotionBonusQuota)
			assert.Equal(t, model.TopUpPromotionStatusPending, order.PromotionStatus)
		})
	}
}

// Without an applied activity offer the quote and the top-up info are what
// they were before promotions existed.
func TestTopUpPromotionAbsentKeepsResponses(t *testing.T) {
	setupTopUpPromotionTest(t, "[]")
	recorder := topUpPromotionRequest(RequestAmount, http.MethodPost, `{"amount":100}`)
	assert.Equal(t, `{"data":"630.00","message":"success"}`, recorder.Body.String(), "the permanent 0.9 discount as today")
	recorder = topUpPromotionRequest(GetTopUpInfo, http.MethodGet, "")
	assert.NotContains(t, recorder.Body.String(), "promotion")

	// Live, but below every threshold, so nothing applies to the quote.
	operation_setting.LoadTopUpPromotions(topUpPromotionTestActivities)
	recorder = topUpPromotionRequest(RequestAmount, http.MethodPost, `{"amount":9}`)
	assert.Equal(t, `{"data":"63.00","message":"success"}`, recorder.Body.String())
}

// The top-up info lists the live activities with the user's standing, and
// only while payments are confirmed.
func TestTopUpInfoListsLivePromotions(t *testing.T) {
	db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 10, Money: 70, TradeNo: "earlier", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Error)

	recorder := topUpPromotionRequest(GetTopUpInfo, http.MethodGet, "")
	var info struct {
		Success bool `json:"success"`
		Data    struct {
			Promotions []topUpPromotionView `json:"promotions"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &info), recorder.Body.String())
	require.True(t, info.Success)
	require.Len(t, info.Data.Promotions, 1)
	activity := info.Data.Promotions[0]
	assert.Equal(t, "Double 12", activity.Name)
	assert.Equal(t, int64(4102444800), activity.EndsAt)
	require.Len(t, activity.Offers, 2)
	assert.Equal(t, operation_setting.TopUpPromotionUserStatusNotNew, activity.Offers[0].UserStatus)
	assert.Equal(t, operation_setting.TopUpPromotionUserStatusAvailable, activity.Offers[1].UserStatus)
	assert.Equal(t, 5.0, activity.Offers[1].Bonus)

	operation_setting.GetPaymentSetting().ComplianceConfirmed = false
	recorder = topUpPromotionRequest(GetTopUpInfo, http.MethodGet, "")
	assert.NotContains(t, recorder.Body.String(), "promotions")
}

// Promotions are optional in the top-up info: when the user's promotion
// history cannot be read, the info still answers with everything else and
// leaves promotions out.
func TestTopUpInfoWithoutPromotionsWhenHistoryReadFails(t *testing.T) {
	db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)
	require.NoError(t, db.Migrator().DropTable(&model.TopUp{}))

	recorder := topUpPromotionRequest(GetTopUpInfo, http.MethodGet, "")
	var info struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &info), recorder.Body.String())
	require.True(t, info.Success, recorder.Body.String())
	assert.NotContains(t, info.Data, "promotions")
	assert.Contains(t, info.Data, "pay_methods")
	assert.Contains(t, info.Data, "amount_options")
	assert.Equal(t, true, info.Data["enable_online_topup"])
}

// The pre-payment wallet check counts the bonus: an order whose base fits but
// whose base + bonus does not is refused before payment.
func TestTopUpPromotionCapacityIncludesBonus(t *testing.T) {
	db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 10, Money: 70, TradeNo: "earlier", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Error)
	const base, bonus = 60 * 500000, 5 * 500000

	require.NoError(t, db.Model(&model.User{}).Where("id = ?", topUpPromotionTestUser).Update("quota", common.MaxWalletQuota-base-bonus).Error)
	recorder := topUpPromotionRequest(RequestAmount, http.MethodPost, `{"amount":60}`)
	assert.Contains(t, recorder.Body.String(), `"offer_id":"bbbbbbbbbbbbbbb2"`)

	require.NoError(t, db.Model(&model.User{}).Where("id = ?", topUpPromotionTestUser).Update("quota", common.MaxWalletQuota-base-bonus+1).Error)
	recorder = topUpPromotionRequest(RequestAmount, http.MethodPost, `{"amount":60}`)
	assert.JSONEq(t, `{"message":"error","data":"Top-up quota limit exceeded","message_key":"Top-up quota limit exceeded"}`, recorder.Body.String())
}

// A plan created as disabled stays off sale, and buyers see that the balance
// only gets them the free plans while balance purchases are turned off.
func TestSubscriptionPlansShownToBuyers(t *testing.T) {
	db := setupTopUpPromotionTest(t, "[]")
	require.NoError(t, db.AutoMigrate(&model.SubscriptionPlan{}))
	quotaSetting := operation_setting.GetQuotaSetting()
	previous := *quotaSetting
	t.Cleanup(func() { *quotaSetting = previous })
	for _, plan := range []string{
		`{"title":"paid","price_amount":20,"enabled":true}`,
		`{"title":"free","enabled":true}`,
		`{"title":"refuses the balance","price_amount":20,"enabled":true,"allow_balance_pay":false}`,
		`{"title":"assigned only","price_amount":20,"enabled":false}`,
	} {
		ctx, recorder := newAuthenticatedContext(t, http.MethodPost, "/api/subscription/admin/plans", nil, 1)
		ctx.Request.Body = io.NopCloser(strings.NewReader(`{"plan":` + plan + `}`))
		AdminCreateSubscriptionPlan(ctx)
		require.Contains(t, recorder.Body.String(), `"success":true`)
	}

	for enabled, want := range map[bool]map[string]bool{
		false: {"paid": false, "free": true, "refuses the balance": false},
		true:  {"paid": true, "free": true, "refuses the balance": false},
	} {
		quotaSetting.EnableSubscriptionBalancePay = enabled
		ctx, recorder := newAuthenticatedContext(t, http.MethodGet, "/api/subscription/plans", nil, topUpPromotionTestUser)
		GetSubscriptionPlans(ctx)
		var response struct {
			Data []SubscriptionPlanDTO `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		got := map[string]bool{}
		for _, item := range response.Data {
			got[item.Plan.Title] = *item.Plan.AllowBalancePay
		}
		assert.Equal(t, want, got)
	}
}

// A gateway repeats a callback until it is told that it arrived. It has to
// repeat it when the database did not answer, or a paid order is never
// credited, and must stop for an order that is finished, does not exist here
// or belongs to another gateway. However often it comes, an order counts once.
func TestPaymentCallbacksComeAgainOnlyAfterADatabaseFailure(t *testing.T) {
	setupTopUpPromotionTest(t, "[]")
	// Completing a subscription order asks the database for the time beside its
	// transaction, which an in-memory database with one connection cannot do.
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "callbacks.db")+"?_pragma=busy_timeout(5000)"), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.Log{}, &model.SubscriptionPlan{}, &model.SubscriptionOrder{}, &model.UserSubscription{}, &model.InviteCommission{}, &model.InviteReward{}, &model.BonusGrant{}))
	require.NoError(t, db.Create(&model.User{Id: topUpPromotionTestUser, Username: "payer", Group: "default", Status: common.UserStatusEnabled}).Error)
	model.DB, model.LOG_DB = db, db // the setup restores them
	previousStripe, previousCreemKey, previousCreemProducts, previousCreemSecret := setting.StripeWebhookSecret, setting.CreemApiKey, setting.CreemProducts, setting.CreemWebhookSecret
	t.Cleanup(func() {
		setting.StripeWebhookSecret, setting.CreemApiKey, setting.CreemProducts, setting.CreemWebhookSecret = previousStripe, previousCreemKey, previousCreemProducts, previousCreemSecret
	})
	setting.StripeWebhookSecret = "whsec_synthetic"
	setting.CreemApiKey, setting.CreemProducts, setting.CreemWebhookSecret = "synthetic", `[{"productId":"p"}]`, "creem-secret"

	databaseDown, lostReads := false, 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:down", func(tx *gorm.DB) {
		if databaseDown {
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		} else if lostReads > 0 {
			lostReads--
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		}
	}))
	call := func(handler gin.HandlerFunc, body string, headers map[string]string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		_, engine := gin.CreateTestContext(recorder)
		engine.POST("/callback", handler)
		request := httptest.NewRequest(http.MethodPost, "/callback", strings.NewReader(body))
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		engine.ServeHTTP(recorder, request)
		return recorder
	}
	stripeEvent := func(eventType string, object string) func(tradeNo string) bool {
		return func(tradeNo string) bool {
			body := fmt.Sprintf(`{"id":"evt_1","type":%q,"data":{"object":{"client_reference_id":%q,"customer":"cus_1",%s}}}`, eventType, tradeNo, object)
			signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: []byte(body), Secret: setting.StripeWebhookSecret})
			return call(StripeWebhook, body, map[string]string{"Stripe-Signature": signed.Header}).Code == http.StatusOK
		}
	}
	waffoEvent := func(status string) func(tradeNo string) bool {
		return func(tradeNo string) bool {
			result := &core.PaymentNotificationResult{MerchantOrderID: tradeNo, OrderStatus: status}
			recorder := call(func(c *gin.Context) {
				handleWaffoPayment(c, core.NewWebhookHandler(&config.WaffoConfig{}), result)
			}, "", nil)
			return strings.Contains(recorder.Body.String(), "success")
		}
	}
	paid := map[string]func(tradeNo string) bool{
		model.PaymentProviderStripe: stripeEvent("checkout.session.completed", `"status":"complete","payment_status":"paid"`),
		model.PaymentProviderCreem: func(tradeNo string) bool {
			body := fmt.Sprintf(`{"eventType":"checkout.completed","object":{"request_id":%q,"order":{"status":"paid","type":"onetime"}}}`, tradeNo)
			return call(CreemWebhook, body, map[string]string{
				CreemSignatureHeader: generateCreemSignature(body, setting.CreemWebhookSecret), "Content-Type": "application/json",
			}).Code == http.StatusOK
		},
		model.PaymentProviderWaffo: waffoEvent(core.OrderStatusPaySuccess),
		model.PaymentProviderWaffoPancake: func(tradeNo string) bool {
			event := &service.WaffoPancakeWebhookEvent{}
			event.Data.OrderMerchantExternalID = tradeNo
			event.Data.MerchantProvidedBuyerIdentity = service.WaffoPancakeBuyerIdentityFromUserID(topUpPromotionTestUser)
			return call(func(c *gin.Context) { completeWaffoPancakeOrder(c, event, []byte("{}")) }, "", nil).Code == http.StatusOK
		},
	}
	balance := func() int {
		quota, err := model.GetUserQuota(topUpPromotionTestUser, true)
		require.NoError(t, err)
		return quota
	}
	addTopUp := func(t *testing.T, provider string, status string) string {
		tradeNo := "callback-" + common.GetRandomString(12)
		require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 1, Money: 1, TradeNo: tradeNo, PaymentMethod: provider, PaymentProvider: provider, Status: status}).Error)
		return tradeNo
	}

	for provider, callback := range paid {
		t.Run("top-up by "+provider, func(t *testing.T) {
			before := balance()
			tradeNo := addTopUp(t, provider, common.TopUpStatusPending)
			databaseDown = true
			assert.False(t, callback(tradeNo), "the gateway has to call again")
			databaseDown = false
			assert.Equal(t, before, balance())
			assert.True(t, callback(tradeNo))
			credited := balance()
			assert.Greater(t, credited, before)
			assert.True(t, callback(tradeNo), "a finished order")
			assert.Equal(t, credited, balance())

			assert.True(t, callback("callback-of-another-site"))
			assert.True(t, callback(addTopUp(t, model.PaymentProviderEpay, common.TopUpStatusPending)), "an order of another gateway")
			assert.True(t, callback(addTopUp(t, provider, common.TopUpStatusExpired)))
			assert.Equal(t, credited, balance())
		})
		if provider == model.PaymentProviderWaffo {
			continue // sells no subscriptions
		}
		t.Run("subscription by "+provider, func(t *testing.T) {
			plan := &model.SubscriptionPlan{Title: "Plan " + provider, PriceAmount: 1, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 1000}
			require.NoError(t, db.Create(plan).Error)
			model.InvalidateSubscriptionPlanCache(plan.Id)
			tradeNo := "WAFFO_PANCAKE_SUB-" + common.GetRandomString(12)
			require.NoError(t, (&model.SubscriptionOrder{UserId: topUpPromotionTestUser, PlanId: plan.Id, Money: 1, TradeNo: tradeNo, PaymentMethod: provider, PaymentProvider: provider, Status: common.TopUpStatusPending}).Insert())
			subscriptions := func() (count int64) {
				require.NoError(t, db.Model(&model.UserSubscription{}).Where("plan_id = ?", plan.Id).Count(&count).Error)
				return count
			}

			databaseDown = true
			assert.False(t, callback(tradeNo), "the gateway has to call again")
			databaseDown, lostReads = false, 1
			assert.False(t, callback(tradeNo), "one lost read must not pass for an unknown order")
			assert.Zero(t, subscriptions())
			assert.True(t, callback(tradeNo))
			assert.True(t, callback(tradeNo))
			assert.EqualValues(t, 1, subscriptions())
			assert.True(t, callback("WAFFO_PANCAKE_SUB-of-another-site"))
		})
	}

	for name, closed := range map[string]struct {
		provider, status string
		callback         func(tradeNo string) bool
	}{
		"stripe expired": {model.PaymentProviderStripe, common.TopUpStatusExpired, stripeEvent("checkout.session.expired", `"status":"expired"`)},
		"stripe failed":  {model.PaymentProviderStripe, common.TopUpStatusFailed, stripeEvent("checkout.session.async_payment_failed", `"status":"complete"`)},
		"waffo closed":   {model.PaymentProviderWaffo, common.TopUpStatusFailed, waffoEvent(core.OrderStatusOrderClose)},
	} {
		t.Run(name, func(t *testing.T) {
			tradeNo := addTopUp(t, closed.provider, common.TopUpStatusPending)
			databaseDown = true
			assert.False(t, closed.callback(tradeNo))
			databaseDown = false
			assert.True(t, closed.callback(tradeNo))
			assert.True(t, closed.callback(tradeNo))
			order, err := model.GetTopUpByTradeNo(tradeNo)
			require.NoError(t, err)
			assert.Equal(t, closed.status, order.Status)

			finished := addTopUp(t, closed.provider, common.TopUpStatusSuccess)
			assert.True(t, closed.callback(finished))
			order, err = model.GetTopUpByTradeNo(finished)
			require.NoError(t, err)
			assert.Equal(t, common.TopUpStatusSuccess, order.Status)
		})
	}

	t.Run("waffo payment still in progress", func(t *testing.T) {
		before := balance()
		tradeNo := addTopUp(t, model.PaymentProviderWaffo, common.TopUpStatusPending)
		assert.True(t, waffoEvent(core.OrderStatusPayInProgress)(tradeNo))
		assert.True(t, waffoEvent(core.OrderStatusPaySuccess)(tradeNo))
		assert.Greater(t, balance(), before, "it stayed pending, so the payment is credited")
	})
}

// Assigning a plan when the connection is lost: nobody knows whether the plan
// is there, so the answer must not read like a failure that invites a second
// assignment.
func TestMoneyActionWithUnknownResultSaysSo(t *testing.T) {
	db := setupTopUpPromotionTest(t, "[]")
	require.NoError(t, db.AutoMigrate(&model.SubscriptionPlan{}, &model.UserSubscription{}))
	plan := &model.SubscriptionPlan{Title: "Plan", DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true}
	require.NoError(t, db.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	var failure error
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:lost", func(tx *gorm.DB) {
		if tx.Statement.Table == "users" {
			_ = tx.AddError(failure)
		}
	}))
	assign := func() string {
		return topUpPromotionRequest(AdminBindSubscription, http.MethodPost, fmt.Sprintf(`{"user_id":%d,"plan_id":%d}`, topUpPromotionTestUser, plan.Id)).Body.String()
	}

	failure = mysqldriver.ErrInvalidConn
	assert.Contains(t, assign(), `"message_key":"The connection to the database was lost, so it is unknown whether this took effect. Check the current state before trying again."`)
	failure = &mysqldriver.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"}
	assert.Contains(t, assign(), "Lock wait timeout exceeded", "nothing was changed, so an ordinary error")
}
