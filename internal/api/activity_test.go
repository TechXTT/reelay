package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TechXTT/reelay/internal/metadata"
	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/store"
)

type activityPage struct {
	Items []model.MediaRequest `json:"items"`
}

type addSeriesStub struct {
	requestSeriesStub
	series metadata.Series
}

func (s addSeriesStub) SearchSeries(context.Context, string) ([]metadata.Series, error) {
	return []metadata.Series{s.series}, nil
}

type addMovieStub struct{ recommendationMovieProvider }

func (addMovieStub) SearchMovies(context.Context, string, int) ([]metadata.Movie, error) {
	return []metadata.Movie{{TMDBID: 42, Title: "Direct Movie"}}, nil
}

func (f *authFixture) operator(t *testing.T, method, path string, body any, want int) []byte {
	t.Helper()
	rec := f.do(t, call{method: method, path: path, body: body, bearer: true})
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func (f *authFixture) activity(t *testing.T, query string) []model.MediaRequest {
	t.Helper()
	var page activityPage
	if err := json.Unmarshal(f.operator(t, http.MethodGet, "/api/v1/requests"+query, nil, http.StatusOK), &page); err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func titles(items []model.MediaRequest) string {
	var out []string
	for _, item := range items {
		out = append(out, item.Title)
	}
	return strings.Join(out, ",")
}

// backdate moves an item's creation into the past, as if it was added before.
func (f *authFixture) backdate(t *testing.T, table string, id int64, age time.Duration) {
	t.Helper()
	if _, err := f.st.Writer().Exec(`UPDATE `+table+` SET added_at=? WHERE id=?`, store.FormatTime(f.srv.clock.Now().Add(-age)), id); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyRequestListsAreArrays(t *testing.T) {
	f := newAuthFixture(t, nil)
	alice := f.login(t, "alice")
	for _, path := range []string{"/api/v1/requests", "/api/v1/requests?source=reelay", "/api/v1/requests?source=jellyfin",
		"/api/v1/requests?server_id=server&user_id=alice", "/api/v1/requests?server_id=server&user_id=alice&attention=true",
		"/api/v1/series", "/api/v1/movies", "/api/v1/queue", "/api/v1/history", "/api/v1/trials?server_id=server&user_id=alice",
		"/api/v1/search?q=x", "/api/v1/subtitles/coverage?server_id=server", "/api/v1/subtitles/jobs?server_id=server", "/api/v1/recommendations?server_id=server&user_id=alice&media_type=movie"} {
		if body := string(f.operator(t, http.MethodGet, path, nil, http.StatusOK)); !strings.Contains(body, `"items":[]`) && !strings.Contains(body, `"failures":[]`) || strings.Contains(body, `"items":null`) {
			t.Errorf("%s = %s", path, body)
		}
	}
	if body := f.member(t, alice, http.MethodGet, "/api/v1/requests", nil).Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Errorf("member requests = %s", body)
	}
}

func TestActivityListsDirectAdditionsAndRequestsOnce(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, nil)
	f.srv.series = addSeriesStub{series: metadata.Series{TVmazeID: 300, Title: "Direct Series", IMDBID: "tt300", AnimeSuggested: true}}
	f.srv.movies = addMovieStub{}
	root := t.TempDir()

	// Direct additions, one of each kind, through the operator's own endpoints.
	var series model.Series
	if err := json.Unmarshal(f.operator(t, http.MethodPost, "/api/v1/series", map[string]any{"query": "Direct Series", "tvmaze_id": 300, "root_folder": root}, http.StatusCreated), &series); err != nil {
		t.Fatal(err)
	}
	var movie model.Movie
	if err := json.Unmarshal(f.operator(t, http.MethodPost, "/api/v1/movies", map[string]any{"query": "Direct", "tmdb_id": 42, "root_folder": root}, http.StatusCreated), &movie); err != nil {
		t.Fatal(err)
	}
	// A title that exists only because a Jellyfin user requested it.
	alice, bob := f.login(t, "alice"), f.login(t, "bob")
	only := f.seedRecommendations(t, "alice", "movie", 77)
	if rec := f.member(t, alice, http.MethodPost, recPath(only[0]), map[string]any{"action_id": "a1", "action": "request"}); rec.Code != http.StatusOK {
		t.Fatalf("request = %d %s", rec.Code, rec.Body.String())
	}

	all := f.activity(t, "")
	if len(all) != 3 {
		t.Fatalf("activity = %s, want three titles", titles(all))
	}
	byKey := map[string]model.MediaRequest{}
	for _, item := range all {
		byKey[fmt.Sprintf("%s:%d", item.MediaType, item.TMDBID)] = item
		if item.UserID != "" || item.ServerID != "" || item.ID != 0 || item.AddedAt == nil || item.QualityProfile != "Default" || item.SubjectID == 0 {
			t.Errorf("title record = %+v", item)
		}
	}
	direct := byKey["movie:42"]
	if fmt.Sprint(direct.Sources) != "[reelay]" || len(direct.Requesters) != 0 || direct.State != "wanted" || direct.LastActivityAt == nil {
		t.Errorf("direct movie = %+v", direct)
	}
	if item := byKey["series:0"]; fmt.Sprint(item.Sources) != "[reelay]" || len(item.Requesters) != 0 || item.State != "waiting_metadata" {
		t.Errorf("direct series = %+v", item)
	}
	if item := byKey["movie:77"]; fmt.Sprint(item.Sources) != "[jellyfin]" || len(item.Requesters) != 1 || item.Requesters[0].DisplayName != "alice" {
		t.Errorf("Jellyfin request = %+v", item)
	}

	// Both entry points: two users ask for what an operator had already added.
	f.backdate(t, "series", series.ID, time.Hour)
	f.backdate(t, "movies", movie.ID, time.Hour)
	for user, cookie := range map[string]string{"alice": alice, "bob": bob} {
		rec := f.seedRecommendations(t, user, "movie", 42)[0]
		if got := f.member(t, cookie, http.MethodPost, recPath(rec), map[string]any{"action_id": "m-" + user, "action": "request"}); got.Code != http.StatusOK {
			t.Fatalf("overlapping movie = %d %s", got.Code, got.Body.String())
		}
	}
	rec := f.seedRecommendations(t, "alice", "series", 300)[0]
	if got := f.member(t, alice, http.MethodPost, recPath(rec), map[string]any{"action_id": "s-alice", "action": "request", "monitor_mode": "all"}); got.Code != http.StatusOK {
		t.Fatalf("overlapping series = %d %s", got.Code, got.Body.String())
	}
	if stored, err := f.st.Series().List(ctx); err != nil || len(stored) != 1 || stored[0].TMDBID != 300 || stored[0].MonitorMode != model.MonitorAll {
		t.Fatalf("series after an overlapping request = %+v, %v", stored, err)
	}
	all = f.activity(t, "")
	if len(all) != 3 {
		t.Fatalf("activity after overlapping requests = %s, want no duplicates", titles(all))
	}
	for _, item := range all {
		want := map[int]string{42: "[reelay jellyfin] 2", 300: "[reelay jellyfin] 1", 77: "[jellyfin] 1"}[item.TMDBID]
		if got := fmt.Sprintf("%v %d", item.Sources, len(item.Requesters)); got != want {
			t.Errorf("%s = %s, want %s", item.Title, got, want)
		}
	}
	if got := len(f.activity(t, "?source=reelay")); got != 2 {
		t.Errorf("source=reelay lists %d titles, want 2", got)
	}
	if got := len(f.activity(t, "?source=jellyfin")); got != 3 {
		t.Errorf("source=jellyfin lists %d titles, want 3", got)
	}
	perUser := f.activity(t, "?server_id=server&user_id=bob")
	if len(perUser) != 1 || perUser[0].ID == 0 || perUser[0].UserID != "bob" || fmt.Sprint(perUser[0].Sources) != "[reelay jellyfin]" || len(perUser[0].Requesters) != 1 {
		t.Errorf("bob's requests = %+v", perUser)
	}
	f.operator(t, http.MethodGet, "/api/v1/requests?source=other", nil, http.StatusBadRequest)
	f.operator(t, http.MethodGet, "/api/v1/requests?server_id=server", nil, http.StatusBadRequest)
	f.operator(t, http.MethodGet, "/api/v1/requests?source=reelay&server_id=server&user_id=bob", nil, http.StatusBadRequest)

	// Members keep seeing only their own requests, without operator fields.
	for _, path := range []string{"/api/v1/requests", "/api/v1/requests?source=all"} {
		var page activityPage
		body := f.member(t, bob, http.MethodGet, path, nil).Body.Bytes()
		if err := json.Unmarshal(body, &page); err != nil || len(page.Items) != 1 || page.Items[0].UserID != "bob" ||
			page.Items[0].Sources != nil || page.Items[0].Requesters != nil || page.Items[0].QualityProfile != "" {
			t.Errorf("bob at %s = %s", path, body)
		}
	}
	for _, c := range []call{{method: http.MethodGet, path: "/api/v1/requests?server_id=server&user_id=alice"},
		{method: http.MethodGet, path: fmt.Sprintf("/api/v1/movies/%d/diagnostics", movie.ID)},
		{method: http.MethodPost, path: fmt.Sprintf("/api/v1/series/%d/actions", series.ID), body: map[string]any{"action": "retry"}}} {
		if rec := f.member(t, bob, c.method, c.path, c.body); rec.Code != http.StatusForbidden {
			t.Errorf("member %s %s = %d", c.method, c.path, rec.Code)
		}
	}

	// A title that was deleted stays visible once, as its request.
	if err := f.st.Movies().Delete(ctx, movie.ID); err != nil {
		t.Fatal(err)
	}
	missing := 0
	for _, item := range f.activity(t, "?attention=true") {
		if item.TMDBID == 42 {
			missing++
			if item.State != "missing" || item.ID == 0 || len(item.Requesters) != 2 || fmt.Sprint(item.Sources) != "[jellyfin]" {
				t.Errorf("deleted title = %+v", item)
			}
		}
	}
	if missing != 1 {
		t.Errorf("deleted title is listed %d times", missing)
	}
}

func TestActivityMarksDirectSeriesInJellyfinByIMDb(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, nil)
	profile, _ := f.st.Profiles().Default(ctx)
	if _, err := f.st.Series().Create(ctx, model.Series{Title: "Direct", TVmazeID: 5, IMDBID: "tt5", ProfileID: profile.ID, RootFolder: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Recommendations().UpsertItems(ctx, []model.JellyfinItem{{ServerID: "server", ItemID: "abc", MediaType: "series", IMDBID: "tt5", Title: "Direct", Present: true},
		{ServerID: "server", ItemID: "other", MediaType: "series", Title: "No ids", Present: true}}, "sync"); err != nil {
		t.Fatal(err)
	}
	items := f.activity(t, "")
	if len(items) != 1 || !items[0].Available || !strings.HasSuffix(items[0].JellyfinURL, "id=abc") {
		t.Fatalf("activity = %+v", items)
	}
}

func TestDirectTitlesHaveDiagnostics(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, nil)
	profile, _ := f.st.Profiles().Default(ctx)
	series, err := f.st.Series().Create(ctx, model.Series{Title: "Direct", TVmazeID: 5, ProfileID: profile.ID, RootFolder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	episode, err := f.st.Episodes().Create(ctx, model.Episode{SeriesID: series.ID, Season: 1, Number: 1, State: model.StateFailed, LastError: "1 candidates, 1 rejected"}, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	release, err := f.st.Releases().Upsert(ctx, model.StoredRelease{Indexer: "fixture", RawTitle: "Direct - 05", InfoHash: "abc", Magnet: "magnet:?xt=urn:btih:abc", ParsedJSON: "{}"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Decisions().ReplaceCandidates(ctx, model.SubjectEpisode, episode.ID, []model.CandidateEvaluation{{SubjectType: model.SubjectEpisode,
		SubjectID: episode.ID, ReleaseID: release.ID, ReasonCode: "wrong_item", Reason: "wrong episode"}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{fmt.Sprintf("/api/v1/series/%d/diagnostics", series.ID), fmt.Sprintf("/api/v1/episodes/%d/diagnostics", episode.ID)} {
		var got struct {
			Subjects []struct {
				Error      string                  `json:"error"`
				History    []model.StateTransition `json:"history"`
				Candidates []struct {
					Evaluation model.CandidateEvaluation `json:"evaluation"`
				} `json:"candidates"`
			} `json:"subjects"`
		}
		if err := json.Unmarshal(f.operator(t, http.MethodGet, path, nil, http.StatusOK), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Subjects) != 1 || got.Subjects[0].Error == "" || len(got.Subjects[0].History) != 1 || len(got.Subjects[0].Candidates) != 1 || got.Subjects[0].Candidates[0].Evaluation.Reason != "wrong episode" {
			t.Errorf("%s = %+v", path, got)
		}
	}
	f.operator(t, http.MethodGet, "/api/v1/series/999/diagnostics", nil, http.StatusNotFound)

	// Collections inside diagnostics are arrays even when nothing was recorded.
	if _, err := f.st.Writer().Exec(`DELETE FROM state_transitions; DELETE FROM candidate_evaluations`); err != nil {
		t.Fatal(err)
	}
	if body := string(f.operator(t, http.MethodGet, fmt.Sprintf("/api/v1/series/%d/diagnostics", series.ID), nil, http.StatusOK)); !strings.Contains(body, `"history":[],"candidates":[]`) {
		t.Errorf("diagnostics without history = %s", body)
	}
}

func TestAnimeSuggestionAndManualOverride(t *testing.T) {
	ctx := context.Background()
	f := newAuthFixture(t, nil)
	add := func(tvmazeID int, body map[string]any, suggested bool) model.Series {
		f.srv.series = addSeriesStub{series: metadata.Series{TVmazeID: tvmazeID, Title: fmt.Sprint("Show ", tvmazeID), AnimeSuggested: suggested}}
		body["query"], body["root_folder"] = "show", t.TempDir()
		var created model.Series
		if err := json.Unmarshal(f.operator(t, http.MethodPost, "/api/v1/series", body, http.StatusCreated), &created); err != nil {
			t.Fatal(err)
		}
		return created
	}
	if !add(1, map[string]any{}, true).IsAnime || add(2, map[string]any{}, false).IsAnime {
		t.Error("without a choice the suggestion should apply")
	}
	if add(3, map[string]any{"is_anime": false}, true).IsAnime || !add(4, map[string]any{"is_anime": true}, false).IsAnime {
		t.Error("an explicit choice should win over the suggestion")
	}
	f.operator(t, http.MethodPost, "/api/v1/series", map[string]any{"query": "show", "root_folder": "x"}, http.StatusConflict)

	series := add(5, map[string]any{}, false)
	for number := 1; number <= 2; number++ {
		if _, err := f.st.Episodes().Create(ctx, model.Episode{SeriesID: series.ID, Season: 1, Number: number}, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	for _, anime := range []bool{true, false} {
		f.operator(t, http.MethodPatch, fmt.Sprintf("/api/v1/series/%d", series.ID), map[string]any{"is_anime": anime}, http.StatusOK)
		episode, err := f.st.Episodes().BySeriesNumber(ctx, series.ID, 1, 2)
		if want := map[bool]int{true: 2, false: 0}[anime]; err != nil || episode.AbsoluteNumber != want {
			t.Errorf("anime=%v gives absolute number %d, want %d (%v)", anime, episode.AbsoluteNumber, want, err)
		}
	}
}
