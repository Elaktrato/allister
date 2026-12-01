package stats

import (
	"time"

	"github.com/allister/allister/internal/library"
)

// GoalProgress computes a yearly goal's progress for the calendar year with
// the statistics page's rules and selection (collectFacts with the year as
// period, no status filter), over the inputs of the goal's plugin (every
// input for an empty PluginID). Year is the goal's year.
//
//   - finished: the completed display runs finished in the year (the page's
//     Completed);
//   - hours: the time of every run finished in the year, of the kinds that
//     measure time, in hours;
//   - units: the units of every run finished in the year;
//   - backlog: the finished entries of the year whose entry was added before
//     1 January in loc (the configured zone) and whose finishing run is the
//     first run and was not started before 1 January (a calendar day). A
//     repeat run is never from the backlog: the entry was completed before.
//
// reached is progress >= target. An unknown metric has no progress.
func GoalProgress(g library.Goal, inputs []Input, year int, loc *time.Location) (progress float64, reached bool) {
	if loc == nil {
		loc = time.UTC
	}
	var scoped []Input
	for _, in := range inputs {
		if g.PluginID == "" || in.PluginID == g.PluginID {
			scoped = append(scoped, in)
		}
	}
	facts, _ := collectFacts(scoped, yearOptions(year))
	jan1 := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	addedBy := time.Date(year, time.January, 1, 0, 0, 0, 0, loc)
	for i := range scoped {
		t := newTotals()
		for _, f := range facts[i] {
			addTotals(&t, f, true)
			if g.Metric == library.GoalBacklog && backlogFinish(f, jan1, addedBy) {
				progress++
			}
		}
		switch g.Metric {
		case library.GoalFinished:
			progress += float64(t.Completed)
		case library.GoalHours:
			progress += t.TimeSeconds / 3600
		case library.GoalUnits:
			progress += t.Units
		}
	}
	return progress, progress >= float64(g.Target)
}

// backlogFinish reports whether f is a finished entry of the year from the
// backlog: a completed display run that is the entry's first run, not
// started before jan1 (a calendar day), whose entry was added before addedBy
// (1 January in the configured zone).
func backlogFinish(f rowFacts, jan1, addedBy time.Time) bool {
	e := f.row.Entry
	if f.runOnly || e.RunNumber > 1 || e.Status != library.Completed || f.row.AddedAt.IsZero() || !f.row.AddedAt.Before(addedBy) {
		return false
	}
	return e.StartedOn == nil || !day(*e.StartedOn).Before(jan1)
}
