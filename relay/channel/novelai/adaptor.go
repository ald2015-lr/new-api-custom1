package novelai

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/gin-gonic/gin"
)

// generateImagePath is NovelAI's non-stream generation endpoint, which
// answers with a zip of the images.
const generateImagePath = "/ai/generate-image"

// Adaptor relays NovelAI's official image API.
//
// The NovelAI native routes (relay.NovelAIImageHelper) relay as an
// OpenAI-type channel in front of a NovelAI-compatible forwarder does: the
// client body goes byte for byte to the base URL + /ai/generate-image or
// /ai/generate-image-stream with the channel key as a Bearer token, and
// openai.NovelAIImageHandler returns the response and counts the images.
//
// OpenAI images requests (/v1/images/generations and /v1/images/edits) and
// chat completions are converted: BuildGeneration makes the NovelAI request,
// /ai/generate-image answers it (/ai/generate-image-stream for an images
// stream on V4 and later), and the images come back in the OpenAI response
// shape, billed per image received.
//
// A converted text-to-image request on V4 and later that asks for it gets
// the HD pass (enhance.go), unless the channel turns HD off: each image
// enhanced at 1.5 times its size. A channel can also turn on NovelAI's 2x
// upscale (upscale.go), which follows HD image by image.
//
// While the NovelAI price table is enabled, an attempt is billed by it
// (billing.go): reserved at its worst case once DoRequest read the call and
// the key's account, settled at what NovelAI made when DoResponse is done.
//
// A generation a key cannot pay Anlas for goes, unchanged, to the channel's
// other keys (failover.go), and once none can, to another channel when the
// relay retries. A channel with the free fallback on (free.go) answers it on
// the relay's last attempt, on every route, within NovelAI Opus's free limits
// on a key whose account generates that for free; a request without such a
// form fails with the channel's message for an account out of Anlas, as a
// 402 does with the fallback off.
//
// A request of a token that uses NovelAI's free allowance only (the token's
// choice or the site default it follows) is turned into that free form up
// front, on every route, and goes only to keys whose account generates it
// free; it never spends Anlas, and fails with a message saying why when no
// key can (free_only.go).
//
// Every other route fails with a 400. On NovelAI's own host the generations
// of one key run one at a time, and the others wait in line for a key of the
// channel (holdGeneration).
type Adaptor struct {
	// generation describes the converted request, set by
	// ConvertImageRequest or ConvertOpenAIRequest; output is how an images
	// client wants its images, and streamed whether NovelAI streams them.
	generation *Generation
	output     ImageOutput
	streamed   bool
	// hd is the HD pass DoRequest planned from the sent body, nil without
	// one; hdBlocked is why it will not call NovelAI although planned (a 402
	// put the key in its cooldown). releaseSlot is the key's release while
	// HD keeps the key past the base answer. hdResult is what the pass did,
	// for the consume log.
	hd          *hdPlan
	hdBlocked   string
	releaseSlot func()
	hdResult    hdOutcome
	// upscale tells that DoRequest planned the upscale, which keeps the key
	// past the base answer too; upscaleResult is what it did.
	upscale       bool
	upscaleResult upscaleResult
	// free is what the free fallback did for the attempt, and servedShape the
	// shape of its calls when it served the request.
	free        freeOutcome
	servedShape *callShape
	// call is the base call as DoRequest sent it, read for its price (nil
	// when the body could not be read again); account is the key's NovelAI
	// account as the attempt read it (nil when not read: accountNote says
	// why); pricing is the NovelAI price table the attempt is priced by, and
	// passes what HD and the upscale had NovelAI do (billing.go).
	call        *callShape
	account     *Subscription
	accountNote string
	pricing     billing_setting.NovelAIPricing
	passes      passCounts
	// keyReads are the account reads the attempt made, by key: a key held
	// again in the attempt is judged by its standing read, or by the read
	// the attempt made once that no longer stands, and never read twice.
	keyReads map[string]accountRead
	// freeOnly tells that the attempt uses NovelAI's free allowance only
	// (the token's choice, FreeOnlyFor), and freePlan is its free form, nil
	// until planned.
	freeOnly bool
	freePlan *freePlan
}

// ErrNativeOnly rejects a request this channel cannot serve. It is final:
// another channel would not serve a NovelAI model on that route either.
func ErrNativeOnly(c *gin.Context) *types.NewAPIError {
	return types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgNovelAIChannelNativeOnly)), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// isImagesMode tells the OpenAI images routes the adaptor converts.
