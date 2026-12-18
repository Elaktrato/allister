package library

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// ReleaseKey identifies one release of an item, as the airings do.
type ReleaseKey struct {
	ItemID int64
	Season int
	Number int
}

// ReleasedBetween returns the stored airings of active entries with
// from < airs_at <= to (titles included), in air order: the releases that
// came out since the last check.
func (l *Library) ReleasedBetween(ctx context.Context, from, to time.Time) ([]ScheduledEntry, error) {
	return l.scheduleRows(ctx, true, time.Time{}, " AND a.airs_at > ? AND a.airs_at <= ?",
		[]any{from.UTC().Format(scheduleLayout), to.UTC().Format(scheduleLayout)}, -1)
}

// NotNotified returns the keys of keys (in their order, once each) that
// MarkNotified has not recorded. Keys of items the view does not own are
// left out.
func (l *Library) NotNotified(ctx context.Context, keys []ReleaseKey) ([]ReleaseKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	var ids []any
	for _, k := range keys {
		if !slices.Contains(ids, any(k.ItemID)) {
			ids = append(ids, k.ItemID)
		}
	}
	owned := map[int64]bool{}
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	irows, err := l.db.QueryContext(ctx, `SELECT id FROM items WHERE user_id = ? AND id IN (`+placeholders(len(ids))+`)`,
		append([]any{l.userID}, ids...)...)
	if err != nil {
		return nil, fmt.Errorf("notified releases: %w", err)
	}
	for irows.Next() {
		var id int64
		if err := irows.Scan(&id); err != nil {
			irows.Close()
			return nil, fmt.Errorf("notified releases: %w", err)
		}
		owned[id] = true
	}
	if err := closeRows(irows); err != nil {
		return nil, fmt.Errorf("notified releases: %w", err)
	}
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT item_id, season, number FROM notified_releases
		WHERE item_id IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return nil, fmt.Errorf("notified releases: %w", err)
	}
	defer rows.Close()
	done := map[ReleaseKey]bool{}
	for rows.Next() {
		var k ReleaseKey
		if err := rows.Scan(&k.ItemID, &k.Season, &k.Number); err != nil {
			return nil, fmt.Errorf("notified releases: %w", err)
		}
		done[k] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notified releases: %w", err)
	}
	var out []ReleaseKey
	for _, k := range keys {
		if owned[k.ItemID] && !done[k] {
			done[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// MarkNotified records keys as notified at at; a key already recorded keeps
// its first time. Keys of items the view does not own are skipped.
func (l *Library) MarkNotified(ctx context.Context, keys []ReleaseKey, at time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark notified: %w", err)
	}
	defer tx.Rollback()
	ts := at.UTC().Format(scheduleLayout)
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notified_releases(item_id, season, number, notified_at)
			SELECT id, ?, ?, ? FROM items WHERE id = ? AND user_id = ? ON CONFLICT DO NOTHING`,
			k.Season, k.Number, ts, k.ItemID, l.userID); err != nil {
			return fmt.Errorf("mark notified: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark notified: %w", err)
	}
	return nil
}

// PruneNotified removes the view user's records made before before and
// returns how many.
func (l *Library) PruneNotified(ctx context.Context, before time.Time) (int64, error) {
	res, err := l.db.ExecContext(ctx, `DELETE FROM notified_releases WHERE notified_at < ?
		AND item_id IN (SELECT id FROM items WHERE user_id = ?)`, before.UTC().Format(scheduleLayout), l.userID)
	if err != nil {
		return 0, fmt.Errorf("prune notified releases: %w", err)
	}
	return res.RowsAffected()
}
