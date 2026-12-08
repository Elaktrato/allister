package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// attentionEnv has a book plugin whose kind declares a time field and units
// for the statistics, plus a year field, so every problem type can occur.
func attentionEnv(t *testing.T) *fixtureEnv {
	t.Helper()
	return newFixtureEnv(t, func(book, tv *plugintest.Plugin) {
		k := &book.M.Kinds[0]
		k.Fields = append(k.Fields,
			plugin.FieldDef{Key: "minutes", Label: "Reading time", Type: plugin.FieldNumber, Min: num(1), Editable: true, Unit: "min"},
			plugin.FieldDef{Key: "year", Label: "Year", Type: plugin.FieldNumber, Min: num(1000), Max: num(3000), Editable: true})
		k.Stats = &plugin.StatsDef{Time: &plugin.StatsTimeDef{Label: "Time", CompletedField: "minutes"},
			Units: &plugin.StatsUnitsDef{Key: "pages", LabelPlural: "Pages"}}
	})
}

// fullBook is a book with every checked field and a cover.
func fullBook(id, title string) plugin.ItemData {
	d := bookItem(id, title)
	d.CoverURL = "https://img.example/" + id + ".jpg"
	d.Fields["pages"] = plugin.FieldValue{Num: num(300)}
	d.Fields["minutes"] = plugin.FieldValue{Num: num(600)}
	d.Fields["year"] = plugin.FieldValue{Num: num(1990)}
	return d
}

func attentionPost(fe *fixtureEnv, id int64, typ string, v url.Values, htmx bool) (code int, body string) {
	v.Set("type", typ)
	rec := fe.do("POST", "/book/attention/"+idStr(id), v, htmx)
	return rec.Code, rec.Body.String()
}

func TestAttentionPageGroupsProblems(t *testing.T) {
	fe := attentionEnv(t)
	unrated := fe.addFixture(t, "book", "book", fullBook("a1", "Unrated One"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	short := fe.addFixture(t, "book", "book", fullBook("a2", "Short One"), library.Entry{Status: library.Completed, Rating: ip(7), Progress: map[string]float64{"pages": 120}})
	d := fullBook("a3", "Bare One")
	d.CoverURL = ""
	delete(d.Fields, "pages")
	delete(d.Fields, "year")
	bare := fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Completed, Rating: ip(6)})
	fe.addFixture(t, "book", "book", fullBook("a4", "Fine One"), library.Entry{Status: library.Active})

	rec := fe.get("/book/attention")
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d", rec.Code)
	}
	body := rec.Body.String()
	mustContain(t, body, "Needs attention", "Unrated One", "Short One", "Bare One",
		`id="attn-`+idStr(unrated)+`-rating"`, `id="attn-`+idStr(short)+`-progress"`,
		`id="attn-`+idStr(bare)+`-length"`, `id="attn-`+idStr(bare)+`-cover"`, `id="attn-`+idStr(bare)+`-year"`,
		`action="/book/attention/`+idStr(unrated)+`"`, `name="rating"`,
		"Set to 300 of 300", "Set total to 120", "Not read", "Read, but only page 120 of 300.",
		`name="field.pages"`, `name="field.year"`, "Upload a cover", `href="/book/books/a3/edit"`,
		"Fill from source", `id="attn-total"`, `id="attn-count-rating"`)
	mustNotContain(t, body, "Fine One")
	if got := strings.Count(body, `id="attn-`+idStr(bare)+`-length"`); got != 1 {
		t.Fatalf("length row listed %d times", got)
	}
}

