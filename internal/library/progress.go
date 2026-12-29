package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/allister/allister/internal/plugin"
)

// maxProgressValue keeps stored values exactly representable as whole numbers.
const maxProgressValue = 1e12

func decodeKeys(s string, out *[]string) error {
	if err := json.Unmarshal([]byte(s), out); err != nil {
		return fmt.Errorf("item progress keys: %w", err)
	}
	return nil
}

// progressBound returns the total of a bounded track. Percent is always
// bounded at 100. Count, pages and duration are bounded only when the track
// names a total field and the item has a total greater than 0 there; a missing,
// zero or negative total means unbounded (sources report 0 for "unknown").
func progressBound(def plugin.ProgressDef, item *Item) (total float64, bounded bool) {
	if def.Type == plugin.Percent {
		return 100, true
	}
	if def.TotalField == "" {
		return 0, false
	}
	if v, ok := item.Fields[def.TotalField]; ok && v.Num != nil && *v.Num > 0 {
		return *v.Num, true
	}
	return 0, false
}

// CompletedProgress returns what a completed entry of item has reached, by
// key: the total of every active progress track that has a known one.
// Percent is 100, a count, pages or duration track its total field, and the
// duration track of the kind's statistics the length of a completed item
// (StatsTimeDef: CompletedField in minutes, the track in seconds). Tracks
// without a known total, such as a playtime, are left out.
func CompletedProgress(kind plugin.KindDef, item *Item) map[string]float64 {
	out := map[string]float64{}
	for _, t := range activeTracks(kind, item) {
		total := t.total
		if !t.bounded {
			total = completedSeconds(kind, item, t.key)
		}
		// stored progress is a whole number
		if total = math.Floor(total); total > 0 {
			out[t.key] = total
		}
	}
	return out
}

// completedSeconds is the length of a completed item when key is the
// duration track of the kind's statistics, 0 when it is not or the length is
// unknown.
func completedSeconds(kind plugin.KindDef, item *Item, key string) float64 {
	if kind.Stats == nil || kind.Stats.Time == nil || kind.Stats.Time.DurationKey != key {
		return 0
	}
	v := item.Fields[kind.Stats.Time.CompletedField].Num
	if v == nil {
		return 0
	}
	return *v * 60
}

func checkProgressValue(def plugin.ProgressDef, v, total float64, bounded bool) error {
	what := def.Key
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return invalid("progress %q is not a finite number", what)
	}
	if v < 0 {
		return invalid("progress %q must not be negative", what)
	}
	if v != math.Trunc(v) {
		return invalid("progress %q must be a whole number", what)
	}
	if v > maxProgressValue {
		return invalid("progress %q is too large", what)
	}
	if bounded && v > total {
		if def.Type == plugin.Percent {
			return invalid("progress %q (percent) must be at most 100", what)
		}
		return invalid("progress %q (%v) is above the total of %v", what, v, total)
	}
	return nil
}

// activeTrack is one active, eligible progress track of an item.
type activeTrack struct {
	key     string
	total   float64
	bounded bool
}

func activeTracks(kind plugin.KindDef, item *Item) []activeTrack {
	var out []activeTrack
	for _, k := range item.ProgressKeys {
		def, ok := kind.Progress.Track(k)
		if !ok {
			continue
		}
		total, bounded := progressBound(def, item)
		out = append(out, activeTrack{k, total, bounded})
	}
	return out
}

// Finished reports whether progress alone makes the item finished: every
// ACTIVE bounded track (percent, or a track with a numeric total) is at its
// total. Unbounded tracks do not count, and an item with no bounded active
// track is never finished by progress. Values of inactive keys are ignored.
func Finished(kind plugin.KindDef, item *Item, e Entry) bool {
	found := false
	for _, t := range activeTracks(kind, item) {
		if !t.bounded {
			continue
		}
		found = true
		if e.Progress[t.key] < t.total {
			return false
		}
	}
	return found
}

