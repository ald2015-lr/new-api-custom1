package service

import (
	"errors"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// ---------------------------------------------------------------------------
// FundingSource — 资金来源接口（钱包 or 订阅）
// ---------------------------------------------------------------------------

// FundingSource 抽象了预扣费的资金来源。
type FundingSource interface {
	// Source 返回资金来源标识："wallet" 或 "subscription"
	Source() string
	// PreConsume 从该资金来源预扣 amount 额度
	PreConsume(amount int) error
	// Settle 根据差额调整资金来源（正数补扣，负数退还）
	Settle(delta int) error
	// Refund 退还所有预扣费
	Refund() error
}

// ---------------------------------------------------------------------------
// WalletFunding — 钱包资金来源实现
// ---------------------------------------------------------------------------

// ErrInsufficientWalletQuota 钱包原子预扣失败（余额不足），未发生任何扣减。
// BillingSession 据此映射为 ErrorCodeInsufficientUserQuota，
// 使 wallet_first 等计费偏好可以回退到订阅。
var ErrInsufficientWalletQuota = errors.New("wallet quota insufficient")

type WalletFunding struct {
	userId   int
	consumed int // 实际预扣的用户额度
	// chargedAt 不晚于本次请求任何钱包扣费的时间（请求开始时间，未知为 0），
	// 退款据此判断该笔扣费是否已计入赠送额度结算。
	chargedAt int64
}

func (w *WalletFunding) Source() string { return BillingSourceWallet }

func (w *WalletFunding) PreConsume(amount int) error {
	if amount <= 0 {
		return nil
	}
	reserved, err := model.TryReserveUserQuota(w.userId, amount)
	if err != nil {
		return err
	}
	if !reserved {
		return ErrInsufficientWalletQuota
	}
	// 发送前补扣会再次预扣，累加后退款才能退回全部预扣。
	w.consumed += amount
	return nil
}

func (w *WalletFunding) Settle(delta int) error {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		return model.DecreaseUserQuota(w.userId, delta, false)
	}
	return model.RefundUserQuota(w.userId, -delta, w.chargedAt)
}

func (w *WalletFunding) Refund() error {
	if w.consumed <= 0 {
		return nil
	}
	// RefundUserQuota 是 quota += N 的非幂等操作，这里不能重试，否则会多退额度；
	// 确定没有写入的错误它自己会重试。订阅的 RefundSubscriptionPreConsume
	// 有 requestId 幂等保护所以可以重试。
	return model.RefundUserQuota(w.userId, w.consumed, w.chargedAt)
}

// ---------------------------------------------------------------------------
// SubscriptionFunding — 订阅资金来源实现
// ---------------------------------------------------------------------------

type SubscriptionFunding struct {
	requestId      string
	userId         int
	modelName      string
	amount         int64 // 预扣的订阅额度（subConsume）
	subscriptionId int
	preConsumed    int64
	// 以下字段在 PreConsume 成功后填充，供 RelayInfo 同步使用
	AmountTotal     int64
	AmountUsedAfter int64
	PlanId          int
	PlanTitle       string
	// Set by Settle: the parts charged to the subscription and, once it ran
	// out, to the wallet; negative when given back.
	settledToSubscription int64
	settledToWallet       int64
	// reservedFromWallet is the part of the reservation that the wallet paid
	// after chargedAt, see reserveWithOverflow.
	reservedFromWallet int64
	chargedAt          int64
}

func (s *SubscriptionFunding) Source() string { return BillingSourceSubscription }

func (s *SubscriptionFunding) PreConsume(_ int) error {
	// amount 参数被忽略，使用内部 s.amount（已在构造时根据 preConsumedQuota 计算）
	res, err := model.PreConsumeUserSubscription(s.requestId, s.userId, s.modelName, 0, s.amount)
	if err != nil {
		return err
	}
	s.subscriptionId = res.UserSubscriptionId
	s.preConsumed = res.PreConsumed
	s.AmountTotal = res.AmountTotal
	s.AmountUsedAfter = res.AmountUsedAfter
	// 获取订阅计划信息
	if res.PlanId > 0 {
		s.PlanId = res.PlanId
		s.PlanTitle = res.PlanTitle
	} else if planInfo, err := model.GetSubscriptionPlanInfoByUserSubscriptionId(res.UserSubscriptionId); err == nil && planInfo != nil {
		s.PlanId = planInfo.PlanId
		s.PlanTitle = planInfo.PlanTitle
	}
	return nil
}

func (s *SubscriptionFunding) Settle(delta int) error {
	if delta == 0 {
		return nil
	}
	if delta < 0 {
		reservedFromWallet := s.reservedFromWallet
		if err := s.giveBack(int64(-delta)); err != nil {
			return err
		}
		s.settledToWallet = s.reservedFromWallet - reservedFromWallet
		s.settledToSubscription = int64(delta) - s.settledToWallet
		return nil
	}
	subscriptionCharged, walletCharged, err := chargeSubscriptionOverage(s.requestId, s.userId, s.subscriptionId, int64(delta))
	if err != nil {
		return err
	}
	s.settledToSubscription = subscriptionCharged
	s.settledToWallet = walletCharged
	return nil
}

