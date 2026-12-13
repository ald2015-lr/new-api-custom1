package novelai

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"io"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

// The NovelAI price table (billing_setting.NovelAIPricing) prices a request
// by what it sends NovelAI and what NovelAI made of it. The host reserves and
// settles the money (service/provider_bill.go); this file classifies:
//
//   - estimateBill, the host's estimator: the as-asked worst case of a
//     request, every image priced by its Anlas unless a free-shape price is
//     higher, read from the request as received. The host reserves it before
//     each attempt, and settles at it an attempt that records no bill (a
//     nai-diffusion-* model on another channel type).
//   - DoRequest reads the call it sends (callShape) and, on NovelAI's own
//     host, the account of each key it holds (readAccount: tier, Anlas, the
//     V5 allowance), and before each send raises the reservation to the
//     worst case of every path the attempt may take on that key: the call as
//     sent, the free fallback's calls, HD on every image it plans, an
//     upscale on each. The account of the key that served classifies the
//     bill; a key that refused the call costs nothing.
//   - DoResponse settles the attempt at what was done (settleBill): each
//     call's first image at its free-shape price when the account generates
//     it free (an active Opus subscription, the free limits, the V5
//     allowance for V5), every other image at its Anlas, plus the Precise
//     References, the vibes NovelAI charges for, each image HD enhanced and
//     each upscale applied.
//
// An account not read (a forwarder base URL, a failed read) is not known to
// generate anything free: every image is priced by its Anlas.

func init() {
	service.RegisterNovelAIBillEstimator(estimateBill)
}

const (
	// enhanceMaxPixels is the most pixels of the canvas Enhance Max
	// (upscaled_enhance) enlarges an image to, and NovelAI prices it at.
	enhanceMaxPixels = 3_145_728
	// preciseReferenceAnlas is NovelAI's price of one Precise Reference image
	// for one generated image, vibeAnlas that of a vibe it encodes or of a
	// vibe past the fourth for one generated image.
	preciseReferenceAnlas = 5
	vibeAnlas             = 2
	// freeVibes are the vibes NovelAI takes without a surcharge.
	freeVibes = 4
	// v5ImageMaxSteps is the most steps of the table's V5 image; more, up to
	// freeSteps, are its long image.
	v5ImageMaxSteps = 23
	// maxBilledSteps bounds the steps a body may claim in a price: NovelAI
	// takes at most maxSteps and refuses more, unbilled.
	maxBilledSteps = 1000
)

// callShape is one NovelAI generate call, as its body went out or would, cut
// down to what prices it.
type callShape struct {
	model string
	// profile is the model's, nil for a model the relay does not know: it
	// is priced as V5, the dearest, and never as free.
	profile       *profile
	action        string
	width, height int
	// steps are the steps sent, NovelAI's 28 when absent.
	steps   int
	samples int
	// factor scales the Anlas of an image: an edit's strength, times V3's
	// SMEA (1.2, with DYN 1.4).
	factor     float64
	enhanceMax bool
	// precise are the Precise Reference images, vibes the vibe transfer
	// images, and fresh those of them NovelAI encodes for the call (raw
	// images rather than encoded vibes).
	precise, vibes, fresh int
}

func (s *callShape) v5() bool {
	return s.profile == nil || s.profile.family == familyV5
}

// medium tells V5 Full Medium, which a Precise Reference turns into High.
func (s *callShape) medium() bool {
	return s.profile != nil && s.profile.medium && s.precise == 0
}

// vibeFees tells that NovelAI charges for the call's vibes: V3's vibes are
// raw images without fees.
func (s *callShape) vibeFees() bool {
	return s.profile == nil || s.profile.family != familyV3
}

// imageAnlas is NovelAI's price of one paid image of the call. An Enhance
// Max image is priced at the canvas it is enlarged to (enhanceMaxCanvas),
// never below the canvas sent.
func (s *callShape) imageAnlas() int {
	pixels := s.width * s.height
	if s.enhanceMax {
		width, height := enhanceMaxCanvas(s.width, s.height)
		pixels = max(pixels, width*height)
	}
	return imageAnlas(pixels, s.steps, s.v5(), s.medium(), s.factor)
}

