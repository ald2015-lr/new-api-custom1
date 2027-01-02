package model

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
)

type TopUp struct {
	Id     int   `json:"id"`
	UserId int   `json:"user_id" gorm:"index"`
	Amount int64 `json:"amount"`
	// Exact wallet credit agreed at checkout. NULL keeps pre-upgrade orders
	// on their original provider-specific conversion.
	CreditQuota *int `json:"-" gorm:"type:bigint"`
	// Only needed for purchases that the legacy integer Amount cannot represent.
	// This is for display. Settlement always uses CreditQuota for these rows.
	FractionalUnits *float64 `json:"-"`
	Money           float64  `json:"money"`
	// Stripe's Money holds credited units for older fulfillment nodes. Keep
	// the local-currency checkout price separate so they cannot credit it.
	CheckoutMoney   *float64 `json:"-"`
	TradeNo         string   `json:"trade_no" gorm:"unique;type:varchar(255);index"`
	PaymentMethod   string   `json:"payment_method" gorm:"type:varchar(50)"`
	PaymentProvider string   `json:"payment_provider" gorm:"type:varchar(50);default:''"`
	CreateTime      int64    `json:"create_time" gorm:"index"`
	CompleteTime    int64    `json:"complete_time"`
	Status          string   `json:"status"`
	// EpayCheckedAt is when Epay was last asked whether the order is paid,
	// CreateTime before the first question. Epay is not asked about an order
	// that has 0: it was placed before this existed or while the check was
	// turned off, and an administrator may have made up for it by hand.
	EpayCheckedAt int64 `json:"-" gorm:"type:bigint;not null;default:0"`

	// Promotion snapshot taken when the order was created (empty when no
	// activity offer applied). Settlement reads only these columns, so later
	// edits of the activity do not change an order that is paid while it keeps
	// its price; a later payment is settled by LatePaymentTerms. The bonus
	// lives in its own column and never counts as recharge.
	PromotionActivityId   string `json:"promotion_activity_id,omitempty" gorm:"type:varchar(32);not null;default:''"`
	PromotionOfferId      string `json:"promotion_offer_id,omitempty" gorm:"type:varchar(32);not null;default:''"`
	PromotionName         string `json:"promotion_name,omitempty" gorm:"type:varchar(64);not null;default:''"`
	PromotionKind         string `json:"promotion_kind,omitempty" gorm:"type:varchar(16);not null;default:''"`
	PromotionRateBp       int    `json:"promotion_rate_bp,omitempty" gorm:"type:int;not null;default:0"`
	PromotionBonusQuota   int64  `json:"promotion_bonus_quota,omitempty" gorm:"type:bigint;not null;default:0"`
	PromotionOncePerUser  int    `json:"-" gorm:"type:int;not null;default:0"`
	PromotionNewUsersOnly int    `json:"-" gorm:"type:int;not null;default:0"`
	PromotionStatus       string `json:"promotion_status,omitempty" gorm:"type:varchar(32);not null;default:''"`

	// orderedQuota is the credit that was ordered when a late payment bought
	// less (settleTopUpCredit), for the log of the settlement.
	orderedQuota int
}

// Promotion statuses of a top-up order. Failed and expired orders keep
// pending; only a successful order with applied counts as having used its
// offer.
const (
	TopUpPromotionStatusPending         = "pending"
	TopUpPromotionStatusApplied         = "applied"
	TopUpPromotionStatusForfeitedUsed   = "forfeited_used"
	TopUpPromotionStatusForfeitedNotNew = "forfeited_not_new"
	TopUpPromotionStatusForfeitedLate   = "forfeited_late"
)

const (
	PaymentMethodStripe       = "stripe"
	PaymentMethodCreem        = "creem"
	PaymentMethodWaffo        = "waffo"
	PaymentMethodWaffoPancake = "waffo_pancake"
	PaymentMethodBalance      = "balance"
)

const (
	PaymentProviderEpay         = "epay"
	PaymentProviderStripe       = "stripe"
	PaymentProviderCreem        = "creem"
	PaymentProviderWaffo        = "waffo"
	PaymentProviderWaffoPancake = "waffo_pancake"
	PaymentProviderBalance      = "balance"
)

var (
	ErrPaymentMethodMismatch = errors.New("payment method mismatch")
	ErrTopUpNotFound         = errors.New("topup not found")
	ErrTopUpStatusInvalid    = errors.New("topup status invalid")
	ErrPaymentBuyerMismatch  = errors.New("payment buyer mismatch")
	// The quota errors reach the web console, so they carry message keys.
	ErrInvalidTopUpQuota        error = common.NewMessage("Invalid top-up quota")
	ErrTopUpQuotaLimitExceeded  error = common.NewMessage("Top-up quota limit exceeded")
	ErrWalletQuotaLimitExceeded error = common.NewMessage("Wallet quota limit exceeded")
)

