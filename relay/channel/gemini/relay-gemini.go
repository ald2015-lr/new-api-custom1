package gemini

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relaymode "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func buildUsageFromGeminiMetadata(metadata *dto.GeminiUsageMetadata, fallbackPromptTokens int) dto.Usage {
	usage := relayconvert.UsageFromGeminiMetadata(metadata, fallbackPromptTokens)
	if usage == nil {
		return dto.Usage{}
	}
	return *usage
}

func attachEstimatedGeminiBillingUsage(usage *dto.Usage) *dto.Usage {
	if usage != nil && usage.BillingUsage == nil {
		usage.BillingUsage = dto.NewEstimatedGeminiChatBillingUsage(usage)
	}
	return usage
}

// patchGeminiZeroCompletionUsage estimates completion tokens locally when upstream
// usageMetadata was billable but reported zero completion tokens even though output
// content was actually received. Typical case: the client aborts a stream before the
// final chunk that carries candidatesTokenCount, leaving prompt-only metadata; without
// this patch the output side would settle at zero quota.
func patchGeminiZeroCompletionUsage(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage, responseText string, inlineOutput geminiInlineOutput) {
	if usage == nil || usage.CompletionTokens > 0 {
		return
	}
	inlineTokens, _ := inlineOutput.estimate()
	if responseText == "" && inlineTokens == 0 {
		return
	}
	estimated := service.ResponseText2Usage(c, responseText, info.UpstreamModelName, usage.PromptTokens)
	usage.CompletionTokens = estimated.CompletionTokens
	usedInline := inlineOutput.fillZeroCompletion(usage)
	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	// Settlement prefers BillingUsage, so fill the missing completion in the
	// original upstream dialect without discarding cache or modality details.
	if usage.BillingUsage != nil {
		// 回包仍按原逻辑补候选数。计费要保留已含推理或可从总量推导输出的快照，
		// 也不能把全零快照补成仅含输出的有效用量，从而丢掉外层输入。
		if native, ok := usage.BillingUsage.CanonicalUsage(); !ok || native.CompletionTokens > 0 {
			billed := *usage
			info.Generation.Usage = &billed
		}
		usage.BillingUsage = dto.CloneBillingUsageWithEstimatedCompletion(usage.BillingUsage, usage.CompletionTokens)
		if usedInline && usage.BillingUsage.GeminiUsageMetadata != nil {
			// Settlement sums every AUDIO entry, so the inline estimate replaces
			// any upstream AUDIO entry (or clears it when only images were estimated).
			metadata := usage.BillingUsage.GeminiUsageMetadata
			metadata.CandidatesTokensDetails = slices.DeleteFunc(metadata.CandidatesTokensDetails, func(detail dto.GeminiPromptTokensDetails) bool {
				return strings.EqualFold(strings.TrimSpace(detail.Modality), "AUDIO")
			})
			if audioTokens := usage.CompletionTokenDetails.AudioTokens; audioTokens > 0 {
				metadata.CandidatesTokensDetails = append(metadata.CandidatesTokensDetails, dto.GeminiPromptTokensDetails{Modality: "AUDIO", TokenCount: audioTokens})
			}
		}
	} else {
		usage.BillingUsage = dto.NewEstimatedGeminiChatBillingUsage(usage)
	}
}

func geminiResponseUsageText(response *dto.GeminiChatResponse) string {
	if response == nil {
		return ""
	}
	var text strings.Builder
	for _, candidate := range response.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.Text != "" {
				text.WriteString(part.Text)
			}
			// Function calls are most of an agent turn's output.
			if part.FunctionCall != nil {
				text.WriteString(part.FunctionCall.FunctionName)
				args, _ := common.Marshal(part.FunctionCall.Arguments)
				text.Write(args)
			}
		}
	}
	return text.String()
}

