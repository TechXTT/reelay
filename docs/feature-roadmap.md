# Reelay feature roadmap

Proposed features to improve how the service works day to day, written on
2026-10-04 after the codebase refactor. Each item is either confirmed missing in
the code at that date or listed as an open gap in
[product-plan.md](product-plan.md). Implemented items are marked with their
date.

Effort is a rough guess: **S** about a day, **M** a few days, **L** a week or more.

## Recommended order

1. **Batch 1, small reliability fixes:** 1, 2, 4, 6, 20.
2. **Batch 2, measurement:** 19, 16.
3. **Batch 3, larger product steps:** 7, 11, 13.
4. **Everything else** as needed.

## Reliability and downloads

1. **Free-space guard before grabbing (S).** Free space is only reported by the
   setup checks (`internal/api/setup.go`, `internal/fsprobe/space_*.go`). Check
   the download and library paths before handing a torrent to qBittorrent, and
   hold the grab with a clear "low disk" status when space is short. On a small
   NAS, a full disk is the most likely way an import fails.
   **Implemented 2026-10-04:** `downloader.min_free_space_mb` reserve; search
   and manual grabs check the library root and mapped download path, hold the
   item as `wanted` with reason `low_disk_space` (no attempt counted, never
   failed), and manual picks return 507. Verified with go build, vet,
   staticcheck, and `go test ./internal/... ./cmd/...` including new engine,
   store, and config tests.
2. **Download from torrent files, not just magnets (M).** Torznab results that
   only offer a `.torrent` file are skipped today, so many Prowlarr results go
   unused. Fetch the file and pass it to qBittorrent.
   **Implemented 2026-10-04:** migration 0009 adds `releases.download_url`;
   link-only Torznab results use a stand-in key, and the winner's `.torrent` is
   fetched at grab time (same host only, API key stripped from storage, 4 MiB
   cap, magnet redirects followed) and uploaded to qBittorrent with its real
   info hash. Verified with go build, vet, staticcheck, and
   `go test ./internal/... ./cmd/...` including new torrentfile, Torznab,
   qBittorrent, store, and engine tests; no live Prowlarr fetch was exercised.
3. **Dead-torrent detection by seeders (S).** Mark a grab stalled early when it
   stays at 0 seeds or peers past a short timeout, instead of waiting for the
   full stall timeout.
4. **Automatic retry of the next-best release (S).** When a grab fails or stalls,
   immediately grab the next accepted candidate from the saved results instead of
   waiting for the next search cycle.
   **Implemented 2026-10-04:** a failed, stalled or vanished grab immediately
   grabs the best non-blacklisted accepted candidate from the last search
   (evaluated within 24h, at most 3 fallbacks per search) through the shared
   manual-grab path. Verified with go build, vet, staticcheck, and
   `go test ./internal/... ./cmd/...` including six new engine tests.
5. **Import the existing library (M).** Scan the current movie and TV folders and
   register what is already there, so Reelay doesn't search for media you already
   own and new installs start in the right state.
6. **Duplicate preferred groups in quality profiles (S).** Reject or merge group
   names that differ only by case (e.g. "NTB" and "ntb") when the config is
   validated. Today the score for that group is picked at random (found by
   differential testing during the refactor).
   **Implemented 2026-10-04:** config validation and the profile API reject
   case-only duplicates; stored duplicates score the higher value. Verified with
   go build, vet, staticcheck, and `go test ./internal/... ./cmd/...` including
   new config, store, model, and scoring tests.

## Release quality

7. **Better-quality upgrades with a cutoff (M).** `upgrade_until` exists. Add a
   "Wanted upgrades" view and a periodic background search that replaces
   already-imported files below the cutoff, with a cap on how many upgrade
   downloads run at once.
   **Implemented 2026-10-07:** migration 0011 adds `upgrade_checked_at`;
   `schedules.upgrade_interval` (off by default) drives an hourly pass that
   moves imported items below their profile's `upgrade_until` back to wanted
   through the existing upgrade path, capped by `downloader.max_upgrade_grabs`;
   an Upgrades view and API list them and start a check on demand. Verified with
   go build, vet, staticcheck, `go test ./internal/... ./cmd/...` including new
   config, store, engine and API tests, and `npm run build`; the view was not
   checked in a browser.
8. **Anime episode-number mapping (M).** *Delivered in v0.3.0.* Metadata comes from TVmaze only. Map
   absolute episode numbers to season/episode numbers (the way XEM or AniDB do
   it) so anime packs match and import correctly.
9. **Score explanation on the dashboard (S).** Show each candidate's score
   breakdown (resolution, source, group, language, HDR) next to the existing
   rejection reasons, so tuning a profile isn't guesswork.
10. **Profile preview (S).** "Test this profile against the last search": re-score
    saved candidates under edited settings before saving them.
27. **Subtitle and dubbed-audio selection for torrents (M).** Let users choose
    desired subtitle languages and a specific dubbed-audio language when
    requesting a title or searching torrents. Use those choices to search and
    filter release candidates, show matching subtitle and audio languages in
    the results, and distinguish confirmed matches from unknown language
    information before a torrent is selected.

## Requests and household use

