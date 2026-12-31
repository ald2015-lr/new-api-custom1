package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/internal/dbfault"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	hosttypes "github.com/QuantumNous/new-api/types"
	"github.com/gin-gonic/gin"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// A subscription_first user whose subscription cannot cover the request falls back to
// the wallet according to the plan's current allow_wallet_overflow setting, even when
// the subscription row's snapshot was persisted as false by earlier full-row saves.
func TestNewBillingSessionSubscriptionFirstWalletOverflowFollowsPlan(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		walletQuota  = 1_000_000
		subTotal     = int64(1_000_000)
		subUsed      = int64(997_000)
		requestQuota = 5000
	)
	trialEnd := time.Date(3025, time.January, 1, 0, 0, 0, 0, time.UTC).Unix()

	cases := []struct {
		name          string
		planAllows    bool
		expectFunding bool
	}{
		{name: "plan allows wallet overflow", planAllows: true, expectFunding: true},
		{name: "plan disallows wallet overflow", planAllows: false},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			userId := 810 + i
			planId := 820 + i
			subId := 830 + i
			seedUser(t, userId, walletQuota)
			require.NoError(t, model.DB.Create(&model.SubscriptionPlan{
				Id:                  planId,
				Title:               "Trial",
				DurationUnit:        model.SubscriptionDurationYear,
				DurationValue:       1000,
				TotalAmount:         subTotal,
				AllowWalletOverflow: common.GetPointer(tc.planAllows),
			}).Error)
			model.InvalidateSubscriptionPlanCache(planId)
			t.Cleanup(func() { model.InvalidateSubscriptionPlanCache(planId) })
			require.NoError(t, model.DB.Create(&model.UserSubscription{
				Id:          subId,
				UserId:      userId,
				PlanId:      planId,
				AmountTotal: subTotal,
				AmountUsed:  subUsed,
				StartTime:   time.Now().Unix(),
				EndTime:     trialEnd,
				Status:      "active",
				// Legacy NULL snapshot already written back as false before the fix.
				AllowWalletOverflow: false,
			}).Error)

			relayInfo := &relaycommon.RelayInfo{
				UserId:          userId,
				RequestId:       fmt.Sprintf("req-wallet-overflow-%d", i),
				IsPlayground:    true,
				ForcePreConsume: true,
				OriginModelName: "gpt-test",
				UserSetting:     dto.UserSetting{BillingPreference: "subscription_first"},
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			// Billing reads the client's language from the request.
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			session, apiErr := NewBillingSession(ctx, relayInfo, requestQuota)

			assert.Equal(t, subUsed, getSubscriptionUsed(t, subId))
			if tc.expectFunding {
				require.Nil(t, apiErr)
				require.NotNil(t, session)
				assert.Equal(t, BillingSourceWallet, relayInfo.BillingSource)
				assert.Equal(t, requestQuota, relayInfo.FinalPreConsumedQuota)
				assert.Equal(t, walletQuota-requestQuota, getUserQuota(t, userId))
				return
			}
			require.NotNil(t, apiErr)
			assert.Nil(t, session)
			assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
			assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
			assert.True(t, types.IsSkipRetryError(apiErr))
			assert.False(t, types.IsRecordErrorLog(apiErr))
			assert.Equal(t, "订阅额度不足，且当前订阅套餐不允许额度用尽后使用钱包余额: subscription quota insufficient, need=5000", apiErr.Error())
			assert.Equal(t, walletQuota, getUserQuota(t, userId))
		})
	}
}

// Settling more than the subscription has left charges the subscription up to its
// total and, when the plan allows wallet overflow, the rest to the wallet. Before,
// the whole settlement failed and the overage was never charged.
func TestSubscriptionSettleOverageGoesToWalletWhenPlanAllows(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		walletQuota = 1_000_000
		subTotal    = int64(1_000_000)
		subUsed     = int64(997_000) // 3000 left
		preConsume  = 2000
		actual      = 5000
	)
	cases := []struct {
		name        string
		planAllows  bool
		wantWallet  int
		wantOverage int64
	}{
		{name: "plan allows wallet overflow", planAllows: true, wantWallet: walletQuota - 2000, wantOverage: 2000},
		{name: "plan disallows wallet overflow", planAllows: false, wantWallet: walletQuota},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			userId, planId, subId := 840+i, 850+i, 860+i
			seedUser(t, userId, walletQuota)
			require.NoError(t, model.DB.Create(&model.SubscriptionPlan{
				Id: planId, Title: "Monthly", DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1,
				TotalAmount: subTotal, AllowWalletOverflow: common.GetPointer(tc.planAllows),
			}).Error)
			model.InvalidateSubscriptionPlanCache(planId)
			t.Cleanup(func() { model.InvalidateSubscriptionPlanCache(planId) })
			require.NoError(t, model.DB.Create(&model.UserSubscription{
				Id: subId, UserId: userId, PlanId: planId, AmountTotal: subTotal, AmountUsed: subUsed,
				StartTime: time.Now().Unix(), EndTime: time.Now().Add(24 * time.Hour).Unix(), Status: "active",
				AllowWalletOverflow: tc.planAllows,
			}).Error)

			relayInfo := &relaycommon.RelayInfo{
				UserId:          userId,
				RequestId:       fmt.Sprintf("req-settle-overage-%d", i),
				IsPlayground:    true,
				ForcePreConsume: true,
				OriginModelName: "gpt-test",
				UserSetting:     dto.UserSetting{BillingPreference: "subscription_first"},
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			session, apiErr := NewBillingSession(ctx, relayInfo, preConsume)
			require.Nil(t, apiErr)
			require.Equal(t, BillingSourceSubscription, relayInfo.BillingSource)

			require.NoError(t, session.Settle(actual))

			assert.Equal(t, subTotal, getSubscriptionUsed(t, subId), "subscription is used up to its total")
			assert.Equal(t, tc.wantWallet, getUserQuota(t, userId))
			assert.Equal(t, int64(1000), relayInfo.SubscriptionPostDelta, "only the part the subscription could cover")
			assert.Equal(t, tc.wantOverage, relayInfo.SubscriptionWalletOverflow)
			assert.Equal(t, tc.wantOverage, getWalletSpentQuota(t, userId), "only the overflow charged to the wallet is wallet usage")
			assert.False(t, session.NeedsRefund(), "a settled session must not be refunded")
		})
	}
}

