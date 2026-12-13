package novelai

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"io"
	"maps"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

// The free fallback is a NovelAI channel's novelai_free_fallback ("Anlas 用完时
// 改用不花 Anlas 的出图"), the last resort for a base generation no key can
// pay the Anlas of (NovelAI's 402, a mark below, or the account read): once
// the channel's other keys could not pay for it either (failover.go) and the
// relay will not try another channel, it goes on a key whose account
// generates the free form, within what NovelAI Opus generates for free: a
// canvas of at most freePixels at about the same aspect ratio (freeCanvas),
// at most freeSteps, one image a call, and Enhance Max off. A request for N
// images becomes N calls with the seeds seed, seed+1, ... (NovelAI's own for
// a batch), answered as one zip, or as NovelAI's JSON for a native client
// that accepts JSON; a native stream gets its first image only, its events
// passed through. An edit's image and mask are resized with the canvas. Everything
// else goes as sent. Only an active Opus subscription generates these for
// free (V5 models while its allowance lasts); any other pays their smaller
// price, and a split stops at its first refusal.
//
// A request with no free form (noFreeForm: a V5 model whose allowance is
// used up, Precise Reference, vibes NovelAI charges for, an account known
// not to be Opus), one already within the free limits, and a fallback that
// makes no image fail with the relay's own error (noAnlasError), as every
// 402 does with the fallback off: NovelAI's English text never reaches the
// client. The relay never drops references or switches models to make a
// request free.
//
// The user is billed by the NovelAI price table at the class of each image
// generated (billing.go), or with the table off per image generated at the
// usage of the canvas generated (freeOutcome). The consume log notes what
// changed, never why: the account's Anlas are the operator's business, so
// NovelAI's message and the Anlas the request would have cost go to the
// admins' diagnostic. A request the fallback serves gets no HD.
//
// On NovelAI's own host a base 402 also marks the key out of Anlas for
// freeCooldown (baseCannotPay), whether the fallback is on or off: the key's
// requests that cost at least as much as the cheapest one NovelAI refused
// skip the key for the channel's others (keysToTry), as do those that cost
// more than the account read shows; on the relay's last attempt they go to
// the free shape at once. A cheaper one may go to the marked key and is sent
// there as asked. A 402 to a V5 image the relay priced free marks the key's
// V5 images as paid too (v5NotFree): NovelAI charged for the allowance the
// account read showed. A balance read with enough Anlas (NoteAnlas), a paid
// request NovelAI accepts on the key, or a direct free call NovelAI rejects
// for another reason than Anlas lifts the mark. A forwarder base URL may
// front several accounts and is never read, so there every request is first
// sent as asked. Before sending, the relay only ever reduces: a request it
// would not reduce goes as asked, and NovelAI's 402 decides.

const (
	// freePixels and freeSteps are what NovelAI Opus generates for free: one
	// image a request of at most 1,048,576 pixels and 28 steps.
	freePixels = autoEditPixels
	freeSteps  = defaultSteps
	// freeBodyLimit bounds the sent body the fallback reads again: a native
	// multipart form carries its images.
	freeBodyLimit = 64 << 20
)

var (
	// freeCooldown is how long a base 402 marks a key out of Anlas, and
	// freeRetryDelays are the waits before a free call NovelAI answered with
	// 429, which generates nothing, goes again. Tests change them.
	freeCooldown    = 10 * time.Minute
	freeRetryDelays = []time.Duration{time.Second, 2 * time.Second}
	// baseCannotPay holds, by the SHA-256 of the key, the anlasRefusal of each
	// key whose base generation NovelAI refused with 402 on NovelAI's own
	// host.
	baseCannotPay sync.Map
	// errFreeUnprepared stops a direct free call the relay would not make
	// (no free form, already within the free limits) or that could not start
	// (an edit's inputs did not resize): the request goes as asked instead.
	errFreeUnprepared = errors.New("the free request could not be prepared")
)

// freeTopKeys and freeParameterKeys are the keys of a request and of its
// parameters the free plan reads or changes: matched case-insensitively, as
// the native validator and RequestTokens match them, and allowed once.
var (
	freeTopKeys       = []string{"model", "action", "input", "parameters"}
	freeParameterKeys = []string{
		"width", "height", "steps", "n_samples", "seed", "upscaled_enhance", "skip_cfg_above_sigma", "stream",
		"image", "mask", "image_cache_secret_key", "mask_cache_secret_key", "strength", "inpaintImg2ImgStrength", "sm", "sm_dyn",
		"reference_image_multiple", "director_reference_images", "reference_image_multiple_cached", "director_reference_images_cached",
	}
)

// freePlan is the free shape of a base request as it was sent: the body's top
// level and parameters, raw, which every free call copies but for the keys the
// free shape changes, each written under the spelling the body uses.
type freePlan struct {
	top, parameters map[string]json.RawMessage
	// topKey and parameterKey spell the keys of freeTopKeys and
	// freeParameterKeys as the body sends them; a key absent from them is
	// added in lower case.
	topKey, parameterKey map[string]string
	// form is a native client's multipart form, nil for a JSON body.
	form          *freeForm
	model, action string
	// width x height is the canvas as sent (NovelAI's 832x1216 for a side it
	// does not send), freeWidth x freeHeight the free one.
	width, height, freeWidth, freeHeight int
	// steps are the steps sent, 0 when it sends none, and toSteps the free
	// ones.
	steps, toSteps int
	// samples is n_samples as sent; calls is how many free calls make the
	// images: one each, or one in all on a native stream.
	samples, calls int
	// seed is the seed of the first image, 0 when the request sends none it
	// can use; seeded tells that each call sends its own (seedOf).
	seed   int64
	seeded bool
	// enhanceMax is the Enhance Max the free shape turns off.
	enhanceMax bool
	// varietySigma is the model's own Variety+ coefficient, 0 without one.
	varietySigma float64
	// resizeImage and resizeMask tell that the free canvas needs the edit's
	// image (and mask) resized; image and mask are what prepareInputs made of
	// them, raw base64 PNGs.
	resizeImage, resizeMask bool
	image, mask             string
	// answerJSON tells that the native client takes NovelAI's JSON answer.
	answerJSON bool
	// anlas is about what the request as sent costs an Opus account
	// (opusAnlas).
	anlas int
	// made are the images a split's calls made so far, in call order, of
	// madeBytes in all, the last answered to madeBy: with the free allowance
	// only, the rest of a split a key refused with 402 goes on another key of
	// the channel from the next call (sendFreeOnly).
	made      [][]byte
	madeBytes int
	madeBy    *http.Request
}

