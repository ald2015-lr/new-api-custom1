package common

import (
	"maps"

	"github.com/QuantumNous/new-api/common"
	"github.com/shopspring/decimal"
)

// ProviderBillItem is one line of a provider bill: Count units of Kind at
// UnitUSD each, before the group ratio.
type ProviderBillItem struct {
	// Kind names the line, e.g. billing_setting.NovelAIItemV5Image.
	Kind string `json:"kind"`
	// Count is the number of units billed; a line with 0 bills nothing.
	Count int `json:"count"`
	// UnitUSD is the price of one unit in USD before the group ratio.
	UnitUSD float64 `json:"unit_usd"`
	// Anlas is the NovelAI Anlas behind the line, for the admin log only.
	Anlas int `json:"anlas,omitempty"`
	// Note is the line the user's consume log shows (nil shows nothing).
	Note *common.Message `json:"-"`
}

// USD is the line's amount before the group ratio. A negative count or a
// negative or non-finite price, which no valid bill holds, counts as 0.
func (item ProviderBillItem) USD() decimal.Decimal {
	if item.Count <= 0 || !(item.UnitUSD > 0) || item.UnitUSD > MaxProviderBillUSD {
		return decimal.Zero
	}
	return decimal.NewFromFloat(item.UnitUSD).Mul(decimal.NewFromInt(int64(item.Count)))
}

// SumProviderBillUSD is the total of items, before the group ratio: what
// they settle at, for an adaptor that estimates a reservation from the same
// lines.
func SumProviderBillUSD(items []ProviderBillItem) float64 {
	total := decimal.Zero
	for _, item := range items {
		total = total.Add(item.USD())
	}
	return total.InexactFloat64()
}

// MaxProviderBillUSD bounds one amount of a provider bill (a reservation or a
// line's unit price); an amount above it is not a valid amount. The quota
// conversion bounds the total again.
const MaxProviderBillUSD = 1e9

// ProviderBill is the price of one attempt computed by the channel serving
// it instead of the model's own price (the NovelAI price table). It lives on
// RelayInfo.ProviderBill, which InitChannelMeta clears at the start of every
// attempt, so a retry on another channel never inherits it.
//
// Lifecycle:
//
//  1. Reservation. Before every attempt the price table prices, the host
//     (service.PrepareImageBillingForRequest / PrepareChatImageBilling)
//     creates the bill at the as-asked estimate and reserves its quota on the
//     request's billing session. The channel adaptor may raise it with
//     service.ReserveNovelAIBill once it knows more (e.g. in DoRequest after
//     reading the key's account). ReservedUSD never goes down within an
//     attempt.
//  2. Settlement. While the attempt has a bill, the adaptor records what was
//     actually done with RelayInfo.SettleProviderBill (or
//     AddProviderBillItems) before the handler settles. PostTextConsumeQuota
//     then charges the items' total, which must not exceed ReservedUSD; a
//     larger total is charged anyway and logged as an admin warning.
//  3. A bill never settled charges ReservedUSD (the as-asked worst case): a
//     path the adaptor does not classify, or a client that left, never pays
//     less than the work it may have caused. An attempt that fails is refunded
//     by the usual failure path and its bill is discarded.
type ProviderBill struct {
	// Provider names the price table, e.g. "novelai".
	Provider string `json:"provider"`
	// ReservedUSD is the worst case the attempt may cost, before the group
	// ratio.
	ReservedUSD float64 `json:"reserved_usd"`
	// MinGroupRatio is the price table's group ratio floor, frozen when the
	// bill is created so reservation and settlement use the same one.
	MinGroupRatio float64 `json:"min_group_ratio"`
	// Settled is set once the adaptor recorded the actual items.
	Settled bool `json:"settled"`
	// Items are the actual lines, valid while Settled.
	Items []ProviderBillItem `json:"items,omitempty"`
	// Detail is admin-only context of the bill (class, account state, Anlas,
	// prices, ...). It goes to the consume log's other.admin_info.
	Detail map[string]any `json:"detail,omitempty"`
}

// ActualUSD is what the attempt costs before the group ratio: the settled
// items' total, ReservedUSD while nothing was settled.
func (b *ProviderBill) ActualUSD() decimal.Decimal {
	if b == nil {
		return decimal.Zero
	}
	if !b.Settled {
		return b.ReservedAmount()
	}
	total := decimal.Zero
	for _, item := range b.Items {
		total = total.Add(item.USD())
	}
	return total
}

// ReservedAmount is ReservedUSD as a decimal, 0 when it is not a valid amount.
func (b *ProviderBill) ReservedAmount() decimal.Decimal {
	if b == nil || !(b.ReservedUSD > 0) || b.ReservedUSD > MaxProviderBillUSD {
		return decimal.Zero
	}
	return decimal.NewFromFloat(b.ReservedUSD)
}

// PlanProviderBill creates the attempt's bill for provider, or raises the
// existing one's ReservedUSD to reservedUSD. It only records the amount; the
// host's service functions also reserve the quota, and channel adaptors use
// service.ReserveNovelAIBill. minGroupRatio is the group ratio floor,
// frozen when the bill is created. A reservedUSD that is not a finite amount
// above 0 changes nothing.
func (info *RelayInfo) PlanProviderBill(provider string, reservedUSD float64, minGroupRatio float64) *ProviderBill {
	if info.ProviderBill == nil {
		info.ProviderBill = &ProviderBill{Provider: provider, MinGroupRatio: minGroupRatio}
	}
	if reservedUSD > info.ProviderBill.ReservedUSD && reservedUSD <= MaxProviderBillUSD {
		info.ProviderBill.ReservedUSD = reservedUSD
	}
	return info.ProviderBill
}

// SettleProviderBill records the attempt's actual bill: items replace any
// recorded before, detail is merged into the bill's admin detail. Call it
// once the work is done (images delivered, HD and upscale applied) and before
// the handler settles. It records nothing and returns false when the attempt
// has no bill (the price table did not price it): the model's own price
// applies then.
func (info *RelayInfo) SettleProviderBill(items []ProviderBillItem, detail map[string]any) bool {
	bill := info.ProviderBill
	if bill == nil {
		return false
	}
	bill.Items = append([]ProviderBillItem(nil), items...)
	bill.Settled = true
	bill.mergeDetail(detail)
	return true
}

// AddProviderBillItems appends actual lines to the attempt's bill, for an
// adaptor that records each upstream call as it completes (a split request):
// a split stopped midway then bills the calls that were made. Like
// SettleProviderBill it returns false and records nothing without a bill.
func (info *RelayInfo) AddProviderBillItems(items ...ProviderBillItem) bool {
	bill := info.ProviderBill
	if bill == nil {
		return false
	}
	bill.Items = append(bill.Items, items...)
	bill.Settled = true
	return true
}

// SetProviderBillDetail merges admin-only context into the attempt's bill
// (no-op without a bill), e.g. the account state a preflight read.
func (info *RelayInfo) SetProviderBillDetail(detail map[string]any) {
	if info.ProviderBill != nil {
		info.ProviderBill.mergeDetail(detail)
	}
}

func (b *ProviderBill) mergeDetail(detail map[string]any) {
	if len(detail) == 0 {
		return
	}
	if b.Detail == nil {
		b.Detail = make(map[string]any, len(detail))
	}
	maps.Copy(b.Detail, detail)
}