// creditedQuota returns the wallet quota a completed order adds. Without a snapshot, Creem orders
// store the product quota in Amount, Stripe orders store the charged amount
// after the group ratio in Money, and the other providers store purchased
// units in Amount.
//
// Orders created before PaymentProvider existed need care. Stripe and Creem
// both used "ref_" trade numbers, and early Creem orders left PaymentMethod
// empty, so a "ref_" order without a native PaymentMethod is ambiguous and
// fails closed. Legacy epay orders ("USR" trade numbers) could carry any
// PaymentMethod, including "stripe" or "creem", so PaymentMethod only selects
// a native provider for "ref_" orders.
func (topUp *TopUp) creditedQuota() (int, error) {
	if topUp.CreditQuota != nil {
		if *topUp.CreditQuota <= 0 || *topUp.CreditQuota > common.MaxWalletQuota {
			return 0, ErrInvalidTopUpQuota
		}
		return *topUp.CreditQuota, nil
	}
	provider := topUp.PaymentProvider
	if provider == "" && strings.HasPrefix(topUp.TradeNo, "ref_") {
		if topUp.PaymentMethod != PaymentMethodCreem && topUp.PaymentMethod != PaymentMethodStripe {
			return 0, ErrInvalidTopUpQuota
		}
		provider = topUp.PaymentMethod
	}

	quotaPerUnit := common.QuotaPerUnit
	quotaPerUnitValid := quotaPerUnit > 0 && !math.IsInf(quotaPerUnit, 0)
	var amount decimal.Decimal
	switch provider {
	case PaymentProviderCreem:
		if topUp.Amount <= 0 {
			return 0, ErrInvalidTopUpQuota
		}
		amount = decimal.NewFromInt(topUp.Amount)
	case PaymentProviderStripe:
		if !quotaPerUnitValid || !(topUp.Money > 0) || math.IsInf(topUp.Money, 0) {
			return 0, ErrInvalidTopUpQuota
		}
		amount = decimal.NewFromFloat(topUp.Money).Mul(decimal.NewFromFloat(quotaPerUnit))
	default:
		if !quotaPerUnitValid || topUp.Amount <= 0 {
			return 0, ErrInvalidTopUpQuota
		}
		amount = decimal.NewFromInt(topUp.Amount).Mul(decimal.NewFromFloat(quotaPerUnit))
	}

	quota, err := common.WalletQuotaFromDecimalStrict(amount)
	if err != nil || quota <= 0 {
		return 0, ErrInvalidTopUpQuota
	}
	return quota, nil
}

// PaymentAmount returns the price at checkout, before any Stripe promotion codes.
func (topUp *TopUp) PaymentAmount() float64 {
	if topUp.CheckoutMoney != nil {
		return *topUp.CheckoutMoney
	}
	return topUp.Money
}

func (topUp *TopUp) Insert() error {
	var err error
	err = DB.Create(topUp).Error
	return err
}

func topUpQuotaMaxCurrent(creditedQuota int) (int, error) {
	if creditedQuota <= 0 || creditedQuota > common.MaxWalletQuota {
		return 0, ErrInvalidTopUpQuota
	}
	return common.MaxWalletQuota - creditedQuota, nil
}

// ValidateTopUpQuotaCapacity performs the user-facing pre-payment check. The
// settlement path repeats the same invariant with an atomic conditional
// update, because the wallet balance can change after checkout creation.
func ValidateTopUpQuotaCapacity(userId int, creditedQuota int) error {
	maxCurrentQuota, err := topUpQuotaMaxCurrent(creditedQuota)
	if err != nil {
		return err
	}

	var user User
	if err := DB.Select("quota").Where("id = ?", userId).First(&user).Error; err != nil {
		return err
	}
	if user.Quota > maxCurrentQuota {
		return ErrTopUpQuotaLimitExceeded
	}
	return nil
}

// creditTopUpQuota atomically enforces the wallet ceiling while adding quota.
// Keeping the predicate and increment in one UPDATE prevents two
// concurrent callbacks from both passing a separate read/check.
func creditTopUpQuota(tx *gorm.DB, userId int, creditedQuota int, updates map[string]any) error {
	maxCurrentQuota, err := topUpQuotaMaxCurrent(creditedQuota)
	if err != nil {
		return err
	}

	updateFields := make(map[string]any, len(updates)+1)
	maps.Copy(updateFields, updates)
	updateFields["quota"] = gorm.Expr("quota + ?", creditedQuota)

	result := tx.Model(&User{}).
		Where("id = ? AND quota <= ?", userId, maxCurrentQuota).
		Updates(updateFields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}

	var count int64
	if err := tx.Model(&User{}).Where("id = ?", userId).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return ErrTopUpQuotaLimitExceeded
}

// creditTopUpOrder credits a settled top-up order's quota and records the
// inviter's commission on it. The commission counts what the order credits
// without the bonus of a promotion, like the cumulative recharge.
func creditTopUpOrder(tx *gorm.DB, topUp *TopUp, creditedQuota int, updates map[string]any) error {
	if err := creditTopUpQuota(tx, topUp.UserId, creditedQuota, updates); err != nil {
		return err
	}
	baseQuota := int64(creditedQuota)
	if topUp.PromotionKind == operation_setting.TopUpPromotionKindBonus && topUp.PromotionStatus == TopUpPromotionStatusApplied {
		baseQuota -= topUp.PromotionBonusQuota
	}
	return recordInviteCommissionTx(tx, topUp.UserId, InviteCommissionRefTopUp, topUp.Id, baseQuota)
}

// SetPromotion snapshots the applied activity offer onto a new order, with
// promotion_status pending until the order settles. A nil offer leaves the
// order without a promotion.
func (topUp *TopUp) SetPromotion(applied *operation_setting.AppliedTopUpPromotion) {
	if applied == nil {
		return
	}
	topUp.PromotionActivityId = applied.ActivityId
	topUp.PromotionOfferId = applied.Offer.Id
	topUp.PromotionName = applied.ActivityName
	topUp.PromotionKind = applied.Offer.Kind
	topUp.PromotionRateBp = applied.RateBp
	topUp.PromotionBonusQuota = int64(applied.BonusQuota)
	topUp.PromotionOncePerUser = 0
	if applied.Offer.OncePerUser {
		topUp.PromotionOncePerUser = 1
	}
	topUp.PromotionNewUsersOnly = 0
	if applied.Offer.NewUsersOnly {
		topUp.PromotionNewUsersOnly = 1
	}
	topUp.PromotionStatus = TopUpPromotionStatusPending
}

