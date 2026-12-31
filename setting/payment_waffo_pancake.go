package setting

import (
	"regexp"

	"github.com/QuantumNous/new-api/common"
)

// Waffo Pancake hosted checkout configuration. Gateway is enabled once
// MerchantID + PrivateKey + ProductID are populated (no separate Enabled
// flag, matching Stripe / Creem). StoreID + ProductID are operator-bound
// via SaveWaffoPancakeConfig.
var (
	WaffoPancakeMerchantID string
	WaffoPancakePrivateKey string
	WaffoPancakeReturnURL  string
	WaffoPancakeUnitPrice  float64 = 1.0
	WaffoPancakeMinTopUp   int     = 50
	WaffoPancakeStoreID    string
	WaffoPancakeProductID  string

	// 手续费转嫁：开启后向用户收取的金额会上浮，
	// 使得扣除 Waffo 手续费后商户净收入等于原始标价。
	WaffoPancakeFeePassThrough bool    = true
	WaffoPancakeFeeRate        float64 = 0.039
	WaffoPancakeFeeFixed       float64 = 3.6 // 0.5 美元按 7.2 汇率折算成人民币
)

var waffoPancakeMerchantIDFormat = regexp.MustCompile(`^MER_[0-9A-Za-z]{22}$`)

// CheckWaffoPancakeMerchantID refuses what the Waffo Pancake SDK would not take
// as a merchant id. The SDK quotes the value in its error, and it may be the
// private key pasted into the wrong field; this error repeats nothing.
func CheckWaffoPancakeMerchantID(merchantID string) error {
	if !waffoPancakeMerchantIDFormat.MatchString(merchantID) {
		return common.NewMessage("The Merchant ID must be MER_ followed by 22 letters and digits. Check that the private key is not in this field")
	}
	return nil
}
