package service

import (
	"errors"
	"time"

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
	// Settle 在同一事务内调整资金来源和令牌（正数补扣，负数退还）
	Settle(delta int, token *model.SettlementToken) error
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

func (w *WalletFunding) Settle(delta int, token *model.SettlementToken) error {
	return model.SettleWalletQuota(w.userId, delta, token, w.chargedAt)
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
	// after chargedAt, see BillingSession.reserveWithOverflow.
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

func (s *SubscriptionFunding) Settle(delta int, token *model.SettlementToken) (err error) {
	s.settledToSubscription, s.settledToWallet, err = model.SubscriptionPayer{
		Reference: s.requestId, UserID: s.userId, SubscriptionID: s.subscriptionId,
		ReservedFromWallet: s.reservedFromWallet, ChargedAt: s.chargedAt,
	}.Settle(int64(delta), token)
	return err
}

// unreturnedQuota is a part of a reservation that was not given back to its payer,
// or perhaps not (model.IsWriteResultUnknown).
type unreturnedQuota struct {
	payer  string // BillingSourceWallet or BillingSourceSubscription
	amount int64
	err    error
}

// giveBack returns amount of the reservation: what the wallet paid first, because
// that was reserved last. It is no longer reserved then, also what the caller has
// to log because its payer did not get it.
func (s *SubscriptionFunding) giveBack(amount int64) (kept []unreturnedQuota) {
	toWallet := min(amount, s.reservedFromWallet)
	s.reservedFromWallet -= toWallet
	if toWallet > 0 {
		if err := model.RefundUserQuota(s.userId, int(toWallet), s.chargedAt); err != nil {
			kept = append(kept, unreturnedQuota{BillingSourceWallet, toWallet, err})
		}
	}
	if toSubscription := amount - toWallet; toSubscription > 0 {
		if err := returnSubscriptionQuota(s.subscriptionId, toSubscription); err != nil {
			kept = append(kept, unreturnedQuota{BillingSourceSubscription, toSubscription, err})
		}
	}
	return kept
}

func returnSubscriptionQuota(subscriptionId int, amount int64) error {
	return model.RepeatFailedWrite(func() error {
		return model.PostConsumeUserSubscriptionDelta(subscriptionId, -amount)
	})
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