// NotStarted reports whether every ACTIVE track is zero or absent (also true
// without active tracks). Values of inactive keys are ignored.
func NotStarted(kind plugin.KindDef, item *Item, e Entry) bool {
	for _, t := range activeTracks(kind, item) {
		if e.Progress[t.key] != 0 {
			return false
		}
	}
	return true
}

// itemMeta reads what the progress operations need of user userID's item
// inside tx; another user's item is ErrNoEntry.
func itemMeta(ctx context.Context, tx *sql.Tx, userID, itemID int64) (pluginID, kind string, active []string, hasEntry bool, err error) {
	var pk string
	err = tx.QueryRowContext(ctx, `SELECT i.plugin_id, i.kind, i.progress_keys,
		EXISTS(SELECT 1 FROM `+tableEntries+` e WHERE e.item_id = i.id) FROM items i WHERE i.id = ? AND i.user_id = ?`, itemID, userID).
		Scan(&pluginID, &kind, &pk, &hasEntry)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, false, ErrNoEntry
	}
	if err != nil {
		return "", "", nil, false, fmt.Errorf("load item: %w", err)
	}
	if err := decodeKeys(pk, &active); err != nil {
		return "", "", nil, false, err
	}
	return pluginID, kind, active, hasEntry, nil
}

// Increment adds 1 to the item's primary progress (the kind's
// Progress.PrimaryKey, a count or pages track) of the display run with one
// atomic upsert: the row is created at 1 when absent, and the value never
// rises above the total when the item has one (a no-op at the total). A planned entry becomes
// active — bumping progress means the user started it — every other status
// stays. The move is recorded in the event log (a progress event and a status
// event when the status changed); a no-op writes none. It returns ErrNoEntry
// when the item or its entry does not exist. It is a documented no-op (nil)
// when the kind has no primary key or the primary key is not active for the
// item.
func (l *Library) Increment(ctx context.Context, itemID int64) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("increment progress: %w", err)
	}
	defer tx.Rollback()
	pluginID, kindKey, active, hasEntry, err := itemMeta(ctx, tx, l.userID, itemID)
	if err != nil {
		return err
	}
	if !hasEntry {
		return ErrNoEntry
	}
	def, err := l.kindDef(pluginID, kindKey)
	if err != nil {
		return err
	}
	key := def.Progress.PrimaryKey
	pd, ok := def.Progress.Track(key)
	if key == "" || !ok || !slices.Contains(active, key) || (pd.Type != plugin.Count && pd.Type != plugin.Pages) {
		return nil
	}
	runID, err := displayRunTx(ctx, tx, itemID)
	if err != nil {
		return err
	}
	// the old values are the baseline of the events logged below
	oldStatus, oldVal, err := incrementPoint(ctx, tx, runID, key)
	if err != nil {
		return err
	}
	const total = `(SELECT f.num FROM item_fields f WHERE f.item_id = ?1 AND f.key = ?3 AND f.num > 0 ORDER BY f.seq LIMIT 1)`
	res, err := tx.ExecContext(ctx, `INSERT INTO `+tableRunProgress+`(run_id, key, value)
		SELECT ?4, ?2, 1 WHERE `+total+` IS NULL OR `+total+` >= 1
		ON CONFLICT(run_id, key) DO UPDATE SET value = value + 1
		WHERE `+total+` IS NULL OR value < `+total, itemID, key, pd.TotalField, runID)
	if err != nil {
		return fmt.Errorf("increment progress: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("increment progress: %w", err)
	}
	if n > 0 {
		// reset tracks that belong to the release the +1 just advanced
		for _, pd := range def.Progress.Eligible {
			if !pd.ResetOnPrimary || pd.Key == key || !slices.Contains(active, pd.Key) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+tableRunProgress+` WHERE run_id = ? AND key = ?`,
				runID, pd.Key); err != nil {
				return fmt.Errorf("increment progress: reset %s: %w", pd.Key, err)
			}
		}
		// a planned entry starts when its progress moves
		if _, err := tx.ExecContext(ctx, `UPDATE `+tableRuns+` SET status = CASE status WHEN ? THEN ? ELSE status END,
			updated_at = `+nowSQL+` WHERE id = ?`, string(Planned), string(Active), runID); err != nil {
			return fmt.Errorf("increment progress: %w", err)
		}
		if err := refreshDisplayRun(ctx, tx, itemID); err != nil {
			return err
		}
		newStatus, newVal, err := incrementPoint(ctx, tx, runID, key)
		if err != nil {
			return err
		}
		events := eventLog{tx: tx, itemID: itemID, runID: runID, origin: OriginManual}
		if newVal > oldVal {
			if err := events.progress(ctx, key, oldVal, newVal); err != nil {
				return err
			}
		}
		if newStatus != oldStatus {
			if err := events.status(ctx, Status(oldStatus), Status(newStatus)); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("increment progress: %w", err)
	}
	return nil
}

