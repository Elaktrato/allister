package library

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SeriesPart is a part of a series and its 1-based position within its
// block (main parts or spin-off parts).
type SeriesPart struct {
	ItemID   int64
	Position int
	SpinOff  bool
}

// mapPartInsertErr turns the UNIQUE failure of a concurrent membership insert
// (the pre-check and the insert are not atomic across connections) into
// ErrAlreadyInSeries; other errors pass through.
func mapPartInsertErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrAlreadyInSeries
	}
	return err
}

// renumberSeries rewrites the positions of each block of a series (main
// parts, spin-off parts) densely (1..n, keeping the order). A series left
// without parts is deleted only when it holds nothing of its own (see
// deleteEmptySeriesSQL); otherwise it stays with zero parts. It reports
// whether the series still exists. The caller has verified that series
// seriesID is user userID's.
func renumberSeries(ctx context.Context, tx execer, userID, seriesID int64) (bool, error) {
	items, err := seriesMembers.renumber(ctx, tx, seriesID)
	if err != nil {
		return false, err
	}
	if len(items) == 0 {
		res, err := tx.ExecContext(ctx, deleteEmptySeriesSQL, seriesID, userID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n > 0 {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE series SET updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, seriesID, userID)
	return true, err
}

// AddPart adds the item to the series' main parts. The item must be of the series' plugin
// and kind (ErrInvalid), have an entry (ErrNoEntry) and be in no series
// (ErrAlreadyInSeries). With a positionField the item goes after the last part
// whose own number is not greater than the item's (parts without a number
// count as before it); without one, or without a number on the item, it is
// appended.
func (l *Library) AddPart(ctx context.Context, seriesID, itemID int64, positionField string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := addPartTx(ctx, tx, l.userID, seriesID, itemID, positionField); err != nil {
		return err
	}
	return tx.Commit()
}

// addPartTx is AddPart of user userID inside tx: another user's series is
// ErrNoSeries, another user's item ErrNoEntry.
func addPartTx(ctx context.Context, tx *sql.Tx, userID, seriesID, itemID int64, positionField string) error {
	var sPlugin, sKind string
	err := tx.QueryRowContext(ctx, `SELECT plugin_id, kind FROM series WHERE id = ? AND user_id = ?`, seriesID, userID).Scan(&sPlugin, &sKind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoSeries
	}
	if err != nil {
		return err
	}
	var iPlugin, iKind string
	err = tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.kind FROM items i JOIN `+tableEntries+` e ON e.item_id = i.id WHERE i.id = ? AND i.user_id = ?`, itemID, userID).Scan(&iPlugin, &iKind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoEntry
	}
	if err != nil {
		return err
	}
	if iPlugin != sPlugin || iKind != sKind {
		return invalid("the entry is not of the series' kind")
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM series_parts WHERE item_id = ?`, itemID).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrAlreadyInSeries
	}
	pos, err := insertPosition(ctx, tx, seriesID, itemID, positionField)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE series_parts SET position = position + 1 WHERE series_id = ? AND spin_off = 0 AND position >= ?`, seriesID, pos); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO series_parts(series_id, item_id, position) VALUES (?, ?, ?)`, seriesID, itemID, pos); err != nil {
		return mapPartInsertErr(err)
	}
	_, err = renumberSeries(ctx, tx, userID, seriesID)
	return err
}

// insertPosition returns the 1-based position among the main parts for a new
// part (see AddPart).
func insertPosition(ctx context.Context, tx *sql.Tx, seriesID, itemID int64, field string) (int, error) {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM series_parts WHERE series_id = ? AND spin_off = 0`, seriesID).Scan(&total); err != nil {
		return 0, err
	}
	if field == "" {
		return total + 1, nil
	}
	var mine sql.NullFloat64
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT f.num FROM item_fields f WHERE f.item_id = ? AND f.key = ? AND f.num IS NOT NULL ORDER BY f.seq LIMIT 1)`, itemID, field).Scan(&mine); err != nil {
		return 0, err
	}
	if !mine.Valid {
		return total + 1, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.position, (SELECT f.num FROM item_fields f WHERE f.item_id = p.item_id AND f.key = ? AND f.num IS NOT NULL ORDER BY f.seq LIMIT 1) FROM series_parts p WHERE p.series_id = ? AND p.spin_off = 0 ORDER BY p.position`, field, seriesID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	pos := 1
	for rows.Next() {
		var p int
		var num sql.NullFloat64
		if err := rows.Scan(&p, &num); err != nil {
			return 0, err
		}
		if !num.Valid || num.Float64 <= mine.Float64 {
			pos = p + 1
		}
	}
	return pos, rows.Err()
}

// MovePart moves the item one place up (delta -1) or down (+1) within its
// block (main parts or spin-off parts). Moving past either end of the block
// does nothing; an item that is not a part of
// the series is ErrNoSeries.
func (l *Library) MovePart(ctx context.Context, seriesID, itemID int64, delta int) error {
	if delta != -1 && delta != 1 {
		return invalid("move by -1 or 1")
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ownedSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	found, moved, err := seriesMembers.move(ctx, tx, seriesID, itemID, delta)
	if err != nil {
		return err
	}
	if !found {
		return ErrNoSeries
	}
	if !moved {
		return nil
	}
	if _, err := renumberSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	return tx.Commit()
}

// SetPartSpinOff marks the part as a spin-off part (true) or a main part
// (false). A part that changes block goes to the end of the other block and
// both blocks are renumbered; the series stays even when no main part is
// left. An item that is not a part is ErrNoSeries.
func (l *Library) SetPartSpinOff(ctx context.Context, seriesID, itemID int64, spinOff bool) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ownedSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	var cur bool
	err = tx.QueryRowContext(ctx, `SELECT spin_off FROM series_parts WHERE series_id = ? AND item_id = ?`, seriesID, itemID).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoSeries
	}
	if err != nil {
		return err
	}
	if cur == spinOff {
		return nil
	}
	var last int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) FROM series_parts WHERE series_id = ? AND spin_off = ?`, seriesID, spinOff).Scan(&last); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE series_parts SET spin_off = ?, position = ? WHERE series_id = ? AND item_id = ?`, spinOff, last+1, seriesID, itemID); err != nil {
		return err
	}
	if _, err := renumberSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteEmptySeriesSQL deletes the series (id ?1 of user ?2) when it holds nothing
// of its own - no cover, description, dates, finished marker, expected parts,
// series fields or linked entry - and has no spin-off series. The caller
// knows it has no parts. Owner-curated data never vanishes with the last
// part.
const deleteEmptySeriesSQL = `DELETE FROM series WHERE id = ?1 AND user_id = ?2
	AND COALESCE(cover_path, '') = '' AND COALESCE(description, '') = ''
	AND started_on IS NULL AND ended_on IS NULL AND finished = 0
	AND parts_total IS NULL AND linked_item_id IS NULL
	AND NOT EXISTS (SELECT 1 FROM series_fields f WHERE f.series_id = ?1)
	AND NOT EXISTS (SELECT 1 FROM series c WHERE c.parent_id = ?1 AND c.user_id = ?2)`

// RemovePart takes the item out of the series and keeps its entry. A series
// left without parts is deleted unless it holds own data or has spin-off
// series (see renumberSeries); an item that is not a part is ErrNoSeries.
func (l *Library) RemovePart(ctx context.Context, seriesID, itemID int64) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ownedSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM series_parts WHERE series_id = ? AND item_id = ?`, seriesID, itemID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNoSeries
	}
	if _, err := renumberSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	return tx.Commit()
}

