package model

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/cachex"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/samber/hot"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Subscription duration units
const (
	SubscriptionDurationYear   = "year"
	SubscriptionDurationMonth  = "month"
	SubscriptionDurationDay    = "day"
	SubscriptionDurationHour   = "hour"
	SubscriptionDurationCustom = "custom"
)

// Subscription quota reset period
const (
	SubscriptionResetNever   = "never"
	SubscriptionResetDaily   = "daily"
	SubscriptionResetWeekly  = "weekly"
	SubscriptionResetMonthly = "monthly"
	SubscriptionResetCustom  = "custom"
)

// subscriptionSourceAdmin is the source of a subscription that an
// administrator assigned.
const subscriptionSourceAdmin = "admin"

// subscriptionSourceStripe is the source of a subscription bought through
// Stripe, and subscriptionSourceRenewal of one for a later period that Stripe
// charged without the buyer buying again.
const (
	subscriptionSourceStripe  = "stripe"
	subscriptionSourceRenewal = "renewal"
)

var stripeSubscriptionSources = []string{subscriptionSourceStripe, subscriptionSourceRenewal}

// stripeChargeGrace is how many seconds a subscription that Stripe renews runs
// on after the period it was paid for. Stripe charges the next period about an
// hour after this one ends, and until then the buyer would have no plan. The
// end times of stored subscriptions include it (see quotaResetEnd), so another
// value also moves the last quota reset of those.
const stripeChargeGrace = 6 * 60 * 60

var (
	ErrSubscriptionOrderNotFound      = errors.New("subscription order not found")
	ErrSubscriptionOrderStatusInvalid = errors.New("subscription order status invalid")

	// Why a subscription cannot pay for a request. Any other error of the
	// functions below comes from the database and says nothing about the
	// subscription, so it must not lead to a charge of the wallet.
	ErrNoActiveSubscription          = errors.New("no active subscription")
	ErrSubscriptionQuotaInsufficient = errors.New("subscription quota insufficient")
	ErrSubscriptionTotalExceeded     = errors.New("subscription used exceeds total")
)

const (
	subscriptionPlanCacheNamespace     = "new-api:subscription_plan:v1"
	subscriptionPlanInfoCacheNamespace = "new-api:subscription_plan_info:v1"
)

var (
	subscriptionPlanCacheOnce     sync.Once
	subscriptionPlanInfoCacheOnce sync.Once

	subscriptionPlanCache     *cachex.HybridCache[SubscriptionPlan]
	subscriptionPlanInfoCache *cachex.HybridCache[SubscriptionPlanInfo]
)

func subscriptionPlanCacheTTL() time.Duration {
	ttlSeconds := common.GetEnvOrDefault("SUBSCRIPTION_PLAN_CACHE_TTL", 300)
	if ttlSeconds <= 0 {
		ttlSeconds = 300
	}
	return time.Duration(ttlSeconds) * time.Second
}

func subscriptionPlanInfoCacheTTL() time.Duration {
	ttlSeconds := common.GetEnvOrDefault("SUBSCRIPTION_PLAN_INFO_CACHE_TTL", 120)
	if ttlSeconds <= 0 {
		ttlSeconds = 120
	}
	return time.Duration(ttlSeconds) * time.Second
}

func subscriptionPlanCacheCapacity() int {
	capacity := common.GetEnvOrDefault("SUBSCRIPTION_PLAN_CACHE_CAP", 5000)
	if capacity <= 0 {
		capacity = 5000
	}
	return capacity
}

func subscriptionPlanInfoCacheCapacity() int {
	capacity := common.GetEnvOrDefault("SUBSCRIPTION_PLAN_INFO_CACHE_CAP", 10000)
	if capacity <= 0 {
		capacity = 10000
	}
	return capacity
}

func getSubscriptionPlanCache() *cachex.HybridCache[SubscriptionPlan] {
	subscriptionPlanCacheOnce.Do(func() {
		ttl := subscriptionPlanCacheTTL()
		subscriptionPlanCache = cachex.NewHybridCache[SubscriptionPlan](cachex.HybridCacheConfig[SubscriptionPlan]{
			Namespace: cachex.Namespace(subscriptionPlanCacheNamespace),
			Redis:     common.RDB,
			RedisEnabled: func() bool {
				return common.RedisEnabled && common.RDB != nil
			},
			RedisCodec: cachex.JSONCodec[SubscriptionPlan]{},
			Memory: func() *hot.HotCache[string, SubscriptionPlan] {
				return hot.NewHotCache[string, SubscriptionPlan](hot.LRU, subscriptionPlanCacheCapacity()).
					WithTTL(ttl).
					WithJanitor().
					Build()
			},
		})
	})
	return subscriptionPlanCache
}

func getSubscriptionPlanInfoCache() *cachex.HybridCache[SubscriptionPlanInfo] {
	subscriptionPlanInfoCacheOnce.Do(func() {
		ttl := subscriptionPlanInfoCacheTTL()
		subscriptionPlanInfoCache = cachex.NewHybridCache[SubscriptionPlanInfo](cachex.HybridCacheConfig[SubscriptionPlanInfo]{
			Namespace: cachex.Namespace(subscriptionPlanInfoCacheNamespace),
			Redis:     common.RDB,
			RedisEnabled: func() bool {
				return common.RedisEnabled && common.RDB != nil
			},
			RedisCodec: cachex.JSONCodec[SubscriptionPlanInfo]{},
			Memory: func() *hot.HotCache[string, SubscriptionPlanInfo] {
				return hot.NewHotCache[string, SubscriptionPlanInfo](hot.LRU, subscriptionPlanInfoCacheCapacity()).
					WithTTL(ttl).
					WithJanitor().
					Build()
			},
		})
	})
	return subscriptionPlanInfoCache
}

func subscriptionPlanCacheKey(id int) string {
	if id <= 0 {
		return ""
	}
	return strconv.Itoa(id)
}

// InvalidateSubscriptionPlanCache drops a plan written on this node from the
// cache and tells the other nodes to drop their copies.
func InvalidateSubscriptionPlanCache(planId int) {
	if planId <= 0 {
		return
	}
	cache := getSubscriptionPlanCache()
	_, _ = cache.DeleteMany([]string{subscriptionPlanCacheKey(planId)})
	infoCache := getSubscriptionPlanInfoCache()
	_ = infoCache.Purge()
	BumpSyncTopic(SyncTopicSubscriptionPlans)
}

// PurgeSubscriptionPlanCache drops every cached plan, so the next reads load
// them from the database.
func PurgeSubscriptionPlanCache() error {
	if err := getSubscriptionPlanCache().Purge(); err != nil {
		return err
	}
	return getSubscriptionPlanInfoCache().Purge()
}

// Subscription plan
type SubscriptionPlan struct {
	Id int `json:"id"`

	Title    string `json:"title" gorm:"type:varchar(128);not null"`
	Subtitle string `json:"subtitle" gorm:"type:varchar(255);default:''"`

	// Display money amount (follow existing code style: float64 for money)
	PriceAmount float64 `json:"price_amount" gorm:"type:decimal(10,6);not null;default:0"`
	Currency    string  `json:"currency" gorm:"type:varchar(8);not null;default:'USD'"`

	DurationUnit  string `json:"duration_unit" gorm:"type:varchar(16);not null;default:'month'"`
	DurationValue int    `json:"duration_value" gorm:"type:int;not null;default:1"`
	CustomSeconds int64  `json:"custom_seconds" gorm:"type:bigint;not null;default:0"`

	Enabled   bool `json:"enabled" gorm:"default:true"`
	SortOrder int  `json:"sort_order" gorm:"type:int;default:0"`

	AllowBalancePay *bool `json:"allow_balance_pay"`

	// Allow falling back to wallet balance after subscription quota is exhausted (empty = true)
	AllowWalletOverflow *bool `json:"allow_wallet_overflow"`

	StripePriceId         string `json:"stripe_price_id" gorm:"type:varchar(128);default:''"`
	CreemProductId        string `json:"creem_product_id" gorm:"type:varchar(128);default:''"`
	WaffoPancakeProductId string `json:"waffo_pancake_product_id" gorm:"type:varchar(128);default:''"`

	// Max purchases per user (0 = unlimited)
	MaxPurchasePerUser int `json:"max_purchase_per_user" gorm:"type:int;default:0"`

	// Upgrade user group after purchase (empty = no change)
	UpgradeGroup string `json:"upgrade_group" gorm:"type:varchar(64);default:''"`

	// Downgrade user group on expiry (empty = revert to the group held before purchase)
	DowngradeGroup string `json:"downgrade_group" gorm:"type:varchar(64);default:''"`

	// Total quota (amount in quota units, 0 = unlimited)
	TotalAmount int64 `json:"total_amount" gorm:"type:bigint;not null;default:0"`

	// Quota reset period for plan
	QuotaResetPeriod        string `json:"quota_reset_period" gorm:"type:varchar(16);default:'never'"`
	QuotaResetCustomSeconds int64  `json:"quota_reset_custom_seconds" gorm:"type:bigint;default:0"`

	CreatedAt int64 `json:"created_at" gorm:"bigint"`
	UpdatedAt int64 `json:"updated_at" gorm:"bigint"`
}

func (p *SubscriptionPlan) BeforeCreate(tx *gorm.DB) error {
	now := common.GetTimestamp()
	p.CreatedAt = now
	p.UpdatedAt = now
	return nil
}

func (p *SubscriptionPlan) BeforeUpdate(tx *gorm.DB) error {
	p.UpdatedAt = common.GetTimestamp()
	return nil
}

func (p *SubscriptionPlan) NormalizeDefaults() {
	if p.AllowBalancePay == nil {
		p.AllowBalancePay = common.GetPointer(true)
	}
	if p.AllowWalletOverflow == nil {
		p.AllowWalletOverflow = common.GetPointer(true)
	}
}

