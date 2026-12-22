package operation_setting

import (
	"math"
	"regexp"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"github.com/shopspring/decimal"
)

// ---------------------------------------------------------------------------
// Top-up promotions (充值活动), root-configurable in the Payment Gateway area.
// DB key: payment_setting.topup_promotions (a JSON array of activities)
//
// An activity is live while enabled and start <= now < end (0 = open). Each
// offer is either a discount (pay rate × the regular price, credited the
// regular amount) or a bonus ("top up A, get A + bonus"), applied to any
// amount from its threshold (min_amount) up to max_amount (0 = no limit).
// Amounts and bonuses are in the top-up amount unit, the unit of
// amount_options and amount_discount. Only the single offer worth the most to
// the user applies; the permanent amount_discount competes with the offers.
// Orders snapshot the applied offer, so settlement never reads this setting.
// ---------------------------------------------------------------------------

const (
	TopUpPromotionsOptionKey = "payment_setting.topup_promotions"

	TopUpPromotionKindDiscount = "discount"
	TopUpPromotionKindBonus    = "bonus"

	// TopUpPromotionProviderStripe is the provider class that takes bonus
	// offers only: Stripe charges its configured Price × quantity, so the
	// server cannot lower what it charges.
	TopUpPromotionProviderStripe = "stripe"

	TopUpPromotionUserStatusAvailable = "available"
	TopUpPromotionUserStatusUsed      = "used"
	TopUpPromotionUserStatusNotNew    = "not_new"

	MaxTopUpPromotions          = 20
	MaxTopUpPromotionOffers     = 20
	MaxTopUpPromotionNameLength = 64
	MaxTopUpPromotionAmount     = 1_000_000_000_000
	MaxTopUpPromotionTime       = 4102444800

	topUpPromotionRateDecimals  = 4
	topUpPromotionBonusDecimals = 2
)

type TopUpPromotionOffer struct {
	Id           string  `json:"id"`
	Kind         string  `json:"kind"`
	MinAmount    int64   `json:"min_amount"`
	MaxAmount    int64   `json:"max_amount"`
	Rate         float64 `json:"rate"`
	Bonus        float64 `json:"bonus"`
	OncePerUser  bool    `json:"once_per_user"`
	NewUsersOnly bool    `json:"new_users_only"`
}

type TopUpPromotion struct {
	Id       string                `json:"id"`
	Name     string                `json:"name"`
	Enabled  bool                  `json:"enabled"`
	StartsAt int64                 `json:"starts_at"`
	EndsAt   int64                 `json:"ends_at"`
	Offers   []TopUpPromotionOffer `json:"offers"`
}

// topUpPromotionInput reads the numbers as float64 so a fractional amount or
// time is refused with its own message instead of a decode error.
type topUpPromotionInput struct {
	Id       string  `json:"id"`
	Name     string  `json:"name"`
	Enabled  bool    `json:"enabled"`
	StartsAt float64 `json:"starts_at"`
	EndsAt   float64 `json:"ends_at"`
	Offers   []struct {
		Id           string  `json:"id"`
		Kind         string  `json:"kind"`
		MinAmount    float64 `json:"min_amount"`
		MaxAmount    float64 `json:"max_amount"`
		Rate         float64 `json:"rate"`
		Bonus        float64 `json:"bonus"`
		OncePerUser  bool    `json:"once_per_user"`
		NewUsersOnly bool    `json:"new_users_only"`
	} `json:"offers"`
}

var topUpPromotionIdPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// topUpPromotionsCurrent is replaced atomically so request paths read one
// consistent list without locking.
var topUpPromotionsCurrent atomic.Pointer[[]TopUpPromotion]

func init() {
	empty := []TopUpPromotion{}
	topUpPromotionsCurrent.Store(&empty)
}

// LiveAt reports whether the activity runs at now: start inclusive, end
// exclusive, 0 meaning open-ended.
func (p *TopUpPromotion) LiveAt(now int64) bool {
	return p.Enabled && (p.StartsAt == 0 || now >= p.StartsAt) && (p.EndsAt == 0 || now < p.EndsAt)
}

