package web

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/library"
)

// Settings > Users: the admin's user list (counts only), creating, resetting
// and deleting users, and the invite links. Admin only, Accounts mode only.

// usersFollow follows the redirect of rec (to the Users page) with c.
func (e *env) usersFollow(t *testing.T, rec *httptest.ResponseRecorder, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("want a redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/settings/users") {
		t.Fatalf("redirect to %q", loc)
	}
	return e.secDo("GET", loc, nil, c)
}

// userSection is the part of the Users page about user id.
func userSection(t *testing.T, page string, id string) string {
	t.Helper()
	start := strings.Index(page, `data-user="`+id+`"`)
	if start < 0 {
		t.Fatalf("no row of user %s", id)
	}
	rest := page[start+1:]
	if end := strings.Index(rest, "data-user="); end >= 0 {
		rest = rest[:end]
	}
	if end := strings.Index(rest, "</ul>"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func (e *env) userCount(t *testing.T) int {
	t.Helper()
	n, err := e.acc.UserCount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUsersPageCountsOnly(t *testing.T) {
	e := newFixtureEnv(t).env
	ctx := context.Background()
	a := e.accounts(t)
	rec := e.secDo("POST", "/settings/users", url.Values{"username": {"Anna"}, "password": {annaPassword}, "confirm": {annaPassword}}, a)
	mustContain(t, e.usersFollow(t, rec, a).Body.String(), "data-notice", "Anna can log in now.")
	if _, err := e.libStore.For(2).AddToList(ctx, "book", "book", bookItem("u2s", "u2secret Book"), library.Entry{Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	page := e.secDo("GET", "/settings/users", nil, a)
	if page.Code != http.StatusOK || page.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("page: %d %v", page.Code, page.Header())
	}
	b := page.Body.String()
	mustNotContain(t, strings.ToLower(b), "u2secret")
	admin, anna := userSection(t, b, "1"), userSection(t, b, "2")
	mustContain(t, admin, "Admin", "(admin)", `data-entries="1">0<`, "<dt>Last active</dt><dd>2026-01-01 12:00 UTC</dd>")
	mustNotContain(t, admin, "/settings/users/1/password", "/settings/users/1/delete")
	mustContain(t, anna, "Anna", `data-entries="2">1<`, "<dt>Created</dt><dd>2026-01-01 12:00 UTC</dd>", "<dt>Last active</dt><dd>Never</dd>",
		`action="/settings/users/2/password"`, `action="/settings/users/2/delete"`)
	mustNotContain(t, anna, "(admin)")

	// Anna's last activity is her login
	*e.now = e.now.Add(24 * time.Hour)
	if r := e.loginFrom("192.0.2.9:1", url.Values{"username": {"anna"}, "password": {annaPassword}}); r.Code != http.StatusSeeOther {
		t.Fatalf("anna login: %d", r.Code)
	}
	anna = userSection(t, e.secDo("GET", "/settings/users", nil, a).Body.String(), "2")
	mustContain(t, anna, "<dt>Last active</dt><dd>2026-01-02 12:00 UTC</dd>")
	mustNotContain(t, anna, "Never")
}

func TestCreateUserForm(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	if rec := e.secDo("POST", "/settings/users", url.Values{"username": {"Anna"}, "password": {annaPassword}, "confirm": {annaPassword}}, a); rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	for name, tc := range map[string]struct {
		form url.Values
		want string
	}{
		"taken":    {url.Values{"username": {"anna"}, "password": {annaPassword}, "confirm": {annaPassword}}, "That username is taken."},
		"admin":    {url.Values{"username": {"ADMIN"}, "password": {annaPassword}, "confirm": {annaPassword}}, "That username is taken."},
		"dots":     {url.Values{"username": {".."}, "password": {annaPassword}, "confirm": {annaPassword}}, html.EscapeString(usernameRuleMsg)},
		"space":    {url.Values{"username": {" bob"}, "password": {annaPassword}, "confirm": {annaPassword}}, html.EscapeString(usernameRuleMsg)},
		"mismatch": {url.Values{"username": {"bob"}, "password": {annaPassword}, "confirm": {annaPassword + "x"}}, "The two passwords are not the same."},
		"weak":     {url.Values{"username": {"bob"}, "password": {"short"}, "confirm": {"short"}}, weakPasswordMsg},
	} {
		rec := e.secDo("POST", "/settings/users", tc.form, a)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, rec.Code)
			continue
		}
		mustContain(t, rec.Body.String(), tc.want)
		mustNotContain(t, rec.Body.String(), annaPassword, "short")
	}
	// a refused valid username stays in the field
	rec := e.secDo("POST", "/settings/users", url.Values{"username": {"bob"}, "password": {"short"}, "confirm": {"short"}}, a)
	mustContain(t, rec.Body.String(), `value="bob"`)
	if n := e.userCount(t); n != 2 {
		t.Errorf("users = %d, want 2", n)
	}
}

func TestResetUserPassword(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	a := e.accounts(t)
	id, c2 := e.anna(t)
	if id != 2 {
		t.Fatalf("anna is %d", id)
	}
	const next = "anna's next password"
	for name, tc := range map[string]struct {
		form url.Values
		want string
	}{
		"mismatch": {url.Values{"password": {next}, "confirm": {next + "x"}}, "The two passwords are not the same."},
		"weak":     {url.Values{"password": {"short"}, "confirm": {"short"}}, weakPasswordMsg},
	} {
		rec := e.secDo("POST", "/settings/users/2/password", tc.form, a)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, rec.Code)
		}
		mustContain(t, rec.Body.String(), tc.want)
	}
	if r := e.secDo("GET", "/anime", nil, c2); r.Code != http.StatusOK {
		t.Fatalf("anna logged out by a refused reset: %d", r.Code)
	}
	rec := e.secDo("POST", "/settings/users/2/password", url.Values{"password": {next}, "confirm": {next}}, a)
	mustContain(t, e.usersFollow(t, rec, a).Body.String(), "Password changed. Anna was logged out everywhere.")
	if r := e.secDo("GET", "/anime", nil, c2); r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/login") {
		t.Errorf("anna's old session: %d %q", r.Code, r.Header().Get("Location"))
	}
	if uid, err := e.acc.Login(ctx, "anna", next); err != nil || uid != 2 {
		t.Errorf("login with the new password: %d %v", uid, err)
	}
	// the admin's own id, unknown ids and garbage are not found; the admin
	// stays logged in with the old password
	for _, target := range []string{"/settings/users/1/password", "/settings/users/99/password", "/settings/users/x/password", "/settings/users/0/password"} {
		if r := e.secDo("POST", target, url.Values{"password": {next}, "confirm": {next}}, a); r.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, r.Code)
		}
	}
	if r := e.secDo("GET", "/anime", nil, a); r.Code != http.StatusOK {
		t.Errorf("admin logged out: %d", r.Code)
	}
	if uid, err := e.acc.Login(ctx, "Admin", testPassword); err != nil || uid != auth.OwnerID {
		t.Errorf("admin password changed: %d %v", uid, err)
	}
}

