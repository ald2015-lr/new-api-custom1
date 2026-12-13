package novelai

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
)

const (
	// imageHost is NovelAI's image host. It also serves the account API:
	// NovelAI retired /user/* on api.novelai.net, which now answers every
	// call with 400 "update to the image URL".
	imageHost = "image.novelai.net"

	// subscriptionPath answers the account's tier and Anlas for its API token
	// without spending any.
	subscriptionPath = "/user/subscription"

	// subscriptionResponseLimit bounds the account response read: a NovelAI
	// subscription is well under 1 KiB.
	subscriptionResponseLimit = 256 << 10
	subscriptionTimeout       = 30 * time.Second
	// maxAnlas keeps a balance exact in a float64 balance column and a
	// JavaScript number.
	maxAnlas = 1<<53 - 1
	// maxErrorMessageRunes bounds the upstream message kept in an error,
	// which may become a channel's disable reason.
	maxErrorMessageRunes = 300
	// maxExpiresAt bounds an expiry taken as whole seconds: a larger value is
	// in another unit.
	maxExpiresAt = 1e11
)

// AccountBaseURL returns the base URL of the NovelAI account API for a NovelAI
// channel's base URL: the base URL itself, and NovelAI's image host
// (https://image.novelai.net) for an empty one. NovelAI answers
// /user/subscription on its image host, and a NovelAI-compatible forwarder
// serves the account endpoints next to the image ones.
func AccountBaseURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return constant.GetChannelBaseURL(constant.ChannelTypeNovelAI)
	}
	return baseURL
}

// Subscription is what new-api reads of a NovelAI account.
type Subscription struct {
	Tier   int64
	Active bool
	// GracePeriod is isGracePeriod, shown only.
	GracePeriod bool
	// ExpiresAt is when the subscription ends (expiresAt, unix seconds), 0
	// when the answer names none in whole seconds.
	ExpiresAt int64
	// Anlas is the account's Anlas, fixedTrainingStepsLeft plus
	// purchasedTrainingSteps; nil when the answer lacks either or one is not
	// an integer between 0 and maxAnlas. AnlasFixed and AnlasPurchased are
	// the two, set with it.
	Anlas          *int64
	AnlasFixed     *int64
	AnlasPurchased *int64
	// Usage is the V5 usage allowance of an Opus account (usage), nil when
	// the answer has none NovelAI's way: a numeric percent and
	// purchasedPercent and a boolean isNegative.
	Usage *SubscriptionUsage
}

// SubscriptionUsage is the V5 usage allowance of a NovelAI Opus account: the
// share of the regular bar left (Percent, 0 to 100 and above) and of the
// bought Extra Usage (PurchasedPercent), and Negative once NovelAI counts it
// as used up (isNegative), when its V5 images cost Anlas. RefillPeriod is how
// long the bar takes to refill by one percent (timeUntilNextPercent, in
// seconds, as NovelAI's community clients read it), 0 when the read names
// none, one past maxRefillPeriod, or 0 (the bar does not refill now).
type SubscriptionUsage struct {
	Percent          float64
	PurchasedPercent float64
	Negative         bool
	RefillPeriod     time.Duration
}

// maxRefillPeriod bounds a refill period the relay takes from a read: a
// longer one (or one in another unit) is not believed.
const maxRefillPeriod = 30 * 24 * time.Hour

// v5RecoveryMax bounds the wait V5Recovery tells.
const v5RecoveryMax = 7 * 24 * time.Hour

// v5AllowanceMargin is how much of the allowance must be left for a V5 image
// to count as free: the bar only shows whole percents and one image can take
// it below zero, so a request needs 2% left, as the community clients that
// check the bar before a V5 request require.
const v5AllowanceMargin = model.NovelAIV5FreeMarginPercent

// v5AllowanceNearPercent is the allowance left (percent and purchased
// percent) below which a read of the account stands only accountNearTTL:
// about 60 V5 images above v5AllowanceMargin.
const v5AllowanceNearPercent = 6

// V5Available tells that the account's V5 images are free now: the usage is
// known, not negative, and at least v5AllowanceMargin percent is left.
func (s *Subscription) V5Available() bool {
	return s != nil && s.Usage != nil && !s.Usage.Negative && s.Usage.Percent+s.Usage.PurchasedPercent >= v5AllowanceMargin
}

