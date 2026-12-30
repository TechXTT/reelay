package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/TechXTT/reelay/internal/downloader"
	"github.com/TechXTT/reelay/internal/indexer"
	"github.com/TechXTT/reelay/internal/store"
)

const downloadsPausedKey = "downloads.paused"

var ErrAutomationDisabled = errors.New("download and import automation is disabled in configuration")

// DownloadsPaused reports the operator-controlled global transfer state.
func (e *Engine) DownloadsPaused(ctx context.Context) (bool, error) {
	value, err := e.store.KV().Get(ctx, downloadsPausedKey)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	paused, err := strconv.ParseBool(value)
	if err != nil {
		return false, errors.New("stored download pause state is invalid")
	}
	return paused, nil
}

// SetDownloadsPaused persists the global state and applies it to all current
// incomplete Reelay grabs. The shared lock prevents a search from adding an
// unpaused torrent between the state write and the bulk client operation.
func (e *Engine) SetDownloadsPaused(ctx context.Context, paused bool) (int, error) {
	e.downloadControlMu.Lock()
	defer e.downloadControlMu.Unlock()

	if !paused {
		if e.cfg.Downloader.AutomationDisabled {
			return 0, ErrAutomationDisabled
		}
		if e.mediaCheck != nil {
			if _, err := e.MediaStorage(ctx); err != nil {
				return 0, err
			}
		}
	}
	previous, err := e.DownloadsPaused(ctx)
	if err != nil {
		return 0, err
	}
	if err := e.store.KV().Set(ctx, downloadsPausedKey, strconv.FormatBool(paused)); err != nil {
		return 0, err
	}
	grabs, err := e.store.Grabs().Active(ctx)
	if err != nil {
		_ = e.store.KV().Set(context.WithoutCancel(ctx), downloadsPausedKey, strconv.FormatBool(previous))
		return 0, err
	}
	hashes := make([]string, 0, len(grabs))
	seen := make(map[string]bool, len(grabs))
	if previous && !paused {
		now := e.clock.Now().UTC()
		for i := range grabs {
			grabs[i].ProgressedAt = now
			if err := e.store.Grabs().Update(ctx, grabs[i]); err != nil {
				_ = e.store.KV().Set(context.WithoutCancel(ctx), downloadsPausedKey, strconv.FormatBool(previous))
				return 0, err
			}
		}
	}
	for _, grab := range grabs {
		hash := strings.ToLower(strings.TrimSpace(grab.TorrentHash))
		if grab.Progress < 1 && hash != "" && !seen[hash] {
			seen[hash] = true
			hashes = append(hashes, hash)
		}
	}
	if err := e.downloader.SetPaused(ctx, hashes, paused); err != nil {
		_ = e.store.KV().Set(context.WithoutCancel(ctx), downloadsPausedKey, strconv.FormatBool(previous))
		return 0, err
	}
	e.events.Publish(Event{Type: "queue_control", At: e.clock.Now().UTC(),
		Data: map[string]any{"paused": paused, "count": len(hashes)}})
	return len(hashes), nil
}

// addRequestFor builds the Magnet or TorrentFile part of an AddRequest for a
// release. A release without a download URL already carries its magnet;
// otherwise the indexer that produced it resolves the link.
func (e *Engine) addRequestFor(ctx context.Context, indexerName, magnet, downloadURL string) (downloader.AddRequest, error) {
	if downloadURL == "" {
		return downloader.AddRequest{Magnet: magnet}, nil
	}
	for _, source := range e.indexers {
		if source.Name() != indexerName {
			continue
		}
		fetcher, ok := source.(indexer.TorrentFetcher)
		if !ok {
			return downloader.AddRequest{}, fmt.Errorf("indexer %q cannot fetch torrent files", indexerName)
		}
		payload, err := fetcher.FetchTorrent(ctx, downloadURL)
		if err != nil {
			return downloader.AddRequest{}, fmt.Errorf("fetch torrent from %q: %w", indexerName, err)
		}
		return downloader.AddRequest{Magnet: payload.Magnet, TorrentFile: payload.File}, nil
	}
	return downloader.AddRequest{}, fmt.Errorf("indexer %q is not configured", indexerName)
}

func (e *Engine) addDownload(ctx context.Context, req downloader.AddRequest) (string, error) {
	e.downloadControlMu.Lock()
	defer e.downloadControlMu.Unlock()

	paused, err := e.DownloadsPaused(ctx)
	if err != nil {
		return "", err
	}
	req.Paused = req.Paused || paused
	return e.downloader.Add(ctx, req)
}
