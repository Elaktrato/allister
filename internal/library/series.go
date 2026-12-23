package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/allister/allister/internal/ids"
	"github.com/allister/allister/internal/plugin"
)

const (
	// maxSeriesTitleRunes is the longest series title (in runes).
	maxSeriesTitleRunes = 300
	// maxSeriesDescriptionRunes is the longest series description (in runes).
	maxSeriesDescriptionRunes = 20000
	// maxSeriesPartsTotal is the largest expected number of parts.
	maxSeriesPartsTotal = 100000
)

var (
	// ErrAlreadyInSeries is returned when an item already belongs to a series.
	ErrAlreadyInSeries = errors.New("library: the entry is already in a series")
	// ErrNoSeries is returned for an unknown series.
	ErrNoSeries = errors.New("library: no such series")
)

// Series is a hand-built, ordered group of list entries of one plugin and
// kind, with the owner's own data. Its parts form two blocks with separate
// dense positions: main parts and spin-off parts. Dates are calendar days;
// PartsTotal 0 means not set; LinkedItemID and ParentID 0 mean none. Fields
// holds the kind's series fields (loaded by the single-series reads and
// SpinOffsOf; the list rows leave it nil).
type Series struct {
	ID                   int64
	UID, PluginID, Kind  string
	Title                string
	CreatedAt, UpdatedAt time.Time
	CoverPath            string
	Description          string
	StartedOn, EndedOn   *time.Time
	Finished             bool
	PartsTotal           int
	LinkedItemID         int64
	ParentID             int64
	Fields               map[string]plugin.FieldValue
}

// cleanSeriesTitle returns the cleaned title or ErrInvalid.
func cleanSeriesTitle(title string) (string, error) {
	if err := cleanText("series title", title, singleLine); err != nil {
		return "", err
	}
	t := plugin.SingleLine(title, 1<<20)
	if t == "" {
		return "", invalid("series title is empty")
	}
	if utf8.RuneCountInString(t) > maxSeriesTitleRunes {
		return "", invalid("series title is longer than %d characters", maxSeriesTitleRunes)
	}
	return t, nil
}

const seriesCols = `s.id, s.uid, s.plugin_id, s.kind, s.title, s.created_at, s.updated_at,
	s.cover_path, s.description, s.started_on, s.ended_on, s.finished, s.parts_total, s.linked_item_id, s.parent_id`

type rowScanner interface{ Scan(...any) error }

// scanSeries scans a seriesCols row; extra destinations follow the columns.
func scanSeries(r rowScanner, extra ...any) (*Series, error) {
	var s Series
	var created, updated string
	var cover, desc, started, ended sql.NullString
	var total, linked, parent sql.NullInt64
	dest := append([]any{&s.ID, &s.UID, &s.PluginID, &s.Kind, &s.Title, &created, &updated,
		&cover, &desc, &started, &ended, &s.Finished, &total, &linked, &parent}, extra...)
	if err := r.Scan(dest...); err != nil {
		return nil, err
	}
	var err error
	if s.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
		return nil, fmt.Errorf("library: series created_at: %w", err)
	}
	if s.UpdatedAt, err = time.Parse(time.RFC3339, updated); err != nil {
		return nil, fmt.Errorf("library: series updated_at: %w", err)
	}
	if s.StartedOn, err = parseSeriesDate("started_on", started); err != nil {
		return nil, err
	}
	if s.EndedOn, err = parseSeriesDate("ended_on", ended); err != nil {
		return nil, err
	}
	s.CoverPath, s.Description = cover.String, desc.String
	s.PartsTotal, s.LinkedItemID, s.ParentID = int(total.Int64), linked.Int64, parent.Int64
	return &s, nil
}

// parseSeriesDate decodes a stored calendar day (NULL is nil).
func parseSeriesDate(col string, v sql.NullString) (*time.Time, error) {
	if !v.Valid || v.String == "" {
		return nil, nil
	}
	t, err := time.Parse(dateLayout, v.String)
	if err != nil {
		return nil, fmt.Errorf("library: series %s: %w", col, err)
	}
	return &t, nil
}