// Subscription order (payment -> webhook -> create UserSubscription)
type SubscriptionOrder struct {
	Id     int     `json:"id"`
	UserId int     `json:"user_id" gorm:"index"`
	PlanId int     `json:"plan_id" gorm:"index"`
	Money  float64 `json:"money"`

	TradeNo         string `json:"trade_no" gorm:"unique;type:varchar(255);index"`
	PaymentMethod   string `json:"payment_method" gorm:"type:varchar(50)"`
	PaymentProvider string `json:"payment_provider" gorm:"type:varchar(50);default:''"`
	Status          string `json:"status"`
	CreateTime      int64  `json:"create_time" gorm:"index"`
	CompleteTime    int64  `json:"complete_time"`
	// EpayCheckedAt is when Epay was last asked whether the order is paid.
	EpayCheckedAt int64 `json:"-" gorm:"type:bigint;not null;default:0"`

	ProviderPayload string `json:"provider_payload" gorm:"type:text"`
}

func (o *SubscriptionOrder) Insert() error {
	if o.CreateTime == 0 {
		o.CreateTime = common.GetTimestamp()
	}
	return DB.Create(o).Error
}

func (o *SubscriptionOrder) Update() error {
	return DB.Save(o).Error
}

// User subscription instance
type UserSubscription struct {
	Id     int `json:"id"`
	UserId int `json:"user_id" gorm:"index;index:idx_user_sub_active,priority:1"`
	PlanId int `json:"plan_id" gorm:"index"`

	AmountTotal int64 `json:"amount_total" gorm:"type:bigint;not null;default:0"`
	AmountUsed  int64 `json:"amount_used" gorm:"type:bigint;not null;default:0"`

	StartTime int64  `json:"start_time" gorm:"bigint"`
	EndTime   int64  `json:"end_time" gorm:"bigint;index;index:idx_user_sub_active,priority:3"`
	Status    string `json:"status" gorm:"type:varchar(32);index;index:idx_user_sub_active,priority:2"` // active/expired/cancelled

	Source string `json:"source" gorm:"type:varchar(32);default:'order'"` // order/stripe/renewal/admin/balance

	LastResetTime int64 `json:"last_reset_time" gorm:"type:bigint;default:0"`
	NextResetTime int64 `json:"next_reset_time" gorm:"type:bigint;default:0;index"`

	UpgradeGroup  string `json:"upgrade_group" gorm:"type:varchar(64);default:''"`
	PrevUserGroup string `json:"prev_user_group" gorm:"type:varchar(64);default:''"`

	// Downgrade target group on expiry (snapshot from plan; empty = revert to PrevUserGroup)
	DowngradeGroup string `json:"downgrade_group" gorm:"type:varchar(64);default:''"`

	// Whether wallet fallback is allowed after this subscription's quota is exhausted (snapshot from plan).
	// Rows created before this column existed hold NULL; wallet fallback decisions follow the live
	// plan and only use this snapshot when the plan is gone (see UserActiveSubscriptionsAllowWalletOverflow).
	AllowWalletOverflow bool `json:"allow_wallet_overflow"`

	CreatedAt int64 `json:"created_at" gorm:"bigint"`
	UpdatedAt int64 `json:"updated_at" gorm:"bigint"`
}

func (s *UserSubscription) BeforeCreate(tx *gorm.DB) error {
	now := common.GetTimestamp()
	s.CreatedAt = now
	s.UpdatedAt = now
	return nil
}

func (s *UserSubscription) BeforeUpdate(tx *gorm.DB) error {
	s.UpdatedAt = common.GetTimestamp()
	return nil
}

// quotaResetEnd is the last time at which s may get its quota anew. The grace
// after a period that Stripe charged only lets the buyer use what is left: a
// reset in it, or at the very end of the period, would give the quota of
// another period away.
func (s *UserSubscription) quotaResetEnd() int64 {
	if slices.Contains(stripeSubscriptionSources, s.Source) {
		return s.EndTime - stripeChargeGrace - 1
	}
	return s.EndTime
}

// saveUserSubscriptionColumnsTx persists only the given columns of sub (plus updated_at).
// Never save a UserSubscription as a full row: legacy rows created before
// allow_wallet_overflow existed hold NULL there, and a full-row save would overwrite it
// with the bool zero value, silently making those subscriptions strict.
func saveUserSubscriptionColumnsTx(tx *gorm.DB, sub *UserSubscription, columns ...string) error {
	return tx.Model(sub).Select(append(columns, "updated_at")).Updates(sub).Error
}

type SubscriptionSummary struct {
	Subscription *UserSubscription `json:"subscription"`
}

type SubscriptionResetResult struct {
	PlanId           int    `json:"plan_id"`
	MatchedCount     int    `json:"matched_count"`
	ResetCount       int    `json:"reset_count"`
	UserCount        int    `json:"user_count"`
	AdvanceResetTime bool   `json:"advance_reset_time"`
	PlanTitle        string `json:"-"`
	AffectedUserIds  []int  `json:"-"`
}

func calcPlanEndTime(start time.Time, plan *SubscriptionPlan) (int64, error) {
	if plan == nil {
		return 0, errors.New("plan is nil")
	}
	if plan.DurationValue <= 0 && plan.DurationUnit != SubscriptionDurationCustom {
		return 0, errors.New("duration_value must be > 0")
	}
	switch plan.DurationUnit {
	case SubscriptionDurationYear:
		return start.AddDate(plan.DurationValue, 0, 0).Unix(), nil
	case SubscriptionDurationMonth:
		return start.AddDate(0, plan.DurationValue, 0).Unix(), nil
	case SubscriptionDurationDay:
		return start.Add(time.Duration(plan.DurationValue) * 24 * time.Hour).Unix(), nil
	case SubscriptionDurationHour:
		return start.Add(time.Duration(plan.DurationValue) * time.Hour).Unix(), nil
	case SubscriptionDurationCustom:
		if plan.CustomSeconds <= 0 {
			return 0, errors.New("custom_seconds must be > 0")
		}
		return start.Add(time.Duration(plan.CustomSeconds) * time.Second).Unix(), nil
	default:
		return 0, fmt.Errorf("invalid duration_unit: %s", plan.DurationUnit)
	}
}

func NormalizeResetPeriod(period string) string {
	switch strings.TrimSpace(period) {
	case SubscriptionResetDaily, SubscriptionResetWeekly, SubscriptionResetMonthly, SubscriptionResetCustom:
		return strings.TrimSpace(period)
	default:
		return SubscriptionResetNever
	}
}

func calcNextResetTime(base time.Time, plan *SubscriptionPlan, endUnix int64) int64 {
	if plan == nil {
		return 0
	}
	period := NormalizeResetPeriod(plan.QuotaResetPeriod)
	if period == SubscriptionResetNever {
		return 0
	}
	var next time.Time
	switch period {
	case SubscriptionResetDaily:
		next = time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, base.Location()).
			AddDate(0, 0, 1)
	case SubscriptionResetWeekly:
		// Align to next Monday 00:00
		weekday := int(base.Weekday()) // Sunday=0
		// Convert to Monday=1..Sunday=7
		if weekday == 0 {
			weekday = 7
		}
		daysUntil := 8 - weekday
		next = time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, base.Location()).
			AddDate(0, 0, daysUntil)
	case SubscriptionResetMonthly:
		// Align to first day of next month 00:00
		next = time.Date(base.Year(), base.Month(), 1, 0, 0, 0, 0, base.Location()).
			AddDate(0, 1, 0)
	case SubscriptionResetCustom:
		if plan.QuotaResetCustomSeconds <= 0 {
			return 0
		}
		next = base.Add(time.Duration(plan.QuotaResetCustomSeconds) * time.Second)
	default:
		return 0
	}
	if endUnix > 0 && next.Unix() > endUnix {
		return 0
	}
	return next.Unix()
}

func GetSubscriptionPlanById(id int) (*SubscriptionPlan, error) {
	return getSubscriptionPlanByIdTx(nil, id)
}

func getSubscriptionPlanByIdTx(tx *gorm.DB, id int) (*SubscriptionPlan, error) {
	if id <= 0 {
		return nil, errors.New("invalid plan id")
	}
	key := subscriptionPlanCacheKey(id)
	if key != "" {
		if cached, found, err := getSubscriptionPlanCache().Get(key); err == nil && found {
			cached.NormalizeDefaults()
			return &cached, nil
		}
	}
	var plan SubscriptionPlan
	query := DB
	if tx != nil {
		query = tx
	}
	if err := query.Where("id = ?", id).First(&plan).Error; err != nil {
		return nil, err
	}
	plan.NormalizeDefaults()
	_ = getSubscriptionPlanCache().SetWithTTL(key, plan, subscriptionPlanCacheTTL())
	return &plan, nil
}

func CountUserSubscriptionsByPlan(userId int, planId int) (int64, error) {
	if userId <= 0 || planId <= 0 {
		return 0, errors.New("invalid userId or planId")
	}
	var count int64
	// A renewal is not another purchase.
	if err := DB.Model(&UserSubscription{}).
		Where("user_id = ? AND plan_id = ? AND source <> ?", userId, planId, subscriptionSourceRenewal).
		Count(&count).Error; err != nil {
		return 0, err
	}
	return count, nil
}

func getUserGroupByIdTx(tx *gorm.DB, userId int) (string, error) {
	if userId <= 0 {
		return "", errors.New("invalid userId")
	}
	if tx == nil {
		tx = DB
	}
	var group string
	if err := lockForUpdate(tx).Model(&User{}).Where("id = ?", userId).Select(commonGroupCol).Find(&group).Error; err != nil {
		return "", err
	}
	return group, nil
}

