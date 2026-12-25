package web

// The figures of the year in review: the month chart, the rating columns, the
// full-day dots, the share bars of the comparison and the stacked bar of the
// finished entries. Like stats_chart.go the builders are pure and supply every
// coordinate as an attribute (no inline styles); a mark is
// fill="currentColor" under a theme class, and a Hue is an index into the
// template's colour rotation (review.html, "review_hue"), so every colour
// class stays in the templates.

import (
	"math"
	"strconv"
	"time"

	"github.com/allister/allister/internal/numfmt"
	"github.com/allister/allister/internal/stats"
)

// Review chart geometry in SVG user units: a fixed slot per column, the
// column centred in its slot on a shared baseline, a label line below.
const (
	reviewChartHeight = 112
	reviewBaseline    = 92
	reviewTopPad      = 6
	reviewLabelY      = 106
	reviewMonthSlot   = 20
	reviewMonthBar    = 14
	reviewRatingSlot  = 20
	reviewRatingBar   = 12
	// the full-day dots: ten per row, at most reviewMaxDots
	reviewDotStep  = 12
	reviewDotsRow  = 10
	reviewMaxDots  = 60
	reviewDotR     = 4
	reviewHueCount = 4
)

// reviewColumn is one column of a review chart with its rectangle, its
// label under the baseline and its tooltip.
type reviewColumn struct {
	X, Y, Width, Height int
	LabelX              int
	Label, Title        string
}

// monthBar is one month of the month chart; Busiest marks the busiest month.
type monthBar struct {
	reviewColumn
	Busiest bool
}

// monthChart is the month-by-month chart of a review row. Busiest names the
// busiest month (the first of equal ones) and BusiestValue its value.
type monthChart struct {
	Bars                  []monthBar
	Width, Height         int
	Baseline, LabelY      int
	Busiest, BusiestValue string
}

// reviewMonthValue formats a month's value: time, or finished entries.
func reviewMonthValue(v float64, unit string) string {
	if unit == stats.MonthsTime {
		return numfmt.Span(v)
	}
	return strconv.FormatInt(int64(v), 10) + " finished"
}

// columnHeight scales v against peak over the plot height; a positive value
// keeps a visible column.
func columnHeight(v, peak float64) int {
	if !(v > 0) || !(peak > 0) {
		return 0
	}
	h := int(math.Round(v / peak * float64(reviewBaseline-reviewTopPad)))
	if h == 0 {
		h = 1
	}
	return h
}

// buildMonthChart draws the twelve months of a year; nil when every month is
// empty.
func buildMonthChart(months [12]float64, unit string) *monthChart {
	var peak float64
	at := 0
	for i, v := range months {
		if v > peak {
			peak, at = v, i
		}
	}
	if !(peak > 0) {
		return nil
	}
	c := &monthChart{Width: 12 * reviewMonthSlot, Height: reviewChartHeight, Baseline: reviewBaseline, LabelY: reviewLabelY,
		Busiest: time.Month(at + 1).String(), BusiestValue: reviewMonthValue(peak, unit)}
	for i, v := range months {
		name := time.Month(i + 1).String()
		h := columnHeight(v, peak)
		x := i*reviewMonthSlot + (reviewMonthSlot-reviewMonthBar)/2
		c.Bars = append(c.Bars, monthBar{Busiest: i == at, reviewColumn: reviewColumn{
			X: x, Y: reviewBaseline - h, Width: reviewMonthBar, Height: h,
			LabelX: x + reviewMonthBar/2, Label: name[:1], Title: name + ": " + reviewMonthValue(v, unit)}})
	}
	return c
}

// ratingColumn is one score of the rating chart; Top marks the most given
// score (the highest of equal ones).
type ratingColumn struct {
	reviewColumn
	Score, Count int
	Top          bool
}

// ratingChart is the rating distribution of a review row as columns.
type ratingChart struct {
	Cols             []ratingColumn
	Width, Height    int
	Baseline, LabelY int
}

