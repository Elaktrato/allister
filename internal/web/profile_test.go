package web

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
)

// privateMark is in every part of user 1's profile seed that a profile must
// never show (notes, review, tags, lists, series, goal, person, a plugin
// field, an import file name).
const privateMark = "u1private"

// seedProfile fills user 1's library for the profile tests: a show being
// watched and a finished book with visible titles, and every hidden part
// marked with privateMark.
func seedProfile(t *testing.T, e *env) {
	t.Helper()
	ctx := context.Background()
	e.addFixture(t, "tv", "show", tvShow("v1", "U1Visible Show"), library.Entry{Status: library.Active, Notes: "u1private note"})
	b := bookItem("v2", "U1Visible Book")
	b.Fields["author"] = plugin.FieldValue{Text: "u1private author"}
	book := e.addFixture(t, "book", "book", b,
		library.Entry{Status: library.Completed, Rating: ip(8), StartedOn: day(2026, 1, 1), FinishedOn: day(2026, 1, 2), Review: "u1private review"})
	l, err := e.lib.CreateList(ctx, "u1private list")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.lib.AddToCustomList(ctx, l.ID, book); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetEntryTags(ctx, book, []string{"u1private-tag"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.CreateSeries(ctx, book, "u1private series"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalFinished, Target: 2, Label: "u1private goal"}); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SaveCredits(ctx, book, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "u1private person"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Exec(`INSERT INTO imports(filename, state, total, plugin_id, importer_id, user_id) VALUES ('u1private.csv', 'done', 1, 'book', 'books-csv', 1)`); err != nil {
		t.Fatal(err)
	}
}

// profileEnv is a fixture env with user 1's profile seed, switched to
// Accounts mode (admin "Owner"), and user 2 "Second" made through an
// invite. It returns both sessions.
func profileEnv(t *testing.T, mod ...func(book, tv *plugintest.Plugin)) (e *env, c1, c2 *http.Cookie) {
	t.Helper()
	fe := newFixtureEnv(t, mod...)
	seedProfile(t, fe.env)
	rec := fe.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Owner"}, "password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("switching Accounts on: %d %s", rec.Code, rec.Body.String())
	}
	c1 = sessionCookie(t, rec)
	return fe.env, c1, inviteUser(t, fe.env, c1, "Second")
}

// profileLink switches user id's link on and returns its token.
func (e *env) profileLink(t *testing.T, id int64) string {
	t.Helper()
	tok, err := e.acc.NewProfileLink(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// profileAccounts switches user id's "visible to accounts".
func (e *env) profileAccounts(t *testing.T, id int64, on bool) {
	t.Helper()
	if err := e.acc.SetProfileAccounts(context.Background(), id, on); err != nil {
		t.Fatal(err)
	}
}

// mainOf is the part of a page inside <main>.
func mainOf(t *testing.T, body string) string {
	t.Helper()
	i, j := strings.Index(body, "<main"), strings.Index(body, "</main>")
	if i < 0 || j < i {
		t.Fatalf("no <main> in %s", body)
	}
	return body[i:j]
}

// checkLinkHeaders asserts the headers every /p/ answer carries.
func checkLinkHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	h := rec.Header()
	if h.Get("Cache-Control") != "no-store" || h.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(h.Get("X-Robots-Tag"), "noindex") {
		t.Errorf("%s: headers %v", what, h)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Errorf("%s sets a cookie: %v", what, rec.Result().Cookies())
	}
	if b := rec.Body.String(); !strings.Contains(b, `<meta name="referrer" content="no-referrer">`) {
		t.Errorf("%s: no referrer meta", what)
	}
}

// sameAnswer asserts that two answers cannot be told apart: status, headers
// (but the date) and body.
func sameAnswer(t *testing.T, what string, a, b *httptest.ResponseRecorder) {
	t.Helper()
	ha, hb := a.Header().Clone(), b.Header().Clone()
	ha.Del("Date")
	hb.Del("Date")
	if a.Code != b.Code || !reflect.DeepEqual(ha, hb) || a.Body.String() != b.Body.String() {
		t.Errorf("%s: the answers differ: %d %v vs %d %v\n%s\n---\n%s", what, a.Code, ha, b.Code, hb, a.Body.String(), b.Body.String())
	}
}

func TestProfileAccessByMode(t *testing.T) {
	ctx := context.Background()
	t.Run("accounts", func(t *testing.T) {
		e, c1, c2 := profileEnv(t)
		rec := e.as(c1, "GET", "/u/Owner", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("owner's preview: %d %s", rec.Code, rec.Body.String())
		}
		mustContain(t, mainOf(t, rec.Body.String()), "U1Visible Show", `href="/settings/profile"`)
		off := e.as(c2, "GET", "/u/Owner", nil)
		if off.Code != http.StatusNotFound {
			t.Fatalf("user 2 while the switch is off: %d", off.Code)
		}
		mustNotContain(t, off.Body.String(), "U1Visible")
		if rec := e.as(nil, "GET", "/u/Owner", nil); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("anonymous: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		sameAnswer(t, "unknown vs private", e.as(c2, "GET", "/u/Nobody", nil), off)

		e.profileAccounts(t, auth.OwnerID, true)
		for _, p := range []string{"/u/Owner", "/u/owner", "/u/OWNER"} {
			rec := e.as(c2, "GET", p, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("user 2 on %s: %d", p, rec.Code)
			}
			b := mainOf(t, rec.Body.String())
			mustContain(t, b, "U1Visible Show")
			mustNotContain(t, b, `href="/settings/profile"`)
		}
		if rec := e.as(nil, "GET", "/u/Owner", nil); rec.Code != http.StatusSeeOther {
			t.Errorf("anonymous with the switch on: %d", rec.Code)
		}
		// the admin has no override
		sameAnswer(t, "admin on user 2's private profile", e.as(c1, "GET", "/u/Second", nil), e.as(c1, "GET", "/u/Nobody", nil))
		if rec := e.as(c1, "GET", "/u/Second", nil); rec.Code != http.StatusNotFound {
			t.Errorf("admin on user 2's private profile: %d", rec.Code)
		}
		// switching off takes effect on the next request
		e.profileAccounts(t, auth.OwnerID, false)
		sameAnswer(t, "switched off", e.as(c2, "GET", "/u/Owner", nil), e.as(c2, "GET", "/u/Nobody", nil))

		tok := e.profileLink(t, auth.OwnerID)
		for _, c := range []*http.Cookie{nil, c2} {
			rec := e.as(c, "GET", "/p/"+tok, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("link: %d %s", rec.Code, rec.Body.String())
			}
			checkLinkHeaders(t, "link", rec)
			b := rec.Body.String()
			mustContain(t, b, "U1Visible Show", "Owner")
			// a standalone page: no sidebar, not even the logged-in viewer's
			mustNotContain(t, b, `href="/settings"`, "/static/htmx.min.js", "/static/app.js", `href="/settings/profile"`)
		}
	})
	t.Run("open", func(t *testing.T) {
		fe := newFixtureEnv(t)
		e := fe.env
		seedProfile(t, e)
		if _, err := e.d.Exec(`UPDATE users SET username = 'Owner', profile_accounts = 1 WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"/u/Owner", "/u/x", "/u/Nobody"} {
			if rec := e.get(p); rec.Code != http.StatusNotFound {
				t.Errorf("open mode %s: %d", p, rec.Code)
			}
		}
		tok := e.profileLink(t, auth.OwnerID)
		rec := e.serve(htmlReq("/p/" + tok))
		if rec.Code != http.StatusOK {
			t.Fatalf("open mode link: %d", rec.Code)
		}
		checkLinkHeaders(t, "open link", rec)
		mustContain(t, rec.Body.String(), "U1Visible Show")
	})
	t.Run("password", func(t *testing.T) {
		fe := newFixtureEnv(t)
		e := fe.env
		seedProfile(t, e)
		if _, err := e.d.Exec(`UPDATE users SET username = 'Owner', profile_accounts = 1 WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		tok := e.profileLink(t, auth.OwnerID)
		e.lock(t)
		c1 := e.sessionOf(t, auth.OwnerID)
		for _, p := range []string{"/u/Owner", "/u/x"} {
			if rec := e.as(c1, "GET", p, nil); rec.Code != http.StatusNotFound {
				t.Errorf("password mode %s: %d", p, rec.Code)
			}
		}
		rec := e.as(nil, "GET", "/p/"+tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("password mode link: %d", rec.Code)
		}
		checkLinkHeaders(t, "password link", rec)
		mustContain(t, rec.Body.String(), "U1Visible Show")
	})
	t.Run("link gone", func(t *testing.T) {
		e, _, _ := profileEnv(t)
		var logs bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(prev) })
		old := e.profileLink(t, auth.OwnerID)
		cur := e.profileLink(t, auth.OwnerID)
		if rec := e.as(nil, "GET", "/p/"+cur, nil); rec.Code != http.StatusOK {
			t.Fatalf("current link: %d", rec.Code)
		}
		unknown := e.as(nil, "GET", "/p/x", nil)
		if unknown.Code != http.StatusNotFound {
			t.Fatalf("/p/x: %d", unknown.Code)
		}
		checkLinkHeaders(t, "/p/x", unknown)
		mustContain(t, unknown.Body.String(), "This profile link is not valid.")
		mustNotContain(t, unknown.Body.String(), "U1Visible", "Owner")
		sameAnswer(t, "old token", e.as(nil, "GET", "/p/"+old, nil), unknown)
		var off []string // the token with its last character replaced
		for _, c := range "ABC" {
			if byte(c) != cur[42] {
				off = append(off, cur[:42]+string(c))
			}
		}
		sameAnswer(t, "a token one character off", e.as(nil, "GET", "/p/"+off[0], nil), unknown)
		sameAnswer(t, "another token one character off", e.as(nil, "GET", "/p/"+off[1], nil), unknown)
		sameAnswer(t, "a too long token", e.as(nil, "GET", "/p/"+cur+"x", nil), unknown)
		if err := e.acc.DisableProfileLink(ctx, auth.OwnerID); err != nil {
			t.Fatal(err)
		}
		sameAnswer(t, "switched off", e.as(nil, "GET", "/p/"+cur, nil), unknown)
		if strings.Contains(logs.String(), cur) || strings.Contains(logs.String(), old) {
			t.Errorf("a token was logged: %s", logs.String())
		}
	})
}

// TestProfileNoUsernameEnumeration: an unknown username, a private profile
// and a name that cannot be a username answer exactly alike, for every
// viewer.
func TestProfileNoUsernameEnumeration(t *testing.T) {
	e, c1, c2 := profileEnv(t)
	for who, c := range map[string]*http.Cookie{"owner": c1, "user 2": c2} {
		unknown := e.as(c, "GET", "/u/Nobody", nil)
		if unknown.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", who, unknown.Code)
		}
		other := "/u/Owner"
		if who == "owner" {
			other = "/u/Second"
		}
		sameAnswer(t, who+" private", e.as(c, "GET", other, nil), unknown)
		sameAnswer(t, who+" invalid name", e.as(c, "GET", "/u/ab", nil), unknown)
	}
}

func TestProfileRoutesAreGetOnly(t *testing.T) {
	e := newEnv(t)
	n := 0
	for _, p := range e.srv.mux.patterns {
		method, path, _ := strings.Cut(p, " ")
		if strings.HasPrefix(path, "/u/") || strings.HasPrefix(path, "/p/") {
			n++
			if method != http.MethodGet {
				t.Errorf("%s is not a GET route", p)
			}
		}
	}
	if n < 2 {
		t.Errorf("only %d profile routes mounted", n)
	}
	var public []string
	for p := range publicPatterns {
		_, path, _ := strings.Cut(p, " ")
		if strings.HasPrefix(path, "/u/") {
			t.Errorf("%s is public", p)
		}
		if strings.HasPrefix(path, "/p/") {
			public = append(public, p)
		}
	}
	slices.Sort(public)
	if want := []string{"GET /p/{token}", "GET /p/{token}/covers/{name}", "GET /p/{token}/{plugin}"}; !slices.Equal(public, want) {
		t.Errorf("public /p/ patterns %v, want %v", public, want)
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		for _, p := range []string{"/u/Owner", "/p/x"} {
			rec := httptest.NewRecorder()
			e.srv.mux.ServeHTTP(rec, httptest.NewRequest(method, p, nil))
			if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d", method, p, rec.Code)
			}
		}
	}
}

