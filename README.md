# Reelay

A single-binary release watcher and download automation service. It keeps a
queue of wanted movies and a watchlist of series, searches indexers for
matching releases, scores them against a quality profile, hands the winner to a
torrent client, and files the finished download into a media library layout that
Jellyfin or Plex can read.

Reelay is the request, discovery, scoring and import service. Prowlarr supplies
Torznab indexers and qBittorrent handles transfers. Jellyfin serves playable
media and syncs per-user Discover, trials and availability through the plugin.

The [Proxmox deployment guide](PROXMOX_DEPLOYMENT.md) covers a Debian Compose VM,
TrueNAS NFS, a separate Jellyfin LXC, and a reversible migration from Windows.

## Features

1. Movie queue and series monitoring backed by TMDB and TVmaze metadata.
2. Explainable scoring with persisted rejection reasons, manual overrides,
  retry backoff, and failed-release blacklisting.
3. qBittorrent category isolation, live progress, and stall recovery.
4. Hardlink-first imports, verified copy fallback, configurable naming,
  season-pack discovery, subtitle carry-over, and recycle-on-upgrade.
5. Versioned REST API, bearer auth with optional Jellyfin household logins,
  health checks, SSE, and a responsive UI.
6. Explainable per-user recommendations and an optional Jellyfin plugin that
  exposes missing titles as Discover libraries and routes requests to Reelay.
7. Discover previews with descriptions, TMDB audience ratings, cast, runtime,
   and click-to-play YouTube trailers or teasers.
8. Specific-season requests, withdrawal and retry, paginated Requests,
   persisted diagnostics, and accepted-release selection.
9. Per-user language and genre preferences, familiarity/diversity controls,
   dismissal undo, editable personal ratings, and sync freshness.
10. Torznab sources including Prowlarr, with magnet and torrent-file support.
11. Availability webhooks, playable Jellyfin links, setup/path checks, free-space
    visibility, and consistent SQLite backups with validated restore.
12. Series trials: one episode, three episodes, or the first season, followed by
    a required Continue/Stop vote and a personal rating from 1 to 5.
13. Optional automatic quality upgrades up to each profile's `upgrade_until`
    cutoff, capped by `downloader.max_upgrade_grabs`, with an Upgrades view.
14. A Tonight view of titles already playable in each viewer's own Jellyfin
    libraries, with session-only time and type filters and Save for later.
15. Everyday recommendations that name their source, keep one seed or genre from
    dominating (`recommendations.diversity_*`), report top-ten concentration,
    and accept session-only steering in Discover.
16. Per-viewer readiness: requested episodes and movies count as ready once the
    plugin confirms the viewer can see them, and service-wide problems appear as
    one operator incident and as plain waiting messages on each request.
17. A Subtitles view that audits which subtitle languages each movie and episode
    has, embedded or external, and downloads any missing language in small
    batches through the providers configured in Jellyfin, optionally following
    new media. Each language has its own state and retry, whatever other
    subtitles exist. Requesting a language for a title that already has
    subtitles requires Jellyfin plugin v0.2.1 or later.

In Discover, select a Jellyfin user, switch to Series, and choose **Try 1 episode**,
**Try 3 episodes**, or **Try first season** before requesting a title. Trials start
from the beginning and skip specials. Short series use up to three known episodes;
a season trial includes all known episodes of the first season. Future episodes
wait for their air date and grace period.

The updated Jellyfin plugin checks each user's watched episodes every minute.
Discover keeps a trial panel until that user watches the selected episodes and
submits both a Continue/Stop decision and a rating. Continue automatically monitors
the full series, including future episodes. Stop ends that user's request and
leaves other users' monitoring and shared downloads intact. The vote is required
to expand that trial; it does not block browsing or playback of other titles.
Trial tracking requires Jellyfin plugin v0.1.6 or later.

## Quickstart

1. Follow the [deployment guide](PROXMOX_DEPLOYMENT.md) to mount TrueNAS at
   `/srv/media` and prepare the local SSD configuration and state directories.
2. Copy `.env.example` to `.env` and `config.example.yaml` to `config.yaml`.
   Set a bearer token, the media UID/GID and the Debian VM's LAN bind address.
   Keep the example's automation hold until you configure qBittorrent and Torznab.
3. Build and verify the mount before starting any automation.

   ```sh
   docker compose config --quiet
   docker compose build reelay
   docker compose run --rm --no-deps storage-preflight
   ```

