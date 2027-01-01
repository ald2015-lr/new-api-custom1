package helper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/samber/lo"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

func GetAndValidateRequest(c *gin.Context, format types.RelayFormat) (request dto.Request, err error) {
	relayMode := relayconstant.Path2RelayMode(c.Request.URL.Path)

	switch format {
	case types.RelayFormatOpenAI:
		request, err = GetAndValidateTextRequest(c, relayMode)
	case types.RelayFormatGemini:
		if strings.HasPrefix(c.Request.URL.Path, "/v1beta/models/") || strings.HasPrefix(c.Request.URL.Path, "/v1/models/") {
			_, modelName, action, ok := common.ParseGeminiModelActionURL(c.Request.URL)
			if !ok {
				return nil, errors.New("invalid Gemini model path")
			}
			if (action == "embedContent" || action == "batchEmbedContents") && !canEmbed(c, modelName) {
				return nil, chatModelForEmbedding(c, modelName)
			}
			switch action {
			case "embedContent":
				request, err = GetAndValidateGeminiEmbeddingRequest(c)
			case "batchEmbedContents":
				request, err = GetAndValidateGeminiBatchEmbeddingRequest(c)
			default:
				request, err = GetAndValidateGeminiRequest(c)
			}
		} else {
			request, err = GetAndValidateGeminiRequest(c)
		}
	case types.RelayFormatClaude:
		request, err = GetAndValidateClaudeRequest(c)
	case types.RelayFormatOpenAIResponses:
		request, err = GetAndValidateResponsesRequest(c)
	case types.RelayFormatOpenAIResponsesCompaction:
		request, err = GetAndValidateResponsesCompactionRequest(c)
	case types.RelayFormatOpenAIAlphaSearch:
		request, err = GetAndValidateAlphaSearchRequest(c)
	case types.RelayFormatDeepSeekTools:
		request, err = GetAndValidateDeepSeekToolsRequest(c)

	case types.RelayFormatOpenAIImage:
		request, err = GetAndValidOpenAIImageRequest(c, relayMode)
	case types.RelayFormatEmbedding:
		request, err = GetAndValidateEmbeddingRequest(c, relayMode)
	case types.RelayFormatRerank:
		request, err = GetAndValidateRerankRequest(c)
	case types.RelayFormatOpenAIAudio:
		request, err = GetAndValidAudioRequest(c, relayMode)
	case types.RelayFormatOpenAIRealtime:
		request = &dto.BaseRequest{}
	case relayconstant.RelayFormatNovelAI:
		request, err = GetAndValidateNovelAIImageRequest(c)
	default:
		return nil, fmt.Errorf("unsupported relay format: %s", format)
	}
	return request, err
}

func GetAndValidAudioRequest(c *gin.Context, relayMode int) (*dto.AudioRequest, error) {
	audioRequest := &dto.AudioRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, audioRequest)
	if err != nil {
		return nil, err
	}
	switch relayMode {
	case relayconstant.RelayModeAudioSpeech:
		if audioRequest.Model == "" {
			return nil, errors.New("model is required")
		}
	default:
		if audioRequest.Model == "" {
			return nil, errors.New("model is required")
		}
		if audioRequest.ResponseFormat == "" {
			audioRequest.ResponseFormat = "json"
		}
	}
	return audioRequest, nil
}

