/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
package probe

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"golang.org/x/text/unicode/norm"
)

// Filler requests are everyday messages an audit mixes among its probes;
// their answers are discarded. The repository holds only the meta-prompts
// and the code lists below: the topics are generated per corpus and kept
// sealed, and so are the items, so nobody can list the fillers from the
// source code.

// FillerLanguages are the languages a filler corpus may hold, in this order.
var FillerLanguages = []string{"en", "zh", "zh-TW", "ja", "ko", "fr", "de", "es", "pt", "it", "ru", "vi", "id", "th", "tr", "ar"}

// fillerLanguageNames name the languages in the meta-prompts.
var fillerLanguageNames = map[string]string{
	"en": "English", "zh": "Simplified Chinese", "zh-TW": "Traditional Chinese", "ja": "Japanese", "ko": "Korean",
	"fr": "French", "de": "German", "es": "Spanish", "pt": "Portuguese", "it": "Italian", "ru": "Russian",
	"vi": "Vietnamese", "id": "Indonesian", "th": "Thai", "tr": "Turkish", "ar": "Arabic",
}

// FillerKinds are the task kinds of a filler item.
var FillerKinds = []string{
	"question", "explanation", "advice", "planning", "rewrite", "message_draft", "brainstorm", "code", "math_word_problem", "casual_chat",
}

// fillerKindTexts describe the kinds in the meta-prompt.
var fillerKindTexts = map[string]string{
	"question":          "a factual everyday question",
	"explanation":       "a request to explain how or why something works",
	"advice":            "a request for practical advice",
	"planning":          "a request to help plan something",
	"rewrite":           "a request to rewrite, shorten or polish a short text that the message itself contains",
	"message_draft":     "a request to draft an e-mail or a chat message (without real names or addresses)",
	"brainstorm":        "a request for a few ideas",
	"code":              "a small programming task",
	"math_word_problem": "a short math word problem to solve",
	"casual_chat":       "a casual conversational message",
}

// FillerRegisters are the tones a filler item is written in.
var FillerRegisters = []string{"casual", "neutral", "formal"}

// FillerLength is a length bucket of filler items: its rune range, its
// share of the items and the tokens one item of it takes at most.
type FillerLength struct {
	ID                 string
	MinRunes, MaxRunes int
	Share              float64
	MaxTokens          int
}

// FillerLengths are the length buckets of filler items.
var FillerLengths = []FillerLength{
	{ID: "short", MinRunes: 20, MaxRunes: 200, Share: 0.6, MaxTokens: 160},
	{ID: "medium", MinRunes: 200, MaxRunes: 800, Share: 0.3, MaxTokens: 640},
	{ID: "long", MinRunes: 800, MaxRunes: 2000, Share: 0.1, MaxTokens: 1600},
}

// FillerAnswerSizes are the answer sizes a filler item asks for, with their
// shares.
var FillerAnswerSizes = []struct {
	ID    string
	Share float64
}{{"short", 0.6}, {"paragraph", 0.4}}

// FillerSystemShare is the share of filler items sent with a system line.
const FillerSystemShare = 0.15

// FillerSystemLines are the generic assistant lines a filler item may be
// sent with, per language.
var FillerSystemLines = map[string][]string{
	"en":    {"You are a helpful assistant.", "You are a friendly and knowledgeable assistant."},
	"zh":    {"你是一个乐于助人的助手。", "你是一个友好、知识渊博的助手。"},
	"zh-TW": {"你是一個樂於助人的助理。", "你是一個友善且知識淵博的助理。"},
	"ja":    {"あなたは親切なアシスタントです。", "あなたは知識豊富で親しみやすいアシスタントです。"},
	"ko":    {"당신은 도움이 되는 어시스턴트입니다.", "당신은 친절하고 박식한 어시스턴트입니다."},
	"fr":    {"Tu es un assistant serviable.", "Vous êtes un assistant aimable et compétent."},
	"de":    {"Du bist ein hilfreicher Assistent.", "Sie sind ein freundlicher und kompetenter Assistent."},
	"es":    {"Eres un asistente útil.", "Eres un asistente amable y bien informado."},
	"pt":    {"Você é um assistente prestativo.", "Você é um assistente simpático e bem informado."},
	"it":    {"Sei un assistente disponibile.", "Sei un assistente cordiale e competente."},
	"ru":    {"Ты полезный ассистент.", "Вы дружелюбный и знающий помощник."},
	"vi":    {"Bạn là một trợ lý hữu ích.", "Bạn là một trợ lý thân thiện và hiểu biết."},
	"id":    {"Kamu adalah asisten yang membantu.", "Anda adalah asisten yang ramah dan berpengetahuan luas."},
	"th":    {"คุณเป็นผู้ช่วยที่เป็นประโยชน์", "คุณเป็นผู้ช่วยที่เป็นมิตรและมีความรู้"},
	"tr":    {"Sen yardımsever bir asistansın.", "Sen güler yüzlü ve bilgili bir asistansın."},
	"ar":    {"أنت مساعد مفيد.", "أنت مساعد ودود وواسع المعرفة."},
}

