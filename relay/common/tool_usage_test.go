package common

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCountBillableToolCallWebSearchPrefersDeclaredWebSearch(t *testing.T) {
	info := &RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &ResponsesUsageInfo{
			BuiltInTools: map[string]*BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 0},
			},
		},
	}

	info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolWebSearch)
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearch].CallCount)
	assert.NotContains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolWebSearchPreview)
}

func TestCountBillableToolCallWebSearchDefaultsToPreview(t *testing.T) {
	info := &RelayInfo{OriginModelName: "gpt-5.1"}

	info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
	require.NotNil(t, info.ResponsesUsageInfo)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolWebSearchPreview)
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
}

// A channel whose upstream bills search itself keys web_search_call items to
// its own price, so a mapped claude-* or gpt-* name never bills web_search.
func TestCountBillableToolCallWebSearchUsesChannelBillingKey(t *testing.T) {
	info := &RelayInfo{
		OriginModelName:     "gpt-5.1-codex",
		WebSearchBillingKey: "deepseek_search",
		ResponsesUsageInfo: &ResponsesUsageInfo{
			BuiltInTools: map[string]*BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 0},
			},
		},
	}

	info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, "deepseek_search")
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools["deepseek_search"].CallCount)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearch].CallCount)
}

func TestCountBillableToolCallFunctionCallRequiresPrice(t *testing.T) {
	operation_setting.SetToolPriceForTest("my_priced_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("my_priced_fn")
	})

	info := &RelayInfo{OriginModelName: "gpt-5.1"}
	info.CountBillableToolCall(dto.BuildInCallFunctionCall, "my_priced_fn")
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, "my_priced_fn")
	assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools["my_priced_fn"].CallCount)

	info.CountBillableToolCall(dto.BuildInCallFunctionCall, "unpriced_fn")
	assert.NotContains(t, info.ResponsesUsageInfo.BuiltInTools, "unpriced_fn")
}

// Hosted-tool price keys bill hosted tools only: a client function or
// tool_use with the same name is never counted, even when the operator prices
// that name. The reserved set is the built-in price seed plus the hosted
// tools without a built-in price; an operator price alone reserves nothing.
func TestCountBillableToolCallFunctionCallSkipsReservedNames(t *testing.T) {
	wantBilled := map[string]bool{
		dto.BuildInToolWebSearchPreview: false,
		dto.BuildInToolFileSearch:       false,
		dto.BuildInToolGoogleSearch:     false,
		dto.BuildInToolImageGeneration:  false,
		"bing_web_search":               false, // built-in vendor price
		GoogleSearchGroundedPromptTool:  false, // built-in only for gemini-2.5* and older
		"web_fetch":                     false, // Anthropic server tool, no built-in price
		"lookup_order":                  true,  // operator-priced client function
	}
	for name := range wantBilled {
		operation_setting.SetToolPriceForTest(name, 7)
	}
	t.Cleanup(func() {
		for name := range wantBilled {
			operation_setting.DeleteToolPriceForTest(name)
		}
	})

	for name, billed := range wantBilled {
		info := &RelayInfo{OriginModelName: "gpt-5.1"}
		info.CountBillableToolCall(dto.BuildInCallFunctionCall, name)
		info.CountBillableToolCall(dto.BuildInCallToolUse, name)
		if billed {
			require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, name)
			assert.Equal(t, 2, info.ResponsesUsageInfo.BuiltInTools[name].CallCount, name)
			continue
		}
		assert.NotContains(t, info.ResponsesUsageInfo.BuiltInTools, name)
	}
}