func isImagesMode(relayMode int) bool {
	return relayMode == relayconstant.RelayModeImagesGenerations || relayMode == relayconstant.RelayModeImagesEdits
}

// isConvertedMode tells every OpenAI route the adaptor converts: the images
// routes and chat completions.
func isConvertedMode(relayMode int) bool {
	return isImagesMode(relayMode) || relayMode == relayconstant.RelayModeChatCompletions
}

func (a *Adaptor) Init(info *relaycommon.RelayInfo) {}

func (a *Adaptor) GetRequestURL(info *relaycommon.RelayInfo) (string, error) {
	path, ok := relayconstant.NovelAIPath(info.RelayMode)
	if !ok {
		if !isConvertedMode(info.RelayMode) || a.generation == nil {
			return "", ErrNativeOnly(nil)
		}
		path = generateImagePath
		if a.streamed {
			path = generateImageStreamPath
		}
	}
	return imageBaseURL(info.ChannelBaseUrl) + path, nil
}

// imageBaseURL is the base URL of a NovelAI channel's image calls: the
// channel's, and NovelAI's image host for an empty one.
func imageBaseURL(channelBaseURL string) string {
	baseURL := strings.TrimSuffix(channelBaseURL, "/")
	if baseURL == "" {
		return constant.GetChannelBaseURL(constant.ChannelTypeNovelAI)
	}
	return baseURL
}

func (a *Adaptor) SetupRequestHeader(c *gin.Context, header *http.Header, info *relaycommon.RelayInfo) error {
	channel.SetupApiRequestHeader(info, c, header)
	if isConvertedMode(info.RelayMode) {
		// The converted request is JSON, and NovelAI answers it with its
		// default zip, or its event stream; a client's Accept (the OpenAI SDK
		// sends application/json) would ask for its JSON mode instead.
		header.Set("Content-Type", "application/json")
		header.Del("Accept")
		if a.streamed {
			header.Set("Accept", "text/event-stream")
		}
	} else {
		openai.SetNovelAIContentHeaders(c, header)
	}
	// A header override for Authorization is applied after this.
	header.Set("Authorization", "Bearer "+info.ApiKey)
	return nil
}

