package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/TechXTT/reelay/internal/model"
)

// joinItemRequests joins movie or series row item to the times req of its first
// and last request. The TMDB id is the link, not the stored subject id: SQLite
// reuses row ids, so after a deletion a subject id can name another title.
func joinItemRequests(mediaType string) string {
	return ` LEFT JOIN (SELECT tmdb_id,MIN(requested_at) AS first_at,MAX(requested_at) AS last_at FROM media_requests
 WHERE media_type='` + mediaType + `' AND tmdb_id>0 GROUP BY tmdb_id) req ON req.tmdb_id=item.tmdb_id`
}

// itemRequestedFirst is true when a request created the item. Such a request is
// timed just before the item, while one for a title that an operator had added
// is later. The few seconds cover requests backfilled from older feedback rows.
// It needs joinItemRequests.
func itemRequestedFirst(mediaType string) string {
	const first = `COALESCE(julianday(req.first_at)<=julianday(item.added_at)+5.0/86400,0)`
	if mediaType == "series" {
		return first
	}
	// A movie's first transition names its origin, until the audit log is pruned.
	return `CASE (SELECT t.reason FROM state_transitions t WHERE t.subject_type='movie' AND t.subject_id=item.id AND t.from_state IS NULL
  AND t.transitioned_at>=item.added_at ORDER BY t.transitioned_at,t.id LIMIT 1)
 WHEN 'requested from Jellyfin recommendation' THEN 1 WHEN 'movie added through API' THEN 0 ELSE ` + first + ` END`
}

// activityTitles lists every row of table as a request row. It takes the source
// filter three times. Row ids are negative so they never equal a request id.
func activityTitles(mediaType, table, rowID string) string {
	return `SELECT ` + rowID + `,'','','` + mediaType + `',item.tmdb_id,item.title,item.year,
 MAX(item.added_at,COALESCE(req.last_at,'')),'','` + mediaType + `',item.id,NULL,'[]'
 FROM ` + table + ` item` + joinItemRequests(mediaType) + `
 WHERE ?='' OR (?='jellyfin' AND req.tmdb_id IS NOT NULL) OR (?='reelay' AND NOT (` + itemRequestedFirst(mediaType) + `))`
}

// untrackedRequests lists titles that were requested but have no movie or series
// any more, each once, as its newest request that is not withdrawn.
const untrackedRequests = `SELECT ` + requestIdentityColumns + `,cancelled_at,seasons_json FROM media_requests mr
 WHERE ?<>'reelay' AND NOT EXISTS(SELECT 1 FROM movies m WHERE mr.media_type='movie' AND m.tmdb_id=mr.tmdb_id)
 AND NOT EXISTS(SELECT 1 FROM series sr WHERE mr.media_type='series' AND sr.tmdb_id=mr.tmdb_id)
 AND mr.id=(SELECT x.id FROM media_requests x WHERE x.media_type=mr.media_type AND x.tmdb_id=mr.tmdb_id
  ORDER BY x.cancelled_at IS NOT NULL,x.requested_at DESC,x.id DESC LIMIT 1)`

var activityRows = untrackedRequests + ` UNION ALL ` + activityTitles("movie", "movies", "-2*item.id") +
	` UNION ALL ` + activityTitles("series", "series", "-2*item.id-1")

// Activity pages through every title Reelay tracks, newest first, whether an
// operator added it or a Jellyfin user requested it. A title is listed once,
// with everyone who requested it. Source limits the list to titles added in
// Reelay or requested in Jellyfin; a title can be both.
func (r *RequestRepository) Activity(ctx context.Context, source string, offset int, attention bool) ([]model.MediaRequest, error) {
	if source != "" && source != model.SourceReelay && source != model.SourceJellyfin {
		return nil, fmt.Errorf("unknown activity source %q", source)
	}
	args := make([]any, 7)
	for i := range args {
		args[i] = source
	}
	values, err := r.listRows(ctx, activityRows, args, offset, attention)
	if err != nil {
		return nil, err
	}
	for i := range values {
		if values[i].ID < 0 {
			values[i].ID = 0
		}
		values[i].ServerID, values[i].UserID = "", ""
	}
	titles, err := r.addProvenance(ctx, values)
	if err != nil {
		return nil, err
	}
	return values, r.linkJellyfinItems(ctx, values, titles)
}

