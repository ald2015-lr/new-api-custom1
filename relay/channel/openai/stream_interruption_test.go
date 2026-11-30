package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	cutChatChunkOne  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"hel"}}]}`
	cutChatChunkTwo  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"lo"}}]}`
	chatFinishChunk  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	chatUsageChunk   = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	interruptedError = `data: {"error":{"message":"upstream stream ended before the response was complete (request id: responses-test)","type":"upstream_error","param":"","code":"upstream_stream_interrupted"}}` + "\n\n"
	interruptedEvent = "event: error\n"
	// What a Gemini-native client receives for the same cut.
	interruptedGeminiError = `data: {"error":{"code":502,"message":"upstream stream ended before the response was complete (request id: responses-test)","status":"UNAVAILABLE"}}` + "\n\n"
)

func sseBody(events ...string) string {
	var body strings.Builder
	for _, event := range events {
		body.WriteString("data: " + event + "\n\n")
	}
	return body.String()
}

func setupStreamInterruptionTest(t *testing.T) {
	t.Helper()
	oldMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() {
		gin.SetMode(oldMode)
		constant.StreamingTimeout = oldTimeout
	})
}

func requireInterruptedStatus(t *testing.T, info *relaycommon.RelayInfo) {
	t.Helper()
	outcome := info.StreamStatus.OutcomeSnapshot()
	require.Equal(t, relaycommon.ResponseOutcomeFailed, outcome.Response)
	assert.Equal(t, "upstream_stream_interrupted", outcome.ErrorCode)
}

// A chat completions upstream that closes without finish_reason or [DONE]
// used to end like a finished answer; now the client sees one error event
// before its terminator, and a finished stream is relayed byte for byte.
func TestOaiStreamHandlerReportsCutUpstream(t *testing.T) {
	setupStreamInterruptionTest(t)
	completeBody := sseBody(cutChatChunkOne, chatFinishChunk, chatUsageChunk, "[DONE]")

	t.Run("openai cut", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(cutChatChunkOne, cutChatChunkTwo), true)
		info.RelayMode = relayconstant.RelayModeChatCompletions

		usage, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)
		assert.Positive(t, usage.CompletionTokens, "the delivered output is still billed")

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, `"error"`))
		assert.True(t, strings.HasSuffix(got, interruptedError+"data: [DONE]\n\n"), got)
		requireOrderedSubstrings(t, got, "data: "+cutChatChunkOne+"\n\n", "data: "+cutChatChunkTwo+"\n\n", `"usage":{`, interruptedError)
		assert.NotContains(t, got, `"finish_reason":"stop"`)
		requireInterruptedStatus(t, info)
	})

	t.Run("openai complete", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, completeBody, true)

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		assert.Equal(t, completeBody, recorder.Body.String())
		assert.Equal(t, string(relaycommon.ResponseOutcomeCompleted), info.StreamStatus.ResponseOutcome())
	})

	t.Run("claude cut", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(cutChatChunkOne, cutChatChunkTwo), true)
		info.RelayFormat = types.RelayFormatClaude
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, interruptedEvent))
		requireOrderedSubstrings(t, got, "event: message_start\n", `"text":"lo"`, interruptedEvent+`data: {"error":{"type":"api_error",`)
		assert.NotContains(t, got, "event: message_delta\n", "no stop the upstream never sent")
		assert.NotContains(t, got, "event: message_stop\n")
		requireInterruptedStatus(t, info)
	})

	t.Run("claude cut after usage", func(t *testing.T) {
		// The converter closes the message on a usage chunk even without a
		// finish_reason; for a cut stream that close is never sent.
		c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(cutChatChunkOne, chatUsageChunk), true)
		info.RelayFormat = types.RelayFormatClaude
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, interruptedEvent))
		requireOrderedSubstrings(t, got, `"text":"hel"`, interruptedEvent+`data: {"error":{"type":"api_error",`)
		assert.NotContains(t, got, "event: message_delta\n")
		assert.NotContains(t, got, "event: message_stop\n")
		requireInterruptedStatus(t, info)
	})

	t.Run("claude complete", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, completeBody, true)
		info.RelayFormat = types.RelayFormatClaude
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.True(t, strings.HasSuffix(got, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), got)
		assert.NotContains(t, got, interruptedEvent)
	})

	t.Run("gemini cut", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(cutChatChunkOne, cutChatChunkTwo), true)
		info.RelayFormat = types.RelayFormatGemini

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, `"error"`))
		requireOrderedSubstrings(t, got, `"text":"hel"`, `"text":"lo"`, interruptedGeminiError)
		assert.True(t, strings.HasSuffix(got, interruptedGeminiError), got)
		assert.NotContains(t, got, `"finishReason":"STOP"`, "no finish the upstream never sent")
		requireInterruptedStatus(t, info)
	})

	t.Run("gemini complete", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, completeBody, true)
		info.RelayFormat = types.RelayFormatGemini

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.Contains(t, got, `"finishReason":"STOP"`)
		assert.NotContains(t, got, `"error"`)
		assert.Equal(t, string(relaycommon.ResponseOutcomeCompleted), info.StreamStatus.ResponseOutcome())
	})

	t.Run("client gone", func(t *testing.T) {
		// An upstream that has not sent anything yet when the client leaves.
		body, upstream := io.Pipe()
		t.Cleanup(func() { _ = upstream.Close() })
		c, recorder, resp, info := newResponsesChatTestContext(t, "", true)
		resp.Body = body
		ctx, cancel := context.WithCancel(c.Request.Context())
		cancel()
		c.Request = c.Request.WithContext(ctx)

		_, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
		assert.NotContains(t, recorder.Body.String(), `"error"`)
		assert.False(t, info.StreamStatus.ResponseFailed())
	})
}

