package controller

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// epayAnswer is what the Epay of a test says about an order. Without one it
// does not know the order.
type epayAnswer struct {
	status  any
	money   string
	endTime string
}

// startTestEpay serves api.php like Epay does: with the key in the URL, a code
// of 1 for an order it knows, -1 for one it does not and -3 for a wrong key.
func startTestEpay(t *testing.T, orders map[string]epayAnswer) (asked *[]string) {
	t.Helper()
	asked = &[]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		tradeNo := query.Get("out_trade_no")
		*asked = append(*asked, tradeNo)
		answer, known := orders[tradeNo]
		var reply any
		switch {
		case r.URL.Path != "/pay/api.php" || r.Method != http.MethodGet || query.Get("act") != "order":
			reply = map[string]any{"code": -5, "msg": "No Act!"}
		case query.Get("pid") != "1000" || query.Get("key") != "synthetic-epay-key":
			reply = map[string]any{"code": -3, "msg": "商户密钥错误"}
		case !known:
			reply = map[string]any{"code": -1, "msg": "订单号不存在"}
		default:
			reply = map[string]any{"code": 1, "msg": "succ", "trade_no": "2027010216142451202", "out_trade_no": tradeNo, "type": "wxpay", "pid": 1000,
				"endtime": answer.endTime, "money": answer.money, "status": answer.status, "buyer": nil}
		}
		_, _ = w.Write([]byte("\xef\xbb\xbf" + common.GetJsonString(reply)))
	}))
	t.Cleanup(server.Close)
	operation_setting.PayAddress = server.URL + "/pay/"
	return asked
}

func setupEpayCheckTest(t *testing.T, orders map[string]epayAnswer) (*gorm.DB, *[]string) {
	t.Helper()
	setupTopUpPromotionTest(t, "[]")
	// Completing a subscription order reads the plan on a second connection.
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "epay.db")+"?_pragma=busy_timeout(5000)"), &gorm.Config{})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); assert.NoError(t, err) {
			assert.NoError(t, sqlDB.Close())
		}
	})
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.TopUp{}, &model.Log{}, &model.InviteCommission{}, &model.InviteReward{}, &model.SubscriptionPlan{}, &model.SubscriptionOrder{}, &model.UserSubscription{}, &model.SystemTask{}, &model.SystemTaskLock{}))
	model.DB, model.LOG_DB = db, db // the setup restores them
	require.NoError(t, db.Create(&model.User{Id: topUpPromotionTestUser, Username: "payer", Group: "default", Status: common.UserStatusEnabled}).Error)
	paymentSetting := operation_setting.GetPaymentSetting()
	previousMinutes, previousMethods, previousAutoCheck := paymentSetting.OrderPriceMinutes, operation_setting.PayMethods, paymentSetting.EpayAutoCheck
	t.Cleanup(func() {
		paymentSetting.OrderPriceMinutes, operation_setting.PayMethods, paymentSetting.EpayAutoCheck = previousMinutes, previousMethods, previousAutoCheck
	})
	paymentSetting.OrderPriceMinutes, paymentSetting.AmountDiscount, paymentSetting.EpayAutoCheck = 5, nil, true
	operation_setting.PayMethods = []map[string]string{{"name": "Alipay", "type": "alipay"}, {"name": "WeChat", "type": "wxpay"}}
	operation_setting.Price = 1
	return db, startTestEpay(t, orders)
}

// placeEpayOrder stores an unpaid order of 100 units for 88, age seconds old.
func placeEpayOrder(t *testing.T, db *gorm.DB, tradeNo string, age int64) {
	t.Helper()
	credit, createTime := 100*500000, common.GetTimestamp()-age
	require.NoError(t, db.Create(&model.TopUp{UserId: topUpPromotionTestUser, Amount: 100, Money: 88, CreditQuota: &credit, TradeNo: tradeNo,
		PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending, CreateTime: createTime, EpayCheckedAt: createTime}).Error)
}

func epayClock(at int64) string {
	return time.Unix(at, 0).In(time.FixedZone("", 8*3600)).Format(time.DateTime)
}

