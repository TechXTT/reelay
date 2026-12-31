package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/TechXTT/reelay/internal/store"
)

// subtitleHarness drives the subtitle endpoints the way the web view and the
// Jellyfin plugin do, over HTTP and with their JSON.
type subtitleHarness struct {
	t       *testing.T
	handler http.Handler
	store   *store.Store
}

func newSubtitleHarness(t *testing.T) *subtitleHarness {
	t.Helper()
	srv, st := newTestServer(t, nil)
	return &subtitleHarness{t: t, handler: srv.Handler(), store: st}
}

func (h *subtitleHarness) call(method, path string, body any, wantStatus int, into any) {
	h.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		h.t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		h.t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			h.t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
	}
}

func subtitleSource(id string, languages ...string) map[string]any {
	status := "present"
	if len(languages) == 0 {
		status = "missing"
	}
	return map[string]any{"media_source_id": id, "item_id": id, "media_type": "movie", "library": "Movies", "title": "Movie " + id,
		"status": status, "subtitle_languages": languages, "fingerprint": "file-" + id}
}

// audit reports a complete coverage pass, as the plugin does.
func (h *subtitleHarness) audit(sources ...map[string]any) (queued int) {
	h.t.Helper()
	var result struct {
		Queued int `json:"queued"`
	}
	h.call(http.MethodPost, "/api/v1/integrations/jellyfin/subtitle-coverage", map[string]any{"server_id": "srv", "sync_token": h.t.Name() + "-pass",
		"complete": true, "items": sources, "providers": []string{"Open Subtitles"}}, http.StatusOK, &result)
	return result.Queued
}

func (h *subtitleHarness) request(language string, ids ...string) int {
	h.t.Helper()
	var result struct {
		Queued int `json:"queued"`
	}
	h.call(http.MethodPost, "/api/v1/subtitles/batches", map[string]any{"server_id": "srv", "language": language, "media_source_ids": ids, "limit": 25}, http.StatusOK, &result)
	return result.Queued
}

func (h *subtitleHarness) lease() []store.SubtitleLeasedJob {
	h.t.Helper()
	var result store.SubtitleLease
	h.call(http.MethodPost, "/api/v1/integrations/jellyfin/subtitle-jobs/lease", map[string]any{"server_id": "srv"}, http.StatusOK, &result)
	return result.Jobs
}

func (h *subtitleHarness) leaseOne(kind, language string) store.SubtitleLeasedJob {
	h.t.Helper()
	jobs := h.lease()
	if len(jobs) != 1 || jobs[0].Kind != kind || jobs[0].Language != language {
		h.t.Fatalf("leased %+v, want one %s job for %s", jobs, kind, language)
	}
	return jobs[0]
}

func (h *subtitleHarness) report(job store.SubtitleLeasedJob, outcome string, coverage map[string]any) {
	h.t.Helper()
	var result struct {
		Applied int `json:"applied"`
	}
	h.call(http.MethodPost, "/api/v1/integrations/jellyfin/subtitle-jobs/results", map[string]any{"server_id": "srv", "results": []any{map[string]any{
		"job_id": job.ID, "lease_token": job.LeaseToken, "outcome": outcome, "coverage": coverage}}}, http.StatusOK, &result)
	if result.Applied != 1 {
		h.t.Fatalf("outcome %s for job %d was not applied", outcome, job.ID)
	}
}

// languages returns the state of each language of one source.
func (h *subtitleHarness) languages(id, asked string) map[string]store.SubtitleLanguageState {
	h.t.Helper()
	var page struct {
		Items []store.SubtitleCoverage `json:"items"`
	}
	h.call(http.MethodGet, "/api/v1/subtitles/coverage?server_id=srv&language="+asked, nil, http.StatusOK, &page)
	for _, item := range page.Items {
		if item.MediaSourceID != id {
			continue
		}
		states := make(map[string]store.SubtitleLanguageState)
		for _, state := range item.Languages {
			states[state.Language] = state
		}
		return states
	}
	h.t.Fatalf("source %s is not listed", id)
	return nil
}

func (h *subtitleHarness) wantStates(id, asked string, want map[string]string) {
	h.t.Helper()
	got := h.languages(id, asked)
	if len(got) != len(want) {
		h.t.Fatalf("languages = %+v, want %v", got, want)
	}
	for language, state := range want {
		if got[language].State != state {
			h.t.Fatalf("%s is %q, want %q (all %+v)", language, got[language].State, state, got)
		}
	}
}