// incrementPoint reads a run's status and the value of one of its progress
// tracks inside tx; an absent value counts as 0.
func incrementPoint(ctx context.Context, tx *sql.Tx, runID int64, key string) (status string, value float64, err error) {
	if err := tx.QueryRowContext(ctx, `SELECT status FROM `+tableRuns+` WHERE id = ?`, runID).Scan(&status); err != nil {
		return "", 0, fmt.Errorf("increment progress: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT value FROM `+tableRunProgress+` WHERE run_id = ? AND key = ?`, runID, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return status, 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("increment progress: %w", err)
	}
	return status, value, nil
}

// txItem builds the Item that entry validation needs (active keys and the
// numeric fields that hold its totals) from reads inside tx, and returns its KindDef.
func (l *Library) txItem(ctx context.Context, tx *sql.Tx, itemID int64) (*Item, plugin.KindDef, error) {
	pluginID, kindKey, active, _, err := itemMeta(ctx, tx, l.userID, itemID)
	if err != nil {
		return nil, plugin.KindDef{}, err
	}
	def, err := l.kindDef(pluginID, kindKey)
	if err != nil {
		return nil, def, err
	}
	it := &Item{ID: itemID, PluginID: pluginID, Kind: kindKey, ProgressKeys: active}
	var fields []string
	for _, d := range def.Progress.Eligible {
		if d.TotalField != "" && slices.Contains(active, d.Key) {
			fields = append(fields, d.TotalField)
		}
	}
	if st := def.Stats; st != nil && st.Time != nil && st.Time.CompletedField != "" && slices.Contains(active, st.Time.DurationKey) {
		fields = append(fields, st.Time.CompletedField)
	}
	for _, key := range fields {
		var n float64
		err := tx.QueryRowContext(ctx, `SELECT num FROM item_fields WHERE item_id = ? AND key = ? AND num IS NOT NULL ORDER BY seq LIMIT 1`,
			itemID, key).Scan(&n)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, def, fmt.Errorf("load total: %w", err)
		}
		if it.Fields == nil {
			it.Fields = map[string]plugin.FieldValue{}
		}
		it.Fields[key] = plugin.FieldValue{Num: &n}
	}
	return it, def, nil
}

// SetActiveProgress sets the item's active progress keys. keys must equal
// (as a set) one of the kind's allowed combinations. Values of keys that stop
// being active are retained and reappear when the key is activated again.
// It returns ErrNoEntry for an unknown item. It bumps items.updated_at but
// not entries.updated_at: the entry's own data did not change, and the list
// order ("recently updated") should follow what the user did to the entry.
func (l *Library) SetActiveProgress(ctx context.Context, itemID int64, keys []string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set active progress: %w", err)
	}
	defer tx.Rollback()
	pluginID, kindKey, _, _, err := itemMeta(ctx, tx, l.userID, itemID)
	if err != nil {
		return err
	}
	def, err := l.kindDef(pluginID, kindKey)
	if err != nil {
		return err
	}
	if keys == nil {
		keys = []string{}
	}
	norm, err := normalizeProgress(def, keys)
	if err != nil {
		return err
	}
	pk, err := json.Marshal(norm)
	if err != nil {
		return fmt.Errorf("set active progress: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE items SET progress_keys = ?, updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, string(pk), itemID, l.userID); err != nil {
		return fmt.Errorf("set active progress: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set active progress: %w", err)
	}
	return nil
}