// V5Recovery is about how long until the account's V5 images are free again
// (V5Available) at the refill rate its read shows; ok is false when they are
// free now, when the rate is unknown or the bar does not refill, when the
// read contradicts itself (a positive bar NovelAI counts as used up, as
// withV5UsedUp records a refused V5 image), and past v5RecoveryMax. A
// negative bar counts at most 0, the bought share at least 0.
func (s *Subscription) V5Recovery() (time.Duration, bool) {
	if !s.Opus() || s.Usage == nil || s.V5Available() || s.Usage.RefillPeriod <= 0 {
		return 0, false
	}
	if s.Usage.Negative && s.Usage.Percent > 0 {
		return 0, false
	}
	level := s.Usage.Percent + max(0, s.Usage.PurchasedPercent)
	seconds := (v5AllowanceMargin - level) * s.Usage.RefillPeriod.Seconds()
	if !(seconds > 0) || seconds > v5RecoveryMax.Seconds() {
		return 0, false
	}
	return time.Duration(seconds * float64(time.Second)), true
}

// withV5UsedUp is the account with its V5 allowance used up (Negative), the
// figures of its read kept: what NovelAI showed of it by charging a V5 image
// the read prices free. An account read without its allowance stays as it
// is.
func (s *Subscription) withV5UsedUp() *Subscription {
	if s == nil || s.Usage == nil {
		return s
	}
	usage := *s.Usage
	usage.Negative = true
	account := *s
	account.Usage = &usage
	return &account
}

// Opus tells an active Opus subscription (tier 3), whose one image a request
// within the free limits NovelAI generates without Anlas.
func (s *Subscription) Opus() bool {
	return s != nil && s.Active && s.Tier == opusTier
}

// opusTier is the tier of NovelAI's Opus subscription.
const opusTier = model.NovelAIOpusTier