// A wallet session changes the wallet usage counter by exactly its net charge:
// refunds of its own charges net out because they follow the request start.
func TestWalletBillingSessionMovesWalletUsageByNetCharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const walletQuota, preConsume = 1_000_000, 5000
	cases := []struct {
		name      string
		finish    func(t *testing.T, session *BillingSession)
		wantSpent int64
	}{
		{name: "settle below the reservation", wantSpent: 3000, finish: func(t *testing.T, session *BillingSession) {
			require.NoError(t, session.Settle(3000))
		}},
		{name: "settle above the reservation", wantSpent: 8000, finish: func(t *testing.T, session *BillingSession) {
			require.NoError(t, session.Settle(8000))
		}},
		{name: "refund", wantSpent: 0, finish: func(t *testing.T, session *BillingSession) {
			require.NoError(t, session.funding.Refund())
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			userId := 870 + i
			seedUser(t, userId, walletQuota)
			relayInfo := &relaycommon.RelayInfo{
				UserId:          userId,
				RequestId:       fmt.Sprintf("req-wallet-usage-%d", i),
				IsPlayground:    true,
				ForcePreConsume: true,
				OriginModelName: "gpt-test",
				StartTime:       time.Now(),
				UserSetting:     dto.UserSetting{BillingPreference: "wallet_only"},
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			session, apiErr := NewBillingSession(ctx, relayInfo, preConsume)
			require.Nil(t, apiErr)
			require.Equal(t, BillingSourceWallet, relayInfo.BillingSource)
			require.EqualValues(t, preConsume, getWalletSpentQuota(t, userId))

			tc.finish(t, session)

			assert.Equal(t, tc.wantSpent, getWalletSpentQuota(t, userId))
			assert.Equal(t, walletQuota-int(tc.wantSpent), getUserQuota(t, userId))
		})
	}
}

// A database that fails is not a subscription without quota: the request ends
// with a server error, and neither the wallet nor the subscription is charged.
func TestSubscriptionDatabaseErrorDoesNotChargeTheWallet(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, planId, subId, walletQuota = 860, 861, 862, 1_000_000
	seedUser(t, userId, walletQuota)
	require.NoError(t, model.DB.Create(&model.SubscriptionPlan{Id: planId, Title: "Trial", DurationUnit: model.SubscriptionDurationYear, DurationValue: 1, TotalAmount: 10_000}).Error)
	model.InvalidateSubscriptionPlanCache(planId)
	t.Cleanup(func() { model.InvalidateSubscriptionPlanCache(planId) })
	require.NoError(t, model.DB.Create(&model.UserSubscription{Id: subId, UserId: userId, PlanId: planId, AmountTotal: 10_000, EndTime: time.Now().Unix() + 86400, Status: "active"}).Error)
	newSession := func(requestId string) (*BillingSession, *relaycommon.RelayInfo, *types.NewAPIError) {
		relayInfo := &relaycommon.RelayInfo{UserId: userId, RequestId: requestId, IsPlayground: true, ForcePreConsume: true, OriginModelName: "gpt-test", UserSetting: dto.UserSetting{BillingPreference: "subscription_first"}}
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		session, apiErr := NewBillingSession(ctx, relayInfo, 2000)
		return session, relayInfo, apiErr
	}
	failUpdates := func(fail bool) {
		const name = "test:fail_subscription_update"
		if !fail {
			require.NoError(t, model.DB.Callback().Update().Remove(name))
			return
		}
		require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table == "user_subscriptions" {
				_ = tx.AddError(&mysqldriver.MySQLError{Number: 1205, Message: "Lock wait timeout exceeded"})
			}
		}))
	}

	failUpdates(true)
	session, _, apiErr := newSession("req-db-error")
	failUpdates(false)
	require.NotNil(t, apiErr)
	assert.Nil(t, session)
	assert.Equal(t, types.ErrorCodeUpdateDataError, apiErr.GetErrorCode())
	assert.Equal(t, http.StatusInternalServerError, apiErr.StatusCode)
	assert.Equal(t, walletQuota, getUserQuota(t, userId))
	assert.Zero(t, getSubscriptionUsed(t, subId))

	// The same for quota reserved later, while running out of it stays a 403.
	session, relayInfo, apiErr := newSession("req-reserve")
	require.Nil(t, apiErr)
	assert.Equal(t, BillingSourceSubscription, relayInfo.BillingSource)
	assert.Equal(t, "Trial", relayInfo.SubscriptionPlanTitle)
	failUpdates(true)
	err := session.Reserve(3000)
	failUpdates(false)
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, types.ErrorCodeUpdateDataError, apiErr.GetErrorCode())
	require.ErrorAs(t, session.Reserve(20_000), &apiErr)
	assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
	assert.EqualValues(t, 2000, getSubscriptionUsed(t, subId))
	assert.Equal(t, walletQuota, getUserQuota(t, userId))
}

