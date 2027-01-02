package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TechXTT/reelay/internal/indexer"
	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/scoring"
	"github.com/TechXTT/reelay/internal/store"
)

func (e *Engine) SearchOnce(ctx context.Context) error { return e.search(ctx, false) }
func (e *Engine) RecentOnce(ctx context.Context) error { return e.search(ctx, true) }

var errSearchNeedsFallback = errors.New("no acceptable primary release")

type searchResult struct {
	releases []indexer.Release
	err      error
}

type searchQueryResults struct {
	primary  searchResult
	fallback func() searchResult
}

type searchIndexers struct {
	primary  []indexer.Indexer
	fallback []indexer.Indexer
}

func (e *Engine) search(ctx context.Context, recent bool) (err error) {
	if e.cfg.Downloader.AutomationDisabled {
		return nil
	}
	defer func() {
		err = errors.Join(err, e.flushIncidents(context.WithoutCancel(ctx),
			store.IncidentIndexer, store.IncidentStorage, store.IncidentDownloadClient))
	}()
	targets, err := e.dueTargets(ctx)
	if err != nil {
		return err
	}
	if !recent {
		// Open incidents are rechecked at the search interval even when no
		// item is due, which would otherwise never observe them recovering.
		if err := e.recheckStorageIncidents(ctx); err != nil {
			return err
		}
		if len(targets) == 0 {
			for _, client := range e.indexers {
				if e.incidentOpen(store.IncidentIndexer, client.Name()) {
					e.probeIndexer(ctx, client)
				}
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	// Reserve-only check (size 0) of every volume a grab could write to. With
	// a zero reserve only an unreadable volume skips the cycle.
	if lowDisk := e.cycleSpaceCheck(ctx); lowDisk != nil {
		e.log.Warn("search cycle skipped: media storage", "reason", lowDisk.Reason, "detail", lowDisk.Detail)
		items := make([]string, len(targets))
		for i, target := range targets {
			items[i] = itemKey(target.subject, target.id)
		}
		e.incidentFailed(store.IncidentStorage, lowDisk.Path, lowDisk.Detail, items...)
		return nil
	}
	groups := make(map[string][]searchTarget)
	for _, target := range targets {
		key := targetKey(target)
		groups[key] = append(groups[key], target)
	}

	var sources searchIndexers
	var feed *searchQueryResults

	fallbackNames := make(map[string]bool)
	for _, cfg := range e.cfg.Indexers {
		fallbackNames[cfg.Name] = cfg.Fallback
	}
	for _, client := range e.indexers {
		if fallbackNames[client.Name()] {
			sources.fallback = append(sources.fallback, client)
		} else {
			sources.primary = append(sources.primary, client)
		}
	}
	if len(sources.primary) == 0 {
		sources.primary, sources.fallback = sources.fallback, nil
	}
	if recent {
		feed = e.querySearchSources(ctx, sources, indexer.Query{
			Recent: true, Categories: indexer.VideoCategories(),
		})
		if feed.fallback != nil && errors.Is(feed.primary.err, indexer.ErrUnsupported) {
			feed.primary = feed.fallback()
			feed.fallback = nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(feed.primary.err, indexer.ErrUnsupported) {
			e.log.Info("recent indexer query unsupported; loop disabled for this run")
			return nil
		}
		if len(sources.fallback) == 0 && len(feed.primary.releases) == 0 && feed.primary.err != nil {
			return feed.primary.err
		}
	}

	var wg sync.WaitGroup
	groupErrs := make([]error, len(groups))
	index := 0
	for _, group := range groups {
		slot := &groupErrs[index]
		index++
		wg.Add(1)
		go func() {
			defer wg.Done()
			*slot = e.searchGroup(ctx, group, sources, feed)
		}()
	}
	wg.Wait()
	return errors.Join(groupErrs...)
}

// searchGroup evaluates targets that share one indexer query. A recent run
// reuses the feed already fetched; otherwise the group queries once with the
// loosest seeder floor among its profiles.
func (e *Engine) searchGroup(ctx context.Context, group []searchTarget, sources searchIndexers,
	results *searchQueryResults) error {
	select {
	case e.searchSem <- struct{}{}:
		defer func() { <-e.searchSem }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if results == nil {
		minSeeders := group[0].profile.MinSeeders
		for _, target := range group[1:] {
			minSeeders = min(minSeeders, target.profile.MinSeeders)
		}
		results = e.querySearchSources(ctx, sources, indexer.Query{
			Term: targetQuery(group[0]), Categories: targetCategories(group[0]),
			MinSeeders: minSeeders,
		})
	}
	var errs []error
	for _, target := range group {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		err := e.processSearchTarget(ctx, target, results.primary, nil, results.fallback != nil)
		if errors.Is(err, errSearchNeedsFallback) {
			// processSearchTarget has released its item lock before we query.
			secondary := results.fallback()
			if ctx.Err() != nil {
				return errors.Join(append(errs, ctx.Err())...)
			}
			err = e.processSearchTarget(ctx, target, results.primary, &secondary, false)
		}
		if err != nil && !errors.Is(err, store.ErrLocked) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) querySearchSources(ctx context.Context, sources searchIndexers, query indexer.Query) *searchQueryResults {
	var results searchQueryResults

	results.primary.releases, results.primary.err = e.queryIndexers(ctx, sources.primary, query)
	if len(sources.fallback) > 0 {
		results.fallback = sync.OnceValue(func() searchResult {
			releases, err := e.queryIndexers(ctx, sources.fallback, query)
			return searchResult{releases: releases, err: err}
		})
	}
	return &results
}

func (e *Engine) queryIndexers(ctx context.Context, clients []indexer.Indexer, query indexer.Query) ([]indexer.Release, error) {
	var out []indexer.Release
	var errs []error

	if len(clients) == 0 {
		return nil, errors.New("no search indexers are configured")
	}
	unsupported := 0
	for _, client := range clients {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err := client.Healthy(ctx); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			err = fmt.Errorf("%s unhealthy: %w", client.Name(), err)
			errs = append(errs, err)
			e.incidentFailed(store.IncidentIndexer, client.Name(), err.Error())
			continue
		}
		values, err := client.Search(ctx, query)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, indexer.ErrUnsupported) {
			unsupported++
			continue
		}
		if err != nil {
			err = fmt.Errorf("%s search: %w", client.Name(), err)
			errs = append(errs, err)
			e.incidentFailed(store.IncidentIndexer, client.Name(), err.Error())
			continue
		}
		e.incidentHealthy(store.IncidentIndexer, client.Name())
		out = append(out, values...)
	}
	if unsupported == len(clients) {
		return nil, indexer.ErrUnsupported
	}
	return out, errors.Join(errs...)
}

// recheckStorageIncidents measures the free space of every path with an open
// storage incident against the reserve. Download-files causes are the status
// loop's. An incident recorded against the nearest existing ancestor of a
// download path that has since been created stands for the paths measured
// now: it resolves once all of them beneath it have room, instead of staying
// tied to the ancestor's own free space.
func (e *Engine) recheckStorageIncidents(ctx context.Context) error {
	if e.mediaCheck != nil {
		if e.incidentOpen(store.IncidentStorage, e.cfg.Library.NFSRoot) {
			e.checkNFS(ctx, 0)
		}
		return nil
	}
	var current = e.spacePaths(e.cfg.Downloader.SavePathTV, e.cfg.Library.TVRoot)

	current = append(current, e.spacePaths(e.cfg.Downloader.SavePathMovies, e.cfg.Library.MovieRoot)...)
	paths, err := e.openIncidentKeys(ctx, store.IncidentStorage)
	if err != nil {
		return err
	}
	for _, path := range paths {
		var beneath []string

		if strings.HasPrefix(path, DownloadFilesKeyPrefix) {
			continue
		}
		if slices.Contains(current, path) {
			e.checkPaths(0, []string{path})
			continue
		}
		for _, measured := range current {
			if rel, err := filepath.Rel(path, measured); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				beneath = append(beneath, measured)
			}
		}
		if len(beneath) == 0 {
			e.checkPaths(0, []string{path})
		} else if e.checkPaths(0, beneath) == nil {
			e.incidentHealthy(store.IncidentStorage, path)
		}
	}
	return nil
}

// feedProbe is when an indexer without a capabilities request may next be
// probed through its recent feed, and the wait that led there.
type feedProbe struct {
	next  time.Time
	delay time.Duration
}

// probeIndexer checks an indexer with an open incident without searching for
// an item: the Torznab capabilities endpoint where the client has one,
// otherwise one recent-feed query. An open circuit breaker refuses the probe
// without network traffic and keeps the incident open. Feed probes back off
// after each failure, doubling from the search interval up to an hour, so a
// long outage of such an indexer costs few requests.
func (e *Engine) probeIndexer(ctx context.Context, client indexer.Indexer) {
	var prober, canProbe = client.(interface{ Probe(context.Context) error })
	var now = e.clock.Now()
	var schedule feedProbe
	var err error

	if err = client.Healthy(ctx); err != nil {
		e.incidentFailed(store.IncidentIndexer, client.Name(), fmt.Sprintf("%s unhealthy: %v", client.Name(), err))
		return
	}
	if canProbe {
		err = prober.Probe(ctx)
	} else {
		e.feedProbesMu.Lock()
		schedule = e.feedProbes[client.Name()]
		e.feedProbesMu.Unlock()
		if now.Before(schedule.next) {
			return
		}
		_, err = client.Search(ctx, indexer.Query{Recent: true, Categories: indexer.VideoCategories()})
	}
	switch {
	case errors.Is(err, indexer.ErrUnsupported) || ctx.Err() != nil:
	case err != nil:
		e.incidentFailed(store.IncidentIndexer, client.Name(), fmt.Sprintf("%s probe: %v", client.Name(), err))
		if !canProbe {
			schedule.delay = min(max(schedule.delay*2, e.cfg.Schedules.SearchInterval.Duration), time.Hour)
			e.feedProbesMu.Lock()
			e.feedProbes[client.Name()] = feedProbe{next: now.Add(schedule.delay), delay: schedule.delay}
			e.feedProbesMu.Unlock()
		}
	default:
		e.incidentHealthy(store.IncidentIndexer, client.Name())
		e.feedProbesMu.Lock()
		delete(e.feedProbes, client.Name())
		e.feedProbesMu.Unlock()
	}
}

func (e *Engine) processSearchTarget(ctx context.Context, target searchTarget, primary searchResult,
	secondary *searchResult, canFallback bool) error {
	var releases = primary.releases
	var queryErr = primary.err
	var result scoring.Result
	var decisionErr error

	lock, err := e.store.Locks().Acquire(ctx, target.subject, target.id, "engine-search", 5*time.Minute)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			return err
		}
		return e.searchFailed(err)
	}
	defer func() { _ = lock.Release(context.WithoutCancel(ctx)) }()
	if target.subject == model.SubjectEpisode {
		active, err := e.store.Episodes().SeriesHasActive(ctx, target.seriesID)
		if err != nil {
			return e.searchFailed(err)
		}
		if active {
			return nil
		}
		episode, err := e.store.Episodes().Get(ctx, target.id)
		if err != nil {
			return e.searchFailed(err)
		}
		if episode.State != model.StateWanted {
			return nil
		}
	} else if canFallback || secondary != nil {
		movie, err := e.store.Movies().Get(ctx, target.id)
		if err != nil {
			return e.searchFailed(err)
		}
		if movie.State != model.StateWanted {
			return nil
		}
	}

	if secondary != nil {
		switch {
		case errors.Is(queryErr, indexer.ErrUnsupported):
			queryErr = secondary.err
		case !errors.Is(secondary.err, indexer.ErrUnsupported):
			queryErr = errors.Join(queryErr, secondary.err)
		}
	}
	if len(releases) > 0 || (secondary != nil && len(secondary.releases) > 0) || queryErr == nil {
		var blacklist map[string]bool

		blacklist, decisionErr = e.store.Decisions().BlacklistFor(ctx, target.subject, target.id)
		if decisionErr == nil {
			input := scoring.Input{Releases: releases, Want: &target.want,
				Profile: target.profile, Weights: e.cfg.Scoring, Now: e.clock.Now().UTC(),
				Blacklist: blacklist, Imported: target.imported, RuntimeMinutes: target.runtime}
			result = scoring.Evaluate(input)
			if result.Best() == nil && secondary != nil && len(secondary.releases) > 0 {
				releases = slices.Concat(releases, secondary.releases)
				input.Releases = releases
				result = scoring.Evaluate(input)
			}
		}
	}
	if canFallback && decisionErr == nil && result.Best() == nil {
		return errSearchNeedsFallback
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if _, err := e.store.Transitions().TransitionLocked(ctx, lock, model.StateSearching,
		"search_started", fmt.Sprintf("candidates=%d", len(releases))); err != nil {
		return e.searchFailed(err)
	}

	if decisionErr != nil {
		return e.retrySearch(ctx, lock, target, "decision_error", decisionErr.Error())
	}
	if len(releases) == 0 && queryErr != nil {
		return e.retrySearch(ctx, lock, target, "indexer_unavailable", "indexer search incomplete: "+queryErr.Error())
	}
	if err := e.persistCandidates(ctx, target, result); err != nil {
		return e.retrySearch(ctx, lock, target, "candidate_store_error", err.Error())
	}
	best := result.Best()
	if best == nil {
		if queryErr != nil {
			return e.retrySearch(ctx, lock, target, "indexer_unavailable", "indexer search incomplete: "+queryErr.Error())
		}
		return e.retrySearch(ctx, lock, target, "no_acceptable_release", result.Summary())
	}

	stored, err := e.store.Releases().ByIndexerHash(ctx, best.Release.Indexer, best.Release.InfoHash)
	if err != nil {
		return e.retrySearch(ctx, lock, target, "release_lookup_error", err.Error())
	}
	locks := []*store.ItemLock{lock}
	if target.subject == model.SubjectEpisode {
		packLocks, failure, packErr := e.lockPackEpisodes(ctx, target.episodes, target.id,
			func(episode model.Episode) bool {
				covered, _ := best.Parsed.CoversNumber(episode.Numbering(target.sizes[episode.Season]), target.want.IsAnime)
				return covered
			}, "engine-season-pack", true)
		if packErr != nil {
			reason := "pack_coordination_error"
			if failure == packLockBusy {
				reason = "pack_coordination_busy"
			}
			return e.retrySearch(ctx, lock, target, reason, packErr.Error())
		}
		defer releaseItemLocks(packLocks)
		locks = append(locks, packLocks...)
	}
	request, err := e.addRequestFor(ctx, best.Release.Indexer, best.Release.Magnet, best.Release.DownloadURL)
	if err != nil {
		e.metrics.grabAddFailures.Inc()
		return e.retrySearch(ctx, lock, target, "grab_failed", err.Error())
	}
	if lowDisk := e.checkSpace(ctx, best.Release.SizeBytes, target.savePath, e.libraryRoot(target.subject)); lowDisk != nil {
		if err := e.holdForSpace(ctx, lock, target.subject, target.id, lowDisk); err != nil {
			return e.searchFailed(err)
		}
		e.metrics.searchOutcomes.Inc("held")
		return nil
	}
	request.Category, request.SavePath, request.Paused = target.category, target.savePath, e.cfg.Downloader.AddPaused
	hash, err := e.addDownload(ctx, request)
	if err != nil {
		e.metrics.grabAddFailures.Inc()
		if ctx.Err() == nil {
			if healthErr := e.downloader.Healthy(ctx); healthErr != nil {
				return e.retrySearch(ctx, lock, target, "download_client_unavailable",
					downloadClientUnavailable+healthErr.Error())
			}
		}
		return e.retrySearch(ctx, lock, target, "grab_failed", err.Error())
	}
	e.incidentHealthy(store.IncidentDownloadClient, downloadClientIncidentKey)
	grab, err := e.store.Grabs().CreateGrabbedFor(ctx, locks, model.Grab{SubjectType: target.subject,
		SubjectID: target.id, ReleaseID: stored.ID, TorrentHash: hash, Category: target.category},
		fmt.Sprintf("selected %s with score %d", best.Release.Title, best.Score))
	if err != nil {
		_ = e.downloader.Remove(context.WithoutCancel(ctx), hash, false)
		return e.searchFailed(fmt.Errorf("record grab: %w", err))
	}
	e.metrics.searchOutcomes.Inc("grabbed")
	e.metrics.grabsStarted.Inc("search")
	e.publish("state_transition", target.subject, target.id, map[string]any{"state": model.StateGrabbed,
		"grab_id": grab.ID, "release": best.Release.Title, "score": best.Score,
		"covered_items": len(locks)})
	return nil
}

type packLockFailure int

const (
	packLockLookup packLockFailure = iota + 1
	packLockBusy
)

// lockPackEpisodes locks every still-wanted episode among candidates that the
// release covers, in ascending ID order, excluding primaryID which the
// caller already holds. With refresh set each episode is re-read first because
// candidates may be stale. On failure nothing stays locked.
func (e *Engine) lockPackEpisodes(ctx context.Context, candidates []model.Episode, primaryID int64,
	covers func(model.Episode) bool, reason string, refresh bool) ([]*store.ItemLock, packLockFailure, error) {
	covered := make([]model.Episode, 0, len(candidates))
	for _, episode := range candidates {
		if episode.ID != primaryID && covers(episode) {
			covered = append(covered, episode)
		}
	}
	slices.SortFunc(covered, func(a, b model.Episode) int { return cmp.Compare(a.ID, b.ID) })
	var locks []*store.ItemLock
	for _, episode := range covered {
		if refresh {
			current, err := e.store.Episodes().Get(ctx, episode.ID)
			if err != nil {
				releaseItemLocks(locks)
				return nil, packLockLookup, err
			}
			episode.State = current.State
		}
		if episode.State != model.StateWanted {
			continue
		}
		lock, err := e.store.Locks().Acquire(ctx, model.SubjectEpisode, episode.ID, reason, 5*time.Minute)
		if err != nil {
			releaseItemLocks(locks)
			return nil, packLockBusy, err
		}
		locks = append(locks, lock)
	}
	return locks, 0, nil
}

func releaseItemLocks(locks []*store.ItemLock) {
	for _, lock := range locks {
		_ = lock.Release(context.Background())
	}
}

func (e *Engine) persistCandidates(ctx context.Context, target searchTarget, result scoring.Result) error {
	evaluations := make([]model.CandidateEvaluation, 0, result.Considered())
	for _, candidates := range [][]scoring.Candidate{result.Accepted, result.Rejected} {
		for _, candidate := range candidates {
			parsed, err := json.Marshal(candidate.Parsed)
			if err != nil {
				return err
			}
			stored, err := e.store.Releases().Upsert(ctx, model.StoredRelease{Indexer: candidate.Release.Indexer,
				RawTitle: candidate.Release.Title, InfoHash: candidate.Release.InfoHash,
				Magnet: candidate.Release.Magnet, DownloadURL: candidate.Release.DownloadURL, SizeBytes: candidate.Release.SizeBytes,
				Seeders: candidate.Release.Seeders, Leechers: candidate.Release.Leechers,
				PublishedAt: candidate.Release.PublishedAt, Category: candidate.Release.Category,
				ParsedJSON: string(parsed), Score: candidate.Score})
			if err != nil {
				return err
			}
			evaluations = append(evaluations, model.CandidateEvaluation{SubjectType: target.subject,
				SubjectID: target.id, ReleaseID: stored.ID, Accepted: candidate.Accepted(),
				ReasonCode: candidate.RejectedBy, Reason: candidate.Reason, Score: candidate.Score})
		}
	}
	return e.store.Decisions().ReplaceCandidates(ctx, target.subject, target.id, evaluations)
}

func (e *Engine) retrySearch(ctx context.Context, lock *store.ItemLock, target searchTarget, reason, detail string) error {
	var transition model.StateTransition
	var err error

	now := e.clock.Now().UTC()
	if reason == "no_acceptable_release" {
		e.metrics.searchOutcomes.Inc("no_match")
	} else {
		e.metrics.searchOutcomes.Inc("error")
	}
	switch reason {
	case "indexer_unavailable":
		e.incidentAffects(store.IncidentIndexer, itemKey(target.subject, target.id))
	case "download_client_unavailable":
		e.incidentFailed(store.IncidentDownloadClient, downloadClientIncidentKey, detail, itemKey(target.subject, target.id))
	}
	if reason == "indexer_unavailable" || reason == "download_client_unavailable" {
		delay := e.cfg.Schedules.SearchInterval.Duration
		transition, err = e.store.Transitions().HoldLocked(ctx, lock, now.Add(delay), reason, detail)
	} else {
		delay := 6 * time.Hour
		backoff := e.cfg.Schedules.SearchBackoff
		if len(backoff) > 0 {
			delay = backoff[min(target.attempts, len(backoff)-1)].Duration
		}
		transition, err = e.store.Transitions().SearchRetryWithBudgetLocked(ctx, lock, now.Add(delay), reason, detail,
			e.cfg.Schedules.SearchGiveUpAfter.Duration)
	}
	if err == nil {
		e.publish("state_transition", target.subject, target.id,
			map[string]any{"state": transition.To, "reason": reason})
	}
	return err
}