// enhanceMaxCanvas is the canvas NovelAI prices an Enhance Max of a width x
// height image at, as its web client computes it: each side doubled in
// multiples of 32 (floor(side/16) x 32), scaled down to at most
// enhanceMaxPixels, each side rounded to a multiple of 32, or rounded down
// when the rounded canvas is larger than enhanceMaxPixels. 832x1216 gives
// 1440x2144: 45 Anlas on V5 at 28 steps and an img2img strength of 0.5, as
// measured.
func enhanceMaxCanvas(width, height int) (int, int) {
	doubleWidth, doubleHeight := width/16*32, height/16*32
	if doubleWidth <= 0 || doubleHeight <= 0 {
		return width, height
	}
	scale := min(1, math.Sqrt(enhanceMaxPixels/float64(doubleWidth*doubleHeight)))
	scaledWidth, scaledHeight := float64(doubleWidth)*scale/32, float64(doubleHeight)*scale/32
	targetWidth, targetHeight := int(math.Round(scaledWidth))*32, int(math.Round(scaledHeight))*32
	if targetWidth*targetHeight > enhanceMaxPixels {
		targetWidth, targetHeight = int(scaledWidth)*32, int(scaledHeight)*32
	}
	return targetWidth, targetHeight
}

// freeForm is the call within what Opus generates for free, as the free
// plan sends it: the free canvas (freeCanvas), at most freeSteps, one image,
// Enhance Max off.
func (s *callShape) freeForm() callShape {
	free := *s
	free.width, free.height = freeCanvas(s.width, s.height)
	free.steps = min(s.steps, freeSteps)
	free.samples, free.enhanceMax = 1, false
	return free
}

// freeShape tells that the call is within what Opus generates for free.
func (s *callShape) freeShape() bool {
	return s.profile != nil && s.width*s.height <= freePixels && s.steps <= freeSteps && !s.enhanceMax
}

// freeFor tells that NovelAI generates the call's first image for free on
// account (nil when not read).
func (s *callShape) freeFor(account *Subscription) bool {
	return account.Opus() && s.freeShape() && (!s.v5() || account.V5Available())
}

// vibeCharges is how many vibe charges calls calls of images images each
// carry: each vibe past the fourth on every image, and each vibe NovelAI
// encodes once a call.
func (s *callShape) vibeCharges(calls, images int) int {
	if !s.vibeFees() {
		return 0
	}
	return calls*images*max(0, s.vibes-freeVibes) + calls*s.fresh
}

// chargedAnlas is about what NovelAI charges account (nil: not read, nothing
// free) for the call. It is not a billing quantity: an account with less
// cannot pay for the call.
func (s *callShape) chargedAnlas(account *Subscription) int {
	paid := s.samples
	if s.freeFor(account) {
		paid--
	}
	return s.imageAnlas()*paid + s.samples*s.precise*preciseReferenceAnlas + s.vibeCharges(1, s.samples)*vibeAnlas
}

// opusAccount is the account an account not read is taken for where only
// NovelAI's own charge matters (Adaptor.accountAnlas, pricedAccount): an
// active Opus subscription with its V5 allowance left, the account the free
// fallback is for and the cheapest NovelAI charges.
var opusAccount = &Subscription{Tier: opusTier, Active: true, Usage: &SubscriptionUsage{Percent: 100}}

// accountAnlas is about what NovelAI charges the key's account for the call
// as sent: by its account read, or as opusAccount when not read. It decides
// whether the key can pay for the call, never what the user pays; 0 when the
// call could not be read.
func (a *Adaptor) accountAnlas() int {
	if a.call == nil {
		return 0
	}
	account := a.account
	if account == nil {
		account = opusAccount
	}
	return a.call.chargedAnlas(account)
}

// freeClass is the table's kind and price of the call's free-shape image.
func (s *callShape) freeClass(pricing billing_setting.NovelAIPricing) (string, float64) {
	switch {
	case !s.v5():
		return billing_setting.NovelAIItemUnlimitedImage, pricing.UnlimitedImage
	case s.medium() && s.steps <= mediumSteps:
		return billing_setting.NovelAIItemV5MediumImage, pricing.V5MediumImage
	case s.steps <= v5ImageMaxSteps:
		return billing_setting.NovelAIItemV5Image, pricing.V5Image
	}
	return billing_setting.NovelAIItemV5LongImage, pricing.V5LongImage
}