// Another server can sell or assign a subscription while this one still
// remembers that the user has none. A user whose wallet cannot pay gets the
// subscription at once instead of a refusal.
func TestSubscriptionOfAnotherServerIsUsedBeforeARefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, planId, subId = 880, 881, 882
	seedUser(t, userId, 0)
	request := func(requestId string) (*relaycommon.RelayInfo, *types.NewAPIError) {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		relayInfo := &relaycommon.RelayInfo{UserId: userId, RequestId: requestId, IsPlayground: true, OriginModelName: "gpt-test"}
		_, apiErr := NewBillingSession(ctx, relayInfo, 2000)
		return relayInfo, apiErr
	}
	_, apiErr := request("req-no-subscription")
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)

	seedActiveSubscription(t, userId, planId, subId)
	relayInfo, apiErr := request("req-sold-elsewhere")
	require.Nil(t, apiErr)
	assert.Equal(t, BillingSourceSubscription, relayInfo.BillingSource)
	assert.EqualValues(t, 2000, getSubscriptionUsed(t, subId))
}

// seedActiveSubscription writes a plan and an active subscription past the
// caches of this server.
func seedActiveSubscription(t *testing.T, userId int, planId int, subId int) {
	t.Helper()
	require.NoError(t, model.DB.Create(&model.SubscriptionPlan{Id: planId, Title: "Trial", DurationUnit: model.SubscriptionDurationYear, DurationValue: 1, TotalAmount: 100_000}).Error)
	model.InvalidateSubscriptionPlanCache(planId)
	t.Cleanup(func() { model.InvalidateSubscriptionPlanCache(planId) })
	require.NoError(t, model.DB.Create(&model.UserSubscription{Id: subId, UserId: userId, PlanId: planId, AmountTotal: 100_000, EndTime: time.Now().Unix() + 86400, Status: "active"}).Error)
}

