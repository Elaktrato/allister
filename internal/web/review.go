package web

// The year in review GET /review/{year}: per enabled plugin kind with
// activity in the calendar year a row of cards (total, top genres, when, top
// entries, ratings, repeat runs, achievements, goals), each left out without data, then the
// comparison across the plugins. The numbers come from stats.YearReview over
// the same unfiltered rows as the statistics page, so they equal its numbers
// for the period 1 January to 31 December of that year. A future year (in the
// configured time zone) is not found; a past or the current year without
// activity says so. Labels come from the manifests; no media kind is named
// here.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/numfmt"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/stats"
)

// reviewPage is the data of review.html. Empty: nothing finished in the
// year; TooMany: the library is over the statistics row cap.
type reviewPage struct {
	Year             int
	Prev, Next       int
	PrevURL, NextURL string
	StatsURL         string
	Empty, TooMany   bool
	Rows             []reviewRow
	Compare          *reviewCompare
}

// reviewRow is the card row of one plugin kind. A nil (or empty) card is
// left out.
type reviewRow struct {
	Key, Name, Icon string
	Total           reviewTotal
	Genres          *reviewGenres
	When            *monthChart
	WhenByTime      bool
	Top             []reviewEntry
	Ratings         *reviewRatings
	Rewatch         *reviewRewatch
	Achievements    *reviewAchievements
	// HideTotal: only achievements in the year, no time and nothing finished.
	HideTotal bool
	// Goals are the plugin's goals of the year (on its first row only).
	Goals reviewGoals
	// Share is the row's share card.
	Share *shareCard
}

// reviewGoals is a goals card's list; Scoped names each goal's scope (the
// comparison lists goals of several scopes).
type reviewGoals struct {
	Goals  []goalView
	Scoped bool
}

// reviewTotal is the total card: the time (HasTime: the kind measures it)
// with its friendly equivalents, the finished entries and the units
// (HasUnits: the kind declares them).
type reviewTotal struct {
	HasTime, HasUnits                bool
	Time, TimeLabel, Days, PerWeek   string
	Dots                             *dayDots
	Finished                         int
	FinishedLabel, Units, UnitsLabel string
}

// reviewGenres is the top genres card: ranked by time (ByTime) or finished
// entries, and the biggest climber against the previous year ("" for none).
type reviewGenres struct {
	Bars    []genreBar
	ByTime  bool
	Climber string
}

// genreBar is one genre: Pct is its share (also the bar's width, 0-100).
type genreBar struct {
	Name, Detail string
	Rank, Pct    int
}

// reviewEntry is one entry on a card. Cover is its cover's URL (covers.Src).
type reviewEntry struct {
	Rank               int
	Title, Href, Cover string
	Rating, Finished   string
	Rated              bool
}

// reviewRatings is the ratings card.
type reviewRatings struct {
	Chart *ratingChart
	Avg   string
	Rated int
}

// reviewRewatch is the repeat runs card: the count and the most repeated
// entry with its repeat count.
type reviewRewatch struct {
	Count int
	Entry reviewEntry
	Times int
}

// reviewCompare is the comparison across the plugins: the time per plugin,
// the finished entries per plugin as one stacked bar, the most finished
// plugin, the top genre everywhere and the goals reached overall over every
// visible goal of the year. Goals lists those no row shows: the goals that
// cover everything and those of an enabled plugin without a row this year,
// so every counted goal is on the page.
type reviewCompare struct {
	Time                     []shareBar
	Finished                 []segment
	MostFinished             string
	MostFinishedCount        int
	TopGenre                 string
	GoalsReached, GoalsTotal int
	GoalsPct                 int
	Goals                    reviewGoals
	// Share is the everything share card.
	Share *shareCard
}

func reviewURL(year int) string { return "/review/" + strconv.Itoa(year) }

// reviewYears lists the years with a finished entry of the scope's kinds, up
// to the current year, newest first.
func (s *server) reviewYears(ctx context.Context, scope []statsKind) ([]int, error) {
	refs := make([]library.KindRef, len(scope))
	for i, sk := range scope {
		refs[i] = library.KindRef{PluginID: sk.PluginID, Kind: sk.Kind.Key}
	}
	years, err := s.libFor(ctx).FinishedYears(ctx, refs)
	if err != nil {
		return nil, err
	}
	current := s.currentYear(ctx)
	out := years[:0]
	for _, y := range years {
		if y >= 1 && y <= current {
			out = append(out, y)
		}
	}
	return out, nil
}

