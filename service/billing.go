package service

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

const (
	BillingSourceWallet       = "wallet"
	BillingSourceSubscription = "subscription"
)

// PreConsumeBilling 根据用户计费偏好创建 BillingSession 并执行预扣费。
// 会话存储在 relayInfo.Billing 上，供后续 Settle / Refund 使用。
// 会话已存在时（任务重试换到另一个渠道）把预扣补到 preConsumedQuota，
// 和首次预扣一样必须由余额覆盖。
func PreConsumeBilling(c *gin.Context, preConsumedQuota int, relayInfo *relaycommon.RelayInfo) *types.NewAPIError {
	if relayInfo != nil && relayInfo.QuotaClamp != nil {
		return types.NewErrorWithStatusCode(
			relayInfo.QuotaClamp,
			types.ErrorCodeModelPriceError,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}
	if preConsumedQuota < 0 {
		return types.NewErrorWithStatusCode(
			fmt.Errorf("pre-consume quota cannot be negative: %d", preConsumedQuota),
			types.ErrorCodeModelPriceError,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}
	if isFreeGroupRequest(relayInfo) {
		// Free group: nothing is reserved from the wallet, subscription or token.
		relayInfo.BillingSource = BillingSourceFreeGroup
		relayInfo.FinalPreConsumedQuota = 0
		return nil
	}
	if relayInfo != nil && relayInfo.Billing != nil {
		if err := relayInfo.Billing.ReserveBeforeSubmit(preConsumedQuota); err != nil {
			var apiErr *types.NewAPIError
			if errors.As(err, &apiErr) {
				return apiErr
			}
			return types.NewErrorWithStatusCode(err, types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry())
		}
		return nil
	}
	session, apiErr := NewBillingSession(c, relayInfo, preConsumedQuota)
	if apiErr != nil {
		return apiErr
	}
	relayInfo.Billing = session
	common.SetContextKey(c, constant.ContextKeyBillingSession, session)
	return nil
}

// ---------------------------------------------------------------------------
// SettleBilling — 后结算辅助函数
// ---------------------------------------------------------------------------

// SettleRequest settles a request whose answer is out and returns the quota its
// usage log may claim. That is quota, unless the settlement failed for good:
// then the request has paid what was reserved for it, no more and no less. The
// difference is logged with all that is needed to correct it by hand.
func SettleRequest(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, quota int) int {
	err := SettleBilling(ctx, relayInfo, quota)
	if err == nil {
		return quota
	}
	reserved := relayInfo.FinalPreConsumedQuota
	if relayInfo.Billing != nil {
		reserved = relayInfo.Billing.GetPreConsumedQuota()
	}
	if errors.As(err, new(tokenQuotaError)) {
		logger.LogError(ctx, common.LogText("user %d was charged %d quota, but the settlement did not take the last %d (negative: give back) from the remaining quota of token %d (result unknown: %t): %s",
			relayInfo.UserId, quota, quota-reserved, relayInfo.TokenId, model.IsWriteResultUnknown(err), err.Error()))
		return quota
	}
	failure := &relaycommon.SettlementFailure{Quota: quota, Charged: reserved, ResultUnknown: model.IsWriteResultUnknown(err)}
	relayInfo.SettlementFailure = failure
	logger.LogError(ctx, common.LogText("settlement failed: user %d, token %d, billing source %s, subscription %d, cost %d quota, charged so far %d, still to be charged %d (negative: to be given back), result unknown: %t: %s",
		relayInfo.UserId, relayInfo.TokenId, relayInfo.BillingSource, relayInfo.SubscriptionId, quota, reserved, quota-reserved, failure.ResultUnknown, err.Error()))
	if failure.ResultUnknown {
		return quota
	}
	return reserved
}

// tokenQuotaError is a settlement that charged the user and failed to change
// the remaining quota of the token after that.
type tokenQuotaError struct{ error }

func (e tokenQuotaError) Unwrap() error { return e.error }

// SettleBilling 执行计费结算。如果 RelayInfo 上有 BillingSession 则通过 session 结算，
// 否则回退到旧的 PostConsumeQuota 路径（兼容按次计费等场景）。
func SettleBilling(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, actualQuota int) error {
	if isFreeGroupRequest(relayInfo) {
		// The final group is free: charge the user nothing. A session created for
		// an earlier paid group (auto retry) is settled at 0, refunding it.
		if relayInfo.Billing != nil {
			if err := relayInfo.Billing.Settle(0); err != nil {
				return err
			}
		}
		relayInfo.BillingSource = BillingSourceFreeGroup
		return nil
	}
	if relayInfo.Billing != nil {
		preConsumed := relayInfo.Billing.GetPreConsumedQuota()
		delta := actualQuota - preConsumed

		if delta > 0 {
			logger.LogInfo(ctx, common.LogText("charging the difference after pre-consume: %s (actual %s, pre-consumed %s)",
				logger.FormatQuota(delta),
				logger.FormatQuota(actualQuota),
				logger.FormatQuota(preConsumed),
			))
		} else if delta < 0 {
			logger.LogInfo(ctx, common.LogText("refunding the difference after pre-consume: %s (actual %s, pre-consumed %s)",
				logger.FormatQuota(-delta),
				logger.FormatQuota(actualQuota),
				logger.FormatQuota(preConsumed),
			))
		} else {
			logger.LogInfo(ctx, common.LogText("pre-consumed quota matches the actual quota, no adjustment: %s (per-request billing)",
				logger.FormatQuota(actualQuota),
			))
		}

		if err := relayInfo.Billing.Settle(actualQuota); err != nil {
			return err
		}

		// 发送额度通知（订阅计费使用订阅剩余额度）
		if actualQuota != 0 {
			if relayInfo.BillingSource == BillingSourceSubscription {
				checkAndSendSubscriptionQuotaNotify(relayInfo)
			} else {
				checkAndSendQuotaNotify(relayInfo, actualQuota-preConsumed, preConsumed)
			}
		}
		return nil
	}

	// 回退：无 BillingSession 时使用旧路径
	quotaDelta := actualQuota - relayInfo.FinalPreConsumedQuota
	if quotaDelta != 0 {
		return PostConsumeQuota(relayInfo, quotaDelta, relayInfo.FinalPreConsumedQuota, true)
	}
	return nil
}
