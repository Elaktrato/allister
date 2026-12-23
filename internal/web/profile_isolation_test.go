package web

// Profiles through the real flow: user 1 fills their private data and
// switches the profile on through the real forms, then user 2 and an
// anonymous browser read every profile page and every image on them. None
// of the private data shows, no method but GET changes anything, the data
// is the owner's whatever the viewer has, and the token never reaches the
// log.

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// flowSecrets are the private values user 1 enters through the forms; no
// profile answer may contain any of them (each also carries privateMark).
var flowSecrets = []string{
	"u1private flow note", "u1private flow review", "u1private-flow-tag", "u1private flow list",
	"u1private flow series", "u1private flow goal", "https://u1private.example.com/hook",
	"u1private-hook-secret", "u1private-api-key",
}

// flowPost posts form as c and fails on an answer of 400 or more.
func flowPost(t *testing.T, e *env, c *http.Cookie, path string, form url.Values) {
	t.Helper()
	if rec := e.as(c, "POST", path, form); rec.Code >= 400 {
		t.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body.String())
	}
}

// itemOf is the id of user uid's item with source id sid.
func itemOf(t *testing.T, d *sql.DB, uid int64, sid string) int64 {
	t.Helper()
	var id int64
	if err := d.QueryRow(`SELECT id FROM items WHERE user_id = ? AND source_id = ?`, uid, sid).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// userRows renders every row of user uid's tables (those with a user_id
// column, sessions aside) and uid's users row, sorted.
func userRows(t *testing.T, d *sql.DB, uid int64) string {
	t.Helper()
	rows, err := d.Query(`SELECT DISTINCT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND p.name = 'user_id' AND m.name != 'sessions' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	queries := map[string]string{"users": `SELECT * FROM users WHERE id = ?`}
	for _, n := range tables {
		queries[n] = `SELECT * FROM "` + n + `" WHERE user_id = ?`
	}
	var out []string
	for n, q := range queries {
		rs, err := d.Query(q, uid)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		cols, _ := rs.Columns()
		for rs.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rs.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(vals))
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					v = string(b)
				}
				parts[i] = fmt.Sprintf("%s=%v", cols[i], v)
			}
			out = append(out, n+": "+strings.Join(parts, " "))
		}
		if err := rs.Err(); err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		if err := rs.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// flowProfile is profileEnv plus user 1's private data entered through the
// real forms, a stored cover on a shown row, and both profile switches on
// through Settings > Profile. It returns the link's path.
func flowProfile(t *testing.T) (e *env, c1, c2 *http.Cookie, link string) {
	t.Helper()
	e, c1, c2 = profileEnv(t)
	ctx := context.Background()
	book, show := itemOf(t, e.d, 1, "v2"), itemOf(t, e.d, 1, "v1")
	flowPost(t, e, c1, "/list/"+idStr(book)+"/edit", url.Values{"status": {"completed"}, "rating": {"8"},
		"started_on": {"2026-01-01"}, "finished_on": {"2026-01-02"},
		"comment": {"u1private flow note"}, "review": {"u1private flow review"}, userTagField: {"u1private-flow-tag"}})
	flowPost(t, e, c1, "/lists", url.Values{"name": {"u1private flow list"}})
	var list int64
	if err := e.d.QueryRow(`SELECT id FROM lists WHERE user_id = 1 AND name = 'u1private flow list'`).Scan(&list); err != nil {
		t.Fatal(err)
	}
	flowPost(t, e, c1, "/list/"+idStr(show)+"/lists", url.Values{"shown": {idStr(list)}, "list": {idStr(list)}})
	flowPost(t, e, c1, "/tv/tvdata/v1/series", url.Values{"title": {"u1private flow series"}})
	flowPost(t, e, c1, "/goals", url.Values{"year": {"2026"}, "what": {"finished:"}, "target": {"3"}, "label": {"u1private flow goal"}})
	flowPost(t, e, c1, "/settings/notify/target", url.Values{"target": {"webhook"},
		"webhook_url": {"https://u1private.example.com/hook"}, "webhook_secret": {"u1private-hook-secret"}})
	flowPost(t, e, c1, "/settings/plugins/tvdata/key", url.Values{"key": {"u1private-api-key"}})

	// every value arrived where the forms put it
	row, err := e.lib.Row(ctx, book, "en")
	if err != nil || row == nil || row.Entry.Notes != "u1private flow note" || row.Entry.Review != "u1private flow review" ||
		strings.Join(row.UserTags, ",") != "u1private-flow-tag" {
		t.Fatalf("the edit form's values: %+v %v", row, err)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM list_items WHERE list_id = ` + idStr(list):                       1,
		`SELECT count(*) FROM series WHERE user_id = 1 AND title = 'u1private flow series'`:    1,
		`SELECT count(*) FROM goals WHERE user_id = 1 AND label = 'u1private flow goal'`:       1,
		`SELECT count(*) FROM settings WHERE key LIKE 'u.1.%' AND value LIKE '%u1private%'`:    2,
		`SELECT count(*) FROM settings WHERE key LIKE 'u.1.%' AND value = 'u1private-api-key'`: 1,
	} {
		var n int
		if err := e.d.QueryRow(q).Scan(&n); err != nil || n < want {
			t.Fatalf("%s: %d %v, want %d", q, n, err, want)
		}
	}

	// a cover on the shown show, so the pages carry an image
	cover := storedCover('7')
	if err := e.lib.SetCoverPath(ctx, show, cover); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.covers, cover), []byte("img-7"), 0o644); err != nil {
		t.Fatal(err)
	}

	profilePost(t, e, c1, "/settings/profile/accounts", url.Values{"on": {"1"}})
	link = profileLinkOf(profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"1"}}))
	if link == "" {
		t.Fatal("no profile link")
	}
	return e, c1, c2, link
}