func TestAttentionPageEmptyAndDisabled(t *testing.T) {
	fe := attentionEnv(t)
	fe.addFixture(t, "book", "book", fullBook("f1", "Fine"), library.Entry{Status: library.Active})
	mustContain(t, fe.get("/book/attention").Body.String(), "Nothing needs attention")
	if err := fe.srv.deps.Registry.For(1).SetEnabled(context.Background(), "book", false); err != nil {
		t.Fatal(err)
	}
	if c := fe.get("/book/attention").Code; c != http.StatusNotFound {
		t.Fatalf("disabled plugin: %d", c)
	}
	if c := fe.do("POST", "/book/attention/1", url.Values{"action": {"rate"}, "type": {"rating"}}, false).Code; c != http.StatusNotFound {
		t.Fatalf("disabled plugin post: %d", c)
	}
	if c := fe.get("/nosuch/attention").Code; c != http.StatusNotFound {
		t.Fatalf("unknown plugin: %d", c)
	}
}

func TestListHeaderCountOnlyWhenAboveZero(t *testing.T) {
	fe := attentionEnv(t)
	fe.addFixture(t, "book", "book", fullBook("h1", "Fine"), library.Entry{Status: library.Active})
	body := fe.get("/book").Body.String()
	mustNotContain(t, body, "Needs attention", "/book/attention")
	id := fe.addFixture(t, "book", "book", fullBook("h2", "Unrated"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	mustContain(t, fe.get("/book").Body.String(), `href="/book/attention"`, "Needs attention (1)")
	// another plugin's list does not count it
	mustNotContain(t, fe.get("/tv").Body.String(), "Needs attention")
	if code, _ := attentionPost(fe, id, "rating", url.Values{"action": {"rate"}, "rating": {"9"}}, false); code != http.StatusSeeOther {
		t.Fatalf("rate: %d", code)
	}
	mustNotContain(t, fe.get("/book").Body.String(), "Needs attention")
}

// snapshot is everything a fix may or may not change.
type snapshot struct {
	Item    library.Item
	Entry   library.Entry
	Runs    []library.Run
	UserTag []string
}

func takeSnapshot(t *testing.T, fe *fixtureEnv, id int64) snapshot {
	t.Helper()
	it, err := fe.lib.Item(context.Background(), id)
	if err != nil || it == nil {
		t.Fatal(it, err)
	}
	e, err := fe.lib.Entry(context.Background(), id)
	if err != nil || e == nil {
		t.Fatal(e, err)
	}
	runs, err := fe.lib.Runs(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// change times move with any write: they are not what a fix may not touch
	e.UpdatedAt = time.Time{}
	for i := range runs {
		runs[i].CreatedAt, runs[i].UpdatedAt = time.Time{}, time.Time{}
	}
	return snapshot{Item: *it, Entry: *e, Runs: runs}
}

func TestAttentionFixesChangeOnlyTheirField(t *testing.T) {
	type tc struct {
		name   string
		build  func(fe *fixtureEnv) int64
		typ    string
		form   url.Values
		change func(s *snapshot) // what the fix is allowed to change, applied to the "before" snapshot
	}
	tests := []tc{
		{"rate", func(fe *fixtureEnv) int64 {
			return fe.addFixture(t, "book", "book", fullBook("r1", "R"), library.Entry{Status: library.Completed, Review: "great", Notes: "n", Progress: map[string]float64{"pages": 300}})
		}, "rating", url.Values{"action": {"rate"}, "rating": {"8"}},
			func(s *snapshot) { s.Entry.Rating = ip(8); s.Runs[0].Rating = ip(8) }},
		{"progress_to_total", func(fe *fixtureEnv) int64 {
			return fe.addFixture(t, "book", "book", fullBook("p1", "P"), library.Entry{Status: library.Completed, Rating: ip(5), Review: "x", Notes: "n", Progress: map[string]float64{"pages": 100}})
		}, "progress", url.Values{"action": {"progress_to_total"}},
			func(s *snapshot) { s.Entry.Progress["pages"] = 300; s.Runs[0].Progress["pages"] = 300 }},
		{"total_to_progress", func(fe *fixtureEnv) int64 {
			return fe.addFixture(t, "book", "book", fullBook("p2", "P2"), library.Entry{Status: library.Completed, Rating: ip(5), Progress: map[string]float64{"pages": 100}})
		}, "progress", url.Values{"action": {"total_to_progress"}},
			func(s *snapshot) { s.Item.Fields["pages"] = plugin.FieldValue{Num: num(100)} }},
		{"not_completed", func(fe *fixtureEnv) int64 {
			fin := time.Date(2024, 3, 4, 0, 0, 0, 0, time.UTC)
			start := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
			return fe.addFixture(t, "book", "book", fullBook("p3", "P3"), library.Entry{Status: library.Completed, Rating: ip(5), Review: "r", StartedOn: &start, FinishedOn: &fin, Progress: map[string]float64{"pages": 100}})
		}, "progress", url.Values{"action": {"not_completed"}},
			func(s *snapshot) {
				s.Entry.Status = library.Active
				s.Runs[0].Status = library.Active
				s.Entry.Repeats = 0
				s.Entry.FinishedOn, s.Runs[0].FinishedOn = nil, nil
			}},
		{"fields", func(fe *fixtureEnv) int64 {
			d := fullBook("f1", "F")
			delete(d.Fields, "year")
			return fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active, Notes: "keep", Progress: map[string]float64{"pages": 4}})
		}, "year", url.Values{"action": {"fields"}, "field.year": {"1984"}, "field.author": {"Someone Else"}},
			func(s *snapshot) { s.Item.Fields["year"] = plugin.FieldValue{Num: num(1984)} }},
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			fe := attentionEnv(t)
			// a bystander keeps every group of the page non-empty, so the answer is a row swap
			by := fullBook("by", "Bystander")
			by.CoverURL = ""
			delete(by.Fields, "year")
			fe.addFixture(t, "book", "book", by, library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 100}})
			id := c.build(fe)
			before := takeSnapshot(t, fe, id)
			code, body := attentionPost(fe, id, c.typ, c.form, true)
			if code != http.StatusOK {
				t.Fatalf("code %d: %s", code, body)
			}
			mustNotContain(t, body, `id="attn-`+idStr(id)+`-`+c.typ+`"`) // resolved: the row is gone
			mustContain(t, body, `hx-swap-oob="true"`, `id="attn-total"`)
			want := takeSnapshot(t, fe, id)
			c.change(&before)
			if !reflect.DeepEqual(before, want) {
				t.Fatalf("a fix changed more than its field:\nwant %+v\ngot  %+v", before, want)
			}
			ev := manualEvents(t, fe, id)
			if ev == 0 && c.name != "total_to_progress" && c.name != "fields" {
				t.Fatal("the fix wrote no manual event")
			}
		})
	}
}

