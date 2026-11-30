package dto

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
)

// Some OpenAI-compatible upstreams, and the proxies in front of them, write
// token counts as 8.0 or "8", and a Gemini finishReason as its enum number.
// Strict decoding rejects the whole chunk or event for that, and a stream loses
// its last text with it. The response types that carry usage decode strictly
// first; only when that fails are such values rewritten (whole counts as
// integers, finishReason numbers as enum names) and the decode repeated. A
// fractional count still fails: a token is never billed in part.

func (r *ChatCompletionsStreamResponse) UnmarshalJSON(data []byte) error {
	type plain ChatCompletionsStreamResponse
	return unmarshalRewriting(data, (*plain)(r), rewriteUsageCounts)
}

func (r *OpenAITextResponse) UnmarshalJSON(data []byte) error {
	type plain OpenAITextResponse
	return unmarshalRewriting(data, (*plain)(r), rewriteUsageCounts)
}

func (r *OpenAIResponsesResponse) UnmarshalJSON(data []byte) error {
	type plain OpenAIResponsesResponse
	return unmarshalRewriting(data, (*plain)(r), rewriteUsageCounts)
}

func (u *ClaudeUsage) UnmarshalJSON(data []byte) error {
	type plain ClaudeUsage
	return unmarshalRewriting(data, (*plain)(u), wholeCounts)
}

// unmarshalRewriting decodes data into target. When that fails, rewrite gets
// a chance to fix data, and the result is decoded into a fresh value; the
// first error stands when rewrite changes nothing or the second decode fails.
func unmarshalRewriting[T any](data []byte, target *T, rewrite func([]byte) ([]byte, bool)) error {
	err := kitutil.Unmarshal(data, target)
	if err == nil {
		return nil
	}
	rewritten, ok := rewrite(data)
	if !ok {
		return err
	}
	var fresh T
	if kitutil.Unmarshal(rewritten, &fresh) != nil {
		return err
	}
	*target = fresh
	return nil
}

func rewriteUsageCounts(data []byte) ([]byte, bool) {
	return rewriteMembers(data, map[string]func([]byte) ([]byte, bool){"usage": wholeCounts})
}

func rewriteGeminiNumbers(data []byte) ([]byte, bool) {
	return rewriteMembers(data, map[string]func([]byte) ([]byte, bool){
		"usageMetadata": wholeCounts,
		"candidates":    nameGeminiFinishReasons,
	})
}

// rewriteMembers applies each rewrite to the member of the JSON object data
// it is keyed by, and reports false when none of them changed anything.
func rewriteMembers(data []byte, rewrites map[string]func([]byte) ([]byte, bool)) ([]byte, bool) {
	var object map[string]json.RawMessage
	if kitutil.Unmarshal(data, &object) != nil {
		return nil, false
	}
	changed := false
	for member, rewrite := range rewrites {
		value, present := object[member]
		if !present {
			continue
		}
		if rewritten, ok := rewrite(value); ok {
			object[member] = rewritten
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	out, err := kitutil.Marshal(object)
	return out, err == nil
}

// wholeCounts rewrites the counts of a usage object, its nested detail objects
// and arrays included. A member named like a count ("...tokens",
// "...TokenCount", "...requests") whose value is a whole number written with a
// fraction or an exponent (8.0, 1e3), or a string holding one ("8"), becomes an
// integer. A fractional value, or one beyond ±2^53 where a float64 is no
// longer exact, is left as it is. It reports false when nothing changed.
func wholeCounts(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	changed := false
	switch trimmed[0] {
	case '{':
		var object map[string]json.RawMessage
		if kitutil.Unmarshal(trimmed, &object) != nil {
			return nil, false
		}
		for key, value := range object {
			rewritten, ok := wholeCount(key, value)
			if !ok {
				rewritten, ok = wholeCounts(value)
			}
			if ok {
				object[key] = rewritten
				changed = true
			}
		}
		if !changed {
			return nil, false
		}
		out, err := kitutil.Marshal(object)
		return out, err == nil
	case '[':
		var items []json.RawMessage
		if kitutil.Unmarshal(trimmed, &items) != nil {
			return nil, false
		}
		for i, item := range items {
			if rewritten, ok := wholeCounts(item); ok {
				items[i] = rewritten
				changed = true
			}
		}
		if !changed {
			return nil, false
		}
		out, err := kitutil.Marshal(items)
		return out, err == nil
	}
	return nil, false
}

func wholeCount(key string, value []byte) ([]byte, bool) {
	name := strings.ToLower(key)
	if !strings.HasSuffix(name, "tokens") && !strings.HasSuffix(name, "tokencount") && !strings.HasSuffix(name, "requests") {
		return nil, false
	}
	literal := string(bytes.TrimSpace(value))
	text := literal
	if strings.HasPrefix(text, `"`) {
		if kitutil.Unmarshal(value, &text) != nil {
			return nil, false
		}
		text = strings.TrimSpace(text)
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || !kitutil.Valid([]byte(text)) || number != math.Trunc(number) || math.Abs(number) > 1<<53 {
		return nil, false
	}
	whole := strconv.FormatInt(int64(number), 10)
	if whole == literal {
		return nil, false
	}
	return []byte(whole), true
}

// geminiFinishReasons are the FinishReason names numbered alike by the Gemini
// API and Vertex AI; the two enums part ways after OTHER, so a larger number
// is read as OTHER.
var geminiFinishReasons = [...]string{"FINISH_REASON_UNSPECIFIED", "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "OTHER"}

// nameGeminiFinishReasons replaces the finishReason numbers of a candidates
// array by their names.
func nameGeminiFinishReasons(raw []byte) ([]byte, bool) {
	var candidates []map[string]json.RawMessage
	if kitutil.Unmarshal(raw, &candidates) != nil {
		return nil, false
	}
	changed := false
	for _, candidate := range candidates {
		reason := bytes.TrimSpace(candidate["finishReason"])
		var number int
		if len(reason) == 0 || reason[0] < '0' || reason[0] > '9' || kitutil.Unmarshal(reason, &number) != nil {
			continue
		}
		name := "OTHER"
		if number < len(geminiFinishReasons) {
			name = geminiFinishReasons[number]
		}
		candidate["finishReason"] = json.RawMessage(`"` + name + `"`)
		changed = true
	}
	if !changed {
		return nil, false
	}
	out, err := kitutil.Marshal(candidates)
	return out, err == nil
}
