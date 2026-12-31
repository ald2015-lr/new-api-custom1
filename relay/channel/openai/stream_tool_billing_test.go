package openai

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestObserveStreamChoicesDedupesFunctionCallNames(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	seen := make(map[string]struct{})
	var names []string

	chunks := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"get_time","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{}"}}]}}]}`,
		// A custom tool has no function name to bill; its id does not hide a
		// function call that reuses it.
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":2,"id":"c3","type":"custom","custom":{"name":"apply_patch","input":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":2,"id":"c3","type":"custom","custom":{"input":"x"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":3,"id":"c3","type":"function","function":{"name":"get_date","arguments":"{}"}}]}}]}`,
	}
	for _, chunk := range chunks {
		observeStreamChoices(c, info, chunk, seen, &names)
	}

	assert.Equal(t, []string{"get_weather", "get_time", "", "get_date"}, names)
	assert.Empty(t, info.StreamStatus.ResponseOutcome(), "tool call deltas carry no finish reason")

	observeStreamChoices(c, info, `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, seen, &names)
	assert.Equal(t, "completed", info.StreamStatus.ResponseOutcome())
	assert.False(t, info.PerformanceBusinessRejection)
	assert.Empty(t, common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))

	filtered := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	observeStreamChoices(c, filtered, `{"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}`, map[string]struct{}{}, &names)
	assert.True(t, filtered.PerformanceBusinessRejection)
	assert.Equal(t, "openai_finish_reason=content_filter", common.GetContextKeyString(c, constant.ContextKeyAdminRejectReason))
}

// Every handler of a chat or Responses answer counts the calls the client has
// to run for the usage log: once each, although a stream brings them in pieces
// and names them again in its final response, without the tools the upstream
// ran itself. A call is billed once by its price, whatever format the answer is
// converted to.
func TestHandlersCountClientToolCallsOnce(t *testing.T) {
	oldMode, oldTimeout := gin.Mode(), constant.StreamingTimeout
	gin.SetMode(gin.TestMode)
	constant.StreamingTimeout = 30
	operation_setting.SetToolPriceForTest("lookup_order", 5)
	t.Cleanup(func() {
		gin.SetMode(oldMode)
		constant.StreamingTimeout = oldTimeout
		operation_setting.DeleteToolPriceForTest("lookup_order")
	})

	sse := func(events ...string) string {
		return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
	}
	chatChunk := func(delta, finish string) string {
		return `{"id":"c","object":"chat.completion.chunk","model":"gpt-test","choices":[{"index":0,"delta":{` + delta + `},"finish_reason":` + finish + `}]}`
	}
	chat := `{"id":"c","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[
		{"id":"a","type":"function","function":{"name":"lookup_order","arguments":"{}"}},
		{"id":"b","type":"function","function":{"name":"web_fetch","arguments":"{}"}},
		{"id":"p","type":"custom","custom":{"name":"apply_patch","input":"x"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`
	chatStream := sse(
		chatChunk(`"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup_order","arguments":""}}]`, `null`),
		chatChunk(`"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup_order","arguments":"{}"}}]`, `null`),
		chatChunk(`"tool_calls":[{"index":1,"type":"function","function":{"name":"web_fetch","arguments":"{"}}]`, `null`),
		chatChunk(`"tool_calls":[{"index":1,"function":{"arguments":"}"}}]`, `null`),
		chatChunk(`"tool_calls":[{"index":2,"id":"p","type":"custom","custom":{"name":"apply_patch","input":""}}]`, `null`),
		chatChunk(`"tool_calls":[{"index":2,"custom":{"input":"x"}}]`, `null`),
		chatChunk(``, `"tool_calls"`), `[DONE]`)
	legacy := `{"id":"c","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":null,"function_call":{"name":"lookup_order","arguments":"{}"}},"finish_reason":"function_call"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`
	legacyStream := sse(chatChunk(`"function_call":{"name":"lookup_order","arguments":""}`, `null`), chatChunk(``, `"function_call"`), `[DONE]`)

	clientItems := []string{
		`{"type":"function_call","id":"fc_1","call_id":"a","name":"lookup_order","arguments":"{}"}`,
		`{"type":"custom_tool_call","id":"ctc_1","call_id":"b","name":"apply_patch","input":"x"}`,
		`{"type":"apply_patch_call","id":"apc_1","call_id":"c"}`,
	}
	hostedItems := []string{
		`{"type":"web_search_call","id":"ws_1","status":"completed"}`,
		`{"type":"mcp_call","id":"mcp_1","name":"lookup_order","arguments":"{}"}`,
		`{"type":"code_interpreter_call","id":"ci_1"}`,
		`{"type":"tool_search_call","id":"ts_1"}`,
		`{"type":"shell_call","id":"sh_1","call_id":"s"}`,
		`{"type":"shell_call_output","id":"sho_1","call_id":"s"}`,
		`{"type":"custom_tool_call","id":"ctc_2","call_id":"xs_call_1","name":"x_keyword_search","input":"{}"}`,
	}
	items := append(slices.Clone(hostedItems), clientItems...)
	responses := `{"id":"resp_1","object":"response","model":"gpt-test","status":"completed","output":[` + strings.Join(items, ",") + `],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`
	var doneEvents []string
	for i, item := range items {
		doneEvents = append(doneEvents, fmt.Sprintf(`{"type":"response.output_item.done","output_index":%d,"item":%s}`, i, item))
	}
	completed := `{"type":"response.completed","response":` + responses + `}`
	responsesStream := sse(append(append(slices.Clone(doneEvents), doneEvents[len(doneEvents)-1]), completed)...)
	finalOnly := sse(completed)

	searched := map[string]int{"lookup_order": 1, dto.BuildInToolWebSearchPreview: 1}
	for _, tc := range []struct {
		name, body string
		stream     bool
		handle     func(*gin.Context, *relaycommon.RelayInfo, *http.Response) (*dto.Usage, *types.NewAPIError)
		wantCalls  int
		wantBilled map[string]int
	}{
		{"chat", chat, false, OpenaiHandler, 3, map[string]int{"lookup_order": 1}},
		{"chat stream", chatStream, true, OaiStreamHandler, 3, map[string]int{"lookup_order": 1}},
		{"legacy chat", legacy, false, OpenaiHandler, 1, map[string]int{}},
		{"legacy chat stream", legacyStream, true, OaiStreamHandler, 1, map[string]int{}},
		{"chat to responses", chat, false, OaiChatToResponsesHandler, 3, map[string]int{"lookup_order": 1}},
		{"chat to responses stream", chatStream, true, OaiChatToResponsesStreamHandler, 3, map[string]int{"lookup_order": 1}},
		{"responses", responses, false, OaiResponsesHandler, 3, searched},
		{"responses stream", responsesStream, true, OaiResponsesStreamHandler, 3, searched},
		{"responses stream with the items in its final event only", finalOnly, true, OaiResponsesStreamHandler, 3, searched},
		{"responses to chat", responses, false, OaiResponsesToChatHandler, 3, searched},
		{"responses to chat buffered", responsesStream, false, OaiResponsesToChatBufferedStreamHandler, 3, searched},
		{"responses to chat stream", responsesStream, true, OaiResponsesToChatStreamHandler, 3, searched},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, resp, info := newResponsesChatTestContext(t, tc.body, tc.stream)

			_, err := tc.handle(c, info, resp)

			require.Nil(t, err)
			assert.Equal(t, &relaycommon.ToolUse{Calls: tc.wantCalls}, info.ToolUse())
			billed := map[string]int{}
			if info.ResponsesUsageInfo != nil {
				for name, tool := range info.ResponsesUsageInfo.BuiltInTools {
					if tool.CallCount > 0 {
						billed[name] = tool.CallCount
					}
				}
			}
			assert.Equal(t, tc.wantBilled, billed)
		})
	}
}
