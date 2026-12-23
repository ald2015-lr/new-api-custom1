package common

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"

	"github.com/MoeForge/moego/ojson"
)

// ClientTask is what a chat client asked the model for by itself, with the
// user's key: many clients send such requests beside the questions of their
// user. The consume log shows it so that the owner can tell the row from a
// double charge. Only the kind is known here, never the client or the text.
type ClientTask string

const (
	// ClientTaskTitle names a conversation.
	ClientTaskTitle ClientTask = "title"
	// ClientTaskTags sorts a conversation under tags.
	ClientTaskTags ClientTask = "tags"
	// ClientTaskFollowUp suggests what the user could ask next.
	ClientTaskFollowUp ClientTask = "follow_up"
	// ClientTaskSummary shortens the history of a conversation.
	ClientTaskSummary ClientTask = "summary"
)

const (
	// Only the start and the end of a text are compared.
	clientTaskHeadBytes = 4096
	clientTaskTailBytes = 2048
	// A longer message is not compared as a whole.
	clientTaskWholeBytes = 1200
	// maxClientTaskSystemTexts is how many system texts are looked at.
	maxClientTaskSystemTexts = 8
	// maxClientTaskTitleTools is how many tools a title request may declare:
	// some clients force one to get the title, or always add their search.
	maxClientTaskTitleTools = 3

	asciiSpace = " \t\r\n"
)

// clientTaskPlace is where a rule's text stands in the request.
type clientTaskPlace int

const (
	// systemText is the start of any system text.
	systemText clientTaskPlace = iota
	// lastMessage is the start of the last message's last text.
	lastMessage
	// wholeLastMessage is that text from start to end.
	wholeLastMessage
)

// clientTaskRule recognises the fixed prompt of one client. Every condition
// that is set must hold, all of them in the same text.
type clientTaskRule struct {
	// client names the client and its versions, for whoever maintains the
	// table. It is not logged.
	client string
	kind   ClientTask
	in     clientTaskPlace
	// texts holds the alternatives, by version or language.
	texts []string
	// contains must follow in the first 4096 bytes.
	contains string
	// nearEnd must occur in the last 2048 bytes, end must be the very end.
	nearEnd string
	end     string
	// firstExchange allows at most two messages after the system text. The
	// second question of a real conversation already has three.
	firstExchange bool
	// afterMessages wants at least one message before the prompt.
	afterMessages bool
	// besideSystem wants a system text.
	besideSystem bool
}

// ClientTask returns what the client sent this request for by itself, "" for
// any other request. It reads the request as the client sent it: a few system
// texts, the last message and the number of tools. The time it takes does not
// depend on the length of the conversation.
func (info *RelayInfo) ClientTask() ClientTask {
	if info == nil {
		return ""
	}
	prompt := readClientPrompt(info.Request)
	for i := range clientTaskRules {
		if prompt.matches(&clientTaskRules[i]) {
			return clientTaskRules[i].kind
		}
	}
	return ""
}

// clientPrompt is the part of a client request that the rules look at.
type clientPrompt struct {
	system []clippedText
	// last is the last text of the last message, nil when that is not text.
	last *clippedText
	// messages counts the messages after the system text, with those that a
	// Responses request leaves to the upstream. Of a long Responses input only the
	// first ones are counted.
	messages int
	tools    int
}

// clippedText is a text cut to the parts the rules compare.
type clippedText struct {
	head, tail, whole string
}

func clipText(text string) clippedText {
	head := strings.TrimPrefix(text[:min(len(text), clientTaskHeadBytes)], "\ufeff")
	head = strings.ReplaceAll(strings.TrimLeft(head, asciiSpace), "\r\n", "\n")
	// Request code for OpenAI's reasoning models puts this line in front.
	if rest, ok := strings.CutPrefix(head, "Formatting re-enabled\n"); ok {
		head = strings.TrimLeft(rest, asciiSpace)
	}
	tail := strings.TrimRight(text[max(0, len(text)-clientTaskTailBytes):], asciiSpace)
	clipped := clippedText{head: head, tail: strings.ReplaceAll(tail, "\r\n", "\n")}
	if len(text) <= clientTaskWholeBytes {
		clipped.whole = strings.ReplaceAll(strings.Trim(text, asciiSpace), "\r\n", "\n")
	}
	return clipped
}

