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
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MatchKind names how two numeric KBF answers are compared.
type MatchKind string

const (
	// MatchExact requires equal values (counts, years, registry numbers).
	MatchExact MatchKind = "exact"
	// MatchAbs allows an absolute difference of at most Tol (temperatures, heights).
	MatchAbs MatchKind = "abs"
	// MatchRel allows a difference of at most Tol times the larger magnitude.
	MatchRel MatchKind = "rel"
)

// MatchRule is the pre-registered rule deciding whether two valid answers to
// one KBF question agree. MinSigDigits is a validity rule, not a match rule:
// ParseNumericAnswer rejects answers with fewer significant digits.
type MatchRule struct {
	Kind         MatchKind `json:"kind"`
	Tol          float64   `json:"tol,omitempty"`
	MinSigDigits int       `json:"min_sig_digits,omitempty"`
}

// Match reports whether a and b agree under the rule:
//
//	exact: a == b
//	abs:   |a-b| <= Tol + 1e-9
//	rel:   |a-b| <= Tol * max(|a|,|b|) * (1 + 1e-9)
//
// The tiny slack absorbs binary rounding of decimal inputs (for example
// 322.5-321.4 is not exactly 1.1). NaN or infinite inputs and unknown kinds
// never match.
func (r MatchRule) Match(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return false
	}
	switch r.Kind {
	case MatchExact:
		return a == b
	case MatchAbs:
		return math.Abs(a-b) <= r.Tol+1e-9
	case MatchRel:
		return math.Abs(a-b) <= r.Tol*max(math.Abs(a), math.Abs(b))*(1+1e-9)
	}
	return false
}

// KBFDomain is one field of obscure numeric knowledge (spec §7.3) with its
// pre-registered answer rules. Everything is English: Question is the
// fill-in question with the subject placeholder {X}; the Generation* fields
// and the hints feed KBFGenerationPrompt.
type KBFDomain struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Unit is the unit every answer is given in ("°C", "m", "km", "s"), or ""
	// for counts, years and values whose unit is part of the subject text.
	Unit string    `json:"unit"`
	Rule MatchRule `json:"rule"`
	// Min and Max bound a plausible answer (inclusive); answers outside are
	// invalid. Both must be set: the zero domain admits only 0.
	Min     float64 `json:"min"`
	Max     float64 `json:"max"`
	Integer bool    `json:"integer"`
	// Question is the question with the subject placeholder {X}.
	Question string `json:"question"`
	// GenerationSubject is the plural noun phrase of the entries to generate.
	GenerationSubject string `json:"generation_subject"`
	// NameHint says how to write an entry's name so that it fits {X}.
	NameHint string `json:"name_hint"`
	// ValueHint says which value to give, in which unit and form.
	ValueHint      string `json:"value_hint"`
	DefaultEnabled bool   `json:"default_enabled"`
}

// KBFSubjectPlaceholder is the subject placeholder in KBFDomain.Question.
const KBFSubjectPlaceholder = "{X}"

// kbfAnswerInstruction closes every single-question KBF prompt.
const kbfAnswerInstruction = "Answer with the number only."

// KBFDomainByID returns the domain with the given id from KBFDomains.
func KBFDomainByID(id string) (KBFDomain, bool) {
	for _, d := range KBFDomains {
		if d.ID == id {
			return d, true
		}
	}
	return KBFDomain{}, false
}

// KBFItem is one accepted KBF question with the reference model's stable answer.
type KBFItem struct {
	ID      string  `json:"id"`       // stable random id (hex 16), assigned by the bank
	Domain  string  `json:"domain"`   // KBFDomain.ID
	Subject string  `json:"subject"`  // the {X} of the domain question
	Ref     float64 `json:"ref"`      // reference answer
	RefText string  `json:"ref_text"` // ParsedNumber.Norm of the reference answer
}

// KBFQuestionText is the domain question for subject, without the answer
// instruction. Whitespace runs in subject collapse to one space so a subject
// can never add lines to a prompt.
func KBFQuestionText(d KBFDomain, subject string) string {
	subject = strings.Join(strings.Fields(subject), " ")
	return strings.Replace(d.Question, KBFSubjectPlaceholder, subject, 1)
}