// DoRequest sends the request once its turn for a key of the channel came on
// NovelAI's own host (holdGeneration), and records NovelAI's answer for that
// key (noteGenerationAnswer). A send that failed after it may have reached
// NovelAI is final: NovelAI may have spent Anlas on it.
//
// A converted request that wants HD plans it from the body as sent (planHD).
// HD and the upscale keep the key past the base answer: their calls are the
// request's next generations on it, and DoResponse's enhancer releases it.
// A base answer other than 200 (201 is NovelAI's 200) drops both and frees
// the key at once, as the relay does not call DoResponse for it.
//
// DoRequest reads the call it sends (readCall) and sends it to the first key
// of the channel that can pay for it (sendOnChannelKeys). Once a key is held
// it reads, on NovelAI's own host while the attempt is priced by the table
// or the channel's free fallback is on, the key's account (readAccount), and
// blocks HD on a key that cannot pay for it (useKey). Before anything is sent
// on a key, the attempt's reservation is raised to its worst case
// (service.ReserveNovelAIBill).
//
// The answer DoRequest records and returns is the one the keys settled on:
// the call as sent, or on the relay's last attempt with the free fallback on
// the free calls of a key out of Anlas. A request the fallback served gets no
// HD; when HD was due the consume log says it was unavailable, as for any
// request that was due HD and got none. A request no key can generate
// without the Anlas it lacks fails with the channel's message
// (noAnlasError). A request that uses the free allowance only goes as its
// free form to the keys that generate it free instead (sendFreeOnly).
func (a *Adaptor) DoRequest(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader) (any, error) {
	// Checked here as well as by the request conversions, which a pass-through
	// body skips.
	if _, ok := relayconstant.NovelAIPath(info.RelayMode); !ok {
		if !isConvertedMode(info.RelayMode) {
			return nil, ErrNativeOnly(c)
		}
		if a.generation == nil {
			return nil, types.NewErrorWithStatusCode(errors.New(i18n.T(c, i18n.MsgNovelAIPassThroughUnsupported)), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
		}
	}
	a.hd, a.hdBlocked, a.releaseSlot, a.hdResult = nil, "", nil, hdOutcome{}
	a.upscale, a.upscaleResult, a.free, a.servedShape = false, upscaleResult{}, freeOutcome{}, nil
	a.call, a.account, a.accountNote, a.passes, a.keyReads = nil, nil, "", passCounts{}, map[string]accountRead{}
	a.pricing = billing_setting.GetNovelAIPricing()
	a.freeOnly, a.freePlan = a.pricing.FreeOnlyFor(info.TokenNovelAIAnlas), nil
	if a.generation != nil && isConvertedMode(info.RelayMode) {
		a.upscale = a.generation.UpscalePlanned()
		if a.generation.Upscale && !a.upscale {
			logger.LogDebug(c, "NovelAI upscale skipped: %s", a.generation.UpscaleExcluded)
		}
	}
	if a.generation != nil && a.generation.HD && isConvertedMode(info.RelayMode) {
		var skipped string
		if a.hd, skipped = planHD(requestBody, a.generation); a.hd == nil {
			logger.LogDebug(c, "NovelAI HD skipped: %s", skipped)
		}
	} else if a.generation != nil && a.generation.hdSkip != "" {
		logger.LogDebug(c, "NovelAI HD skipped: %s", a.generation.hdSkip)
	}
	if requestJSON := sentRequestJSON(c, info, requestBody); requestJSON != nil {
		call := readCall(requestJSON)
		a.call = &call
	}
	var resp *http.Response
	var release func()
	var err error
	if a.freeOnly {
		resp, release, err = a.sendFreeOnly(c, info, requestBody)
	} else {
		resp, release, err = a.sendOnChannelKeys(c, info, requestBody)
	}
	if err != nil {
		a.hd, a.upscale = nil, false
		if RequestMayHaveReachedUpstream(err) {
			return nil, types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError, types.ErrOptionWithSkipRetry())
		}
		return nil, err
	}
	if a.free.served {
		// The key is out of Anlas, or the request uses the free allowance
		// only: the HD pass and the upscale, which spend them, are skipped.
		if a.hd != nil {
			a.hdResult = hdOutcome{info: info, canvas: a.hd.canvas(), delivered: a.free.delivered}
		}
		a.hd, a.hdBlocked, a.upscale = nil, "", false
	}
	// No release: the images of a split whose keys refused the rest, an
	// answer no key gave (sendFreeOnly), their refusals noted.
	keyless := release == nil
	if keyless {
		release = func() {}
	}
	holdsKey := a.hd != nil && a.hdBlocked == "" || a.upscale
	if holdsKey {
		a.releaseSlot = release
	}
	if isNovelAIImageHost(info.ChannelBaseUrl) {
		if !keyless {
			noteGenerationAnswer(c, info, resp.StatusCode)
		}
		// The key is free for the next in line once NovelAI's answer
		// arrived, whatever the client still has to receive; with HD or the
		// upscale, once their last answer arrived.
		bodyRelease := release
		if holdsKey {
			bodyRelease = func() {}
		}
		resp.Body = newGenerationBody(resp.Body, bodyRelease)
	}
	if !isConvertedMode(info.RelayMode) {
		return resp, nil
	}
	if resp.StatusCode == http.StatusCreated {
		// NovelAI's documented success status; the image and chat relays
		// take 200.
		resp.StatusCode = http.StatusOK
	}
	if resp.StatusCode != http.StatusOK {
		a.dropPasses()
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		// The image and chat relays read an error answer whole, and leave it
		// open when the read fails: it is read here, bounded as on the
		// native routes, and closed, which frees the key for a retry.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
		service.CloseResponseBodyGracefully(resp)
		resp.Body = io.NopCloser(bytes.NewReader(body))
	}
	return resp, nil
}

// useKey makes the attempt's account and HD what the key the request holds
// allows: the key's account read on NovelAI's own host while the attempt is
// priced by the table, the free fallback is on or the request uses the free
// allowance only (nil otherwise, accountNote says why), read at most once
// in the attempt (keyReads), with its V5 allowance used up while a 402
// marked the key for charging V5 images the read prices free (the mark's
// v5NotFree), as the mark prices them and the bill classifies them, and
// handed so to the console (noteKeyReading); and HD blocked on a key that
// cannot pay for it.
func (a *Adaptor) useKey(c *gin.Context, info *relaycommon.RelayInfo) {
	a.account, a.accountNote, a.hdBlocked = nil, "", ""
	switch {
	case info.ChannelType != constant.ChannelTypeNovelAI || !isNovelAIImageHost(info.ChannelBaseUrl):
		a.accountNote = "not NovelAI's own host"
	case info.ProviderBill == nil && !info.ChannelOtherSettings.NovelAIFreeFallback && !a.freeOnly:
		a.accountNote = "not needed"
	default:
		read, made := a.keyReads[info.ApiKey]
		if !made {
			read = readAccount(c, info)
			a.keyReads[info.ApiKey] = read
		} else if standing, ok := standingRead(info.ApiKey); ok {
			read = standing
		}
		a.account, a.accountNote = read.subscription, read.failure
		if refusal, marked := baseRefused(info.ApiKey); marked && refusal.v5NotFree {
			a.account = a.account.withV5UsedUp()
		}
		if a.account != nil {
			noteKeyReading(info, a.account, read.at)
		}
	}
	if a.hd == nil {
		return
	}
	if refusal, refused := hdRefused(info.ApiKey); refused {
		a.hdBlocked = refusal.reason()
	} else if why := a.hdUnaffordable(info); why != "" {
		a.hdBlocked = why
	}
}