func (prompt *clientPrompt) matches(rule *clientTaskRule) bool {
	if rule.firstExchange && prompt.messages > 2 ||
		rule.afterMessages && prompt.messages < 2 ||
		rule.besideSystem && len(prompt.system) == 0 ||
		rule.kind == ClientTaskTitle && prompt.tools > maxClientTaskTitleTools {
		return false
	}
	switch {
	case rule.in == systemText && len(prompt.system) > 0:
		return slices.ContainsFunc(prompt.system, rule.fits)
	case prompt.last == nil:
		return false
	case rule.in == wholeLastMessage:
		return slices.Contains(rule.texts, prompt.last.whole)
	case rule.in == systemText && prompt.messages > 1:
		return false
	default:
		// Some libraries put the system text into the user message. That is then
		// the only one, so a prompt pasted later in a conversation is not a match.
		return rule.fits(*prompt.last)
	}
}

func (rule *clientTaskRule) fits(text clippedText) bool {
	return slices.ContainsFunc(rule.texts, func(start string) bool { return strings.HasPrefix(text.head, start) }) &&
		strings.Contains(text.head, rule.contains) &&
		strings.Contains(text.tail, rule.nearEnd) &&
		strings.HasSuffix(text.tail, rule.end)
}

func readClientPrompt(request dto.Request) clientPrompt {
	var prompt clientPrompt
	switch request := request.(type) {
	case *dto.GeneralOpenAIRequest:
		if request == nil {
			break
		}
		prompt.tools = len(request.Tools)
		prompt.readMessages(len(request.Messages), func(i int) (string, any) {
			return request.Messages[i].Role, request.Messages[i].Content
		})
	case *dto.ClaudeRequest:
		if request == nil {
			break
		}
		tools, _ := request.Tools.(json.RawMessage)
		prompt.tools = countDeclaredTools(tools)
		prompt.addSystem(request.System)
		prompt.readMessages(len(request.Messages), func(i int) (string, any) {
			return request.Messages[i].Role, request.Messages[i].Content
		})
	case *dto.GeminiChatRequest:
		if request == nil {
			break
		}
		prompt.tools = countDeclaredTools(request.Tools)
		if request.SystemInstructions != nil {
			prompt.addSystem(request.SystemInstructions.Parts)
		}
		prompt.readMessages(len(request.Contents), func(i int) (string, any) {
			return request.Contents[i].Role, request.Contents[i].Parts
		})
	case *dto.OpenAIResponsesRequest:
		if request == nil {
			break
		}
		prompt.tools = countDeclaredTools(request.Tools)
		prompt.addSystem(ojson.GetBytesNoCopy(request.Instructions, "@this"))
		input := ojson.GetBytesNoCopy(request.Input, "@this")
		if input.Type == ojson.String {
			prompt.readMessages(1, func(int) (string, any) { return "user", input })
		} else {
			items := responsesMessages(input)
			prompt.readMessages(len(items), func(i int) (string, any) {
				return responsesRole(items[i]), items[i].Get("content")
			})
		}
		if request.PreviousResponseID != "" {
			// The upstream keeps a question and its answer at least.
			prompt.messages += 2
		}
	}
	return prompt
}

// readMessages reads the system texts at the front of n messages and the last
// message, and counts those after the system texts.
func (prompt *clientPrompt) readMessages(n int, message func(i int) (role string, content any)) {
	front := 0
	for ; front < n; front++ {
		role, content := message(front)
		if role != "system" && role != "developer" {
			break
		}
		prompt.addSystem(content)
	}
	prompt.messages = n - front
	if n == 0 {
		return
	}
	role, content := message(n - 1)
	if n > 1 && (role == "assistant" || role == "model") {
		// The start of the answer, which the client wrote for the model.
		role, content = message(n - 2)
	}
	switch role {
	case "user", "system", "developer", "":
		if texts := contentTexts(content); len(texts) > 0 {
			last := clipText(texts[len(texts)-1])
			prompt.last = &last
		}
	}
}