// GetTopUpPromotionHistory reads what the user's successful top-ups say about
// the offers: the offers applied on them, and whether any top-up succeeded
// (subscription mirrors carry amount 0 and no credit_quota, and do not count).
// A database error is logged and returned as a console message.
func GetTopUpPromotionHistory(userId int) (operation_setting.TopUpPromotionHistory, error) {
	history := operation_setting.TopUpPromotionHistory{UsedOfferIds: map[string]bool{}}
	var offerIds []string
	err := DB.Model(&TopUp{}).
		Where("user_id = ? AND status = ? AND promotion_status = ?", userId, common.TopUpStatusSuccess, TopUpPromotionStatusApplied).
		Pluck("promotion_offer_id", &offerIds).Error
	var topUpIds []int
	if err == nil {
		err = DB.Model(&TopUp{}).
			Where("user_id = ? AND status = ? AND (amount > 0 OR credit_quota > 0)", userId, common.TopUpStatusSuccess).
			Limit(1).Pluck("id", &topUpIds).Error
	}
	if err != nil {
		common.SysError(common.LogText("failed to read the top-up promotion history of user %d: %s", userId, err.Error()))
		return history, common.NewMessage("Failed to check top-up promotions")
	}
	for _, offerId := range offerIds {
		history.UsedOfferIds[offerId] = true
	}
	history.HasSuccessfulTopUp = len(topUpIds) > 0
	return history, nil
}

// LatePaymentTerms settle a top-up order that is paid after it stopped keeping
// the price it was placed at. Prices are in the currency it was paid in.
type LatePaymentTerms struct {
	// Price is what the same order costs now without an offer of its own. At 0
	// it cannot be told, and only the bonus is settled anew.
	Price decimal.Decimal
	// OfferPrice is what it costs with its own offer, 0 once that ended or
	// something else is worth more.
	OfferPrice decimal.Decimal
	// OfferRateBp is the pay rate of its own discount now.
	OfferRateBp int
	// BonusQuota is what its own bonus still adds to the whole order, 0 once it
	// ended.
	BonusQuota int64
	// FixedFee is the part of the prices that does not grow with the purchase.
	FixedFee decimal.Decimal
	// Rounding is the smallest amount of the currency.
	Rounding decimal.Decimal
}

func (late *LatePaymentTerms) price(offerApplied bool) decimal.Decimal {
	if offerApplied && late.OfferPrice.IsPositive() {
		return late.OfferPrice
	}
	return late.Price
}

// credit returns what the order gets: all of credited, or the part of the
// ordered quota that the money buys now when credited costs more than was paid.
// The bonus shrinks with the purchase.
func (late *LatePaymentTerms) credit(topUp *TopUp, ordered, credited int, offerApplied bool) (bought int, bonus int64, err error) {
	if offerApplied {
		bonus = late.BonusQuota
	}
	paid, price := decimal.NewFromFloat(topUp.PaymentAmount()), late.price(offerApplied)
	if !paid.IsPositive() || !price.IsPositive() {
		return credited, bonus, nil
	}
	if paid.GreaterThan(late.FixedFee) && price.GreaterThan(late.FixedFee) {
		paid, price = paid.Sub(late.FixedFee), price.Sub(late.FixedFee)
	}
	whole := decimal.NewFromInt(int64(ordered))
	costs := price.Mul(decimal.NewFromInt(int64(credited))).Div(whole)
	if costs.Sub(paid).LessThanOrEqual(late.Rounding) {
		return credited, bonus, nil
	}
	bought, err = common.WalletQuotaFromDecimalStrict(whole.Mul(paid).Div(price).Floor())
	if err != nil {
		return 0, 0, ErrInvalidTopUpQuota
	}
	bought = max(bought, 1)
	return bought, decimal.NewFromInt(bonus).Mul(decimal.NewFromInt(int64(bought))).Div(whole).IntPart(), nil
}

// settleTopUpCredit returns the quota a paid order gets and records on topUp
// how it came about. An order that buys less than was ordered stores what was
// bought, so everything that adds up top-ups counts that.
func settleTopUpCredit(tx *gorm.DB, topUp *TopUp, late *LatePaymentTerms) (int, error) {
	baseQuota, err := topUp.creditedQuota()
	if err != nil {
		return 0, err
	}
	credited, err := settleTopUpPromotion(tx, topUp, baseQuota)
	if err != nil || late == nil {
		return credited, err
	}

	applied := topUp.PromotionStatus == TopUpPromotionStatusApplied
	isBonus := topUp.PromotionKind == operation_setting.TopUpPromotionKindBonus
	if applied && isBonus {
		credited -= int(topUp.PromotionBonusQuota)
	}
	bought, bonus, err := late.credit(topUp, baseQuota, credited, applied)
	if err != nil {
		return 0, err
	}
	switch {
	case !applied:
	case isBonus && late.BonusQuota > 0:
		topUp.PromotionBonusQuota = bonus
	case !isBonus && bought == credited: // it costs no more without the offer
	case !isBonus && late.OfferPrice.IsPositive():
		topUp.PromotionRateBp = late.OfferRateBp
	default:
		topUp.PromotionStatus = TopUpPromotionStatusForfeitedLate
	}
	if bought < credited {
		topUp.orderedQuota = baseQuota
		topUp.storeCredit(bought, decimal.NewFromInt(int64(baseQuota)))
		common.SysLog(common.LogText("top-up order paid late, credited at the current price trade_no=%s user_id=%d ordered_quota=%d credited_quota=%d paid=%.2f price_now=%s", topUp.TradeNo, topUp.UserId, baseQuota, bought, topUp.PaymentAmount(), late.price(applied).StringFixed(2)))
	}
	return bought + int(bonus), nil
}

