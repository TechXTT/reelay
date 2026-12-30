package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/TechXTT/reelay/internal/clock"
	"github.com/TechXTT/reelay/internal/config"
	"github.com/TechXTT/reelay/internal/downloader"
	"github.com/TechXTT/reelay/internal/fsprobe"
	"github.com/TechXTT/reelay/internal/indexer"
	"github.com/TechXTT/reelay/internal/metadata"
	"github.com/TechXTT/reelay/internal/model"
	"github.com/TechXTT/reelay/internal/recommendation"
	"github.com/TechXTT/reelay/internal/store"
)

type Importer interface {
	ImportCompleted(context.Context, int64) error
}

type Options struct {
	Store           *store.Store
	Config          *config.Config
	Indexers        []indexer.Indexer
	Downloader      downloader.Downloader
	TVmaze          metadata.SeriesProvider
	Importer        Importer
	PathMapper      *downloader.PathMapper
	Clock           clock.Clock
	Logger          *slog.Logger
	Events          *EventBus
	Recommendations *recommendation.Service
	// FreeSpace reports free bytes at a path; defaults to fsprobe.FreeSpace.
	FreeSpace func(path string) (uint64, error)
}

type Engine struct {
	store             *store.Store
	cfg               *config.Config
	indexers          []indexer.Indexer
	downloader        downloader.Downloader
	tvmaze            metadata.SeriesProvider
	importer          Importer
	pathMapper        *downloader.PathMapper
	clock             clock.Clock
	log               *slog.Logger
	events            *EventBus
	searchSem         chan struct{}
	downloadControlMu sync.Mutex
	freeSpace         func(path string) (uint64, error)
	mediaCheck        func(context.Context) (uint64, error)
	spaceWarnOnce     sync.Once

	backupMu      sync.Mutex // guards the two fields below
	backupAttempt time.Time
	backupErr     string

	searchTrigger         chan struct{}
	statusTrigger         chan struct{}
	metadataTrigger       chan struct{}
	recentTrigger         chan struct{}
	recommendationTrigger chan struct{}
	recommendations       *recommendation.Service
	metrics               *Metrics
	incidents             incidentTracker

	// upgradeMu serializes upgrade starts so the in-flight cap holds between
	// the hourly pass and manual starts.
	upgradeMu sync.Mutex

	// feedProbes backs off recent-feed probes of indexers without a cheap
	// capabilities request while their incident stays open.
	feedProbesMu sync.Mutex
	feedProbes   map[string]feedProbe
}