// The server stops only when nothing moves money any more: neither the refund
// of a failed request, which runs after its answer, nor what it cut off itself,
// a request that never ends and a WebSocket session. A refund that does not
// end in time is logged with user, amount and request.
func TestServerStopWaitsForCharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, planId, subId = 890, 891, 892
	seedUser(t, userId, 0)
	seedActiveSubscription(t, userId, planId, subId)
	charge := func(c *gin.Context) *relaycommon.RelayInfo {
		relayInfo := &relaycommon.RelayInfo{UserId: userId, RequestId: c.Query("id"), IsPlayground: true, OriginModelName: "gpt-test"}
		relayInfo.UserSetting.BillingPreference = "subscription_only"
		if apiErr := PreConsumeBilling(c, 2000, relayInfo); apiErr != nil {
			t.Error(apiErr)
		}
		return relayInfo
	}
	running := make(chan struct{}, 2)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		defer TrackRequest(c)()
		c.Next()
	})
	engine.GET("/fails", func(c *gin.Context) {
		charge(c).Billing.Refund(c)
		c.Status(http.StatusBadRequest)
	})
	engine.GET("/hangs", func(c *gin.Context) {
		relayInfo := charge(c)
		running <- struct{}{}
		<-c.Request.Context().Done()
		relayInfo.Billing.Refund(c)
	})
	upgrader := websocket.Upgrader{}
	engine.GET("/socket", func(c *gin.Context) {
		conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			t.Error(err)
			return
		}
		relayInfo := charge(c)
		running <- struct{}{}
		_, _, _ = conn.ReadMessage()
		if err := relayInfo.Billing.Settle(500); err != nil {
			t.Error(err)
		}
	})
	start := func() (*http.Server, string) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		srv := &http.Server{Handler: engine, ConnContext: KeepClientConn}
		go func() { _ = srv.Serve(listener) }()
		t.Cleanup(func() { _ = srv.Close() })
		return srv, listener.Addr().String()
	}

	// The refund waits for the row of the subscription.
	const callback = "test:hold_refund"
	refunding, release := make(chan struct{}, 1), make(chan struct{})
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if sub, ok := tx.Statement.Dest.(*model.UserSubscription); ok && sub.AmountUsed == 0 {
			refunding <- struct{}{}
			<-release
		}
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Update().Remove(callback) })
	srv, address := start()
	response, err := http.Get("http://" + address + "/fails?id=req-fails")
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	<-refunding
	DrainServer(srv, time.Minute)
	logs := captureErrorLog(func() { WaitForBilling(time.Millisecond) })
	assert.Contains(t, logs, "refund of failed request req-fails: user 890, funding subscription, 2000 to be given back")
	ended := make(chan struct{})
	go func() {
		WaitForBilling(time.Minute)
		close(ended)
	}()
	select {
	case <-ended:
		t.Error("the server exits while a refund is running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-ended
	assert.Zero(t, getSubscriptionUsed(t, subId))

	srv, address = start()
	go func() {
		if response, err := http.Get("http://" + address + "/hangs?id=req-hangs"); err == nil {
			_ = response.Body.Close()
		}
	}()
	client, _, err := websocket.DefaultDialer.Dial("ws://"+address+"/socket?id=req-socket", nil)
	require.NoError(t, err)
	defer client.Close()
	<-running
	<-running
	require.EqualValues(t, 4000, getSubscriptionUsed(t, subId))
	DrainServer(srv, time.Millisecond)
	WaitForBilling(time.Minute)
	assert.EqualValues(t, 500, getSubscriptionUsed(t, subId))
}

// captureErrorLog returns what run writes to the error log.
func captureErrorLog(run func()) string {
	var logs bytes.Buffer
	swap := func(writer io.Writer) (previous io.Writer) {
		common.LogWriterMu.Lock()
		defer common.LogWriterMu.Unlock()
		previous, gin.DefaultErrorWriter = gin.DefaultErrorWriter, writer
		return previous
	}
	previous := swap(&logs)
	defer swap(previous)
	run()
	return logs.String()
}

// A process that exits while a reservation still waits for the database names it:
// what was charged so far and what is being charged, before a request is sent as
// well as for the next answer of a Realtime session.
func TestServerStopNamesAWaitingReservation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, planId, subId = 895, 896, 897
	seedUser(t, userId, 1_000_000)
	seedActiveSubscription(t, userId, planId, subId)
	const callback = "test:hold_reservation"
	waiting, release := make(chan struct{}), make(chan struct{})
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "user_subscriptions" || tx.Statement.Table == "users" {
			waiting <- struct{}{}
			<-release
		}
	}))
	t.Cleanup(func() { _ = model.DB.Callback().Update().Remove(callback) })

	for i, source := range []string{BillingSourceSubscription, BillingSourceWallet} {
		relayInfo := &relaycommon.RelayInfo{UserId: userId, TokenId: 7, RequestId: fmt.Sprintf("req-waits-%d", i), IsPlayground: true, ForcePreConsume: true, OriginModelName: "gpt-test", RelayFormat: types.RelayFormatOpenAIRealtime}
		relayInfo.UserSetting.BillingPreference = source + "_only"
		request := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = request
			defer TrackRequest(ctx)()
			for _, target := range []int{2000, 3400} {
				if apiErr := PreConsumeBilling(ctx, target, relayInfo); apiErr != nil {
					t.Error(apiErr)
				}
			}
			if err := relayInfo.Billing.Settle(3400); err != nil {
				t.Error(err)
			}
		}()
		for _, want := range []string{"charged so far 0, now being charged 2000", "charged so far 2000, now being charged 1400"} {
			<-waiting
			logs := captureErrorLog(func() { WaitForBilling(time.Millisecond) })
			assert.Contains(t, logs, fmt.Sprintf("reservation for request %s: user %d, funding %s, %s, token 7", relayInfo.RequestId, userId, source, want))
			release <- struct{}{}
		}
		<-ended
	}
}

// The refund and the settlement of a task hold up the exit too, up to their last
// step, the usage log.
func TestServerStopWaitsForTheBillingOfTasks(t *testing.T) {
	truncate(t)
	const userID, channelID = 898, 899
	seedUser(t, userID, 10_000)
	seedChannel(t, channelID)
	const callback = "test:hold_log"
	waiting, release := make(chan struct{}), make(chan struct{})
	require.NoError(t, model.LOG_DB.Callback().Create().Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "logs" {
			waiting <- struct{}{}
			<-release
		}
	}))
	t.Cleanup(func() { _ = model.LOG_DB.Callback().Create().Remove(callback) })
	refunded, settled := makeTask(userID, channelID, 500, 0, BillingSourceWallet, 0), makeTask(userID, channelID, 500, 0, BillingSourceWallet, 0)
	refunded.TaskID, settled.TaskID = "task_refunded", "task_settled"
	drawing := &model.Midjourney{UserId: userID, MjId: "drawing", ChannelId: channelID, Quota: 300, Progress: "0%"}
	for _, row := range []any{refunded, settled, drawing} {
		require.NoError(t, model.DB.Create(row).Error)
	}
	drawing.Status, drawing.Progress = "FAILURE", "100%"

	for want, work := range map[string]func(){
		"the refund of task task_refunded: user 898, charged so far 500 quota": func() { RefundTaskQuota(context.Background(), refunded, "refused") },
		"the settlement of task task_settled: user 898, charged so far 500 quota": func() {
			RecalculateTaskQuota(context.Background(), settled, 700, common.NewMessage("actual usage"))
		},
		"the refund of failed Midjourney task drawing: user 898, 300 quota": func() { FailMidjourneyTask(context.Background(), drawing, "", "refused") },
	} {
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			work()
		}()
		<-waiting
		assert.Contains(t, captureErrorLog(func() { WaitForBilling(time.Millisecond) }), want)
		release <- struct{}{}
		WaitForBilling(time.Minute)
		<-ended
	}
}