// manualEvents counts the entry events of the item with origin manual
// beyond its creation.
func manualEvents(t *testing.T, fe *fixtureEnv, id int64) int {
	t.Helper()
	var n int
	if err := fe.d.QueryRow(`SELECT COUNT(*) FROM entry_events WHERE item_id = ? AND origin = 'manual'`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAttentionUnresolvedRowStaysWithANote(t *testing.T) {
	fe := attentionEnv(t)
	id := fe.addFixture(t, "book", "book", fullBook("u1", "U"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	// a rating outside 0-10 is refused and nothing is written
	code, body := attentionPost(fe, id, "rating", url.Values{"action": {"rate"}, "rating": {"11"}}, true)
	if code != http.StatusOK {
		t.Fatalf("htmx code %d", code)
	}
	mustContain(t, body, `id="attn-`+idStr(id)+`-rating"`, `role="status"`, "Rating must be a whole number from 0 to 10")
	if e, _ := fe.lib.Entry(context.Background(), id); e.Rating != nil {
		t.Fatalf("rating written: %v", *e.Rating)
	}
	// without htmx the page answers with the note and an error status
	code, body = attentionPost(fe, id, "rating", url.Values{"action": {"rate"}}, false)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("plain code %d", code)
	}
	mustContain(t, body, "Needs attention", "Choose a rating")
	// an action that does not belong to the problem is refused
	if code, _ := attentionPost(fe, id, "rating", url.Values{"action": {"progress_to_total"}}, true); code != http.StatusBadRequest {
		t.Fatalf("foreign action: %d", code)
	}
	if code, _ := attentionPost(fe, id, "bogus", url.Values{"action": {"rate"}}, true); code != http.StatusNotFound && code != http.StatusBadRequest {
		t.Fatalf("bogus type: %d", code)
	}
	// an item of another plugin is not found under this plugin
	tvID := fe.addFixture(t, "tv", "show", tvShow("x1", "Show"), library.Entry{Status: library.Completed})
	if code, _ := attentionPost(fe, tvID, "rating", url.Values{"action": {"rate"}, "rating": {"5"}}, true); code != http.StatusNotFound {
		t.Fatalf("foreign item: %d", code)
	}
	// a stale form (the problem is already gone) writes nothing and removes the row
	fe.lib.UpdateRun(context.Background(), mustRun(t, fe, id), library.RunUpdate{Status: library.Completed, Rating: ip(3)})
	code, body = attentionPost(fe, id, "rating", url.Values{"action": {"rate"}, "rating": {"9"}}, true)
	if code != http.StatusOK || strings.Contains(body, "<li") {
		t.Fatalf("stale: %d %s", code, body)
	}
	if e, _ := fe.lib.Entry(context.Background(), id); *e.Rating != 3 {
		t.Fatalf("a stale form overwrote the rating: %d", *e.Rating)
	}
}

func mustRun(t *testing.T, fe *fixtureEnv, id int64) int64 {
	t.Helper()
	runs, err := fe.lib.Runs(context.Background(), id)
	if err != nil || len(runs) == 0 {
		t.Fatal(runs, err)
	}
	return runs[0].ID
}

func TestAttentionFieldsAreValidated(t *testing.T) {
	fe := attentionEnv(t)
	d := fullBook("v1", "V")
	delete(d.Fields, "year")
	id := fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active})
	for _, v := range []string{"abc", "5", ""} {
		code, body := attentionPost(fe, id, "year", url.Values{"action": {"fields"}, "field.year": {v}}, true)
		if code != http.StatusOK {
			t.Fatalf("%q: %d", v, code)
		}
		mustContain(t, body, `id="attn-`+idStr(id)+`-year"`, `role="status"`)
	}
	if it, _ := fe.lib.Item(context.Background(), id); hasYear(it) {
		t.Fatal("an invalid year was stored")
	}
}

func hasYear(it *library.Item) bool { _, ok := it.Fields["year"]; return ok }

func TestAttentionFillNotes(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		data     plugin.ItemData
		want     []string
		gone     bool
		fillMode string
	}{
		{name: "busy", err: plugin.ErrRateLimited, want: []string{"The source is busy, try again later"}},
		{name: "unavailable", err: plugin.ErrUnavailable, want: []string{"The source is busy, try again later"}},
		{name: "not configured", err: plugin.ErrNotConfigured, want: []string{"needs a valid", `href="/settings/plugins/book"`, "API keys"}},
		{name: "nothing new", data: func() plugin.ItemData {
			d := fullBook("n1", "N")
			delete(d.Fields, "year")
			return d
		}(), want: []string{"The source has nothing to add"}},
		{name: "fills the gap", data: func() plugin.ItemData {
			d := fullBook("n1", "N")
			d.Fields["year"] = plugin.FieldValue{Num: num(1999)}
			return d
		}(), gone: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fe := attentionEnv(t)
			d := fullBook("n1", "N")
			delete(d.Fields, "year")
			id := fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active})
			fe.book.Err, fe.book.Data = c.err, c.data
			code, body := attentionPost(fe, id, "year", url.Values{"action": {"fill"}}, true)
			if code != http.StatusOK {
				t.Fatalf("code %d: %s", code, body)
			}
			if c.gone {
				mustNotContain(t, body, `id="attn-`+idStr(id)+`-year"`)
				it, _ := fe.lib.Item(context.Background(), id)
				if v := it.Fields["year"]; v.Num == nil || *v.Num != 1999 {
					t.Fatalf("year = %+v", v)
				}
				return
			}
			mustContain(t, body, append([]string{`id="attn-` + idStr(id) + `-year"`}, c.want...)...)
		})
	}
}

