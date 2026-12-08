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
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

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
