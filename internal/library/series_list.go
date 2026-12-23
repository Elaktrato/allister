package library

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// SeriesRow is one row of the series list with its resolved values (see
// ResolveSeries): Parts and Completed count the main parts (the spin-off
// parts when there is no main part), PartsTotal is the shown total (the
// larger of the expected and the counted parts), Cover the resolved cover; Updated is the
// newest update of any part (the series' own update when it has none).
type SeriesRow struct {
	Series           Series
	Parts, Completed int
	PartsTotal       int
	ParentID         int64
	Status           Status
	Cover            string
	Updated          time.Time
	// partsSeen: Updated already holds a part's update (seriesRows)
	partsSeen bool
}

// SeriesQuery selects series of one plugin. Text is a case-insensitive
// substring of the series title or of any part's titles; Status filters on
// the derived status; Sort is "" (newest update first) or "title".
type SeriesQuery struct {
	PluginID string
	Text     string
	Status   Status
	Sort     string
	Page     int
	PageSize int
}

// SeriesPage is one page of series rows; Page is the page actually returned.
type SeriesPage struct {
	Rows               []SeriesRow
	Total, Page, Pages int
}

// seriesRows loads every series of the plugin with resolved values and
// applies the text filter, in newest-update order. The status filter is not
// applied.
func (l *Library) seriesRows(ctx context.Context, q SeriesQuery) ([]SeriesRow, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+seriesCols+` FROM series s WHERE s.user_id = ? AND s.plugin_id = ?`, l.userID, q.PluginID)
	if err != nil {
		return nil, fmt.Errorf("list series: %w", err)
	}
	var out []SeriesRow
	for rows.Next() {
		s, err := scanSeries(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("list series: %w", err)
		}
		// Updated is the newest part update; a series without parts uses its own
		out = append(out, SeriesRow{Series: *s, ParentID: s.ParentID, Updated: s.UpdatedAt})
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("list series: %w", err)
	}
	byID := make(map[int64]*SeriesRow, len(out))
	for i := range out {
		byID[out[i].Series.ID] = &out[i]
	}
	// Only what SeriesRow shows is loaded: the parts' status, update and
	// cover, the linked item's kind, cover and number fields.
	main, spinOffs := map[int64][]Row{}, map[int64][]Row{}
	pr, err := l.db.QueryContext(ctx, `SELECT sp.series_id, sp.spin_off, e.status, e.updated_at, i.cover_path
		FROM series_parts sp JOIN series s ON s.id = sp.series_id
		JOIN `+viewEntryState+` e ON e.item_id = sp.item_id JOIN items i ON i.id = sp.item_id
		WHERE s.user_id = ? AND i.user_id = ? AND s.plugin_id = ? ORDER BY sp.series_id, sp.spin_off, sp.position`, l.userID, l.userID, q.PluginID)
	if err != nil {
		return nil, fmt.Errorf("list series parts: %w", err)
	}
	for pr.Next() {
		var id int64
		var spinOff bool
		var status, updated, cover string
		if err := pr.Scan(&id, &spinOff, &status, &updated, &cover); err != nil {
			pr.Close()
			return nil, fmt.Errorf("list series parts: %w", err)
		}
		at, err := time.Parse(time.RFC3339, updated)
		if err != nil {
			pr.Close()
			return nil, fmt.Errorf("list series parts: entry updated_at: %w", err)
		}
		if r := byID[id]; !r.partsSeen || at.After(r.Updated) {
			r.Updated, r.partsSeen = at, true
		}
		row := Row{Item: Item{CoverPath: cover}, Entry: Entry{Status: Status(status)}}
		if spinOff {
			spinOffs[id] = append(spinOffs[id], row)
		} else {
			main[id] = append(main[id], row)
		}
	}
	if err := closeRows(pr); err != nil {
		return nil, fmt.Errorf("list series parts: %w", err)
	}
	linked, err := l.seriesLinkedItems(ctx, q.PluginID)
	if err != nil {
		return nil, err
	}
	kinds := map[string]plugin.KindDef{}
	if m, ok := l.reg.Manifest(q.PluginID); ok {
		for _, k := range m.Kinds {
			kinds[k.Key] = k
		}
	}
	for i := range out {
		r := &out[i]
		// The part rows and the linked item are partial (see above and
		// seriesLinkedItems): only the outputs copied here are complete.
		res := ResolveSeries(r.Series, kinds[r.Series.Kind], linked[r.Series.ID], nil, main[r.Series.ID], spinOffs[r.Series.ID])
		parts := res.MainParts
		if parts == 0 {
			parts = res.SpinOffParts
		}
		r.Parts, r.Completed, r.PartsTotal, r.Status, r.Cover = parts, res.Completed, res.PartsTotal, res.Status, res.Cover
	}
	if text := strings.TrimSpace(plugin.TruncateRunes(q.Text, maxFilterRunes)); text != "" {
		keep, err := l.seriesMatching(ctx, q.PluginID, text)
		if err != nil {
			return nil, err
		}
		out = slices.DeleteFunc(out, func(r SeriesRow) bool { return !keep[r.Series.ID] })
	}
	slices.SortStableFunc(out, func(a, b SeriesRow) int {
		if c := b.Updated.Compare(a.Updated); c != 0 {
			return c
		}
		return cmp.Compare(b.Series.ID, a.Series.ID)
	})
	return out, nil
}

