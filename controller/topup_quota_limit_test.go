package controller

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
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
			name:        "token amount preserves fractional price units",
			displayType: operation_setting.QuotaDisplayTypeTokens,
			amount:      2_147_500_001,
			wantQuota:   2_147_500_001,
		},
		{
			name:        "token amount above legacy int32 range",
			displayType: operation_setting.QuotaDisplayTypeTokens,
			amount:      4_294_500_000,
			wantQuota:   4_294_500_000,
		},
		{name: "wallet limit in tokens", displayType: operation_setting.QuotaDisplayTypeTokens, amount: common.MaxWalletQuota, wantQuota: common.MaxWalletQuota},
		{name: "one token over the wallet limit", displayType: operation_setting.QuotaDisplayTypeTokens, amount: common.MaxWalletQuota + 1, wantErr: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.GetGeneralSetting().QuotaDisplayType = tc.displayType
			quantity, err := parseTopUpQuantity(0, tc.amount)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantQuota, quantity.quota)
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

	_, err := parseTopUpQuantity(0, maxAmount)
	require.NoError(t, err)
	_, err = parseTopUpQuantity(0, maxAmount+1)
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

func TestStripeMinimumInTokenMode(t *testing.T) {
	confirmPaymentComplianceForTest(t)
	oldQuota, oldDisplay := common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType
	oldMethods, oldMin := operation_setting.PayMethods, setting.StripeMinTopUp
	oldKey, oldSecret, oldPrice := setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId
	t.Cleanup(func() {
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = oldQuota, oldDisplay
		operation_setting.PayMethods, setting.StripeMinTopUp = oldMethods, oldMin
		setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = oldKey, oldSecret, oldPrice
	})
	common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = 500000, operation_setting.QuotaDisplayTypeTokens
	setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = "sk_test_fixture", "whsec_fixture", "price_local"
	setting.StripeMinTopUp = 2
	for _, tc := range []struct{ configured, want string }{
		{"", "1000000"}, {"1", "1000000"}, {"2000000", "2000000"},
	} {
		operation_setting.PayMethods = nil
		if tc.configured != "" {
			operation_setting.PayMethods = []map[string]string{{"type": "stripe", "min_topup": tc.configured}}
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		GetTopUpInfo(c)
		var response struct {
			Data struct {
				StripeMin int64               `json:"stripe_min_topup"`
				Methods   []map[string]string `json:"pay_methods"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(w.Body.Bytes(), &response))
		assert.Equal(t, int64(1000000), response.Data.StripeMin)
		require.NotEmpty(t, response.Data.Methods)
		assert.Equal(t, tc.want, response.Data.Methods[0]["min_topup"])
		if tc.configured != "" {
			assert.Equal(t, tc.configured, operation_setting.PayMethods[0]["min_topup"])
		}
	}
}

func TestWaffoTopUpQuotes(t *testing.T) {
	oldDB, oldLog, oldRedis := model.DB, model.LOG_DB, common.RedisEnabled
	oldType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldQuota, oldDisplay := common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType
	oldPancakePrice, oldPancakeMin, oldPancakeFee := setting.WaffoPancakeUnitPrice, setting.WaffoPancakeMinTopUp, setting.WaffoPancakeFeePassThrough
	oldUnit, oldMin, oldCurrency := setting.WaffoUnitPrice, setting.WaffoMinTopUp, setting.WaffoCurrency
	oldDiscounts, oldRatio := operation_setting.GetPaymentSetting().AmountDiscount, common.TopupGroupRatio2JSONString()
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled = oldDB, oldLog, oldRedis
		common.SetDatabaseTypes(oldType, oldLogType)
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = oldQuota, oldDisplay
		setting.WaffoUnitPrice, setting.WaffoMinTopUp, setting.WaffoCurrency = oldUnit, oldMin, oldCurrency
		setting.WaffoPancakeUnitPrice, setting.WaffoPancakeMinTopUp, setting.WaffoPancakeFeePassThrough = oldPancakePrice, oldPancakeMin, oldPancakeFee
		operation_setting.GetPaymentSetting().AmountDiscount = oldDiscounts
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(oldRatio))
	})
	common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = 500000, operation_setting.QuotaDisplayTypeTokens
	setting.WaffoUnitPrice, setting.WaffoMinTopUp = 1, 200000
	setting.WaffoPancakeUnitPrice, setting.WaffoPancakeMinTopUp, setting.WaffoPancakeFeePassThrough = 1, 500000, false
	operation_setting.GetPaymentSetting().AmountDiscount = nil
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1}`))
	db := setupModelListControllerTestDB(t)
	user := model.User{Username: "waffo-currency", Group: "default"}
	require.NoError(t, db.Create(&user).Error)
	request := func(handler gin.HandlerFunc, amount int) string {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("id", user.Id)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"amount":%d}`, amount)))
		handler(c)
		return rec.Body.String()
	}
	info := request(GetTopUpInfo, 0)
	assert.Contains(t, info, `"waffo_min_topup":200000`)
	assert.Contains(t, info, `"waffo_pancake_min_topup":500000`)
	assert.Contains(t, request(RequestWaffoPancakeAmount, 499999), "cannot be less than 500000")
	assert.Contains(t, request(RequestWaffoPancakeAmount, 500000), `"data":"1.00"`)
	// 1.005 must use the same cent rounding as the checkout request.
	assert.Contains(t, request(RequestWaffoPancakeAmount, 502500), `"data":"1.01"`)
	// Stop before the SDK call and inspect the order retained for reconciliation.
	confirmPaymentComplianceForTest(t)
	merchant, key := setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey
	product, store := setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID
	t.Cleanup(func() {
		setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = merchant, key
		setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID = product, store
	})
	setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = "local", "unused"
	setting.WaffoPancakeProductID, setting.WaffoPancakeStoreID = "test", ""
	require.NoError(t, db.AutoMigrate(&model.TopUp{}))
	request(RequestWaffoPancakePay, 502500)
	var order model.TopUp
	require.NoError(t, db.Where("user_id = ?", user.Id).First(&order).Error)
	assert.Equal(t, 1.01, order.Money)
	require.NotNil(t, order.CreditQuota)
	assert.Equal(t, 502500, *order.CreditQuota)

	setting.WaffoCurrency = "USD"
	assert.Contains(t, request(RequestWaffoAmount, 199999), "cannot be less than 200000")
	assert.Contains(t, request(RequestWaffoAmount, 750000), `"data":"1.50"`)
	setting.WaffoCurrency = "JPY"
	assert.Contains(t, request(RequestWaffoAmount, 750000), `"data":"2"`)
	assert.Contains(t, request(RequestWaffoAmount, 200000), "Payment amount is too low")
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
	oldQuota, oldDisplay := common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType
	oldRatio := common.TopupGroupRatio2JSONString()
	oldPrice, oldMin := setting.StripeUnitPrice, setting.StripeMinTopUp
	oldDiscounts := operation_setting.GetPaymentSetting().AmountDiscount
	t.Cleanup(func() {
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = oldQuota, oldDisplay
		setting.StripeUnitPrice, setting.StripeMinTopUp = oldPrice, oldMin
		operation_setting.GetPaymentSetting().AmountDiscount = oldDiscounts
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(oldRatio))
	})
	common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = 500000, operation_setting.QuotaDisplayTypeUSD
	setting.StripeUnitPrice, setting.StripeMinTopUp = 1, 1
	operation_setting.GetPaymentSetting().AmountDiscount = nil
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"vip":2,"free":0,"bonus":4}`))
	for _, amount := range []int64{2147, 2148} {
		q, err := quoteStripeTopUp(0, amount, "vip")
		require.NoError(t, err)
		assert.Equal(t, int(amount)*1000000, q.creditQuota)
	}
	q, err := quoteStripeTopUp(0, 1, "free")
	require.NoError(t, err)
	assert.Equal(t, 500000, q.creditQuota)
	common.QuotaPerUnit = 1.5
	q, err = quoteStripeTopUp(0, 1, "vip")
	require.NoError(t, err)
	assert.Equal(t, 3, q.creditQuota)
	common.QuotaPerUnit = 0.25
	q, err = quoteStripeTopUp(0, 1, "bonus")
	require.NoError(t, err)
	assert.Equal(t, 1, q.creditQuota)
	_, err = quoteStripeTopUp(0, 1, "free")
	require.Error(t, err)
	common.QuotaPerUnit = common.MaxWalletQuota
	_, err = quoteStripeTopUp(0, 1, "vip")
	require.Error(t, err)
}