// billedFree tells that the table bills the call's first image at its
// free-shape price: account generates it for free, and the call is a
// generation or the table prices edits that way.
func (s *callShape) billedFree(account *Subscription, pricing billing_setting.NovelAIPricing) bool {
	return s.freeFor(account) && (s.action == ActionGenerate || pricing.EditsFreeOnOpus)
}

// items are the bill of calls calls of the shape that made images images
// each, the first image of each at its free-shape price when free.
func (s *callShape) items(pricing billing_setting.NovelAIPricing, calls, images int, free bool) []relaycommon.ProviderBillItem {
	if calls <= 0 || images <= 0 {
		return nil
	}
	anlas := s.imageAnlas()
	perImage := float64(anlas) * pricing.Anlas
	var items []relaycommon.ProviderBillItem
	if free {
		kind, price := s.freeClass(pricing)
		items = append(items, billing_setting.NovelAIBillItem(kind, calls, price, 0))
		if images > 1 {
			items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemExtraImage, calls*(images-1), perImage, anlas))
		}
	} else {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemFullPriceImage, calls*images, perImage, anlas))
	}
	if s.precise > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemPreciseReference, calls*images*s.precise, pricing.PreciseReference, preciseReferenceAnlas))
	}
	if vibes := s.vibeCharges(calls, images); vibes > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemVibe, vibes, vibeAnlas*pricing.Anlas, vibeAnlas))
	}
	return items
}

// dearestFreePrice is the dearest free-shape image price of the call's
// model family: every class for a model the relay does not know, the V5
// classes for V5, the unlimited image otherwise.
func (s *callShape) dearestFreePrice(pricing billing_setting.NovelAIPricing) float64 {
	switch {
	case s.profile == nil:
		return max(pricing.UnlimitedImage, pricing.V5MediumImage, pricing.V5Image, pricing.V5LongImage)
	case s.v5():
		return max(pricing.V5MediumImage, pricing.V5Image, pricing.V5LongImage)
	}
	return pricing.UnlimitedImage
}

// worstItems are the most the call may cost by the table, whatever the
// account and whatever the free fallback makes of it: each image at the
// higher of its Anlas and the dearest free-shape price of its model (the
// fallback's images are within the call's canvas and steps), and its
// references and vibes.
func (s *callShape) worstItems(pricing billing_setting.NovelAIPricing) []relaycommon.ProviderBillItem {
	anlas := s.imageAnlas()
	perImage := max(float64(anlas)*pricing.Anlas, s.dearestFreePrice(pricing))
	items := []relaycommon.ProviderBillItem{billing_setting.NovelAIBillItem(billing_setting.NovelAIItemFullPriceImage, s.samples, perImage, anlas)}
	if s.precise > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemPreciseReference, s.samples*s.precise, pricing.PreciseReference, preciseReferenceAnlas))
	}
	if vibes := s.vibeCharges(1, s.samples); vibes > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemVibe, vibes, vibeAnlas*pricing.Anlas, vibeAnlas))
	}
	return items
}