// seriesLinkedItems returns, per series of the plugin with a linked item,
// that item with only its kind, cover and number fields: a partial item,
// enough for the cover, the expected parts and the status that SeriesRow
// shows, not for the description, dates or other fields.
func (l *Library) seriesLinkedItems(ctx context.Context, pluginID string) (map[int64]*Item, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT s.id, li.kind, li.cover_path, f.key, f.num
		FROM series s JOIN items li ON li.id = s.linked_item_id
		LEFT JOIN item_fields f ON f.item_id = li.id AND f.num IS NOT NULL
		WHERE s.user_id = ? AND li.user_id = ? AND s.plugin_id = ?`, l.userID, l.userID, pluginID)
	if err != nil {
		return nil, fmt.Errorf("list series links: %w", err)
	}
	out := map[int64]*Item{}
	for rows.Next() {
		var id int64
		var kind, cover string
		var key sql.NullString
		var num sql.NullFloat64
		if err := rows.Scan(&id, &kind, &cover, &key, &num); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list series links: %w", err)
		}
		it := out[id]
		if it == nil {
			it = &Item{Kind: kind, CoverPath: cover, Fields: map[string]plugin.FieldValue{}}
			out[id] = it
		}
		if key.Valid && num.Valid {
			n := num.Float64
			it.Fields[key.String] = plugin.FieldValue{Num: &n}
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("list series links: %w", err)
	}
	return out, nil
}

// seriesMatching returns the ids of the plugin's series whose title or any
// part's titles contain text (ASCII case-insensitive, like the list's text
// filter).
func (l *Library) seriesMatching(ctx context.Context, pluginID, text string) (map[int64]bool, error) {
	if strings.ContainsRune(text, 0) {
		return nil, nil
	}
	pat := containsPattern(text)
	rows, err := l.db.QueryContext(ctx, `SELECT s.id FROM series s WHERE s.user_id = ? AND s.plugin_id = ? AND (lower(s.title) LIKE ? ESCAPE '\'
		OR EXISTS (SELECT 1 FROM series_parts sp JOIN item_titles t ON t.item_id = sp.item_id
			WHERE sp.series_id = s.id AND lower(t.text) LIKE ? ESCAPE '\'))`, l.userID, pluginID, pat, pat)
	if err != nil {
		return nil, fmt.Errorf("list series text: %w", err)
	}
	keep := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list series text: %w", err)
		}
		keep[id] = true
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("list series text: %w", err)
	}
	return keep, nil
}

