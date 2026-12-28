package stats_test

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/stats"
)

func goal(plugin, metric string, target int) library.Goal {
	return library.Goal{Year: 2025, PluginID: plugin, Metric: metric, Target: target}
}

// TestGoalProgressMatchesStats: a goal's progress is the statistics page's
// number for the same calendar year and scope.
func TestGoalProgressMatchesStats(t *testing.T) {
	for _, year := range []int{2024, 2025, 2026} {
		in := reviewInputs()
		rep := stats.Build(in, yearOpts(year))
		check := func(g library.Goal, want float64) {
			t.Helper()
			g.Year = year
			got, _ := stats.GoalProgress(g, in, year, time.UTC)
			if got != want {
				t.Errorf("%d %q %s: %v, want %v", year, g.PluginID, g.Metric, got, want)
			}
		}
		check(goal("", library.GoalFinished, 1), float64(rep.All.Completed))
		check(goal("", library.GoalHours, 1), rep.All.TimeSeconds/3600)
		check(goal("p1", library.GoalFinished, 1), float64(rep.Kinds[0].Completed))
		check(goal("p1", library.GoalHours, 1), rep.Kinds[0].TimeSeconds/3600)
		check(goal("p2", library.GoalFinished, 1), float64(rep.Kinds[1].Completed))
		check(goal("p2", library.GoalUnits, 1), rep.Kinds[1].Units)
		check(goal("other", library.GoalFinished, 1), 0)
	}
}

func TestGoalReached(t *testing.T) {
	in := reviewInputs()
	// reached means progress >= target: one below, equal and one above
	n, _ := stats.GoalProgress(goal("", library.GoalFinished, 1), in, 2025, time.UTC)
	if n < 1 {
		t.Fatalf("finished in 2025: %v", n)
	}
	for target, want := range map[int]bool{int(n) - 1: true, int(n): true, int(n) + 1: false} {
		if target < 1 {
			continue
		}
		if _, reached := stats.GoalProgress(goal("", library.GoalFinished, target), in, 2025, time.UTC); reached != want {
			t.Errorf("target %d of %v: reached %v", target, n, reached)
		}
	}
}

// TestGoalBacklog: finished in the year (a completed display run), the entry
// added before 1 January of that year in the configured zone, and the run
// not started before 1 January.
func TestGoalBacklog(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	added := func(r library.Row, at string) library.Row {
		ts, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		r.AddedAt = ts
		return r
	}
	started := func(r library.Row, d *time.Time) library.Row {
		r.Entry.StartedOn = d
		return r
	}
	books := []library.Row{
		// counts: added on 31 December in Berlin, never started
		added(mkRow(1, library.Completed, day(2026, 3, 1)), "2025-12-31T22:59:00Z"),
		// counts: started on 1 January
		started(added(mkRow(2, library.Completed, day(2026, 2, 1)), "2024-05-01T10:00:00Z"), day(2026, 1, 1)),
		// added on 1 January in Berlin (still 2025 in UTC)
		added(mkRow(3, library.Completed, day(2026, 3, 1)), "2025-12-31T23:30:00Z"),
		// started before 1 January
		started(added(mkRow(4, library.Completed, day(2026, 3, 1)), "2024-05-01T10:00:00Z"), day(2025, 12, 31)),
		// finished in another year
		added(mkRow(5, library.Completed, day(2025, 12, 31)), "2024-05-01T10:00:00Z"),
		// not completed
		added(mkRow(6, library.Dropped, day(2026, 3, 1)), "2024-05-01T10:00:00Z"),
		// a past run completed in the year is no finished entry
		withRuns(added(mkRow(7, library.Active, nil), "2024-05-01T10:00:00Z"),
			library.Run{Number: 1, Status: library.Completed, FinishedOn: day(2026, 4, 1)}),
		// a repeat run started and finished in the year: the entry was
		// completed before 1 January, so it was not in the backlog
		started(withRunNumber(added(mkRow(9, library.Completed, day(2026, 5, 1)), "2024-05-01T10:00:00Z"), 2), day(2026, 4, 1)),
	}
	in := []stats.Input{{PluginID: "b", Kind: bookKind(), Rows: books}, {PluginID: "m", Kind: movieKind(), Rows: []library.Row{
		added(mkRow(8, library.Completed, day(2026, 6, 1)), "2020-01-01T00:00:00Z"),
	}}}
	check := func(plugin string, target int, want float64, reached bool) {
		t.Helper()
		g := library.Goal{Year: 2026, PluginID: plugin, Metric: library.GoalBacklog, Target: target}
		got, ok := stats.GoalProgress(g, in, 2026, berlin)
		if got != want || ok != reached {
			t.Errorf("backlog %q: %v %v, want %v %v", plugin, got, ok, want, reached)
		}
	}
	check("b", 2, 2, true)
	check("b", 3, 2, false)
	check("m", 1, 1, true)
	check("", 3, 3, true)
}

// TestGoalEntries: the entries behind a goal's number, newest finish first
// and each item once.
func TestGoalEntries(t *testing.T) {
	in := reviewInputs()
	for _, metric := range []string{library.GoalFinished, library.GoalBacklog} {
		g := goal("", metric, 1)
		n, _ := stats.GoalProgress(g, in, 2025, time.UTC)
		if rows := stats.GoalEntries(g, in, 2025, nil); float64(len(rows)) != n {
			t.Errorf("%s: %d entries for %v", metric, len(rows), n)
		}
	}
	for _, metric := range []string{library.GoalFinished, library.GoalHours, library.GoalUnits} {
		seen := map[int64]bool{}
		var last time.Time
		rows := stats.GoalEntries(goal("", metric, 1), in, 2025, time.UTC)
		if len(rows) == 0 {
			t.Errorf("%s: no entries", metric)
		}
		for i, r := range rows {
			on := *r.Entry.FinishedOn
			if on.Year() != 2025 || seen[r.Item.ID] || (i > 0 && on.After(last)) {
				t.Errorf("%s: entry %d (item %d, %s) out of place", metric, i, r.Item.ID, on)
			}
			seen[r.Item.ID], last = true, on
		}
	}
	if rows := stats.GoalEntries(goal("other", library.GoalFinished, 1), in, 2025, time.UTC); len(rows) != 0 {
		t.Errorf("another scope: %d entries", len(rows))
	}
}
