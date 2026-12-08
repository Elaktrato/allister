package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// profileStatuses are the status values a profile list is opened with in
// the tests: none, then every status tab.
var profileStatuses = []string{"", "active", "completed", "planned", "paused", "dropped"}

// profileListPages are the read-only list pages of the profile seed: per
// base (the link, and user 2 on /u/ with the accounts switch on), per
// plugin, status and view.
func profileListPages(tok string, c2 *http.Cookie) map[string]*http.Cookie {
	out := map[string]*http.Cookie{}
	for base, c := range map[string]*http.Cookie{"/p/" + tok: nil, "/u/Owner": c2} {
		for _, p := range []string{"book", "tv"} {
			for _, st := range profileStatuses {
				for _, view := range []string{"cards", "table"} {
					q := url.Values{"view": {view}}
					if st != "" {
						q.Set("status", st)
					}
					out[base+"/"+p+"?"+q.Encode()] = c
				}
			}
		}
	}
	return out
}

func TestProfileListShowsOnlyVisibleFields(t *testing.T) {
	e, _, c2 := profileEnv(t)
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	for target, c := range profileListPages(tok, c2) {
		rec := e.as(c, "GET", target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body.String())
		}
		if strings.HasPrefix(target, "/p/") {
			checkLinkHeaders(t, target, rec)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), privateMark) {
			t.Errorf("%s shows a hidden field", target)
		}
		b := mainOf(t, rec.Body.String())
		mustNotContain(t, b, "Ursula", "partially synced", "unmatched")
		u, _ := url.Parse(target)
		st := u.Query().Get("status")
		book := strings.Contains(u.Path, "/book")
		switch {
		case book && (st == "" || st == "completed"):
			mustContain(t, b, "U1Visible Book")
			if u.Query().Get("view") == "table" {
				mustContain(t, b, `<time datetime="2026-01-01">`, `<time datetime="2026-01-02">`, `data-score="8"`, ">Started<", ">Finished<")
			}
		case !book && (st == "" || st == "active"):
			mustContain(t, b, "U1Visible Show")
		default:
			mustNotContain(t, b, "U1Visible")
		}
	}
}

// profileHrefs are the href and action values (unescaped) inside <main>.
func profileHrefs(b string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?:href|action)="([^"]*)"`).FindAllStringSubmatch(b, -1) {
		out = append(out, strings.ReplaceAll(m[1], "&amp;", "&"))
	}
	return out
}

func TestProfilePagesHaveNoControls(t *testing.T) {
	e, c1, c2 := profileEnv(t)
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	pages := profileListPages(tok, c2)
	pages["/p/"+tok] = nil
	pages["/u/Owner"] = c2
	pages["/u/Owner/book?view=table"] = c1 // the owner's preview
	pages["/u/Owner/tv"] = c1
	pages["/u/Owner#own"] = c1
	for target, c := range pages {
		rec := e.as(c, "GET", strings.TrimSuffix(target, "#own"), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", target, rec.Code)
		}
		b := mainOf(t, rec.Body.String())
		for _, bad := range []string{"hx-", `method="post"`, `name="ids"`, "dialog-slot", "data-bulk", "<dialog", "<button type=\"button\""} {
			if strings.Contains(b, bad) {
				t.Errorf("%s has %q", target, bad)
			}
		}
		for _, h := range profileHrefs(b) {
			if h == "/settings/profile" && c == c1 {
				continue
			}
			for _, p := range []string{"/list/", "/lists", "/series/", "/people/", "/book", "/tv", "/settings", "/covers/", "/stats", "/calendar"} {
				if strings.HasPrefix(h, p) {
					t.Errorf("%s links %s", target, h)
				}
			}
		}
		forms := strings.Count(b, "<form")
		isList := strings.Count(target, "/") > 2 && !strings.HasSuffix(target, "#own")
		switch {
		case !isList && forms != 0:
			t.Errorf("%s: %d forms on the overview", target, forms)
		case isList && forms > 1:
			t.Errorf("%s: %d forms", target, forms)
		case isList && forms == 1 && !strings.Contains(b, `<form method="get"`):
			t.Errorf("%s: the form is not the GET filter form", target)
		}
	}
}