func downgradeUserGroupForSubscriptionTx(tx *gorm.DB, sub *UserSubscription, now int64) (string, error) {
	if tx == nil || sub == nil {
		return "", errors.New("invalid downgrade args")
	}
	downgradeGroup := strings.TrimSpace(sub.DowngradeGroup)
	upgradeGroup := strings.TrimSpace(sub.UpgradeGroup)
	// Nothing to do if neither an explicit downgrade target nor an upgrade snapshot exists.
	if downgradeGroup == "" && upgradeGroup == "" {
		return "", nil
	}
	currentGroup, err := getUserGroupByIdTx(tx, sub.UserId)
	if err != nil {
		return "", err
	}
	// If another active upgraded subscription exists, keep the current group.
	var activeSub UserSubscription
	activeQuery := tx.Where("user_id = ? AND status = ? AND end_time > ? AND id <> ? AND upgrade_group <> ''",
		sub.UserId, "active", now, sub.Id).
		Order("id desc").
		Limit(1).
		Find(&activeSub)
	if activeQuery.Error == nil && activeQuery.RowsAffected > 0 {
		return passGroupOnTx(tx, sub.UserId, currentGroup, []string{upgradeGroup}, now, sub.Id)
	}
	// Determine the downgrade target: an explicit downgrade group takes precedence,
	// otherwise revert to the group held before purchase (legacy behavior).
	target := downgradeGroup
	if target == "" {
		// Legacy behavior: only revert when the subscription actually elevated the user.
		if currentGroup != upgradeGroup {
			return "", nil
		}
		target = strings.TrimSpace(sub.PrevUserGroup)
	}
	if target == "" || target == currentGroup {
		return "", nil
	}
	if err := tx.Model(&User{}).Where("id = ?", sub.UserId).
		Update("group", target).Error; err != nil {
		return "", err
	}
	return target, nil
}

// passGroupOnTx gives a user whose group came from a subscription that ended,
// one of ended, the group of the newest one that still runs. "" when the group
// stays.
func passGroupOnTx(tx *gorm.DB, userId int, currentGroup string, ended []string, now int64, endedId int) (string, error) {
	if !slices.Contains(ended, currentGroup) {
		return "", nil
	}
	var groups []string
	if err := tx.Model(&UserSubscription{}).Where("user_id = ? AND status = ? AND end_time > ? AND id <> ? AND upgrade_group <> ''", userId, "active", now, endedId).
		Order("id desc").Pluck("upgrade_group", &groups).Error; err != nil {
		return "", err
	}
	if len(groups) == 0 || slices.Contains(groups, currentGroup) {
		return "", nil
	}
	return groups[0], tx.Model(&User{}).Where("id = ?", userId).Update("group", groups[0]).Error
}

func CreateUserSubscriptionFromPlanTx(tx *gorm.DB, userId int, plan *SubscriptionPlan, source string) (*UserSubscription, error) {
	return createUserSubscriptionTx(tx, userId, plan, source, 0)
}

// createUserSubscriptionTx gives the user a subscription to plan until
// periodEnd, the end of the period that was charged. 0 or a time that is over
// stands for the plan's duration from now.
func createUserSubscriptionTx(tx *gorm.DB, userId int, plan *SubscriptionPlan, source string, periodEnd int64) (*UserSubscription, error) {
	if tx == nil {
		return nil, errors.New("tx is nil")
	}
	if plan == nil || plan.Id == 0 {
		return nil, errors.New("invalid plan")
	}
	if userId <= 0 {
		return nil, errors.New("invalid user id")
	}
	// The purchase limit is for buyers; an administrator may assign more, and a
	// renewal has already been charged.
	if plan.MaxPurchasePerUser > 0 && source != subscriptionSourceAdmin && source != subscriptionSourceRenewal {
		var count int64
		if err := tx.Model(&UserSubscription{}).
			Where("user_id = ? AND plan_id = ? AND source <> ?", userId, plan.Id, subscriptionSourceRenewal).
			Count(&count).Error; err != nil {
			return nil, err
		}
		if count >= int64(plan.MaxPurchasePerUser) {
			return nil, common.NewMessage("Purchase limit for this plan has been reached")
		}
	}
	nowUnix := GetDBTimestamp()
	now := time.Unix(nowUnix, 0)
	endUnix := periodEnd
	if endUnix <= nowUnix {
		var err error
		if endUnix, err = calcPlanEndTime(now, plan); err != nil {
			return nil, err
		}
	}
	if slices.Contains(stripeSubscriptionSources, source) {
		endUnix += stripeChargeGrace
	}
	upgradeGroup := strings.TrimSpace(plan.UpgradeGroup)
	prevGroup := ""
	if upgradeGroup != "" {
		currentGroup, err := getUserGroupByIdTx(tx, userId)
		if err != nil {
			return nil, err
		}
		// Bought or renewed while an earlier subscription, perhaps to another
		// plan, holds the group: the last one to end must know the group to go
		// back to.
		var earlier UserSubscription
		if err := tx.Where("user_id = ? AND status = ? AND upgrade_group = ? AND prev_user_group <> ''", userId, "active", currentGroup).
			Order("id desc").Limit(1).Find(&earlier).Error; err != nil {
			return nil, err
		}
		prevGroup = earlier.PrevUserGroup
		// A renewal goes on with the period before it, which still runs in its
		// grace: a group that another plan or an administrator has given the user
		// since stays.
		var before UserSubscription
		if source == subscriptionSourceRenewal && currentGroup != upgradeGroup {
			if err := tx.Where("user_id = ? AND status = ? AND upgrade_group = ?", userId, "active", upgradeGroup).
				Order("id desc").Limit(1).Find(&before).Error; err != nil {
				return nil, err
			}
		}
		if before.Id != 0 {
			prevGroup = before.PrevUserGroup
		} else if currentGroup != upgradeGroup {
			if prevGroup == "" {
				prevGroup = currentGroup
			}
			if err := tx.Model(&User{}).Where("id = ?", userId).
				Update("group", upgradeGroup).Error; err != nil {
				return nil, err
			}
		}
	}
	allowWalletOverflow := true
	if plan.AllowWalletOverflow != nil {
		allowWalletOverflow = *plan.AllowWalletOverflow
	}
	sub := &UserSubscription{
		UserId:              userId,
		PlanId:              plan.Id,
		AmountTotal:         plan.TotalAmount,
		AmountUsed:          0,
		StartTime:           now.Unix(),
		EndTime:             endUnix,
		Status:              "active",
		Source:              source,
		UpgradeGroup:        upgradeGroup,
		PrevUserGroup:       prevGroup,
		DowngradeGroup:      strings.TrimSpace(plan.DowngradeGroup),
		AllowWalletOverflow: allowWalletOverflow,
		CreatedAt:           common.GetTimestamp(),
		UpdatedAt:           common.GetTimestamp(),
	}
	if sub.NextResetTime = calcNextResetTime(now, plan, sub.quotaResetEnd()); sub.NextResetTime > 0 {
		sub.LastResetTime = nowUnix
	}
	if err := tx.Create(sub).Error; err != nil {
		return nil, err
	}
	return sub, nil
}

func refreshSubscriptionUserGroupCache(userId int, operation string) {
	if err := RefreshUserGroupCache(userId); err != nil {
		common.SysError(common.LogText("failed to refresh user group cache after %s for user %d: %v", operation, userId, err))
	}
}

// Complete a subscription order (idempotent). Creates a UserSubscription snapshot from the plan.
// expectedPaymentProvider guards against cross-gateway callback attacks (empty skips the check).
// actualPaymentMethod updates the order's PaymentMethod to reflect the real payment type used (empty skips update).
func CompleteSubscriptionOrder(tradeNo string, providerPayload string, expectedPaymentProvider string, actualPaymentMethod string) error {
	source := "order"
	if expectedPaymentProvider == PaymentProviderStripe {
		source = subscriptionSourceStripe
	}
	return completeSubscriptionOrder(tradeNo, providerPayload, expectedPaymentProvider, actualPaymentMethod, source, 0)
}

// FindStripePricePlan returns the plan that a Stripe price belongs to, nil when
// none has it. Of several it is the plan boughtId, or else the newest on sale.
func FindStripePricePlan(priceId string, boughtId int) (*SubscriptionPlan, error) {
	if priceId == "" {
		return nil, nil // the price of every plan that is not sold through Stripe
	}
	var plans []SubscriptionPlan
	err := DB.Where("stripe_price_id = ?", priceId).
		Order(clause.OrderBy{Expression: clause.Expr{SQL: "(id = ?) DESC, enabled DESC, id DESC", Vars: []any{boughtId}}}).
		Limit(1).Find(&plans).Error
	if err != nil || len(plans) == 0 {
		return nil, err
	}
	return &plans[0], nil
}

// StripeRenewal is an invoice with which Stripe charged another period of a
// plan.
type StripeRenewal struct {
	InvoiceId       string
	PlanId          int     // the plan charged, which may not be the one first bought
	Money           float64 // what was paid
	PeriodEnd       int64   // of the period charged, 0 when the invoice names none
	ProviderPayload string
}

// RenewStripeSubscription credits a renewal of the subscription that order
// started. The renewal is an order of its own, completed like the first one;
// the invoice is its trade_no, so an invoice is credited once however often and
// to however many nodes it is reported.
func RenewStripeSubscription(order *SubscriptionOrder, charged StripeRenewal) error {
	// Stored before it is completed: a renewal that is cut short in between is
	// completed when Stripe reports the invoice again.
	renewal := &SubscriptionOrder{
		UserId:          order.UserId,
		PlanId:          charged.PlanId,
		Money:           charged.Money,
		TradeNo:         charged.InvoiceId,
		PaymentMethod:   order.PaymentMethod,
		PaymentProvider: PaymentProviderStripe,
		CreateTime:      common.GetTimestamp(),
		Status:          common.TopUpStatusPending,
	}
	if err := DB.Clauses(clause.OnConflict{DoNothing: true}).Create(renewal).Error; err != nil {
		return err
	}
	return completeSubscriptionOrder(charged.InvoiceId, charged.ProviderPayload, PaymentProviderStripe, "", subscriptionSourceRenewal, charged.PeriodEnd)
}

