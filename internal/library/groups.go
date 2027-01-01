package library

// Groups: how many units each group of an item has (plugin.GroupCount), as
// the item's source last reported it. The source keeps them current, so a new
// answer replaces them as a whole. See migration 00039.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// Group limits.
const (
	maxGroups     = 1000
	maxGroupValue = 100000
)

// MissingGroups names an item whose source was never asked for its groups.
type MissingGroups struct {
	ItemID   int64
	PluginID string
	Source   string
}

// normalizeGroups checks the groups and returns them by number. A kind
// without a group track has none.
func normalizeGroups(def plugin.KindDef, in []plugin.GroupCount) ([]plugin.GroupCount, error) {
	if def.Progress.GroupKey == "" || len(in) == 0 {
		return nil, nil
	}
	if len(in) > maxGroups {
		return nil, invalid("more than %d groups", maxGroups)
	}
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b plugin.GroupCount) int { return a.Number - b.Number })
	for i, g := range out {
		if g.Number < 1 || g.Number > maxGroupValue || g.Units < 1 || g.Units > maxGroupValue {
			return nil, invalid("a group needs a number and a unit count from 1 to %d", maxGroupValue)
		}
		if i > 0 && out[i-1].Number == g.Number {
			return nil, invalid("group %d appears twice", g.Number)
		}
	}
	return out, nil
}

// replaceGroups stores the normalised groups of the item in place
// of the stored ones and records that the source was asked at at.
func replaceGroups(ctx context.Context, tx *sql.Tx, itemID int64, groups []plugin.GroupCount, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM item_groups WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("save groups: %w", err)
	}
	for _, g := range groups {
		if _, err := tx.ExecContext(ctx, `INSERT INTO item_groups(item_id, number, units) VALUES (?,?,?)`, itemID, g.Number, g.Units); err != nil {
			return fmt.Errorf("save groups: %w", err)
		}
	}
	return touchGroups(ctx, tx, itemID, at)
}

// touchGroups records that the source of the item was asked at at.
func touchGroups(ctx context.Context, tx *sql.Tx, itemID int64, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO item_group_syncs(item_id, synced_at) VALUES (?, ?)
		ON CONFLICT(item_id) DO UPDATE SET synced_at = excluded.synced_at`,
		itemID, at.UTC().Format(scheduleLayout)); err != nil {
		return fmt.Errorf("save groups: %w", err)
	}
	return nil
}

// SaveGroups replaces the item's groups with the source's answer and records
// that the source was asked at at. An empty answer keeps the stored groups.
// The item's updated_at and its entry stay as they are. ErrNoEntry for an
// unknown item, ErrInvalid for groups that cannot be stored.
func (l *Library) SaveGroups(ctx context.Context, itemID int64, groups []plugin.GroupCount, at time.Time) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save groups: %w", err)
	}
	defer tx.Rollback()
	pluginID, kind, _, err := detailsMeta(ctx, tx, l.userID, itemID)
	if err != nil {
		return err
	}
	def, err := l.kindDef(pluginID, kind)
	if err != nil {
		return err
	}
	groups, err = normalizeGroups(def, groups)
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		err = touchGroups(ctx, tx, itemID, at)
	} else {
		err = replaceGroups(ctx, tx, itemID, groups, at)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save groups: %w", err)
	}
	return nil
}

// MissingGroups returns the items of a source, of every status, whose kind
// shows groups (plugin.SectionGroups), whose source was never asked for them
// and that have no pending or running job of jobKind.
func (l *Library) MissingGroups(ctx context.Context, jobKind string) ([]MissingGroups, error) {
	var out []MissingGroups
	err := l.scanRows(ctx, `SELECT i.id, i.plugin_id, i.kind, i.source FROM items i
		WHERE i.user_id = ? AND i.source <> 'manual' AND i.source_id <> '' 
		AND NOT EXISTS (SELECT 1 FROM item_group_syncs s WHERE s.item_id = i.id)
		AND NOT EXISTS (SELECT 1 FROM jobs j
			WHERE j.kind = ? AND j.state IN ('pending','running')
			AND CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.item_id') END = i.id)
		ORDER BY i.id`, []any{l.userID, jobKind},
		func(rows *sql.Rows) error {
			var s MissingGroups
			var kind string
			if err := rows.Scan(&s.ItemID, &s.PluginID, &kind, &s.Source); err != nil {
				return err
			}
			def, err := l.kindDef(s.PluginID, kind)
			if err == nil && slices.ContainsFunc(def.Sections, func(d plugin.SectionDef) bool { return d.Type == plugin.SectionGroups }) {
				out = append(out, s)
			}
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("missing groups: %w", err)
	}
	return out, nil
}

// GroupsLabel names the groups of a kind: "<units> per <group>", in the
// labels of its primary track and its group track.
func GroupsLabel(def plugin.KindDef) string {
	unit, _ := def.Progress.Track(def.Progress.PrimaryKey)
	group, _ := def.Progress.Track(def.Progress.GroupKey)
	return unit.PluralLabel() + " per " + strings.ToLower(group.Label)
}

// groupsPart is the groups part of a comparison, labelled "<group> 1: 10".
func groupsPart(def plugin.KindDef, it *Item, in []plugin.GroupCount) (changePart, bool) {
	groups, err := normalizeGroups(def, in)
	if err != nil {
		return changePart{change: Change{Key: "groups", Label: GroupsLabel(def)}, err: err}, true
	}
	if len(groups) == 0 {
		return changePart{}, false
	}
	track, _ := def.Progress.Track(def.Progress.GroupKey)
	items := func(gs []plugin.GroupCount) []listItem {
		out := make([]listItem, len(gs))
		for i, g := range gs {
			s := track.Label + " " + strconv.Itoa(g.Number) + ": " + strconv.Itoa(g.Units)
			out[i] = listItem{key: s, label: s}
		}
		return out
	}
	p := listPart("groups", GroupsLabel(def), items(it.Groups), items(groups))
	id := it.ID
	p.write = func(ctx context.Context, tx *sql.Tx) error {
		return replaceGroups(ctx, tx, id, groups, time.Now())
	}
	return p, true
}