// storeCredit makes the order one of quota instead of the ordered quota. Units
// that are no longer whole are stored like those of a token purchase.
func (topUp *TopUp) storeCredit(quota int, ordered decimal.Decimal) {
	share := func(units decimal.Decimal) decimal.Decimal {
		return units.Mul(decimal.NewFromInt(int64(quota))).Div(ordered)
	}
	units := decimal.NewFromInt(topUp.Amount)
	if topUp.Amount == 0 && topUp.FractionalUnits != nil {
		units = decimal.NewFromFloat(*topUp.FractionalUnits)
	}
	units = share(units)
	topUp.Amount, topUp.FractionalUnits = 0, nil
	if units.IsInteger() {
		topUp.Amount = units.IntPart()
	} else {
		topUp.FractionalUnits = new(units.InexactFloat64())
	}
	topUp.CreditQuota = &quota
	if topUp.PaymentProvider == PaymentProviderStripe {
		// The units credited; what was paid is in CheckoutMoney.
		topUp.Money = share(decimal.NewFromFloat(topUp.Money)).InexactFloat64()
	}
}

// settleTopUpPromotion decides, in the settlement transaction that already
// holds the order row lock, whether the order's promotion snapshot applies,
// records the outcome on topUp and returns the quota to credit. baseQuota is
// the path's regular credit. An order without a promotion credits baseQuota
// and takes no further lock.
//
// Otherwise the user's row is locked before any plain read, so the usage
// check sees every promotion settlement of the user that held the lock
// before: a once-per-user offer already applied on another order, or (for a
// new-users-only offer) another successful top-up, forfeits the offer. A
// forfeited bonus credits the base; a forfeited discount credits what the
// money paid buys at the regular price.
func settleTopUpPromotion(tx *gorm.DB, topUp *TopUp, baseQuota int) (int, error) {
	if topUp.PromotionKind == "" {
		return baseQuota, nil
	}
	isDiscount := topUp.PromotionKind == operation_setting.TopUpPromotionKindDiscount
	switch {
	case isDiscount && topUp.PromotionRateBp >= 1 && topUp.PromotionRateBp <= 9999:
	case topUp.PromotionKind == operation_setting.TopUpPromotionKindBonus && topUp.PromotionBonusQuota >= 1 && topUp.PromotionBonusQuota <= common.MaxWalletQuota:
	default:
		return 0, ErrInvalidTopUpQuota
	}
	if err := lockForUpdate(tx).Select("id").Where("id = ?", topUp.UserId).Take(&User{}).Error; err != nil {
		return 0, err
	}
	status := TopUpPromotionStatusApplied
	if topUp.PromotionOncePerUser == 1 {
		var used int64
		if err := tx.Model(&TopUp{}).
			Where("user_id = ? AND id <> ? AND status = ? AND promotion_offer_id = ? AND promotion_status = ?",
				topUp.UserId, topUp.Id, common.TopUpStatusSuccess, topUp.PromotionOfferId, TopUpPromotionStatusApplied).
			Count(&used).Error; err != nil {
			return 0, err
		}
		if used > 0 {
			status = TopUpPromotionStatusForfeitedUsed
		}
	}
	if status == TopUpPromotionStatusApplied && topUp.PromotionNewUsersOnly == 1 {
		var earlier int64
		if err := tx.Model(&TopUp{}).
			Where("user_id = ? AND id <> ? AND status = ? AND (amount > 0 OR credit_quota > 0)", topUp.UserId, topUp.Id, common.TopUpStatusSuccess).
			Count(&earlier).Error; err != nil {
			return 0, err
		}
		if earlier > 0 {
			status = TopUpPromotionStatusForfeitedNotNew
		}
	}
	topUp.PromotionStatus = status
	switch {
	case !isDiscount && status == TopUpPromotionStatusApplied:
		// Both parts are at most MaxWalletQuota; creditTopUpQuota rejects a
		// total above it.
		return baseQuota + int(topUp.PromotionBonusQuota), nil
	case isDiscount && status != TopUpPromotionStatusApplied:
		paidFor, err := common.WalletQuotaFromDecimalStrict(
			decimal.NewFromInt(int64(baseQuota)).Mul(decimal.NewFromInt(int64(topUp.PromotionRateBp))).Div(decimal.NewFromInt(10000)).Floor(),
		)
		if err != nil {
			return 0, ErrInvalidTopUpQuota
		}
		return max(paidFor, 1), nil
	}
	return baseQuota, nil
}