// flushRecorder hands the body received so far to the test at every flush.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushes chan string
}

func (w *flushRecorder) Flush() {
	w.ResponseRecorder.Flush()
	w.flushes <- w.Header().Get("Content-Type") + "\n" + w.Body.String()
}

// An OpenAI client used to get each event only when the upstream sent the
// next one, and with keepalive off not even the response headers before the
// second event. Each event is relayed as soon as it arrives now; only a
// usage-only event waits for the end, where include_usage decides on it.
func TestOaiStreamHandlerRelaysEachEventWithoutWaitingForTheNext(t *testing.T) {
	setupStreamInterruptionTest(t)
	const (
		roleChunk  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`
		emptyChunk = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[]}`
	)
	for _, tc := range []struct {
		name             string
		includeUsage     bool
		upstream, client []string
	}{
		{name: "include_usage", includeUsage: true,
			upstream: []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, "[DONE]"},
			client:   []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, "[DONE]"}},
		{name: "include_usage false",
			upstream: []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, "[DONE]"},
			client:   []string{cutChatChunkOne, chatFinishChunk, "[DONE]"}},
		{name: "usage before an empty last event", includeUsage: true,
			upstream: []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, emptyChunk, "[DONE]"},
			client:   []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, emptyChunk, "[DONE]"}},
		{name: "usage before an empty last event, include_usage false",
			upstream: []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, emptyChunk, "[DONE]"},
			client:   []string{cutChatChunkOne, chatFinishChunk, emptyChunk, "[DONE]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, upstreamWriter := io.Pipe()
			t.Cleanup(func() { _ = upstreamWriter.Close() })
			_, _, resp, info := newResponsesChatTestContext(t, "", true)
			resp.Body = upstream
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.ShouldIncludeUsage = tc.includeUsage
			recorder := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), flushes: make(chan string, 16)}
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			done := make(chan *dto.Usage, 1)
			go func() {
				usage, apiErr := OaiStreamHandler(c, info, resp)
				assert.Nil(t, apiErr)
				done <- usage
			}()

			_, err := io.WriteString(upstreamWriter, sseBody(roleChunk))
			require.NoError(t, err)
			select {
			case got := <-recorder.flushes:
				assert.Equal(t, "text/event-stream\n"+sseBody(roleChunk), got)
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the first event waited for the upstream's next one")
			}

			_, err = io.WriteString(upstreamWriter, sseBody(tc.upstream...))
			require.NoError(t, err)
			require.NoError(t, upstreamWriter.Close())
			usage := <-done
			assert.Equal(t, sseBody(append([]string{roleChunk}, tc.client...)...), recorder.Body.String())
			assert.Equal(t, 5, usage.TotalTokens, "the upstream usage bills the request")
		})
	}
}

