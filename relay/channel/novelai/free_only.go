package novelai

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/gin-gonic/gin"
)

// A token that uses NovelAI's free allowance only (its NovelAI Anlas choice,
// or the site default it follows: billing_setting.NovelAIPricing.FreeOnlyFor)
// never has an image generated with Anlas. Its request is turned up front
// into the free form the free fallback builds (planFree: a canvas within
// freePixels at about its aspect ratio, at most freeSteps, one image a call,
// Enhance Max off; no HD and no upscale, which spend Anlas), and each image
// is billed at its image price. A request already within the free limits
// goes as it is, as one call.
//
// A request that has no free form fails before any key is held, with a 400
// the relay does not retry: a model the relay does not know, Precise
// Reference, vibes NovelAI charges for, an edit while the table is on and
// bills edits by Anlas (edits_free_on_opus off), or an edit over the free
// area whose image or mask cannot be resized. Otherwise the request goes only to keys
// whose account generates the free form free: on NovelAI's own host a key is
// skipped when a 402 marked its V5 images paid (v5NotFree) or its standing
// account read is not an active Opus subscription, shows the V5 allowance
// used up for a V5 model, or failed; a key not read yet is held and read
// first. NovelAI's 402 to the free form marks the key as any 402 does and
// moves the request to the channel's next key, never to a paid form; part way
// through a split it moves the images not made yet, with their seeds, and
// once no key takes them the images made are delivered and billed. Once no
// key can, the attempt fails with new-api's own 503, which the relay may
// retry on another channel and which never disables the channel or a key;
// for a V5 model whose allowance the accounts show used up it says about
// when it is back (V5Recovery). The channel's message for an account out of
// Anlas is not used. A forwarder base URL is never read: the free form is
// sent there, and a 402 moves the request to the next key.
//
// The relay refuses a nai-diffusion-* model of such a token on a channel that
// is not a NovelAI channel (FreeOnlyChannelError): it cannot keep that
// channel from spending Anlas.

// freeOnlyDiagnostic is the admins' diagnostic of a request the free
// allowance only refused.
const freeOnlyDiagnostic = "novelai_free_only_refused"