func completeSubscriptionOrder(tradeNo string, providerPayload string, expectedPaymentProvider string, actualPaymentMethod string, source string, periodEnd int64) error {
	if tradeNo == "" {
		return errors.New("tradeNo is empty")
	}
	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}
	var logUserId int
	var logPlanTitle string
	var logMoney float64
	var logPaymentMethod string
	var upgradeGroup string
	err := DB.Transaction(func(tx *gorm.DB) error {
		var order SubscriptionOrder
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(&order).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubscriptionOrderNotFound
		} else if err != nil {
			return err
		}
		if expectedPaymentProvider != "" && order.PaymentProvider != expectedPaymentProvider {
			return ErrPaymentMethodMismatch
		}
		if order.Status == common.TopUpStatusSuccess {
			return nil
		}
		if order.Status != common.TopUpStatusPending {
			return ErrSubscriptionOrderStatusInvalid
		}
		plan, err := GetSubscriptionPlanById(order.PlanId)
		if err != nil {
			return err
		}
		if !plan.Enabled {
			// still allow completion for already purchased orders
		}
		// 锁定用户行：并发完成同一用户的不同订单（包括多实例部署下）时，
		// 使 CreateUserSubscriptionFromPlanTx 的 MaxPurchasePerUser 检查按用户串行。
		var userRow User
		if err := lockForUpdate(tx).Select("id").Where("id = ?", order.UserId).First(&userRow).Error; err != nil {
			return err
		}
		subscription, err := createUserSubscriptionTx(tx, order.UserId, plan, source, periodEnd)
		if err != nil {
			return err
		}
		if subscription.PrevUserGroup != "" {
			upgradeGroup = strings.TrimSpace(subscription.UpgradeGroup)
		}
		if err := upsertSubscriptionTopUpTx(tx, &order); err != nil {
			return err
		}
		order.Status = common.TopUpStatusSuccess
		order.CompleteTime = common.GetTimestamp()
		if providerPayload != "" {
			order.ProviderPayload = providerPayload
		}
		if actualPaymentMethod != "" && order.PaymentMethod != actualPaymentMethod {
			order.PaymentMethod = actualPaymentMethod
		}
		if err := tx.Save(&order).Error; err != nil {
			return err
		}
		if err := recordInviteCommissionTx(tx, order.UserId, InviteCommissionRefSubscription, order.Id, subscriptionPaidQuota(&order)); err != nil {
			return err
		}
		logUserId = order.UserId
		logPlanTitle = plan.Title
		logMoney = order.Money
		logPaymentMethod = order.PaymentMethod
		return nil
	})
	if err != nil {
		return err
	}
	forgetActiveSubscriptions(logUserId)
	if upgradeGroup != "" && logUserId > 0 {
		refreshSubscriptionUserGroupCache(logUserId, common.LogText("subscription payment completion"))
	}
	if logUserId > 0 {
		grantInviteeCommissions(logUserId)
		RecordLog(logUserId, LogTypeTopup, common.NewMessage("Subscription purchased, plan: {{plan}}, payment amount: {{amount}}, payment method: {{method}}", map[string]any{
			"plan":   logPlanTitle,
			"amount": fmt.Sprintf("%.2f", logMoney),
			"method": logPaymentMethod,
		}))
	}
	return nil
}

// subscriptionPaidQuota is the quota that what a subscription order charged
// would buy as a top-up, for the inviter's commission. Epay charges the plan's
// price as a plain number of its own currency, in which a top-up unit costs
// operation_setting.Price; the other gateways charge it in USD, like a unit.
func subscriptionPaidQuota(order *SubscriptionOrder) int64 {
	units := decimal.NewFromFloat(order.Money)
	if order.PaymentProvider == PaymentProviderEpay && operation_setting.Price > 0 {
		units = units.Div(decimal.NewFromFloat(operation_setting.Price))
	}
	quota, err := common.WalletQuotaFromDecimalStrict(units.Mul(decimal.NewFromFloat(common.QuotaPerUnit)).Floor())
	if err != nil {
		// The payment stands; only the commission has no amount to go by.
		common.SysError(common.LogText("no invite commission for subscription order %s: %s", order.TradeNo, err.Error()))
		return 0
	}
	return int64(quota)
}

func upsertSubscriptionTopUpTx(tx *gorm.DB, order *SubscriptionOrder) error {
	if tx == nil || order == nil {
		return errors.New("invalid subscription order")
	}
	now := common.GetTimestamp()
	var topup TopUp
	if err := tx.Where("trade_no = ?", order.TradeNo).First(&topup).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			topup = TopUp{
				UserId:        order.UserId,
				Amount:        0,
				Money:         order.Money,
				TradeNo:       order.TradeNo,
				PaymentMethod: order.PaymentMethod,
				CreateTime:    order.CreateTime,
				CompleteTime:  now,
				Status:        common.TopUpStatusSuccess,
			}
			return tx.Create(&topup).Error
		}
		return err
	}
	topup.Money = order.Money
	if topup.PaymentMethod == "" {
		topup.PaymentMethod = order.PaymentMethod
	} else if topup.PaymentMethod != order.PaymentMethod {
		return ErrPaymentMethodMismatch
	}
	if topup.CreateTime == 0 {
		topup.CreateTime = order.CreateTime
	}
	topup.CompleteTime = now
	topup.Status = common.TopUpStatusSuccess
	return tx.Save(&topup).Error
}

func ExpireSubscriptionOrder(tradeNo string, expectedPaymentProvider string) error {
	if tradeNo == "" {
		return errors.New("tradeNo is empty")
	}
	refCol := "`trade_no`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		refCol = `"trade_no"`
	}
	return DB.Transaction(func(tx *gorm.DB) error {
		var order SubscriptionOrder
		if err := lockForUpdate(tx).Where(refCol+" = ?", tradeNo).First(&order).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrSubscriptionOrderNotFound
		} else if err != nil {
			return err
		}
		if expectedPaymentProvider != "" && order.PaymentProvider != expectedPaymentProvider {
			return ErrPaymentMethodMismatch
		}
		if order.Status != common.TopUpStatusPending {
			return nil
		}
		order.Status = common.TopUpStatusExpired
		order.CompleteTime = common.GetTimestamp()
		return tx.Save(&order).Error
	})
}

// Admin bind (no payment). Creates a UserSubscription from a plan.
func AdminBindSubscription(userId int, planId int, sourceNote string) (*common.Message, error) {
	if userId <= 0 || planId <= 0 {
		return nil, errors.New("invalid userId or planId")
	}
	plan, err := GetSubscriptionPlanById(planId)
	if err != nil {
		return nil, nothingWritten(err)
	}
	groupChanged := false
	err = transact(func(tx *gorm.DB) error {
		// 与 CompleteSubscriptionOrder 一致：先锁用户行，再改用户分组。
		var userRow User
		if err := lockForUpdate(tx).Select("id").Where("id = ?", userId).First(&userRow).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return common.NewMessage("User does not exist")
			}
			return err
		}
		subscription, err := CreateUserSubscriptionFromPlanTx(tx, userId, plan, subscriptionSourceAdmin)
		if err == nil {
			groupChanged = subscription.PrevUserGroup != ""
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	forgetActiveSubscriptions(userId)
	if groupChanged {
		refreshSubscriptionUserGroupCache(userId, common.LogText("admin subscription creation"))
		return common.NewMessage("User group will be upgraded to {{group}}", map[string]any{"group": plan.UpgradeGroup}), nil
	}
	return nil, nil
}

func calcSubscriptionBalanceQuota(priceAmount float64) (int, error) {
	if priceAmount <= 0 {
		return 0, nil
	}
	if common.QuotaPerUnit <= 0 {
		return 0, common.NewMessage("Quota unit is misconfigured")
	}
	quota := decimal.NewFromFloat(priceAmount).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit)).
		Ceil()
	return common.WalletQuotaFromDecimalStrict(quota)
}

// PurchaseSubscriptionWithBalance creates a subscription by deducting the user's wallet quota.
func PurchaseSubscriptionWithBalance(userId int, planId int) error {
	if userId <= 0 || planId <= 0 {
		return errors.New("invalid userId or planId")
	}

	var logPlanTitle string
	var logMoney float64
	var chargedQuota int
	var upgradeGroup string
	err := transact(func(tx *gorm.DB) error {
		plan, err := getSubscriptionPlanByIdTx(tx, planId)
		if err != nil {
			return err
		}
		if !plan.Enabled {
			return common.NewMessage("Subscription plan is not enabled")
		}
		if plan.PriceAmount < 0 {
			return common.NewMessage("Price cannot be negative")
		}
		if plan.AllowBalancePay != nil && !*plan.AllowBalancePay {
			return common.NewMessage("This plan does not allow balance redemption")
		}
		// A free plan takes nothing from the balance, and no payment method
		// can check it out, so users still get it here.
		if plan.PriceAmount > 0 && !operation_setting.GetQuotaSetting().EnableSubscriptionBalancePay {
			return common.NewMessage("Buying subscriptions with the balance is turned off")
		}

		requiredQuota, err := calcSubscriptionBalanceQuota(plan.PriceAmount)
		if err != nil {
			return err
		}

		var user User
		if err := lockForUpdate(tx).Where("id = ?", userId).First(&user).Error; err != nil {
			return err
		}
		if requiredQuota > 0 && user.Quota < requiredQuota {
			return common.NewMessage("Insufficient balance")
		}
		if requiredQuota > 0 {
			// Paying with the balance is wallet spending: it consumes expiring
			// bonuses first and counts as a use of them.
			if err := tx.Model(&User{}).Where("id = ?", userId).
				Updates(walletUsageDebitUpdates(requiredQuota)).Error; err != nil {
				return err
			}
		}

		subscription, err := CreateUserSubscriptionFromPlanTx(tx, userId, plan, PaymentMethodBalance)
		if err != nil {
			return err
		}

		now := common.GetTimestamp()
		tradeNo := fmt.Sprintf("SUBBALUSR%dNO%s%d", userId, common.GetRandomString(6), time.Now().UnixNano())
		order := &SubscriptionOrder{
			UserId:          userId,
			PlanId:          plan.Id,
			Money:           plan.PriceAmount,
			TradeNo:         tradeNo,
			PaymentMethod:   PaymentMethodBalance,
			PaymentProvider: PaymentProviderBalance,
			Status:          common.TopUpStatusSuccess,
			CreateTime:      now,
			CompleteTime:    now,
			ProviderPayload: fmt.Sprintf("charged_quota=%d", requiredQuota),
		}
		if err := tx.Create(order).Error; err != nil {
			return err
		}

		logPlanTitle = plan.Title
		logMoney = plan.PriceAmount
		chargedQuota = requiredQuota
		if subscription.PrevUserGroup != "" {
			upgradeGroup = strings.TrimSpace(subscription.UpgradeGroup)
		}
		return nil
	})
	if err != nil {
		return err
	}
	forgetActiveSubscriptions(userId)

	if chargedQuota > 0 {
		if err := cacheDecrUserQuota(userId, int64(chargedQuota)); err != nil {
			common.SysLog(common.LogText("failed to decrease user quota cache after subscription balance purchase: %s", err.Error()))
		}
	}
	if upgradeGroup != "" {
		refreshSubscriptionUserGroupCache(userId, common.LogText("subscription balance purchase"))
	}
	RecordLog(userId, LogTypeTopup, common.NewMessage("Subscription purchased with balance, plan: {{plan}}, payment amount: {{amount}}, quota deducted: {{quota}}", map[string]any{
		"plan":   logPlanTitle,
		"amount": fmt.Sprintf("%.2f", logMoney),
		"quota":  chargedQuota,
	}))
	return nil
}

