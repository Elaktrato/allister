package autobackup

import (
	"time"

	"github.com/allister/allister/internal/settings"
)

// NextRun is when the next scheduled backup is due, false when the schedule
// is off. Slots are the configured local time of day in loc (every day, or on
// the configured weekday), so a daylight saving change keeps the wall-clock
// time. A slot that passed after last (a run missed while the app was down)
// is due at once: NextRun then returns now. A zero last (never run) only
// waits for the next slot.
func NextRun(cfg settings.BackupConfig, last, now time.Time, loc *time.Location) (time.Time, bool) {
	if !cfg.Enabled {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	y, m, d := local.Date()
	slot := func(offset int) (time.Time, bool) {
		t := time.Date(y, m, d+offset, cfg.Hour, cfg.Minute, 0, 0, loc)
		if cfg.Weekly && t.Weekday() != cfg.Weekday {
			return t, false
		}
		return t, true
	}
	if !last.IsZero() {
		// the latest slot at or before now
		for off := 0; off >= -7; off-- {
			t, ok := slot(off)
			if !ok || t.After(now) {
				continue
			}
			if t.After(last) {
				return now, true
			}
			break
		}
	}
	for off := 0; off <= 8; off++ {
		if t, ok := slot(off); ok && t.After(now) {
			return t, true
		}
	}
	return time.Time{}, false // unreachable: a weekday recurs within 8 days
}
