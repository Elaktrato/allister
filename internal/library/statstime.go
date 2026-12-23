package library

import "github.com/allister/allister/internal/plugin"

// The time and units of a row as the statistics page resolves them. They
// live here, next to the rows, so that the statistics and the needs-attention
// checks read one rule (internal/stats calls them).

// StatsTime applies the documented order: a completed entry's completed
// field in minutes, then the active duration track in seconds (capped by the
// completed field), then the active units track times the per-unit field in
// minutes. The second result is false when the time is UNKNOWN rather than a
// known zero: a zero without any positive completed value has no data, and so
// has a units count without a positive total or per-unit field.
func StatsTime(kind plugin.KindDef, row Row) (float64, bool) {
	td := kind.Stats.Time
	completed := row.Entry.Status == Completed
	if completed && td.CompletedField != "" {
		if v, ok := fieldNum(row, td.CompletedField); ok && v > 0 {
			return v * 60, true
		}
	}
	if activeKey(row, td.DurationKey) {
		seconds := row.Entry.Progress[td.DurationKey]
		if total, ok := fieldNum(row, td.CompletedField); ok && td.CompletedField != "" && total > 0 {
			if limit := total * 60; seconds > limit {
				seconds = limit
			}
		}
		// a non-completed entry at zero is a known zero; a completed one
		// without a positive completed field has nothing to fall back to
		if seconds > 0 || !completed {
			return seconds, true
		}
		return 0, false
	}
	if activeKey(row, td.UnitsKey) && td.PerUnitField != "" {
		units, _ := StatsTrackValue(kind, row, td.UnitsKey)
		if units > 0 {
			if per, ok := fieldNum(row, td.PerUnitField); ok && per > 0 {
				return units * per * 60, true
			}
			// units are known, but the per-unit field is not
			return 0, false
		}
		// zero units: known for a non-completed entry; a completed entry
		// whose bounded-total fallback found nothing stays unknown
		if completed {
			return 0, false
		}
		return 0, true
	}
	return 0, false
}

// StatsTrackValue returns the value of an active progress track. A completed entry
// at zero falls back to the track's bounded total field, because a completed
// entry may carry no progress at all.
func StatsTrackValue(kind plugin.KindDef, row Row, key string) (float64, bool) {
	if !activeKey(row, key) {
		return 0, false
	}
	v := row.Entry.Progress[key]
	if row.Entry.Status == Completed && v == 0 {
		if def, ok := kind.Progress.Track(key); ok {
			if total, ok := fieldNum(row, def.TotalField); ok && total > 0 {
				v = total
			}
		}
	}
	return v, true
}

// activeKey reports whether key is one of the item's active progress keys. Only
// those values are statistics; retired values stay stored but do not count.
func activeKey(row Row, key string) bool {
	if key == "" {
		return false
	}
	for _, k := range row.Item.ProgressKeys {
		if k == key {
			return true
		}
	}
	return false
}

func fieldNum(row Row, key string) (float64, bool) {
	if key == "" {
		return 0, false
	}
	v, ok := row.Item.Fields[key]
	if !ok || v.Num == nil {
		return 0, false
	}
	return *v.Num, true
}
