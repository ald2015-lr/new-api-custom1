package common

import (
	"cmp"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/MoeForge/moego/ojson"
)

// maxToolUseCount bounds every number of ToolUse: the request and the answer
// they are counted from are not under the gateway's control.
const maxToolUseCount = 10_000

// ToolUse says how one request takes part in a chain of tool calls. A client
// with tools sends one request per round: the model asks for tools, the client
// runs them and sends the results back as a new request, until the final
// answer. The consume log shows it so that the owner can tell such rows from a
// double charge. It holds counts only, never a tool name or any text of the
// request or the answer.
type ToolUse struct {
	// Calls is how many tools the answer asks the client to run.
	Calls int `json:"calls,omitempty"`
	// Results is how many tool results the request ends with.
	Results int `json:"results,omitempty"`
	// Step is which request of the same question this is, 0 when the history
	// in the request does not reach back to the question.
	Step int `json:"step,omitempty"`
}

// clientToolCalls counts the tool calls of one attempt's answer that the
// client has to run. Tools the upstream runs inside the request (web search,
// code execution) are not among them. Nothing that bills reads it.
type clientToolCalls struct {
	counted int
	// responses holds the calls of a Responses answer by call id, because the
	// stream names each one twice, in its finished item and in the final
	// response object. It takes precedence over counted, which has seen the
	// function calls of the same answer.
	responses map[string]struct{}
}

// AddClientToolCalls counts n tool calls of the current attempt's answer that
// the client has to run.
func (info *RelayInfo) AddClientToolCalls(n int) {
	if info != nil && n > 0 {
		info.clientTools.counted += n
	}
}

// ObserveResponsesClientTools counts the client-side tool calls among finished
// output items of a Responses answer. The same item may be passed again.
func (info *RelayInfo) ObserveResponsesClientTools(items ...dto.ResponsesOutput) {
	if info == nil {
		return
	}
	for i := range items {
		item := &items[i]
		id := cmp.Or(item.CallId, item.ID)
		switch item.Type {
		case dto.BuildInCallFunctionCall, "local_shell_call", "shell_call", "apply_patch_call", "computer_call":
		case "custom_tool_call":
			// xAI reports the X searches it runs itself as custom calls, told
			// apart by the prefix of their call id only.
			if strings.HasPrefix(item.CallId, "xs_") {
				continue
			}
		case "tool_search_call":
			// Only a search the client runs has a call id to answer to.
			id = item.CallId
		case "shell_call_output":
			// The upstream's own container ran this one.
			delete(info.clientTools.responses, id)
			continue
		default:
			continue
		}
		if id == "" {
			continue
		}
		if info.clientTools.responses == nil {
			info.clientTools.responses = make(map[string]struct{})
		}
		info.clientTools.responses[id] = struct{}{}
	}
}

// ObserveResponsesEventClientTools is ObserveResponsesClientTools for one
// event of a Responses stream.
func (info *RelayInfo) ObserveResponsesEventClientTools(event *dto.ResponsesStreamResponse) {
	if event == nil {
		return
	}
	if event.Type == dto.ResponsesOutputTypeItemDone && event.Item != nil {
		info.ObserveResponsesClientTools(*event.Item)
	}
	if event.Response != nil {
		info.ObserveResponsesClientTools(event.Response.Output...)
	}
}

// ToolUse returns what the consume log says about tools, nil when the request
// neither brings tool results back nor is answered with a tool call.
func (info *RelayInfo) ToolUse() *ToolUse {
	if info == nil {
		return nil
	}
	calls := len(info.clientTools.responses)
	if calls == 0 {
		calls = info.clientTools.counted
	}
	results, step := requestToolRounds(info.Request)
	if calls == 0 && results == 0 {
		return nil
	}
	return &ToolUse{
		Calls:   min(calls, maxToolUseCount),
		Results: min(results, maxToolUseCount),
		Step:    min(step, maxToolUseCount),
	}
}

// historyTurn is what one message of a request's history means for its tool
// rounds.
type historyTurn int

const (
	// turnOther is text of neither side, such as a system message.
	turnOther historyTurn = iota
	turnModel
	turnToolResults
	turnUser
	// turnCut stands for earlier history that the request leaves out.
	turnCut
)

