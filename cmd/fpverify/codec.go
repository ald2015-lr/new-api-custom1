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
	"unicode/utf8"
)

// rawJSON is JSON text kept as it was received.
type rawJSON = json.RawMessage

// decodeJSON decodes JSON text into out.
func decodeJSON(data []byte, out any) error {
	return json.Unmarshal(data, out)
}

// decodeJSONStrict decodes JSON text into out, refusing unknown fields and
// trailing data.
func decodeJSONStrict(data []byte, out any) error {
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
	if err := json.Unmarshal(body, &envelope); err != nil {
		return fmt.Errorf("the response is not a JSON API envelope: %w", err)
	}
	if !envelope.Success {
		return &errServerRefused{Message: envelope.Message}
	}
	if len(envelope.Data) == 0 {
		return errors.New("the response envelope has no data")
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("the response data does not decode: %w", err)
	}
	return nil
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