// profileFlowTargets are every page of a profile under base: the overview
// and, per plugin, the lists with every kind, status, view, page and
// filter, ignored parameters included.
func profileFlowTargets(base string) []string {
	out := []string{base}
	filters := []url.Values{
		{},
		{"q": {"Visible"}},
		{"progress": {"started"}},
		{"rmin": {"1"}, "rmax": {"10"}},
		{"unrated": {"1"}, "zero": {"1"}},
		{"sort": {"title"}, "dir": {"desc"}},
		{"sort": {"rating"}},
		{"sort": {"progress"}, "dir": {"asc"}},
		{"sort": {"updated"}},
		// ignored: the owner's lists, tags, own tags, fields and genres
		{"list": {"1"}, "tag": {"1"}, "user_tag": {"1"}, "genre": {"Fantasy"}, "field.author": {"x"}, "tab": {"series"}, "unmatched": {"1"}},
	}
	for p, kinds := range map[string][]string{"book": {"", "book"}, "tv": {"", "show"}} {
		for _, kind := range kinds {
			for _, st := range profileStatuses {
				for _, view := range []string{"", "cards", "table"} {
					for _, page := range []string{"", "2"} {
						for _, f := range filters {
							q := url.Values{}
							for k, v := range f {
								q[k] = v
							}
							for k, v := range map[string]string{"kind": kind, "status": st, "view": view, "page": page} {
								if v != "" {
									q.Set(k, v)
								}
							}
							out = append(out, base+"/"+p+"?"+q.Encode())
						}
					}
				}
			}
		}
	}
	return out
}

var imgSrc = regexp.MustCompile(`<img[^>]*\ssrc="([^"]+)"`)

