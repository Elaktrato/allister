package web

import (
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
	mustContain(t, b, `id="result-book-books-42"`, `href="/book/books/42"`,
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
	mustContain(t, b, `id="result-book-books-42"`, `hx-swap-oob="true"`, "In your list", `href="/book/books/42"`)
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
