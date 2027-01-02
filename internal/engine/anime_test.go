package engine

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TechXTT/reelay/internal/clock"
	"github.com/TechXTT/reelay/internal/indexer"
	"github.com/TechXTT/reelay/internal/metadata"
	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/store"
)

type animeFixture struct {
	db     *store.Store
	eng    *Engine
	client *fakeDownloader
	series model.Series
}

// newAnimeFixture follows a 13-episode show that was stored before absolute
// numbers existed, with every episode wanted.
func newAnimeFixture(t *testing.T, anime bool, releases ...string) *animeFixture {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFake(now)
	db, err := store.Open(ctx, store.Options{Path: filepath.Join(t.TempDir(), "anime.db"), CacheKB: 512, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := store.Migrate(ctx, db, logger); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Profiles().Seed(ctx, []model.QualityProfile{{Name: "test", IsDefault: true, AllowedResolutions: []string{"1080p"},
		AllowedSources: []string{"webdl"}, MinSizeMB: 100, MaxSizeMB: 2000, MinSeeders: 1}}); err != nil {
		t.Fatal(err)
	}
	profile, err := db.Profiles().Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	series, err := db.Series().Create(ctx, model.Series{Title: "Night Harbor", Year: 2026, TVmazeID: 7, IsAnime: anime, RuntimeMinutes: 24,
		MonitorMode: model.MonitorAll, Status: model.SeriesFollowing, ProfileID: profile.ID, RootFolder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	aired := now.AddDate(0, -1, 0)
	var provider metadataEpisodeFixture
	for number := 1; number <= 13; number++ {
		provider.episodes = append(provider.episodes, metadata.Episode{Season: 1, Number: number, AirDate: &aired})
		if _, err := db.Episodes().Create(ctx, model.Episode{SeriesID: series.ID, Season: 1, Number: number, State: model.StateWanted}, "fixture"); err != nil {
			t.Fatal(err)
		}
	}
	var found []indexer.Release
	for i, title := range releases {
		hash := fmt.Sprintf("%040x", i+1)
		size := int64(500 << 20)
		if strings.Contains(title, "01-13") {
			size *= 13
		}
		found = append(found, indexer.Release{Title: title, InfoHash: hash, Magnet: "magnet:?xt=urn:btih:" + hash, SizeBytes: size,
			Seeders: 20, Indexer: "fixture", Category: indexer.CatVideoOther, PublishedAt: now.Add(-time.Hour)})
	}
	client := &fakeDownloader{hash: fmt.Sprintf("%040x", 1)}
	cfg := testConfig()
	cfg.Scoring.SeasonPackWeight = 400
	eng, err := New(Options{Store: db, Config: cfg, Indexers: []indexer.Indexer{&fakeIndexer{releases: found}},
		Downloader: client, TVmaze: provider, Clock: clk, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	return &animeFixture{db: db, eng: eng, client: client, series: series}
}

func (f *animeFixture) inState(t *testing.T, state model.ItemState) (numbers []int) {
	t.Helper()
	episodes, err := f.db.Episodes().ListBySeries(context.Background(), f.series.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, episode := range episodes {
		if episode.State == state {
			numbers = append(numbers, episode.Number)
		}
	}
	return numbers
}

func TestAnimeRefreshBackfillsAndMatchesAbsoluteRelease(t *testing.T) {
	ctx := context.Background()
	f := newAnimeFixture(t, true, "[SubsPlease] Night Harbor - 07 (1080p) [ABCD1234].mkv")

	// Before the refresh no episode has a number, so nothing may match.
	if err := f.eng.SearchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if f.client.addCalls != 0 {
		t.Fatal("a release was grabbed for an episode without a known absolute number")
	}
	if err := f.eng.MetadataOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for number := 1; number <= 13; number++ {
		episode, err := f.db.Episodes().BySeriesNumber(ctx, f.series.ID, 1, number)
		if err != nil || episode.AbsoluteNumber != number || episode.State != model.StateWanted {
			t.Fatalf("episode %d after refresh = %+v, %v", number, episode, err)
		}
	}
	if _, err := f.db.Writer().Exec(`UPDATE episodes SET next_search_at=NULL`); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.SearchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.inState(t, model.StateGrabbed); f.client.addCalls != 1 || fmt.Sprint(got) != "[7]" {
		t.Fatalf("grabbed %v with %d downloads, want only episode 7", got, f.client.addCalls)
	}
}

func TestAnimeBatchReservesEveryEpisodeItCovers(t *testing.T) {
	ctx := context.Background()
	f := newAnimeFixture(t, true, "[Judas] Night Harbor - 01-13 [1080p]")
	if err := f.eng.MetadataOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.SearchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.inState(t, model.StateGrabbed); f.client.addCalls != 1 || len(got) != 13 {
		t.Fatalf("grabbed %v with %d downloads, want one batch for all 13", got, f.client.addCalls)
	}
}

func TestAbsoluteNumbersStayOffForOtherSeries(t *testing.T) {
	ctx := context.Background()
	f := newAnimeFixture(t, false, "[SubsPlease] Night Harbor - 07 (1080p) [ABCD1234].mkv")
	if err := f.eng.MetadataOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.SearchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	episode, err := f.db.Episodes().BySeriesNumber(ctx, f.series.ID, 1, 7)
	if err != nil || episode.AbsoluteNumber != 0 || f.client.addCalls != 0 {
		t.Fatalf("episode = %+v, downloads %d, %v", episode, f.client.addCalls, err)
	}
	candidates, err := f.db.Decisions().Candidates(ctx, model.SubjectEpisode, episode.ID)
	if err != nil || len(candidates) != 1 || !strings.Contains(candidates[0].Reason, "marked as anime") {
		t.Fatalf("candidates = %+v, %v; the reason should point at the anime setting", candidates, err)
	}
}