func TestProfileOverviewShowsOnlyVisibleFields(t *testing.T) {
	e, _, c2 := profileEnv(t)
	e.addFixtureFor(t, 2, "tv", "show", tvShow("o2", "U2Own Show"), library.Entry{Status: library.Active})
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	for base, c := range map[string]*http.Cookie{"/p/" + tok: nil, "/u/Owner": c2} {
		rec := e.as(c, "GET", base, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", base, rec.Code)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), privateMark) {
			t.Errorf("%s shows a hidden field", base)
		}
		b := mainOf(t, rec.Body.String())
		mustContain(t, b, "U1Visible Show", `href="`+base+`/book?status=completed"`, `href="`+base+`/tv?status=active"`)
		// the finished book is counted but is not currently on
		mustNotContain(t, b, "U1Visible Book", "U2Own Show", "hx-", "<form", "Ursula")
		for _, link := range []string{`href="/book`, `href="/tv`, `href="/list/`, `href="/lists`, `href="/series/`, `href="/people/`, `href="/covers/`} {
			if strings.Contains(b, link) {
				t.Errorf("%s links %s", base, link)
			}
		}
		if got := statusCount(t, b, base+"/book", "completed"); got != "1" {
			t.Errorf("%s: completed books %q", base, got)
		}
		if got := statusCount(t, b, base+"/tv", "active"); got != "1" {
			t.Errorf("%s: active shows %q", base, got)
		}
	}
}