func TestEpayCheckCreditsOnlyWhatEpayReportsAsPaid(t *testing.T) {
	now := common.GetTimestamp()
	for name, tt := range map[string]struct {
		answer epayAnswer
		age    int64
		units  int
	}{
		"paid":                  {epayAnswer{1, "88.00", epayClock(now - 60)}, 120, 100},
		"paid, numbers as text": {epayAnswer{"1", "88", epayClock(now - 60)}, 120, 100},
		"paid in time, found after the price rose": {epayAnswer{1, "88.00", epayClock(now - 7100)}, 7200, 100},
		"paid after the price rose":                {epayAnswer{1, "88.00", epayClock(now - 60)}, 7200, 88},
		"paid at a time that cannot be":            {epayAnswer{1, "88.00", "0000-00-00 00:00:00"}, 7200, 88},
		"unpaid":                                   {epayAnswer{0, "88.00", ""}, 120, 0},
		"refunded":                                 {epayAnswer{2, "88.00", epayClock(now - 60)}, 120, 0},
		"frozen":                                   {epayAnswer{3, "88.00", epayClock(now - 60)}, 120, 0},
		"no status":                                {epayAnswer{nil, "88.00", epayClock(now - 60)}, 120, 0},
		"less than the order":                      {epayAnswer{1, "8.80", epayClock(now - 60)}, 120, 0},
		"no amount":                                {epayAnswer{1, "", epayClock(now - 60)}, 120, 0},
	} {
		t.Run(name, func(t *testing.T) {
			db, _ := setupEpayCheckTest(t, map[string]epayAnswer{"order": tt.answer})
			placeEpayOrder(t, db, "order", tt.age)
			before, err := model.GetUserQuota(topUpPromotionTestUser, true)
			require.NoError(t, err)

			for range 2 {
				_, _ = checkEpayOrders(context.Background())
				require.NoError(t, db.Model(&model.TopUp{}).Where("trade_no = ?", "order").Update("epay_checked_at", gorm.Expr("create_time")).Error)
			}

			after, err := model.GetUserQuota(topUpPromotionTestUser, true)
			require.NoError(t, err)
			assert.Equal(t, tt.units*500000, after-before, "credited once, or not at all")
			order, err := model.GetTopUpByTradeNo("order")
			require.NoError(t, err)
			if tt.units > 0 {
				assert.Equal(t, common.TopUpStatusSuccess, order.Status)
				assert.Equal(t, "wxpay", order.PaymentMethod, "what the user paid with")
			} else {
				assert.Equal(t, common.TopUpStatusPending, order.Status)
			}
		})
	}
}

