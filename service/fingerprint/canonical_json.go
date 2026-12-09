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
package fingerprint

// Canonical JSON writes JSON text by hand instead of through common.Marshal
// (the audit design's canonical-JSON rule). Transparency-log entries, Merkle
// leaves and suite hashes are hashed, so their bytes must be identical for
// every implementation and every version of the JSON engine: RFC 8785 (JSON
// Canonicalization Scheme) fixes member order, number formatting and string
// escaping, which a general-purpose encoder does not promise. The value is
// first encoded with common.Marshal; that text is then parsed here keeping
// each number's literal and written back in canonical form. The package's
// other hand-written JSON scanner is compactEventData (sse.go), a byte
// filter that bounds stored SSE excerpts without decoding them.

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

// maxCanonicalDepth bounds the nesting of a canonicalized value.
const maxCanonicalDepth = 512

// CanonicalJSON encodes v with common.Marshal and returns the RFC 8785
// (JCS) form of the result: no insignificant whitespace, object members
// sorted by the UTF-16 code units of their names, numbers in ECMAScript
// Number.prototype.toString form and strings with the minimal JCS escaping.
// Pass raw JSON text as json.RawMessage. Like I-JSON (RFC 7493) it rejects
// duplicate member names, lone surrogates, numbers outside the IEEE 754
// double range and integer literals a double cannot hold exactly (such as
// uint64 seeds above 2^53, which must be encoded as strings instead).
func CanonicalJSON(v any) ([]byte, error) {
	text, err := common.Marshal(v)
	if err != nil {
		return nil, err
	}
	p := &jcsParser{src: text}
	p.skipSpace()
	out, err := p.value(nil, 0)
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos != len(p.src) {
		return nil, p.fail("unexpected data after the value")
	}
	return out, nil
}

// jcsParser parses JSON text and appends the canonical form of each value.
type jcsParser struct {
	src []byte
	pos int
}

func (p *jcsParser) fail(msg string) error {
	return fmt.Errorf("canonical JSON: %s at offset %d", msg, p.pos)
}

func (p *jcsParser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

// value appends the canonical form of the value at p.pos to out.
func (p *jcsParser) value(out []byte, depth int) ([]byte, error) {
	if depth > maxCanonicalDepth {
		return nil, p.fail("value nested too deeply")
	}
	if p.pos >= len(p.src) {
		return nil, p.fail("unexpected end of input")
	}
	switch c := p.src[p.pos]; {
	case c == '{':
		return p.object(out, depth)
	case c == '[':
		return p.array(out, depth)
	case c == '"':
		s, err := p.str()
		if err != nil {
			return nil, err
		}
		return appendJCSString(out, s), nil
	case c == '-' || c >= '0' && c <= '9':
		return p.number(out)
	}
	for _, literal := range []string{"true", "false", "null"} {
		if bytes.HasPrefix(p.src[p.pos:], []byte(literal)) {
			p.pos += len(literal)
			return append(out, literal...), nil
		}
	}
	return nil, p.fail("invalid character")
}

type jcsMember struct {
	name  string
	key   []uint16
	value []byte
}

func (p *jcsParser) object(out []byte, depth int) ([]byte, error) {
	p.pos++ // '{'
	var members []jcsMember
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] == '}' {
		p.pos++
		return append(out, "{}"...), nil
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != '"' {
			return nil, p.fail("expected a member name")
		}
		name, err := p.str()
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return nil, p.fail("expected ':'")
		}
		p.pos++
		p.skipSpace()
		value, err := p.value(nil, depth+1)
		if err != nil {
			return nil, err
		}
		members = append(members, jcsMember{name: name, key: utf16.Encode([]rune(name)), value: value})
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.fail("unterminated object")
		}
		if p.src[p.pos] == '}' {
			p.pos++
			break
		}
		if p.src[p.pos] != ',' {
			return nil, p.fail("expected ',' or '}'")
		}
		p.pos++
	}
	slices.SortFunc(members, func(a, b jcsMember) int { return slices.Compare(a.key, b.key) })
	out = append(out, '{')
	for i, m := range members {
		if i > 0 {
			if m.name == members[i-1].name {
				return nil, fmt.Errorf("canonical JSON: duplicate member name %q", m.name)
			}
			out = append(out, ',')
		}
		out = appendJCSString(out, m.name)
		out = append(out, ':')
		out = append(out, m.value...)
	}
	return append(out, '}'), nil
}

func (p *jcsParser) array(out []byte, depth int) ([]byte, error) {
	p.pos++ // '['
	out = append(out, '[')
	p.skipSpace()
	if p.pos < len(p.src) && p.src[p.pos] == ']' {
		p.pos++
		return append(out, ']'), nil
	}
	for first := true; ; first = false {
		if !first {
			out = append(out, ',')
		}
		p.skipSpace()
		var err error
		if out, err = p.value(out, depth+1); err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.fail("unterminated array")
		}
		if p.src[p.pos] == ']' {
			p.pos++
			return append(out, ']'), nil
		}
		if p.src[p.pos] != ',' {
			return nil, p.fail("expected ',' or ']'")
		}
		p.pos++
	}
}