// Claude and Gemini clients reach an OpenAI-type channel through chat
// completions, but their stream text was not collected, so an upstream that
// sent no usage was billed 0 output tokens for them. They are billed like a
// chat completions client now.
func TestOaiStreamHandlerEstimatesOutputForClaudeAndGeminiClients(t *testing.T) {
	setupStreamInterruptionTest(t)
	body := sseBody(cutChatChunkOne, cutChatChunkTwo, chatFinishChunk, "[DONE]")
	run := func(format types.RelayFormat, mode int) *dto.Usage {
		c, _, resp, info := newResponsesChatTestContext(t, body, true)
		info.RelayFormat = format
		info.RelayMode = mode
		info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}
		info.SetEstimatePromptTokens(7)
		usage, apiErr := OaiStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		return usage
	}
	chat := run(types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions)
	require.Positive(t, chat.CompletionTokens)

	for _, tc := range []struct {
		format types.RelayFormat
		mode   int
	}{
		{format: types.RelayFormatClaude, mode: relayconstant.Path2RelayMode("/v1/messages")},
		{format: types.RelayFormatGemini, mode: relayconstant.Path2RelayMode("/v1beta/models/gpt-test:streamGenerateContent")},
	} {
		t.Run(string(tc.format), func(t *testing.T) {
			usage := run(tc.format, tc.mode)
			assert.Equal(t, chat.CompletionTokens, usage.CompletionTokens)
			assert.Equal(t, 7, usage.PromptTokens)
		})
	}
}

// A chunk that does not decode (a fractional token count) is one soft error
// in the log's stream status whatever the client's format. A Claude or Gemini
// client's chunk was recorded twice: once where its text is collected for
// billing, once where it is converted.
func TestOaiStreamHandlerRecordsAnUndecodableChunkOnce(t *testing.T) {
	setupStreamInterruptionTest(t)
	const fractional = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":" "}}],"usage":{"prompt_tokens":5.5,"completion_tokens":1,"total_tokens":6.5}}`
	body := sseBody(cutChatChunkOne, fractional, cutChatChunkTwo, chatFinishChunk, chatUsageChunk, "[DONE]")
	for _, tc := range []struct {
		format types.RelayFormat
		mode   int
	}{
		{format: types.RelayFormatOpenAI, mode: relayconstant.RelayModeChatCompletions},
		{format: types.RelayFormatClaude, mode: relayconstant.Path2RelayMode("/v1/messages")},
		{format: types.RelayFormatGemini, mode: relayconstant.Path2RelayMode("/v1beta/models/gpt-test:streamGenerateContent")},
	} {
		t.Run(string(tc.format), func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
			info.RelayFormat = tc.format
			info.RelayMode = tc.mode
			info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}

			_, apiErr := OaiStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			assert.Equal(t, 1, info.StreamStatus.TotalErrorCount())
			requireOrderedSubstrings(t, recorder.Body.String(), `"hel"`, `"lo"`)
		})
	}
}

