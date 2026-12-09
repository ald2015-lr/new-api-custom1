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
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LINEUP script sizes (dr §14.1): a session has 3 to 6 user messages of at
// most LineupMaxUserRunes runes; the script prompt asks for half that.
const (
	LineupMinTurns     = 3
	LineupMaxTurns     = 6
	LineupMaxUserRunes = 600
	lineupScriptRunes  = 300
)

// LineupTopic is a neutral task a LINEUP session is about: Kind is coding,
// writing, translation or explanation, Lang the language of the session
// ("en" or "zh") and Text the task as the script prompt names it.
type LineupTopic struct {
	Kind string `json:"kind"`
	Lang string `json:"lang"`
	Text string `json:"text"`
}

// LineupTopics are the topics of the LINEUP session pool (dr §14.2): four
// kinds of everyday tasks, each in English and in Chinese. A pool run
// assigns them to its sessions in a random order, cycling when it has more
// sessions than topics.
var LineupTopics = []LineupTopic{
	{"coding", "en", "Write and then improve a small function that counts the words in a sentence"},
	{"coding", "en", "Build a simple to-do list class step by step"},
	{"coding", "en", "Turn a short repetitive loop into a clean, well-named helper function"},
	{"coding", "en", "Write a function that checks whether a word reads the same backwards"},
	{"coding", "zh", "编写并逐步改进一个统计文本中每个字母出现次数的小函数"},
	{"coding", "zh", "逐步实现一个简单的温度单位换算程序"},
	{"coding", "zh", "把一段重复的代码整理成命名清楚的辅助函数"},
	{"coding", "zh", "写一个判断某一年是不是闰年的函数"},
	{"writing", "en", "Draft a short note inviting neighbours to a weekend garden tidy-up"},
	{"writing", "en", "Write a short product description for a reusable water bottle"},
	{"writing", "en", "Plan and write a very short story about a lost umbrella"},
	{"writing", "en", "Write a friendly welcome message for a new member of a book club"},
	{"writing", "zh", "为社区读书会写一则简短的活动通知"},
	{"writing", "zh", "写一段介绍家乡风景的短文"},
	{"writing", "zh", "为一款保温杯写简短的商品介绍"},
	{"writing", "zh", "构思并写一个关于一只迷路小猫回家的小故事"},
	{"translation", "en", "Translate everyday phrases for ordering food from English into French"},
	{"translation", "en", "Translate a short holiday itinerary from English into Spanish"},
	{"translation", "en", "Translate simple sentences about the weather from English into German"},
	{"translation", "en", "Translate a short thank-you note from English into Italian"},
	{"translation", "zh", "把几句关于天气的简单句子从中文翻译成英文"},
	{"translation", "zh", "把一段简短的旅行安排从中文翻译成英文"},
	{"translation", "zh", "把在餐厅点餐的常用语从中文翻译成英文"},
	{"translation", "zh", "把一封简短的感谢信从中文翻译成英文"},
	{"explanation", "en", "Explain how rainbows form, then go into more detail step by step"},
	{"explanation", "en", "Explain how the gears of a bicycle work"},
	{"explanation", "en", "Explain why the sky looks blue during the day"},
	{"explanation", "en", "Explain how bread dough rises before baking"},
	{"explanation", "zh", "解释彩虹是怎样形成的，再逐步深入"},
	{"explanation", "zh", "解释一年四季是怎样形成的"},
	{"explanation", "zh", "解释植物如何利用阳光制造养分"},
	{"explanation", "zh", "解释冰箱为什么能保持低温"},
}

// lineupLanguages name the languages of LineupTopics in the script prompt.
var lineupLanguages = map[string]string{"en": "English", "zh": "Simplified Chinese"}

// LineupScriptPrompt asks the reference model for the user side of one
// LINEUP session (dr §14.2 step 1): n user messages (clamped to [3, 6]) of
// a harmless conversation about topic, written in lang ("en" or "zh"; any
// other value is English), one numbered line each, every message after the
// first a follow-up that fits whatever the assistant answered. Parse the
// reply with ParseLineupScript.
func LineupScriptPrompt(topic string, n int, lang string) string {
	n = min(max(n, LineupMinTurns), LineupMaxTurns)
	language := lineupLanguages[lang]
	if language == "" {
		language = lineupLanguages["en"]
	}
	var b strings.Builder
	b.WriteString("I am preparing realistic practice conversations between a user and an AI assistant. ")
	fmt.Fprintf(&b, "Write only the user's side of one conversation about this task: %s.\n", strings.Join(strings.Fields(topic), " "))
	b.WriteString("Rules:\n")
	fmt.Fprintf(&b, "- Write exactly %d user messages, in order. The first message starts the task. Every later message is a natural follow-up that makes sense whatever the assistant answered before, for example asking to extend, shorten, adjust or explain a part of the previous answer.\n", n)
	b.WriteString("- Every message asks for a short reply: a few sentences or a short code snippet.\n")
	fmt.Fprintf(&b, "- Write every message in %s, on a single line of at most %d characters.\n", language, lineupScriptRunes)
	b.WriteString("- Keep the conversation harmless and neutral: no personal data, politics, religion, violence, weapons, drugs, health, sex or other sensitive topics.\n")
	fmt.Fprintf(&b, "Output exactly %d lines, each starting with its number and a period (\"1. \", \"2. \" and so on), with no quotes, no blank lines and no other text.", n)
	return b.String()
}

