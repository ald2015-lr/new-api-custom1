package service

import (
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
)

// NoteAnswerOutput notes on the request that its answer holds output, from a
// chunk of the answer or a whole one. The usage cannot tell: an upstream may
// report no output tokens, and a client may leave before the usage comes.
func NoteAnswerOutput(c *gin.Context, data []byte) {
	if !common.GetContextKeyBool(c, constant.ContextKeyAnswered) && answerHasOutput(data) {
		common.SetContextKey(c, constant.ContextKeyAnswered, true)
	}
}

// requestAnswered reports whether a request without output tokens got what it
// asked for: output the usage does not count, a tool call, or nothing because
// it asked for none (a limit of 0 loads the prompt into the cache). The usage
// log keeps it for the empty response refund (model.emptyRefundQuota).
func requestAnswered(c *gin.Context, info *relaycommon.RelayInfo) bool {
	if common.GetContextKeyBool(c, constant.ContextKeyAnswered) {
		return true
	}
	if toolUse := info.ToolUse(); toolUse != nil && toolUse.Calls > 0 {
		return true
	}
	if info.GetFinalRequestRelayFormat() == types.RelayFormatClaude &&
		!model_setting.GetGlobalSettings().PassThroughRequestEnabled && !info.ChannelSetting.PassThroughBodyEnabled {
		// A converted Claude request never carries a limit of 0: the gateway
		// sends the model's default limit instead.
		return false
	}
	var limits []*uint
	switch request := info.Request.(type) {
	case *dto.GeneralOpenAIRequest:
		limits = []*uint{request.MaxTokens, request.MaxCompletionTokens}
	case *dto.ClaudeRequest:
		limits = []*uint{request.MaxTokens}
	case *dto.GeminiChatRequest:
		limits = []*uint{request.GenerationConfig.MaxOutputTokens}
	case *dto.OpenAIResponsesRequest:
		limits = []*uint{request.MaxOutputTokens}
	}
	return slices.ContainsFunc(limits, func(limit *uint) bool { return limit != nil && *limit == 0 })
}

// answerHasOutput reports whether a chunk of an answer, or a whole one, in any
// text format holds text, reasoning, an image or audio. Tool calls are counted
// elsewhere (RelayInfo.ToolUse), and a refusal is no output.
func answerHasOutput(data []byte) bool {
	root := ojson.GetBytesNoCopy(data, "@this")
	textDelta := false
	found := anyMember(root, func(key string, value ojson.Result) bool {
		switch key {
		case "choices": // Chat Completions, Completions
			return anyElement(value, func(choice ojson.Result) bool {
				return partHasOutput(choice) || partHasOutput(choice.Get("delta")) || partHasOutput(choice.Get("message"))
			})
		case "candidates": // Gemini
			return anyElement(value, func(candidate ojson.Result) bool { return anyElement(candidate.Get("content.parts"), partHasOutput) })
		case "content", "output": // a whole Claude or Responses answer
			return anyElement(value, partHasOutput)
		case "response": // the last Responses event
			return anyElement(value.Get("output"), partHasOutput)
		case "content_block", "item": // Claude, Responses
			return partHasOutput(value)
		case "delta": // an object in Claude events, text in Responses events
			textDelta = hasText(value)
			return textDelta || partHasOutput(value)
		case "partial_image_b64":
			return hasText(value)
		}
		return false
	})
	return found && !(textDelta && root.Get("type").Str == "response.refusal.delta")
}

// partHasOutput is answerHasOutput for one part: a message, a content block or
// an output item.
func partHasOutput(part ojson.Result) bool {
	return nestedPartHasOutput(part, 3)
}

// nestedPartHasOutput looks into at most depth levels of parts. A real answer
// has three: a message, its content, the text of a thinking part. Every level
// reads the rest of the part again, so without a limit one deeply nested event
// of a broken upstream would keep a CPU busy for minutes and then overflow the
// stack, which ends the process.
func nestedPartHasOutput(part ojson.Result, depth int) bool {
	return anyMember(part, func(key string, value ojson.Result) bool {
		switch key {
		case "text", "reasoning_content", "reasoning", "result":
			return hasText(value)
		case "content", "summary", "thinking", "reasoning_details": // Mistral sends its thinking as a list
			return hasText(value) || depth > 1 && anyElement(value, func(nested ojson.Result) bool { return nestedPartHasOutput(nested, depth-1) })
		case "images":
			return anyElement(value, ojson.Result.IsObject)
		case "image_url", "audio", "inlineData", "inline_data", "fileData", "file_data", "executableCode", "executable_code":
			return value.IsObject()
		}
		return false
	})
}

func hasText(value ojson.Result) bool {
	return strings.TrimSpace(value.Str) != ""
}

func anyMember(object ojson.Result, match func(key string, value ojson.Result) bool) (found bool) {
	if object.IsObject() {
		object.ForEach(func(key, value ojson.Result) bool {
			found = match(key.Str, value)
			return !found
		})
	}
	return found
}

func anyElement(array ojson.Result, match func(ojson.Result) bool) (found bool) {
	if array.IsArray() {
		array.ForEach(func(_, value ojson.Result) bool {
			found = match(value)
			return !found
		})
	}
	return found
}
