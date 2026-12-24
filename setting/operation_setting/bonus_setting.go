package operation_setting

import (
	"math"
	"strconv"

	"github.com/QuantumNous/new-api/common"
)

// Option keys of the check-in, invite reward and invite abuse settings that
// need validation.
const (
	CheckinPaidThresholdQuotaOptionKey   = "checkin_setting.paid_threshold_quota"
	CheckinPaidMultiplierOptionKey       = "checkin_setting.paid_multiplier"
	CheckinFreeExpireDaysOptionKey       = "checkin_setting.free_expire_days"
	CheckinPaidExpireDaysOptionKey       = "checkin_setting.paid_expire_days"
	CheckinExpireOnlyWhenUnusedOptionKey = "checkin_setting.expire_only_when_unused"
	InviteRechargeThresholdQuotaKey      = "InviteRechargeThresholdQuota"
	InviteRewardExpireDaysKey            = "InviteRewardExpireDays"
	InviteRewardExpireOnlyWhenUnusedKey  = "InviteRewardExpireOnlyWhenUnused"
	InviteAbuseBanEnabledKey             = "InviteAbuseBanEnabled"
	InviteAbuseBanThresholdKey           = "InviteAbuseBanThreshold"
	InviteAbuseBanMinRedeemQuotaKey      = "InviteAbuseBanMinRedeemQuota"
	InviteAbuseBanExemptPaidInviterKey   = "InviteAbuseBanExemptPaidInviter"
)

// InviteAbuseBanOptionKeys are the invite abuse rule's options.
var InviteAbuseBanOptionKeys = []string{
	InviteAbuseBanEnabledKey, InviteAbuseBanThresholdKey, InviteAbuseBanMinRedeemQuotaKey, InviteAbuseBanExemptPaidInviterKey,
}

const (
	bonusMaxExpireDays         = 3650
	bonusMaxPaidMultiplier     = 100
	inviteAbuseBanMaxThreshold = 100000
)

// ValidateBonusOption checks a check-in, invite reward, invite commission or
// invite abuse option before it is saved. Keys it does not know are accepted.
func ValidateBonusOption(key string, value string) error {
	switch key {
	case CheckinPaidThresholdQuotaOptionKey, InviteRechargeThresholdQuotaKey:
		quota, err := strconv.ParseInt(value, 10, 64)
		if err != nil || quota < 0 || quota > common.MaxWalletQuota {
			return common.NewMessage("Quota threshold must be an integer between 0 and {{max}}", map[string]any{"max": common.MaxWalletQuota})
		}
	case CheckinPaidMultiplierOptionKey:
		// At most two decimals, so the multiplier the pages show (rounded to two
		// decimals) is the one the reward is computed with.
		multiplier, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier < 1 || multiplier > bonusMaxPaidMultiplier ||
			math.Abs(multiplier*100-math.Round(multiplier*100)) > 1e-9 {
			return common.NewMessage("Paid check-in multiplier must be a number between 1 and 100 with at most 2 decimal places")
		}
	case CheckinFreeExpireDaysOptionKey, CheckinPaidExpireDaysOptionKey, InviteRewardExpireDaysKey:
		days, err := strconv.Atoi(value)
		if err != nil || days < 0 || days > bonusMaxExpireDays {
			return common.NewMessage("Expiry days must be an integer between 0 and 3650")
		}
	case CheckinExpireOnlyWhenUnusedOptionKey, InviteRewardExpireOnlyWhenUnusedKey, InviteAbuseBanEnabledKey, InviteAbuseBanExemptPaidInviterKey:
		if value != "true" && value != "false" {
			return common.NewMessage("Value must be true or false")
		}
	case InviteAbuseBanThresholdKey:
		threshold, err := strconv.Atoi(value)
		if err != nil || threshold < 1 || threshold > inviteAbuseBanMaxThreshold {
			return common.NewMessage("Invite count threshold must be an integer between 1 and 100000")
		}
	case InviteAbuseBanMinRedeemQuotaKey:
		quota, err := strconv.ParseInt(value, 10, 64)
		if err != nil || quota < 0 || quota > common.MaxWalletQuota {
			return common.NewMessage("Minimum redeemed quota must be a non-negative integer")
		}
	}
	return validateInviteCommissionOption(key, value)
}