// The settlement after an answer. An error that shows that the database changed
// nothing, a connection lost before COMMIT among them, is tried again and the
// request is charged once. When it stays, the usage log claims what was really
// charged, the reservation, and tells the administrator what the request cost. A
// COMMIT without an answer leaves the result open: it is not repeated.
func TestFailedSettlementIsNotClaimedByTheUsageLog(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const walletQuota, reserved, cost = 1_000_000, 500, 800
	deadlock, lost, lostCommit := error(&mysqldriver.MySQLError{Number: 1213, Message: "Deadlock found"}), mysqldriver.ErrInvalidConn, errors.New("no answer to the COMMIT")
	pool := dbfault.Use(t, model.DB)
	var failure error
	failures, attempts := 0, 0
	const callback = "test:settlement_failures"
	require.NoError(t, model.DB.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "users" && tx.Statement.Table != "user_subscriptions" {
			return
		}
		attempts++
		if failures == 0 {
			return
		}
		failures--
		if failure == lostCommit {
			pool.LoseCommit = true
			return
		}
		_ = tx.AddError(failure)
	}))
	t.Cleanup(func() { require.NoError(t, model.DB.Callback().Update().Remove(callback)) })

	for i, tc := range []struct {
		name         string
		failure      error
		failures     int
		wantAttempts int
		wantCharged  int
		wantLogged   int
		wantOther    string
	}{
		{"deadlock, then settled", deadlock, 2, 3, cost, cost, ""},
		{"deadlock every time", deadlock, 3, 3, reserved, reserved, `{"quota":800,"charged":500}`},
		{"connection lost, then settled", lost, 1, 2, cost, cost, ""},
		{"no answer to the COMMIT", lostCommit, 1, 1, reserved, cost, `{"quota":800,"charged":500,"result_unknown":true}`},
	} {
		for j, source := range []string{BillingSourceWallet, BillingSourceSubscription} {
			t.Run(tc.name+", "+source, func(t *testing.T) {
				truncate(t)
				userId := 880 + 10*i + j
				seedUser(t, userId, walletQuota)
				seedChannel(t, userId)
				preference := "wallet_only"
				if source == BillingSourceSubscription {
					preference = "subscription_only"
					require.NoError(t, model.DB.Create(&model.SubscriptionPlan{Id: userId, Title: "Plan", DurationUnit: model.SubscriptionDurationMonth, DurationValue: 1}).Error)
					model.InvalidateSubscriptionPlanCache(userId)
					require.NoError(t, model.DB.Create(&model.UserSubscription{
						Id: userId, UserId: userId, PlanId: userId, AmountTotal: walletQuota, Status: "active",
						StartTime: time.Now().Unix(), EndTime: time.Now().Add(24 * time.Hour).Unix(),
					}).Error)
				}
				relayInfo := &relaycommon.RelayInfo{
					UserId: userId, RequestId: fmt.Sprintf("req-failed-settlement-%d", userId), IsPlayground: true, ForcePreConsume: true,
					OriginModelName: "gpt-test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{ChannelId: userId},
					UserSetting: dto.UserSetting{BillingPreference: preference},
					PriceData:   hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
				}
				ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
				require.Nil(t, PreConsumeBilling(ctx, reserved, relayInfo))

				attempts = 0
				// The first users UPDATE after the answer is the settlement's.
				failure, failures = tc.failure, tc.failures
				PostTextConsumeQuota(ctx, relayInfo, &dto.Usage{PromptTokens: cost, TotalTokens: cost}, nil)
				failures = 0

				if source == BillingSourceWallet {
					assert.Equal(t, walletQuota-tc.wantCharged, getUserQuota(t, userId))
				} else {
					assert.EqualValues(t, tc.wantCharged, getSubscriptionUsed(t, userId))
				}
				assert.GreaterOrEqual(t, attempts, tc.wantAttempts)
				log := getLastLog(t)
				require.NotNil(t, log)
				assert.Equal(t, tc.wantLogged, log.Quota)
				usedQuota, _ := getUserUsageAccounting(t, userId)
				assert.Equal(t, tc.wantLogged, usedQuota)
				assert.EqualValues(t, tc.wantLogged, getChannelUsedQuota(t, userId))
				var other struct {
					AdminInfo struct {
						SettlementFailure json.RawMessage `json:"settlement_failure"`
					} `json:"admin_info"`
				}
				require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
				if tc.wantOther == "" {
					assert.Empty(t, other.AdminInfo.SettlementFailure)
				} else {
					assert.JSONEq(t, tc.wantOther, string(other.AdminInfo.SettlementFailure))
				}
			})
		}
	}
}