// observeGeminiResponse 在客户端转换之前读取每个原生响应或流帧。finishReason
// 既可能表示正常结束，也可能是拒绝或生成失败。后续帧不能抹掉已经生成的内容。
func observeGeminiResponse(c *gin.Context, info *relaycommon.RelayInfo, response *dto.GeminiChatResponse, raw []byte, grounding *geminiGroundingCounter) {
	info.ObserveResponseModel(ojson.GetBytes(raw, "modelVersion").Str)
	if len(response.Candidates) == 0 {
		if feedback := response.PromptFeedback; feedback != nil && feedback.BlockReason != nil {
			info.PerformanceBusinessRejection = true
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, fmt.Sprintf("gemini_block_reason=%s", *feedback.BlockReason))
			// The block is Gemini's whole answer, as final as a SAFETY
			// finishReason, not a stream cut before its end.
			info.StreamStatus.MarkCompleted()
		}
	}
	if noteGeminiFilteredAnswer(c, response) {
		info.PerformanceBusinessRejection = true
	}
	finished := false
	for _, candidate := range response.Candidates {
		info.Generation.HasOutput = info.Generation.HasOutput || slices.ContainsFunc(candidate.Content.Parts, geminiPartHasOutput)
		if candidate.FinishReason == nil {
			continue
		}
		switch reason := *candidate.FinishReason; reason {
		case "", "FINISH_REASON_UNSPECIFIED":
			continue
		case "MALFORMED_FUNCTION_CALL", "MALFORMED_RESPONSE", "NO_IMAGE", "IMAGE_OTHER", "UNEXPECTED_TOOL_CALL":
			info.StreamStatus.MarkFailed(reason, "", 0)
			continue
		}
		finished = true
		info.StreamStatus.MarkCompleted()
	}
	if info.StreamStatus == nil {
		info.Generation.JSONUnfinished = !finished
	}
	// Commit on every frame so a client abort keeps the queries seen so far.
	grounding.observe(response)
	grounding.commit(info)
	countGeminiBillableFunctionCalls(info, response)
}

// Some delivered parts, such as executable code or non-PCM audio, don't
// contribute to the local token estimate. An empty part is just metadata.
func geminiPartHasOutput(part dto.GeminiPart) bool {
	return part.Text != "" || part.FunctionCall != nil || part.FunctionResponse != nil ||
		part.InlineData != nil && strings.TrimSpace(part.InlineData.Data) != "" ||
		part.FileData != nil && part.FileData.FileUri != "" ||
		part.ExecutableCode != nil && part.ExecutableCode.Code != "" ||
		part.CodeExecutionResult != nil && (part.CodeExecutionResult.Output != "" || part.CodeExecutionResult.Outcome != "")
}

// geminiGroundingCounter accumulates Google Search grounding across one
// upstream response (every stream frame and candidate). Gemini 3 bills each
// unique non-empty search query ("we ignore the empty web search queries when
// counting unique queries", ai.google.dev/gemini-api/docs/google-search);
// Gemini 2.5 and older bill once per grounded prompt, counted here when the
// response carries any search query. Both quantities are recorded and the
// tool price table decides which one costs money for a model. Image-search
// queries count like web-search queries; Google documents no separate rule.
// Google documents no response field holding the billed count, so the unique
// query set is the best available evidence, not a guaranteed match.
type geminiGroundingCounter struct {
	queries map[string]struct{}
}

func (g *geminiGroundingCounter) observe(response *dto.GeminiChatResponse) {
	for _, candidate := range response.Candidates {
		metadata := candidate.GroundingMetadata
		if metadata == nil {
			continue
		}
		for _, query := range slices.Concat(metadata.WebSearchQueries, metadata.ImageSearchQueries) {
			query = strings.TrimSpace(query)
			if query == "" {
				continue
			}
			if g.queries == nil {
				g.queries = make(map[string]struct{})
			}
			g.queries[query] = struct{}{}
		}
	}
}

func (g *geminiGroundingCounter) commit(info *relaycommon.RelayInfo) {
	if len(g.queries) == 0 {
		return
	}
	info.SetBillableToolCount(dto.BuildInToolGoogleSearch, len(g.queries))
	info.SetBillableToolCount(relaycommon.GoogleSearchGroundedPromptTool, 1)
}

func countGeminiBillableFunctionCalls(info *relaycommon.RelayInfo, response *dto.GeminiChatResponse) {
	if info == nil || response == nil {
		return
	}
	for _, candidate := range response.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.FunctionCall == nil {
				continue
			}
			if part.FunctionCall.WillContinue != nil && *part.FunctionCall.WillContinue {
				continue
			}
			info.CountBillableToolCallOnce(dto.BuildInCallFunctionCall, part.FunctionCall.FunctionName, part.FunctionCall.ID)
		}
	}
}

// Only native generation forwards every candidate. Other protocols can discard
// parts during conversion, and a flat request price must not become a unit price.
func billsGeminiImages(info *relaycommon.RelayInfo) bool {
	return info.RelayMode == relaymode.RelayModeGemini &&
		info.TieredBillingSnapshot != nil && info.TieredBillingSnapshot.EstimatedImageCount != nil
}

// geminiEnvelopeError is the error of a body {"error": {...}} that came with
// status 200, with the status it names.
func geminiEnvelopeError(envelope ojson.Result) *types.NewAPIError {
	var upstreamError types.OpenAIError
	_ = common.UnmarshalJsonStr(envelope.Raw, &upstreamError)
	statusCode := int(envelope.Get("code").Int())
	if statusCode < http.StatusBadRequest {
		statusCode = http.StatusInternalServerError
	}
	return types.WithOpenAIError(upstreamError, statusCode)
}