// A non-stream answer without upstream usage is billed from local counts, as
// a stream is, but its log row named the upstream as the source. Output
// tokens the upstream reported stay the upstream's when only the prompt is
// estimated, as on a stream.
func TestOpenaiHandlerLogsEstimatedUsageAsLocal(t *testing.T) {
	const answer = `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}]`
	for _, tc := range []struct {
		name  string
		body  string
		local bool
	}{
		{name: "no usage", body: answer + "}", local: true},
		{name: "upstream usage", body: answer + `,"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`},
		{name: "upstream output tokens only", body: answer + `,"usage":{"prompt_tokens":0,"completion_tokens":8,"total_tokens":8}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, resp, info := newResponsesChatTestContext(t, tc.body, false)
			info.SetEstimatePromptTokens(3)

			usage, apiErr := OpenaiHandler(c, info, resp)
			require.Nil(t, apiErr)
			assert.Equal(t, 3, usage.PromptTokens)
			assert.Positive(t, usage.CompletionTokens)

			other := model.NewLogOther()
			service.AppendRelayLogAdminInfo(c, info, other)
			adminInfo, _ := other.Snapshot()["admin_info"].(map[string]any)
			assert.Equal(t, tc.local, adminInfo["local_count_tokens"] == true)
		})
	}
}

// A non-stream answer that new-api converts to the client's format, or
// re-marshals for force_format, went out under the upstream's Content-Type:
// text/html from some programs, text/event-stream when new-api read a stream
// to the end for a non-stream client. Such a body is sent as JSON now; a body
// passed through keeps the upstream's Content-Type, and the other upstream
// headers still reach the client.
func TestConvertedNonStreamAnswersAreSentAsJSON(t *testing.T) {
	setupStreamInterruptionTest(t)
	const (
		html      = "text/html; charset=utf-8"
		chat      = `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`
		responses = `{"id":"resp_1","object":"response","model":"gpt-test","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`
	)
	for _, tc := range []struct {
		name         string
		handler      func(*gin.Context, *relaycommon.RelayInfo, *http.Response) (*dto.Usage, *types.NewAPIError)
		format       types.RelayFormat
		forceFormat  bool
		upstreamType string
		body         string
		clientType   string
	}{
		{"chat passed through", OpenaiHandler, types.RelayFormatOpenAI, false, html, chat, html},
		{"chat with force_format", OpenaiHandler, types.RelayFormatOpenAI, true, html, chat, "application/json"},
		{"chat to claude", OpenaiHandler, types.RelayFormatClaude, false, html, chat, "application/json"},
		{"chat to gemini", OpenaiHandler, types.RelayFormatGemini, false, html, chat, "application/json"},
		{"chat to responses", OaiChatToResponsesHandler, types.RelayFormatOpenAIResponses, false, html, chat, "application/json"},
		{"responses to chat", OaiResponsesToChatHandler, types.RelayFormatOpenAI, false, html, responses, "application/json"},
		{"responses stream read for a chat client", OaiResponsesToChatBufferedStreamHandler, types.RelayFormatOpenAI, false,
			"text/event-stream", sseBody(`{"type":"response.completed","response":` + responses + `}`), "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, tc.body, false)
			resp.Header.Set("Content-Type", tc.upstreamType)
			resp.Header.Set("X-Upstream-Trace", "kept")
			info.RelayFormat = tc.format
			info.ChannelSetting.ForceFormat = tc.forceFormat

			_, apiErr := tc.handler(c, info, resp)
			require.Nil(t, apiErr)
			assert.Equal(t, tc.clientType, recorder.Header().Get("Content-Type"))
			assert.Equal(t, "kept", recorder.Header().Get("X-Upstream-Trace"))
			var answer map[string]any
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &answer))
			assert.Contains(t, recorder.Body.String(), "hello")
		})
	}
}

// A client that asked for no usage (include_usage false, or empty
// stream_options) used to lose a last chunk that carried usage unless it had
// text, so the last tool call arguments or the finish_reason never arrived.
// Only a usage-only chunk is left out; any other is sent without its usage.
func TestOaiStreamHandlerWithoutIncludeUsageKeepsTheLastChunk(t *testing.T) {
	setupStreamInterruptionTest(t)
	const (
		toolStart = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`
		// The last chunks below end before their closing brace: the upstream
		// adds its usage, the client gets the chunk without it.
		toolEnd    = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]},"finish_reason":"tool_calls"}]`
		textEnd    = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":"stop"}]`
		finishEnd  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]`
		usageField = `,"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
	)
	for _, tc := range []struct {
		name             string
		upstream, client []string
	}{
		{name: "tool call arguments", upstream: []string{toolStart, toolEnd + usageField, "[DONE]"}, client: []string{toolStart, toolEnd + "}", "[DONE]"}},
		{name: "finish_reason", upstream: []string{cutChatChunkOne, finishEnd + usageField, "[DONE]"}, client: []string{cutChatChunkOne, finishEnd + "}", "[DONE]"}},
		{name: "text", upstream: []string{cutChatChunkOne, textEnd + usageField, "[DONE]"}, client: []string{cutChatChunkOne, textEnd + "}", "[DONE]"}},
		{name: "usage-only", upstream: []string{cutChatChunkOne, chatFinishChunk, chatUsageChunk, "[DONE]"}, client: []string{cutChatChunkOne, chatFinishChunk, "[DONE]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(tc.upstream...), true)
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.ShouldIncludeUsage = false

			usage, apiErr := OaiStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			assert.Equal(t, sseBody(tc.client...), recorder.Body.String())
			assert.Equal(t, 5, usage.TotalTokens, "the upstream usage still bills the request")
		})
	}
}