// str parses a string token into its value. Raw control characters, invalid
// UTF-8 and unpaired surrogate escapes are errors.
func (p *jcsParser) str() (string, error) {
	p.pos++ // opening quote
	var b strings.Builder
	for {
		if p.pos >= len(p.src) {
			return "", p.fail("unterminated string")
		}
		c := p.src[p.pos]
		switch {
		case c == '"':
			p.pos++
			return b.String(), nil
		case c < 0x20:
			return "", p.fail("control character in string")
		case c == '\\':
			r, err := p.escape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
		case c < utf8.RuneSelf:
			b.WriteByte(c)
			p.pos++
		default:
			r, size := utf8.DecodeRune(p.src[p.pos:])
			if r == utf8.RuneError && size <= 1 {
				return "", p.fail("invalid UTF-8 in string")
			}
			b.WriteRune(r)
			p.pos += size
		}
	}
}

// escape parses one escape sequence (a surrogate pair counts as one).
func (p *jcsParser) escape() (rune, error) {
	if p.pos+1 >= len(p.src) {
		return 0, p.fail("unterminated escape")
	}
	c := p.src[p.pos+1]
	p.pos += 2
	switch c {
	case '"', '\\', '/':
		return rune(c), nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
		r, err := p.hex4()
		if err != nil {
			return 0, err
		}
		if utf16.IsSurrogate(r) {
			if r >= 0xdc00 || !bytes.HasPrefix(p.src[p.pos:], []byte(`\u`)) {
				return 0, p.fail("unpaired surrogate")
			}
			p.pos += 2
			low, err := p.hex4()
			if err != nil {
				return 0, err
			}
			r = utf16.DecodeRune(r, low)
			if r == utf8.RuneError {
				return 0, p.fail("unpaired surrogate")
			}
		}
		return r, nil
	}
	return 0, p.fail("invalid escape")
}

func (p *jcsParser) hex4() (rune, error) {
	if p.pos+4 > len(p.src) {
		return 0, p.fail("short \\u escape")
	}
	v, err := strconv.ParseUint(string(p.src[p.pos:p.pos+4]), 16, 16)
	if err != nil {
		return 0, p.fail("invalid \\u escape")
	}
	p.pos += 4
	return rune(v), nil
}

// number parses a number token and appends its ECMAScript form.
func (p *jcsParser) number(out []byte) ([]byte, error) {
	start := p.pos
	if p.src[p.pos] == '-' {
		p.pos++
	}
	digitsFrom := p.pos
	p.digits()
	intDigits := p.pos - digitsFrom
	if intDigits == 0 || intDigits > 1 && p.src[digitsFrom] == '0' {
		return nil, p.fail("invalid number")
	}
	integer := true
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		integer = false
		p.pos++
		if p.digits() == 0 {
			return nil, p.fail("invalid number")
		}
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		integer = false
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		if p.digits() == 0 {
			return nil, p.fail("invalid number")
		}
	}
	literal := string(p.src[start:p.pos])
	f, err := strconv.ParseFloat(literal, 64)
	if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("canonical JSON: number %s is outside the IEEE 754 double range", literal)
	}
	canonical := formatJCSNumber(f)
	// An integer literal must keep its value. The encoder writes a large
	// double such as 4.090101038947453e16 as the integer 40901010389474530,
	// whose canonical text is the same number; an int64 or uint64 beyond the
	// doubles' exact range (2^53 + 1, a 64-bit seed) would change value.
	if integer && intDigits > 15 {
		want, _ := new(big.Rat).SetString(literal)
		got, _ := new(big.Rat).SetString(canonical)
		if want == nil || got == nil || want.Cmp(got) != 0 {
			return nil, fmt.Errorf("canonical JSON: integer %s cannot be represented exactly as an IEEE 754 double", literal)
		}
	}
	return append(out, canonical...), nil
}

func (p *jcsParser) digits() int {
	from := p.pos
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
	}
	return p.pos - from
}

// formatJCSNumber formats a finite double as ECMAScript Number::toString
// (ECMA-262 §6.1.6.1.20), which RFC 8785 §3.2.2.3 adopts: the shortest
// digits that round-trip, plain notation for exponents in [-6, 21) and
// otherwise d.ddde±n. Negative zero is "0".
func formatJCSNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	sign := ""
	if f < 0 {
		sign = "-"
		f = -f
	}
	// "d.ddde±x": shortest round-trip digits and decimal exponent x.
	mantissa, exp, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	x, _ := strconv.Atoi(exp)
	k, n := len(digits), x+1 // value = 0.digits × 10^n
	var s string
	switch {
	case k <= n && n <= 21:
		s = digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		s = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		s = "0." + strings.Repeat("0", -n) + digits
	default:
		s = digits[:1]
		if k > 1 {
			s += "." + digits[1:]
		}
		if n-1 >= 0 {
			s += "e+" + strconv.Itoa(n-1)
		} else {
			s += "e-" + strconv.Itoa(1-n)
		}
	}
	return sign + s
}

// appendJCSString appends s as a JSON string with RFC 8785 §3.2.2.2
// escaping: '"', '\\' and the C0 controls are escaped (\b \t \n \f \r, else
// \u00xx in lower case); every other character is written as UTF-8.
func appendJCSString(out []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	out = append(out, '"')
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			out = append(out, '\\', c)
		case c == '\b':
			out = append(out, '\\', 'b')
		case c == '\t':
			out = append(out, '\\', 't')
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\f':
			out = append(out, '\\', 'f')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c < 0x20:
			out = append(out, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
		default:
			out = append(out, c)
		}
	}
	return append(out, '"')
}
