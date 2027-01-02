package operation_setting

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/Calcium-Ion/go-epay/epay"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// AmountList is a list of top-up amounts. An order has a whole amount, but older
// versions of the settings page stored decimal ones as well, so the list is
// read without the entries that are no whole number.
type AmountList []int

func (list *AmountList) UnmarshalJSON(data []byte) error {
	amounts, _, err := ParseAmountList(data)
	if err != nil {
		return err
	}
	*list = amounts
	return nil
}

// ParseAmountList returns the amounts of a stored list and, as they are
// written there, the entries that AmountList leaves out.
func ParseAmountList(data []byte) (amounts AmountList, ignored []string, err error) {
	var items []json.RawMessage
	if err := common.Unmarshal(data, &items); err != nil {
		return nil, nil, err
	}
	amounts = make(AmountList, 0, len(items))
	for _, item := range items {
		var amount float64
		isNumber := common.GetJsonType(item) == "number" && common.Unmarshal(item, &amount) == nil
		if !isNumber || amount != math.Trunc(amount) || math.Abs(amount) > common.MaxWalletQuota {
			ignored = append(ignored, string(item))
			continue
		}
		amounts = append(amounts, int(amount))
	}
	return amounts, ignored, nil
}

type PaymentSetting struct {
	AmountOptions  AmountList      `json:"amount_options"`
	AmountDiscount map[int]float64 `json:"amount_discount"` // 充值金额对应的折扣，例如 100 元 0.9 表示 100 元充值享受 9 折优惠

	// OrderPriceMinutes is how long an unpaid top-up order keeps the price it
	// was placed at. Paid later, it is settled by the price at payment.
	OrderPriceMinutes int `json:"order_price_minutes"`

	ComplianceConfirmed    bool   `json:"compliance_confirmed"`
	ComplianceTermsVersion string `json:"compliance_terms_version"`
	ComplianceConfirmedAt  int64  `json:"compliance_confirmed_at"`
	ComplianceConfirmedBy  int    `json:"compliance_confirmed_by"`
	ComplianceConfirmedIP  string `json:"compliance_confirmed_ip"`

	// 易支付签名方式：MD5 使用 EpayKey；RSA 使用商户私钥签名请求、平台公钥验证回调。
	EpaySignType           string `json:"epay_sign_type"`
	EpayMerchantPrivateKey string `json:"epay_merchant_private_key"`
	EpayPlatformPublicKey  string `json:"epay_platform_public_key"`
	// EpayAutoCheck asks Epay about unpaid orders, and credits those it reports
	// as paid, for payments whose notification got lost.
	EpayAutoCheck bool `json:"epay_auto_check"`
}

const CurrentComplianceTermsVersion = "v1"

const AmountOptionsOptionKey = "payment_setting.amount_options"

const (
	OrderPriceMinutesOptionKey = "payment_setting.order_price_minutes"
	// MaxOrderPriceMinutes is 30 days.
	MaxOrderPriceMinutes = 30 * 24 * 60
)

const (
	EpaySignTypeMD5 = "MD5"
	EpaySignTypeRSA = "RSA"

	EpaySignTypeOptionKey           = "payment_setting.epay_sign_type"
	EpayMerchantPrivateKeyOptionKey = "payment_setting.epay_merchant_private_key"
	EpayPlatformPublicKeyOptionKey  = "payment_setting.epay_platform_public_key"
)

// 默认配置
var paymentSetting = PaymentSetting{
	AmountOptions:  []int{10, 20, 50, 100, 200, 500},
	AmountDiscount: map[int]float64{},

	OrderPriceMinutes: 5,
	// 没有保存过签名方式的站点按 MD5 运行，升级后行为不变。
	EpaySignType: EpaySignTypeMD5,

	EpayAutoCheck: true,
}

func init() {
	// 注册到全局配置管理器
	config.GlobalConfig.Register("payment_setting", &paymentSetting)
}

func GetPaymentSetting() *PaymentSetting {
	return &paymentSetting
}

func ValidateOrderPriceMinutes(value string) error {
	if minutes, err := strconv.Atoi(value); err != nil || minutes < 0 || minutes > MaxOrderPriceMinutes {
		return common.NewMessage("The minutes an unpaid order keeps its price must be a whole number from 0 to {{max}}", map[string]any{"max": MaxOrderPriceMinutes})
	}
	return nil
}

func IsPaymentComplianceConfirmed() bool {
	return paymentSetting.ComplianceConfirmed &&
		paymentSetting.ComplianceTermsVersion == CurrentComplianceTermsVersion
}

// ValidateEpaySignOptions checks the changes of one save to the Epay signing
// settings, together with the saved ones. While RSA is active, both keys must
// parse; under MD5 only a newly entered key is checked.
func ValidateEpaySignOptions(values map[string]string) error {
	signType, signTypeChanged := values[EpaySignTypeOptionKey]
	privateKey, privateKeyChanged := values[EpayMerchantPrivateKeyOptionKey]
	publicKey, publicKeyChanged := values[EpayPlatformPublicKeyOptionKey]
	if !signTypeChanged && !privateKeyChanged && !publicKeyChanged {
		return nil
	}
	if signTypeChanged && signType != EpaySignTypeMD5 && signType != EpaySignTypeRSA {
		return common.NewMessage("Epay signature type must be MD5 or RSA")
	}
	// Saved values are written under OptionMapRWMutex by the option update path.
	common.OptionMapRWMutex.RLock()
	if !signTypeChanged {
		signType = paymentSetting.EpaySignType
	}
	if !privateKeyChanged {
		privateKey = paymentSetting.EpayMerchantPrivateKey
	}
	if !publicKeyChanged {
		publicKey = paymentSetting.EpayPlatformPublicKey
	}
	common.OptionMapRWMutex.RUnlock()
	rsaActive := signType == EpaySignTypeRSA
	if rsaActive || privateKeyChanged && strings.TrimSpace(privateKey) != "" {
		if _, err := epay.ParseRSAPrivateKey(privateKey); err != nil {
			return common.NewMessage("The Epay merchant private key is missing or invalid")
		}
	}
	if rsaActive || publicKeyChanged && strings.TrimSpace(publicKey) != "" {
		if _, err := epay.ParseRSAPublicKey(publicKey); err != nil {
			return common.NewMessage("The Epay platform public key is missing or invalid")
		}
	}
	return nil
}
