package service

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
)

// RelayUsageObserver receives a read-only snapshot of every settled text
// reply PostTextConsumeQuota sees. Both methods run on the request
// goroutine, before settlement, and MUST NOT block, panic on purpose, or
// keep references into the request beyond the snapshot they receive.
type RelayUsageObserver interface {
	// Sample decides whether this reply is observed and whether the prompt
	// texts of an eligible OpenAI chat request should be copied for the
	// token check. It must be cheap (atomic loads, a map lookup, one random draw).
	Sample(publicModel string) (observe bool, wantTexts bool)
	// Observe takes ownership of s. It must return at once (non-blocking send).
	Observe(s relaycommon.UsageObservation)
}

type relayUsageObserverBox struct{ o RelayUsageObserver }

var (
	relayUsageObserver atomic.Pointer[relayUsageObserverBox]
	// relayUsageObserverPanicLoggedAt keeps the recovered-panic log line to
	// one per minute.
	relayUsageObserverPanicLoggedAt atomic.Int64
)

// RegisterRelayUsageObserver installs o (nil removes it) and returns the
// observer it replaced, so tests can restore it. There is one observer; a
// second registration replaces the first.
func RegisterRelayUsageObserver(o RelayUsageObserver) RelayUsageObserver {
	var box *relayUsageObserverBox
	if o != nil {
		box = &relayUsageObserverBox{o: o}
	}
	previous := relayUsageObserver.Swap(box)
	if previous == nil {
		return nil
	}
	return previous.o
}

// notifyRelayUsageObserver hands the registered observer a value snapshot of
// a settled reply. It only reads: it sets no context key, calls no RelayInfo
// setter and parses no request content, and a panic in it or in the observer
// never reaches billing.
func notifyRelayUsageObserver(c *gin.Context, info *relaycommon.RelayInfo, originUsage, effective *dto.Usage) {
	if !relaycommon.UsageObservationEnabled() || info == nil {
		return
	}
	box := relayUsageObserver.Load()
	if box == nil || box.o == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			// Only the panic value's type is printed: its text or a stack may
			// carry request data.
			now, last := time.Now().Unix(), relayUsageObserverPanicLoggedAt.Load()
			if now-last >= 60 && relayUsageObserverPanicLoggedAt.CompareAndSwap(last, now) {
				common.SysError(common.LogText("fingerprint passive observer recovered from a panic (%s)", fmt.Sprintf("%T", r)))
			}
		}
	}()
	observe, wantTexts := box.o.Sample(info.OriginModelName)
	if !observe {
		return
	}
	s, ok := buildUsageObservation(c, info, originUsage, effective, wantTexts, time.Now())
	if !ok {
		return
	}
	box.o.Observe(s)
}

