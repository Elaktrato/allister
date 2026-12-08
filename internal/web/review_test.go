package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
)

// reviewSection returns the element (a <section>) that carries attr, e.g.
// data-review="book/book".
func reviewSection(t *testing.T, body, attr string) string {
	t.Helper()
	i := strings.Index(body, attr)
	if i < 0 {
		t.Fatalf("no %s in %s", attr, body)
	}
	start := strings.LastIndex(body[:i], "<section")
	end := strings.Index(body[i:], "</section>")
	if start < 0 || end < 0 {
		t.Fatalf("%s is not in a <section>", attr)
	}
	return body[start : i+end+len("</section>")]
}

// reviewCards lists the data-card keys of a row in page order.
func reviewCards(row string) []string {
	var out []string
	for _, part := range strings.Split(row, `data-card="`)[1:] {
		out = append(out, part[:strings.Index(part, `"`)])
	}
	return out
}

// dataText returns the text of the first element carrying the attribute
// (e.g. data-finished), up to its first tag.
func dataText(t *testing.T, html, attr string) string {
	t.Helper()
	i := strings.Index(html, attr+">")
	if i < 0 {
		t.Fatalf("no %s in %s", attr, html)
	}
	rest := html[i+len(attr)+1:]
	return strings.TrimSpace(rest[:strings.Index(rest, "<")])
}