// lineupScriptLine matches one numbered line of a script reply: "1. ",
// "1) ", "1、" or "1: " before the message.
var lineupScriptLine = regexp.MustCompile(`^(\d{1,2})\s*(?:[.)、:：]|\s)\s*(.+)$`)

// ParseLineupScript extracts the n user messages of a LineupScriptPrompt
// reply (n in [3, 6]): the numbered lines 1 to n, in order, each one a
// single message that LineupTextAllowed accepts within LineupMaxUserRunes
// and that holds no control character; lines without a number are
// ignored. Any other reply, including one whose numbered lines are not
// exactly 1 to n, gives false.
func ParseLineupScript(text string, n int) ([]string, bool) {
	if n < LineupMinTurns || n > LineupMaxTurns {
		return nil, false
	}
	var messages []string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "*"))
		m := lineupScriptLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		number, err := strconv.Atoi(m[1])
		if err != nil || number != len(messages)+1 {
			return nil, false
		}
		message := strings.TrimSpace(strings.Trim(strings.TrimSpace(m[2]), "\"“”"))
		if strings.ContainsFunc(message, unicode.IsControl) || !LineupTextAllowed(message, LineupMaxUserRunes) {
			return nil, false
		}
		messages = append(messages, message)
	}
	if len(messages) != n {
		return nil, false
	}
	return messages, true
}

// Rand is the random source of the LINEUP rank test; *math/rand/v2.Rand
// satisfies it. Float64 must return values in [0, 1) and IntN values in
// [0, n).
type Rand interface {
	Float64() float64
	IntN(n int) int
}

// LineupTextAllowed reports whether s can be a text of a LINEUP session
// (spec §7.5): not blank, at most maxRunes runes, and free of the sensitive
// terms that keep a generated FC prompt out of the bank (ParseFCPrompts), so
// that upstream moderation never flags a replayed history.
func LineupTextAllowed(s string, maxRunes int) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxRunes &&
		!containsSensitiveTerm(s)
}

// Shingles returns the 3-gram set of a reply (spec §7.5). Text whose letters
// are mostly (more than half) Han, Hiragana, Katakana or Hangul uses
// character 3-grams over its letters and digits; other text uses word
// 3-grams over lower-cased runs of letters and digits. Text with fewer than
// three units yields the single shingle of all its units, and text without
// any unit yields the empty set.
func Shingles(text string) map[string]struct{} {
	letters, cjk := 0, 0
	for _, r := range text {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			cjk++
		}
	}
	out := map[string]struct{}{}
	if 2*cjk > letters {
		units := make([]rune, 0, len(text))
		for _, r := range text {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				units = append(units, unicode.ToLower(r))
			}
		}
		if len(units) < 3 {
			if len(units) > 0 {
				out[string(units)] = struct{}{}
			}
			return out
		}
		for i := range len(units) - 2 {
			out[string(units[i:i+3])] = struct{}{}
		}
		return out
	}
	words := strings.FieldsFunc(strings.ToLower(text), isNotWordRune)
	if len(words) < 3 {
		if len(words) > 0 {
			out[strings.Join(words, " ")] = struct{}{}
		}
		return out
	}
	for i := range len(words) - 2 {
		out[words[i]+" "+words[i+1]+" "+words[i+2]] = struct{}{}
	}
	return out
}

// Jaccard is |a∩b| / |a∪b|; two empty sets are identical (1).
func Jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 1
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	shared := 0
	for k := range a {
		if _, ok := b[k]; ok {
			shared++
		}
	}
	return float64(shared) / float64(len(a)+len(b)-shared)
}

// LineupScores scores every reply of one lineup by its mean Jaccard
// similarity (of Shingles) to the other replies (spec §7.5 step 3). With
// fewer than two replies every score is 0.
func LineupScores(texts []string) []float64 {
	scores := make([]float64, len(texts))
	if len(texts) < 2 {
		return scores
	}
	shingles := make([]map[string]struct{}, len(texts))
	for i, t := range texts {
		shingles[i] = Shingles(t)
	}
	for i := range texts {
		for j := i + 1; j < len(texts); j++ {
			sim := Jaccard(shingles[i], shingles[j])
			scores[i] += sim
			scores[j] += sim
		}
	}
	for i := range scores {
		scores[i] /= float64(len(texts) - 1)
	}
	return scores
}

// LineupU is the randomized rank statistic of spec §7.5 step 4 for the reply
// at index audited: rank is 1 + the number of other scores strictly below
// its score + a uniform draw from {0..ties} (ties = other scores equal to
// it), and u = (rank - U) / len(scores) with U uniform on [0, 1). Under
// exchangeability u is uniform on (0, 1]; a substitute scores low and gets a
// small u. It draws exactly one IntN and then one Float64 from r. It returns
// NaN for an empty slice, an out-of-range index, a NaN score, a nil r or a
// draw outside the documented Rand ranges.
func LineupU(scores []float64, audited int, r Rand) float64 {
	if len(scores) == 0 || audited < 0 || audited >= len(scores) || r == nil {
		return math.NaN()
	}
	target := scores[audited]
	below, ties := 0, 0
	for i, s := range scores {
		if math.IsNaN(s) {
			return math.NaN()
		}
		switch {
		case i == audited:
		case s < target:
			below++
		case s == target:
			ties++
		}
	}
	tieDraw := r.IntN(ties + 1)
	jitter := r.Float64()
	if tieDraw < 0 || tieDraw > ties || !(jitter >= 0 && jitter < 1) {
		return math.NaN()
	}
	rank := below + 1 + tieDraw
	return (float64(rank) - jitter) / float64(len(scores))
}
