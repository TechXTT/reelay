package langcode

import (
	"slices"
	"testing"
)

func TestNormalizeTreatsEveryNamingOfALanguageAsOne(t *testing.T) {
	var cases = map[string][]string{
		"eng": {"eng", "en", "EN", " Eng ", "en-US", "en_GB", "English"},
		"por": {"por", "pt", "pt-PT", "Portuguese"},
		"pob": {"pob", "pt-BR", "pt_br"},
		"fre": {"fre", "fra", "fr", "fr-CA"},
		"ger": {"ger", "deu", "de"},
		"chi": {"chi", "zho", "zh", "zh-Hans"},
		"heb": {"heb", "he", "iw"},
		"und": {"", " ", "und", "unknown", "mul"},
		"fil": {"fil", "fil-PH"},
	}

	for want, values := range cases {
		for _, value := range values {
			if got := Normalize(value); got != want {
				t.Errorf("Normalize(%q) = %q, want %q", value, got, want)
			}
		}
	}
	if got := NormalizeAll([]string{"pt", "por", "en", "eng", ""}); !slices.Equal(got, []string{"por", "eng", "und"}) {
		t.Errorf("NormalizeAll = %v", got)
	}
}

func TestRequestableRejectsValuesThatNameNoLanguage(t *testing.T) {
	for _, value := range []string{"", "und", "xx", "klingonese", "e1g", "commentary track"} {
		if code, ok := Requestable(value); ok {
			t.Errorf("Requestable(%q) = %q, want rejection", value, code)
		}
	}
	if code, ok := Requestable("en"); !ok || code != "eng" {
		t.Errorf("Requestable(en) = %q, %v", code, ok)
	}
}
