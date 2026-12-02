package autobackup

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

func TestNextRun(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := func(y int, m time.Month, d, h, mi int) time.Time { return time.Date(y, m, d, h, mi, 0, 0, berlin) }
	daily := settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}
	weekly := settings.BackupConfig{Enabled: true, Weekly: true, Weekday: time.Sunday, Hour: 3, Minute: 30, Keep: 7}
	cases := []struct {
		name      string
		cfg       settings.BackupConfig
		last, now time.Time
		want      time.Time
		ok        bool
	}{
		{name: "disabled", cfg: settings.BackupConfig{Hour: 3, Minute: 30, Keep: 7}, now: at(2026, 11, 30, 1, 0)},
		{name: "daily before the slot", cfg: daily, last: at(2026, 11, 29, 3, 30), now: at(2026, 11, 30, 1, 0), want: at(2026, 11, 30, 3, 30), ok: true},
		{name: "daily after the slot", cfg: daily, last: at(2026, 11, 30, 3, 30), now: at(2026, 11, 30, 4, 0), want: at(2026, 12, 1, 3, 30), ok: true},
		{name: "daily never run waits for the slot", cfg: daily, now: at(2026, 11, 30, 4, 0), want: at(2026, 12, 1, 3, 30), ok: true},
		// 2026-11-30 is a Monday: the next Sunday is 2026-12-06
		{name: "weekly sunday", cfg: weekly, last: at(2026, 11, 29, 3, 30), now: at(2026, 11, 30, 12, 0), want: at(2026, 12, 6, 3, 30), ok: true},
		{name: "weekly on the day before the slot", cfg: weekly, last: at(2026, 11, 29, 3, 30), now: at(2026, 12, 6, 2, 0), want: at(2026, 12, 6, 3, 30), ok: true},
		// clocks go forward on 2026-03-29 and back on 2026-10-25 in Berlin
		{name: "spring DST day keeps local 03:30", cfg: daily, last: at(2026, 3, 28, 3, 30), now: at(2026, 3, 28, 12, 0), want: at(2026, 3, 29, 3, 30), ok: true},
		{name: "autumn DST day keeps local 03:30", cfg: daily, last: at(2026, 10, 24, 3, 30), now: at(2026, 10, 24, 12, 0), want: at(2026, 10, 25, 3, 30), ok: true},
		{name: "missed slot since last runs now", cfg: daily, last: at(2026, 11, 28, 3, 30), now: at(2026, 11, 30, 1, 0), want: at(2026, 11, 30, 1, 0), ok: true},
		{name: "missed weekly slot runs now", cfg: weekly, last: at(2026, 11, 22, 3, 30), now: at(2026, 11, 30, 12, 0), want: at(2026, 11, 30, 12, 0), ok: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := NextRun(c.cfg, c.last, c.now, berlin)
			if ok != c.ok || !got.Equal(c.want) {
				t.Fatalf("NextRun = %v, %v; want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
	// the DST slots are local 03:30 in the right offset
	got, _ := NextRun(daily, at(2026, 3, 28, 3, 30), at(2026, 3, 28, 12, 0), berlin)
	if u := got.UTC(); u.Hour() != 1 || u.Minute() != 30 {
		t.Fatalf("spring slot in UTC = %v, want 01:30", u)
	}
	got, _ = NextRun(daily, at(2026, 10, 24, 3, 30), at(2026, 10, 24, 12, 0), berlin)
	if u := got.UTC(); u.Hour() != 2 || u.Minute() != 30 {
		t.Fatalf("autumn slot in UTC = %v, want 02:30", u)
	}
}