func New(opt Options) (*Engine, error) {
	if opt.Store == nil || opt.Config == nil || opt.Downloader == nil {
		return nil, errors.New("engine requires store, config, and downloader")
	}
	if opt.Clock == nil {
		opt.Clock = clock.Real{}
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	if opt.Events == nil {
		opt.Events = NewEventBus(opt.Config.Runtime.MaxSSEClients)
	}
	if opt.FreeSpace == nil {
		opt.FreeSpace = fsprobe.FreeSpace
	}
	var mediaCheck func(context.Context) (uint64, error)

	if opt.Config.Library.NFSRoot != "" {
		mediaCheck = opt.Config.NFSProbe().Check
	}
	concurrency := opt.Config.Runtime.SearchConcurrency
	if concurrency <= 0 {
		concurrency = 4
	}
	return &Engine{
		store: opt.Store, cfg: opt.Config, indexers: opt.Indexers,
		downloader: opt.Downloader, tvmaze: opt.TVmaze, importer: opt.Importer,
		pathMapper: opt.PathMapper,
		clock:      opt.Clock, freeSpace: opt.FreeSpace, mediaCheck: mediaCheck, log: opt.Logger, events: opt.Events,
		searchSem:     make(chan struct{}, concurrency),
		searchTrigger: make(chan struct{}, 1), statusTrigger: make(chan struct{}, 1),
		metadataTrigger: make(chan struct{}, 1), recentTrigger: make(chan struct{}, 1),
		recommendationTrigger: make(chan struct{}, 1), recommendations: opt.Recommendations,
		metrics: newMetrics(), feedProbes: make(map[string]feedProbe),
	}, nil
}

func (e *Engine) Events() *EventBus { return e.events }

func (e *Engine) Trigger(loop string) error {
	var ch chan struct{}
	switch loop {
	case "search":
		ch = e.searchTrigger
	case "status":
		ch = e.statusTrigger
	case "metadata":
		ch = e.metadataTrigger
	case "recent":
		ch = e.recentTrigger
	case "recommendations":
		ch = e.recommendationTrigger
	default:
		return fmt.Errorf("unknown engine loop %q", loop)
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return nil
}

func (e *Engine) Run(ctx context.Context) error {
	type loopSpec struct {
		name     string
		interval time.Duration
		trigger  <-chan struct{}
		run      func(context.Context) error
		atStart  bool
	}
	loops := []loopSpec{
		{"search", e.cfg.Schedules.SearchInterval.Duration, e.searchTrigger, e.SearchOnce, false},
		{"status", e.cfg.Schedules.StatusInterval.Duration, e.statusTrigger, e.StatusOnce, false},
		{"metadata", e.cfg.Schedules.MetadataInterval.Duration, e.metadataTrigger, e.MetadataOnce, e.metadataOverdue(ctx)},
		{"recent", e.cfg.Schedules.RecentInterval.Duration, e.recentTrigger, e.RecentOnce, false},
		{"notifications", time.Minute, nil, e.NotificationsOnce, false},
	}
	if e.cfg.Recommendations.Enabled && e.recommendations != nil {
		loops = append(loops, loopSpec{"recommendations", e.cfg.Recommendations.RefreshInterval.Duration, e.recommendationTrigger, e.RecommendationsOnce, false})
	}
	// Loading the open incidents at startup resolves those whose cause was
	// removed from the configuration before any loop runs.
	if err := e.flushIncidents(ctx); err != nil && !errors.Is(err, context.Canceled) {
		e.log.Error("load open incidents failed", "error", err)
	}
	if interval := e.cfg.Database.BackupInterval.Duration; interval > 0 {
		// Tick at most hourly so a restart never waits a full interval for the first check.
		loops = append(loops, loopSpec{"backup", min(time.Hour, interval), nil, e.BackupOnce, false})
	}
	if e.cfg.Schedules.UpgradeInterval.Duration > 0 {
		// The interval spaces each item's checks; the loop only ticks hourly.
		loops = append(loops, loopSpec{"upgrade", time.Hour, nil, e.UpgradeOnce, false})
	}
	if e.cfg.Runtime.AuditRetention.Duration > 0 {
		loops = append(loops, loopSpec{"audit", 24 * time.Hour, nil, e.PruneAuditOnce, true})
	}
	if e.cfg.Auth.LoginsEnabled {
		loops = append(loops, loopSpec{"sessions", 24 * time.Hour, nil, e.PruneSessionsOnce, true})
	}
	var wg sync.WaitGroup
	for _, spec := range loops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticks, stop := e.clock.NewTicker(spec.interval)
			defer stop()
			for first := spec.atStart; ; first = false {
				if !first {
					select {
					case <-ctx.Done():
						return
					case <-ticks:
					case <-spec.trigger:
					}
				}
				if err := spec.run(ctx); err != nil && !errors.Is(err, context.Canceled) {
					e.log.Error("engine loop failed", "loop", spec.name, "error", err)
				}
			}
		}()
	}
	<-ctx.Done()
	wg.Wait()
	return nil
}

func (e *Engine) publish(kind string, subject model.SubjectType, id int64, data map[string]any) {
	e.events.Publish(Event{Type: kind, At: e.clock.Now().UTC(),
		SubjectType: string(subject), SubjectID: id, Data: data})
}
