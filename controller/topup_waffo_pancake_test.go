package controller

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestFormatWaffoPancakeAmount_UsesDisplayPriceString(t *testing.T) {
	testCases := []struct {
		name     string
		amount   float64
		expected string
	}{
		{name: "whole amount", amount: 29, expected: "29.00"},
		{name: "decimal amount", amount: 29.9, expected: "29.90"},
		{name: "round half up to cents", amount: 29.999, expected: "30.00"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			amount, _ := formatWaffoPancakeAmount(tc.amount)
			require.Equal(t, tc.expected, amount)
		})
	}
}

func TestGetWaffoPancakePayMoney(t *testing.T) {
	originalUnitPrice := setting.WaffoPancakeUnitPrice
	originalQuotaDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	originalDiscounts := make(map[int]float64, len(operation_setting.GetPaymentSetting().AmountDiscount))
	maps.Copy(originalDiscounts, operation_setting.GetPaymentSetting().AmountDiscount)
	originalTopupGroupRatio := common.TopupGroupRatio2JSONString()
	originalFeePassThrough := setting.WaffoPancakeFeePassThrough

	t.Cleanup(func() {
		setting.WaffoPancakeUnitPrice = originalUnitPrice
		setting.WaffoPancakeFeePassThrough = originalFeePassThrough
		operation_setting.GetGeneralSetting().QuotaDisplayType = originalQuotaDisplayType
		operation_setting.GetPaymentSetting().AmountDiscount = originalDiscounts
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(originalTopupGroupRatio))
	})

	setting.WaffoPancakeUnitPrice = 2.5
	setting.WaffoPancakeFeePassThrough = false
	operation_setting.GetPaymentSetting().AmountDiscount = map[int]float64{
		10:                           0.8,
		int(common.QuotaPerUnit * 3): 0.5,
		20:                           0,
	}
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1,"vip":1.2}`))

	testCases := []struct {
		name             string
		amount           int64
		group            string
		quotaDisplayType string
		expected         float64
	}{
		{
			name:             "currency display applies unit price group ratio and discount",
			amount:           10,
			group:            "vip",
			quotaDisplayType: operation_setting.QuotaDisplayTypeUSD,
			expected:         24,
		},
		{
			name:             "tokens display converts quota to display units before pricing",
			amount:           int64(common.QuotaPerUnit * 3),
			group:            "vip",
			quotaDisplayType: operation_setting.QuotaDisplayTypeTokens,
			expected:         4.5,
		},
		{
			name:             "non-positive discount falls back to no discount",
			amount:           20,
			group:            "default",
			quotaDisplayType: operation_setting.QuotaDisplayTypeUSD,
			expected:         50,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			operation_setting.GetGeneralSetting().QuotaDisplayType = tc.quotaDisplayType
			quantity, err := parseTopUpQuantity(0, tc.amount)
			require.NoError(t, err)
			actual, _ := getWaffoPancakePayMoney(quantity, tc.group)
			require.InDelta(t, tc.expected, actual, 0.000001)
		})
	}
}

// 手续费转嫁：用户实付金额上浮后，扣除 Waffo 手续费（rate + fixed）
// 的净收入必须回到原始标价。
func TestGetWaffoPancakePayMoney_FeePassThrough(t *testing.T) {
	originalUnitPrice := setting.WaffoPancakeUnitPrice
	originalQuotaDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	originalDiscounts := make(map[int]float64, len(operation_setting.GetPaymentSetting().AmountDiscount))
	for k, v := range operation_setting.GetPaymentSetting().AmountDiscount {
		originalDiscounts[k] = v
	}
	originalTopupGroupRatio := common.TopupGroupRatio2JSONString()
	originalFeePassThrough := setting.WaffoPancakeFeePassThrough

	t.Cleanup(func() {
		setting.WaffoPancakeUnitPrice = originalUnitPrice
		setting.WaffoPancakeFeePassThrough = originalFeePassThrough
		operation_setting.GetGeneralSetting().QuotaDisplayType = originalQuotaDisplayType
		operation_setting.GetPaymentSetting().AmountDiscount = originalDiscounts
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(originalTopupGroupRatio))
	})

	setting.WaffoPancakeUnitPrice = 1
	setting.WaffoPancakeFeePassThrough = true
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	operation_setting.GetPaymentSetting().AmountDiscount = map[int]float64{1000: 0.9}
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1}`))

	testCases := []struct {
		name        string
		amount      int64
		wantNet     float64
		expectedPay float64
	}{
		{name: "minimum top up", amount: 50, wantNet: 50, expectedPay: 55.78},
		{name: "hundred", amount: 100, wantNet: 100, expectedPay: 107.80},
		{name: "five hundred", amount: 500, wantNet: 500, expectedPay: 524.04},
		{name: "with a preset discount", amount: 1000, wantNet: 900, expectedPay: 940.27},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			quantity, err := parseTopUpQuantity(0, tc.amount)
			require.NoError(t, err)
			payMoney, regular := getWaffoPancakePayMoney(quantity, "default")
			require.InDelta(t, tc.expectedPay, payMoney, 0.005)

			net := func(charged float64) float64 {
				return charged - charged*setting.WaffoPancakeFeeRate - setting.WaffoPancakeFeeFixed
			}
			assert.InDelta(t, tc.wantNet, net(payMoney), 0.01)
			assert.InDelta(t, float64(tc.amount), net(regular), 0.01)
		})
	}
}