// readCall reads a generate request as NovelAI reads it (JSON, or the
// request part of a native form) for its price. Keys match
// case-insensitively, as RequestTokens reads them, and a repeated key counts
// its dearest value, so a key the upstream may read otherwise cannot lower
// the price. What a request does not send is NovelAI's default: 832x1216,
// 28 steps, one image, an img2img strength of 0.7 and an infill strength of
// 1.
func readCall(requestJSON []byte) callShape {
	request := ojson.ParseBytes(requestJSON)
	call := callShape{
		action: ActionGenerate, width: relayconstant.NovelAIDefaultWidth, height: relayconstant.NovelAIDefaultHeight,
		steps: defaultSteps, samples: 1, factor: 1,
	}
	models := stringValues(members(request, "model"))
	if len(models) > 0 {
		call.model = models[0]
		call.profile = profiles[call.model]
		for _, other := range models[1:] {
			if other != call.model {
				// NovelAI may read either.
				call.profile = nil
			}
		}
	}
	for _, action := range stringValues(members(request, "action")) {
		switch {
		case action == ActionInfill:
			call.action = ActionInfill
		case action == ActionImg2Img && call.action != ActionInfill:
			call.action = ActionImg2Img
		}
	}
	var parameters []ojson.Result
	for _, value := range members(request, "parameters") {
		if value.IsObject() {
			parameters = append(parameters, value)
		}
	}
	field := func(key string) []ojson.Result {
		var values []ojson.Result
		for _, object := range parameters {
			values = append(values, members(object, key)...)
		}
		return values
	}
	if side := largestSide(field("width")); side > 0 {
		call.width = side
	}
	if side := largestSide(field("height")); side > 0 {
		call.height = side
	}
	if steps := largestWhole(field("steps"), maxBilledSteps); steps > 0 {
		call.steps = steps
	}
	if samples := largestWhole(field("n_samples"), dto.MaxImageN); samples > 0 {
		call.samples = samples
	}
	switch call.action {
	case ActionImg2Img:
		call.factor = strongest(field("strength"), img2imgStrength)
	case ActionInfill:
		var nested []ojson.Result
		for _, img2img := range field("img2img") {
			nested = append(nested, members(img2img, "strength")...)
		}
		call.factor = strongest(append(field("inpaintImg2ImgStrength"), nested...), 1)
	}
	if call.profile == nil || call.profile.family == familyV3 {
		smea, dyn := anyTrue(field("sm")), anyTrue(field("sm_dyn"))
		switch {
		case smea && dyn:
			call.factor *= 1.4
		case smea:
			call.factor *= 1.2
		}
	}
	call.enhanceMax = anyTrue(field("upscaled_enhance"))
	references := func(list string) int {
		return min(max(listEntries(field(list), ojson.String), listEntries(field(list+"_cached"), ojson.JSON)), maxReferenceImages)
	}
	call.precise, call.vibes = references("director_reference_images"), references("reference_image_multiple")
	for _, list := range field("reference_image_multiple") {
		fresh := 0
		list.ForEach(func(_, entry ojson.Result) bool {
			if entry.Type == ojson.String && rawImage(entry.Str) {
				fresh++
			}
			return true
		})
		call.fresh = max(call.fresh, min(fresh, call.vibes))
	}
	return call
}

// largestWhole is the largest whole number among values from 1 to limit (a
// larger one counts as limit), 0 when there is none.
func largestWhole(values []ojson.Result, limit int) int {
	most := 0
	for _, value := range values {
		if value.Type == ojson.Number && value.Num >= 1 && value.Num == float64(int64(value.Num)) {
			most = max(most, int(min(value.Num, float64(limit))))
		}
	}
	return most
}

// strongest is the largest strength among values above 0, at most 1, or
// fallback when none is.
func strongest(values []ojson.Result, fallback float64) float64 {
	most := 0.0
	for _, value := range values {
		if value.Type == ojson.Number && value.Num > 0 {
			most = max(most, min(value.Num, 1))
		}
	}
	if most == 0 {
		return fallback
	}
	return most
}

// anyTrue tells whether one of values is true.
func anyTrue(values []ojson.Result) bool {
	for _, value := range values {
		if value.Type == ojson.True {
			return true
		}
	}
	return false
}

// rawImage tells that a vibe entry is an image (base64, or a data URL)
// rather than a vibe NovelAI encoded before. A lenient base64 decoder, such
// as Python's default one, skips what is not base64, so the image is sniffed
// from the entry's first 32 base64 characters: leading spaces or line breaks
// do not hide it.
func rawImage(entry string) bool {
	entry = strings.TrimSpace(entry)
	if rest, ok := strings.CutPrefix(entry, "data:"); ok {
		_, entry, _ = strings.Cut(rest, ",")
	}
	digits := make([]byte, 0, 32)
	for i := 0; i < len(entry) && len(digits) < cap(digits); i++ {
		switch b := entry[i]; {
		case 'A' <= b && b <= 'Z', 'a' <= b && b <= 'z', '0' <= b && b <= '9', b == '+', b == '/', b == '=':
			digits = append(digits, b)
		}
	}
	head := string(digits)
	decoded, err := base64.StdEncoding.DecodeString(head)
	if err != nil {
		decoded, _ = base64.RawStdEncoding.DecodeString(head[:len(head)/4*4])
	}
	return SniffImageFormat(decoded) != ""
}