// makeDue moves scheduled work to now instead of waiting for its delay.
func (h *subtitleHarness) makeDue() {
	h.t.Helper()
	if _, err := h.store.Writer().Exec(`UPDATE subtitle_jobs SET next_attempt_at='2000-01-01T00:00:00Z' WHERE next_attempt_at IS NOT NULL`); err != nil {
		h.t.Fatal(err)
	}
}

// The reported bug: Portuguese subtitles made English impossible to request.
func TestMovieWithPortugueseSubtitlesCanRequestEnglish(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))

	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "missing"})
	if !h.languages("m1", "eng")["eng"].Requestable || h.languages("m1", "eng")["por"].Requestable {
		t.Fatalf("only English should be requestable: %+v", h.languages("m1", "eng"))
	}
	if queued := h.request("eng", "m1"); queued != 1 {
		t.Fatalf("queued %d, want 1", queued)
	}
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "requested"})

	// Another audit still sees only Portuguese; it must not close the request.
	h.audit(subtitleSource("m1", "por"))
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "requested"})

	job := h.leaseOne("download", "eng")
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "downloading"})
	h.report(job, "downloaded", subtitleSource("m1", "por"))
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "downloading"})
	h.makeDue()
	h.report(h.leaseOne("verify", "eng"), "confirmed", subtitleSource("m1", "por", "eng"))
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "available"})
	if queued := h.request("eng", "m1"); queued != 0 {
		t.Fatal("an available language was queued again")
	}
}

func TestSeveralMissingLanguagesAreIndependent(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))
	for _, language := range []string{"eng", "spa", "bul"} {
		if queued := h.request(language, "m1"); queued != 1 {
			t.Fatalf("%s queued %d, want 1", language, queued)
		}
	}

	h.report(h.leaseOne("download", "eng"), "downloaded", subtitleSource("m1", "por"))
	// English still waits for Jellyfin to list it; Spanish does not wait for English.
	h.report(h.leaseOne("download", "spa"), "failed", subtitleSource("m1", "por"))
	h.leaseOne("download", "bul")
	h.wantStates("m1", "fre", map[string]string{"por": "available", "eng": "downloading", "spa": "failed", "bul": "downloading", "fre": "missing"})

	// English appearing closes nothing else.
	h.audit(subtitleSource("m1", "por", "eng"))
	h.wantStates("m1", "", map[string]string{"por": "available", "eng": "available", "spa": "failed", "bul": "downloading"})
}

func TestDuplicateRequestsForOneLanguageQueueOnce(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))
	if first, second, alias := h.request("eng", "m1"), h.request("eng", "m1"), h.request("en", "m1"); first != 1 || second != 0 || alias != 0 {
		t.Fatalf("queued %d, %d and %d, want 1, 0 and 0", first, second, alias)
	}
	if queued := h.request("pt", "m1"); queued != 0 {
		t.Fatal("pt was queued although por is available")
	}
	h.leaseOne("download", "eng")
	if queued := h.request("eng", "m1"); queued != 0 {
		t.Fatal("a running download was queued again")
	}
	if jobs := h.lease(); len(jobs) != 0 {
		t.Fatalf("a duplicate job was leased: %+v", jobs)
	}
}

