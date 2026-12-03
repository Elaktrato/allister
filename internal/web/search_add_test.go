package web

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/allister/allister/internal/plugin"
)

func searchAddEnv(t *testing.T) *addEnv {
	t.Helper()
	e := newAddEnv(t)
	e.book.Summaries = []plugin.ItemSummary{bookSummary("42", "A Wizard of Earthsea"), bookSummary("43", "The Tombs of Atuan")}
	return e
}

func TestSearchAddOpensDialog(t *testing.T) {
	e := searchAddEnv(t)
	b := e.get("/book/search?q=wizard").Body.String()
	mustContain(t, b, `id="`+resultDomID("book", "books", "42")+`"`, `href="/book/books/42"`,
		`hx-get="/book/books/42/add?from=search"`, `hx-target="#dialog-slot"`, `id="dialog-slot"`, "data-swap-statuses")
	// the dialog posts back with from=search and its Cancel only closes it
	rec := e.do("GET", "/book/books/42/add?from=search", nil, true)
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), `hx-post="/book/books/42/add?from=search"`, `data-dialog-close`, `name="status"`)
	// without htmx the link is the item page
	full := e.get("/book/books/42/add?from=search")
	mustContain(t, full.Body.String(), "<html", `name="status"`)
}

func TestSearchAddSuccessStaysOnSearch(t *testing.T) {
	e := searchAddEnv(t)
	rec := e.do("POST", "/book/books/42/add?from=search", url.Values{"status": {"planned"}}, true)
	if rec.Code != 200 || rec.Header().Get("HX-Redirect") != "" {
		t.Fatalf("got %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	b := rec.Body.String()
	mustContain(t, b, `id="`+resultDomID("book", "books", "42")+`"`, `hx-swap-oob="true"`, "In your list", `href="/book/books/42"`)
	mustNotContain(t, b, "data-dialog", "<form")
	if en := e.savedEntry(t, "book", "books", "42"); en == nil {
		t.Fatal("not saved")
	}
	// the next search shows it as in the list already
	again := e.get("/book/search?q=wizard").Body.String()
	mustContain(t, again, "In your list")
	if n := strings.Count(again, "/add?from=search"); n != 1 {
		t.Fatalf("%d add links, want 1 (the other result)", n)
	}
	// without from=search an htmx add still redirects
	rec = e.do("POST", "/tv/tvdata/5/add", url.Values{"status": {"planned"}}, true)
	if rec.Code != 204 || rec.Header().Get("HX-Redirect") != "/tv" {
		t.Fatalf("got %d %v", rec.Code, rec.Header())
	}
	// and a plain post from the search link redirects too
	if rec := e.do("POST", "/movie/moviedata/1/add?from=search", url.Values{"status": {"planned"}}, false); rec.Code != 303 {
		t.Fatalf("plain post: %d", rec.Code)
	}
}

func TestSearchAddErrorStaysInDialog(t *testing.T) {
	e := searchAddEnv(t)
	rec := e.do("POST", "/book/books/42/add?from=search", url.Values{"status": {"planned"}, "rating": {"11"}}, true)
	if rec.Code != 422 {
		t.Fatalf("got %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Rating must be", `hx-post="/book/books/42/add?from=search"`)
	mustNotContain(t, rec.Body.String(), "hx-swap-oob")
	e.assertNothingSavedFor(t, "book", "books", "42")
}

func TestSearchAddTwiceRefused(t *testing.T) {
	e := searchAddEnv(t)
	f := url.Values{"status": {"planned"}}
	if rec := e.do("POST", "/book/books/42/add?from=search", f, true); rec.Code != 200 {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := e.do("POST", "/book/books/42/add?from=search", f, true)
	if rec.Code != 409 {
		t.Fatalf("second: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "already in your list", `hx-post="/book/books/42/add?from=search"`)
	if n := len(e.savedItems(t, "book", "books", "42")); n != 1 {
		t.Fatalf("%d items", n)
	}
}

func TestSearchPlainLinkKeepsItemPage(t *testing.T) {
	e := searchAddEnv(t)
	// a search that carries a series or list keeps the old flow (no dialog)
	b := e.get("/book/search?q=wizard&list=1").Body.String()
	mustContain(t, b, `href="/book/books/42?list=1"`)
	mustNotContain(t, b, "from=search")
}

// A 409 "already in your list" from the search dialog also marks the result's
// button, out of band; a dialog that did not come from the search does not.
func TestSearchAddConflictMarksTheResult(t *testing.T) {
	e := searchAddEnv(t)
	f := url.Values{"status": {"planned"}}
	if rec := e.do("POST", "/book/books/42/add?from=search", f, true); rec.Code != 200 {
		t.Fatalf("first: %d", rec.Code)
	}
	want := []string{`id="` + resultDomID("book", "books", "42") + `"`, `hx-swap-oob="true"`, "In your list", `href="/book/books/42"`}
	rec := e.do("POST", "/book/books/42/add?from=search", f, true)
	if rec.Code != 409 {
		t.Fatalf("post: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), want...)
	// the dialog opened for an item that is listed already
	rec = e.do("GET", "/book/books/42/add?from=search", nil, true)
	if rec.Code != 409 {
		t.Fatalf("get: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), want...)
	// not from the search: no out-of-band swap
	rec = e.do("POST", "/book/books/42/add", f, true)
	if rec.Code != 409 {
		t.Fatalf("plain: %d", rec.Code)
	}
	mustNotContain(t, rec.Body.String(), "hx-swap-oob")
}

// A failed "already listed" lookup does not fail the search: the results show
// as not in the list.
func TestSearchSurvivesAFailingListedLookup(t *testing.T) {
	e := searchAddEnv(t)
	e.srv.listedLookup = func(context.Context, int64, string, string, string, []string) (map[string]bool, error) {
		return nil, errors.New("database is locked")
	}
	rec := e.get("/book/search?q=wizard")
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	b := rec.Body.String()
	mustContain(t, b, "A Wizard of Earthsea", `hx-get="/book/books/42/add?from=search"`)
	mustNotContain(t, b, "Search is unavailable", "In your list")
}

func TestResultDomIDIsCollisionFree(t *testing.T) {
	a, b := resultDomID("book", "books", "a.b"), resultDomID("book", "books", "a_b")
	if a == b {
		t.Fatalf("both %q", a)
	}
	if !strings.HasPrefix(a, "result-book-books-a_b-") || !strings.HasPrefix(b, "result-book-books-a_b-") {
		t.Fatalf("not readable: %q %q", a, b)
	}
	// the parts do not bleed into each other either
	if resultDomID("book", "a-b", "c") == resultDomID("book", "a", "b-c") {
		t.Fatal("part boundaries collide")
	}
	if id := resultDomID("book", "books", "42"); id != "result-book-books-42-"+id[len(id)-8:] || len(id[len(id)-8:]) != 8 {
		t.Fatalf("shape: %q", id)
	}
}
