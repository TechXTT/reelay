// Package config loads, env-overrides and validates Reelay's configuration.
//
// Config is read exactly once at startup. Nothing in this package is safe to
// mutate afterwards, and nothing else in Reelay re-reads the file.
package config

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/TechXTT/reelay/internal/fsprobe"
	"gopkg.in/yaml.v3"
)

// Duration wraps time.Duration so YAML can carry "15m" instead of nanoseconds.
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return fmt.Errorf("expected a duration string like \"15m\": %w", err)
	}
	return d.Set(s)
}

// Set parses a Go duration string. Shared with the env-override path.
func (d *Duration) Set(s string) error {
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

func Dur(d time.Duration) Duration { return Duration{d} }

type Config struct {
	Server          Server          `yaml:"server"`
	Database        Database        `yaml:"database"`
	Logging         Logging         `yaml:"logging"`
	Runtime         Runtime         `yaml:"runtime"`
	Indexers        []Indexer       `yaml:"indexers"`
	Downloader      Downloader      `yaml:"downloader"`
	Metadata        Metadata        `yaml:"metadata"`
	Library         Library         `yaml:"library"`
	Schedules       Schedules       `yaml:"schedules"`
	Profiles        []Profile       `yaml:"profiles"`
	Scoring         Scoring         `yaml:"scoring"`
	Recommendations Recommendations `yaml:"recommendations"`
	Availability    Availability    `yaml:"availability"`
	Auth            Auth            `yaml:"auth"`
}

// Auth configures household logins. With logins_enabled false, the static
// server.auth_token remains the only credential.
type Auth struct {
	LoginsEnabled      bool     `yaml:"logins_enabled"`
	SessionTTL         Duration `yaml:"session_ttl"`
	MemberRequestQuota int      `yaml:"member_request_quota"` // new requests per member per window; 0 = unlimited
	MemberQuotaWindow  Duration `yaml:"member_quota_window"`
}

type Availability struct {
	WebhookURL      string            `yaml:"webhook_url"`
	WebhookFormat   string            `yaml:"webhook_format"`
	JellyfinServers map[string]string `yaml:"jellyfin_servers"`
	// UserNtfyBaseURL is the ntfy server members' own topics are published to;
	// empty disables per-user ntfy destinations.
	UserNtfyBaseURL string `yaml:"user_ntfy_base_url"`
}

type Server struct {
	Bind            string   `yaml:"bind"`
	Port            int      `yaml:"port"`
	AuthToken       string   `yaml:"auth_token"`
	CORSOrigins     []string `yaml:"cors_origins"`
	ReadTimeout     Duration `yaml:"read_timeout"`
	WriteTimeout    Duration `yaml:"write_timeout"`
	ShutdownTimeout Duration `yaml:"shutdown_timeout"`
}

type Database struct {
	Path           string   `yaml:"path"`
	BackupInterval Duration `yaml:"backup_interval"`
	BackupDir      string   `yaml:"backup_dir"`
	BackupKeep     int      `yaml:"backup_keep"`
}

type Logging struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

type Runtime struct {
	SQLiteCacheKB     int      `yaml:"sqlite_cache_kb"`
	SearchConcurrency int      `yaml:"search_concurrency"`
	MaxSSEClients     int      `yaml:"max_sse_clients"`
	AuditRetention    Duration `yaml:"audit_retention"`
}

type Indexer struct {
	Name               string   `yaml:"name"`
	Type               string   `yaml:"type"`
	Enabled            bool     `yaml:"enabled"`
	Fallback           bool     `yaml:"fallback"`
	BaseURL            string   `yaml:"base_url"`
	APIKey             string   `yaml:"api_key" json:"-"`
	APIKeyEnv          string   `yaml:"api_key_env"`
	UserAgent          string   `yaml:"user_agent"`
	RateLimitPerSecond float64  `yaml:"rate_limit_per_second"`
	RateLimitBurst     int      `yaml:"rate_limit_burst"`
	RequestTimeout     Duration `yaml:"request_timeout"`
	MaxRetries         int      `yaml:"max_retries"`
	FailureThreshold   int      `yaml:"failure_threshold"`
	BreakerCooldown    Duration `yaml:"breaker_cooldown"`
	Trackers           []string `yaml:"trackers"`
}

type PathMapping struct {
	DownloaderPrefix string `yaml:"downloader_prefix"`
	LocalPrefix      string `yaml:"local_prefix"`
}

type Downloader struct {
	AutomationDisabled bool          `yaml:"automation_disabled"`
	Type               string        `yaml:"type"`
	URL                string        `yaml:"url"`
	Username           string        `yaml:"username"`
	Password           string        `yaml:"password"`
	CategoryTV         string        `yaml:"category_tv"`
	CategoryMovies     string        `yaml:"category_movies"`
	SavePathTV         string        `yaml:"save_path_tv"`
	SavePathMovies     string        `yaml:"save_path_movies"`
	AddPaused          bool          `yaml:"add_paused"`
	StallTimeout       Duration      `yaml:"stall_timeout"`
	PathMappings       []PathMapping `yaml:"path_mappings"`
	MinFreeSpaceMB     int           `yaml:"min_free_space_mb"` // MiB to keep free after a grab; 0 = release must only fit
	MaxUpgradeGrabs    int           `yaml:"max_upgrade_grabs"` // concurrent upgrade downloads; used only when schedules.upgrade_interval > 0
}

type Metadata struct {
	TMDBAPIKey     string   `yaml:"tmdb_api_key"`
	TMDBBaseURL    string   `yaml:"tmdb_base_url"`
	TVmazeBaseURL  string   `yaml:"tvmaze_base_url"`
	CacheTTL       Duration `yaml:"cache_ttl"`
	RequestTimeout Duration `yaml:"request_timeout"`
}

type Library struct {
	NFSRoot   string `yaml:"nfs_root"`
	TVRoot    string `yaml:"tv_root"`
	MovieRoot string `yaml:"movie_root"`
	Hardlink  bool   `yaml:"hardlink"`
	AllowMove bool   `yaml:"allow_move"`

	// RecycleDir is a folder NAME, not a path: it is created inside whichever
	// root the replaced file lives in. With two library roots on two separate
	// network shares, a single absolute recycle path would force a
	// cross-filesystem copy for one of them on every upgrade.
	RecycleDir string `yaml:"recycle_dir"`

	MinVideoSizeMB     int      `yaml:"min_video_size_mb"`
	VideoExtensions    []string `yaml:"video_extensions"`
	SubtitleExtensions []string `yaml:"subtitle_extensions"`
	IgnorePatterns     []string `yaml:"ignore_patterns"`

	TVFolderTemplate    string `yaml:"tv_folder_template"`
	TVFileTemplate      string `yaml:"tv_file_template"`
	AnimeFileTemplate   string `yaml:"anime_file_template"`
	MovieFolderTemplate string `yaml:"movie_folder_template"`
	MovieFileTemplate   string `yaml:"movie_file_template"`

	MaxPathLength int `yaml:"max_path_length"`

	PostImportWebhook string `yaml:"post_import_webhook"`
}

type Schedules struct {
	SearchInterval    Duration   `yaml:"search_interval"`
	RecentInterval    Duration   `yaml:"recent_interval"`
	StatusInterval    Duration   `yaml:"status_interval"`
	MetadataInterval  Duration   `yaml:"metadata_interval"`
	AirGrace          Duration   `yaml:"air_grace"`
	SearchBackoff     []Duration `yaml:"search_backoff"`
	SearchGiveUpAfter Duration   `yaml:"search_give_up_after"`
	UpgradeInterval   Duration   `yaml:"upgrade_interval"` // 0 disables automatic quality upgrades
}

type Profile struct {
	Name               string         `yaml:"name"`
	Default            bool           `yaml:"default"`
	AllowedResolutions []string       `yaml:"allowed_resolutions"`
	AllowedSources     []string       `yaml:"allowed_sources"`
	MinSizeMB          int            `yaml:"min_size_mb"`
	MaxSizeMB          int            `yaml:"max_size_mb"`
	MinSeeders         int            `yaml:"min_seeders"`
	RequiredTerms      []string       `yaml:"required_terms"`
	BannedTerms        []string       `yaml:"banned_terms"`
	PreferredGroups    map[string]int `yaml:"preferred_groups"`
	LanguagePrefs      []string       `yaml:"language_prefs"`
	HDRPrefs           []string       `yaml:"hdr_prefs"`
	UpgradeUntil       string         `yaml:"upgrade_until"`
}

type Scoring struct {
	ResolutionWeight   int `yaml:"resolution_weight"`
	SourceWeight       int `yaml:"source_weight"`
	GroupWeight        int `yaml:"group_weight"`
	LanguageWeight     int `yaml:"language_weight"`
	ProperRepackWeight int `yaml:"proper_repack_weight"`
	SeederWeightMax    int `yaml:"seeder_weight_max"`
	HDRWeight          int `yaml:"hdr_weight"`
	SeasonPackWeight   int `yaml:"season_pack_weight"`
	AgePenaltyPerDay   int `yaml:"age_penalty_per_day"`
	AgePenaltyMax      int `yaml:"age_penalty_max"`
}

type Recommendations struct {
	Enabled          bool     `yaml:"enabled" json:"enabled"`
	RefreshInterval  Duration `yaml:"refresh_interval" json:"refresh_interval"`
	CandidateLimit   int      `yaml:"candidate_limit" json:"candidate_limit"`
	ResultLimit      int      `yaml:"result_limit" json:"result_limit"`
	SeedLimit        int      `yaml:"seed_limit" json:"seed_limit"`
	Expiry           Duration `yaml:"expiry" json:"expiry"`
	ProviderWeight   int      `yaml:"provider_weight" json:"provider_weight"`
	AffinityWeight   int      `yaml:"affinity_weight" json:"affinity_weight"`
	PeopleWeight     int      `yaml:"people_weight" json:"people_weight"`
	MultiSeedWeight  int      `yaml:"multi_seed_weight" json:"multi_seed_weight"`
	RatingWeight     int      `yaml:"rating_weight" json:"rating_weight"`
	PreferenceWeight int      `yaml:"preference_weight" json:"preference_weight"`
	NoveltyWeight    int      `yaml:"novelty_weight" json:"novelty_weight"`
	// Diversity re-ranking: within each block of DiversityWindow ranked titles,
	// at most DiversitySeedCap share one seed title and at most
	// DiversityGenreCap share one genre while other candidates remain. Zero
	// selects the Default* constants below.
	DiversityWindow   int `yaml:"diversity_window" json:"diversity_window"`
	DiversitySeedCap  int `yaml:"diversity_seed_cap" json:"diversity_seed_cap"`
	DiversityGenreCap int `yaml:"diversity_genre_cap" json:"diversity_genre_cap"`
	// DiversityExtraPages is how many TMDB Discover pages outside the dominant
	// genre a generation may fetch when the caps leave too few alternatives to
	// fill the first block. Zero selects DefaultDiversityExtraPages; -1 turns
	// the extra fetch off.
	DiversityExtraPages int `yaml:"diversity_extra_pages" json:"diversity_extra_pages"`
	// SteeringWeight is the score change of one session steering choice in
	// Discover. Zero selects DefaultSteeringWeight.
	SteeringWeight int `yaml:"steering_weight" json:"steering_weight"`
}

// Defaults for the optional recommendation diversity and steering keys, used
// when a key is absent (zero) so existing configuration files keep working.
const (
	DefaultDiversityWindow   = 10
	DefaultDiversitySeedCap  = 3
	DefaultDiversityGenreCap = 5
	DefaultSteeringWeight    = 20
	// DefaultDiversityExtraPages is one Discover page (20 titles), fetched only
	// for a crowded first block and cached by the TMDB client.
	DefaultDiversityExtraPages = 1
)

// ExtraCandidatePages returns the effective number of extra Discover pages; 0
// means the extra fetch is off.
func (r Recommendations) ExtraCandidatePages() int {
	switch r.DiversityExtraPages {
	case 0:
		return DefaultDiversityExtraPages
	case -1:
		return 0
	}
	return r.DiversityExtraPages
}

// Diversity returns the effective diversity window and caps.
func (r Recommendations) Diversity() (window, seedCap, genreCap int) {
	window, seedCap, genreCap = r.DiversityWindow, r.DiversitySeedCap, r.DiversityGenreCap
	if window == 0 {
		window = DefaultDiversityWindow
	}
	if seedCap == 0 {
		seedCap = DefaultDiversitySeedCap
	}
	if genreCap == 0 {
		genreCap = DefaultDiversityGenreCap
	}
	return window, seedCap, genreCap
}

// Load reads path, applies REELAY_* environment overrides, then validates.
//
// Warnings are conditions we deliberately allow but the operator should see
// (empty auth token on loopback, a database path that looks networked).
func Load(path string) (cfg *Config, warnings []string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read config %s: %w", path, err)
	}

	c := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	// Reject unknown keys: a typo'd setting that silently does nothing is the
	// single most expensive class of config bug to debug.
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	if err := applyEnv(c); err != nil {
		return nil, nil, err
	}

	warnings, err = c.Validate()
	if err != nil {
		return nil, warnings, err
	}
	return c, warnings, nil
}

// Addr is the listen address for the HTTP server.
func (c *Config) Addr() string { return net.JoinHostPort(c.Server.Bind, strconv.Itoa(c.Server.Port)) }

func (c *Config) NFSProbe() *fsprobe.NFSProbe {
	return fsprobe.NewNFSProbe(c.Library.NFSRoot, c.Downloader.SavePathTV, c.Library.TVRoot,
		c.Downloader.SavePathMovies, c.Library.MovieRoot)
}

// DefaultProfile returns the seed profile flagged default, else the first.
func (c *Config) DefaultProfile() *Profile {
	for i := range c.Profiles {
		if c.Profiles[i].Default {
			return &c.Profiles[i]
		}
	}
	if len(c.Profiles) > 0 {
		return &c.Profiles[0]
	}
	return nil
}

// EnabledIndexers is the subset the engine should actually poll.
func (c *Config) EnabledIndexers() []Indexer {
	out := make([]Indexer, 0, len(c.Indexers))
	for _, ix := range c.Indexers {
		if ix.Enabled {
			out = append(out, ix)
		}
	}
	return out
}