// statusCount is the count shown by the overview's status link of list.
func statusCount(t *testing.T, body, list, status string) string {
	t.Helper()
	re := regexp.MustCompile(`href="` + regexp.QuoteMeta(list+"?status="+status) + `"[^>]*>\s*<span[^>]*>[^<]*</span>\s*<span[^>]*>(\d+)</span>`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no %s count of %s in %s", status, list, body)
	}
	return m[1]
}

// addFixtureFor is addFixture into user uid's library.
func (e *env) addFixtureFor(t *testing.T, uid int64, pluginID, kind string, d plugin.ItemData, en library.Entry) int64 {
	t.Helper()
	id, err := e.libStore.For(uid).AddToList(context.Background(), pluginID, kind, d, en)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProfileCurrentlyOn(t *testing.T) {
	e := newFixtureEnv(t).env
	at := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= 14; i++ {
		id := e.addFixture(t, "tv", "show", tvShow("a"+idStr(int64(i)), "Watching "+twoDigits(i)), library.Entry{Status: library.Active})
		e.stamp(t, id, at.Add(time.Duration(i)*time.Hour))
	}
	for i := 1; i <= 2; i++ {
		id := e.addFixture(t, "tv", "show", tvShow("p"+idStr(int64(i)), "Resting "+twoDigits(i)), library.Entry{Status: library.Paused})
		e.stamp(t, id, at.Add(time.Duration(100+i)*time.Hour))
	}
	tok := e.profileLink(t, auth.OwnerID)
	b := mainOf(t, e.serve(htmlReq("/p/"+tok)).Body.String())
	last := -1
	for i := 14; i >= 3; i-- {
		j := strings.Index(b, "Watching "+twoDigits(i))
		if j < 0 || j < last {
			t.Fatalf("Watching %d missing or out of order", i)
		}
		last = j
	}
	mustNotContain(t, b, "Watching 01", "Watching 02", "Resting")
}

func twoDigits(i int) string {
	if i < 10 {
		return "0" + idStr(int64(i))
	}
	return idStr(int64(i))
}

func TestProfileHidesAdultItems(t *testing.T) {
	ctx := context.Background()
	e, c1, c2 := profileEnv(t, flaggedTV)
	e.addFixture(t, "tv", "show", ratedShow("x1", "U1Adult Show", "yes"), library.Entry{Status: library.Active})
	e.profileAccounts(t, auth.OwnerID, true)
	tok := e.profileLink(t, auth.OwnerID)
	pages := func() map[string]string {
		return map[string]string{
			"link":        mainOf(t, e.as(nil, "GET", "/p/"+tok, nil).Body.String()),
			"link user 2": mainOf(t, e.as(c2, "GET", "/p/"+tok, nil).Body.String()),
			"link list":   mainOf(t, e.as(c2, "GET", "/p/"+tok+"/tv", nil).Body.String()),
			"user 2":      mainOf(t, e.as(c2, "GET", "/u/Owner", nil).Body.String()),
			"owner":       mainOf(t, e.as(c1, "GET", "/u/Owner", nil).Body.String()),
		}
	}
	for who, b := range pages() {
		mustContain(t, b, "U1Adult Show")
		if who == "link list" {
			continue // a list page has no overview counts
		}
		base := "/p/" + tok
		if !strings.HasPrefix(who, "link") {
			base = "/u/Owner"
		}
		if got := statusCount(t, b, base+"/tv", "active"); got != "2" {
			t.Errorf("%s: active shows %q before hiding", who, got)
		}
	}
	// the owner hides adult items: gone everywhere, counts included
	if err := e.set.SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	for who, b := range pages() {
		mustNotContain(t, b, "U1Adult Show")
		if who == "link list" {
			continue // a list page has no overview counts
		}
		base := "/p/" + tok
		if !strings.HasPrefix(who, "link") {
			base = "/u/Owner"
		}
		if got := statusCount(t, b, base+"/tv", "active"); got != "1" {
			t.Errorf("%s: active shows %q while the owner hides", who, got)
		}
	}
	// the viewer hides, the owner does not: hidden for the logged-in viewer
	// only, on /u/ and on the link alike
	if err := e.set.SetHideAdult(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	if err := e.setStore.For(2).SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	got := pages()
	mustNotContain(t, got["user 2"], "U1Adult Show")
	mustNotContain(t, got["link user 2"], "U1Adult Show")
	mustNotContain(t, got["link list"], "U1Adult Show")
	if n := statusCount(t, got["link user 2"], "/p/"+tok+"/tv", "active"); n != "1" {
		t.Errorf("link user 2: active shows %q while the viewer hides", n)
	}
	mustContain(t, got["link"], "U1Adult Show")
	mustContain(t, got["owner"], "U1Adult Show")
	// the viewer's hiding never reveals: the owner's still applies
	if err := e.set.SetHideAdult(ctx, "tv", true); err != nil {
		t.Fatal(err)
	}
	if err := e.setStore.For(2).SetHideAdult(ctx, "tv", false); err != nil {
		t.Fatal(err)
	}
	for _, b := range pages() {
		mustNotContain(t, b, "U1Adult Show")
	}
}

// TestProfileOnlyReadsThroughProfileOf: profile code reaches the owner's
// data only through the subject profileOf builds: it never calls the
// request user's helpers (libFor, setFor, pluginsFor, appearanceFor) nor
// the server's titleLang, hideAdult and hiddenField (they read the request
// user, which the guard does not set on /p/). The viewer's display
// preferences come only from the subject's viewerPrefs, which profileOf
// builds for the viewer userProfile or linkProfile resolved, and are read
// only behind the viewer guard of (*profileSubject).titleLang and
// hiddenField: inside `if sub.viewer > 0 { ... }` or as the right side of
// `sub.viewer > 0 && ...`. Anywhere else a page could depend on someone
// the request did not prove to be.
func TestProfileOnlyReadsThroughProfileOf(t *testing.T) {
	files, err := filepath.Glob("profile*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked, guarded := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			servers := serverNames(fn)
			subjectMethod := isSubjectMethod(fn) && (fn.Name.Name == "titleLang" || fn.Name.Name == "hiddenField")
			var stack []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "libFor", "pluginsFor", "appearanceFor", "setFor":
					t.Errorf("%s:%s calls %s (%s)", name, fn.Name.Name, sel.Sel.Name, fset.Position(sel.Pos()))
				case "titleLang", "hideAdult", "hiddenField":
					if x, ok := sel.X.(*ast.Ident); ok && servers[x.Name] {
						t.Errorf("%s:%s calls the server's %s, the request user's (%s)", name, fn.Name.Name, sel.Sel.Name, fset.Position(sel.Pos()))
					}
				case "viewerPrefs":
					if fn.Name.Name == "profileOf" {
						return true // where it is built
					}
					if subjectMethod && viewerGuarded(stack) {
						guarded++
						return true
					}
					t.Errorf("%s:%s reads the viewer's preferences outside the viewer branch (%s)", name, fn.Name.Name, fset.Position(sel.Pos()))
				}
				return true
			})
		}
	}
	if checked < 2 {
		t.Fatalf("checked only %d files", checked)
	}
	if guarded < 2 {
		t.Fatalf("found only %d guarded viewer reads; the test no longer sees them", guarded)
	}
}