// sendFreeOnly sends the base generation of a request that uses the free
// allowance only, as its free form, to the first of the channel's keys whose
// account generates it free, and returns NovelAI's answer with the release
// of the key that gave it. The answer is never NovelAI's 402: the request
// fails with freeOnlyRequestRefusal or freeOnlyKeysRefusal instead. A 402 to
// a later call of a split marks the key as any 402 does and sends the rest
// of the images, with their own seeds, to the channel's next key; once no key
// takes them, the answer is the images made, with no release: no key gave
// it. On an error every key it held is released.
func (a *Adaptor) sendFreeOnly(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (*http.Response, func(), error) {
	ctx := c.Request.Context()
	call := a.call
	switch {
	case call == nil:
		return nil, nil, a.freeOnlyRequestRefusal(c, info, "", "the request could not be read")
	case call.profile == nil:
		return nil, nil, a.freeOnlyRequestRefusal(c, info, i18n.MsgNovelAIFreeOnlyReasonModel, "the model "+call.model+" is unknown")
	case call.precise > 0:
		return nil, nil, a.freeOnlyRequestRefusal(c, info, i18n.MsgNovelAIFreeOnlyReasonPrecise, "Precise Reference")
	case call.vibeCharges(1, 1) > 0:
		return nil, nil, a.freeOnlyRequestRefusal(c, info, i18n.MsgNovelAIFreeOnlyReasonVibes, "vibes NovelAI charges for")
	case call.action != ActionGenerate && a.pricing.Enabled && !a.pricing.EditsFreeOnOpus:
		// The table bills them by Anlas; off, it bills nothing.
		return nil, nil, a.freeOnlyRequestRefusal(c, info, i18n.MsgNovelAIFreeOnlyReasonEditsPaid, "the price table bills edits by Anlas")
	}
	plan, unplanned := planFree(c, info, requestBody)
	if plan == nil {
		reason := ""
		if call.action != ActionGenerate {
			reason = i18n.MsgNovelAIFreeOnlyReasonEdit
		}
		return nil, nil, a.freeOnlyRequestRefusal(c, info, reason, "no free form: "+unplanned)
	}
	if ctx.Err() != nil {
		return nil, nil, clientLeftError(ctx.Err())
	}
	// Once, before any key is held: every key sends the same images.
	if err := plan.prepareInputs(ctx); err != nil {
		if ctx.Err() != nil {
			return nil, nil, clientLeftError(ctx.Err())
		}
		return nil, nil, a.freeOnlyRequestRefusal(c, info, i18n.MsgNovelAIFreeOnlyReasonEdit, "the edit's image could not be resized: "+err.Error())
	}
	// From here the call is the free form: every price, mark and rank is
	// about it.
	free := call.freeForm()
	a.call, a.freePlan = &free, plan
	logger.LogDebug(c, "NovelAI free allowance only: %s", cmp.Or(a.freeChanges(plan), "no change"))

	official := isNovelAIImageHost(info.ChannelBaseUrl)
	choice := channelKeyChoice(info)
	deadline := time.Now().Add(generationMaxWait)
	var tries []keyTry
	// stopped is why the rest of a split a key refused were not made.
	stopped := ""
	for {
		candidates, skipped := a.keysToTry(choice, tries, official)
		for _, skip := range skipped {
			logger.LogInfo(c, common.LogText("NovelAI channel #%d key #%d skipped: %s", info.ChannelId, skip.key.index, skip.why))
		}
		tries = append(tries, skipped...)
		if len(candidates.keys) == 0 {
			break
		}
		if len(tries) > 0 && ctx.Err() != nil {
			if len(plan.made) > 0 {
				stopped = "the client left"
				break
			}
			a.recordKeyTries(c, info, choice, tries)
			return nil, nil, clientLeftError(ctx.Err())
		}
		release, apiErr := holdGeneration(c, info, candidates, deadline)
		if apiErr != nil {
			if len(plan.made) > 0 {
				stopped = "no key took the rest: " + apiErr.Error()
				break
			}
			a.recordKeyTries(c, info, choice, tries)
			return nil, nil, apiErr
		}
		try := keyTry{key: generationKey{index: info.ChannelMultiKeyIndex, key: info.ApiKey}}
		a.useKey(c, info)
		if official {
			if why := freeOnlyBlocked(a.call, a.account, a.accountNote, info.ApiKey); why != "" {
				try.why, try.outcome = why, "skipped after its account read: "+why
				tries = append(tries, try)
				release()
				continue
			}
		}
		if apiErr := a.reserveWorst(c, info); apiErr != nil {
			release()
			return nil, nil, apiErr
		}
		resp, err := a.serveFree(c, info, plan, nil, "free allowance only")
		switch {
		case errors.Is(err, errFreeUnprepared):
			release()
			return nil, nil, a.freeOnlyRequestRefusal(c, info, "", err.Error())
		case err != nil:
			release()
			return nil, nil, err
		case resp.StatusCode == http.StatusPaymentRequired:
			// The key cannot make the free form free: marked as any 402
			// marks it, and never sent a paid form. A split goes on from
			// the images it made.
			try.refused = keepAnswer(resp)
			try.why = a.noteRefusal(c, info, try.refused)
			try.outcome = try.why
			if len(plan.made) > 0 {
				try.outcome = fmt.Sprintf("%s after %d of %d images", try.why, len(plan.made), plan.calls)
				stopped = try.why
			}
			tries = append(tries, try)
			release()
			continue
		}
		try.outcome = "served"
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			try.outcome = "NovelAI answered " + strconv.Itoa(resp.StatusCode)
		}
		a.recordKeyTries(c, info, choice, append(tries, try))
		return resp, release, nil
	}
	a.recordKeyTries(c, info, choice, tries)
	if len(plan.made) > 0 {
		// The keys refused the rest of a split: the images made are billed
		// and delivered.
		counted, err := plan.requestJSON(0, false)
		if err != nil {
			return nil, nil, err
		}
		resp, err := a.madeAnswer(c, info, plan, counted, "free allowance only", stopped)
		return resp, nil, err
	}
	return nil, nil, a.freeOnlyKeysRefusal(c, info, choice, tries)
}