// NormalizeTopUpPromotionsInput turns the list an administrator saves into
// the stored form: missing ids are assigned, every field is emitted.
func NormalizeTopUpPromotionsInput(value string) (string, error) {
	promotions, err := parseTopUpPromotions(value, true, true)
	if err != nil {
		return "", err
	}
	data, err := common.Marshal(promotions)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ValidateTopUpPromotionsOption checks a stored-form value before it is saved,
// including that each bonus converts to wallet quota under the current
// QuotaPerUnit and display type.
func ValidateTopUpPromotionsOption(value string) error {
	_, err := parseTopUpPromotions(value, false, true)
	return err
}

// LoadTopUpPromotions installs a stored value. The bonus quota is not checked
// here: options load in any order, and selection skips an offer whose bonus
// does not convert. An invalid value keeps the previous list in effect.
func LoadTopUpPromotions(value string) {
	promotions, err := parseTopUpPromotions(value, false, false)
	if err != nil {
		common.SysError(common.LogText("stored top-up promotions failed to load, the previous ones stay in effect: %s", err.Error()))
		return
	}
	topUpPromotionsCurrent.Store(&promotions)
}

// LiveTopUpPromotions returns the activities live at now in stored order. The
// result shares the loaded list and must not be modified.
func LiveTopUpPromotions(now int64) []TopUpPromotion {
	all := *topUpPromotionsCurrent.Load()
	var live []TopUpPromotion
	for i := range all {
		if all[i].LiveAt(now) {
			live = append(live, all[i])
		}
	}
	return live
}

func parseTopUpPromotions(value string, assignIds bool, checkBonusQuota bool) ([]TopUpPromotion, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return []TopUpPromotion{}, nil
	}
	notArray := common.NewMessage("Top-up promotions must be a JSON array of promotions")
	if common.GetJsonType(common.RawMessage(value)) != "array" {
		return nil, notArray
	}
	var inputs []topUpPromotionInput
	if err := common.UnmarshalJsonStr(value, &inputs); err != nil {
		return nil, notArray
	}
	if len(inputs) > MaxTopUpPromotions {
		return nil, common.NewMessage("At most {{max}} top-up promotions are allowed", map[string]any{"max": MaxTopUpPromotions})
	}
	seenIds := make(map[string]struct{})
	duplicateIds := common.NewMessage("Promotion and offer ids must be unique")
	promotions := make([]TopUpPromotion, 0, len(inputs))
	for i, input := range inputs {
		params := map[string]any{"index": i + 1}
		id, ok := topUpPromotionId(input.Id, assignIds)
		if !ok {
			return nil, common.NewMessage("Promotion {{index}}: invalid id", params)
		}
		if _, seen := seenIds[id]; seen {
			return nil, duplicateIds
		}
		seenIds[id] = struct{}{}
		name := strings.TrimSpace(input.Name)
		if nameLength := utf8.RuneCountInString(name); nameLength < 1 || nameLength > MaxTopUpPromotionNameLength {
			return nil, common.NewMessage("Promotion {{index}}: the name must be 1 to 64 characters", params)
		}
		startsAt, startOk := topUpPromotionInteger(input.StartsAt, 0, MaxTopUpPromotionTime)
		endsAt, endOk := topUpPromotionInteger(input.EndsAt, 0, MaxTopUpPromotionTime)
		if !startOk || !endOk || (startsAt > 0 && endsAt > 0 && endsAt <= startsAt) {
			return nil, common.NewMessage("Promotion {{index}}: start and end must be valid times, and the end must be later than the start", params)
		}
		if len(input.Offers) < 1 || len(input.Offers) > MaxTopUpPromotionOffers {
			return nil, common.NewMessage("Promotion {{index}} must have 1 to {{max}} offers", map[string]any{"index": i + 1, "max": MaxTopUpPromotionOffers})
		}
		promotion := TopUpPromotion{Id: id, Name: name, Enabled: input.Enabled, StartsAt: startsAt, EndsAt: endsAt, Offers: make([]TopUpPromotionOffer, 0, len(input.Offers))}
		for j, offerInput := range input.Offers {
			offerParams := map[string]any{"index": i + 1, "offer": j + 1}
			offerId, ok := topUpPromotionId(offerInput.Id, assignIds)
			if !ok {
				return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: invalid id", offerParams)
			}
			if _, seen := seenIds[offerId]; seen {
				return nil, duplicateIds
			}
			seenIds[offerId] = struct{}{}
			if offerInput.Kind != TopUpPromotionKindDiscount && offerInput.Kind != TopUpPromotionKindBonus {
				return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: the type must be discount or bonus", offerParams)
			}
			minAmount, ok := topUpPromotionInteger(offerInput.MinAmount, 1, MaxTopUpPromotionAmount)
			if !ok {
				return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: the minimum amount must be an integer from 1 to {{max}}", map[string]any{"index": i + 1, "offer": j + 1, "max": int64(MaxTopUpPromotionAmount)})
			}
			maxAmount, ok := topUpPromotionInteger(offerInput.MaxAmount, 0, MaxTopUpPromotionAmount)
			if !ok || (maxAmount > 0 && maxAmount < minAmount) {
				return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: the maximum amount must be 0 or an integer from the minimum amount to {{max}}", map[string]any{"index": i + 1, "offer": j + 1, "max": int64(MaxTopUpPromotionAmount)})
			}
			offer := TopUpPromotionOffer{
				Id:           offerId,
				Kind:         offerInput.Kind,
				MinAmount:    minAmount,
				MaxAmount:    maxAmount,
				OncePerUser:  offerInput.OncePerUser,
				NewUsersOnly: offerInput.NewUsersOnly,
			}
			if offer.Kind == TopUpPromotionKindDiscount {
				rate := decimal.NewFromFloat(offerInput.Rate)
				if !rate.IsPositive() || rate.GreaterThanOrEqual(decimal.NewFromInt(1)) || !rate.Equal(rate.Round(topUpPromotionRateDecimals)) {
					return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: the discount rate must be greater than 0 and less than 1, with at most 4 decimal places", offerParams)
				}
				offer.Rate = rate.Round(topUpPromotionRateDecimals).InexactFloat64()
			} else {
				bonus := decimal.NewFromFloat(offerInput.Bonus)
				bonusOk := bonus.IsPositive() && bonus.Equal(bonus.Round(topUpPromotionBonusDecimals))
				if bonusOk && checkBonusQuota {
					_, err := topUpPromotionBonusQuota(offerInput.Bonus)
					bonusOk = err == nil
				}
				if !bonusOk {
					return nil, common.NewMessage("Promotion {{index}}, offer {{offer}}: the bonus must be greater than 0 with at most 2 decimal places, and its quota must not exceed {{max}}", map[string]any{"index": i + 1, "offer": j + 1, "max": common.MaxWalletQuota})
				}
				offer.Bonus = bonus.Round(topUpPromotionBonusDecimals).InexactFloat64()
			}
			promotion.Offers = append(promotion.Offers, offer)
		}
		promotions = append(promotions, promotion)
	}
	return promotions, nil
}

