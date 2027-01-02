package parser

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TechXTT/reelay/internal/model"
)

// ResolveAnime finds the absolute number in names that carry it without a
// marker, which Parse cannot tell apart from a title that ends in a number:
// "Show 05", "Show Episode 5", "Show (01-13)".
//
// It only acts when what precedes the number is exactly one of the wanted
// titles and the whole is not, so "Mob Psycho 100" and "Show 2" are left alone.
func ResolveAnime(p Parsed, titles []string) Parsed {
	if p.Title == "" || p.HasEpisodeInfo() {
		return p
	}
	isTitle := func(value string) bool {
		normalized := NormalizeForMatch(value)
		return normalized != "" && slices.ContainsFunc(titles, func(title string) bool { return NormalizeForMatch(title) == normalized })
	}
	if isTitle(p.TitleRaw) {
		return p
	}
	first, last, head := 0, 0, ""
	if m := reBareRange.FindStringSubmatch(p.TitleRaw); m != nil {
		head, first, last = m[1], atoi(m[2]), atoi(m[3])
		if last <= first || !plausibleAbsolute(last) {
			return p
		}
	} else if m := reBareNumber.FindStringSubmatch(p.TitleRaw); m != nil {
		head, first = m[1], atoi(m[2]+m[3])
	}
	if !plausibleAbsolute(first) || !isTitle(head) {
		return p
	}
	p.TitleRaw = cleanTitleRaw(head)
	p.Title = NormalizeTitle(p.TitleRaw)
	p.AbsoluteEp, p.AbsoluteEnd = first, last
	return p
}

var (
	reBareRange = regexp.MustCompile(`^(.+?)[\s(]+(\d{2,4})\s?[-~]\s?(\d{2,4})$`)
	// A single digit is accepted only after the word "episode": "Show 2" is a
	// sequel far more often than an episode.
	reBareNumber = regexp.MustCompile(`(?i)^(.+?)\s+(?:(?:episode|ep)\s?(\d{1,4})|(\d{2,4})(?:v\d)?)$`)
)

// CoversNumber reports whether the release contains one episode of a series,
// and explains a refusal. For anime it also understands absolute numbering.
//
// A number next to a season ("S2 - 13") can count from the start of that season
// or of the series. It is used only when one reading is possible; the wrong
// episode is worse than none.
func (p Parsed) CoversNumber(ep model.EpisodeNumber, anime bool) (bool, string) {
	if !anime || p.AbsoluteEp == 0 || len(p.Episodes) > 0 {
		if p.CoversEpisode(ep.Season, ep.Episode) {
			return true, ""
		}
		return false, fmt.Sprintf("release covers S%02d%s, wanted S%02dE%02d",
			p.Season, formatEpisodes(p.Episodes), ep.Season, ep.Episode)
	}
	first, last := p.AbsoluteEp, max(p.AbsoluteEp, p.AbsoluteEnd)
	within := func(number int) bool { return number >= first && number <= last }
	label := fmt.Sprintf("absolute episode %d", first)
	if last > first {
		label = fmt.Sprintf("absolute episodes %d-%d", first, last)
	}
	if p.Season == 0 {
		switch {
		case ep.Absolute <= 0:
			return false, fmt.Sprintf("%s cannot be checked: S%02dE%02d has no known absolute number", label, ep.Season, ep.Episode)
		case !within(ep.Absolute):
			return false, fmt.Sprintf("%s does not match wanted %d", label, ep.Absolute)
		}
		return true, ""
	}
	if p.SeasonEnd > 0 || p.Season != ep.Season {
		return false, fmt.Sprintf("release covers S%02d, wanted S%02dE%02d", p.Season, ep.Season, ep.Episode)
	}
	offset := ep.Absolute - ep.Episode
	inSeason := last <= offset || (ep.SeasonSize > 0 && last <= ep.SeasonSize) || (ep.Absolute > 0 && offset == 0)
	absolute := offset > 0 && first > offset && (ep.SeasonSize == 0 || last <= offset+ep.SeasonSize)
	switch {
	case ep.Absolute <= 0 || inSeason == absolute:
		return false, fmt.Sprintf("%s in S%02d is ambiguous: it may count from the season or from the series", label, p.Season)
	case inSeason && within(ep.Episode), absolute && within(ep.Absolute):
		return true, ""
	}
	return false, fmt.Sprintf("%s in S%02d does not match wanted S%02dE%02d", label, p.Season, ep.Season, ep.Episode)
}

// matchAbsolute applies the checks a release needs when its only identity
// besides the title is an absolute number. The title match tolerates typos, but
// a digit is never a typo: "Show 2" is another season of "Show". The same goes
// for a year in the title, which marks a remake.
func matchAbsolute(p Parsed, matched string, year int) MatchResult {
	if !slices.Equal(numberWords(NormalizeForMatch(p.Title)), numberWords(matched)) {
		return matchNo("title %q names a different season or sequel", p.Title)
	}
	if diff := p.TitleYear - year; p.TitleYear > 0 && year > 0 && (diff > 1 || diff < -1) {
		return matchNo("year %d does not match the series year %d", p.TitleYear, year)
	}
	return matchOK()
}

func numberWords(title string) []string {
	return slices.DeleteFunc(strings.Fields(title), func(word string) bool { return !strings.ContainsAny(word, "0123456789") })
}