// ClearProgress deletes the display run's stored values of the given keys
// (active or retained). Absent keys are fine. It returns ErrNoEntry when the
// item has no entry.
func (l *Library) ClearProgress(ctx context.Context, itemID int64, keys ...string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("clear progress: %w", err)
	}
	defer tx.Rollback()
	if _, _, _, hasEntry, err := itemMeta(ctx, tx, l.userID, itemID); err != nil {
		return err
	} else if !hasEntry {
		return ErrNoEntry
	}
	runID, err := displayRunTx(ctx, tx, itemID)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return invalid("a progress key must not be empty")
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tableRunProgress+` WHERE run_id = ? AND key = ?`, runID, k); err != nil {
			return fmt.Errorf("clear progress: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+tableRuns+` SET updated_at = `+nowSQL+` WHERE id = ?`, runID); err != nil {
		return fmt.Errorf("clear progress: %w", err)
	}
	if err := refreshDisplayRun(ctx, tx, itemID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("clear progress: %w", err)
	}
	return nil
}

// UpdateEntry replaces the existing entry of e.ItemID (like UpsertEntry) and,
// when activeKeys is not nil, first makes activeKeys the item's active
// progress combination (like SetActiveProgress: it must equal, as a set, one
// of the kind's allowed combinations; values of keys that stop being active
// are retained). Everything happens in ONE write-locking transaction: e is
// validated against the item's NEW active keys and totals, and on any error
// neither the combination nor the entry changes. A nil activeKeys keeps the
// combination, and an unchanged combination (in any order) leaves the item
// row untouched. The change is recorded in the event log as manual activity.
// It returns ErrNoEntry when the item or its entry does not exist; it never
// creates an entry.
func (l *Library) UpdateEntry(ctx context.Context, e Entry, activeKeys []string) error {
	return l.updateEntry(ctx, e, activeKeys, nil)
}

// UpdateEntryTags is UpdateEntry that also replaces the entry's own tags
// with tags (like SetEntryTags) in the same transaction: on any error
// neither the entry nor its tags change.
func (l *Library) UpdateEntryTags(ctx context.Context, e Entry, activeKeys, tags []string) error {
	want, err := entryTagNames(tags)
	if err != nil {
		return err
	}
	return l.updateEntry(ctx, e, activeKeys, func(tx *sql.Tx) error {
		return writeEntryTags(ctx, tx, l.userID, e.ItemID, want)
	})
}