4. Configure the [mount-ordered launch](PROXMOX_DEPLOYMENT.md#4-enforce-launch-order-and-recover-storage).
   Open the Reelay URL on the Debian VM's configured LAN address and review
   **Settings → Setup checks**.

When moving an existing database, stop the old Reelay and make an offline copy
with any accompanying WAL and SHM files before running the new binary.
Startup, `--check`, and `--backup` can apply migrations. Follow the
[migration and rollback instructions](PROXMOX_DEPLOYMENT.md#6-migrate-the-windows-deployment).
The [Windows activation checklist](docs/setup-checklist.md) describes the
previous native deployment.

### Flags

| Flag        | Meaning                                            |
| ----------- | -------------------------------------------------- |
| `--config`  | Path to the config file (default `config.yaml`)    |
| `--dev`     | Text logs at debug level instead of JSON at `info` |
| `--check`   | Validate config and apply migrations, then exit    |
| `--check-storage` | Verify the NFS mount, hardlinks and reserve without opening SQLite |
| `--version` | Print version and exit                             |
| `--search`  | Run a one-shot parsed and scored indexer search    |
| `--grab`    | Hand one magnet to qBittorrent and follow status   |
| `--list-items` | List persisted movies, series, and episodes  |
| `--backup` | Write a consistent database snapshot to a new file, then exit |
| `--restore` | Validate a backup and restore to an absent configured database path |

## Configuration

`config.example.yaml` is fully commented and is the reference. Two rules worth
knowing before you edit it:

1. **Scalar keys outside object lists are overridable by environment variable**,
   uppercased with
  dots replaced by underscores: `server.auth_token` →
  `REELAY_SERVER_AUTH_TOKEN`. String lists take a comma-separated value. Lists
  of objects (indexers, profiles, path mappings) are file-only.
2. **Validation is exhaustive and fatal.** Unknown keys are rejected, so a typo
  cannot silently do nothing, and every problem in the file is reported at once
  with the offending key named.

Two settings are security-relevant:

1. `server.auth_token` is required whenever `server.bind` is not a loopback
  address. Reelay refuses to start otherwise, because this process holds your
  download client's credentials. On loopback an empty token is allowed and
  warns loudly.
2. `downloader.category_tv` / `category_movies` are the safety boundary. Reelay
  only ever acts on torrents carrying one of its own categories, so the other
  torrents in your client are invisible to it. Neither may be empty.

Series downloads are serialized per series. Reelay starts at most one torrent
for a series at a time. A selected season or multi-episode pack appears once in
the queue, reserves all wanted episodes it contains, and imports only those
reserved episodes. Multi-season packs receive an over-fetch penalty so a
bounded season pack wins when both can satisfy the current season.

For Prowlarr, set the indexer's `type: torznab`, use its endpoint as `base_url`
(for example `http://prowlarr:9696/1/api` inside Compose), and set
`api_key_env: REELAY_PROWLARR_API_KEY`. Supply that variable to the Reelay
process. The Prowlarr key and TMDB key are separate credentials. Torznab accepts
video results with a usable magnet, infohash or supported torrent-file URL.
See the [Compose configuration](PROXMOX_DEPLOYMENT.md#3-prepare-the-compose-stack).

## Storage

SQLite, one file, WAL mode. Timestamps are stored as fixed-width RFC3339 UTC so
lexicographic comparison equals chronological comparison and the values are
readable in the `sqlite3` CLI. Enumerations are `TEXT` with `CHECK` constraints,
so a typo'd state is a write error rather than a row no `switch` handles.

Migrations are numbered `.sql` files in `migrations/`, embedded in the binary and
applied on startup, each in its own transaction. Applied migrations are
checksummed: editing one after it has run is a fatal startup error, and a
database containing a migration the binary does not know about (a downgrade) is
refused rather than operated on.

**Keep `database.path` on local disk.** SQLite WAL relies on shared-memory
locking that SMB and NFS do not provide. With NFS deployment mode enabled,
Reelay checks the database filesystem before opening SQLite.

Settings provides **Download database backup**. The CLI also supports
`reelay --config config.yaml --backup backups/reelay.db`; the destination must
not exist. Restore requires stopping Reelay and using a new database destination.
It validates SQLite integrity and migration checksums and refuses to overwrite
an existing file. See [backup and restore](docs/setup-checklist.md#backup-and-restore).
Keep configuration and media backups separately; the snapshot contains SQLite state.

## Media layout

```text
/media/                  # /srv/media on Debian, one TrueNAS NFS dataset
  downloads/
    movies/              # qBittorrent reelay-movies
    tv/                  # qBittorrent reelay-tv
  library/
    movies/              # Jellyfin read-only Movies library
    tv/                  # Jellyfin read-only Shows library
```

Both containers see the same paths. Use ordinary directories in one dataset so
hardlinks preserve the download inode for qBittorrent seeding. An upgrade
stages a hardlink and atomically renames it into place. With storage NFS mode
enabled, missing mounts, permission failures and low free space hold Reelay's
grabs and imports. Settings and the authenticated health endpoint report the
live check. New releases must fit above the configured free-space reserve.

For other native deployments, `downloader.path_mappings` translates the client
path to the local path using the longest matching prefix. Linux paths match case
exactly. Drive-letter and UNC prefixes match Windows path semantics.

## Jellyfin

Jellyfin remains the consumer of imported media, and the optional plugin adds a
discovery and request surface without changing the import pipeline. Reelay owns
recommendations and requests; the plugin synchronizes library activity, creates
per-user virtual libraries, and treats Favorite as Request and Dislike as
Dismiss inside those virtual libraries. Playback never requests a title.
Currently owned and previously watched titles are excluded before ranking.

Point one library at each root, with the matching content type:

| Jellyfin library | Content type | Folder          |
| ---------------- | ------------ | --------------- |
| Movies           | Movies       | `//nas/Movies`  |
| Shows            | TV Shows     | `//nas/Series`  |

Two things to check:

1. If Jellyfin runs as a Windows service under `LocalSystem`, it cannot reach UNC
  paths at all. Run it as your own user account, or give the share guest read
  access.
2. Leave "Real time monitoring" on so new imports appear without waiting for the
  scheduled scan. If you would rather trigger it explicitly, set
  `library.post_import_webhook` to Jellyfin's
  `/Library/Refresh?api_key=...` and Reelay will POST to it after each import.

Existing media with raw release-name folders is left alone — Reelay only writes
files it imports itself, so an untidy library and a Reelay-managed one can
coexist in the same share indefinitely.

### Recommendation plugin

Recommendations require `metadata.tmdb_api_key` and
`recommendations.enabled: true`. Install the plugin from the catalog matching
your server, configure its Reelay URL and bearer token, test the connection,
then enable recommendation sync on the plugin page:

1. Jellyfin 10.11 catalog:
  `https://github.bozhilov.me/reelay/manifest.json`
2. Jellyfin 12 catalog:
  `https://github.bozhilov.me/reelay/manifest-preview.json`

The plugin configuration page shows two paths for every enabled Jellyfin user.
Add each path manually under Dashboard → Libraries, once as Movies and once as
Shows, and grant access only to that user. Jellyfin library permissions operate
at library level, which is why each user needs separate Discover libraries.

After enabling the plugin, run **Sync Reelay Recommendations** once from
Dashboard -> Scheduled Tasks so the per-user folders exist before you add them
as libraries. The plugin then performs a full sync at startup and every six hours. Favorites and
dislikes are checked every minute and written to a durable retry outbox before
being sent. Movie requests enter the wanted queue immediately. Series requests
from the plugin use `future_only` monitoring by default; change the series to
`all` in Reelay if you want its aired back catalogue. In Reelay's Discover view,
choose Latest season, All episodes, Future episodes, or Specific seasons before
requesting a series. Season 0 selects specials. Episodes wait for their air date
plus the configured grace period. Existing broader monitoring is preserved when
a narrower scope is requested for the same shared series.

The Requests view lists every title Reelay tracks, in pages of 100: those an
operator added in Reelay and those a Jellyfin user requested. A title appears
once, labelled with its source and, for requests, who asked for it. Filter it by
source or by Jellyfin user; members see only their own requests. Requests stay
listed after the recommendation leaves Discover. It shows download and import status, errors, retry timing, and series episode counts. Imported
media and availability confirmed by Jellyfin library sync are separate signals;
a series present in Jellyfin does not mean all its episodes are available.
With `auth.logins_enabled` off, the user selector is an operator filter under
Reelay's shared bearer token. With it on, household members sign in with their
Jellyfin account and see only their own data; see [Household logins](#household-logins).

#### Anime

Mark a series as anime when you add it, or later in its settings. Shows that
TVmaze files under Anime are marked by default, and your choice always wins.
Reelay then also matches releases that carry only an absolute episode number,
such as `Show - 17` or a batch `Show - 01-13`. The numbers are counted from the
TVmaze episode list and shown next to each episode. Specials are not counted, and
counting stops at a gap in the list rather than guess. A number that could mean
two different episodes, such as `Show S2 - 13`, is rejected with that reason;
**Results** next to an episode shows it. Sequels that TVmaze lists as their own
show are separate series.

#### Household logins

Set `auth.logins_enabled: true` (with `server.auth_token` and
`availability.jellyfin_servers`) to let Jellyfin users sign in with their
Jellyfin username and password. Reelay checks them against your Jellyfin server
and stores no passwords. Jellyfin administrators become operators; other users
enabled in Reelay become members who see only their own recommendations,
requests and trials and get 403 elsewhere. `auth.member_request_quota` and
`auth.member_quota_window` optionally cap how many new requests a member can
make. The static bearer token still works for the plugin, Prometheus and
scripts. Cookie-authenticated writes must send `X-Reelay-Request: 1`. See the
[setup checklist](docs/setup-checklist.md#household-logins).

Use **Attention needed** to filter persisted failures and **Diagnostics** to
inspect recent search history, retry timing, import errors, and candidate rejection
reasons. **Select release** is available for accepted candidates from the last
search. **Withdraw request** ends that user's subscription and pending notifications;
shared downloads continue. **Retry** schedules eligible failed or waiting subjects.

Set `availability.jellyfin_servers` to map the synchronized plugin server ID to
your Jellyfin base URL for **Open in Jellyfin** links. An optional
`availability.webhook_url` receives availability events after a completed library
sync. Delivery retries with a stable `X-Reelay-Event-ID`; receivers must deduplicate
that ID. See [availability setup](docs/setup-checklist.md#configure-availability).
For phone/browser notifications through ntfy, set `availability.webhook_format:
ntfy` and use your topic URL as `webhook_url`. Reelay sends a readable title
availability message directly, retaining the outbox retries. The default format
is JSON for other receivers.
With `availability.user_ntfy_base_url` set, each member can also choose their
own ntfy topic for personal "ready to watch" notifications.
Set it, test it, or remove it in the Notifications panel on the Discover view; the dashboard sign-in screen also keeps an "operator token" option.

Use the 1-5 selector on Reelay's Discover view to rate a suggestion without
requesting it. The suggestion is removed, high ratings become recommendation
seeds, and low ratings subtract from matching genres, keywords, and people.
The plugin also synchronizes Jellyfin's native per-user rating field when the
active Jellyfin client exposes a personal-rating control.

**Preferences** controls original languages, excluded genres, familiarity, and
the diversity bonus. Save, then **Refresh** Discover to apply them. Empty filters,
Balanced familiarity, and a 100% diversity bonus preserve the scorer defaults.
**Rating & dismissal history** lets you change personal ratings or undo an unrated
dismissal. Rated titles remain excluded from suggestions.

**Preview** shows the full description and available trailer choices. The TMDB
audience rating is out of 10; your personal rating is out of 5; the match score
measures recommendation fit. YouTube loads only when you choose playback.

The **Recommendation outcomes** panel on Discover shows, for the selected user, how many titles first offered in the last 90 days were requested, watched, completed, dismissed, rated, or became available.

The Jellyfin targets are pinned in `plugin/Directory.Build.props`. The Jellyfin
12 artifact is built against Jellyfin 12.1.0; use it with a 12.1 server.

## Development

Building from source requires Go 1.26 or newer. CI and the Docker build use
Go 1.27 and Node.js 22.

```bash
make build      # or .\make.ps1 build
make test
make lint       # go vet + staticcheck
make cross      # linux/amd64, linux/arm64, linux/armv7, windows/amd64
make plugin     # Jellyfin 10.11 and 12 plugin ZIPs
make test-all   # Go plus both plugin test targets
make bench-mem  # peak RSS over a simulated search lifecycle
```

`make test-race` needs cgo and a **64-bit** host C compiler. A Windows box with
only 32-bit MinGW cannot build it (`cc1.exe: sorry, unimplemented: 64-bit mode
not compiled in`); install MSYS2 UCRT64 or TDM-GCC-64, or let CI cover it — the
GitHub Actions workflow runs `-race` on Linux on every push.

The direct Go dependency set is `modernc.org/sqlite`, `gopkg.in/yaml.v3`,
`golang.org/x/time`, and `golang.org/x/sys`. The standard library supplies routing, gzip, SSE, clients,
filesystem work, and test fakes. The frontend uses TypeScript and Vite only as
development dependencies and has no runtime framework. Plugin production
dependencies are the exact `Jellyfin.Controller` and `Jellyfin.Model` packages;
xUnit and the .NET test SDK are test-only. Building the plugin requires the
.NET 10 SDK; the 10.11 artifact targets `net9.0` and the 12 artifact targets
`net10.0`.

This monorepo is licensed under GPL-3.0. The Go service and plugin share one
version and GitHub release, but remain separate runtime artifacts because
Jellyfin must load the plugin assembly inside its own process.

See [`docs/architecture.md`](docs/architecture.md) for the state machine and
search-to-import flow, and [`docs/product-plan.md`](docs/product-plan.md) for the
product improvement plan and delivery status. The
[setup checklist](docs/setup-checklist.md) covers activation, live verification,
and backup/restore.

## Legal

Reelay is a generic automation tool for indexers and download clients. It ships
with no content or indexer credentials. Enable the example Torznab entry after
configuring your sources. Reelay
neither hosts nor distributes anything. It speaks to whatever services you point
it at. Ensuring you have the right to download and store what you queue is the
operator's responsibility, and copyright law varies by jurisdiction.