// A Realtime session pays answer by answer. When the COMMIT of such a charge
// gets no answer, the session goes on and the settlement does not charge the
// amount again; a log line names it. A request that was not sent yet is refused
// instead. A charge that certainly failed is made up for by the settlement.
func TestRealtimeChargeWithoutAnAnswer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const quota, reserved, cost = 1_000_000, 500, 800
	pool := dbfault.Use(t, model.DB)
	for i, tc := range []struct {
		name          string
		lose          func()
		wantRefused   bool
		wantCharged   int
		wantLogged    string
		beforeSending bool
	}{
		{name: "charged", lose: func() { pool.LoseCommit, pool.Applied = true, true }, wantCharged: cost, wantLogged: "300 quota was reserved for request"},
		{name: "not charged", lose: func() { pool.LoseCommit, pool.Applied = true, false }, wantCharged: reserved, wantLogged: "300 quota was reserved for request"},
		{name: "no connection", lose: func() { pool.LoseBegins = 3 }, wantRefused: true, wantCharged: cost},
		{name: "before sending", lose: func() { pool.LoseCommit, pool.Applied = true, true }, wantRefused: true, wantCharged: cost + 300, wantLogged: "300 quota was reserved for request", beforeSending: true},
	} {
		for j, source := range []string{BillingSourceWallet, BillingSourceSubscription} {
			t.Run(tc.name+", "+source, func(t *testing.T) {
				truncate(t)
				userId := 980 + 10*i + j
				seedUser(t, userId, quota)
				seedActiveSubscription(t, userId, userId, userId)
				relayInfo := &relaycommon.RelayInfo{
					UserId: userId, RequestId: fmt.Sprintf("req-realtime-%d", userId), IsPlayground: true, ForcePreConsume: true,
					OriginModelName: "gpt-test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIRealtime,
					UserSetting: dto.UserSetting{BillingPreference: source + "_only"},
					PriceData:   hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
				}
				if tc.beforeSending {
					relayInfo.RelayFormat = types.RelayFormatOpenAI
				}
				ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
				ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
				require.Nil(t, PreConsumeBilling(ctx, reserved, relayInfo))

				usage := &dto.RealtimeUsage{InputTokens: cost, TotalTokens: cost, InputTokenDetails: dto.InputTokenDetails{TextTokens: cost}}
				tc.lose()
				var err error
				logs := captureErrorLog(func() { _, err = PreWssConsumeQuota(ctx, relayInfo, usage) })
				assert.Equal(t, tc.wantRefused, err != nil, "%v", err)
				if tc.wantLogged != "" {
					assert.Contains(t, logs, tc.wantLogged)
				}
				PostWssConsumeQuota(ctx, relayInfo, usage, nil)

				if source == BillingSourceWallet {
					assert.Equal(t, quota-tc.wantCharged, getUserQuota(t, userId))
				} else {
					assert.EqualValues(t, tc.wantCharged, getSubscriptionUsed(t, userId))
				}
				assert.Equal(t, cost, getLastLog(t).Quota)
			})
		}
	}
}