// profileTitles are the row titles of a list page in order (the owner's
// list and a profile list alike).
func profileTitles(b string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`class="font-medium text-indigo-300[^"]*">([^<]+)<`).FindAllStringSubmatch(b, -1) {
		out = append(out, m[1])
	}
	return out
}

// seedProfileMore adds user 1's further books for the filter tests.
func seedProfileMore(t *testing.T, e *env) {
	t.Helper()
	e.addFixture(t, "book", "book", bookItem("v3", "U1Another Book"), library.Entry{Status: library.Planned, Rating: ip(3)})
	e.addFixture(t, "book", "book", bookItem("v4", "U1Zero Book"), library.Entry{Status: library.Dropped, Rating: ip(0)})
	e.addFixture(t, "book", "book", bookItem("v5", "U1Plain Book"), library.Entry{Status: library.Paused})
}

func TestProfileListFilters(t *testing.T) {
	ctx := context.Background()
	e, c1, c2 := profileEnv(t)
	seedProfileMore(t, e)
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	get := func(c *http.Cookie, target string) string {
		t.Helper()
		rec := e.as(c, "GET", target, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", target, rec.Code, rec.Body.String())
		}
		return mainOf(t, rec.Body.String())
	}
	for _, base := range []string{"/p/" + tok, "/u/Owner"} {
		c := c2
		if strings.HasPrefix(base, "/p/") {
			c = nil
		}
		// the visible filters narrow and sort exactly like the owner's own list
		for _, q := range []string{"q=Visible", "q=Book&sort=title&dir=asc", "progress=not_started", "progress=finished",
			"rmin=8", "rmax=3", "unrated=1", "zero=1", "sort=rating", "sort=title", "sort=title&dir=desc", "sort=progress", "dir=asc"} {
			want := profileTitles(get(c1, "/book?view=table&status=all&"+q))
			b := get(c, base+"/book?view=table&"+q)
			if got := profileTitles(b); !slices.Equal(got, want) {
				t.Errorf("%s ?%s: rows %v, want %v", base, q, got, want)
			}
			mustNotContain(t, b, "Ignored unknown or invalid parameters")
		}
		if got := profileTitles(get(c, base+"/book?view=table&q=Visible")); !slices.Equal(got, []string{"U1Visible Book"}) {
			t.Errorf("%s q=Visible: %v", base, got)
		}
		if got := profileTitles(get(c, base+"/book?view=table&sort=title&dir=asc")); !slices.Equal(got,
			[]string{"U1Another Book", "U1Plain Book", "U1Visible Book", "U1Zero Book"}) {
			t.Errorf("%s by title: %v", base, got)
		}
		b := get(c, base+"/book?status=completed")
		mustContain(t, b, `href="`+base+`/book?status=completed" aria-current="true"`)
		mustContain(t, get(c, base+"/book?q=Nomatch"), "No books match these filters.")

		// everything else is ignored, named, and never carried on
		dropped := url.Values{"genre": {"Fantasy"}, "ut": {"u1private-tag"}, "list": {"1"}, "unmatched": {"1"}, "partial": {"1"},
			"tab": {"series"}, "f.author": {"x"}, "len": {"pages"}, "genre_mode": {"all"}, "f.author.from": {"a"}}
		byTitle := []string{"U1Another Book", "U1Plain Book", "U1Visible Book", "U1Zero Book"}
		for key, vals := range dropped {
			b := get(c, base+"/book?view=table&sort=title&"+url.Values{key: vals}.Encode())
			if got := profileTitles(b); !slices.Equal(got, byTitle) {
				t.Errorf("%s with %s: rows %v", base, key, got)
			}
			mustContain(t, b, "<code>"+key+"</code>")
		}
		b = get(c, base+"/book?view=table&sort=title&"+dropped.Encode())
		if got := profileTitles(b); !slices.Equal(got, byTitle) {
			t.Errorf("%s with every dropped parameter: rows %v", base, got)
		}
		for key := range dropped {
			if strings.Contains(b, `name="`+key+`"`) {
				t.Errorf("%s: the form keeps %s", base, key)
			}
		}
		for _, h := range profileHrefs(b) {
			u, err := url.Parse(h)
			if err != nil {
				t.Fatal(err)
			}
			for key := range u.Query() {
				if dropped.Has(key) {
					t.Errorf("%s: link %s keeps %s", base, h, key)
				}
			}
		}
		mustContain(t, b, "sort=title") // the visible state is kept
		// a field sort is not a visible field
		b = get(c, base+"/tv?sort=year&dir=asc")
		mustContain(t, b, "<code>sort</code>", "<code>dir</code>", "U1Visible Show")
		if strings.Contains(b, "year") {
			t.Errorf("%s: the year sort is offered", base)
		}
		// an unknown kind: the first kind, named
		b = get(c, base+"/book?kind=unknown")
		mustContain(t, b, "<code>kind</code>", "U1Visible Book")
	}

	// an unknown plugin, a plugin the owner switched off, and a core route
	// name answer the 404 of an unknown profile
	goneLink, unknownUser := e.as(nil, "GET", "/p/x", nil), e.as(c2, "GET", "/u/Nobody", nil)
	if err := e.reg.For(auth.OwnerID).SetEnabled(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"tv", "nope", "covers", "anime%2Fx"} {
		sameAnswer(t, "/p/ "+p, e.as(nil, "GET", "/p/"+tok+"/"+p, nil), goneLink)
		sameAnswer(t, "/u/ "+p, e.as(c2, "GET", "/u/Owner/"+p, nil), unknownUser)
	}
	// /u/ follows the overview's access rules
	sameAnswer(t, "/u/ unknown user's list", e.as(c2, "GET", "/u/Nobody/book", nil), unknownUser)
	e.profileAccounts(t, auth.OwnerID, false)
	sameAnswer(t, "/u/ private list", e.as(c2, "GET", "/u/Owner/book", nil), unknownUser)
	if rec := e.as(c1, "GET", "/u/Owner/book", nil); rec.Code != http.StatusOK {
		t.Errorf("the owner's preview: %d", rec.Code)
	}
	if rec := e.as(nil, "GET", "/u/Owner/book", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("anonymous on /u/: %d", rec.Code)
	}
	old := tok
	e.profileLink(t, auth.OwnerID)
	sameAnswer(t, "/p/ old token", e.as(nil, "GET", "/p/"+old+"/book", nil), goneLink)
}