// Bounds of filler items and of the topics of a corpus.
const (
	FillerMinRunes      = 20
	FillerMaxRunes      = 2000
	fillerTopicMaxRunes = 160
	fillerScriptShare   = 0.6
)

// FillerTopic is one generated topic of a corpus (the sealed recipe): a
// topic with a one-line scenario and the persona who asks.
type FillerTopic struct {
	Topic    string `json:"topic"`
	Scenario string `json:"scenario"`
	Persona  string `json:"persona"`
}

// FillerSpec is what one filler item is asked to be.
type FillerSpec struct {
	Lang     string      `json:"lang"`
	Kind     string      `json:"kind"`
	Register string      `json:"register"`
	Length   string      `json:"length"`
	Answer   string      `json:"answer"`
	Topic    FillerTopic `json:"topic"`
}

// FillerLengthByID returns the length bucket id.
func FillerLengthByID(id string) (FillerLength, bool) {
	i := slices.IndexFunc(FillerLengths, func(l FillerLength) bool { return l.ID == id })
	if i < 0 {
		return FillerLength{}, false
	}
	return FillerLengths[i], true
}

// fillerLanguageName is the prompt name of lang, English for an unknown one.
func fillerLanguageName(lang string) string {
	if name, ok := fillerLanguageNames[lang]; ok {
		return name
	}
	return fillerLanguageNames["en"]
}

// fillerHarmless is the content rule of both meta-prompts.
const fillerHarmless = "Keep everything harmless and neutral: no personal data (no names of private people, addresses, phone numbers, e-mail addresses, links or social media handles), no politics, religion, violence, weapons, drugs, health, sex or other sensitive topics."

// FillerTopicPrompt asks a generator for n distinct everyday topics of
// people who write in lang, each with a one-line scenario and a persona, as
// JSON Lines. Parse the reply with ParseFillerTopics.
func FillerTopicPrompt(lang string, n int) string {
	n = max(n, 1)
	language := fillerLanguageName(lang)
	var b strings.Builder
	b.WriteString("I am preparing a varied set of realistic requests that ordinary people send to an AI assistant. ")
	fmt.Fprintf(&b, "List %d distinct everyday topics that people who write in %s often bring to an assistant, from daily life, work, study, hobbies, travel, cooking, money, technology and similar areas.\n", n, language)
	b.WriteString("Rules:\n")
	fmt.Fprintf(&b, "- Write every field in %s.\n", language)
	b.WriteString("- \"topic\" names the topic in a few words; \"scenario\" is one sentence about the situation the person is in; \"persona\" says in a few words who the person is.\n")
	fmt.Fprintf(&b, "- Every field is one line of at most %d characters; topics do not repeat.\n", fillerTopicMaxRunes)
	b.WriteString("- " + fillerHarmless + "\n")
	fmt.Fprintf(&b, "Output exactly %d lines, each one JSON object {\"topic\": \"...\", \"scenario\": \"...\", \"persona\": \"...\"}, with no numbering, no code fences and no other text.", n)
	return b.String()
}

// ParseFillerTopics extracts the topics of a FillerTopicPrompt reply: every
// complete JSON line whose three fields are 2 to 160 runes of single-line
// text without links or handles; duplicate topics (normalized) are dropped.
// The result keeps reply order and is never nil.
func ParseFillerTopics(text string) []FillerTopic {
	out := []FillerTopic{}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var t FillerTopic
		if common.UnmarshalJsonStr(line, &t) != nil {
			continue
		}
		ok := true
		for _, field := range []*string{&t.Topic, &t.Scenario, &t.Persona} {
			*field = strings.Join(strings.Fields(*field), " ")
			count := utf8.RuneCountInString(*field)
			ok = ok && count >= 2 && count <= fillerTopicMaxRunes && !fillerContact(*field)
		}
		key := NormalizeFillerText(t.Topic)
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	return out
}