// FetchSubscription reads the NovelAI account behind key with GET
// AccountBaseURL(baseURL) + /user/subscription, which spends no Anlas. The
// request goes through the channel's proxy and header overrides, like the
// relay. A redirect is returned instead of followed, so the key never reaches
// another host. The answer counts only with status 200 and a JSON object
// carrying a numeric tier and a boolean active, read within
// subscriptionResponseLimit. A failure is a NewAPIError whose message is a
// web console message: with the upstream status and NovelAI's message for
// another status, so that a 401 disables the channel under the automatic
// disable rules.
func FetchSubscription(ctx context.Context, baseURL, key string, setting dto.ChannelSettings, headerOverride map[string]any) (*Subscription, *types.NewAPIError) {
	ctx, cancel := context.WithTimeout(ctx, subscriptionTimeout)
	defer cancel()
	requestFailed := func(err error) *types.NewAPIError {
		// A transport error repeats the URL, which carries no key.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return types.NewError(common.NewMessage("NovelAI account request failed: {{error}}", map[string]any{"error": err.Error()}), types.ErrorCodeDoRequestFailed)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, AccountBaseURL(baseURL)+subscriptionPath, nil)
	if err != nil {
		return nil, requestFailed(err)
	}
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Accept", "application/json")
	overrides, err := channel.ResolveHeaderOverride(&relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta:   &relaycommon.ChannelMeta{ApiKey: key, HeadersOverride: headerOverride},
	}, nil)
	if err != nil {
		return nil, requestFailed(err)
	}
	for name, value := range overrides {
		request.Header.Set(name, value)
		if strings.EqualFold(name, "Host") {
			request.Host = value
		}
	}
	client, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
	if err != nil {
		return nil, requestFailed(err)
	}
	// The cached client is shared, so the redirect policy goes on a copy.
	accountClient := *client
	accountClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := accountClient.Do(request)
	if err != nil {
		return nil, requestFailed(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, subscriptionResponseLimit+1))
	if err != nil {
		return nil, requestFailed(err)
	}
	if response.StatusCode != http.StatusOK {
		// NovelAI errors are {"statusCode":401,"message":"..."}.
		var failure struct {
			Message string `json:"message"`
		}
		_ = common.Unmarshal(body, &failure)
		message := strings.TrimSpace(failure.Message)
		if runes := []rune(message); len(runes) > maxErrorMessageRunes {
			message = string(runes[:maxErrorMessageRunes]) + "…"
		}
		statusErr := common.NewMessage("NovelAI account answered HTTP {{status}}", map[string]any{"status": response.StatusCode})
		if message != "" {
			statusErr = common.NewMessage("NovelAI account answered HTTP {{status}}: {{message}}", map[string]any{"status": response.StatusCode, "message": message})
		}
		return nil, types.NewErrorWithStatusCode(statusErr, types.ErrorCodeBadResponseStatusCode, response.StatusCode)
	}
	if len(body) > subscriptionResponseLimit {
		return nil, types.NewError(common.NewMessage("NovelAI account response exceeds {{limit}} bytes", map[string]any{"limit": subscriptionResponseLimit}), types.ErrorCodeBadResponseBody)
	}

	var account struct {
		Tier   *int64 `json:"tier"`
		Active *bool  `json:"active"`
		// Decoded on its own, so that an odd balance (a value of another
		// type, or a number past float64) leaves the account readable and
		// only Anlas unknown; the usage likewise.
		TrainingStepsLeft common.RawMessage `json:"trainingStepsLeft"`
		Usage             common.RawMessage `json:"usage"`
		ExpiresAt         common.RawMessage `json:"expiresAt"`
		IsGracePeriod     common.RawMessage `json:"isGracePeriod"`
	}
	if err := common.Unmarshal(body, &account); err != nil || account.Tier == nil || account.Active == nil {
		return nil, types.NewError(common.NewMessage("NovelAI account response is not a subscription"), types.ErrorCodeBadResponseBody)
	}
	subscription := &Subscription{Tier: *account.Tier, Active: *account.Active}
	var expiresAt *float64
	if common.Unmarshal(account.ExpiresAt, &expiresAt) == nil && expiresAt != nil && *expiresAt > 0 && *expiresAt <= maxExpiresAt && *expiresAt == math.Trunc(*expiresAt) {
		subscription.ExpiresAt = int64(*expiresAt)
	}
	var gracePeriod *bool
	if common.Unmarshal(account.IsGracePeriod, &gracePeriod) == nil && gracePeriod != nil {
		subscription.GracePeriod = *gracePeriod
	}
	var usage struct {
		Percent          *float64 `json:"percent"`
		PurchasedPercent *float64 `json:"purchasedPercent"`
		IsNegative       *bool    `json:"isNegative"`
		// Decoded on its own: an odd period leaves the usage readable.
		TimeUntilNextPercent common.RawMessage `json:"timeUntilNextPercent"`
	}
	if common.Unmarshal(account.Usage, &usage) == nil && usage.Percent != nil && usage.PurchasedPercent != nil && usage.IsNegative != nil {
		subscription.Usage = &SubscriptionUsage{Percent: *usage.Percent, PurchasedPercent: *usage.PurchasedPercent, Negative: *usage.IsNegative}
		var seconds *float64
		if common.Unmarshal(usage.TimeUntilNextPercent, &seconds) == nil && seconds != nil && *seconds > 0 && *seconds <= maxRefillPeriod.Seconds() {
			subscription.Usage.RefillPeriod = time.Duration(*seconds * float64(time.Second))
		}
	}
	var steps struct {
		Fixed     common.RawMessage `json:"fixedTrainingStepsLeft"`
		Purchased common.RawMessage `json:"purchasedTrainingSteps"`
	}
	var fixed, purchased *float64
	if common.Unmarshal(account.TrainingStepsLeft, &steps) != nil ||
		common.Unmarshal(steps.Fixed, &fixed) != nil || common.Unmarshal(steps.Purchased, &purchased) != nil ||
		fixed == nil || purchased == nil {
		return subscription, nil
	}
	// Both are whole and within maxAnlas, so the difference and the
	// conversions are exact.
	if *fixed >= 0 && *purchased >= 0 && *fixed == math.Trunc(*fixed) && *purchased == math.Trunc(*purchased) &&
		*purchased <= maxAnlas && *fixed <= maxAnlas-*purchased {
		fixedAnlas, purchasedAnlas := int64(*fixed), int64(*purchased)
		anlas := fixedAnlas + purchasedAnlas
		subscription.Anlas, subscription.AnlasFixed, subscription.AnlasPurchased = &anlas, &fixedAnlas, &purchasedAnlas
	}
	return subscription, nil
}