func TestTokenTopUpSettlement(t *testing.T) {
	oldDB, oldLog, oldRedis := model.DB, model.LOG_DB, common.RedisEnabled
	oldType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldQuota, oldDisplay := common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType
	oldPrice, oldMin := operation_setting.Price, operation_setting.MinTopUp
	oldDiscounts := operation_setting.GetPaymentSetting().AmountDiscount
	oldRatio := common.TopupGroupRatio2JSONString()
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled = oldDB, oldLog, oldRedis
		common.SetDatabaseTypes(oldType, oldLogType)
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = oldQuota, oldDisplay
		operation_setting.Price, operation_setting.MinTopUp = oldPrice, oldMin
		operation_setting.GetPaymentSetting().AmountDiscount = oldDiscounts
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(oldRatio))
	})
	setupEpayCallbackTest(t)
	operation_setting.GetPaymentSetting().AmountDiscount = nil
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1}`))
	operation_setting.EpayKey = "test-key"
	operation_setting.GetPaymentSetting().EpaySignType = operation_setting.EpaySignTypeMD5
	operation_setting.Price, operation_setting.MinTopUp = 1, 1
	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeTokens
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.TopUp{}, &model.Log{}))
	user := model.User{Username: "token-topup", Group: "default", Quota: 7}
	require.NoError(t, db.Create(&user).Error)
	submit := func(amount int64) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("id", user.Id)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/user/pay", strings.NewReader(fmt.Sprintf(`{"amount":%d,"payment_method":"alipay"}`, amount)))
		c.Request.Header.Set("Content-Type", "application/json")
		RequestEpay(c)
		return rec
	}
	for _, manual := range []bool{false, true} {
		before := user.Quota
		rec := submit(750000)
		require.Contains(t, rec.Body.String(), `"money":"1.50"`)
		var order model.TopUp
		require.NoError(t, db.Last(&order).Error)
		assert.Equal(t, 1.5, order.Money)
		if manual {
			// The credit must not depend on a later change of the display type or rate.
			common.QuotaPerUnit = 1000000
			operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
			require.NoError(t, model.ManualCompleteTopUp(order.TradeNo, "127.0.0.1"))
		} else {
			done, err := model.RechargeEpay(order.TradeNo, "alipay", "127.0.0.1", nil)
			require.NoError(t, err)
			assert.False(t, done)
		}
		done, err := model.RechargeEpay(order.TradeNo, "alipay", "127.0.0.1", nil)
		require.NoError(t, err)
		assert.True(t, done)
		require.NoError(t, db.First(&user, user.Id).Error)
		assert.Equal(t, before+750000, user.Quota)
		require.NoError(t, db.First(&order, order.Id).Error)
		history, err := common.Marshal(topUpHistory([]*model.TopUp{&order}))
		require.NoError(t, err)
		var items []struct {
			Amount      float64 `json:"amount"`
			CreditQuota int     `json:"credit_quota"`
			TradeNo     string  `json:"trade_no"`
		}
		require.NoError(t, common.Unmarshal(history, &items))
		require.Len(t, items, 1)
		assert.Equal(t, 1.5, items[0].Amount)
		assert.Equal(t, 750000, items[0].CreditQuota)
		assert.Equal(t, order.TradeNo, items[0].TradeNo)
	}
	common.QuotaPerUnit = 500000
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeTokens
	require.NoError(t, db.Model(&user).Update("quota", common.MaxWalletQuota-600000).Error)
	assert.Contains(t, submit(750000).Body.String(), "Top-up quota limit exceeded")
	var count int64
	require.NoError(t, db.Model(&model.TopUp{}).Count(&count).Error)
	assert.Equal(t, int64(2), count)
}

func TestStripeCheckoutQuote(t *testing.T) {
	oldAdaptor := stripeAdaptor
	stripeAdaptor = &StripeAdaptor{}
	t.Cleanup(func() { stripeAdaptor = oldAdaptor })
	oldDB, oldLog, oldRedis := model.DB, model.LOG_DB, common.RedisEnabled
	oldType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldQuota, oldDisplay := common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType
	oldKey, oldSecret, oldPrice := setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId
	oldUnit, oldMin := setting.StripeUnitPrice, setting.StripeMinTopUp
	oldDiscounts := operation_setting.GetPaymentSetting().AmountDiscount
	oldRatio, oldBackend := common.TopupGroupRatio2JSONString(), stripe.GetBackend(stripe.APIBackend)
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled = oldDB, oldLog, oldRedis
		common.SetDatabaseTypes(oldType, oldLogType)
		common.QuotaPerUnit, operation_setting.GetGeneralSetting().QuotaDisplayType = oldQuota, oldDisplay
		setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = oldKey, oldSecret, oldPrice
		setting.StripeUnitPrice, setting.StripeMinTopUp = oldUnit, oldMin
		operation_setting.GetPaymentSetting().AmountDiscount = oldDiscounts
		stripe.SetBackend(stripe.APIBackend, oldBackend)
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(oldRatio))
	})
	confirmPaymentComplianceForTest(t)
	setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = "sk_test_fixture", "whsec_fixture", "price_local"
	common.QuotaPerUnit, setting.StripeUnitPrice, setting.StripeMinTopUp = 500000, 1, 1
	operation_setting.GetPaymentSetting().AmountDiscount = map[int]float64{100: 0.9, 200: 0.9, 1500000: 0.8}
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1,"vip":1.5}`))
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.TopUp{}, &model.Log{}))
	user := model.User{Username: "stripe-checkout", Group: "default", Quota: 7, AffCode: "new"}
	require.NoError(t, db.Create(&user).Error)

	// Capture the SDK's actual form and calculate the subtotal as Stripe would.
	forms := make(chan url.Values, 8)
	var sessions, yenReads atomic.Int64
	expired := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/prices/price_local":
			_, _ = io.WriteString(w, `{"id":"price_local","active":true,"type":"one_time","billing_scheme":"per_unit","currency":"usd","unit_amount":100,"product":"prod_test","tax_behavior":"exclusive"}`)
		case "GET /v1/prices/price_dinar":
			_, _ = io.WriteString(w, `{"id":"price_dinar","active":true,"type":"one_time","billing_scheme":"per_unit","currency":"kwd","unit_amount":1000,"product":"prod_test"}`)
		case "GET /v1/prices/price_restricted":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"No read permission"}}`)
		case "GET /v1/prices/price_yen":
			yenReads.Add(1)
			_, _ = io.WriteString(w, `{"id":"price_yen","active":true,"type":"one_time","billing_scheme":"per_unit","currency":"jpy","unit_amount":85,"product":"prod_test"}`)
		case "GET /v1/prices/price_fraction":
			_, _ = io.WriteString(w, `{"id":"price_fraction","active":true,"type":"one_time","billing_scheme":"per_unit","currency":"usd","unit_amount":null,"unit_amount_decimal":"0.5","product":"prod_test","tax_behavior":"exclusive"}`)
		case "POST /v1/checkout/sessions":
			if r.ParseForm() != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			forms <- r.PostForm
			quantity, _ := strconv.ParseInt(r.PostForm.Get("line_items[0][quantity]"), 10, 64)
			unit, _ := strconv.ParseInt(r.PostForm.Get("line_items[0][price_data][unit_amount]"), 10, 64)
			if r.PostForm.Get("line_items[0][price]") == "price_local" {
				unit = 100
			}
			_, _ = fmt.Fprintf(w, `{"id":"cs_test_%d","status":"open","currency":"usd","amount_subtotal":%d,"url":"https://example.invalid/pay"}`, sessions.Add(1), unit*quantity)
		default:
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/expire") {
				expired <- r.URL.Path
				_, _ = io.WriteString(w, `{"status":"expired"}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		URL: stripe.String(server.URL), HTTPClient: server.Client(), MaxNetworkRetries: stripe.Int64(0),
	}))

	request := func(handler gin.HandlerFunc, amount int64) string {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Set("id", user.Id)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(fmt.Sprintf(`{"amount":%d,"payment_method":"stripe"}`, amount)))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		return rec.Body.String()
	}
	for _, tc := range []struct {
		name, display, group string
		price                float64
		amount               int64
		quote, inlineCents   string
		credit               int
	}{
		{"discount", operation_setting.QuotaDisplayTypeUSD, "default", 1, 100, "90.00", "9000", 50000000},
		{"group and discount", operation_setting.QuotaDisplayTypeUSD, "vip", 1, 100, "135.00", "13500", 75000000},
		{"token minimum", operation_setting.QuotaDisplayTypeTokens, "default", 1, 500000, "1.00", "", 500000},
		{"fractional unit", operation_setting.QuotaDisplayTypeTokens, "default", 1, 750000, "1.50", "150", 750000},
		{"token discount", operation_setting.QuotaDisplayTypeTokens, "default", 1, 1500000, "2.40", "240", 1500000},
		{"fractional price", operation_setting.QuotaDisplayTypeUSD, "default", 0.005, 200, "0.90", "90", 100000000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.GetGeneralSetting().QuotaDisplayType = tc.display
			if tc.price != 1 {
				setting.StripeUnitPrice, setting.StripePriceId = tc.price, "price_fraction"
				t.Cleanup(func() { setting.StripeUnitPrice, setting.StripePriceId = 1, "price_local" })
			}
			require.NoError(t, db.Model(&user).Update("group", tc.group).Error)
			require.JSONEq(t, fmt.Sprintf(`{"message":"success","data":%q}`, tc.quote), request(RequestStripeAmount, tc.amount))
			require.Contains(t, request(RequestStripePay, tc.amount), "https://example.invalid/pay")
			require.Len(t, forms, 1)
			form := <-forms
			assert.Equal(t, "1", form.Get("line_items[0][quantity]"))
			if tc.inlineCents == "" {
				assert.Equal(t, "price_local", form.Get("line_items[0][price]"))
			} else {
				assert.Empty(t, form.Get("line_items[0][price]"))
				assert.Equal(t, "prod_test", form.Get("line_items[0][price_data][product]"))
				assert.Equal(t, "usd", form.Get("line_items[0][price_data][currency]"))
				assert.Equal(t, "exclusive", form.Get("line_items[0][price_data][tax_behavior]"))
				assert.Equal(t, tc.inlineCents, form.Get("line_items[0][price_data][unit_amount]"))
			}
			var order model.TopUp
			require.NoError(t, db.Where("user_id = ?", user.Id).Last(&order).Error)
			assert.Equal(t, stripeTradeNo(fmt.Sprintf("cs_test_%d", sessions.Load())), order.TradeNo)
			// History and fulfillment must both honor the original quote.
			common.QuotaPerUnit = 1000000
			t.Cleanup(func() { common.QuotaPerUnit = 500000 })
			history := topUpHistory([]*model.TopUp{&order})
			require.NotNil(t, history[0].CreditQuota)
			assert.Equal(t, tc.credit, *history[0].CreditQuota)
			assert.Equal(t, tc.quote, fmt.Sprintf("%.2f", history[0].Money))
			assert.Equal(t, float64(tc.credit)/500000, history[0].Amount)
			before := user.Quota
			require.NoError(t, model.Recharge(order.TradeNo, "cus_fixture", "127.0.0.1", nil))
			require.NoError(t, db.First(&user, user.Id).Error)
			assert.Equal(t, before+tc.credit, user.Quota)
		})
	}

	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeTokens
	assert.Contains(t, request(RequestStripeAmount, 5000000000), `"10000.00"`)
	for _, handler := range []gin.HandlerFunc{RequestStripeAmount, RequestStripePay} {
		assert.Contains(t, request(handler, 499999), "cannot be less than 500000")
		assert.Contains(t, request(handler, 5000000001), "cannot exceed 5000000000")
	}
	// A missing webhook secret or unconfirmed terms would prevent fulfillment.
	for _, disabled := range []string{"webhook", "terms"} {
		t.Run(disabled, func(t *testing.T) {
			if disabled == "webhook" {
				setting.StripeWebhookSecret = ""
				t.Cleanup(func() { setting.StripeWebhookSecret = "whsec_fixture" })
			} else {
				operation_setting.GetPaymentSetting().ComplianceConfirmed = false
				t.Cleanup(func() { operation_setting.GetPaymentSetting().ComplianceConfirmed = true })
			}
			before := sessions.Load()
			for _, handler := range []gin.HandlerFunc{RequestStripeAmount, RequestStripePay} {
				assert.Contains(t, request(handler, 750000), "Unsupported payment channel")
			}
			assert.Equal(t, before, sessions.Load())
		})
	}
	// The configured Price and the adjusted subtotal use thousandths of a dinar.
	setting.StripePriceId = "price_dinar"
	q, err := quoteStripeTopUp(0, 750000, "default")
	require.NoError(t, err)
	item, err := q.lineItem(t.Context())
	require.NoError(t, err)
	require.NotNil(t, item.PriceData)
	assert.Equal(t, stripe.Int64(1500), item.PriceData.UnitAmount)
	// Without Prices read permission the direct Price still works, while
	// adjusted charges cannot be quoted or paid.
	setting.StripeUnitPrice, setting.StripePriceId = 1.50, "price_restricted"
	require.JSONEq(t, `{"message":"success","data":"1.50"}`, request(RequestStripeAmount, 500000))
	assert.Contains(t, request(RequestStripeAmount, 750000), "Failed to start payment")
	setting.StripeUnitPrice = 2
	assert.Contains(t, request(RequestStripeAmount, 750000), "Failed to start payment")
	// With whole-yen prices, 1.5 units at 85 JPY cannot be charged as 127.50.
	setting.StripeUnitPrice, setting.StripePriceId = 85, "price_yen"
	for _, tokens := range []int64{750000, 1250000} {
		assert.Contains(t, request(RequestStripeAmount, tokens), "Invalid top-up amount")
	}
	assert.Equal(t, int64(1), yenReads.Load())
	assert.Contains(t, request(RequestStripePay, 750000), "Failed to start payment")
	require.JSONEq(t, `{"message":"success","data":"85.00"}`, request(RequestStripeAmount, 500000))
	setting.StripeUnitPrice, setting.StripePriceId = 1, "price_local"
	require.JSONEq(t, `{"message":"success","data":"1.50"}`, request(RequestStripeAmount, 750000))

	setting.StripeUnitPrice = 2
	assert.Contains(t, request(RequestStripePay, 750000), "Failed to start payment")
	assert.Contains(t, request(RequestStripePay, 500000), "Failed to start payment")
	require.Len(t, expired, 1)
	assert.Equal(t, fmt.Sprintf("/v1/checkout/sessions/cs_test_%d/expire", sessions.Load()), <-expired)
	// The wallet can fit the raw token amount but not the group-adjusted credit.
	setting.StripeUnitPrice = 1
	require.NoError(t, db.Model(&user).Updates(map[string]any{"group": "vip", "quota": common.MaxWalletQuota - 600000}).Error)
	for _, handler := range []gin.HandlerFunc{RequestStripeAmount, RequestStripePay} {
		assert.Contains(t, request(handler, 500000), "Top-up quota limit exceeded")
	}
	var count int64
	require.NoError(t, db.Model(&model.TopUp{}).Where("user_id = ?", user.Id).Count(&count).Error)
	assert.Equal(t, int64(6), count)
}