// The subscription pays the first 100 of an answer that costs 300 more and is used
// up then, the wallet pays the rest. Whatever connection is lost on the way, only
// the part whose own COMMIT got no answer is left open, and the log names it with
// its payer. A settlement has one COMMIT for both.
func TestRealtimeOverflowWithALostConnection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const quota, reserved, left, cost = 1_000_000, 500, 100, 800
	pool := dbfault.Use(t, model.DB)
	// The reads that tell whether the wallet may pay: first the subscriptions,
	// then their plans.
	readsBefore, lostReads := 0, 0
	const callback = "test:lose_reads"
	require.NoError(t, model.DB.Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if !slices.Contains(tx.Statement.Selects, "allow_wallet_overflow") || lostReads == 0 {
			return
		}
		if readsBefore > 0 {
			readsBefore--
			return
		}
		lostReads--
		_ = tx.AddError(mysqldriver.ErrInvalidConn)
	}))
	t.Cleanup(func() { require.NoError(t, model.DB.Callback().Query().Remove(callback)) })
	loseCommit := func(before int, applied bool) func() {
		return func() { pool.LoseCommit, pool.SkipCommits, pool.Applied = true, before, applied }
	}
	const unknown, kept = "%d quota was reserved for request %s, it is not known whether it was charged, please check: user %d, %s,", "reserved quota was not given back: user %[3]d, %[4]s, %[1]d quota"
	const unsettled = "still to be charged %d (negative: to be given back), result unknown: true"

	for i, tc := range []struct {
		name         string
		full         bool // the subscription has nothing left
		smallToken   bool
		lose         func()
		atSettlement bool // instead of after the answer
		settledAt    int  // instead of cost
		wantRefused  bool

		wantSubscription, wantWallet int
		wantLogged                   string // "" for no amount in doubt
		amount                       int
		payer                        string
	}{
		{name: "a read of the subscriptions", lose: func() { lostReads = 1 }, wantSubscription: 600, wantWallet: 200},
		{name: "a read of the plans", lose: func() { readsBefore, lostReads = 1, 1 }, wantSubscription: 600, wantWallet: 200},
		{name: "every read", lose: func() { lostReads = 3 }, wantRefused: true, wantSubscription: 600, wantWallet: 200},
		{name: "every read, nothing left", full: true, lose: func() { lostReads = 3 }, wantRefused: true, wantSubscription: 500, wantWallet: 300},
		{name: "subscription charged", lose: loseCommit(0, true), wantSubscription: 600, wantWallet: 200, wantLogged: unknown, amount: 100, payer: BillingSourceSubscription},
		{name: "subscription not charged", lose: loseCommit(0, false), wantSubscription: 500, wantWallet: 200, wantLogged: unknown, amount: 100, payer: BillingSourceSubscription},
		{name: "wallet charged", lose: loseCommit(1, true), wantSubscription: 600, wantWallet: 200, wantLogged: unknown, amount: 200, payer: BillingSourceWallet},
		{name: "wallet not charged", lose: loseCommit(1, false), wantSubscription: 600, wantWallet: 0, wantLogged: unknown, amount: 200, payer: BillingSourceWallet},
		{name: "nothing left, wallet not charged", full: true, lose: loseCommit(0, false), wantSubscription: 500, wantWallet: 0, wantLogged: unknown, amount: 300, payer: BillingSourceWallet},
		{name: "token too small, wallet not given back", smallToken: true, lose: loseCommit(2, false), wantRefused: true, wantSubscription: 600, wantWallet: 400, wantLogged: kept, amount: 200, payer: BillingSourceWallet},
		{name: "token too small, subscription not given back", smallToken: true, lose: loseCommit(3, false), wantRefused: true, wantSubscription: 600, wantWallet: 300, wantLogged: kept, amount: 100, payer: BillingSourceSubscription},
		{name: "settlement, charged", atSettlement: true, lose: loseCommit(0, true), wantSubscription: 600, wantWallet: 200, wantLogged: unsettled, amount: 300},
		{name: "settlement, not charged", atSettlement: true, lose: loseCommit(0, false), wantSubscription: 500, wantWallet: 0, wantLogged: unsettled, amount: 300},
		{name: "settlement below the reservation, not given back", atSettlement: true, settledAt: 550, lose: loseCommit(0, false), wantSubscription: 600, wantWallet: 200, wantLogged: unsettled, amount: -250},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			userId := 1200 + i
			requestId := fmt.Sprintf("req-overflow-%d", userId)
			seedUser(t, userId, quota)
			seedActiveSubscription(t, userId, userId, userId)
			relayInfo := &relaycommon.RelayInfo{
				UserId: userId, RequestId: requestId, IsPlayground: !tc.smallToken, ForcePreConsume: true,
				OriginModelName: "gpt-test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIRealtime,
				UserSetting: dto.UserSetting{BillingPreference: "subscription_only"},
				PriceData:   hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			}
			if tc.smallToken {
				seedToken(t, userId, userId, requestId, reserved+50)
				relayInfo.TokenId, relayInfo.TokenKey = userId, requestId
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
			require.Nil(t, PreConsumeBilling(ctx, reserved, relayInfo))
			total := reserved + left
			if tc.full {
				total = reserved
			}
			require.NoError(t, model.DB.Model(&model.UserSubscription{}).Where("id = ?", userId).Update("amount_total", total).Error)

			usageOf := func(tokens int) *dto.RealtimeUsage {
				return &dto.RealtimeUsage{InputTokens: tokens, TotalTokens: tokens, InputTokenDetails: dto.InputTokenDetails{TextTokens: tokens}}
			}
			settledAt := cost
			if tc.settledAt > 0 {
				settledAt = tc.settledAt
				_, err := PreWssConsumeQuota(ctx, relayInfo, usageOf(cost))
				require.NoError(t, err)
			}
			logs := captureErrorLog(func() {
				if tc.lose(); !tc.atSettlement {
					_, err := PreWssConsumeQuota(ctx, relayInfo, usageOf(cost))
					assert.Equal(t, tc.wantRefused, err != nil, "%v", err)
				}
				PostWssConsumeQuota(ctx, relayInfo, usageOf(settledAt), nil)
			})
			assert.False(t, pool.LoseCommit, "nothing was lost")
			assert.Zero(t, lostReads, "nothing was lost")

			assert.EqualValues(t, tc.wantSubscription, getSubscriptionUsed(t, userId))
			assert.Equal(t, quota-tc.wantWallet, getUserQuota(t, userId))
			assert.Equal(t, settledAt, getLastLog(t).Quota)
			switch tc.wantLogged {
			case "":
				assert.NotContains(t, logs, "it is not known")
				assert.NotContains(t, logs, "result unknown: true")
			case unknown, kept:
				assert.Contains(t, logs, fmt.Sprintf(tc.wantLogged, tc.amount, requestId, userId, tc.payer))
			default:
				assert.Contains(t, logs, fmt.Sprintf(tc.wantLogged, tc.amount))
			}
		})
	}
}