// A Claude client on an OpenAI-type channel: a chunk without choices in the
// middle of the stream (an upstream keepalive, a usage-only chunk) used to
// close the message once any usage had been seen, and the text after it was
// lost. Only the end of the stream closes the message, with the final usage,
// also when the last chunk still has choices but no finish_reason (a chunk
// after the usage chunk, or the usage inside an empty delta); such a stream
// used to end without message_stop, and a tool call without an id was lost.
func TestOaiStreamHandlerClaudeClosesTheMessageOnlyAtTheEnd(t *testing.T) {
	setupStreamInterruptionTest(t)
	const (
		roleWithUsage = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"role":"assistant","content":""}}],"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}}`
		promptUsage   = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}}`
		emptyDelta    = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":null}]}`
		usageInDelta  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":null}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
		// Azure sends content filter results after the answer.
		filterResults = `{"id":"","object":"","created":0,"model":"","choices":[{"index":0,"finish_reason":null,"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}}}]}`
		toolWithoutID = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]}}]}`
		toolFinish    = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"gpt-test","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	)
	text := []string{`"text":"hel"`, `"text":"lo"`}
	for _, tc := range []struct {
		name       string
		events     []string
		want       []string
		stopReason string
	}{
		{name: "keepalive after usage", events: []string{roleWithUsage, cutChatChunkOne, `{}`, cutChatChunkTwo, chatFinishChunk, chatUsageChunk, "[DONE]"}, want: text, stopReason: "end_turn"},
		{name: "usage-only first chunk", events: []string{promptUsage, cutChatChunkOne, cutChatChunkTwo, chatFinishChunk, chatUsageChunk, "[DONE]"}, want: text, stopReason: "end_turn"},
		{name: "empty delta after the usage chunk", events: []string{cutChatChunkOne, cutChatChunkTwo, chatFinishChunk, chatUsageChunk, emptyDelta, "[DONE]"}, want: text, stopReason: "end_turn"},
		{name: "filter results after the usage chunk", events: []string{cutChatChunkOne, cutChatChunkTwo, chatFinishChunk, chatUsageChunk, filterResults, "[DONE]"}, want: text, stopReason: "end_turn"},
		{name: "usage in the last chunk's empty delta", events: []string{cutChatChunkOne, cutChatChunkTwo, chatFinishChunk, usageInDelta, "[DONE]"}, want: text, stopReason: "end_turn"},
		{name: "tool call without id, chunk after the usage chunk", events: []string{toolWithoutID, toolFinish, chatUsageChunk, emptyDelta, "[DONE]"},
			want: []string{`"type":"tool_use"`, `"partial_json":"{\"city\":\"Paris\"}"`}, stopReason: "tool_use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, sseBody(tc.events...), true)
			info.RelayFormat = types.RelayFormatClaude
			info.ClaudeConvertInfo = &relaycommon.ClaudeConvertInfo{LastMessagesType: relaycommon.LastMessageTypeNone}

			_, apiErr := OaiStreamHandler(c, info, resp)
			require.Nil(t, apiErr)

			got := recorder.Body.String()
			requireOrderedSubstrings(t, got, append(append([]string{"event: message_start\n"}, tc.want...), "event: content_block_stop\n", "event: message_delta\n")...)
			assert.Equal(t, 1, strings.Count(got, "event: content_block_stop\n"), got)
			assert.Equal(t, 1, strings.Count(got, "event: message_stop\n"), got)
			assert.True(t, strings.HasSuffix(got, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), got)

			var delta dto.ClaudeResponse
			_, deltaData, _ := strings.Cut(got, "event: message_delta\ndata: ")
			deltaData, _, _ = strings.Cut(deltaData, "\n")
			require.NoError(t, common.UnmarshalJsonStr(deltaData, &delta))
			require.NotNil(t, delta.Usage)
			assert.Equal(t, 2, delta.Usage.OutputTokens, "the message closes with the final usage")
			require.NotNil(t, delta.Delta)
			require.NotNil(t, delta.Delta.StopReason)
			assert.Equal(t, tc.stopReason, *delta.Delta.StopReason)
		})
	}
}

func TestOaiResponsesStreamHandlerReportsCutUpstream(t *testing.T) {
	setupStreamInterruptionTest(t)
	created := `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`
	delta := `{"type":"response.output_text.delta","delta":"hello"}`
	completed := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}}`
	// The gateway relays each Responses event with its type in an event: line.
	relayedCreated := "event: response.created\ndata: " + created + "\n\n"
	relayedDelta := "event: response.output_text.delta\ndata: " + delta + "\n\n"
	relayedCompleted := "event: response.completed\ndata: " + completed + "\n\n"
	interrupted := interruptedEvent + `data: {"code":"upstream_stream_interrupted","message":"upstream stream ended before the response was complete (request id: responses-test)","param":"","type":"error"}` + "\n\n"

	for _, tc := range []struct {
		name, upstream, client string
	}{
		{name: "cut after output", upstream: sseBody(created, delta), client: relayedCreated + relayedDelta + interrupted},
		{name: "cut before output", upstream: sseBody(created), client: relayedCreated + interrupted},
		{name: "complete", upstream: sseBody(created, delta, completed, "[DONE]"), client: relayedCreated + relayedDelta + relayedCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, tc.upstream, true)
			info.RelayFormat = types.RelayFormatOpenAIResponses
			info.SetEstimatePromptTokens(7)

			usage, apiErr := OaiResponsesStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			assert.Equal(t, tc.client, recorder.Body.String())
			if tc.name == "complete" {
				assert.Equal(t, 3, usage.PromptTokens)
				return
			}
			assert.Equal(t, 7, usage.PromptTokens, "a started stream bills its prompt as before, cut or not")
			requireInterruptedStatus(t, info)
		})
	}
}