// topUpSuccessLogContent returns the content parts of a settled order's
// success log: the path's own message, what a late payment bought, then the
// promotion outcome when the order carried one. It also writes the promotion outcome to the server log.
func topUpSuccessLogContent(topUp *TopUp, message *common.Message) []*common.Message {
	content := []*common.Message{message}
	if topUp.orderedQuota > 0 {
		content = append(content, common.NewMessage("The price went up before this order was paid, so the payment was credited at the price at payment: {{ordered}} ordered, {{credited}} credited", map[string]any{
			"ordered": logger.FormatQuota(topUp.orderedQuota), "credited": logger.FormatQuota(*topUp.CreditQuota),
		}))
	}
	if topUp.PromotionKind == "" {
		return content
	}
	isDiscount := topUp.PromotionKind == operation_setting.TopUpPromotionKindDiscount
	params := map[string]any{"name": topUp.PromotionName}
	var outcome *common.Message
	switch topUp.PromotionStatus {
	case TopUpPromotionStatusApplied:
		common.SysLog(common.LogText("top-up promotion applied trade_no=%s user_id=%d offer_id=%s kind=%s bonus_quota=%d", topUp.TradeNo, topUp.UserId, topUp.PromotionOfferId, topUp.PromotionKind, topUp.PromotionBonusQuota))
		if isDiscount {
			params["percent"] = decimal.New(int64(10000-topUp.PromotionRateBp), -2).String()
			params["tenths"] = decimal.New(int64(topUp.PromotionRateBp), -3).String()
			outcome = common.NewMessage("Promotion {{name}}: {{percent}}% off", params)
		} else {
			params["bonus"] = logger.FormatQuota(int(topUp.PromotionBonusQuota))
			outcome = common.NewMessage("Promotion {{name}}: includes a bonus of {{bonus}}", params)
		}
	case TopUpPromotionStatusForfeitedUsed, TopUpPromotionStatusForfeitedNotNew, TopUpPromotionStatusForfeitedLate:
		common.SysLog(common.LogText("top-up promotion not applied trade_no=%s user_id=%d offer_id=%s reason=%s", topUp.TradeNo, topUp.UserId, topUp.PromotionOfferId, topUp.PromotionStatus))
		switch {
		case topUp.PromotionStatus == TopUpPromotionStatusForfeitedLate:
			outcome = common.NewMessage("Promotion {{name}} not applied: the order was paid after the offer had changed or ended", params)
		case topUp.PromotionStatus == TopUpPromotionStatusForfeitedUsed && isDiscount:
			outcome = common.NewMessage("Promotion {{name}} not applied: this offer was already used, so the payment was credited at the regular price", params)
		case topUp.PromotionStatus == TopUpPromotionStatusForfeitedUsed:
			outcome = common.NewMessage("Promotion {{name}} not applied: this offer was already used, so no bonus was added", params)
		case isDiscount:
			outcome = common.NewMessage("Promotion {{name}} not applied: the account already had a successful top-up, so the payment was credited at the regular price", params)
		default:
			outcome = common.NewMessage("Promotion {{name}} not applied: the account already had a successful top-up, so no bonus was added", params)
		}
	default:
		return content
	}
	return append(content, outcome)
}

func (topUp *TopUp) Update() error {
	var err error
	err = DB.Save(topUp).Error
	return err
}

func GetTopUpById(id int) *TopUp {
	var topUp *TopUp
	var err error
	err = DB.Where("id = ?", id).First(&topUp).Error
	if err != nil {
		return nil
	}
	return topUp
}

// GetTopUpByTradeNo returns ErrTopUpNotFound only when there is no such order;
// a database that did not answer is another error.
func GetTopUpByTradeNo(tradeNo string) (*TopUp, error) {
	topUp := &TopUp{}
	if err := DB.Where("trade_no = ?", tradeNo).First(topUp).Error; err != nil {
		return nil, topUpReadError(err)
	}
	return topUp, nil
}

func topUpReadError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrTopUpNotFound
	}
	return err
}

// PaymentOrderRefused reports whether err is about the order itself, so that
// the same callback would end the same way again: it does not exist here,
// belongs to another gateway or was closed, or its user, plan or amount does
// not allow the credit. After any other error, such as a database that did not
// answer, the gateway has to send the callback again.
func PaymentOrderRefused(err error) bool {
	if IsDatabaseFailure(err) {
		return false // whatever it has to say to the web console
	}
	for _, refusal := range []error{
		ErrTopUpNotFound, ErrTopUpStatusInvalid, ErrPaymentMethodMismatch, ErrPaymentBuyerMismatch,
		ErrSubscriptionOrderNotFound, ErrSubscriptionOrderStatusInvalid, gorm.ErrRecordNotFound,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	var message *common.Message
	return errors.As(err, &message)
}

// FindSubscriptionOrder returns ErrSubscriptionOrderNotFound only when there is
// no such order.
func FindSubscriptionOrder(tradeNo string) (*SubscriptionOrder, error) {
	order := &SubscriptionOrder{}
	err := DB.Where("trade_no = ?", tradeNo).First(order).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrSubscriptionOrderNotFound
	}
	if err != nil {
		return nil, err
	}
	return order, nil
}

// settleTopUpOrder runs the transaction that settles the order it reads into
// topUp. When the COMMIT got no answer, the stored order decides: it was
// pending under our row lock, so if it is successful now it has been credited,
// and only once.
func settleTopUpOrder(topUp *TopUp, settle func(tx *gorm.DB) error) error {
	err := transact(settle)
	if !IsWriteResultUnknown(err) {
		return err
	}
	var stored TopUp
	if readErr := DB.Select("status").Where("id = ?", topUp.Id).Take(&stored).Error; readErr != nil || stored.Status != common.TopUpStatusSuccess {
		return err
	}
	return nil
}

// RecordTopUpConfirmed is called when the buyer agreed to a payment of Stripe
// that arrives days later, with the terms of that moment. It stores the time
// only when the order already buys less then. Without it the order keeps its
// price, whatever changes until the money arrives.
func RecordTopUpConfirmed(tradeNo string, at int64, late *LatePaymentTerms) error {
	if late == nil {
		return nil
	}
	topUp, err := GetTopUpByTradeNo(tradeNo)
	if err != nil {
		return err
	}
	ordered, err := topUp.creditedQuota()
	if err != nil {
		return nil // the settlement reports it
	}
	bought, bonus, err := late.credit(topUp, ordered, ordered, topUp.PromotionKind != "")
	if err == nil && bought == ordered && bonus == topUp.PromotionBonusQuota {
		return nil
	}
	return DB.Model(&TopUp{}).
		Where("trade_no = ? AND payment_provider = ? AND status = ? AND complete_time = 0", tradeNo, PaymentProviderStripe, common.TopUpStatusPending).
		Update("complete_time", at).Error
}