// A database from before normalization can hold a job as fra.
func TestStoredLanguageSpellingsStillMatch(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))
	h.request("fre", "m1")
	if _, err := h.store.Writer().Exec(`UPDATE subtitle_jobs SET language='fra'; UPDATE subtitle_coverage SET subtitle_languages='["pt"]'`); err != nil {
		t.Fatal(err)
	}
	if h.request("fre", "m1") != 0 || h.request("fr", "m1") != 0 || h.request("por", "m1") != 0 {
		t.Fatal("another spelling of a stored language was queued")
	}
	h.wantStates("m1", "fra", map[string]string{"por": "available", "fre": "requested"})
	job := h.leaseOne("download", "fre")
	h.report(job, "stale", nil)
	h.audit(subtitleSource("m1", "por"))
	if h.request("fre", "m1") != 1 {
		t.Fatal("a finished job stored as fra blocked a new request")
	}
	var count int
	if err := h.store.Writer().QueryRow(`SELECT COUNT(*) FROM subtitle_jobs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("jobs = %d, %v, want the one row reused", count, err)
	}
}

func TestFailedLanguageCanBeRetried(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))
	h.request("eng", "m1")
	job := h.leaseOne("download", "eng")
	h.report(job, "failed", subtitleSource("m1", "por"))

	state := h.languages("m1", "eng")["eng"]
	if state.State != "failed" || !state.Retryable || state.JobID != job.ID {
		t.Fatalf("english = %+v, want a retryable failure", state)
	}
	path := "/api/v1/subtitles/jobs/" + strconv.FormatInt(job.ID, 10) + "/actions"
	h.call(http.MethodPost, path, map[string]any{"action": "retry"}, http.StatusOK, nil)
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "requested"})
	retried := h.leaseOne("download", "eng")
	if retried.ID != job.ID {
		t.Fatalf("retry created job %d instead of reusing %d", retried.ID, job.ID)
	}
	// Once English is there, there is nothing left to retry.
	h.report(retried, "failed", subtitleSource("m1", "por", "eng"))
	h.wantStates("m1", "eng", map[string]string{"por": "available", "eng": "available"})
	h.call(http.MethodPost, path, map[string]any{"action": "retry"}, http.StatusConflict, nil)
}

// A plugin that still applies the any-track rule must not end the request as done.
func TestOutdatedPluginRefusalIsARetryableFailure(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("m1", "por"))
	h.request("eng", "m1")
	h.report(h.leaseOne("download", "eng"), "covered", subtitleSource("m1", "por"))
	state := h.languages("m1", "eng")["eng"]
	if state.State != "failed" || state.Outcome != "plugin_outdated" || !state.Retryable {
		t.Fatalf("english = %+v", state)
	}
}

func TestCoverageIsFilteredAndCountedPerLanguage(t *testing.T) {
	h := newSubtitleHarness(t)
	unknown := subtitleSource("m4")
	unknown["status"] = "unknown"
	h.audit(subtitleSource("m1", "pt"), subtitleSource("m2", "en", "por"), subtitleSource("m3"), unknown)

	for language, want := range map[string]map[string]string{
		"en": {"missing": "m1,m3", "present": "m2", "unknown": "m4"},
		"":   {"missing": "m3", "present": "m1,m2", "unknown": "m4"},
	} {
		var overview store.SubtitleOverview
		h.call(http.MethodGet, "/api/v1/subtitles?server_id=srv&language="+language, nil, http.StatusOK, &overview)
		counts := map[string]int{}
		for _, count := range overview.Coverage {
			counts[count.Status] = count.Count
		}
		for status, ids := range want {
			var page struct {
				Items []store.SubtitleCoverage `json:"items"`
				Total int                      `json:"total"`
			}
			h.call(http.MethodGet, "/api/v1/subtitles/coverage?server_id=srv&status="+status+"&language="+language, nil, http.StatusOK, &page)
			var got []string
			for _, item := range page.Items {
				got = append(got, item.MediaSourceID)
			}
			if strings.Join(got, ",") != ids || page.Total != len(got) || counts[status] != len(got) {
				t.Errorf("language %q status %s = %v (total %d, counted %d), want %s", language, status, got, page.Total, counts[status], ids)
			}
		}
	}
	// Without explicit sources the batch takes every probed source lacking the language.
	if queued := h.request("eng"); queued != 2 {
		t.Fatalf("queued %d, want m1 and m3", queued)
	}
	h.call(http.MethodGet, "/api/v1/subtitles?language=xx", nil, http.StatusBadRequest, nil)
	h.call(http.MethodPost, "/api/v1/subtitles/batches", map[string]any{"server_id": "srv", "language": "und", "limit": 1}, http.StatusBadRequest, nil)
}

func TestFollowQueuesNewMediaLackingTheLanguage(t *testing.T) {
	h := newSubtitleHarness(t)
	h.audit(subtitleSource("old", "por"))
	h.call(http.MethodPut, "/api/v1/subtitles/follow", map[string]any{"server_id": "srv", "language": "en"}, http.StatusOK, nil)
	if queued := h.audit(subtitleSource("old", "por"), subtitleSource("new1", "por"), subtitleSource("new2", "en")); queued != 1 {
		t.Fatalf("queued %d, want only the new source without English", queued)
	}
	h.wantStates("new1", "", map[string]string{"por": "available", "eng": "requested"})
	h.wantStates("old", "", map[string]string{"por": "available"})
	if overview, err := h.store.Subtitles().Overview(context.Background(), "srv", ""); err != nil || overview.Follow != "eng" {
		t.Fatalf("follow = %q, %v", overview.Follow, err)
	}
}