func TestStripeMinorAmount(t *testing.T) {
	for _, tc := range []struct {
		currency stripe.Currency
		amount   string
		want     int64
	}{
		{"usd", "1.50", 150},
		{"kwd", "1.00", 1000},
		{"bhd", "1.23", 1230},
		{"jod", "1.23", 1230},
		{"omr", "1.23", 1230},
		{"tnd", "1.23", 1230},
		{"jpy", "150", 150},
		{"jpy", "1.50", 0},
		{"ugx", "150", 15000},
		{"isk", "1.50", 0},
		{"usd", "92233720368547758.08", 0},
	} {
		amount, err := decimal.NewFromString(tc.amount)
		require.NoError(t, err)
		minor, err := stripeMinorAmount(amount, tc.currency)
		if tc.want == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tc.want, minor)
	}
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
		stripeSecret, stripeWebhookSecret, stripePrice            string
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
		setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId,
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
		setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = previous.stripeSecret, previous.stripeWebhookSecret, previous.stripePrice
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
	setting.StripeApiSecret, setting.StripeWebhookSecret, setting.StripePriceId = "sk_test_synthetic", "whsec_synthetic", "price_synthetic"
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

// A quote and the order created from the same request agree on every gateway:
// the order stores the quoted pay money and the applied offer, and Stripe is
// asked to charge that money.
func TestTopUpPromotionQuoteMatchesOrder(t *testing.T) {
	var charged string
	useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"id":"price_synthetic","object":"price","active":true,"type":"one_time","billing_scheme":"per_unit","currency":"usd","unit_amount":800,"product":"prod_synthetic"}`))
			return
		}
		assert.NoError(t, r.ParseForm())
		cents, err := strconv.Atoi(r.PostForm.Get("line_items[0][price_data][unit_amount]"))
		if err != nil { // the configured Price
			quantity, err := strconv.Atoi(r.PostForm.Get("line_items[0][quantity]"))
			assert.NoError(t, err)
			cents = 800 * quantity
		}
		charged = decimal.New(int64(cents), -2).StringFixed(2)
		_, _ = fmt.Fprintf(w, `{"id":"cs_test_synthetic","object":"checkout.session","currency":"usd","amount_subtotal":%d,"url":"https://checkout.example.invalid/cs_test_synthetic"}`, cents)
	})

	const discount, bonus = "bbbbbbbbbbbbbbb1", "bbbbbbbbbbbbbbb2"
	cases := []struct {
		name        string
		quote, pay  gin.HandlerFunc
		method      string
		newUser     bool // or one who gets the bonus only
		wantOffer   string
		wantData    string
		wantRegular string
	}{
		{name: "epay", quote: RequestAmount, pay: RequestEpay, method: "alipay", newUser: true, wantOffer: discount, wantData: "336.00", wantRegular: "420.00"},
		{name: "waffo", quote: RequestWaffoAmount, pay: RequestWaffoPay, newUser: true, wantOffer: discount, wantData: "48.00", wantRegular: "60.00"},
		{name: "waffo pancake", quote: RequestWaffoPancakeAmount, pay: RequestWaffoPancakePay, newUser: true, wantOffer: discount, wantData: "48.00", wantRegular: "60.00"},
		{name: "stripe", quote: RequestStripeAmount, pay: RequestStripePay, method: "stripe", newUser: true, wantOffer: discount, wantData: "384.00", wantRegular: "480.00"},
		{name: "epay with a bonus", quote: RequestAmount, pay: RequestEpay, method: "alipay", wantOffer: bonus, wantData: "420.00", wantRegular: "420.00"},
		{name: "stripe with a bonus", quote: RequestStripeAmount, pay: RequestStripePay, method: "stripe", wantOffer: bonus, wantData: "480.00", wantRegular: "480.00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)
			if !tc.newUser {
				require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 10, Money: 70, TradeNo: "earlier", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Error)
			}

			recorder := topUpPromotionRequest(tc.quote, http.MethodPost, `{"amount":60}`)
			var quote struct {
				Message   string              `json:"message"`
				Data      string              `json:"data"`
				Promotion topUpPromotionQuote `json:"promotion"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &quote), recorder.Body.String())
			require.Equal(t, "success", quote.Message, recorder.Body.String())
			assert.Equal(t, tc.wantData, quote.Data)
			want := topUpPromotionQuote{
				ActivityId: "aaaaaaaaaaaaaaa1", ActivityName: "Double 12", OfferId: tc.wantOffer, Kind: operation_setting.TopUpPromotionKindDiscount,
				Rate: 0.8, NewUsersOnly: true, EndsAt: 4102444800, RegularMoney: tc.wantRegular,
			}
			wantRateBp := 8000
			if tc.wantOffer == bonus {
				want.Kind, want.Rate, want.NewUsersOnly = operation_setting.TopUpPromotionKindBonus, 0, false
				want.Bonus, want.BonusQuota, wantRateBp = 5, 2_500_000, 0
			}
			assert.Equal(t, want, quote.Promotion)

			recorder = topUpPromotionRequest(tc.pay, http.MethodPost, fmt.Sprintf(`{"amount":60,"payment_method":%q}`, tc.method))
			// Waffo and Waffo Pancake fail after storing the order (no API key, no store).
			if tc.method != "" {
				assert.Contains(t, recorder.Body.String(), `"message":"success"`)
			}
			if tc.method == "stripe" {
				assert.Equal(t, quote.Data, charged)
			}
			var order model.TopUp
			require.NoError(t, db.Where("user_id = ?", topUpPromotionTestUser).Last(&order).Error)
			assert.Equal(t, quote.Data, strconv.FormatFloat(order.PaymentAmount(), 'f', 2, 64), "the order charges what the quote showed")
			require.NotNil(t, order.CreditQuota)
			assert.Equal(t, 60*500000, *order.CreditQuota, "the regular credit, without the bonus")
			assert.Equal(t, "aaaaaaaaaaaaaaa1", order.PromotionActivityId)
			assert.Equal(t, tc.wantOffer, order.PromotionOfferId)
			assert.Equal(t, "Double 12", order.PromotionName)
			assert.Equal(t, want.Kind, order.PromotionKind)
			assert.Equal(t, wantRateBp, order.PromotionRateBp)
			assert.Equal(t, int64(want.BonusQuota), order.PromotionBonusQuota)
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

