package web

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugin/plugintest"
	"github.com/allister/allister/internal/settings"
)

// The user scope tests: a second user (made through the real Accounts and
// invite flow, see userTwoEnv; a few older tests insert a row and a session
// directly with addUser) walks the routes against user 1's data and must see
// and change nothing of it.

// secretMark is in every name of user 1's fixture (titles, list, tag,
// series, goal, person, import file, cover); no response to user 2 may
// contain it.
const secretMark = "u1secret"

// addUser inserts user id.
func (e *env) addUser(t *testing.T, id int64) {
	t.Helper()
	if _, err := e.d.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-03T00:00:00Z')`, id); err != nil {
		t.Fatal(err)
	}
}

// sessionOf returns a session cookie of user id.
func (e *env) sessionOf(t *testing.T, id int64) *http.Cookie {
	t.Helper()
	tok, err := e.acc.CreateSession(context.Background(), id, "t")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookieName, Value: tok}
}

// as serves a request with cookie c (a page request for GET).
func (e *env) as(c *http.Cookie, method, target string, form url.Values) *httptest.ResponseRecorder {
	var r *http.Request
	if method == http.MethodGet {
		r = htmlReq(target)
	} else {
		r = formReq(method, target, form)
	}
	if c != nil {
		r.AddCookie(c)
	}
	return e.serve(r)
}

// userOneFixture is user 1's data the scope tests point user 2 at.
type userOneFixture struct {
	show, book       int64 // a tv show with an upcoming airing, a finished book
	run              int64 // the book's run
	list, tag, goal  int64
	person           int64
	seriesUID        string
	showSID, bookSID string // source ids
}

// seedUserOne fills user 1's library: two plugins, entries, a run, a cover,
// credits, a list, a tag, a series, a goal and an import, every name
// carrying secretMark.
func seedUserOne(t *testing.T, e *env) *userOneFixture {
	t.Helper()
	ctx := context.Background()
	f := &userOneFixture{showSID: "u1s", bookSID: "u1b"}
	f.show = e.addFixture(t, "tv", "show", tvShow(f.showSID, "U1Secret Show"), library.Entry{Status: library.Active})
	f.book = e.addFixture(t, "book", "book", bookItem(f.bookSID, "U1Secret Book"),
		library.Entry{Status: library.Completed, Rating: ip(8), StartedOn: day(2026, 1, 1), FinishedOn: day(2026, 1, 1)})
	if err := e.lib.SaveSchedule(ctx, f.show, []library.Airing{{Number: 3, AirsAt: e.now.Add(2 * time.Hour)}}, *e.now); err != nil {
		t.Fatal(err)
	}
	runs, err := e.lib.Runs(ctx, f.book)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs %v %v", runs, err)
	}
	f.run = runs[0].ID
	if _, err := e.d.Exec(`UPDATE items SET cover_path = 'u1secret-cover.jpg' WHERE id = ?`, f.book); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SaveCredits(ctx, f.book, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p1", Name: "U1Secret Person"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.d.QueryRow(`SELECT id FROM people WHERE name = 'U1Secret Person'`).Scan(&f.person); err != nil {
		t.Fatal(err)
	}
	l, err := e.lib.CreateList(ctx, "U1Secret List")
	if err != nil {
		t.Fatal(err)
	}
	f.list = l.ID
	if err := e.lib.AddToCustomList(ctx, f.list, f.book); err != nil {
		t.Fatal(err)
	}
	if err := e.lib.SetEntryTags(ctx, f.book, []string{"u1secret-tag"}); err != nil {
		t.Fatal(err)
	}
	if err := e.d.QueryRow(`SELECT id FROM user_tags WHERE name = 'u1secret-tag'`).Scan(&f.tag); err != nil {
		t.Fatal(err)
	}
	ser, err := e.lib.CreateSeries(ctx, f.book, "U1Secret Series")
	if err != nil {
		t.Fatal(err)
	}
	f.seriesUID = ser.UID
	g, err := e.lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalFinished, Target: 2, Label: "U1Secret Goal"})
	if err != nil {
		t.Fatal(err)
	}
	f.goal = g.ID
	if _, err := e.d.Exec(`INSERT INTO imports(filename, state, total, plugin_id, importer_id, user_id) VALUES ('u1secret.csv', 'done', 1, 'book', 'books-csv', 1)`); err != nil {
		t.Fatal(err)
	}
	return f
}

