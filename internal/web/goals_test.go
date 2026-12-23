package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
)

// goalsEnv is the statistics fixture env (books with pages, tv with episodes,
// anime with time) on 15 June 2026.
func goalsEnv(t *testing.T) *fixtureEnv {
	t.Helper()
	e := newStatsEnv(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	e.now = &now
	return e
}

func (e *env) postGoal(form url.Values) *httptest.ResponseRecorder {
	return e.do("POST", "/goals", form, false)
}

// goalHTML returns the list element of the goal with the id.
func goalHTML(t *testing.T, body string, id int64) string {
	t.Helper()
	i := strings.Index(body, `data-goal="`+strconv.FormatInt(id, 10)+`"`)
	if i < 0 {
		t.Fatalf("no goal %d in %s", id, body)
	}
	start := strings.LastIndex(body[:i], "<li")
	end := strings.Index(body[i:], "</li>")
	return body[start : i+end+len("</li>")]
}

// goalProgress returns the progress text of a goal element.
func goalProgress(t *testing.T, li string) string {
	t.Helper()
	i := strings.Index(li, "data-progress>")
	if i < 0 {
		t.Fatalf("no progress in %s", li)
	}
	rest := li[i+len("data-progress>"):]
	return rest[:strings.Index(rest, "<")]
}

func (e *env) goalIDs(t *testing.T, year int) []int64 {
	t.Helper()
	gs, err := e.lib.Goals(context.Background(), year)
	if err != nil {
		t.Fatal(err)
	}
	var out []int64
	for _, g := range gs {
		out = append(out, g.ID)
	}
	return out
}

func TestGoalsPageCRUD(t *testing.T) {
	e := goalsEnv(t)
	rec := e.get("/goals")
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	b := rec.Body.String()
	mustContain(t, b, ">Goals 2026</h1>", `href="/goals?year=2025"`, `href="/goals?year=2027"`, `action="/goals"`, "No goals for 2026 yet.")

	rec = e.postGoal(url.Values{"year": {"2026"}, "what": {"finished:"}, "target": {"5"}, "label": {"Five things"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/goals?year=2026" {
		t.Fatalf("create: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	ids := e.goalIDs(t, 2026)
	if len(ids) != 1 {
		t.Fatalf("goals %v", ids)
	}
	li := goalHTML(t, e.get("/goals?year=2026").Body.String(), ids[0])
	mustContain(t, li, "Five things", "Everything", `data-reached="false"`)
	if p := goalProgress(t, li); p != "0 of 5" {
		t.Fatalf("progress %q", p)
	}

	// edit: the form is filled in, the post replaces the goal
	edit := e.get("/goals?year=2026&edit=" + strconv.FormatInt(ids[0], 10)).Body.String()
	mustContain(t, edit, `name="id" value="`+strconv.FormatInt(ids[0], 10)+`"`, `value="Five things"`, `value="finished:" selected`)
	rec = e.postGoal(url.Values{"id": {strconv.FormatInt(ids[0], 10)}, "year": {"2027"}, "what": {"units:book"}, "target": {"300"}, "label": {""}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/goals?year=2027" {
		t.Fatalf("edit: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	g, err := e.lib.Goal(context.Background(), ids[0])
	if err != nil || g.Year != 2027 || g.PluginID != "book" || g.Metric != library.GoalUnits || g.Target != 300 || g.Label != "" {
		t.Fatalf("edited %+v, %v", g, err)
	}
	li = goalHTML(t, e.get("/goals?year=2027").Body.String(), ids[0])
	mustContain(t, li, "300 Pages", "Books")

	rec = e.do("POST", "/goals/"+strconv.FormatInt(ids[0], 10)+"/delete", url.Values{}, false)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/goals?year=2027" {
		t.Fatalf("delete: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if ids := e.goalIDs(t, 2027); len(ids) != 0 {
		t.Fatalf("goal not deleted: %v", ids)
	}
}

// The Delete button asks before it deletes: htmx shows the question and
// follows HX-Redirect; without JavaScript the form still posts.
func TestGoalDeleteAsksFirst(t *testing.T) {
	e := goalsEnv(t)
	if rec := e.postGoal(url.Values{"year": {"2026"}, "what": {"finished:"}, "target": {"5"}, "label": {"Five things"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add: %d", rec.Code)
	}
	ids := e.goalIDs(t, 2026)
	if len(ids) != 1 {
		t.Fatalf("goals %v", ids)
	}
	del := "/goals/" + strconv.FormatInt(ids[0], 10) + "/delete"
	li := goalHTML(t, e.get("/goals?year=2026").Body.String(), ids[0])
	mustContain(t, li, `action="`+del+`"`, `hx-post="`+del+`"`, `hx-confirm="Delete the goal “Five things”?"`)
	rec := e.do("POST", del, url.Values{}, true)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Redirect") != "/goals?year=2026" {
		t.Fatalf("htmx delete: %d %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	if ids := e.goalIDs(t, 2026); len(ids) != 0 {
		t.Fatalf("goal not deleted: %v", ids)
	}
}

func TestGoalsPageRefusals(t *testing.T) {
	e := goalsEnv(t)
	for name, form := range map[string]url.Values{
		"target zero":          {"year": {"2026"}, "what": {"finished:"}, "target": {"0"}},
		"target not a number":  {"year": {"2026"}, "what": {"finished:"}, "target": {"1.5"}},
		"year not a number":    {"year": {"soon"}, "what": {"finished:"}, "target": {"1"}},
		"units for everything": {"year": {"2026"}, "what": {"units:"}, "target": {"1"}},
		"hours without time":   {"year": {"2026"}, "what": {"hours:book"}, "target": {"1"}},
		"unknown plugin":       {"year": {"2026"}, "what": {"finished:nope"}, "target": {"1"}},
		"malformed choice":     {"year": {"2026"}, "what": {"finished"}, "target": {"1"}},
		"label control":        {"year": {"2026"}, "what": {"finished:"}, "target": {"1"}, "label": {"a\x07"}},
	} {
		rec := e.postGoal(form)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: code %d", name, rec.Code)
			continue
		}
		mustContain(t, rec.Body.String(), `role="alert"`, `action="/goals"`)
	}
	if ids := e.goalIDs(t, 2026); len(ids) != 0 {
		t.Fatalf("refused goals stored: %v", ids)
	}
	for _, rec := range []*httptest.ResponseRecorder{
		e.get("/goals?edit=999"),
		e.do("POST", "/goals/999/delete", url.Values{}, false),
		e.do("POST", "/goals/x/delete", url.Values{}, false),
		e.postGoal(url.Values{"id": {"999"}, "year": {"2026"}, "what": {"finished:"}, "target": {"1"}}),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("unknown goal: code %d", rec.Code)
		}
	}
}

// TestGoalsPageChoices: the form offers only the metrics each scope allows.
func TestGoalsPageChoices(t *testing.T) {
	e := goalsEnv(t)
	b := e.get("/goals").Body.String()
	mustContain(t, b, `value="finished:"`, `value="hours:"`, `value="backlog:"`,
		`value="units:book"`, `value="hours:anime"`, `value="units:anime"`, `value="units:tv"`, `<optgroup label="Books">`)
	mustNotContain(t, b, `value="units:"`, `value="hours:book"`, `value="hours:tv"`)
}

func TestGoalProgressOnHomeAndStats(t *testing.T) {
	e := goalsEnv(t)
	ctx := context.Background()
	done := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	old := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	e.addFixture(t, "book", "book", statsBookItem("1", "One", 200), library.Entry{Status: library.Completed, FinishedOn: &done})
	e.addFixture(t, "book", "book", statsBookItem("2", "Two", 100), library.Entry{Status: library.Completed, FinishedOn: &done})
	e.addFixture(t, "book", "book", statsBookItem("3", "Three", 100), library.Entry{Status: library.Completed, FinishedOn: &old})
	e.addFixture(t, "tv", "show", statsShowItem("1", "Show", 10), library.Entry{Status: library.Completed, FinishedOn: &done})
	books, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalFinished, Target: 2, Label: "Two books"})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalUnits, Target: 1000})
	if err != nil {
		t.Fatal(err)
	}
	all, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, Metric: library.GoalFinished, Target: 10})
	if err != nil {
		t.Fatal(err)
	}
	last, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2025, Metric: library.GoalFinished, Target: 1})
	if err != nil {
		t.Fatal(err)
	}

	home := e.get("/").Body.String()
	mustContain(t, home, `id="home-goals"`, ">Goals 2026</h2>", `href="/goals"`)
	li := goalHTML(t, home, books.ID)
	mustContain(t, li, "Two books", `data-reached="true"`)
	if p := goalProgress(t, li); p != "2 of 2" {
		t.Fatalf("home books %q", p)
	}
	if p := goalProgress(t, goalHTML(t, home, pages.ID)); p != "300 of 1000" {
		t.Fatalf("home pages %q", p)
	}
	if p := goalProgress(t, goalHTML(t, home, all.ID)); p != "3 of 10" {
		t.Fatalf("home everything %q", p)
	}
	mustNotContain(t, home, `data-goal="`+strconv.FormatInt(last.ID, 10)+`"`)

	// the statistics page of the same year and plugin shows the same numbers
	st := e.get("/stats?media=book/book&period=year").Body.String()
	mustContain(t, st, ">Goals 2026</h2>", `href="/goals?year=2026"`)
	if got, want := goalProgress(t, goalHTML(t, st, books.ID)), statValue(t, st, "completed")+" of 2"; got != want {
		t.Fatalf("stats books goal %q, completed card %q", got, want)
	}
	if got, want := goalProgress(t, goalHTML(t, st, pages.ID)), statValue(t, st, "units")+" of 1000"; got != want {
		t.Fatalf("stats pages goal %q, units card %q", got, want)
	}
	mustNotContain(t, st, `data-goal="`+strconv.FormatInt(all.ID, 10)+`"`) // another scope
	all26 := e.get("/stats?period=custom&from=2026-01-01&to=2026-12-31").Body.String()
	if got, want := goalProgress(t, goalHTML(t, all26, all.ID)), statValue(t, all26, "completed")+" of 10"; got != want {
		t.Fatalf("stats everything goal %q, completed card %q", got, want)
	}
	// the selected year's goals; no year selected, no goals
	y25 := e.get("/stats?period=custom&from=2025-01-01&to=2025-12-31").Body.String()
	mustContain(t, y25, ">Goals 2025</h2>")
	if p := goalProgress(t, goalHTML(t, y25, last.ID)); p != "1 of 1" {
		t.Fatalf("2025 goal %q", p)
	}
	mustNotContain(t, e.get("/stats").Body.String(), "data-goal=")
	mustNotContain(t, e.get("/stats?period=custom&from=2026-01-01&to=2026-06-30").Body.String(), "data-goal=")
	mustContain(t, e.get("/stats").Body.String(), `href="/goals"`)
}

