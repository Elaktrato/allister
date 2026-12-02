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
	return l.scheduleQuery(ctx, " AND a.airs_at > ? AND a.airs_at <= ?",
		[]any{from.UTC().Format(scheduleLayout), to.UTC().Format(scheduleLayout)}, -1)
}

// NotNotified returns the keys of keys (in their order, once each) that
// MarkNotified has not recorded.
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
		if !done[k] {
			done[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// MarkNotified records keys as notified at at; a key already recorded keeps
// its first time.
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
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, k.ItemID, k.Season, k.Number, ts); err != nil {
			return fmt.Errorf("mark notified: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark notified: %w", err)
	}
	return nil
}

// PruneNotified removes the records made before before and returns how many.
func (l *Library) PruneNotified(ctx context.Context, before time.Time) (int64, error) {
	res, err := l.db.ExecContext(ctx, `DELETE FROM notified_releases WHERE notified_at < ?`, before.UTC().Format(scheduleLayout))
	if err != nil {
		return 0, fmt.Errorf("prune notified releases: %w", err)
	}
	return res.RowsAffected()
}