// freeForm is a native client's multipart form: its boundary and its parts
// as sent, of which request is the request field.
type freeForm struct {
	boundary string
	parts    []freePart
	request  int
}

type freePart struct {
	header textproto.MIMEHeader
	body   []byte
}

// planFree is the free shape of the base request sent, the body exactly as it
// went to NovelAI (the client's bytes on the native routes, after the
// channel's parameter override on the converted ones), or nil and why not. It
// reads the JSON and the price only: prepareInputs resizes an edit's image and
// mask right before the first free call. No plan for a body that cannot be
// read again or is past freeBodyLimit, a native form that cannot be written
// again, a request that is not a JSON object, repeats a key the plan reads, or
// sends a size, the steps, n_samples or the seed that is not a whole number,
// more images than NovelAI generates at once for the canvas, or an edit over
// the free area whose image or mask is not in the request.
func planFree(c *gin.Context, info *relaycommon.RelayInfo, sent io.Reader) (*freePlan, string) {
	replayable, ok := sent.(common.ReplayableBody)
	if !ok {
		return nil, "the body is not replayable"
	}
	if replayable.Size() > freeBodyLimit {
		return nil, "the body is too large"
	}
	reader, err := replayable.NewReader()
	if err != nil {
		return nil, "the body is not replayable"
	}
	body, err := io.ReadAll(io.LimitReader(reader, freeBodyLimit+1))
	_ = reader.Close()
	if err != nil || len(body) > freeBodyLimit {
		return nil, "the body could not be read"
	}
	plan := &freePlan{action: ActionGenerate}
	requestJSON := body
	// A converted request always went as JSON; a native one as the client
	// sent it.
	if mediaType, params, _ := mime.ParseMediaType(c.Request.Header.Get("Content-Type")); !isConvertedMode(info.RelayMode) && mediaType == "multipart/form-data" {
		var why string
		if plan.form, requestJSON, why = readFreeForm(body, params["boundary"]); plan.form == nil {
			return nil, why
		}
	}
	if !ojson.ValidBytes(requestJSON) || common.Unmarshal(requestJSON, &plan.top) != nil || plan.top == nil {
		return nil, "the request is not a JSON object"
	}
	var repeated string
	if plan.topKey, repeated = jsonKeys(requestJSON, freeTopKeys); repeated != "" {
		return nil, "the request repeats " + repeated
	}
	plan.parameters, plan.parameterKey = map[string]json.RawMessage{}, map[string]string{}
	if raw, ok := keyValue(plan.top, plan.topKey, "parameters"); ok {
		if common.GetJsonType(raw) != "object" || common.Unmarshal(raw, &plan.parameters) != nil {
			return nil, "the parameters are not a JSON object"
		}
		if plan.parameterKey, repeated = jsonKeys(raw, freeParameterKeys); repeated != "" {
			return nil, "the parameters repeat " + repeated
		}
	}
	if raw, ok := keyValue(plan.top, plan.topKey, "model"); ok {
		plan.model = readString(raw)
	}
	if raw, ok := keyValue(plan.top, plan.topKey, "action"); ok {
		if plan.action = readString(raw); plan.action != ActionGenerate && plan.action != ActionImg2Img && plan.action != ActionInfill {
			return nil, "the action is not a generation"
		}
	}

	width, widthOK := plan.wholeParameter("width", relayconstant.NovelAIDefaultWidth)
	height, heightOK := plan.wholeParameter("height", relayconstant.NovelAIDefaultHeight)
	steps, stepsOK := plan.wholeParameter("steps", 0)
	samples, samplesOK := plan.wholeParameter("n_samples", 1)
	seed, seedOK := plan.wholeParameter("seed", 0)
	switch {
	case !widthOK || !heightOK || !stepsOK || !samplesOK || !seedOK:
		return nil, "a size, the steps, n_samples or the seed is not a whole number"
	case width < 1 || height < 1 || width > maxPixels || height > maxPixels:
		return nil, "the canvas is out of range"
	case steps < 0 || samples < 1 || samples > dto.MaxImageN || samples > int64(sampleLimit(int(width*height))):
		return nil, "the steps or n_samples are out of range"
	}
	plan.width, plan.height, plan.steps, plan.samples = int(width), int(height), int(steps), int(samples)
	plan.freeWidth, plan.freeHeight = freeCanvas(plan.width, plan.height)
	plan.toSteps = min(plan.steps, freeSteps)
	plan.calls = plan.samples
	if info.RelayMode == relayconstant.RelayModeNovelAIGenerateImageStream {
		// One call, its stream passed through: the first image only.
		plan.calls = 1
	}
	usable := seed >= 1 && seed <= MaxSeed
	switch {
	case usable:
		plan.seed = seed
	case plan.calls == 1:
		// A single call sends the seed as it was.
	case seed == 0 || seed == -1:
		// NovelAI would draw one; the calls of a split need theirs.
		plan.seed = rand.Int64N(MaxSeed) + 1
	default:
		return nil, "the seed is out of range"
	}
	plan.seeded = plan.calls > 1
	if raw, ok := plan.parameter("upscaled_enhance"); ok {
		var on bool
		plan.enhanceMax = common.Unmarshal(raw, &on) == nil && on
	}

	if plan.action != ActionGenerate && (plan.freeWidth != plan.width || plan.freeHeight != plan.height) {
		// The image NovelAI edits is the canvas's size: it is resized with
		// the canvas, which a form part held by its cache key cannot be.
		for _, key := range []string{"image_cache_secret_key", "mask_cache_secret_key"} {
			if raw, ok := plan.parameter(key); ok && string(raw) != `""` {
				return nil, "the edit's image is a part of the form"
			}
		}
		if readString(plan.parameterValue("image")) == "" {
			return nil, "the edit sends no image in the request"
		}
		plan.resizeImage = true
		plan.resizeMask = readString(plan.parameterValue("mask")) != ""
		if plan.action == ActionInfill && !plan.resizeMask {
			return nil, "the infill sends no mask in the request"
		}
	}

	plan.answerJSON = info.RelayMode == relayconstant.RelayModeNovelAIGenerateImage &&
		strings.Contains(strings.ToLower(strings.Join(c.Request.Header.Values("Accept"), ",")), "application/json")
	modelProfile := profiles[plan.model]
	if modelProfile != nil && modelProfile.family != familyV5 {
		plan.varietySigma = modelProfile.varietySigma
	}
	plan.anlas = plan.opusAnlas(modelProfile)
	return plan, ""
}

