package library

import (
	"testing"
	"time"
)

// TestReleasedBetween: the airings of active entries with from < airs_at <=
// to, in air order, titles included.
func TestReleasedBetween(t *testing.T) {
	l := newEnv(t).lib
	id := addShow(t, l, "r1", fp(12), Entry{Status: Active})
	paused := addShow(t, l, "r2", fp(12), Entry{Status: Paused})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	airs := []Airing{
		{Number: 1, AirsAt: now.Add(-time.Hour)},
		{Number: 2, AirsAt: now.Add(-time.Minute)},
		{Season: 2, Number: 3, AirsAt: now},
		{Number: 4, AirsAt: now.Add(time.Minute)},
	}
	for _, i := range []int64{id, paused} {
		if err := l.SaveSchedule(bg, i, airs, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.ReleasedBetween(bg, now.Add(-time.Hour), now)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].ItemID != id || got[0].Number != 2 || got[1].Season != 2 || got[1].Number != 3 || len(got[0].Titles) == 0 {
		t.Fatalf("%+v", got)
	}
}

// TestNotifiedReleases: a key is recorded once, NotNotified leaves out the
// recorded keys, old rows are pruned and an item's rows go with it.
func TestNotifiedReleases(t *testing.T) {
	l := newEnv(t).lib
	a := addShow(t, l, "n1", fp(12), Entry{Status: Active})
	b := addShow(t, l, "n2", fp(12), Entry{Status: Active})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	k1, k2, k3 := ReleaseKey{ItemID: a, Number: 1}, ReleaseKey{ItemID: a, Season: 1, Number: 1}, ReleaseKey{ItemID: b, Number: 1}
	if got, err := l.NotNotified(bg, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if err := l.MarkNotified(bg, []ReleaseKey{k1}, now.Add(-100*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := l.MarkNotified(bg, []ReleaseKey{k3, k3}, now); err != nil {
		t.Fatal(err)
	}
	got, err := l.NotNotified(bg, []ReleaseKey{k1, k2, k3})
	if err != nil || len(got) != 1 || got[0] != k2 {
		t.Fatalf("not notified = %+v %v", got, err)
	}
	// marking again keeps the first time (and does not fail)
	if err := l.MarkNotified(bg, []ReleaseKey{k1}, now); err != nil {
		t.Fatal(err)
	}
	if n, err := l.PruneNotified(bg, now.Add(-90*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if got, _ := l.NotNotified(bg, []ReleaseKey{k1, k3}); len(got) != 1 || got[0] != k1 {
		t.Fatalf("after prune = %+v", got)
	}
	if err := l.DeleteItem(bg, b); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := l.db.QueryRow(`SELECT COUNT(*) FROM notified_releases`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after delete = %d %v", n, err)
	}
}