// sentRequestJSON is the request JSON of the base call as it goes to NovelAI:
// the stored body (or its form's request part) on the native routes, which
// send it unchanged, and the converted body after the channel's parameter
// override. nil when it cannot be read again.
func sentRequestJSON(c *gin.Context, info *relaycommon.RelayInfo, sent io.Reader) []byte {
	if !isConvertedMode(info.RelayMode) {
		requestJSON, err := helper.NovelAIRequestJSON(c)
		if err != nil {
			return nil
		}
		return requestJSON
	}
	replayable, ok := sent.(common.ReplayableBody)
	if !ok || replayable.Size() > freeBodyLimit {
		return nil
	}
	reader, err := replayable.NewReader()
	if err != nil {
		return nil
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, freeBodyLimit+1))
	if err != nil || len(body) > freeBodyLimit {
		return nil
	}
	return body
}

// estimateBill is the host's NovelAI bill estimator
// (service.NovelAIBillEstimator): the worst case of the request as received
// (info.Request and its stored body), priced as if nothing were free.
// imageCount, when above 0, is the image count the attempt sends. A native
// request is read as NovelAI reads it; an OpenAI images request or chat
// completion as the channel would convert it (its model, canvas, steps,
// count, references), with HD on every image when it asks for HD on a
// NovelAI channel that allows it, and an upscale on each where the channel
// upscales. ok is false for a request of another kind.
//
// A request of a token that uses the free allowance only, before a channel
// is chosen or on a NovelAI channel, is generated within the free limits one
// image a call, without HD or the upscale (free_only.go): each image is
// estimated at the dearest free-shape price of its model, a native stream at
// one image (FreeOnlyStreamsOneImage). (One with references or vibes NovelAI
// charges for is refused.)
func estimateBill(c *gin.Context, info *relaycommon.RelayInfo, imageCount int) (float64, bool) {
	if c == nil || info == nil {
		return 0, false
	}
	pricing := billing_setting.GetNovelAIPricing()
	freeOnly := pricing.FreeOnlyFor(info.TokenNovelAIAnlas) && (info.ChannelMeta == nil || info.ChannelType == constant.ChannelTypeNovelAI)
	var call callShape
	hdAnlas, upscale := 0, false
	if _, native := relayconstant.NovelAIPath(info.RelayMode); native {
		requestJSON, err := helper.NovelAIRequestJSON(c)
		if err != nil {
			return 0, false
		}
		call = readCall(requestJSON)
	} else {
		var ok bool
		if call, hdAnlas, upscale, ok = askedCall(c, info); !ok {
			return 0, false
		}
	}
	if imageCount > 0 {
		call.samples = min(imageCount, dto.MaxImageN)
	}
	if freeOnly {
		if FreeOnlyStreamsOneImage(info) {
			call.samples = 1
		}
		return relaycommon.SumProviderBillUSD([]relaycommon.ProviderBillItem{
			billing_setting.NovelAIBillItem(billing_setting.NovelAIItemFullPriceImage, call.samples, call.dearestFreePrice(pricing), 0),
		}), true
	}
	items := call.worstItems(pricing)
	if hdAnlas > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemHD, call.samples, float64(hdAnlas)*pricing.Anlas, hdAnlas))
	}
	if upscale {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemUpscale, call.samples, pricing.Upscale, 0))
	}
	return relaycommon.SumProviderBillUSD(items), true
}