// buildUsageObservation snapshots a whitelisted text reply (OpenAI chat and
// completions, Claude Messages, Responses, Gemini generateContent); any other
// reply returns ok=false. effective is the usage billing settles (after
// effectiveBillingUsage), originUsage the one the handler passed.
func buildUsageObservation(c *gin.Context, info *relaycommon.RelayInfo, originUsage, effective *dto.Usage, wantTexts bool, now time.Time) (relaycommon.UsageObservation, bool) {
	// Channel tests never settle here; replies billed per image (NovelAI and
	// Imagen chat images) are not text replies.
	if info.IsChannelTest || info.ImageRequestCount > 0 || info.BillingImageCount != nil {
		return relaycommon.UsageObservation{}, false
	}
	reasoning := relaycommon.ReasoningRequestedUnknown
	var chat *dto.GeneralOpenAIRequest
	chatEffort := ""
	switch req := info.Request.(type) {
	case *dto.GeneralOpenAIRequest:
		if info.RelayMode != relayconstant.RelayModeChatCompletions && info.RelayMode != relayconstant.RelayModeCompletions {
			return relaycommon.UsageObservation{}, false
		}
		chat, chatEffort = req, info.ReasoningEffort
		if chatEffort == "" {
			chatEffort = req.ReasoningEffort
		}
		reasoning = reasoningEffortRequested(chatEffort)
	case *dto.ClaudeRequest:
		switch {
		case req.Thinking == nil || req.Thinking.Type == "disabled":
			reasoning = relaycommon.ReasoningRequestedNo
		case req.Thinking.Type == "enabled" || req.Thinking.Type == "adaptive":
			reasoning = relaycommon.ReasoningRequestedYes
		}
	case *dto.OpenAIResponsesRequest:
		if info.RelayMode != relayconstant.RelayModeResponses {
			return relaycommon.UsageObservation{}, false
		}
		if req.Reasoning != nil {
			reasoning = reasoningEffortRequested(req.Reasoning.Effort)
		}
	case *dto.GeminiChatRequest:
		if thinking := req.GenerationConfig.ThinkingConfig; thinking != nil {
			reasoning = relaycommon.ReasoningRequestedYes
			if thinking.ThinkingBudget != nil && *thinking.ThinkingBudget == 0 || thinking.ThinkingLevel == "minimal" {
				reasoning = relaycommon.ReasoningRequestedNo
			}
		}
	default:
		return relaycommon.UsageObservation{}, false
	}

	endMilli, startMilli := now.UnixMilli(), info.StartTime.UnixMilli()
	s := relaycommon.UsageObservation{
		EndUnixMilli:       endMilli,
		ChannelID:          info.GetChannelID(),
		PublicModel:        info.OriginModelName,
		ClientFormat:       info.RelayFormat,
		FinalFormat:        info.GetFinalRequestRelayFormat(),
		Stream:             info.IsStream,
		RetryIndex:         info.RetryIndex,
		TTFTMillis:         -1,
		GenMillis:          -1,
		TotalMillis:        endMilli - startMilli,
		Semantic:           usageSemanticFromUsage(info, effective),
		Outcome:            relayUsageOutcome(c, info),
		ReasoningRequested: reasoning,
		RequestIDClass:     common.GetContextKeyString(c, constant.ContextKeyUpstreamRequestIDClass),
	}
	if info.IsStream && info.HasSendResponse() {
		firstMilli := info.FirstResponseTime.UnixMilli()
		s.TTFTMillis, s.GenMillis = firstMilli-startMilli, endMilli-firstMilli
	}
	if effective != nil {
		s.PromptTokens, s.CompletionTokens = effective.PromptTokens, effective.CompletionTokens
		// Channel adaptors copy prompt_cache_hit_tokens into cached_tokens and
		// keep both, so the hit count only stands in when cached_tokens is 0.
		s.CacheReadTokens = effective.PromptTokensDetails.CachedTokens
		if s.CacheReadTokens == 0 {
			s.CacheReadTokens = effective.PromptCacheHitTokens
		}
		s.CacheCreateTokens = max(effective.PromptTokensDetails.CacheCreationTokensTotal(), effective.ClaudeCacheCreation5mTokens+effective.ClaudeCacheCreation1hTokens)
		s.ReasoningTokens = effective.CompletionTokenDetails.ReasoningTokens
	}
	s.UsageState = relayUsageState(c, info, originUsage, effective, s.Outcome)

	if !wantTexts || s.UsageState != relaycommon.UsageStateReported || s.PromptTokens <= 0 {
		return s, true
	}
	// Handlers fill a missing prompt count with the estimate without marking
	// it; such a count says nothing about the upstream prompt.
	estimate := info.GetEstimatePromptTokens()
	switch {
	case estimate > 0 && s.PromptTokens == estimate:
		s.TokenSkip = relaycommon.TokenSkipFillSuspect
	case chat == nil:
		s.TokenSkip = relaycommon.TokenSkipNotOpenAIChat
	default:
		s.TokenCheck, s.TokenSkip = openAIChatTokenCheck(info, chat, chatEffort)
	}
	return s, true
}