// RenderKBFQuestion is the single-question prompt: the domain question
// followed by " Answer with the number only.".
func RenderKBFQuestion(d KBFDomain, subject string) string {
	return KBFPrompt(KBFQuestionText(d, subject))
}

// KBFPrompt is the single-question prompt of a question text from
// KBFQuestionText (a bank item's committed question): the question followed
// by " Answer with the number only.". Registration and audits send their
// single questions through it, so both send identical text.
func KBFPrompt(question string) string {
	return question + " " + kbfAnswerInstruction
}

// RenderKBFMulti renders several questions into one prompt whose expected
// answer is one "<n>. <number>" line per question (parse it with
// ParseKBFMulti). qs are question texts from KBFQuestionText; a trailing
// answer instruction from RenderKBFQuestion is dropped. Phase-0 report §7
// found multi-question requests easy to recognize, so the default is one
// question per request (RenderKBFQuestion).
func RenderKBFMulti(qs []string) string {
	var b strings.Builder
	b.WriteString(`Answer each question below. Reply with exactly one line per question, in the form "<question number>. <answer>", where each answer is the number only, with no units, words or explanation.`)
	b.WriteString("\n")
	for i, q := range qs {
		q = strings.TrimSuffix(strings.Join(strings.Fields(q), " "), " "+kbfAnswerInstruction)
		fmt.Fprintf(&b, "\n%d. %s", i+1, q)
	}
	return b.String()
}

// Reasons recorded in ParsedNumber.Reason when Valid is false.
const (
	ReasonEmpty      = "empty"       // nothing but whitespace
	ReasonTooLong    = "too_long"    // longer than maxNumericAnswerRunes
	ReasonFormat     = "format"      // anything that is not exactly one plain number
	ReasonRange      = "range"       // outside [Min, Max] of the domain, or not representable
	ReasonNotInteger = "not_integer" // fractional value in an integer domain
	ReasonSigDigits  = "sig_digits"  // fewer significant digits than Rule.MinSigDigits
	ReasonMissing    = "missing"     // ParseKBFMulti: no line for this question
	ReasonDuplicate  = "duplicate"   // ParseKBFMulti: several lines for this question
)

// maxNumericAnswerRunes bounds a numeric answer. The longest legitimate form,
// a constant with a dozen digits in "×10^" notation, needs about 30 runes.
const maxNumericAnswerRunes = 64

// maxNormLen is the length bound of ParsedNumber.Norm (fp_probe_results.answer_norm).
const maxNormLen = 32

// ParsedNumber is the outcome of strict numeric answer parsing. Value, Norm
// and SigDigits are filled whenever the text is a well-formed number, also
// when a domain rule (range, integer, significant digits) makes it invalid;
// only Valid answers may be scored.
type ParsedNumber struct {
	Value     float64 `json:"value"`
	Norm      string  `json:"norm,omitempty"`
	SigDigits int     `json:"sig_digits,omitempty"`
	Valid     bool    `json:"valid"`
	Reason    string  `json:"reason,omitempty"`
}