func TestGetWaffoPancakePayMoney_FeePassThroughDisabled(t *testing.T) {
	originalUnitPrice := setting.WaffoPancakeUnitPrice
	originalQuotaDisplayType := operation_setting.GetGeneralSetting().QuotaDisplayType
	originalTopupGroupRatio := common.TopupGroupRatio2JSONString()
	originalFeePassThrough := setting.WaffoPancakeFeePassThrough

	t.Cleanup(func() {
		setting.WaffoPancakeUnitPrice = originalUnitPrice
		setting.WaffoPancakeFeePassThrough = originalFeePassThrough
		operation_setting.GetGeneralSetting().QuotaDisplayType = originalQuotaDisplayType
		require.NoError(t, common.UpdateTopupGroupRatioByJSONString(originalTopupGroupRatio))
	})

	setting.WaffoPancakeUnitPrice = 1
	setting.WaffoPancakeFeePassThrough = false
	operation_setting.GetGeneralSetting().QuotaDisplayType = operation_setting.QuotaDisplayTypeUSD
	require.NoError(t, common.UpdateTopupGroupRatioByJSONString(`{"default":1}`))

	quantity, err := parseTopUpQuantity(0, 50)
	require.NoError(t, err)
	payMoney, _ := getWaffoPancakePayMoney(quantity, "default")
	assert.InDelta(t, 50.0, payMoney, 0.000001)
}

// pancakeTransport stands in for Waffo Pancake and notes the merchant of each
// request.
type pancakeTransport struct{ merchants []string }

func (transport *pancakeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.merchants = append(transport.merchants, request.Header.Get("X-Merchant-Id"))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: request,
		Body: io.NopCloser(strings.NewReader(`{"data":{"stores":[],"store":{"id":"` + pancakeStore + `"},"product":{"id":"PROD_0000000000000000000001"}}}`))}, nil
}

const (
	pancakeTypedMerchant = "MER_0000000000000000000001"
	pancakeSavedMerchant = "MER_0000000000000000000002"
	pancakeStore         = "STO_0000000000000000000001"
)

// setupPancakeCredentialsTest saves credentials that work and returns the
// stand-in for Waffo Pancake, what is logged and the private key.
func setupPancakeCredentialsTest(t *testing.T) (transport *pancakeTransport, logged *bytes.Buffer, privateKey string) {
	t.Helper()
	setupOptionAccessTest(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	privateKey = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}))

	transport, logged = &pancakeTransport{}, &bytes.Buffer{}
	previousTransport, previousWriter, previousErrorWriter := http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter
	previousMerchant, previousKey, previousStore := setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey, setting.WaffoPancakeStoreID
	t.Cleanup(func() {
		http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter = previousTransport, previousWriter, previousErrorWriter
		setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey, setting.WaffoPancakeStoreID = previousMerchant, previousKey, previousStore
	})
	http.DefaultClient.Transport, gin.DefaultWriter, gin.DefaultErrorWriter = transport, logged, logged
	setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey, setting.WaffoPancakeStoreID = pancakeSavedMerchant, privateKey, pancakeStore
	return transport, logged, privateKey
}