// An administrator may have made up by hand, with a redemption code for
// example, for a payment that was lost before Epay was asked.
func TestEpayCheckAsksOnlyAboutOrdersPlacedWhileItIsOn(t *testing.T) {
	db, asked := setupEpayCheckTest(t, nil)
	plan := &model.SubscriptionPlan{Title: "Plan", PriceAmount: 10, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 1000}
	require.NoError(t, db.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	placeEpayOrder(t, db, "before the upgrade", 60)
	require.NoError(t, db.Model(&model.TopUp{}).Where("1 = 1").Update("epay_checked_at", 0).Error) // the default of the new column
	for _, on := range []bool{false, true} {
		operation_setting.GetPaymentSetting().EpayAutoCheck = on
		assert.Contains(t, topUpPromotionRequest(RequestEpay, http.MethodPost, `{"amount":5,"payment_method":"alipay"}`).Body.String(), "success")
		assert.Contains(t, topUpPromotionRequest(SubscriptionRequestEpay, http.MethodPost, fmt.Sprintf(`{"plan_id":%d,"payment_method":"alipay"}`, plan.Id)).Body.String(), "success")
	}
	var topUp model.TopUp
	var subscription model.SubscriptionOrder
	require.NoError(t, db.Last(&topUp).Error)
	require.NoError(t, db.Last(&subscription).Error)
	for _, table := range []any{&model.TopUp{}, &model.SubscriptionOrder{}} { // a minute passes
		require.NoError(t, db.Model(table).Where("epay_checked_at > 0").Update("epay_checked_at", gorm.Expr("epay_checked_at - 60")).Error)
		require.NoError(t, db.Model(table).Where("1 = 1").Update("create_time", gorm.Expr("create_time - 60")).Error)
	}

	_, err := checkEpayOrders(context.Background())

	require.NoError(t, err)
	assert.Equal(t, []string{topUp.TradeNo, subscription.TradeNo}, *asked)
}

func TestEpayCheckStartsSubscriptions(t *testing.T) {
	db, _ := setupEpayCheckTest(t, map[string]epayAnswer{"SUB": {1, "10.00", epayClock(common.GetTimestamp())}})
	plan := &model.SubscriptionPlan{Title: "Plan", PriceAmount: 10, DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1, Enabled: true, TotalAmount: 1000}
	require.NoError(t, db.Create(plan).Error)
	model.InvalidateSubscriptionPlanCache(plan.Id)
	require.NoError(t, (&model.SubscriptionOrder{UserId: topUpPromotionTestUser, PlanId: plan.Id, Money: 10, TradeNo: "SUB", PaymentMethod: "alipay", PaymentProvider: model.PaymentProviderEpay,
		Status: common.TopUpStatusPending, CreateTime: common.GetTimestamp() - 60, EpayCheckedAt: common.GetTimestamp() - 60}).Insert())

	assert.True(t, epayCheckHandler{}.Enabled())
	summary, err := checkEpayOrders(context.Background())

	require.NoError(t, err)
	assert.Equal(t, epayCheckSummary{Checked: 1, Credited: 1}, summary)
	var subscriptions int64
	require.NoError(t, db.Model(&model.UserSubscription{}).Where("plan_id = ?", plan.Id).Count(&subscriptions).Error)
	assert.EqualValues(t, 1, subscriptions)
	assert.False(t, epayCheckHandler{}.Enabled(), "nothing is left to ask about")
}

func TestEpayCheckKeepsAskingUntilEpayAnswers(t *testing.T) {
	now := common.GetTimestamp()
	orders := map[string]epayAnswer{"paid": {1, "88.00", epayClock(now - 50)}}
	db, asked := setupEpayCheckTest(t, orders)
	address := operation_setting.PayAddress
	for i, tradeNo := range []string{"abandoned", "abandoned-2", "abandoned-3", "paid", "new"} {
		placeEpayOrder(t, db, tradeNo, []int64{600, 500, 400, 60, 10}[i])
	}
	// Nobody answers, then a firewall does, then something redirects.
	operation_setting.PayAddress = "http://127.0.0.1:1"
	summary, err := checkEpayOrders(context.Background())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "synthetic-epay-key", "the error is shown and logged")
	assert.Equal(t, epayCheckSummary{Checked: 3, Failed: 3}, summary, "no more than three tries")
	redirected := false
	for _, answer := range []http.HandlerFunc{
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html>Checking your browser</html>"))
		},
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		func(w http.ResponseWriter, r *http.Request) {
			redirected = redirected || r.URL.Path == "/elsewhere"
			http.Redirect(w, r, "/elsewhere?"+r.URL.RawQuery, http.StatusFound)
		},
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://pay.example.com:{port}"+r.URL.RequestURI())
			w.WriteHeader(http.StatusMovedPermanently)
		},
	} {
		server := httptest.NewServer(answer)
		operation_setting.PayAddress = server.URL
		_, err := checkEpayOrders(context.Background())
		if assert.Error(t, err) {
			assert.NotContains(t, err.Error(), "synthetic-epay-key", "the error is shown and logged")
		}
		server.Close()
	}
	assert.False(t, redirected, "the key is not sent to another address")
	operation_setting.PayAddress = "http://pay.example.invalid"
	_, err = checkEpayOrders(context.Background())
	assert.ErrorIs(t, err, errEpayQueryHTTPS)

	// It is back: everything that is old enough is asked about at once.
	operation_setting.PayAddress = address
	summary, err = checkEpayOrders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, epayCheckSummary{Checked: 4, Credited: 1, Unpaid: 3}, summary)
	assert.Equal(t, []string{"paid", "abandoned-3", "abandoned-2", "abandoned"}, *asked, "the newest first")
	summary, err = checkEpayOrders(context.Background())
	require.NoError(t, err)
	assert.Zero(t, summary.Checked)

	// A wrong key is an answer that the administrator has to see.
	operation_setting.EpayKey = "another-key"
	require.NoError(t, db.Model(&model.TopUp{}).Where("1 = 1").Update("epay_checked_at", gorm.Expr("create_time")).Error)
	_, err = checkEpayOrders(context.Background())
	assert.ErrorContains(t, err, "商户密钥错误")

	operation_setting.GetPaymentSetting().EpayAutoCheck = false
	assert.False(t, epayCheckHandler{}.Enabled())
}

