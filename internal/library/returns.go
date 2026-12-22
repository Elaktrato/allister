package library

// Returning entries: a finished entry whose kind releases in groups (see
// GroupBounded) can get a new group after it was completed, on the same item
// (a new season). Their schedules are refreshed on a slow cadence
// (FinishedSchedules, by the caller's loop) and the first release of each
// new group is notified once (NewGroups, MarkGroupsNotified).

import (
	"context"
	"fmt"
	"time"
)

// GroupKey identifies one new group of an item.
type GroupKey struct {
	ItemID int64
	Season int
}

// FinishedSchedules returns the completed entries (display run) whose
// schedule was never stored or is older than olderThan and that have no
// pending or running job of jobKind, limited to items from a source whose
// kind is GroupBounded with a known group total or a group value in the
// display run's progress: the finished entries a new group can show up on
// (NewGroup). The caller filters by source capability.
func (l *Library) FinishedSchedules(ctx context.Context, olderThan time.Time, jobKind string) ([]StaleSchedule, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT i.id, i.plugin_id, i.kind, i.source
		FROM `+viewEntryState+` e
		JOIN items i ON i.id = e.item_id AND i.user_id = ?
		LEFT JOIN item_schedules s ON s.item_id = e.item_id
		WHERE e.status = ? AND i.source <> 'manual' AND i.source_id <> ''
		AND (s.synced_at IS NULL OR s.synced_at < ?)
		AND NOT EXISTS (SELECT 1 FROM jobs j
			WHERE j.kind = ? AND j.state IN ('pending','running')
			AND CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.item_id') END = i.id)
		ORDER BY i.id`, l.userID, string(Completed), olderThan.UTC().Format(scheduleLayout), jobKind)
	if err != nil {
		return nil, fmt.Errorf("finished schedules: %w", err)
	}
	type cand struct {
		s    StaleSchedule
		kind string
	}
	var cands []cand
	var ids []any
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.s.ItemID, &c.s.PluginID, &c.kind, &c.s.Source); err != nil {
			rows.Close()
			return nil, fmt.Errorf("finished schedules: %w", err)
		}
		cands = append(cands, c)
		ids = append(ids, c.s.ItemID)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("finished schedules: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	totals, err := l.itemTotals(ctx, ids)
	if err != nil {
		return nil, err
	}
	progress, err := l.displayProgress(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []StaleSchedule
	for _, c := range cands {
		def, err := l.kindDef(c.s.PluginID, c.kind)
		if err != nil || !GroupBounded(def) {
			continue
		}
		g := def.Progress.GroupKey
		if scheduledTotals(def, totals[c.s.ItemID])[g] <= 0 && progress[c.s.ItemID][g] <= 0 {
			continue // the finished group is unknown: nothing could be new
		}
		out = append(out, c.s)
	}
	return out, nil
}

// NewGroups returns one stored release of each new group (NewGroup) of the
// completed entries that has a release at or after since and that
// MarkGroupsNotified has not recorded: the group's first release from since
// on, titles included, in air order, with the group's first air time in
// GroupStart (before since for a group that began earlier). Groups whose
// releases all aired before since are not listed. The caller filters by
// source capability.
func (l *Library) NewGroups(ctx context.Context, since time.Time) ([]ScheduledEntry, error) {
	if since.IsZero() {
		return nil, nil
	}
	rows, err := l.scheduleRows(ctx, false, since,
		" AND NOT EXISTS (SELECT 1 FROM notified_returns n WHERE n.item_id = a.item_id AND n.season = a.season)", nil, -1)
	if err != nil {
		return nil, err
	}
	seen := map[GroupKey]bool{}
	out := rows[:0]
	for _, r := range rows {
		k := GroupKey{ItemID: r.ItemID, Season: r.Season}
		if seen[k] {
			continue // a later release of a group already listed
		}
		seen[k] = true
		out = append(out, r)
	}
	return out, nil
}

// MarkGroupsNotified records keys as notified at at; a key already recorded
// keeps its first time. Keys of items the view does not own are skipped.
func (l *Library) MarkGroupsNotified(ctx context.Context, keys []GroupKey, at time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark groups notified: %w", err)
	}
	defer tx.Rollback()
	ts := at.UTC().Format(scheduleLayout)
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notified_returns(item_id, season, notified_at)
			SELECT id, ?, ? FROM items WHERE id = ? AND user_id = ? ON CONFLICT DO NOTHING`,
			k.Season, ts, k.ItemID, l.userID); err != nil {
			return fmt.Errorf("mark groups notified: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark groups notified: %w", err)
	}
	return nil
}