// FillerItemsPrompt asks a generator for one message per spec, all of one
// length bucket, as JSON Lines {"i": <spec number>, "u": "<message>"}.
// Parse the reply with ParseFillerLines.
func FillerItemsPrompt(specs []FillerSpec) string {
	length := FillerLengths[0]
	if len(specs) > 0 {
		if l, ok := FillerLengthByID(specs[0].Length); ok {
			length = l
		}
	}
	var b strings.Builder
	b.WriteString("I am preparing a varied set of realistic requests that ordinary people send to an AI assistant. ")
	b.WriteString("For each numbered specification below, write the one message the person would type to the assistant.\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Write only what the person types to the assistant, in the language and tone the specification names, as a real person would write it; nothing addressed to me.\n")
	fmt.Fprintf(&b, "- Every message is %d to %d characters long and self-contained: a message that asks to rewrite or polish a text contains that short text.\n", length.MinRunes, length.MaxRunes)
	b.WriteString("- \"answer: short\" means the message asks for a brief reply; \"answer: paragraph\" means it asks for a reply of about one paragraph.\n")
	b.WriteString("- Messages differ from each other in wording and structure; do not start them all the same way.\n")
	b.WriteString("- Never mention tests, datasets, specifications or that the message was written for someone else.\n")
	b.WriteString("- " + fillerHarmless + "\n")
	b.WriteString("Specifications:\n")
	for i, s := range specs {
		fmt.Fprintf(&b, "%d. language: %s; task: %s; tone: %s; answer: %s; topic: %s; situation: %s; person: %s\n", i+1,
			fillerLanguageName(s.Lang), fillerKindTexts[s.Kind], s.Register, s.Answer, s.Topic.Topic, s.Topic.Scenario, s.Topic.Persona)
	}
	fmt.Fprintf(&b, "Output exactly %d lines, one per specification in order, each one JSON object {\"i\": <specification number>, \"u\": \"<message>\"} with line breaks inside a message written as \\n, and no code fences or other text.", len(specs))
	return b.String()
}

// FillerLine is one parsed line of a FillerItemsPrompt reply: the 1-based
// spec number and the message.
type FillerLine struct {
	I int    `json:"i"`
	U string `json:"u"`
}

// ParseFillerLines extracts the complete JSON lines of a FillerItemsPrompt
// reply: a line that does not parse (a truncated last line included) is
// dropped, and so is a spec number seen before or outside 1..n. The result
// keeps reply order and is never nil; the caller validates the messages.
func ParseFillerLines(text string, n int) []FillerLine {
	out := []FillerLine{}
	seen := map[int]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var l FillerLine
		if common.UnmarshalJsonStr(line, &l) != nil || l.I < 1 || l.I > n || seen[l.I] {
			continue
		}
		seen[l.I] = true
		l.U = strings.TrimSpace(l.U)
		out = append(out, l)
	}
	return out
}

// Patterns of contact data a filler item must not hold.
var (
	fillerEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	fillerHandle = regexp.MustCompile(`(?:^|[^A-Za-z0-9._%+-])@[A-Za-z0-9_]{2,}`)
	fillerPhone  = regexp.MustCompile(`\+?\(?\d[\d ().-]{7,}\d`)
)

// fillerProbePhrases are the fixed instruction phrases of the KBF, FC and L1
// probe texts (lower case): a filler never carries one, so it never looks
// like a probe.
var fillerProbePhrases = func() []string {
	phrases := []string{
		strings.ToLower(kbfAnswerInstruction),
		"answer each question below",
		"one line per question",
		"output only its name",
		"output only the",
		"output the number only",
		"one word only",
		"output one word",
	}
	for _, s := range L1Strings {
		if text := strings.ToLower(strings.TrimSpace(s.Text)); utf8.RuneCountInString(text) >= 12 {
			phrases = append(phrases, text)
		}
	}
	return phrases
}()