func (prompt *clientPrompt) addSystem(content any) {
	room := maxClientTaskSystemTexts - len(prompt.system)
	if room <= 0 {
		return
	}
	texts := contentTexts(content)
	for _, text := range texts[:min(len(texts), room)] {
		prompt.system = append(prompt.system, clipText(text))
	}
}

// contentTexts lists the texts of a message in any of the request formats,
// without empty ones.
func contentTexts(content any) []string {
	var texts []string
	switch content := content.(type) {
	case string:
		texts = appendText(texts, "text", content)
	case []any:
		for _, part := range content {
			fields, _ := part.(map[string]any)
			partType, _ := fields["type"].(string)
			text, _ := fields["text"].(string)
			texts = appendText(texts, partType, text)
		}
	case []dto.GeminiPart:
		for i := range content {
			if !content[i].Thought {
				texts = appendText(texts, "text", content[i].Text)
			}
		}
	case ojson.Result:
		if content.Type == ojson.String {
			return appendText(texts, "text", content.Str)
		}
		for _, part := range content.Array() {
			if part.IsObject() {
				texts = appendText(texts, part.Get("type").Str, part.Get("text").Str)
			}
		}
	}
	return texts
}

func appendText(texts []string, partType, text string) []string {
	switch partType {
	case "", "text", "input_text", "output_text":
		if strings.TrimSpace(text) != "" {
			return append(texts, text)
		}
	}
	return texts
}

// countDeclaredTools counts the tools of a request up to one more than a title
// request may have. Gemini declares its functions inside one tool.
func countDeclaredTools(tools []byte) int {
	count := 0
	ojson.GetBytesNoCopy(tools, "@this").ForEach(func(_, tool ojson.Result) bool {
		count += max(1, len(tool.Get("functionDeclarations").Array()))
		return count <= maxClientTaskTitleTools
	})
	return count
}

// responsesMessages returns the items of a Responses input that count: the
// system texts at its front with up to three items after them, and of a longer
// input also its last two. The items between are not read.
func responsesMessages(input ojson.Result) []ojson.Result {
	if !input.IsArray() {
		return nil
	}
	var items []ojson.Result
	others := 0
	input.ForEach(func(_, item ojson.Result) bool {
		items = append(items, item)
		if role := responsesRole(item); role != "system" && role != "developer" {
			others++
		}
		return others <= 2
	})
	if others > 2 {
		items = append(items, lastTwoObjects(input.Raw)...)
	}
	return items
}

// responsesRole returns who wrote an item of a Responses input. An item that is
// not a message, such as a tool result, has its type in place of a role.
func responsesRole(item ojson.Result) string {
	if !item.IsObject() {
		return "unknown"
	}
	if itemType := item.Get("type").Str; itemType != "" && itemType != "message" {
		return itemType
	}
	return item.Get("role").Str
}

// lastTwoObjects finds the last two objects of a JSON array from its end, so
// that a long array costs nothing.
func lastTwoObjects(array string) []ojson.Result {
	var objects []ojson.Result
	depth, end, quoted := 0, 0, false
	for i := len(array) - 1; i >= 0 && len(objects) < 2; i-- {
		switch c := array[i]; {
		case c == '"':
			before := strings.TrimRight(array[:i], `\`)
			if !quoted || (i-len(before))%2 == 0 {
				quoted = !quoted
			}
		case quoted:
		case c == ']' || c == '}':
			if depth == 1 {
				end = i + 1
			}
			depth++
		case c == '[' || c == '{':
			depth--
			if depth == 1 && c == '{' {
				objects = append(objects, ojson.Parse(array[i:end]))
			}
		}
	}
	slices.Reverse(objects)
	return objects
}