// A private key pasted into the merchant id field is refused before the SDK
// sees it, whose error quotes the value, and neither the answer nor the log
// repeats it. The same holds for a key that cannot be read.
func TestWaffoPancakeRepeatsNoMistypedCredential(t *testing.T) {
	transport, logged, privateKey := setupPancakeCredentialsTest(t)
	const (
		badMerchant = "The Merchant ID must be MER_ followed by 22 letters and digits. Check that the private key is not in this field"
		badKey      = "The API private key cannot be read. Paste the complete RSA private key"
	)
	keyLine := strings.Split(privateKey, "\n")[1]
	brokenKey := strings.Replace(privateKey, keyLine, keyLine[:20], 1)
	handlers := map[string]gin.HandlerFunc{"catalog": ListWaffoPancakeCatalog, "pair": CreateWaffoPancakePair, "save": SaveWaffoPancake}

	for _, tc := range []struct{ name, merchantID, privateKey, message string }{
		{"catalog", privateKey, pancakeTypedMerchant, badMerchant},
		{"pair", privateKey, pancakeTypedMerchant, badMerchant},
		{"save", privateKey, pancakeTypedMerchant, badMerchant},
		{"save", privateKey, "", badMerchant},
		{"catalog", pancakeTypedMerchant, brokenKey, badKey},
		{"pair", pancakeTypedMerchant, brokenKey, badKey},
	} {
		body, err := common.Marshal(map[string]string{"merchant_id": tc.merchantID, "private_key": tc.privateKey, "store_id": pancakeStore, "product_id": "PROD_0000000000000000000001"})
		require.NoError(t, err)
		response := optionRequest(handlers[tc.name], http.MethodPost, "/", string(body), optionTestRoot, common.RoleRootUser)
		want, err := common.Marshal(gin.H{"message": "error", "data": tc.message, "message_key": tc.message})
		require.NoError(t, err)
		assert.JSONEq(t, string(want), response.Body.String(), tc.name)
	}
	assert.Equal(t, pancakeSavedMerchant, setting.WaffoPancakeMerchantID, "nothing is saved")
	valid := `{"merchant_id":" ` + pancakeTypedMerchant + ` ","private_key":"","store_id":"` + pancakeStore + `","product_id":"PROD_0000000000000000000001"}`
	assert.Contains(t, optionRequest(SaveWaffoPancake, http.MethodPost, "/", valid, optionTestRoot, common.RoleRootUser).Body.String(), `"message":"success"`)
	assert.Equal(t, []string{pancakeTypedMerchant, privateKey}, []string{setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey})

	// GET /api/option/ shows the merchant id, so no route may save a key there.
	body, err := common.Marshal(OptionUpdateRequest{Key: "WaffoPancakeMerchantID", Value: privateKey})
	require.NoError(t, err)
	response := optionRequest(UpdateOption, http.MethodPut, "/api/option/", string(body), optionTestRoot, common.RoleRootUser)
	assert.Contains(t, response.Body.String(), badMerchant)
	assert.NotContains(t, response.Body.String(), keyLine[:20])

	// Saved by an older version, with the two fields swapped.
	setting.WaffoPancakeMerchantID, setting.WaffoPancakePrivateKey = privateKey, pancakeSavedMerchant
	for name, handler := range map[string]gin.HandlerFunc{
		"catalog": ListWaffoPancakeCatalog, "pair": CreateWaffoPancakePair,
		"plan product": CreateWaffoPancakeSubscriptionProduct, "plan products": ListWaffoPancakeSubscriptionProductOptions,
	} {
		response := optionRequest(handler, http.MethodPost, "/", `{"name":"Plan","amount":"10"}`, optionTestRoot, common.RoleRootUser)
		assert.Contains(t, response.Body.String(), `"message":"error"`, name)
		assert.NotContains(t, response.Body.String(), keyLine[:20], name)
	}
	_, err = service.CreateWaffoPancakeCheckoutSession(context.Background(), &service.WaffoPancakeCreateSessionParams{
		ProductID: "PROD_0000000000000000000001", BuyerIdentity: "new-api-user-1", OrderMerchantExternalID: "trade-1"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), keyLine[:20], "the checkout logs this error")

	assert.NotContains(t, logged.String(), keyLine[:20])
	assert.Empty(t, transport.merchants)
}

// The credentials of a chunked request, which has no Content-Length, are the
// ones checked. Only a request without a body checks the saved ones.
func TestWaffoPancakeReadsCredentialsOfChunkedRequests(t *testing.T) {
	transport, _, privateKey := setupPancakeCredentialsTest(t)
	typed, err := common.Marshal(map[string]string{"merchant_id": pancakeTypedMerchant, "private_key": privateKey})
	require.NoError(t, err)
	send := func(handler gin.HandlerFunc, body string) string {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/", io.NopCloser(strings.NewReader(body)))
		require.EqualValues(t, -1, c.Request.ContentLength)
		handler(c)
		return recorder.Body.String()
	}

	for name, handler := range map[string]gin.HandlerFunc{"catalog": ListWaffoPancakeCatalog, "pair": CreateWaffoPancakePair} {
		for _, tc := range []struct{ body, merchant string }{{string(typed), pancakeTypedMerchant}, {"", pancakeSavedMerchant}} {
			transport.merchants = nil
			assert.Contains(t, send(handler, tc.body), `"message":"success"`, name)
			require.NotEmpty(t, transport.merchants, name)
			assert.Equal(t, tc.merchant, transport.merchants[0], name)
		}
		transport.merchants = nil
		assert.Contains(t, send(handler, string(typed[:len(typed)-1])), "Invalid parameters", name)
		assert.Empty(t, transport.merchants, name)
	}
	assert.Contains(t, send(CreateWaffoPancakeSubscriptionProduct, `{"name":"Plan","amount":"10"}`), `"product_name":"Plan"`)
}