// TestHomeGoalsUseConfiguredZone: the home page's year is the current year in
// the configured time zone.
func TestHomeGoalsUseConfiguredZone(t *testing.T) {
	e := goalsEnv(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)
	e.now = &now
	if _, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2027, Metric: library.GoalFinished, Target: 1}); err != nil {
		t.Fatal(err)
	}
	mustNotContain(t, e.get("/").Body.String(), "home-goals")
	if err := e.set.SetTimeZone(ctx, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	mustContain(t, e.get("/").Body.String(), ">Goals 2027</h2>")
	mustContain(t, e.get("/goals").Body.String(), ">Goals 2027</h1>")
}

func TestGoalsHiddenForDisabledPluginOnPages(t *testing.T) {
	e := goalsEnv(t)
	ctx := context.Background()
	g, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "tv", Metric: library.GoalFinished, Target: 3, Label: "Shows"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.reg.For(1).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/goals", "/stats?period=year"} {
		mustNotContain(t, e.get(path).Body.String(), `data-goal="`+strconv.FormatInt(g.ID, 10)+`"`)
	}
	mustNotContain(t, e.get("/goals").Body.String(), `value="finished:tv"`)
	if err := e.reg.For(1).SetEnabled(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	mustContain(t, e.get("/goals").Body.String(), `data-goal="`+strconv.FormatInt(g.ID, 10)+`"`)
}

