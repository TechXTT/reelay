package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TechXTT/reelay/internal/model"
)

type TransitionRepository struct{ s *Store }

func (s *Store) Transitions() *TransitionRepository { return &TransitionRepository{s: s} }

func (r *TransitionRepository) Transition(ctx context.Context, subject model.SubjectType, id int64, to model.ItemState, reason, detail string) (model.StateTransition, error) {
	if !subject.ValidItem() || id <= 0 {
		return model.StateTransition{}, fmt.Errorf("transition: invalid subject %q:%d", subject, id)
	}
	lock, err := r.s.Locks().Acquire(ctx, subject, id, "", 30*time.Second)
	if err != nil {
		return model.StateTransition{}, err
	}
	defer func() { _ = lock.Release(context.WithoutCancel(ctx)) }()
	return r.TransitionLocked(ctx, lock, to, reason, detail)
}

func (r *TransitionRepository) TransitionLocked(ctx context.Context, lock *ItemLock, to model.ItemState, reason, detail string) (model.StateTransition, error) {
	var out model.StateTransition
	if lock == nil || !lock.Subject.ValidItem() || lock.ID <= 0 {
		return out, errors.New("transition requires an item lock")
	}
	if !to.Valid() {
		return out, fmt.Errorf("transition: invalid target state %q", to)
	}
	if err := requiredText("transition.reason", reason); err != nil {
		return out, err
	}

	now := r.s.nowUTC()
	err := r.s.InTx(ctx, func(tx *sql.Tx) error {
		from, err := itemState(ctx, tx, lock.Subject, lock.ID)
		if err != nil {
			return err
		}
		if !from.CanTransitionTo(to) {
			return fmt.Errorf("%s:%d %s -> %s: %w", lock.Subject, lock.ID, from, to, ErrInvalidTransition)
		}
		res, err := updateItemState(ctx, tx, lock.Subject, lock.ID, from, to, now)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("%s:%d changed concurrently: %w", lock.Subject, lock.ID, ErrConflict)
		}
		if err := insertTransition(ctx, tx, lock.Subject, lock.ID, from, to, reason, detail, now); err != nil {
			return err
		}
		out = model.StateTransition{
			SubjectType: lock.Subject, SubjectID: lock.ID, From: from, To: to,
			Reason: reason, Detail: detail, At: now,
		}
		return nil
	})
	return out, err
}

func (r *TransitionRepository) SearchRetryLocked(ctx context.Context, lock *ItemLock, next time.Time, reason, detail string, terminal bool) (model.StateTransition, error) {
	if lock == nil {
		return model.StateTransition{}, errors.New("search retry requires an item lock")
	}
	return r.rescheduleSearch(ctx, lock, next, reason, detail, terminal, true, nil)
}

// SearchRetryWithBudgetLocked schedules a regular retry after subtracting holds from search age.
func (r *TransitionRepository) SearchRetryWithBudgetLocked(ctx context.Context, lock *ItemLock, next time.Time,
	reason, detail string, giveUpAfter time.Duration) (model.StateTransition, error) {
	if lock == nil {
		return model.StateTransition{}, errors.New("search retry requires an item lock")
	}
	return r.rescheduleSearch(ctx, lock, next, reason, detail, false, true, &giveUpAfter)
}

// HoldLocked returns a searching item to wanted (or imported, for an upgrade
// search) to be searched again at next without counting a failed attempt, so a
// condition outside the release, such as low disk space, can never exhaust the
// search retries and fail the item.
func (r *TransitionRepository) HoldLocked(ctx context.Context, lock *ItemLock, next time.Time, reason, detail string) (model.StateTransition, error) {
	if lock == nil {
		return model.StateTransition{}, errors.New("search hold requires an item lock")
	}
	return r.rescheduleSearch(ctx, lock, next, reason, detail, false, false, nil)
}

