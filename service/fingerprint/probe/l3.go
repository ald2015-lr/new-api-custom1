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
	"bytes"
	"maps"
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

// Envelope classes that are not key lists.
const (
	EnvelopeNonJSON   = "non_json"   // empty body, SSE stream, HTML page or invalid JSON
	EnvelopeNonObject = "non_object" // valid JSON whose top level is not an object
	EnvelopeEmpty     = "{}"         // an object without keys
)

// EnvelopeClassMaxLen bounds an envelope class (fp_probe_results.envelope is varchar(255)).
const EnvelopeClassMaxLen = 255

const (
	maxEnvelopeKeyLen    = 64
	maxEnvelopeNestedLen = 128
	envelopeEllipsis     = "..."
)

// envelopeNestedKeys are the top-level members whose own keys are part of
// the class: usage blocks ("usage", "usageMetadata") differ between native
// and converted protocols, and "error" bodies differ between a provider and
// a gateway in front of it.
var envelopeNestedKeys = []string{"error", "usage", "usageMetadata"}

// EnvelopeClass summarizes the shape of a JSON response body for the L3
// protocol checks: the top-level keys sorted bytewise and joined by ",", where
// an object-valued "usage", "usageMetadata" or "error" member is written as
// "usage{k1,k2}" with its own sorted keys. Surrounding whitespace is ignored
// (some gateways pad bodies). Keys keep only ASCII letters, digits and
// "_-.$" (other characters become "?") and at most 64 bytes, so no key can
// break the class syntax; an over-long nested list or class ends in "..."
// and never exceeds EnvelopeClassMaxLen bytes. A non-JSON body (including an
// empty one) is EnvelopeNonJSON, a JSON array or scalar EnvelopeNonObject,
// and "{}" is EnvelopeEmpty.
func EnvelopeClass(body []byte) string {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return EnvelopeNonJSON
	}
	var top map[string]common.RawMessage
	if err := common.Unmarshal(body, &top); err != nil || top == nil {
		var anyValue any
		if common.Unmarshal(body, &anyValue) == nil {
			return EnvelopeNonObject
		}
		return EnvelopeNonJSON
	}
	if len(top) == 0 {
		return EnvelopeEmpty
	}
	keys := slices.Sorted(maps.Keys(top))
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		part := sanitizeEnvelopeKey(k)
		if slices.Contains(envelopeNestedKeys, k) {
			var nested map[string]common.RawMessage
			if common.Unmarshal(top[k], &nested) == nil && nested != nil {
				inner := slices.Sorted(maps.Keys(nested))
				for i := range inner {
					inner[i] = sanitizeEnvelopeKey(inner[i])
				}
				part += "{" + joinBounded(inner, maxEnvelopeNestedLen-len(part)-2) + "}"
			}
		}
		parts = append(parts, part)
	}
	return joinBounded(parts, EnvelopeClassMaxLen)
}

// sanitizeEnvelopeKey keeps a key printable and free of the class syntax.
func sanitizeEnvelopeKey(k string) string {
	var b strings.Builder
	for _, r := range k {
		if b.Len() >= maxEnvelopeKeyLen {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '_', r == '-', r == '.', r == '$':
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

// joinBounded joins parts with "," into at most limit bytes; when they do
// not all fit it keeps the leading parts that do and appends "...".
func joinBounded(parts []string, limit int) string {
	joined := strings.Join(parts, ",")
	if len(joined) <= limit {
		return joined
	}
	var b strings.Builder
	for _, p := range parts {
		grown := b.Len() + len(p)
		if b.Len() > 0 {
			grown++
		}
		// The kept parts are followed by "," and the ellipsis.
		if grown+1+len(envelopeEllipsis) > limit {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(p)
	}
	if b.Len() > 0 {
		b.WriteByte(',')
	}
	b.WriteString(envelopeEllipsis)
	return b.String()
}