// attachSeriesFields loads the series fields of the given series in one query.
func attachSeriesFields(ctx context.Context, q queryer, list ...*Series) error {
	if len(list) == 0 {
		return nil
	}
	byID := make(map[int64]*Series, len(list))
	args := make([]any, len(list))
	for i, s := range list {
		byID[s.ID] = s
		args[i] = s.ID
	}

	rows, err := q.QueryContext(ctx, `SELECT series_id, key, vtype, text, num, date FROM series_fields
		WHERE series_id IN (`+placeholders(len(args))+`) ORDER BY series_id, key, seq`, args...)
	if err != nil {
		return fmt.Errorf("series fields: %w", err)
	}
	accs := map[int64]*fieldAcc{}
	for rows.Next() {
		var id int64
		var key, vtype string
		var text, date sql.NullString
		var num sql.NullFloat64
		if err := rows.Scan(&id, &key, &vtype, &text, &num, &date); err != nil {
			rows.Close()
			return fmt.Errorf("series fields: %w", err)
		}
		acc := accs[id]
		if acc == nil {
			acc = newFieldAcc()
			accs[id] = acc
		}
		if err := acc.add(key, vtype, nullStr(text), nullNum(num), nullStr(date)); err != nil {
			rows.Close()
			return fmt.Errorf("series fields: %w", err)
		}
	}
	if err := closeRows(rows); err != nil {
		return fmt.Errorf("series fields: %w", err)
	}
	for id, acc := range accs {
		byID[id].Fields = acc.vals
	}
	return nil
}

func nullStr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func nullNum(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// CreateSeries starts a series titled title with the item as its first part.
// The item must have an entry (ErrNoEntry) and be in no series
// (ErrAlreadyInSeries); an empty or invalid title is ErrInvalid.
func (l *Library) CreateSeries(ctx context.Context, itemID int64, title string) (Series, error) {
	clean, err := cleanSeriesTitle(title)
	if err != nil {
		return Series{}, err
	}
	uid, err := ids.NewManualID()
	if err != nil {
		return Series{}, err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Series{}, err
	}
	defer tx.Rollback()
	var pluginID, kind string
	err = tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.kind FROM items i JOIN `+tableEntries+` e ON e.item_id = i.id WHERE i.id = ? AND i.user_id = ?`, itemID, l.userID).Scan(&pluginID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return Series{}, ErrNoEntry
	}
	if err != nil {
		return Series{}, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM series_parts WHERE item_id = ?`, itemID).Scan(&n); err != nil {
		return Series{}, err
	}
	if n > 0 {
		return Series{}, ErrAlreadyInSeries
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO series(user_id, uid, plugin_id, kind, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?, `+nowSQL+`, `+nowSQL+`)`, l.userID, uid, pluginID, kind, clean)
	if err != nil {
		return Series{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Series{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO series_parts(series_id, item_id, position) VALUES (?, ?, 1)`, id, itemID); err != nil {
		return Series{}, mapPartInsertErr(err)
	}
	s, err := scanSeries(tx.QueryRowContext(ctx, `SELECT `+seriesCols+` FROM series s WHERE s.id = ? AND s.user_id = ?`, id, l.userID))
	if err != nil {
		return Series{}, err
	}
	if err := tx.Commit(); err != nil {
		return Series{}, err
	}
	return *s, nil
}