// askedCall is the generate call an OpenAI images request or chat
// completion asks for, as BuildGeneration would make it, without reading or
// checking its images: priced as a plain generation (an edit's strength only
// lowers its price), on the auto canvas of a generation for an edit
// (1024x1024, as large as an edit's auto canvas), with defaults for what
// does not read (the conversion then rejects the request). hdAnlas is the
// Anlas of one HD enhance when the request asks for HD on a NovelAI channel
// that allows it and would get it, upscale that the channel upscales its
// images. A request the channel is not yet known for gets neither.
func askedCall(c *gin.Context, info *relaycommon.RelayInfo) (call callShape, hdAnlas int, upscale bool, ok bool) {
	var fields map[string]json.RawMessage
	var size, quality, model string
	count, edit := 1, false
	switch request := info.Request.(type) {
	case *dto.ImageRequest:
		if !isImagesMode(info.RelayMode) {
			return callShape{}, 0, false, false
		}
		fields, _, _ = imageRequestFields(c)
		if fields == nil {
			fields = map[string]json.RawMessage{}
		}
		_ = mergeNestedFields(c, fields, "extra_fields", "extra_body")
		size, quality, model = request.Size, request.Quality, request.Model
		if n, err := request.ImageCount(false); err == nil {
			count = n
		}
		edit = info.RelayMode == relayconstant.RelayModeImagesEdits
	case *dto.GeneralOpenAIRequest:
		if info.RelayMode != relayconstant.RelayModeChatCompletions {
			return callShape{}, 0, false, false
		}
		if storage, err := common.GetBodyStorage(c); err == nil {
			if body, err := storage.Bytes(); err == nil {
				_ = common.Unmarshal(body, &fields)
			}
		}
		if fields == nil {
			fields = map[string]json.RawMessage{}
		}
		_ = mergeNestedFields(c, fields, "extra_body", "extra_fields")
		size, model = request.Size, request.Model
		if request.N != nil && *request.N > 0 {
			count = *request.N
		}
	default:
		return callShape{}, 0, false, false
	}
	extras, parameters, apiErr := ParseExtensions(c, fields)
	if apiErr != nil {
		extras, parameters = nil, nil
	}
	user := maps.Clone(extras)
	if user == nil {
		user = map[string]json.RawMessage{}
	}
	maps.Copy(user, parameters)
	if info.ChannelMeta != nil && profiles[info.UpstreamModelName] != nil {
		// The channel's model mapping.
		model = info.UpstreamModelName
	}
	modelProfile := profiles[model]
	fieldsOf := requestFields{c: c, values: user}
	width, height, sizeErr := generationSize(c, fieldsOf, size, extras, requestFields{c: c, values: parameters}, image.Rectangle{})
	if sizeErr != nil {
		width, height = defaultSide, defaultSide
	}
	steps := defaultSteps
	if modelProfile != nil && modelProfile.medium {
		steps = mediumSteps
	} else if requested, err := fieldsOf.integer("steps", 1, maxSteps); err == nil && requested != nil {
		steps = int(*requested)
	}
	// The request as NovelAI would read it, priced by readCall.
	asked := maps.Clone(user)
	for key, value := range map[string]int{"width": width, "height": height, "steps": steps, "n_samples": min(max(count, 1), dto.MaxImageN)} {
		asked[key] = json.RawMessage(strconv.Itoa(value))
	}
	body, err := common.Marshal(map[string]any{"model": model, "action": ActionGenerate, "parameters": asked})
	if err != nil {
		return callShape{}, 0, false, false
	}
	call = readCall(body)

	novelAIChannel := info.ChannelMeta != nil && info.ChannelType == constant.ChannelTypeNovelAI
	hd, _ := fieldsOf.boolean("hd")
	wantsHD := asksHD(hd, quality)
	if wantsHD && novelAIChannel && !info.ChannelOtherSettings.NovelAIHDDisabled && !edit &&
		modelProfile != nil && modelProfile.family != familyV3 && !inpaintingModels[model] && call.precise == 0 && call.vibes == 0 {
		if hdWidth, hdHeight, ok := hdCanvas(width, height); ok {
			hdAnlas = enhanceAnlas(hdWidth*hdHeight, steps, call.v5(), call.medium())
		}
	}
	if novelAIChannel && info.ChannelOtherSettings.NovelAIUpscaleEnabled {
		optOut, _ := fieldsOf.boolean("upscale")
		upscale = optOut == nil || *optOut
	}
	return call, hdAnlas, upscale, true
}

// passCounts is what the passes after the base did that NovelAI charged
// for: the images HD enhanced (at hdAnlas each) and the upscales applied.
type passCounts struct {
	enhanced, hdAnlas, upscaled int
}

