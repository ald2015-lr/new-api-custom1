package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
					OriginModelName: "gpt-test", StartTime: time.Now(), ChannelMeta: &relaycommon.ChannelMeta{},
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
