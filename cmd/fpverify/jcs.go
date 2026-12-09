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

package main

// jcs.go re-encodes JSON text in the RFC 8785 JSON Canonicalization Scheme,
// independently of the gateway's implementation: object members sorted by
// the UTF-16 code units of their names, numbers in ECMAScript
// Number::toString form, strings with the minimal escaping and no
// insignificant white space. Like I-JSON it refuses duplicate member names,
// lone surrogates, numbers outside the double range and integer literals a
// double cannot hold exactly. A log entry is canonical when re-encoding it
// gives the same bytes.

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// jcsMaxDepth bounds the nesting of canonicalized JSON.
const jcsMaxDepth = 512

// canonicalize returns the RFC 8785 form of the JSON text src.
func canonicalize(src []byte) ([]byte, error) {
	z, err := newJSONTokenizer(src)
	if err != nil {
		return nil, err
	}
	tok, err := z.next()
	if err != nil {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	out, err := jcsValue(z, tok, nil, 0)
	if err != nil {
		return nil, err
	}
	if _, err := z.next(); !errors.Is(err, io.EOF) {
		return nil, errors.New("canonical JSON: unexpected data after the value")
	}
	return out, nil
}

// canonicalJSON encodes v and returns its RFC 8785 form.
func canonicalJSON(v any) ([]byte, error) {
	text, err := encodeJSON(v)
	if err != nil {
		return nil, err
	}
	return canonicalize(text)
}

// isCanonical reports whether src is already in RFC 8785 form.
func isCanonical(src []byte) bool {
	out, err := canonicalize(src)
	return err == nil && string(out) == string(src)
}

// jcsValue appends the canonical form of the value that starts with tok.
func jcsValue(z *jsonTokenizer, tok jsonToken, out []byte, depth int) ([]byte, error) {
	if depth > jcsMaxDepth {
		return nil, errors.New("canonical JSON: value nested too deeply")
	}
	switch tok.Kind {
	case tokenObjectStart:
		return jcsObject(z, out, depth)
	case tokenArrayStart:
		return jcsArray(z, out, depth)
	case tokenString:
		if err := checkStringEscapes(tok.Raw); err != nil {
			return nil, err
		}
		return appendCanonicalString(out, tok.Text), nil
	case tokenNumber:
		number, err := canonicalNumber(tok.Text)
		if err != nil {
			return nil, err
		}
		return append(out, number...), nil
	case tokenTrue:
		return append(out, "true"...), nil
	case tokenFalse:
		return append(out, "false"...), nil
	case tokenNull:
		return append(out, "null"...), nil
	}
	return nil, errors.New("canonical JSON: unexpected token")
}

type jcsMemberValue struct {
	name  string
	key   []uint16
	value []byte
}

func jcsObject(z *jsonTokenizer, out []byte, depth int) ([]byte, error) {
	var members []jcsMemberValue
	for {
		tok, err := z.next()
		if err != nil {
			return nil, fmt.Errorf("canonical JSON: %w", err)
		}
		if tok.Kind == tokenObjectEnd {
			break
		}
		if tok.Kind != tokenString {
			return nil, errors.New("canonical JSON: expected a member name")
		}
		if err := checkStringEscapes(tok.Raw); err != nil {
			return nil, err
		}
		valueTok, err := z.next()
		if err != nil {
			return nil, fmt.Errorf("canonical JSON: %w", err)
		}
		value, err := jcsValue(z, valueTok, nil, depth+1)
		if err != nil {
			return nil, err
		}
		members = append(members, jcsMemberValue{name: tok.Text, key: utf16.Encode([]rune(tok.Text)), value: value})
	}
	slices.SortStableFunc(members, func(a, b jcsMemberValue) int { return slices.Compare(a.key, b.key) })
	out = append(out, '{')
	for i, m := range members {
		if i > 0 {
			if m.name == members[i-1].name {
				return nil, fmt.Errorf("canonical JSON: duplicate member name %q", m.name)
			}
			out = append(out, ',')
		}
		out = appendCanonicalString(out, m.name)
		out = append(out, ':')
		out = append(out, m.value...)
	}
	return append(out, '}'), nil
}

func jcsArray(z *jsonTokenizer, out []byte, depth int) ([]byte, error) {
	out = append(out, '[')
	for first := true; ; first = false {
		tok, err := z.next()
		if err != nil {
			return nil, fmt.Errorf("canonical JSON: %w", err)
		}
		if tok.Kind == tokenArrayEnd {
			return append(out, ']'), nil
		}
		if !first {
			out = append(out, ',')
		}
		if out, err = jcsValue(z, tok, out, depth+1); err != nil {
			return nil, err
		}
	}
}

// checkStringEscapes refuses a string token (quotes included) whose \u
// escapes hold an unpaired surrogate; the JSON decoder would silently
// replace it with U+FFFD.
func checkStringEscapes(raw []byte) error {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		if i+1 >= len(raw) {
			return errors.New("canonical JSON: unterminated escape")
		}
		if raw[i+1] != 'u' {
			i++
			continue
		}
		r, ok := hex4(raw, i+2)
		if !ok {
			return errors.New("canonical JSON: invalid \\u escape")
		}
		i += 5
		if !utf16.IsSurrogate(r) {
			continue
		}
		if r >= 0xdc00 || i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return errors.New("canonical JSON: unpaired surrogate")
		}
		low, ok := hex4(raw, i+3)
		if !ok || low < 0xdc00 || low > 0xdfff {
			return errors.New("canonical JSON: unpaired surrogate")
		}
		i += 6
	}
	return nil
}

