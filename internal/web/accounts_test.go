package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
)

// The Accounts mode on the web: login by username, the switches on Settings
// > Security (admin only) and every user's own Security page.

const annaPassword = "anna's long password"

// accounts switches e to Accounts mode from Open (admin "Admin" with
// testPassword) and returns an admin session.
func (e *env) accounts(t *testing.T) *http.Cookie {
	t.Helper()
	if err := e.acc.EnableAccounts(context.Background(), "Admin", testPassword, ""); err != nil {
		t.Fatal(err)
	}
	return e.sessionOf(t, auth.OwnerID)
}

// anna creates user "Anna" (Accounts mode) and returns her id and a session.
func (e *env) anna(t *testing.T) (int64, *http.Cookie) {
	t.Helper()
	id, err := e.acc.CreateUser(context.Background(), "Anna", annaPassword)
	if err != nil {
		t.Fatal(err)
	}
	return id, e.sessionOf(t, id)
}

// loginFrom posts the login form from addr.
func (e *env) loginFrom(addr string, form url.Values) *httptest.ResponseRecorder {
	r := formReq("POST", "/login", form)
	r.RemoteAddr = addr
	return e.serve(r)
}

func TestAccountsLoginByUsername(t *testing.T) {
	e := newEnv(t)
	// the owner switches Accounts on from Open and stays logged in
	rec := e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("switch on: %d %s", rec.Code, rec.Body.String())
	}
	if e.mode(t) != auth.ModeAccounts {
		t.Fatal("not in accounts mode")
	}
	a := sessionCookie(t, rec)
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != http.StatusOK {
		t.Fatalf("switcher logged out: %d", got.Code)
	}
	page := e.secFollow(t, rec, a).Body.String()
	mustContain(t, page, "data-notice", "Logged in as", "Admin")

	login := e.serve(htmlReq("/login")).Body.String()
	mustContain(t, login, `name="username"`, `autocomplete="username"`, `autocapitalize="none"`, `maxlength="32"`, `name="password"`)

	rec = e.loginFrom("192.0.2.1:1", url.Values{"username": {"admin"}, "password": {testPassword}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	uid, ok, err := e.acc.Session(context.Background(), sessionCookie(t, rec).Value)
	if err != nil || !ok || uid != auth.OwnerID {
		t.Fatalf("session: %d %v %v", uid, ok, err)
	}

	unknown := e.loginFrom("192.0.2.2:1", url.Values{"username": {"nobody"}, "password": {testPassword}})
	wrong := e.loginFrom("192.0.2.2:1", url.Values{"username": {"Admin"}, "password": {"wrong wrong"}})
	for _, r := range []*httptest.ResponseRecorder{unknown, wrong} {
		if r.Code != http.StatusUnauthorized || r.Header().Get("Set-Cookie") != "" {
			t.Errorf("refusal: %d %v", r.Code, r.Header())
		}
		mustContain(t, r.Body.String(), "Wrong username or password.")
	}
	if unknown.Body.String() != wrong.Body.String() {
		t.Error("an unknown username and a wrong password answer differently")
	}

	// the throttle counts by address, whatever the username
	for i, name := range []string{"u1x", "u2x", "u3x", "u4x", "u5x"} {
		if r := e.loginFrom("192.0.2.3:1", url.Values{"username": {name}, "password": {testPassword}}); r.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, r.Code)
		}
	}
	if r := e.loginFrom("192.0.2.3:1", url.Values{"username": {"Admin"}, "password": {testPassword}}); r.Code != http.StatusTooManyRequests {
		t.Errorf("sixth attempt: %d", r.Code)
	}
}

func TestPasswordModeLoginHasNoUsername(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	login := e.serve(htmlReq("/login")).Body.String()
	mustContain(t, login, `name="password"`)
	mustNotContain(t, login, `name="username"`)
	rec := e.loginFrom("192.0.2.1:1", url.Values{"password": {"wrong wrong"}})
	mustContain(t, rec.Body.String(), "Wrong password.")
	mustNotContain(t, rec.Body.String(), "username")
}