func TestAttentionFillIsOfferedForSourcedItemsOnly(t *testing.T) {
	fe := attentionEnv(t)
	d := fullBook("m1", "Manual")
	d.Source = "manual"
	d.CoverURL = ""
	fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active})
	body := fe.get("/book/attention").Body.String()
	mustContain(t, body, "Manual", "Upload a cover")
	mustNotContain(t, body, "Fill from source")
}

func TestAttentionErrorsAreNotLeaked(t *testing.T) {
	fe := attentionEnv(t)
	d := fullBook("e1", "E")
	delete(d.Fields, "year")
	id := fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active})
	fe.book.Err = errors.New("secret internal detail")
	_, body := attentionPost(fe, id, "year", url.Values{"action": {"fill"}}, true)
	mustNotContain(t, body, "secret internal detail")
}

func TestAttentionLengthWithoutInputsLinksToEdit(t *testing.T) {
	// the time field is not editable by hand: the row has no inputs
	fe := newFixtureEnv(t, func(book, tv *plugintest.Plugin) {
		k := &book.M.Kinds[0]
		k.Fields = append(k.Fields, plugin.FieldDef{Key: "minutes", Label: "Reading time", Type: plugin.FieldNumber, Min: num(1)})
		k.Stats = &plugin.StatsDef{Time: &plugin.StatsTimeDef{Label: "Time", CompletedField: "minutes"}}
	})
	d := fullBook("l1", "Manual Length")
	d.Source = "manual"
	delete(d.Fields, "minutes")
	delete(d.Fields, "year")
	d.CoverURL = ""
	// completed, time unknown, and the only candidate field is not editable
	fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Completed, Rating: ip(5), Progress: map[string]float64{"pages": 300}})
	body := fe.get("/book/attention").Body.String()
	mustContain(t, body, `id="attn-1-length"`, "Edit details")
}