// seedReview fills the statistics fixture with a 2026 to review (now is
// 15 June 2026): four books finished (one of them read again), one anime
// finished, a show finished only in 2025, and goals.
func seedReview(t *testing.T) *fixtureEnv {
	t.Helper()
	e := goalsEnv(t)
	ctx := context.Background()
	d := func(y, m, dd int) *time.Time { v := time.Date(y, time.Month(m), dd, 0, 0, 0, 0, time.UTC); return &v }
	nine, seven, zero, eight := 9, 7, 0, 8
	b1 := e.addFixture(t, "book", "book", statsBookItem("b1", "Earthsea", 300, "Fantasy", "Classic"),
		library.Entry{Status: library.Completed, Rating: &nine, FinishedOn: d(2026, 3, 10)})
	if err := e.lib.SetCoverPath(ctx, b1, "earthsea.jpg"); err != nil {
		t.Fatal(err)
	}
	b2 := e.addFixture(t, "book", "book", statsBookItem("b2", "Dune", 200, "SciFi", "Classic"),
		library.Entry{Status: library.Completed, Rating: &seven, FinishedOn: d(2026, 3, 20)})
	if err := e.lib.SetCoverPath(ctx, b2, "https://img.example/dune.jpg"); err != nil {
		t.Fatal(err)
	}
	e.addFixture(t, "book", "book", statsBookItem("b3", "Hyperion", 100, "SciFi"),
		library.Entry{Status: library.Completed, Rating: &zero, FinishedOn: d(2026, 5, 2)})
	e.addFixture(t, "book", "book", statsBookItem("b4", "Old", 100, "Mystery", "Horror"),
		library.Entry{Status: library.Completed, FinishedOn: d(2025, 4, 1)})
	e.addFixture(t, "book", "book", statsBookItem("b5", "Older", 100, "Horror", "SciFi"),
		library.Entry{Status: library.Completed, FinishedOn: d(2025, 5, 1)})
	b6 := e.addFixture(t, "book", "book", statsBookItem("b6", "Reread", 50),
		library.Entry{Status: library.Completed, FinishedOn: d(2026, 1, 5)})
	run, err := e.lib.StartRun(ctx, b6, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.UpdateRun(ctx, run.ID, library.RunUpdate{Status: library.Completed, StartedOn: d(2026, 2, 1), FinishedOn: d(2026, 4, 1)}); err != nil {
		t.Fatal(err)
	}
	a := animeMedia("1", "Death Note")
	a.Duration = ip(24)
	e.addStatsAnime(t, a, listEntry{Status: library.Completed, Rating: &eight, Progress: 12, FinishedOn: d(2026, 4, 10)})
	e.addFixture(t, "tv", "show", statsShowItem("s1", "Show", 10), library.Entry{Status: library.Completed, FinishedOn: d(2025, 6, 1)})
	for _, g := range []library.Goal{
		{Year: 2026, PluginID: "book", Metric: library.GoalFinished, Target: 3, Label: "Three books"},
		{Year: 2026, PluginID: "book", Metric: library.GoalUnits, Target: 5000},
		{Year: 2026, Metric: library.GoalFinished, Target: 10, Label: "Ten things"},
	} {
		if _, err := e.lib.SaveGoal(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestReviewPageCards(t *testing.T) {
	e := seedReview(t)
	rec := e.get("/review/2026")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	b := rec.Body.String()
	mustContain(t, b, "<title>2026 in review - Allister</title>", `href="/review/2025"`)
	mustNotContain(t, b, `data-review="tv/show"`, `href="/review/2027"`)

	book := reviewSection(t, b, `data-review="book/book"`)
	if got, want := strings.Join(reviewCards(book), ","), "total,genres,when,top,ratings,rewatches,goals,share"; got != want {
		t.Fatalf("book cards %s, want %s", got, want)
	}
	mustContain(t, book, ">Books</h2>")
	// the numbers equal the statistics page's for the same year and plugin
	st := e.get("/stats?media=book/book&period=custom&from=2026-01-01&to=2026-12-31").Body.String()
	if got, want := dataText(t, book, "data-finished"), statValue(t, st, "completed"); got != want || got != "4" {
		t.Errorf("book finished %q, stats %q", got, want)
	}
	if got, want := dataText(t, book, "data-units"), statValue(t, st, "units"); got != want {
		t.Errorf("book units %q, stats %q", got, want)
	}
	if got, want := dataText(t, book, "data-avg"), statValue(t, st, "avg-rating"); got != want || got != "5.3" {
		t.Errorf("book average %q, stats %q", got, want)
	}
	if got := dataText(t, book, "data-rated"); got != "3" {
		t.Errorf("rated %q", got)
	}
	mustContain(t, book, "Classic", "SciFi", "Fantasy", "50%")
	if got := dataText(t, book, "data-climber"); got != "SciFi jumped from #3 to #2" {
		t.Errorf("climber %q", got)
	}
	if got := dataText(t, book, "data-busiest"); got != "March" {
		t.Errorf("busiest %q", got)
	}
	// top entries: rating order, local covers only, links to the items
	top := book[strings.Index(book, `data-card="top"`):]
	top = top[:strings.Index(top, `data-card="ratings"`)]
	if i, j, k := strings.Index(top, "Earthsea"), strings.Index(top, "Dune"), strings.Index(top, "Hyperion"); i < 0 || j < i || k < j {
		t.Errorf("top entries order in %s", top)
	}
	// covers show like on every other page: local files and remote URLs
	mustContain(t, top, `src="/covers/earthsea.jpg"`, `href="/book/books/b1"`, `src="https://img.example/dune.jpg"`)
	mustNotContain(t, top, "Reread")
	if got := dataText(t, book, "data-rewatches"); got != "1" {
		t.Errorf("rewatches %q", got)
	}
	mustContain(t, book, "Reread")
	goals := book[strings.Index(book, `data-card="goals"`):]
	mustContain(t, goals, "Three books", `data-reached="true"`, "4 of 3", "of 5000", `data-reached="false"`)
	mustNotContain(t, goals, "Ten things")

	anime := reviewSection(t, b, `data-review="anime/anime"`)
	if got, want := strings.Join(reviewCards(anime), ","), "total,when,top,ratings,share"; got != want {
		t.Fatalf("anime cards %s, want %s", got, want)
	}
	ast := e.get("/stats?media=anime/anime&period=custom&from=2026-01-01&to=2026-12-31").Body.String()
	if got, want := dataText(t, anime, "data-time"), statValue(t, ast, "time"); got != want || got != "4h 48m" {
		t.Errorf("anime time %q, stats %q", got, want)
	}

	cmp := reviewSection(t, b, "data-compare")
	mustContain(t, cmp, "Anime", "4h 48m", "Ten things")
	if got := dataText(t, cmp, "data-most-finished"); got != "Books" {
		t.Errorf("most finished %q", got)
	}
	if got := dataText(t, cmp, "data-top-genre"); got != "Classic" {
		t.Errorf("top genre %q", got)
	}
	if got := dataText(t, cmp, "data-goals-reached"); got != "1 of 3" {
		t.Errorf("goals reached %q", got)
	}
}

func TestReviewPageEmptyAndFutureYears(t *testing.T) {
	e := seedReview(t)
	rec := e.get("/review/2024")
	if rec.Code != http.StatusOK {
		t.Fatalf("2024 status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Nothing finished in 2024")
	mustNotContain(t, rec.Body.String(), "data-review=", "data-compare")
	for _, target := range []string{"/review/2027", "/review/0", "/review/x", "/review/10000"} {
		if rec := e.get(target); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", target, rec.Code)
		}
	}
	// 2025 holds only the show and the books finished then
	b := e.get("/review/2025").Body.String()
	mustContain(t, b, `data-review="tv/show"`, `data-review="book/book"`, `href="/review/2026"`)
	mustNotContain(t, b, `data-review="anime/anime"`)
}

// TestReviewCurrentYearUsesConfiguredZone: the current year (the last one
// with a page) is the configured time zone's.
func TestReviewCurrentYearUsesConfiguredZone(t *testing.T) {
	e := goalsEnv(t)
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)
	e.now = &now
	if rec := e.get("/review/2027"); rec.Code != http.StatusNotFound {
		t.Fatalf("2027 in UTC: %d", rec.Code)
	}
	if err := e.set.SetTimeZone(context.Background(), "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	rec := e.get("/review/2027")
	if rec.Code != http.StatusOK {
		t.Fatalf("2027 in Berlin: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Nothing finished in 2027")
}

// TestStatsLinksReviewYears: the statistics page links every year with a
// finished entry to its review.
func TestStatsLinksReviewYears(t *testing.T) {
	e := seedReview(t)
	b := e.get("/stats").Body.String()
	mustContain(t, b, `href="/review/2026"`, `href="/review/2025"`)
	mustNotContain(t, b, `href="/review/2024"`)
}

// TestReviewCompareCountsVisibleGoals: every goal the comparison counts is
// on the page: a plugin without a row this year lists its goals in the
// comparison; a disabled plugin's goals are neither listed nor counted.
func TestReviewCompareCountsVisibleGoals(t *testing.T) {
	e := seedReview(t)
	ctx := context.Background()
	shows, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "tv", Metric: library.GoalFinished, Target: 2, Label: "Two shows"})
	if err != nil {
		t.Fatal(err)
	}
	cmp := reviewSection(t, e.get("/review/2026").Body.String(), "data-compare")
	li := goalHTML(t, cmp, shows.ID)
	mustContain(t, li, "Two shows", "TV", `data-reached="false"`)
	if got := dataText(t, cmp, "data-goals-reached"); got != "1 of 4" {
		t.Errorf("goals reached %q", got)
	}
	if err := e.reg.For(1).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	cmp = reviewSection(t, e.get("/review/2026").Body.String(), "data-compare")
	mustNotContain(t, cmp, `data-goal="`+strconv.FormatInt(shows.ID, 10)+`"`)
	if got := dataText(t, cmp, "data-goals-reached"); got != "1 of 3" {
		t.Errorf("goals reached without tv %q", got)
	}
}
