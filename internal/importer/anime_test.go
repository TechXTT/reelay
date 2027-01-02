package importer

import (
	"testing"

	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/parser"
)

func TestAnimeFilesLandOnTheirEpisode(t *testing.T) {
	var episodes []model.Episode
	for number := 1; number <= 12; number++ {
		episodes = append(episodes, model.Episode{ID: int64(number), Season: 1, Number: number, AbsoluteNumber: number},
			model.Episode{ID: int64(100 + number), Season: 2, Number: number, AbsoluteNumber: 12 + number})
	}
	sizes := model.SeasonSizes(episodes)
	for _, tc := range []struct {
		file, release string
		anime         bool
		want          int64 // 0 means the file is left alone
	}{
		{"[G] Night Harbor - 05 [1080p].mkv", "[G] Night Harbor - 01-12 [1080p]", true, 5},
		{"[G] Night Harbor - 17 [1080p].mkv", "[G] Night Harbor - 13-24 [1080p]", true, 105},
		{"Night Harbor 05 [1080p].mkv", "[G] Night Harbor - 01-12 [1080p]", true, 5},
		{"[G] Night Harbor S2 - 05 [1080p].mkv", "[G] Night Harbor S2 [1080p]", true, 105},
		// The release names the season, the file only the number in it.
		{"[G] Night Harbor - 05.mkv", "[G] Night Harbor S02 [1080p]", true, 105},
		{"[G] Night Harbor - 12.5 [1080p].mkv", "[G] Night Harbor - 01-12 [1080p]", true, 0},
		{"[G] Night Harbor - NCOP [1080p].mkv", "[G] Night Harbor - 01-12 [1080p]", true, 0},
		{"Night.Harbor.S02E05.1080p.mkv", "Night Harbor S02 1080p", true, 105},
		{"[G] Night Harbor - 05 [1080p].mkv", "Night Harbor S01 1080p", false, 0},
	} {
		release := parser.ResolveAnime(parser.Parse(tc.release), []string{"Night Harbor"})
		parsed := parseSource(tc.file, release, func(p parser.Parsed) parser.Parsed { return parser.ResolveAnime(p, []string{"Night Harbor"}) })
		got, ok := matchingEpisode(parsed, episodes, false, func(p parser.Parsed, episode model.Episode) bool {
			covered, _ := p.CoversNumber(episode.Numbering(sizes[episode.Season]), tc.anime)
			return covered
		})
		if ok != (tc.want != 0) || got.ID != tc.want {
			t.Errorf("%q from %q landed on %d (%v), want %d", tc.file, tc.release, got.ID, ok, tc.want)
		}
	}
}
