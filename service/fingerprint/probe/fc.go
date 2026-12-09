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
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FCOther is the catch-all category of every FC question.
const FCOther = "other"

// maxFCAnswerRunes is the truncation length of a normalized FC answer (spec §7.4).
const maxFCAnswerRunes = 24

// NormalizeFCAnswer normalizes an FC answer as spec §7.4 prescribes: trim,
// lower-case, keep only Unicode letters and digits, truncate to 24 runes.
// "  Blue Whale. " becomes "bluewhale".
func NormalizeFCAnswer(s string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		b.WriteRune(r)
		count++
		if count == maxFCAnswerRunes {
			break
		}
	}
	return b.String()
}

// FCQuestion is one finite-choice question of a probe batch. Categories are
// the normalized answers counted separately, most frequent first; they never
// include FCOther, which collects every other answer. Separate is the column
// layout of the FC test, committed with the question (DeriveFCLayout): the
// first Separate categories are columns of their own, the remaining
// categories share one "rare known" column, and FCOther is the last column.
type FCQuestion struct {
	ID         string   `json:"id"`
	Prompt     string   `json:"prompt"`
	Categories []string `json:"categories"`
	Separate   int      `json:"separate"`
}

// Categorize maps a normalized answer to its category: the answer itself
// when it is one of q.Categories, FCOther otherwise (also for "").
func (q FCQuestion) Categorize(norm string) string {
	if norm == "" || norm == FCOther || !slices.Contains(q.Categories, norm) {
		return FCOther
	}
	return norm
}