// freeOnlyBlocked says why key, on NovelAI's own host, cannot generate call
// (the free form) free, "" when it can: its account (account, nil when not
// read: note says why) is not an active Opus subscription, a V5 model's
// allowance is used up by the read or a 402 (noFreeForm), the read failed, or
// it does not show a V5 model's allowance at all.
func freeOnlyBlocked(call *callShape, account *Subscription, note, key string) string {
	if why := noFreeForm(call, account, key); why != "" {
		return why
	}
	if account == nil {
		return "the account could not be read: " + note
	}
	refusal, marked := baseRefused(key)
	if !call.freeFor(pricedAccount(call, account, refusal, marked)) {
		return "the account read does not show the V5 allowance"
	}
	return ""
}

// freeOnlyRequestRefusal is the error of a request that uses the free
// allowance only and has no free form: a 400 the relay does not retry (no
// channel generates it free), saying why in the user's language, reason
// being one of the reason keys (NovelAI charges Anlas for it), or "" for a
// request that cannot be planned at all. why goes to the admins and the
// server log. Nothing was sent, and nothing is billed.
func (a *Adaptor) freeOnlyRequestRefusal(c *gin.Context, info *relaycommon.RelayInfo, reason, why string) *types.NewAPIError {
	a.recordFreeOnlyRefusal(c, info, why, nil, false)
	message := i18n.T(c, i18n.MsgNovelAIFreeOnlyUnplanned)
	if reason != "" {
		message = i18n.T(c, i18n.MsgNovelAIFreeOnlyNeedsAnlas, map[string]any{"Reason": i18n.T(c, reason)})
	}
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// freeOnlyKeysRefusal is the error of a request that uses the free allowance
// only once no key of the channel generated its free form (tries): new-api's
// own 503, which the relay may retry on another channel under its retry
// settings and which never disables the channel or a key, the last
// attempt's message reaching the client. For a V5 model whose allowance a
// key showed used up (a 402 marking its V5 images paid, or a standing read
// of an active Opus subscription without it), it says so, and about when the
// allowance is back on one of the channel's keys at the soonest, as their
// standing reads tell (V5Recovery; nothing is read: the reads stand from this
// attempt); otherwise that the channel's accounts cannot generate the image
// free now.
func (a *Adaptor) freeOnlyKeysRefusal(c *gin.Context, info *relaycommon.RelayInfo, choice keyChoice, tries []keyTry) *types.NewAPIError {
	why := "no key of the channel generates the request within the free allowance"
	if len(tries) > 0 {
		why = tries[len(tries)-1].why
	}
	a.recordFreeOnlyRefusal(c, info, why, choice.keys, relayTriesAnotherChannel(c, info))
	v5UsedUp := slices.ContainsFunc(tries, func(try keyTry) bool {
		refusal, marked := baseRefused(try.key.key)
		account := storedAccount(try.key.key)
		return marked && refusal.v5NotFree || account.Opus() && account.Usage != nil && !account.V5Available()
	})
	if a.call == nil || !a.call.v5() || !v5UsedUp {
		return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgNovelAIFreeOnlyAccounts)), types.ErrorCodeServiceQuotaExhausted, http.StatusServiceUnavailable)
	}
	message := i18n.T(c, i18n.MsgNovelAIFreeOnlyV5)
	soonest, known := time.Duration(0), false
	for _, key := range choice.keys {
		if wait, ok := storedAccount(key.key).V5Recovery(); ok && (!known || wait < soonest) {
			soonest, known = wait, true
		}
	}
	if known {
		message = i18n.T(c, i18n.MsgNovelAIFreeOnlyV5Wait, map[string]any{"Wait": waitText(c, soonest)})
	}
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeServiceQuotaExhausted, http.StatusServiceUnavailable)
}

// waitText is how long a user waits for the V5 allowance, in their language:
// whole minutes rounded up below an hour, whole hours rounded to the nearest
// otherwise.
func waitText(c *gin.Context, wait time.Duration) string {
	minutes := int((wait + time.Minute - 1) / time.Minute)
	if minutes < 60 {
		return i18n.T(c, i18n.MsgNovelAIWaitMinutes, map[string]any{"Count": minutes})
	}
	return i18n.T(c, i18n.MsgNovelAIWaitHours, map[string]any{"Count": (minutes + 30) / 60})
}

