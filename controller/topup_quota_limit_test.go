package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/internal/dbfault"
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

// useStripeStandIn answers this server's calls to Stripe until the end of the
// test.
func useStripeStandIn(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(server.URL), MaxNetworkRetries: stripe.Int64(0)}))
	t.Cleanup(func() { stripe.SetBackend(stripe.APIBackend, nil) })
}

// A quote and the order created from the same request agree: on Epay, Waffo
// and Waffo Pancake the order stores the quoted pay money and the applied
// offer; Stripe takes bonus offers only and stores money = amount × ratio.
func TestTopUpPromotionQuoteMatchesOrder(t *testing.T) {
	useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cs_test_synthetic","object":"checkout.session","url":"https://checkout.example.invalid/cs_test_synthetic"}`))
	})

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

// Stripe accepts customer_creation for a payment only: a subscription always
// creates a customer.
func TestStripeCheckoutAsksForACustomerOnlyInPaymentMode(t *testing.T) {
	db := setupTopUpPromotionTest(t, "[]")
	require.NoError(t, db.AutoMigrate(&model.SubscriptionPlan{}, &model.SubscriptionOrder{}))
	require.NoError(t, db.Model(&model.User{}).Where("id = ?", topUpPromotionTestUser).Update("email", "buyer@example.com").Error)
	previousSecret := setting.StripeWebhookSecret
	t.Cleanup(func() { setting.StripeWebhookSecret = previousSecret })
	setting.StripeWebhookSecret = "whsec_synthetic"
	plan := &model.SubscriptionPlan{Title: "Plan", PriceAmount: 20, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, StripePriceId: "price_monthly"}
	require.NoError(t, db.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	var form url.Values
	useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm())
		form = r.PostForm
		_, _ = w.Write([]byte(`{"id":"cs_1","object":"checkout.session","url":"https://checkout.example.invalid/cs_1"}`))
	})

	for _, checkout := range []struct {
		handler      gin.HandlerFunc
		body         string
		mode         string
		wantCreation []string
	}{
		{SubscriptionRequestStripePay, fmt.Sprintf(`{"plan_id":%d}`, plan.Id), "subscription", nil},
		{RequestStripePay, `{"amount":10,"payment_method":"stripe"}`, "payment", []string{"always"}},
	} {
		recorder := topUpPromotionRequest(checkout.handler, http.MethodPost, checkout.body)
		require.Contains(t, recorder.Body.String(), `"message":"success"`)
		assert.Equal(t, checkout.mode, form.Get("mode"))
		assert.Equal(t, "buyer@example.com", form.Get("customer_email"))
		assert.Equal(t, checkout.wantCreation, form["customer_creation"], checkout.mode)
	}
}