// readFreeForm reads a native client's multipart form whose Content-Type
// names boundary: every part with its header and bytes as sent, and the JSON
// of its one request part, or why the form cannot be sent again.
func readFreeForm(body []byte, boundary string) (*freeForm, []byte, string) {
	if boundary == "" || multipart.NewWriter(io.Discard).SetBoundary(boundary) != nil {
		return nil, nil, "the form's boundary cannot be written again"
	}
	form := &freeForm{boundary: boundary, request: -1}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, "the form could not be read: " + err.Error()
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return nil, nil, "the form could not be read: " + err.Error()
		}
		if part.FormName() == "request" {
			if form.request >= 0 {
				return nil, nil, "the form has more than one request part"
			}
			form.request = len(form.parts)
		}
		form.parts = append(form.parts, freePart{header: part.Header, body: data})
	}
	if form.request < 0 {
		return nil, nil, "the form has no request part"
	}
	return form, form.parts[form.request].body, ""
}

// body is the form with requestJSON as its request part, under the client's
// boundary, so the Content-Type the client sent, which the call carries,
// stays right. Each part's bytes are as sent; its header is written in
// canonical form.
func (f *freeForm) body(requestJSON []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	if err := writer.SetBoundary(f.boundary); err != nil {
		return nil, err
	}
	for i, part := range f.parts {
		header, data := part.header, part.body
		if i == f.request {
			header, data = maps.Clone(part.header), requestJSON
			header.Del("Content-Length")
		}
		section, err := writer.CreatePart(header)
		if err != nil {
			return nil, err
		}
		if _, err := section.Write(data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// jsonKeys spells the keys of a JSON object as it sends them: each of keys
// the object has, matched case-insensitively, to the key as sent. repeated
// names one the object sends more than once, in one spelling or several,
// which NovelAI may read either way.
func jsonKeys(object []byte, keys []string) (map[string]string, string) {
	spellings, counts := map[string]string{}, map[string]int{}
	ojson.ParseBytes(object).ForEach(func(name, _ ojson.Result) bool {
		for _, key := range keys {
			if strings.EqualFold(name.String(), key) {
				spellings[key] = name.String()
				counts[key]++
			}
		}
		return true
	})
	for _, key := range keys {
		if counts[key] > 1 {
			return nil, key
		}
	}
	return spellings, ""
}

// keyValue is the value of key in object as spellings spells it; absent and
// null are not ok.
func keyValue(object map[string]json.RawMessage, spellings map[string]string, key string) (json.RawMessage, bool) {
	name, ok := spellings[key]
	if !ok {
		return nil, false
	}
	raw, ok := object[name]
	return raw, ok && !isJSONNull(raw)
}

// parameter is the value of parameters key as sent; absent and null are not
// ok.
func (p *freePlan) parameter(key string) (json.RawMessage, bool) {
	return keyValue(p.parameters, p.parameterKey, key)
}

// parameterValue is the value of parameters key as sent, nil when absent or
// null.
func (p *freePlan) parameterValue(key string) json.RawMessage {
	if raw, ok := p.parameter(key); ok {
		return raw
	}
	return nil
}

// wholeParameter is parameters key as a JSON whole number, fallback when it is
// absent or null; ok is false for any other value.
func (p *freePlan) wholeParameter(key string, fallback int64) (int64, bool) {
	raw, ok := p.parameter(key)
	if !ok {
		return fallback, true
	}
	if common.GetJsonType(raw) != "number" {
		return 0, false
	}
	return jsonInteger(raw)
}

// freeCanvas is the canvas of a width x height request within Opus's free
// area: itself when it fits; otherwise the aspectPresets canvas of its ratio
// (1536x1536 → 1024x1024, 1024x1536 → 832x1216), or one of about its aspect
// ratio at the free area, sides of multiples of 64 (1920x1088 → 1344x768).
func freeCanvas(width, height int) (int, int) {
	if width*height <= freePixels {
		return width, height
	}
	divisor, rest := width, height
	for rest != 0 {
		divisor, rest = rest, divisor%rest
	}
	if preset, ok := aspectPresets[strconv.Itoa(width/divisor)+":"+strconv.Itoa(height/divisor)]; ok {
		return preset[0], preset[1]
	}
	return areaSize(float64(width)/float64(height), freePixels)
}

// opusAnlas is about what NovelAI charges an Opus account for the request as
// sent, as its web client prices it: each image at the canvas and steps sent
// (28 when absent) scaled by an edit's strength and V3's SMEA, the first one
// free within the free limits, and 5 an image for each Precise Reference and
// 2 an image for each vibe past the fourth. It is not a billing quantity: the
// logs show it, and the requests on a key out of Anlas are compared by it.
// Tablet and Scroll pay the first image too.
func (p *freePlan) opusAnlas(modelProfile *profile) int {
	steps := p.steps
	if steps == 0 {
		steps = defaultSteps
	}
	factor := 1.0
	switch p.action {
	case ActionImg2Img:
		factor = img2imgStrength
		if strength, ok := jsonNumber(p.parameterValue("strength")); ok {
			factor = strength
		}
	case ActionInfill:
		if strength, ok := jsonNumber(p.parameterValue("inpaintImg2ImgStrength")); ok {
			factor = strength
		}
	}
	v5, medium := false, false
	if modelProfile != nil {
		v5, medium = modelProfile.family == familyV5, modelProfile.medium
		var smea, dyn bool
		_ = common.Unmarshal(p.parameterValue("sm"), &smea)
		_ = common.Unmarshal(p.parameterValue("sm_dyn"), &dyn)
		switch {
		case modelProfile.family != familyV3 || !smea:
		case dyn:
			factor *= 1.4
		default:
			factor *= 1.2
		}
	}
	pixels := p.width * p.height
	free := 0
	if pixels <= freePixels && steps <= freeSteps && !p.enhanceMax {
		free = 1
	}
	// The references counted as RequestTokens counts them.
	references := func(list string) int {
		entries := 0
		if raw, ok := p.parameter(list); ok {
			entries = listEntries([]ojson.Result{ojson.ParseBytes(raw)}, ojson.String)
		}
		if raw, ok := p.parameter(list + "_cached"); ok {
			entries = max(entries, listEntries([]ojson.Result{ojson.ParseBytes(raw)}, ojson.JSON))
		}
		return min(entries, maxReferenceImages)
	}
	precise, vibes := references("director_reference_images"), references("reference_image_multiple")
	return imageAnlas(pixels, steps, v5, medium, factor)*(p.samples-free) + p.samples*(5*precise+2*max(0, vibes-4))
}

// reduces tells that the free shape differs from the request as sent: a
// request already within it was refused for something the fallback does not
// change, so it is not sent again.
func (p *freePlan) reduces() bool {
	return p.freeWidth != p.width || p.freeHeight != p.height || p.toSteps != p.steps || p.samples > 1 || p.enhanceMax
}

// changes are what the free shape changes, in English for the logs and the
// admins' diagnostic.
func (p *freePlan) changes() []string {
	var changes []string
	if p.freeWidth != p.width || p.freeHeight != p.height {
		changes = append(changes, fmt.Sprintf("%dx%d → %dx%d", p.width, p.height, p.freeWidth, p.freeHeight))
	}
	if p.toSteps != p.steps {
		changes = append(changes, fmt.Sprintf("steps %d → %d", p.steps, p.toSteps))
	}
	switch {
	case p.calls > 1:
		changes = append(changes, fmt.Sprintf("%d images one at a time", p.calls))
	case p.samples > 1:
		changes = append(changes, fmt.Sprintf("the first of %d images (a stream)", p.samples))
	}
	if p.enhanceMax {
		changes = append(changes, "Enhance Max off")
	}
	return changes
}

// seedOf is the seed free call call sends in a split: seed+call, wrapped past
// MaxSeed to 1, 2, ...
func (p *freePlan) seedOf(call int) int64 {
	seed := p.seed + int64(call)
	if seed > MaxSeed {
		seed -= MaxSeed
	}
	return seed
}

// prepareInputs resizes an edit's image, and its mask, to the free canvas, once
// for every call: the image cropped to the canvas's aspect ratio and scaled
// (coverResize), the mask made NovelAI's mask of the new canvas
// (novelAIMask), which reports a mask with no white 8x8 block left. A mask
// with a fully transparent pixel is not read, as novelAIMask would read it in
// OpenAI's convention, the reverse of a native client's. Its memory comes from
// imageWork as the request builder's does; ctx bounds the wait. Inputs
// prepared once are not prepared again.
func (p *freePlan) prepareInputs(ctx context.Context) error {
	if !p.resizeImage || p.image != "" {
		return nil
	}
	imageData, sourceHeader, err := inlineImage(p.parameterValue("image"))
	if err != nil {
		return fmt.Errorf("the image: %w", err)
	}
	var maskData []byte
	var maskHeader imageHeader
	if p.resizeMask {
		if maskData, maskHeader, err = inlineImage(p.parameterValue("mask")); err != nil {
			return fmt.Errorf("the mask: %w", err)
		}
	}
	source := image.Rect(0, 0, sourceHeader.Width, sourceHeader.Height)
	work := min(imageWorkBudget, sourceHeader.bytes+maskHeader.bytes+4*int64(p.freeWidth)*int64(coverCrop(source, p.freeWidth, p.freeHeight).Dy()+3*p.freeHeight))
	if err := imageWork.Acquire(ctx, work); err != nil {
		return err
	}
	defer imageWork.Release(work)
	if p.resizeMask {
		mask, err := maskHeader.decode(bytes.NewReader(maskData))
		if err != nil {
			return fmt.Errorf("the mask does not decode: %w", err)
		}
		if transparentPixel(mask) {
			return errors.New("the mask has transparent pixels")
		}
		encoded, ok := novelAIMask(mask, source, p.freeWidth, p.freeHeight)
		if !ok {
			return errors.New("no 8x8 block of the mask is white at the free canvas")
		}
		p.mask = encoded
	}
	decoded, err := sourceHeader.decode(bytes.NewReader(imageData))
	if err != nil {
		return fmt.Errorf("the image does not decode: %w", err)
	}
	p.image = encodePNGBase64(coverResize(decoded, coverCrop(decoded.Bounds(), p.freeWidth, p.freeHeight), p.freeWidth, p.freeHeight))
	return nil
}

// inlineImage is the image a request carries as raw base64 in a JSON string,
// and its header.
func inlineImage(raw json.RawMessage) ([]byte, imageHeader, error) {
	encoded := readString(raw)
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(encoded); err != nil {
			return nil, imageHeader{}, errors.New("not base64")
		}
	}
	header, err := readImageHeader(data)
	return data, header, err
}

// requestJSON is the request JSON of free call call: the request as sent but
// for the free shape's keys. Without images it leaves out the image and the
// mask, as a request's tokens are counted.
func (p *freePlan) requestJSON(call int, withImages bool) ([]byte, error) {
	parameters := maps.Clone(p.parameters)
	values := map[string]any{}
	if p.freeWidth != p.width || p.freeHeight != p.height {
		values["width"], values["height"] = p.freeWidth, p.freeHeight
		if value, ok := scaledVariety(p.parameterValue("skip_cfg_above_sigma"), p.varietySigma, p.width, p.height, p.freeWidth, p.freeHeight); ok {
			values["skip_cfg_above_sigma"] = value
		}
	}
	if p.toSteps != p.steps {
		values["steps"] = p.toSteps
	}
	if p.samples > 1 {
		values["n_samples"] = 1
	}
	if p.seeded {
		values["seed"] = p.seedOf(call)
	}
	if p.resizeImage && withImages {
		values["image"] = p.image
		if p.resizeMask {
			values["mask"] = p.mask
		}
	}
	for key, value := range values {
		encoded, err := common.Marshal(value)
		if err != nil {
			return nil, err
		}
		name, ok := p.parameterKey[key]
		if !ok {
			name = key
		}
		parameters[name] = encoded
	}
	var dropped []string
	if p.enhanceMax {
		dropped = append(dropped, "upscaled_enhance")
	}
	if p.calls > 1 {
		// The calls of a split go to /ai/generate-image.
		dropped = append(dropped, "stream")
	}
	if !withImages {
		dropped = append(dropped, "image", "mask")
	}
	for _, key := range dropped {
		if name, ok := p.parameterKey[key]; ok {
			delete(parameters, name)
		}
	}
	encoded, err := common.Marshal(parameters)
	if err != nil {
		return nil, err
	}
	top := maps.Clone(p.top)
	name, ok := p.topKey["parameters"]
	if !ok {
		name = "parameters"
	}
	top[name] = encoded
	return common.Marshal(top)
}

// request is the body of free call call: its request JSON, or the client's
// form around it.
func (p *freePlan) request(call int) ([]byte, error) {
	requestJSON, err := p.requestJSON(call, true)
	if err != nil || p.form == nil {
		return requestJSON, err
	}
	return p.form.body(requestJSON)
}

// baseRefused is the refusal that marks key out of Anlas now; an expired one
// is forgotten.
func baseRefused(key string) (anlasRefusal, bool) {
	return activeRefusal(&baseCannotPay, key)
}

// noteBaseRefusal marks key out of Anlas for freeCooldown once NovelAI refused
// a base generation of about anlas Anlas on it with 402, v5NotFree when that
// was a V5 image the relay priced free. While a mark lasts it keeps the
// cheapest refused price and a V5 refusal: the requests that cost as much
// skip the key, or on the relay's last attempt go to the free shape at once.
func noteBaseRefusal(key string, anlas int, v5NotFree bool) {
	now := time.Now()
	refusal := anlasRefusal{at: now, until: now.Add(freeCooldown), needed: anlas, v5NotFree: v5NotFree}
	if active, ok := baseRefused(key); ok {
		refusal.needed = min(refusal.needed, active.needed)
		refusal.v5NotFree = refusal.v5NotFree || active.v5NotFree
	}
	baseCannotPay.Store(sha256.Sum256([]byte(key)), refusal)
}

// forgetBaseRefusal lifts the mark refusal on key, unless a later 402 replaced
// it.
func forgetBaseRefusal(key string, refusal anlasRefusal) {
	baseCannotPay.CompareAndDelete(sha256.Sum256([]byte(key)), refusal)
}

// keptAnswer is a NovelAI answer read whole and closed, to go on as NovelAI
// sent it. Its body is read within errorBodyLimit and one byte more, so the
// native relay still tells an answer past its limit.
type keptAnswer struct {
	status  int
	header  http.Header
	body    []byte
	request *http.Request
}

func keepAnswer(resp *http.Response) *keptAnswer {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit+1))
	service.CloseResponseBodyGracefully(resp)
	return &keptAnswer{status: resp.StatusCode, header: resp.Header, body: body, request: resp.Request}
}

