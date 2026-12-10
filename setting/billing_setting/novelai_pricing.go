package billing_setting

import (
	"math"
	"strings"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// ---------------------------------------------------------------------------
// NovelAI price table (root-admin configurable)
// DB key: novelai_pricing (one JSON object, see NovelAIPricing)
//
// While enabled, a request served by a NovelAI channel, and a request for a
// nai-diffusion-* model on any channel, is billed by this table instead of
// the model's own price (per-call, ratio or expression): the channel adaptor
// computes the bill of what it sends and what NovelAI generated, and the host
// reserves and settles it through relaycommon.ProviderBill (see
// service/provider_bill.go for the adaptor's API). Prices are
// USD, like model prices; the console shows them in the site's currency.
// The bill is multiplied by the group ratio, floored at MinGroupRatio; a
// group ratio of exactly 0 (an explicitly free group) stays 0.
//
// Until the option is first saved, the prices are the operator's yuan
// amounts below converted at the site's USDExchangeRate, so a CNY site shows
// exactly those amounts; once saved, the stored USD values apply.
//
// The table also holds the site default of "free allowance only"
// (free_only, off by default): the NovelAI requests of a token that follows
// it, or that chose it itself (Token.NovelAIAnlas), never spend Anlas,
// whether or not the table is enabled (relay/channel/novelai/free_only.go).
// ---------------------------------------------------------------------------

// NovelAIPricingOptionKey is the option holding the NovelAI price table.
const NovelAIPricingOptionKey = "novelai_pricing"

// novelAIModelPrefix names the models the NovelAI price table prices on any
// channel: NovelAI's image models, inpainting models included.
const novelAIModelPrefix = "nai-diffusion-"

// Upper bounds a saved price must stay within, in USD: per item (an image, a
// reference, an upscale) and per Anlas.
const (
	maxNovelAIItemPriceUSD  = 5.0
	maxNovelAIAnlasPriceUSD = 0.5
)

// Default prices in yuan (the operator's table), converted to USD at the
// site's exchange rate until the option is saved. 0.0225 yuan per Anlas
// reproduces the table's Anlas rows and, at the 0.8 group floor, equals the
// worst credible cost of an Anlas (0.018 yuan): no margin there.
const (
	defaultNovelAIUnlimitedImageCNY   = 0.02
	defaultNovelAIV5MediumImageCNY    = 0.06
	defaultNovelAIV5ImageCNY          = 0.10
	defaultNovelAIV5LongImageCNY      = 0.12
	defaultNovelAIPreciseReferenceCNY = 0.12
	defaultNovelAIUpscaleCNY          = 0.09
	defaultNovelAIAnlasCNY            = 0.0225
	defaultNovelAIMinGroupRatio       = 0.8
	// fallbackUSDExchangeRate converts the defaults while the site's rate is
	// not a positive number.
	fallbackUSDExchangeRate = 7.3
)

// NovelAIPricing is the NovelAI price table. Prices are USD before the group
// ratio.
type NovelAIPricing struct {
	// Enabled prices NovelAI requests by this table.
	Enabled bool `json:"enabled"`
	// UnlimitedImage is the free-shape image of V4.5, V4, V3 and Furry (and
	// of V5 Curated infill, which runs on V4.5 Curated inpainting).
	UnlimitedImage float64 `json:"unlimited_image"`
	// V5MediumImage is the free-shape V5 Full Medium image (at most 14
	// steps, no Precise Reference).
	V5MediumImage float64 `json:"v5_medium_image"`
	// V5Image is the free-shape V5 Full or Curated image at 23 steps or
	// fewer, and the V5 Full Medium image at 15 to 23 steps or with Precise
	// Reference at 23 steps or fewer.
	V5Image float64 `json:"v5_image"`
	// V5LongImage is the free-shape V5 Full, Curated or Full Medium image at
	// 24 to 28 steps. A request that sets no steps is priced at 28, except V5
	// Full Medium on the chat and OpenAI image routes, which always send it
	// at 14.
	V5LongImage float64 `json:"v5_long_image"`
	// PreciseReference is one reference image for one generated image.
	PreciseReference float64 `json:"precise_reference"`
	// Upscale is one 2x upscale actually applied.
	Upscale float64 `json:"upscale"`
	// Anlas is one Anlas of everything else that spends Anlas.
	Anlas float64 `json:"anlas"`
	// MinGroupRatio is the lowest group ratio a NovelAI bill is multiplied
	// by; a ratio of exactly 0 stays 0.
	MinGroupRatio float64 `json:"min_group_ratio"`
	// EditsFreeOnOpus prices img2img and infill within the free shape at the
	// model's free-shape class (true) or by Anlas (false).
	EditsFreeOnOpus bool `json:"edits_free_on_opus"`
	// FreeOnly is the site default of the tokens that follow it: their
	// NovelAI requests use NovelAI Opus's free allowance only, never Anlas
	// (FreeOnlyFor). It applies whether or not the table is enabled.
	FreeOnly bool `json:"free_only"`
}

// NovelAIPublicPricing is the part of the table the public pricing page
// shows (GET /api/pricing): the prices, and the group ratio floor the page
// applies to the nai-diffusion-* models' group prices.
type NovelAIPublicPricing struct {
	Enabled          bool    `json:"enabled"`
	UnlimitedImage   float64 `json:"unlimited_image"`
	V5MediumImage    float64 `json:"v5_medium_image"`
	V5Image          float64 `json:"v5_image"`
	V5LongImage      float64 `json:"v5_long_image"`
	PreciseReference float64 `json:"precise_reference"`
	Upscale          float64 `json:"upscale"`
	Anlas            float64 `json:"anlas"`
	MinGroupRatio    float64 `json:"min_group_ratio"`
}

// savedNovelAIPricing is the stored table, nil until the option is saved.
var savedNovelAIPricing atomic.Pointer[NovelAIPricing]

// DefaultNovelAIPricing is the table in effect until the option is saved:
// the operator's yuan prices at the site's current USD exchange rate.
func DefaultNovelAIPricing() NovelAIPricing {
	rate := operation_setting.USDExchangeRate
	if !(rate > 0) || math.IsInf(rate, 0) {
		rate = fallbackUSDExchangeRate
	}
	return NovelAIPricing{
		Enabled:          true,
		UnlimitedImage:   defaultNovelAIUnlimitedImageCNY / rate,
		V5MediumImage:    defaultNovelAIV5MediumImageCNY / rate,
		V5Image:          defaultNovelAIV5ImageCNY / rate,
		V5LongImage:      defaultNovelAIV5LongImageCNY / rate,
		PreciseReference: defaultNovelAIPreciseReferenceCNY / rate,
		Upscale:          defaultNovelAIUpscaleCNY / rate,
		Anlas:            defaultNovelAIAnlasCNY / rate,
		MinGroupRatio:    defaultNovelAIMinGroupRatio,
		EditsFreeOnOpus:  true,
	}
}

// GetNovelAIPricing returns the NovelAI price table in effect.
func GetNovelAIPricing() NovelAIPricing {
	if saved := savedNovelAIPricing.Load(); saved != nil {
		return *saved
	}
	return DefaultNovelAIPricing()
}

// NovelAIPricingJSON is the option's value as GET /api/option shows it: the
// table in effect, the defaults while it was never saved.
func NovelAIPricingJSON() string {
	encoded, err := common.Marshal(GetNovelAIPricing())
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

// ParseNovelAIPricing reads a stored or submitted table onto the defaults
// (a member left out keeps its default) and validates it.
func ParseNovelAIPricing(value string) (NovelAIPricing, error) {
	return parseNovelAIPricingOnto(DefaultNovelAIPricing(), value)
}

// ValidateNovelAIPricingJSON validates a value before it is stored.
func ValidateNovelAIPricingJSON(value string) error {
	_, err := ParseNovelAIPricing(value)
	return err
}

// NormalizeNovelAIPricingJSON is the value a settings save stores: the
// submitted members over the table in effect, every member written out.
func NormalizeNovelAIPricingJSON(value string) (string, error) {
	pricing, err := parseNovelAIPricingOnto(GetNovelAIPricing(), value)
	if err != nil {
		return "", err
	}
	encoded, err := common.Marshal(pricing)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// LoadNovelAIPricing applies a stored value. An invalid value is logged and
// leaves the table in effect unchanged.
func LoadNovelAIPricing(value string) {
	pricing, err := ParseNovelAIPricing(value)
	if err != nil {
		common.SysError(common.LogText("failed to load the NovelAI price table, keeping the one in effect: %s", err.Error()))
		return
	}
	savedNovelAIPricing.Store(&pricing)
}

// ResetNovelAIPricingForTest forgets the stored table, so the defaults apply
// again.
func ResetNovelAIPricingForTest() {
	savedNovelAIPricing.Store(nil)
}

func parseNovelAIPricingOnto(base NovelAIPricing, value string) (NovelAIPricing, error) {
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return NovelAIPricing{}, common.NewMessage("The NovelAI price table must be a JSON object")
	}
	pricing := base
	if err := common.UnmarshalJsonStr(value, &pricing); err != nil {
		return NovelAIPricing{}, common.NewMessage("The NovelAI price table must be a JSON object")
	}
	if err := pricing.Validate(); err != nil {
		return NovelAIPricing{}, err
	}
	return pricing, nil
}

// Validate checks every price is a finite number above 0 within its cap,
// and the group floor is within 0 and 1.
func (p NovelAIPricing) Validate() error {
	for _, price := range []struct {
		field string
		value float64
		max   float64
	}{
		{"unlimited_image", p.UnlimitedImage, maxNovelAIItemPriceUSD},
		{"v5_medium_image", p.V5MediumImage, maxNovelAIItemPriceUSD},
		{"v5_image", p.V5Image, maxNovelAIItemPriceUSD},
		{"v5_long_image", p.V5LongImage, maxNovelAIItemPriceUSD},
		{"precise_reference", p.PreciseReference, maxNovelAIItemPriceUSD},
		{"upscale", p.Upscale, maxNovelAIItemPriceUSD},
		{"anlas", p.Anlas, maxNovelAIAnlasPriceUSD},
	} {
		if !(price.value > 0 && price.value <= price.max) {
			return common.NewMessage("The NovelAI price {{field}} must be greater than 0 and at most {{max}} USD", map[string]any{"field": price.field, "max": price.max})
		}
	}
	if !(p.MinGroupRatio >= 0 && p.MinGroupRatio <= 1) {
		return common.NewMessage("The NovelAI minimum group ratio must be between 0 and 1")
	}
	return nil
}

// FreeOnlyFor tells that the NovelAI requests of a token whose NovelAI Anlas
// choice is tokenChoice (common.TokenNovelAIAnlas*) use NovelAI's free
// allowance only: the token's own choice, or the site default (FreeOnly) for
// a token that follows it ("") and for any value the token cannot hold.
func (p NovelAIPricing) FreeOnlyFor(tokenChoice string) bool {
	switch tokenChoice {
	case common.TokenNovelAIAnlasFreeOnly:
		return true
	case common.TokenNovelAIAnlasAllow:
		return false
	}
	return p.FreeOnly
}

// BilledGroupRatio is the group ratio a NovelAI bill is multiplied by under
// this table's floor (see the function BilledGroupRatio).
func (p NovelAIPricing) BilledGroupRatio(groupRatio float64) float64 {
	return BilledGroupRatio(groupRatio, p.MinGroupRatio)
}

// BilledGroupRatio is the group ratio a NovelAI bill is multiplied by: the
// request's ratio (the user-group special ratio when it applies, as
// HandleGroupRatio resolves it), raised to minGroupRatio. A ratio of exactly
// 0, an explicitly free group, stays 0; a negative or NaN ratio, which no
// valid setting gives, is billed at the floor.
func BilledGroupRatio(groupRatio, minGroupRatio float64) float64 {
	if groupRatio == 0 {
		return 0
	}
	if !(groupRatio >= minGroupRatio) {
		return minGroupRatio
	}
	return groupRatio
}

// Public is the part of the table the pricing page shows.
func (p NovelAIPricing) Public() NovelAIPublicPricing {
	return NovelAIPublicPricing{
		Enabled:          p.Enabled,
		UnlimitedImage:   p.UnlimitedImage,
		V5MediumImage:    p.V5MediumImage,
		V5Image:          p.V5Image,
		V5LongImage:      p.V5LongImage,
		PreciseReference: p.PreciseReference,
		Upscale:          p.Upscale,
		Anlas:            p.Anlas,
		MinGroupRatio:    p.MinGroupRatio,
	}
}

// ModelImagePrice is the price the pricing page lists for one image of a
// nai-diffusion-* model, its normal free-shape image: V5 Full Medium at the
// V5 Medium price, the other V5 models at the 24-28 step price (requests
// default to 28 steps), every other NovelAI model at the unlimited price.
// ok is false for a model the table does not price.
func (p NovelAIPricing) ModelImagePrice(model string) (price float64, ok bool) {
	if !IsNovelAIModel(model) {
		return 0, false
	}
	switch {
	case strings.HasPrefix(model, "nai-diffusion-5-full-medium"):
		return p.V5MediumImage, true
	case strings.HasPrefix(model, "nai-diffusion-5-"):
		return p.V5LongImage, true
	default:
		return p.UnlimitedImage, true
	}
}

// IsNovelAIModel reports a model name the NovelAI price table prices on any
// channel: nai-diffusion-*, inpainting models included.
func IsNovelAIModel(model string) bool {
	return strings.HasPrefix(model, novelAIModelPrefix)
}

// Kinds of the NovelAI bill's items (relaycommon.ProviderBillItem.Kind).
// The first six are priced by the table member of the same name; the others
// by Anlas.
const (
	NovelAIItemUnlimitedImage   = "unlimited_image"
	NovelAIItemV5MediumImage    = "v5_medium_image"
	NovelAIItemV5Image          = "v5_image"
	NovelAIItemV5LongImage      = "v5_long_image"
	NovelAIItemPreciseReference = "precise_reference"
	NovelAIItemUpscale          = "upscale"
	// NovelAIItemExtraImage is an image after the first of a free-shape call.
	NovelAIItemExtraImage = "extra_image"
	// NovelAIItemFullPriceImage is an image of a call outside the free shape
	// (larger canvas, more steps, Enhance Max, no V5 allowance, an account
	// not known to be on Opus, an edit priced by Anlas).
	NovelAIItemFullPriceImage = "full_price_image"
	// NovelAIItemVibe is a vibe reference NovelAI charges for (encoding, or
	// past the fourth).
	NovelAIItemVibe = "vibe"
	// NovelAIItemHD is one image the HD pass enhanced.
	NovelAIItemHD = "hd"
)

// novelAIItemNotes are the consume log lines of the bill's items: console
// message keys, translated by the web console. They never name Anlas: the
// account's Anlas are the operator's business.
var novelAIItemNotes = map[string]string{
	NovelAIItemUnlimitedImage:   "Image ×{{count}}",
	NovelAIItemV5MediumImage:    "V5 Medium image ×{{count}}",
	NovelAIItemV5Image:          "V5 image ×{{count}}",
	NovelAIItemV5LongImage:      "V5 image (24 steps or more) ×{{count}}",
	NovelAIItemPreciseReference: "Precise Reference ×{{count}}",
	NovelAIItemUpscale:          "Upscale ×{{count}}",
	NovelAIItemExtraImage:       "Extra image ×{{count}}",
	NovelAIItemFullPriceImage:   "Full-price image ×{{count}}",
	NovelAIItemVibe:             "Extra vibe reference ×{{count}}",
	NovelAIItemHD:               "HD ×{{count}}",
}

// NovelAIBillItem is one line of a NovelAI bill: count units of kind at
// unitUSD each, anlas the Anlas behind the line (admin log only). The consume
// log shows the kind's note; a kind without one shows nothing.
func NovelAIBillItem(kind string, count int, unitUSD float64, anlas int) relaycommon.ProviderBillItem {
	item := relaycommon.ProviderBillItem{Kind: kind, Count: count, UnitUSD: unitUSD, Anlas: anlas}
	if key, ok := novelAIItemNotes[kind]; ok {
		item.Note = common.NewMessage(key, map[string]any{"count": count})
	}
	return item
}