// TestGoalProgressText: hours read like the statistics page's time and
// units like its unit numbers, fractions included.
func TestGoalProgressText(t *testing.T) {
	for _, c := range []struct {
		metric string
		p      float64
		target int
		want   string
	}{
		{library.GoalFinished, 3, 10, "3 of 10"},
		{library.GoalBacklog, 0, 1, "0 of 1"},
		{library.GoalUnits, 12.75, 20, "12.75 of 20"},
		{library.GoalHours, 1.25, 2, "1h 15m of 2h"},
		{library.GoalHours, 0, 5, "0m of 5h"},
	} {
		if got := goalProgressText(library.Goal{Metric: c.metric, Target: c.target}, c.p); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.metric, c.p, got, c.want)
		}
	}
}

// TestHoursGoalMatchesStatsTime: an hours goal shows the statistics page's
// time card for the same year and plugin.
func TestHoursGoalMatchesStatsTime(t *testing.T) {
	e := goalsEnv(t)
	a := animeMedia("1", "Death Note")
	a.Duration = ip(24)
	e.addStatsAnime(t, a, listEntry{Status: library.Completed, Progress: 3, FinishedOn: day(2026, 3, 1)})
	g, err := e.lib.SaveGoal(context.Background(), library.Goal{Year: 2026, PluginID: "anime", Metric: library.GoalHours, Target: 2})
	if err != nil {
		t.Fatal(err)
	}
	st := e.get("/stats?media=anime/anime&period=year").Body.String()
	if got, want := goalProgress(t, goalHTML(t, st, g.ID)), statValue(t, st, "time")+" of 2h"; got != want || got != "1h 12m of 2h" {
		t.Fatalf("hours goal %q, time card %q", got, want)
	}
}