func UpdatePendingTopUpStatus(tradeNo string, expectedPaymentProvider string, targetStatus string) error {
	if tradeNo == "" {
		return errors.New("payment order number not provided")
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	return transact(func(tx *gorm.DB) error {
		topUp := &TopUp{}
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			return topUpReadError(err)
		}
		if expectedPaymentProvider != "" && topUp.PaymentProvider != expectedPaymentProvider {
			return ErrPaymentMethodMismatch
		}
		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		topUp.Status = targetStatus
		return tx.Save(topUp).Error
	})
}

// RechargeEpay 原子完成易支付订单：订单行锁、状态校验、成功更新与用户额度增加
// 在同一个事务内完成，因此同一订单的并发/重复回调（包括多实例部署下）最多充值一次。
// alreadyDone=true 表示订单此前已完成，本次为幂等重复回调。
// 进程内的 LockOrder 只是优化，正确性由本函数的数据库行锁保证。
// late 不为 nil 时订单已过价格保留时间，按付款时的价格到账。
func RechargeEpay(tradeNo string, actualPaymentMethod string, callerIp string, late *LatePaymentTerms) (alreadyDone bool, err error) {
	if tradeNo == "" {
		return false, errors.New("payment order number not provided")
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	var quotaToAdd int
	topUp := &TopUp{}
	err = settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			return topUpReadError(err)
		}
		if topUp.PaymentProvider != PaymentProviderEpay {
			return ErrPaymentMethodMismatch
		}
		if topUp.Status == common.TopUpStatusSuccess {
			alreadyDone = true
			return nil
		}
		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}
		if actualPaymentMethod != "" && topUp.PaymentMethod != actualPaymentMethod {
			topUp.PaymentMethod = actualPaymentMethod
		}
		var creditErr error
		quotaToAdd, creditErr = settleTopUpCredit(tx, topUp, late)
		if creditErr != nil {
			return creditErr
		}
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}
		return creditTopUpOrder(tx, topUp, quotaToAdd, nil)
	})
	if err != nil {
		if !errors.Is(err, ErrTopUpNotFound) && !errors.Is(err, ErrPaymentMethodMismatch) && !errors.Is(err, ErrTopUpStatusInvalid) {
			common.SysError(common.LogText("epay topup failed: %s", err.Error()))
		}
		return false, err
	}
	if alreadyDone {
		return true, nil
	}
	syncCreditUserQuotaCache(topUp.UserId, quotaToAdd, common.LogText("epay topup"))

	common.SysLog(common.LogText("Epay top-up succeeded trade_no=%s user_id=%d quota_to_add=%d money=%.2f", topUp.TradeNo, topUp.UserId, quotaToAdd, topUp.Money))
	RecordTopupLog(topUp.UserId, topUpSuccessLogContent(topUp, common.NewMessage("Online top-up succeeded, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{"quota": logger.FormatQuota(quotaToAdd), "amount": fmt.Sprintf("%f", topUp.Money)})), callerIp, topUp.PaymentMethod, PaymentProviderEpay)
	return false, nil
}

const (
	// A notification that arrives takes a few seconds, so Epay is asked about
	// an order only after epayCheckAfter.
	epayCheckAfter = 30
	// epayCheckFor is how long an unpaid order is asked about.
	epayCheckFor = 3 * 24 * 60 * 60
)

// UnpaidEpayOrder is a top-up or subscription order that Epay has not reported
// as paid.
type UnpaidEpayOrder struct {
	Id             int
	TradeNo        string
	Money          float64
	CreateTime     int64
	IsSubscription bool `gorm:"-"`
}

func (order *UnpaidEpayOrder) table() any {
	if order.IsSubscription {
		return &SubscriptionOrder{}
	}
	return &TopUp{}
}

// UnpaidEpayOrders returns the unpaid orders that Epay is to be asked about at
// now, the newest first, at most limit of each kind. The time between two
// questions grows with the age of the order: half of what it was at the last
// one, at least epayCheckAfter.
func UnpaidEpayOrders(now int64, limit int) ([]UnpaidEpayOrder, error) {
	var due []UnpaidEpayOrder
	for _, isSubscription := range []bool{false, true} {
		var orders []UnpaidEpayOrder
		err := DB.Model((&UnpaidEpayOrder{IsSubscription: isSubscription}).table()).
			Select("id", "trade_no", "money", "create_time").
			Where("create_time > ? AND create_time <= ?", now-epayCheckFor, now-epayCheckAfter).
			Where("payment_provider = ? AND status = ?", PaymentProviderEpay, common.TopUpStatusPending).
			Where("epay_checked_at > 0 AND epay_checked_at <= ? AND epay_checked_at - create_time <= 2 * (? - epay_checked_at)", now-epayCheckAfter, now).
			Order("create_time DESC, id DESC").Limit(limit).Find(&orders).Error // by the index, also when nothing is due
		if err != nil {
			return nil, err
		}
		for i := range orders {
			orders[i].IsSubscription = isSubscription
		}
		due = append(due, orders...)
	}
	return due, nil
}

// SetEpayChecked stores that Epay answered about the order at now.
func (order *UnpaidEpayOrder) SetEpayChecked(now int64) error {
	return DB.Model(order.table()).Where("id = ?", order.Id).Update("epay_checked_at", now).Error
}

func Recharge(referenceId string, customerId string, callerIp string, late *LatePaymentTerms) (err error) {
	if referenceId == "" {
		return errors.New("payment order number not provided")
	}

	var quota int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", referenceId).First(topUp).Error
		if err != nil {
			return topUpReadError(err)
		}

		if topUp.PaymentProvider != PaymentProviderStripe {
			return ErrPaymentMethodMismatch
		}

		// Stripe can retry a successful checkout if its acknowledgement was lost.
		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}
		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		quota, err = settleTopUpCredit(tx, topUp, late)
		if err != nil {
			return err
		}

		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		err = tx.Save(topUp).Error
		if err != nil {
			return err
		}

		return creditTopUpOrder(tx, topUp, quota, map[string]any{
			"stripe_customer": customerId,
		})
	})

	if err != nil {
		return err
	}
	if quota == 0 {
		// Already fulfilled. Do not repeat the cache credit or the audit log.
		return nil
	}
	syncCreditUserQuotaCache(topUp.UserId, quota, common.LogText("stripe topup"))

	paid := float64(topUp.Amount)
	if topUp.CheckoutMoney != nil {
		paid = *topUp.CheckoutMoney
	}
	RecordTopupLog(topUp.UserId, topUpSuccessLogContent(topUp, common.NewMessage("Online top-up succeeded, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{
		"quota": logger.FormatQuota(quota), "amount": paid,
	})), callerIp, topUp.PaymentMethod, PaymentMethodStripe)

	return nil
}

