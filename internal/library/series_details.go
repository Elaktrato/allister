package library

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/allister/allister/internal/plugin"
)

// SeriesDetails is the owner's own data of a series, replaced as a whole by
// UpdateSeriesDetails: an empty value clears it.
type SeriesDetails struct {
	Title, CoverPath, Description string
	StartedOn, EndedOn            *time.Time
	Finished                      bool
	PartsTotal                    int
	LinkedItemID, ParentID        int64
	Fields                        map[string]plugin.FieldValue
}

// holdsOwn reports whether d holds any own value besides the title and the
// parent (see deleteEmptySeriesSQL).
func (d SeriesDetails) holdsOwn() bool {
	return d.CoverPath != "" || d.Description != "" || d.StartedOn != nil || d.EndedOn != nil || d.Finished ||
		d.PartsTotal > 0 || len(d.Fields) > 0 || d.LinkedItemID != 0
}

// prepareSeriesDetails checks d without the database and returns the field
// rows to store. ErrInvalid names the offending field.
func prepareSeriesDetails(kind plugin.KindDef, d *SeriesDetails) ([]fieldRow, error) {
	title, err := cleanSeriesTitle(d.Title)
	if err != nil {
		return nil, err
	}
	d.Title = title
	if err := checkImageRef("cover", d.CoverPath); err != nil {
		return nil, err
	}
	if err := cleanText("description", d.Description, multiLine); err != nil {
		return nil, err
	}
	// the cap counts the text as stored: line breaks normalised, trimmed
	desc := plugin.MultiLine(d.Description, utf8.RuneCountInString(d.Description))
	if utf8.RuneCountInString(desc) > maxSeriesDescriptionRunes {
		return nil, invalid("description is longer than %d characters", maxSeriesDescriptionRunes)
	}
	d.Description = desc
	for name, t := range map[string]*time.Time{"started_on": d.StartedOn, "ended_on": d.EndedOn} {
		if t != nil && (t.IsZero() || t.Year() < 1 || t.Year() > 9999) {
			return nil, invalid("%s is not a valid date", name)
		}
	}
	if d.PartsTotal < 0 || d.PartsTotal > maxSeriesPartsTotal {
		return nil, invalid("parts_total must be between 0 and %d", maxSeriesPartsTotal)
	}
	if d.LinkedItemID < 0 || d.ParentID < 0 {
		return nil, invalid("the linked entry and the parent series must be ids")
	}
	return normalizeFields(plugin.KindDef{Key: kind.Key, Fields: kind.SeriesFields}, d.Fields)
}

// UpdateSeriesDetails replaces the owner's data of the series (see
// SeriesDetails) in one transaction and bumps its updated_at. kind is the
// series' kind (another kind is ErrInvalid): Fields are validated against
// its SeriesFields like entry details; a linked entry must be an item of the
// series' plugin and of kind.SeriesLink.Kind; a parent series must be of the
// same plugin, not the series itself and no spin-off itself, and a series
// that has spin-offs cannot get a parent. ErrNoSeries for an unknown id,
// ErrInvalid (naming the field) for invalid data; nothing is stored then.
func (l *Library) UpdateSeriesDetails(ctx context.Context, id int64, kind plugin.KindDef, d SeriesDetails) error {
	rows, err := prepareSeriesDetails(kind, &d)
	if err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	defer tx.Rollback()
	var sPlugin, sKind string
	var curLink sql.NullInt64
	switch err := tx.QueryRowContext(ctx, `SELECT plugin_id, kind, linked_item_id FROM series WHERE id = ? AND user_id = ?`, id, l.userID).Scan(&sPlugin, &sKind, &curLink); {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNoSeries
	case err != nil:
		return fmt.Errorf("update series: %w", err)
	}
	if kind.Key != sKind {
		return invalid("kind %q is not the series' kind %q", kind.Key, sKind)
	}
	// an unchanged link stays even when its entry has left the list since
	if err := checkSeriesLink(ctx, tx, l.userID, sPlugin, kind, d.LinkedItemID, d.LinkedItemID != curLink.Int64); err != nil {
		return err
	}
	if err := checkSeriesParent(ctx, tx, l.userID, id, sPlugin, d.ParentID); err != nil {
		return err
	}
	if err := writeSeriesValues(ctx, tx, l.userID, id, d, rows); err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE series SET updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, id, l.userID); err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	return nil
}

// SetSeriesCoverIf replaces the series' cover with name only while it still
// holds expected (compare-and-set, like SetCoverPathIf), so a background
// download never overwrites a cover changed meanwhile. It reports whether the
// cover was set; an unknown series or another current value is false, nil.
func (l *Library) SetSeriesCoverIf(ctx context.Context, id int64, expected, name string) (bool, error) {
	if err := checkImageRef("cover", name); err != nil {
		return false, err
	}
	return l.compareAndSet(ctx, "set series cover", `UPDATE series SET cover_path = ?, updated_at = `+nowSQL+`
		WHERE id = ? AND user_id = ? AND cover_path = ?`, name, id, l.userID, expected)
}