// userOneDump renders every row that belongs to user 1 (root rows with
// user_id 1, child rows of user 1's items, runs, lists, series and imports,
// every settings key but user 2's, the jobs of no other user), sorted, for
// before/after checks. Sessions are left out: a request renews its own.
func userOneDump(t *testing.T, d *sql.DB) string {
	t.Helper()
	const u1Items = `(SELECT id FROM items WHERE user_id = 1)`
	where := map[string]string{
		"settings":             `key NOT GLOB 'u.2.*'`,
		"jobs":                 `COALESCE(json_extract(payload_json, '$.user_id'), 1) = 1`,
		"dismissed_duplicates": `item_a IN ` + u1Items,
		"list_items":           `list_id IN (SELECT id FROM lists WHERE user_id = 1)`,
		"series_fields":        `series_id IN (SELECT id FROM series WHERE user_id = 1)`,
		"series_parts":         `series_id IN (SELECT id FROM series WHERE user_id = 1)`,
		"run_progress":         `run_id IN (SELECT id FROM entry_runs WHERE item_id IN ` + u1Items + `)`,
		"unit_notes":           `run_id IN (SELECT id FROM entry_runs WHERE item_id IN ` + u1Items + `)`,
		"import_rows":          `import_id IN (SELECT id FROM imports WHERE user_id = 1)`,
	}
	skip := map[string]bool{"sessions": true, "sqlite_sequence": true, "goose_db_version": true}
	rows, err := d.Query(`SELECT m.name, group_concat(p.name, ',') FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' GROUP BY m.name ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string][]string{}
	var names []string
	for rows.Next() {
		var n, cols string
		if err := rows.Scan(&n, &cols); err != nil {
			t.Fatal(err)
		}
		tables[n] = strings.Split(cols, ",")
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, n := range names {
		if skip[n] {
			continue
		}
		cond, ok := where[n]
		if !ok {
			cond = "1"
			for _, c := range tables[n] {
				switch c {
				case "user_id":
					cond = "user_id = 1"
				case "item_id":
					if cond == "1" {
						cond = "item_id IN " + u1Items
					}
				}
			}
		}
		rs, err := d.Query(`SELECT * FROM "` + n + `" WHERE ` + cond)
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

// assertUserOneUnchanged compares user 1's rows with before.
func assertUserOneUnchanged(t *testing.T, d *sql.DB, before, what string) {
	t.Helper()
	assertDumpsEqual(t, before, userOneDump(t, d), what)
}

// assertDumpsEqual fails with the lines that differ between two dumps.
func assertDumpsEqual(t *testing.T, before, got, what string) {
	t.Helper()
	if got != before {
		a, b := strings.Split(before, "\n"), strings.Split(got, "\n")
		in := map[string]bool{}
		for _, l := range b {
			in[l] = true
		}
		var diff []string
		for _, l := range a {
			if !in[l] {
				diff = append(diff, "- "+l)
			}
		}
		was := map[string]bool{}
		for _, l := range a {
			was[l] = true
		}
		for _, l := range b {
			if !was[l] {
				diff = append(diff, "+ "+l)
			}
		}
		t.Fatalf("%s changed user 1's rows:\n%s", what, strings.Join(diff, "\n"))
	}
}

// userOneJobs reports enqueued jobs of user 1 (payload user_id 1).
var userOneJob = regexp.MustCompile(`"(user_id|UserID)":1[,}]`)

func (e *env) userOneJobs(t *testing.T) []string {
	t.Helper()
	e.jobs.mu.Lock()
	defer e.jobs.mu.Unlock()
	var out []string
	for _, j := range e.jobs.got {
		b, err := json.Marshal(j.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if userOneJob.Match(b) {
			out = append(out, j.Kind+" "+string(b))
		}
	}
	return out
}

// TestGuardAlwaysSetsUser: every request behind the guard carries a user:
// user 1 without an access store and in open mode, the session's user in
// password mode.
func TestGuardAlwaysSetsUser(t *testing.T) {
	probe := func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.UserID(r.Context())
		fmt.Fprintf(w, "%d %v", id, ok)
	}
	check := func(t *testing.T, h http.Handler, r *http.Request, want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != 200 || rec.Body.String() != want {
			t.Errorf("%s: %d %q, want %q", r.URL, rec.Code, rec.Body.String(), want)
		}
	}
	// no access store (tests of other features)
	e := newEnv(t)
	s, h := newServer(Deps{Settings: e.srv.deps.Settings, Registry: e.reg, Library: e.srv.deps.Library}, time.Now)
	s.mux.HandleFunc("GET /probe-user", probe)
	check(t, h, httptest.NewRequest(http.MethodGet, "/probe-user", nil), "1 true")

	e.srv.mux.HandleFunc("GET /probe-user", probe)
	check(t, e.h, httptest.NewRequest(http.MethodGet, "/probe-user", nil), "1 true") // open mode
	e.lock(t)
	e.addUser(t, 2)
	check(t, e.h, withCookie(httptest.NewRequest(http.MethodGet, "/probe-user", nil), e.login(t)), "1 true")
	check(t, e.h, withCookie(httptest.NewRequest(http.MethodGet, "/probe-user", nil), e.sessionOf(t, 2)), "2 true")
}

// TestCalendarFeedIsTheTokensUser: in password mode the feed under user 2's
// token is user 2's, not user 1's.
func TestCalendarFeedIsTheTokensUser(t *testing.T) {
	e := newFixtureEnv(t).env
	f := seedUserOne(t, e)
	e.lock(t)
	e.addUser(t, 2)
	ctx := context.Background()
	u2 := library.New(e.d, e.reg).For(2)
	show, err := u2.AddToList(ctx, "tv", "show", tvShow("u2s", "Second Show"), library.Entry{Status: library.Active})
	if err != nil {
		t.Fatal(err)
	}
	if err := u2.SaveSchedule(ctx, show, []library.Airing{{Number: 4, AirsAt: e.now.Add(3 * time.Hour)}}, *e.now); err != nil {
		t.Fatal(err)
	}
	tok2, err := e.acc.NewCalendarToken(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	tok1, err := e.acc.CalendarToken(ctx, auth.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	e.jobs.got = nil
	rec := e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics?token="+url.QueryEscape(tok2), nil))
	if rec.Code != 200 {
		t.Fatalf("user 2's feed: %d", rec.Code)
	}
	b := rec.Body.String()
	mustContain(t, b, "SUMMARY:Second Show — Episode 4")
	if strings.Contains(strings.ToLower(b), secretMark) || strings.Contains(b, "UID:"+idStr(f.show)+"-") {
		t.Errorf("user 2's feed shows user 1's releases:\n%s", b)
	}
	if j := e.userOneJobs(t); len(j) > 0 {
		t.Errorf("user 2's feed enqueued user 1's jobs: %v", j)
	}
	rec = e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics?token="+url.QueryEscape(tok1), nil))
	b = rec.Body.String()
	mustContain(t, b, "UID:"+idStr(f.show)+"-3@allister")
	mustNotContain(t, b, "Second Show")
}

// userTwoEnv is an Accounts-mode fixture env with user 1's data (the admin)
// and a session of user 2, made through the real flow: the owner switches
// Accounts on and invites user 2, who accepts the invite.
func userTwoEnv(t *testing.T) (*env, *userOneFixture, *http.Cookie) {
	t.Helper()
	fe, f, c1 := accountsEnv(t)
	return fe.env, f, inviteUser(t, fe.env, c1, "Second")
}

// TestUserTwoSessionSeesNothingOfUserOne: user 2's pages show none of user
// 1's titles, lists, tags, series, goals, people, imports or covers.
func TestUserTwoSessionSeesNothingOfUserOne(t *testing.T) {
	e, _, c2 := userTwoEnv(t)
	for _, target := range []string{"/", "/tv", "/book", "/stats", "/review/2026", "/calendar", "/settings/tags", "/lists",
		"/goals", "/settings/import", "/book/attention", "/book/duplicates", "/settings/plugins/book", "/book?view=series", "/tv?q=Secret"} {
		rec := e.as(c2, "GET", target, nil)
		if rec.Code != 200 {
			t.Errorf("GET %s as user 2: %d", target, rec.Code)
			continue
		}
		if b := strings.ToLower(rec.Body.String()); strings.Contains(b, secretMark) {
			t.Errorf("GET %s as user 2 shows user 1's data", target)
		}
	}
	// user 1 still sees its own
	c1 := e.sessionOf(t, 1)
	for _, target := range []string{"/book", "/lists", "/settings/tags", "/goals", "/settings/import"} {
		if b := strings.ToLower(e.as(c1, "GET", target, nil).Body.String()); !strings.Contains(b, secretMark) {
			t.Errorf("GET %s as user 1 lost its data", target)
		}
	}
	// the backup download is user 2's library
	rec := e.as(c2, "GET", "/settings/backup/download", nil)
	if rec.Code != 200 {
		t.Fatalf("download: %d", rec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if strings.Contains(strings.ToLower(string(b)), secretMark) {
			t.Errorf("user 2's backup %s holds user 1's data", zf.Name)
		}
	}
}

// TestOtherUsersIDsAnswerNotFound: user 2 naming user 1's ids gets
// not-found and changes nothing.
func TestOtherUsersIDsAnswerNotFound(t *testing.T) {
	e, f, c2 := userTwoEnv(t)
	ctx := context.Background()
	u2 := library.New(e.d, e.reg).For(2)
	own, err := u2.AddToList(ctx, "book", "book", bookItem("u2b", "Second Book"), library.Entry{Status: library.Active})
	if err != nil {
		t.Fatal(err)
	}
	ownList, err := u2.CreateList(ctx, "Second List")
	if err != nil {
		t.Fatal(err)
	}
	before := userOneDump(t, e.d)
	item, run, list := idStr(f.book), idStr(f.run), idStr(f.list)
	for _, tc := range []struct {
		method, target string
		form           url.Values
	}{
		{"GET", "/list/" + item + "/edit", nil},
		{"GET", "/list/" + item + "/runs/" + run + "/edit", nil},
		{"GET", "/list/" + item + "/runs/" + run + "/timeline", nil},
		{"GET", "/lists/" + list, nil},
		{"GET", "/book/series/" + f.seriesUID, nil},
		{"GET", "/people/" + idStr(f.person), nil},
		{"POST", "/list/" + item + "/increment", url.Values{}},
		{"POST", "/list/" + item + "/watched", url.Values{}},
		{"POST", "/list/" + item + "/edit", url.Values{"status": {"dropped"}, "notes": {"x"}}},
		{"POST", "/list/" + item + "/remove", url.Values{}},
		{"POST", "/list/" + item + "/runs", url.Values{}},
		{"POST", "/list/" + item + "/runs/" + run + "/delete", url.Values{}},
		{"POST", "/list/" + item + "/runs/" + run + "/notes/pages/1", url.Values{"body": {"x"}}},
		{"POST", "/list/" + item + "/lists", url.Values{"shown": {idStr(ownList.ID)}, "member": {idStr(ownList.ID)}}},
		{"POST", "/lists/" + list, url.Values{"name": {"Taken"}}},
		{"POST", "/lists/" + list + "/delete", url.Values{}},
		{"POST", "/lists/" + list + "/items", url.Values{"item": {idStr(own)}}},
		{"POST", "/lists/" + list + "/items/" + item + "/delete", url.Values{}},
		{"POST", "/settings/tags/" + idStr(f.tag), url.Values{"name": {"taken"}}},
		{"POST", "/settings/tags/" + idStr(f.tag) + "/delete", url.Values{}},
		{"POST", "/goals/" + idStr(f.goal) + "/delete", url.Values{}},
		{"POST", "/book/series/" + f.seriesUID + "/rename", url.Values{"title": {"Taken"}}},
		{"POST", "/book/series/" + f.seriesUID + "/delete", url.Values{}},
		{"POST", "/book/attention/" + item, url.Values{"problem": {"no-cover"}}},
	} {
		rec := e.as(c2, tc.method, tc.target, tc.form)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s as user 2: %d, want 404", tc.method, tc.target, rec.Code)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), secretMark) {
			t.Errorf("%s %s as user 2 shows user 1's data", tc.method, tc.target)
		}
	}
	// links from user 2's own rows to user 1's are refused too
	for _, tc := range []struct {
		target string
		form   url.Values
	}{
		{"/list/" + idStr(own) + "/lists", url.Values{"shown": {list}, "member": {list}}},
		{"/lists/" + idStr(ownList.ID) + "/items", url.Values{"item": {item}}},
		{"/book/bulk", url.Values{"ids": {item}, "action": {"remove"}, "confirm": {"1"}}},
		{"/book/merge", url.Values{"keep": {idStr(own)}, "drop": {item}, "a": {idStr(own)}, "b": {item}}},
	} {
		rec := e.as(c2, "POST", tc.target, tc.form)
		if rec.Code >= 500 || strings.Contains(strings.ToLower(rec.Body.String()), secretMark) {
			t.Errorf("POST %s as user 2: %d %s", tc.target, rec.Code, rec.Body.String())
		}
	}
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM list_items WHERE list_id = ?`, ownList.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("user 2's list holds %d items (%v), want none of user 1's", n, err)
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's requests")
	if j := e.userOneJobs(t); len(j) > 0 {
		t.Errorf("user 2 enqueued user 1's jobs: %v", j)
	}
}

// TestNoUserSeesNothing: a request that reaches the handlers without a user
// (the guard bypassed) reads nothing and writes nothing.
func TestNoUserSeesNothing(t *testing.T) {
	e := newFixtureEnv(t).env
	f := seedUserOne(t, e)
	before := userOneDump(t, e.d)
	serveRaw := func(r *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		e.srv.mux.ServeHTTP(rec, r)
		return rec
	}
	for _, target := range []string{"/book", "/tv", "/lists", "/settings/tags", "/goals"} {
		rec := serveRaw(htmlReq(target))
		if strings.Contains(strings.ToLower(rec.Body.String()), secretMark) {
			t.Errorf("GET %s without a user shows user 1's data (%d)", target, rec.Code)
		}
	}
	for _, tc := range []struct {
		target string
		form   url.Values
	}{
		{"/list/" + idStr(f.book) + "/increment", url.Values{}},
		{"/list/" + idStr(f.book) + "/edit", url.Values{"status": {"dropped"}}},
		{"/lists", url.Values{"name": {"Nobody's"}}},
		{"/settings/tags/" + idStr(f.tag) + "/delete", url.Values{}},
		{"/goals/" + idStr(f.goal) + "/delete", url.Values{}},
		{"/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}},
	} {
		rec := serveRaw(formReq("POST", tc.target, tc.form))
		if rec.Code < 400 {
			t.Errorf("POST %s without a user: %d, want a refusal", tc.target, rec.Code)
		}
	}
	assertUserOneUnchanged(t, e.d, before, "requests without a user")
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM lists WHERE name = 'Nobody''s'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a list without a user: %d %v", n, err)
	}
}

// routeTarget fills a route pattern with user 1's ids. Settings > Users ids
// become "1" (the admin's own user and invite) and an invite {token} "x", so
// user 2's walk aims at the admin.
func routeTarget(pattern string, f *userOneFixture) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	seg := strings.Split(strings.TrimPrefix(path, "/"), "/")
	plugin := ""
	if len(seg) > 0 && (seg[0] == "tv" || seg[0] == "book") {
		plugin = seg[0]
	}
	for i, s := range seg {
		prev := ""
		if i > 0 {
			prev = seg[i-1]
		}
		switch {
		case s == "{$}":
			seg[i] = ""
		case strings.HasSuffix(s, "...}"):
			seg[i] = "x"
		case s == "{source}":
			seg[i] = map[string]string{"tv": "tvdata", "book": "books", "": "tvdata"}[plugin]
		case s == "{id}":
			switch {
			case plugin != "": // a source id
				seg[i] = map[string]string{"tv": f.showSID, "book": f.bookSID}[plugin]
			case prev == "list":
				seg[i] = idStr(f.book)
			case prev == "lists":
				seg[i] = idStr(f.list)
			case prev == "goals":
				seg[i] = idStr(f.goal)
			case prev == "tags":
				seg[i] = idStr(f.tag)
			case prev == "people":
				seg[i] = idStr(f.person)
			case prev == "plugins":
				seg[i] = "book"
			default:
				seg[i] = "1"
			}
		case s == "{uid}":
			seg[i] = f.seriesUID
		case s == "{run}":
			seg[i] = idStr(f.run)
		case s == "{item}":
			seg[i] = idStr(f.book)
		case s == "{key}":
			seg[i] = "pages"
		case s == "{year}":
			seg[i] = "2026"
		case s == "{username}": // user 1's profile (private in the walks)
			seg[i] = "Owner"
		case strings.HasPrefix(s, "{"):
			seg[i] = "x"
		}
	}
	path = "/" + strings.Join(seg, "/")
	if strings.HasSuffix(path, "/") && path != "/" {
		path += "x"
	}
	return method, path
}