func (r *TransitionRepository) rescheduleSearch(ctx context.Context, lock *ItemLock, next time.Time,
	reason, detail string, terminal, countAttempt bool, giveUpAfter *time.Duration) (model.StateTransition, error) {
	now := r.s.nowUTC()
	var out model.StateTransition
	err := r.s.InTx(ctx, func(tx *sql.Tx) error {
		var table = itemTable(lock.Subject)
		var from model.ItemState
		var importedPath string
		var firstWanted *time.Time
		var firstWantedRaw sql.NullString

		err := tx.QueryRowContext(ctx, `SELECT state, imported_path, first_wanted_at FROM `+table+` WHERE id=?`,
			lock.ID).Scan(&from, &importedPath, &firstWantedRaw)
		if err != nil {
			return err
		}
		if importedPath == "" && (!countAttempt || giveUpAfter != nil) {
			firstWanted, err = scanNullTime(firstWantedRaw)
			if err != nil {
				return err
			}
			if firstWanted != nil {
				held, err := updateSearchHold(ctx, tx, lock, *firstWanted, now, !countAttempt)
				if err != nil {
					return err
				}
				if giveUpAfter != nil {
					terminal = now.Sub(*firstWanted)-held >= *giveUpAfter
				}
			}
		}
		to := model.StateWanted
		if importedPath != "" {
			// A failed upgrade search does not invalidate the existing import.
			to = model.StateImported
		} else if terminal {
			to = model.StateFailed
		}
		validUpgradeFallback := to == model.StateImported && importedPath != ""
		if from != model.StateSearching || (!from.CanTransitionTo(to) && !validUpgradeFallback) {
			return fmt.Errorf("%s:%d %s -> %s: %w", lock.Subject, lock.ID, from, to, ErrInvalidTransition)
		}
		var nextValue any = nullTime(&next)
		if terminal || to == model.StateImported {
			nextValue = nil
		}
		attemptIncrement := 0
		if countAttempt {
			attemptIncrement = 1
		}
		res, err := tx.ExecContext(ctx, `UPDATE `+table+` SET state=?,
 search_attempts=search_attempts+?, next_search_at=?, last_error=?
	WHERE id=? AND state=?`, to, attemptIncrement, nextValue, detail, lock.ID, from)
		if err != nil {
			return fmt.Errorf("schedule retry: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		if err := insertTransition(ctx, tx, lock.Subject, lock.ID, from, to, reason, detail, now); err != nil {
			return err
		}
		out = model.StateTransition{SubjectType: lock.Subject, SubjectID: lock.ID,
			From: from, To: to, Reason: reason, Detail: detail, At: now}
		return nil
	})
	return out, err
}

// MarkImportedLocked records the library path and lifecycle transition in one
// transaction, so a file cannot be visible on disk while the item remains
// indefinitely stuck in importing after a process restart.
func (r *TransitionRepository) MarkImportedLocked(ctx context.Context, lock *ItemLock, path, quality, reason string) error {
	if lock == nil || path == "" || reason == "" {
		return errors.New("mark imported requires an item lock, path, and reason")
	}
	now := r.s.nowUTC()
	return r.s.InTx(ctx, func(tx *sql.Tx) error {
		from, err := itemState(ctx, tx, lock.Subject, lock.ID)
		if err != nil {
			return err
		}
		if from != model.StateImporting {
			return fmt.Errorf("%s:%d %s -> imported: %w", lock.Subject, lock.ID, from, ErrInvalidTransition)
		}
		res, err := tx.ExecContext(ctx, `UPDATE `+itemTable(lock.Subject)+` SET state='imported',
 imported_path=?, imported_quality=?, last_error='', next_search_at=NULL
 WHERE id=? AND state='importing'`, path, quality, lock.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		return insertTransition(ctx, tx, lock.Subject, lock.ID, from,
			model.StateImported, reason, path, now)
	})
}

func (r *TransitionRepository) MarkImported(ctx context.Context, subject model.SubjectType, id int64, path, quality, reason string) error {
	lock, err := r.s.Locks().Acquire(ctx, subject, id, "mark-imported", 10*time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release(context.WithoutCancel(ctx)) }()
	return r.MarkImportedLocked(ctx, lock, path, quality, reason)
}

func (r *TransitionRepository) RetryNow(ctx context.Context, subject model.SubjectType, id int64, reason string) error {
	return r.retryNow(ctx, subject, id, reason, true)
}

// RequestSearchNow schedules immediate work without abandoning an existing
// search, download, or import. Queue removal uses RetryNow after explicitly
// stopping the torrent; user-facing search actions must use this stricter path.
func (r *TransitionRepository) RequestSearchNow(ctx context.Context, subject model.SubjectType, id int64, reason string) error {
	return r.retryNow(ctx, subject, id, reason, false)
}

func (r *TransitionRepository) retryNow(ctx context.Context, subject model.SubjectType, id int64, reason string, allowBusy bool) error {
	lock, err := r.s.Locks().Acquire(ctx, subject, id, "manual-retry", time.Minute)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release(context.WithoutCancel(ctx)) }()
	return r.s.InTx(ctx, func(tx *sql.Tx) error {
		from, err := itemState(ctx, tx, subject, id)
		if err != nil {
			return err
		}
		if !allowBusy && (from == model.StateSearching || from.Active()) {
			return fmt.Errorf("%s:%d is %s: %w", subject, id, from, ErrItemBusy)
		}
		if from != model.StateWanted && !from.CanTransitionTo(model.StateWanted) {
			return fmt.Errorf("%s:%d %s -> wanted: %w", subject, id, from, ErrInvalidTransition)
		}
		res, err := tx.ExecContext(ctx, `UPDATE `+itemTable(subject)+` SET state='wanted',
 next_search_at=NULL, search_attempts=0, last_error='', first_wanted_at=COALESCE(first_wanted_at, ?)
 WHERE id=? AND state=?`, FormatTime(r.s.nowUTC()), id, from)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrConflict
		}
		return insertTransition(ctx, tx, subject, id, from, model.StateWanted,
			reason, "retry scheduled immediately", r.s.nowUTC())
	})
}