// Upstream-reported counts replace per-item counts for the same key (an
// explicit zero silences them) and ignore negatives; a count the request
// itself proved belongs to one channel attempt, and a retry on another
// channel drops it together with the vendor billing hooks.
func TestBillableToolCountSources(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tests := []struct {
		name           string
		record         func(c *gin.Context, info *RelayInfo)
		want           map[string]int
		wantVendorHook bool
		wantBillingKey string
	}{
		{
			name: "negative upstream count is ignored",
			record: func(_ *gin.Context, info *RelayInfo) {
				info.SetBillableToolCount(dto.BuildInToolWebSearch, 3)
				info.SetBillableToolCount(dto.BuildInToolWebSearch, -5)
			},
			want: map[string]int{dto.BuildInToolWebSearch: 3},
		},
		{
			name: "vendor zero replaces protocol items",
			record: func(_ *gin.Context, info *RelayInfo) {
				info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
				info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
				info.VendorToolUsage = func([]byte) map[string]int {
					return map[string]int{"bing_web_search": 5, dto.BuildInToolWebSearchPreview: 0}
				}
				info.ApplyVendorToolUsage([]byte(`{}`))
			},
			want:           map[string]int{"bing_web_search": 5, dto.BuildInToolWebSearchPreview: 0},
			wantVendorHook: true,
		},
		{
			name: "channel retry drops the request-inferred call and vendor hooks",
			record: func(c *gin.Context, info *RelayInfo) {
				info.SetBillableToolCount(dto.BuildInToolWebSearch, 2)
				info.RecordRequestInferredToolCall("search_strategy_turbo")
				info.VendorToolUsage = func([]byte) map[string]int { return nil }
				info.WebSearchBillingKey = "search_strategy_agent"
				info.WebFetchBillingKey = "deepseek_fetch"
				info.InitChannelMeta(c)
			},
			want: map[string]int{dto.BuildInToolWebSearch: 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			info := &RelayInfo{OriginModelName: "gpt-5.1"}
			tt.record(c, info)
			counts := map[string]int{}
			for name, tool := range info.ResponsesUsageInfo.BuiltInTools {
				counts[name] = tool.CallCount
			}
			assert.Equal(t, tt.want, counts)
			assert.Equal(t, tt.wantVendorHook, info.VendorToolUsage != nil)
			assert.Equal(t, tt.wantBillingKey, info.WebSearchBillingKey)
			assert.Empty(t, info.WebFetchBillingKey)
		})
	}
}

func TestImageGenerationCallCounterCompletedOutputs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		observe   func(c *ImageGenerationCallCounter)
		wantCount int
	}{
		{
			name: "one final result",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "completed",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 1,
		},
		{
			name: "two distinct finals",
			observe: func(c *ImageGenerationCallCounter) {
				idx0, idx1 := 0, 1
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Result: "base64-a",
				}, &idx0)
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_2",
					Result: "base64-b",
				}, &idx1)
			},
			wantCount: 2,
		},
		{
			name: "empty result",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Result: "   ",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "failed status",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "failed",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "incomplete status",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "incomplete",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "cancelled status",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "cancelled",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "canceled status",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "canceled",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "partial status",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "partial",
					Result: "partial-bytes",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "id dedup",
			observe: func(c *ImageGenerationCallCounter) {
				idx0, idx1 := 0, 1
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					CallId: "call_a",
					Result: "base64-a",
				}, &idx0)
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					CallId: "call_b",
					Result: "base64-b",
				}, &idx1)
			},
			wantCount: 1,
		},
		{
			name: "index dedup",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Result: "base64-a",
				}, &idx)
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_2",
					Result: "base64-b",
				}, &idx)
			},
			wantCount: 1,
		},
		{
			name: "result hash dedup",
			observe: func(c *ImageGenerationCallCounter) {
				idx0, idx1 := 0, 1
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					Result: "same-bytes",
				}, &idx0)
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					Result: "same-bytes",
				}, &idx1)
			},
			wantCount: 1,
		},
		{
			name: "output_item.done plus completed dedup",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				item := &dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					CallId: "call_1",
					Status: "completed",
					Result: "base64-a",
				}
				c.Observe(item, &idx)
				c.Observe(item, &idx)
			},
			wantCount: 1,
		},
		{
			name: "partial event equals zero",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   "image_generation_call.partial_image",
					ID:     "img_1",
					Result: "partial-bytes",
				}, &idx)
			},
			wantCount: 0,
		},
		{
			name: "in_progress with final result counts",
			observe: func(c *ImageGenerationCallCounter) {
				idx := 0
				c.Observe(&dto.ResponsesOutput{
					Type:   dto.ResponsesOutputTypeImageGenerationCall,
					ID:     "img_1",
					Status: "in_progress",
					Result: "base64-a",
				}, &idx)
			},
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			counter := &ImageGenerationCallCounter{}
			tt.observe(counter)
			assert.Equal(t, tt.wantCount, counter.Count())
		})
	}
}