// decodeGeminiResponse 统一处理原生、Chat、Claude 和 Responses 使用的非流式回包。
func decodeGeminiResponse(c *gin.Context, info *relaycommon.RelayInfo, body []byte, response *dto.GeminiChatResponse) (*dto.Usage, *types.NewAPIError) {
	if err := common.Unmarshal(body, response); err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	var grounding geminiGroundingCounter
	observeGeminiResponse(c, info, response, body, &grounding)
	usage := buildUsageFromGeminiResponse(c, info, response)
	return &usage, nil
}

func buildUsageFromGeminiResponse(c *gin.Context, info *relaycommon.RelayInfo, response *dto.GeminiChatResponse) dto.Usage {
	var usage *dto.Usage
	if metadata := response.GetUsageMetadata(); dto.HasGeminiUsageMetadataTokens(metadata) {
		mapped := buildUsageFromGeminiMetadata(metadata, info.GetEstimatePromptTokens())
		usage = &mapped
	}
	perImage := billsGeminiImages(info)
	var inlineOutput geminiInlineOutput
	if perImage || usage == nil || usage.CompletionTokens == 0 {
		inlineOutput.observe(response)
	}
	if perImage {
		info.UpdateImageCount(inlineOutput.rendered)
	}
	if usage != nil {
		if usage.CompletionTokens == 0 {
			patchGeminiZeroCompletionUsage(c, info, usage, geminiResponseUsageText(response), inlineOutput)
		}
		return *usage
	}
	usage = service.ResponseText2Usage(c, geminiResponseUsageText(response), info.UpstreamModelName, info.GetEstimatePromptTokens())
	if inlineOutput.fillZeroCompletion(usage) {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	attachEstimatedGeminiBillingUsage(usage)
	return *usage
}

const (
	// geminiInlineImageCompletionTokens is the completion estimate for one
	// inline image when upstream reports no completion tokens.
	geminiInlineImageCompletionTokens = 1400
	// geminiAudioTokensPerSecond is Gemini's audio token rate: "Audio tokens
	// correspond to 25 tokens per second of audio"
	// (ai.google.dev/gemini-api/docs/pricing).
	geminiAudioTokensPerSecond = 25
)

// geminiInlineOutput estimates the completion tokens of inline media when
// upstream usageMetadata does not report them. Each non-empty image/* part
// counts geminiInlineImageCompletionTokens. PCM audio (audio/l16 or audio/pcm
// with a rate, as Gemini TTS returns) counts geminiAudioTokensPerSecond, with
// its length taken from the 16-bit sample count. Other audio has no measurable
// length here and other media is not image output, so both add nothing.
type geminiInlineOutput struct {
	rendered int64 // Excludes thought images even when they contribute to the token estimate.
	images   int
	audio    time.Duration
}

func (o *geminiInlineOutput) observe(response *dto.GeminiChatResponse) {
	if response == nil {
		return
	}
	for _, candidate := range response.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.InlineData == nil {
				continue
			}
			mediaType, params, err := mime.ParseMediaType(part.InlineData.MimeType)
			if err != nil {
				continue
			}
			if strings.HasPrefix(mediaType, "image/") {
				if strings.TrimSpace(part.InlineData.Data) != "" {
					o.images++
					if !part.Thought && mediaType != "image/*" {
						o.rendered++
					}
				}
				continue
			}
			o.audio += geminiPCMDuration(mediaType, params, part.InlineData.Data)
		}
	}
}

func (o geminiInlineOutput) audioTokens() int {
	if o.audio <= 0 {
		return 0
	}
	secs := int64(o.audio / time.Second)
	rem := int64(o.audio % time.Second)
	remTokens := (rem*geminiAudioTokensPerSecond + int64(time.Second) - 1) / int64(time.Second)
	return common.QuotaFromFloat(float64(secs)*geminiAudioTokensPerSecond + float64(remTokens))
}

func (o geminiInlineOutput) estimate() (completionTokens int, audioTokens int) {
	audioTokens = o.audioTokens()
	completionTokens = common.QuotaFromFloat(float64(o.images)*geminiInlineImageCompletionTokens + float64(audioTokens))
	audioTokens = min(audioTokens, completionTokens)
	return completionTokens, audioTokens
}

// fillZeroCompletion uses the inline estimate when usage has no completion
// tokens, recording the audio part as audio output so tiered expressions price
// it with ao. It reports whether the estimate was applied.
func (o geminiInlineOutput) fillZeroCompletion(usage *dto.Usage) bool {
	completionTokens, audioTokens := o.estimate()
	if completionTokens == 0 || usage.CompletionTokens != 0 {
		return false
	}
	usage.CompletionTokens = completionTokens
	usage.CompletionTokenDetails.AudioTokens = audioTokens
	return true
}