// Whoever answers for Epay gets the merchant key and decides what is credited.
func TestEpayCheckNeedsATrustedCertificate(t *testing.T) {
	db, _ := setupEpayCheckTest(t, nil)
	asked := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = true
		_, _ = w.Write([]byte(`{"code":1,"out_trade_no":"order","money":"88","status":1}`))
	}))
	t.Cleanup(server.Close)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	operation_setting.PayAddress = server.URL
	transport := http.DefaultTransport.(*http.Transport)
	previous := transport.TLSClientConfig
	t.Cleanup(func() { transport.TLSClientConfig = previous })
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // TLS_INSECURE_SKIP_VERIFY
	placeEpayOrder(t, db, "order", 60)

	summary, err := checkEpayOrders(context.Background())

	assert.ErrorContains(t, err, "certificate")
	assert.Zero(t, summary.Credited)
	assert.False(t, asked)
}

func TestEpayCheckLeavesTheOrderToItsNotification(t *testing.T) {
	db, _ := setupEpayCheckTest(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := model.RechargeEpay("order", "alipay", "", nil) // the notification
		assert.NoError(t, err)
		_, _ = w.Write([]byte(`{"code":1,"out_trade_no":"order","money":"88","status":1}`))
	}))
	t.Cleanup(server.Close)
	operation_setting.PayAddress = server.URL
	placeEpayOrder(t, db, "order", 60)

	summary, err := checkEpayOrders(context.Background())

	require.NoError(t, err)
	assert.Equal(t, epayCheckSummary{Checked: 1}, summary, "it was not lost")
}

// A paid order is tried again at once when the database failed, whatever its age.
func TestEpayCheckTriesAgainAfterADatabaseFailure(t *testing.T) {
	now := common.GetTimestamp()
	db, _ := setupEpayCheckTest(t, map[string]epayAnswer{"order": {1, "88", epayClock(now - 60)}})
	placeEpayOrder(t, db, "order", 2*86400+3600)
	down := true
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:down", func(tx *gorm.DB) {
		if down && tx.Statement.Table == "users" {
			_ = tx.AddError(mysqldriver.ErrInvalidConn)
		}
	}))

	summary, err := checkEpayOrders(context.Background())
	require.Error(t, err)
	assert.Equal(t, epayCheckSummary{Checked: 1, Failed: 1}, summary)
	down = false
	summary, err = checkEpayOrders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Credited)
}

func TestEpayCheckWaitsLongerWhileNothingCanBeChecked(t *testing.T) {
	const now = 1_800_000_000
	latest := &model.SystemTask{Status: model.SystemTaskStatusSucceeded, UpdatedAt: now}
	waits := func() (waits int64) {
		for ; ; waits++ {
			if _, due := (epayCheckHandler{}).NextRun(latest, now+waits); due {
				return waits
			}
		}
	}
	assert.EqualValues(t, 15, waits())
	latest.Status, latest.Result = model.SystemTaskStatusFailed, `{"checked":3,"failed":3}`
	var got []int64
	for range 6 {
		got = append(got, waits())
		payload, _ := epayCheckHandler{}.NextRun(latest, now)
		latest.Payload = common.GetJsonString(payload)
	}
	assert.Equal(t, []int64{30, 60, 120, 240, 300, 300}, got)
	latest.Result = `{"checked":9,"unpaid":8,"failed":1}`
	assert.EqualValues(t, 15, waits(), "one order that fails does not delay the others")
}