func TestProfileListLinksStayOnTheProfile(t *testing.T) {
	e, c1, _ := profileEnv(t)
	tok := e.profileLink(t, auth.OwnerID)
	for _, target := range []string{"/p/" + tok + "/book", "/p/" + tok + "/book?view=table&status=completed&sort=title", "/u/Owner/book", "/u/Owner/tv?view=table"} {
		c := c1
		base := "/u/Owner"
		if strings.HasPrefix(target, "/p/") {
			c, base = nil, "/p/"+tok
		}
		b := mainOf(t, e.as(c, "GET", target, nil).Body.String())
		hrefs := profileHrefs(b)
		if len(hrefs) < 8 {
			t.Fatalf("%s: only %v", target, hrefs)
		}
		for _, h := range hrefs {
			if !strings.HasPrefix(h, base+"/") && h != base && !strings.HasPrefix(h, "https://") && (h != "/settings/profile" || c != c1) {
				t.Errorf("%s links %s", target, h)
			}
		}
		mustContain(t, b, `href="`+base+`"`) // back to the overview
	}
}

func TestProfileListPaging(t *testing.T) {
	e := newFixtureEnv(t).env
	for i := range 105 {
		e.addFixture(t, "tv", "show", tvShow("s"+idStr(int64(i)), "Show "+idStr(int64(i))), library.Entry{Status: library.Active})
	}
	tok := e.profileLink(t, auth.OwnerID)
	base := "/p/" + tok + "/tv"
	b := mainOf(t, e.serve(htmlReq(base)).Body.String())
	if n := strings.Count(b, "data-card "); n != 100 {
		t.Errorf("page 1: %d cards", n)
	}
	mustContain(t, b, `href="`+base+`?page=2" class="text-indigo-300 hover:underline">Next</a>`, "Showing 1–100 of 105")
	mustNotContain(t, b, ">Previous<", "Load more")
	b = mainOf(t, e.serve(htmlReq(base+"?page=2&view=table")).Body.String())
	if n := strings.Count(b, "data-row "); n != 5 {
		t.Errorf("page 2: %d rows", n)
	}
	mustContain(t, b, `href="`+base+`?view=table" class="text-indigo-300 hover:underline">Previous</a>`, "Showing 101–105 of 105")
	mustNotContain(t, b, ">Next<")
	mustContain(t, mainOf(t, e.serve(htmlReq(base+"?page=999")).Body.String()), "Showing 101–105 of 105")
}

