package parser

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TechXTT/reelay/internal/model"
)

// wantAnime is episode number of a season whose first episode follows offset others.
func wantAnime(title string, season, number, offset, size int) model.Wanted {
	return model.Wanted{Kind: model.SubjectEpisode, Title: title, Season: season, Episode: number,
		AbsoluteEp: offset + number, SeasonSize: size, IsAnime: true}
}

func checkMatch(t *testing.T, name string, want model.Wanted, ok bool) {
	t.Helper()
	got := Matches(Parse(name), want)
	if got.OK != ok {
		t.Errorf("%q against S%02dE%02d (#%d): match %v, want %v (%s)", name, want.Season, want.Episode, want.AbsoluteEp, got.OK, ok, got.Reason)
	}
	if !got.OK && got.Reason == "" {
		t.Errorf("%q was rejected without a reason", name)
	}
}

// The reported case: a 13-episode anime whose releases never say SxxExx.
func TestThirteenEpisodeAnimeMatchesEveryNumberingStyle(t *testing.T) {
	styles := []string{"[SubsPlease] Night Harbor - %02d (1080p) [ABCD1234].mkv", "[Grp]_Night_Harbor_-_%02dv2_[1080p]",
		"[Grp] Night Harbor %02d [1080p]", "Night.Harbor.%02d.1080p.WEB-DL.x264-GRP", "[Grp] Night Harbor - E%02d [1080p]",
		"Night Harbor Episode %d 1080p WEB", "[Grp] Night Harbor - %02d - The Long Night [1080p]", "[Grp] Night Harbor [%02d][1080p]"}
	for _, style := range styles {
		for episode := 1; episode <= 13; episode++ {
			for wanted := 1; wanted <= 13; wanted++ {
				checkMatch(t, fmt.Sprintf(style, episode), wantAnime("Night Harbor", 1, wanted, 0, 13), episode == wanted)
			}
		}
	}
}

func TestAnimeKeepsStrictTitles(t *testing.T) {
	want := wantAnime("Night Harbor Chronicle", 1, 5, 0, 13)
	want.Year = 2011
	for name, ok := range map[string]bool{
		"[G] Night Harbor Chronicle - 05 [1080p]":         true,
		"[G] Night Harbour Chronicle - 05 [1080p]":        true, // a typo
		"[G] Night Harbor Chronicle (2011) - 05 [1080p]":  true,
		"[G] Night Harbor Chronicle 2 - 05 [1080p]":       false, // a sequel, two edits away
		"[G] Night Harbor Chronicle (1999) - 05 [1080p]":  false, // the original of a remake
		"[G] Night Harbor Chronicle OVA - 05 [1080p]":     false,
		"[G] Night Harbor - 05 [1080p]":                   false,
		"[G] Night Harbor Chronicle - 12.5 [1080p]":       false,
		"[G] Night Harbor Chronicle - 05 5.1 AAC [1080p]": true,
	} {
		checkMatch(t, name, want, ok)
	}
	recap := wantAnime("Night Harbor Chronicle", 1, 12, 0, 13)
	checkMatch(t, "[G] Night Harbor Chronicle - 12.5 [1080p]", recap, false)
	// Titles that end in a number keep it.
	checkMatch(t, "[G] Mob Psycho 100 [1080p]", wantAnime("Mob Psycho", 1, 100, 0, 120), true)
	checkMatch(t, "[G] Mob Psycho 100 [1080p]", wantAnime("Mob Psycho 100", 1, 12, 0, 12), false)
	checkMatch(t, "[G] Mob Psycho 100 - 05 [1080p]", wantAnime("Mob Psycho 100", 1, 5, 0, 12), true)
	checkMatch(t, "[G] Mob Psycho 100 05 [1080p]", wantAnime("Mob Psycho 100", 1, 5, 0, 12), true)
}

func TestAbsoluteNumbersAcrossSeasons(t *testing.T) {
	s1e5, s2e5, s2e1 := wantAnime("Frieren", 1, 5, 0, 12), wantAnime("Frieren", 2, 5, 12, 12), wantAnime("Frieren", 2, 1, 12, 12)
	for _, tc := range []struct {
		name string
		want model.Wanted
		ok   bool
	}{
		{"[G] Frieren - 05 [1080p]", s1e5, true},
		{"[G] Frieren - 05 [1080p]", s2e5, false},
		{"[G] Frieren - 17 [1080p]", s2e5, true},
		// Within a season the small number cannot be a series count.
		{"[G] Frieren S2 - 05 [1080p]", s2e5, true},
		{"[G] Frieren S2 - 05 [1080p]", s1e5, false},
		{"[G] Frieren S2 - 13 [1080p]", s2e1, true}, // season 2 has only 12 episodes
		{"[G] Frieren S2 - 13 [1080p]", wantAnime("Frieren", 2, 1, 12, 24), false},
		{"[G] Frieren S2 - 13 [1080p]", wantAnime("Frieren", 2, 13, 12, 24), false},
		// SxxExx decides over an absolute number, as it does for the importer.
		{"[G] Frieren S02E05 - 017 [1080p]", s2e5, true},
		{"[G] Frieren S02E06 - 017 [1080p]", s2e5, false},
		{"Frieren.S02.1080p.BluRay.x265", s2e5, true},
	} {
		checkMatch(t, tc.name, tc.want, tc.ok)
	}
	if got := Matches(Parse("[G] Frieren S2 - 13 [1080p]"), wantAnime("Frieren", 2, 13, 12, 24)); !strings.Contains(got.Reason, "ambiguous") {
		t.Errorf("reason = %q", got.Reason)
	}
	unknown := s2e5
	unknown.AbsoluteEp = 0
	checkMatch(t, "[G] Frieren - 17 [1080p]", unknown, false)
	checkMatch(t, "[G] Frieren S2 - 05 [1080p]", unknown, false)
	regular := s1e5
	regular.IsAnime = false
	checkMatch(t, "[G] Frieren - 05 [1080p]", regular, false)
	checkMatch(t, "[G] Frieren 05 [1080p]", regular, false)
}

func TestAnimeBatchesCoverTheirRange(t *testing.T) {
	for _, name := range []string{"[G] Frieren - 01-13 [1080p]", "[G] Frieren - 01 ~ 13 [1080p]", "[G] Frieren (01-13) [1080p]",
		"[G] Frieren 01-13 [1080p]", "[G] Frieren - 01 - 13 [1080p]", "[G] Frieren S1 - 01-13 [1080p]"} {
		checkMatch(t, name, wantAnime("Frieren", 1, 1, 0, 26), true)
		checkMatch(t, name, wantAnime("Frieren", 1, 13, 0, 26), true)
		checkMatch(t, name, wantAnime("Frieren", 1, 14, 0, 26), false)
		want := wantAnime("Frieren", 1, 2, 0, 26)
		for _, number := range []int{2, 3, 13, 14} {
			want.WantedNumbers = append(want.WantedNumbers, model.EpisodeNumber{Season: 1, Episode: number, Absolute: number, SeasonSize: 26})
		}
		if got := WantedEpisodesCovered(NewMatcher(want).Resolve(Parse(name)), want); got != 3 {
			t.Errorf("%q covers %d wanted episodes, want 3", name, got)
		}
	}
}
