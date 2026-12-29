package backup

import (
	"reflect"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

func TestBackupRoundTripKeepsAchievements(t *testing.T) {
	a := newEnv(t)
	id := a.book("1", "", &library.Entry{Status: library.Completed})
	a.book("2", "", &library.Entry{Status: library.Planned})
	when := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	list := []plugin.Achievement{
		{Key: "z", Name: "Last", Description: "End it", Unlocked: true, UnlockedAt: &when},
		{Key: "a", Name: "Undated", Unlocked: true},
		{Key: "b", Name: "Locked"},
	}
	if err := a.lib.SaveAchievements(bg, id, list); err != nil {
		t.Fatal(err)
	}
	if err := a.lib.SetAchievementsCompleted(bg, id, 2); err != nil {
		t.Fatal(err)
	}
	b := newEnv(t)
	mustRestore(t, b, a.archive())
	var restored int64
	if err := b.db.QueryRow(`SELECT id FROM items WHERE source_id = '1'`).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	got, err := b.lib.Achievements(bg, restored)
	if err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("achievements = %+v, %v", got, err)
	}
	if n, err := b.lib.AchievementsCompleted(bg, restored); err != nil || n != 2 {
		t.Fatalf("completed mark = %d, %v", n, err)
	}
	if rows := b.tableRows(`SELECT CAST(COUNT(*) AS TEXT) FROM achievements`); rows[0] != "3" {
		t.Fatalf("rows = %v", rows)
	}
}