// TestProfileListPageClamps: a negative, non-numeric, overflowing or empty
// page on a profile list answers 200 with page 1 (or the last page), on /p/
// and on /u/, cards and table.
func TestProfileListPageClamps(t *testing.T) {
	e, _, c2 := profileEnv(t)
	for i := range 105 {
		e.addFixture(t, "tv", "show", tvShow("s"+idStr(int64(i)), "Show "+idStr(int64(i))), library.Entry{Status: library.Active})
	}
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	for base, c := range map[string]*http.Cookie{"/p/" + tok + "/tv": nil, "/u/Owner/tv": c2} {
		for page, want := range map[string]string{
			"-1": "Showing 1–100 of", "0": "Showing 1–100 of", "abc": "Showing 1–100 of", "": "Showing 1–100 of",
			"1.5": "Showing 1–100 of", "99999999999999999999": "Showing 101–", "-99999999999999999999": "Showing 1–100 of",
		} {
			for _, view := range []string{"cards", "table"} {
				target := base + "?" + url.Values{"page": {page}, "view": {view}}.Encode()
				rec := e.as(c, "GET", target, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: %d", target, rec.Code)
				}
				mustContain(t, mainOf(t, rec.Body.String()), want)
			}
		}
	}
}

func TestProfileListHidesAdultItems(t *testing.T) {
	ctx := context.Background()
	e, _, c2 := profileEnv(t, flaggedTV)
	e.addFixture(t, "tv", "show", ratedShow("x1", "U1Adult Show", "yes"), library.Entry{Status: library.Active})
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	link := func() string { return mainOf(t, e.as(nil, "GET", "/p/"+tok+"/tv", nil).Body.String()) }
	user2 := func() string { return mainOf(t, e.as(c2, "GET", "/u/Owner/tv", nil).Body.String()) }
	mustContain(t, link(), "U1Adult Show")
	if err := e.set.SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	mustNotContain(t, link(), "U1Adult Show")
	mustNotContain(t, user2(), "U1Adult Show")
	if err := e.set.SetHideAdult(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	if err := e.setStore.For(2).SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	mustContain(t, link(), "U1Adult Show")
	mustNotContain(t, user2(), "U1Adult Show")
}

// TestProfileListTitleLanguage: the viewer's title language on /u/, the
// owner's on /p/.
func TestProfileListTitleLanguage(t *testing.T) {
	ctx := context.Background()
	e, _, c2 := profileEnv(t)
	d := tvShow("l1", "LangEn Show")
	d.Titles = append(d.Titles, plugin.Title{Lang: "original", Text: "LangOrig Show"})
	e.addFixture(t, "tv", "show", d, library.Entry{Status: library.Active})
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	if err := e.set.SetTitleLang(ctx, "tv", "original"); err != nil {
		t.Fatal(err)
	}
	b := mainOf(t, e.as(nil, "GET", "/p/"+tok+"/tv", nil).Body.String())
	mustContain(t, b, "LangOrig Show")
	mustNotContain(t, b, "LangEn Show")
	b = mainOf(t, e.as(c2, "GET", "/u/Owner/tv", nil).Body.String())
	mustContain(t, b, "LangEn Show")
	mustNotContain(t, b, "LangOrig Show")
}
