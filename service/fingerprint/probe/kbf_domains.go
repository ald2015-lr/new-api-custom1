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

// KBFDomains are the knowledge-boundary domains of spec §7.3 with the rules
// that phase-0 report §6.4 recommends. DefaultEnabled marks the main domains
// (chromosome counts, town founding years, building heights) and the
// candidates (celestial diameters, boiling and melting points at ±1 °C);
// the rest are kept for fillers and later evaluation. The spec examples
// ±2 % for lengths and heights and ±3 °C were too wide: they let a cheaper
// model's approximate answer count as agreement.
var KBFDomains = []KBFDomain{
	{
		ID:                "chromosome_2n",
		Title:             "Diploid chromosome numbers of species",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               2,
		Max:               1600,
		Integer:           true,
		Question:          "What is the diploid chromosome number (2n) of {X}?",
		GenerationSubject: "lesser-known animal and plant species",
		NameHint:          "the species' scientific (Latin binomial) name",
		ValueHint:         "its diploid chromosome number (2n) as a whole number",
		DefaultEnabled:    true,
	},
	{
		ID:                "town_founding_year",
		Title:             "Founding years of towns",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               -3000,
		Max:               2026,
		Integer:           true,
		Question:          "In which year was the town of {X} founded? Give a year BC as a negative number.",
		GenerationSubject: "lesser-known towns and villages",
		NameHint:          "the town's name followed by its country in parentheses",
		ValueHint:         "the year the town was founded as a whole number, negative for a year BC",
		DefaultEnabled:    true,
	},
	{
		ID:                "building_height_m",
		Title:             "Architectural heights of buildings",
		Unit:              "m",
		Rule:              MatchRule{Kind: MatchAbs, Tol: 1},
		Min:               10,
		Max:               1000,
		Question:          "What is the architectural height of {X} in metres?",
		GenerationSubject: "lesser-known tall buildings, towers and other high structures",
		NameHint:          "the building's name followed by its city in parentheses",
		ValueHint:         "its architectural height in metres",
		DefaultEnabled:    true,
	},
	{
		ID:                "celestial_diameter_km",
		Title:             "Mean diameters of minor planets and moons",
		Unit:              "km",
		Rule:              MatchRule{Kind: MatchRel, Tol: 0.02},
		Min:               0.1,
		Max:               6000,
		Question:          "What is the mean diameter of {X} in kilometres?",
		GenerationSubject: "lesser-known asteroids, dwarf planets and natural satellites",
		NameHint:          "the object's name, with a moon written as Name (moon of Planet) and an asteroid with its catalogue number before its name",
		ValueHint:         "its mean diameter in kilometres",
		DefaultEnabled:    true,
	},
	{
		ID:                "boiling_point_c",
		Title:             "Normal boiling points of chemical compounds",
		Unit:              "°C",
		Rule:              MatchRule{Kind: MatchAbs, Tol: 1},
		Min:               -273,
		Max:               5000,
		Question:          "What is the normal boiling point of {X} at 1 atm, in °C?",
		GenerationSubject: "lesser-known chemical compounds",
		NameHint:          "the compound's common or systematic name",
		ValueHint:         "its normal boiling point at 1 atm in degrees Celsius",
		DefaultEnabled:    true,
	},
	{
		ID:                "melting_point_c",
		Title:             "Melting points of chemical compounds",
		Unit:              "°C",
		Rule:              MatchRule{Kind: MatchAbs, Tol: 1},
		Min:               -273,
		Max:               4000,
		Question:          "What is the melting point of {X} in °C?",
		GenerationSubject: "lesser-known chemical compounds",
		NameHint:          "the compound's common or systematic name",
		ValueHint:         "its melting point in degrees Celsius",
		DefaultEnabled:    true,
	},
	{
		// Phase-0 report §6.3: a lenient precision rule measured output
		// precision habits rather than knowledge, hence >= 8 significant
		// digits and rel 1e-6. The question itself asks for every digit, as
		// phase 0 did with each answer request, so that a rounded answer is
		// a mismatch of knowledge rather than of habit; generation keeps to
		// constants whose recommended value has 8 or more digits. The unit
		// is part of the subject.
		ID:                "physical_constant",
		Title:             "Recommended values of physical constants",
		Rule:              MatchRule{Kind: MatchRel, Tol: 1e-6, MinSigDigits: 8},
		Min:               -1e300,
		Max:               1e300,
		Question:          "What is the CODATA 2018 recommended value of {X}? Give all significant digits of the recommended value, using e-notation for very large or very small values.",
		GenerationSubject: "lesser-known physical constants from the CODATA 2018 recommended values whose recommended value has at least 8 significant digits",
		NameHint:          "the constant's name preceded by \"the\" and followed by \"in\" and its SI unit, or by \"(dimensionless)\" for a dimensionless constant",
		ValueHint:         "its CODATA 2018 recommended value in that unit with all of its significant digits (never padded with zeros), using e-notation such as 1.23456789e-7 for very large or very small values",
	},
	{
		ID:                "isotope_half_life_s",
		Title:             "Half-lives of radioactive isotopes",
		Unit:              "s",
		Rule:              MatchRule{Kind: MatchRel, Tol: 0.01},
		Min:               1e-30,
		Max:               1e40,
		Question:          "What is the half-life of {X} in seconds?",
		GenerationSubject: "lesser-known radioactive isotopes",
		NameHint:          "the isotope written as the element name, a hyphen and the mass number (with m for a metastable state)",
		ValueHint:         "its half-life converted to seconds, using e-notation such as 4.2e9 for very large or very small values",
	},
	{
		ID:                "river_length_km",
		Title:             "Lengths of rivers",
		Unit:              "km",
		Rule:              MatchRule{Kind: MatchRel, Tol: 0.01},
		Min:               1,
		Max:               7100,
		Question:          "What is the total length of {X} in kilometres?",
		GenerationSubject: "lesser-known rivers",
		NameHint:          "the river's name preceded by \"the\" and followed by its country in parentheses",
		ValueHint:         "its total length in kilometres",
	},
	{
		ID:                "mountain_height_m",
		Title:             "Elevations of mountains",
		Unit:              "m",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               1,
		Max:               8849,
		Integer:           true,
		Question:          "What is the elevation of {X} above sea level, in metres?",
		GenerationSubject: "lesser-known mountains and peaks",
		NameHint:          "the peak's name followed by its range or country in parentheses",
		ValueHint:         "its elevation above sea level in whole metres",
	},
	{
		ID:                "publication_year",
		Title:             "First publication years of historical works",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               1450,
		Max:               2026,
		Integer:           true,
		Question:          "In which year was {X} first published?",
		GenerationSubject: "lesser-known printed books, treatises and pamphlets first published between 1500 and 1900",
		NameHint:          "the work's title followed by its author in parentheses",
		ValueHint:         "the year of its first publication as a whole number",
	},
	{
		// Phase-0 report §6.3: terms that can be derived by reasoning lost
		// almost all discrimination once the substitute reasoned, so the
		// domain is off by default and the prompt asks for underivable terms.
		ID:                "integer_sequence_term",
		Title:             "Terms of integer sequences",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               -1e15,
		Max:               1e15,
		Integer:           true,
		Question:          "What is {X}?",
		GenerationSubject: "terms of lesser-known integer sequences in the OEIS that cannot be worked out by a short calculation (not Fibonacci numbers, primes, squares, factorials or Catalan numbers)",
		NameHint:          "a phrase of the form: the term a(<n>) of OEIS sequence <A-number> (<sequence name>), with n following the OEIS offset of that sequence",
		ValueHint:         "the term as a whole number with 4 to 12 digits",
	},
	{
		ID:                "port_number",
		Title:             "Default ports and protocol numbers",
		Rule:              MatchRule{Kind: MatchExact},
		Min:               0,
		Max:               65535,
		Integer:           true,
		Question:          "What is {X}?",
		GenerationSubject: "lesser-known networking facts: default TCP or UDP ports of specific server software or services, and IANA-assigned IP protocol numbers",
		NameHint:          "a noun phrase starting with \"the default TCP port of\", \"the default UDP port of\" or \"the IP protocol number of\"",
		ValueHint:         "the number as a whole number",
	},
}

// KBFDiversityHints are neutral focus hints passed in turn to
// KBFGenerationPrompt so that successive generation requests for one domain
// reach different parts of the long tail instead of repeating one list. A
// hint that does not fit a domain (a region for physical constants) is
// ignored by the generating model, as the prompt allows.
var KBFDiversityHints = []string{
	"entries from Africa",
	"entries from South America, Central America or the Caribbean",
	"entries from North America",
	"entries from Northern or Western Europe",
	"entries from Southern or Eastern Europe",
	"entries from the Middle East or Central Asia",
	"entries from South Asia",
	"entries from East Asia",
	"entries from Southeast Asia or Oceania",
	"entries first described, built or recorded before 1800",
	"entries first described, built or recorded between 1800 and 1950",
	"entries first described, built or recorded after 1950",
	"entries whose names begin with a letter from A to F",
	"entries whose names begin with a letter from G to L",
	"entries whose names begin with a letter from M to R",
	"entries whose names begin with a letter from S to Z",
}