// Stripe charges a plan again every period and reports it as a paid invoice.
// Each of them gives the buyer another period, once, whatever events Stripe
// sends for it and however often.
func TestStripeRenewalsAreCredited(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := os.Getenv(dialect.env)
			if dialect.env != "" && dsn == "" {
				t.Skipf("%s not configured", dialect.env)
			}
			setupTopUpPromotionTest(t, "[]")
			db := modelManagementDB(t, dialect.kind, dsn)
			require.NoError(t, db.AutoMigrate(&model.TopUp{}, &model.Log{}, &model.SubscriptionPlan{}, &model.SubscriptionOrder{}, &model.UserSubscription{}, &model.SubscriptionPreConsumeRecord{}, &model.InviteCommission{}, &model.InviteReward{}, &model.BonusGrant{}))
			previousSecret, previousCommission := setting.StripeWebhookSecret, operation_setting.GetInviteCommissionSettings()
			t.Cleanup(func() {
				setting.StripeWebhookSecret = previousSecret
				operation_setting.SetInviteCommissionSettings(previousCommission)
			})
			// The site has stopped selling top-ups through Stripe.
			setting.StripeWebhookSecret, setting.StripePriceId = "whsec_synthetic", ""
			operation_setting.SetInviteCommissionSettings(operation_setting.InviteCommissionSettings{RateBp: 500, CapScope: operation_setting.InviteCommissionCapPerRecharge})

			// Stripe knows the Checkout Session of every subscription it started.
			stripeDown, references := false, map[string]string{}
			useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
				if stripeDown {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"try again"}}`))
					return
				}
				if r.Method == http.MethodPost {
					_, _ = w.Write([]byte(`{"id":"cs_new","object":"checkout.session","url":"https://checkout.example.invalid/cs_new"}`))
					return
				}
				assert.Equal(t, "/v1/checkout/sessions", r.URL.Path)
				assert.Equal(t, "Bearer sk_test_synthetic", r.Header.Get("Authorization"))
				subscription, sessions := r.URL.Query().Get("subscription"), ""
				assert.NotEmpty(t, subscription, "Stripe would list the sessions of all buyers")
				if reference, found := references[subscription]; found {
					sessions = fmt.Sprintf(`{"id":"cs_%s","object":"checkout.session","client_reference_id":%s}`, subscription, reference)
				}
				_, _ = w.Write([]byte(`{"object":"list","has_more":false,"url":"/v1/checkout/sessions","data":[` + sessions + `]}`))
			})
			send := func(eventType string, object string) int {
				body := fmt.Sprintf(`{"id":"evt_1","type":%q,"data":{"object":%s}}`, eventType, object)
				signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: []byte(body), Secret: setting.StripeWebhookSecret})
				recorder := httptest.NewRecorder()
				_, engine := gin.CreateTestContext(recorder)
				engine.POST("/callback", StripeWebhook)
				request := httptest.NewRequest(http.MethodPost, "/callback", strings.NewReader(body))
				request.Header.Set("Stripe-Signature", signed.Header)
				engine.ServeHTTP(recorder, request)
				return recorder.Code
			}
			// The subscription of an invoice, before and since API version 2025-03-31.
			topLevel := func(subscription string) string { return fmt.Sprintf(`"subscription":%q`, subscription) }
			inParent := func(subscription string) string {
				return fmt.Sprintf(`"parent":{"type":"subscription_details","quote_details":null,"subscription_details":{"metadata":{},"subscription":%q}}`, subscription)
			}
			invoice := func(id string, reason string, subscription string) string {
				return fmt.Sprintf(`{"id":%q,"object":"invoice","billing_reason":%q,"customer":"cus_1","amount_paid":2000,"currency":"usd",%s}`, id, reason, subscription)
			}
			// renewal is a renewal's invoice with its lines, before and since API
			// version 2025-03-31: what an earlier change of the plan still costs, a
			// one-time item, and the subscription for the period that has begun.
			renewal := func(id string, subscription string, paid int, currency string, priceId string, periodEnd int64) []string {
				const object = `{"id":%q,"object":"invoice","billing_reason":"subscription_cycle","customer":"cus_1","amount_paid":%d,"currency":%q,%s,"lines":{"object":"list","data":[%s]}}`
				before := fmt.Sprintf(`{"type":"invoiceitem","proration":true,"price":{"id":"price_other"},"period":{"start":1,"end":4102444800}},
					{"type":"subscription","proration":true,"price":{"id":"price_other"},"period":{"start":1,"end":4102444800}},
					{"type":"subscription","proration":false,"price":{"id":%q},"period":{"start":%d,"end":%d}}`, priceId, common.GetTimestamp()-3600, periodEnd)
				since := fmt.Sprintf(`{"parent":{"type":"invoice_item_details","invoice_item_details":{"proration":false},"subscription_item_details":null},"pricing":{"type":"price_details","price_details":{"price":"price_other"}},"period":{"start":1,"end":4102444800}},
					{"parent":{"type":"subscription_item_details","invoice_item_details":null,"subscription_item_details":{"proration":true}},"pricing":{"type":"price_details","price_details":{"price":"price_other"}},"period":{"start":1,"end":4102444800}},
					{"parent":{"type":"subscription_item_details","invoice_item_details":null,"subscription_item_details":{"proration":false}},"pricing":{"type":"price_details","price_details":{"price":%q}},"period":{"start":%d,"end":%d}}`, priceId, common.GetTimestamp()-3600, periodEnd)
				return []string{
					fmt.Sprintf(object, id+"_before", paid, currency, topLevel(subscription), before),
					fmt.Sprintf(object, id+"_since", paid, currency, inParent(subscription), since),
				}
			}

			type buyer struct {
				id, inviter  int
				plan         *model.SubscriptionPlan
				order        model.SubscriptionOrder
				subscription string // at Stripe
			}
			// newPlan is a plan that each user can buy once.
			newPlan := func(t *testing.T, change func(*model.SubscriptionPlan)) *model.SubscriptionPlan {
				t.Helper()
				plan := &model.SubscriptionPlan{Title: "Monthly", PriceAmount: 20, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 1000, MaxPurchasePerUser: 1, StripePriceId: "price_" + common.GetRandomString(12)}
				if change != nil {
					change(plan)
				}
				require.NoError(t, db.Create(plan).Error)
				model.InvalidateSubscriptionPlanCache(plan.Id)
				return plan
			}
			// buyPlan has a new user, invited by another, pay plan.
			buyPlan := func(t *testing.T, plan *model.SubscriptionPlan) buyer {
				t.Helper()
				inviter := &model.User{Username: "i" + common.GetRandomString(10), AffCode: common.GetRandomString(12), Group: "default", Status: common.UserStatusEnabled}
				require.NoError(t, db.Create(inviter).Error)
				user := &model.User{Username: "b" + common.GetRandomString(10), AffCode: common.GetRandomString(12), Group: "default", Status: common.UserStatusEnabled, InviterId: inviter.Id}
				require.NoError(t, db.Create(user).Error)
				ctx, recorder := newAuthenticatedContext(t, http.MethodPost, "/api/subscription/stripe/pay", SubscriptionStripePayRequest{PlanId: plan.Id}, user.Id)
				SubscriptionRequestStripePay(ctx)
				require.Contains(t, recorder.Body.String(), `"message":"success"`)
				bought := buyer{id: user.Id, inviter: inviter.Id, plan: plan, subscription: "sub_" + common.GetRandomString(12)}
				require.NoError(t, db.Where("user_id = ?", user.Id).Take(&bought.order).Error)
				references[bought.subscription] = strconv.Quote(bought.order.TradeNo)
				require.Equal(t, http.StatusOK, send("checkout.session.completed", fmt.Sprintf(`{"client_reference_id":%q,"customer":"cus_1","mode":"subscription","status":"complete","payment_status":"paid","subscription":%q}`, bought.order.TradeNo, bought.subscription)))
				return bought
			}
			buy := func(t *testing.T) buyer { return buyPlan(t, newPlan(t, nil)) }
			// Stripe charges about an hour after a period ends.
			const grace = 6 * 60 * 60
			subscriptions := func(t *testing.T, userId int) (rows []model.UserSubscription) {
				t.Helper()
				require.NoError(t, db.Where("user_id = ?", userId).Order("id").Find(&rows).Error)
				return rows
			}

			t.Run("one period for each invoice, whatever the limit for buying", func(t *testing.T) {
				bought := buy(t)
				for _, eventType := range []string{"invoice.paid", "invoice.payment_succeeded"} {
					assert.Equal(t, http.StatusOK, send(eventType, invoice("in_first_"+bought.subscription, "subscription_create", topLevel(bought.subscription))))
				}
				require.Len(t, subscriptions(t, bought.id), 1, "the checkout has credited the first invoice")

				// The first period is over and used up, and the plan off sale.
				require.NoError(t, db.Model(&model.UserSubscription{}).Where("user_id = ?", bought.id).Updates(map[string]any{"status": "expired", "end_time": common.GetTimestamp() - 1, "amount_used": 1000}).Error)
				require.NoError(t, db.Model(bought.plan).Update("enabled", false).Error)
				model.InvalidateSubscriptionPlanCache(bought.plan.Id)
				tradeNos := []string{bought.order.TradeNo}
				for i, subscriptionField := range []string{topLevel(bought.subscription), inParent(bought.subscription)} {
					id := fmt.Sprintf("in_%d_%s", i, bought.subscription)
					tradeNos = append(tradeNos, id)
					for range 2 {
						for _, eventType := range []string{"invoice.paid", "invoice.payment_succeeded"} {
							assert.Equal(t, http.StatusOK, send(eventType, invoice(id, "subscription_cycle", subscriptionField)))
						}
					}
					rows := subscriptions(t, bought.id)
					require.Len(t, rows, i+2)
					renewed := rows[i+1]
					assert.Equal(t, bought.plan.Id, renewed.PlanId)
					assert.Equal(t, "active", renewed.Status)
					assert.EqualValues(t, 1000, renewed.AmountTotal)
					assert.Zero(t, renewed.AmountUsed)
					assert.InDelta(t, common.GetTimestamp(), renewed.StartTime, 60)
					assert.Equal(t, time.Unix(renewed.StartTime, 0).AddDate(0, 1, 0).Unix()+grace, renewed.EndTime)
				}

				var orders []model.SubscriptionOrder
				require.NoError(t, db.Where("user_id = ?", bought.id).Order("id").Find(&orders).Error)
				var topUps []model.TopUp
				require.NoError(t, db.Where("user_id = ?", bought.id).Order("id").Find(&topUps).Error)
				require.Len(t, orders, len(tradeNos))
				require.Len(t, topUps, len(tradeNos))
				for i, tradeNo := range tradeNos {
					order, topUp := orders[i], topUps[i]
					assert.NotZero(t, order.CompleteTime)
					assert.Equal(t, model.SubscriptionOrder{
						Id: order.Id, UserId: bought.id, PlanId: bought.plan.Id, Money: 20, TradeNo: tradeNo, PaymentMethod: model.PaymentMethodStripe, PaymentProvider: model.PaymentProviderStripe,
						Status: common.TopUpStatusSuccess, CreateTime: order.CreateTime, CompleteTime: order.CompleteTime, ProviderPayload: order.ProviderPayload,
					}, order)
					assert.Equal(t, tradeNo, topUp.TradeNo)
					assert.Equal(t, 20.0, topUp.Money)
					assert.Equal(t, common.TopUpStatusSuccess, topUp.Status)
				}
				assert.JSONEq(t, fmt.Sprintf(`{"event_type":"invoice.paid","subscription":%q,"first_trade_no":%q,"customer":"cus_1","amount_paid":2000,"currency":"USD"}`, bought.subscription, bought.order.TradeNo), orders[2].ProviderPayload)
				var commissions, logs int64
				require.NoError(t, db.Model(&model.InviteCommission{}).Where("inviter_id = ? AND base_quota = ?", bought.inviter, 20*500000).Count(&commissions).Error)
				assert.EqualValues(t, 3, commissions)
				require.NoError(t, db.Model(&model.Log{}).Where("user_id = ? AND type = ? AND content LIKE ?", bought.id, model.LogTypeTopup, "Subscription purchased%").Count(&logs).Error)
				assert.EqualValues(t, 3, logs)
			})

			t.Run("a period lasts as long as Stripe charged for", func(t *testing.T) {
				bought := buy(t)
				first := subscriptions(t, bought.id)[0]
				assert.Equal(t, time.Unix(first.StartTime, 0).AddDate(0, 1, 0).Unix()+grace, first.EndTime)
				// Bought on the 31st, renewed on the 28th: Stripe's next charge is 31 days away.
				periodEnd := common.GetTimestamp() + 31*86400 - 3600
				for i, object := range renewal("in_period_"+bought.subscription, bought.subscription, 2000, "usd", bought.plan.StripePriceId, periodEnd) {
					assert.Equal(t, http.StatusOK, send("invoice.paid", object))
					rows := subscriptions(t, bought.id)
					require.Len(t, rows, i+2)
					assert.Equal(t, periodEnd+grace, rows[i+1].EndTime)
					assert.InDelta(t, common.GetTimestamp(), rows[i+1].StartTime, 60)
				}
				// Sent again after the period: the buyer still gets what was paid.
				for i, object := range renewal("in_late_"+bought.subscription, bought.subscription, 2000, "usd", bought.plan.StripePriceId, common.GetTimestamp()-1) {
					assert.Equal(t, http.StatusOK, send("invoice.paid", object))
					rows := subscriptions(t, bought.id)
					require.Len(t, rows, i+4)
					assert.Equal(t, time.Unix(rows[i+3].StartTime, 0).AddDate(0, 1, 0).Unix()+grace, rows[i+3].EndTime)
				}
			})

			t.Run("what Stripe does not charge again ends with its period", func(t *testing.T) {
				plan := newPlan(t, func(plan *model.SubscriptionPlan) { plan.MaxPurchasePerUser = 0 })
				user := &model.User{Username: "o" + common.GetRandomString(10), AffCode: common.GetRandomString(12), Group: "default", Status: common.UserStatusEnabled, Quota: 20 * 500000}
				require.NoError(t, db.Create(user).Error)
				for i, provider := range []string{model.PaymentProviderEpay, model.PaymentProviderCreem, model.PaymentProviderWaffoPancake} {
					tradeNo := fmt.Sprintf("other_%d_%d", user.Id, i)
					require.NoError(t, (&model.SubscriptionOrder{UserId: user.Id, PlanId: plan.Id, Money: 20, TradeNo: tradeNo, PaymentMethod: provider, PaymentProvider: provider, Status: common.TopUpStatusPending}).Insert())
					require.NoError(t, model.CompleteSubscriptionOrder(tradeNo, "", provider, ""))
				}
				quotaSetting := operation_setting.GetQuotaSetting()
				previousBalancePay := quotaSetting.EnableSubscriptionBalancePay
				t.Cleanup(func() { quotaSetting.EnableSubscriptionBalancePay = previousBalancePay })
				quotaSetting.EnableSubscriptionBalancePay = true
				require.NoError(t, model.PurchaseSubscriptionWithBalance(user.Id, plan.Id))
				_, err := model.AdminBindSubscription(user.Id, plan.Id, "")
				require.NoError(t, err)
				rows := subscriptions(t, user.Id)
				require.Len(t, rows, 5)
				for _, row := range rows {
					assert.Equal(t, time.Unix(row.StartTime, 0).AddDate(0, 1, 0).Unix(), row.EndTime, row.Source)
				}
			})

			t.Run("the plan and the money are those Stripe charged", func(t *testing.T) {
				large := newPlan(t, func(plan *model.SubscriptionPlan) {
					plan.PriceAmount, plan.TotalAmount, plan.UpgradeGroup = 100, 50_000_000, "vip"
				})
				small := newPlan(t, func(plan *model.SubscriptionPlan) {
					plan.PriceAmount, plan.TotalAmount, plan.UpgradeGroup = 5, 2_000_000, "basic"
				})
				newPlan(t, func(plan *model.SubscriptionPlan) { plan.StripePriceId = "" })
				bought := buyPlan(t, large)
				periodEnd := common.GetTimestamp() + 30*86400
				logged := &strings.Builder{}
				previousWriter := gin.DefaultErrorWriter
				gin.DefaultErrorWriter = logged
				t.Cleanup(func() { gin.DefaultErrorWriter = previousWriter })
				for i, charged := range []struct {
					name     string
					priceId  string
					paid     int
					currency string
					plan     *model.SubscriptionPlan
					money    float64
					warned   bool
				}{
					{"the same plan", large.StripePriceId, 10000, "usd", large, 100, false},
					{"the same plan with a coupon", large.StripePriceId, 7550, "usd", large, 75.5, false},
					{"a free month", large.StripePriceId, 0, "usd", large, 0, false},
					{"the same plan in another currency", large.StripePriceId, 1500000, "jpy", large, 100, false},
					{"another plan", small.StripePriceId, 500, "usd", small, 5, false},
					{"another plan in another currency", small.StripePriceId, 460, "eur", small, 5, false},
					{"the old price of the plan", "price_old", 9000, "usd", large, 90, true},
					{"a line without a price", "", 9000, "usd", large, 90, false},
				} {
					for j, object := range renewal(fmt.Sprintf("in_charged_%d_%s", i, bought.subscription), bought.subscription, charged.paid, charged.currency, charged.priceId, periodEnd) {
						logged.Reset()
						assert.Equal(t, http.StatusOK, send("invoice.paid", object), charged.name)
						rows := subscriptions(t, bought.id)
						require.Len(t, rows, 2*i+j+2, charged.name)
						got := rows[len(rows)-1]
						assert.Equal(t, [2]int64{int64(charged.plan.Id), charged.plan.TotalAmount}, [2]int64{int64(got.PlanId), got.AmountTotal}, charged.name)
						assert.Equal(t, periodEnd+grace, got.EndTime, charged.name)
						var order model.SubscriptionOrder
						require.NoError(t, db.Where("user_id = ?", bought.id).Order("id desc").First(&order).Error)
						assert.Equal(t, charged.plan.Id, order.PlanId, charged.name)
						assert.InDelta(t, charged.money, order.Money, 1e-9, charged.name)
						var topUp model.TopUp
						require.NoError(t, db.Where("trade_no = ?", order.TradeNo).Take(&topUp).Error)
						assert.InDelta(t, charged.money, topUp.Money, 1e-9, charged.name)
						var commissions []model.InviteCommission
						require.NoError(t, db.Where("ref_type = ? AND ref_id = ?", model.InviteCommissionRefSubscription, order.Id).Find(&commissions).Error)
						if charged.money == 0 {
							assert.Empty(t, commissions, charged.name)
						} else if assert.Len(t, commissions, 1, charged.name) {
							assert.Equal(t, int64(charged.money*500000), commissions[0].BaseQuota, charged.name)
						}
						warning := strings.Contains(logged.String(), "[WARN]") && strings.Contains(logged.String(), "price_old") && strings.Contains(logged.String(), large.StripePriceId)
						assert.Equal(t, charged.warned, warning, "%s: %s", charged.name, logged.String())
					}
				}
			})

			// With the grace the old plan still runs when the new one begins.
			t.Run("a changed plan changes the group, and its end gives the first one back", func(t *testing.T) {
				vip := newPlan(t, func(plan *model.SubscriptionPlan) { plan.UpgradeGroup = "vip" })
				pro := newPlan(t, func(plan *model.SubscriptionPlan) { plan.UpgradeGroup = "pro" })
				bought := buyPlan(t, vip)
				group := func() (group string) {
					var user model.User
					require.NoError(t, db.Take(&user, bought.id).Error)
					return user.Group
				}
				assert.Equal(t, "vip", group())
				assert.Equal(t, http.StatusOK, send("invoice.paid", renewal("in_group_"+bought.subscription, bought.subscription, 2000, "usd", pro.StripePriceId, common.GetTimestamp()+30*86400)[0]))
				assert.Equal(t, "pro", group())
				rows := subscriptions(t, bought.id)
				require.Len(t, rows, 2)
				for i, want := range []string{"pro", "default"} {
					require.NoError(t, db.Model(&model.UserSubscription{}).Where("id = ?", rows[i].Id).Update("end_time", common.GetTimestamp()-10+int64(i)).Error)
					_, err := model.ExpireDueSubscriptions(10)
					require.NoError(t, err)
					assert.Equal(t, want, group())
				}
			})

			// The quota of a period is given once: the grace only lets the buyer use
			// what is left of it.
			t.Run("no quota is given anew in the grace", func(t *testing.T) {
				const week = 7 * 86400
				bought := buyPlan(t, newPlan(t, func(plan *model.SubscriptionPlan) {
					plan.DurationUnit, plan.CustomSeconds = model.SubscriptionDurationCustom, week
					plan.QuotaResetPeriod, plan.QuotaResetCustomSeconds = model.SubscriptionResetCustom, week
				}))
				start := common.GetTimestamp()
				assert.Equal(t, http.StatusOK, send("invoice.paid", renewal("in_reset_"+bought.subscription, bought.subscription, 2000, "usd", bought.plan.StripePriceId, start+week)[0]))
				rows := subscriptions(t, bought.id)
				require.Len(t, rows, 2)
				for _, row := range rows {
					assert.Zero(t, row.NextResetTime, row.Source)
					// The period ended an hour ago and its quota is used up.
					require.NoError(t, db.Model(&model.UserSubscription{}).Where("id = ?", row.Id).Updates(map[string]any{"start_time": row.StartTime - week - 3600, "end_time": row.EndTime - week - 3600, "amount_used": 1000}).Error)
				}
				_, err := model.PreConsumeUserSubscription("grace-"+bought.subscription, bought.id, "m", 0, 1)
				assert.ErrorIs(t, err, model.ErrSubscriptionQuotaInsufficient)
				require.NoError(t, db.Model(&model.UserSubscription{}).Where("user_id = ?", bought.id).Update("amount_used", 400).Error)
				_, err = model.PreConsumeUserSubscription("rest-"+bought.subscription, bought.id, "m", 0, 1)
				assert.NoError(t, err)
			})

			t.Run("an order from before payment_provider existed", func(t *testing.T) {
				bought := buy(t)
				require.NoError(t, db.Model(&model.SubscriptionOrder{}).Where("id = ?", bought.order.Id).Updates(map[string]any{"payment_provider": "", "status": common.TopUpStatusExpired}).Error)
				assert.Equal(t, http.StatusOK, send("invoice.paid", invoice("in_old_"+bought.subscription, "subscription_cycle", topLevel(bought.subscription))))
				assert.Len(t, subscriptions(t, bought.id), 2)
			})

			t.Run("other invoices renew nothing", func(t *testing.T) {
				bought := buy(t)
				epayOrder := "epay_" + bought.subscription
				require.NoError(t, (&model.SubscriptionOrder{UserId: bought.id, PlanId: bought.plan.Id, Money: 20, TradeNo: epayOrder, PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Insert())
				references["sub_of_an_epay_order"] = strconv.Quote(epayOrder)
				references["sub_of_another_shop"] = `"order-1"`
				references["sub_without_a_reference"] = "null"
				count := func(table any) (rows int64) {
					require.NoError(t, db.Model(table).Count(&rows).Error)
					return rows
				}
				ordersBefore, subscriptionsBefore := count(&model.SubscriptionOrder{}), count(&model.UserSubscription{})
				for name, object := range map[string]string{
					"a changed plan":                   invoice("in_update", "subscription_update", topLevel(bought.subscription)),
					"a changed plan, new shape":        invoice("in_update", "subscription_update", inParent(bought.subscription)),
					"one written by hand":              invoice("in_manual", "manual", `"subscription":null`),
					"one written by hand, new shape":   invoice("in_manual", "manual", `"parent":null`),
					"a subscription without a session": invoice("in_unknown", "subscription_cycle", topLevel("sub_unknown")),
					"a session of another shop":        invoice("in_shop", "subscription_cycle", topLevel("sub_of_another_shop")),
					"a session without a reference":    invoice("in_plain", "subscription_cycle", topLevel("sub_without_a_reference")),
					"an order of another gateway":      invoice("in_epay", "subscription_cycle", topLevel("sub_of_an_epay_order")),
					"no subscription named":            invoice("in_nameless", "subscription_cycle", `"parent":null`),
				} {
					for _, eventType := range []string{"invoice.paid", "invoice.payment_succeeded"} {
						assert.Equal(t, http.StatusOK, send(eventType, object), name)
						assert.Equal(t, ordersBefore, count(&model.SubscriptionOrder{}), name)
						assert.Equal(t, subscriptionsBefore, count(&model.UserSubscription{}), name)
					}
				}
			})

			// LockOrder holds within one server; between servers the database decides.
			t.Run("several servers at once", func(t *testing.T) {
				if dialect.kind == "sqlite" {
					t.Skip("one server only")
				}
				bought := buy(t)
				id := "in_shared_" + bought.subscription
				results := make([]error, 6)
				var servers sync.WaitGroup
				for i := range results {
					servers.Go(func() {
						results[i] = model.RenewStripeSubscription(&bought.order, model.StripeRenewal{InvoiceId: id, PlanId: bought.plan.Id, Money: 20})
					})
				}
				servers.Wait()
				for _, err := range results {
					assert.NoError(t, err)
				}
				assert.Len(t, subscriptions(t, bought.id), 2)
				var orders []model.SubscriptionOrder
				require.NoError(t, db.Where("trade_no = ?", id).Find(&orders).Error)
				require.Len(t, orders, 1)
				assert.Equal(t, common.TopUpStatusSuccess, orders[0].Status)
			})

			t.Run("Stripe or the database does not answer", func(t *testing.T) {
				bought := buy(t)
				lostReads := 0
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:lost_read", func(tx *gorm.DB) {
					if lostReads > 0 {
						lostReads--
						_ = tx.AddError(mysqldriver.ErrInvalidConn)
					}
				}))
				t.Cleanup(func() { require.NoError(t, db.Callback().Query().Remove("test:lost_read")) })
				pool := dbfault.Use(t, db)
				for i, failure := range []struct {
					name       string
					fail, stop func()
				}{
					{"Stripe is down", func() { stripeDown = true }, func() { stripeDown = false }},
					{"the first order cannot be read", func() { lostReads = 1 }, func() {}},
					// The order of the renewal is stored, its credit is not, or
					// nobody knows.
					{"cut short before the credit", func() { pool.SkipCommits, pool.LoseCommit, pool.Applied = 1, true, false }, func() {}},
					{"cut short after the credit", func() { pool.SkipCommits, pool.LoseCommit, pool.Applied = 1, true, true }, func() {}},
				} {
					renewal := invoice(fmt.Sprintf("in_%d_%s", i, bought.subscription), "subscription_cycle", topLevel(bought.subscription))
					failure.fail()
					assert.Equal(t, http.StatusInternalServerError, send("invoice.paid", renewal), failure.name)
					failure.stop()
					assert.Zero(t, lostReads, failure.name)
					assert.False(t, pool.LoseCommit, failure.name)
					if !pool.Applied {
						assert.Len(t, subscriptions(t, bought.id), i+1, failure.name)
					}
					for range 2 {
						assert.Equal(t, http.StatusOK, send("invoice.paid", renewal), failure.name)
						assert.Len(t, subscriptions(t, bought.id), i+2, failure.name)
					}
				}
			})
		})
	}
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
	pool := dbfault.Use(t, db)
	assign := func() string {
		return topUpPromotionRequest(AdminBindSubscription, http.MethodPost, fmt.Sprintf(`{"user_id":%d,"plan_id":%d}`, topUpPromotionTestUser, plan.Id)).Body.String()
	}

	const unknown = "it is unknown whether this took effect"
	pool.LoseBegins = 1
	assert.NotContains(t, assign(), unknown, "nothing was changed, so an ordinary error")
	pool.SetMaxOpenConns(2) // the clock of the database takes a second connection
	pool.LoseCommit = true
	assert.Contains(t, assign(), `"message_key":"The connection to the database was lost, so `+unknown+`. Check the current state before trying again."`)
	assert.False(t, pool.LoseCommit)
}