// serverNames are the names fn's receiver and parameters of type *server
// go by.
func serverNames(fn *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	var lists []*ast.FieldList
	if fn.Recv != nil {
		lists = append(lists, fn.Recv)
	}
	lists = append(lists, fn.Type.Params)
	for _, l := range lists {
		for _, fld := range l.List {
			if st, ok := fld.Type.(*ast.StarExpr); ok {
				if id, ok := st.X.(*ast.Ident); ok && id.Name == "server" {
					for _, n := range fld.Names {
						out[n.Name] = true
					}
				}
			}
		}
	}
	return out
}

// isSubjectMethod reports whether fn is a method of *profileSubject.
func isSubjectMethod(fn *ast.FuncDecl) bool {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	st, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := st.X.(*ast.Ident)
	return ok && id.Name == "profileSubject"
}

// isViewerCheck reports whether e is `<x>.viewer > 0`.
func isViewerCheck(e ast.Expr) bool {
	b, ok := e.(*ast.BinaryExpr)
	if !ok || b.Op != token.GTR {
		return false
	}
	sel, ok := b.X.(*ast.SelectorExpr)
	lit, lok := b.Y.(*ast.BasicLit)
	return ok && sel.Sel.Name == "viewer" && lok && lit.Value == "0"
}

// viewerGuarded reports whether the innermost node of stack runs only
// with a viewer: inside the body of `if <x>.viewer > 0` or on the right of
// `<x>.viewer > 0 && ...`.
func viewerGuarded(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		child := stack[i+1]
		switch p := stack[i].(type) {
		case *ast.IfStmt:
			if child == p.Body && isViewerCheck(p.Cond) {
				return true
			}
		case *ast.BinaryExpr:
			if p.Op == token.LAND && child == p.Y && isViewerCheck(p.X) {
				return true
			}
		}
	}
	return false
}