// GetAllActiveUserSubscriptions returns all active subscriptions for a user.
func GetAllActiveUserSubscriptions(userId int) ([]SubscriptionSummary, error) {
	if userId <= 0 {
		return nil, errors.New("invalid userId")
	}
	now := common.GetTimestamp()
	var subs []UserSubscription
	err := DB.Where("user_id = ? AND status = ? AND end_time > ?", userId, "active", now).
		Order("end_time desc, id desc").
		Find(&subs).Error
	if err != nil {
		return nil, err
	}
	return buildSubscriptionSummaries(subs), nil
}

// UserActiveSubscriptionsAllowWalletOverflow returns whether wallet balance may be used
// after the user's subscription quota is exhausted. An active subscription blocks the
// fallback only when its plan currently has allow_wallet_overflow explicitly false; an
// unset plan value means allowed, matching SubscriptionPlan.NormalizeDefaults.
//
// Unlike upstream, this deliberately follows the live plan instead of the per-subscription
// snapshot, so admin edits apply to existing subscriptions and legacy NULL snapshots that
// older full-row saves turned into false no longer block the fallback. Plans are read from
// the database rather than the plan cache so a toggle applies on the next request. The
// snapshot (NULL = allowed) is only consulted when the plan row no longer exists.
func UserActiveSubscriptionsAllowWalletOverflow(userId int) (bool, error) {
	if userId <= 0 {
		return false, errors.New("invalid userId")
	}
	now := common.GetTimestamp()
	var subs []struct {
		Id                  int
		PlanId              int
		AllowWalletOverflow *bool
	}
	var plans []SubscriptionPlan
	// The answer decides about a charge that is due, so the reads get the same
	// second chance as its writes.
	if err := RepeatFailedWrite(func() error {
		subs, plans = nil, nil
		if err := DB.Model(&UserSubscription{}).
			Select("id", "plan_id", "allow_wallet_overflow").
			Where("user_id = ? AND status = ? AND end_time > ?", userId, "active", now).
			Find(&subs).Error; err != nil || len(subs) == 0 {
			return nothingWritten(err)
		}
		planIds := make([]int, 0, len(subs))
		for _, sub := range subs {
			planIds = append(planIds, sub.PlanId)
		}
		return nothingWritten(DB.Select("id", "allow_wallet_overflow").
			Where("id IN ?", planIds).
			Find(&plans).Error)
	}); err != nil {
		return false, err
	}
	planSettings := make(map[int]*bool, len(plans))
	for _, plan := range plans {
		planSettings[plan.Id] = plan.AllowWalletOverflow
	}
	for _, sub := range subs {
		allow, planExists := planSettings[sub.PlanId]
		if !planExists {
			allow = sub.AllowWalletOverflow
		}
		if allow != nil && !*allow {
			return false, nil
		}
	}
	return true, nil
}

// GetAllUserSubscriptions returns all subscriptions (active and expired) for a user.
func GetAllUserSubscriptions(userId int) ([]SubscriptionSummary, error) {
	if userId <= 0 {
		return nil, errors.New("invalid userId")
	}
	var subs []UserSubscription
	err := DB.Where("user_id = ?", userId).
		Order("end_time desc, id desc").
		Find(&subs).Error
	if err != nil {
		return nil, err
	}
	return buildSubscriptionSummaries(subs), nil
}

func buildSubscriptionSummaries(subs []UserSubscription) []SubscriptionSummary {
	if len(subs) == 0 {
		return []SubscriptionSummary{}
	}
	result := make([]SubscriptionSummary, 0, len(subs))
	for _, sub := range subs {
		subCopy := sub
		result = append(result, SubscriptionSummary{
			Subscription: &subCopy,
		})
	}
	return result
}

