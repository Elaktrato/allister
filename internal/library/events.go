package library

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SQL table name of the entry change log.
const tableEntryEvents = "entry_events"

// event types of the change log (fixed by the core, like the statuses).
const (
	eventProgress = "progress"
	eventStatus   = "status"
	eventRating   = "rating"
)

// EventOrigin says who made an entry change: the user (manual), an import,
// a backup restore or a bulk edit. The activity heatmap counts only manual
// changes.
type EventOrigin string

const (
	OriginManual  EventOrigin = "manual"
	OriginImport  EventOrigin = "import"
	OriginRestore EventOrigin = "restore"
	OriginBulk    EventOrigin = "bulk"
)

func validOrigin(o EventOrigin) bool {
	return o == OriginManual || o == OriginImport || o == OriginRestore || o == OriginBulk
}

// entryOptions carries the options of one entry write.
type entryOptions struct{ origin EventOrigin }

// EntryOption customises an entry write.
type EntryOption func(*entryOptions)

// WithEventOrigin records the change in the event log with the given origin
// (the default is OriginManual).
func WithEventOrigin(o EventOrigin) EntryOption {
	return func(opt *entryOptions) { opt.origin = o }
}

// KindRef names one plugin kind, the unit of the activity heatmap's scope.
type KindRef struct{ PluginID, Kind string }

// activityStampLayout is the occurred_at format written by nowSQL.
const activityStampLayout = "2006-01-02T15:04:05Z"

// activityPredicate selects the manual events that count as activity: a
// progress increase or a status change to completed.
const activityPredicate = `e.origin = 'manual' AND (
		(e.event_type = 'progress' AND e.new_num > e.old_num) OR
		(e.event_type = 'status' AND e.new_text = 'completed' AND e.old_text <> 'completed'))`

// ActivityDays counts the activity events by UTC day. from is inclusive, to
// exclusive; an empty scope means every kind.
func (l *Library) ActivityDays(ctx context.Context, from, to time.Time, scope []KindRef) (map[string]int, error) {
	q := `SELECT substr(e.occurred_at,1,10), COUNT(*) FROM ` + tableEntryEvents + ` e
		JOIN items i ON i.id = e.item_id AND i.user_id = ?
		WHERE ` + activityPredicate + ` AND e.occurred_at >= ? AND e.occurred_at < ?`
	args := []any{l.userID, from.UTC().Format(activityStampLayout), to.UTC().Format(activityStampLayout)}
	if len(scope) > 0 {
		parts := make([]string, 0, len(scope))
		for _, k := range scope {
			parts = append(parts, "(i.plugin_id = ? AND i.kind = ?)")
			args = append(args, k.PluginID, k.Kind)
		}
		q += " AND (" + strings.Join(parts, " OR ") + ")" //nolint:gosec // G202: constant SQL and placeholders; values are bound
	}
	q += " GROUP BY substr(e.occurred_at,1,10)"
	rows, err := l.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query activity days: %w", err)
	}
	days := map[string]int{}
	for rows.Next() {
		var day string
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			rows.Close()
			return nil, fmt.Errorf("query activity days: %w", err)
		}
		days[day] = n
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("query activity days: %w", err)
	}
	return days, nil
}

// FirstActivityDay returns the UTC day of the earliest manual event; ok is
// false when there is none.
func (l *Library) FirstActivityDay(ctx context.Context) (string, bool, error) {
	var first sql.NullString
	if err := l.db.QueryRowContext(ctx, `SELECT MIN(substr(e.occurred_at,1,10)) FROM `+tableEntryEvents+` e
		JOIN items i ON i.id = e.item_id AND i.user_id = ? WHERE e.origin = 'manual'`, l.userID).Scan(&first); err != nil {
		return "", false, fmt.Errorf("query first activity day: %w", err)
	}
	return first.String, first.Valid, nil
}

// entryTx returns user userID's entry of the item as read inside tx, or nil,
// nil when the item has no entry. It is the baseline for the change log: it
// is read before the write.
func entryTx(ctx context.Context, tx *sql.Tx, userID, itemID int64) (*Entry, error) {
	return loadEntry(ctx, tx, userID, itemID)
}

// eventLog appends events of one run to the log, all with the same origin.
type eventLog struct {
	tx            *sql.Tx
	itemID, runID int64
	origin        EventOrigin
}

// progress records that the count of a progress key changed.
func (l eventLog) progress(ctx context.Context, key string, from, to float64) error {
	return l.insert(ctx, eventProgress, key, &from, &to, "", "")
}

// status records that the run's status changed.
func (l eventLog) status(ctx context.Context, from, to Status) error {
	return l.insert(ctx, eventStatus, "", nil, nil, from, to)
}

// rating records that the run's rating changed; nil is unrated.
func (l eventLog) rating(ctx context.Context, from, to *int) error {
	return l.insert(ctx, eventRating, "", ratingNum(from), ratingNum(to), "", "")
}

// insert appends one event, stamped with the database's current time so
// every write in one transaction shares it.
func (l eventLog) insert(ctx context.Context, eventType, progressKey string, oldNum, newNum *float64, oldText, newText Status) error {
	if !validOrigin(l.origin) {
		return invalid("unknown event origin %q", l.origin)
	}
	if _, err := l.tx.ExecContext(ctx, `INSERT INTO `+tableEntryEvents+`(item_id, run_id, occurred_at, event_type, progress_key, old_num, new_num, old_text, new_text, origin)
		VALUES (?,?,`+nowSQL+`,?,?,?,?,?,?,?)`,
		l.itemID, l.runID, eventType, progressKey, oldNum, newNum, string(oldText), string(newText), string(l.origin)); err != nil {
		return fmt.Errorf("record entry event: %w", err)
	}
	return nil
}

// recordEvents appends the changes between old and e: one progress event per
// key present in the save whose value changed, then a status event and a
// rating event when those changed. old nil means the entry is new (a
// baseline) and nothing is recorded. A key absent from old starts at 0. The
// events belong to old's run: the display run the write changed.
func recordEvents(ctx context.Context, tx *sql.Tx, itemID int64, old *Entry, e Entry, origin EventOrigin) error {
	if old == nil {
		return nil
	}
	events := eventLog{tx: tx, itemID: itemID, runID: old.RunID, origin: origin}
	keys := make([]string, 0, len(e.Progress))
	for k := range e.Progress {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		from, to := old.Progress[k], e.Progress[k]
		if from == to {
			continue
		}
		if err := events.progress(ctx, k, from, to); err != nil {
			return err
		}
	}
	if old.Status != e.Status {
		if err := events.status(ctx, old.Status, e.Status); err != nil {
			return err
		}
	}
	if !sameRating(old.Rating, e.Rating) {
		if err := events.rating(ctx, old.Rating, e.Rating); err != nil {
			return err
		}
	}
	return nil
}

// ratingNum maps an optional rating to the event column: NULL is unrated and
// 0 stays a real value.
func ratingNum(r *int) *float64 {
	if r == nil {
		return nil
	}
	v := float64(*r)
	return &v
}

func sameRating(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