func TestImageGenerationCallCounterCommitCapsAtMaxImageN(t *testing.T) {
	t.Parallel()

	counter := &ImageGenerationCallCounter{}
	for i := range dto.MaxImageN + 3 {
		idx := i
		counter.Observe(&dto.ResponsesOutput{
			Type:   dto.ResponsesOutputTypeImageGenerationCall,
			ID:     "img_" + strings.Repeat("a", i+1),
			Result: "result-" + strings.Repeat("b", i+1),
		}, &idx)
	}
	require.Equal(t, dto.MaxImageN+3, counter.Count())

	info := &RelayInfo{}
	counter.Commit(info)
	require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolImageGeneration)
	assert.Equal(t, dto.MaxImageN, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

func TestImageGenerationCallCounterCommitDoesNotBillDeclarationsAlone(t *testing.T) {
	t.Parallel()

	info := &RelayInfo{
		ResponsesUsageInfo: &ResponsesUsageInfo{
			BuiltInTools: map[string]*BuildInToolInfo{
				dto.BuildInToolImageGeneration: {
					ToolName:  dto.BuildInToolImageGeneration,
					CallCount: 0,
				},
			},
		},
	}
	(&ImageGenerationCallCounter{}).Commit(info)
	assert.Equal(t, 0, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolImageGeneration].CallCount)
}

// The usage log counts every tool call the client has to run, whatever its
// name and price, and none the upstream runs itself. Counting them changes no
// billed count, and the count belongs to the attempt that answered.
func TestToolUseCountsClientCallsApartFromBilling(t *testing.T) {
	operation_setting.SetToolPriceForTest("lookup_order", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("lookup_order")
	})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	info := &RelayInfo{OriginModelName: "gpt-5.1"}
	info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
	info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
	info.SetBillableToolCount("web_fetch", 3)
	assert.Nil(t, info.ToolUse(), "hosted tools cause no further request")

	info.CountBillableToolCall(dto.BuildInCallFunctionCall, "lookup_order")
	info.CountBillableToolCall(dto.BuildInCallFunctionCall, "unpriced_fn")
	info.CountBillableToolCall(dto.BuildInCallToolUse, "web_fetch")
	info.CountBillableToolCall(dto.BuildInCallFunctionCall, "")

	assert.Equal(t, &ToolUse{Calls: 4}, info.ToolUse())
	billed := map[string]int{}
	for name, tool := range info.ResponsesUsageInfo.BuiltInTools {
		billed[name] = tool.CallCount
	}
	assert.Equal(t, map[string]int{dto.BuildInToolWebSearchPreview: 1, dto.BuildInToolFileSearch: 1, "web_fetch": 3, "lookup_order": 1}, billed)

	info.InitChannelMeta(c)
	assert.Nil(t, info.ToolUse(), "a retry starts without the calls of the failed attempt")

	info.AddClientToolCalls(1 << 40)
	assert.Equal(t, maxToolUseCount, info.ToolUse().Calls)
}