// response is the kept answer as a response the relay reads.
func (k *keptAnswer) response() *http.Response {
	return &http.Response{
		Status: strconv.Itoa(k.status) + " " + http.StatusText(k.status), StatusCode: k.status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: k.header,
		Body: io.NopCloser(bytes.NewReader(k.body)), ContentLength: int64(len(k.body)), Request: k.request,
	}
}

// anlasFigures matches the figures of NovelAI's 402 message, "Not enough
// Anlas. Required: X, Available: Y".
var anlasFigures = regexp.MustCompile(`(?i)required:\s*(\d+)\D+?available:\s*(-?\d+)`)

// noteRefusal records NovelAI's 402 to the base call on the key: on NovelAI's
// own host the key goes behind the channel's other keys for a minute
// (noteGenerationAnswer), the Anlas NovelAI said it has left update its
// account read, and it is marked out of Anlas for calls that cost what
// NovelAI asked (noteBaseRefusal), whether the free fallback is on or off.
// NovelAI asking more than the relay priced a V5 call whose image it priced
// free (or naming no figures for a call priced 0) tells that the account's
// V5 allowance is used up whatever its read shows: the read records it for
// the rest of its time, and the mark prices the key's V5 calls without it,
// also once the read is renewed, and the console learns it at once
// (noteKeyRefusal). It returns the refusal for the logs, with NovelAI's
// message.
func (a *Adaptor) noteRefusal(c *gin.Context, info *relaycommon.RelayInfo, kept *keptAnswer) string {
	message := upstreamMessage(kept.body)
	official := isNovelAIImageHost(info.ChannelBaseUrl)
	if !official {
		return "NovelAI answered 402 (" + message + ")"
	}
	noteGenerationAnswer(c, info, http.StatusPaymentRequired)
	refusal, marked := baseRefused(info.ApiKey)
	priced := pricedAccount(a.call, a.account, refusal, marked)
	price, required := 0, 0
	if a.call != nil {
		price = a.call.chargedAnlas(priced)
	}
	var available *int64
	if figures := anlasFigures.FindStringSubmatch(message); figures != nil {
		if value, err := strconv.Atoi(figures[1]); err == nil && value > 0 {
			required = value
		}
		if left, err := strconv.ParseInt(figures[2], 10, 64); err == nil {
			available = new(max(left, 0))
		}
	}
	needed := cmp.Or(required, price)
	v5NotFree := a.call != nil && a.call.profile != nil && a.call.v5() && a.call.freeFor(priced) && (required > price || required == 0 && price == 0)
	noteAccountRefusal(info.ApiKey, available, v5NotFree)
	if v5NotFree {
		noteKeyRefusal(info)
	}
	if needed <= 0 && v5NotFree {
		needed = a.call.chargedAnlas(priced.withV5UsedUp())
	}
	if needed > 0 {
		noteBaseRefusal(info.ApiKey, needed, v5NotFree)
	}
	return "NovelAI answered 402 (" + message + ")"
}

