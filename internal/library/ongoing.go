package library

// Ongoing items: an item whose kind declares how to tell that more units
// will be released (plugin.KindDef.Ongoing). Its known total is the count so
// far, so an entry at that total is caught up, not finished. The totals are
// refreshed daily (OngoingEntries, by the caller's loop, and RaiseTotals).

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// Ongoing reports whether more units of the item can still be released: the
// kind's Ongoing field holds one of its values.
func Ongoing(kind plugin.KindDef, item *Item) bool {
	o := kind.Ongoing
	return o != nil && slices.Contains(o.Values, item.Fields[o.Field].Text)
}

// CaughtUp reports whether the entry reached every unit known so far of an
// ongoing item: its primary track is at the known total. When the primary
// track is not active, the other tracks decide (Finished). Without a known
// total an entry is never caught up.
func CaughtUp(kind plugin.KindDef, item *Item, e Entry) bool {
	if !Ongoing(kind, item) {
		return false
	}
	for _, t := range activeTracks(kind, item) {
		if t.key == kind.Progress.PrimaryKey {
			return t.bounded && e.Progress[t.key] >= t.total
		}
	}
	return Finished(kind, item, e)
}

// OngoingEntry names an active entry of an ongoing item and its plugin.
type OngoingEntry struct {
	ItemID   int64
	PluginID string
}

// OngoingEntries returns the active entries (display run) of ongoing items
// from a source that have no pending or running job of jobKind and none that
// ended at or after olderThan.
func (l *Library) OngoingEntries(ctx context.Context, olderThan time.Time, jobKind string) ([]OngoingEntry, error) {
	var out []OngoingEntry
	for _, m := range l.reg.Manifests() {
		for _, k := range m.Kinds {
			if k.Ongoing == nil {
				continue
			}
			got, err := l.ongoingOfKind(ctx, m.ID, k, olderThan, jobKind)
			if err != nil {
				return nil, fmt.Errorf("ongoing entries: %w", err)
			}
			out = append(out, got...)
		}
	}
	return out, nil
}

// ongoingOfKind is OngoingEntries for one kind.
func (l *Library) ongoingOfKind(ctx context.Context, pluginID string, k plugin.KindDef, olderThan time.Time, jobKind string) ([]OngoingEntry, error) {
	args := []any{l.userID, string(Active), pluginID, k.Key, k.Ongoing.Field}
	for _, v := range k.Ongoing.Values {
		args = append(args, v)
	}
	args = append(args, jobKind, olderThan.UTC().Format(scheduleLayout))
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT i.id FROM `+viewEntryState+` e
		JOIN items i ON i.id = e.item_id AND i.user_id = ?
		WHERE e.status = ? AND i.plugin_id = ? AND i.kind = ? AND i.source <> 'manual' AND i.source_id <> ''
		AND EXISTS (SELECT 1 FROM item_fields f WHERE f.item_id = i.id AND f.key = ? AND f.text IN (`+placeholders(len(k.Ongoing.Values))+`))
		AND i.id NOT IN (SELECT COALESCE(CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.item_id') END, 0)
			FROM jobs j WHERE j.kind = ? AND (j.state IN ('pending','running') OR j.finished_at >= ?))
		ORDER BY i.id`, args...)
	if err != nil {
		return nil, err
	}
	var out []OngoingEntry
	for rows.Next() {
		e := OngoingEntry{PluginID: pluginID}
		if err := rows.Scan(&e.ItemID); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, e)
	}
	return out, closeRows(rows)
}

// RaiseTotals brings an ongoing item up to date from its source's answer: a
// stored total of a progress track is replaced by a higher incoming one, and
// the kind's Ongoing field by the incoming value. A total never goes down and
// one that is not stored is not added, so progress stays within its total.
// Nothing else of the item changes, and neither does its entry. It returns
// the keys written (Change keys); an item that is not ongoing (any more) is
// left alone. A value that cannot be stored is ErrInvalid and nothing is
// written. ErrNoEntry for an unknown item.
func (l *Library) RaiseTotals(ctx context.Context, itemID int64, in plugin.ItemData) ([]string, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("raise totals: %w", err)
	}
	defer tx.Rollback()
	it, err := l.loadItem(ctx, tx, `id = ?`, itemID)
	if err != nil {
		return nil, err
	}
	if it == nil {
		return nil, ErrNoEntry
	}
	def, err := l.kindDef(it.PluginID, it.Kind)
	if err != nil {
		return nil, err
	}
	if !Ongoing(def, it) {
		return nil, nil
	}
	fields := map[string]plugin.FieldValue{}
	if v := in.Fields[def.Ongoing.Field]; v.Text != "" {
		fields[def.Ongoing.Field] = v
	}
	for _, t := range def.Progress.Eligible {
		if t.TotalField == "" {
			continue
		}
		old, v := it.Fields[t.TotalField].Num, in.Fields[t.TotalField]
		if old != nil && v.Num != nil && *v.Num > *old {
			fields[t.TotalField] = v
		}
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, "field."+k)
	}
	applied, err := l.applyChangesTx(ctx, tx, itemID, plugin.ItemData{ItemSummary: plugin.ItemSummary{Fields: fields}}, nil, false, keys, nil)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("raise totals: %w", err)
	}
	return applied, nil
}
