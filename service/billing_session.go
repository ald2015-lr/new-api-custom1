package service

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// BillingSession — 统一计费会话
// ---------------------------------------------------------------------------

// BillingSession 封装单次请求的预扣费/结算/退款生命周期。
// 实现 relaycommon.BillingSettler 接口。
type BillingSession struct {
	relayInfo        *relaycommon.RelayInfo
	funding          FundingSource
	preConsumedQuota int    // 实际预扣额度（信任用户可能为 0）
	tokenConsumed    int    // 令牌额度实际扣减量
	extraReserved    int    // 发送前补充预扣的额度（订阅退款时需要单独回滚）
	trusted          bool   // 是否命中信任额度旁路
	fundingSettled   bool   // funding.Settle 已成功，资金来源已提交
	settled          bool   // Settle 全部完成（资金 + 令牌）
	refunded         bool   // Refund 已调用
	lang             string // 请求声明的语言，为空表示未声明
	mu               sync.Mutex
}

// Settle 根据实际消耗额度进行结算。
// 资金来源和令牌额度分两步提交：若资金来源已提交但令牌调整失败，
// 会标记 fundingSettled 防止 Refund 对已提交的资金来源执行退款。
func (s *BillingSession) Settle(actualQuota int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settled {
		return nil
	}
	delta := actualQuota - s.preConsumedQuota
	if delta == 0 {
		s.settled = true
		return nil
	}
	defer startBillingWork(&billingWork{open: func() string {
		return common.LogText("settlement of request %s: user %d, funding %s, charged so far %d, still to be charged %d (negative: to be given back), token %d",
			s.relayInfo.RequestId, s.relayInfo.UserId, s.funding.Source(), s.preConsumedQuota, delta, s.relayInfo.TokenId)
	}})()
	// 1) 调整资金来源（仅在尚未提交时执行，防止重复调用）
	if !s.fundingSettled {
		if err := s.funding.Settle(delta); err != nil {
			return err
		}
		s.fundingSettled = true
	}
	// 2) 调整令牌额度。资金来源已提交，令牌调整失败只由调用方记录日志；
	// 仍标记 settled 防止 Refund 误退资金
	var tokenErr error
	if !s.relayInfo.IsPlayground {
		if delta > 0 {
			tokenErr = model.DecreaseTokenQuota(s.relayInfo.TokenId, s.relayInfo.TokenKey, delta)
		} else {
			tokenErr = model.IncreaseTokenQuota(s.relayInfo.TokenId, s.relayInfo.TokenKey, -delta)
		}
	}
	// 3) 更新 relayInfo 上的订阅 PostDelta（用于日志）
	if sub, ok := s.funding.(*SubscriptionFunding); ok {
		s.relayInfo.SubscriptionPostDelta += sub.settledToSubscription
		s.relayInfo.SubscriptionWalletOverflow += sub.settledToWallet
		for _, kept := range sub.keptAtSettlement {
			s.logNotGivenBack(kept)
		}
	}
	s.settled = true
	if tokenErr != nil {
		return tokenQuotaError{tokenErr}
	}
	return nil
}