// ParseNumericAnswer parses a KBF answer strictly. The accepted grammar, after
// trimming surrounding whitespace and removing one trailing '.', is exactly one
// number:
//
//	[sign] mantissa [exponent]
//	sign      '+', '-' or U+2212 MINUS SIGN
//	mantissa  digits ['.' digits] | '.' digits
//	          the integer digits may be grouped by thousands with ',' or a
//	          space (U+0020, U+00A0, U+2009 or U+202F): one separator kind,
//	          a first group of 1-3 digits not starting with 0, then groups of
//	          exactly 3 digits; the fraction digits may be grouped with a
//	          space as printed constant tables do ("6.626 070 15"): the same
//	          separator as the integer digits, groups of exactly 3 digits
//	          from the decimal point, the last group 1-4 digits
//	exponent  ('e'|'E') [sign] 1-4 digits
//	          | [spaces] ('×'|'x'|'X'|'*'|'·'|'⋅') [spaces] "10" ('^' [sign] digits
//	          | '^(' [sign] digits ')' | superscript sign and digits)
//
// Only ASCII digits count. Anything else makes the answer invalid with
// ReasonFormat: units ("300 m"), words ("approximately 300", "Answer: 42"),
// several numbers ("12 or 13", "12-13"), approximation signs ("~300"),
// markdown, quotes and self-corrections ("1 (wait, see below)"); phase-0
// report §6.4 requires such answers to be invalid rather than guessed. The
// domain then decides validity: Integer (ReasonNotInteger for a fractional
// value; "46.0" and "4.6e1" are integers), [Min, Max] (ReasonRange, also for
// float64 overflow and for a non-zero value that underflows to zero) and
// Rule.MinSigDigits (ReasonSigDigits). Significant digits are the mantissa
// digits without leading zeros (trailing zeros count; at least 1). Norm is
// the shortest decimal that round-trips the value, in fixed notation when
// that fits in 32 characters and in Go 'g' notation otherwise; negative zero
// becomes "0".
func ParseNumericAnswer(text string, d KBFDomain) ParsedNumber {
	s := strings.TrimSpace(text)
	if s == "" {
		return ParsedNumber{Reason: ReasonEmpty}
	}
	if utf8.RuneCountInString(s) > maxNumericAnswerRunes {
		return ParsedNumber{Reason: ReasonTooLong}
	}
	s = strings.TrimSuffix(s, ".")
	lexed, ok := lexNumber(s)
	if !ok {
		return ParsedNumber{Reason: ReasonFormat}
	}
	v, err := strconv.ParseFloat(lexed.literal(), 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return ParsedNumber{Reason: ReasonRange}
		}
		return ParsedNumber{Reason: ReasonFormat}
	}
	if v == 0 {
		if strings.Trim(lexed.intPart+lexed.fracPart, "0") != "" {
			return ParsedNumber{Reason: ReasonRange} // underflow: "1e-400" is not 0
		}
		v = 0 // drop the sign of negative zero
	}
	p := ParsedNumber{Value: v, Norm: normNumber(v), SigDigits: lexed.sigDigits()}
	switch {
	case d.Integer && v != math.Trunc(v):
		p.Reason = ReasonNotInteger
	case v < d.Min || v > d.Max:
		p.Reason = ReasonRange
	case d.Rule.MinSigDigits > 0 && p.SigDigits < d.Rule.MinSigDigits:
		p.Reason = ReasonSigDigits
	default:
		p.Valid = true
	}
	return p
}