// reserveWorst raises the attempt's reservation to its worst case on the key
// the request holds before anything is sent on it: the host reserved the
// as-asked estimate, and the call as sent, with the passes and the fallback
// it may take on this key, may cost more.
func (a *Adaptor) reserveWorst(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	if worst := a.worstUSD(); worst > 0 {
		return service.ReserveNovelAIBill(c, info, worst)
	}
	return nil
}

// sendAsAsked sends the base generation as asked on the key the request
// holds, body being the request's bytes. NovelAI's 402 is read, closed and
// returned as refused, with why for the logs (noteRefusal); any other answer
// is returned unread. A paid answer on a key marked out of Anlas lifts the
// mark: the key has Anlas again.
func (a *Adaptor) sendAsAsked(c *gin.Context, info *relaycommon.RelayInfo, body io.Reader) (resp *http.Response, refused *keptAnswer, why string, err error) {
	var refusal anlasRefusal
	marked := false
	if isNovelAIImageHost(info.ChannelBaseUrl) {
		refusal, marked = baseRefused(info.ApiKey)
	}
	resp, err = channel.DoApiRequest(a, c, info, body)
	switch {
	case err != nil:
		return nil, nil, "", err
	case resp.StatusCode == http.StatusPaymentRequired:
		refused = keepAnswer(resp)
		return nil, refused, a.noteRefusal(c, info, refused), nil
	case resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices && marked && a.call != nil &&
		a.call.chargedAnlas(pricedAccount(a.call, a.account, refusal, marked)) > 0:
		forgetBaseRefusal(info.ApiKey, refusal)
	}
	return resp, nil, "", nil
}

// sendBase sends the base generation on the key of the relay's last attempt
// that has not got it yet, requestBody being the request's own body, which
// the attempt sent sends times before (bodyForKey), and returns the answer
// the request goes on with. NovelAI's 402 (the key cannot pay the call's
// Anlas) never reaches the client: with the channel's free fallback on the
// request is generated without Anlas where it can be (withoutAnlas), and
// otherwise, as with the fallback off, it fails with the channel's message
// (noAnlasError). With the fallback on, a key known to be out of Anlas for
// the call (keyCannotPay) goes to the free form at once; when that form
// cannot be prepared the call goes as asked. A direct free call NovelAI
// rejects for another reason than Anlas lifts the key's mark: the shape
// itself may be what it rejects.
func (a *Adaptor) sendBase(c *gin.Context, info *relaycommon.RelayInfo, requestBody io.Reader, sends int) (*http.Response, error) {
	fallback := info.ChannelOtherSettings.NovelAIFreeFallback
	directTried, skipped := false, ""
	if fallback && isNovelAIImageHost(info.ChannelBaseUrl) {
		if why := keyCannotPay(a.call, a.account, info.ApiKey); why != "" {
			refusal, _ := baseRefused(info.ApiKey)
			resp, err := a.withoutAnlas(c, info, requestBody, nil, why)
			if !errors.Is(err, errFreeUnprepared) {
				if err == nil && (resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices) && resp.StatusCode != http.StatusTooManyRequests {
					forgetBaseRefusal(info.ApiKey, refusal)
				}
				return resp, err
			}
			// Sent as asked; its 402, if any, ends the request.
			logger.LogDebug(c, "NovelAI free fallback skipped: %s", err.Error())
			directTried, skipped = true, "; "+why+"; "+strings.TrimPrefix(err.Error(), errFreeUnprepared.Error()+": ")
		}
	}
	// A fresh reader only for a call sent as asked: the free form reads the
	// body itself.
	body, err := bodyForKey(requestBody, sends)
	if err != nil {
		return nil, err
	}
	resp, refused, why, err := a.sendAsAsked(c, info, body)
	switch {
	case err != nil:
		return nil, err
	case refused == nil:
		return resp, nil
	case fallback && !directTried:
		return a.withoutAnlas(c, info, requestBody, refused, why)
	}
	return nil, a.noAnlasError(c, info, true, why+skipped)
}

