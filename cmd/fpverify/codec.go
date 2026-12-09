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

// codec.go is the only file of fpverify that uses encoding/json: fpverify
// may not import the gateway's common package (it must build from the
// standard library and golang.org/x/mod alone), so the JSON helpers live
// here as the codec implementation of this program. Every other file
// decodes and encodes through these functions.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"
)

// rawJSON is JSON text kept as it was received.
type rawJSON = json.RawMessage

// decodeJSON decodes JSON text into out, with member names matched exactly
// (checkExactMembers).
func decodeJSON(data []byte, out any) error {
	if err := checkExactMembers(data, out); err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// decodeJSONStrict decodes JSON text into out like decodeJSON, refusing
// unknown fields and trailing data too.
func decodeJSONStrict(data []byte, out any) error {
	if err := checkExactMembers(data, out); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

// encodeJSON encodes v as compact JSON text.
func encodeJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// encodeJSONIndent encodes v as indented JSON text with a final newline,
// for files people read (the trust state and --json reports).
func encodeJSONIndent(v any) ([]byte, error) {
	text, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(text, '\n'), nil
}

// apiEnvelope is the gateway's response envelope.
type apiEnvelope struct {
	Success bool    `json:"success"`
	Message string  `json:"message"`
	Data    rawJSON `json:"data"`
}

// errServerRefused is a well-formed envelope with success false.
type errServerRefused struct {
	Message string
}

func (e *errServerRefused) Error() string {
	if e.Message == "" {
		return "the server refused the request"
	}
	return "the server refused the request: " + e.Message
}

// decodeAPIData decodes the data of an API envelope into out.
func decodeAPIData(body []byte, out any) error {
	var envelope apiEnvelope
	if err := decodeJSON(body, &envelope); err != nil {
		return fmt.Errorf("the response is not a JSON API envelope: %w", err)
	}
	if !envelope.Success {
		return &errServerRefused{Message: envelope.Message}
	}
	if len(envelope.Data) == 0 {
		return errors.New("the response envelope has no data")
	}
	if err := decodeJSON(envelope.Data, out); err != nil {
		return fmt.Errorf("the response data does not decode: %w", err)
	}
	return nil
}

// checkExactMembers refuses JSON text that encoding/json would decode into
// out by matching a member name only up to case. encoding/json accepts a
// name equal to a field's json name under Unicode case folding ("Kind", or
// "\u212aind" with the Kelvin sign, for "kind"), and of two such members
// the later wins, so one signed entry could read one way here and another
// way in a case-exact reader. Every object decoded into a struct must name
// its fields exactly and hold no two members equal up to case. Maps,
// interfaces and raw JSON values take any member names; raw values are
// checked when they are decoded in turn.
func checkExactMembers(data []byte, out any) error {
	z, err := newJSONTokenizer(data)
	if err != nil {
		return err
	}
	tok, err := z.next()
	if err != nil {
		return err
	}
	return checkMembers(z, tok, reflect.TypeOf(out), 0)
}

var rawJSONType = reflect.TypeFor[rawJSON]()

// checkMembers checks the value that starts with tok, decoded into a value
// of type t (nil when nothing is checked below it).
func checkMembers(z *jsonTokenizer, tok jsonToken, t reflect.Type, depth int) error {
	if depth > jcsMaxDepth {
		return errors.New("JSON value nested too deeply")
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == rawJSONType || t != nil && t.Kind() == reflect.Interface {
		t = nil
	}
	switch tok.Kind {
	case tokenObjectStart:
		var fields map[string]reflect.Type
		var folded map[string]string
		var elem reflect.Type
		switch {
		case t != nil && t.Kind() == reflect.Struct:
			fields, folded = map[string]reflect.Type{}, map[string]string{}
			addJSONFields(t, fields)
			for name := range fields {
				folded[foldName(name)] = name
			}
		case t != nil && t.Kind() == reflect.Map:
			elem = t.Elem()
		}
		members := map[string]string{}
		for {
			name, err := z.next()
			if err != nil {
				return err
			}
			if name.Kind == tokenObjectEnd {
				return nil
			}
			member := elem
			if fields != nil {
				key := foldName(name.Text)
				if seen, ok := members[key]; ok {
					return fmt.Errorf("the object has the members %q and %q, equal up to case", seen, name.Text)
				}
				members[key] = name.Text
				var ok bool
				if member, ok = fields[name.Text]; !ok {
					if field, ok := folded[key]; ok {
						return fmt.Errorf("the member %q is not %q: the names differ in case only", name.Text, field)
					}
				}
			}
			value, err := z.next()
			if err != nil {
				return err
			}
			if err := checkMembers(z, value, member, depth+1); err != nil {
				return err
			}
		}
	case tokenArrayStart:
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		for {
			value, err := z.next()
			if err != nil {
				return err
			}
			if value.Kind == tokenArrayEnd {
				return nil
			}
			if err := checkMembers(z, value, elem, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// addJSONFields adds the json names of struct type t's fields, with their
// types, as encoding/json maps them (the fields of an untagged embedded
// struct are promoted).
func addJSONFields(t reflect.Type, fields map[string]reflect.Type) {
	for f := range t.Fields() {
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			addJSONFields(ft, fields)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = f.Type
	}
}

// foldName maps every rune of s to the smallest rune of its Unicode simple
// case folding orbit: foldName(a) == foldName(b) exactly when
// strings.EqualFold(a, b), the matching encoding/json applies to names.
func foldName(s string) string {
	var b strings.Builder
	for _, r := range s {
		least := r
		for c := unicode.SimpleFold(r); c != r; c = unicode.SimpleFold(c) {
			least = min(least, c)
		}
		b.WriteRune(least)
	}
	return b.String()
}

// jsonTokenKind is the kind of a jsonToken.
type jsonTokenKind int

const (
	tokenObjectStart jsonTokenKind = iota
	tokenObjectEnd
	tokenArrayStart
	tokenArrayEnd
	tokenString
	tokenNumber
	tokenTrue
	tokenFalse
	tokenNull
)

// jsonToken is one token of JSON text. Text is the decoded string or the
// number literal; Raw is the string token exactly as written, quotes
// included, so escapes can be checked.
type jsonToken struct {
	Kind jsonTokenKind
	Text string
	Raw  []byte
}

// jsonTokenizer reads the tokens of one JSON value. The text must be valid
// UTF-8; the tokenizer itself does not check escapes, which jcs.go does on
// Raw.
type jsonTokenizer struct {
	src []byte
	dec *json.Decoder
}

func newJSONTokenizer(src []byte) (*jsonTokenizer, error) {
	if !utf8.Valid(src) {
		return nil, errors.New("JSON text is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.UseNumber()
	return &jsonTokenizer{src: src, dec: dec}, nil
}

// next returns the next token, or io.EOF after the last one.
func (z *jsonTokenizer) next() (jsonToken, error) {
	from := z.dec.InputOffset()
	tok, err := z.dec.Token()
	if err != nil {
		return jsonToken{}, err
	}
	to := z.dec.InputOffset()
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			return jsonToken{Kind: tokenObjectStart}, nil
		case '}':
			return jsonToken{Kind: tokenObjectEnd}, nil
		case '[':
			return jsonToken{Kind: tokenArrayStart}, nil
		default:
			return jsonToken{Kind: tokenArrayEnd}, nil
		}
	case string:
		raw := z.src[from:to]
		start := bytes.IndexByte(raw, '"')
		if start < 0 {
			return jsonToken{}, errors.New("JSON string token without a quote")
		}
		return jsonToken{Kind: tokenString, Text: v, Raw: raw[start:]}, nil
	case json.Number:
		return jsonToken{Kind: tokenNumber, Text: v.String()}, nil
	case bool:
		if v {
			return jsonToken{Kind: tokenTrue}, nil
		}
		return jsonToken{Kind: tokenFalse}, nil
	case nil:
		return jsonToken{Kind: tokenNull}, nil
	}
	return jsonToken{}, fmt.Errorf("unexpected JSON token %T", tok)
}