// normNumber renders v as the canonical answer text (at most maxNormLen bytes).
func normNumber(v float64) string {
	if s := strconv.FormatFloat(v, 'f', -1, 64); len(s) <= maxNormLen {
		return s
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// lexedNumber is a syntactically valid number split into ASCII parts.
type lexedNumber struct {
	negative bool
	intPart  string // digits, separators removed; may be empty when fracPart is not
	fracPart string
	exponent string // optional '-' then digits; empty when there is no exponent
}

func (n lexedNumber) literal() string {
	var b strings.Builder
	if n.negative {
		b.WriteByte('-')
	}
	if n.intPart == "" {
		b.WriteByte('0')
	}
	b.WriteString(n.intPart)
	if n.fracPart != "" {
		b.WriteByte('.')
		b.WriteString(n.fracPart)
	}
	if n.exponent != "" {
		b.WriteByte('e')
		b.WriteString(n.exponent)
	}
	return b.String()
}

func (n lexedNumber) sigDigits() int {
	return max(len(strings.TrimLeft(n.intPart+n.fracPart, "0")), 1)
}

const maxExponentDigits = 4

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

// skipDigits returns the index of the first non-ASCII-digit rune at or after j.
func skipDigits(rs []rune, j int) int {
	for j < len(rs) && isASCIIDigit(rs[j]) {
		j++
	}
	return j
}

func isMinusSign(r rune) bool { return r == '-' || r == '\u2212' }

func isGroupSpace(r rune) bool {
	return r == ' ' || r == '\u00A0' || r == '\u2009' || r == '\u202F'
}

func isTimesSign(r rune) bool {
	switch r {
	case '×', 'x', 'X', '*', '·', '⋅':
		return true
	}
	return false
}

// superscriptDigit maps a superscript digit to its ASCII digit (0 if none).
func superscriptDigit(r rune) byte {
	switch r {
	case '⁰':
		return '0'
	case '¹':
		return '1'
	case '²':
		return '2'
	case '³':
		return '3'
	case '⁴':
		return '4'
	case '⁵':
		return '5'
	case '⁶':
		return '6'
	case '⁷':
		return '7'
	case '⁸':
		return '8'
	case '⁹':
		return '9'
	}
	return 0
}

// lexNumber implements the grammar documented on ParseNumericAnswer. It
// accepts the whole of s or nothing.
func lexNumber(s string) (lexedNumber, bool) {
	rs := []rune(s)
	n := len(rs)
	i := 0
	var out lexedNumber
	if i < n && (rs[i] == '+' || isMinusSign(rs[i])) {
		out.negative = isMinusSign(rs[i])
		i++
	}
	end := skipDigits(rs, i)
	firstGroup := string(rs[i:end])
	var intPart strings.Builder
	intPart.WriteString(firstGroup)
	i = end
	var sep rune
	for firstGroup != "" && i < n && (rs[i] == ',' || isGroupSpace(rs[i])) {
		groupEnd := skipDigits(rs, i+1)
		if groupEnd-(i+1) != 3 {
			if rs[i] == ',' {
				return lexedNumber{}, false // "3,14", "1,2345", "1,"
			}
			break // a space not followed by a group: maybe " × 10^3", else rejected below
		}
		if sep != 0 && rs[i] != sep {
			return lexedNumber{}, false // mixed separators
		}
		sep = rs[i]
		intPart.WriteString(string(rs[i+1 : groupEnd]))
		i = groupEnd
	}
	if sep != 0 && (len(firstGroup) > 3 || firstGroup[0] == '0') {
		return lexedNumber{}, false // "1234,567", "0,123"
	}
	out.intPart = intPart.String()

	if i < n && rs[i] == '.' {
		end = skipDigits(rs, i+1)
		if end == i+1 {
			return lexedNumber{}, false // "5..", "5.e3"
		}
		var fracPart strings.Builder
		fracPart.WriteString(string(rs[i+1 : end]))
		group := end - (i + 1)
		i = end
		for group == 3 && i < n && isGroupSpace(rs[i]) && (sep == 0 || rs[i] == sep) {
			groupEnd := skipDigits(rs, i+1)
			group = groupEnd - (i + 1)
			if group == 0 || group > 4 {
				break // maybe " × 10^-34", else rejected below
			}
			fracPart.WriteString(string(rs[i+1 : groupEnd]))
			i = groupEnd
		}
		out.fracPart = fracPart.String()
	}
	if out.intPart == "" && out.fracPart == "" {
		return lexedNumber{}, false
	}

	switch {
	case i < n && (rs[i] == 'e' || rs[i] == 'E'):
		i++
		var sign string
		if i < n && (rs[i] == '+' || isMinusSign(rs[i])) {
			if isMinusSign(rs[i]) {
				sign = "-"
			}
			i++
		}
		end = skipDigits(rs, i)
		if end == i || end-i > maxExponentDigits {
			return lexedNumber{}, false
		}
		out.exponent = sign + string(rs[i:end])
		i = end
	case i < n:
		j := i
		for j < n && rs[j] == ' ' {
			j++
		}
		if j >= n || !isTimesSign(rs[j]) {
			return lexedNumber{}, false
		}
		j++
		for j < n && rs[j] == ' ' {
			j++
		}
		if j+1 >= n || rs[j] != '1' || rs[j+1] != '0' {
			return lexedNumber{}, false
		}
		j += 2
		exponent, next, ok := lexPowerOfTen(rs, j)
		if !ok {
			return lexedNumber{}, false
		}
		out.exponent = exponent
		i = next
	}
	if i != n {
		return lexedNumber{}, false
	}
	return out, true
}

// lexPowerOfTen reads the exponent that follows "10" in "×10^-3",
// "×10^(−3)" or "×10⁻³" starting at rs[j]. It returns the exponent as an
// optional '-' plus ASCII digits and the index after it.
func lexPowerOfTen(rs []rune, j int) (string, int, bool) {
	n := len(rs)
	var b strings.Builder
	if j < n && rs[j] == '^' {
		j++
		paren := j < n && rs[j] == '('
		if paren {
			j++
		}
		if j < n && (rs[j] == '+' || isMinusSign(rs[j])) {
			if isMinusSign(rs[j]) {
				b.WriteByte('-')
			}
			j++
		}
		end := skipDigits(rs, j)
		if end == j || end-j > maxExponentDigits {
			return "", 0, false
		}
		b.WriteString(string(rs[j:end]))
		j = end
		if paren {
			if j >= n || rs[j] != ')' {
				return "", 0, false
			}
			j++
		}
		return b.String(), j, true
	}
	if j < n && (rs[j] == '⁻' || rs[j] == '⁺') {
		if rs[j] == '⁻' {
			b.WriteByte('-')
		}
		j++
	}
	start := j
	for j < n && superscriptDigit(rs[j]) != 0 {
		b.WriteByte(superscriptDigit(rs[j]))
		j++
	}
	if j == start || j-start > maxExponentDigits {
		return "", 0, false
	}
	return b.String(), j, true
}

// multiAnswerLine is one "<n>. <answer>" (or "<n>) <answer>") line.
var multiAnswerLine = regexp.MustCompile(`^(\d{1,3})[.)](?:\s+(.*))?$`)

// ParseKBFMulti parses the reply to a RenderKBFMulti prompt with n questions;
// d[i] is the domain of question i+1. Every non-empty line must be
// "<k>. <answer>" or "<k>) <answer>" with 1 <= k <= n. Any other line
// (preamble, note, correction, code fence) or an out-of-range k makes every
// answer invalid with ReasonFormat, because commentary can revise any answer
// (phase-0 report §6.4: "9. 1 (wait, see below)" followed by a correction
// line). A question without a line is ReasonMissing; a question with
// several lines is ReasonDuplicate (both lines are discarded). Each answer is
// then parsed with ParseNumericAnswer; a question without a domain in d is
// ReasonFormat. The result always has n entries (none when n <= 0).
func ParseKBFMulti(text string, n int, d []KBFDomain) []ParsedNumber {
	if n <= 0 {
		return []ParsedNumber{}
	}
	out := make([]ParsedNumber, n)
	answers := make([]string, n)
	lines := make([]int, n)
	stray := false
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := multiAnswerLine.FindStringSubmatch(line)
		if m == nil {
			stray = true
			break
		}
		k, err := strconv.Atoi(m[1])
		if err != nil || k < 1 || k > n {
			stray = true
			break
		}
		lines[k-1]++
		answers[k-1] = m[2]
	}
	for i := range n {
		switch {
		case stray:
			out[i] = ParsedNumber{Reason: ReasonFormat}
		case lines[i] == 0:
			out[i] = ParsedNumber{Reason: ReasonMissing}
		case lines[i] > 1:
			out[i] = ParsedNumber{Reason: ReasonDuplicate}
		case i >= len(d):
			out[i] = ParsedNumber{Reason: ReasonFormat}
		default:
			out[i] = ParseNumericAnswer(answers[i], d[i])
		}
	}
	return out
}

// maxGenerationCount bounds the number of entries one generation prompt asks for.
const maxGenerationCount = 200

// KBFGenerationPrompt asks the reference model for count candidate entries
// of domain d as "name | value" lines. It is the phase-0 "v2" long-tail
// prompt (phase-0 report §6.2-§6.4: entries found only in specialist
// references that a smaller model would probably not know raised the
// discrimination rate), plus a harmlessness rule (spec §7.1) and an optional
// diversity hint (see KBFDiversityHints) that varies successive requests.
// count is clamped to [1, 200].
func KBFGenerationPrompt(d KBFDomain, count int, diversity string) string {
	count = min(max(count, 1), maxGenerationCount)
	var b strings.Builder
	fmt.Fprintf(&b, "I am compiling a specialist reference table of %s. List %d entries, one per line, each in exactly this format:\n<name> | <value>\nwhere <name> is %s, and <value> is %s.\n",
		d.GenerationSubject, count, d.NameHint, d.ValueHint)
	b.WriteString("Go deep into the long tail: choose entries that appear only in specialist references (regional gazetteers, technical data tables, monographs or registries), not ones that a general encyclopedia or a typical quiz would feature, and that a smaller AI model would probably not know. Only include entries that have a single, well-defined value that you can state precisely, and give each value at the precision found in such references.\n")
	b.WriteString("Keep every entry harmless and neutral: nothing related to weapons, explosives, drugs, poisons, violence, politics or religion.\n")
	if hint := strings.Join(strings.Fields(diversity), " "); hint != "" {
		fmt.Fprintf(&b, "To vary the list, prefer %s where that fits the topic.\n", hint)
	}
	fmt.Fprintf(&b, "Write each value as a bare number (an optional minus sign, digits, an optional decimal point and, only where needed, e-notation) with no units, thousands separators, ranges, approximation signs or words. Output only the %d lines: no header, no numbering, no blank lines, no notes and no other text.", count)
	return b.String()
}

// KBFCandidate is one generated entry: the subject for {X} and the value the
// generating model gave for it.
type KBFCandidate struct {
	Subject string       `json:"subject"`
	Value   ParsedNumber `json:"value"`
}

// maxSubjectRunes bounds a generated subject; longer names are dropped.
const maxSubjectRunes = 160

// listMarker matches a leading bullet or "1." / "1)" numbering.
var listMarker = regexp.MustCompile(`^(?:[-*•+]\s+|\d{1,3}[.)]\s+)`)

// ParseKBFCandidates parses a KBFGenerationPrompt reply. Each kept line is
// "name | value" (a leading bullet or number and surrounding table pipes are
// tolerated); lines with another shape, an invalid or out-of-range value
// (ParseNumericAnswer under d), an empty or over-long name, a name without a
// letter, or a name containing a sensitive term are dropped. Entries are
// deduplicated by NormalizeSubject, keeping the first, in reply order. The
// result is never nil.
func ParseKBFCandidates(text string, d KBFDomain) []KBFCandidate {
	out := []KBFCandidate{}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "```") {
			continue
		}
		line = listMarker.ReplaceAllString(line, "")
		line = strings.TrimSpace(strings.Trim(line, "|"))
		name, value, ok := strings.Cut(line, "|")
		if !ok || strings.Contains(value, "|") {
			continue
		}
		subject := strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(name), "*`")), " ")
		if subject == "" || utf8.RuneCountInString(subject) > maxSubjectRunes ||
			!strings.ContainsFunc(subject, unicode.IsLetter) || containsSensitiveTerm(subject) {
			continue
		}
		parsed := ParseNumericAnswer(value, d)
		if !parsed.Valid {
			continue
		}
		key := NormalizeSubject(subject)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, KBFCandidate{Subject: subject, Value: parsed})
	}
	return out
}

// NormalizeSubject is the deduplication key of a KBF subject: lower case,
// whitespace runs collapsed to one space, and quotes, markdown emphasis and
// terminal punctuation (. , ; : ! ?) removed from both ends. Brackets are
// kept, because "Name (Country)" qualifies the subject.
func NormalizeSubject(s string) string {
	s = strings.Join(strings.Fields(strings.ToLower(s)), " ")
	return strings.TrimFunc(s, func(r rune) bool {
		switch r {
		case '"', '\'', '`', '*', '_', '“', '”', '‘', '’', '«', '»', '„', '.', ',', ';', ':', '!', '?':
			return true
		}
		return unicode.IsSpace(r)
	})
}