func TestProfileHidesFieldsThroughTheRealFlow(t *testing.T) {
	e, c1, c2, link := flowProfile(t)
	before, beforeTwo := userOneDump(t, e.d), userRows(t, e.d, 2)
	viewers := []struct {
		who  string
		c    *http.Cookie
		base string
	}{
		{"user 2", c2, "/u/Owner"},
		{"anonymous", nil, link},
		{"user 2 on the link", c2, link},
	}
	images := 0
	for _, v := range viewers {
		targets := profileFlowTargets(v.base)
		srcs := map[string]bool{}
		for _, target := range targets {
			rec := e.as(v.c, "GET", target, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: %d", v.who, target, rec.Code)
			}
			b := rec.Body.String()
			if strings.Contains(strings.ToLower(b), privateMark) {
				t.Errorf("%s %s shows a hidden field", v.who, target)
			}
			for _, s := range flowSecrets {
				if strings.Contains(b, s) {
					t.Errorf("%s %s shows %q", v.who, target, s)
				}
			}
			for _, m := range imgSrc.FindAllStringSubmatch(b, -1) {
				srcs[strings.ReplaceAll(m[1], "&amp;", "&")] = true
			}
		}
		if len(srcs) == 0 {
			t.Fatalf("%s: no image on the profile", v.who)
		}
		for src := range srcs {
			if strings.HasPrefix(src, "https://") {
				continue
			}
			images++
			rec := e.as(v.c, "GET", src, nil)
			if rec.Code != http.StatusOK || strings.Contains(strings.ToLower(rec.Body.String()), privateMark) {
				t.Errorf("%s image %s: %d", v.who, src, rec.Code)
			}
		}
	}
	if images == 0 {
		t.Fatal("no stored image fetched")
	}
	assertUserOneUnchanged(t, e.d, before, "reading the profile")
	assertDumpsEqual(t, beforeTwo, userRows(t, e.d, 2), "reading the profile (user 2's rows)")

	// both switches off through the forms: only the owner sees the profile,
	// everyone else the same answer as an unknown one
	profilePost(t, e, c1, "/settings/profile/accounts", url.Values{"on": {"0"}})
	profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"0"}})
	if rec := e.as(c1, "GET", "/u/Owner", nil); rec.Code != http.StatusOK {
		t.Fatalf("the owner's preview: %d", rec.Code)
	}
	for _, p := range []string{"", "/tv", "/book?status=completed"} {
		sameAnswer(t, "user 2 on /u/Owner"+p, e.as(c2, "GET", "/u/Owner"+p, nil), e.as(c2, "GET", "/u/Nobody"+p, nil))
		for who, c := range map[string]*http.Cookie{"anonymous": nil, "user 2": c2, "owner": c1} {
			sameAnswer(t, who+" on the old link"+p, e.as(c, "GET", link+p, nil), e.as(c, "GET", "/p/x"+p, nil))
		}
	}
	if rec := e.as(c2, "GET", "/u/Owner", nil); rec.Code != http.StatusNotFound {
		t.Errorf("user 2 with both switches off: %d", rec.Code)
	}
}

func TestProfileWritesAreRefused(t *testing.T) {
	e, c1, c2, link := flowProfile(t)
	book := itemOf(t, e.d, 1, "v2")
	before, beforeTwo := userOneDump(t, e.d), userRows(t, e.d, 2)
	form := url.Values{"status": {"dropped"}, "comment": {"overwritten"}, "on": {"0"}, "name": {"x"}, "id": {idStr(book)}}
	targets := []string{
		"/u/Owner", "/u/Owner/book", "/u/Owner/tv?status=active", link, link + "/book", link + "/covers/" + storedCover('7'),
		link + "/covers/a.jpg", "/u/Owner/" + idStr(book) + "/edit", "/u/Owner/list/" + idStr(book) + "/edit",
		link + "/list/" + idStr(book) + "/increment", link + "/list/" + idStr(book) + "/edit",
	}
	n := 0
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		for _, target := range targets {
			for _, htmx := range []bool{false, true} {
				for who, c := range map[string]*http.Cookie{"anonymous": nil, "user 2": c2, "owner": c1} {
					r := formReq(method, target, form)
					if htmx {
						r.Header.Set("HX-Request", "true")
					}
					if c != nil {
						r.AddCookie(c)
					}
					rec := e.serve(r)
					n++
					// the guard's answer to an htmx request without a session
					// (every route alike) is 200 with an empty body and
					// HX-Redirect to the login page: a refusal too
					login := c == nil && htmx && rec.Code == http.StatusOK && rec.Body.Len() == 0 &&
						strings.HasPrefix(rec.Header().Get("HX-Redirect"), "/login")
					if rec.Code < 400 && !login {
						t.Errorf("%s %s (htmx %v) as %s: %d", method, target, htmx, who, rec.Code)
					}
					if h := rec.Header().Get("HX-Redirect"); strings.Contains(h, strings.TrimPrefix(link, "/p/")) {
						t.Errorf("%s %s as %s redirects with the token: %q", method, target, who, h)
					}
					if loc := rec.Header().Get("Location"); strings.Contains(loc, strings.TrimPrefix(link, "/p/")) {
						t.Errorf("%s %s as %s redirects with the token: %q", method, target, who, loc)
					}
				}
			}
		}
	}
	if n < 300 {
		t.Fatalf("only %d requests", n)
	}
	assertUserOneUnchanged(t, e.d, before, "writes to the profile")
	assertDumpsEqual(t, beforeTwo, userRows(t, e.d, 2), "writes to the profile (user 2's rows)")
	if rec := e.as(nil, "GET", link, nil); rec.Code != http.StatusOK {
		t.Fatalf("the link after the writes: %d", rec.Code)
	}
}