// Refund 退还所有预扣费，幂等安全，异步执行。
func (s *BillingSession) Refund(c *gin.Context) {
	s.mu.Lock()
	if s.settled || s.refunded || !s.needsRefundLocked() {
		s.mu.Unlock()
		return
	}
	s.refunded = true
	refundEnded := startBillingWork(&billingWork{open: func() string {
		return common.LogText("refund of failed request %s: user %d, funding %s, %d to be given back, token %d: %d to be given back",
			s.relayInfo.RequestId, s.relayInfo.UserId, s.funding.Source(), s.preConsumedQuota, s.relayInfo.TokenId, s.tokenConsumed)
	}})
	s.mu.Unlock()

	logger.LogInfo(c, common.LogText("user %d request failed, refunding the pre-consumed quota (token_quota=%s, funding=%s)",
		s.relayInfo.UserId,
		logger.FormatQuota(s.tokenConsumed),
		s.funding.Source(),
	))

	// 复制需要的值到闭包中
	userId := s.relayInfo.UserId
	tokenId := s.relayInfo.TokenId
	tokenKey := s.relayInfo.TokenKey
	isPlayground := s.relayInfo.IsPlayground
	tokenConsumed := s.tokenConsumed
	extraReserved := s.extraReserved
	subscriptionId := s.relayInfo.SubscriptionId
	requestId := s.relayInfo.RequestId
	reserved := s.preConsumedQuota - s.extraReserved
	funding := s.funding
	if funding.Source() == BillingSourceWallet {
		reserved = s.preConsumedQuota // the wallet gives back both parts at once
	}
	logFailure := func(part string, amount int, err error) {
		common.SysError(common.LogText("refund of failed request %s not made: user %d, %s, %d quota, subscription %d, token %d, result unknown: %t: %s",
			requestId, userId, part, amount, subscriptionId, tokenId, model.IsWriteResultUnknown(err), err.Error()))
	}

	gopool.Go(func() {
		defer refundEnded()
		// 1) 退还资金来源
		if err := funding.Refund(); err != nil {
			logFailure(funding.Source(), reserved, err)
		}
		if sub, ok := funding.(*SubscriptionFunding); ok && extraReserved > 0 && subscriptionId > 0 {
			for _, kept := range sub.giveBack(int64(extraReserved)) {
				logFailure(kept.payer, int(kept.amount), kept.err)
			}
		}
		// 2) 退还令牌额度
		if tokenConsumed > 0 && !isPlayground {
			if err := model.IncreaseTokenQuota(tokenId, tokenKey, tokenConsumed); err != nil {
				logFailure("token", tokenConsumed, err)
			}
		}
	})
}

// openCharge describes for the operator what is wrong when the process exits
// while the request is still running: "" when nothing is, or when a reservation,
// a settlement or a refund, which speak for themselves, is running.
func (s *BillingSession) openCharge() string {
	if !s.mu.TryLock() {
		return ""
	}
	defer s.mu.Unlock()
	if s.settled || s.refunded {
		return ""
	}
	return common.LogText("request %s did not end: user %d, funding %s, %d charged in advance is neither settled nor given back, token %d",
		s.relayInfo.RequestId, s.relayInfo.UserId, s.funding.Source(), s.preConsumedQuota, s.relayInfo.TokenId)
}

// NeedsRefund 返回是否存在需要退还的预扣状态。
func (s *BillingSession) NeedsRefund() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.needsRefundLocked()
}

func (s *BillingSession) needsRefundLocked() bool {
	if s.settled || s.refunded || s.fundingSettled {
		// fundingSettled 时资金来源已提交结算，不能再退预扣费
		return false
	}
	if s.tokenConsumed > 0 {
		return true
	}
	// 订阅可能在 tokenConsumed=0 时仍预扣了额度
	if sub, ok := s.funding.(*SubscriptionFunding); ok && sub.preConsumed > 0 {
		return true
	}
	return false
}

// GetPreConsumedQuota 返回实际预扣的额度。
func (s *BillingSession) GetPreConsumedQuota() int {
	return s.preConsumedQuota
}

func (s *BillingSession) Reserve(targetQuota int) error {
	return s.reserve(targetQuota, false)
}

// ReserveBeforeSubmit 在发起上游请求前补扣，钱包余额必须覆盖差额。
func (s *BillingSession) ReserveBeforeSubmit(targetQuota int) error {
	return s.reserve(targetQuota, true)
}