type titleKey struct {
	mediaType string
	id        int64
}

type titleInfo struct {
	tmdbID                       int
	imdbID, profile, added, last string
	requestedFirst               bool
}

// AddProvenance fills the operator fields of listed requests. Rows that stand
// for a title get all its requesters, rows of one user only that user.
func (r *RequestRepository) AddProvenance(ctx context.Context, values []model.MediaRequest) error {
	_, err := r.addProvenance(ctx, values)
	return err
}

func (r *RequestRepository) addProvenance(ctx context.Context, values []model.MediaRequest) (map[titleKey]titleInfo, error) {
	titles, err := r.titleInfo(ctx, values)
	if err != nil {
		return nil, err
	}
	requesters, err := r.requesters(ctx, values)
	if err != nil {
		return nil, err
	}
	for i := range values {
		value := &values[i]
		for _, requester := range requesters[titleKey{value.MediaType, int64(value.TMDBID)}] {
			if value.UserID == "" || requester.RequestID == value.ID {
				value.Requesters = append(value.Requesters, requester)
			}
		}
		title, tracked := titles[titleKey{value.MediaType, value.SubjectID}]
		if !tracked || title.tmdbID != value.TMDBID {
			value.Sources = []string{model.SourceJellyfin}
			continue
		}
		if !title.requestedFirst {
			value.Sources = append(value.Sources, model.SourceReelay)
		}
		if len(value.Requesters) > 0 {
			value.Sources = append(value.Sources, model.SourceJellyfin)
		}
		value.QualityProfile = title.profile
		if value.AddedAt, err = scanNullTime(sql.NullString{String: title.added, Valid: title.added != ""}); err != nil {
			return nil, err
		}
		if value.LastActivityAt, err = scanNullTime(sql.NullString{String: title.last, Valid: title.last != ""}); err != nil {
			return nil, err
		}
	}
	return titles, nil
}

func (r *RequestRepository) titleInfo(ctx context.Context, values []model.MediaRequest) (map[titleKey]titleInfo, error) {
	titles := make(map[titleKey]titleInfo, len(values))
	lastActivity := map[string]string{
		"movie": `SELECT MAX(t.transitioned_at) FROM state_transitions t WHERE t.subject_type='movie' AND t.subject_id=item.id AND t.transitioned_at>=item.added_at`,
		// One index lookup per episode. As a join, SQLite walks every transition.
		"series": `SELECT MAX((SELECT t.transitioned_at FROM state_transitions t WHERE t.subject_type='episode' AND t.subject_id=ep.id
  AND t.transitioned_at>=item.added_at ORDER BY t.transitioned_at DESC LIMIT 1)) FROM episodes ep WHERE ep.series_id=item.id`,
	}
	for mediaType, table := range map[string]string{"movie": "movies", "series": "series"} {
		var ids []int64
		for _, value := range values {
			if value.MediaType == mediaType {
				ids = append(ids, value.SubjectID)
			}
		}
		for _, chunk := range chunkIDs(ids) {
			rows, err := r.s.ro.QueryContext(ctx, `SELECT item.id,item.tmdb_id,item.imdb_id,COALESCE((SELECT name FROM quality_profiles WHERE id=item.quality_profile_id),''),
 item.added_at,`+itemRequestedFirst(mediaType)+`,COALESCE((`+lastActivity[mediaType]+`),'') FROM `+table+` item`+joinItemRequests(mediaType)+` WHERE item.id IN (`+placeholders(len(chunk))+`)`, int64Args(chunk)...)
			if err != nil {
				return nil, fmt.Errorf("list %s provenance: %w", mediaType, err)
			}
			for rows.Next() {
				var id int64
				var title titleInfo
				if err := rows.Scan(&id, &title.tmdbID, &title.imdbID, &title.profile, &title.added, &title.requestedFirst, &title.last); err != nil {
					_ = rows.Close()
					return nil, err
				}
				titles[titleKey{mediaType, id}] = title
			}
			if err := rows.Close(); err != nil {
				return nil, err
			}
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
	}
	return titles, nil
}

func (r *RequestRepository) requesters(ctx context.Context, values []model.MediaRequest) (map[titleKey][]model.Requester, error) {
	requesters := make(map[titleKey][]model.Requester)
	for _, chunk := range chunkIDs(tmdbIDs(values)) {
		rows, err := r.s.ro.QueryContext(ctx, `SELECT mr.media_type,mr.tmdb_id,mr.id,mr.server_id,mr.user_id,COALESCE(u.display_name,''),mr.requested_at,mr.cancelled_at
 FROM media_requests mr LEFT JOIN jellyfin_users u ON u.server_id=mr.server_id AND u.user_id=mr.user_id
 WHERE mr.tmdb_id IN (`+placeholders(len(chunk))+`) ORDER BY mr.requested_at,mr.id`, int64Args(chunk)...)
		if err != nil {
			return nil, fmt.Errorf("list requesters: %w", err)
		}
		type entry struct {
			key   titleKey
			value model.Requester
		}
		entries, err := collectRows(rows, func(row scanner) (entry, error) {
			var e entry
			var requested string
			var cancelled sql.NullString
			err := row.Scan(&e.key.mediaType, &e.key.id, &e.value.RequestID, &e.value.ServerID, &e.value.UserID, &e.value.DisplayName, &requested, &cancelled)
			if err != nil {
				return e, err
			}
			if e.value.RequestedAt, err = ParseTime(requested); err != nil {
				return e, err
			}
			e.value.CancelledAt, err = scanNullTime(cancelled)
			return e, err
		})
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			requesters[e.key] = append(requesters[e.key], e.value)
		}
	}
	return requesters, nil
}