// getReview renders the year in review.
func (s *server) getReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	year, ok := goalYear(r.PathValue("year"))
	current := s.currentYear(ctx)
	if !ok || strconv.Itoa(year) != r.PathValue("year") || year > current {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no review of that year.", "")
		return
	}
	v := &reviewPage{Year: year, StatsURL: "/stats?period=custom&from=" + strconv.Itoa(year) + "-01-01&to=" + strconv.Itoa(year) + "-12-31"}
	if year > 1 {
		v.Prev, v.PrevURL = year-1, reviewURL(year-1)
	}
	if year < current {
		v.Next, v.NextURL = year+1, reviewURL(year+1)
	}
	err := s.fillReview(ctx, v)
	switch {
	case errors.Is(err, library.ErrTooManyRows):
		v.TooMany = true
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.render(w, r, "review", v)
}

// fillReview loads every enabled kind's rows, unfiltered like the
// statistics page, and builds the rows and the comparison.
func (s *server) fillReview(ctx context.Context, v *reviewPage) error {
	scope := s.statsScope(ctx)
	loc := s.location(ctx)
	from, to := time.Date(v.Year, time.January, 1, 0, 0, 0, 0, loc), time.Date(v.Year+1, time.January, 1, 0, 0, 0, 0, loc)
	inputs := make([]stats.Input, 0, len(scope))
	byItem := map[int64]library.Row{}
	for _, sk := range scope {
		rows, err := s.libFor(ctx).StatsRows(ctx, library.Query{PluginID: sk.PluginID, Kind: sk.Kind.Key}, s.titleLang(ctx, sk.Manifest))
		if err != nil {
			return err
		}
		for _, row := range rows {
			byItem[row.Item.ID] = row
		}
		in := stats.Input{PluginID: sk.PluginID, Kind: sk.Kind, Rows: rows}
		unlocks, completed, err := s.libFor(ctx).AchievementUnlocks(ctx, library.KindRef{PluginID: sk.PluginID, Kind: sk.Kind.Key}, from, to)
		if err != nil {
			return err
		}
		for _, u := range unlocks {
			in.Unlocks = append(in.Unlocks, stats.Unlock{ItemID: u.ItemID, Name: u.Name, Day: plugin.DateOnly(u.At.In(loc))})
		}
		in.Completed = completed
		inputs = append(inputs, in)
	}
	// the rows hold every year, so they are the previous year's inputs too
	rv := stats.YearReview(inputs, inputs, v.Year, loc)
	if len(rv.Kinds) == 0 {
		v.Empty = true
		return nil
	}
	goals, err := s.libFor(ctx).Goals(ctx, v.Year)
	if err != nil {
		return err
	}
	views := make([]goalView, len(goals))
	for i, g := range goals {
		views[i] = s.goalView(ctx, g, inputs, v.Year, loc, true)
	}
	now := s.now().In(loc)
	manifests := map[string]plugin.Manifest{}
	kinds := map[string]plugin.KindDef{}
	for _, sk := range scope {
		manifests[sk.PluginID] = sk.Manifest
		kinds[sk.PluginID+"/"+sk.Kind.Key] = sk.Kind
	}
	seen := map[string]bool{}
	shown := make([]bool, len(goals))
	for _, ky := range rv.Kinds {
		m, k := manifests[ky.PluginID], kinds[ky.PluginID+"/"+ky.Kind]
		row := reviewRowOf(ky, m, k, byItem, v.Year, now)
		if !seen[ky.PluginID] {
			seen[ky.PluginID] = true
			for i, g := range goals {
				if g.PluginID == ky.PluginID {
					row.Goals.Goals = append(row.Goals.Goals, views[i])
					shown[i] = true
				}
			}
		}
		row.Share = buildRowShare(row, v.Year, shareNameOf(ky.PluginID, ky.Kind, len(m.Kinds)))
		v.Rows = append(v.Rows, row)
	}
	v.Compare = reviewCompareOf(rv, manifests, views, shown)
	v.Compare.Share = buildCompareShare(v.Compare, v.Year)
	return nil
}

// reviewPluginName is the plugin's display name.
func reviewPluginName(m plugin.Manifest, id string) string {
	if m.Name != "" {
		return m.Name
	}
	return id
}

// reviewKindPlural is the kind's plural label.
func reviewKindPlural(k plugin.KindDef) string {
	if k.LabelPlural != "" {
		return k.LabelPlural
	}
	return k.Label
}

