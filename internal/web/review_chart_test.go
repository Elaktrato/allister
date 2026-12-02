package web

import (
	"testing"
	"time"

	"github.com/allister/allister/internal/stats"
)

func TestBuildMonthChart(t *testing.T) {
	if buildMonthChart([12]float64{}, stats.MonthsTime) != nil {
		t.Fatal("an empty year has no chart")
	}
	var m [12]float64
	m[2], m[5] = 7200, 3600 // March 2h, June 1h
	c := buildMonthChart(m, stats.MonthsTime)
	if c == nil || len(c.Bars) != 12 {
		t.Fatalf("chart %+v", c)
	}
	if c.Busiest != "March" || c.BusiestValue != "2h" {
		t.Errorf("busiest %q %q", c.Busiest, c.BusiestValue)
	}
	mar, jun, jan := c.Bars[2], c.Bars[5], c.Bars[0]
	if !mar.Busiest || jun.Busiest || jan.Busiest {
		t.Errorf("busiest flags %v %v %v", mar.Busiest, jun.Busiest, jan.Busiest)
	}
	if mar.Y+mar.Height != reviewBaseline || jun.Y+jun.Height != reviewBaseline || jan.Height != 0 {
		t.Errorf("bars do not share the baseline: %+v %+v %+v", mar, jun, jan)
	}
	if mar.Height != reviewBaseline-reviewTopPad || jun.Height != mar.Height/2 {
		t.Errorf("heights %d %d", mar.Height, jun.Height)
	}
	if mar.X <= c.Bars[1].X || mar.Label != "M" || mar.Title != "March: 2h" {
		t.Errorf("march bar %+v", mar)
	}
	var tiny [12]float64
	tiny[0], tiny[11] = 1, 100000
	if c := buildMonthChart(tiny, stats.MonthsEntries); c.Bars[0].Height != 1 || c.BusiestValue != "100000 finished" {
		t.Errorf("a month with a value keeps a visible bar: %+v", c.Bars[0])
	}
}

func TestBuildRatingChart(t *testing.T) {
	if buildRatingChart(make([]int, 11)) != nil {
		t.Fatal("no rating, no chart")
	}
	dist := make([]int, 11)
	dist[0], dist[7], dist[9] = 1, 2, 1
	c := buildRatingChart(dist)
	if c == nil || len(c.Cols) != 11 {
		t.Fatalf("chart %+v", c)
	}
	if !c.Cols[7].Top || c.Cols[9].Top || c.Cols[7].Height != reviewBaseline-reviewTopPad || c.Cols[0].Height != c.Cols[7].Height/2 {
		t.Errorf("columns %+v", c.Cols)
	}
	if c.Cols[3].Height != 0 || c.Cols[3].Score != 3 || c.Cols[7].Title != "7: 2" {
		t.Errorf("column 3 %+v / 7 %+v", c.Cols[3], c.Cols[7])
	}
}

func TestBuildDayDots(t *testing.T) {
	if d := buildDayDots(86399); d != nil {
		t.Fatalf("less than a day has no dots: %+v", d)
	}
	d := buildDayDots(17*86400 + 3600)
	if d == nil || len(d.Dots) != 17 || d.More != 0 {
		t.Fatalf("dots %+v", d)
	}
	if d.Dots[10].Y <= d.Dots[0].Y || d.Dots[10].X != d.Dots[0].X {
		t.Errorf("ten dots per row: %+v %+v", d.Dots[0], d.Dots[10])
	}
	if d := buildDayDots(100 * 86400); len(d.Dots) != reviewMaxDots || d.More != 100-reviewMaxDots {
		t.Errorf("capped dots %d more %d", len(d.Dots), d.More)
	}
}

func TestFriendlyTime(t *testing.T) {
	for _, c := range []struct {
		sec  float64
		want string
	}{{0, ""}, {86399, ""}, {86400, "1 full day"}, {17*86400 + 7000, "17 full days"}} {
		if got := friendlyDays(c.sec); got != c.want {
			t.Errorf("friendlyDays(%v) = %q, want %q", c.sec, got, c.want)
		}
	}
	now := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	// a past year spreads over its 52 weeks, the current one over the weeks so far
	if got := perWeek(52*3600, 2025, now); got != "about 1h a week" {
		t.Errorf("past year %q", got)
	}
	if got := perWeek(4*3600, 2026, now); got != "about 2h a week" {
		t.Errorf("current year %q", got)
	}
	if got := perWeek(60, 2026, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); got != "about 1m a week" {
		t.Errorf("first day %q", got)
	}
}

func TestBuildShareBars(t *testing.T) {
	bars := buildShareBars([]stats.PluginTime{{PluginID: "a", Seconds: 3 * 3600}, {PluginID: "b", Seconds: 3600}}, func(id string) string { return "N" + id })
	if len(bars) != 2 || bars[0].Name != "Na" || bars[0].Value != "3h" || bars[0].Pct != 75 || bars[0].Width != 100 ||
		bars[1].Pct != 25 || bars[1].Width != 33 || bars[1].Hue != 1 {
		t.Fatalf("bars %+v", bars)
	}
}

func TestBuildSegments(t *testing.T) {
	segs := buildSegments([]segmentInput{{Name: "a", Count: 3}, {Name: "b", Count: 0}, {Name: "c", Count: 1}})
	if len(segs) != 2 || segs[0].X != 0 || segs[0].Width != 75 || segs[1].X != 75 || segs[1].Width != 25 || segs[1].Hue != 1 {
		t.Fatalf("segments %+v", segs)
	}
	if buildSegments([]segmentInput{{Name: "a"}}) != nil {
		t.Fatal("nothing finished, no segments")
	}
}

// TestSegmentAttributes: the stacked bar's attributes carry two decimals.
func TestSegmentAttributes(t *testing.T) {
	segs := buildSegments([]segmentInput{{Name: "a", Count: 1}, {Name: "b", Count: 2}})
	if segs[0].XAttr() != "0" || segs[0].WidthAttr() != "33.33" || segs[1].XAttr() != "33.33" || segs[1].WidthAttr() != "66.67" {
		t.Fatalf("attributes %q %q %q %q", segs[0].XAttr(), segs[0].WidthAttr(), segs[1].XAttr(), segs[1].WidthAttr())
	}
}