// requestToolRounds reads from the parsed client request how many tool results
// it ends with and which request of the same question it is (see ToolUse).
func requestToolRounds(request dto.Request) (results, step int) {
	switch request := request.(type) {
	case *dto.GeneralOpenAIRequest:
		if request == nil {
			return 0, 0
		}
		return toolRounds(len(request.Messages), func(i int) (historyTurn, int) {
			switch request.Messages[i].Role {
			case "user":
				return turnUser, 0
			case "assistant":
				return turnModel, 0
			case "tool", "function":
				return turnToolResults, 1
			default:
				return turnOther, 0
			}
		})
	case *dto.ClaudeRequest:
		if request == nil {
			return 0, 0
		}
		return toolRounds(len(request.Messages), func(i int) (historyTurn, int) {
			switch request.Messages[i].Role {
			case "user":
				// Coding agents put reminders next to the results, so text
				// in the same message does not make it a new question.
				if n := claudeToolResults(request.Messages[i].Content); n > 0 {
					return turnToolResults, n
				}
				return turnUser, 0
			case "assistant":
				return turnModel, 0
			default:
				return turnOther, 0
			}
		})
	case *dto.GeminiChatRequest:
		if request == nil {
			return 0, 0
		}
		return toolRounds(len(request.Contents), func(i int) (historyTurn, int) {
			content := &request.Contents[i]
			if content.Role == "model" {
				return turnModel, 0
			}
			n := 0
			for j := range content.Parts {
				if content.Parts[j].FunctionResponse != nil {
					n++
				}
			}
			switch {
			case n > 0:
				return turnToolResults, n
			case content.Role == "user" || content.Role == "":
				return turnUser, 0
			default:
				return turnOther, 0
			}
		})
	case *dto.OpenAIResponsesRequest:
		if request == nil {
			return 0, 0
		}
		return responsesToolRounds(request.Input)
	default:
		return 0, 0
	}
}

// toolRounds walks a history of n messages from its end to the last question
// of the user, so an earlier conversation costs nothing. The results that lie
// between two turns of the model are one round. A user message right after
// results belongs to their round: chat clients put there what a tool message
// cannot carry, such as images and reminders. A question follows an answer of
// the model or starts the history.
func toolRounds(n int, turn func(i int) (historyTurn, int)) (results, step int) {
	rounds, inRound, atEnd, asked := 0, false, true, false
	for i := n - 1; i >= 0; i-- {
		kind, count := turn(i)
		switch kind {
		case turnUser:
			asked = true
		case turnToolResults:
			asked = false
			if !inRound {
				rounds++
				inRound = true
			}
			if atEnd {
				results += count
			}
		case turnModel, turnCut:
			if asked {
				return results, rounds + 1
			}
			if kind == turnCut {
				return results, 0
			}
			inRound, atEnd = false, false
		}
	}
	if asked {
		return results, rounds + 1
	}
	return results, 0
}

func claudeToolResults(content any) int {
	n := 0
	switch blocks := content.(type) {
	case []any:
		for _, block := range blocks {
			if fields, ok := block.(map[string]any); ok && fields["type"] == "tool_result" {
				n++
			}
		}
	case []dto.ClaudeMediaMessage:
		for i := range blocks {
			if blocks[i].Type == "tool_result" {
				n++
			}
		}
	}
	return n
}

// responsesToolRounds is requestToolRounds for the input of a Responses
// request, which is kept as the client sent it: the items are listed in one
// pass over it, then walked like any other history.
func responsesToolRounds(input []byte) (results, step int) {
	items := ojson.GetBytesNoCopy(input, "@this")
	if items.Type == ojson.String {
		return 0, 1
	}
	if !items.IsArray() {
		return 0, 0
	}
	var turns []historyTurn
	items.ForEach(func(_, item ojson.Result) bool {
		turns = append(turns, responsesTurn(item))
		return true
	})
	return toolRounds(len(turns), func(i int) (historyTurn, int) { return turns[i], 1 })
}

func responsesTurn(item ojson.Result) historyTurn {
	switch itemType := item.Get("type").Str; {
	case itemType == "" || itemType == "message":
		switch item.Get("role").Str {
		case "user":
			return turnUser
		case "assistant":
			return turnModel
		default:
			return turnOther
		}
	case strings.HasSuffix(itemType, "_call_output"):
		return turnToolResults
	case itemType == "tool_search_output" && item.Get("execution").Str == "client":
		return turnToolResults
	case strings.HasSuffix(itemType, "_call") || itemType == "reasoning" || itemType == "item_reference":
		return turnModel
	case strings.Contains(itemType, "compaction") && itemType != "compaction_trigger":
		return turnCut
	default:
		return turnOther
	}
}