// An unpaid order keeps its price for a few minutes only. Paid later, the money
// buys what it buys at the price of then, so orders placed before a price rise
// or during an activity cannot be paid at leisure.
func TestLatePaymentIsCreditedAtTheCurrentPrice(t *testing.T) {
	const discountActivity = `{"id":"aaaaaaaaaaaaaaa1","name":"A","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"bbbbbbbbbbbbbbb1","kind":"discount","min_amount":1,"max_amount":0,"rate":0.5,"bonus":0,"once_per_user":%t,"new_users_only":false}]}`
	const bonusActivity = `{"id":"aaaaaaaaaaaaaaa1","name":"A","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"bbbbbbbbbbbbbbb1","kind":"bonus","min_amount":1,"max_amount":0,"rate":0,"bonus":%d,"once_per_user":false,"new_users_only":false}]}`
	const unit = 500000
	activities := func(format string, value any) string { return "[" + fmt.Sprintf(format, value) + "]" }
	tests := []struct {
		name       string
		amount     int
		activities string
		discount   map[int]float64
		age        int64 // minutes between the order and the payment
		minutes    int   // how long an order keeps its price
		change     func(t *testing.T, db *gorm.DB)
		want       float64 // units credited with the bonus
		wantUnits  float64 // units the order counts as, without the bonus
		wantStatus string
		wantLog    string
	}{
		{name: "paid in time", amount: 100, age: 4, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1 }, want: 100, wantUnits: 100},
		{name: "paid late after a rise", amount: 100, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1 }, want: 88, wantUnits: 88, wantLog: "The price went up before this order was paid"},
		{name: "a rise applies at once", amount: 100, age: 0, minutes: 0, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1 }, want: 88, wantUnits: 88, wantLog: "The price went up before this order was paid"},
		{name: "what is bought is no whole number", amount: 10, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1 }, want: 8.8, wantUnits: 8.8, wantLog: "The price went up before this order was paid"},
		{name: "paid late at the same price", amount: 33, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {}, want: 33, wantUnits: 33},
		{name: "paid late after a fall", amount: 100, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 0.5 }, want: 100, wantUnits: 100},
		{name: "the group pays more now", amount: 100, age: 90, minutes: 5, change: func(t *testing.T, _ *gorm.DB) {
			require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":2}`))
		}, want: 50, wantUnits: 50, wantLog: "The price went up before this order was paid"},
		{name: "the amount discount was removed", amount: 100, discount: map[int]float64{100: 0.88}, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.GetPaymentSetting().AmountDiscount = map[int]float64{}
		}, want: 88, wantUnits: 88, wantLog: "The price went up before this order was paid"},
		{name: "the discount activity ended", amount: 100, activities: activities(discountActivity, false), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions("[]")
		}, want: 50, wantUnits: 50, wantStatus: model.TopUpPromotionStatusForfeitedLate, wantLog: "paid after the offer had changed or ended"},
		{name: "the discount activity still runs", amount: 100, activities: activities(discountActivity, false), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {}, want: 100, wantUnits: 100, wantStatus: model.TopUpPromotionStatusApplied},
		{name: "the offer was used on another order", amount: 100, activities: activities(discountActivity, true), age: 90, minutes: 5, change: func(t *testing.T, db *gorm.DB) {
			require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 1, Money: 1, TradeNo: "other", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess, PromotionOfferId: "bbbbbbbbbbbbbbb1", PromotionStatus: model.TopUpPromotionStatusApplied}).Error)
		}, want: 50, wantUnits: 100, wantStatus: model.TopUpPromotionStatusForfeitedUsed, wantLog: "this offer was already used"},
		{name: "the bonus activity ended", amount: 100, activities: activities(bonusActivity, 10), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions("[]")
		}, want: 100, wantUnits: 100, wantStatus: model.TopUpPromotionStatusForfeitedLate, wantLog: "paid after the offer had changed or ended"},
		{name: "the bonus was lowered and the price raised", amount: 100, activities: activities(bonusActivity, 10), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions(activities(bonusActivity, 4))
			operation_setting.Price = 1
		}, want: 91.52, wantUnits: 88, wantStatus: model.TopUpPromotionStatusApplied, wantLog: "The price went up before this order was paid"},
		{name: "its own once-per-user discount still counts", amount: 100, activities: activities(discountActivity, true), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1 }, want: 88, wantUnits: 88, wantStatus: model.TopUpPromotionStatusApplied, wantLog: "The price went up before this order was paid"},
		{name: "a once-per-user discount it was not placed with", amount: 100, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions(activities(discountActivity, true))
			operation_setting.Price = 1
		}, want: 88, wantUnits: 88, wantLog: "The price went up before this order was paid"},
		{name: "everybody pays less now", amount: 100, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions(activities(discountActivity, false))
			operation_setting.Price = 1
		}, want: 100, wantUnits: 100},
		{name: "a bonus activity is no higher price", amount: 100, discount: map[int]float64{100: 0.9}, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions(activities(bonusActivity, 20))
		}, want: 100, wantUnits: 100},
		{name: "a bonus comes in place of the discount", amount: 100, activities: activities(bonusActivity, 20), discount: map[int]float64{100: 0.9}, age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) { operation_setting.Price = 1.25 }, want: 96, wantUnits: 80, wantStatus: model.TopUpPromotionStatusApplied, wantLog: "The price went up before this order was paid"},
		{name: "a discount is worth more than the bonus now", amount: 100, activities: activities(bonusActivity, 25), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions(activities(bonusActivity, 50)) // more than the order was promised
			operation_setting.GetPaymentSetting().AmountDiscount = map[int]float64{100: 0.5}
			operation_setting.Price = 1.76
		}, want: 100, wantUnits: 80, wantStatus: model.TopUpPromotionStatusApplied, wantLog: "The price went up before this order was paid"},
		{name: "the bonus ended and the price is unknown", amount: 100, activities: activities(bonusActivity, 20), age: 90, minutes: 5, change: func(*testing.T, *gorm.DB) {
			operation_setting.LoadTopUpPromotions("[]")
			operation_setting.Price = 0
		}, want: 100, wantUnits: 100, wantStatus: model.TopUpPromotionStatusForfeitedLate, wantLog: "paid after the offer had changed or ended"},
		{name: "a used offer that everybody gets again", amount: 100, activities: activities(discountActivity, true), age: 90, minutes: 5, change: func(t *testing.T, db *gorm.DB) {
			require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 1, Money: 1, TradeNo: "other", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess, PromotionOfferId: "bbbbbbbbbbbbbbb1", PromotionStatus: model.TopUpPromotionStatusApplied}).Error)
			operation_setting.LoadTopUpPromotions(activities(discountActivity, false))
			operation_setting.Price = 1.25
		}, want: 50, wantUnits: 100, wantStatus: model.TopUpPromotionStatusForfeitedUsed, wantLog: "this offer was already used"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.activities == "" {
				tt.activities = "[]"
			}
			db := setupTopUpPromotionTest(t, tt.activities)
			require.NoError(t, db.AutoMigrate(&model.Log{}, &model.InviteCommission{}, &model.InviteReward{}))
			paymentSetting := operation_setting.GetPaymentSetting()
			previousMinutes, previousMethods := paymentSetting.OrderPriceMinutes, operation_setting.PayMethods
			t.Cleanup(func() {
				paymentSetting.OrderPriceMinutes, operation_setting.PayMethods = previousMinutes, previousMethods
			})
			paymentSetting.OrderPriceMinutes = tt.minutes
			paymentSetting.AmountDiscount = tt.discount
			operation_setting.PayMethods = []map[string]string{{"name": "Alipay", "type": "alipay"}}
			operation_setting.PayAddress = "http://pay.example.invalid" // not asked for the time of the payment
			operation_setting.Price = 0.88
			if tt.discount != nil {
				operation_setting.Price = 1
			}

			recorder := topUpPromotionRequest(RequestEpay, http.MethodPost, fmt.Sprintf(`{"amount":%d,"payment_method":"alipay"}`, tt.amount))
			var placed struct {
				Message string            `json:"message"`
				Data    map[string]string `json:"data"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &placed))
			require.Equal(t, "success", placed.Message, recorder.Body.String())
			tradeNo := placed.Data["out_trade_no"]
			require.NoError(t, db.Model(&model.TopUp{}).Where("trade_no = ?", tradeNo).Update("create_time", common.GetTimestamp()-tt.age*60).Error)
			tt.change(t, db)

			callback := epay.GenerateParams(map[string]string{
				"pid": "1000", "trade_no": "gateway-1", "out_trade_no": tradeNo, "type": "alipay", "name": placed.Data["name"],
				"money": placed.Data["money"], "trade_status": epay.StatusTradeSuccess,
			}, operation_setting.EpayKey)
			query := url.Values{}
			for key, value := range callback {
				query.Set(key, value)
			}
			for range 2 { // the gateway may repeat a callback
				recorder = httptest.NewRecorder()
				ctx, _ := gin.CreateTestContext(recorder)
				ctx.Request = httptest.NewRequest(http.MethodGet, "/api/user/epay/notify?"+query.Encode(), nil)
				EpayNotify(ctx)
				require.Equal(t, "success", recorder.Body.String())
			}

			var user model.User
			require.NoError(t, db.First(&user, topUpPromotionTestUser).Error)
			assert.Equal(t, int(math.Round(tt.want*unit)), user.Quota)
			order, err := model.GetTopUpByTradeNo(tradeNo)
			require.NoError(t, err)
			assert.Equal(t, common.TopUpStatusSuccess, order.Status)
			assert.Equal(t, tt.wantStatus, order.PromotionStatus)
			assert.Equal(t, tt.wantUnits, topUpHistory([]*model.TopUp{order})[0].Amount)
			model.InvalidateUserTopupTotalCache(topUpPromotionTestUser)
			total, err := model.GetUserTopupTotal(topUpPromotionTestUser, false, operation_setting.TopupWindow{StartsAt: order.CompleteTime})
			require.NoError(t, err)
			assert.Equal(t, decimal.NewFromFloat(tt.wantUnits).String(), total.String(), "what opens a group by cumulative top-up")
			var log model.Log
			require.NoError(t, db.Where("user_id = ?", topUpPromotionTestUser).First(&log).Error)
			if tt.wantLog == "" {
				assert.NotContains(t, log.Content, "before this order was paid")
			}
			assert.Contains(t, log.Content, tt.wantLog)
		})
	}
}

// Orders that wait for their payment share a once-per-user offer: the first to
// be paid uses it up, late and dearer or not.
func TestLateOrdersShareAOncePerUserDiscount(t *testing.T) {
	db := setupTopUpPromotionTest(t, `[{"id":"aaaaaaaaaaaaaaa1","name":"A","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"bbbbbbbbbbbbbbb1","kind":"discount","min_amount":1,"max_amount":0,"rate":0.5,"bonus":0,"once_per_user":true,"new_users_only":false}]}]`)
	operation_setting.Price, operation_setting.GetPaymentSetting().AmountDiscount = 1, nil
	credit := 100 * 500000
	for _, name := range []string{"first", "second", "third"} {
		order := model.TopUp{UserId: topUpPromotionTestUser, Amount: 100, Money: 50, CreditQuota: &credit, TradeNo: name, PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp() - 3600,
			PromotionActivityId: "aaaaaaaaaaaaaaa1", PromotionOfferId: "bbbbbbbbbbbbbbb1", PromotionKind: operation_setting.TopUpPromotionKindDiscount, PromotionRateBp: 5000, PromotionOncePerUser: 1, PromotionStatus: model.TopUpPromotionStatusPending}
		require.NoError(t, db.Create(&order).Error)
	}
	operation_setting.Price = 1.25
	settle := func(name string, late *model.LatePaymentTerms) (units float64, status string) {
		_, err := model.RechargeEpay(name, "alipay", "127.0.0.1", late)
		require.NoError(t, err)
		order, err := model.GetTopUpByTradeNo(name)
		require.NoError(t, err)
		return float64(*order.CreditQuota) / 500000, order.PromotionStatus
	}
	terms := map[string]*model.LatePaymentTerms{}
	for _, name := range []string{"first", "second"} { // both callbacks at once
		late, err := latePaymentTerms(name, common.GetTimestamp())
		require.NoError(t, err)
		terms[name] = late
	}
	units, status := settle("first", terms["first"])
	assert.Equal(t, 80.0, units)
	assert.Equal(t, model.TopUpPromotionStatusApplied, status)
	units, status = settle("second", terms["second"])
	assert.Equal(t, 40.0, units)
	assert.Equal(t, model.TopUpPromotionStatusForfeitedUsed, status)
	late, err := latePaymentTerms("third", common.GetTimestamp())
	require.NoError(t, err)
	units, status = settle("third", late)
	assert.Equal(t, 40.0, units)
	assert.Equal(t, model.TopUpPromotionStatusForfeitedUsed, status)
}

// A bonus that became once per user after the orders were placed counts for one
// of them, like a discount does.
func TestLateOrdersShareABonusThatBecameOncePerUser(t *testing.T) {
	const activity = `[{"id":"aaaaaaaaaaaaaaa1","name":"A","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"bbbbbbbbbbbbbbb1","kind":"bonus","min_amount":1,"max_amount":0,"rate":0,"bonus":50,"once_per_user":%t,"new_users_only":%t}]}]`
	for name, limits := range map[string][]any{"once per user": {true, false}, "new users only": {false, true}} {
		t.Run(name, func(t *testing.T) {
			db := setupTopUpPromotionTest(t, fmt.Sprintf(activity, limits...))
			operation_setting.Price, operation_setting.GetPaymentSetting().AmountDiscount = 1, nil
			credit := 100 * 500000
			var got []string
			for _, tradeNo := range []string{"first", "second", "third"} {
				require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 100, Money: 100, CreditQuota: &credit, TradeNo: tradeNo, PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp() - 3600,
					PromotionActivityId: "aaaaaaaaaaaaaaa1", PromotionOfferId: "bbbbbbbbbbbbbbb1", PromotionKind: operation_setting.TopUpPromotionKindBonus, PromotionBonusQuota: 50 * 500000, PromotionStatus: model.TopUpPromotionStatusPending}).Error)
			}
			for _, tradeNo := range []string{"first", "second", "third"} {
				before, err := model.GetUserQuota(topUpPromotionTestUser, true)
				require.NoError(t, err)
				late, err := latePaymentTerms(tradeNo, common.GetTimestamp())
				require.NoError(t, err)
				_, err = model.RechargeEpay(tradeNo, "alipay", "127.0.0.1", late)
				require.NoError(t, err)
				after, err := model.GetUserQuota(topUpPromotionTestUser, true)
				require.NoError(t, err)
				order, err := model.GetTopUpByTradeNo(tradeNo)
				require.NoError(t, err)
				got = append(got, fmt.Sprintf("%d %s", (after-before)/500000, order.PromotionStatus))
			}
			assert.Equal(t, []string{"150 applied", "100 forfeited_late", "100 forfeited_late"}, got)
		})
	}
}