// errorBodyLimit bounds the NovelAI error answer a converted request keeps.
const errorBodyLimit = 1 << 20

// dropPasses gives up the HD pass and the upscale of a request whose base
// answer the relay does not take, and frees the key they kept.
func (a *Adaptor) dropPasses() {
	if a.releaseSlot != nil {
		a.releaseSlot()
	}
	a.hd, a.hdBlocked, a.releaseSlot, a.upscale = nil, "", nil, false
}

// DoResponse answers a converted request from NovelAI's base answer; the
// planned HD pass and upscale run in it, image by image (enhancer), and free
// the key once their last call answered, at the latest when DoResponse
// returns. Every image of a request the upscale excludes as a whole, or of
// one the free fallback served, counts as not applicable. A response that succeeded settles the attempt's bill
// (settleBill), on the native routes too.
func (a *Adaptor) DoResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (usage any, err *types.NewAPIError) {
	// Settled last, once the passes finished (their deferred finish).
	defer func() {
		if err == nil {
			a.settleBill(info)
		}
	}()
	if _, ok := relayconstant.NovelAIPath(info.RelayMode); ok {
		return openai.NovelAIImageHandler(c, info, resp)
	}
	if !isConvertedMode(info.RelayMode) || a.generation == nil {
		return nil, ErrNativeOnly(c)
	}
	var e *enhancer
	if a.hd != nil || a.upscale {
		e = &enhancer{c: c, info: info, adaptor: a, plan: a.hd, release: func() {}, stopped: a.hdBlocked}
		if a.releaseSlot != nil {
			e.release = a.releaseSlot
		}
		if a.upscale {
			e.upscale = &upscaler{c: c, info: info, total: a.generation.NSamples}
		}
		defer e.finish()
	}
	var result *dto.Usage
	switch {
	case info.RelayMode == relayconstant.RelayModeChatCompletions:
		result, err = chatResponse(c, resp, info, a.generation, e)
	case info.IsStream:
		result, err = imagesStreamResponse(c, resp, info, a.generation, a.output, e)
	default:
		result, err = imagesResponse(c, resp, info, a.generation, a.output, e)
	}
	if a.generation.Upscale && err == nil {
		switch {
		case a.generation.UpscaleExcluded != "":
			a.upscaleResult = upscaleResult{info: info}
			a.upscaleResult.counts[upscaleNotApplicable] = info.SettledImageCount()
		case a.free.served:
			// Skipped by the free fallback, whose form has no upscale; the
			// consume log does not say why: the account's Anlas are the
			// operator's business.
			a.upscaleResult = upscaleResult{info: info}
			a.upscaleResult.counts[upscaleNotApplicable] = info.SettledImageCount()
		}
	}
	return result, err
}

// ConsumeLogContent is what the consume log says about the free fallback,
// the HD pass and the upscale. The free fallback, when it served the
// request: what it changed, never why (freeOutcome.notes). HD: the HD canvas when
// every image was enhanced, how many were when some were, and that HD was
// unavailable when it was due and none was (delivered at the standard size,
// unless the upscale enlarged some image). The upscale, when the channel has
// it on and the request did not opt out: how many images were upscaled, and
// how many were not for want of Anlas, for not qualifying, or for a failure.
// Nothing for a pass that was not due, or once the client left. The free
// fallback's and HD's reasons stay in the admins' diagnostics, the
// upscale's in the server log: the account's Anlas are the operator's
// business.
func (a *Adaptor) ConsumeLogContent() []*common.Message {
	content := a.free.notes()
	result := a.hdResult
	switch {
	case result.info == nil || result.delivered == 0 || clientLeftRequest(result.info):
	case result.enhanced == 0 && a.upscaleResult.counts[upscaleApplied] > 0:
		content = append(content, common.NewMessage("HD unavailable"))
	case result.enhanced == 0:
		content = append(content, common.NewMessage("HD unavailable, delivered at the standard size"))
	case result.enhanced == result.delivered:
		content = append(content, common.NewMessage("HD {{size}}", map[string]any{"size": result.canvas}))
	default:
		content = append(content, common.NewMessage("HD {{size}} for {{count}} of {{total}} images", map[string]any{"size": result.canvas, "count": result.enhanced, "total": result.delivered}))
	}
	return append(content, a.upscaleResult.notes()...)
}

