package operation_setting

import (
	"math"
	"strconv"
	"sync"

	"github.com/QuantumNous/new-api/common"

	"github.com/shopspring/decimal"
)

// Option keys of the invite commission: the share of an invited user's top-ups,
// subscription payments and redemption codes that the inviter gets.
const (
	InviteCommissionPercentKey  = "InviteCommissionPercent"
	InviteCommissionCapQuotaKey = "InviteCommissionCapQuota"
	InviteCommissionCapScopeKey = "InviteCommissionCapScope"
	InviteCommissionSinceKey    = "InviteCommissionSince"
)

// InviteCommissionOptionKeys are the invite commission's options.
var InviteCommissionOptionKeys = []string{InviteCommissionPercentKey, InviteCommissionCapQuotaKey, InviteCommissionCapScopeKey, InviteCommissionSinceKey}

// What InviteCommissionCapQuota limits.
const (
	InviteCommissionCapPerRecharge = "recharge" // the commission of one recharge
	InviteCommissionCapPerInvitee  = "invitee"  // all commissions from one invited user
	InviteCommissionCapPerInviter  = "inviter"  // all commissions of one inviter
)

const (
	inviteCommissionMaxRateBp = 10000
	inviteCommissionMaxSince  = 253402300799 // the end of the year 9999
)

// InviteCommissionSettings are the invite commission's options.
type InviteCommissionSettings struct {
	RateBp   int    // basis points of the recharge; 0 turns the commission off
	CapQuota int64  // 0 = no cap
	CapScope string // one of InviteCommissionCapPer*
	// Since is a Unix time: only the recharges of invited users who signed up
	// at or after it pay a commission. 0 = all invited users.
	Since int64
}

var (
	inviteCommissionMu sync.RWMutex
	// Since starts as this node's start, until the time the master node stored
	// is loaded (model.InitInviteCommissionSince): a node that has not read it
	// must not pay for the users invited before.
	inviteCommissionSettings = InviteCommissionSettings{RateBp: 500, CapScope: InviteCommissionCapPerRecharge, Since: common.GetTimestamp()}
)

// GetInviteCommissionSettings returns this node's invite commission options.
func GetInviteCommissionSettings() InviteCommissionSettings {
	inviteCommissionMu.RLock()
	defer inviteCommissionMu.RUnlock()
	return inviteCommissionSettings
}

// SetInviteCommissionSettings replaces this node's invite commission options.
func SetInviteCommissionSettings(settings InviteCommissionSettings) {
	inviteCommissionMu.Lock()
	defer inviteCommissionMu.Unlock()
	inviteCommissionSettings = settings
}

// Percent is the rate as the options store it, for example 5 or 7.25.
func (settings InviteCommissionSettings) Percent() float64 {
	return decimal.New(int64(settings.RateBp), -2).InexactFloat64()
}

// parseInviteCommissionRateBp reads a percentage of 0 to 100 with at most two
// decimals, so the percentage the pages show is the one that is paid.
func parseInviteCommissionRateBp(value string) (int, bool) {
	percent, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(percent) || percent < 0 || percent > inviteCommissionMaxRateBp/100 {
		return 0, false
	}
	rateBp := math.Round(percent * 100)
	if math.Abs(percent*100-rateBp) > 1e-9 {
		return 0, false
	}
	return int(rateBp), true
}

// validateInviteCommissionOption checks an invite commission option before it
// is saved. Keys it does not know are accepted.
func validateInviteCommissionOption(key string, value string) error {
	switch key {
	case InviteCommissionPercentKey:
		if _, ok := parseInviteCommissionRateBp(value); !ok {
			return common.NewMessage("Commission rate must be a number between 0 and 100 with at most 2 decimal places")
		}
	case InviteCommissionCapQuotaKey:
		quota, err := strconv.ParseInt(value, 10, 64)
		if err != nil || quota < 0 || quota > common.MaxWalletQuota {
			return common.NewMessage("Commission cap must be an integer between 0 and {{max}}", map[string]any{"max": common.MaxWalletQuota})
		}
	case InviteCommissionCapScopeKey:
		if value != InviteCommissionCapPerRecharge && value != InviteCommissionCapPerInvitee && value != InviteCommissionCapPerInviter {
			return common.NewMessage("Invalid commission cap scope")
		}
	case InviteCommissionSinceKey:
		since, err := strconv.ParseInt(value, 10, 64)
		if err != nil || since < 0 || since > inviteCommissionMaxSince {
			return common.NewMessage("Invalid commission start time")
		}
	}
	return nil
}

// ApplyInviteCommissionOption applies a saved invite commission option on this
// node. A value that does not validate (a hand-edited row) keeps the current
// one, so it can neither raise the rate nor lift the cap.
func ApplyInviteCommissionOption(key string, value string) {
	if validateInviteCommissionOption(key, value) != nil {
		common.SysError(common.LogText("ignored the invalid value %q of option %s", value, key))
		return
	}
	inviteCommissionMu.Lock()
	defer inviteCommissionMu.Unlock()
	switch key {
	case InviteCommissionPercentKey:
		inviteCommissionSettings.RateBp, _ = parseInviteCommissionRateBp(value)
	case InviteCommissionCapQuotaKey:
		inviteCommissionSettings.CapQuota, _ = strconv.ParseInt(value, 10, 64)
	case InviteCommissionCapScopeKey:
		inviteCommissionSettings.CapScope = value
	case InviteCommissionSinceKey:
		inviteCommissionSettings.Since, _ = strconv.ParseInt(value, 10, 64)
	}
}