// The other gateways price a late order like their own quotes.
func TestLatePaymentTermsOfEveryGateway(t *testing.T) {
	db := setupTopUpPromotionTest(t, "[]")
	paymentSetting := operation_setting.GetPaymentSetting()
	previousMinutes := paymentSetting.OrderPriceMinutes
	t.Cleanup(func() { paymentSetting.OrderPriceMinutes = previousMinutes })
	paymentSetting.OrderPriceMinutes, paymentSetting.AmountDiscount = 5, nil
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":0.5}`))
	now := common.GetTimestamp()
	checkout, credit, half := 400.0, 50*500000, 50*500000
	orders := map[string]model.TopUp{
		"stripe":  {Amount: 100, Money: 50, CheckoutMoney: &checkout, CreditQuota: &credit, PaymentProvider: model.PaymentProviderStripe},
		"waffo":   {Amount: 50, Money: 25, CreditQuota: &half, PaymentProvider: model.PaymentProviderWaffo},
		"pancake": {Amount: 50, Money: 25, CreditQuota: &half, PaymentProvider: model.PaymentProviderWaffoPancake},
		"creem":   {Amount: 100, Money: 5, PaymentProvider: model.PaymentProviderCreem},
	}
	price := func(name string, paidAt int64) string {
		t.Helper()
		terms, err := latePaymentTerms(name, paidAt)
		require.NoError(t, err)
		if terms == nil {
			return ""
		}
		return terms.Price.String()
	}
	for name, order := range orders {
		order.UserId, order.TradeNo, order.CreateTime, order.Status = topUpPromotionTestUser, name, now-3600, common.TopUpStatusPending
		require.NoError(t, db.Create(&order).Error)
		assert.Empty(t, price(name, now-3600+299), name)
	}
	// Nothing changed: each costs what was paid.
	assert.Equal(t, []string{"400", "25", "25", ""}, []string{price("stripe", now), price("waffo", now), price("pancake", now), price("creem", now)})
	assert.Empty(t, price("unknown", now))

	setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoPancakeUnitPrice = 10, 2, 1.25
	assert.Equal(t, []string{"500", "50", "31.25"}, []string{price("stripe", now), price("waffo", now), price("pancake", now)})
	terms, err := latePaymentTerms("stripe", now)
	require.NoError(t, err)
	require.NoError(t, model.Recharge("stripe", "cus", "127.0.0.1", terms))
	order, err := model.GetTopUpByTradeNo("stripe")
	require.NoError(t, err)
	assert.Equal(t, 40*500000, *order.CreditQuota)
	assert.Equal(t, 40.0, topUpHistory([]*model.TopUp{order})[0].Amount)
	assert.Equal(t, 400.0, order.PaymentAmount())

	// A part of a Stripe order counts as the units bought, like the whole order
	// would, not as what the group ratio credits for them.
	previousPrice := setting.StripeUnitPrice
	setting.StripeUnitPrice = 11
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 100, Money: 50, CheckoutMoney: &checkout, CreditQuota: &credit, TradeNo: "part", PaymentProvider: model.PaymentProviderStripe, Status: common.TopUpStatusPending, CreateTime: now - 3600}).Error)
	terms, err = latePaymentTerms("part", now)
	require.NoError(t, err)
	before, err := model.GetUserTopupTotal(topUpPromotionTestUser, false, operation_setting.TopupWindow{})
	require.NoError(t, err)
	require.NoError(t, model.Recharge("part", "cus", "127.0.0.1", terms))
	after, err := model.GetUserTopupTotal(topUpPromotionTestUser, false, operation_setting.TopupWindow{})
	require.NoError(t, err)
	assert.Equal(t, "72.73", after.Sub(before).Round(2).String()) // 400 at 5.5 a unit
	setting.StripeUnitPrice = previousPrice

	// Orders of Stripe placed before this had no units for a fraction of one,
	// only what they credit.
	fraction, fractionPaid := 5250000, 84.0
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Money: 10.5, CheckoutMoney: &fractionPaid, CreditQuota: &fraction, TradeNo: "fraction", PaymentProvider: model.PaymentProviderStripe, Status: common.TopUpStatusPending, CreateTime: now - 3600}).Error)
	assert.Equal(t, "105", price("fraction", now))

	// The fixed fee of Pancake does not grow with the price.
	previousRate, previousFixed := setting.WaffoPancakeFeeRate, setting.WaffoPancakeFeeFixed
	t.Cleanup(func() { setting.WaffoPancakeFeeRate, setting.WaffoPancakeFeeFixed = previousRate, previousFixed })
	setting.WaffoPancakeFeePassThrough, setting.WaffoPancakeFeeRate, setting.WaffoPancakeFeeFixed = true, 0.5, 5
	withFee := 10 * 500000 // 10 units at 0.5 with the group ratio 0.5: (2.5 + 5) / 0.5
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 10, Money: 15, CreditQuota: &withFee, TradeNo: "fee", PaymentProvider: model.PaymentProviderWaffoPancake, Status: common.TopUpStatusPending, CreateTime: now - 3600}).Error)
	setting.WaffoPancakeUnitPrice = 1 // (5 + 5) / 0.5 = 20, of which 10 are the fee
	terms, err = latePaymentTerms("fee", now)
	require.NoError(t, err)
	require.NoError(t, model.RechargeWaffoPancake("fee", terms))
	order, err = model.GetTopUpByTradeNo("fee")
	require.NoError(t, err)
	assert.Equal(t, 5*500000, *order.CreditQuota)

	// Waffo rounds an amount in yen to whole ones, which is no higher price for
	// an order that loses its discount.
	previousCurrency := setting.WaffoCurrency
	t.Cleanup(func() { setting.WaffoCurrency = previousCurrency })
	setting.WaffoCurrency, setting.WaffoUnitPrice = "JPY", 300
	yen := 3 * 500000
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 3, Money: 382, CreditQuota: &yen, TradeNo: "yen", PaymentProvider: model.PaymentProviderWaffo, Status: common.TopUpStatusPending, CreateTime: now - 3600,
		PromotionActivityId: "aaaaaaaaaaaaaaa1", PromotionOfferId: "bbbbbbbbbbbbbbb1", PromotionKind: operation_setting.TopUpPromotionKindDiscount, PromotionRateBp: 8500, PromotionNewUsersOnly: 1, PromotionStatus: model.TopUpPromotionStatusPending}).Error)
	terms, err = latePaymentTerms("yen", now)
	require.NoError(t, err)
	require.NoError(t, model.RechargeWaffo("yen", "127.0.0.1", terms))
	order, err = model.GetTopUpByTradeNo("yen")
	require.NoError(t, err)
	assert.Equal(t, model.TopUpPromotionStatusForfeitedNotNew, order.PromotionStatus)
	assert.Equal(t, yen, *order.CreditQuota, "the order was not cut")

	// A read that failed is no refusal: the gateway has to call again.
	operation_setting.LoadTopUpPromotions(`[{"id":"aaaaaaaaaaaaaaa1","name":"A","enabled":true,"starts_at":0,"ends_at":0,"offers":[{"id":"bbbbbbbbbbbbbbb1","kind":"bonus","min_amount":1,"max_amount":0,"rate":0,"bonus":1,"once_per_user":false,"new_users_only":false}]}]`)
	reads := 0
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:lost", func(tx *gorm.DB) {
		if reads++; reads > 2 {
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		}
	}))
	_, err = latePaymentTerms("waffo", now)
	require.Error(t, err)
	assert.False(t, model.PaymentOrderRefused(err))
}