// hdUnaffordable says why HD is not run for a key that cannot pay for it,
// "" when it may: the key is marked out of Anlas, or its account read shows
// less than the call and an enhance of each of its images cost.
func (a *Adaptor) hdUnaffordable(info *relaycommon.RelayInfo) string {
	if refusal, marked := baseRefused(info.ApiKey); marked {
		return refusal.reason()
	}
	if a.call == nil || a.account == nil || a.account.Anlas == nil {
		return ""
	}
	if needed := a.accountAnlas() + a.call.samples*a.hd.anlas(); *a.account.Anlas < int64(needed) {
		return fmt.Sprintf("the account has %d Anlas, the request with HD costs about %d", *a.account.Anlas, needed)
	}
	return ""
}

// noFreeForm says why call has no form NovelAI generates without Anlas on
// key, whose account is account (nil when not read), "" when it may: a model
// the relay does not know, an account known not to be an active Opus
// subscription, a V5 model whose free allowance the account read shows used
// up or NovelAI refused on the key (its mark's v5NotFree), Precise
// Reference, vibes past the fourth or vibes NovelAI must encode. The free
// limits change none of them. An account not read, or read without its
// allowance, is tried.
func noFreeForm(call *callShape, account *Subscription, key string) string {
	refusal, marked := baseRefused(key)
	switch {
	case call == nil:
		return "the request could not be read"
	case call.profile == nil:
		return "the model " + call.model + " is unknown"
	case account != nil && !account.Opus():
		return "the account is not an active Opus subscription"
	case call.v5() && account != nil && account.Usage != nil && !account.V5Available():
		return "the V5 free allowance is used up"
	case call.v5() && marked && refusal.v5NotFree:
		return "NovelAI refused a free V5 image on the key"
	case call.precise > 0:
		return "Precise Reference"
	case call.vibeCharges(1, 1) > 0:
		return "vibes NovelAI charges for"
	}
	return ""
}