func (s *BillingSession) reserve(targetQuota int, requireAvailableQuota bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	requireAvailableQuota = requireAvailableQuota || s.buysImages()
	if s.settled || s.refunded || s.trusted && !requireAvailableQuota || targetQuota <= s.preConsumedQuota {
		return nil
	}

	delta := targetQuota - s.preConsumedQuota
	if delta <= 0 {
		return nil
	}
	defer s.startReservation(delta)()

	// Nobody may know whether an amount was reserved. For answers that are out it
	// counts as reserved, because the settlement would charge it again. A request
	// that was not sent yet is refused, and its refund leaves the amount out.
	if err := s.reserveFunding(delta, requireAvailableQuota); err != nil && !(s.logUnknownReserve(s.funding.Source(), delta, err) && s.answersAreOut()) {
		return err
	}
	if err := s.reserveToken(delta); err != nil && !(s.logUnknownReserve("token", delta, err) && s.answersAreOut()) {
		s.rollbackFundingReserve(delta)
		return err
	}

	s.preConsumedQuota += delta
	s.tokenConsumed += delta
	s.extraReserved += delta
	if requireAvailableQuota {
		s.trusted = false
	}
	s.syncRelayInfo()
	return nil
}

// buysImages reports whether the request, a chat too, is for images, whose number
// is known before they are generated.
func (s *BillingSession) buysImages() bool {
	if s.relayInfo == nil {
		return false
	}
	_, imageRequest := s.relayInfo.Request.(*dto.ImageRequest)
	return imageRequest || s.relayInfo.ImageRequestCount > 0
}

// startReservation makes the exit of the process wait until ended is called, and
// name the reservation of amount when it takes too long.
func (s *BillingSession) startReservation(amount int) (ended func()) {
	charged := s.preConsumedQuota
	return startBillingWork(&billingWork{open: func() string {
		return common.LogText("reservation for request %s: user %d, funding %s, charged so far %d, now being charged %d, token %d",
			s.relayInfo.RequestId, s.relayInfo.UserId, s.funding.Source(), charged, amount, s.relayInfo.TokenId)
	}})
}

// answersAreOut reports whether what is reserved pays for answers the client has
// got already: a Realtime session is charged answer by answer.
func (s *BillingSession) answersAreOut() bool {
	return s.relayInfo.RelayFormat == types.RelayFormatOpenAIRealtime
}

// logUnknownReserve logs a reservation whose COMMIT got no answer, and reports
// whether err is about one.
func (s *BillingSession) logUnknownReserve(part string, amount int, err error) bool {
	if !model.IsWriteResultUnknown(err) {
		return false
	}
	common.SysError(common.LogText("the connection was lost while %d quota was reserved for request %s, it is not known whether it was charged, please check: user %d, %s, subscription %d, token %d: %s",
		amount, s.relayInfo.RequestId, s.relayInfo.UserId, part, s.relayInfo.SubscriptionId, s.relayInfo.TokenId, err.Error()))
	return true
}

// ---------------------------------------------------------------------------
// PreConsume — 统一预扣费入口（含信任额度旁路）
// ---------------------------------------------------------------------------