// topUpQueryWindowSeconds 限制充值记录查询的时间窗口（秒）。
const topUpQueryWindowSeconds int64 = 30 * 24 * 60 * 60

// topUpQueryCutoff 返回允许查询的最早 create_time（秒级 Unix 时间戳）。
func topUpQueryCutoff() int64 {
	return common.GetTimestamp() - topUpQueryWindowSeconds
}

func GetUserTopUps(userId int, pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	cutoff := topUpQueryCutoff()

	// Get total count
	err = DB.Model(&TopUp{}).Where("user_id = ? AND create_time >= ?", userId, cutoff).Count(&total).Error
	if err != nil {
		return nil, 0, err
	}

	// Get paginated topups
	err = DB.Where("user_id = ? AND create_time >= ?", userId, cutoff).Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error
	if err != nil {
		return nil, 0, err
	}

	return topups, total, nil
}

// GetAllTopUps 获取全平台的充值记录（管理员使用，不限制时间窗口）
func GetAllTopUps(pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	if err = DB.Model(&TopUp{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	if err = DB.Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		return nil, 0, err
	}

	return topups, total, nil
}

// searchTopUpCountHardLimit 搜索充值记录时 COUNT 的安全上限，
// 防止对超大表执行无界 COUNT 触发 DoS。
const searchTopUpCountHardLimit = 10000

// SearchUserTopUps 按订单号搜索某用户的充值记录
func SearchUserTopUps(userId int, keyword string, pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	query := DB.Model(&TopUp{}).Where("user_id = ? AND create_time >= ?", userId, topUpQueryCutoff())
	if keyword != "" {
		pattern, perr := sanitizeLikePattern(keyword)
		if perr != nil {
			return nil, 0, perr
		}
		query = query.Where("trade_no LIKE ? ESCAPE '!'", pattern)
	}

	if err = query.Limit(searchTopUpCountHardLimit).Count(&total).Error; err != nil {
		common.SysError(common.LogText("failed to count search topups: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to search top-up records")
	}

	if err = query.Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		common.SysError(common.LogText("failed to search topups: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to search top-up records")
	}
	return topups, total, nil
}

// SearchAllTopUps 按订单号搜索全平台充值记录（管理员使用，不限制时间窗口）
func SearchAllTopUps(keyword string, pageInfo *common.PageInfo) (topups []*TopUp, total int64, err error) {
	query := DB.Model(&TopUp{})
	if keyword != "" {
		pattern, perr := sanitizeLikePattern(keyword)
		if perr != nil {
			return nil, 0, perr
		}
		query = query.Where("trade_no LIKE ? ESCAPE '!'", pattern)
	}

	if err = query.Limit(searchTopUpCountHardLimit).Count(&total).Error; err != nil {
		common.SysError(common.LogText("failed to count search topups: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to search top-up records")
	}

	if err = query.Order("id desc").Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Find(&topups).Error; err != nil {
		common.SysError(common.LogText("failed to search topups: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to search top-up records")
	}
	return topups, total, nil
}

// ManualCompleteTopUp 管理员手动完成订单并给用户充值
func ManualCompleteTopUp(tradeNo string, callerIp string) error {
	if tradeNo == "" {
		return common.NewMessage("Order number not provided")
	}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	var userId int
	var quotaToAdd int
	var payMoney float64
	var paymentMethod string
	topUp := &TopUp{}

	err := settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		// 行级锁，避免并发补单
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return common.NewMessage("Top-up order does not exist")
			}
			return err
		}

		// 幂等处理：已成功直接返回
		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}

		if topUp.Status != common.TopUpStatusPending {
			return common.NewMessage("Order is not pending payment and cannot be completed")
		}

		// 与各支付渠道回调共用同一额度换算，避免补单与回调入账不一致
		// The order keeps its price: nobody knows when it was paid, and the
		// administrator sees what it credits.
		var creditErr error
		quotaToAdd, creditErr = settleTopUpCredit(tx, topUp, nil)
		if creditErr != nil {
			return creditErr
		}

		// 标记完成
		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		// 增加用户额度（立即写库，保持一致性）
		if err := creditTopUpOrder(tx, topUp, quotaToAdd, nil); err != nil {
			return err
		}

		userId = topUp.UserId
		payMoney = topUp.PaymentAmount()
		paymentMethod = topUp.PaymentMethod
		return nil
	})

	if err != nil {
		return err
	}

	// 订单此前已完成（幂等返回）时没有新入账，不记日志
	if userId == 0 {
		return nil
	}
	// 事务外记录日志，避免阻塞
	syncCreditUserQuotaCache(userId, quotaToAdd, common.LogText("manual topup"))
	RecordTopupLog(userId, topUpSuccessLogContent(topUp, common.NewMessage("Administrator completed the order, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{"quota": logger.FormatQuota(quotaToAdd), "amount": fmt.Sprintf("%f", payMoney)})), callerIp, paymentMethod, "admin")
	return nil
}
func RechargeCreem(referenceId string, customerEmail string, customerName string, callerIp string) (err error) {
	if referenceId == "" {
		return errors.New("payment order number not provided")
	}

	var quota int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", referenceId).First(topUp).Error
		if err != nil {
			return topUpReadError(err)
		}

		if topUp.PaymentProvider != PaymentProviderCreem {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status == common.TopUpStatusSuccess {
			return nil // 幂等：已成功直接返回
		}

		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		err = tx.Save(topUp).Error
		if err != nil {
			return err
		}

		quota, err = topUp.creditedQuota()
		if err != nil {
			return err
		}

		// 构建更新字段，优先使用邮箱，如果邮箱为空则使用用户名
		updateFields := map[string]any{}

		// 如果有客户邮箱，尝试更新用户邮箱（仅当用户邮箱为空时）
		if customerEmail != "" {
			// 先检查用户当前邮箱是否为空
			var user User
			err = tx.Where("id = ?", topUp.UserId).First(&user).Error
			if err != nil {
				return err
			}

			// 如果用户邮箱为空，则更新为支付时使用的邮箱
			if user.Email == "" {
				updateFields["email"] = customerEmail
			}
		}

		return creditTopUpOrder(tx, topUp, quota, updateFields)
	})

	if err != nil {
		common.SysError(common.LogText("creem topup failed: %s", err.Error()))
		return err
	}
	if quota == 0 {
		return nil // an earlier callback credited the order
	}
	syncCreditUserQuotaCache(topUp.UserId, quota, common.LogText("creem topup"))

	RecordTopupLog(topUp.UserId, []*common.Message{common.NewMessage("{{provider}} top-up succeeded, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{"provider": "Creem", "quota": quota, "amount": fmt.Sprintf("%.2f", topUp.Money)})}, callerIp, topUp.PaymentMethod, PaymentMethodCreem)

	return nil
}

func RechargeWaffo(tradeNo string, callerIp string, late *LatePaymentTerms) (err error) {
	if tradeNo == "" {
		return errors.New("payment order number not provided")
	}

	var quotaToAdd int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error
		if err != nil {
			return topUpReadError(err)
		}

		if topUp.PaymentProvider != PaymentProviderWaffo {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status == common.TopUpStatusSuccess {
			return nil // 幂等：已成功直接返回
		}

		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		quotaToAdd, err = settleTopUpCredit(tx, topUp, late)
		if err != nil {
			return err
		}

		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		return creditTopUpOrder(tx, topUp, quotaToAdd, nil)
	})

	if err != nil {
		common.SysError(common.LogText("waffo topup failed: %s", err.Error()))
		return err
	}
	syncCreditUserQuotaCache(topUp.UserId, quotaToAdd, common.LogText("waffo topup"))

	if quotaToAdd > 0 {
		RecordTopupLog(topUp.UserId, topUpSuccessLogContent(topUp, common.NewMessage("{{provider}} top-up succeeded, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{"provider": "Waffo", "quota": logger.FormatQuota(quotaToAdd), "amount": fmt.Sprintf("%.2f", topUp.Money)})), callerIp, topUp.PaymentMethod, PaymentMethodWaffo)
	}

	return nil
}

func RechargeWaffoPancake(tradeNo string, late *LatePaymentTerms) (err error) {
	if tradeNo == "" {
		return errors.New("payment order number not provided")
	}

	var quotaToAdd int
	topUp := &TopUp{}

	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}

	err = settleTopUpOrder(topUp, func(tx *gorm.DB) error {
		err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(topUp).Error
		if err != nil {
			return topUpReadError(err)
		}

		if topUp.PaymentProvider != PaymentProviderWaffoPancake {
			return ErrPaymentMethodMismatch
		}

		if topUp.Status == common.TopUpStatusSuccess {
			return nil
		}

		if topUp.Status != common.TopUpStatusPending {
			return ErrTopUpStatusInvalid
		}

		quotaToAdd, err = settleTopUpCredit(tx, topUp, late)
		if err != nil {
			return err
		}

		topUp.CompleteTime = common.GetTimestamp()
		topUp.Status = common.TopUpStatusSuccess
		if err := tx.Save(topUp).Error; err != nil {
			return err
		}

		return creditTopUpOrder(tx, topUp, quotaToAdd, nil)
	})

	if err != nil {
		common.SysError(common.LogText("waffo pancake topup failed: %s", err.Error()))
		return err
	}
	syncCreditUserQuotaCache(topUp.UserId, quotaToAdd, common.LogText("waffo pancake topup"))

	if quotaToAdd > 0 {
		RecordLog(topUp.UserId, LogTypeTopup, topUpSuccessLogContent(topUp, common.NewMessage("{{provider}} top-up succeeded, amount added: {{quota}}, payment amount: {{amount}}", map[string]any{"provider": "Waffo Pancake", "quota": logger.FormatQuota(quotaToAdd), "amount": fmt.Sprintf("%.2f", topUp.Money)}))...)
	}

	return nil
}