// linkJellyfinItems marks titles present on any Jellyfin server. A series added
// in Reelay has no TMDB id, so its IMDb id counts as well.
func (r *RequestRepository) linkJellyfinItems(ctx context.Context, values []model.MediaRequest, titles map[titleKey]titleInfo) error {
	type item struct{ serverID, itemID string }
	byTMDB, byIMDB := make(map[string]item), make(map[string]item)
	imdbIDs := make([]any, 0, len(values))
	for _, title := range titles {
		if title.imdbID != "" {
			imdbIDs = append(imdbIDs, title.imdbID)
		}
	}
	// One page holds at most MediaRequestListLimit titles, so one query is enough.
	ids := tmdbIDs(values)
	if len(ids)+len(imdbIDs) == 0 {
		return nil
	}
	rows, err := r.s.ro.QueryContext(ctx, `SELECT server_id,item_id,media_type,tmdb_id,imdb_id FROM jellyfin_items WHERE present=1
 AND (tmdb_id IN (`+placeholders(len(ids))+`) OR imdb_id IN (`+placeholders(len(imdbIDs))+`)) ORDER BY server_id DESC,item_id DESC`, append(int64Args(ids), imdbIDs...)...)
	if err != nil {
		return fmt.Errorf("find titles in Jellyfin: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var found item
		var mediaType, imdbID string
		var tmdbID int
		if err := rows.Scan(&found.serverID, &found.itemID, &mediaType, &tmdbID, &imdbID); err != nil {
			return err
		}
		byTMDB[fmt.Sprintf("%s:%d", mediaType, tmdbID)] = found
		byIMDB[mediaType+":"+imdbID] = found
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range values {
		value := &values[i]
		found, ok := item{}, false
		if value.TMDBID > 0 {
			found, ok = byTMDB[fmt.Sprintf("%s:%d", value.MediaType, value.TMDBID)]
		}
		if title, tracked := titles[titleKey{value.MediaType, value.SubjectID}]; !ok && tracked && title.tmdbID == value.TMDBID && title.imdbID != "" {
			found, ok = byIMDB[value.MediaType+":"+title.imdbID]
		}
		if ok {
			value.Available, value.LinkServerID, value.JellyfinItemID = true, found.serverID, found.itemID
		}
	}
	return nil
}

func tmdbIDs(values []model.MediaRequest) []int64 {
	var ids []int64
	for _, value := range values {
		if value.TMDBID > 0 {
			ids = append(ids, int64(value.TMDBID))
		}
	}
	return ids
}