func TestDeleteUserNeedsTypedName(t *testing.T) {
	e := newFixtureEnv(t).env
	ctx := context.Background()
	seedUserOne(t, e)
	a := e.accounts(t)
	_, c2 := e.anna(t)
	if _, err := e.libStore.For(2).AddToList(ctx, "book", "book", bookItem("u2s", "Second Book"), library.Entry{Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	if err := e.setStore.For(2).Set(ctx, "time_zone", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	// user 1's rows and the instance's, without Anna's users row (the user
	// id mark stays as it is)
	var kept []string
	for _, line := range strings.Split(userOneDump(t, e.d), "\n") {
		if !strings.HasPrefix(line, "users: id=2 ") {
			kept = append(kept, line)
		}
	}
	before := strings.Join(kept, "\n")
	for _, confirm := range []string{"anna", "", "Anna ", "ANNA"} {
		rec := e.secDo("POST", "/settings/users/2/delete", url.Values{"confirm": {confirm}}, a)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("confirm %q: %d", confirm, rec.Code)
		}
		mustContain(t, rec.Body.String(), "Type the username exactly to delete this user.")
	}
	if n := e.userCount(t); n != 2 {
		t.Fatalf("users = %d after refused deletes", n)
	}
	if r := e.secDo("GET", "/anime", nil, c2); r.Code != http.StatusOK {
		t.Fatalf("anna logged out by a refused delete: %d", r.Code)
	}
	rec := e.secDo("POST", "/settings/users/2/delete", url.Values{"confirm": {"Anna"}}, a)
	mustContain(t, e.usersFollow(t, rec, a).Body.String(), "Anna and all their data were deleted.")
	users, err := e.acc.Users(ctx)
	if err != nil || len(users) != 1 || users[0].ID != auth.OwnerID {
		t.Fatalf("users = %+v %v", users, err)
	}
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key GLOB 'u.2.*'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("anna's settings left: %d %v", n, err)
	}
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM items WHERE user_id = 2`).Scan(&n); err != nil || n != 0 {
		t.Errorf("anna's items left: %d %v", n, err)
	}
	if r := e.secDo("GET", "/anime", nil, c2); r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/login") {
		t.Errorf("anna's session: %d %q", r.Code, r.Header().Get("Location"))
	}
	for _, target := range []string{"/settings/users/1/delete", "/settings/users/2/delete", "/settings/users/99/delete", "/settings/users/x/delete"} {
		if r := e.secDo("POST", target, url.Values{"confirm": {"Admin"}}, a); r.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, r.Code)
		}
	}
	assertUserOneUnchanged(t, e.d, before, "deleting anna")
	if r := e.secDo("GET", "/anime", nil, a); r.Code != http.StatusOK {
		t.Errorf("admin logged out: %d", r.Code)
	}
}

var inviteLinkRE = regexp.MustCompile(`id="invite-link" type="text" readonly value="http://example\.com/invite/([A-Za-z0-9_-]{43})"`)

func TestInviteCreateAndCancel(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	ctx := context.Background()
	a := e.accounts(t)
	rec := e.secDo("POST", "/settings/users/invites", url.Values{}, a)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/settings/users?done=") {
		t.Fatalf("create: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	loc := rec.Header().Get("Location")
	page := e.usersFollow(t, rec, a).Body.String()
	mustContain(t, page, "Invite link (works once, for 7 days):", `data-copy="invite-link"`)
	m := inviteLinkRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no invite link in:\n%s", page)
	}
	tok := m[1]
	if strings.Contains(loc, tok) {
		t.Error("the token is in the redirect URL")
	}
	if st, err := e.acc.InviteState(ctx, tok); err != nil || st != auth.InviteValid {
		t.Fatalf("state %v %v", st, err)
	}
	// shown once: the same notice URL again, and the plain page, show no link
	for _, target := range []string{loc, "/settings/users"} {
		again := e.secDo("GET", target, nil, a).Body.String()
		mustNotContain(t, again, tok, "/invite/", `id="invite-link"`)
	}
	invites, err := e.acc.Invites(ctx)
	if err != nil || len(invites) != 1 {
		t.Fatalf("invites %v %v", invites, err)
	}
	id := idStr(invites[0].ID)
	page = e.secDo("GET", "/settings/users", nil, a).Body.String()
	if got := strings.Count(page, "data-invite="); got != 1 {
		t.Errorf("%d pending invites shown", got)
	}
	mustContain(t, page, `action="/settings/users/invites/`+id+`/cancel"`, "Expires 2026-01-08 12:00 UTC")

	rec = e.secDo("POST", "/settings/users/invites/"+id+"/cancel", url.Values{}, a)
	page = e.usersFollow(t, rec, a).Body.String()
	mustContain(t, page, "The invite link was cancelled.")
	mustNotContain(t, page, "data-invite=")
	if st, err := e.acc.InviteState(ctx, tok); err != nil || st != auth.InviteCancelled {
		t.Errorf("state after cancel %v %v", st, err)
	}
	for _, target := range []string{"/settings/users/invites/x/cancel", "/settings/users/invites/0/cancel"} {
		if r := e.secDo("POST", target, url.Values{}, a); r.Code != http.StatusNotFound {
			t.Errorf("%s: %d", target, r.Code)
		}
	}
	if strings.Contains(buf.String(), tok) {
		t.Errorf("the invite token was logged:\n%s", buf.String())
	}
}

// usersRoutes are every route of Settings > Users with a form that would
// change something if it were let through.
var usersRoutes = []struct {
	method, target string
	form           url.Values
}{
	{"GET", "/settings/users", nil},
	{"POST", "/settings/users", url.Values{"username": {"Mallory"}, "password": {annaPassword}, "confirm": {annaPassword}}},
	{"POST", "/settings/users/1/password", url.Values{"password": {annaPassword}, "confirm": {annaPassword}}},
	{"POST", "/settings/users/2/password", url.Values{"password": {annaPassword + "!"}, "confirm": {annaPassword + "!"}}},
	{"POST", "/settings/users/1/delete", url.Values{"confirm": {"Admin"}}},
	{"POST", "/settings/users/2/delete", url.Values{"confirm": {"Anna"}}},
	{"POST", "/settings/users/invites", url.Values{}},
	{"POST", "/settings/users/invites/1/cancel", url.Values{}},
}

func TestUsersRoutesAdminAndAccountsOnly(t *testing.T) {
	ctx := context.Background()
	// open mode: every request is the owner's, and still not found
	e := newEnv(t)
	for _, tc := range usersRoutes {
		if r := e.secDo(tc.method, tc.target, tc.form, nil); r.Code != http.StatusNotFound {
			t.Errorf("open: %s %s: %d", tc.method, tc.target, r.Code)
		}
	}
	// password mode: the owner gets not found too
	e = newEnv(t)
	e.lock(t)
	c := e.login(t)
	for _, tc := range usersRoutes {
		if r := e.secDo(tc.method, tc.target, tc.form, c); r.Code != http.StatusNotFound {
			t.Errorf("password: %s %s: %d", tc.method, tc.target, r.Code)
		}
	}
	if !e.acc.Check(ctx, testPassword) {
		t.Error("the owner's password changed")
	}

	// accounts mode: a user who is not the admin gets not found everywhere
	e = newEnv(t)
	a := e.accounts(t)
	_, c2 := e.anna(t)
	if _, _, err := e.acc.CreateInvite(ctx, auth.OwnerID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range usersRoutes {
		if r := e.secDo(tc.method, tc.target, tc.form, c2); r.Code != http.StatusNotFound {
			t.Errorf("user 2: %s %s: %d", tc.method, tc.target, r.Code)
		}
	}
	// a cross-origin POST from the admin's browser is refused
	for _, tc := range usersRoutes[1:] {
		r := formReq(tc.method, tc.target, tc.form)
		r.Header.Set("Origin", "https://evil.example")
		r.AddCookie(a)
		if rec := e.serve(r); rec.Code != http.StatusForbidden {
			t.Errorf("cross-origin %s: %d", tc.target, rec.Code)
		}
	}
	if n := e.userCount(t); n != 2 {
		t.Errorf("users = %d, want 2", n)
	}
	if inv, err := e.acc.Invites(ctx); err != nil || len(inv) != 1 {
		t.Errorf("invites %v %v", inv, err)
	}
	if uid, err := e.acc.Login(ctx, "anna", annaPassword); err != nil || uid != 2 {
		t.Errorf("anna's password changed: %d %v", uid, err)
	}
	if r := e.secDo("GET", "/anime", nil, c2); r.Code != http.StatusOK {
		t.Errorf("anna logged out: %d", r.Code)
	}
	if r := e.secDo("GET", "/settings/users", nil, a); r.Code != http.StatusOK {
		t.Errorf("admin: %d", r.Code)
	}
}

// TestCreateUserWithoutCalendarToken: a user made while their calendar token
// cannot be stored is still a success on the Users page (the account
// exists); the token is made when their Security page is shown.
func TestCreateUserWithoutCalendarToken(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	if _, err := e.d.Exec(`CREATE TRIGGER no_cal BEFORE INSERT ON settings WHEN NEW.key = 'u.2.access.calendar_token'
		BEGIN SELECT RAISE(ABORT, 'no calendar token'); END`); err != nil {
		t.Fatal(err)
	}
	rec := e.secDo("POST", "/settings/users", url.Values{"username": {"Anna"}, "password": {annaPassword}, "confirm": {annaPassword}}, a)
	mustContain(t, e.usersFollow(t, rec, a).Body.String(), "Anna can log in now.")
	if e.userCount(t) != 2 {
		t.Fatalf("users = %d", e.userCount(t))
	}
}

// TestUserDeletedHookRuns: Deps.UserDeleted runs once after a user is
// deleted, with their id and username, and never for a refused delete.
func TestUserDeletedHookRuns(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	id, _ := e.anna(t)
	type call struct {
		id   int64
		name string
		live bool
	}
	var calls []call
	var order []string
	e.srv.deps.UserDeleting = func(ctx context.Context, userID int64) {
		// the user's rows are still there: their runner stops first
		_, err := e.acc.User(ctx, userID)
		order = append(order, fmt.Sprintf("deleting %d (row %v, live %v)", userID, err == nil, ctx.Err() == nil))
	}
	e.srv.deps.UserDeleted = func(ctx context.Context, userID int64, username string) {
		calls = append(calls, call{userID, username, ctx.Err() == nil})
		_, err := e.acc.User(ctx, userID)
		order = append(order, fmt.Sprintf("deleted %d (row %v)", userID, err == nil))
	}
	for _, target := range []string{"/settings/users/1/delete", "/settings/users/99/delete"} {
		e.secDo("POST", target, url.Values{"confirm": {"Admin"}}, a)
	}
	if rec := e.secDo("POST", "/settings/users/2/delete", url.Values{"confirm": {"anna"}}, a); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong confirmation: %d", rec.Code)
	}
	if len(calls) != 0 {
		t.Fatalf("hook ran for refused deletes: %+v", calls)
	}
	if rec := e.secDo("POST", "/settings/users/2/delete", url.Values{"confirm": {"Anna"}}, a); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	if len(calls) != 1 || calls[0] != (call{id, "Anna", true}) {
		t.Fatalf("hook calls %+v, want one for (%d, Anna)", calls, id)
	}
	want := []string{fmt.Sprintf("deleting %d (row true, live true)", id), fmt.Sprintf("deleted %d (row false)", id)}
	if !slices.Equal(order, want) {
		t.Fatalf("hooks ran %q, want %q", order, want)
	}
}

// A deleted user's pending replace upload goes with them; another user's
// stays.
func TestUserDeleteDropsThePendingReplace(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	id, _ := e.anna(t)
	tok := strings.Repeat("b", 32)
	if err := os.MkdirAll(filepath.Join(e.srv.deps.DataDir, "tmp"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{id, 1} {
		if err := os.WriteFile(e.srv.pendingReplace(uid, tok), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rec := e.secDo("POST", "/settings/users/2/delete", url.Values{"confirm": {"Anna"}}, a); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	left := e.tmpFiles(t)
	if want := filepath.Base(e.srv.pendingReplace(1, tok)); len(left) != 1 || left[0] != want {
		t.Fatalf("left %v, want only %s", left, want)
	}
}