// The report of a payment that was made in time can arrive hours later, for
// example when the administrator has Epay send it again.
func TestLateEpayReportIsSettledByTheTimeOfThePayment(t *testing.T) {
	now := common.GetTimestamp()
	db, _ := setupEpayCheckTest(t, map[string]epayAnswer{
		"in-time":  {1, "88.00", epayClock(now - 7100)},
		"late":     {1, "88.00", epayClock(now - 60)},
		"unknown":  {0, "88.00", ""},
		"refunded": {2, "88.00", epayClock(now - 7100)},
		"frozen":   {3, "88.00", epayClock(now - 7100)},
	})
	left, leave := context.WithCancel(context.Background())
	leave() // the browser does not wait for the answer
	for tradeNo, units := range map[string]int{"in-time": 100, "late": 88, "unknown": 88, "refunded": 0, "frozen": 0} {
		placeEpayOrder(t, db, tradeNo, 7200)
		before, err := model.GetUserQuota(topUpPromotionTestUser, true)
		require.NoError(t, err)
		params, err := epay.GenerateParamsWithError(map[string]string{
			"pid": "1000", "trade_no": "1", "out_trade_no": tradeNo, "type": "alipay", "name": "TUC100", "money": "88", "trade_status": epay.StatusTradeSuccess,
		}, operation_setting.EpayKey)
		require.NoError(t, err)
		form := url.Values{}
		for key, value := range params {
			form.Set(key, value)
		}
		// The browser of the user who paid comes back with the same report.
		for _, callback := range []gin.HandlerFunc{EpayReturn, EpayNotify} {
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/?"+form.Encode(), nil).WithContext(left)
			callback(ctx)
			after, err := model.GetUserQuota(topUpPromotionTestUser, true)
			require.NoError(t, err)
			assert.Equal(t, units*500000, after-before, "%s: credited by the first report and not by the second", tradeNo)
		}
	}
	var addresses []string
	require.NoError(t, db.Model(&model.Log{}).Where("type = ?", model.LogTypeTopup).Distinct().Pluck("ip", &addresses).Error)
	assert.Equal(t, []string{""}, addresses, "the address of the user is not logged")

	// Nor is a refunded order credited while orders keep their price for longer.
	operation_setting.GetPaymentSetting().OrderPriceMinutes = operation_setting.MaxOrderPriceMinutes
	_, err := epayReportTerms(context.Background(), GetEpayClient(), "refunded")
	assert.ErrorIs(t, err, errEpayOrderReversed)
}

func TestEpayCheckVerifiesRSAAnswers(t *testing.T) {
	db, _ := setupEpayCheckTest(t, nil)
	paymentSetting := operation_setting.GetPaymentSetting()
	previous := *paymentSetting
	t.Cleanup(func() {
		paymentSetting.EpaySignType, paymentSetting.EpayMerchantPrivateKey, paymentSetting.EpayPlatformPublicKey = previous.EpaySignType, previous.EpayMerchantPrivateKey, previous.EpayPlatformPublicKey
	})
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	privateKey, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	publicKey, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	paymentSetting.EpaySignType = operation_setting.EpaySignTypeRSA
	paymentSetting.EpayMerchantPrivateKey, paymentSetting.EpayPlatformPublicKey = base64.StdEncoding.EncodeToString(privateKey), base64.StdEncoding.EncodeToString(publicKey)
	// The request and the answer are those of the documentation of Epay.
	forged, refunded := true, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm())
		request := make(map[string]string, len(r.PostForm))
		for name := range r.PostForm {
			request[name] = r.PostForm.Get(name)
		}
		keys, values := epay.ParamsSort(epay.ParamsFilter(request))
		digest := sha256.Sum256([]byte(epay.CreateUrlString(keys, values)))
		signature, err := base64.StdEncoding.DecodeString(request["sign"])
		if r.Method != http.MethodPost || r.URL.Path != "/api/pay/query" || request["pid"] != "1000" || request["sign_type"] != "RSA" || request["timestamp"] == "" ||
			err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
			_, _ = w.Write([]byte(`{"code":-1,"msg":"签名校验失败"}`))
			return
		}
		now := common.GetTimestamp()
		fields := map[string]string{"code": "0", "trade_no": "20160806151343349", "out_trade_no": request["out_trade_no"], "api_trade_no": "40001249985198893", "type": "alipay", "status": "1", "pid": "1000",
			"addtime": epayClock(now - 60), "endtime": epayClock(now - 30), "name": "TUC100", "money": "88.00", "refundmoney": refunded, "buyer": "openid", "clientip": "203.0.113.7", "timestamp": fmt.Sprint(now)}
		keys, values = epay.ParamsSort(epay.ParamsFilter(fields))
		digest = sha256.Sum256([]byte(epay.CreateUrlString(keys, values)))
		signature, err = rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		assert.NoError(t, err)
		answer := make(map[string]any, len(fields))
		for name, value := range fields {
			if value != "" {
				answer[name] = value
			}
		}
		answer["code"], answer["status"], answer["pid"] = 0, 1, 1000
		if forged {
			answer["money"] = "88.01"
		}
		answer["sign"], answer["sign_type"] = base64.StdEncoding.EncodeToString(signature), "RSA"
		_, _ = w.Write([]byte(common.GetJsonString(answer)))
	}))
	t.Cleanup(server.Close)
	operation_setting.PayAddress = server.URL
	placeEpayOrder(t, db, "order", 60)

	summary, err := checkEpayOrders(context.Background())
	assert.ErrorIs(t, err, epay.ErrInvalidSignature)
	assert.Zero(t, summary.Credited)

	forged, refunded = false, "8.00"
	summary, err = checkEpayOrders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, epayCheckSummary{Checked: 1, Unpaid: 1}, summary, "a part was refunded")

	refunded = ""
	require.NoError(t, db.Model(&model.TopUp{}).Where("1 = 1").Update("epay_checked_at", gorm.Expr("create_time")).Error)
	summary, err = checkEpayOrders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Credited)
}