// withoutAnlas answers a base generation the key cannot pay Anlas for (why;
// kept is NovelAI's 402 to it, nil when known before sending) within the
// free limits on the key the request holds, from sent, the body as it goes.
// It runs on the relay's last attempt only, once no key of the channel could
// pay for the request as asked (sendOnChannelKeys). After a 402,
// a request that has no free form (noFreeForm), is already within the free
// limits or cannot be planned, a client already gone, and a fallback that
// made no image fail with noAnlasError; NovelAI's 402 never goes on. Before
// sending (kept nil) the relay only ever reduces: a request it would not
// reduce is errFreeUnprepared, and the caller sends it as asked for NovelAI
// to decide; a free call NovelAI refuses fails with noAnlasError.
func (a *Adaptor) withoutAnlas(c *gin.Context, info *relaycommon.RelayInfo, sent io.Reader, kept *keptAnswer, why string) (*http.Response, error) {
	if c.Request.Context().Err() != nil {
		return nil, a.noAnlasError(c, info, true, why+"; the client left")
	}
	reason := noFreeForm(a.call, a.account, info.ApiKey)
	var plan *freePlan
	if reason == "" {
		var unplanned string
		switch plan, unplanned = planFree(c, info, sent); {
		case plan == nil:
			reason = "no free form: " + unplanned
		case !plan.reduces():
			reason = "the request is already within the free limits"
		}
	}
	switch {
	case reason == "":
	case kept == nil:
		return nil, fmt.Errorf("%w: %s", errFreeUnprepared, reason)
	default:
		return nil, a.noAnlasError(c, info, true, why+"; "+reason)
	}
	var diagnostic string
	if kept != nil {
		logger.LogInfo(c, common.LogText("NovelAI channel #%d key #%d answered 402 (%s) to a request of about %d Anlas; sending it again within Opus's free limits: %s",
			info.ChannelId, info.ChannelMultiKeyIndex, upstreamMessage(kept.body), plan.anlas, a.freeChanges(plan)))
		diagnostic = fmt.Sprintf("%s to a request of about %d Anlas; generated within Opus's free limits", why, plan.anlas)
	} else {
		logger.LogInfo(c, common.LogText("NovelAI channel #%d key #%d is out of Anlas (%s), sending a request of about %d Anlas within Opus's free limits directly: %s",
			info.ChannelId, info.ChannelMultiKeyIndex, why, plan.anlas, a.freeChanges(plan)))
		diagnostic = why + "; sent within Opus's free limits directly"
	}
	resp, err := a.serveFree(c, info, plan, kept, diagnostic)
	var failure *freeFailure
	switch {
	case errors.As(err, &failure):
		return nil, a.noAnlasError(c, info, true, why+"; the free form failed: "+failure.reason)
	case err != nil:
		return nil, err
	case kept == nil && resp.StatusCode == http.StatusPaymentRequired:
		refused := keepAnswer(resp)
		return nil, a.noAnlasError(c, info, true, why+"; the free form was refused too: "+a.noteRefusal(c, info, refused))
	}
	return resp, nil
}

// noAnlasError is the error of a request no key of the channel can generate
// without the Anlas it lacks (why, NovelAI's 402 message included): the
// channel's own message (novelai_no_anlas_message) when it sets one,
// otherwise the built-in one, for a V5 model without its free allowance (as
// the account read or a 402 on the key showed) or for any other request. why,
// the Anlas and the account's V5 allowance go to the server log and the
// admins' diagnostic, never to the client. It is new-api's own 503: never a
// reason to disable the channel or the key, never rewritten as an upstream
// balance error, and retried on another channel under the relay's retry
// settings, which may serve the request in full; the last attempt's message
// reaches the client. The server log names the key the request holds
// (holdsKey); a request that holds none, every key of the channel passed
// over, is logged by its channel alone: info's key index is then the
// distributor's pick, another key's, or left over from a multi-key channel an
// earlier attempt used.
func (a *Adaptor) noAnlasError(c *gin.Context, info *relaycommon.RelayInfo, holdsKey bool, why string) *types.NewAPIError {
	detail := why
	if a.call != nil {
		detail += fmt.Sprintf("; the request costs the account about %d Anlas", a.accountAnlas())
	}
	if a.account != nil && a.account.Anlas != nil {
		detail += fmt.Sprintf("; the account had %d Anlas when read", *a.account.Anlas)
	}
	if a.account != nil && a.account.Usage != nil {
		usage := a.account.Usage
		detail += fmt.Sprintf("; its V5 allowance read percent %g, purchasedPercent %g, isNegative %t", usage.Percent, usage.PurchasedPercent, usage.Negative)
		if usage.RefillPeriod > 0 {
			detail += fmt.Sprintf(", %g seconds per percent", usage.RefillPeriod.Seconds())
		}
	}
	if holdsKey {
		logger.LogWarn(c, common.LogText("NovelAI channel #%d key #%d is out of Anlas and the request cannot be generated without them: %s", info.ChannelId, info.ChannelMultiKeyIndex, detail))
	} else {
		logger.LogWarn(c, common.LogText("NovelAI channel #%d has no key that can pay the request, which cannot be generated without Anlas: %s", info.ChannelId, detail))
	}
	// One diagnostic an attempt: the relay keeps one of each path.
	path := "free"
	if attempt := relayAttempt(c); attempt > 1 {
		path += ", attempt " + strconv.Itoa(attempt)
	}
	info.RecordConversionDiagnostics(c, []types.ConversionDiagnostic{{
		Code: "novelai_no_anlas", Path: path, Severity: types.ConversionDiagnosticWarning,
		From: info.RelayFormat, To: relayconstant.RelayFormatNovelAI, Message: detail,
	}})
	message := info.ChannelOtherSettings.EffectiveNovelAINoAnlasMessage()
	if message == "" {
		key := i18n.MsgNovelAINoAnlas
		refusal, marked := baseRefused(info.ApiKey)
		v5Used := !a.account.V5Available() || marked && refusal.v5NotFree
		if call := a.call; call != nil && call.profile != nil && call.v5() && call.precise == 0 && call.vibeCharges(1, 1) == 0 && v5Used {
			key = i18n.MsgNovelAINoAnlasV5
		}
		message = i18n.T(c, key)
	}
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeServiceQuotaExhausted, http.StatusServiceUnavailable)
}