// buildRatingChart draws the scores 0-10 of dist; nil without a rating.
func buildRatingChart(dist []int) *ratingChart {
	peak, at := 0, -1
	for i, n := range dist {
		if n > 0 && n >= peak {
			peak, at = n, i
		}
	}
	if at < 0 {
		return nil
	}
	c := &ratingChart{Width: len(dist) * reviewRatingSlot, Height: reviewChartHeight, Baseline: reviewBaseline, LabelY: reviewLabelY}
	for i, n := range dist {
		h := columnHeight(float64(n), float64(peak))
		x := i*reviewRatingSlot + (reviewRatingSlot-reviewRatingBar)/2
		c.Cols = append(c.Cols, ratingColumn{Score: i, Count: n, Top: i == at, reviewColumn: reviewColumn{
			X: x, Y: reviewBaseline - h, Width: reviewRatingBar, Height: h,
			LabelX: x + reviewRatingBar/2, Label: strconv.Itoa(i), Title: strconv.Itoa(i) + ": " + strconv.Itoa(n)}})
	}
	return c
}

// dayDot is one full day of the dot grid.
type dayDot struct{ X, Y int }

// dayDots is one dot per full day of time (at most reviewMaxDots; More are
// the days beyond).
type dayDots struct {
	Dots          []dayDot
	Width, Height int
	R, More       int
}

// buildDayDots draws the full days of seconds; nil under one day.
func buildDayDots(seconds float64) *dayDots {
	days := int(seconds / 86400)
	if days < 1 {
		return nil
	}
	n := min(days, reviewMaxDots)
	rows := (n + reviewDotsRow - 1) / reviewDotsRow
	d := &dayDots{Width: min(n, reviewDotsRow) * reviewDotStep, Height: rows * reviewDotStep, R: reviewDotR, More: days - n}
	for i := range n {
		d.Dots = append(d.Dots, dayDot{X: i%reviewDotsRow*reviewDotStep + reviewDotStep/2, Y: i/reviewDotsRow*reviewDotStep + reviewDotStep/2})
	}
	return d
}

// friendlyDays is the time as full days ("17 full days"), "" under a day.
func friendlyDays(seconds float64) string {
	days := int(seconds / 86400)
	switch {
	case days < 1:
		return ""
	case days == 1:
		return "1 full day"
	}
	return strconv.Itoa(days) + " full days"
}

// perWeek is the time spread over the year's whole weeks: every week of a
// past year, the weeks so far of the current one (at least one).
func perWeek(seconds float64, year int, now time.Time) string {
	days := time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC).YearDay()
	if now.Year() == year {
		days = now.YearDay()
	}
	weeks := max(1, days/7)
	return "about " + numfmt.Span(seconds/float64(weeks)) + " a week"
}

// shareBar is one plugin of the comparison's time bars: Pct is its share of
// the total, Width its bar against the largest (0-100).
type shareBar struct {
	Name, Value string
	Pct, Width  int
	Hue         int
}

// buildShareBars lists the time per plugin (most first, as given) with
// names from name.
func buildShareBars(times []stats.PluginTime, name func(string) string) []shareBar {
	var total, peak float64
	for _, pt := range times {
		total += pt.Seconds
		peak = math.Max(peak, pt.Seconds)
	}
	if !(total > 0) {
		return nil
	}
	out := make([]shareBar, 0, len(times))
	for i, pt := range times {
		out = append(out, shareBar{Name: name(pt.PluginID), Value: numfmt.Span(pt.Seconds),
			Pct:   int(math.Round(pt.Seconds * 100 / total)),
			Width: int(math.Round(pt.Seconds * 100 / peak)), Hue: i % reviewHueCount})
	}
	return out
}

// segmentInput is one part of a stacked bar.
type segmentInput struct {
	Name  string
	Count int
}

// segment is one drawn part of the stacked bar (x and width in 0-100).
type segment struct {
	Name     string
	Count    int
	X, Width float64
	Hue      int
}

// buildSegments stacks the parts with a count on a 0-100 bar; nil when
// every count is zero.
func buildSegments(parts []segmentInput) []segment {
	total := 0
	for _, p := range parts {
		total += p.Count
	}
	if total == 0 {
		return nil
	}
	var out []segment
	x := 0.0
	for _, p := range parts {
		if p.Count <= 0 {
			continue
		}
		w := float64(p.Count) * 100 / float64(total)
		out = append(out, segment{Name: p.Name, Count: p.Count, X: x, Width: w, Hue: len(out) % reviewHueCount})
		x += w
	}
	return out
}

// XAttr and WidthAttr are the segment's x and width as SVG attributes, with
// at most two decimals.
func (s segment) XAttr() string     { return svgNum(s.X) }
func (s segment) WidthAttr() string { return svgNum(s.Width) }

// svgNum formats v with at most two decimals ("33.33", "0").
func svgNum(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}