func TestPancakeOrderLookupRetry(t *testing.T) {
	oldDB, oldLog, oldRedis := model.DB, model.LOG_DB, common.RedisEnabled
	oldMain, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	t.Cleanup(func() {
		model.DB, model.LOG_DB, common.RedisEnabled = oldDB, oldLog, oldRedis
		common.SetDatabaseTypes(oldMain, oldLogType)
		_ = model.PurgeSubscriptionPlanCache()
	})
	db := setupModelListControllerTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.TopUp{}, &model.Log{}, &model.SubscriptionPlan{}, &model.SubscriptionOrder{}, &model.UserSubscription{}))
	user := model.User{Username: "pancake-retry", Quota: 7}
	require.NoError(t, db.Create(&user).Error)
	plan := model.SubscriptionPlan{Title: "Pancake", PriceAmount: 2, Enabled: true, DurationUnit: "day", DurationValue: 1, TotalAmount: 5000}
	require.NoError(t, db.Create(&plan).Error)
	_ = model.PurgeSubscriptionPlanCache()
	const topup = "WAFFO_PANCAKE-retry"
	const subscription = "WAFFO_PANCAKE_SUB-retry"
	walletOrder := model.TopUp{
		UserId: user.Id, TradeNo: topup, Money: 2, CreditQuota: common.GetPointer(10000),
		PaymentProvider: model.PaymentProviderWaffoPancake, PaymentMethod: model.PaymentMethodWaffoPancake, Status: common.TopUpStatusPending,
	}
	planOrder := model.SubscriptionOrder{
		UserId: user.Id, PlanId: plan.Id, TradeNo: subscription, Money: 2,
		PaymentProvider: model.PaymentProviderWaffoPancake, PaymentMethod: model.PaymentMethodWaffoPancake, Status: common.TopUpStatusPending,
	}
	require.NoError(t, walletOrder.Insert())
	require.NoError(t, planOrder.Insert())

	buyer := service.WaffoPancakeBuyerIdentityFromUserID(user.Id)
	deliver := func(tradeNo, identity string) int {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		event := &service.WaffoPancakeWebhookEvent{
			EventType: "order.completed",
			Data:      service.WaffoPancakeWebhookData{OrderMerchantExternalID: tradeNo, MerchantProvidedBuyerIdentity: identity},
		}
		handleWaffoPancakeOrderCompleted(c, event, []byte("{}"))
		return w.Code
	}
	for _, order := range []struct {
		tradeNo string
		table   any
	}{{topup, &model.TopUp{}}, {subscription, &model.SubscriptionOrder{}}} {
		assert.Equal(t, http.StatusOK, deliver(order.tradeNo+"-missing", buyer))
		assert.Equal(t, http.StatusOK, deliver(order.tradeNo, "wrong-buyer"))
		const hook = "pancake:lookup_timeout"
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(hook, func(tx *gorm.DB) { tx.AddError(context.DeadlineExceeded) }))
		status := deliver(order.tradeNo, buyer)
		require.NoError(t, db.Callback().Query().Remove(hook))
		assert.Equal(t, http.StatusServiceUnavailable, status, order.tradeNo)
		var state string
		require.NoError(t, db.Model(order.table).Where("trade_no = ?", order.tradeNo).Select("status").Scan(&state).Error)
		require.Equal(t, common.TopUpStatusPending, state)
		for range 2 {
			require.Equal(t, http.StatusOK, deliver(order.tradeNo, buyer))
		}
	}
	require.NoError(t, db.First(&user, user.Id).Error)
	assert.Equal(t, 10007, user.Quota)
	var count int64
	require.NoError(t, db.Model(&model.UserSubscription{}).Where("user_id = ? AND plan_id = ?", user.Id, plan.Id).Count(&count).Error)
	assert.Equal(t, int64(1), count)
}