// ServedTokens is what the request counts as in tokens: the free fallback's
// body when it served the request, counted otherwise (the native relay's
// count of the client's body).
func (a *Adaptor) ServedTokens(counted GenerationTokens) GenerationTokens {
	if a.free.served {
		return a.free.tokens
	}
	return counted
}

// clientLeftRequest tells that the client left before its response reached
// it.
func clientLeftRequest(info *relaycommon.RelayInfo) bool {
	return info.StreamStatus != nil && info.StreamStatus.EndReason == relaycommon.StreamEndReasonClientGone
}

// ConvertOpenAIRequest turns a chat completion into a NovelAI generation
// (see chatGenerationIntent and BuildGeneration), always a non-stream call
// to /ai/generate-image whatever the client's stream. The chat's n images
// are reserved before the send, as the image routes reserve theirs
// (service.PrepareChatImageBilling).
func (a *Adaptor) ConvertOpenAIRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeneralOpenAIRequest) (any, error) {
	a.generation, a.streamed = nil, false
	if info.RelayMode != relayconstant.RelayModeChatCompletions {
		return nil, ErrNativeOnly(c)
	}
	intent, apiErr := chatGenerationIntent(c, info, request)
	if apiErr != nil {
		return nil, apiErr
	}
	generation, apiErr := BuildGeneration(c, intent)
	if apiErr != nil {
		return nil, apiErr
	}
	if apiErr := service.PrepareChatImageBilling(c, info, generation.NSamples); apiErr != nil {
		return nil, apiErr
	}
	a.generation = generation
	return generation.RequestBody(false), nil
}

func (a *Adaptor) ConvertClaudeRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.ClaudeRequest) (any, error) {
	return nil, ErrNativeOnly(c)
}

func (a *Adaptor) ConvertGeminiRequest(c *gin.Context, info *relaycommon.RelayInfo, request *dto.GeminiChatRequest) (any, error) {
	return nil, ErrNativeOnly(c)
}

func (a *Adaptor) ConvertRerankRequest(c *gin.Context, relayMode int, request dto.RerankRequest) (any, error) {
	return nil, ErrNativeOnly(c)
}

func (a *Adaptor) ConvertEmbeddingRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.EmbeddingRequest) (any, error) {
	return nil, ErrNativeOnly(c)
}

func (a *Adaptor) ConvertAudioRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.AudioRequest) (io.Reader, error) {
	return nil, ErrNativeOnly(c)
}

// ConvertImageRequest turns an OpenAI images request into NovelAI's (see
// imageGenerationIntent and BuildGeneration). The request carries no
// top-level n, so the image relay keeps the validated count as the
// reservation; n_samples equals it. A stream on a model that streams goes
// to /ai/generate-image-stream in SSE mode; V3 models answer it whole.
func (a *Adaptor) ConvertImageRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.ImageRequest) (any, error) {
	a.generation, a.streamed = nil, false
	if !isImagesMode(info.RelayMode) {
		return nil, ErrNativeOnly(c)
	}
	intent, output, apiErr := imageGenerationIntent(c, info, &request)
	if apiErr != nil {
		return nil, apiErr
	}
	generation, apiErr := BuildGeneration(c, intent)
	if apiErr != nil {
		return nil, apiErr
	}
	a.generation, a.output = generation, output
	a.streamed = request.Stream != nil && *request.Stream && generation.Streamable
	return generation.RequestBody(a.streamed), nil
}

// CountRequest counts the converted request's tokens again from requestJSON,
// the body the channel's parameter override made of the one BuildGeneration
// built. NovelAI generates what it receives, so the usage the response
// reports and the request is billed at follows an override of the canvas,
// the prompts or the reference images (RequestTokens reads neither the image
// nor the mask, only the action).
func (a *Adaptor) CountRequest(requestJSON []byte) {
	if a.generation != nil {
		a.generation.Tokens = RequestTokens(requestJSON)
	}
}

func (a *Adaptor) ConvertOpenAIResponsesRequest(c *gin.Context, info *relaycommon.RelayInfo, request dto.OpenAIResponsesRequest) (any, error) {
	return nil, ErrNativeOnly(c)
}

func (a *Adaptor) GetModelList() []string {
	return ModelList
}

func (a *Adaptor) GetChannelName() string {
	return ChannelName
}