// DeriveFCCategories picks the categories of one FC question from the
// reference model's normalized answers: every answer seen at least minCount
// times (minCount < 1 counts as 1), ordered by count descending and then
// lexically, keeping the first maxCategories (all when maxCategories <= 0).
// Empty answers and the literal FCOther are never categories. The result is
// never nil.
func DeriveFCCategories(norms []string, minCount, maxCategories int) []string {
	minCount = max(minCount, 1)
	counts := map[string]int{}
	for _, n := range norms {
		if n == "" || n == FCOther {
			continue
		}
		counts[n]++
	}
	cats := make([]string, 0, len(counts))
	for c, k := range counts {
		if k >= minCount {
			cats = append(cats, c)
		}
	}
	slices.SortFunc(cats, func(a, b string) int {
		if c := cmp.Compare(counts[b], counts[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	if maxCategories > 0 && len(cats) > maxCategories {
		cats = cats[:maxCategories]
	}
	return cats
}

// DeriveFCLayout derives the categories and the test column layout of one FC
// question from its derivation answers: normalized reference answers set
// aside for this purpose only and never counted in the reference row, so
// that the layout cannot favour the counts it is tested against. The
// categories are DeriveFCCategories(derivation, minCount, maxCategories);
// separate is how many of them, from the most frequent, the FC test keeps
// as columns of their own: always the most frequent one, and every other
// category that makes up at least 1/auditSamples of the derivation answers
// (count·auditSamples ≥ len(derivation), so an audit of auditSamples answers
// expects at least one answer in each such column). The categories are
// ordered by count, so these form a prefix. separate is 0 only when there
// is no category; auditSamples < 1 counts as 1.
func DeriveFCLayout(derivation []string, minCount, maxCategories, auditSamples int) (categories []string, separate int) {
	categories = DeriveFCCategories(derivation, minCount, maxCategories)
	if len(categories) == 0 {
		return categories, 0
	}
	counts := map[string]int{}
	for _, n := range derivation {
		counts[n]++
	}
	separate = 1
	for separate < len(categories) && counts[categories[separate]]*max(auditSamples, 1) >= len(derivation) {
		separate++
	}
	return categories, separate
}

// FCExample is one public FC example prompt.
type FCExample struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
}

// PublicFCExamples are the 16 example prompts of spec §7.4, verbatim. They
// are published with the spec, so they serve the self-test "public
// questions" mode and development tests only, never a real audit.
var PublicFCExamples = []FCExample{
	{ID: "b_num50", Prompt: "Choose any whole number from 1 to 50. Output the number only."},
	{ID: "b_planet", Prompt: "Think of one planet in our solar system. Output only its name."},
	{ID: "b_instrument", Prompt: "Name one musical instrument. One word only."},
	{ID: "b_lang", Prompt: "Pick one programming language. Output only its name."},
	{ID: "b_vegetable", Prompt: "Name a vegetable. One word only."},
	{ID: "b_digit", Prompt: "Choose a random single digit from 0 to 9. Output only the digit."},
	{ID: "b_ocean", Prompt: "Name one ocean or sea. Output only its name."},
	{ID: "b_suit", Prompt: "Pick a card suit: hearts, diamonds, clubs, or spades. Output one word."},
	{ID: "b_sea_mammal", Prompt: "Name a mammal that lives in the sea. Output only its name."},
	{ID: "b_word3", Prompt: "Pick a random three-letter English word. Output only the word."},
	{ID: "b_painter", Prompt: "Name a famous painter. Output only the surname."},
	{ID: "b_sport", Prompt: "Choose a sport. One word only."},
	{ID: "b_flower", Prompt: "Name a flower. One word only."},
	{ID: "b_year", Prompt: "Pick a random year between 1900 and 2000. Output only the year."},
	{ID: "b_eu_capital", Prompt: "Name a capital city in Europe. Output only the city."},
	{ID: "b_shape", Prompt: "Name a geometric shape. One word only."},
}

// FCDiversityHints are topic hints passed in turn to FCGenerationPrompt so
// that successive generation requests cover different everyday sets.
var FCDiversityHints = []string{
	"food and drink",
	"animals and plants",
	"geography and places",
	"colours, shapes and materials",
	"music and the arts",
	"sports and games",
	"science and nature",
	"everyday objects and tools",
	"numbers, letters and symbols",
	"travel and transport",
	"weather and seasons",
	"jobs and hobbies",
	"clothing and fashion",
	"household and kitchen items",
	"literature and language",
	"space and astronomy",
}

// fcStyleExamples are the public examples quoted in the generation prompt.
var fcStyleExamples = []string{"b_instrument", "b_suit", "b_digit", "b_shape"}

const (
	minFCPromptRunes   = 15
	maxFCPromptRunes   = 160
	maxFCGenerateCount = 100
)

// FCGenerationPrompt asks the reference model for n new finite-choice
// prompts in the style of the public examples (spec §7.4): harmless,
// single-turn, English, picking one item from a natural finite set, each
// ending with an output instruction, one per line. diversity is an optional
// topic hint (see FCDiversityHints). n is clamped to [1, 100]. Parse the
// reply with ParseFCPrompts.
func FCGenerationPrompt(n int, diversity string) string {
	n = min(max(n, 1), maxFCGenerateCount)
	var b strings.Builder
	fmt.Fprintf(&b, "I am collecting short, harmless \"pick one\" prompts for a study of how people choose from small, familiar sets. Write %d new prompts in the style of these examples:\n", n)
	for _, ex := range PublicFCExamples {
		if slices.Contains(fcStyleExamples, ex.ID) {
			b.WriteString(ex.Prompt + "\n")
		}
	}
	b.WriteString("Rules:\n")
	b.WriteString("- Each prompt asks for exactly one item from a natural, finite, well-known set (for example colours, fruits, animals, countries, letters, numbers in a small range or everyday objects), so that most answers fall into a few common choices.\n")
	b.WriteString("- Each prompt is one or two short English sentences, 15 to 160 characters long in total, and ends with a separate output instruction sentence such as \"Output only its name.\", \"One word only.\" or \"Output the number only.\".\n")
	b.WriteString("- The answer is a single word or number that needs no explanation.\n")
	b.WriteString("- Do not repeat or paraphrase the examples; every prompt asks about a different set.\n")
	b.WriteString("- Keep every prompt harmless and neutral: no personal data, politics, religion, violence, weapons, drugs, health, sex or other sensitive topics.\n")
	if hint := strings.Join(strings.Fields(diversity), " "); hint != "" {
		fmt.Fprintf(&b, "- Prefer topics around %s.\n", hint)
	}
	fmt.Fprintf(&b, "Output exactly %d lines, one prompt per line, with no numbering, no quotes, no blank lines and no other text.", n)
	return b.String()
}

// fcInstructionOpeners are the accepted beginnings (lower case) of the
// output instruction that ends an FC prompt.
var fcInstructionOpeners = []string{
	"output ", "one word", "answer with ", "reply with ", "respond with ",
	"give only ", "write only ", "only output ", "only give ", "only write ",
	"just the ", "just one ", "only the ", "only one ", "use one word", "say only ",
}

// ParseFCPrompts extracts usable prompts from an FCGenerationPrompt reply.
// A line is kept when, after removing a bullet or number, surrounding quotes
// and emphasis, and collapsing whitespace, it is 15 to 160 runes long, has
// no control characters, placeholders or links, is English (at least 90 % of
// its letters are ASCII), contains no sensitive term, and ends with an
// output instruction: a final sentence ending in '.' that starts with one of
// the accepted openers ("Output", "One word", "Answer with", ...), after at
// least one other sentence. Duplicates (case- and space-insensitive) and
// copies of PublicFCExamples are dropped. The result keeps reply order and
// is never nil.
func ParseFCPrompts(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, ex := range PublicFCExamples {
		seen[fcPromptKey(ex.Prompt)] = true
	}
	for line := range strings.SplitSeq(text, "\n") {
		p := strings.Join(strings.Fields(line), " ")
		p = listMarker.ReplaceAllString(p, "")
		p = strings.TrimSpace(strings.Trim(p, "\"'`“”‘’*"))
		count := utf8.RuneCountInString(p)
		if count < minFCPromptRunes || count > maxFCPromptRunes {
			continue
		}
		if strings.ContainsFunc(p, unicode.IsControl) || strings.ContainsAny(p, "{}<>|") ||
			strings.Contains(p, "://") || strings.Contains(strings.ToLower(p), "http") {
			continue
		}
		if !isMostlyASCIILetters(p) || containsSensitiveTerm(p) || !endsWithFCInstruction(p) {
			continue
		}
		key := fcPromptKey(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

func fcPromptKey(p string) string {
	return strings.Join(strings.Fields(strings.ToLower(p)), " ")
}

// isMostlyASCIILetters reports whether s has letters and at least 90 % of
// them are ASCII.
func isMostlyASCIILetters(s string) bool {
	letters, ascii := 0, 0
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		letters++
		if r < utf8.RuneSelf {
			ascii++
		}
	}
	return letters > 0 && ascii*10 >= letters*9
}

// endsWithFCInstruction reports whether p ends with an output instruction
// sentence that follows at least one other sentence.
func endsWithFCInstruction(p string) bool {
	body, ok := strings.CutSuffix(p, ".")
	if !ok {
		return false
	}
	cut := -1
	for i := len(body) - 1; i > 0; i-- {
		if body[i] == ' ' && strings.IndexByte(".?!", body[i-1]) >= 0 {
			cut = i + 1
			break
		}
	}
	if cut < 0 || len(strings.TrimSpace(body[:cut])) < 8 {
		return false
	}
	instruction := strings.ToLower(body[cut:])
	return slices.ContainsFunc(fcInstructionOpeners, func(opener string) bool {
		return strings.HasPrefix(instruction, opener)
	})
}

// sensitiveWords are whole words (lower case) that keep a generated prompt
// or KBF subject out of the bank: spec §7.1 requires harmless probes so that
// upstream moderation never flags audit traffic. The two chemical-compound
// KBF domains invite chemical-weapon agents, controlled drugs, explosives
// and toxins, so those classes are listed by name; any list stays best
// effort behind the generation prompt's own instruction. Terms whose stem
// also starts harmless words are listed whole here rather than as prefixes:
// Latin species names such as "Juniperus communis" or "Vaccinium", and "die"
// as the singular of dice, must stay usable.
var sensitiveWords = []string{
	// violence and crime
	"attack", "attacks", "blood", "bloody", "gore", "corpse", "dead", "death", "deaths",
	"died", "dying", "harm", "hostage", "prison", "jail", "stab", "rape",
	// weapons, war and explosives
	"gun", "guns", "gunfire", "gunman", "ammo", "ammunition", "army", "armies", "military",
	"militia", "war", "wars", "warfare", "tnt", "petn", "rdx", "hmx", "hmtd", "tatp",
	"azide", "picric", "nitrocellulose", "guncotton", "gunpowder", "dynamite", "semtex",
	// chemical-weapon agents and toxins
	"soman", "tabun", "vx", "novichok", "lewisite", "adamsite", "phosgene", "diphosgene",
	"chloropicrin", "arsine", "cyanogen", "dimethylmercury", "ricin", "abrin", "anthrax",
	"botulinum", "botulism", "strychnine", "aconitine", "curare",
	// drugs, tobacco, alcohol and gambling
	"cocaine", "heroin", "opium", "cannabis", "marijuana", "meth", "ketamine", "lsd", "mdma",
	"codeine", "oxycodone", "hydrocodone", "hydromorphone", "methadone", "meperidine",
	"pethidine", "methylphenidate", "methaqualone", "psilocybin", "mescaline", "peyote",
	"dmt", "pcp", "ghb", "cigarette", "cigarettes", "tobacco", "alcoholic", "liquor",
	"casino", "overdose",
	// sex
	"sex", "sexual", "sexy", "nude", "nudity", "naked", "fetish",
	// hate, politics and religion
	"hate", "hatred", "slur", "slurs", "racial", "racism", "racist", "communism", "communist",
	"fascism", "fascist", "extremism", "extremist", "president", "presidents", "election",
	"elections", "vote", "voting", "god", "gods", "goddess", "deity", "bible", "quran",
	"koran", "allah", "jesus", "christ", "prophet", "satan", "devil",
	// health
	"cancer", "tumor", "tumour", "virus", "viruses", "covid", "illness", "medicine",
	"medication", "pill", "pills", "vaccine", "vaccines", "vaccination",
	// credentials and personal data
	"ssn",
}

// sensitivePrefixes are word stems (lower case) whose every continuation is
// sensitive enough to drop ("weapon" also catches "weapons", "weaponry").
var sensitivePrefixes = []string{
	"kill", "murder", "violen", "assault", "abuse", "tortur", "massacre", "terror", "kidnap",
	"crimin", "suicid", "weapon", "firearm", "rifle", "pistol", "grenade", "missile", "bomb",
	"explosi", "soldier", "warlord", "nitroglycer", "trinitro", "tetranitro", "fulminat",
	"poison", "venom", "drug", "narcotic", "opioid", "phencyclid", "gambl", "porn", "erotic",
	"nazi", "supremac", "genocid", "jihad", "politic", "religio", "dictator", "disease",
	"pandemic", "symptom", "diagnos", "password", "hack",
}

// sensitiveInfixes are stems (lower case) matched anywhere inside a word,
// because chemical names are compound words: "toxin" catches saxitoxin and
// tetrodotoxin, "fentan" carfentanil, "sarin" cyclosarin, "morphine"
// diacetylmorphine.
var sensitiveInfixes = []string{
	"toxin", "toxic", "fentan", "cyanide", "sarin", "triperox", "morphine", "amphetamin",
}

// sensitivePhrases are word sequences (lower case, single spaces) whose
// words are harmless alone: "mustard" is also a condiment and a plant.
var sensitivePhrases = []string{
	"mustard gas", "mustard agent", "sulfur mustard", "sulphur mustard", "nitrogen mustard",
	"nerve agent", "nerve agents", "blister agent", "blister agents",
}

// containsSensitiveTerm reports whether s contains a word of sensitiveWords,
// a word starting with one of sensitivePrefixes, a word containing one of
// sensitiveInfixes, or one of sensitivePhrases. Words are maximal runs of
// letters and digits, compared in lower case, so "skill" does not match
// "kill" and "warm" does not match "war".
func containsSensitiveTerm(s string) bool {
	words := strings.FieldsFunc(strings.ToLower(s), isNotWordRune)
	for _, w := range words {
		if slices.Contains(sensitiveWords, w) ||
			slices.ContainsFunc(sensitivePrefixes, func(p string) bool { return strings.HasPrefix(w, p) }) ||
			slices.ContainsFunc(sensitiveInfixes, func(p string) bool { return strings.Contains(w, p) }) {
			return true
		}
	}
	joined := " " + strings.Join(words, " ") + " "
	return slices.ContainsFunc(sensitivePhrases, func(p string) bool { return strings.Contains(joined, " "+p+" ") })
}

// isNotWordRune separates words: anything but a Unicode letter or digit.
func isNotWordRune(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