// The images of a chat are reserved before it is sent: 100 more from the
// subscription and 400 from the wallet. When a connection is lost on the way the
// chat is refused, and its refund gives back everything but the part whose COMMIT
// got no answer, which one log line names with its payer.
func TestChatImagesOverflowWithALostConnection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const quota, image, total = 1_000_000, 500, 600
	pool := dbfault.Use(t, model.DB)
	for i, tc := range []struct {
		name                         string
		before                       int // commits
		applied                      bool
		wantSubscription, wantWallet int
		amount                       int
		payer                        string
	}{
		{"subscription charged", 0, true, 100, 0, 100, BillingSourceSubscription},
		{"subscription not charged", 0, false, 0, 0, 100, BillingSourceSubscription},
		{"wallet charged", 1, true, 0, 400, 400, BillingSourceWallet},
		{"wallet not charged", 1, false, 0, 0, 400, BillingSourceWallet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			userId := 1230 + i
			requestId := fmt.Sprintf("req-images-%d", userId)
			seedUser(t, userId, quota)
			seedActiveSubscription(t, userId, userId, userId)
			require.NoError(t, model.DB.Model(&model.UserSubscription{}).Where("id = ?", userId).Update("amount_total", total).Error)
			relayInfo := &relaycommon.RelayInfo{
				UserId: userId, RequestId: requestId, IsPlayground: true, OriginModelName: "gpt-test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAI,
				PriceData: hosttypes.PriceData{UsePrice: true, ModelPrice: image / common.QuotaPerUnit, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			require.Nil(t, PreConsumeBilling(ctx, image, relayInfo))
			require.Equal(t, BillingSourceSubscription, relayInfo.BillingSource)

			pool.LoseCommit, pool.SkipCommits, pool.Applied = true, tc.before, tc.applied
			var apiErr *types.NewAPIError
			logs := captureErrorLog(func() { apiErr = PrepareChatImageBilling(ctx, relayInfo, 2) })
			assert.False(t, pool.LoseCommit, "nothing was lost")
			require.NotNil(t, apiErr)
			assert.Equal(t, image, relayInfo.Billing.GetPreConsumedQuota())
			assert.Equal(t, 1, strings.Count(logs, "it is not known whether"), logs)
			assert.Contains(t, logs, fmt.Sprintf("%d quota was reserved for request %s, it is not known whether it was charged, please check: user %d, %s,", tc.amount, requestId, userId, tc.payer))

			relayInfo.Billing.Refund(ctx)
			assert.Eventually(t, func() bool { return getSubscriptionUsed(t, userId) == int64(tc.wantSubscription) }, 3*time.Second, 5*time.Millisecond)
			assert.Equal(t, quota-tc.wantWallet, getUserQuota(t, userId))
		})
	}
}

// A pre-charge of the token whose COMMIT got no answer: the request is refused, and
// what the token may have lost is in the log.
func TestLostPreChargeOfTheTokenIsLogged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, tokenId, quota = 1190, 1191, 1_000_000
	seedUser(t, userId, quota)
	seedToken(t, tokenId, userId, "lost-token", quota)
	pool := dbfault.Use(t, model.DB)
	relayInfo := &relaycommon.RelayInfo{UserId: userId, TokenId: tokenId, TokenKey: "lost-token", RequestId: "req-lost-token", ForcePreConsume: true, OriginModelName: "gpt-test", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	pool.LoseCommit, pool.Applied = true, true
	var apiErr *types.NewAPIError
	logs := captureErrorLog(func() { apiErr = PreConsumeBilling(ctx, 728, relayInfo) })
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
	assert.Contains(t, logs, "728 quota was reserved for request req-lost-token, it is not known whether it was charged, please check: user 1190, token, subscription 0, token 1191:")
	assert.Equal(t, quota, getUserQuota(t, userId))
	assert.Equal(t, quota-728, getTokenRemainQuota(t, tokenId))
}

// Speech with a price per call costs that price, although its usage states audio
// tokens.
func TestAudioWithAPricePerCallIsCharged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	truncate(t)
	const userId, quota, price = 1090, 1_000_000, 5000
	seedUser(t, userId, quota)
	relayInfo := &relaycommon.RelayInfo{
		UserId: userId, RequestId: "req-speech", IsPlayground: true, ForcePreConsume: true, OriginModelName: "gpt-test", StartTime: time.Now(),
		ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatOpenAIAudio, UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
		PriceData: hosttypes.PriceData{UsePrice: true, ModelPrice: 0.01, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
	}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
	require.Nil(t, PreConsumeBilling(ctx, price, relayInfo))
	PostAudioConsumeQuota(ctx, relayInfo, &dto.Usage{PromptTokens: 10, CompletionTokens: 50, TotalTokens: 60, CompletionTokenDetails: dto.OutputTokenDetails{AudioTokens: 50}}, nil)
	assert.Equal(t, quota-price, getUserQuota(t, userId))
	assert.Equal(t, price, getLastLog(t).Quota)
}