// reserveWithOverflow reserves delta for answers that are out when the
// subscription has no room for all of it: what is left of the subscription and,
// when its plan allows that, the rest from the wallet, which has to cover it.
func (s *SubscriptionFunding) reserveWithOverflow(delta int) error {
	allowed, err := model.UserActiveSubscriptionsAllowWalletOverflow(s.userId)
	if err != nil {
		return err
	}
	if !allowed {
		return model.ErrSubscriptionTotalExceeded
	}
	var charged int64
	err = model.RepeatFailedWrite(func() (err error) {
		charged, err = model.ConsumeUserSubscriptionUpTo(s.subscriptionId, int64(delta))
		return err
	})
	if err != nil {
		return err
	}
	overflow := int64(delta) - charged
	reserved, err := model.TryReserveUserQuota(s.userId, int(overflow))
	if err == nil && reserved || model.IsWriteResultUnknown(err) {
		s.reservedFromWallet += overflow
		return err
	}
	if charged > 0 {
		if returnErr := returnSubscriptionQuota(s.subscriptionId, charged); returnErr != nil {
			common.SysError(common.LogText("reserved quota was not given back: user %d, %s, %d quota, subscription %d, request %s, result unknown: %t: %s",
				s.userId, s.Source(), charged, s.subscriptionId, s.requestId, model.IsWriteResultUnknown(returnErr), returnErr.Error()))
		}
	}
	if err == nil {
		err = ErrInsufficientWalletQuota
	}
	return err
}

// giveBack returns a part of the reservation: what the wallet paid first, because
// that was reserved last.
func (s *SubscriptionFunding) giveBack(amount int64) error {
	if toWallet := min(amount, s.reservedFromWallet); toWallet > 0 {
		if err := model.RefundUserQuota(s.userId, int(toWallet), s.chargedAt); err != nil {
			return err
		}
		s.reservedFromWallet -= toWallet
		amount -= toWallet
	}
	if amount == 0 {
		return nil
	}
	return returnSubscriptionQuota(s.subscriptionId, amount)
}

func returnSubscriptionQuota(subscriptionId int, amount int64) error {
	return model.RepeatFailedWrite(func() error {
		return model.PostConsumeUserSubscriptionDelta(subscriptionId, -amount)
	})
}

// chargeSubscriptionOverage charges a positive settlement delta to a subscription
// up to its remaining quota. The excess goes to the wallet when the user's
// subscriptions allow wallet overflow (the wallet may go negative, the same as
// wallet settlement); otherwise it is logged and left uncharged. An error is
// returned only when nothing was charged, or when the connection was lost and
// nobody knows (model.IsWriteResultUnknown), so callers never refund a partially
// applied settlement. reference is the request or task the logs name.
func chargeSubscriptionOverage(reference string, userId int, subscriptionId int, delta int64) (subscriptionCharged int64, walletCharged int64, err error) {
	err = model.RepeatFailedWrite(func() error {
		subscriptionCharged, err = model.ConsumeUserSubscriptionUpTo(subscriptionId, delta)
		return err
	})
	if err != nil {
		return 0, 0, err
	}
	overflow := delta - subscriptionCharged
	if overflow <= 0 {
		return subscriptionCharged, 0, nil
	}
	allow, err := model.UserActiveSubscriptionsAllowWalletOverflow(userId)
	if err != nil {
		common.SysError(common.LogText("subscription %d of user %d ran out at the settlement of %s, %d quota not charged: %s", subscriptionId, userId, reference, overflow, err.Error()))
		return subscriptionCharged, 0, nil
	}
	if !allow {
		common.SysLog(common.LogText("subscription %d of user %d ran out at the settlement of %s, %d quota not charged because its plan does not allow wallet overflow", subscriptionId, userId, reference, overflow))
		return subscriptionCharged, 0, nil
	}
	if err := model.DecreaseUserQuota(userId, int(overflow), false); err != nil {
		common.SysError(common.LogText("subscription %d of user %d ran out at the settlement of %s, charging %d quota to the wallet failed (result unknown: %t): %s", subscriptionId, userId, reference, overflow, model.IsWriteResultUnknown(err), err.Error()))
		return subscriptionCharged, 0, nil
	}
	return subscriptionCharged, overflow, nil
}

func (s *SubscriptionFunding) Refund() error {
	if s.preConsumed <= 0 {
		return nil
	}
	return refundWithRetry(func() error {
		return model.RefundSubscriptionPreConsume(s.requestId)
	})
}

// refundWithRetry 尝试多次执行退款操作以提高成功率，只能用于基于事务的退款函数！！！！！！
// try to refund with retries, only for refund functions based on transactions!!!
func refundWithRetry(fn func() error) error {
	if fn == nil {
		return nil
	}
	const maxAttempts = 3
	var lastErr error
	for i := range maxAttempts {
		if err := fn(); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if i < maxAttempts-1 {
			time.Sleep(time.Duration(200*(i+1)) * time.Millisecond)
		}
	}
	return lastErr
}