// TestProfileIsTheOwnersInTheViewersLanguage: the rows and counts are
// always the owner's; the title language is the logged-in viewer's, on /u/
// and on /p/ alike, while an anonymous visitor (or one whose session is
// unknown or ended) reads the owner's.
func TestProfileIsTheOwnersInTheViewersLanguage(t *testing.T) {
	e, c1, c2, link := flowProfile(t)
	d := tvShow("l1", "LangEn Show")
	d.Titles = append(d.Titles, plugin.Title{Lang: "original", Text: "LangOrig Show"})
	e.addFixture(t, "tv", "show", d, library.Entry{Status: library.Active})
	// user 2 has their own rows and reads titles in another language
	e.addFixtureFor(t, 2, "book", "book", bookItem("o2", "U2Own Book"), library.Entry{Status: library.Completed})
	e.addFixtureFor(t, 2, "tv", "show", tvShow("o3", "U2Own Show"), library.Entry{Status: library.Active})
	flowPost(t, e, c2, "/settings/plugins/tv/title-language", url.Values{"title_lang": {"original"}})
	if got := e.setStore.For(2).TitleLang(context.Background(), "tv"); got != "original" {
		t.Fatalf("user 2's title language %q", got)
	}
	mustContain(t, e.as(c2, "GET", "/tv", nil).Body.String(), "U2Own Show")

	for _, p := range []string{"", "/tv", "/tv?view=table", "/book", "/book?status=completed"} {
		b := mainOf(t, e.as(c2, "GET", "/u/Owner"+p, nil).Body.String())
		mustNotContain(t, b, "U2Own")
		if p != "/book" && p != "/book?status=completed" {
			mustContain(t, b, "LangOrig Show") // user 1's row, user 2's language
			mustNotContain(t, b, "LangEn Show")
		} else {
			mustContain(t, b, "U1Visible Book")
		}
		stale := &http.Cookie{Name: sessionCookieName, Value: "not-a-session-token"}
		for who, c := range map[string]*http.Cookie{"anonymous": nil, "user 2": c2, "unknown session": stale} {
			rec := e.as(c, "GET", link+p, nil)
			if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || rec.Header().Get("Set-Cookie") != "" {
				t.Fatalf("%s on %s: %d %v", who, link+p, rec.Code, rec.Header())
			}
			checkLinkHeaders(t, who+" "+p, rec)
			b := mainOf(t, rec.Body.String())
			mustNotContain(t, b, "U2Own")
			switch {
			case p == "/book" || p == "/book?status=completed":
				if !strings.Contains(b, "U1Visible Book") {
					t.Errorf("%s on %s: no U1Visible Book", who, link+p)
				}
			case who == "user 2":
				// user 1's row in the logged-in viewer's language
				if !strings.Contains(b, "LangOrig Show") || strings.Contains(b, "LangEn Show") {
					t.Errorf("%s on %s: not in the viewer's language:\n%s", who, link+p, b)
				}
			default:
				// no viewer: the owner's language
				if !strings.Contains(b, "LangEn Show") || strings.Contains(b, "LangOrig Show") {
					t.Errorf("%s on %s: not in the owner's language:\n%s", who, link+p, b)
				}
			}
		}
	}
	// the counts are the owner's: one completed book, two active shows
	for _, v := range []struct {
		base string
		c    *http.Cookie
	}{{"/u/Owner", c2}, {link, nil}, {link, c2}} {
		base := v.base
		b := mainOf(t, e.as(v.c, "GET", base, nil).Body.String())
		if got := statusCount(t, b, base+"/book", "completed"); got != "1" {
			t.Errorf("%s: completed books %q", base, got)
		}
		if got := statusCount(t, b, base+"/tv", "active"); got != "2" {
			t.Errorf("%s: active shows %q", base, got)
		}
	}
	// the owner's own lists are unchanged by user 2's language
	mustContain(t, e.as(c1, "GET", "/tv", nil).Body.String(), "LangEn Show")
	// a session that has ended counts as no viewer: the owner's language,
	// no login redirect
	if err := e.acc.DeleteSession(context.Background(), c2.Value); err != nil {
		t.Fatal(err)
	}
	rec := e.as(c2, "GET", link+"/tv", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
		t.Fatalf("ended session: %d %v", rec.Code, rec.Header())
	}
	mustContain(t, mainOf(t, rec.Body.String()), "LangEn Show")
	mustNotContain(t, mainOf(t, rec.Body.String()), "LangOrig Show")
}