// updateEntry is UpdateEntry; also, when not nil, writes more in the same
// transaction.
func (l *Library) updateEntry(ctx context.Context, e Entry, activeKeys []string, also func(tx *sql.Tx) error) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("update entry: %w", err)
	}
	defer tx.Rollback()
	pluginID, kindKey, active, hasEntry, err := itemMeta(ctx, tx, l.userID, e.ItemID)
	if err != nil {
		return err
	}
	if !hasEntry {
		return ErrNoEntry
	}
	if activeKeys != nil {
		def, err := l.kindDef(pluginID, kindKey)
		if err != nil {
			return err
		}
		norm, err := normalizeProgress(def, activeKeys)
		if err != nil {
			return err
		}
		if CombinationIndex(def, norm) != CombinationIndex(def, active) {
			pk, err := json.Marshal(norm)
			if err != nil {
				return fmt.Errorf("update entry: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE items SET progress_keys = ?, updated_at = `+nowSQL+` WHERE id = ? AND user_id = ?`, string(pk), e.ItemID, l.userID); err != nil {
				return fmt.Errorf("update entry: %w", err)
			}
		}
	}
	// the baseline is read after the combination switch so that keys the
	// update activates show their retained stored values in the log, not 0
	old, err := entryTx(ctx, tx, l.userID, e.ItemID)
	if err != nil {
		return err
	}
	it, def, err := l.txItem(ctx, tx, e.ItemID)
	if err != nil {
		return err
	}
	if err := l.ValidateEntry(def, it, e); err != nil {
		return err
	}
	if err := writeEntry(ctx, tx, e.ItemID, e); err != nil {
		return err
	}
	if err := recordEvents(ctx, tx, e.ItemID, old, e, OriginManual); err != nil {
		return err
	}
	if also != nil {
		if err := also(tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("update entry: %w", err)
	}
	return nil
}

// ItemPluginID returns the plugin id of item id (with or without an entry),
// or ErrNoEntry when there is no such item (or it is another user's). The web layer uses it to guard
// the entry routes by the item's plugin before anything else happens.
func (l *Library) ItemPluginID(ctx context.Context, id int64) (string, error) {
	var p string
	err := l.db.QueryRowContext(ctx, `SELECT plugin_id FROM items WHERE id = ? AND user_id = ?`, id, l.userID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoEntry
	}
	if err != nil {
		return "", fmt.Errorf("item plugin: %w", err)
	}
	return p, nil
}

// StoredProgress returns every stored progress value of the item's display
// run: the active ones and those retained for keys that are not active (see
// SetActiveProgress). An unknown item (or another user's) or one without
// values yields an empty map. The edit dialog shows retained values next to their inactive tracks.
func (l *Library) StoredProgress(ctx context.Context, itemID int64) (map[string]float64, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT d.key, d.value FROM `+viewDisplayProgress+` d JOIN items i ON i.id = d.item_id
		WHERE d.item_id = ? AND i.user_id = ?`, itemID, l.userID)
	if err != nil {
		return nil, fmt.Errorf("stored progress: %w", err)
	}
	out := map[string]float64{}
	for rows.Next() {
		var k string
		var v float64
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, fmt.Errorf("stored progress: %w", err)
		}
		out[k] = v
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("stored progress: %w", err)
	}
	return out, nil
}

// MarkReleaseWatched records that the viewer has seen the stored airing
// (season, number) of the item: it sets the kind's primary progress to number
// (never above the total) and, for a kind with a group track and a release
// with a season, the group track to season. It never lowers progress within a group (a new group restarts the primary count, and an unset group value counts as the first group): a
// release that is not Beyond the display run's progress is a no-op
// (changed=false, nothing written), as is a second identical call. It is one
// transaction like Increment: the tracks marked ResetOnPrimary are cleared,
// and every moved track is logged as a manual progress event.
//
// It returns ErrNoEntry without an entry and ErrInvalid when (season, number)
// is not a stored airing of the item, has not aired yet (airs_at after now),
// the display run is a repeat run (airings cannot say what a rewatch has
// seen), the entry is not active, or a track the release sets is not active.
func (l *Library) MarkReleaseWatched(ctx context.Context, itemID int64, season, number int, now time.Time) (changed bool, err error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	defer tx.Rollback()
	pluginID, kindKey, active, hasEntry, err := itemMeta(ctx, tx, l.userID, itemID)
	if err != nil {
		return false, err
	}
	if !hasEntry {
		return false, ErrNoEntry
	}
	def, err := l.kindDef(pluginID, kindKey)
	if err != nil {
		return false, err
	}
	var airs string
	err = tx.QueryRowContext(ctx, `SELECT airs_at FROM airings WHERE item_id = ? AND season = ? AND number = ?`,
		itemID, season, number).Scan(&airs)
	if errors.Is(err, sql.ErrNoRows) {
		return false, invalid("the release is not a scheduled release of this item")
	}
	if err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	at, err := time.Parse(scheduleLayout, airs)
	if err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	if at.After(now) {
		return false, invalid("the release has not aired yet")
	}
	runID, err := displayRunTx(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	var runNumber int
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT number, status FROM `+tableRuns+` WHERE id = ?`, runID).Scan(&runNumber, &status); err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	if runNumber > 1 {
		return false, invalid("a repeat run cannot be marked from the schedule")
	}
	if status != string(Active) {
		return false, invalid("only an active entry can be marked from the schedule")
	}
	it, _, err := l.txItem(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	if !MarkableTracks(def, active, trackTotals(def, it), season) {
		return false, invalid("the progress tracks of this release are not active for the item or the season is above its total")
	}
	progress, err := runProgressTx(ctx, tx, runID)
	if err != nil {
		return false, err
	}
	key := def.Progress.PrimaryKey
	moves := releaseMoves(def, trackTotals(def, it), progress, season, number)
	if len(moves) == 0 {
		return false, nil
	}
	for _, m := range moves {
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+tableRunProgress+`(run_id, key, value) VALUES (?, ?, ?)
			ON CONFLICT(run_id, key) DO UPDATE SET value = excluded.value`, runID, m.key, m.new); err != nil {
			return false, fmt.Errorf("mark release watched: %w", err)
		}
	}
	for _, d := range def.Progress.Eligible {
		if !d.ResetOnPrimary || d.Key == key || !slices.Contains(active, d.Key) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tableRunProgress+` WHERE run_id = ? AND key = ?`, runID, d.Key); err != nil {
			return false, fmt.Errorf("mark release watched: reset %s: %w", d.Key, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE `+tableRuns+` SET updated_at = `+nowSQL+` WHERE id = ?`, runID); err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	if err := refreshDisplayRun(ctx, tx, itemID); err != nil {
		return false, err
	}
	events := eventLog{tx: tx, itemID: itemID, runID: runID, origin: OriginManual}
	for _, m := range moves {
		if err := events.progress(ctx, m.key, m.old, m.new); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("mark release watched: %w", err)
	}
	return true, nil
}

// runProgressTx reads every stored progress value of a run inside tx.
func runProgressTx(ctx context.Context, tx *sql.Tx, runID int64) (map[string]float64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM `+tableRunProgress+` WHERE run_id = ?`, runID)
	if err != nil {
		return nil, fmt.Errorf("run progress: %w", err)
	}
	out := map[string]float64{}
	for rows.Next() {
		var k string
		var v float64
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return nil, fmt.Errorf("run progress: %w", err)
		}
		out[k] = v
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("run progress: %w", err)
	}
	return out, nil
}

