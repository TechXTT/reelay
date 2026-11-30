package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TechXTT/reelay/internal/model"
)

type GrabRepository struct{ s *Store }

func (s *Store) Grabs() *GrabRepository { return &GrabRepository{s: s} }

// LastReleaseError also finds errors from a season pack anchored to another episode of the series.
func (r *GrabRepository) LastReleaseError(ctx context.Context, subject model.SubjectType, id, releaseID int64) (string, error) {
	var lastError string
	var err = r.s.ro.QueryRowContext(ctx, `SELECT g.last_error FROM grabs g
 WHERE g.subject_type=? AND g.release_id=? AND g.last_error<>''
   AND g.subject_id IN (SELECT ? UNION ALL SELECT anchor.id FROM episodes anchor
     WHERE ?='episode' AND anchor.series_id=(SELECT series_id FROM episodes WHERE id=?))
 ORDER BY g.updated_at DESC,g.id DESC LIMIT 1`, subject, releaseID, id, subject, id).Scan(&lastError)

	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return lastError, err
}

func (r *GrabRepository) Create(ctx context.Context, in model.Grab) (model.Grab, error) {
	if !in.SubjectType.ValidItem() || in.SubjectID <= 0 || in.ReleaseID <= 0 {
		return in, errors.New("grab requires a valid subject and release")
	}
	if err := requiredText("grab.torrent_hash", in.TorrentHash); err != nil {
		return in, err
	}
	if err := requiredText("grab.category", in.Category); err != nil {
		return in, err
	}
	if in.State == "" {
		in.State = model.GrabPending
	}
	if !in.State.Valid() {
		return in, fmt.Errorf("invalid grab state %q", in.State)
	}
	in.TorrentHash = strings.ToLower(in.TorrentHash)
	in.CreatedAt = r.s.nowUTC()
	in.UpdatedAt = in.CreatedAt
	if in.ProgressedAt.IsZero() {
		in.ProgressedAt = in.CreatedAt
	}
	err := r.s.InTx(ctx, func(tx *sql.Tx) error {
		if _, err := itemState(ctx, tx, in.SubjectType, in.SubjectID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO grabs (
 subject_type, subject_id, release_id, torrent_hash, category, state, progress,
 content_path, attempts, last_error, created_at, updated_at, progressed_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.SubjectType, in.SubjectID,
			in.ReleaseID, in.TorrentHash, in.Category, in.State, in.Progress,
			in.ContentPath, in.Attempts, in.LastError, FormatTime(in.CreatedAt),
			FormatTime(in.UpdatedAt), FormatTime(in.ProgressedAt))
		if err != nil {
			return fmt.Errorf("create grab: %w", err)
		}
		in.ID, err = res.LastInsertId()
		return err
	})
	return in, err
}

// CreateGrabbed records the client handoff and advances the item in one
// transaction. A torrent must never exist in the database without its item
// pointing at the same chosen release.
func (r *GrabRepository) CreateGrabbed(ctx context.Context, lock *ItemLock, in model.Grab, reason string) (model.Grab, error) {
	return r.CreateGrabbedFor(ctx, []*ItemLock{lock}, in, reason)
}

// CreateGrabbedFor records one downloader job for every item supplied by that
// job. A season pack therefore has one queue row while all covered episodes
// are reserved atomically and cannot launch competing downloads.
func (r *GrabRepository) CreateGrabbedFor(ctx context.Context, locks []*ItemLock, in model.Grab, reason string) (model.Grab, error) {
	if len(locks) == 0 {
		return in, errors.New("create grabbed requires at least one item lock")
	}
	lock := locks[0]
	if lock == nil || in.SubjectType != lock.Subject || in.SubjectID != lock.ID {
		return in, errors.New("create grabbed requires the matching item lock")
	}
	seen := make(map[int64]bool, len(locks))
	for _, itemLock := range locks {
		if itemLock == nil || itemLock.Subject != in.SubjectType || seen[itemLock.ID] {
			return in, errors.New("create grabbed requires distinct locks for one subject type")
		}
		if in.SubjectType == model.SubjectMovie && itemLock.ID != in.SubjectID {
			return in, errors.New("one movie grab cannot cover another movie")
		}
		seen[itemLock.ID] = true
	}
	if in.ReleaseID <= 0 || in.TorrentHash == "" || in.Category == "" {
		return in, errors.New("create grabbed requires release, hash, and category")
	}
	in.State = model.GrabPending
	in.TorrentHash = strings.ToLower(in.TorrentHash)
	in.CreatedAt = r.s.nowUTC()
	in.UpdatedAt, in.ProgressedAt = in.CreatedAt, in.CreatedAt
	err := r.s.InTx(ctx, func(tx *sql.Tx) error {
		type itemSearchState struct {
			state       model.ItemState
			firstWanted *time.Time
		}

		var table = itemTable(lock.Subject)
		states := make(map[int64]itemSearchState, len(locks))
		for i, itemLock := range locks {
			var from model.ItemState
			var firstWantedRaw sql.NullString

			err := tx.QueryRowContext(ctx, `SELECT state, first_wanted_at FROM `+table+` WHERE id=?`,
				itemLock.ID).Scan(&from, &firstWantedRaw)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%s:%d: %w", itemLock.Subject, itemLock.ID, ErrNotFound)
			}
			if err != nil {
				return err
			}
			if (i == 0 && from != model.StateSearching) || (i > 0 && from != model.StateWanted) {
				return fmt.Errorf("create grabbed for %s:%d from %s: %w",
					itemLock.Subject, itemLock.ID, from, ErrInvalidTransition)
			}
			firstWanted, err := scanNullTime(firstWantedRaw)
			if err != nil {
				return err
			}
			states[itemLock.ID] = itemSearchState{state: from, firstWanted: firstWanted}
		}
		var activeID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM grabs
 WHERE subject_type=? AND subject_id=?
 AND state IN ('pending','downloading','completed','importing') LIMIT 1`,
			in.SubjectType, in.SubjectID).Scan(&activeID)
		if err == nil {
			return fmt.Errorf("%s:%d already has active grab %d: %w",
				in.SubjectType, in.SubjectID, activeID, ErrItemBusy)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check active grab: %w", err)
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO grabs (
 subject_type, subject_id, release_id, torrent_hash, category, state, progress,
 content_path, attempts, last_error, created_at, updated_at, progressed_at
) VALUES (?, ?, ?, ?, ?, ?, 0, '', 0, '', ?, ?, ?)`, in.SubjectType, in.SubjectID,
			in.ReleaseID, in.TorrentHash, in.Category, in.State, FormatTime(in.CreatedAt),
			FormatTime(in.UpdatedAt), FormatTime(in.ProgressedAt))
		if err != nil {
			return fmt.Errorf("insert grab: %w", err)
		}
		in.ID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		for _, itemLock := range locks {
			searchState := states[itemLock.ID]
			from := searchState.state
			if searchState.firstWanted != nil {
				if _, err := updateSearchHold(ctx, tx, itemLock, *searchState.firstWanted, in.CreatedAt, false); err != nil {
					return err
				}
			}
			res, err = tx.ExecContext(ctx, `UPDATE `+table+` SET state='grabbed',
 chosen_release_id=?, next_search_at=NULL, last_error='' WHERE id=? AND state=?`,
				in.ReleaseID, itemLock.ID, from)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return ErrConflict
			}
			if err := insertTransition(ctx, tx, itemLock.Subject, itemLock.ID, from,
				model.StateGrabbed, reason, fmt.Sprintf("release_id=%d grab_id=%d", in.ReleaseID, in.ID), in.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	})
	return in, err
}