// walkSkipped are the routes no walk requests: the login and the logouts
// (they end the walking session). The instance switches on Settings >
// Security are walked: they are admin-only and answer 404 to anyone else.
var walkSkipped = map[string]bool{"POST /login": true, "POST /logout": true, "POST /logout/all": true}

// adminRoutes are the instance switches and Settings > Users, which only
// the admin reaches: user 2's walk must get 404 from each.
var adminRoutes = map[string]bool{"POST /settings/security/enable": true, "POST /settings/security/disable": true,
	"POST /settings/security/accounts": true, "POST /settings/security/accounts/off": true, "POST /settings/backup/cleanup": true,
	"GET /settings/users": true, "POST /settings/users": true, "POST /settings/users/{id}/password": true,
	"POST /settings/users/{id}/delete": true, "POST /settings/users/invites": true, "POST /settings/users/invites/{id}/cancel": true}

// walkRoutes requests every route of e with user 1's ids in the path, the
// query and the form through serve; no response may show user 1's data or
// answer 5xx, and user 1's rows stay as they were.
func walkRoutes(t *testing.T, e *env, f *userOneFixture, who string, serve func(method, target string, form url.Values) *httptest.ResponseRecorder) {
	t.Helper()
	// user 1's profile stays private in the walks (both switches off), so
	// the secretMark check covers /u/ and /p/ too
	if p, err := e.acc.Profile(context.Background(), auth.OwnerID); err != nil || p.Accounts || p.Link != "" {
		t.Fatalf("user 1's profile switches are on in the walk: %+v %v", p, err)
	}
	before := userOneDump(t, e.d)
	ids := url.Values{}
	for _, k := range []string{"id", "item", "ids", "a", "b", "keep", "drop", "items", "parent", "link", "series", "list", "lists", "member", "shown", "goal", "tag", "run"} {
		ids[k] = []string{idStr(f.book), idStr(f.show), idStr(f.list)}
	}
	ids.Set("uid", f.seriesUID)
	ids.Set("q", "Secret")
	ids.Set("plugin", "book")
	ids.Set("confirm", "1")
	walked := 0
	for _, p := range e.srv.mux.patterns {
		if walkSkipped[p] {
			continue
		}
		method, path := routeTarget(p, f)
		target := path
		var form url.Values
		if method == http.MethodGet {
			target += "?" + ids.Encode()
		} else {
			form = ids
		}
		rec := serve(method, target, form)
		walked++
		if loc := rec.Header().Get("Location"); strings.HasPrefix(loc, "/login") || rec.Header().Get("HX-Redirect") != "" && strings.HasPrefix(rec.Header().Get("HX-Redirect"), "/login") {
			t.Fatalf("%s logged %s out", p, who)
		}
		if rec.Code >= 500 {
			t.Errorf("%s as %s: %d %s", p, who, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		if adminRoutes[p] && who == "user 2" && rec.Code != http.StatusNotFound {
			t.Errorf("%s as %s: %d, want 404", p, who, rec.Code)
		}
		// /u/Owner while private and the unknown link /p/x: the 404 (a
		// /u/ route reached without a user: the router's 401)
		if strings.HasPrefix(path, "/u/") || strings.HasPrefix(path, "/p/") {
			if rec.Code != http.StatusNotFound && (who != "no user" || !strings.HasPrefix(path, "/u/") || rec.Code != http.StatusUnauthorized) {
				t.Errorf("%s as %s: %d, want 404", p, who, rec.Code)
			}
		}
		body := strings.ToLower(rec.Body.String() + rec.Header().Get("Location"))
		if strings.Contains(body, secretMark) {
			t.Errorf("%s as %s shows user 1's data", p, who)
		}
		for _, link := range []string{"/list/" + idStr(f.book) + "/", "/lists/" + idStr(f.list) + `"`, "/series/" + f.seriesUID} {
			if strings.Contains(rec.Body.String(), link) && !strings.Contains(target, link) {
				t.Errorf("%s as %s links user 1's %s", p, who, link)
			}
		}
	}
	if walked < 100 {
		t.Fatalf("walked only %d routes", walked)
	}
	for _, p := range []string{"GET /settings/security", "POST /settings/security/calendar"} {
		if !slices.Contains(e.srv.mux.patterns, p) {
			t.Errorf("the walk misses %s", p)
		}
	}
	assertUserOneUnchanged(t, e.d, before, who+"'s walk")
	if j := e.userOneJobs(t); len(j) > 0 {
		t.Errorf("%s enqueued user 1's jobs: %v", who, j)
	}
}

// TestUserTwoWalksEveryRoute: user 2 walks every route against user 1's
// data.
func TestUserTwoWalksEveryRoute(t *testing.T) {
	e, f, c2 := userTwoEnv(t)
	for p := range adminRoutes {
		if !slices.Contains(e.srv.mux.patterns, p) {
			t.Errorf("admin route %s is not mounted", p)
		}
	}
	walkRoutes(t, e, f, "user 2", func(method, target string, form url.Values) *httptest.ResponseRecorder {
		return e.as(c2, method, target, form)
	})
}

// TestNoUserWalksEveryRoute: every route reached without a user (the
// router without the guard) answers without a 5xx and shows and changes
// nothing of user 1.
func TestNoUserWalksEveryRoute(t *testing.T) {
	e := newFixtureEnv(t).env
	f := seedUserOne(t, e)
	walkRoutes(t, e, f, "no user", func(method, target string, form url.Values) *httptest.ResponseRecorder {
		var r *http.Request
		if method == http.MethodGet {
			r = htmlReq(target)
		} else {
			r = formReq(method, target, form)
		}
		rec := httptest.NewRecorder()
		e.srv.mux.ServeHTTP(rec, r)
		return rec
	})
}

// ownerCtx is a context acting for user 1, as the guard sets it (for tests
// that call the handlers' helpers directly).
func ownerCtx() context.Context { return auth.WithUser(context.Background(), auth.OwnerID) }

// asOwner is r acting for user 1.
func asOwner(r *http.Request) *http.Request { return r.WithContext(ownerCtx()) }

// TestRootsOnlyInHelpers: the library and settings roots (Deps.Library,
// Deps.Settings) are used only by libFor and setFor, the server's wiring and
// the instance-wide image sweep; every handler reaches a user's data through
// the request's user. A nil check is fine anywhere.
func TestRootsOnlyInHelpers(t *testing.T) {
	allowed := map[string]bool{
		"server.go:libFor": true, "server.go:setFor": true, "server.go:newServer": true,
		"server.go:adminSettings": true, "cleanup.go:postBackupCleanup": true, "plugins.go:emptyRegistry": true,
		// the profile owner's library and settings, behind read-only
		// interfaces (see profileOf): a deliberate second entry
		"profile.go:profileOf": true,
	}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			nilChecked := map[ast.Expr]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if b, ok := n.(*ast.BinaryExpr); ok && (b.Op == token.EQL || b.Op == token.NEQ) {
					if id, ok := b.Y.(*ast.Ident); ok && id.Name == "nil" {
						nilChecked[b.X] = true
					}
				}
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Library" && sel.Sel.Name != "Settings") || nilChecked[sel] {
					return true
				}
				if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "deps" || isIdent(sel.X, "deps") {
					where := name + ":" + fn.Name.Name
					seen[where] = true
					if !allowed[where] {
						t.Errorf("%s uses the %s root (%s); use libFor/setFor", where, sel.Sel.Name, fset.Position(sel.Pos()))
					}
				}
				return true
			})
		}
	}
	for where := range allowed {
		if !seen[where] {
			t.Errorf("allowed %s no longer uses a root: drop it from the list", where)
		}
	}
}

// TestRegistryOnlyInPluginsFor: handlers reach a user's plugin switches
// only through pluginsFor, so no handler can read another user's.
func TestRegistryOnlyInPluginsFor(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		errs, saw := registryUses(fset, name, f)
		for _, e := range errs {
			t.Error(e)
		}
		seen = seen || saw
	}
	if !seen {
		t.Error("pluginsFor no longer calls Registry.For")
	}
}

// TestRegistryUsesSeesAliases: the Registry.For guard also catches a
// registry reached through a variable, a parameter or a method value, not
// only the literal s.deps.Registry.For(...) chain.
func TestRegistryUsesSeesAliases(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		bad       bool
	}{
		{"literal chain", `func (s *server) a() { s.deps.Registry.For(2) }`, true},
		{"variable", `func (s *server) a() { reg := s.deps.Registry; reg.For(2) }`, true},
		{"argument", `func (s *server) a() { use(s.deps.Registry) }`, true},
		{"method value", `func (s *server) a() { f := s.deps.Registry.For; f(2) }`, true},
		{"parameter", `func a(r *plugin.Registry) { r.For(2) }`, true},
		{"field", `type holder struct{ r *plugin.Registry }`, true},
		{"new registry", `func a() { plugin.NewRegistry(nil) }`, true},
		{"manifest lookup", `func (s *server) a() { s.deps.Registry.Manifest("x"); s.deps.Registry.Manifests() }`, false},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", "package web\n"+tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		errs, _ := registryUses(fset, "x.go", f)
		if bad := len(errs) > 0; bad != tc.bad {
			t.Errorf("%s: flagged %v (%v), want %v", tc.name, bad, errs, tc.bad)
		}
	}
}