// An order is asked about again after half of the age it had at the last
// question, for three days. The same on every database.
func TestUnpaidEpayOrdersAreDueLessAndLessOften(t *testing.T) {
	previousDB := model.DB
	t.Cleanup(func() { model.DB = previousDB })
	for name, dialector := range map[string]gorm.Dialector{
		"sqlite": sqlite.Open(":memory:"), "mysql": mysql.Open(os.Getenv("TEST_MYSQL_DSN")), "postgres": postgres.Open(os.Getenv("TEST_POSTGRES_DSN")),
	} {
		t.Run(name, func(t *testing.T) {
			if name != "sqlite" && os.Getenv("TEST_"+strings.ToUpper(name)+"_DSN") == "" {
				t.Skip("no test database is configured")
			}
			db, err := gorm.Open(dialector, &gorm.Config{})
			require.NoError(t, err)
			tables := []any{&model.TopUp{}, &model.SubscriptionOrder{}}
			require.NoError(t, db.Migrator().DropTable(tables...))
			require.NoError(t, db.AutoMigrate(tables...))
			t.Cleanup(func() { assert.NoError(t, db.Migrator().DropTable(tables...)) })
			model.DB = db
			const now = int64(1_800_000_000)
			for tradeNo, order := range map[string]struct{ age, checked int64 }{
				"new":                         {29, -1},
				"first time":                  {30, -1},
				"again after 30 seconds":      {90, 30},
				"not after 20 seconds":        {90, 20},
				"half of an hour later":       {5400, 1800},
				"less than half of an hour":   {5400, 1700},
				"after an outage of two days": {2*86400 + 60, 2 * 86400},
				"almost three days old":       {3*86400 - 1, 86400},
				"three days old":              {3 * 86400, -1},
			} {
				checkedAt := now - order.age // not asked about yet
				if order.checked >= 0 {
					checkedAt = now - order.checked
				}
				require.NoError(t, db.Create(&model.TopUp{UserId: 1, TradeNo: tradeNo, PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending, CreateTime: now - order.age, EpayCheckedAt: checkedAt}).Error)
			}
			for tradeNo, order := range map[string]model.TopUp{
				"another gateway":    {PaymentProvider: model.PaymentProviderStripe, Status: common.TopUpStatusPending, EpayCheckedAt: now - 60},
				"paid":               {PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusSuccess, EpayCheckedAt: now - 60},
				"before the upgrade": {PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending},
			} {
				order.TradeNo, order.CreateTime = tradeNo, now-60
				require.NoError(t, db.Create(&order).Error)
			}
			require.NoError(t, db.Create(&model.SubscriptionOrder{TradeNo: "subscription", PaymentProvider: model.PaymentProviderEpay, Status: common.TopUpStatusPending, CreateTime: now - 60, EpayCheckedAt: now - 60}).Error)

			orders, err := model.UnpaidEpayOrders(now, 50)
			require.NoError(t, err)
			var due []string
			for i := range orders {
				due = append(due, orders[i].TradeNo)
				require.NoError(t, orders[i].SetEpayChecked(now))
			}
			slices.Sort(due)
			assert.Equal(t, []string{"after an outage of two days", "again after 30 seconds", "almost three days old", "first time", "half of an hour later", "subscription"}, due)
			orders, err = model.UnpaidEpayOrders(now, 50)
			require.NoError(t, err)
			assert.Empty(t, orders)
		})
	}
}