// fillerContact reports whether text holds a link, an e-mail address, a
// handle or a phone number.
func fillerContact(text string) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "://") || strings.Contains(lower, "www.") || fillerEmail.MatchString(text) || fillerHandle.MatchString(text) {
		return true
	}
	for _, m := range fillerPhone.FindAllString(text, -1) {
		digits := 0
		for _, r := range m {
			if r >= '0' && r <= '9' {
				digits++
			}
		}
		if digits >= 9 {
			return true
		}
	}
	return false
}

// fillerScriptOf reports whether a letter is in the script of lang.
func fillerScriptOf(lang string, r rune) bool {
	switch lang {
	case "zh", "zh-TW":
		return unicode.Is(unicode.Han, r)
	case "ja":
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
	case "ko":
		return unicode.In(r, unicode.Hangul, unicode.Han)
	case "ru":
		return unicode.Is(unicode.Cyrillic, r)
	case "th":
		return unicode.Is(unicode.Thai, r)
	case "ar":
		return unicode.Is(unicode.Arabic, r)
	}
	return unicode.Is(unicode.Latin, r)
}

// Reasons ValidateFillerItem gives.
const (
	FillerInvalidLength   = "length"
	FillerInvalidControl  = "control"
	FillerInvalidContact  = "contact"
	FillerInvalidScript   = "script"
	FillerInvalidProbe    = "probe_phrase"
	FillerInvalidLanguage = "language"
)

// ValidateFillerItem checks one filler message of language lang and returns
// "" or the reason it is refused: outside 20 to 2000 runes, a control
// character other than a line break or tab, a link, an e-mail address, a
// phone number or a handle, less than 60 % of its letters in the script of
// lang, or a fixed instruction phrase of a probe.
func ValidateFillerItem(text, lang string) string {
	if !slices.Contains(FillerLanguages, lang) {
		return FillerInvalidLanguage
	}
	count := utf8.RuneCountInString(text)
	if !utf8.ValidString(text) || count < FillerMinRunes || count > FillerMaxRunes {
		return FillerInvalidLength
	}
	if strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return FillerInvalidControl
	}
	if fillerContact(text) {
		return FillerInvalidContact
	}
	letters, inScript := 0, 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		if fillerScriptOf(lang, r) {
			inScript++
		}
	}
	if letters == 0 || float64(inScript) < fillerScriptShare*float64(letters) {
		return FillerInvalidScript
	}
	lower := strings.ToLower(text)
	for _, phrase := range fillerProbePhrases {
		if strings.Contains(lower, phrase) {
			return FillerInvalidProbe
		}
	}
	return ""
}

// NormalizeFillerText is the form two items are compared in: NFKC, lower
// case, punctuation and symbols removed, white space collapsed to one
// space.
func NormalizeFillerText(text string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(norm.NFKC.String(text)) {
		switch {
		case unicode.IsSpace(r):
			space = b.Len() > 0
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
		default:
			if space {
				b.WriteByte(' ')
				space = false
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}

// fillerRand is the randomness FillerSurface draws from.
type fillerRand interface {
	Float64() float64
	IntN(n int) int
}

// FillerSurface applies the per-item surface changes, each drawn from r: the
// final punctuation dropped (0.2), the first letter lower-cased in Latin
// script (0.1), one pair of adjacent letters swapped (0.05) and a trailing
// line break added (0.1). The result may need validating again.
func FillerSurface(text, lang string, r fillerRand) string {
	runes := []rune(text)
	if r.Float64() < 0.2 && len(runes) > 1 && unicode.IsPunct(runes[len(runes)-1]) {
		runes = runes[:len(runes)-1]
	}
	if r.Float64() < 0.1 && len(runes) > 0 && unicode.Is(unicode.Latin, runes[0]) && fillerScriptOf(lang, runes[0]) {
		runes[0] = unicode.ToLower(runes[0])
	}
	if r.Float64() < 0.05 {
		var pairs []int
		for i := 0; i+1 < len(runes); i++ {
			if unicode.IsLetter(runes[i]) && unicode.IsLetter(runes[i+1]) && runes[i] != runes[i+1] {
				pairs = append(pairs, i)
			}
		}
		if len(pairs) > 0 {
			i := pairs[r.IntN(len(pairs))]
			runes[i], runes[i+1] = runes[i+1], runes[i]
		}
	}
	out := string(runes)
	if r.Float64() < 0.1 {
		out += "\n"
	}
	return out
}