// SeriesPartsOrder returns the series' parts: the main parts, then the
// spin-off parts, each in position order.
func (l *Library) SeriesPartsOrder(ctx context.Context, seriesID int64) ([]SeriesPart, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT p.item_id, p.position, p.spin_off FROM series_parts p JOIN series s ON s.id = p.series_id
		WHERE p.series_id = ? AND s.user_id = ? ORDER BY p.spin_off, p.position`, seriesID, l.userID)
	if err != nil {
		return nil, fmt.Errorf("series parts: %w", err)
	}
	var out []SeriesPart
	for rows.Next() {
		var p SeriesPart
		if err := rows.Scan(&p.ItemID, &p.Position, &p.SpinOff); err != nil {
			rows.Close()
			return nil, fmt.Errorf("series parts: %w", err)
		}
		out = append(out, p)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("series parts: %w", err)
	}
	return out, nil
}

// SeriesParts returns the series' parts as list rows: the main parts, then
// the spin-off parts, each in position order (SeriesPartsOrder tells which
// is which).
func (l *Library) SeriesParts(ctx context.Context, seriesID int64, lang string) ([]Row, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT p.item_id FROM series_parts p JOIN series s ON s.id = p.series_id
		WHERE p.series_id = ? AND s.user_id = ? ORDER BY p.spin_off, p.position`, seriesID, l.userID)
	if err != nil {
		return nil, fmt.Errorf("series parts: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("series parts: %w", err)
		}
		ids = append(ids, id)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("series parts: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	var pluginID string
	if err := l.db.QueryRowContext(ctx, `SELECT plugin_id FROM series WHERE id = ? AND user_id = ?`, seriesID, l.userID).Scan(&pluginID); err != nil {
		return nil, fmt.Errorf("series parts: %w", err)
	}
	man, _ := l.reg.Manifest(pluginID)
	loaded, err := l.loadRows(ctx, unmatchedClause(man), ` WHERE items.id IN (`+placeholders(len(ids))+`)`, args, "", nil, len(ids), 0, lang)
	if err != nil {
		return nil, err
	}
	pos := map[int64]int{}
	for i, id := range ids {
		pos[id] = i
	}
	slices.SortFunc(loaded, func(a, b Row) int { return cmp.Compare(pos[a.Item.ID], pos[b.Item.ID]) })
	return loaded, nil
}

// SeriesCandidates returns up to limit entries of the plugin and kind that are
// in no series and whose title contains text (the list's search rule), the
// ones whose hintField text equals seriesTitle (trimmed, ASCII
// case-insensitive) first, then by display title for lang. One query selects
// the ids; only those rows are loaded.
func (l *Library) SeriesCandidates(ctx context.Context, pluginID, kind, text, hintField, seriesTitle, lang string, limit int) ([]Row, error) {
	if limit <= 0 {
		return nil, nil
	}
	c, err := l.compile(Query{PluginID: pluginID, Kind: kind, Text: text})
	if err != nil {
		return nil, err
	}
	c.clauses = append(c.clauses, clause{"series", `NOT EXISTS (SELECT 1 FROM series_parts sp WHERE sp.item_id = items.id)`, nil})
	whereSQL, whereArgs := c.where()
	order, orderArgs, err := c.orderBy(Sort{Kind: SortTitle}, lang)
	if err != nil {
		return nil, err
	}
	if want := asciiLower(strings.TrimSpace(seriesTitle)); hintField != "" && want != "" {
		order = ` ORDER BY NOT EXISTS (SELECT 1 FROM item_fields hf WHERE hf.item_id = items.id AND hf.key = ? AND lower(trim(hf.text)) = ?), ` +
			strings.TrimPrefix(order, " ORDER BY ")
		orderArgs = append([]any{hintField, want}, orderArgs...)
	}
	return l.loadRows(ctx, c.unmatched, whereSQL, whereArgs, order, orderArgs, limit, 0, lang)
}