// TestGoalBacklogUsesItemCreation: an entry whose added time is later than its
// item's creation (entries older than the runs migration) counts from the
// item's creation, so a book created in 2025 and finished in 2026 is backlog.
func TestGoalBacklogUsesItemCreation(t *testing.T) {
	e := goalsEnv(t)
	done := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	id := e.addFixture(t, "book", "book", statsBookItem("1", "One", 200), library.Entry{Status: library.Completed, FinishedOn: &done})
	if _, err := e.d.Exec(`UPDATE entries SET added_at = '2026-03-01T10:00:00Z' WHERE item_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Exec(`UPDATE items SET created_at = '2025-05-01T08:00:00Z' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	g, err := e.lib.SaveGoal(context.Background(), library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalBacklog, Target: 3})
	if err != nil {
		t.Fatal(err)
	}
	if p := goalProgress(t, goalHTML(t, e.get("/goals?year=2026").Body.String(), g.ID)); p != "1 of 3" {
		t.Fatalf("backlog progress %q", p)
	}
}

// TestGoalTitle: a units goal uses the plugin's labels as they are, the
// singular one for a target of 1 when the plugin has one.
func TestGoalTitle(t *testing.T) {
	for _, c := range []struct {
		g         library.Goal
		unit, one string
		want      string
	}{
		{library.Goal{Metric: library.GoalUnits, Target: 300}, "Pages", "Page", "300 Pages"},
		{library.Goal{Metric: library.GoalUnits, Target: 1}, "Pages", "Page", "1 Page"},
		{library.Goal{Metric: library.GoalUnits, Target: 1}, "Seiten", "", "1 Seiten"},
		{library.Goal{Metric: library.GoalFinished, Target: 1}, "", "", "1 finished entry"},
		{library.Goal{Metric: library.GoalHours, Target: 2}, "", "", "2 hours"},
		{library.Goal{Metric: library.GoalUnits, Target: 1, Label: "Mine"}, "Pages", "Page", "Mine"},
	} {
		if got := goalTitle(c.g, c.unit, c.one); got != c.want {
			t.Errorf("%+v: %q, want %q", c.g, got, c.want)
		}
	}
}

// TestGoalEditKeepsUnavailableChoice: a stored goal whose scope no longer
// offers its metric is edited with that choice selected and marked, so the
// form does not silently switch to another; saving it unchanged is refused.
func TestGoalEditKeepsUnavailableChoice(t *testing.T) {
	e := goalsEnv(t)
	res, err := e.d.Exec(`INSERT INTO goals(year, plugin_id, metric, target, label, created_at) VALUES (2026, 'book', 'hours', 5, '', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	ids := strconv.FormatInt(id, 10)
	b := e.get("/goals?year=2026&edit=" + ids).Body.String()
	mustContain(t, b, `<option value="hours:book" selected>Hours (not available)</option>`)
	if n := strings.Count(b, " selected>"); n != 1 {
		t.Fatalf("%d selected options", n)
	}
	rec := e.postGoal(url.Values{"id": {ids}, "year": {"2026"}, "what": {"hours:book"}, "target": {"5"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unavailable choice saved: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), `<option value="hours:book" selected>Hours (not available)</option>`)
	// an offered choice saves
	rec = e.postGoal(url.Values{"id": {ids}, "year": {"2026"}, "what": {"finished:book"}, "target": {"5"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	// the new goal form offers no unavailable choice
	mustNotContain(t, e.get("/goals?year=2026").Body.String(), "(not available)")
}