func GetAndValidateRerankRequest(c *gin.Context) (*dto.RerankRequest, error) {
	var rerankRequest *dto.RerankRequest
	err := common.UnmarshalBodyReusableNoCopy(c, &rerankRequest)
	if err != nil {
		logger.LogError(c, common.LogText("getAndValidateTextRequest failed: %s", err.Error()))
		return nil, types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	if rerankRequest.Query == "" {
		return nil, types.NewError(fmt.Errorf("query is empty"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	if len(rerankRequest.Documents) == 0 {
		return nil, types.NewError(fmt.Errorf("documents is empty"), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	return rerankRequest, nil
}

func GetAndValidateEmbeddingRequest(c *gin.Context, relayMode int) (*dto.EmbeddingRequest, error) {
	var embeddingRequest *dto.EmbeddingRequest
	err := common.UnmarshalBodyReusableNoCopy(c, &embeddingRequest)
	if err != nil {
		logger.LogError(c, common.LogText("getAndValidateTextRequest failed: %s", err.Error()))
		return nil, types.NewError(err, types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	if embeddingRequest.Input == nil {
		return nil, fmt.Errorf("input is empty")
	}
	if relayMode == relayconstant.RelayModeModerations && embeddingRequest.Model == "" {
		embeddingRequest.Model = "omni-moderation-latest"
	}
	if relayMode == relayconstant.RelayModeEmbeddings && embeddingRequest.Model == "" {
		embeddingRequest.Model = c.Param("model")
	}
	if relayMode == relayconstant.RelayModeEmbeddings && !canEmbed(c, embeddingRequest.Model) {
		return nil, chatModelForEmbedding(c, embeddingRequest.Model)
	}
	return embeddingRequest, nil
}

// canEmbed is false for a chat model. Clients with a vector memory send every
// message to the chat model that was entered there, which answers it like a
// question and is charged for it. An administrator can give a model whose name
// misleads the embeddings endpoint, and the routes of a channel that has its own
// say themselves what it answers.
func canEmbed(c *gin.Context, modelName string) bool {
	if !common.IsChatOnlyModel(modelName) {
		return true
	}
	switch common.GetContextKeyInt(c, constant.ContextKeyChannelType) {
	case constant.ChannelTypeAdvancedCustom, constant.ChannelTypeTaskPlugin, constant.ChannelTypeVLLM, constant.ChannelTypeSGLang:
		return true
	}
	return slices.Contains(model.GetModelSupportEndpointTypes(modelName), constant.EndpointTypeEmbeddings)
}

func chatModelForEmbedding(c *gin.Context, modelName string) error {
	return errors.New(i18n.T(c, i18n.MsgEmbeddingChatModel, map[string]any{"Model": modelName}))
}

// EmbeddingAnswerError is the error for an embedding request that a chat model
// answered, which the name did not show: the answer has a text and no vector. It
// is refunded, and no other channel is tried, which would answer the same.
func EmbeddingAnswerError(c *gin.Context, info *relaycommon.RelayInfo, body []byte) *types.NewAPIError {
	if !ojson.GetBytes(body, "choices").IsArray() && !ojson.GetBytes(body, "candidates").IsArray() {
		return nil
	}
	return types.NewErrorWithStatusCode(chatModelForEmbedding(c, info.OriginModelName), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
}

// maxTokensLimit bounds user-supplied max token fields. These values feed
// pre-consume quota math (preConsumedTokens * ratio); an unbounded value can
// overflow the conversion and corrupt billing.
const maxTokensLimit = math.MaxInt32 / 2

// ExceedsMaxTokensLimit checks token limits before they reach billing arithmetic.
func ExceedsMaxTokensLimit(values ...*uint) bool {
	for _, v := range values {
		if lo.FromPtrOr(v, uint(0)) > maxTokensLimit {
			return true
		}
	}
	return false
}

func GetAndValidateResponsesRequest(c *gin.Context) (*dto.OpenAIResponsesRequest, error) {
	request := &dto.OpenAIResponsesRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, request)
	if err != nil {
		return nil, err
	}
	if request.Model == "" {
		return nil, errors.New("model is required")
	}
	if request.Input == nil {
		return nil, errors.New("input is required")
	}
	if ExceedsMaxTokensLimit(request.MaxOutputTokens) {
		return nil, errors.New("max_output_tokens is invalid")
	}
	return request, nil
}

func GetAndValidateAlphaSearchRequest(c *gin.Context) (*dto.AlphaSearchRequest, error) {
	request := &dto.AlphaSearchRequest{}
	if err := common.UnmarshalBodyReusableNoCopy(c, request); err != nil {
		return nil, err
	}
	if request.Model == "" {
		return nil, errors.New("model is required")
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	rawBody, err := storage.Bytes()
	if err != nil {
		return nil, err
	}
	request.RawBody = rawBody
	return request, nil
}

// GetAndValidateDeepSeekToolsRequest keeps the raw body for forwarding. The
// upstream validates query/url itself, and no field changes the per-call price.
func GetAndValidateDeepSeekToolsRequest(c *gin.Context) (*dto.DeepSeekToolsRequest, error) {
	request := &dto.DeepSeekToolsRequest{}
	if err := common.UnmarshalBodyReusableNoCopy(c, request); err != nil {
		return nil, err
	}
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	rawBody, err := storage.Bytes()
	if err != nil {
		return nil, err
	}
	if len(rawBody) == 0 {
		return nil, errors.New("request body is empty")
	}
	request.RawBody = rawBody
	return request, nil
}

func GetAndValidateResponsesCompactionRequest(c *gin.Context) (*dto.OpenAIResponsesCompactionRequest, error) {
	request := &dto.OpenAIResponsesCompactionRequest{}
	if err := common.UnmarshalBodyReusableNoCopy(c, request); err != nil {
		return nil, err
	}
	if request.Model == "" {
		return nil, errors.New("model is required")
	}
	return request, nil
}

func GetAndValidOpenAIImageRequest(c *gin.Context, relayMode int) (*dto.ImageRequest, error) {
	imageRequest := &dto.ImageRequest{}

	switch relayMode {
	case relayconstant.RelayModeImagesEdits:
		if strings.Contains(c.Request.Header.Get("Content-Type"), "multipart/form-data") {
			form, err := common.ParseMultipartFormReusable(c)
			if err != nil {
				return nil, fmt.Errorf("failed to parse image edit form request: %w", err)
			}
			formData := url.Values(form.Value)
			c.Request.MultipartForm = form
			c.Request.PostForm = formData
			imageRequest.Prompt = formData.Get("prompt")
			imageRequest.Model = formData.Get("model")
			if nValue := strings.TrimSpace(formData.Get("n")); nValue != "" {
				n, err := strconv.Atoi(nValue)
				if err != nil || n < 0 || n > dto.MaxImageN {
					return nil, fmt.Errorf("n must be an integer between 1 and %d", dto.MaxImageN)
				}
				imageRequest.N = common.GetPointer(uint(n))
			}
			imageRequest.Quality = formData.Get("quality")
			imageRequest.Size = formData.Get("size")
			if parameters := formData.Get("parameters"); parameters != "" {
				imageRequest.Extra = map[string]json.RawMessage{"parameters": json.RawMessage(parameters)}
			}
			if streamValue := strings.TrimSpace(formData.Get("stream")); streamValue != "" {
				stream, err := strconv.ParseBool(streamValue)
				if err != nil {
					return nil, fmt.Errorf("invalid stream value: %w", err)
				}
				imageRequest.Stream = common.GetPointer(stream)
			}
			if imageValue := formData.Get("image"); imageValue != "" {
				imageRequest.Image, _ = common.Marshal(imageValue)
			}

			if imageRequest.Model == "gpt-image-1" {
				if imageRequest.Quality == "" {
					imageRequest.Quality = "standard"
				}
			}
			if imageRequest.N == nil || *imageRequest.N == 0 {
				imageRequest.N = common.GetPointer(uint(1))
			}

			hasWatermark := formData.Has("watermark")
			if hasWatermark {
				watermark := formData.Get("watermark") == "true"
				imageRequest.Watermark = &watermark
			}
			break
		}
		fallthrough
	default:
		err := common.UnmarshalBodyReusableNoCopy(c, imageRequest)
		if err != nil {
			return nil, err
		}

		if imageRequest.Model == "" {
			return nil, errors.New("model is required")
		}

		if strings.Contains(imageRequest.Size, "×") {
			return nil, errors.New("size an unexpected error occurred in the parameter, please use 'x' instead of the multiplication sign '×'")
		}

		if imageRequest.N != nil && *imageRequest.N > dto.MaxImageN {
			return nil, fmt.Errorf("n must be an integer between 1 and %d", dto.MaxImageN)
		}

		if err := imageRequest.NormalizeLegacyDalleImageRequest(); err != nil {
			return nil, err
		}
		if imageRequest.Model == "gpt-image-1" {
			if imageRequest.Quality == "" {
				imageRequest.Quality = "auto"
			}
		}

		//if imageRequest.Prompt == "" {
		//	return nil, errors.New("prompt is required")
		//}

		if imageRequest.N == nil || *imageRequest.N == 0 {
			imageRequest.N = common.GetPointer(uint(1))
		}
	}

	// Provider parameters can override the top-level count. Validate before
	// pricing so malformed multipliers return a client error, not a pricing
	// failure after reservation has started.
	if raw, exists := imageRequest.Extra["parameters"]; exists {
		parameters := &dto.ImageBillingParameters{}
		if err := common.Unmarshal(raw, parameters); err != nil {
			return nil, fmt.Errorf("invalid image parameters: %w", err)
		}
		imageRequest.BillingParameters = parameters
	}
	if _, err := imageRequest.ImageCount(false); err != nil {
		return nil, err
	}
	return imageRequest, nil
}

// NovelAIRequestJSON returns the request JSON of a NovelAI generate-image
// call: the body itself, or for multipart/form-data the one field named
// request, sent as a form value or as a file part. The body is left in place
// for forwarding. Any other body must come without a Content-Type or as
// application/json, with unambiguous parameters and a UTF-8 charset if one is
// named.
//
// The upstream parses the same forwarded bytes with its own multipart parser,
// so a form that parsers can read differently is rejected instead of being
// billed as Go reads it. The form's Content-Type must name a boundary. Every
// part must carry exactly one form-data Content-Disposition with a non-empty
// name, and no transfer encoding but an identity one (Go's NextPart would
// decode quoted-printable unseen). These headers, and the request field's
// Content-Type, must be unambiguous (see unambiguousMediaParams).
func NovelAIRequestJSON(c *gin.Context) ([]byte, error) {
	storage, err := common.GetBodyStorage(c)
	if err != nil {
		return nil, err
	}
	defer func() {
		if _, seekErr := storage.Seek(0, io.SeekStart); seekErr == nil {
			c.Request.Body = io.NopCloser(storage)
		}
	}()
	contentType := c.Request.Header.Get("Content-Type")
	if base, _, _ := strings.Cut(contentType, ";"); !strings.EqualFold(strings.TrimSpace(base), gin.MIMEMultipartPOSTForm) {
		// The upstream decodes the body by its Content-Type as well; under
		// any other type or charset it could read other values than the ones
		// billed here.
		if contentType != "" {
			if mediaType, _, ok := unambiguousMediaParams(contentType); !ok || mediaType != gin.MIMEJSON {
				return nil, errors.New(i18n.T(c, i18n.MsgNovelAIContentTypeInvalid))
			}
		}
		return storage.Bytes()
	}
	invalid := func(reason string) error {
		return errors.New(i18n.T(c, i18n.MsgNovelAIMultipartInvalid, map[string]any{"Error": reason}))
	}
	_, params, ok := unambiguousMediaParams(contentType)
	if !ok || params["boundary"] == "" {
		return nil, invalid("ambiguous Content-Type")
	}
	if _, err := storage.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	reader := multipart.NewReader(storage, params["boundary"])
	var requestJSON []byte
	found := false
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, invalid(err.Error())
		}
		for _, name := range []string{"Content-Disposition", "Content-Type", "Content-Transfer-Encoding"} {
			if len(part.Header.Values(name)) > 1 {
				return nil, invalid("repeated " + name)
			}
		}
		disposition, dispositionParams, ok := unambiguousMediaParams(part.Header.Get("Content-Disposition"))
		if !ok || disposition != "form-data" || dispositionParams["name"] == "" {
			return nil, invalid("ambiguous Content-Disposition")
		}
		switch strings.ToLower(strings.TrimSpace(part.Header.Get("Content-Transfer-Encoding"))) {
		case "", "7bit", "8bit", "binary":
		default:
			return nil, invalid("unsupported Content-Transfer-Encoding")
		}
		if dispositionParams["name"] != "request" {
			continue
		}
		// The upstream reads one request; a second one could carry another
		// image count than the one billed.
		if found {
			return nil, errors.New(i18n.T(c, i18n.MsgNovelAIRequestFieldMissing))
		}
		if partType := part.Header.Get("Content-Type"); partType != "" {
			if _, _, ok := unambiguousMediaParams(partType); !ok {
				return nil, invalid("ambiguous Content-Type of the request field")
			}
		}
		if requestJSON, err = io.ReadAll(part); err != nil {
			return nil, invalid(err.Error())
		}
		found = true
	}
	if !found {
		return nil, errors.New(i18n.T(c, i18n.MsgNovelAIRequestFieldMissing))
	}
	return requestJSON, nil
}

// unambiguousMediaParams parses a Content-Type or Content-Disposition value
// of a request whose bytes another MIME parser reads too, and reports false
// unless every parser reads it alike: mime.ParseMediaType must accept it, no
// parameter may use RFC 2231 extended or continued syntax (name*=, name*0=),
// which ParseMediaType folds into the plain name while other parsers keep the
// plain value, and a charset must be UTF-8, since parsers that decode a field
// by it read other text than these bytes.
func unambiguousMediaParams(value string) (string, map[string]string, bool) {
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil {
		return "", nil, false
	}
	if charset, ok := params["charset"]; ok && !strings.EqualFold(charset, "utf-8") {
		return "", nil, false
	}
	// ParseMediaType accepted the value, so each parameter name follows an
	// unquoted ";" and ends at its "=".
	inName, quoted, escaped := false, false, false
	for _, r := range value {
		switch {
		case escaped:
			escaped = false
		case quoted:
			escaped = r == '\\'
			quoted = r != '"'
		case r == '"':
			quoted = true
		case r == ';':
			inName = true
		case r == '=':
			inName = false
		case r == '*' && inName:
			return "", nil, false
		}
	}
	return mediaType, params, true
}

// GetAndValidateNovelAIImageRequest validates a NovelAI generate-image request
// (JSON body or multipart request field) and returns it as an image request
// carrying only what billing reads: model, the input prompt and
// parameters.n_samples as the image count. parameters.width and height, which
// the request's tokens scale with, are bounded too. The client body itself is
// forwarded unchanged.
func GetAndValidateNovelAIImageRequest(c *gin.Context) (*dto.ImageRequest, error) {
	requestJSON, err := NovelAIRequestJSON(c)
	if err != nil {
		return nil, err
	}
	// ojson validates with its own stack, so a deeply nested request cannot
	// overflow the goroutine stack and end the process.
	if !ojson.ValidBytes(requestJSON) {
		return nil, errors.New(i18n.T(c, i18n.MsgNovelAIRequestInvalid))
	}
	request := ojson.ParseBytes(requestJSON)
	if !request.IsObject() {
		return nil, errors.New(i18n.T(c, i18n.MsgNovelAIRequestInvalid))
	}
	model, err := novelAIRequestMember(c, request, "model")
	if err != nil {
		return nil, err
	}
	if model.Type != ojson.String || model.String() == "" {
		return nil, errors.New(i18n.T(c, i18n.MsgDistributorModelNameRequired))
	}
	parameters, err := novelAIRequestMember(c, request, "parameters")
	if err != nil {
		return nil, err
	}
	// n_samples becomes the billing multiplier, so it is bounded here like the
	// OpenAI image n.
	count := 1
	if parameters.Exists() && parameters.Type != ojson.Null {
		if !parameters.IsObject() {
			return nil, errors.New(i18n.T(c, i18n.MsgNovelAIParametersInvalid))
		}
		samples, err := novelAIRequestMember(c, parameters, "n_samples")
		if err != nil {
			return nil, err
		}
		if samples.Exists() && samples.Type != ojson.Null {
			n, convErr := strconv.Atoi(samples.Raw)
			if samples.Type != ojson.Number || convErr != nil || n < 1 || n > dto.MaxImageN {
				return nil, errors.New(i18n.T(c, i18n.MsgNovelAINSamplesInvalid, map[string]any{"Max": dto.MaxImageN}))
			}
			count = n
		}
		// width x height is the canvas, which each image counts as in tokens
		// (novelai.RequestTokens) and a token price bills, so it is bounded
		// as NovelAI bounds it: each side a whole number, and the canvas, with
		// NovelAI's default for a side not given, at most NovelAIMaxPixels. A
		// value the count could not read would bill the default canvas.
		canvas := int64(1)
		for _, side := range [...]struct {
			key      string
			fallback int
		}{{"width", relayconstant.NovelAIDefaultWidth}, {"height", relayconstant.NovelAIDefaultHeight}} {
			value, err := novelAIRequestMember(c, parameters, side.key)
			if err != nil {
				return nil, err
			}
			length := side.fallback
			if value.Exists() && value.Type != ojson.Null {
				n, convErr := strconv.Atoi(value.Raw)
				if value.Type != ojson.Number || convErr != nil || n < 1 || n > relayconstant.NovelAIMaxPixels {
					return nil, errors.New(i18n.T(c, i18n.MsgNovelAIDimensionsInvalid, map[string]any{"Max": relayconstant.NovelAIMaxPixels}))
				}
				length = n
			}
			canvas *= int64(length)
		}
		if canvas > relayconstant.NovelAIMaxPixels {
			return nil, errors.New(i18n.T(c, i18n.MsgNovelAIDimensionsInvalid, map[string]any{"Max": relayconstant.NovelAIMaxPixels}))
		}
		if err := validateNovelAIPricedParameters(c, parameters); err != nil {
			return nil, err
		}
	}
	// The prompt feeds the sensitive word check and token estimation.
	input, err := novelAIRequestMember(c, request, "input")
	if err != nil {
		return nil, err
	}
	imageRequest := &dto.ImageRequest{Model: model.String(), N: common.GetPointer(uint(count))}
	if input.Type == ojson.String {
		imageRequest.Prompt = input.String()
	}
	return imageRequest, nil
}

// validateNovelAIPricedParameters checks the parameters the NovelAI price
// table reads besides the image count and canvas (novelai readCall): steps a
// whole number, an edit's strengths numbers (img2img an object), Enhance Max
// and SMEA booleans, each at most once. A value of another type, such as
// "50" for steps, would be priced at NovelAI's default while an upstream
// that coerces it charges what it reads.
func validateNovelAIPricedParameters(c *gin.Context, parameters ojson.Result) error {
	invalid := func(field string) error {
		return errors.New(i18n.T(c, i18n.MsgNovelAIFieldInvalid, map[string]any{"Field": "parameters." + field}))
	}
	for _, member := range [...]struct {
		key     string
		boolean bool
	}{{key: "steps"}, {key: "strength"}, {key: "inpaintImg2ImgStrength"}, {key: "upscaled_enhance", boolean: true}, {key: "sm", boolean: true}, {key: "sm_dyn", boolean: true}} {
		value, err := novelAIRequestMember(c, parameters, member.key)
		if err != nil {
			return err
		}
		switch {
		case !value.Exists() || value.Type == ojson.Null:
		case member.boolean:
			if value.Type != ojson.True && value.Type != ojson.False {
				return invalid(member.key)
			}
		case value.Type != ojson.Number:
			return invalid(member.key)
		case member.key == "steps" && value.Num != math.Trunc(value.Num):
			return invalid(member.key)
		}
	}
	img2img, err := novelAIRequestMember(c, parameters, "img2img")
	if err != nil || !img2img.Exists() || img2img.Type == ojson.Null {
		return err
	}
	if !img2img.IsObject() {
		return invalid("img2img")
	}
	strength, err := novelAIRequestMember(c, img2img, "strength")
	if err != nil {
		return err
	}
	if strength.Exists() && strength.Type != ojson.Null && strength.Type != ojson.Number {
		return invalid("img2img.strength")
	}
	return nil
}

// novelAIRequestMember returns the member key of a NovelAI request object.
// Keys match case-insensitively and must occur once, so a repeated or
// differently cased key cannot carry a value the upstream reads but billing
// does not.
func novelAIRequestMember(c *gin.Context, object ojson.Result, key string) (ojson.Result, error) {
	var member ojson.Result
	matches := 0
	object.ForEach(func(name, value ojson.Result) bool {
		if strings.EqualFold(name.String(), key) {
			member = value
			matches++
		}
		return true
	})
	if matches > 1 {
		return ojson.Result{}, errors.New(i18n.T(c, i18n.MsgNovelAIFieldRepeated, map[string]any{"Field": key}))
	}
	return member, nil
}

func GetAndValidateClaudeRequest(c *gin.Context) (textRequest *dto.ClaudeRequest, err error) {
	textRequest = &dto.ClaudeRequest{}
	err = common.UnmarshalBodyReusableNoCopy(c, textRequest)
	if err != nil {
		return nil, err
	}
	if textRequest.Messages == nil || len(textRequest.Messages) == 0 {
		return nil, errors.New("field messages is required")
	}
	if textRequest.Model == "" {
		return nil, errors.New("field model is required")
	}
	if ExceedsMaxTokensLimit(textRequest.MaxTokens, textRequest.MaxTokensToSample) {
		return nil, errors.New("max_tokens is invalid")
	}

	//if textRequest.Stream {
	//	relayInfo.IsStream = true
	//}

	return textRequest, nil
}

func GetAndValidateTextRequest(c *gin.Context, relayMode int) (*dto.GeneralOpenAIRequest, error) {
	textRequest := &dto.GeneralOpenAIRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, textRequest)
	if err != nil {
		return nil, err
	}

	if relayMode == relayconstant.RelayModeModerations && textRequest.Model == "" {
		textRequest.Model = "text-moderation-latest"
	}
	if relayMode == relayconstant.RelayModeEmbeddings && textRequest.Model == "" {
		textRequest.Model = c.Param("model")
	}

	if ExceedsMaxTokensLimit(textRequest.MaxTokens, textRequest.MaxCompletionTokens) {
		return nil, errors.New("max_tokens is invalid")
	}
	if ExceedsMaxTokensLimit(textRequest.MinTokens) {
		return nil, errors.New("min_tokens is invalid")
	}
	if textRequest.Model == "" {
		return nil, errors.New("model is required")
	}
	if textRequest.WebSearchOptions != nil {
		if textRequest.WebSearchOptions.SearchContextSize != "" {
			validSizes := map[string]bool{
				"high":   true,
				"medium": true,
				"low":    true,
			}
			if !validSizes[textRequest.WebSearchOptions.SearchContextSize] {
				return nil, errors.New("invalid search_context_size, must be one of: high, medium, low")
			}
		} else {
			textRequest.WebSearchOptions.SearchContextSize = "medium"
		}
	}
	switch relayMode {
	case relayconstant.RelayModeCompletions:
		if textRequest.Prompt == "" {
			return nil, errors.New("field prompt is required")
		}
	case relayconstant.RelayModeChatCompletions:
		// For FIM (Fill-in-the-middle) requests with prefix/suffix, messages is optional
		// It will be filled by provider-specific adaptors if needed (e.g., SiliconFlow)。Or it is allowed by model vendor(s) (e.g., DeepSeek)
		if len(textRequest.Messages) == 0 && textRequest.Prefix == nil && textRequest.Suffix == nil {
			return nil, errors.New("field messages is required")
		}
	case relayconstant.RelayModeEmbeddings:
	case relayconstant.RelayModeModerations:
		if textRequest.Input == nil || textRequest.Input == "" {
			return nil, errors.New("field input is required")
		}
	case relayconstant.RelayModeEdits:
		if textRequest.Instruction == "" {
			return nil, errors.New("field instruction is required")
		}
	}
	return textRequest, nil
}

func GetAndValidateGeminiRequest(c *gin.Context) (*dto.GeminiChatRequest, error) {
	request := &dto.GeminiChatRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, request)
	if err != nil {
		return nil, err
	}
	if len(request.Contents) == 0 && len(request.Requests) == 0 {
		return nil, errors.New("contents is required")
	}
	if ExceedsMaxTokensLimit(request.GenerationConfig.MaxOutputTokens) {
		return nil, errors.New("maxOutputTokens is invalid")
	}

	//if c.Query("alt") == "sse" {
	//	relayInfo.IsStream = true
	//}

	return request, nil
}

func GetAndValidateGeminiEmbeddingRequest(c *gin.Context) (*dto.GeminiEmbeddingRequest, error) {
	request := &dto.GeminiEmbeddingRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, request)
	if err != nil {
		return nil, err
	}
	return request, nil
}

func GetAndValidateGeminiBatchEmbeddingRequest(c *gin.Context) (*dto.GeminiBatchEmbeddingRequest, error) {
	request := &dto.GeminiBatchEmbeddingRequest{}
	err := common.UnmarshalBodyReusableNoCopy(c, request)
	if err != nil {
		return nil, err
	}
	return request, nil
}