// writeSeriesValues stores d (prepared by prepareSeriesDetails, with its
// field rows) as the values and fields of user userID's series; updated_at
// is left alone. The caller has verified the series' ownership.
func writeSeriesValues(ctx context.Context, tx *sql.Tx, userID, id int64, d SeriesDetails, rows []fieldRow) error {
	var started, ended *string
	if d.StartedOn != nil {
		v := plugin.DateOnly(*d.StartedOn).Format(dateLayout)
		started = &v
	}
	if d.EndedOn != nil {
		v := plugin.DateOnly(*d.EndedOn).Format(dateLayout)
		ended = &v
	}
	if _, err := tx.ExecContext(ctx, `UPDATE series SET title = ?, cover_path = ?, description = ?, started_on = ?, ended_on = ?,
		finished = ?, parts_total = ?, linked_item_id = ?, parent_id = ? WHERE id = ? AND user_id = ?`,
		d.Title, nullIfEmpty(d.CoverPath), nullIfEmpty(d.Description), started, ended,
		d.Finished, nullIfZero(int64(d.PartsTotal)), nullIfZero(d.LinkedItemID), nullIfZero(d.ParentID), id, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM series_fields WHERE series_id = ?`, id); err != nil {
		return err
	}
	for _, f := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO series_fields(series_id, key, vtype, text, num, date, seq) VALUES (?,?,?,?,?,?,?)`,
			id, f.key, string(f.vtype), f.text, f.num, f.date, f.seq); err != nil {
			return err
		}
	}
	return nil
}

// checkSeriesLink checks a linked entry (0 = none) against the kind's link;
// with listed it must also have a list entry (a newly chosen link). Another
// user's item does not exist for user userID.
func checkSeriesLink(ctx context.Context, tx *sql.Tx, userID int64, pluginID string, kind plugin.KindDef, itemID int64, listed bool) error {
	if itemID == 0 {
		return nil
	}
	if kind.SeriesLink == nil {
		return invalid("the series of kind %q cannot be linked to an entry", kind.Key)
	}
	var iPlugin, iKind string
	switch err := tx.QueryRowContext(ctx, `SELECT plugin_id, kind FROM items WHERE id = ? AND user_id = ?`, itemID, userID).Scan(&iPlugin, &iKind); {
	case errors.Is(err, sql.ErrNoRows):
		return invalid("the linked entry does not exist")
	case err != nil:
		return fmt.Errorf("update series: %w", err)
	}
	if iPlugin != pluginID || iKind != kind.SeriesLink.Kind {
		return invalid("the linked entry must be of kind %q of this plugin", kind.SeriesLink.Kind)
	}
	if !listed {
		return nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM entries WHERE item_id = ?`, itemID).Scan(&n); err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	if n == 0 {
		return invalid("the linked entry is not in your list")
	}
	return nil
}

// checkSeriesParent checks a parent series (0 = none): same plugin, not the
// series itself, no parent of its own, and the series has no spin-offs.
// Another user's series does not exist for user userID.
func checkSeriesParent(ctx context.Context, tx *sql.Tx, userID, id int64, pluginID string, parentID int64) error {
	if parentID == 0 {
		return nil
	}
	if parentID == id {
		return invalid("a series cannot be its own parent")
	}
	var pPlugin string
	var grand sql.NullInt64
	switch err := tx.QueryRowContext(ctx, `SELECT plugin_id, parent_id FROM series WHERE id = ? AND user_id = ?`, parentID, userID).Scan(&pPlugin, &grand); {
	case errors.Is(err, sql.ErrNoRows):
		return invalid("the parent series does not exist")
	case err != nil:
		return fmt.Errorf("update series: %w", err)
	}
	if pPlugin != pluginID {
		return invalid("the parent series belongs to another plugin")
	}
	if grand.Valid {
		return invalid("the parent series is itself a spin-off")
	}
	var children int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM series WHERE parent_id = ? AND user_id = ?`, id, userID).Scan(&children); err != nil {
		return fmt.Errorf("update series: %w", err)
	}
	if children > 0 {
		return invalid("a series with spin-offs cannot become a spin-off")
	}
	return nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullIfZero(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}

// SpinOffsOf returns the series whose parent is parentID, by title (case-
// insensitive), with their series fields.
func (l *Library) SpinOffsOf(ctx context.Context, parentID int64) ([]Series, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT `+seriesCols+` FROM series s WHERE s.parent_id = ? AND s.user_id = ?`, parentID, l.userID)
	if err != nil {
		return nil, fmt.Errorf("spin-offs: %w", err)
	}
	var list []*Series
	for rows.Next() {
		s, err := scanSeries(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("spin-offs: %w", err)
		}
		list = append(list, s)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("spin-offs: %w", err)
	}
	if err := attachSeriesFields(ctx, l.db, list...); err != nil {
		return nil, err
	}
	out := make([]Series, len(list))
	for i, s := range list {
		out[i] = *s
	}
	slices.SortStableFunc(out, func(a, b Series) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// ParentCandidates returns up to limit series of the plugin that can be a
// parent: no spin-off itself, none of exclude, whose title contains text
// (case-insensitive), ordered by title.
func (l *Library) ParentCandidates(ctx context.Context, pluginID, text string, limit int, exclude ...int64) ([]Series, error) {
	if limit <= 0 {
		return nil, nil
	}
	q := `SELECT ` + seriesCols + ` FROM series s WHERE s.user_id = ? AND s.plugin_id = ? AND s.parent_id IS NULL AND instr(lower(s.title), lower(?)) > 0`
	args := []any{l.userID, pluginID, text}
	for _, id := range exclude {
		q += ` AND s.id <> ?`
		args = append(args, id)
	}
	q += ` ORDER BY lower(s.title), s.id LIMIT ?`
	args = append(args, limit)
	rows, err := l.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("parent candidates: %w", err)
	}
	defer rows.Close()
	var out []Series
	for rows.Next() {
		s, err := scanSeries(rows)
		if err != nil {
			return nil, fmt.Errorf("parent candidates: %w", err)
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}