// TestProfileLibraryIsReadOnly: the owner's library and settings reach
// profile code only through these read-only interfaces; adding a method is
// a deliberate change to this test.
func TestProfileLibraryIsReadOnly(t *testing.T) {
	methods := func(typ reflect.Type) []string {
		var out []string
		for i := range typ.NumMethod() {
			out = append(out, typ.Method(i).Name)
		}
		return out
	}
	if got := methods(reflect.TypeOf((*profileLibrary)(nil)).Elem()); !slices.Equal(got, []string{"Counts", "CoverShown", "List", "Rows"}) {
		t.Errorf("profileLibrary methods %v", got)
	}
	if got := methods(reflect.TypeOf((*profilePrefs)(nil)).Elem()); !slices.Equal(got, []string{"HideAdult", "TitleLang"}) {
		t.Errorf("profilePrefs methods %v", got)
	}
	for _, f := range []string{"lib", "prefs", "viewerPrefs"} {
		sf, ok := reflect.TypeOf(profileSubject{}).FieldByName(f)
		if !ok || sf.Type.Kind() != reflect.Interface {
			t.Errorf("profileSubject.%s is not an interface", f)
		}
	}
}

func TestProfileOverviewOfAnEmptyLibrary(t *testing.T) {
	e, _, _ := profileEnv(t)
	tok := e.profileLink(t, 2)
	rec := e.as(nil, "GET", "/p/"+tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	b := mainOf(t, rec.Body.String())
	mustContain(t, b, "Nothing to show yet.", "Second")
	mustNotContain(t, b, "U1Visible")
}

// TestProfileSubjectHoldsNoToken: the subject carries only whether the
// owner's link is on, never the plain token, so no page or log of another
// user's /u/ profile can reach the secret.
func TestProfileSubjectHoldsNoToken(t *testing.T) {
	e := newFixtureEnv(t).env
	const tok = "secret-token-of-the-owner"
	for _, viewer := range []int64{0, 2} {
		sub := e.srv.profileOf(context.Background(), auth.Profile{UserID: auth.OwnerID, Username: "Owner", Link: tok}, viewer, "/u/Owner")
		if strings.Contains(fmt.Sprintf("%#v", *sub), tok) {
			t.Errorf("viewer %d: the subject holds the token: %#v", viewer, *sub)
		}
	}
}