func TestProfileErrorsDoNotLogTheToken(t *testing.T) {
	e, _, c2, link := flowProfile(t)
	tok := strings.TrimPrefix(link, "/p/")
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	closed, err := db.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	e.srv.deps.Library = library.New(closed, e.reg)
	for _, target := range []string{link, link + "/tv", link + "/book?view=table&page=2", link + "/covers/" + storedCover('7')} {
		rec := e.as(nil, "GET", target, nil)
		if rec.Code != http.StatusInternalServerError || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %v", target, rec.Code, rec.Header())
		}
		if strings.Contains(rec.Body.String(), tok) {
			t.Errorf("%s: the error page shows the token", target)
		}
	}
	for _, target := range []string{"/u/Owner", "/u/Owner/tv"} {
		if rec := e.as(c2, "GET", target, nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("%s: %d", target, rec.Code)
		}
	}
	if logs.Len() == 0 {
		t.Fatal("nothing logged")
	}
	if strings.Contains(logs.String(), tok) {
		t.Errorf("the token was logged: %s", logs.String())
	}
}

// TestProfileLinkViewerByMode: who views a link is the user of a valid
// session in Accounts and Password mode; in Open mode (no logins) every
// visitor is anonymous and reads the owner's language, a left-over session
// cookie included. A link that is not valid answers the same 404 to a
// logged-in visitor as to anyone.
func TestProfileLinkViewerByMode(t *testing.T) {
	ctx := context.Background()
	e, _, c2 := profileEnv(t)
	d := tvShow("l1", "LangEn Show")
	d.Titles = append(d.Titles, plugin.Title{Lang: "original", Text: "LangOrig Show"})
	e.addFixture(t, "tv", "show", d, library.Entry{Status: library.Active})
	if err := e.setStore.For(2).SetTitleLang(ctx, "tv", "original"); err != nil {
		t.Fatal(err)
	}
	link := "/p/" + e.profileLink(t, auth.OwnerID)
	lang := func(what string, c *http.Cookie) string {
		t.Helper()
		rec := e.as(c, "GET", link+"/tv", nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" {
			t.Fatalf("%s: %d %v", what, rec.Code, rec.Header())
		}
		checkLinkHeaders(t, what, rec)
		b := mainOf(t, rec.Body.String())
		switch en, orig := strings.Contains(b, "LangEn Show"), strings.Contains(b, "LangOrig Show"); {
		case en && !orig:
			return "owner"
		case orig && !en:
			return "viewer"
		}
		t.Fatalf("%s: no single title:\n%s", what, b)
		return ""
	}
	if got := lang("accounts, user 2", c2); got != "viewer" {
		t.Errorf("accounts mode, user 2 logged in: the %s's language", got)
	}
	if got := lang("accounts, anonymous", nil); got != "owner" {
		t.Errorf("accounts mode, anonymous: the %s's language", got)
	}
	// an invalid link: the same 404 whoever is logged in, never a redirect
	unknown := e.as(nil, "GET", "/p/x", nil)
	for what, target := range map[string]string{"unknown": "/p/x", "mangled": link + "/", "unknown list": "/p/x/tv"} {
		want := e.as(nil, "GET", target, nil)
		if want.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", what, want.Code)
		}
		sameAnswer(t, what+" logged in", e.as(c2, "GET", target, nil), want)
	}
	sameAnswer(t, "unknown vs unknown logged in", e.as(c2, "GET", "/p/x", nil), unknown)

	setMode := func(mode string) {
		t.Helper()
		if _, err := e.d.Exec(`UPDATE settings SET value = ? WHERE key = 'access.mode'`, mode); err != nil {
			t.Fatal(err)
		}
		if got, err := e.acc.Mode(ctx); err != nil || got != mode {
			t.Fatalf("mode %q %v, want %q", got, err, mode)
		}
	}
	// Password mode: the session's user is the viewer
	setMode(auth.ModePassword)
	if got := lang("password, user 2's session", c2); got != "viewer" {
		t.Errorf("password mode, a session: the %s's language", got)
	}
	if got := lang("password, anonymous", nil); got != "owner" {
		t.Errorf("password mode, anonymous: the %s's language", got)
	}
	// Open mode: no logins, so no viewer, whatever cookie is left over
	setMode(auth.ModeOpen)
	if got := lang("open, left-over session", c2); got != "owner" {
		t.Errorf("open mode, a left-over session cookie: the %s's language", got)
	}
}