func hex4(raw []byte, at int) (rune, bool) {
	if at+4 > len(raw) {
		return 0, false
	}
	v, err := strconv.ParseUint(string(raw[at:at+4]), 16, 16)
	return rune(v), err == nil
}

// canonicalNumber returns the ECMAScript form of a JSON number literal.
func canonicalNumber(literal string) (string, error) {
	f, err := strconv.ParseFloat(literal, 64)
	if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
		return "", fmt.Errorf("canonical JSON: number %s is outside the IEEE 754 double range", literal)
	}
	canonical := ecmaNumber(f)
	// An integer literal must keep its exact value through the double.
	if !strings.ContainsAny(literal, ".eE") {
		want, ok1 := new(big.Rat).SetString(literal)
		got, ok2 := new(big.Rat).SetString(canonical)
		if !ok1 || !ok2 || want.Cmp(got) != 0 {
			return "", fmt.Errorf("canonical JSON: integer %s cannot be represented exactly as an IEEE 754 double", literal)
		}
	}
	return canonical, nil
}

// ecmaNumber formats a finite double as ECMAScript Number::toString does
// (ECMA-262 Number::toString, adopted by RFC 8785 §3.2.2.3).
func ecmaNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	var sign string
	if f < 0 {
		sign, f = "-", -f
	}
	// Shortest round-trip digits d1..dk and the exponent n with
	// value = 0.d1..dk × 10^n.
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, expText, _ := strings.Cut(sci, "e")
	digits := strings.ReplaceAll(mantissa, ".", "")
	exp, _ := strconv.Atoi(expText)
	k, n := len(digits), exp+1
	var b strings.Builder
	b.WriteString(sign)
	switch {
	case k <= n && n <= 21:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", n-k))
	case 0 < n && n <= 21:
		b.WriteString(digits[:n])
		b.WriteByte('.')
		b.WriteString(digits[n:])
	case -6 < n && n <= 0:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", -n))
		b.WriteString(digits)
	default:
		b.WriteString(digits[:1])
		if k > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('e')
		if n-1 >= 0 {
			b.WriteByte('+')
		}
		b.WriteString(strconv.Itoa(n - 1))
	}
	return b.String()
}

// appendCanonicalString appends s as an RFC 8785 string: '"', '\\' and the
// C0 controls escaped (\b \t \n \f \r, else \u00xx), everything else as
// UTF-8.
func appendCanonicalString(out []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	out = append(out, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"', '\\':
			out = append(out, '\\', c)
		case '\b':
			out = append(out, '\\', 'b')
		case '\t':
			out = append(out, '\\', 't')
		case '\n':
			out = append(out, '\\', 'n')
		case '\f':
			out = append(out, '\\', 'f')
		case '\r':
			out = append(out, '\\', 'r')
		default:
			if c < 0x20 {
				out = append(out, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			} else {
				out = append(out, c)
			}
		}
	}
	return append(out, '"')
}
