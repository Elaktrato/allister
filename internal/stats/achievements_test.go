package stats_test

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/stats"
)

func TestYearReviewAchievements(t *testing.T) {
	in := []stats.Input{{PluginID: "p", Kind: bookKind(), Rows: []library.Row{
		withTitle(mkRow(1, library.Active, nil), "One", "1.jpg"), withTitle(mkRow(2, library.Active, nil), "Two", "2.jpg")},
		Unlocks: []stats.Unlock{{ItemID: 1, Name: "a", Day: *day(2026, 2, 1)}, {ItemID: 2, Name: "b", Day: *day(2026, 5, 1)},
			{ItemID: 2, Name: "c", Day: *day(2026, 5, 3)}, {ItemID: 1, Name: "d", Day: *day(2026, 6, 1)}},
		Completed: []int64{2},
	}}
	k := firstKind(t, stats.YearReview(in, nil, 2026, time.UTC))
	a := k.Achievements
	if a == nil || a.Count != 4 || a.Entries != 2 || a.Busiest != time.May || a.BusiestCount != 2 || a.First.Name != "a" || a.Last.Name != "d" {
		t.Fatalf("achievements = %+v", a)
	}
	// both have two; the second entry had them first
	if a.Best.Title != "Two" || a.BestCount != 2 {
		t.Errorf("best = %+v (%d)", a.Best, a.BestCount)
	}
	if len(a.Completed) != 1 || a.Completed[0].Title != "Two" || !a.Completed[0].FinishedOn.Equal(*day(2026, 5, 3)) {
		t.Errorf("completed = %+v", a.Completed)
	}
	in[0].Unlocks, in[0].Completed = nil, nil
	if rv := stats.YearReview(in, nil, 2026, time.UTC); len(rv.Kinds) != 0 {
		t.Errorf("a kind without activity is reviewed: %+v", rv.Kinds)
	}
}