// A page that is open since before a price change shows the old amount: the
// order is refused until the user has seen the new one.
func TestPaymentIsRefusedWhenTheShownQuoteChanged(t *testing.T) {
	db := setupTopUpPromotionTest(t, topUpPromotionTestActivities)
	previousMethods := operation_setting.PayMethods
	t.Cleanup(func() { operation_setting.PayMethods = previousMethods })
	operation_setting.PayMethods = []map[string]string{{"name": "Alipay", "type": "alipay"}}
	operation_setting.Price = 1
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 1, Money: 1, TradeNo: "earlier", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Error)
	const bonus = 5 * 500000
	for shown, changed := range map[string]bool{
		`"quoted_money":52.8`: true,
		`"quoted_money":60`:   false,
		fmt.Sprintf(`"quoted_money":60,"quoted_bonus_quota":%d`, bonus): false,
		`"quoted_money":60,"quoted_bonus_quota":0`:                      true,
		`"payment_method":"alipay"`:                                     false, // other clients
	} {
		var before, after int64
		require.NoError(t, db.Model(&model.TopUp{}).Count(&before).Error)
		recorder := topUpPromotionRequest(RequestEpay, http.MethodPost, `{"amount":60,"payment_method":"alipay",`+shown+`}`)
		require.NoError(t, db.Model(&model.TopUp{}).Count(&after).Error)
		assert.Equal(t, changed, strings.Contains(recorder.Body.String(), "The price or the offer has changed"), "%s: %s", shown, recorder.Body.String())
		assert.Equal(t, !changed, after == before+1, shown)
	}
	for name, pay := range map[string]gin.HandlerFunc{"stripe": RequestStripePay, "waffo": RequestWaffoPay, "pancake": RequestWaffoPancakePay} {
		recorder := topUpPromotionRequest(pay, http.MethodPost, `{"amount":60,"payment_method":"stripe","quoted_money":0.5}`)
		assert.Contains(t, recorder.Body.String(), "The price or the offer has changed", name)
	}

	// An amount that ends on half a cent is rounded like the quote.
	operation_setting.LoadTopUpPromotions("[]")
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":0.95}`))
	operation_setting.Price = 7.3
	for amount := range 20 {
		request := fmt.Sprintf(`"amount":%d,"payment_method":"alipay"`, amount+1)
		var quote struct {
			Data string `json:"data"`
		}
		require.NoError(t, common.Unmarshal(topUpPromotionRequest(RequestAmount, http.MethodPost, "{"+request+"}").Body.Bytes(), &quote))
		recorder := topUpPromotionRequest(RequestEpay, http.MethodPost, "{"+request+`,"quoted_money":`+quote.Data+"}")
		assert.Contains(t, recorder.Body.String(), `"money":"`+quote.Data+`"`)
	}
	operation_setting.Price = 1

	recorder := topUpPromotionRequest(GetTopUpInfo, http.MethodGet, "")
	assert.Contains(t, recorder.Body.String(), `"price":1`)
	assert.Contains(t, recorder.Body.String(), `"order_price_minutes":5`)
	for value, valid := range map[string]bool{"0": true, "43200": true, "-1": false, "43201": false, "1.5": false, "": false} {
		assert.Equal(t, valid, model.ValidateOptions(map[string]string{operation_setting.OrderPriceMinutesOptionKey: value}) == nil, value)
	}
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