// A chat upstream behind a Responses client (advanced custom channel) that
// stops before finish_reason and [DONE], by a read error or by closing, used to
// end with a response.completed it never sent; the client now gets one error
// event instead and the delivered output is still billed. An upstream that
// sent finish_reason has finished its answer, with or without [DONE].
func TestOaiChatToResponsesStreamHandlerReportsCutUpstream(t *testing.T) {
	setupStreamInterruptionTest(t)
	interrupted := interruptedEvent + `data: {"code":"upstream_stream_interrupted","message":"upstream stream ended before the response was complete (request id: responses-test)","param":"","type":"error"}` + "\n\n"
	output := sseBody(cutChatChunkOne, cutChatChunkTwo)
	for _, tc := range []struct {
		name     string
		upstream io.Reader
		cut      bool
	}{
		{"read error", io.MultiReader(strings.NewReader(output), iotest.ErrReader(io.ErrUnexpectedEOF)), true},
		{"closed without finish_reason", strings.NewReader(output), true},
		{"finish_reason without [DONE]", strings.NewReader(output + sseBody(chatFinishChunk, chatUsageChunk)), false},
		{"complete", strings.NewReader(output + sseBody(chatFinishChunk, chatUsageChunk, "[DONE]")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newResponsesChatTestContext(t, "", true)
			resp.Body = io.NopCloser(tc.upstream)
			info.RelayFormat = types.RelayFormatOpenAIResponses
			info.SetEstimatePromptTokens(7)

			usage, apiErr := OaiChatToResponsesStreamHandler(c, info, resp)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Positive(t, usage.CompletionTokens, "the delivered output is billed, cut or not")

			got := recorder.Body.String()
			if !tc.cut {
				assert.Contains(t, got, "event: response.completed\n")
				assert.NotContains(t, got, interruptedEvent)
				assert.Equal(t, string(relaycommon.ResponseOutcomeCompleted), info.StreamStatus.ResponseOutcome())
				return
			}
			requireOrderedSubstrings(t, got, "event: response.created\n", `"delta":"hel"`, `"delta":"lo"`, interrupted)
			assert.True(t, strings.HasSuffix(got, interrupted), got)
			assert.NotContains(t, got, "event: response.completed\n")
			requireInterruptedStatus(t, info)
		})
	}
}

