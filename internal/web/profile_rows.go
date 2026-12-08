package web

// The read-only row of a profile (another person's list seen through a
// profile): an allow-list projection of a library row. Only the fields the
// owner approved for profiles are copied (title, cover, status, progress,
// score, start and finish dates, the repeat badges); every other rowView
// field stays at its zero value, so a field added to rowView later is hidden
// on profiles until it is allowed here (TestProfileRowIsAnAllowList). No URL
// is set, so the list templates render no control.

import (
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// The core cells a profile row adds to the shared ones (status, progress,
// rating).
const profileColStarted, profileColFinished = "started", "finished"

// profileColumns are the fixed columns of a profile's table, in order. The
// owner's own column choice is not used: their field columns are not among
// the fields a profile shows.
func profileColumns() []listColumn {
	cols := []listColumn{
		{Key: plugin.ColumnStatus, Label: coreColumnLabels[plugin.ColumnStatus], Core: plugin.ColumnStatus},
		{Key: plugin.ColumnProgress, Label: coreColumnLabels[plugin.ColumnProgress], Core: plugin.ColumnProgress},
		{Key: plugin.ColumnRating, Label: coreColumnLabels[plugin.ColumnRating], Core: plugin.ColumnRating},
		{Key: profileColStarted, Label: "Started", Core: profileColStarted},
		{Key: profileColFinished, Label: "Finished", Core: profileColFinished},
	}
	return cols
}

// profileRow projects row onto the fields a profile shows. cover turns a
// stored cover path into the URL the page uses (covers.Src, or the public
// /p/ route).
func profileRow(m plugin.Manifest, row library.Row, cover func(path string) string) rowView {
	k, ok := kindDef(m, row.Item.Kind)
	if !ok {
		k = m.Kinds[0]
	}
	e := row.Entry
	v := rowView{
		Title:     row.Title,
		Cover:     cover(row.Item.CoverPath),
		Status:    statusLabel(k, e.Status),
		StatusKey: string(e.Status),
	}
	if v.Title == "" {
		v.Title = "(untitled)"
	}
	for _, c := range profileColumns() {
		v.Cells = append(v.Cells, rowCell{Core: c.Core, Hide: phoneHide(c)})
	}
	v.Progress, v.BarPct = rowProgress(k, row)
	v.ShowLabels = len(v.Progress) > 1
	v.Score, v.ScoreAttr, v.Rated = rowScore(e)
	if e.StartedOn != nil {
		v.Started = e.StartedOn.Format("2006-01-02")
	}
	if e.FinishedOn != nil {
		v.Finished = e.FinishedOn.Format("2006-01-02")
	}
	v.RepeatMarker, v.Repeats, v.RepeatsTitle = repeatBadges(k, e)
	return v
}