// geminiPCMDuration returns the length of base64 16-bit PCM audio, or 0 when
// the mediaType is not PCM, its rate or channel count is implausible, or the
// data is not valid base64 holding whole 16-bit samples.
func geminiPCMDuration(mediaType string, params map[string]string, data string) time.Duration {
	if mediaType != "audio/l16" && mediaType != "audio/pcm" {
		return 0
	}
	rate, err := strconv.Atoi(params["rate"])
	if err != nil || rate < 8000 || rate > 192000 {
		return 0
	}
	channels := 1
	if value, ok := params["channels"]; ok {
		channels, err = strconv.Atoi(value)
		if err != nil || channels < 1 || channels > 8 {
			return 0
		}
	}
	decodedLen, err := base64.StdEncoding.ValidateString(data)
	if err != nil || decodedLen == 0 {
		return 0
	}
	pcmBytes := int64(decodedLen)
	bytesPerSecond := int64(rate * channels * 2)
	if pcmBytes%int64(channels*2) != 0 {
		return 0
	}
	return time.Duration(pcmBytes/bytesPerSecond)*time.Second +
		time.Duration(pcmBytes%bytesPerSecond)*time.Second/time.Duration(bytesPerSecond)
}

func responseGeminiChat2OpenAI(c *gin.Context, response *dto.GeminiChatResponse) *dto.OpenAITextResponse {
	return relayconvert.ResponseGeminiChat2OpenAI(helper.GetResponseID(c), common.GetTimestamp(), response)
}

func streamResponseGeminiChat2OpenAI(geminiResponse *dto.GeminiChatResponse) (*dto.ChatCompletionsStreamResponse, bool) {
	return relayconvert.StreamResponseGeminiChat2OpenAI(geminiResponse)
}

func handleStream(c *gin.Context, info *relaycommon.RelayInfo, resp *dto.ChatCompletionsStreamResponse) error {
	streamData, err := common.Marshal(resp)
	if err != nil {
		return fmt.Errorf("failed to marshal stream response: %w", err)
	}
	err = openai.HandleStreamFormat(c, info, string(streamData), info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
	if err != nil {
		return fmt.Errorf("failed to handle stream format: %w", err)
	}
	return nil
}

func handleFinalStream(c *gin.Context, info *relaycommon.RelayInfo, resp *dto.ChatCompletionsStreamResponse) error {
	streamData, err := common.Marshal(resp)
	if err != nil {
		return fmt.Errorf("failed to marshal stream response: %w", err)
	}
	openai.HandleFinalResponse(c, info, string(streamData), resp.Id, resp.Created, resp.Model, resp.GetSystemFingerprint(), resp.Usage, false)
	return nil
}

// geminiFilterFinishReasons are the finish reasons of an answer that Gemini's
// filters withheld or cut.
var geminiFilterFinishReasons = []string{
	"SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII",
	"IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION",
}

// noteGeminiFilteredAnswer records for the usage log which filter withheld or
// cut the answer, and reports whether one did.
func noteGeminiFilteredAnswer(c *gin.Context, response *dto.GeminiChatResponse) bool {
	for _, candidate := range response.Candidates {
		if candidate.FinishReason != nil && slices.Contains(geminiFilterFinishReasons, *candidate.FinishReason) {
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "gemini_finish_reason="+*candidate.FinishReason)
			return true
		}
	}
	return false
}

func geminiStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response, callback func(data string, geminiResponse *dto.GeminiChatResponse) bool) (*dto.Usage, *types.NewAPIError) {
	var usage = &dto.Usage{}
	var inlineOutput geminiInlineOutput
	var hasBillableUsageMetadata bool
	// hasAnswer is set by a candidate or by a blocked prompt.
	var hasAnswer bool
	var downstreamStopped bool
	var streamErr error
	var accumulatedUsageMetadata *dto.GeminiUsageMetadata
	var grounding geminiGroundingCounter
	responseText := strings.Builder{}

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		var geminiResponse dto.GeminiChatResponse
		if err := common.UnmarshalJsonStr(data, &geminiResponse); err != nil {
			streamErr = fmt.Errorf("unmarshal Gemini stream response: %w", err)
			sr.Stop(streamErr)
			return
		}
		// Gemini reports a failure inside an open stream as a bare error
		// envelope; it ends the response like the same body sent as an HTTP
		// error would.
		if envelope := ojson.Get(data, "error"); envelope.IsObject() {
			failure := geminiEnvelopeError(envelope)
			info.StreamStatus.MarkFailed(envelope.Get("status").Str, "", failure.StatusCode)
			streamErr = failure
			sr.Stop(streamErr)
			return
		}

		observeGeminiResponse(c, info, &geminiResponse, common.StringToByteSlice(data), &grounding)
		hasAnswer = hasAnswer || len(geminiResponse.Candidates) > 0 ||
			geminiResponse.PromptFeedback != nil && geminiResponse.PromptFeedback.BlockReason != nil

		// 统计图片和音频输出
		inlineOutput.observe(&geminiResponse)
		responseText.WriteString(geminiResponseUsageText(&geminiResponse))

		// 更新使用量统计
		if metadata := geminiResponse.GetUsageMetadata(); dto.HasGeminiUsageMetadataTokens(metadata) {
			accumulatedUsageMetadata = dto.MergeGeminiUsageMetadataNonZero(accumulatedUsageMetadata, metadata)
			mappedUsage := buildUsageFromGeminiMetadata(accumulatedUsageMetadata, info.GetEstimatePromptTokens())
			*usage = mappedUsage
			hasBillableUsageMetadata = true
		}

		if !callback(data, &geminiResponse) {
			if isGeminiDownstreamStop(c, info) {
				downstreamStopped = true
				sr.Stop(nil)
				return
			}
			streamErr = errors.New("Gemini stream callback stopped")
			sr.Stop(streamErr)
		}
	})
	info.StreamStatus.RequireTerminal()

	if !hasBillableUsageMetadata {
		if info.ReceivedResponseCount > 0 {
			usage = service.ResponseText2Usage(c, responseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		} else {
			usage = &dto.Usage{}
		}
		if inlineOutput.fillZeroCompletion(usage) {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
			common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
		}
		attachEstimatedGeminiBillingUsage(usage)
	} else {
		patchGeminiZeroCompletionUsage(c, info, usage, responseText.String(), inlineOutput)
	}

	if streamErr != nil {
		return usage, types.NewOpenAIError(streamErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if billsGeminiImages(info) {
		end := info.StreamStatus.OutcomeSnapshot()
		// EOF without a finish reason can be a truncated response.
		finished := end.EndReason == relaycommon.StreamEndReasonDone ||
			(end.EndReason == relaycommon.StreamEndReasonEOF && end.Response == relaycommon.ResponseOutcomeCompleted)
		// The scanner can reach DONE or EOF with images still queued for a disconnected client.
		canReduce := finished && !end.HasErrors && !downstreamStopped
		if canReduce || inlineOutput.rendered > int64(info.RequestedImageCount()) {
			info.UpdateImageCount(inlineOutput.rendered)
		}
	}
	if info.StreamStatus != nil && !info.StreamStatus.IsNormalEnd() && info.StreamStatus.EndReason != relaycommon.StreamEndReasonClientGone {
		logger.LogWarn(c, common.LogText("Gemini stream ended unexpectedly: %s", info.StreamStatus.Summary()))
	}
	// Billed like the same answer to a native non-stream request, so the usage
	// log says why there is no output. A client that left or a stream that
	// broke off says nothing about the answer.
	if hasBillableUsageMetadata && !hasAnswer && info.StreamStatus.IsNormalEnd() && !isGeminiDownstreamStop(c, info) {
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "gemini_empty_candidates")
	}

	info.Generation.DownstreamStopped = downstreamStopped
	return usage, nil
}

// billFailedGeminiStream ends a stream that failed after output had reached the
// client: the client gets the error and pays for what it got, as on the other
// channels. It reports false for a failure before that, which the caller returns,
// so that the attempt is refunded and may move to another channel.
func billFailedGeminiStream(c *gin.Context, info *relaycommon.RelayInfo, apiErr *types.NewAPIError) bool {
	if !info.Generation.HasOutput || !c.Writer.Written() {
		return false
	}
	helper.ReportStreamFailure(c, info, cmp.Or(service.DisguiseGeminiFreeKeyError(c, apiErr), apiErr))
	return true
}

func isGeminiDownstreamStop(c *gin.Context, info *relaycommon.RelayInfo) bool {
	if c != nil && c.Request != nil && c.Request.Context().Err() != nil {
		return true
	}
	return info != nil && info.StreamStatus != nil &&
		info.StreamStatus.EndReason == relaycommon.StreamEndReasonClientGone
}

func GeminiChatStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	id := helper.GetResponseID(c)
	createAt := common.GetTimestamp()
	finishReason := constant.FinishReasonStop
	sawToolCall := false
	finishEmitted := false
	toolCallIndexByChoice := make(map[int]map[string]int)
	nextToolCallIndexByChoice := make(map[int]int)

	// Function-call arguments that Gemini streams in pieces reach the client
	// as one call with the complete arguments.
	var partialCalls relayconvert.GeminiPartialFunctionCalls
	usage, err := geminiStreamHandler(c, info, resp, func(data string, geminiResponse *dto.GeminiChatResponse) bool {
		prepared, prepareErr := partialCalls.Prepare(geminiResponse)
		if prepareErr != nil {
			logger.LogError(c, prepareErr.Error())
			return false
		}
		response, isStop := streamResponseGeminiChat2OpenAI(prepared)

		response.Id = id
		response.Created = createAt
		response.Model = info.UpstreamModelName

		hasUpstreamFinish := isStop
		upstreamNonStopReason := ""
		hasDelta := false
		for choiceIdx := range response.Choices {
			choice := &response.Choices[choiceIdx]
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				hasUpstreamFinish = true
				if upstreamNonStopReason == "" {
					upstreamNonStopReason = *choice.FinishReason
				}
				choice.FinishReason = nil
			}
			choiceKey := choice.Index
			if len(choice.Delta.ToolCalls) > 0 {
				sawToolCall = true
			}
			for toolIdx := range choice.Delta.ToolCalls {
				tool := &choice.Delta.ToolCalls[toolIdx]
				if tool.ID == "" {
					continue
				}
				m := toolCallIndexByChoice[choiceKey]
				if m == nil {
					m = make(map[string]int)
					toolCallIndexByChoice[choiceKey] = m
				}
				if idx, ok := m[tool.ID]; ok {
					tool.SetIndex(idx)
					continue
				}
				idx := nextToolCallIndexByChoice[choiceKey]
				nextToolCallIndexByChoice[choiceKey] = idx + 1
				m[tool.ID] = idx
				tool.SetIndex(idx)
			}
			if choice.Delta.GetContentString() != "" ||
				choice.Delta.GetReasoningContent() != "" ||
				len(choice.Delta.ToolCalls) > 0 ||
				len(choice.Delta.Annotations) > 0 {
				hasDelta = true
			}
		}

		if upstreamNonStopReason != "" {
			finishReason = upstreamNonStopReason
		} else if sawToolCall && finishReason == constant.FinishReasonStop {
			finishReason = constant.FinishReasonToolCalls
		}

		logger.LogDebug(c, "info.SendResponseCount = %d", info.SendResponseCount)
		if info.SendResponseCount == 0 && (hasDelta || hasUpstreamFinish) {
			// send first response
			emptyResponse := helper.GenerateStartEmptyResponse(id, createAt, info.UpstreamModelName, nil)
			// Claude message_start is emitted from this first OpenAI chunk.
			// Carry upstream usage when the current Gemini frame provided it.
			emptyResponse.Usage = response.Usage
			if response.IsToolCall() {
				if len(emptyResponse.Choices) > 0 && len(response.Choices) > 0 {
					toolCalls := response.Choices[0].Delta.ToolCalls
					copiedToolCalls := make([]dto.ToolCallResponse, len(toolCalls))
					for idx := range toolCalls {
						copiedToolCalls[idx] = toolCalls[idx]
						copiedToolCalls[idx].Function.Arguments = ""
					}
					emptyResponse.Choices[0].Delta.ToolCalls = copiedToolCalls
				}
				err := handleStream(c, info, emptyResponse)
				if err != nil {
					logger.LogError(c, err.Error())
				}
				response.ClearToolCalls()
			} else {
				err := handleStream(c, info, emptyResponse)
				if err != nil {
					logger.LogError(c, err.Error())
				}
			}
		}

		if hasDelta {
			// Some upstreams send a finish reason on every frame. One followed
			// by more output was provisional: the output still goes out and
			// another terminal chunk ends the stream.
			finishEmitted = false
			err := handleStream(c, info, response)
			if err != nil {
				logger.LogError(c, err.Error())
			}
		}
		if hasUpstreamFinish && !finishEmitted {
			if info.RelayFormat != types.RelayFormatClaude {
				_ = handleStream(c, info, helper.GenerateStopResponse(id, createAt, info.UpstreamModelName, finishReason))
				finishEmitted = true
			}
		}
		return true
	})

	if err != nil {
		if billFailedGeminiStream(c, info, err) {
			return usage, nil
		}
		return usage, err
	}
	// Every Gemini chunk already reached a Claude client; the final response
	// below would only fabricate the stop of a stream the upstream cut.
	if info.RelayFormat == types.RelayFormatClaude && helper.ReportStreamInterruption(c, info) {
		return usage, nil
	}

	// A cut stream ends with the error event of handleFinalStream, never with a
	// stop the upstream did not send.
	if info.RelayFormat != types.RelayFormatClaude && info.SendResponseCount > 0 && !finishEmitted &&
		!info.StreamStatus.Interrupted() && !isGeminiDownstreamStop(c, info) {
		_ = handleStream(c, info, helper.GenerateStopResponse(id, createAt, info.UpstreamModelName, finishReason))
	}

	response := helper.GenerateFinalUsageResponse(id, createAt, info.UpstreamModelName, *usage)
	if info.RelayFormat == types.RelayFormatClaude && info.ClaudeConvertInfo != nil && !info.ClaudeConvertInfo.Done {
		// A frame that ended the answer without usageMetadata (MAX_TOKENS,
		// SAFETY) left its finish reason open; the stop keeps it.
		if info.ClaudeConvertInfo.FinishReason != "" {
			finishReason = info.ClaudeConvertInfo.FinishReason
		}
		response = helper.GenerateStopResponse(id, createAt, info.UpstreamModelName, finishReason)
		response.Usage = usage
		// Also for a reason that counts as a failure of Gemini, such as a
		// malformed tool call: the client has the answer up to there.
		info.ClaudeConvertInfo.FinishReason = finishReason
	}
	handleErr := handleFinalStream(c, info, response)
	if handleErr != nil {
		common.SysLog(common.LogText("send final response failed: %s", handleErr.Error()))
	}
	return usage, nil
}

func GeminiChatHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	service.CloseResponseBodyGracefully(resp)
	logger.LogDebug(c, "Gemini response body: %s", responseBody)
	var geminiResponse dto.GeminiChatResponse
	usage, apiErr := decodeGeminiResponse(c, info, responseBody, &geminiResponse)
	if apiErr != nil {
		return nil, apiErr
	}
	if len(geminiResponse.Candidates) == 0 {
		// The client gets an error, so the request goes through the relay's
		// error path (error log, refund, retry), not billed as an answer, as
		// in GeminiResponsesHandler. A blocked prompt is not billed either,
		// although Gemini reports (and may bill) its prompt tokens.
		if geminiResponse.PromptFeedback != nil && geminiResponse.PromptFeedback.BlockReason != nil {
			return nil, types.NewOpenAIError(
				errors.New("request blocked by Gemini API: "+*geminiResponse.PromptFeedback.BlockReason),
				types.ErrorCodePromptBlocked,
				http.StatusBadRequest,
			)
		}
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "gemini_empty_candidates")
		emptyErr := types.NewOpenAIError(
			errors.New("empty response from Gemini API"),
			types.ErrorCodeEmptyResponse,
			http.StatusInternalServerError,
		)
		// Gemini's answer without content counts as answered for the model
		// status; an error object or an empty object a proxy sent with 200
		// does not.
		if geminiResponse.HasUsageMetadata && !ojson.GetBytes(responseBody, "error").Exists() {
			relaycommon.MarkEmptyAnswer(emptyErr)
		}
		return nil, emptyErr
	}
	fullTextResponse := responseGeminiChat2OpenAI(c, &geminiResponse)
	fullTextResponse.Model = info.UpstreamModelName

	fullTextResponse.Usage = *usage

	// builtBody: the client gets a body new-api converted, not the upstream's.
	builtBody := false
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		responseBody, err = common.Marshal(fullTextResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		builtBody = true
	case types.RelayFormatClaude:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatClaude, fullTextResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		claudeRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = claudeRespStr
		builtBody = true
	case types.RelayFormatGemini:
		break
	}

	if builtBody {
		service.IOCopyJSONBytesGracefully(c, resp, responseBody)
	} else {
		service.IOCopyBytesGracefully(c, resp, responseBody)
	}

	return usage, nil
}

func GeminiEmbeddingHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, types.NewOpenAIError(readErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	if apiErr := helper.EmbeddingAnswerError(c, info, responseBody); apiErr != nil {
		return nil, apiErr
	}
	var geminiResponse dto.GeminiBatchEmbeddingResponse
	if jsonErr := common.Unmarshal(responseBody, &geminiResponse); jsonErr != nil {
		return nil, types.NewOpenAIError(jsonErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	// convert to openai format response
	openAIResponse := dto.OpenAIEmbeddingResponse{
		Object: "list",
		Data:   make([]dto.OpenAIEmbeddingResponseItem, 0, len(geminiResponse.Embeddings)),
		Model:  info.UpstreamModelName,
	}

	for i, embedding := range geminiResponse.Embeddings {
		openAIResponse.Data = append(openAIResponse.Data, dto.OpenAIEmbeddingResponseItem{
			Object:    "embedding",
			Embedding: embedding.Values,
			Index:     i,
		})
	}

	// calculate usage
	// https://ai.google.dev/gemini-api/docs/pricing?hl=zh-cn#text-embedding-004
	// Google has not yet clarified how embedding models will be billed
	// refer to openai billing method to use input tokens billing
	// https://platform.openai.com/docs/guides/embeddings#what-are-embeddings
	var usage *dto.Usage
	if upstream := geminiResponse.UsageMetadata.GeminiUsageMetadata(); upstream != nil {
		upstreamUsage := buildUsageFromGeminiMetadata(upstream, info.GetEstimatePromptTokens())
		usage = &upstreamUsage
	} else {
		usage = service.ResponseText2Usage(c, "", info.UpstreamModelName, info.GetEstimatePromptTokens())
	}
	openAIResponse.Usage = *usage

	jsonResponse, jsonErr := common.Marshal(openAIResponse)
	if jsonErr != nil {
		return nil, types.NewOpenAIError(jsonErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	service.IOCopyBytesGracefully(c, resp, jsonResponse)
	return usage, nil
}

func GeminiImageHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, types.NewOpenAIError(readErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	_ = resp.Body.Close()

	var geminiResponse dto.GeminiImageResponse
	if jsonErr := common.Unmarshal(responseBody, &geminiResponse); jsonErr != nil {
		return nil, types.NewOpenAIError(jsonErr, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	// convert to openai format response
	openAIResponse := dto.ImageResponse{
		Created: common.GetTimestamp(),
		Data:    make([]dto.ImageData, 0, len(geminiResponse.Predictions)),
	}

	filteredReason := ""
	for _, prediction := range geminiResponse.Predictions {
		if prediction.RaiFilteredReason != "" {
			filteredReason = prediction.RaiFilteredReason
			continue // skip filtered image
		}
		openAIResponse.Data = append(openAIResponse.Data, dto.ImageData{
			B64Json: prediction.BytesBase64Encoded,
		})
	}

	images := relaycommon.DeliveredImageCount(openAIResponse.Data)
	if images == 0 {
		// The client gets an error, so the request is refunded. A filtered
		// prompt is reported as GeminiChatHandler reports a blocked one, and
		// is not tried on another channel.
		if filteredReason != "" {
			info.PerformanceBusinessRejection = true
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "gemini_rai_filtered_reason="+filteredReason)
			return nil, types.NewOpenAIError(
				errors.New("request blocked by Gemini API: "+filteredReason),
				types.ErrorCodePromptBlocked,
				http.StatusBadRequest,
				types.ErrOptionWithSkipRetry(),
			)
		}
		return nil, types.NewOpenAIError(errors.New("no images generated"), types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	info.UpdateImageCount(images)

	jsonResponse, jsonErr := common.Marshal(openAIResponse)
	if jsonErr != nil {
		return nil, types.NewError(jsonErr, types.ErrorCodeBadResponseBody)
	}

	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(resp.StatusCode)
	_, _ = c.Writer.Write(jsonResponse)

	// https://github.com/google-gemini/cookbook/blob/719a27d752aac33f39de18a8d3cb42a70874917e/quickstarts/Counting_Tokens.ipynb
	// each image has fixed 258 tokens
	const imageTokens = 258
	generatedImages := int(images)

	usage := &dto.Usage{
		PromptTokens:     imageTokens * generatedImages, // each generated image has fixed 258 tokens
		CompletionTokens: 0,                             // image generation does not calculate completion tokens
		TotalTokens:      imageTokens * generatedImages,
	}

	return usage, nil
}

type GeminiModelsResponse struct {
	Models        []dto.GeminiModel `json:"models"`
	NextPageToken string            `json:"nextPageToken"`
}

func FetchGeminiModels(baseURL, apiKey string, setting dto.ChannelSettings) ([]string, error) {
	client, err := service.GetHttpClientWithProxySettings(setting.Proxy, setting)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %v", err)
	}

	allModels := make([]string, 0)
	nextPageToken := ""
	maxPages := 100 // Safety limit to prevent infinite loops

	for range maxPages {
		url := fmt.Sprintf("%s/v1beta/models", baseURL)
		if nextPageToken != "" {
			url = fmt.Sprintf("%s?pageToken=%s", url, nextPageToken)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		request, err := http.NewRequestWithContext(ctx, "GET", url, nil)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("failed to create request: %v", err)
		}

		request.Header.Set("x-goog-api-key", apiKey)

		response, err := client.Do(request)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("request failed: %v", err)
		}

		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			cancel()
			return nil, fmt.Errorf("server returned error %d: %s", response.StatusCode, string(body))
		}

		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		cancel()
		if err != nil {
			return nil, fmt.Errorf("failed to read response: %v", err)
		}

		var modelsResponse GeminiModelsResponse
		if err = common.Unmarshal(body, &modelsResponse); err != nil {
			return nil, fmt.Errorf("failed to parse response: %v", err)
		}

		for _, model := range modelsResponse.Models {
			modelNameValue, ok := model.Name.(string)
			if !ok {
				continue
			}
			modelName := strings.TrimPrefix(modelNameValue, "models/")
			allModels = append(allModels, modelName)
		}

		nextPageToken = modelsResponse.NextPageToken
		if nextPageToken == "" {
			break
		}
	}

	return allModels, nil
}
