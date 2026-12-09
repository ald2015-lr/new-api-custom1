package service

import (
	"errors"
	"math"
	"net/http"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
)

// ---------------------------------------------------------------------------
// NovelAI price table: the host side of relaycommon.ProviderBill
//
// While billing_setting's NovelAI price table is enabled, an attempt on a
// NovelAI channel, and an attempt for a nai-diffusion-* model on any channel,
// is priced by the table instead of the model's own price. The host owns the
// money (reservation, group ratio and its floor, quota conversion,
// settlement, logs); the NovelAI channel adaptor owns the classification
// (what a request costs by the table) and talks to the host through:
//
//   - RegisterNovelAIBillEstimator: the as-asked worst case of a request,
//     which the host reserves before every attempt and settles when the
//     attempt records no bill of its own. Until one is registered every
//     request keeps its model's own price.
//   - ReserveNovelAIBill: raise the attempt's reservation once the adaptor
//     knows more (e.g. in DoRequest, after reading the key's account). The
//     host creates the bill and its first reservation in
//     PrepareImageBillingForRequest / PrepareChatImageBilling.
//   - RelayInfo.SettleProviderBill / AddProviderBillItems /
//     SetProviderBillDetail: the actual bill, recorded while
//     info.ProviderBill != nil, before the handler settles through
//     PostTextConsumeQuota. Items are built with billing_setting.NovelAIBillItem.
// ---------------------------------------------------------------------------

// ProviderNovelAI is the Provider of a bill priced by the NovelAI price table.
const ProviderNovelAI = "novelai"

// NovelAIBillEstimator returns the worst case, in USD before the group ratio,
// that the request may cost by the NovelAI price table, estimated from the
// request as received (info.Request, the stored body). imageCount is the
// image quantity the attempt sends after parameter overrides, or 0 to read
// it from the request. The account's tier is unknown here, so the estimate
// must assume nothing is free. ok false keeps the model's own price for the
// request (e.g. a request the estimator does not understand). The host
// decides whether the table is in effect; the estimator must not check it.
type NovelAIBillEstimator func(c *gin.Context, info *relaycommon.RelayInfo, imageCount int) (usd float64, ok bool)

var novelAIBillEstimator atomic.Pointer[NovelAIBillEstimator]

// RegisterNovelAIBillEstimator installs the NovelAI bill estimator (the
// NovelAI adaptor registers it at init) and returns the previous one, nil
// when there was none. A nil estimator removes it.
func RegisterNovelAIBillEstimator(estimator NovelAIBillEstimator) NovelAIBillEstimator {
	var previous *NovelAIBillEstimator
	if estimator == nil {
		previous = novelAIBillEstimator.Swap(nil)
	} else {
		previous = novelAIBillEstimator.Swap(&estimator)
	}
	if previous == nil {
		return nil
	}
	return *previous
}

// estimateNovelAIBill runs the registered estimator; ok is false without one,
// or when it gave no usable amount.
func estimateNovelAIBill(c *gin.Context, info *relaycommon.RelayInfo, imageCount int) (float64, bool) {
	estimator := novelAIBillEstimator.Load()
	if estimator == nil {
		return 0, false
	}
	usd, ok := (*estimator)(c, info, imageCount)
	if !ok {
		return 0, false
	}
	if !validProviderBillUSD(usd) {
		logger.LogWarn(c, common.LogText("NovelAI bill estimate is not a valid amount, using the model price: %v", usd))
		return 0, false
	}
	return usd, true
}

func validProviderBillUSD(usd float64) bool {
	return usd > 0 && usd <= relaycommon.MaxProviderBillUSD
}

// NovelAIPricedAttempt reports whether the NovelAI price table prices the
// current attempt: the attempt already has a bill, the request was reserved
// by the table before a channel was chosen, or the table is enabled, an
// estimator is registered, and the attempt runs on a NovelAI channel or for
// a nai-diffusion-* model. (An estimator that gives no amount for the
// request still leaves it at the model's price.)
func NovelAIPricedAttempt(info *relaycommon.RelayInfo) bool {
	if info == nil {
		return false
	}
	if info.ProviderBill != nil || info.ProviderRequestEstimateUSD > 0 {
		return true
	}
	if novelAIBillEstimator.Load() == nil || !billing_setting.GetNovelAIPricing().Enabled {
		return false
	}
	if info.ChannelMeta != nil && info.ChannelType == constant.ChannelTypeNovelAI {
		return true
	}
	return billing_setting.IsNovelAIModel(info.OriginModelName)
}

