package library

// Needs attention: entries with missing or inconsistent data. The checks are
// pure functions of a list row and its kind (AttentionChecks); Attention and
// AttentionRows run them in one pass over the plugin's list rows. A problem
// is named by its type, which is also what a dismissal will be keyed on.

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/allister/allister/internal/plugin"
)

// The problem types.
const (
	ProblemRating   = "rating"   // completed without a rating
	ProblemProgress = "progress" // completed, progress below the known total
	ProblemLength   = "length"   // time or units cannot be computed, or the total is missing
	ProblemCover    = "cover"    // no cover at all
	ProblemYear     = "year"     // the kind has a year field and it is empty
)

// Problem is one thing wrong with one entry. Fields are the keys of the
// kind's empty fields that would resolve it (length and year), in the
// kind's field order; the other types have none.
type Problem struct {
	ItemID int64
	Type   string
	Fields []string
}

// AttentionRow is a list row with its problems (at least one).
type AttentionRow struct {
	Row      Row
	Problems []Problem
}

// AttentionChecks runs every check on one row of kind k. Rating and progress
// read the entry's display run; cover and year are item data.
func AttentionChecks(k plugin.KindDef, r Row) []Problem {
	var out []Problem
	add := func(typ string, fields []string) {
		out = append(out, Problem{ItemID: r.Item.ID, Type: typ, Fields: fields})
	}
	if r.Entry.Status == Completed && r.Entry.Rating == nil {
		add(ProblemRating, nil)
	}
	if progressShort(k, r) {
		add(ProblemProgress, nil)
	}
	if f := lengthFields(k, r); len(f) > 0 {
		add(ProblemLength, f)
	} else if lengthUnfixable(k, r) {
		add(ProblemLength, nil)
	}
	if r.Item.CoverPath == "" {
		add(ProblemCover, nil)
	}
	if fd, ok := yearField(k); ok && !hasNum(r, fd.Key) {
		add(ProblemYear, []string{fd.Key})
	}
	return out
}

// yearField is the kind's number field "year", when it has one.
func yearField(k plugin.KindDef) (plugin.FieldDef, bool) {
	for _, f := range k.Fields {
		if f.Key == "year" && f.Type == plugin.FieldNumber {
			return f, true
		}
	}
	return plugin.FieldDef{}, false
}

// hasNum reports whether the item has a positive number in field key. A
// zero is how a source says "unknown", so it counts as empty.
func hasNum(r Row, key string) bool {
	v, ok := fieldNum(r, key)
	return ok && v > 0
}

// primaryTrack is the kind's primary progress track when it is active for
// the row's item.
func primaryTrack(k plugin.KindDef, r Row) (plugin.ProgressDef, bool) {
	pk := k.Progress.PrimaryKey
	if pk == "" || !activeKey(r, pk) {
		return plugin.ProgressDef{}, false
	}
	return k.Progress.Track(pk)
}

// progressShort: a completed display run whose primary progress is below
// the known total.
func progressShort(k plugin.KindDef, r Row) bool {
	if r.Entry.Status != Completed {
		return false
	}
	def, ok := primaryTrack(k, r)
	if !ok || def.TotalField == "" {
		return false
	}
	total, ok := fieldNum(r, def.TotalField)
	return ok && total > 0 && r.Entry.Progress[def.Key] < total
}

