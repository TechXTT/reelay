// Package langcode maps the ways a subtitle track can name its language onto
// one code, so "en", "eng", "en-US" and "English" compare equal.
//
// The canonical form is the ISO 639-2/B three-letter code. That is what
// Jellyfin stores in a library's download languages and passes to subtitle
// providers, and what subtitle jobs have always been keyed by.
package langcode

import "strings"

// Undetermined is the canonical code of a track without a usable language.
const Undetermined = "und"

// Brazilian Portuguese is the one regional variant with its own code: Jellyfin
// and subtitle providers treat "pob" as a language separate from "por".
const brazilianPortuguese = "pob"

var canonical = buildCanonical()

func buildCanonical() map[string]string {
	var codes = map[string]string{
		"": Undetermined, "und": Undetermined, "unk": Undetermined, "unknown": Undetermined, "undetermined": Undetermined,
		"mis": Undetermined, "mul": Undetermined, "zxx": Undetermined,
		"pob": brazilianPortuguese, "pt-br": brazilianPortuguese, "por-br": brazilianPortuguese,
		"brazilian": brazilianPortuguese, "brazilian portuguese": brazilianPortuguese, "portuguese (brazil)": brazilianPortuguese,
		// Withdrawn codes that older files still carry.
		"iw": "heb", "in": "ind", "ji": "yid", "scr": "hrv", "scc": "srp",
	}

	for _, language := range languages {
		for _, alias := range []string{language.bibliographic, language.terminological, language.alpha2, strings.ToLower(language.name)} {
			if alias != "" {
				codes[alias] = language.bibliographic
			}
		}
	}
	return codes
}

// Normalize returns the canonical code for a track or provider language. A
// region or script suffix is ignored, except for Brazilian Portuguese. A value
// it does not recognize is returned in lower case, so that it still equals
// itself but never matches another language.
func Normalize(value string) string {
	value = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "_", "-")
	if code, ok := canonical[value]; ok {
		return code
	}
	if base, _, found := strings.Cut(value, "-"); found {
		if code, ok := canonical[base]; ok {
			return code
		}
		if isThreeLetters(base) {
			return base
		}
	}
	return value
}

// Requestable normalizes a language that someone asks for. It reports false
// when the value does not name one language a provider can search for.
func Requestable(value string) (string, bool) {
	code := Normalize(value)
	return code, code != Undetermined && isThreeLetters(code)
}

// NormalizeAll normalizes values and drops duplicates, keeping their order.
func NormalizeAll(values []string) []string {
	var seen = make(map[string]bool, len(values))
	var codes = make([]string, 0, len(values))

	for _, value := range values {
		code := Normalize(value)
		if !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	return codes
}

func isThreeLetters(value string) bool {
	if len(value) != 3 {
		return false
	}
	for _, char := range value {
		if char < 'a' || char > 'z' {
			return false
		}
	}
	return true
}