func (r *GrabRepository) Update(ctx context.Context, in model.Grab) error {
	if in.ID <= 0 || !in.State.Valid() || in.Progress < 0 || in.Progress > 1 {
		return errors.New("update grab: invalid id, state, or progress")
	}
	in.UpdatedAt = r.s.nowUTC()
	res, err := r.s.rw.ExecContext(ctx, `UPDATE grabs SET state=?, progress=?,
 content_path=?, attempts=?, last_error=?, updated_at=?, progressed_at=? WHERE id=?`,
		in.State, in.Progress, in.ContentPath, in.Attempts, in.LastError,
		FormatTime(in.UpdatedAt), nullTime(&in.ProgressedAt), in.ID)
	if err != nil {
		return fmt.Errorf("update grab %d: %w", in.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("grab %d: %w", in.ID, ErrNotFound)
	}
	return nil
}

// RecordDownloadWait preserves the last verified path and progress while the
// client cannot report a usable transfer status.
func (r *GrabRepository) RecordDownloadWait(ctx context.Context, id int64, reason string) error {
	now := FormatTime(r.s.nowUTC())
	_, err := r.s.rw.ExecContext(ctx, `UPDATE grabs SET last_error=?, updated_at=?, progressed_at=?
 WHERE id=? AND state IN ('pending','downloading','completed','importing')`, reason, now, now, id)
	if err != nil {
		return fmt.Errorf("record download wait for grab %d: %w", id, err)
	}
	return nil
}

func (r *GrabRepository) Get(ctx context.Context, id int64) (model.Grab, error) {
	return findOne(r.s.ro.QueryRowContext(ctx, selectGrabSQL+" WHERE id=?", id), scanGrab, fmt.Sprintf("grab %d", id))
}

func (r *GrabRepository) Active(ctx context.Context) ([]model.Grab, error) {
	rows, err := r.s.ro.QueryContext(ctx, selectGrabSQL+
		" WHERE state IN ('pending','downloading','completed','importing') ORDER BY created_at")
	if err != nil {
		return nil, fmt.Errorf("list active grabs: %w", err)
	}
	return collectRows(rows, scanGrab)
}

func (r *GrabRepository) History(ctx context.Context, limit, offset int) ([]model.Grab, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.s.ro.QueryContext(ctx, selectGrabSQL+
		" ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?", limit, offset)
	if err != nil {
		return nil, fmt.Errorf("grab history: %w", err)
	}
	return collectRows(rows, scanGrab)
}

func (r *GrabRepository) BySubject(ctx context.Context, subject model.SubjectType, id int64) ([]model.Grab, error) {
	if !subject.ValidItem() || id <= 0 {
		return nil, errors.New("list subject grabs: invalid subject or id")
	}
	rows, err := r.s.ro.QueryContext(ctx, selectGrabSQL+
		" WHERE subject_type=? AND subject_id=? ORDER BY created_at DESC, id DESC", subject, id)
	if err != nil {
		return nil, fmt.Errorf("list grabs for %s:%d: %w", subject, id, err)
	}
	return collectRows(rows, scanGrab)
}

const selectGrabSQL = `SELECT id, subject_type, subject_id, release_id,
 torrent_hash, category, state, progress, content_path, attempts, last_error,
 created_at, updated_at, progressed_at FROM grabs`

func scanGrab(row scanner) (model.Grab, error) {
	var v model.Grab
	var created, updated string
	var progressed sql.NullString
	err := row.Scan(&v.ID, &v.SubjectType, &v.SubjectID, &v.ReleaseID,
		&v.TorrentHash, &v.Category, &v.State, &v.Progress, &v.ContentPath,
		&v.Attempts, &v.LastError, &created, &updated, &progressed)
	if err != nil {
		return v, err
	}
	v.CreatedAt, err = ParseTime(created)
	if err != nil {
		return v, err
	}
	v.UpdatedAt, err = ParseTime(updated)
	if err != nil {
		return v, err
	}
	if t, err := scanNullTime(progressed); err != nil {
		return v, err
	} else if t != nil {
		v.ProgressedAt = *t
	}
	return v, nil
}

// BySubjects returns the grabs of every listed subject keyed by subject ID, newest first per subject.
func (r *GrabRepository) BySubjects(ctx context.Context, subject model.SubjectType, ids []int64) (map[int64][]model.Grab, error) {
	if !subject.ValidItem() {
		return nil, errors.New("list subject grabs: invalid subject")
	}
	grabs := make(map[int64][]model.Grab, len(ids))
	for _, chunk := range chunkIDs(ids) {
		rows, err := r.s.ro.QueryContext(ctx, selectGrabSQL+" WHERE subject_type=? AND subject_id IN ("+placeholders(len(chunk))+
			") ORDER BY created_at DESC, id DESC", append([]any{subject}, int64Args(chunk)...)...)
		if err != nil {
			return nil, fmt.Errorf("list grabs for %s subjects: %w", subject, err)
		}
		values, err := collectRows(rows, scanGrab)
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			grabs[value.SubjectID] = append(grabs[value.SubjectID], value)
		}
	}
	return grabs, nil
}