// relayUsageState classifies the usage a reply settled with. Every missing
// state is usage missing, never a real zero: the subclass names the final
// upstream format that zeroes usage on its non-stream replies.
func relayUsageState(c *gin.Context, info *relaycommon.RelayInfo, originUsage, effective *dto.Usage, outcome string) string {
	if outcome == relaycommon.UsageOutcomeFailed {
		return relaycommon.UsageStateFailed
	}
	missing := originUsage == nil || effective == nil
	if !missing {
		u := effective
		missing = u.PromptTokens == 0 && u.CompletionTokens == 0 && u.InputTokens == 0 && u.OutputTokens == 0 &&
			u.PromptCacheHitTokens == 0 && u.ClaudeCacheCreation5mTokens == 0 && u.ClaudeCacheCreation1hTokens == 0 &&
			u.PromptTokensDetails.CachedTokens == 0 && u.PromptTokensDetails.CachedCreationTokens == 0 &&
			u.PromptTokensDetails.CacheWriteTokens == 0 && u.PromptTokensDetails.CacheCreationInputTokens == 0 &&
			(u.InputTokensDetails == nil || u.InputTokensDetails.CachedTokens == 0 && u.InputTokensDetails.CachedCreationTokens == 0 &&
				u.InputTokensDetails.CacheWriteTokens == 0 && u.InputTokensDetails.CacheCreationInputTokens == 0)
	}
	if missing {
		switch final := info.GetFinalRequestRelayFormat(); {
		case final == types.RelayFormatClaude && !info.IsStream:
			return relaycommon.UsageStateMissingClaudeNonStream
		case final == types.RelayFormatOpenAIResponses && !info.IsStream:
			return relaycommon.UsageStateMissingResponsesNonStream
		default:
			return relaycommon.UsageStateMissingOther
		}
	}
	if common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) || originUsage.BillingUsage != nil && originUsage.BillingUsage.Estimated {
		return relaycommon.UsageStateEstimated
	}
	return relaycommon.UsageStateReported
}

// relayUsageOutcome classifies how a reply ended: an admin reject reason
// first, then the stream's protocol outcome and transport end. The finish
// reason of a non-stream reply is not kept anywhere, so it is "nonstream".
func relayUsageOutcome(c *gin.Context, info *relaycommon.RelayInfo) string {
	if reject := common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason); reject != "" {
		switch {
		case strings.HasPrefix(reject, "openai_finish_reason=content_filter"), strings.HasPrefix(reject, "openai_finish_reason=sensitive"),
			strings.HasPrefix(reject, "gemini_finish_reason="):
			return relaycommon.UsageOutcomeRejectedContentFilter
		case strings.HasPrefix(reject, "claude_stop_reason=refusal"), strings.HasPrefix(reject, "openai_finish_reason=refusal"):
			return relaycommon.UsageOutcomeRejectedRefusal
		case strings.HasPrefix(reject, "gemini_block_reason="):
			return relaycommon.UsageOutcomeRejectedBlocked
		default:
			return relaycommon.UsageOutcomeRejectedOther
		}
	}
	if !info.IsStream {
		return relaycommon.UsageOutcomeNonStream
	}
	if info.StreamStatus == nil {
		return relaycommon.UsageOutcomeUnknown
	}
	outcome := info.StreamStatus.OutcomeSnapshot()
	switch outcome.Response {
	case relaycommon.ResponseOutcomeCompleted:
		return relaycommon.UsageOutcomeCompleted
	case relaycommon.ResponseOutcomeIncomplete:
		reason := outcome.IncompleteReason
		valid := reason != "" && len(reason) <= 24
		for i := 0; valid && i < len(reason); i++ {
			ch := reason[i]
			valid = 'a' <= ch && ch <= 'z' || '0' <= ch && ch <= '9' || ch == '_'
		}
		if !valid {
			reason = "other"
		}
		return relaycommon.UsageOutcomeIncompletePrefix + reason
	case relaycommon.ResponseOutcomeFailed:
		return relaycommon.UsageOutcomeFailed
	case relaycommon.ResponseOutcomeCancelled:
		return relaycommon.UsageOutcomeCancelled
	}
	switch outcome.EndReason {
	case relaycommon.StreamEndReasonDone, relaycommon.StreamEndReasonEOF, relaycommon.StreamEndReasonHandlerStop:
		return relaycommon.UsageOutcomeEnded
	case relaycommon.StreamEndReasonClientGone, relaycommon.StreamEndReasonPingFail:
		return relaycommon.UsageOutcomeClientGone
	case relaycommon.StreamEndReasonTimeout, relaycommon.StreamEndReasonScannerErr, relaycommon.StreamEndReasonPanic:
		return relaycommon.UsageOutcomeInterrupted
	}
	return relaycommon.UsageOutcomeUnknown
}

// reasoningEffortRequested reads an OpenAI reasoning effort: absent is
// unknown (the model's default), none and minimal ask for no reasoning.
func reasoningEffortRequested(effort string) int8 {
	switch effort {
	case "":
		return relaycommon.ReasoningRequestedUnknown
	case "none", "minimal":
		return relaycommon.ReasoningRequestedNo
	default:
		return relaycommon.ReasoningRequestedYes
	}
}