func TestAttentionDoesNotFlagActiveEntriesWithoutATotal(t *testing.T) {
	fe := attentionEnv(t)
	d := fullBook("t1", "Ongoing")
	delete(d.Fields, "pages")
	fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Active})
	mustContain(t, fe.get("/book/attention").Body.String(), "Nothing needs attention")
}

// dismissFixture has one completed, unrated book with a cover and everything
// else filled in (a single problem: rating) and one with two problems.
func dismissFixture(t *testing.T) (fe *fixtureEnv, one, two int64) {
	t.Helper()
	fe = attentionEnv(t)
	one = fe.addFixture(t, "book", "book", fullBook("d1", "Unrated One"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	d := fullBook("d2", "Two Problems")
	d.CoverURL = ""
	two = fe.addFixture(t, "book", "book", d, library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	return fe, one, two
}

func TestAttentionItsFineHidesTheRowAndUpdatesTheCounts(t *testing.T) {
	fe, one, two := dismissFixture(t)
	body := fe.get("/book/attention").Body.String()
	mustContain(t, body, "It's fine", `value="dismiss"`, "Show hidden", `href="/book/attention?hidden=1"`,
		`id="attn-`+idStr(one)+`-rating"`, `id="attn-`+idStr(two)+`-rating"`, `id="attn-`+idStr(two)+`-cover"`)

	code, out := attentionPost(fe, one, "rating", url.Values{"action": {"dismiss"}}, true)
	if code != http.StatusOK {
		t.Fatalf("htmx dismiss: %d", code)
	}
	mustNotContain(t, out, `id="attn-`+idStr(one)+`-rating"`)
	mustContain(t, out, `<span id="attn-total" hx-swap-oob="true">2</span>`, `id="attn-count-rating" hx-swap-oob="true">1<`)

	body = fe.get("/book/attention").Body.String()
	mustNotContain(t, body, `id="attn-`+idStr(one)+`-rating"`, "Unrated One")
	mustContain(t, body, `id="attn-`+idStr(two)+`-rating"`, `id="attn-`+idStr(two)+`-cover"`)
	// the header count leaves it out
	mustContain(t, fe.get("/book").Body.String(), "Needs attention (2)")

	// dismissing one type keeps the other types of the same item
	if code, _ = attentionPost(fe, two, "cover", url.Values{"action": {"dismiss"}}, true); code != http.StatusOK {
		t.Fatalf("dismiss cover: %d", code)
	}
	body = fe.get("/book/attention").Body.String()
	mustContain(t, body, `id="attn-`+idStr(two)+`-rating"`)
	mustNotContain(t, body, `id="attn-`+idStr(two)+`-cover"`)
	mustContain(t, fe.get("/book").Body.String(), "Needs attention (1)")

	// without htmx: redirect back to the page
	rec := fe.do("POST", "/book/attention/"+idStr(two), url.Values{"type": {"rating"}, "action": {"dismiss"}}, false)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/book/attention" {
		t.Fatalf("plain dismiss: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	mustContain(t, fe.get("/book/attention").Body.String(), "Nothing needs attention")
	mustNotContain(t, fe.get("/book").Body.String(), "Needs attention")
}

func TestAttentionShowHiddenAndShowAgain(t *testing.T) {
	fe, one, _ := dismissFixture(t)
	if code, _ := attentionPost(fe, one, "rating", url.Values{"action": {"dismiss"}}, true); code != http.StatusOK {
		t.Fatalf("dismiss: %d", code)
	}
	rec := fe.get("/book/attention?hidden=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("hidden page: %d", rec.Code)
	}
	body := rec.Body.String()
	mustContain(t, body, "Unrated One", `id="attn-`+idStr(one)+`-rating"`, "Show again", `value="undismiss"`, `href="/book/attention"`)
	mustNotContain(t, body, "Two Problems", "It's fine", "Fill from source")

	// Show again from the hidden page: the row goes, no visible-page counts are swapped in
	code, out := attentionPost(fe, one, "rating", url.Values{"action": {"undismiss"}, "hidden": {"1"}}, true)
	if code != http.StatusOK {
		t.Fatalf("undismiss: %d", code)
	}
	mustNotContain(t, out, `id="attn-`+idStr(one)+`-rating"`, "hx-swap-oob")
	body = fe.get("/book/attention").Body.String()
	mustContain(t, body, "Unrated One", `id="attn-`+idStr(one)+`-rating"`)
	mustContain(t, fe.get("/book").Body.String(), "Needs attention (3)")
	mustContain(t, fe.get("/book/attention?hidden=1").Body.String(), "Nothing is hidden")

	// without htmx the redirect keeps the view
	attentionPost(fe, one, "rating", url.Values{"action": {"dismiss"}}, true)
	rec = fe.do("POST", "/book/attention/"+idStr(one), url.Values{"type": {"rating"}, "action": {"undismiss"}, "hidden": {"1"}}, false)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/book/attention?hidden=1" {
		t.Fatalf("plain undismiss: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestAttentionDismissIsPluginScopedAndValidated(t *testing.T) {
	fe, one, _ := dismissFixture(t)
	tvID := fe.addFixture(t, "tv", "show", tvShow("t1", "A Show"), library.Entry{Status: library.Completed})
	rec := fe.do("POST", "/book/attention/"+idStr(tvID), url.Values{"type": {"rating"}, "action": {"dismiss"}}, true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("foreign item: %d", rec.Code)
	}
	if code, _ := attentionPost(fe, one, "colour", url.Values{"action": {"dismiss"}}, true); code != http.StatusNotFound {
		t.Fatalf("unknown type: %d", code)
	}
	// a dismissal of a problem that is not there writes nothing
	if code, _ := attentionPost(fe, one, "cover", url.Values{"action": {"dismiss"}}, true); code != http.StatusOK {
		t.Fatalf("stale dismiss: %d", code)
	}
	if hidden, err := fe.lib.AttentionHidden(context.Background(), "book", "en"); err != nil || len(hidden) != 0 {
		t.Fatalf("stale dismissal stored: %+v, %v", hidden, err)
	}
}

// rawAttentionPost is attentionPost with the response headers.
func rawAttentionPost(fe *fixtureEnv, id int64, typ string, v url.Values) (code int, body string, h http.Header) {
	v.Set("type", typ)
	rec := fe.do("POST", "/book/attention/"+idStr(id), v, true)
	return rec.Code, rec.Body.String(), rec.Header()
}

func TestAttentionRefreshesWhenTheAnswerWouldLeaveThePageInconsistent(t *testing.T) {
	// the last row of a group: the group would be left empty
	fe, one, two := dismissFixture(t)
	code, body, h := rawAttentionPost(fe, two, "cover", url.Values{"action": {"dismiss"}})
	if code != http.StatusOK || h.Get("HX-Refresh") != "true" || strings.Contains(body, "<li") {
		t.Fatalf("last row of a group dismissed: %d refresh=%q %s", code, h.Get("HX-Refresh"), body)
	}
	// a row of a group that keeps others: the row swap with counts
	code, body, h = rawAttentionPost(fe, one, "rating", url.Values{"action": {"dismiss"}})
	if code != http.StatusOK || h.Get("HX-Refresh") != "" {
		t.Fatalf("not the last row: %d refresh=%q", code, h.Get("HX-Refresh"))
	}
	mustContain(t, body, `id="attn-total" hx-swap-oob="true"`)

	// the last problem of the page: the empty state needs a reload (a fix as well)
	fe = attentionEnv(t)
	id := fe.addFixture(t, "book", "book", fullBook("z1", "Z"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	code, _, h = rawAttentionPost(fe, id, "rating", url.Values{"action": {"rate"}, "rating": {"8"}})
	if code != http.StatusOK || h.Get("HX-Refresh") != "true" {
		t.Fatalf("last problem fixed: %d refresh=%q", code, h.Get("HX-Refresh"))
	}
	// a still-unresolved answer (a refusal) is a row with a note, no reload
	fe = attentionEnv(t)
	id = fe.addFixture(t, "book", "book", fullBook("z2", "Z2"), library.Entry{Status: library.Completed, Progress: map[string]float64{"pages": 300}})
	code, body, h = rawAttentionPost(fe, id, "rating", url.Values{"action": {"rate"}, "rating": {"11"}})
	if code != http.StatusOK || h.Get("HX-Refresh") != "" {
		t.Fatalf("refusal: %d refresh=%q", code, h.Get("HX-Refresh"))
	}
	mustContain(t, body, `role="status"`)
}

func TestAttentionStale(t *testing.T) {
	c := func(total int, by map[string]int) attentionCounts { return attentionCounts{Total: total, ByTyp: by} }
	pre := c(3, map[string]int{"rating": 2, "cover": 1})
	for _, tc := range []struct {
		name string
		pre  *attentionCounts
		post attentionCounts
		want bool
	}{
		{"same groups", &pre, c(2, map[string]int{"rating": 1, "cover": 1}), false},
		{"a group empties", &pre, c(2, map[string]int{"rating": 2}), true},
		{"a type without a group appears", &pre, c(4, map[string]int{"rating": 2, "cover": 1, "year": 1}), true},
		{"the page empties", &pre, c(0, nil), true},
		{"nothing to compare", nil, c(0, nil), false},
	} {
		if got := attentionStale(tc.pre, tc.post); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