// preConsume 执行预扣费：信任检查 -> 令牌预扣 -> 资金来源预扣。
// 任一步骤失败时原子回滚已完成的步骤。
func (s *BillingSession) preConsume(c *gin.Context, quota int) *types.NewAPIError {
	effectiveQuota := quota

	// ---- 信任额度旁路 ----
	if s.shouldTrust(c) {
		s.trusted = true
		effectiveQuota = 0
		logger.LogInfo(c, common.LogText("user %d has enough quota, trusted without pre-consume (funding=%s)", s.relayInfo.UserId, s.funding.Source()))
	} else if effectiveQuota > 0 {
		logger.LogInfo(c, common.LogText("user %d needs pre-consume %s (funding=%s)", s.relayInfo.UserId, logger.FormatQuota(effectiveQuota), s.funding.Source()))
	}

	// ---- 1) 预扣令牌额度 ----
	if effectiveQuota > 0 {
		defer s.startReservation(effectiveQuota)()
		if err := PreConsumeTokenQuota(s.relayInfo, effectiveQuota); err != nil {
			s.logUnknownReserve("token", effectiveQuota, err)
			return types.NewErrorWithStatusCode(err, types.ErrorCodePreConsumeTokenQuotaFailed, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		}
		s.tokenConsumed = effectiveQuota
	}

	// ---- 2) 预扣资金来源 ----
	if err := s.funding.PreConsume(effectiveQuota); err != nil {
		if s.funding.Source() == BillingSourceWallet {
			s.logUnknownReserve(BillingSourceWallet, effectiveQuota, err) // a subscription finds out by itself
		}
		// 预扣费失败，回滚令牌额度
		if s.tokenConsumed > 0 && !s.relayInfo.IsPlayground {
			if rollbackErr := model.IncreaseTokenQuota(s.relayInfo.TokenId, s.relayInfo.TokenKey, s.tokenConsumed); rollbackErr != nil {
				common.SysLog(common.LogText("error rolling back token quota (userId=%d, tokenId=%d, amount=%d, fundingErr=%s): %s",
					s.relayInfo.UserId, s.relayInfo.TokenId, s.tokenConsumed, err.Error(), rollbackErr.Error()))
			}
			s.tokenConsumed = 0
		}
		if errors.Is(err, ErrInsufficientWalletQuota) {
			userQuota, quotaErr := model.GetUserQuota(s.relayInfo.UserId, false)
			if quotaErr != nil {
				userQuota = 0
			}
			return types.NewErrorWithStatusCode(
				errors.New(i18n.T(c, i18n.MsgQuotaUserInsufficient, map[string]any{"Remaining": logger.FormatQuota(userQuota)})),
				types.ErrorCodeInsufficientUserQuota, http.StatusForbidden,
				types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		}
		if errors.Is(err, model.ErrNoActiveSubscription) || errors.Is(err, model.ErrSubscriptionQuotaInsufficient) {
			// Localized like upstream, but still unwrapping to the subscription
			// cause for the wallet-fallback message below.
			return types.NewErrorWithStatusCode(&localizedCauseError{
				message: i18n.T(c, i18n.MsgQuotaSubscriptionInsufficient, map[string]any{"Error": err.Error()}),
				cause:   err,
			}, types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		}
		return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
	}

	s.preConsumedQuota = effectiveQuota

	// ---- 同步 RelayInfo 兼容字段 ----
	s.syncRelayInfo()

	return nil
}

func (s *BillingSession) reserveFunding(delta int, requireAvailableQuota bool) error {
	switch funding := s.funding.(type) {
	case *WalletFunding:
		if requireAvailableQuota {
			// Image quantities and task retry prices are known before
			// submission. Reserve atomically instead of admitting wallet debt.
			if err := funding.PreConsume(delta); err != nil {
				if errors.Is(err, ErrInsufficientWalletQuota) {
					return types.NewErrorWithStatusCode(err, types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
				}
				return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
			}
			return nil
		}
		// 与结算补扣（SettleBilling 正差额 → WalletFunding.Settle）语义一致：
		// 全额无条件扣减，余额不足的部分记为欠费（余额可为负），不中断请求，
		// 保证日志记录的预扣额度与用户余额的实际变动始终对账一致。
		// DecreaseUserQuota 仅在数据库错误时失败。
		if err := model.DecreaseUserQuota(funding.userId, delta, false); err != nil {
			return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
		}
		funding.consumed += delta
		return nil
	case *SubscriptionFunding:
		err := model.RepeatFailedWrite(func() error {
			return model.PostConsumeUserSubscriptionDelta(funding.subscriptionId, int64(delta))
		})
		// A chat learns only from the channel how many images it pays for. The
		// wallet may add to the subscription then, as it may pay for an image
		// request (NewBillingSession).
		walletMayAdd := s.answersAreOut() ||
			s.buysImages() && common.NormalizeBillingPreference(s.relayInfo.UserSetting.BillingPreference) != "subscription_only"
		if errors.Is(err, model.ErrSubscriptionTotalExceeded) && walletMayAdd {
			err = s.reserveWithOverflow(funding, delta)
		}
		if err != nil {
			if !errors.Is(err, model.ErrSubscriptionTotalExceeded) && !errors.Is(err, ErrInsufficientWalletQuota) && !errors.Is(err, gorm.ErrRecordNotFound) {
				// 数据库出错不等于额度不足
				return types.NewError(err, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
			}
			return types.NewErrorWithStatusCode(
				errors.New(i18n.Translate(s.lang, i18n.MsgQuotaSubscriptionInsufficient, map[string]any{"Error": err.Error()})),
				types.ErrorCodeInsufficientUserQuota,
				http.StatusForbidden,
				types.ErrOptionWithSkipRetry(),
				types.ErrOptionWithNoRecordErrorLog(),
			)
		}
		return nil
	default:
		return types.NewError(fmt.Errorf("unsupported funding source: %s", s.funding.Source()), types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
	}
}

// reserveWithOverflow reserves delta for answers that are out, or for images, when
// the subscription has no room for all of it: what is left of the subscription and,
// when its plan allows that, the rest from the wallet, which has to cover it. Each
// of the two is a charge of its own: when only its result is unknown, the log names
// it with its payer. It counts as reserved then for answers that are out; a request
// for images was not sent yet and is refused. An error means that nothing is
// reserved, apart from what the log names.
func (s *BillingSession) reserveWithOverflow(funding *SubscriptionFunding, delta int) error {
	allowed, err := model.UserActiveSubscriptionsAllowWalletOverflow(funding.userId)
	if err != nil {
		return err
	}
	if !allowed {
		return model.ErrSubscriptionTotalExceeded
	}
	var charged int64
	err = model.RepeatFailedWrite(func() (err error) {
		charged, err = model.ConsumeUserSubscriptionUpTo(funding.subscriptionId, int64(delta))
		return err
	})
	if err != nil {
		if !s.logUnknownReserve(BillingSourceSubscription, int(charged), err) {
			return err
		}
		if !s.answersAreOut() {
			return errors.New(err.Error()) // no unknown result any more, which the caller would log again
		}
	}
	overflow := delta - int(charged)
	reserved, err := model.TryReserveUserQuota(funding.userId, overflow)
	unknown := !reserved && s.logUnknownReserve(BillingSourceWallet, overflow, err)
	if reserved || unknown && s.answersAreOut() {
		funding.reservedFromWallet += int64(overflow)
		return nil
	}
	if charged > 0 {
		if returnErr := returnSubscriptionQuota(funding.subscriptionId, charged); returnErr != nil {
			s.logNotGivenBack(unreturnedQuota{BillingSourceSubscription, charged, returnErr})
		}
	}
	if unknown {
		return errors.New(err.Error())
	}
	if err == nil {
		err = ErrInsufficientWalletQuota
	}
	return err
}

func (s *BillingSession) rollbackFundingReserve(delta int) {
	switch funding := s.funding.(type) {
	case *WalletFunding:
		if err := model.RefundUserQuota(funding.userId, delta, funding.chargedAt); err != nil {
			s.logNotGivenBack(unreturnedQuota{BillingSourceWallet, int64(delta), err})
			return
		}
		funding.consumed -= delta
	case *SubscriptionFunding:
		for _, kept := range funding.giveBack(int64(delta)) {
			s.logNotGivenBack(kept)
		}
	}
}

func (s *BillingSession) logNotGivenBack(kept unreturnedQuota) {
	common.SysError(common.LogText("reserved quota was not given back: user %d, %s, %d quota, subscription %d, request %s, result unknown: %t: %s",
		s.relayInfo.UserId, kept.payer, kept.amount, s.relayInfo.SubscriptionId, s.relayInfo.RequestId, model.IsWriteResultUnknown(kept.err), kept.err.Error()))
}

func (s *BillingSession) reserveToken(delta int) error {
	if delta <= 0 || s.relayInfo.IsPlayground {
		return nil
	}
	if err := PreConsumeTokenQuota(s.relayInfo, delta); err != nil {
		return types.NewErrorWithStatusCode(err, types.ErrorCodePreConsumeTokenQuotaFailed, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
	}
	return nil
}

// shouldTrust 统一信任额度检查，适用于钱包和订阅。
func (s *BillingSession) shouldTrust(c *gin.Context) bool {
	// 异步任务（ForcePreConsume=true）必须预扣全额，不允许信任旁路
	if s.relayInfo.ForcePreConsume {
		return false
	}

	trustQuota := operation_setting.GetQuotaSetting().TrustQuotaUSD * common.QuotaPerUnit
	if trustQuota <= 0 || math.IsNaN(trustQuota) || math.IsInf(trustQuota, 0) {
		return false
	}

	// 检查令牌是否充足
	tokenTrusted := s.relayInfo.TokenUnlimited
	if !tokenTrusted {
		tokenQuota := c.GetInt("token_quota")
		tokenTrusted = float64(tokenQuota) > trustQuota
	}
	if !tokenTrusted {
		return false
	}

	switch s.funding.Source() {
	case BillingSourceWallet:
		return float64(s.relayInfo.UserQuota) > trustQuota
	case BillingSourceSubscription:
		// 订阅不能启用信任旁路。原因：
		// 1. PreConsumeUserSubscription 要求 amount>0 来创建预扣记录并锁定订阅
		// 2. SubscriptionFunding.PreConsume 忽略参数，始终用 s.amount 预扣
		// 3. 若信任旁路将 effectiveQuota 设为 0，会导致 preConsumedQuota 与实际订阅预扣不一致
		return false
	default:
		return false
	}
}

// syncRelayInfo 将 BillingSession 的状态同步到 RelayInfo 的兼容字段上。
func (s *BillingSession) syncRelayInfo() {
	info := s.relayInfo
	info.FinalPreConsumedQuota = s.preConsumedQuota
	info.BillingSource = s.funding.Source()

	if sub, ok := s.funding.(*SubscriptionFunding); ok {
		info.SubscriptionId = sub.subscriptionId
		extraReserved := int64(s.extraReserved) - sub.reservedFromWallet
		info.SubscriptionPreConsumed = sub.preConsumed + extraReserved
		info.SubscriptionPostDelta = 0
		info.SubscriptionWalletOverflow = sub.reservedFromWallet
		info.SubscriptionAmountTotal = sub.AmountTotal
		info.SubscriptionAmountUsedAfterPreConsume = sub.AmountUsedAfter + extraReserved
		info.SubscriptionPlanId = sub.PlanId
		info.SubscriptionPlanTitle = sub.PlanTitle
	} else {
		info.SubscriptionId = 0
		info.SubscriptionPreConsumed = 0
		info.SubscriptionWalletOverflow = 0
	}
}

// ---------------------------------------------------------------------------
// NewBillingSession 工厂 — 根据计费偏好创建会话并处理回退
// ---------------------------------------------------------------------------

// NewBillingSession 根据用户计费偏好创建 BillingSession，处理 subscription_first / wallet_first 的回退。
func NewBillingSession(c *gin.Context, relayInfo *relaycommon.RelayInfo, preConsumedQuota int) (*BillingSession, *types.NewAPIError) {
	if relayInfo == nil {
		return nil, types.NewError(fmt.Errorf("relayInfo is nil"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	pref := common.NormalizeBillingPreference(relayInfo.UserSetting.BillingPreference)

	// 钱包路径需要先检查用户额度
	tryWallet := func() (*BillingSession, *types.NewAPIError) {
		userQuota, err := model.GetUserQuota(relayInfo.UserId, false)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeQueryDataError, types.ErrOptionWithSkipRetry())
		}
		if userQuota <= 0 {
			return nil, types.NewErrorWithStatusCode(
				errors.New(i18n.T(c, i18n.MsgQuotaUserInsufficient, map[string]any{"Remaining": logger.FormatQuota(userQuota)})),
				types.ErrorCodeInsufficientUserQuota, http.StatusForbidden,
				types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		}
		if userQuota-preConsumedQuota < 0 {
			return nil, types.NewErrorWithStatusCode(
				errors.New(i18n.T(c, i18n.MsgQuotaPreConsumeInsufficient, map[string]any{"Remaining": logger.FormatQuota(userQuota), "Required": logger.FormatQuota(preConsumedQuota)})),
				types.ErrorCodeInsufficientUserQuota, http.StatusForbidden,
				types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		}
		relayInfo.UserQuota = userQuota

		session := &BillingSession{
			relayInfo: relayInfo,
			funding:   &WalletFunding{userId: relayInfo.UserId, chargedAt: model.BillingChargedAt(relayInfo.StartTime)},
			lang:      i18n.StatedLang(c),
		}
		if apiErr := session.preConsume(c, preConsumedQuota); apiErr != nil {
			return nil, apiErr
		}
		return session, nil
	}

	trySubscription := func() (*BillingSession, *types.NewAPIError) {
		subConsume := int64(preConsumedQuota)
		if subConsume <= 0 {
			subConsume = 1
		}
		session := &BillingSession{
			relayInfo: relayInfo,
			lang:      i18n.StatedLang(c),
			funding: &SubscriptionFunding{
				requestId: relayInfo.RequestId,
				userId:    relayInfo.UserId,
				modelName: relayInfo.GetBillingModelName(),
				amount:    subConsume,
				chargedAt: model.BillingChargedAt(relayInfo.StartTime),
			},
		}
		// 必须传 subConsume 而非 preConsumedQuota，保证 SubscriptionFunding.amount、
		// preConsume 参数和 FinalPreConsumedQuota 三者一致，避免订阅多扣费。
		if apiErr := session.preConsume(c, int(subConsume)); apiErr != nil {
			return nil, apiErr
		}
		return session, nil
	}

	switch pref {
	case "subscription_only":
		return trySubscription()
	case "wallet_only":
		return tryWallet()
	case "wallet_first":
		session, err := tryWallet()
		if err != nil {
			if err.GetErrorCode() == types.ErrorCodeInsufficientUserQuota {
				return trySubscription()
			}
			return nil, err
		}
		return session, nil
	case "subscription_first":
		fallthrough
	default:
		hasSub, subCheckErr := model.HasActiveUserSubscription(relayInfo.UserId)
		if subCheckErr != nil {
			return nil, types.NewError(subCheckErr, types.ErrorCodeQueryDataError, types.ErrOptionWithSkipRetry())
		}
		if !hasSub {
			session, apiErr := tryWallet()
			if apiErr == nil || apiErr.GetErrorCode() != types.ErrorCodeInsufficientUserQuota {
				return session, apiErr
			}
			// The answer above can be from memory, from before another server
			// sold or assigned a subscription: the database decides before the
			// request is refused.
			hasSub, subCheckErr = model.QueryActiveUserSubscription(relayInfo.UserId)
			if subCheckErr != nil {
				return nil, types.NewError(subCheckErr, types.ErrorCodeQueryDataError, types.ErrOptionWithSkipRetry())
			}
			if !hasSub {
				return nil, apiErr
			}
		}
		session, apiErr := trySubscription()
		if apiErr != nil {
			if apiErr.GetErrorCode() == types.ErrorCodeInsufficientUserQuota {
				// 仅当用户的活跃订阅允许钱包回退时才回退到钱包，否则返回订阅额度不足错误
				allowOverflow, overflowErr := model.UserActiveSubscriptionsAllowWalletOverflow(relayInfo.UserId)
				if overflowErr != nil {
					return nil, types.NewError(overflowErr, types.ErrorCodeQueryDataError, types.ErrOptionWithSkipRetry())
				}
				if allowOverflow {
					return tryWallet()
				}
				// Report the subscription cause without preConsume's generic "或未配置订阅" prefix.
				subscriptionErr := errors.Unwrap(apiErr.Err)
				if subscriptionErr == nil {
					subscriptionErr = apiErr
				}
				return nil, types.NewErrorWithStatusCode(
					fmt.Errorf("订阅额度不足，且当前订阅套餐不允许额度用尽后使用钱包余额: %s", subscriptionErr.Error()),
					types.ErrorCodeInsufficientUserQuota, http.StatusForbidden,
					types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
			}
			return nil, apiErr
		}
		return session, nil
	}
}

// localizedCauseError shows a localized message while errors.Unwrap still
// reaches the original cause.
type localizedCauseError struct {
	message string
	cause   error
}

func (e *localizedCauseError) Error() string { return e.message }

func (e *localizedCauseError) Unwrap() error { return e.cause }
