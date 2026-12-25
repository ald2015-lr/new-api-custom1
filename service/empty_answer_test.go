package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The empty response refund pays for answers without output, whatever the usage
// says, so every kind of output must be seen, and nothing else.
func TestAnswerHasOutput(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		want bool
	}{
		"chat role":              {`{"choices":[{"delta":{"role":"assistant","content":""}}]}`, false},
		"chat finish":            {`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"completion_tokens":0}}`, false},
		"chat text":              {`{"choices":[{"delta":{"content":"hi"}}]}`, true},
		"chat blank text":        {`{"choices":[{"delta":{"content":" \n"}}]}`, false},
		"chat reasoning":         {`{"choices":[{"delta":{"reasoning_content":"hm"}}]}`, true},
		"chat thinking parts":    {`{"choices":[{"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"hm"}]}]}}]}`, true},
		"chat reasoning details": {`{"choices":[{"delta":{"content":"","reasoning_details":[{"type":"reasoning.text","text":"hm"}]}}]}`, true},
		"chat image":             {`{"choices":[{"delta":{"content":"","images":[{"type":"image_url","image_url":{"url":"data:x"}}]}}]}`, true},
		"chat answer":            {`{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`, true},
		"chat refusal":           {`{"choices":[{"message":{"role":"assistant","content":null,"refusal":"no"}}]}`, false},
		"completion":             {`{"choices":[{"text":"hi"}]}`, true},
		"claude start":           {`{"type":"message_start","message":{"type":"message","content":[]}}`, false},
		"claude empty block":     {`{"type":"content_block_start","content_block":{"type":"text","text":""}}`, false},
		"claude text":            {`{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`, true},
		"claude thinking":        {`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hm"}}`, true},
		"claude signature":       {`{"type":"content_block_delta","delta":{"type":"signature_delta","signature":"xx"}}`, false},
		"claude answer":          {`{"type":"message","content":[{"type":"text","text":"hi"}]}`, true},
		"claude empty answer":    {`{"type":"message","content":[],"stop_reason":"end_turn"}`, false},
		"gemini text":            {`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}]}`, true},
		"gemini image":           {`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"xx"}}]}}]}`, true},
		"gemini blocked":         {`{"candidates":[{"content":{"parts":[]},"finishReason":"SAFETY"}]}`, false},
		"responses created":      {`{"type":"response.created","response":{"output":[],"reasoning":{"effort":"high"}}}`, false},
		"responses text":         {`{"type":"response.output_text.delta","delta":"hi"}`, true},
		"responses custom input": {`{"type":"response.custom_tool_call_input.delta","delta":"*** Begin Patch"}`, true},
		"responses refusal":      {`{"type":"response.refusal.delta","delta":"no"}`, false},
		"responses image":        {`{"type":"response.output_item.done","item":{"type":"image_generation_call","result":"xx"}}`, true},
		"responses partial":      {`{"type":"response.image_generation_call.partial_image","partial_image_b64":"xx"}`, true},
		"responses reasoning":    {`{"type":"response.output_item.done","item":{"type":"reasoning","summary":[],"encrypted_content":"xx"}}`, false},
		"responses search":       {`{"type":"response.output_item.done","item":{"type":"web_search_call","status":"completed"}}`, false},
		"responses end":          {`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}}`, true},
		"responses empty":        {`{"object":"response","output":[{"type":"message","content":[{"type":"output_text","text":""}]}],"text":{"format":{"type":"text"}}}`, false},
		"no JSON":                {`[DONE]`, false},
		"nested too deep":        {`{"content":[{"content":[{"content":[{"content":[{"text":"hi"}]}]}]}]}`, false}, // no real answer; following it costs the square of the depth
	} {
		assert.Equal(t, tc.want, answerHasOutput([]byte(tc.data)), name)
	}
}