// TestAccountsEnableRollsBackWithoutSession: switching Accounts on from Open
// ends every session; when the switcher's new one cannot be created the
// switch is undone, so the admin is never left without a way in.
func TestAccountsEnableRollsBackWithoutSession(t *testing.T) {
	e := newEnv(t)
	if _, err := e.d.Exec(`CREATE TRIGGER fail_sessions BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	rec := e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("switch on: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Accounts stay off")
	if rec.Header().Get("Set-Cookie") != "" {
		t.Error("a cookie was set")
	}
	if e.mode(t) != auth.ModeOpen {
		t.Fatal("left in accounts mode")
	}
	if e.acc.Check(context.Background(), testPassword) {
		t.Error("password kept")
	}
}

func TestAccountsSwitchOnRefusals(t *testing.T) {
	e := newEnv(t)
	for name, tc := range map[string]struct {
		form url.Values
		want string
	}{
		"bad username": {url.Values{"username": {".."}, "password": {testPassword}, "confirm": {testPassword}}, usernameRuleMsg},
		"mismatch":     {url.Values{"username": {"Admin"}, "password": {testPassword}, "confirm": {testPassword + "x"}}, "The two passwords are not the same."},
		"weak":         {url.Values{"username": {"Admin"}, "password": {"short"}, "confirm": {"short"}}, weakPasswordMsg},
	} {
		rec := e.secDo("POST", "/settings/security/accounts", tc.form, nil)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, rec.Code)
		}
		mustContain(t, rec.Body.String(), html.EscapeString(tc.want))
		if e.mode(t) != auth.ModeOpen {
			t.Fatalf("%s: switched", name)
		}
	}
	e.srv.deps.AccessReset = true
	rec := e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeOpen {
		t.Errorf("while reset: %d", rec.Code)
	}
	mustNotContain(t, e.get("/settings/security").Body.String(), `action="/settings/security/accounts"`)
}

func TestAccountsSwitchFromPassword(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a, b := e.login(t), e.login(t)
	cal, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	page := e.secDo("GET", "/settings/security", nil, a).Body.String()
	mustContain(t, page, `action="/settings/security/accounts"`, `name="username"`)
	// a wrong current password is refused and counted on the settings throttle
	rec := e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "current": {"wrong wrong"}}, a)
	if rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModePassword {
		t.Fatalf("wrong current: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The current password is wrong.")
	for i := 1; i < loginMaxFailures; i++ {
		e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "current": {"wrong wrong"}}, a)
	}
	if rec := e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "current": {testPassword}}, a); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled: %d", rec.Code)
	}
	*e.now = e.now.Add(loginWindow + 1)
	rec = e.secDo("POST", "/settings/security/accounts", url.Values{"username": {"Admin"}, "current": {testPassword}}, a)
	if rec.Code != http.StatusSeeOther || e.mode(t) != auth.ModeAccounts {
		t.Fatalf("switch: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != http.StatusOK {
		t.Errorf("switcher logged out: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), b)); got.Code != http.StatusSeeOther || !strings.HasPrefix(got.Header().Get("Location"), "/login") {
		t.Errorf("other session kept: %d", got.Code)
	}
	if now, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID); now != cal || cal == "" {
		t.Error("calendar link changed")
	}
	if _, err := e.acc.Login(context.Background(), "admin", testPassword); err != nil {
		t.Errorf("admin login: %v", err)
	}
}

func TestAccountsSwitchOff(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	id, _ := e.anna(t)
	page := e.secDo("GET", "/settings/security", nil, a).Body.String()
	mustContain(t, page, "Delete the other users first")
	rec := e.secDo("POST", "/settings/security/accounts/off", url.Values{"to": {"password"}, "current": {testPassword}}, a)
	if rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeAccounts {
		t.Fatalf("with others: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Delete the other users first: Accounts can be switched off only while you are the only user.")
	if err := e.acc.DeleteUser(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	page = e.secDo("GET", "/settings/security", nil, a).Body.String()
	mustContain(t, page, `action="/settings/security/accounts/off"`)
	if rec := e.secDo("POST", "/settings/security/accounts/off", url.Values{"to": {"nowhere"}, "current": {testPassword}}, a); rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeAccounts {
		t.Errorf("bad target: %d", rec.Code)
	}
	if rec := e.secDo("POST", "/settings/security/accounts/off", url.Values{"to": {"password"}, "current": {"wrong wrong"}}, a); rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeAccounts {
		t.Errorf("wrong current: %d", rec.Code)
	}
	rec = e.secDo("POST", "/settings/security/accounts/off", url.Values{"to": {"password"}, "current": {testPassword}}, a)
	if rec.Code != http.StatusSeeOther || e.mode(t) != auth.ModePassword {
		t.Fatalf("to password: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != http.StatusOK {
		t.Errorf("session ended: %d", got.Code)
	}
	if !e.acc.Check(context.Background(), testPassword) {
		t.Error("password not kept")
	}
}

func TestAccountsSwitchOffToOpen(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	rec := e.secDo("POST", "/settings/security/accounts/off", url.Values{"to": {"open"}, "current": {testPassword}}, a)
	if rec.Code != http.StatusSeeOther || e.mode(t) != auth.ModeOpen {
		t.Fatalf("to open: %d %s", rec.Code, rec.Body.String())
	}
	if c := sessionCookie(t, rec); c.MaxAge >= 0 {
		t.Errorf("cookie not cleared: %+v", c)
	}
	// the stored username is shown fixed when Accounts are switched on again
	page := e.get("/settings/security").Body.String()
	mustContain(t, page, `value="Admin"`, "readonly")
}

func TestInstanceSwitchesAreAdminOnly(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	id, c2 := e.anna(t)
	for _, p := range []string{"enable", "disable", "accounts", "accounts/off"} {
		form := url.Values{"current": {annaPassword}, "password": {annaPassword}, "confirm": {annaPassword}, "username": {"Anna"}, "to": {"open"}}
		if rec := e.secDo("POST", "/settings/security/"+p, form, c2); rec.Code != http.StatusNotFound {
			t.Errorf("%s as user 2: %d", p, rec.Code)
		}
		if e.mode(t) != auth.ModeAccounts {
			t.Fatalf("%s as user 2 changed the mode", p)
		}
	}
	page := e.secDo("GET", "/settings/security", nil, c2).Body.String()
	mustContain(t, page, "Change password", "Logged-in devices", "Logged in as", "Anna", "/calendar.ics?token=")
	mustNotContain(t, page, `action="/settings/security/accounts/off"`, `action="/settings/security/accounts"`,
		`action="/settings/security/enable"`, `action="/settings/security/disable"`)
	// the admin's page has the switch (here: why it cannot be used yet)
	mustContain(t, e.secDo("GET", "/settings/security", nil, a).Body.String(), "Accounts: on", "data-other-users")

	// user 2 changes her own password: her other devices log out, nobody else's
	other := e.sessionOf(t, id)
	next := "anna's brand new password"
	rec := e.secDo("POST", "/settings/security/password", url.Values{"current": {annaPassword}, "new": {next}, "confirm": {next}}, c2)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("change: %d %s", rec.Code, rec.Body.String())
	}
	if got, err := e.acc.Login(context.Background(), "anna", next); err != nil || got != id {
		t.Errorf("login with the new password: %d %v", got, err)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), c2)); got.Code != http.StatusOK {
		t.Errorf("this device logged out: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), other)); got.Code != http.StatusSeeOther {
		t.Errorf("other device kept: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != http.StatusOK {
		t.Errorf("admin logged out: %d", got.Code)
	}
	if !e.acc.CheckUser(context.Background(), auth.OwnerID, testPassword) {
		t.Error("admin's password changed")
	}
}

func TestAdminOnlyMatchesOwnerOnly(t *testing.T) {
	e := newEnv(t)
	e.accounts(t)
	id, _ := e.anna(t)
	for _, uid := range []int64{0, auth.OwnerID, id} {
		ctx := auth.WithUser(context.Background(), uid)
		if got, want := e.srv.isAdmin(ctx), requestUser(ctx) == auth.OwnerID; got != want {
			t.Errorf("user %d: isAdmin %v, owner %v", uid, got, want)
		}
	}
	// without an access store the owner is the admin
	bare := &server{}
	for _, uid := range []int64{0, auth.OwnerID, 2} {
		ctx := auth.WithUser(context.Background(), uid)
		if got, want := bare.isAdmin(ctx), uid == auth.OwnerID; got != want {
			t.Errorf("no access store, user %d: isAdmin %v", uid, got)
		}
	}
}

func TestEnablePasswordRefusedInAccountsMode(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	rec := e.secDo("POST", "/settings/security/enable", url.Values{"password": {"another password"}, "confirm": {"another password"}}, a)
	if rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeAccounts {
		t.Fatalf("enable: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Accounts are on. Switch them off first.")
	// the lock's off switch is not the way out of Accounts mode
	if rec := e.secDo("POST", "/settings/security/disable", url.Values{"current": {testPassword}}, a); rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeAccounts {
		t.Errorf("disable: %d", rec.Code)
	}
}

// TestEnablePasswordRefusedWithLeftoverUsers: after a reset in Accounts mode
// other users remain; the lock is refused until Accounts manage them.
func TestEnablePasswordRefusedWithLeftoverUsers(t *testing.T) {
	e := newEnv(t)
	e.accounts(t)
	e.anna(t)
	if err := e.acc.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := e.secDo("POST", "/settings/security/enable", url.Values{"password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusUnprocessableEntity || e.mode(t) != auth.ModeOpen {
		t.Fatalf("enable: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Other users exist. Switch Accounts on to manage them.")
}

// TestUsersTabOnlyForAdminInAccounts: the Users tab shows for the admin in
// Accounts mode only.
func TestUsersTabOnlyForAdminInAccounts(t *testing.T) {
	e := newEnv(t)
	mustNotContain(t, settingsTabs(t, e.get("/settings").Body.String()), `href="/settings/users"`)
	a := e.accounts(t)
	_, c2 := e.anna(t)
	tabs := settingsTabs(t, e.secDo("GET", "/settings", nil, a).Body.String())
	mustContain(t, navRow(t, tabs, "/settings/users"), "<span>Users</span>", "group")
	if i, j := strings.Index(tabs, `href="/settings/security"`), strings.Index(tabs, `href="/settings/users"`); i < 0 || j < i {
		t.Error("Users is not after Security")
	}
	mustNotContain(t, settingsTabs(t, e.secDo("GET", "/settings", nil, c2).Body.String()), `href="/settings/users"`)
	if got := settingsSection("/settings/users/2/password"); got != "/settings/users" {
		t.Errorf("section %q", got)
	}
}

// TestAccountsLoginDoesNotResetTheLimit: in Accounts mode a successful login
// proves only that one account's password, so it does not clear the
// address's count: a user cannot guess at the admin four times, log in as
// themselves and start over.
func TestAccountsLoginDoesNotResetTheLimit(t *testing.T) {
	e := newEnv(t)
	e.accounts(t)
	e.anna(t)
	const addr = "192.0.2.50:1"
	for i := 0; i < loginMaxFailures-1; i++ {
		if rec := e.loginFrom(addr, url.Values{"username": {"admin"}, "password": {"guess guess"}}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: %d", i, rec.Code)
		}
	}
	if rec := e.loginFrom(addr, url.Values{"username": {"Anna"}, "password": {annaPassword}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("Anna's login: %d", rec.Code)
	}
	// Anna's success is forgiven, her guesses are not: one guess is left
	if rec := e.loginFrom(addr, url.Values{"username": {"admin"}, "password": {"guess guess"}}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("fifth guess: %d", rec.Code)
	}
	if rec := e.loginFrom(addr, url.Values{"username": {"admin"}, "password": {testPassword}}); rec.Code != http.StatusTooManyRequests {
		t.Errorf("after five guesses and a login of another account: %d, want 429", rec.Code)
	}
}

// TestAccountsLoginsDoNotUseUpTheLimit: successful logins from one address
// (a household behind one router) never make it wait.
func TestAccountsLoginsDoNotUseUpTheLimit(t *testing.T) {
	e := newEnv(t)
	e.accounts(t)
	e.anna(t)
	for i := 0; i < 2*loginMaxFailures; i++ {
		form := url.Values{"username": {"Anna"}, "password": {annaPassword}}
		if i%2 == 1 {
			form = url.Values{"username": {"admin"}, "password": {testPassword}}
		}
		if rec := e.loginFrom("192.0.2.70:1", form); rec.Code != http.StatusSeeOther {
			t.Fatalf("login %d: %d", i, rec.Code)
		}
	}
}

// TestSettingsLimitIsPerUser: the current-password count on Settings >
// Security is kept per address and user, so another user behind the same
// address cannot lock the admin out of their own switches.
func TestSettingsLimitIsPerUser(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	_, c2 := e.anna(t)
	const addr = "192.0.2.60:1"
	post := func(c *http.Cookie, form url.Values) *httptest.ResponseRecorder {
		r := formReq("POST", "/settings/security/password", form)
		r.RemoteAddr = addr
		return e.serve(withCookie(r, c))
	}
	wrong := url.Values{"current": {"wrong wrong"}, "new": {"a brand new password"}, "confirm": {"a brand new password"}}
	for i := 0; i < loginMaxFailures; i++ {
		if rec := post(c2, wrong); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("Anna's attempt %d: %d", i, rec.Code)
		}
	}
	if rec := post(c2, wrong); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("Anna's sixth attempt: %d", rec.Code)
	}
	next := "the admin's new password"
	if rec := post(a, url.Values{"current": {testPassword}, "new": {next}, "confirm": {next}}); rec.Code != http.StatusSeeOther {
		t.Errorf("admin from the same address: %d", rec.Code)
	}
	if !e.acc.CheckUser(context.Background(), auth.OwnerID, next) {
		t.Error("admin's password not changed")
	}
}