// lengthFields are the empty fields behind a length problem, in the kind's
// field order, listed once: the fields the statistics need for a time or
// units they cannot compute (the same rule the statistics page notes:
// StatsTime and StatsTrackValue) and the total of the primary track.
func lengthFields(k plugin.KindDef, r Row) []string {
	want := map[string]bool{}
	need := func(key string) {
		if key == "" {
			return
		}
		if _, ok := fieldOf(k, key); ok && !hasNum(r, key) {
			want[key] = true
		}
	}
	if st := k.Stats; st != nil {
		if td := st.Time; td != nil {
			if _, known := StatsTime(k, r); !known {
				need(td.CompletedField)
				if activeKey(r, td.UnitsKey) {
					need(td.PerUnitField)
					if def, ok := k.Progress.Track(td.UnitsKey); ok {
						need(def.TotalField)
					}
				}
			}
		}
		if ud := st.Units; ud != nil && r.Entry.Status == Completed && activeKey(r, ud.Key) {
			if v, known := StatsTrackValue(k, r, ud.Key); known && v == 0 {
				if def, ok := k.Progress.Track(ud.Key); ok {
					need(def.TotalField)
				}
			}
		}
	}
	// a total of 0 means unbounded by design: only a completed entry should
	// know how long it was
	if def, ok := primaryTrack(k, r); ok && r.Entry.Status == Completed {
		need(def.TotalField)
	}
	var out []string
	for _, f := range k.Fields {
		if want[f.Key] {
			out = append(out, f.Key)
		}
	}
	return out
}

// lengthUnfixable: the statistics cannot compute the time, but no field of
// the kind is empty that would change it (the track is simply not active).
// The row stays a length problem only when the kind declares a time and the
// entry is completed, as the statistics page counts it as missing.
func lengthUnfixable(k plugin.KindDef, r Row) bool {
	if k.Stats == nil || k.Stats.Time == nil {
		return false
	}
	_, known := StatsTime(k, r)
	return !known && r.Entry.Status == Completed
}

func fieldOf(k plugin.KindDef, key string) (plugin.FieldDef, bool) {
	for _, f := range k.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return plugin.FieldDef{}, false
}

// attentionRows is the one pass: the plugin's list rows with their
// problems. visible, when set, drops a problem (a dismissal filter): a row
// without a visible problem is left out.
func (l *Library) attentionRows(ctx context.Context, pluginID, lang string, visible func(Problem) bool) ([]AttentionRow, error) {
	m, ok := l.reg.Manifest(pluginID)
	if !ok {
		return nil, nil
	}
	var out []AttentionRow
	for _, k := range m.Kinds {
		rows, err := l.Rows(ctx, Query{PluginID: pluginID, Kind: k.Key}, lang, -1, 0)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			ps := AttentionChecks(k, r)
			if visible != nil {
				ps = slices.DeleteFunc(ps, func(p Problem) bool { return !visible(p) })
			}
			if len(ps) > 0 {
				out = append(out, AttentionRow{Row: r, Problems: ps})
			}
		}
	}
	slices.SortFunc(out, func(a, b AttentionRow) int { return cmp.Compare(a.Row.Item.ID, b.Row.Item.ID) })
	return out, nil
}

// Attention returns the problems of the plugin's list entries, items in id
// order, without the dismissed ones. Items without an entry are ignored.
func (l *Library) Attention(ctx context.Context, pluginID string) ([]Problem, error) {
	rows, err := l.AttentionRows(ctx, pluginID, "")
	if err != nil {
		return nil, err
	}
	var out []Problem
	for _, r := range rows {
		out = append(out, r.Problems...)
	}
	return out, nil
}