// topUpPromotionId returns the id to store, assigning a new one to an empty id
// when assign is set. Ids are 16 lowercase hex characters.
func topUpPromotionId(id string, assign bool) (string, bool) {
	if id == "" && assign {
		id = common.GetUUID()[:16]
	}
	return id, topUpPromotionIdPattern.MatchString(id)
}

// topUpPromotionInteger accepts a whole number within [minValue, maxValue].
// The bounds are far below 2^53, so float64 holds them exactly.
func topUpPromotionInteger(value float64, minValue int64, maxValue int64) (int64, bool) {
	if value != math.Trunc(value) || value < float64(minValue) || value > float64(maxValue) {
		return 0, false
	}
	return int64(value), true
}

// topUpPromotionBonusQuota converts a bonus in top-up amount units to wallet
// quota: × QuotaPerUnit in the currency display types, as is in TOKENS. The
// result must be 1..MaxWalletQuota.
func topUpPromotionBonusQuota(bonus float64) (int, error) {
	quota := decimal.NewFromFloat(bonus)
	if GetQuotaDisplayType() != QuotaDisplayTypeTokens {
		quota = quota.Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	}
	value, err := common.WalletQuotaFromDecimalStrict(quota)
	if err != nil {
		return 0, err
	}
	if value < 1 {
		return 0, common.NewMessage("Invalid top-up quota")
	}
	return value, nil
}

// TopUpPromotionHistory is what a user's successful top-ups say about the
// offers: the once-per-user offers already applied, and whether any top-up
// (amount > 0) succeeded at all.
type TopUpPromotionHistory struct {
	UsedOfferIds       map[string]bool
	HasSuccessfulTopUp bool
}

// OfferStatus is the user's standing for an offer; used wins over not_new.
func (h TopUpPromotionHistory) OfferStatus(offer TopUpPromotionOffer) string {
	if offer.OncePerUser && h.UsedOfferIds[offer.Id] {
		return TopUpPromotionUserStatusUsed
	}
	if offer.NewUsersOnly && h.HasSuccessfulTopUp {
		return TopUpPromotionUserStatusNotNew
	}
	return TopUpPromotionUserStatusAvailable
}