11. **Separate household logins with roles (L).** Today the operator bearer token
    is the only access boundary. Add per-user logins (or Jellyfin single sign-on)
    with request permissions and quotas; the product plan already lists this as
    future work.
    **Implemented 2026-10-07:** `auth.logins_enabled` lets household members sign
    in with their Jellyfin account (migration 0012 sessions, HttpOnly SameSite
    cookie plus a required request header); Jellyfin administrators and the
    bearer token are operators. Every route has an explicit access level, members
    only reach their own Discover, Requests, trials and stats, failed logins are
    rate-limited, and `auth.member_request_quota` limits new requests. Verified
    with go build, vet, staticcheck, `go test ./internal/... ./cmd/...` including
    new auth, session and Jellyfin-client tests, and `npm run build`; not
    exercised against a live Jellyfin server or in a browser.
12. **Request approval queue (M).** Optionally require operator approval for
    requests from certain users, or above a size limit.
13. **Per-user notifications (M).** Notify the person who made the request when
    their title is available, through their own ntfy topic or webhook.
    Availability messages already go through a retrying queue (the outbox), but
    each install has one destination.
    **Implemented 2026-10-07:** migration 0013 adds per-user destinations and a
    separate retrying outbox. Members choose an ntfy topic on
    `availability.user_ntfy_base_url`; operators may set webhook URLs. A Discover
    panel saves, removes and tests the destination. Verified with go build, vet,
    staticcheck, `go test ./internal/... ./cmd/...` including new store, engine and
    API tests, and `npm run build`; no live ntfy delivery or browser check.
14. **Calendar of upcoming episodes and releases (M).** Show upcoming air dates
    and when Reelay will start searching (air date plus grace). The metadata is
    already stored.
15. **Trial reminders (S).** Nudge a user who finished a trial but hasn't voted
    Continue or Stop after N days, and optionally stop the trial automatically.

## Recommendations

16. **Measure whether recommendations work (M).** The product plan's success
    measures (request rate, and whether requested titles get watched) aren't
    tracked yet. Record them per user and show them in a small stats panel
    before changing scorer weights.
    **Implemented 2026-10-07:** migration 0010 records each title's first offer
    (top 40 per user and type, backfilled from current cards);
    `GET /api/v1/recommendations/stats` and a Discover panel show offered,
    requested (rate), dismissed, rated, available, watched and completed counts
    per user over 7-365 days. Verified with go build, vet, staticcheck,
    `go test ./internal/... ./cmd/...` including new store, migration and API
    tests, and `npm run build`; the panel was not checked in a browser.
17. **"Because you watched X" groups (S).** The ranking already stores reasons.
    Group Discover cards by their seed title, so the reason behind each pick is
    visible.
18. **Watchlist import (M).** Pull a TMDB, Trakt or IMDb watchlist in as requests
    or as seeds for recommendations.

## Operations and visibility

19. **Metrics endpoint (S).** Add a `/metrics` endpoint (Prometheus format, or
    JSON) covering queue depth, search and grab success rates, indexer
    circuit-breaker state, import times, memory and SQLite size. Nothing like this
    exists yet.
    **Implemented 2026-10-04:** `GET /api/v1/metrics` (bearer auth, Prometheus
    text, no new dependency) exports item and grab states, outbox depth, indexer
    breaker state, SSE clients, database size, newest backup, Go memory, and
    in-process search, grab, failure and import counters with an import-duration
    histogram. Verified with go build, vet, staticcheck, and
    `go test ./internal/... ./cmd/...` including new metrics, store, engine, and
    API tests.
20. **Scheduled automatic backups with retention (S).** Backup and restore exist
    but only run manually (`--backup`, settings view). Add a nightly snapshot that
    keeps the last N copies.
    **Implemented 2026-10-04:** `database.backup_interval`, `backup_dir` and
    `backup_keep` drive an hourly-checked engine loop that writes timestamped
    `VACUUM INTO` snapshots and prunes only its own files; setup checks show the
    status. Verified with go build, vet, staticcheck, and
    `go test ./internal/... ./cmd/...` including new config and engine tests.
21. **Activity and history page (S).** A searchable log of grabs, imports,
    failures and state changes across all items. The data is already in
    `state_transitions`.
22. **Bulk actions (S).** Retry, search, delete or change the profile for many
    items at once from the dashboard.
23. **Live end-to-end smoke test (M).** A `--selftest` mode that runs a full
    search → grab → import → Jellyfin sync against a small test release. The
    setup checklist lists complete live journeys as not yet verified.

## Integrations

24. **More download clients (M each).** Transmission or Deluge behind the
    existing `downloader.Downloader` interface. Only qBittorrent is supported now.
25. **Plex support (L).** The README says the library layout works with Plex, but
    recommendations, availability and requests depend on the Jellyfin plugin.
26. **Usenet support (L).** Newznab indexers plus a SABnzbd or NZBGet downloader.
    This is a big scope increase, but it is the most common reason people pick
    the Sonarr/Radarr stack instead.

## Constraints for every item

1. Keep the single static binary, pure-Go SQLite, CGO off, and bounded memory
   for the 256 MB NAS target (see [architecture.md](architecture.md)).
2. Never edit applied migrations; add new numbered migrations instead.
3. Validate every new configuration key exhaustively, like the existing config.
4. Keep the downloader ownership boundary: Reelay only touches torrents in its
   own category.
