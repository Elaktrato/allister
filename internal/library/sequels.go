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

// SequelKey identifies a sequel target: the alerted record and the
// one-row-per-target rule are keyed by it.
type SequelKey struct{ Kind, Source, SourceID string }

// MissingSequel is a sequel of a finished entry that is not in the library
// (no item with an entry) and was never alerted. PluginID is the plugin that
// declares the sequel's kind and source ("" when none does); Adult is the
// kind's adult flag read from the relation's fields.
//
// Callers must drop Adult rows while the target plugin hides adult titles,
// and rows whose PluginID is empty or not enabled (PluginID may name a
// disabled plugin).
type MissingSequel struct {
	FromItemID                       int64
	FromTitle                        string
	PluginID, Kind, Source, SourceID string
	Titles                           []plugin.Title
	Fields                           map[string]plugin.FieldValue
	Adult                            bool
}

// Key is the sequel's identity for MarkSequelsNotified.
func (m MissingSequel) Key() SequelKey { return SequelKey{m.Kind, m.Source, m.SourceID} }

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
	args := []any{l.userID, manualSource}
	for _, id := range pluginIDs {
		args = append(args, id)
	}
	//nolint:gosec // G202: only placeholders are joined into the SQL; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT i.id, i.plugin_id, i.kind
		FROM items i JOIN entries e ON e.item_id = i.id
		JOIN entry_runs r ON r.id = e.display_run_id
		WHERE i.user_id = ? AND r.status = 'completed' AND i.source <> '' AND i.source <> ? AND i.plugin_id IN (`+marks+`)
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
	args = append([]any{sequelRelation}, args...)
	//nolint:gosec // G202: only placeholders are joined into the SQL; values are bound
	rrows, err := l.db.QueryContext(ctx, `SELECT g.item_id, g.source, g.source_id, g.kind_item, g.titles_json, g.fields_json
		FROM `+tableRelations+` g JOIN items i ON i.id = g.item_id JOIN entries e ON e.item_id = i.id
		JOIN entry_runs r ON r.id = e.display_run_id
		WHERE g.kind = ? AND i.user_id = ? AND r.status = 'completed' AND i.source <> '' AND i.source <> ? AND i.plugin_id IN (`+marks+`)
		ORDER BY g.item_id, g.seq`, args...)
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
	on := l.reg.For(l.userID)
	for _, m := range l.reg.Manifests() {
		if !declares(m, kind, source) {
			continue
		}
		if on.IsEnabled(m.ID) {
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
		WHERE i.user_id = ? AND i.kind = ? AND i.source = ? AND i.source_id = ?`
	a := `SELECT 1 FROM item_aliases a JOIN entries e ON e.item_id = a.item_id
		WHERE a.user_id = ? AND a.kind = ? AND a.source = ? AND a.source_id = ?`
	args := []any{l.userID, kind, source, id}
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

// reportsRelations reports whether the kind declares a related section: only
// then does its source report relations worth asking for.
func (l *Library) reportsRelations(pluginID, kind string) bool {
	k, ok := l.targetKind(pluginID, kind)
	return ok && slices.ContainsFunc(k.Sections, func(s plugin.SectionDef) bool { return s.Type == plugin.SectionRelated })
}

// SequelChainEnds lists the finished entries (display run Completed) of the
// given plugins that came from a source and whose kind declares a related
// section, except those with a stored sequel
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
		if !l.reportsRelations(f.pluginID, f.kind) {
			continue
		}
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
// finished items, then of their stored relations. FromTitle is in the
// language titleLang gives for the finished item's plugin (nil or "": the
// kind's fallback order).
func (l *Library) MissingSequels(ctx context.Context, pluginIDs []string, titleLang func(pluginID string) string) ([]MissingSequel, error) {
	items, err := l.finishedWithSequels(ctx, pluginIDs)
	if err != nil {
		return nil, err
	}
	notified, err := l.notifiedSequels(ctx)
	if err != nil {
		return nil, err
	}
	cache := map[[3]string]*targetInfo{}
	type cand struct {
		f      *finishedItem
		rels   []plugin.Relation
		plugin []string
	}
	var cands []*cand
	var ids []any
	for _, f := range items {
		c := &cand{f: f}
		for _, r := range f.sequels {
			if notified[SequelKey{r.Item.Kind, r.Item.Source, r.Item.ID}] {
				continue
			}
			t, err := l.targetOf(ctx, r, cache)
			if err != nil {
				return nil, err
			}
			if t.listed {
				continue
			}
			c.rels = append(c.rels, r)
			c.plugin = append(c.plugin, t.plugin)
		}
		if len(c.rels) > 0 {
			cands = append(cands, c)
			ids = append(ids, f.id)
		}
	}
	if len(cands) == 0 {
		return nil, nil
	}
	titles := map[int64][]plugin.Title{}
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	trows, err := l.db.QueryContext(ctx, `SELECT item_id, lang, text FROM item_titles WHERE item_id IN (`+placeholders(len(ids))+`) ORDER BY rowid`, ids...)
	if err != nil {
		return nil, fmt.Errorf("sequel titles: %w", err)
	}
	for trows.Next() {
		var id int64
		var t plugin.Title
		if err := trows.Scan(&id, &t.Lang, &t.Text); err != nil {
			trows.Close()
			return nil, fmt.Errorf("sequel titles: %w", err)
		}
		titles[id] = append(titles[id], t)
	}
	if err := closeRows(trows); err != nil {
		return nil, fmt.Errorf("sequel titles: %w", err)
	}
	name := map[int64]string{}
	for _, c := range cands {
		var fallback []string
		if k, ok := l.targetKind(c.f.pluginID, c.f.kind); ok {
			fallback = k.TitleFallback
		}
		lang := ""
		if titleLang != nil {
			lang = titleLang(c.f.pluginID)
		}
		name[c.f.id] = ResolveTitle(titles[c.f.id], lang, fallback)
	}
	slices.SortStableFunc(cands, func(a, b *cand) int {
		if c := cmp.Compare(strings.ToLower(name[a.f.id]), strings.ToLower(name[b.f.id])); c != 0 {
			return c
		}
		return cmp.Compare(a.f.id, b.f.id)
	})
	seen := map[SequelKey]bool{}
	var out []MissingSequel
	for _, c := range cands {
		for i, r := range c.rels {
			key := SequelKey{r.Item.Kind, r.Item.Source, r.Item.ID}
			if seen[key] {
				continue
			}
			seen[key] = true
			m := MissingSequel{
				FromItemID: c.f.id, FromTitle: name[c.f.id],
				PluginID: c.plugin[i], Kind: r.Item.Kind, Source: r.Item.Source, SourceID: r.Item.ID,
				Titles: r.Item.Titles, Fields: r.Item.Fields,
			}
			if k, ok := l.targetKind(c.plugin[i], r.Item.Kind); ok {
				m.Adult = isAdult(k, r.Item.Fields)
			}
			out = append(out, m)
		}
	}
	return out, nil
}

// notifiedSequels is the set of the view user's alerted targets.
func (l *Library) notifiedSequels(ctx context.Context) (map[SequelKey]bool, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT kind, source, source_id FROM notified_sequels WHERE user_id = ?`, l.userID)
	if err != nil {
		return nil, fmt.Errorf("notified sequels: %w", err)
	}
	out := map[SequelKey]bool{}
	for rows.Next() {
		var k SequelKey
		if err := rows.Scan(&k.Kind, &k.Source, &k.SourceID); err != nil {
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

// MarkSequelsNotified records the targets as alerted for the view's user, in
// one transaction. A pair that is already recorded keeps its first time.
func (l *Library) MarkSequelsNotified(ctx context.Context, keys []SequelKey) error {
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
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO notified_sequels(user_id, kind, source, source_id, notified_at) VALUES (?,?,?,?,?)`, l.userID, k.Kind, k.Source, k.SourceID, ts); err != nil {
			return fmt.Errorf("mark sequels notified: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("mark sequels notified: %w", err)
	}
	return nil
}