// Which request of a question this is, and how many tool results it brings
// back, is read from the client's own history in all four formats.
func TestToolUseReadsTheRoundFromTheRequest(t *testing.T) {
	const (
		chat      = "chat"
		claude    = "claude"
		gemini    = "gemini"
		responses = "responses"
	)
	chatRound := `{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"a","content":"r"}`
	chatReminder := `{"role":"user","content":[{"type":"text","text":"reminder"}]}`
	claudeRound := `{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"r"}]}`
	geminiRound := `{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"name":"f","response":{}}}]}`
	responsesRound := `{"type":"reasoning","summary":[]},{"type":"function_call","call_id":"a","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"a","output":"r"}`
	for _, tc := range []struct {
		name, format, history string
		// calls is what the answer asks for; a request that brings no
		// results back leaves a record only with one.
		calls int
		want  *ToolUse
	}{
		{"question", chat, `{"role":"system","content":"s"},{"role":"user","content":"q"}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"question answered without a tool", chat, `{"role":"user","content":"q"}`, 0, nil},
		{"second request", chat, `{"role":"user","content":"q"},` + chatRound, 2, &ToolUse{Calls: 2, Results: 1, Step: 2}},
		{"third request with parallel results", chat, `{"role":"user","content":"q"},` + chatRound + `,` + chatRound + `,{"role":"tool","tool_call_id":"b","content":"r"}`, 0, &ToolUse{Results: 2, Step: 3}},
		{"system message after the results", chat, `{"role":"user","content":"q"},` + chatRound + `,{"role":"developer","content":"s"}`, 0, &ToolUse{Results: 1, Step: 2}},
		{"legacy function role", chat, `{"role":"user","content":"q"},{"role":"assistant","function_call":{"name":"f","arguments":"{}"}},{"role":"function","name":"f","content":"r"}`, 0, &ToolUse{Results: 1, Step: 2}},
		{"new question after a finished chain", chat, `{"role":"user","content":"q"},` + chatRound + `,{"role":"assistant","content":"a"},{"role":"user","content":"q2"}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"finished chain without a new tool call", chat, `{"role":"user","content":"q"},` + chatRound + `,{"role":"assistant","content":"a"},{"role":"user","content":"q2"}`, 0, nil},
		{"answer to continue after the results", chat, `{"role":"user","content":"q"},` + chatRound + `,{"role":"assistant","content":"a"}`, 1, &ToolUse{Calls: 1, Step: 2}},
		{"reminder after each round", chat, `{"role":"user","content":"q"},` + chatRound + `,` + chatReminder + `,` + chatRound + `,` + chatReminder, 1, &ToolUse{Calls: 1, Results: 1, Step: 3}},
		{"final answer after a reminder", chat, `{"role":"user","content":"q"},` + chatRound + `,` + chatReminder, 0, &ToolUse{Results: 1, Step: 2}},
		{"image of a result and a system message after it", chat, `{"role":"user","content":"q"},` + chatRound + `,{"role":"system","content":"s"},{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:x"}}]},{"role":"system","content":"s"}`, 0, &ToolUse{Results: 1, Step: 2}},
		{"new question in two messages after a chain with reminders", chat, `{"role":"user","content":"q"},` + chatRound + `,` + chatReminder + `,{"role":"assistant","content":"a"},{"role":"user","content":"context"},{"role":"user","content":"q2"}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"reminder in a history without the question", chat, chatRound + `,` + chatReminder, 0, &ToolUse{Results: 1}},
		{"history without the question", chat, chatRound, 0, &ToolUse{Results: 1}},
		{"no messages", chat, ``, 1, &ToolUse{Calls: 1}},

		{"question as text", claude, `{"role":"user","content":"q"}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"question as blocks", claude, `{"role":"user","content":[{"type":"text","text":"q"}]}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"text next to the results", claude, `{"role":"user","content":"q"},` + claudeRound + `,{"role":"assistant","content":[{"type":"tool_use","id":"b","name":"f","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"b","content":"r"},{"type":"tool_result","tool_use_id":"c","content":"r"},{"type":"text","text":"reminder"}]}`, 0, &ToolUse{Results: 2, Step: 3}},
		{"reminder in its own message", claude, `{"role":"user","content":"q"},` + claudeRound + `,{"role":"user","content":"reminder"},` + claudeRound + `,{"role":"user","content":[{"type":"text","text":"reminder"}]}`, 0, &ToolUse{Results: 1, Step: 3}},
		{"new question after a finished chain", claude, `{"role":"user","content":"q"},` + claudeRound + `,{"role":"assistant","content":"a"},{"role":"user","content":"q2"}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"search the upstream ran", claude, `{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"server_tool_use","id":"s","name":"web_search","input":{}},{"type":"web_search_tool_result","tool_use_id":"s","content":[]}]},{"role":"user","content":"q2"}`, 0, nil},
		{"malformed content", claude, `{"role":"user","content":[7,null,"x",{"type":5}]},{"role":"assistant","content":{"a":1}},{"role":"user","content":null}`, 1, &ToolUse{Calls: 1, Step: 1}},

		{"question without a role", gemini, `{"parts":[{"text":"q"}]}`, 1, &ToolUse{Calls: 1, Step: 1}},
		{"second request", gemini, `{"role":"user","parts":[{"text":"q"}]},` + geminiRound, 0, &ToolUse{Results: 1, Step: 2}},
		{"parallel results in the function role", gemini, `{"role":"user","parts":[{"text":"q"}]},` + geminiRound + `,{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},{"role":"function","parts":[{"functionResponse":{"name":"f","response":{}}},{"functionResponse":{"name":"g","response":{}}}]}`, 0, &ToolUse{Results: 2, Step: 3}},
		{"new question after a finished chain", gemini, `{"role":"user","parts":[{"text":"q"}]},` + geminiRound + `,{"role":"model","parts":[{"text":"a"}]},{"role":"user","parts":[{"text":"q2"}]}`, 1, &ToolUse{Calls: 1, Step: 1}},

		{"second request", responses, `{"role":"user","content":"q"},` + responsesRound, 0, &ToolUse{Results: 1, Step: 2}},
		{"custom, shell and client search results", responses, `{"type":"message","role":"user","content":"q"},` + responsesRound + `,{"type":"custom_tool_call","call_id":"b","name":"f","input":""},{"type":"local_shell_call","call_id":"c"},{"type":"tool_search_call","call_id":"d","execution":"client"},{"type":"custom_tool_call_output","call_id":"b","output":"r"},{"type":"local_shell_call_output","call_id":"c","output":"r"},{"type":"tool_search_output","call_id":"d","execution":"client","tools":[]},{"type":"message","role":"developer","content":"s"}`, 0, &ToolUse{Results: 3, Step: 3}},
		{"search the upstream ran", responses, `{"role":"user","content":"q"},{"type":"web_search_call","id":"w"},{"type":"tool_search_call"},{"type":"tool_search_output","execution":"server","tools":[]},{"role":"assistant","content":"a"},{"role":"user","content":"q2"}`, 0, nil},
		{"user item after the results", responses, `{"role":"user","content":"q"},` + responsesRound + `,{"role":"user","content":"reminder"}`, 0, &ToolUse{Results: 1, Step: 2}},
		{"only the results of an earlier response", responses, `{"type":"function_call_output","call_id":"a","output":"r"}`, 1, &ToolUse{Calls: 1, Results: 1}},
		{"question after a compacted history", responses, `{"type":"compaction","encrypted_content":"x"},{"role":"user","content":"q"},` + responsesRound, 0, &ToolUse{Results: 1, Step: 2}},
		{"compacted history", responses, `{"role":"user","content":"q"},{"type":"compaction","encrypted_content":"x"},` + responsesRound, 0, &ToolUse{Results: 1}},
		{"malformed items", responses, `7,null,"x",[],{"type":5,"role":{}}`, 0, nil},
	} {
		t.Run(tc.format+"/"+tc.name, func(t *testing.T) {
			var request dto.Request
			var body string
			switch tc.format {
			case chat:
				request, body = &dto.GeneralOpenAIRequest{}, `{"messages":[`+tc.history+`]}`
			case claude:
				request, body = &dto.ClaudeRequest{}, `{"messages":[`+tc.history+`]}`
			case gemini:
				request, body = &dto.GeminiChatRequest{}, `{"contents":[`+tc.history+`]}`
			case responses:
				request, body = &dto.OpenAIResponsesRequest{}, `{"input":[`+tc.history+`]}`
			}
			require.NoError(t, common.UnmarshalJsonStr(body, request))
			info := &RelayInfo{Request: request}
			info.AddClientToolCalls(tc.calls)
			assert.Equal(t, tc.want, info.ToolUse())
		})
	}

	for input, want := range map[string]*ToolUse{`"q"`: {Calls: 1, Step: 1}, `{}`: {Calls: 1}, ``: {Calls: 1}} {
		info := &RelayInfo{Request: &dto.OpenAIResponsesRequest{Input: []byte(input)}}
		info.AddClientToolCalls(1)
		assert.Equal(t, want, info.ToolUse(), "responses input %s", input)
	}
	typed := &RelayInfo{Request: &dto.ClaudeRequest{Messages: []dto.ClaudeMessage{
		{Role: "user", Content: "q"},
		{Role: "user", Content: []dto.ClaudeMediaMessage{{Type: "text"}, {Type: "tool_result"}}},
	}}}
	assert.Equal(t, &ToolUse{Results: 1, Step: 2}, typed.ToolUse())
	assert.Nil(t, (&RelayInfo{}).ToolUse(), "a request without a body, such as a realtime session")
}