// NovelAIRequestEstimate is the table's as-asked worst case of a request
// for a nai-diffusion-* model before a channel is chosen (PrepareRequestBilling),
// ok false when the table is disabled, the model is not one of NovelAI's or
// no estimator gave an amount.
func NovelAIRequestEstimate(c *gin.Context, info *relaycommon.RelayInfo) (float64, bool) {
	if info == nil || !billing_setting.GetNovelAIPricing().Enabled || !billing_setting.IsNovelAIModel(info.OriginModelName) {
		return 0, false
	}
	return estimateNovelAIBill(c, info, 0)
}

// PreConsumeNovelAIEstimate reserves a request's NovelAI estimate before a
// channel is chosen, in place of the model's price, whose absence must not
// reject the request. info.PriceData.GroupRatioInfo must hold the request's
// group ratio. The estimate stays on the request: an attempt that plans no
// bill of its own settles at it.
func PreConsumeNovelAIEstimate(c *gin.Context, info *relaycommon.RelayInfo, usd float64) *types.NewAPIError {
	minGroupRatio := billing_setting.GetNovelAIPricing().MinGroupRatio
	groupRatio := billing_setting.BilledGroupRatio(info.PriceData.GroupRatioInfo.GroupRatio, minGroupRatio)
	quota, err := novelAIBillQuotaStrict(decimal.NewFromFloat(usd), groupRatio)
	if err != nil {
		return types.NewErrorWithStatusCode(err, types.ErrorCodeModelPriceError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	info.ProviderRequestEstimateUSD = usd
	info.PriceData.QuotaToPreConsume = quota
	if groupRatio == 0 && !operation_setting.GetQuotaSetting().EnableFreeModelPreConsume {
		info.PriceData.FreeModel = true
		logger.LogInfo(c, common.LogText("model %s is free, skipping pre-consume", info.OriginModelName))
		return nil
	}
	return PreConsumeBilling(c, quota, info)
}

// ReserveNovelAIBill raises the reservation of the attempt's NovelAI bill to
// reservedUSD (USD before the group ratio; a lower amount keeps the current
// one) and reserves the difference on the request's billing session, which
// needs available balance as image reservations do. The NovelAI adaptor calls
// it when it learns that the attempt may cost more than reserved (e.g. in
// DoRequest after reading the key's account), before sending anything
// upstream. It does nothing for an attempt without a bill
// (info.ProviderBill == nil): the host did not price that attempt by the
// table, and the model's own price applies. An error (insufficient balance,
// an amount out of range) must be returned as the attempt's error.
func ReserveNovelAIBill(c *gin.Context, info *relaycommon.RelayInfo, reservedUSD float64) *types.NewAPIError {
	if info == nil || info.ProviderBill == nil {
		return nil
	}
	return reserveNovelAIBill(c, info, reservedUSD)
}

// reserveNovelAIBill creates the attempt's NovelAI bill or raises its
// reservation, and reserves the bill's quota.
func reserveNovelAIBill(c *gin.Context, info *relaycommon.RelayInfo, reservedUSD float64) *types.NewAPIError {
	if !validProviderBillUSD(reservedUSD) {
		return types.NewErrorWithStatusCode(errors.New("the NovelAI bill must be a positive amount"), types.ErrorCodeModelPriceError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	bill := info.PlanProviderBill(ProviderNovelAI, reservedUSD, billing_setting.GetNovelAIPricing().MinGroupRatio)
	quota, err := novelAIBillQuotaStrict(bill.ReservedAmount(), providerBillGroupRatio(info, bill))
	if err != nil {
		return types.NewErrorWithStatusCode(err, types.ErrorCodeModelPriceError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
	}
	return reserveImageQuota(c, info, quota)
}

// reserveNovelAIAttempt is the price-table branch of the image reservation
// (PrepareImageBillingForRequest): handled is false when the table does not
// price the attempt, and the model's own price applies.
func reserveNovelAIAttempt(c *gin.Context, info *relaycommon.RelayInfo, imageCount int) (handled bool, apiErr *types.NewAPIError) {
	if !NovelAIPricedAttempt(info) {
		return false, nil
	}
	usd, ok := estimateNovelAIBill(c, info, imageCount)
	if !ok {
		switch {
		case info.ProviderBill != nil:
			usd = info.ProviderBill.ReservedUSD
		case info.ProviderRequestEstimateUSD > 0:
			usd = info.ProviderRequestEstimateUSD
		default:
			return false, nil
		}
	}
	return true, reserveNovelAIBill(c, info, usd)
}

// settlementProviderBill is the bill the attempt settles at, nil when the
// model's own price applies. An attempt the table prices that planned no
// bill (a route without an image reservation) settles at the request's
// pre-channel estimate, or else at the estimator's as-asked amount.
func settlementProviderBill(c *gin.Context, info *relaycommon.RelayInfo) *relaycommon.ProviderBill {
	if info == nil {
		return nil
	}
	if info.ProviderBill != nil {
		return info.ProviderBill
	}
	if !NovelAIPricedAttempt(info) {
		return nil
	}
	usd := info.ProviderRequestEstimateUSD
	if !(usd > 0) {
		estimate, ok := estimateNovelAIBill(c, info, 0)
		if !ok {
			return nil
		}
		usd = estimate
	}
	return info.PlanProviderBill(ProviderNovelAI, usd, billing_setting.GetNovelAIPricing().MinGroupRatio)
}

// providerBillGroupRatio is the group ratio the bill is multiplied by: the
// attempt's group ratio raised to the bill's frozen floor (0 stays 0).
func providerBillGroupRatio(info *relaycommon.RelayInfo, bill *relaycommon.ProviderBill) float64 {
	return billing_setting.BilledGroupRatio(info.PriceData.GroupRatioInfo.GroupRatio, bill.MinGroupRatio)
}

// novelAIBillQuotaDecimal converts a bill amount to quota before rounding. A
// bill above 0 at a group ratio above 0 costs at least 1 quota, as token
// prices do.
func novelAIBillQuotaDecimal(usd decimal.Decimal, groupRatio float64) decimal.Decimal {
	if !usd.IsPositive() || !(groupRatio > 0) {
		return decimal.Zero
	}
	if math.IsInf(groupRatio, 1) {
		// No valid setting gives it: saturate (and audit) rather than bill 0.
		return decimal.NewFromInt(math.MaxInt64)
	}
	quota := usd.Mul(decimal.NewFromFloat(common.QuotaPerUnit)).Mul(decimal.NewFromFloat(groupRatio))
	if quota.LessThan(decimal.NewFromInt(1)) {
		return decimal.NewFromInt(1)
	}
	return quota
}

// novelAIBillQuotaStrict converts a reservation, rejecting one that would
// saturate.
func novelAIBillQuotaStrict(usd decimal.Decimal, groupRatio float64) (int, error) {
	return common.QuotaFromDecimalStrict(novelAIBillQuotaDecimal(usd, groupRatio))
}

// novelAIBillQuotaChecked converts a settlement, saturating with an audit
// record as every settlement does.
func novelAIBillQuotaChecked(usd decimal.Decimal, groupRatio float64) (int, *common.QuotaClamp) {
	return common.QuotaFromDecimalChecked(novelAIBillQuotaDecimal(usd, groupRatio))
}

// reserveImageQuota reserves quota for the attempt's images: the first
// reservation of the request creates its billing session, a later one raises
// it, and must be covered by available balance.
func reserveImageQuota(c *gin.Context, info *relaycommon.RelayInfo, quota int) *types.NewAPIError {
	info.PriceData.QuotaToPreConsume = quota
	if quota == 0 && info.Billing == nil {
		return nil
	}
	info.PriceData.FreeModel = false
	if info.Billing == nil {
		return PreConsumeBilling(c, quota, info)
	}
	if err := info.Billing.Reserve(quota); err != nil {
		var apiErr *types.NewAPIError
		if errors.As(err, &apiErr) {
			return apiErr
		}
		return types.NewErrorWithStatusCode(err, types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry())
	}
	info.FinalPreConsumedQuota = info.Billing.GetPreConsumedQuota()
	return nil
}

// providerBillTolerance is how far a bill may exceed its reservation before
// it counts as over-reserved: an estimate summed in float64 may differ from
// the items' exact decimal total in the last digits. It is far below one
// quota unit.
var providerBillTolerance = decimal.New(1, -9)

// providerBillSettlement is a provider bill applied to the text settlement.
type providerBillSettlement struct {
	bill           *relaycommon.ProviderBill
	actualUSD      decimal.Decimal
	reservedUSD    decimal.Decimal
	groupRatio     float64
	billGroupRatio float64
	overReserved   bool
}

// applyProviderBill replaces the summary's price with the attempt's provider
// bill: the quota is the bill at the floored group ratio, and the log's
// price fields show the bill (model_price is its USD amount before the group
// ratio), never the model's own price.
func applyProviderBill(c *gin.Context, info *relaycommon.RelayInfo, summary *textQuotaSummary, bill *relaycommon.ProviderBill) *providerBillSettlement {
	settlement := &providerBillSettlement{
		bill:           bill,
		actualUSD:      bill.ActualUSD(),
		reservedUSD:    bill.ReservedAmount(),
		groupRatio:     summary.GroupRatio,
		billGroupRatio: providerBillGroupRatio(info, bill),
	}
	settlement.overReserved = settlement.actualUSD.Sub(settlement.reservedUSD).GreaterThan(providerBillTolerance)
	if settlement.overReserved {
		// Charged in full: a bill above its reservation is a classification
		// bug, never a reason to bill less than the work done.
		logger.LogWarn(c, common.LogText("provider bill exceeds its reservation and is charged in full: provider=%s actual_usd=%s reserved_usd=%s user=%d model=%s",
			bill.Provider, settlement.actualUSD.String(), settlement.reservedUSD.String(), info.UserId, info.GetBillingModelName()))
	}
	quota, clamp := novelAIBillQuotaChecked(settlement.actualUSD, settlement.billGroupRatio)
	noteQuotaClamp(info, clamp)

	summary.ProviderBilled = true
	summary.Quota = quota
	summary.ModelPrice = settlement.actualUSD.InexactFloat64()
	summary.ModelRatio = 0
	summary.CompletionRatio = 0
	summary.CacheRatio = 0
	summary.ImageRatio = 0
	summary.CacheCreationRatio = 0
	summary.CacheCreationRatio5m = 0
	summary.CacheCreationRatio1h = 0
	summary.CacheCreationRatio12h = 0
	summary.GroupRatio = settlement.billGroupRatio
	// The bill is the attempt's whole price.
	summary.ToolSurchargeItems = nil
	summary.ToolCallSurchargeQuota = decimal.Zero
	summary.AudioInputPrice = 0
	return settlement
}

// userGroupRatio is the log's user_group_ratio: the user-group special ratio
// when it is the ratio billed, -1 when the floor replaced it.
func (s *providerBillSettlement) userGroupRatio(info *relaycommon.RelayInfo) float64 {
	if s.billGroupRatio != s.groupRatio {
		return -1
	}
	return info.PriceData.GroupRatioInfo.GroupSpecialRatio
}

// appendLogContent adds the user-visible lines of the bill's items.
func (s *providerBillSettlement) appendLogContent(content []*common.Message) []*common.Message {
	if !s.bill.Settled {
		return content
	}
	for _, item := range s.bill.Items {
		if item.Count > 0 && item.Note != nil {
			content = append(content, item.Note)
		}
	}
	return content
}

// appendLogOther records the bill: a public marker, and the full bill for
// admins under other.admin_info.provider_bill.
func (s *providerBillSettlement) appendLogOther(other *model.LogOther, quota int) {
	bill := s.bill
	other.SetPublic("provider_bill", bill.Provider)
	items := make([]map[string]any, 0, len(bill.Items))
	for _, item := range bill.Items {
		entry := map[string]any{
			"kind":     item.Kind,
			"count":    item.Count,
			"unit_usd": item.UnitUSD,
			"usd":      item.USD().InexactFloat64(),
		}
		if item.Anlas != 0 {
			entry["anlas"] = item.Anlas
		}
		items = append(items, entry)
	}
	admin := map[string]any{
		"provider":           bill.Provider,
		"reserved_usd":       s.reservedUSD.InexactFloat64(),
		"actual_usd":         s.actualUSD.InexactFloat64(),
		"settled":            bill.Settled,
		"items":              items,
		"group_ratio":        s.groupRatio,
		"min_group_ratio":    bill.MinGroupRatio,
		"billed_group_ratio": s.billGroupRatio,
		"quota":              quota,
	}
	if len(bill.Detail) > 0 {
		admin["detail"] = bill.Detail
	}
	if s.overReserved {
		admin["over_reserved"] = true
	}
	other.SetAdmin("provider_bill", admin)
}