// recordFreeOnlyRefusal logs a request the free allowance only refused, and
// records it for the admins (diagnostic novelai_free_only_refused, one an
// attempt): why, what the call costs where nothing is free, and the account
// of each of keys as its standing read shows it. retried tells that another
// channel may serve the request.
func (a *Adaptor) recordFreeOnlyRefusal(c *gin.Context, info *relaycommon.RelayInfo, why string, keys []generationKey, retried bool) {
	var detail strings.Builder
	detail.WriteString(why)
	if a.call != nil {
		fmt.Fprintf(&detail, "; a call costs about %d Anlas where nothing is free", a.call.chargedAnlas(nil))
	}
	for _, key := range keys {
		fmt.Fprintf(&detail, "; key #%d: ", key.index)
		read, standing := standingRead(key.key)
		switch {
		case !standing:
			detail.WriteString("not read")
		case read.subscription == nil:
			detail.WriteString("the read failed: " + read.failure)
		default:
			account := read.subscription
			fmt.Fprintf(&detail, "tier %d, active %t", account.Tier, account.Active)
			if account.Anlas != nil {
				fmt.Fprintf(&detail, ", %d Anlas", *account.Anlas)
			}
			if usage := account.Usage; usage != nil {
				fmt.Fprintf(&detail, ", percent %g, purchasedPercent %g, isNegative %t", usage.Percent, usage.PurchasedPercent, usage.Negative)
				if usage.RefillPeriod > 0 {
					fmt.Fprintf(&detail, ", %g seconds per percent", usage.RefillPeriod.Seconds())
				}
			}
		}
	}
	if retried {
		detail.WriteString("; another channel may serve it")
	}
	logger.LogWarn(c, common.LogText("NovelAI channel #%d cannot generate the request within the free allowance (the token uses the free allowance only): %s", info.ChannelId, detail.String()))
	path := "free only"
	if attempt := relayAttempt(c); attempt > 1 {
		path += ", attempt " + strconv.Itoa(attempt)
	}
	info.RecordConversionDiagnostics(c, []types.ConversionDiagnostic{{
		Code: freeOnlyDiagnostic, Path: path, Severity: types.ConversionDiagnosticWarning,
		From: info.RelayFormat, To: relayconstant.RelayFormatNovelAI, Message: detail.String(),
	}})
}

// FreeOnlyStreamsOneImage tells a native image stream
// (/ai/generate-image-stream) of a nai-diffusion-* model for a token that
// uses NovelAI's free allowance only. Served by NovelAI channels alone
// (FreeOnlyChannelError) as its free form, which streams the first image only
// (planFree), it is reserved and billed as one image, whatever n_samples it
// asks, before a channel is chosen and on every attempt.
func FreeOnlyStreamsOneImage(info *relaycommon.RelayInfo) bool {
	return info.RelayMode == relayconstant.RelayModeNovelAIGenerateImageStream &&
		billing_setting.IsNovelAIModel(info.OriginModelName) && billing_setting.GetNovelAIPricing().FreeOnlyFor(info.TokenNovelAIAnlas)
}

// FreeOnlyChannelError refuses a nai-diffusion-* model (as asked or as the
// channel maps it) of a token that uses NovelAI's free allowance only on a
// channel that is not a NovelAI channel, whose accounts the relay can
// neither read nor keep from spending Anlas: new-api's own 503, which the
// relay may retry on another channel and which never disables the channel,
// returned before anything is billed or sent. nil otherwise.
func FreeOnlyChannelError(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	if info.ChannelType == constant.ChannelTypeNovelAI || !billing_setting.GetNovelAIPricing().FreeOnlyFor(info.TokenNovelAIAnlas) {
		return nil
	}
	if !billing_setting.IsNovelAIModel(info.OriginModelName) && !billing_setting.IsNovelAIModel(info.UpstreamModelName) {
		return nil
	}
	logger.LogInfo(c, common.LogText("channel #%d is not a NovelAI channel: a NovelAI model with the free allowance only is not sent there", info.ChannelId))
	return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgNovelAIFreeOnlyChannel)), types.ErrorCodeServiceQuotaExhausted, http.StatusServiceUnavailable)
}