// worstUSD is the most the attempt DoRequest planned may cost by the table:
// the call as sent or as the free fallback sends it, HD on every image while
// HD is planned and not blocked, an upscale on every image while planned. 0
// when the call could not be read: the host's estimate stays. With the free
// allowance only it is the free calls at their image price, and nothing
// else.
func (a *Adaptor) worstUSD() float64 {
	if a.call == nil {
		return 0
	}
	if a.freeOnly && a.freePlan != nil {
		return relaycommon.SumProviderBillUSD(a.call.items(a.pricing, a.freePlan.calls, 1, true))
	}
	items := a.call.worstItems(a.pricing)
	if a.hd != nil && a.hdBlocked == "" {
		anlas := a.hd.anlas()
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemHD, a.call.samples, float64(anlas)*a.pricing.Anlas, anlas))
	}
	if a.upscale {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemUpscale, a.call.samples, a.pricing.Upscale, 0))
	}
	return relaycommon.SumProviderBillUSD(items)
}

// settleBill records the attempt's bill once its response is done: the base
// call's delivered images (info.SettledImageCount: the reservation when the
// client left before receiving them), or the free fallback's calls of one
// image each, then the HD enhances and the upscales NovelAI made. Nothing
// for an attempt without a bill, or whose call could not be read: it pays
// its reservation. With the free allowance only each image is billed at its
// image price whatever is known of the account (a forwarder's is never
// read): the request was generated within the free limits.
func (a *Adaptor) settleBill(info *relaycommon.RelayInfo) {
	if info.ProviderBill == nil || a.call == nil {
		return
	}
	delivered := info.SettledImageCount()
	shape, calls, images := a.call, 1, delivered
	if a.free.served && a.servedShape != nil {
		shape, calls, images = a.servedShape, delivered, 1
	}
	free := shape.billedFree(a.account, a.pricing) || a.free.freeOnly
	items := shape.items(a.pricing, calls, images, free)
	if a.passes.enhanced > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemHD, a.passes.enhanced, float64(a.passes.hdAnlas)*a.pricing.Anlas, a.passes.hdAnlas))
	}
	if a.passes.upscaled > 0 {
		items = append(items, billing_setting.NovelAIBillItem(billing_setting.NovelAIItemUpscale, a.passes.upscaled, a.pricing.Upscale, 0))
	}
	class := "anlas"
	if free {
		class, _ = shape.freeClass(a.pricing)
	}
	info.SettleProviderBill(items, map[string]any{
		"model":         shape.model,
		"action":        shape.action,
		"canvas":        strconv.Itoa(shape.width) + "x" + strconv.Itoa(shape.height),
		"steps":         shape.steps,
		"calls":         calls,
		"images":        calls * images,
		"image_anlas":   shape.imageAnlas(),
		"class":         class,
		"free_fallback": a.free.served && !a.free.freeOnly,
		"free_only":     a.free.freeOnly,
		"account":       a.accountDetail(),
		"anlas_usd":     a.pricing.Anlas,
	})
}

// accountDetail is the key's account as the attempt read it, for the admin
// bill.
func (a *Adaptor) accountDetail() map[string]any {
	account := a.account
	if account == nil {
		return map[string]any{"read": false, "reason": a.accountNote}
	}
	detail := map[string]any{"read": true, "tier": account.Tier, "active": account.Active}
	if account.Anlas != nil {
		detail["anlas"] = *account.Anlas
	}
	switch {
	case account.Usage == nil:
		detail["v5_allowance"] = "unknown"
	case account.V5Available():
		detail["v5_allowance"] = "available"
	default:
		detail["v5_allowance"] = "used up"
	}
	if account.Usage != nil {
		detail["usage_percent"] = account.Usage.Percent
		detail["usage_purchased_percent"] = account.Usage.PurchasedPercent
		detail["usage_negative"] = account.Usage.Negative
		if account.Usage.RefillPeriod > 0 {
			detail["usage_seconds_per_percent"] = account.Usage.RefillPeriod.Seconds()
		}
	}
	return detail
}