// reviewRowOf builds the card row of one kind's year.
func reviewRowOf(ky stats.KindYear, m plugin.Manifest, k plugin.KindDef, byItem map[int64]library.Row, year int, now time.Time) reviewRow {
	row := reviewRow{Key: ky.PluginID + "/" + ky.Kind, Name: reviewPluginName(m, ky.PluginID), Icon: m.Icon}
	if len(m.Kinds) > 1 {
		row.Name += " · " + reviewKindPlural(k)
	}
	t := reviewTotal{Finished: ky.Finished, FinishedLabel: strings.ToLower(reviewKindPlural(k)) + " finished"}
	if k.Stats != nil && k.Stats.Time != nil {
		t.HasTime = true
		t.Time = numfmt.Span(ky.Totals.TimeSeconds)
		t.TimeLabel = ky.Totals.TimeLabel
		if t.TimeLabel == "" {
			t.TimeLabel = "Time"
		}
		t.Days = friendlyDays(ky.Totals.TimeSeconds)
		t.Dots = buildDayDots(ky.Totals.TimeSeconds)
		if ky.Totals.TimeSeconds > 0 {
			t.PerWeek = perWeek(ky.Totals.TimeSeconds, year, now)
		}
	}
	if k.Stats != nil && k.Stats.Units != nil {
		t.HasUnits = true
		t.Units = fmtNum(ky.Totals.Units)
		t.UnitsLabel = ky.Totals.UnitLabel
		if t.UnitsLabel == "" {
			t.UnitsLabel = "Units"
		}
	}
	row.Total = t

	if len(ky.TopGenres) > 0 {
		g := &reviewGenres{ByTime: t.HasTime}
		for _, rt := range ky.TopGenres {
			b := genreBar{Name: rt.Name, Rank: rt.Rank, Pct: min(100, int(rt.Share*100+0.5))}
			if g.ByTime {
				b.Detail = numfmt.Span(rt.Seconds)
			} else {
				b.Detail = strconv.Itoa(rt.Count) + " finished"
			}
			g.Bars = append(g.Bars, b)
		}
		if c := ky.Climber; c != nil {
			g.Climber = c.Name + " jumped from #" + strconv.Itoa(c.PrevRank) + " to #" + strconv.Itoa(c.Rank)
		}
		row.Genres = g
	}
	row.When = buildMonthChart(ky.Months, ky.MonthsUnit)
	row.WhenByTime = ky.MonthsUnit == stats.MonthsTime
	for i, te := range ky.TopEntries {
		row.Top = append(row.Top, reviewEntryOf(te, i+1, m, byItem))
	}
	if ky.Rated > 0 {
		row.Ratings = &reviewRatings{Chart: buildRatingChart(ky.Ratings), Avg: strconv.FormatFloat(ky.RatingAvg, 'f', 1, 64), Rated: ky.Rated}
	}
	if ky.Rewatches > 0 && ky.MostRepeated != nil {
		row.Rewatch = &reviewRewatch{Count: ky.Rewatches, Entry: reviewEntryOf(*ky.MostRepeated, 1, m, byItem), Times: ky.MostRepeatedTimes}
	}
	row.Achievements = reviewAchievementsOf(ky.Achievements, m, k, byItem)
	row.HideTotal = ky.Finished == 0 && ky.Totals.TimeSeconds == 0 && ky.Rewatches == 0
	return row
}

// reviewEntryOf is one entry of a card: its title, its item page, its
// cover (covers.Src, as on every page), its rating and finish day.
func reviewEntryOf(te stats.TopEntry, rank int, m plugin.Manifest, byItem map[int64]library.Row) reviewEntry {
	e := reviewEntry{Rank: rank, Title: te.Title, Finished: te.FinishedOn.Format("2 Jan")}
	if row, ok := byItem[te.ItemID]; ok {
		e.Href = itemURL(m, row.Item.Source, row.Item.SourceID, row.Item.Kind)
	}
	e.Cover = covers.Src(te.Cover)
	if te.Rating != nil {
		e.Rated = true
		e.Rating = strconv.Itoa(*te.Rating)
	}
	return e
}

// reviewCompareOf builds the comparison across the plugins.
// views are every visible goal of the year; shown marks those a row shows.
func reviewCompareOf(rv stats.Review, manifests map[string]plugin.Manifest, views []goalView, shown []bool) *reviewCompare {
	name := func(id string) string { return reviewPluginName(manifests[id], id) }
	c := &reviewCompare{Time: buildShareBars(rv.All.TimeByPlugin, name), TopGenre: rv.All.TopGenre}
	var parts []segmentInput
	index := map[string]int{}
	for _, ky := range rv.Kinds {
		i, ok := index[ky.PluginID]
		if !ok {
			i = len(parts)
			index[ky.PluginID] = i
			parts = append(parts, segmentInput{Name: name(ky.PluginID)})
		}
		parts[i].Count += ky.Finished
	}
	c.Finished = buildSegments(parts)
	if id := rv.All.MostFinishedPlugin; id != "" {
		c.MostFinished = name(id)
		c.MostFinishedCount = parts[index[id]].Count
	}
	c.GoalsTotal = len(views)
	c.Goals.Scoped = true
	for i, gv := range views {
		if gv.Reached {
			c.GoalsReached++
		}
		if !shown[i] {
			c.Goals.Goals = append(c.Goals.Goals, gv)
		}
	}
	if c.GoalsTotal > 0 {
		c.GoalsPct = c.GoalsReached * 100 / c.GoalsTotal
	}
	return c
}