// ListSeries returns a page of the plugin's series (every kind). Pages past
// the end return the last page.
func (l *Library) ListSeries(ctx context.Context, q SeriesQuery) (SeriesPage, error) {
	rows, err := l.seriesRows(ctx, q)
	if err != nil {
		return SeriesPage{}, err
	}
	if q.Status != "" {
		rows = slices.DeleteFunc(rows, func(r SeriesRow) bool { return r.Status != q.Status })
	}
	if q.Sort == "title" {
		slices.SortStableFunc(rows, func(a, b SeriesRow) int {
			return cmp.Or(cmp.Compare(strings.ToLower(a.Series.Title), strings.ToLower(b.Series.Title)), cmp.Compare(a.Series.ID, b.Series.ID))
		})
	}
	size := q.PageSize
	if size <= 0 {
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	total := len(rows)
	pages := max(1, (total+size-1)/size)
	pg := SeriesPage{Total: total, Pages: pages, Page: min(max(q.Page, 1), pages)}
	from := min((pg.Page-1)*size, total)
	pg.Rows = rows[from:min(from+size, total)]
	return pg, nil
}

// SeriesCounts returns the number of matching series per derived status (all
// five present); q.Status is ignored.
func (l *Library) SeriesCounts(ctx context.Context, q SeriesQuery) (map[Status]int, error) {
	rows, err := l.seriesRows(ctx, q)
	if err != nil {
		return nil, err
	}
	out := map[Status]int{}
	for _, s := range Statuses() {
		out[s] = 0
	}
	for _, r := range rows {
		out[r.Status]++
	}
	return out, nil
}

// HasSeries reports whether the plugin has any series.
func (l *Library) HasSeries(ctx context.Context, pluginID string) (bool, error) {
	var n int
	err := l.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM series WHERE user_id = ? AND plugin_id = ?)`, l.userID, pluginID).Scan(&n)
	return n == 1, err
}

// ItemSeries is the series an item belongs to, its 1-based position within
// its block and whether it is a spin-off part.
type ItemSeries struct {
	UID, Title string
	Position   int
	SpinOff    bool
}

// SeriesOfItems returns the series membership of the given items in one
// query; items in no series are absent from the map.
func (l *Library) SeriesOfItems(ctx context.Context, itemIDs []int64) (map[int64]ItemSeries, error) {
	out := map[int64]ItemSeries{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := l.db.QueryContext(ctx, `SELECT p.item_id, s.uid, s.title, p.position, p.spin_off FROM series_parts p JOIN series s ON s.id = p.series_id WHERE s.user_id = ? AND p.item_id IN (`+placeholders(len(args))+`)`, append([]any{l.userID}, args...)...) //nolint:gosec // G202: constant SQL and placeholders; values are bound
	if err != nil {
		return nil, fmt.Errorf("series of items: %w", err)
	}
	for rows.Next() {
		var id int64
		var is ItemSeries
		if err := rows.Scan(&id, &is.UID, &is.Title, &is.Position, &is.SpinOff); err != nil {
			rows.Close()
			return nil, fmt.Errorf("series of items: %w", err)
		}
		out[id] = is
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("series of items: %w", err)
	}
	return out, nil
}

// ActiveSeries is the bounded query behind the home page: the series of the
// listed plugins whose derived status is active, newest part update first,
// at most limit. The status is computed in SQL from per-series counts of
// the main parts (all parts when there is no main part) and the set
// expected number of parts by the same rules as
// DeriveSeriesStatus and expectedParts (a series without parts is planned) (a test compares them on every
// combination of up to three part statuses, with own and linked expected
// parts and spin-off parts): not all dropped, not (some completed, the rest
// dropped and at least the expected number completed or dropped), not all planned, and
// not (paused without any active). The cover and the expected parts are
// resolved like ResolveSeries does.
func (l *Library) ActiveSeries(ctx context.Context, pluginIDs []string, limit int) ([]SeriesRow, error) {
	if len(pluginIDs) == 0 || limit <= 0 {
		return nil, nil
	}
	// linkOK and partsKey are CASE expressions over the series' kind and the
	// linked item's kind, from each kind's SeriesLink.
	linkOK, linkArgs := "NULL", []any{}
	partsKey, partsArgs := "NULL", []any{}
	var okWhen, keyWhen []string
	for _, id := range pluginIDs {
		m, ok := l.reg.Manifest(id)
		if !ok {
			continue
		}
		for _, k := range m.Kinds {
			if k.SeriesLink == nil {
				continue
			}
			okWhen = append(okWhen, `WHEN s.plugin_id = ? AND s.kind = ? AND li.kind = ? THEN 1`)
			linkArgs = append(linkArgs, m.ID, k.Key, k.SeriesLink.Kind)
			if k.SeriesLink.PartsField != "" {
				keyWhen = append(keyWhen, `WHEN s.plugin_id = ? AND s.kind = ? AND li.kind = ? THEN ?`)
				partsArgs = append(partsArgs, m.ID, k.Key, k.SeriesLink.Kind, k.SeriesLink.PartsField)
			}
		}
	}
	if len(okWhen) > 0 {
		linkOK = `CASE ` + strings.Join(okWhen, " ") + ` END`
	}
	if len(keyWhen) > 0 {
		partsKey = `CASE ` + strings.Join(keyWhen, " ") + ` END`
	}
	// counted: a main part, or any part of a series without main parts (the
	// first part in block order is then the cover fallback either way).
	const counted = `(sp.spin_off = 0 OR hm.series_id IS NULL)`
	var args []any
	args = append(args, linkArgs...)
	args = append(args, l.userID)
	args = append(args, partsArgs...)
	args = append(args, maxSeriesPartsTotal, l.userID, l.userID)
	for _, id := range pluginIDs {
		args = append(args, id)
	}
	args = append(args, limit)
	//nolint:gosec // G202: constant SQL and placeholders; values are bound
	rows, err := l.db.QueryContext(ctx, `SELECT `+seriesCols+`,
			COALESCE(SUM(`+counted+` AND e.item_id IS NOT NULL), 0) AS n,
			COALESCE(SUM(`+counted+` AND e.status = 'completed'), 0) AS done,
			COALESCE(MAX(e.updated_at), '') AS updated,
			COALESCE(NULLIF(s.cover_path, ''),
				CASE WHEN `+linkOK+` = 1 THEN NULLIF(li.cover_path, '') END,
				(SELECT i2.cover_path FROM series_parts sp2 JOIN `+viewEntryState+` e2 ON e2.item_id = sp2.item_id
					JOIN items i2 ON i2.id = sp2.item_id AND i2.user_id = ? WHERE sp2.series_id = s.id ORDER BY sp2.spin_off, sp2.position LIMIT 1),
				'') AS cover,
			COALESCE(NULLIF(s.parts_total, 0),
				MIN(MAX(CAST((SELECT lf.num FROM item_fields lf WHERE lf.item_id = li.id AND lf.key = `+partsKey+`) AS INTEGER), 0), ?),
				0) AS expected,
			COALESCE(SUM(`+counted+` AND e.status = 'dropped'), 0) AS dropped,
			COALESCE(SUM(`+counted+` AND e.status = 'planned'), 0) AS planned,
			COALESCE(SUM(`+counted+` AND e.status = 'active'), 0) AS active,
			COALESCE(SUM(`+counted+` AND e.status = 'paused'), 0) AS paused
		FROM series s
		LEFT JOIN series_parts sp ON sp.series_id = s.id
		LEFT JOIN `+viewEntryState+` e ON e.item_id = sp.item_id
		LEFT JOIN items li ON li.id = s.linked_item_id AND li.user_id = ?
		LEFT JOIN (SELECT DISTINCT series_id FROM series_parts WHERE spin_off = 0) hm ON hm.series_id = s.id
		WHERE s.user_id = ? AND s.plugin_id IN (`+placeholders(len(pluginIDs))+`)
		GROUP BY s.id
		HAVING n > 0
		   AND NOT (n > 0 AND dropped = n)
		   AND NOT (done > 0 AND done + dropped = n AND done + dropped >= expected)
		   AND NOT (n > 0 AND planned = n)
		   AND NOT (active = 0 AND paused > 0)
		ORDER BY updated DESC, s.id DESC
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("active series: %w", err)
	}
	defer rows.Close()
	var out []SeriesRow
	for rows.Next() {
		var r SeriesRow
		var updated string
		var expected, dropped, planned, active, paused int
		s, err := scanSeries(rows, &r.Parts, &r.Completed, &updated, &r.Cover, &expected, &dropped, &planned, &active, &paused)
		if err != nil {
			return nil, fmt.Errorf("active series: %w", err)
		}
		r.Series, r.Status, r.ParentID = *s, Active, s.ParentID
		// shown like ResolveSeries: never below the counted parts
		r.PartsTotal = max(expected, r.Parts)
		if updated != "" {
			if r.Updated, err = time.Parse(time.RFC3339, updated); err != nil {
				return nil, fmt.Errorf("active series: entry updated_at: %w", err)
			}
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("active series: %w", err)
	}
	return out, nil
}