// A Responses upstream that closes before response.completed is not finalized
// into a chat or Claude stream that looks complete.
func TestOaiResponsesToChatStreamHandlerReportsCutUpstream(t *testing.T) {
	setupStreamInterruptionTest(t)
	body := sseBody(
		`{"type":"response.created","response":{"id":"resp_1","model":"gpt-test","created_at":1710000000}}`,
		`{"type":"response.output_text.delta","delta":"hello"}`,
	)

	t.Run("openai", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, body, true)

		usage, apiErr := OaiResponsesToChatStreamHandler(c, info, resp)
		require.Nil(t, apiErr)
		require.NotNil(t, usage)

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, `"error"`))
		assert.True(t, strings.HasSuffix(got, interruptedError+"data: [DONE]\n\n"), got)
		requireOrderedSubstrings(t, got, `"content":"hello"`, `"usage":{`, interruptedError)
		assert.NotContains(t, got, `"finish_reason":"`)
		requireInterruptedStatus(t, info)
	})

	t.Run("claude", func(t *testing.T) {
		c, recorder, resp, info := newResponsesChatTestContext(t, body, true)
		info.RelayFormat = types.RelayFormatClaude

		_, apiErr := OaiResponsesToChatStreamHandler(c, info, resp)
		require.Nil(t, apiErr)

		got := recorder.Body.String()
		assert.Equal(t, 1, strings.Count(got, interruptedEvent))
		requireOrderedSubstrings(t, got, "event: message_start\n", `"text":"hello"`, interruptedEvent)
		assert.NotContains(t, got, "event: message_stop\n")
		requireInterruptedStatus(t, info)
	})

	// An upstream that ends the response with an error event or a
	// cancellation and then closes: the client gets that as an error event
	// in its own dialect, never a finish, and the delivered output is billed.
	for _, tc := range []struct {
		name, last, message string
		outcome             relaycommon.ResponseOutcome
	}{
		{name: "error event", last: `{"type":"error","code":"server_error","message":"upstream boom"}`, message: "upstream boom", outcome: relaycommon.ResponseOutcomeFailed},
		{name: "cancelled", last: `{"type":"response.cancelled","response":{"id":"resp_1","status":"cancelled"}}`, message: "responses stream error: response.cancelled", outcome: relaycommon.ResponseOutcomeCancelled},
		{name: "canceled", last: `{"type":"response.canceled","response":{"id":"resp_1","status":"cancelled"}}`, message: "responses stream error: response.canceled", outcome: relaycommon.ResponseOutcomeCancelled},
	} {
		for _, format := range []types.RelayFormat{types.RelayFormatOpenAI, types.RelayFormatClaude} {
			t.Run(tc.name+" "+string(format), func(t *testing.T) {
				c, recorder, resp, info := newResponsesChatTestContext(t, body+sseBody(tc.last), true)
				info.RelayFormat = format

				usage, apiErr := OaiResponsesToChatStreamHandler(c, info, resp)
				require.Nil(t, apiErr)
				require.NotNil(t, usage)
				assert.Positive(t, usage.CompletionTokens, "the delivered output is still billed")
				assert.Equal(t, string(tc.outcome), info.StreamStatus.ResponseOutcome())

				got := recorder.Body.String()
				if format == types.RelayFormatOpenAI {
					assert.Equal(t, 1, strings.Count(got, `"error"`))
					requireOrderedSubstrings(t, got, `"content":"hello"`, `data: {"error":{"message":"`+tc.message+`"`)
					assert.True(t, strings.HasSuffix(got, "}}\n\ndata: [DONE]\n\n"), got)
					assert.NotContains(t, got, `"finish_reason":"`)
					return
				}
				assert.Equal(t, 1, strings.Count(got, interruptedEvent))
				requireOrderedSubstrings(t, got, `"text":"hello"`, interruptedEvent+`data: {"error":{`, tc.message)
				assert.NotContains(t, got, "event: message_delta\n")
				assert.NotContains(t, got, "event: message_stop\n")
			})
		}
	}
}
