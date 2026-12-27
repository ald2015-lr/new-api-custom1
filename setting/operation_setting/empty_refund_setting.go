package operation_setting

import (
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// EmptyRefundOptionPrefix starts the option keys of the empty response refund:
// users get back the wallet quota of requests that returned no output.
const EmptyRefundOptionPrefix = "empty_refund_setting."

const (
	// EmptyRefundMaxDays bounds how far back a refund looks.
	EmptyRefundMaxDays = 365
	// EmptyRefundDefaultDays is how far back it looks unless that was set.
	EmptyRefundDefaultDays             = 90
	emptyRefundMaxAbortedWait          = 3600
	emptyRefundMaxExcludedModelsLength = 2000
)

// EmptyRefundSetting is the empty response refund's options.
type EmptyRefundSetting struct {
	Enabled         bool  `json:"enabled"`
	MaxDays         int   `json:"max_days"`
	DailyLimitQuota int64 `json:"daily_limit_quota"` // per user and Beijing day
	StartTime       int64 `json:"start_time"`        // requests before this Unix time are never refunded; 0 = not set yet
	RefundRefused   bool  `json:"refund_refused"`    // answers the model refused or a content filter blocked
	RefundAborted   bool  `json:"refund_aborted"`    // streams the client left before any output
	// AbortedWaitSeconds: with RefundAborted off, such a stream is refunded all
	// the same when the client had waited this long. Whoever closes requests on
	// purpose does not wait; whoever gave up on a silent model did. 0 = none.
	AbortedWaitSeconds int    `json:"aborted_wait_seconds"`
	ExcludedModels     string `json:"excluded_models"` // one part of a model name per line
}

var (
	emptyRefundMu      sync.RWMutex
	emptyRefundSetting = EmptyRefundSetting{
		MaxDays:            EmptyRefundDefaultDays,
		DailyLimitQuota:    150_000_000, // $300 at the default quota per unit
		RefundRefused:      true,
		AbortedWaitSeconds: 30,
	}
)

func init() {
	config.GlobalConfig.Register("empty_refund_setting", &emptyRefundSetting)
}

// GetEmptyRefundSetting returns this node's empty response refund options.
func GetEmptyRefundSetting() EmptyRefundSetting {
	emptyRefundMu.RLock()
	defer emptyRefundMu.RUnlock()
	return emptyRefundSetting
}

// Active reports whether users can ask for refunds. Without a start time they
// cannot: the first refund would pay again what an old refund site had paid.
func (s EmptyRefundSetting) Active() bool {
	return s.Enabled && s.StartTime > 0
}

// SetEmptyRefundSetting replaces this node's empty response refund options.
func SetEmptyRefundSetting(setting EmptyRefundSetting) {
	emptyRefundMu.Lock()
	defer emptyRefundMu.Unlock()
	emptyRefundSetting = setting
}

func IsEmptyRefundOptionKey(key string) bool {
	return strings.HasPrefix(key, EmptyRefundOptionPrefix)
}

// ValidateEmptyRefundOption checks an option of the empty response refund
// before it is saved.
func ValidateEmptyRefundOption(key string, value string) error {
	number, err := strconv.ParseInt(value, 10, 64)
	switch strings.TrimPrefix(key, EmptyRefundOptionPrefix) {
	case "enabled", "refund_refused", "refund_aborted":
		if value != "true" && value != "false" {
			return common.NewMessage("Value must be true or false")
		}
	case "max_days":
		if err != nil || number < 1 || number > EmptyRefundMaxDays {
			return common.NewMessage("The refund period must be an integer between 1 and {{max}} days", map[string]any{"max": EmptyRefundMaxDays})
		}
	case "daily_limit_quota":
		if err != nil || number < 1 || number > common.MaxWalletQuota {
			return common.NewMessage("The daily refund limit must be an integer between 1 and {{max}}", map[string]any{"max": common.MaxWalletQuota})
		}
	case "start_time":
		if err != nil || number < 0 || number > inviteCommissionMaxSince {
			return common.NewMessage("Invalid refund start time")
		}
	case "aborted_wait_seconds":
		if err != nil || number < 0 || number > emptyRefundMaxAbortedWait {
			return common.NewMessage("The waiting time must be an integer between 0 and {{max}} seconds", map[string]any{"max": emptyRefundMaxAbortedWait})
		}
	case "excluded_models":
		if utf8.RuneCountInString(value) > emptyRefundMaxExcludedModelsLength {
			return common.NewMessage("The excluded models can have at most {{max}} characters", map[string]any{"max": emptyRefundMaxExcludedModelsLength})
		}
	default:
		return common.NewMessage("Invalid parameters")
	}
	return nil
}

// LoadEmptyRefundOption applies a saved option on this node. A value that does
// not validate (a hand-edited row) keeps the current one.
func LoadEmptyRefundOption(key string, value string) {
	if ValidateEmptyRefundOption(key, value) != nil {
		common.SysError(common.LogText("ignored the invalid value %q of option %s", value, key))
		return
	}
	emptyRefundMu.Lock()
	defer emptyRefundMu.Unlock()
	_ = config.UpdateConfigFromMap(&emptyRefundSetting, map[string]string{strings.TrimPrefix(key, EmptyRefundOptionPrefix): value})
}