// freeFailure is a free fallback after NovelAI's 402 that made no image.
type freeFailure struct{ reason string }

func (f *freeFailure) Error() string { return "the free fallback made no image: " + f.reason }

// freeChanges is plan's change list for the logs, HD included.
func (a *Adaptor) freeChanges(plan *freePlan) string {
	changes := plan.changes()
	if a.hd != nil {
		changes = append(changes, "HD skipped")
	}
	return strings.Join(changes, ", ")
}

// serveFree makes plan's free calls on the request's key, after NovelAI
// refused the request as sent (refused, its answer kept) or at once while the
// key is out of Anlas (refused nil), and returns the answer the relay goes on
// with. One call returns NovelAI's own answer, its stream included; a split
// reads each answer and returns its images as one answer (madeAnswer),
// starting from the call after the images it made before (plan.made). A
// first call NovelAI does not answer with images is a freeFailure after a
// refusal, and on the direct path that call's own answer (errFreeUnprepared
// when it could not be built); a later one ends the split with the images
// made so far, but for NovelAI's 402 with the free allowance only: that
// answer is returned, the images made kept in plan, for the caller to send
// the rest on the channel's next key. A first call that failed on its way to
// NovelAI returns the send's error, which DoRequest settles as any send's.
// diagnostic begins the admins' diagnostic of a served request.
func (a *Adaptor) serveFree(c *gin.Context, info *relaycommon.RelayInfo, plan *freePlan, refused *keptAnswer, diagnostic string) (*http.Response, error) {
	ctx := c.Request.Context()
	failed := func(reason string) (*http.Response, error) {
		if refused == nil {
			return nil, fmt.Errorf("%w: %s", errFreeUnprepared, reason)
		}
		return nil, &freeFailure{reason: reason}
	}
	if err := plan.prepareInputs(ctx); err != nil {
		return failed("the edit's image could not be resized: " + err.Error())
	}
	counted, err := plan.requestJSON(0, false)
	if err != nil {
		return failed("the request could not be built: " + err.Error())
	}
	if plan.calls > 1 && isConvertedMode(info.RelayMode) {
		// The calls of a split go to /ai/generate-image.
		a.streamed = false
	}
	// Each call that answered made one image: the next call is the image
	// after the last made, 0 for the request's first.
	stopped := ""
	for call := len(plan.made); call < plan.calls; call++ {
		if call > 0 && ctx.Err() != nil {
			stopped = "the client left"
			break
		}
		if plan.madeBytes >= responseLimit {
			stopped = fmt.Sprintf("the images reached %d bytes", responseLimit)
			break
		}
		body, err := plan.request(call)
		if err != nil {
			if call == 0 {
				return failed("the request could not be built: " + err.Error())
			}
			stopped = "the request could not be built: " + err.Error()
			break
		}
		resp, answer, err := a.freeCall(c, info, body)
		switch {
		case err != nil && call == 0:
			return nil, err
		case err != nil:
			stopped = "the call failed: " + err.Error()
		case answer != nil && call == 0 && refused == nil,
			answer != nil && a.freeOnly && answer.status == http.StatusPaymentRequired:
			// The caller reads it: with the free allowance only a 402 sends
			// the rest of a split to the channel's next key.
			return answer.response(), nil
		case answer != nil && call == 0:
			return failed(fmt.Sprintf("NovelAI answered HTTP %d: %s", answer.status, upstreamMessage(answer.body)))
		case answer != nil:
			stopped = fmt.Sprintf("NovelAI answered HTTP %d: %s", answer.status, upstreamMessage(answer.body))
		}
		if stopped != "" {
			break
		}
		if plan.calls == 1 {
			a.servedFree(c, info, plan, 1, counted, diagnostic, "")
			return resp, nil
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(responseLimit)+1))
		service.CloseResponseBodyGracefully(resp)
		parsed, parseErr := ParseImages(data)
		switch {
		case readErr != nil && call == 0:
			// NovelAI accepted the call and may have spent Anlas on it.
			return nil, types.NewOpenAIError(readErr, types.ErrorCodeReadResponseBodyFailed, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
		case readErr != nil:
			stopped = "the answer could not be read: " + readErr.Error()
		case parseErr != nil || len(parsed) == 0 || len(data) > responseLimit:
			if call == 0 {
				return nil, noImageError(c, parseErr)
			}
			stopped = "NovelAI's answer held no image"
		}
		if stopped != "" {
			break
		}
		if len(parsed) > 1 {
			logger.LogDebug(c, "NovelAI free call %d answered %d images, keeping the first", call+1, len(parsed))
		}
		plan.made, plan.madeBytes, plan.madeBy = append(plan.made, parsed[0]), plan.madeBytes+len(parsed[0]), resp.Request
	}
	return a.madeAnswer(c, info, plan, counted, diagnostic, stopped)
}

// madeAnswer records a split whose calls made plan.made, stopped being why
// the rest were not made ("" when none is missing), and returns its images as
// one answer (freeAnswer). counted is the free body the request counts as.
func (a *Adaptor) madeAnswer(c *gin.Context, info *relaycommon.RelayInfo, plan *freePlan, counted []byte, diagnostic, stopped string) (*http.Response, error) {
	if len(plan.made) < plan.calls {
		logger.LogWarn(c, common.LogText("NovelAI free calls of channel #%d key #%d stopped after %d of %d images: %s", info.ChannelId, info.ChannelMultiKeyIndex, len(plan.made), plan.calls, stopped))
	}
	a.servedFree(c, info, plan, len(plan.made), counted, diagnostic, stopped)
	body, contentType, err := freeAnswer(plan.made, plan.answerJSON)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {contentType}, "Content-Length": {strconv.Itoa(len(body))}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       plan.madeBy,
	}, nil
}