// AdminInvalidateUserSubscription marks a user subscription as cancelled and ends it immediately.
func AdminInvalidateUserSubscription(userSubscriptionId int) (*common.Message, error) {
	if userSubscriptionId <= 0 {
		return nil, errors.New("invalid userSubscriptionId")
	}
	now := common.GetTimestamp()
	cacheGroup := ""
	downgradeGroup := ""
	var userId int
	err := DB.Transaction(func(tx *gorm.DB) error {
		var sub UserSubscription
		if err := lockForUpdate(tx).
			Where("id = ?", userSubscriptionId).First(&sub).Error; err != nil {
			return err
		}
		userId = sub.UserId
		if err := tx.Model(&sub).Updates(map[string]any{
			"status":     "cancelled",
			"end_time":   now,
			"updated_at": now,
		}).Error; err != nil {
			return err
		}
		target, err := downgradeUserGroupForSubscriptionTx(tx, &sub, now)
		if err != nil {
			return err
		}
		if target != "" {
			cacheGroup = target
			downgradeGroup = target
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	forgetActiveSubscriptions(userId)
	if cacheGroup != "" && userId > 0 {
		refreshSubscriptionUserGroupCache(userId, common.LogText("admin subscription update"))
	}
	if downgradeGroup != "" {
		return common.NewMessage("User group will be reverted to {{group}}", map[string]any{"group": downgradeGroup}), nil
	}
	return nil, nil
}

// AdminDeleteUserSubscription hard-deletes a user subscription.
func AdminDeleteUserSubscription(userSubscriptionId int) (*common.Message, error) {
	if userSubscriptionId <= 0 {
		return nil, errors.New("invalid userSubscriptionId")
	}
	now := common.GetTimestamp()
	cacheGroup := ""
	downgradeGroup := ""
	var userId int
	err := DB.Transaction(func(tx *gorm.DB) error {
		var sub UserSubscription
		if err := lockForUpdate(tx).
			Where("id = ?", userSubscriptionId).First(&sub).Error; err != nil {
			return err
		}
		userId = sub.UserId
		target, err := downgradeUserGroupForSubscriptionTx(tx, &sub, now)
		if err != nil {
			return err
		}
		if target != "" {
			cacheGroup = target
			downgradeGroup = target
		}
		if err := tx.Where("id = ?", userSubscriptionId).Delete(&UserSubscription{}).Error; err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	forgetActiveSubscriptions(userId)
	if cacheGroup != "" && userId > 0 {
		refreshSubscriptionUserGroupCache(userId, common.LogText("admin subscription deletion"))
	}
	if downgradeGroup != "" {
		return common.NewMessage("User group will be reverted to {{group}}", map[string]any{"group": downgradeGroup}), nil
	}
	return nil, nil
}

func resetUserSubscriptionTx(tx *gorm.DB, sub *UserSubscription, plan *SubscriptionPlan, now int64, advanceResetTime bool) error {
	if tx == nil || sub == nil || plan == nil {
		return errors.New("invalid reset args")
	}
	sub.AmountUsed = 0
	columns := []string{"amount_used"}
	if advanceResetTime {
		nextReset := calcNextResetTime(time.Unix(now, 0), plan, sub.quotaResetEnd())
		sub.NextResetTime = nextReset
		if nextReset > 0 {
			sub.LastResetTime = now
		} else {
			sub.LastResetTime = 0
		}
		columns = append(columns, "last_reset_time", "next_reset_time")
	}
	return saveUserSubscriptionColumnsTx(tx, sub, columns...)
}

func buildSubscriptionResetResult(plan *SubscriptionPlan, subs []UserSubscription, advanceResetTime bool) *SubscriptionResetResult {
	userIds := make([]int, 0, len(subs))
	seenUsers := make(map[int]struct{}, len(subs))
	for _, sub := range subs {
		if _, ok := seenUsers[sub.UserId]; ok {
			continue
		}
		seenUsers[sub.UserId] = struct{}{}
		userIds = append(userIds, sub.UserId)
	}
	return &SubscriptionResetResult{
		PlanId:           plan.Id,
		MatchedCount:     len(subs),
		ResetCount:       len(subs),
		UserCount:        len(userIds),
		AdvanceResetTime: advanceResetTime,
		PlanTitle:        plan.Title,
		AffectedUserIds:  userIds,
	}
}

func adminResetUserSubscriptionsByPlanTx(tx *gorm.DB, userId int, plan *SubscriptionPlan, now int64, advanceResetTime bool) (*SubscriptionResetResult, error) {
	if tx == nil || plan == nil {
		return nil, errors.New("invalid reset args")
	}
	var subs []UserSubscription
	if err := lockForUpdate(tx).
		Where("user_id = ? AND plan_id = ? AND status = ? AND end_time > ?", userId, plan.Id, "active", now).
		Order("end_time asc, id asc").
		Find(&subs).Error; err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return nil, common.NewMessage("This user has no active subscription to this plan")
	}
	for i := range subs {
		if err := resetUserSubscriptionTx(tx, &subs[i], plan, now, advanceResetTime); err != nil {
			return nil, err
		}
	}
	return buildSubscriptionResetResult(plan, subs, advanceResetTime), nil
}

// adminResetPlanSubscriptionsTx resets every active subscription of a plan in
// one statement, so that its rows are locked for one round trip and not for one
// per subscriber: a request of a subscriber waits for the lock.
func adminResetPlanSubscriptionsTx(tx *gorm.DB, plan *SubscriptionPlan, now int64, advanceResetTime bool) (*SubscriptionResetResult, error) {
	if tx == nil || plan == nil {
		return nil, errors.New("invalid reset args")
	}
	active := func() *gorm.DB {
		return tx.Model(&UserSubscription{}).Where("plan_id = ? AND status = ? AND end_time > ?", plan.Id, "active", now)
	}
	var subs []UserSubscription
	if err := active().Select("id", "user_id").Order("user_id asc, id asc").Find(&subs).Error; err != nil {
		return nil, err
	}
	updates := map[string]any{"amount_used": 0}
	if advanceResetTime {
		// The next reset is the same for all of them, except that there is
		// none after the end of a subscription (quotaResetEnd).
		next := calcNextResetTime(time.Unix(now, 0), plan, 0)
		last := now
		if next == 0 {
			last = 0
		}
		const unlessOver = "CASE WHEN end_time - (CASE WHEN source IN ? THEN ? ELSE 0 END) < ? THEN 0 ELSE ? END"
		updates["next_reset_time"] = gorm.Expr(unlessOver, stripeSubscriptionSources, stripeChargeGrace+1, next, next)
		updates["last_reset_time"] = gorm.Expr(unlessOver, stripeSubscriptionSources, stripeChargeGrace+1, next, last)
	}
	if err := active().Updates(updates).Error; err != nil {
		return nil, err
	}
	return buildSubscriptionResetResult(plan, subs, advanceResetTime), nil
}

func AdminResetUserSubscriptionsByPlan(userId int, planId int, advanceResetTime bool) (*SubscriptionResetResult, error) {
	if userId <= 0 || planId <= 0 {
		return nil, errors.New("invalid userId or planId")
	}
	var result *SubscriptionResetResult
	now := GetDBTimestamp()
	err := DB.Transaction(func(tx *gorm.DB) error {
		plan, err := getSubscriptionPlanByIdTx(tx, planId)
		if err != nil {
			return err
		}
		result, err = adminResetUserSubscriptionsByPlanTx(tx, userId, plan, now, advanceResetTime)
		return err
	})
	if err != nil {
		return nil, err
	}
	forgetActiveSubscriptions(userId)
	return result, nil
}

func AdminResetPlanSubscriptions(planId int, advanceResetTime bool) (*SubscriptionResetResult, error) {
	if planId <= 0 {
		return nil, errors.New("invalid planId")
	}
	plan, err := GetSubscriptionPlanById(planId)
	if err != nil {
		return nil, err
	}
	var result *SubscriptionResetResult
	now := GetDBTimestamp()
	err = repeatTransaction(func(tx *gorm.DB) (err error) {
		result, err = adminResetPlanSubscriptionsTx(tx, plan, now, advanceResetTime)
		return err
	})
	if err != nil {
		return nil, err
	}
	forgetActiveSubscriptions(result.AffectedUserIds...)
	return result, nil
}

type SubscriptionPreConsumeResult struct {
	UserSubscriptionId int
	PreConsumed        int64
	AmountTotal        int64
	AmountUsedBefore   int64
	AmountUsedAfter    int64
	// The plan, when the charge was made by this call; 0 when it was found.
	PlanId    int
	PlanTitle string
}

// ExpireDueSubscriptions marks expired subscriptions and handles group downgrade.
func ExpireDueSubscriptions(limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	now := GetDBTimestamp()
	var subs []UserSubscription
	if err := DB.Where("status = ? AND end_time > 0 AND end_time <= ?", "active", now).
		Order("end_time asc, id asc").
		Limit(limit).
		Find(&subs).Error; err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	expiredCount := 0
	userIds := make(map[int]struct{}, len(subs))
	for _, sub := range subs {
		if sub.UserId > 0 {
			userIds[sub.UserId] = struct{}{}
		}
	}
	for userId := range userIds {
		cacheGroup := ""
		err := DB.Transaction(func(tx *gorm.DB) error {
			var ended []string
			if err := tx.Model(&UserSubscription{}).
				Where("user_id = ? AND status = ? AND end_time > 0 AND end_time <= ? AND upgrade_group <> ''", userId, "active", now).
				Pluck("upgrade_group", &ended).Error; err != nil {
				return err
			}
			res := tx.Model(&UserSubscription{}).
				Where("user_id = ? AND status = ? AND end_time > 0 AND end_time <= ?", userId, "active", now).
				Updates(map[string]any{
					"status":     "expired",
					"updated_at": common.GetTimestamp(),
				})
			if res.Error != nil {
				return res.Error
			}
			expiredCount += int(res.RowsAffected)

			// If there's an active upgraded subscription, keep current group.
			var activeSub UserSubscription
			activeQuery := tx.Where("user_id = ? AND status = ? AND end_time > ? AND upgrade_group <> ''",
				userId, "active", now).
				Order("end_time desc, id desc").
				Limit(1).
				Find(&activeSub)
			if activeQuery.Error == nil && activeQuery.RowsAffected > 0 {
				currentGroup, err := getUserGroupByIdTx(tx, userId)
				if err != nil {
					return err
				}
				cacheGroup, err = passGroupOnTx(tx, userId, currentGroup, ended, now, 0)
				return err
			}

			// Find the most recently expired subscription that defines a group transition
			// (an explicit downgrade target or an upgrade snapshot to revert).
			var lastExpired UserSubscription
			expiredQuery := tx.Where("user_id = ? AND status = ? AND (downgrade_group <> '' OR upgrade_group <> '')",
				userId, "expired").
				Order("end_time desc, id desc").
				Limit(1).
				Find(&lastExpired)
			if expiredQuery.Error != nil || expiredQuery.RowsAffected == 0 {
				return nil
			}
			currentGroup, err := getUserGroupByIdTx(tx, userId)
			if err != nil {
				return err
			}
			// An explicit downgrade group takes precedence; otherwise revert to the
			// group held before purchase (legacy behavior, only when the subscription
			// actually elevated the user).
			target := strings.TrimSpace(lastExpired.DowngradeGroup)
			if target == "" {
				upgradeGroup := strings.TrimSpace(lastExpired.UpgradeGroup)
				prevGroup := strings.TrimSpace(lastExpired.PrevUserGroup)
				if upgradeGroup == "" || prevGroup == "" {
					return nil
				}
				// The group may also be that of another plan that ended just now.
				if currentGroup != upgradeGroup && !slices.Contains(ended, currentGroup) {
					return nil
				}
				target = prevGroup
			}
			if target == "" || target == currentGroup {
				return nil
			}
			if err := tx.Model(&User{}).Where("id = ?", userId).
				Update("group", target).Error; err != nil {
				return err
			}
			cacheGroup = target
			return nil
		})
		if err != nil {
			return expiredCount, err
		}
		forgetActiveSubscriptions(userId)
		if cacheGroup != "" {
			refreshSubscriptionUserGroupCache(userId, common.LogText("subscription expiration"))
		}
	}
	return expiredCount, nil
}

// SubscriptionPreConsumeRecord stores idempotent pre-consume operations per request.
type SubscriptionPreConsumeRecord struct {
	Id                 int    `json:"id"`
	RequestId          string `json:"request_id" gorm:"type:varchar(64);uniqueIndex"`
	UserId             int    `json:"user_id" gorm:"index"`
	UserSubscriptionId int    `json:"user_subscription_id" gorm:"index"`
	PreConsumed        int64  `json:"pre_consumed" gorm:"type:bigint;not null;default:0"`
	Status             string `json:"status" gorm:"type:varchar(32);index"` // consumed/refunded
	CreatedAt          int64  `json:"created_at" gorm:"bigint"`
	UpdatedAt          int64  `json:"updated_at" gorm:"bigint;index"`
}

func (r *SubscriptionPreConsumeRecord) BeforeCreate(tx *gorm.DB) error {
	now := common.GetTimestamp()
	r.CreatedAt = now
	r.UpdatedAt = now
	return nil
}

func (r *SubscriptionPreConsumeRecord) BeforeUpdate(tx *gorm.DB) error {
	r.UpdatedAt = common.GetTimestamp()
	return nil
}

func maybeResetUserSubscriptionWithPlanTx(tx *gorm.DB, sub *UserSubscription, plan *SubscriptionPlan, now int64) error {
	if tx == nil || sub == nil || plan == nil {
		return errors.New("invalid reset args")
	}
	columns := advanceSubscriptionPeriod(sub, plan, now)
	if len(columns) == 0 {
		return nil
	}
	return saveUserSubscriptionColumnsTx(tx, sub, columns...)
}

// advanceSubscriptionPeriod brings sub to its current quota period and returns
// the columns that changed: none when no reset is due. A reset time that has
// passed always changes, also when the plan's period is longer or never now and
// the usage stays: ResetDueSubscriptions would find sub again at once.
func advanceSubscriptionPeriod(sub *UserSubscription, plan *SubscriptionPlan, now int64) []string {
	if sub.NextResetTime > 0 && sub.NextResetTime > now {
		return nil
	}
	if NormalizeResetPeriod(plan.QuotaResetPeriod) == SubscriptionResetNever {
		if sub.NextResetTime == 0 {
			return nil
		}
		sub.NextResetTime = 0
		return []string{"next_reset_time"}
	}
	baseUnix := sub.LastResetTime
	if baseUnix <= 0 {
		baseUnix = sub.StartTime
	}
	base := time.Unix(baseUnix, 0)
	next := calcNextResetTime(base, plan, sub.quotaResetEnd())
	advanced := false
	for next > 0 && next <= now {
		advanced = true
		base = time.Unix(next, 0)
		next = calcNextResetTime(base, plan, sub.quotaResetEnd())
	}
	if !advanced {
		if sub.NextResetTime > 0 {
			sub.NextResetTime = next
			return []string{"next_reset_time"}
		}
		if next > 0 {
			sub.NextResetTime = next
			sub.LastResetTime = base.Unix()
			return []string{"last_reset_time", "next_reset_time"}
		}
		return nil
	}
	sub.AmountUsed = 0
	sub.LastResetTime = base.Unix()
	sub.NextResetTime = next
	return []string{"amount_used", "last_reset_time", "next_reset_time"}
}

// preConsumeLimit bounds a pre-charge with all its attempts: a request waits for
// it before it is sent upstream.
const preConsumeLimit = 30 * time.Second

// PreConsumeUserSubscription charges amount to the active subscription of the
// user that ends first and has room for it, once per requestId.
//
// It runs up to writeAttempts times, not only after the errors RepeatFailedWrite
// repeats but also when the result is unknown. That cannot charge twice, even
// when the COMMIT of an attempt arrived without an answer: record and charge are
// one transaction, and request_id is unique, so a later attempt finds the record
// of the earlier one or cannot insert its own.
func PreConsumeUserSubscription(requestId string, userId int, modelName string, quotaType int, amount int64) (*SubscriptionPreConsumeResult, error) {
	if userId <= 0 {
		return nil, errors.New("invalid userId")
	}
	if strings.TrimSpace(requestId) == "" {
		return nil, errors.New("requestId is empty")
	}
	if amount <= 0 {
		return nil, errors.New("amount must be > 0")
	}
	ctx, cancel := context.WithTimeout(context.Background(), preConsumeLimit)
	defer cancel()
	db := DB.WithContext(ctx)
	unknown := false
	for attempt := 1; ; attempt++ {
		result, err := preConsumeUserSubscription(db, requestId, userId, amount, attempt > 1)
		if err == nil {
			return result, nil
		}
		unknown = unknown || errors.Is(err, errSubscriptionChargeUnknown)
		if attempt < writeAttempts && ctx.Err() == nil && (writeMayBeRepeated(err) || IsWriteResultUnknown(err)) {
			continue
		}
		if unknown {
			common.SysError(common.LogText("the connection was lost while a subscription of user %d was charged %d for request %s; the charge will be looked up and given back: %v", userId, amount, requestId, err))
			go keepUnknownPreConsume(requestId, userId, amount).giveBack(unknownPreConsumePauses)
		}
		return nil, err
	}
}

var (
	// errSubscriptionFull ends the transaction of a charge that does not fit.
	errSubscriptionFull = errors.New("subscription has no room for the charge")
	// errSubscriptionChargeUnknown marks a charge whose COMMIT was not answered.
	errSubscriptionChargeUnknown = errors.New("subscription charge without an answer")
)

// preConsumeUserSubscription is one attempt of PreConsumeUserSubscription. It
// reads without locks and charges with one conditional UPDATE by primary key
// directly before COMMIT, so the row is locked for one round trip: every
// request of the subscriber, on every node, needs it. repeated tells that an
// earlier attempt may have charged already.
func preConsumeUserSubscription(db *gorm.DB, requestId string, userId int, amount int64, repeated bool) (*SubscriptionPreConsumeResult, error) {
	if repeated {
		if existing, err := preConsumedBefore(db, requestId); existing != nil || err != nil {
			return existing, err
		}
	}
	// With the time of the database, which all nodes share.
	var subs []struct {
		UserSubscription
		DbNow int64
	}
	if err := db.Model(&UserSubscription{}).Select("*, "+dbTimestampSQL()+" AS db_now").
		Where("user_id = ? AND status = ? AND end_time > "+dbTimestampSQL(), userId, "active").
		Order("end_time asc, id asc").Find(&subs).Error; err != nil {
		return nil, err
	}
	refused := ErrNoActiveSubscription
	for i := range subs {
		sub, now := subs[i].UserSubscription, subs[i].DbNow
		plan, err := getSubscriptionPlanByIdTx(db, sub.PlanId)
		if err != nil {
			return nil, err
		}
		if due := sub; len(advanceSubscriptionPeriod(&due, plan, now)) > 0 {
			err := db.Transaction(func(tx *gorm.DB) error {
				sub = UserSubscription{}
				if err := lockForUpdate(tx).Where("id = ?", due.Id).First(&sub).Error; err != nil {
					return err
				}
				return maybeResetUserSubscriptionWithPlanTx(tx, &sub, plan, now)
			})
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue // deleted in the meantime
			}
			if err != nil {
				return nil, err
			}
		}
		refused = fmt.Errorf("%w, need=%d", ErrSubscriptionQuotaInsufficient, amount)
		if sub.AmountTotal > 0 && sub.AmountTotal-sub.AmountUsed < amount {
			continue
		}
		err = transactOn(db, func(tx *gorm.DB) error {
			if err := tx.Create(&SubscriptionPreConsumeRecord{
				RequestId:          requestId,
				UserId:             userId,
				UserSubscriptionId: sub.Id,
				PreConsumed:        amount,
				Status:             "consumed",
			}).Error; err != nil {
				return err
			}
			charged, err := addUserSubscriptionUsage(tx.Where("status = ? AND end_time > ?", "active", now), sub.Id, amount)
			if err == nil && !charged {
				err = errSubscriptionFull
			}
			return err
		})
		if errors.Is(err, errSubscriptionFull) {
			continue
		}
		if err != nil {
			if IsWriteResultUnknown(err) {
				return nil, fmt.Errorf("%w: %w", errSubscriptionChargeUnknown, err)
			}
			if !writeMayBeRepeated(err) {
				// The request may have been charged before.
				if existing, lookErr := preConsumedBefore(db, requestId); existing != nil || lookErr != nil {
					return existing, lookErr
				}
			}
			return nil, err
		}
		return &SubscriptionPreConsumeResult{
			UserSubscriptionId: sub.Id,
			PreConsumed:        amount,
			AmountTotal:        sub.AmountTotal,
			AmountUsedBefore:   sub.AmountUsed,
			AmountUsedAfter:    sub.AmountUsed + amount,
			PlanId:             plan.Id,
			PlanTitle:          plan.Title,
		}, nil
	}
	if existing, err := preConsumedBefore(db, requestId); existing != nil || err != nil {
		return existing, err
	}
	return nil, refused
}

// preConsumedBefore returns the charge already made for requestId, nil when
// there is none.
func preConsumedBefore(db *gorm.DB, requestId string) (*SubscriptionPreConsumeResult, error) {
	var record SubscriptionPreConsumeRecord
	if err := db.Where("request_id = ?", requestId).Limit(1).Find(&record).Error; err != nil || record.Id == 0 {
		return nil, err
	}
	if record.Status == "refunded" {
		return nil, errors.New("subscription pre-consume already refunded")
	}
	var sub UserSubscription
	if err := db.Where("id = ?", record.UserSubscriptionId).First(&sub).Error; err != nil {
		return nil, err
	}
	return &SubscriptionPreConsumeResult{
		UserSubscriptionId: sub.Id,
		PreConsumed:        record.PreConsumed,
		AmountTotal:        sub.AmountTotal,
		AmountUsedBefore:   sub.AmountUsed,
		AmountUsedAfter:    sub.AmountUsed,
	}, nil
}

// unknownPreConsumePauses are the pauses before each look for a charge whose
// COMMIT was not answered. The first one also gives a COMMIT that is still on
// its way the time to arrive.
var unknownPreConsumePauses = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute}

// unknownPreConsume is the charge of a request that failed because nobody could
// tell whether it was charged.
type unknownPreConsume struct {
	requestId string
	userId    int
	amount    int64
	since     time.Time
}

// unknownPreConsumes holds those that are not settled yet, by request id. They
// exist only in this process, so an exit has to settle or log them.
var (
	unknownPreConsumes   = map[string]*unknownPreConsume{}
	unknownPreConsumesMu sync.Mutex
)

var errStoppedBeforeLookup = errors.New("the server stopped before the charge was looked up")

func keepUnknownPreConsume(requestId string, userId int, amount int64) *unknownPreConsume {
	unknownPreConsumesMu.Lock()
	defer unknownPreConsumesMu.Unlock()
	charge := &unknownPreConsume{requestId: requestId, userId: userId, amount: amount, since: time.Now()}
	unknownPreConsumes[requestId] = charge
	return charge
}

func openUnknownPreConsumes() []*unknownPreConsume {
	unknownPreConsumesMu.Lock()
	defer unknownPreConsumesMu.Unlock()
	return slices.Collect(maps.Values(unknownPreConsumes))
}

// close takes the charge out of unknownPreConsumes and reports whether it was
// still there.
func (u *unknownPreConsume) close() bool {
	unknownPreConsumesMu.Lock()
	defer unknownPreConsumesMu.Unlock()
	if unknownPreConsumes[u.requestId] != u {
		return false
	}
	delete(unknownPreConsumes, u.requestId)
	return true
}

// settle gives the charge back if there is one. RefundSubscriptionPreConsume
// gives back a recorded charge once, however often it runs, and finds no record
// when there was no charge.
func (u *unknownPreConsume) settle() error {
	err := RefundSubscriptionPreConsume(u.requestId)
	switch {
	case err == nil:
		if u.close() {
			common.SysLog(common.LogText("request %s of user %d had been charged %d to a subscription, which was given back", u.requestId, u.userId, u.amount))
		}
	case errors.Is(err, gorm.ErrRecordNotFound):
		if u.close() {
			common.SysLog(common.LogText("request %s of user %d had not been charged", u.requestId, u.userId))
		}
	default:
		return err
	}
	return nil
}

// giveUp logs the charge for the operator.
func (u *unknownPreConsume) giveUp(err error) {
	if u.close() {
		common.SysError(common.LogText("cannot find out whether request %s of user %d was charged %d to a subscription, please check: %v", u.requestId, u.userId, u.amount, err))
	}
}

// giveBack looks for the charge after each of the pauses and gives it back.
func (u *unknownPreConsume) giveBack(pauses []time.Duration) {
	var err error
	for _, pause := range pauses {
		time.Sleep(pause)
		if err = u.settle(); err == nil {
			return
		}
	}
	u.giveUp(err)
}

// settleUnknownPreConsumes looks up the open charges at once, for a process
// that cannot wait for their next pause, until the database fails again.
func settleUnknownPreConsumes() {
	for _, charge := range openUnknownPreConsumes() {
		if time.Since(charge.since) >= unknownPreConsumePauses[0] && charge.settle() != nil {
			return
		}
	}
}

// RefundSubscriptionPreConsume is idempotent and refunds pre-consumed subscription quota by requestId.
// The refund and the mark on the record that it was made commit together, so it may run again after any
// error, also after a COMMIT without an answer.
func RefundSubscriptionPreConsume(requestId string) error {
	if strings.TrimSpace(requestId) == "" {
		return errors.New("requestId is empty")
	}
	return transact(func(tx *gorm.DB) error {
		var record SubscriptionPreConsumeRecord
		if err := lockForUpdate(tx).
			Where("request_id = ?", requestId).First(&record).Error; err != nil {
			return err
		}
		if record.Status == "refunded" {
			return nil
		}
		// The usage change and refund marker must commit together. A second
		// transaction would also wait on our own SQLite write lock.
		if record.PreConsumed > 0 {
			if record.UserSubscriptionId <= 0 {
				return errors.New("invalid userSubscriptionId")
			}
			if err := postConsumeUserSubscriptionDeltaTx(tx, record.UserSubscriptionId, -record.PreConsumed); err != nil {
				return err
			}
		}
		record.Status = "refunded"
		return tx.Save(&record).Error
	})
}

// ResetDueSubscriptions resets subscriptions whose next_reset_time has passed.
func ResetDueSubscriptions(limit int) (int, error) {
	if limit <= 0 {
		limit = 200
	}
	now := GetDBTimestamp()
	var subs []UserSubscription
	if err := DB.Where("next_reset_time > 0 AND next_reset_time <= ? AND status = ?", now, "active").
		Order("next_reset_time asc").
		Limit(limit).
		Find(&subs).Error; err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}
	resetCount := 0
	for _, sub := range subs {
		subCopy := sub
		plan, err := getSubscriptionPlanByIdTx(nil, sub.PlanId)
		if err != nil || plan == nil {
			continue
		}
		err = DB.Transaction(func(tx *gorm.DB) error {
			var locked UserSubscription
			if err := lockForUpdate(tx).
				Where("id = ? AND next_reset_time > 0 AND next_reset_time <= ?", subCopy.Id, now).
				First(&locked).Error; err != nil {
				return nil
			}
			if err := maybeResetUserSubscriptionWithPlanTx(tx, &locked, plan, now); err != nil {
				return err
			}
			resetCount++
			return nil
		})
		if err != nil {
			return resetCount, err
		}
	}
	return resetCount, nil
}

// CleanupSubscriptionPreConsumeRecords removes old idempotency records to keep table small.
func CleanupSubscriptionPreConsumeRecords(olderThanSeconds int64) (int64, error) {
	if olderThanSeconds <= 0 {
		olderThanSeconds = 7 * 24 * 3600
	}
	cutoff := GetDBTimestamp() - olderThanSeconds
	res := DB.Where("updated_at < ?", cutoff).Delete(&SubscriptionPreConsumeRecord{})
	return res.RowsAffected, res.Error
}

type SubscriptionPlanInfo struct {
	PlanId    int
	PlanTitle string
}

func GetSubscriptionPlanInfoByUserSubscriptionId(userSubscriptionId int) (*SubscriptionPlanInfo, error) {
	if userSubscriptionId <= 0 {
		return nil, errors.New("invalid userSubscriptionId")
	}
	cacheKey := fmt.Sprintf("sub:%d", userSubscriptionId)
	if cached, found, err := getSubscriptionPlanInfoCache().Get(cacheKey); err == nil && found {
		return &cached, nil
	}
	var sub UserSubscription
	if err := DB.Where("id = ?", userSubscriptionId).First(&sub).Error; err != nil {
		return nil, err
	}
	plan, err := getSubscriptionPlanByIdTx(nil, sub.PlanId)
	if err != nil {
		return nil, err
	}
	info := &SubscriptionPlanInfo{
		PlanId:    sub.PlanId,
		PlanTitle: plan.Title,
	}
	_ = getSubscriptionPlanInfoCache().SetWithTTL(cacheKey, *info, subscriptionPlanInfoCacheTTL())
	return info, nil
}

// addUserSubscriptionUsage adds delta to the usage of a subscription in one
// statement and reports whether it did: a positive delta only when the total
// (or, of an unlimited plan, the column) has room for all of it, a negative one
// down to 0. db may carry further conditions.
func addUserSubscriptionUsage(db *gorm.DB, userSubscriptionId int, delta int64) (bool, error) {
	query := db.Model(&UserSubscription{}).Where("id = ?", userSubscriptionId)
	used := gorm.Expr("CASE WHEN amount_used + ? < 0 THEN 0 ELSE amount_used + ? END", delta, delta)
	if delta > 0 {
		// Written so that no value of delta overflows.
		query = query.Where("amount_used <= (CASE WHEN amount_total > 0 THEN amount_total ELSE ? END) - ?", int64(math.MaxInt64), delta)
		used = gorm.Expr("amount_used + ?", delta)
	}
	result := query.Updates(map[string]any{"amount_used": used})
	return result.RowsAffected == 1, result.Error
}

// Update subscription used amount by delta (positive consume more, negative refund).
// It keeps the strict allowance check used for reservations and realtime usage.
func PostConsumeUserSubscriptionDelta(userSubscriptionId int, delta int64) error {
	if userSubscriptionId <= 0 {
		return errors.New("invalid userSubscriptionId")
	}
	if delta == 0 {
		return nil
	}
	return transact(func(tx *gorm.DB) error {
		if changed, err := addUserSubscriptionUsage(tx, userSubscriptionId, delta); err != nil || changed {
			return err
		}
		return postConsumeUserSubscriptionDeltaTx(tx, userSubscriptionId, delta)
	})
}

func postConsumeUserSubscriptionDeltaTx(tx *gorm.DB, userSubscriptionId int, delta int64) error {
	var sub UserSubscription
	if err := lockForUpdate(tx).
		Where("id = ?", userSubscriptionId).
		First(&sub).Error; err != nil {
		return err
	}
	newUsed := max(sub.AmountUsed+delta, 0)
	if delta > 0 && sub.AmountTotal > 0 && newUsed > sub.AmountTotal {
		return fmt.Errorf("%w, used=%d total=%d", ErrSubscriptionTotalExceeded, newUsed, sub.AmountTotal)
	}
	sub.AmountUsed = newUsed
	return saveUserSubscriptionColumnsTx(tx, &sub, "amount_used")
}

// ConsumeUserSubscriptionUpTo is SettleUserSubscriptionDelta for a charge.
func ConsumeUserSubscriptionUpTo(userSubscriptionId int, delta int64) (int64, error) {
	if delta <= 0 {
		return 0, errors.New("delta must be > 0")
	}
	return SettleUserSubscriptionDelta(userSubscriptionId, delta)
}

// SettleUserSubscriptionDelta applies a post-request settlement delta and
// returns the amount actually applied to AmountUsed. Unlike
// PostConsumeUserSubscriptionDelta, which refuses overruns during reservation,
// a positive delta that exceeds the remaining allowance fills the subscription
// to AmountTotal, so subsequent requests do not keep passing small pre-consumes
// on an unexhausted plan. The caller charges or logs the uncovered part. When
// the result is unknown (IsWriteResultUnknown), applied is the part in question.
func SettleUserSubscriptionDelta(userSubscriptionId int, delta int64) (applied int64, err error) {
	if userSubscriptionId <= 0 {
		return 0, errors.New("invalid userSubscriptionId")
	}
	if delta == 0 {
		return 0, nil
	}
	err = transact(func(tx *gorm.DB) (err error) {
		applied, err = settleUserSubscriptionTx(tx, userSubscriptionId, delta)
		if err == nil && applied == 0 {
			return errNothingToCommit
		}
		return err
	})
	if err != nil && !IsWriteResultUnknown(err) {
		return 0, err
	}
	return applied, err
}

// settleUserSubscriptionTx adds delta to amount_used, a charge only as far as
// there is room for it and a refund down to 0, and returns the part applied. In
// the usual case, all of a charge fits, it locks the row with the UPDATE
// directly before COMMIT.
func settleUserSubscriptionTx(tx *gorm.DB, userSubscriptionId int, delta int64) (int64, error) {
	if delta > 0 {
		if charged, err := addUserSubscriptionUsage(tx, userSubscriptionId, delta); err != nil || charged {
			return delta, err
		}
	}
	var sub UserSubscription
	if err := lockForUpdate(tx).
		Where("id = ?", userSubscriptionId).
		First(&sub).Error; err != nil {
		return 0, err
	}
	limit := sub.AmountTotal
	if limit <= 0 {
		limit = math.MaxInt64
	}
	room := max(limit-max(sub.AmountUsed, 0), 0)
	newUsed := max(sub.AmountUsed+min(delta, room), 0)
	applied := newUsed - sub.AmountUsed
	if applied == 0 {
		return 0, nil
	}
	sub.AmountUsed = newUsed
	return applied, saveUserSubscriptionColumnsTx(tx, &sub, "amount_used")
}