func (r *TransitionRepository) History(ctx context.Context, subject model.SubjectType, id int64, limit int) ([]model.StateTransition, error) {
	if !subject.ValidItem() || id <= 0 {
		return nil, fmt.Errorf("history: invalid subject %q:%d", subject, id)
	}
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := r.s.ro.QueryContext(ctx, `SELECT id, from_state, to_state,
 reason, detail, transitioned_at FROM state_transitions
 WHERE subject_type = ? AND subject_id = ?
 ORDER BY transitioned_at DESC, id DESC LIMIT ?`, subject, id, limit)
	if err != nil {
		return nil, fmt.Errorf("transition history %s:%d: %w", subject, id, err)
	}
	defer rows.Close()
	out := make([]model.StateTransition, 0)
	for rows.Next() {
		var v model.StateTransition
		var from sql.NullString
		var at string
		if err := rows.Scan(&v.ID, &from, &v.To, &v.Reason, &v.Detail, &at); err != nil {
			return nil, err
		}
		v.SubjectType, v.SubjectID = subject, id
		if from.Valid {
			v.From = model.ItemState(from.String)
		}
		v.At, err = ParseTime(at)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r *TransitionRepository) LastSearchAt(ctx context.Context, subject model.SubjectType, id int64) (*time.Time, error) {
	var at sql.NullString
	var err = r.s.ro.QueryRowContext(ctx, `SELECT MAX(transitioned_at) FROM state_transitions
 WHERE subject_type=? AND subject_id=? AND to_state='searching'`, subject, id).Scan(&at)

	if err != nil {
		return nil, err
	}
	return scanNullTime(at)
}

// pruneBatchSize bounds each PruneBefore delete so the single SQLite writer is
// never held for long.
const pruneBatchSize = 2000

// PruneBefore deletes transitions older than cutoff, always keeping the most
// recent transition of each item so it retains the reason for its current
// state. It deletes in bounded batches and returns the total removed.
func (r *TransitionRepository) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64

	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		res, err := r.s.rw.ExecContext(ctx, `DELETE FROM state_transitions WHERE id IN (
 SELECT t.id FROM state_transitions t
 WHERE t.transitioned_at < ?
 AND EXISTS (SELECT 1 FROM state_transitions n
  WHERE n.subject_type = t.subject_type AND n.subject_id = t.subject_id
  AND (n.transitioned_at > t.transitioned_at
   OR (n.transitioned_at = t.transitioned_at AND n.id > t.id)))
 ORDER BY t.transitioned_at, t.id LIMIT ?)`, FormatTime(cutoff), pruneBatchSize)
		if err != nil {
			return total, fmt.Errorf("prune transitions: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < pruneBatchSize {
			return total, nil
		}
	}
}

func itemTable(subject model.SubjectType) string {
	if subject == model.SubjectMovie {
		return "movies"
	}
	return "episodes"
}

func itemState(ctx context.Context, tx *sql.Tx, subject model.SubjectType, id int64) (model.ItemState, error) {
	var state model.ItemState
	err := tx.QueryRowContext(ctx, "SELECT state FROM "+itemTable(subject)+" WHERE id = ?", id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%s:%d: %w", subject, id, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("read %s:%d state: %w", subject, id, err)
	}
	return state, nil
}

func updateItemState(ctx context.Context, tx *sql.Tx, subject model.SubjectType, id int64, from, to model.ItemState, now time.Time) (sql.Result, error) {
	q := `UPDATE ` + itemTable(subject) + ` SET state = ?,
 first_wanted_at = CASE WHEN ? = 'wanted' THEN COALESCE(first_wanted_at, ?) ELSE first_wanted_at END,
 next_search_at = CASE WHEN ? IN ('searching','grabbed','downloading','importing','imported') THEN NULL ELSE next_search_at END
 WHERE id = ? AND state = ?`
	res, err := tx.ExecContext(ctx, q, to, to, FormatTime(now), to, id, from)
	if err != nil {
		return nil, fmt.Errorf("update %s:%d state: %w", subject, id, err)
	}
	return res, nil
}

func insertTransition(ctx context.Context, tx *sql.Tx, subject model.SubjectType, id int64, from, to model.ItemState, reason, detail string, at time.Time) error {
	var fromValue any
	if from != "" {
		fromValue = from
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO state_transitions
 (subject_type, subject_id, from_state, to_state, reason, detail, transitioned_at)
 VALUES (?, ?, ?, ?, ?, ?, ?)`, subject, id, fromValue, to, reason, detail, FormatTime(at))
	if err != nil {
		return fmt.Errorf("audit %s:%d transition: %w", subject, id, err)
	}
	return nil
}