// AppliedTopUpPromotion is the activity offer a top-up gets. Orders store it
// as their promotion snapshot.
type AppliedTopUpPromotion struct {
	ActivityId   string
	ActivityName string
	EndsAt       int64
	Offer        TopUpPromotionOffer
	// RateBp is the discount pay rate in basis points (8000 = 0.8), 0 for a bonus.
	RateBp int
	// BonusQuota is the bonus in wallet quota, 0 for a discount.
	BonusQuota int
}

// TopUpPromotionSelection is the result of selection. Without an applied
// offer, PayRate is today's amount_discount factor.
type TopUpPromotionSelection struct {
	PayRate float64
	Applied *AppliedTopUpPromotion
}

// BonusQuota is the quota added on top of the regular credit.
func (s TopUpPromotionSelection) BonusQuota() int {
	if s.Applied == nil {
		return 0
	}
	return s.Applied.BonusQuota
}

// SelectTopUpPromotion picks the offer worth the most to the user for a
// top-up of amount (as requested, before TOKENS normalization). Ties go to an
// unrestricted offer, then to an activity offer over the permanent discount,
// then to the earlier activity and offer. Values are compared exactly.
func SelectTopUpPromotion(activities []TopUpPromotion, amount int64, provider string, now int64, history TopUpPromotionHistory, amountDiscount map[int]float64) TopUpPromotionSelection {
	legacy := TopUpPromotionSelection{PayRate: 1}
	ds, hasDiscount := amountDiscount[int(amount)]
	if hasDiscount && ds > 0 {
		legacy.PayRate = ds
	}

	one := decimal.NewFromInt(1)
	regular := decimal.NewFromInt(amount)
	var best *AppliedTopUpPromotion
	var bestValue decimal.Decimal
	bestRestricted := false
	for ai := range activities {
		activity := &activities[ai]
		if !activity.LiveAt(now) {
			continue
		}
		for _, offer := range activity.Offers {
			if amount < offer.MinAmount || (offer.MaxAmount > 0 && amount > offer.MaxAmount) {
				continue
			}
			if provider == TopUpPromotionProviderStripe && offer.Kind == TopUpPromotionKindDiscount {
				continue
			}
			if history.OfferStatus(offer) != TopUpPromotionUserStatusAvailable {
				continue
			}
			candidate := AppliedTopUpPromotion{ActivityId: activity.Id, ActivityName: activity.Name, EndsAt: activity.EndsAt, Offer: offer}
			var value decimal.Decimal
			switch offer.Kind {
			case TopUpPromotionKindDiscount:
				rate := decimal.NewFromFloat(offer.Rate)
				value = regular.Mul(one.Sub(rate))
				candidate.RateBp = int(rate.Shift(topUpPromotionRateDecimals).Round(0).IntPart())
			case TopUpPromotionKindBonus:
				bonusQuota, err := topUpPromotionBonusQuota(offer.Bonus)
				if err != nil {
					common.SysError(common.LogText("top-up promotion offer %s skipped: its bonus does not convert to wallet quota: %s", offer.Id, err.Error()))
					continue
				}
				value = decimal.NewFromFloat(offer.Bonus)
				candidate.BonusQuota = bonusQuota
			default:
				continue
			}
			restricted := offer.OncePerUser || offer.NewUsersOnly
			if best == nil || value.GreaterThan(bestValue) || (value.Equal(bestValue) && bestRestricted && !restricted) {
				best = &candidate
				bestValue = value
				bestRestricted = restricted
			}
		}
	}
	if best == nil {
		return legacy
	}
	// The permanent discount is unrestricted and sorts after activity offers.
	if provider != TopUpPromotionProviderStripe && hasDiscount && ds > 0 && ds < 1 {
		permanentValue := regular.Mul(one.Sub(decimal.NewFromFloat(ds)))
		if permanentValue.GreaterThan(bestValue) || (permanentValue.Equal(bestValue) && bestRestricted) {
			return legacy
		}
	}
	selection := TopUpPromotionSelection{PayRate: 1, Applied: best}
	if best.Offer.Kind == TopUpPromotionKindDiscount {
		selection.PayRate = best.Offer.Rate
	}
	return selection
}