// A disabled plan can be bought by nobody. Whoever subscribed to it still gets
// the plan with the subscriptions, other users never see it.
func TestDisabledPlanIsShownToItsSubscribersOnly(t *testing.T) {
	db := setupTopUpPromotionTest(t, "[]")
	require.NoError(t, db.AutoMigrate(&model.SubscriptionPlan{}, &model.UserSubscription{}))
	quotaSetting := operation_setting.GetQuotaSetting()
	previous := *quotaSetting
	t.Cleanup(func() { *quotaSetting = previous })
	quotaSetting.EnableSubscriptionBalancePay = true

	const subscriber, former, other = topUpPromotionTestUser, topUpPromotionTestUser + 1, topUpPromotionTestUser + 2
	stopped := model.SubscriptionPlan{Title: "stopped", PriceAmount: 1, Enabled: true, TotalAmount: 1000}
	onSale := model.SubscriptionPlan{Title: "on sale", PriceAmount: 1, Enabled: true}
	require.NoError(t, db.Create(&stopped).Error)
	require.NoError(t, db.Create(&onSale).Error)
	now := common.GetTimestamp()
	require.NoError(t, db.Create(&[]model.UserSubscription{
		{UserId: subscriber, PlanId: stopped.Id, Status: "active", StartTime: now - 10, EndTime: now + 1000, AmountTotal: 1000},
		{UserId: subscriber, PlanId: stopped.Id, Status: "expired", StartTime: now - 100, EndTime: now - 50, AmountTotal: 1000},
		{UserId: former, PlanId: stopped.Id, Status: "expired", StartTime: now - 100, EndTime: now - 50, AmountTotal: 1000},
	}).Error)

	// The payment endpoints read plans from the cache.
	model.InvalidateSubscriptionPlanCache(stopped.Id)
	_, err := model.GetSubscriptionPlanById(stopped.Id)
	require.NoError(t, err)

	ctx, recorder := newAuthenticatedContext(t, http.MethodPost, "/", nil, 1)
	ctx.Params = gin.Params{{Key: "id", Value: strconv.Itoa(stopped.Id)}}
	ctx.Request.Body = io.NopCloser(strings.NewReader(`{"enabled":false}`))
	AdminUpdateSubscriptionPlanStatus(ctx)
	require.Contains(t, recorder.Body.String(), `"success":true`)

	for user, want := range map[int][]string{subscriber: {"stopped"}, former: {"stopped"}, other: {}} {
		ctx, recorder := newAuthenticatedContext(t, http.MethodGet, "/api/subscription/plans", nil, user)
		GetSubscriptionPlans(ctx)
		assert.Contains(t, recorder.Body.String(), "on sale")
		assert.NotContains(t, recorder.Body.String(), "stopped", "the plans on sale are the same for everybody")

		ctx, recorder = newAuthenticatedContext(t, http.MethodGet, "/api/subscription/self", nil, user)
		GetSubscriptionSelf(ctx)
		var self struct {
			Data struct {
				Plans []SubscriptionPlanDTO `json:"plans"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &self))
		titles := []string{}
		for _, item := range self.Data.Plans {
			titles = append(titles, item.Plan.Title)
			assert.False(t, item.Plan.Enabled)
		}
		assert.Equal(t, want, titles)

		for name, buy := range map[string]gin.HandlerFunc{
			"balance": SubscriptionRequestBalancePay, "epay": SubscriptionRequestEpay, "stripe": SubscriptionRequestStripePay,
			"creem": SubscriptionRequestCreemPay, "waffo pancake": SubscriptionRequestWaffoPancakePay,
		} {
			ctx, recorder := newAuthenticatedContext(t, http.MethodPost, "/", nil, user)
			ctx.Request.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"plan_id":%d,"payment_method":"alipay"}`, stopped.Id)))
			buy(ctx)
			assert.Contains(t, recorder.Body.String(), "Subscription plan is not enabled", "%s, user %d", name, user)
		}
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
	previousCreemKey, previousCreemProducts, previousCreemSecret := setting.CreemApiKey, setting.CreemProducts, setting.CreemWebhookSecret
	t.Cleanup(func() {
		setting.CreemApiKey, setting.CreemProducts, setting.CreemWebhookSecret = previousCreemKey, previousCreemProducts, previousCreemSecret
	})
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
	// Stripe names the Checkout Session, the others the order.
	tradeNoAt := func(gateway string, id string) string {
		if gateway == model.PaymentProviderStripe {
			return stripeTradeNo(id)
		}
		return id
	}
	stripeEvent := func(eventType string, object string) func(session string) bool {
		return func(session string) bool {
			body := fmt.Sprintf(`{"id":"evt_1","type":%q,"data":{"object":{"id":%q,"customer":"cus_1",%s}}}`, eventType, session, object)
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
			return call(func(c *gin.Context) { handleWaffoPancakeOrderCompleted(c, event, []byte("{}")) }, "", nil).Code == http.StatusOK
		},
	}
	balance := func() int {
		quota, err := model.GetUserQuota(topUpPromotionTestUser, true)
		require.NoError(t, err)
		return quota
	}
	// addTopUp stores an order of provider and returns how a callback of gateway
	// names it.
	addTopUp := func(t *testing.T, gateway string, provider string, status string) string {
		id := "callback-" + common.GetRandomString(12)
		require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 1, Money: 1, TradeNo: tradeNoAt(gateway, id), PaymentMethod: provider, PaymentProvider: provider, Status: status}).Error)
		return id
	}

	for provider, callback := range paid {
		t.Run("top-up by "+provider, func(t *testing.T) {
			before := balance()
			tradeNo := addTopUp(t, provider, provider, common.TopUpStatusPending)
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
			assert.True(t, callback(addTopUp(t, provider, model.PaymentProviderEpay, common.TopUpStatusPending)), "an order of another gateway")
			assert.True(t, callback(addTopUp(t, provider, provider, common.TopUpStatusExpired)))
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
			require.NoError(t, (&model.SubscriptionOrder{UserId: topUpPromotionTestUser, PlanId: plan.Id, Money: 1, TradeNo: tradeNoAt(provider, tradeNo), PaymentMethod: provider, PaymentProvider: provider, Status: common.TopUpStatusPending}).Insert())
			// Taken off sale before the payment arrives: what was ordered is delivered.
			require.NoError(t, db.Model(plan).Update("enabled", false).Error)
			model.InvalidateSubscriptionPlanCache(plan.Id)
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
			tradeNo := addTopUp(t, closed.provider, closed.provider, common.TopUpStatusPending)
			databaseDown = true
			assert.False(t, closed.callback(tradeNo))
			databaseDown = false
			assert.True(t, closed.callback(tradeNo))
			assert.True(t, closed.callback(tradeNo))
			order, err := model.GetTopUpByTradeNo(tradeNoAt(closed.provider, tradeNo))
			require.NoError(t, err)
			assert.Equal(t, closed.status, order.Status)

			finished := addTopUp(t, closed.provider, closed.provider, common.TopUpStatusSuccess)
			assert.True(t, closed.callback(finished))
			order, err = model.GetTopUpByTradeNo(tradeNoAt(closed.provider, finished))
			require.NoError(t, err)
			assert.Equal(t, common.TopUpStatusSuccess, order.Status)
		})
	}

	t.Run("late payments", func(t *testing.T) {
		previousStripe, previousWaffo, previousCurrency := setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoCurrency
		t.Cleanup(func() {
			setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoCurrency = previousStripe, previousWaffo, previousCurrency
		})
		now := common.GetTimestamp()
		// Ten units for 10 an hour ago; a unit costs 2 now.
		order := func(provider string) string {
			id := addTopUp(t, provider, provider, common.TopUpStatusPending)
			require.NoError(t, db.Model(&model.TopUp{}).Where("trade_no = ?", tradeNoAt(provider, id)).
				Updates(map[string]any{"amount": 10, "money": 10, "checkout_money": 10, "credit_quota": 10 * 500000, "create_time": now - 3600}).Error)
			return id
		}
		setting.StripeUnitPrice, setting.WaffoUnitPrice, setting.WaffoCurrency = 2, 2, "USD"
		stripeAt := func(eventType string, object string, at int64) func(session string) bool {
			return func(session string) bool {
				body := fmt.Sprintf(`{"id":"evt_1","created":%d,"type":%q,"data":{"object":{"id":%q,"customer":"cus_1",%s}}}`, at, eventType, session, object)
				signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: []byte(body), Secret: setting.StripeWebhookSecret})
				return call(StripeWebhook, body, map[string]string{"Stripe-Signature": signed.Header}).Code == http.StatusOK
			}
		}
		confirmed := func(at int64) func(string) bool {
			return stripeAt("checkout.session.completed", `"status":"complete","payment_status":"unpaid"`, at)
		}
		arrived := stripeAt("checkout.session.async_payment_succeeded", `"status":"complete","payment_status":"paid"`, now+3*86400)
		inYen := func(tradeNo string) bool {
			result := &core.PaymentNotificationResult{MerchantOrderID: tradeNo, OrderStatus: core.OrderStatusPaySuccess, OrderCurrency: "JPY"}
			return strings.Contains(call(func(c *gin.Context) { handleWaffoPayment(c, core.NewWebhookHandler(&config.WaffoConfig{}), result) }, "", nil).Body.String(), "success")
		}
		priceRises := func(string) bool {
			setting.StripeUnitPrice = 2
			return true
		}
		stillCheap := func(string) bool {
			setting.StripeUnitPrice = 1
			return true
		}
		for name, tt := range map[string]struct {
			provider  string
			callbacks []func(string) bool
			want      int
		}{
			"bank debit confirmed before the price went up": {model.PaymentProviderStripe, []func(string) bool{stillCheap, confirmed(now), priceRises, arrived}, 10},
			"stripe card in time":                           {model.PaymentProviderStripe, []func(string) bool{stripeAt("checkout.session.completed", `"status":"complete","payment_status":"paid"`, now-3500)}, 10},
			"stripe card late":                              {model.PaymentProviderStripe, []func(string) bool{stripeAt("checkout.session.completed", `"status":"complete","payment_status":"paid"`, now)}, 5},
			"bank debit confirmed in time":                  {model.PaymentProviderStripe, []func(string) bool{confirmed(now - 3500), arrived}, 10},
			"bank debit confirmed late":                     {model.PaymentProviderStripe, []func(string) bool{confirmed(now), arrived}, 5},
			"bank debit whose time was not recorded":        {model.PaymentProviderStripe, []func(string) bool{arrived}, 10},
			"waffo late":                                    {model.PaymentProviderWaffo, []func(string) bool{waffoEvent(core.OrderStatusPaySuccess)}, 5},
			"waffo in another currency":                     {model.PaymentProviderWaffo, []func(string) bool{inYen}, 10},
		} {
			before, id := balance(), order(tt.provider)
			for _, callback := range tt.callbacks {
				assert.True(t, callback(id), name)
			}
			assert.Equal(t, tt.want*500000, balance()-before, name)
		}
	})

	t.Run("waffo payment still in progress", func(t *testing.T) {
		before := balance()
		tradeNo := addTopUp(t, model.PaymentProviderWaffo, model.PaymentProviderWaffo, common.TopUpStatusPending)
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
	plan := &model.SubscriptionPlan{Title: "Plan", PriceAmount: 20, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, StripePriceId: "price_monthly"}
	require.NoError(t, db.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	var form url.Values
	useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm())
		form = r.PostForm
		_, _ = w.Write([]byte(`{"id":"cs_1","object":"checkout.session","currency":"usd","amount_subtotal":8000,"url":"https://checkout.example.invalid/cs_1"}`))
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
			previousCommission := operation_setting.GetInviteCommissionSettings()
			t.Cleanup(func() { operation_setting.SetInviteCommissionSettings(previousCommission) })
			// The site has stopped selling top-ups through Stripe.
			setting.StripePriceId = ""
			operation_setting.SetInviteCommissionSettings(operation_setting.InviteCommissionSettings{RateBp: 500, CapScope: operation_setting.InviteCommissionCapPerRecharge})

			// Stripe knows the Checkout Session of every subscription it started.
			stripeDown, created, sessions := false, 0, map[string]string{}
			useStripeStandIn(t, func(w http.ResponseWriter, r *http.Request) {
				if stripeDown {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"try again"}}`))
					return
				}
				if r.Method == http.MethodPost {
					created++
					_, _ = fmt.Fprintf(w, `{"id":"cs_%d","object":"checkout.session","url":"https://checkout.example.invalid/cs_%d"}`, created, created)
					return
				}
				assert.Equal(t, "/v1/checkout/sessions", r.URL.Path)
				assert.Equal(t, "Bearer sk_test_synthetic", r.Header.Get("Authorization"))
				subscription := r.URL.Query().Get("subscription")
				assert.NotEmpty(t, subscription, "Stripe would list the sessions of all buyers")
				_, _ = w.Write([]byte(`{"object":"list","has_more":false,"url":"/v1/checkout/sessions","data":[` + sessions[subscription] + `]}`))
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
				session := fmt.Sprintf("cs_%d", created)
				require.Equal(t, stripeTradeNo(session), bought.order.TradeNo)
				sessions[bought.subscription] = fmt.Sprintf(`{"id":%q,"object":"checkout.session","client_reference_id":null,"payment_link":null}`, session)
				require.Equal(t, http.StatusOK, send("checkout.session.completed", fmt.Sprintf(`{"id":%q,"client_reference_id":null,"customer":"cus_1","mode":"subscription","status":"complete","payment_status":"paid","subscription":%q}`, session, bought.subscription)))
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

			// Before v1.0.0 the session carried the number of its order. A payer can
			// give a Payment Link such a number too, of an order that costs more.
			t.Run("orders from before they were bound to their session", func(t *testing.T) {
				plan := newPlan(t, func(plan *model.SubscriptionPlan) { plan.MaxPurchasePerUser = 0 })
				user := &model.User{Username: "l" + common.GetRandomString(10), AffCode: common.GetRandomString(12), Group: "default", Status: common.UserStatusEnabled}
				require.NoError(t, db.Create(user).Error)
				planOrder := model.SubscriptionOrder{UserId: user.Id, PlanId: plan.Id, Money: 20, TradeNo: "sub_ref_" + common.GetRandomString(40), PaymentMethod: model.PaymentMethodStripe, PaymentProvider: model.PaymentProviderStripe, Status: common.TopUpStatusPending}
				require.NoError(t, planOrder.Insert())
				topUp := model.TopUp{UserId: user.Id, Amount: 2, Money: 2, TradeNo: "ref_" + common.GetRandomString(40), PaymentMethod: model.PaymentMethodStripe, PaymentProvider: model.PaymentProviderStripe, CreateTime: common.GetTimestamp(), Status: common.TopUpStatusPending}
				require.NoError(t, topUp.Insert())
				session := func(id string, reference string, created int64, link string, more string) string {
					return fmt.Sprintf(`{"id":%q,"object":"checkout.session","client_reference_id":%q,"created":%d,"payment_link":%s%s}`, id, reference, created, link, more)
				}
				credited := func() (plans int, quota int) {
					require.NoError(t, db.Take(user, user.Id).Error)
					return len(subscriptions(t, user.Id)), user.Quota
				}
				const paid = `,"customer":"cus_1","status":"complete","payment_status":"paid"`
				now, period := common.GetTimestamp(), common.GetTimestamp()+30*86400
				for name, foreign := range map[string]struct {
					created int64
					link    string
				}{"a Payment Link": {now, `"plink_1"`}, "a session of another day": {now + 86400, "null"}} {
					id := "cs_foreign_" + common.GetRandomString(12)
					for _, reference := range []string{planOrder.TradeNo, topUp.TradeNo} {
						assert.Equal(t, http.StatusOK, send("checkout.session.completed", session(id, reference, foreign.created, foreign.link, paid)), name)
						assert.Equal(t, http.StatusOK, send("checkout.session.expired", session(id, reference, foreign.created, foreign.link, `,"status":"expired"`)), name)
					}
					sessions["sub_"+id] = session(id, planOrder.TradeNo, foreign.created, foreign.link, "")
					assert.Equal(t, http.StatusOK, send("invoice.paid", renewal("in_"+id, "sub_"+id, 100, "usd", "price_cheap", period)[0]), name)
					plans, quota := credited()
					assert.Zero(t, plans, name)
					assert.Zero(t, quota, name)
				}

				id := "cs_old_" + common.GetRandomString(12)
				for range 2 {
					assert.Equal(t, http.StatusOK, send("checkout.session.completed", session(id, planOrder.TradeNo, now-3, "null", paid)))
					assert.Equal(t, http.StatusOK, send("checkout.session.completed", session(id+"_wallet", topUp.TradeNo, now+3, "null", paid)))
				}
				plans, quota := credited()
				assert.Equal(t, 1, plans)
				assert.Equal(t, 2*500000, quota)
				sessions["sub_"+id] = session(id, planOrder.TradeNo, now-3, "null", "")
				for _, object := range renewal("in_"+id, "sub_"+id, 2000, "usd", plan.StripePriceId, period) {
					assert.Equal(t, http.StatusOK, send("invoice.paid", object))
				}
				plans, _ = credited()
				assert.Equal(t, 3, plans)
			})

			t.Run("other invoices renew nothing", func(t *testing.T) {
				bought := buy(t)
				require.NoError(t, (&model.SubscriptionOrder{UserId: bought.id, PlanId: bought.plan.Id, Money: 20, TradeNo: stripeTradeNo("cs_epay"), PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess}).Insert())
				sessions["sub_of_an_epay_order"] = `{"id":"cs_epay","object":"checkout.session"}`
				sessions["sub_of_another_shop"] = `{"id":"cs_shop","object":"checkout.session","client_reference_id":"order-1"}`
				sessions["sub_with_the_number_of_another_order"] = fmt.Sprintf(`{"id":"cs_link","object":"checkout.session","client_reference_id":%q}`, bought.order.TradeNo)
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
					"a session naming another order":   invoice("in_link", "subscription_cycle", topLevel("sub_with_the_number_of_another_order")),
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
					assert.Equal(t, http.StatusServiceUnavailable, send("invoice.paid", renewal), failure.name)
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