var (
	// accountTTL is how long a read of a key's account stands for the key's
	// next requests, accountNearTTL how long one does while its V5 allowance
	// is near its end (below v5AllowanceNearPercent), accountFailureTTL how
	// long a failed read does, and accountReadTimeout bounds a read before a
	// generation. Near the end of the allowance a busy key, or several
	// servers using it, could use the rest up within accountTTL while its V5
	// images are still billed as free. Tests change them.
	accountTTL         = 60 * time.Second
	accountNearTTL     = 10 * time.Second
	accountFailureTTL  = 15 * time.Second
	accountReadTimeout = 10 * time.Second
	// accounts holds, by the SHA-256 of the key, the last accountRead of
	// each key a request read on NovelAI's own host. A stored read never
	// changes: an update stores a new one.
	accounts sync.Map
)

// accountRead is a read of a key's NovelAI account: the subscription, or
// why it failed, fetched at at; it stands until until.
type accountRead struct {
	subscription *Subscription
	failure      string
	at           time.Time
	until        time.Time
}

// readAccount is the attempt's key's NovelAI account (tier, Anlas and V5
// allowance), as read in the last accountTTL (accountNearTTL near the end of
// its V5 allowance) or read now on NovelAI's image
// host through the channel's proxy and header override; nil and why when
// the read failed. A fresh read with Anlas lifts what a 402 set on the key
// once they cover the refused call (NoteAnlas). The key's generation slot
// is held, so its requests read it one at a time.
func readAccount(c *gin.Context, info *relaycommon.RelayInfo) accountRead {
	id := sha256.Sum256([]byte(info.ApiKey))
	if value, ok := accounts.Load(id); ok {
		if read := value.(accountRead); time.Now().Before(read.until) {
			return read
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), accountReadTimeout)
	defer cancel()
	subscription, apiErr := FetchSubscription(ctx, info.ChannelBaseUrl, info.ApiKey, info.ChannelSetting, info.HeadersOverride)
	now := time.Now()
	if apiErr != nil {
		read := accountRead{failure: apiErr.Error(), at: now, until: now.Add(accountFailureTTL)}
		if c.Request.Context().Err() == nil {
			logger.LogWarn(c, common.LogText("NovelAI account read of channel #%d key #%d failed, its images are priced by their Anlas: %s", info.ChannelId, info.ChannelMultiKeyIndex, read.failure))
			accounts.Store(id, read)
		}
		return read
	}
	ttl := accountTTL
	if usage := subscription.Usage; subscription.V5Available() && usage.Percent+usage.PurchasedPercent < v5AllowanceNearPercent {
		ttl = accountNearTTL
	}
	read := accountRead{subscription: subscription, at: now, until: now.Add(ttl)}
	accounts.Store(id, read)
	if subscription.Anlas != nil {
		NoteAnlas(info.ApiKey, *subscription.Anlas)
	}
	return read
}

// standingRead is the read of key's account that stands now, failed or
// not; ok is false when none does. It reads nothing.
func standingRead(key string) (accountRead, bool) {
	value, ok := accounts.Load(sha256.Sum256([]byte(key)))
	if !ok {
		return accountRead{}, false
	}
	read := value.(accountRead)
	return read, time.Now().Before(read.until)
}

// storedAccount is the read of key's account that stands now, nil when none
// does or it failed. It reads nothing: a request weighs the keys it has not
// held yet by it.
func storedAccount(key string) *Subscription {
	if read, ok := standingRead(key); ok {
		return read.subscription
	}
	return nil
}

// noteAccountRefusal records what NovelAI's 402 told of key's account, for
// the rest of the key's last read: the Anlas it said the account has left
// (the 402's "Available", nil when it named none), and with v5UsedUp that
// it charged a V5 image the read shows the allowance for, which is then used
// up: the read prices and bills the key's next V5 images by their Anlas.
func noteAccountRefusal(key string, available *int64, v5UsedUp bool) {
	if available == nil && !v5UsedUp {
		return
	}
	id := sha256.Sum256([]byte(key))
	value, ok := accounts.Load(id)
	if !ok {
		return
	}
	read := value.(accountRead)
	if read.subscription == nil || !time.Now().Before(read.until) {
		return
	}
	updated := read.subscription
	if v5UsedUp {
		updated = updated.withV5UsedUp()
	}
	if available != nil {
		withAnlas := *updated
		withAnlas.Anlas = available
		updated = &withAnlas
	}
	accounts.CompareAndSwap(id, value, accountRead{subscription: updated, at: read.at, until: read.until})
}