// registryUses lists the uses of the plugin registry in file name that could
// reach a user's switches other than through pluginsFor (and profileOf, the
// profile owner's): Registry.For anywhere else, the registry handed on as a
// value (an alias would hide a later For), and the registry type or a new
// registry outside the Deps field and emptyRegistry. saw reports whether
// pluginsFor calls Registry.For.
func registryUses(fset *token.FileSet, name string, f *ast.File) (errs []string, saw bool) {
	parents := map[ast.Node]ast.Node{}
	funcs := map[ast.Node]string{} // node -> enclosing top-level func name
	var stack []ast.Node
	cur := ""
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if fn, ok := n.(*ast.FuncDecl); ok {
			cur = fn.Name.Name
		} else if _, ok := n.(ast.Decl); ok {
			cur = ""
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		funcs[n] = cur
		stack = append(stack, n)
		return true
	})
	where := func(n ast.Node) string { return name + ":" + funcs[n] }
	for n := range parents {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		at := fset.Position(sel.Pos())
		if isIdent(sel.X, "plugin") {
			switch {
			case sel.Sel.Name == "Registry" && (where(sel) == "server.go:" || where(sel) == "plugins.go:emptyRegistry"):
			case sel.Sel.Name == "NewRegistry" && where(sel) == "plugins.go:emptyRegistry":
			case sel.Sel.Name == "Registry" || sel.Sel.Name == "NewRegistry":
				errs = append(errs, fmt.Sprintf("%s names plugin.%s (%s); use pluginsFor", where(sel), sel.Sel.Name, at))
			}
			continue
		}
		if sel.Sel.Name != "Registry" {
			continue
		}
		method, ok := parents[sel].(*ast.SelectorExpr)
		switch {
		case ok && method.X == sel && method.Sel.Name != "For":
			// a lookup of the manifests: no user's switches
		case ok && method.X == sel && where(sel) == "server.go:pluginsFor":
			saw = true
		case ok && method.X == sel && where(sel) == "profile.go:profileOf":
			// the profile owner's enabled plugins (see profileOf)
		case ok && method.X == sel:
			errs = append(errs, fmt.Sprintf("%s calls Registry.For (%s); use pluginsFor", where(sel), at))
		case where(sel) == "server.go:newServer":
			// the default for a missing registry
		default:
			errs = append(errs, fmt.Sprintf("%s uses the registry as a value (%s); call its methods in place", where(sel), at))
		}
	}
	return errs, saw
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// TestAdminRoutesAnswer404ToUsers: Settings > Users cannot be
// reached by another user in Accounts mode: 404, nothing changes.
func TestAdminRoutesAnswer404ToUsers(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	if rec := e.uploadFont("Mine", "m.woff2", testWoff2(t), "Cookie", c1.String()); rec.Code != 303 {
		t.Fatalf("the admin's font upload: %d", rec.Code)
	}
	c2 := inviteUser(t, e, c1, "Second")
	before := userOneDump(t, e.d)
	for _, tc := range []struct {
		target string
		form   url.Values
	}{
		{"/settings/users", url.Values{"username": {"Third"}, "password": {annaPassword}, "confirm": {annaPassword}}},
		{"/settings/users/1/password", url.Values{"password": {annaPassword}, "confirm": {annaPassword}}},
		{"/settings/users/1/delete", url.Values{"confirm": {"Owner"}}},
		{"/settings/users/invites", url.Values{}},
		{"/settings/users/invites/1/cancel", url.Values{}},
	} {
		if rec := e.as(c2, "POST", tc.target, tc.form); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s as user 2: %d, want 404", tc.target, rec.Code)
		}
	}
	if rec := e.as(c2, "GET", "/settings/users", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /settings/users as user 2: %d, want 404", rec.Code)
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's owner-only requests")
	if !e.reg.For(1).IsEnabled("book") || len(e.fonts(t)) != 1 || e.userCount(t) != 2 {
		t.Fatalf("user 2 changed the owner's: book %v, fonts %d, users %d", e.reg.For(1).IsEnabled("book"), len(e.fonts(t)), e.userCount(t))
	}
	if _, err := e.acc.Login(context.Background(), "owner", testPassword); err != nil {
		t.Fatalf("the admin's password: %v", err)
	}
	// the owner still can
	if rec := e.as(c1, "POST", "/settings/plugins/book", url.Values{"enabled": {"0"}}); rec.Code >= 400 || e.reg.For(1).IsEnabled("book") {
		t.Fatalf("owner's toggle: %d, enabled %v", rec.Code, e.reg.For(1).IsEnabled("book"))
	}
}

// TestBackupAppearanceIsTheUsers: each user's backup carries their own
// appearance and fonts, and a merge restore writes them into the restoring
// user's account only.
func TestBackupAppearanceIsTheUsers(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	if rec := e.uploadFont("Mine", "m.woff2", testWoff2(t), "Cookie", c1.String()); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	if rec := e.as(c1, "POST", "/settings/appearance/preset", url.Values{"preset": {"sand"}}); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	c2 := inviteUser(t, e, c1, "Second")
	if rec := e.as(c2, "POST", "/settings/appearance/preset", url.Values{"preset": {"paper"}}); rec.Code != 303 {
		t.Fatal(rec.Code)
	}
	download := func(c *http.Cookie) []byte {
		t.Helper()
		rec := e.as(c, "GET", "/settings/backup/download", nil)
		if rec.Code != 200 {
			t.Fatalf("download: %d", rec.Code)
		}
		return rec.Body.Bytes()
	}
	owners := download(c1)
	if head, _, names := backupJSON(t, owners); fmt.Sprint(head["appearance"].(map[string]any)["preset"]) != "sand" || !strings.Contains(strings.Join(names, " "), "fonts/") {
		t.Fatalf("the admin's backup: %v %v", head["appearance"], names)
	}
	head, _, names := backupJSON(t, download(c2))
	app, _ := head["appearance"].(map[string]any)
	if fs, _ := app["fonts"].([]any); app == nil || app["preset"] != "paper" || len(fs) != 0 || strings.Contains(strings.Join(names, " "), "fonts/") {
		t.Errorf("user 2's backup: %v %v", head["appearance"], names)
	}
	restore := func(c *http.Cookie, data []byte) {
		t.Helper()
		body, ct := multipartBody(t, nil, &upload{field: "file", filename: "b.zip", ctype: "application/zip", data: data})
		req := httptest.NewRequest(http.MethodPost, "/settings/backup/restore", body)
		req.Header.Set("Content-Type", ct)
		req.AddCookie(c)
		if rec := e.serve(req); rec.Code != 200 {
			t.Fatalf("merge restore: %d %s", rec.Code, rec.Body.String())
		}
	}
	// user 3 has no appearance of their own: the admin's backup gives them
	// sand and the font; user 2 keeps paper and gets the font
	c3 := inviteUser(t, e, c1, "Third")
	// user 1's rows and the instance's, without user 3's settings (the dump
	// leaves out only user 2's)
	dump := func() string {
		var kept []string
		for _, line := range strings.Split(userOneDump(t, e.d), "\n") {
			if !strings.HasPrefix(line, "settings: key=u.3.") {
				kept = append(kept, line)
			}
		}
		return strings.Join(kept, "\n")
	}
	before := dump()
	restore(c3, owners)
	restore(c2, owners)
	if after := dump(); after != before {
		t.Fatalf("users 2 and 3 restoring the admin's backup changed user 1's rows:\n%s\n---\n%s", before, after)
	}
	ctx := context.Background()
	for uid, want := range map[int64]string{2: "paper", 3: "sand"} {
		if p, _, err := e.setStore.For(uid).Get(ctx, appearance.KeyPreset); err != nil || p != want {
			t.Errorf("user %d's preset %q (%v), want %q", uid, p, err, want)
		}
		fs, err := e.srv.appearances.For(uid).Fonts().List(ctx)
		if err != nil || len(fs) != 1 || fs[0].Name != "Mine" {
			t.Errorf("user %d's fonts %+v (%v)", uid, fs, err)
		}
		if res := e.srv.appearances.For(uid).Resolved(ctx); res.Preset != want {
			t.Errorf("user %d's resolved preset %q, want %q", uid, res.Preset, want)
		}
	}
	if fs := e.fonts(t); len(fs) != 1 {
		t.Fatalf("the admin's fonts: %+v", fs)
	}
}

