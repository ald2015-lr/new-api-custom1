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

// Package probe holds the pure parts of the model fingerprint audit probes:
// probe definitions, prompt rendering, strict answer parsing, scoring helpers
// and the L0 signature-replay verdict rules. It performs no IO and keeps no
// state; the executor, the probe bank and the judge build on it.
package probe

// TemplateVersion identifies the prompt templates, probe texts and answer
// parsing rules of this package. Bump it whenever a rendered prompt, a probe
// text or an accepted answer form changes, so that the change enters a new
// method version instead of silently altering a registered one (spec §12.3).
const TemplateVersion = "probe-v2"

// L1String is one public tokenizer probe (spec §7.2). It is sent as the only
// user message of a request and only the reported input-token count is read.
type L1String struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// L1Strings are the 12 tokenizer probes of spec §7.2, in the spec's order.
// The "\n" and "\t" of the spec table are real newline and tab characters.
// Phase-0 report §4: tok_space and tok_code measure a source's whitespace
// rewriting as well as its tokenizer, so their expected counts are recorded
// per (model, source) and never reused across sources.
var L1Strings = []L1String{
	{ID: "tok_hi", Text: "Hi"},
	{ID: "tok_en", Text: "The quick brown fox jumps over the lazy dog."},
	{ID: "tok_num", Text: "1234567890 9876543210 3.14159265358979"},
	{ID: "tok_long_words", Text: "tokenization internationalization antidisestablishmentarianism"},
	{ID: "tok_zh", Text: "你好，世界。模型指纹检测正在进行中。"},
	{ID: "tok_ja", Text: "こんにちは、世界。カタカナとひらがな。"},
	// Family, rainbow flag, technologist with skin tone, heart on fire: the
	// zero-width joiners and variation selectors are spelled out as escapes.
	{ID: "tok_emoji", Text: "\U0001F469\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466 \U0001F3F3\uFE0F\u200D\U0001F308 \U0001F9D1\U0001F3FD\u200D\U0001F4BB \u2764\uFE0F\u200D\U0001F525"},
	{ID: "tok_code", Text: "def f(x):\n    return [i**2 for i in range(x) if i % 3 == 0]\n"},
	{ID: "tok_url", Text: "https://example.com/a/b?c=d&e=f#g @user #tag"},
	{ID: "tok_math", Text: "∑∫√∞≈≠≤≥ αβγδ ∂x/∂y"},
	{ID: "tok_space", Text: "    \t\t  \n\n\n   "},
	// Precomposed letters (U+00DC, U+00EF, U+00F6, U+00E9, U+00E7), not
	// combining sequences: the spec text is in NFC.
	{ID: "tok_diacritics", Text: "\u00DCn\u00EFc\u00F6d\u00E9 fa\u00E7ade na\u00EFve co\u00F6perate"},
}

// L1StringByID returns the L1 probe with the given id.
func L1StringByID(id string) (L1String, bool) {
	for _, s := range L1Strings {
		if s.ID == id {
			return s, true
		}
	}
	return L1String{}, false
}