// progressMove is one track change a Mark watched makes.
type progressMove struct {
	key      string
	old, new float64
}

// releaseMoves returns the track changes marking the release (season, number)
// watched makes on top of progress: the primary track to number (never above
// its total, totals by track key) and, for a grouped release, the group track.
// A release not Beyond progress, or one the clamp to the total leaves where it
// is, yields none.
func releaseMoves(def plugin.KindDef, totals, progress map[string]float64, season, number int) []progressMove {
	if !Beyond(def, progress, season, number) {
		return nil
	}
	key := def.Progress.PrimaryKey
	value := float64(number)
	if total, bounded := totals[key]; bounded && total > 0 {
		value = math.Min(value, total)
	}
	var moves []progressMove
	gk := def.Progress.GroupKey
	switch {
	case gk != "" && float64(season) > math.Max(progress[gk], 1):
		moves = append(moves, progressMove{gk, progress[gk], float64(season)})
		// a new group starts its primary count again: the value is the
		// release's number even when that is below the old primary value
		moves = append(moves, progressMove{key, progress[key], value})
	default:
		if gk != "" && season > 0 && float64(season) > progress[gk] {
			// an unset group value is the first group: record it
			moves = append(moves, progressMove{gk, progress[gk], float64(season)})
		}
		if value > progress[key] {
			moves = append(moves, progressMove{key, progress[key], value})
		}
	}
	return slices.DeleteFunc(moves, func(m progressMove) bool { return m.new == m.old })
}

// ReleaseMarkable reports whether Mark watched may be offered for the release
// (season, number): the tracks it sets are active (MarkableTracks) and marking
// would change something (releaseMoves). It is the one predicate behind the
// button; MarkReleaseWatched applies the same moves.
func ReleaseMarkable(def plugin.KindDef, active []string, totals, progress map[string]float64, season, number int) bool {
	return MarkableTracks(def, active, totals, season) && len(releaseMoves(def, totals, progress, season, number)) > 0
}