// AttentionRows is Attention with each entry's list row (titles resolved
// for lang), the page's data.
func (l *Library) AttentionRows(ctx context.Context, pluginID, lang string) ([]AttentionRow, error) {
	dismissed, err := l.dismissedAttention(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	return l.attentionRows(ctx, pluginID, lang, func(p Problem) bool { return !dismissed[dismissKey{p.ItemID, p.Type}] })
}

// AttentionHidden is the other side of AttentionRows: the rows with the
// problems that are dismissed and still there ("Show hidden"). A dismissal
// whose problem is gone is not listed.
func (l *Library) AttentionHidden(ctx context.Context, pluginID, lang string) ([]AttentionRow, error) {
	dismissed, err := l.dismissedAttention(ctx, pluginID)
	if err != nil || len(dismissed) == 0 {
		return nil, err
	}
	return l.attentionRows(ctx, pluginID, lang, func(p Problem) bool { return dismissed[dismissKey{p.ItemID, p.Type}] })
}

// dismissKey is one dismissal.
type dismissKey struct {
	item int64
	typ  string
}

// dismissedAttention is the plugin's dismissals.
func (l *Library) dismissedAttention(ctx context.Context, pluginID string) (map[dismissKey]bool, error) {
	out := map[dismissKey]bool{}
	err := l.scanRows(ctx, `SELECT d.item_id, d.problem FROM dismissed_attention d JOIN items i ON i.id = d.item_id WHERE i.user_id = ? AND i.plugin_id = ?`, []any{l.userID, pluginID},
		func(r *sql.Rows) error {
			var k dismissKey
			if err := r.Scan(&k.item, &k.typ); err != nil {
				return err
			}
			out[k] = true
			return nil
		})
	return out, err
}

// DismissAttention hides one problem type of one item from the page, the
// header count and Attention for good (until UndismissAttention). A second
// dismissal is a no-op; an unknown problem type is ErrInvalid, an unknown
// item (or another user's) errUnknownItem (ErrInvalid and ErrNoEntry).
func (l *Library) DismissAttention(ctx context.Context, itemID int64, problem string) error {
	if !validProblem(problem) {
		return invalid("unknown problem %q", problem)
	}
	var n int
	if err := l.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM items WHERE id = ? AND user_id = ?`, itemID, l.userID).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return errUnknownItem
	}
	_, err := l.db.ExecContext(ctx, `INSERT OR IGNORE INTO dismissed_attention(item_id, problem, dismissed_at)
VALUES (?, ?, `+nowSQL+`)`, itemID, problem)
	return err
}

// UndismissAttention shows a dismissed problem again; one that is not
// dismissed (or another user's item) is a no-op.
func (l *Library) UndismissAttention(ctx context.Context, itemID int64, problem string) error {
	if !validProblem(problem) {
		return invalid("unknown problem %q", problem)
	}
	_, err := l.db.ExecContext(ctx, `DELETE FROM dismissed_attention WHERE item_id = ? AND problem = ?
		AND item_id IN (SELECT id FROM items WHERE user_id = ?)`, itemID, problem, l.userID)
	return err
}

func validProblem(typ string) bool {
	return slices.Contains([]string{ProblemRating, ProblemProgress, ProblemLength, ProblemCover, ProblemYear}, typ)
}

// AttentionOf re-checks one item: its list row and its problems. An item
// without an entry (or an unknown one, or another user's) is nil, nil, nil.
func (l *Library) AttentionOf(ctx context.Context, itemID int64, lang string) ([]Problem, *Row, error) {
	row, err := l.Row(ctx, itemID, lang)
	if err != nil || row == nil {
		return nil, nil, err
	}
	k, err := l.kindDef(row.Item.PluginID, row.Item.Kind)
	if err != nil {
		return nil, nil, err
	}
	return AttentionChecks(k, *row), row, nil
}

// SetItemFields writes the given values of the item's editable fields and
// leaves everything else of it as stored (titles, other fields, terms,
// cover). A field that is unknown or not editable is ErrInvalid, like any
// value the kind refuses; ErrNoEntry for an unknown item.
func (l *Library) SetItemFields(ctx context.Context, itemID int64, set map[string]plugin.FieldValue) error {
	it, err := l.Item(ctx, itemID)
	if err != nil {
		return err
	}
	if it == nil {
		return ErrNoEntry
	}
	k, err := l.kindDef(it.PluginID, it.Kind)
	if err != nil {
		return err
	}
	for key := range set {
		if fd, ok := fieldOf(k, key); !ok || !fd.Editable {
			return invalid("%q is not an editable field", key)
		}
	}
	u := DetailsUpdate{Titles: it.Titles, Fields: map[string]plugin.FieldValue{}}
	for _, fd := range k.Fields {
		if !fd.Editable {
			continue
		}
		if v, ok := set[fd.Key]; ok {
			u.Fields[fd.Key] = v
		} else if v, ok := it.Fields[fd.Key]; ok {
			u.Fields[fd.Key] = v
		}
	}
	if k.Genres.Editable {
		u.Genres = it.Genres
	}
	if k.Tags.Editable {
		u.Tags = it.Tags
	}
	return l.UpdateDetails(ctx, itemID, u)
}