// freeCall sends one free call on the request's key, and again after a 429
// while freeRetryDelays last: NovelAI generates nothing for a 429, and the
// call waits for the next. It returns NovelAI's 2xx answer unread, its other
// answer kept, or the send's error.
func (a *Adaptor) freeCall(c *gin.Context, info *relaycommon.RelayInfo, body []byte) (*http.Response, *keptAnswer, error) {
	for attempt := 0; ; attempt++ {
		resp, err := channel.DoApiRequest(a, c, info, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
			return resp, nil, nil
		}
		answer := keepAnswer(resp)
		if answer.status != http.StatusTooManyRequests || attempt == len(freeRetryDelays) {
			return nil, answer, nil
		}
		delay := freeRetryDelays[attempt]
		logger.LogDebug(c, "NovelAI free call answered 429, sending it again in %s", delay)
		timer := time.NewTimer(delay)
		select {
		case <-c.Request.Context().Done():
			timer.Stop()
			return nil, answer, nil
		case <-timer.C:
		}
	}
}

// servedFree records a request the free calls served with delivered images:
// the billed quantity, the generation the response code reads (the free
// canvas, steps and seeds, the usage of counted, the request JSON without
// images), what the consume log notes, and the admins' diagnostic.
func (a *Adaptor) servedFree(c *gin.Context, info *relaycommon.RelayInfo, plan *freePlan, delivered int, counted []byte, diagnostic, stopped string) {
	a.free = freeOutcome{served: true, freeOnly: a.freeOnly, asked: plan.samples, delivered: delivered, oneByOne: plan.calls > 1, enhanceMaxOff: plan.enhanceMax, tokens: RequestTokens(counted)}
	if a.call != nil {
		// One image a call, of the free canvas and steps.
		shape := a.call.freeForm()
		a.servedShape = &shape
	}
	if plan.freeWidth != plan.width || plan.freeHeight != plan.height {
		a.free.from, a.free.to = fmt.Sprintf("%dx%d", plan.width, plan.height), fmt.Sprintf("%dx%d", plan.freeWidth, plan.freeHeight)
	}
	if plan.toSteps != plan.steps {
		a.free.stepsFrom, a.free.stepsTo = plan.steps, plan.toSteps
	}
	info.UpdateImageCount(int64(delivered))
	if g := a.generation; g != nil {
		g.Width, g.Height, g.NSamples, g.Tokens = plan.freeWidth, plan.freeHeight, delivered, a.free.tokens
		if plan.steps > 0 {
			g.Steps = plan.toSteps
		}
		if plan.seed > 0 {
			g.Seed = plan.seed
		}
		if plan.seeded {
			g.Seeds = make([]int64, delivered)
			for i := range g.Seeds {
				g.Seeds[i] = plan.seedOf(i)
			}
		}
	}
	changes := a.freeChanges(plan)
	if changes == "" {
		// A request of the free allowance only already within the free limits.
		changes = "no change"
	}
	message := fmt.Sprintf("%s: %s, %d of %d images", diagnostic, changes, delivered, plan.samples)
	if stopped != "" {
		message += "; stopped: " + stopped
	}
	code, path := "novelai_free_fallback", "free"
	if a.freeOnly {
		code, path = "novelai_free_only", "free only"
	}
	info.RecordConversionDiagnostics(c, []types.ConversionDiagnostic{{
		Code: code, Path: path, Severity: types.ConversionDiagnosticWarning,
		From: info.RelayFormat, To: relayconstant.RelayFormatNovelAI, Message: message,
	}})
}

// freeAnswer is the answer of a split's images: a zip of stored entries
// image_0.png, image_1.webp, ... (named by format) with their CRC and sizes in
// the local headers, as NovelAI clients read a zip, or NovelAI's JSON
// {"images":[{"image":"<base64>"}, ...]} for a native client that accepts
// JSON.
func freeAnswer(images [][]byte, asJSON bool) ([]byte, string, error) {
	if asJSON {
		entries := make([]map[string]string, 0, len(images))
		for _, data := range images {
			entries = append(entries, map[string]string{"image": base64.StdEncoding.EncodeToString(data)})
		}
		body, err := common.Marshal(map[string]any{"images": entries})
		return body, "application/json", err
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for i, data := range images {
		extension := SniffImageFormat(data)
		if extension == formatJPEG {
			extension = "jpg"
		}
		entry, err := writer.CreateRaw(&zip.FileHeader{
			Name: fmt.Sprintf("image_%d.%s", i, extension), Method: zip.Store, CRC32: crc32.ChecksumIEEE(data),
			CompressedSize64: uint64(len(data)), UncompressedSize64: uint64(len(data)), ReaderVersion: 20, CreatorVersion: 20,
		})
		if err != nil {
			return nil, "", err
		}
		if _, err := entry.Write(data); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return archive.Bytes(), "application/x-zip-compressed", nil
}

// freeOutcome is what the free fallback, or the free allowance only
// (freeOnly), did for a request it served, for its consume log and its
// usage.
type freeOutcome struct {
	served, freeOnly bool
	// from and to are the canvas as asked and as generated, "" when the
	// canvas stayed; stepsFrom and stepsTo the steps, 0 when they stayed.
	from, to           string
	stepsFrom, stepsTo int
	// asked is the images the request asked for, delivered those generated.
	asked, delivered        int
	oneByOne, enhanceMaxOff bool
	// tokens is what the request counts as, from the free body.
	tokens GenerationTokens
}

// notes are the consume log's notes of a served request: what changed, never
// why (no note names the account's Anlas or the free limits), after "Free
// allowance only" for a token that chose it. They stay when the client left:
// they explain the charge.
func (o freeOutcome) notes() []*common.Message {
	if !o.served {
		return nil
	}
	var notes []*common.Message
	if o.freeOnly {
		notes = append(notes, common.NewMessage("Free allowance only"))
	}
	if o.from != "" {
		notes = append(notes, common.NewMessage("Size {{from}} → {{to}}", map[string]any{"from": o.from, "to": o.to}))
	}
	if o.stepsFrom != 0 {
		notes = append(notes, common.NewMessage("Steps {{from}} → {{to}}", map[string]any{"from": o.stepsFrom, "to": o.stepsTo}))
	}
	switch {
	case o.delivered < o.asked:
		notes = append(notes, common.NewMessage("{{count}} of {{total}} images generated", map[string]any{"count": o.delivered, "total": o.asked}))
	case o.oneByOne:
		notes = append(notes, common.NewMessage("{{count}} images generated one at a time", map[string]any{"count": o.delivered}))
	}
	if o.enhanceMaxOff {
		notes = append(notes, common.NewMessage("Enhance Max turned off"))
	}
	return notes
}