// SeriesByUID returns the series with the uid of the given plugin, or
// ErrNoSeries when there is none (or it belongs to another plugin).
func (l *Library) SeriesByUID(ctx context.Context, pluginID, uid string) (*Series, error) {
	s, err := scanSeries(l.db.QueryRowContext(ctx, `SELECT `+seriesCols+` FROM series s WHERE s.user_id = ? AND s.plugin_id = ? AND s.uid = ?`, l.userID, pluginID, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSeries
	}
	if err != nil {
		return nil, err
	}
	if err := attachSeriesFields(ctx, l.db, s); err != nil {
		return nil, err
	}
	return s, nil
}

// SeriesByID returns the series with the id (with its fields), or ErrNoSeries.
func (l *Library) SeriesByID(ctx context.Context, id int64) (*Series, error) {
	s, err := scanSeries(l.db.QueryRowContext(ctx, `SELECT `+seriesCols+` FROM series s WHERE s.id = ? AND s.user_id = ?`, id, l.userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSeries
	}
	if err != nil {
		return nil, err
	}
	if err := attachSeriesFields(ctx, l.db, s); err != nil {
		return nil, err
	}
	return s, nil
}

// SeriesTitles returns the series with the given ids (id, uid, plugin, title)
// in one query; unknown ids are absent from the map.
func (l *Library) SeriesTitles(ctx context.Context, ids []int64) (map[int64]Series, error) {
	out := map[int64]Series{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := l.db.QueryContext(ctx, `SELECT s.id, s.uid, s.plugin_id, s.title FROM series s WHERE s.user_id = ? AND s.id IN (`+placeholders(len(ids))+`)`, append([]any{l.userID}, args...)...) //nolint:gosec // G202: constant SQL and placeholders; values are bound
	if err != nil {
		return nil, fmt.Errorf("series titles: %w", err)
	}
	for rows.Next() {
		var s Series
		if err := rows.Scan(&s.ID, &s.UID, &s.PluginID, &s.Title); err != nil {
			rows.Close()
			return nil, fmt.Errorf("series titles: %w", err)
		}
		out[s.ID] = s
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("series titles: %w", err)
	}
	return out, nil
}

// SeriesOfItem returns the item's series, its 1-based position within its
// block and whether it is a spin-off part, or (nil, 0, false, nil) when the
// item is in no series.
func (l *Library) SeriesOfItem(ctx context.Context, itemID int64) (*Series, int, bool, error) {
	var pos int
	var spinOff bool
	s, err := scanSeries(l.db.QueryRowContext(ctx, `SELECT `+seriesCols+`, p.position, p.spin_off FROM series_parts p JOIN series s ON s.id = p.series_id WHERE p.item_id = ? AND s.user_id = ?`, itemID, l.userID), &pos, &spinOff)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if err := attachSeriesFields(ctx, l.db, s); err != nil {
		return nil, 0, false, err
	}
	return s, pos, spinOff, nil
}

// RenameSeries sets the title of a series (ErrInvalid for a bad title,
// ErrNoSeries for an unknown id).
func (l *Library) RenameSeries(ctx context.Context, id int64, title string) error {
	clean, err := cleanSeriesTitle(title)
	if err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE series SET title = ?, updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, clean, id, l.userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNoSeries
	}
	return tx.Commit()
}

// DeleteSeries deletes the series. With removeEntries every part item is
// deleted as DeleteItem does; otherwise the entries stay, ungrouped. An
// unknown id (or another user's) is ErrNoSeries.
func (l *Library) DeleteSeries(ctx context.Context, seriesID int64, removeEntries bool) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ownedSeries(ctx, tx, l.userID, seriesID); err != nil {
		return err
	}
	if removeEntries {
		rows, err := tx.QueryContext(ctx, `SELECT item_id FROM series_parts WHERE series_id = ?`, seriesID)
		if err != nil {
			return err
		}
		var items []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			items = append(items, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		// The series goes too, so the parts are not renumbered one by one.
		for _, id := range items {
			if _, err := deleteItemRow(ctx, tx, l.userID, id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM series WHERE id = ? AND user_id = ?`, seriesID, l.userID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeriveSeriesStatus is the status of a series from its main parts'
// statuses and the expected number of parts (0 = not set), the first rule
// that applies: all dropped is dropped; no part at all is planned; every non-dropped part completed,
// with at least expected parts completed or dropped, is completed; all planned is
// planned; any active is active; any paused is paused; otherwise (completed
// and planned parts, or fewer completed and dropped parts than expected)
// active.
func DeriveSeriesStatus(parts []Status, expected int) Status {
	var dropped, completed, planned, active, paused int
	for _, s := range parts {
		switch s {
		case Dropped:
			dropped++
		case Completed:
			completed++
		case Planned:
			planned++
		case Active:
			active++
		case Paused:
			paused++
		}
	}
	switch {
	case len(parts) > 0 && dropped == len(parts):
		return Dropped
	case len(parts) == 0: // a series kept for its own data
		return Planned
	case completed > 0 && completed+dropped == len(parts) && completed+dropped >= expected:
		return Completed
	case len(parts) > 0 && planned == len(parts):
		return Planned
	case active > 0:
		return Active
	case paused > 0:
		return Paused
	}
	return Active
}