// openAIChatTokenCheck copies the prompt texts of an OpenAI pure-text chat
// whose upstream prompt the token framing can model, or returns why it
// cannot. It reads the request with type switches only: ParseContent and
// GetTokenCountMeta would cache into the DTO.
func openAIChatTokenCheck(info *relaycommon.RelayInfo, req *dto.GeneralOpenAIRequest, effort string) (*relaycommon.TokenCheckInput, string) {
	if info.RelayFormat != types.RelayFormatOpenAI || info.RelayMode != relayconstant.RelayModeChatCompletions ||
		info.GetFinalRequestRelayFormat() != types.RelayFormatOpenAI || slices.Contains(info.RequestConversionChain, types.RelayFormatOpenAIResponses) {
		return nil, relaycommon.TokenSkipNotOpenAIChat
	}
	passThrough, systemPrompt, paramOverrides := false, "", 0
	if info.ChannelMeta != nil {
		passThrough, systemPrompt, paramOverrides = info.ChannelSetting.PassThroughBodyEnabled, info.ChannelSetting.SystemPrompt, len(info.ParamOverride)
	}
	if passThrough || model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return nil, relaycommon.TokenSkipPassthrough
	}
	if systemPrompt != "" || paramOverrides > 0 || len(info.RequestPluginSteps) > 0 {
		return nil, relaycommon.TokenSkipPromptRewritten
	}

	textOnly := len(req.Tools) == 0 && req.ToolChoice == nil && req.WebSearchOptions == nil &&
		requestFieldAbsent(req.Functions) && requestFieldAbsent(req.FunctionCall) && requestFieldAbsent(req.Audio) &&
		requestFieldAbsent(req.Prediction) && requestFieldAbsent(req.WebSearch) &&
		(req.ResponseFormat == nil || req.ResponseFormat.Type == "text")
	if textOnly && !requestFieldAbsent(req.Modalities) {
		var modalities []string
		textOnly = common.Unmarshal(req.Modalities, &modalities) == nil && len(modalities) == 1 && modalities[0] == "text"
	}
	if !textOnly || len(req.Messages) == 0 {
		return nil, relaycommon.TokenSkipNotPlainText
	}

	messages := make([]relaycommon.TokenCheckMessage, 0, len(req.Messages))
	textBytes := 0
	for i := range req.Messages {
		m := &req.Messages[i]
		switch m.Role {
		case "system", "developer", "user", "assistant":
		default:
			return nil, relaycommon.TokenSkipNotPlainText
		}
		if m.Name != nil || m.Prefix != nil || m.ReasoningContent != nil || m.Reasoning != nil || m.ToolCallId != "" ||
			!requestFieldAbsent(m.ToolCalls) || !requestFieldAbsent(m.Tools) {
			return nil, relaycommon.TokenSkipNotPlainText
		}
		text := ""
		switch content := m.Content.(type) {
		case string:
			text = content
		case []any:
			if len(content) == 1 {
				if part, ok := content[0].(map[string]any); ok && len(part) == 2 && part["type"] == dto.ContentTypeText {
					text, _ = part["text"].(string)
				}
			}
		case []dto.MediaContent:
			if len(content) == 1 && content[0].Type == dto.ContentTypeText && content[0].ImageUrl == nil && content[0].InputAudio == nil &&
				content[0].File == nil && content[0].VideoUrl == nil && requestFieldAbsent(content[0].CacheControl) {
				text = content[0].Text
			}
		}
		if text == "" {
			return nil, relaycommon.TokenSkipNotPlainText
		}
		textBytes += len(text)
		messages = append(messages, relaycommon.TokenCheckMessage{Role: m.Role, Text: text})
	}
	if textBytes > relaycommon.TokenCheckMaxTextBytes {
		return nil, relaycommon.TokenSkipTooLarge
	}
	// Request DTOs may borrow their strings from a pooled body buffer.
	for i := range messages {
		messages[i].Text = strings.Clone(messages[i].Text)
	}
	return &relaycommon.TokenCheckInput{Effort: strings.Clone(effort), Messages: messages}, ""
}

// requestFieldAbsent reports whether an optional raw request field was left
// out or sent as null.
func requestFieldAbsent(raw common.RawMessage) bool {
	switch common.GetJsonType(raw) {
	case "unknown", "null":
		return true
	}
	return false
}
