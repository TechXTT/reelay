package model

import "testing"

func TestAbsoluteNumbers(t *testing.T) {
	season := func(number, first, last int) (out []Episode) {
		for i := first; i <= last; i++ {
			out = append(out, Episode{Season: number, Number: i})
		}
		return out
	}
	join := func(parts ...[]Episode) (out []Episode) {
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}
	for name, tc := range map[string]struct {
		episodes []Episode
		want     map[[2]int]int // 0 means no number
		count    int
	}{
		"one season":               {season(1, 1, 13), map[[2]int]int{{1, 1}: 1, {1, 13}: 13}, 13},
		"seasons restart":          {join(season(2, 1, 12), season(1, 1, 12)), map[[2]int]int{{2, 1}: 13, {2, 12}: 24}, 24},
		"seasons continue":         {join(season(1, 1, 12), season(2, 13, 24)), map[[2]int]int{{2, 13}: 13, {2, 24}: 24}, 24},
		"specials are not counted": {join(season(0, 1, 3), season(1, 0, 12), season(2, 1, 2)), map[[2]int]int{{0, 1}: 0, {1, 0}: 0, {1, 1}: 1, {2, 1}: 13}, 14},
		"gap inside a season":      {join(season(1, 1, 5), season(1, 7, 12), season(2, 1, 3)), map[[2]int]int{{1, 5}: 5, {1, 7}: 0, {2, 1}: 0}, 5},
		"missing season":           {join(season(1, 1, 5), season(3, 1, 3)), map[[2]int]int{{3, 1}: 0}, 5},
		"odd season start":         {join(season(1, 1, 12), season(2, 3, 5)), map[[2]int]int{{2, 3}: 0}, 12},
		"duplicate":                {join(season(1, 1, 3), season(1, 3, 4)), map[[2]int]int{{1, 3}: 3, {1, 4}: 0}, 3},
		"first episode unknown":    {season(1, 2, 5), map[[2]int]int{{1, 2}: 0}, 0},
		"empty":                    {nil, nil, 0},
	} {
		got := AbsoluteNumbers(tc.episodes)
		if len(got) != tc.count {
			t.Errorf("%s: %d numbered, want %d", name, len(got), tc.count)
		}
		for key, number := range tc.want {
			if got[key] != number {
				t.Errorf("%s: S%02dE%02d = %d, want %d", name, key[0], key[1], got[key], number)
			}
		}
	}
}
