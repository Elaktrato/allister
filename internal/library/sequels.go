package library

// Sequel alerts, library side: which finished entries end a chain (no
// sequel of theirs is in the library), which sequels are missing from the
// library and not alerted yet, and the record of the alerted ones. The
// relation kind compared is the normalised "sequel" only; what a source
// says about the sequel (status, start) is read by the caller from Fields.

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// sequelRelation is the normalised relation kind that is checked.
const sequelRelation = "sequel"

// ChainEnd is a finished entry whose sequels (if any are stored) are all
// outside the library: the source is asked again for it.
type ChainEnd struct {
	ItemID   int64
	PluginID string
}

// MissingSequel is a sequel of a finished entry that is not in the library
// (no item with an entry) and was never alerted. PluginID is the plugin that
// declares the sequel's kind and source ("" when none does); Adult is the
// kind's adult flag read from the relation's fields.
type MissingSequel struct {
	FromItemID                       int64
	FromTitle                        string
	PluginID, Kind, Source, SourceID string
	Titles                           []plugin.Title
	Fields                           map[string]plugin.FieldValue
	Adult                            bool
}

// finishedItem is an item with an entry whose display run is completed.
type finishedItem struct {
	id             int64
	pluginID, kind string
	sequels        []plugin.Relation
}

// finishedWithSequels lists the sourced items of the plugins whose display
// run is Completed (by item id), each with its stored sequel relations (in
// stored order; the relation's Item.Kind is filled with the item's own kind
// when the relation names none).
func (l *Library) finishedWithSequels(ctx context.Context, pluginIDs []string) ([]*finishedItem, error) {
	if len(pluginIDs) == 0 {
		return nil, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(pluginIDs)), ",")
	args := []any{manualSource}
	for _, id := range pluginIDs {
		args = append(args, id)
	}
	//nolint:gosec // G202: only placeholders are joined into the SQL; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT i.id, i.plugin_id, i.kind
		FROM items i JOIN entries e ON e.item_id = i.id
		JOIN entry_runs r ON r.id = e.display_run_id
		WHERE r.status = 'completed' AND i.source <> '' AND i.source <> ? AND i.plugin_id IN (`+marks+`)
		ORDER BY i.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("finished items: %w", err)
	}
	var out []*finishedItem
	byID := map[int64]*finishedItem{}
	for rows.Next() {
		f := &finishedItem{}
		if err := rows.Scan(&f.id, &f.pluginID, &f.kind); err != nil {
			rows.Close()
			return nil, fmt.Errorf("finished items: %w", err)
		}
		out = append(out, f)
		byID[f.id] = f
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("finished items: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	rrows, err := l.db.QueryContext(ctx, `SELECT item_id, source, source_id, kind_item, titles_json, fields_json
		FROM `+tableRelations+` WHERE kind = ? ORDER BY item_id, seq`, sequelRelation)
	if err != nil {
		return nil, fmt.Errorf("finished items: %w", err)
	}
	for rrows.Next() {
		var id int64
		var r plugin.Relation
		var tj, fj string
		if err := rrows.Scan(&id, &r.Item.Source, &r.Item.ID, &r.Item.Kind, &tj, &fj); err != nil {
			rrows.Close()
			return nil, fmt.Errorf("finished items: %w", err)
		}
		f := byID[id]
		if f == nil {
			continue
		}
		if err := json.Unmarshal([]byte(tj), &r.Item.Titles); err != nil {
			rrows.Close()
			return nil, fmt.Errorf("finished items: %w", err)
		}
		if err := json.Unmarshal([]byte(fj), &r.Item.Fields); err != nil {
			rrows.Close()
			return nil, fmt.Errorf("finished items: %w", err)
		}
		r.Kind = sequelRelation
		if r.Item.Kind == "" {
			r.Item.Kind = f.kind
		}
		f.sequels = append(f.sequels, r)
	}
	if err := closeRows(rrows); err != nil {
		return nil, fmt.Errorf("finished items: %w", err)
	}
	return out, nil
}

// targetPlugin is the plugin that declares kind and serves source (an
// enabled one first, else the first installed); "" when none does.
func (l *Library) targetPlugin(kind, source string) string {
	found := ""
	for _, m := range l.reg.Manifests() {
		if !declares(m, kind, source) {
			continue
		}
		if l.reg.IsEnabled(m.ID) {
			return m.ID
		}
		if found == "" {
			found = m.ID
		}
	}
	return found
}

// declares reports whether manifest m has the kind and a source that serves it.
func declares(m plugin.Manifest, kind, source string) bool {
	if !slices.ContainsFunc(m.Kinds, func(k plugin.KindDef) bool { return k.Key == kind }) {
		return false
	}
	return slices.ContainsFunc(m.Sources, func(s plugin.SourceInfo) bool {
		return s.ID == source && (len(s.Kinds) == 0 || slices.Contains(s.Kinds, kind))
	})
}

// targetKind is the kind definition of kind in plugin pluginID.
func (l *Library) targetKind(pluginID, kind string) (plugin.KindDef, bool) {
	k, err := l.kindDef(pluginID, kind)
	return k, err == nil
}

// isAdult reports whether fields mark an item of kind k as adult.
func isAdult(k plugin.KindDef, fields map[string]plugin.FieldValue) bool {
	return k.AdultField != "" && fields[k.AdultField].Text == "yes"
}

// inList reports whether the identity is an item with an entry, matched like
// ListedSourceIDs (the item's own identity or an alias of a merged item).
// An empty pluginID matches any plugin.
func (l *Library) inList(ctx context.Context, pluginID, kind, source, id string) (bool, error) {
	q := `SELECT 1 FROM items i JOIN entries e ON e.item_id = i.id
		WHERE i.kind = ? AND i.source = ? AND i.source_id = ?`
	a := `SELECT 1 FROM item_aliases a JOIN entries e ON e.item_id = a.item_id
		WHERE a.kind = ? AND a.source = ? AND a.source_id = ?`
	args := []any{kind, source, id}
	if pluginID != "" {
		q += ` AND i.plugin_id = ?`
		a += ` AND a.plugin_id = ?`
		args = append(args, pluginID)
	}
	var n int
	err := l.db.QueryRowContext(ctx, `SELECT 1 WHERE EXISTS (`+q+`) OR EXISTS (`+a+`)`, append(args, args...)...).Scan(&n)
	switch {
	case err == sql.ErrNoRows:
		return false, nil
	case err != nil:
		return false, fmt.Errorf("sequel in list: %w", err)
	}
	return true, nil
}

// targetOf returns the plugin that holds a sequel's identity and whether it
// is in the list.
func (l *Library) targetOf(ctx context.Context, r plugin.Relation, cache map[[3]string]*targetInfo) (*targetInfo, error) {
	key := [3]string{r.Item.Kind, r.Item.Source, r.Item.ID}
	if t, ok := cache[key]; ok {
		return t, nil
	}
	t := &targetInfo{plugin: l.targetPlugin(r.Item.Kind, r.Item.Source)}
	var err error
	if t.listed, err = l.inList(ctx, t.plugin, r.Item.Kind, r.Item.Source, r.Item.ID); err != nil {
		return nil, err
	}
	cache[key] = t
	return t, nil
}

type targetInfo struct {
	plugin string
	listed bool
}

// SequelChainEnds lists the finished entries (display run Completed) of the
// given plugins that came from a source, except those with a stored sequel
// relation whose target is in the library (an item with an entry, any
// status, matched by source id or alias): their chain continues there.
func (l *Library) SequelChainEnds(ctx context.Context, pluginIDs []string) ([]ChainEnd, error) {
	items, err := l.finishedWithSequels(ctx, pluginIDs)
	if err != nil {
		return nil, err
	}
	cache := map[[3]string]*targetInfo{}
	var out []ChainEnd
next:
	for _, f := range items {
		for _, r := range f.sequels {
			t, err := l.targetOf(ctx, r, cache)
			if err != nil {
				return nil, err
			}
			if t.listed {
				continue next
			}
		}
		out = append(out, ChainEnd{ItemID: f.id, PluginID: f.pluginID})
	}
	return out, nil
}

// MissingSequels lists the sequel relations of the finished entries of the
// given plugins whose target is not in the library (an item without an
// entry counts as missing) and was never alerted (MarkSequelsNotified). One
// row per target: when several finished items list it, the first by title
// (then id) is the one it is reported for. The order is that of the
// finished items, then of their stored relations.
func (l *Library) MissingSequels(ctx context.Context, pluginIDs []string) ([]MissingSequel, error) {
	items, err := l.finishedWithSequels(ctx, pluginIDs)
	if err != nil {
		return nil, err
	}
	type from struct {
		f     *finishedItem
		title string
	}
	var froms []from
	for _, f := range items {
		if len(f.sequels) == 0 {
			continue
		}
		it, err := l.Item(ctx, f.id)
		if err != nil {
			return nil, err
		}
		if it == nil {
			continue
		}
		var fallback []string
		if k, ok := l.targetKind(f.pluginID, f.kind); ok {
			fallback = k.TitleFallback
		}
		froms = append(froms, from{f, ResolveTitle(it.Titles, "", fallback)})
	}
	slices.SortStableFunc(froms, func(a, b from) int {
		if c := cmp.Compare(strings.ToLower(a.title), strings.ToLower(b.title)); c != 0 {
			return c
		}
		return cmp.Compare(a.f.id, b.f.id)
	})
	notified, err := l.notifiedSequels(ctx)
	if err != nil {
		return nil, err
	}
	cache := map[[3]string]*targetInfo{}
	seen := map[[2]string]bool{}
	var out []MissingSequel
	for _, fr := range froms {
		for _, r := range fr.f.sequels {
			key := [2]string{r.Item.Source, r.Item.ID}
			if seen[key] || notified[key] {
				continue
			}
			t, err := l.targetOf(ctx, r, cache)
			if err != nil {
				return nil, err
			}
			if t.listed {
				continue
			}
			seen[key] = true
			m := MissingSequel{
				FromItemID: fr.f.id, FromTitle: fr.title,
				PluginID: t.plugin, Kind: r.Item.Kind, Source: r.Item.Source, SourceID: r.Item.ID,
				Titles: r.Item.Titles, Fields: r.Item.Fields,
			}
			if k, ok := l.targetKind(t.plugin, r.Item.Kind); ok {
				m.Adult = isAdult(k, r.Item.Fields)
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// notifiedSequels is the set of alerted (source, source id) pairs.
func (l *Library) notifiedSequels(ctx context.Context) (map[[2]string]bool, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT source, source_id FROM notified_sequels`)
	if err != nil {
		return nil, fmt.Errorf("notified sequels: %w", err)
	}
	out := map[[2]string]bool{}
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			rows.Close()
			return nil, fmt.Errorf("notified sequels: %w", err)
		}
		out[k] = true
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("notified sequels: %w", err)
	}
	return out, nil
}

// MarkSequelsNotified records the (source, source id) pairs as alerted, in
// one transaction. A pair that is already recorded keeps its first time.
func (l *Library) MarkSequelsNotified(ctx context.Context, keys [][2]string) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark sequels notified: %w", err)
	}
	defer tx.Rollback()
	ts := time.Now().UTC().Format(scheduleLayout)
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO notified_sequels(source, source_id, notified_at) VALUES (?,?,?)`, k[0], k[1], ts); err != nil {
			return fmt.Errorf("mark sequels notified: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark sequels notified: %w", err)
	}
	return nil
}