// TestSourceKeysArePerUser: every user sets, sees and removes only their
// own source key; one user's key never shows as configured for another, and
// a user's plugin switch changes only their own plugins.
func TestSourceKeysArePerUser(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	before := userOneDump(t, e.d)
	if rec := e.as(c2, "POST", "/settings/plugins/tvdata/key", url.Values{"key": {"u2-key"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's key: %d %s", rec.Code, rec.Body.String())
	}
	// the plugin switch is user 2's own
	if rec := e.as(c2, "POST", "/settings/plugins/book", url.Values{"enabled": {"0"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's switch: %d", rec.Code)
	}
	if e.reg.For(2).IsEnabled("book") || !e.reg.For(1).IsEnabled("book") {
		t.Fatalf("book: user 2 %v user 1 %v", e.reg.For(2).IsEnabled("book"), e.reg.For(1).IsEnabled("book"))
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's key and switch")
	ctx := context.Background()
	if k, err := e.setStore.For(2).SourceKey(ctx, "tvdata"); err != nil || k != "u2-key" {
		t.Fatalf("user 2's stored key %q %v", k, err)
	}
	if k, err := e.setStore.For(1).SourceKey(ctx, "tvdata"); err != nil || k != "" {
		t.Fatalf("user 1's stored key %q %v", k, err)
	}
	b1 := e.as(c1, "GET", "/settings/plugins", nil).Body.String()
	mustNotContain(t, b1, "A key is configured.", "u2-key")
	b2 := e.as(c2, "GET", "/settings/plugins", nil).Body.String()
	mustContain(t, b2, "A key is configured.", `name="remove" value="1"`)
	mustNotContain(t, b2, "u2-key", "Your admin manages these settings.")

	// the admin's key is the admin's: user 2 removing theirs leaves it
	if rec := e.as(c1, "POST", "/settings/plugins/tvdata/key", url.Values{"key": {"u1-key"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 1's key: %d", rec.Code)
	}
	if rec := e.as(c2, "POST", "/settings/plugins/tvdata/key", url.Values{"remove": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's remove: %d", rec.Code)
	}
	if k, _ := e.setStore.For(1).SourceKey(ctx, "tvdata"); k != "u1-key" {
		t.Fatalf("user 1's key after user 2's remove: %q", k)
	}
	if k, _ := e.setStore.For(2).SourceKey(ctx, "tvdata"); k != "" {
		t.Fatalf("user 2's key after their remove: %q", k)
	}
	mustNotContain(t, e.as(c2, "GET", "/settings/plugins", nil).Body.String(), "A key is configured.", "u1-key")
}

// userKeySource is the TV fixture's source resolving its key as the real
// plugins do (cmd/allister's userCredential): the stored key of the user in
// ctx, else "env"; without a user only "env". It records every key used.
type userKeySource struct {
	*plugintest.FakeSource
	root *settings.Store // set once the env exists
	mu   sync.Mutex
	used []string
}

func (s *userKeySource) key(ctx context.Context) string {
	k := "env"
	if uid, ok := auth.UserID(ctx); ok && uid > 0 {
		if v, err := s.root.For(uid).SourceKey(ctx, "tvdata"); err == nil && v != "" {
			k = v
		}
	}
	s.mu.Lock()
	s.used = append(s.used, k)
	s.mu.Unlock()
	return k
}

func (s *userKeySource) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Compact(slices.Clone(s.used))
}

func (s *userKeySource) Search(ctx context.Context, kind, q string) ([]plugin.ItemSummary, error) {
	s.key(ctx)
	return s.FakeSource.Search(ctx, kind, q)
}

func (s *userKeySource) Details(ctx context.Context, kind, id string) (plugin.ItemData, error) {
	s.key(ctx)
	return s.FakeSource.Details(ctx, kind, id)
}

// TestSourceCallsUseTheRequestUsersKey: a search and an add by user 2 reach
// the source with user 2 in ctx, so the source uses user 2's key, never the
// admin's; the admin's calls use the admin's.
func TestSourceCallsUseTheRequestUsersKey(t *testing.T) {
	src := &userKeySource{FakeSource: &plugintest.FakeSource{
		Summaries: []plugin.ItemSummary{{Source: "tvdata", ID: "5", Kind: "show", Titles: ttl("The Show")}},
		Data:      tvShow("5", "The Show"),
	}}
	fe, _, c1 := accountsEnv(t, func(_, tv *plugintest.Plugin) { tv.Sources["tvdata"] = src })
	e := fe.env
	src.root = e.setStore
	c2 := inviteUser(t, e, c1, "Second")
	for c, k := range map[*http.Cookie]string{c1: "u1-key", c2: "u2-key"} {
		if rec := e.as(c, "POST", "/settings/plugins/tvdata/key", url.Values{"key": {k}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("key %s: %d", k, rec.Code)
		}
	}
	src.used = nil
	if rec := e.as(c2, "GET", "/tv/search?q=show", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "The Show") {
		t.Fatalf("user 2's search: %d", rec.Code)
	}
	if rec := e.as(c2, "POST", "/tv/tvdata/5/add", url.Values{"status": {"planned"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's add: %d %s", rec.Code, rec.Body.String())
	}
	if got := src.keys(); fmt.Sprint(got) != "[u2-key]" {
		t.Fatalf("user 2's calls used %v", got)
	}
	src.used = nil
	if rec := e.as(c1, "GET", "/tv/search?q=show", nil); rec.Code != http.StatusOK {
		t.Fatalf("user 1's search: %d", rec.Code)
	}
	if got := src.keys(); fmt.Sprint(got) != "[u1-key]" {
		t.Fatalf("user 1's calls used %v", got)
	}
}

// accountsEnv is a fixture env with user 1's data, switched to Accounts mode
// through Settings > Security from Open (admin "Owner" with testPassword). It
// returns the admin's session from that switch.
func accountsEnv(t *testing.T, mod ...func(book, tv *plugintest.Plugin)) (*fixtureEnv, *userOneFixture, *http.Cookie) {
	t.Helper()
	fe := newFixtureEnv(t, mod...)
	f := seedUserOne(t, fe.env)
	rec := fe.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Owner"}, "password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("switching Accounts on: %d %s", rec.Code, rec.Body.String())
	}
	if fe.mode(t) != auth.ModeAccounts {
		t.Fatal("not in Accounts mode")
	}
	return fe, f, sessionCookie(t, rec)
}

// inviteUser makes a user through the invite flow: the admin creates an
// invite on Settings > Users, an anonymous browser accepts it with username
// and annaPassword. It returns the new user's session.
func inviteUser(t *testing.T, e *env, admin *http.Cookie, username string) *http.Cookie {
	t.Helper()
	tok := e.invite(t, admin)
	rec := e.serve(formReq("POST", "/invite/"+tok, inviteForm(username, annaPassword)))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("accepting the invite: %d %s", rec.Code, rec.Body.String())
	}
	c := sessionCookie(t, rec)
	if uid, ok, err := e.acc.Session(context.Background(), c.Value); err != nil || !ok || uid == auth.OwnerID {
		t.Fatalf("the invited user's session: %d %v %v", uid, ok, err)
	}
	return c
}

// TestInvitedUserIsUserTwo: the walks' user 2 is a real account made
// through the invite, with id 2, not an admin.
func TestInvitedUserIsUserTwo(t *testing.T) {
	e, _, c2 := userTwoEnv(t)
	uid, ok, err := e.acc.Session(context.Background(), c2.Value)
	if err != nil || !ok || uid != 2 {
		t.Fatalf("session of %d (%v %v), want user 2", uid, ok, err)
	}
	users, err := e.acc.Users(context.Background())
	if err != nil || len(users) != 2 || users[1].ID != 2 || users[1].Username != "Second" || users[1].IsAdmin {
		t.Fatalf("users %+v %v", users, err)
	}
}

// TestAdminSeesCountsOnly: the admin sees how many entries user 2 has on
// Settings > Users and nothing else of user 2's: every GET route, with user
// 2's ids in the path and the query, shows none of user 2's names.
func TestAdminSeesCountsOnly(t *testing.T) {
	fe, f1, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	fe.tv.Data = tvShow("u2s", "u2secret Show")
	if rec := e.as(c2, "POST", "/tv/tvdata/u2s/add", url.Values{"status": {"active"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's add: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.as(c2, "POST", "/lists", url.Values{"name": {"u2secret List"}}); rec.Code >= 400 {
		t.Fatalf("user 2's list: %d %s", rec.Code, rec.Body.String())
	}
	// the source's own pages show what the source answers, not user 2's
	// stored item
	fe.tv.Data = tvShow("u2s", "Source Show")
	f2 := &userOneFixture{showSID: "u2s", bookSID: "u2s", seriesUID: "x"}
	if err := e.d.QueryRow(`SELECT id FROM items WHERE user_id = 2`).Scan(&f2.show); err != nil {
		t.Fatal(err)
	}
	if err := e.d.QueryRow(`SELECT id FROM lists WHERE user_id = 2 AND name = 'u2secret List'`).Scan(&f2.list); err != nil {
		t.Fatal(err)
	}
	f2.book, f2.goal, f2.tag, f2.person, f2.run = f2.show, f1.goal, f1.tag, f1.person, f1.run
	ids := url.Values{}
	for _, k := range []string{"id", "item", "ids", "a", "b", "list", "lists", "q"} {
		ids[k] = []string{idStr(f2.show), idStr(f2.list), "u2secret"}
	}
	walked := 0
	for _, p := range e.srv.mux.patterns {
		method, path := routeTarget(p, f2)
		if method != http.MethodGet {
			continue
		}
		rec := e.as(c1, method, path+"?"+ids.Encode(), nil)
		walked++
		if rec.Code >= 500 {
			t.Errorf("%s as the admin: %d", p, rec.Code)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), "u2secret") {
			t.Errorf("%s as the admin shows user 2's data", p)
		}
	}
	if walked < 40 {
		t.Fatalf("walked only %d GET routes", walked)
	}
	page := e.as(c1, "GET", "/settings/users", nil).Body.String()
	row := userSection(t, page, "2")
	mustContain(t, row, "Second", ">1<")
	mustNotContain(t, page, "u2secret")
}

// TestNewUserStartsEmpty: an invited user starts with an empty library and
// default settings, whatever the admin has.
func TestNewUserStartsEmpty(t *testing.T) {
	e, _, c2 := userTwoEnv(t)
	ctx := context.Background()
	if err := e.setStore.For(auth.OwnerID).SetTimeZone(ctx, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/", "/settings", "/settings/plugins/book", "/book", "/lists", "/goals", "/settings/tags"} {
		rec := e.as(c2, "GET", target, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s as the new user: %d", target, rec.Code)
		}
		if strings.Contains(strings.ToLower(rec.Body.String()), secretMark) {
			t.Errorf("GET %s as the new user shows user 1's data", target)
		}
	}
	mustContain(t, e.as(c2, "GET", "/settings", nil).Body.String(),
		`name="time_zone" value="" placeholder="`+settings.DefaultTimeZone()+`"`)
	rows, err := e.d.Query(`SELECT key FROM settings WHERE key GLOB 'u.2.*'`)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{"u.2.access.calendar_token"}) {
		t.Errorf("the new user's settings: %v, want only the calendar token", keys)
	}
	if counts, err := e.libStore.EntryCounts(ctx); err != nil || counts[2] != 0 {
		t.Errorf("entries %v %v", counts, err)
	}
	u2 := e.libStore.For(2)
	if ls, err := u2.Lists(ctx); err != nil || len(ls) != 0 {
		t.Errorf("lists %v %v", ls, err)
	}
	if tags, err := u2.UserTags(ctx); err != nil || len(tags) != 0 {
		t.Errorf("tags %v %v", tags, err)
	}
	if gs, err := u2.Goals(ctx, 2026); err != nil || len(gs) != 0 {
		t.Errorf("goals %v %v", gs, err)
	}
}

// TestDeletedUserWalkIsLoggedOut: once the admin deletes user 2 through
// Settings > Users, user 2's old session reaches nothing (every guarded GET
// lands on the login page), no row of user 2's is left and the admin's rows
// are as they were.
func TestDeletedUserWalkIsLoggedOut(t *testing.T) {
	fe, f, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	fe.tv.Data = tvShow("u2s", "Second Show")
	if rec := e.as(c2, "POST", "/tv/tvdata/u2s/add", url.Values{"status": {"active"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's add: %d", rec.Code)
	}
	for _, tc := range []struct {
		target string
		form   url.Values
	}{
		{"/lists", url.Values{"name": {"Second List"}}},
		{"/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}},
		{"/settings/users/invites", url.Values{}}, // refused: not the admin
	} {
		if rec := e.as(c2, "POST", tc.target, tc.form); rec.Code >= 500 {
			t.Fatalf("POST %s as user 2: %d", tc.target, rec.Code)
		}
	}
	// the admin's rows, without user 2's users row and the used invite
	// (its used_by goes with user 2)
	strip := func(dump string) string {
		var kept []string
		for _, line := range strings.Split(dump, "\n") {
			if !strings.HasPrefix(line, "users: id=2 ") && !strings.HasPrefix(line, "invites: ") {
				kept = append(kept, line)
			}
		}
		return strings.Join(kept, "\n")
	}
	before := strip(userOneDump(t, e.d))
	rec := e.as(c1, "POST", "/settings/users/2/delete", url.Values{"confirm": {"Second"}})
	mustContain(t, e.usersFollow(t, rec, c1).Body.String(), "Second and all their data were deleted.")
	walked := 0
	for _, p := range e.srv.mux.patterns {
		method, path := routeTarget(p, f)
		if method != http.MethodGet || publicPatterns[p] || p == calendarPattern {
			continue
		}
		rec := e.as(c2, method, path, nil)
		walked++
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("%s with the deleted user's session: %d %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	if walked < 40 {
		t.Fatalf("walked only %d GET routes", walked)
	}
	assertDumpsEqual(t, before, strip(userOneDump(t, e.d)), "deleting user 2")
	tables, err := e.d.Query(`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND p.name = 'user_id' ORDER BY m.name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	if err := tables.Close(); err != nil {
		t.Fatal(err)
	}
	if len(names) < 5 {
		t.Fatalf("only %v carry a user_id", names)
	}
	for _, n := range names {
		var c int
		if err := e.d.QueryRow(`SELECT COUNT(*) FROM "` + n + `" WHERE user_id = 2`).Scan(&c); err != nil || c != 0 {
			t.Errorf("%s: %d rows of user 2 left (%v)", n, c, err)
		}
	}
	// the invite user 2 came through stays used, without its user
	var used, usedBy int
	if err := e.d.QueryRow(`SELECT COUNT(used_at), COUNT(used_by) FROM invites`).Scan(&used, &usedBy); err != nil || used != 1 || usedBy != 0 {
		t.Errorf("invites: %d used, %d with a user (%v), want 1 and 0", used, usedBy, err)
	}
	for _, q := range []string{`SELECT COUNT(*) FROM users WHERE id = 2`, `SELECT COUNT(*) FROM settings WHERE key GLOB 'u.2.*'`,
		`SELECT COUNT(*) FROM sessions WHERE user_id = 2`, `SELECT COUNT(*) FROM jobs WHERE json_extract(payload_json, '$.user_id') = 2`} {
		var c int
		if err := e.d.QueryRow(q).Scan(&c); err != nil || c != 0 {
			t.Errorf("%s: %d (%v)", q, c, err)
		}
	}
}

// formTargets are the POST targets of the forms and htmx posts in page.
var formTargets = regexp.MustCompile(`(?:action|formaction|hx-post)="([^"]+)"`)

var (
	formTag    = regexp.MustCompile(`(?s)<form\b[^>]*>`)
	getMethod  = regexp.MustCompile(`method="get"`)
	hxPostAttr = regexp.MustCompile(`hx-post="([^"]+)"`)
	actionAttr = regexp.MustCompile(`action="([^"]+)"`)
)

// seedUserTwo gives user 2 (view 2) one of everything a page offers forms
// for, in the shape of seedUserOne's ids.
func seedUserTwo(t *testing.T, e *env) *userOneFixture {
	t.Helper()
	ctx := context.Background()
	lib := e.libStore.For(2)
	f := &userOneFixture{showSID: "u2s", bookSID: "u2b"}
	var err error
	if f.show, err = lib.AddToList(ctx, "tv", "show", tvShow(f.showSID, "Mine Show"), library.Entry{Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	if f.book, err = lib.AddToList(ctx, "book", "book", bookItem(f.bookSID, "Mine Book"), library.Entry{Status: library.Completed, Rating: ip(7), StartedOn: day(2026, 1, 1), FinishedOn: day(2026, 1, 1)}); err != nil {
		t.Fatal(err)
	}
	runs, err := lib.Runs(ctx, f.book)
	if err != nil || len(runs) == 0 {
		t.Fatalf("runs %v %v", runs, err)
	}
	f.run = runs[0].ID
	if err := lib.SaveCredits(ctx, f.book, []plugin.Credit{{Role: "author", Person: plugin.PersonRef{ID: "p2", Name: "Mine Person"}}}); err != nil {
		t.Fatal(err)
	}
	if err := e.d.QueryRow(`SELECT id FROM people WHERE name = 'Mine Person'`).Scan(&f.person); err != nil {
		t.Fatal(err)
	}
	l, err := lib.CreateList(ctx, "Mine List")
	if err != nil {
		t.Fatal(err)
	}
	f.list = l.ID
	if err := lib.AddToCustomList(ctx, f.list, f.book); err != nil {
		t.Fatal(err)
	}
	if err := lib.SetEntryTags(ctx, f.book, []string{"mine-tag"}); err != nil {
		t.Fatal(err)
	}
	if err := e.d.QueryRow(`SELECT id FROM user_tags WHERE name = 'mine-tag'`).Scan(&f.tag); err != nil {
		t.Fatal(err)
	}
	ser, err := lib.CreateSeries(ctx, f.book, "Mine Series")
	if err != nil {
		t.Fatal(err)
	}
	f.seriesUID = ser.UID
	g, err := lib.SaveGoal(ctx, library.Goal{Year: 2026, PluginID: "book", Metric: library.GoalFinished, Target: 2, Label: "Mine Goal"})
	if err != nil {
		t.Fatal(err)
	}
	f.goal = g.ID
	return f
}

// postOnlyTargets are the POST targets of body: forms not marked method
// get, and every hx-post.
func postOnlyTargets(body string) []string {
	var out []string
	for _, tag := range formTag.FindAllString(body, -1) {
		if getMethod.MatchString(tag) {
			continue
		}
		if m := actionAttr.FindStringSubmatch(tag); m != nil {
			out = append(out, html.UnescapeString(m[1]))
		}
	}
	for _, m := range hxPostAttr.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

// postTargets maps every form target in body to its route pattern.
func postTargets(t *testing.T, e *env, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range formTargets.FindAllStringSubmatch(body, -1) {
		target := html.UnescapeString(m[1])
		req := httptest.NewRequest(http.MethodPost, target, nil)
		_, pattern := e.srv.mux.Handler(req)
		out[target] = pattern
	}
	return out
}

// TestNonAdminFormsAreReachable: in Accounts mode every form another user
// sees on any page posts to a route they reach (never an admin-only route,
// which would answer 404 or 403), and a POST to it never answers 404.
func TestNonAdminFormsAreReachable(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	if rec := e.uploadFont("Mine", "m.woff2", testWoff2(t), "Cookie", c1.String()); rec.Code != 303 {
		t.Fatalf("the admin's font upload: %d", rec.Code)
	}
	if rec := e.as(c1, "POST", "/settings/plugins/tvdata/key", url.Values{"key": {"admin-key-secret"}}); rec.Code != 303 {
		t.Fatalf("the admin's key: %d", rec.Code)
	}
	c2 := inviteUser(t, e, c1, "Second")
	f2 := seedUserTwo(t, e)
	type form struct{ path, target, pattern string }
	var forms []form
	for _, p := range e.srv.mux.patterns {
		if !strings.HasPrefix(p, "GET ") {
			continue
		}
		_, path := routeTarget(p, f2)
		rec := e.as(c2, "GET", path, nil)
		for _, target := range postOnlyTargets(rec.Body.String()) {
			_, pattern := e.srv.mux.Handler(httptest.NewRequest(http.MethodPost, target, nil))
			forms = append(forms, form{path, target, pattern})
			if adminRoutes[pattern] {
				t.Errorf("GET %s as user 2 offers a form to %s (%s)", path, target, pattern)
			}
			if pattern == "" {
				t.Errorf("GET %s as user 2 offers a form to %s, which no route serves", path, target)
				continue
			}
		}
		mustNotContain(t, rec.Body.String(), "admin-key-secret")
	}
	if len(forms) < 30 {
		t.Fatalf("only %d forms found on user 2's pages", len(forms))
	}
	backup := e.as(c2, "GET", "/settings/backup", nil).Body.String()
	mustNotContain(t, backup, "data-cleanup-status")
	mustContain(t, e.as(c1, "GET", "/settings/backup", nil).Body.String(), "data-cleanup-status")
	plugins := e.as(c2, "GET", "/settings/plugins", nil).Body.String()
	// user 2's own plugins page: their switches and key forms, and the
	// admin's key is not theirs
	mustContain(t, plugins, `data-plugin="book"`, "enabled")
	mustNotContain(t, plugins, "A key is configured.", "Your admin manages these settings.")
	targets := slices.Collect(maps.Values(postTargets(t, e, plugins)))
	for _, p := range []string{"POST /settings/plugins/{id}", "POST /settings/plugins/{source}/key"} {
		if !slices.Contains(targets, p) {
			t.Errorf("user 2's plugins page offers no form to %s (%v)", p, targets)
		}
	}
	// user 2's own appearance page: every colour and font form, no note
	appear := e.as(c2, "GET", "/settings/appearance", nil).Body.String()
	mustNotContain(t, appear, "Your admin manages these settings.", "data-appearance-current")
	targets = slices.Collect(maps.Values(postTargets(t, e, appear)))
	for _, p := range []string{"POST /settings/appearance/preset", "POST /settings/appearance/palette",
		"POST /settings/appearance/palette/reset", "POST /settings/appearance/font", "POST /settings/appearance/fonts"} {
		if !slices.Contains(targets, p) {
			t.Errorf("user 2's appearance page offers no form to %s (%v)", p, targets)
		}
	}
	// user 2's own profile page: both switches and the link form
	targets = slices.Collect(maps.Values(postTargets(t, e, e.as(c2, "GET", "/settings/profile", nil).Body.String())))
	for _, p := range []string{"POST /settings/profile/accounts", "POST /settings/profile/link"} {
		if !slices.Contains(targets, p) {
			t.Errorf("user 2's profile page offers no form to %s (%v)", p, targets)
		}
	}
	// the admin keeps every form
	want := map[string]bool{"POST /settings/plugins/{id}": false, "POST /settings/plugins/{source}/key": false,
		"POST /settings/appearance/preset": false, "POST /settings/appearance/palette": false,
		"POST /settings/appearance/font": false, "POST /settings/appearance/fonts": false,
		"POST /settings/appearance/fonts/{id}/delete": false}
	for _, path := range []string{"/settings/plugins", "/settings/appearance"} {
		rec := e.as(c1, "GET", path, nil)
		mustNotContain(t, rec.Body.String(), "Your admin manages these settings.")
		for _, pattern := range postTargets(t, e, rec.Body.String()) {
			if _, ok := want[pattern]; ok {
				want[pattern] = true
			}
		}
	}
	for pattern, seen := range want {
		if !seen {
			t.Errorf("the admin's pages lack a form to %s", pattern)
		}
	}
	// every form answers user 2 without the admin gate's 404 or a 403 (the
	// POSTs come last: they change user 2's data, and the logouts end the
	// session)
	for _, fm := range forms {
		if walkSkipped[fm.pattern] {
			continue
		}
		got := e.as(c2, "POST", fm.target, url.Values{})
		if got.Code == http.StatusForbidden || got.Code == http.StatusNotFound && strings.Contains(got.Body.String(), "This page does not exist.") {
			t.Errorf("GET %s as user 2 offers a form to %s (%s), which answers %d", fm.path, fm.target, fm.pattern, got.Code)
		}
	}
}

// TestSecurityIntroForAUser: another user's Security page explains only
// what applies to them (their own login and calendar link), not the modes
// only the admin switches; the admin still reads about every mode.
func TestSecurityIntroForAUser(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	b := e.as(c2, "GET", "/settings/security", nil).Body.String()
	mustContain(t, b, "You log in with your own username and password.", "private link")
	mustNotContain(t, b, "By default anyone who can reach Allister", "password lock")
	mustContain(t, e.as(c1, "GET", "/settings/security", nil).Body.String(), "By default anyone who can reach Allister")
}

// backupUsersEnv is accountsEnv with fake backup runners for every user,
// a recording safety backup and invited user 2 ("Second").
func backupUsersEnv(t *testing.T) (*env, *fakeRunners, *[]int64, *http.Cookie, *http.Cookie) {
	t.Helper()
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	runners := &fakeRunners{m: map[int64]*fakeBackups{}, store: e.setStore}
	e.srv.deps.Backups = runners
	dir := t.TempDir()
	e.srv.deps.BackupTarget = func(ctx context.Context, userID int64) (autobackup.Target, error) {
		return autobackup.NewUploader(e.setStore.For(userID), dir, nil).ConfiguredTarget(ctx)
	}
	var safety []int64
	e.srv.deps.SafetyBackup = func(_ context.Context, userID int64) (string, error) {
		safety = append(safety, userID)
		return safetyName, nil
	}
	c2 := inviteUser(t, e, c1, "Second")
	return e, runners, &safety, c1, c2
}

// restoreAs uploads data to the backup restore as cookie c's user (mode
// "replace" asks for the replace confirmation).
func (e *env) restoreAs(t *testing.T, c *http.Cookie, mode string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var fields url.Values
	if mode != "" {
		fields = url.Values{"mode": {mode}}
	}
	body, ct := multipartBody(t, fields, &upload{field: "file", filename: "b.zip", ctype: "application/zip", data: data})
	req := httptest.NewRequest(http.MethodPost, "/settings/backup/restore", body)
	req.Header.Set("Content-Type", ct)
	req.AddCookie(c)
	return e.serve(req)
}

// TestAutomaticBackupsArePerUser: every user schedules and runs their own
// automatic backups; their forms reach only their own runner and settings.
func TestAutomaticBackupsArePerUser(t *testing.T) {
	e, runners, _, c1, c2 := backupUsersEnv(t)
	page := e.as(c2, "GET", "/settings/backup", nil).Body.String()
	mustContain(t, page, "Back up now", `value="replace"`, "data-backup-folder", "in the subfolder", "Second")
	mustNotContain(t, page, "Automatic backups are not available")
	admin := e.as(c1, "GET", "/settings/backup", nil).Body.String()
	mustContain(t, admin, "Back up now", "Backups are written to the backup folder.")
	mustNotContain(t, admin, "in the subfolder")
	runners.asked = nil

	before := userOneDump(t, e.d)
	rec := e.as(c2, "POST", "/settings/backup/schedule", url.Values{"enabled": {"1"}, "frequency": {"daily"}, "weekday": {"0"}, "time": {"03:00"}, "keep": {"5"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's schedule: %d %s", rec.Code, rec.Body.String())
	}
	cfg, err := e.setStore.For(2).BackupConfig(context.Background())
	if err != nil || !cfg.Enabled || cfg.Hour != 3 || cfg.Keep != 5 {
		t.Fatalf("user 2's config %+v (%v)", cfg, err)
	}
	if rec := e.as(c2, "POST", "/settings/backup/now", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's backup now: %d", rec.Code)
	}
	if rec := e.as(c2, "POST", "/settings/time-zone", url.Values{"time_zone": {"Asia/Tokyo"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's time zone: %d", rec.Code)
	}
	if rec := e.restoreAs(t, c2, "", e.as(c1, "GET", "/settings/backup/download", nil).Body.Bytes()); rec.Code != 200 {
		t.Fatalf("user 2's merge restore: %d", rec.Code)
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's automatic backup forms")
	if r2, r1 := runners.get(2), runners.get(1); r2.rescheds != 3 || r2.now != 1 || r1.rescheds != 0 || r1.now != 0 {
		t.Fatalf("runner 2: %d reschedules, %d runs; runner 1: %d, %d", r2.rescheds, r2.now, r1.rescheds, r1.now)
	}
	if slices.Contains(runners.asked, 1) {
		t.Fatalf("user 2's requests asked for the admin's runner: %v", runners.asked)
	}
	// the admin's own run is still theirs
	if rec := e.as(c1, "POST", "/settings/backup/now", url.Values{}); rec.Code != http.StatusSeeOther || runners.get(1).now != 1 || runners.get(2).now != 1 {
		t.Fatalf("the admin's backup now: %d", rec.Code)
	}
}

// TestReplaceRestoreIsPerUser: user 2's replace writes user 2's safety
// backup, holds only user 2's runner and replaces only user 2's library; a
// backup the admin's runner is writing does not refuse it.
func TestReplaceRestoreIsPerUser(t *testing.T) {
	e, runners, safety, c1, c2 := backupUsersEnv(t)
	data := e.as(c1, "GET", "/settings/backup/download", nil).Body.Bytes()
	// the admin's runner is writing a backup
	r1, err := runners.For(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	r1.(*fakeBackups).holdErr = autobackup.ErrRunning
	before := userOneDump(t, e.d)
	token := confirmToken(t, e.restoreAs(t, c2, "replace", data).Body.String())
	rec := e.as(c2, "POST", "/settings/backup/restore/replace", url.Values{"token": {token}})
	if rec.Code != 200 {
		t.Fatalf("user 2's replace: %d %s", rec.Code, rec.Body.String())
	}
	mustContain(t, rec.Body.String(), "Your library was replaced")
	assertUserOneUnchanged(t, e.d, before, "user 2's replace")
	if len(*safety) != 1 || (*safety)[0] != 2 {
		t.Fatalf("safety backups for users %v, want [2]", *safety)
	}
	if r2 := runners.get(2); r2.holds != 1 || r2.releases != 1 || r2.rescheds != 1 {
		t.Fatalf("runner 2: holds %d, releases %d, reschedules %d", r2.holds, r2.releases, r2.rescheds)
	}
	if r1 := runners.get(1); r1.holds != 0 || r1.releases != 0 || r1.rescheds != 0 {
		t.Fatalf("runner 1 touched: holds %d, releases %d, reschedules %d", r1.holds, r1.releases, r1.rescheds)
	}
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM items WHERE user_id = 2`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("user 2's entries after the replace: %d (%v)", n, err)
	}
	// the admin's replace waits for their own runner
	token = confirmToken(t, e.restoreAs(t, c1, "replace", data).Body.String())
	if rec := e.as(c1, "POST", "/settings/backup/restore/replace", url.Values{"token": {token}}); rec.Code != http.StatusConflict {
		t.Fatalf("the admin's replace while their backup runs: %d", rec.Code)
	}
	if len(*safety) != 1 {
		t.Fatalf("safety backups %v", *safety)
	}
}

// TestPendingReplaceIsTheUsers: a pending replace upload is named for its
// user; another user can neither confirm nor drop it.
func TestPendingReplaceIsTheUsers(t *testing.T) {
	e, _, safety, c1, c2 := backupUsersEnv(t)
	data := e.as(c1, "GET", "/settings/backup/download", nil).Body.Bytes()
	t1 := confirmToken(t, e.restoreAs(t, c1, "replace", data).Body.String())
	file1 := "restore-replace-1-" + t1 + ".zip"
	if files := e.tmpFiles(t); !slices.Contains(files, file1) {
		t.Fatalf("tmp %v, want %s", files, file1)
	}
	before := userOneDump(t, e.d)
	rec := e.as(c2, "POST", "/settings/backup/restore/replace", url.Values{"token": {t1}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("user 2 confirming the admin's token: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "no longer waiting")
	if len(*safety) != 0 || !slices.Contains(e.tmpFiles(t), file1) {
		t.Fatalf("user 2 reached the admin's pending replace: safety %v, tmp %v", *safety, e.tmpFiles(t))
	}
	t2 := confirmToken(t, e.restoreAs(t, c2, "replace", data).Body.String())
	if files := e.tmpFiles(t); !slices.Contains(files, file1) || !slices.Contains(files, "restore-replace-2-"+t2+".zip") {
		t.Fatalf("tmp %v after user 2's upload", files)
	}
	assertUserOneUnchanged(t, e.d, before, "user 2's pending replace")
	if rec := e.as(c1, "POST", "/settings/backup/restore/replace", url.Values{"token": {t1}}); rec.Code != 200 {
		t.Fatalf("the admin's confirm: %d %s", rec.Code, rec.Body.String())
	}
	if len(*safety) != 1 || (*safety)[0] != 1 || !slices.Contains(e.tmpFiles(t), "restore-replace-2-"+t2+".zip") {
		t.Fatalf("safety %v, tmp %v", *safety, e.tmpFiles(t))
	}
}

// TestFlashIsTheUsers: a flash token shows its notice only to the user
// whose POST made it, and another user's try does not use it up.
func TestFlashIsTheUsers(t *testing.T) {
	e, _, _, c1, c2 := backupUsersEnv(t)
	rec := e.as(c1, "POST", "/settings/backup/now", url.Values{})
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(loc, "done=") {
		t.Fatalf("backup now: %d %q", rec.Code, loc)
	}
	loc, _, _ = strings.Cut(loc, "#")
	mustNotContain(t, e.as(c2, "GET", loc, nil).Body.String(), "Backup written", "data-notice")
	mustContain(t, e.as(c1, "GET", loc, nil).Body.String(), "Backup written")
}

// userOneDumpWithout is userOneDump without user uid's own row in users (a
// password change rewrites that row; it is not user 1's).
func userOneDumpWithout(t *testing.T, d *sql.DB, uid int64) string {
	t.Helper()
	prefix := "users: id=" + strconv.FormatInt(uid, 10) + " "
	var keep []string
	for _, l := range strings.Split(userOneDump(t, d), "\n") {
		if !strings.HasPrefix(l, prefix) {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// userOnePages are the pages user 1 looks at; each must render the same
// before and after user 2 changes their own settings.
var userOnePages = []string{
	"/", "/book", "/tv", "/calendar", "/stats", "/settings", "/settings/plugins", "/settings/plugins/book",
	"/settings/plugins/tv", "/settings/appearance", "/settings/notify", "/settings/backup", "/settings/security",
	"/appearance.css", "/manifest.webmanifest",
}

func (e *env) pagesOf(t *testing.T, c *http.Cookie, paths []string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range paths {
		rec := e.as(c, "GET", p, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", p, rec.Code)
		}
		out[p] = rec.Body.String()
	}
	return out
}

// TestUserTwoOwnsTheirSettings: user 2, made through the real invite flow,
// changes every one of their own settings through the real forms. After
// each change user 1's rows and pages are exactly as before, and the change
// took effect for user 2.
func TestUserTwoOwnsTheirSettings(t *testing.T) {
	e, runners, _, c1, c2 := backupUsersEnv(t)
	ctx := context.Background()
	// user 1 has settings of their own that user 2's changes must not touch
	for _, s := range []struct {
		path string
		form url.Values
	}{
		{"/settings/plugins/tvdata/key", url.Values{"key": {"u1-key"}}},
		{"/settings/appearance/preset", url.Values{"preset": {"paper"}}},
		{"/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}},
	} {
		if rec := e.as(c1, "POST", s.path, s.form); rec.Code != http.StatusSeeOther {
			t.Fatalf("user 1's %s: %d %s", s.path, rec.Code, rec.Body.String())
		}
	}
	before := userOneDumpWithout(t, e.d, 2)
	pages := e.pagesOf(t, c1, userOnePages)
	runners.asked = nil
	r1rescheds, r1now := runners.get(1).rescheds, runners.get(1).now
	after := func(what string) {
		t.Helper()
		runners.mu.Lock()
		asked := runners.asked
		runners.mu.Unlock()
		if slices.Contains(asked, 1) {
			t.Fatalf("user 2's %s asked for the admin's backup runner: %v", what, asked)
		}
		assertDumpsEqual(t, before, userOneDumpWithout(t, e.d, 2), what)
		for p, got := range e.pagesOf(t, c1, userOnePages) {
			if got != pages[p] {
				t.Fatalf("after %s user 1's %s changed", what, p)
			}
		}
		runners.mu.Lock()
		runners.asked = nil
		runners.mu.Unlock()
	}
	post := func(what, path string, form url.Values) {
		t.Helper()
		if rec := e.as(c2, "POST", path, form); rec.Code != http.StatusSeeOther {
			t.Fatalf("user 2's %s: %d %s", what, rec.Code, rec.Body.String())
		}
		after(what)
	}

	post("plugin switch", "/settings/plugins/book", url.Values{"enabled": {"0"}})
	post("API key", "/settings/plugins/tvdata/key", url.Values{"key": {"u2-key"}})
	post("theme", "/settings/appearance/preset", url.Values{"preset": {"sand"}})
	if rec := e.uploadFont("Theirs", "t.woff2", testWoff2(t), "Cookie", c2.String()); rec.Code != http.StatusSeeOther {
		t.Fatalf("user 2's font upload: %d %s", rec.Code, rec.Body.String())
	}
	after("font upload")
	fonts2, err := e.srv.appearances.For(2).Fonts().List(ctx)
	if err != nil || len(fonts2) != 1 {
		t.Fatalf("user 2's fonts %v %v", fonts2, err)
	}
	post("font choice", "/settings/appearance/font", url.Values{"font": {"upload-" + itoa64(fonts2[0].ID)}, "scale": {"large"}})
	post("notification target", "/settings/notify/target", gotifyForm("https://push.example.com", "u2-push-token"))
	post("notification switches", "/settings/notify/types", url.Values{"import": {"1"}, "backup": {"1"}})
	post("backup schedule", "/settings/backup/schedule", url.Values{"enabled": {"1"}, "frequency": {"daily"}, "weekday": {"0"}, "time": {"04:00"}, "keep": {"3"}})
	post("backup target", "/settings/backup/target", davTargetForm("https://dav.example.com", "u2-dav-secret"))
	post("time zone", "/settings/time-zone", url.Values{"time_zone": {"Asia/Tokyo"}})
	post("list paging", "/settings/list-paging", url.Values{"list_paging": {"pages"}})
	post("title language", "/settings/plugins/tv/title-language", url.Values{"title_lang": {"original"}})
	post("calendar link", "/settings/security/calendar", url.Values{})
	next := "second's brand new password"
	post("password", "/settings/security/password", url.Values{"current": {annaPassword}, "new": {next}, "confirm": {next}})

	// every change is user 2's own
	if e.reg.For(2).IsEnabled("book") || !e.reg.For(1).IsEnabled("book") {
		t.Fatal("the book switch is not user 2's own")
	}
	mustNotContain(t, e.as(c2, "GET", "/", nil).Body.String(), `href="/book"`)
	if rec := e.as(c2, "GET", "/book", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("user 2's /book: %d", rec.Code)
	}
	mustContain(t, pages["/"], `href="/book"`)
	s2 := e.setStore.For(2)
	if k, _ := s2.SourceKey(ctx, "tvdata"); k != "u2-key" {
		t.Fatalf("user 2's key %q", k)
	}
	_, v1 := e.srv.appearances.For(1).Stylesheet(ctx)
	if _, v2 := e.srv.appearances.For(2).Stylesheet(ctx); v1 == v2 {
		t.Fatal("user 2's appearance is user 1's")
	}
	css2 := e.as(c2, "GET", "/appearance.css", nil).Body.String()
	mustContain(t, css2, "/fonts/"+fonts2[0].File)
	mustNotContain(t, pages["/appearance.css"], "/fonts/"+fonts2[0].File)
	mustNotContain(t, pages["/settings/appearance"], "Theirs")
	if nc, err := s2.NotifyConfig(ctx); err != nil || nc.Target != "gotify" || !nc.Import || !nc.Backup || nc.Release {
		t.Fatalf("user 2's notifications %+v %v", nc, err)
	}
	if bc, err := s2.BackupConfig(ctx); err != nil || !bc.Enabled || bc.Hour != 4 || bc.Keep != 3 || bc.Target != settings.BackupTargetWebDAV {
		t.Fatalf("user 2's backups %+v %v", bc, err)
	}
	if tz := s2.TimeZoneName(ctx); tz != "Asia/Tokyo" {
		t.Fatalf("user 2's time zone %q", tz)
	}
	if lp := s2.ListPaging(ctx); lp != "pages" {
		t.Fatalf("user 2's list paging %q", lp)
	}
	if tl := s2.TitleLang(ctx, "tv"); tl != "original" {
		t.Fatalf("user 2's title language %q", tl)
	}
	if r2 := runners.get(2); r2.rescheds == 0 {
		t.Fatal("user 2's runner was not rescheduled")
	}
	if got := runners.get(1); got.rescheds != r1rescheds || got.now != r1now {
		t.Fatalf("user 2's forms reached the admin's runner: %d reschedules, was %d", got.rescheds, r1rescheds)
	}
	var token string
	if err := e.d.QueryRow(`SELECT value FROM settings WHERE key = 'u.2.access.calendar_token'`).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if uid, ok := e.acc.CheckCalendarToken(ctx, token); !ok || uid != 2 {
		t.Fatalf("user 2's calendar link is user %d's (%v)", uid, ok)
	}
	if got, err := e.acc.Login(ctx, "Second", next); err != nil || got != 2 {
		t.Fatalf("user 2's login with the new password: %d %v", got, err)
	}
	if !e.acc.CheckUser(ctx, auth.OwnerID, testPassword) {
		t.Fatal("the admin's password changed")
	}
	// nothing user 2 did wrote outside u.2.*: user 1's dump holds every other key
	var stray int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key GLOB 'u.*' AND key NOT GLOB 'u.1.*' AND key NOT GLOB 'u.2.*'`).Scan(&stray); err != nil || stray != 0 {
		t.Fatalf("settings of other users: %d (%v)", stray, err)
	}
}
