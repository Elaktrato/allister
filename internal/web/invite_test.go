package web

import (
	"bytes"
	"context"
	"html"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
)

// The public invite page: /invite/{token} shows a form for one account,
// whose POST creates it and logs the new user in.

const (
	wantInviteUnknown   = "This invite link is not valid."
	wantInviteExpired   = "This invite link has expired. Ask for a new one."
	wantInviteUsed      = "This invite link has already been used."
	wantInviteCancelled = "This invite link was cancelled."
)

// madeUpToken looks like a real token but was never issued.
const madeUpToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// invite creates an invite through the Users page as the admin a and
// returns its plain token, read from the page.
func (e *env) invite(t *testing.T, a *http.Cookie) string {
	t.Helper()
	page := e.usersFollow(t, e.secDo("POST", "/settings/users/invites", url.Values{}, a), a).Body.String()
	m := inviteLinkRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no invite link in:\n%s", page)
	}
	return m[1]
}

// inviteFrom posts the invite form for tok from addr, with an optional
// presented session cookie.
func (e *env) inviteFrom(addr, tok string, form url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	r := formReq("POST", "/invite/"+tok, form)
	r.RemoteAddr = addr
	if c != nil {
		r.AddCookie(c)
	}
	return e.serve(r)
}

func inviteForm(username, pw string) url.Values {
	return url.Values{"username": {username}, "password": {pw}, "confirm": {pw}}
}

// checkInviteHeaders asserts the headers every invite answer carries.
func checkInviteHeaders(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s: Cache-Control %q", what, cc)
	}
	if rp := rec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Errorf("%s: Referrer-Policy %q", what, rp)
	}
}

func TestInviteFlow(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	a := e.accounts(t)
	tok := e.invite(t, a)

	rec := e.serve(htmlReq("/invite/" + tok))
	if rec.Code != http.StatusOK || rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("Location") != "" {
		t.Fatalf("GET: %d %v", rec.Code, rec.Header())
	}
	checkInviteHeaders(t, "GET", rec)
	body := rec.Body.String()
	mustContain(t, body, `action="/invite/`+tok+`"`, `name="username"`, `name="password"`, `name="confirm"`, "/static/app.css", "/appearance.css")
	mustNotContain(t, body, `href="/settings`, `href="/lists"`, `href="/anime"`, "<script>", "style=", "Admin")

	// the admin opens the link in their own browser: that session ends
	rec = e.inviteFrom("192.0.2.1:1", tok, inviteForm("Anna", annaPassword), a)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("POST: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	checkInviteHeaders(t, "POST", rec)
	c := sessionCookie(t, rec)
	if c.Value == a.Value || c.MaxAge <= 0 || !c.HttpOnly {
		t.Errorf("cookie %+v", c)
	}
	sec := e.secDo("GET", "/settings/security", nil, c)
	if sec.Code != http.StatusOK {
		t.Fatalf("security as the new user: %d", sec.Code)
	}
	mustContain(t, sec.Body.String(), `Logged in as <span class="font-semibold text-slate-100">Anna</span>`, "/calendar.ics?token=")
	mustNotContain(t, sec.Body.String(), "(admin)")
	if uid, ok, err := e.acc.Session(context.Background(), c.Value); err != nil || !ok || uid != 2 {
		t.Errorf("new session: %d %v %v", uid, ok, err)
	}
	if _, ok, _ := e.acc.Session(context.Background(), a.Value); ok {
		t.Error("the presented session survived")
	}
	if id, err := e.acc.Login(context.Background(), "anna", annaPassword); err != nil || id != 2 {
		t.Errorf("login: %d %v", id, err)
	}

	rec = e.serve(htmlReq("/invite/" + tok))
	if rec.Code != http.StatusGone {
		t.Fatalf("GET after use: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), wantInviteUsed)
	mustNotContain(t, rec.Body.String(), "<form")
	if strings.Contains(buf.String(), tok) {
		t.Errorf("the invite token was logged:\n%s", buf.String())
	}
}

func TestInviteGoneMessages(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	ctx := context.Background()
	expired := e.invite(t, a)
	*e.now = e.now.Add(auth.InviteLifetime)
	cancelled := e.invite(t, a)
	invs, err := e.acc.Invites(ctx)
	if err != nil || len(invs) != 1 {
		t.Fatalf("invites %v %v", invs, err)
	}
	if err := e.acc.CancelInvite(ctx, invs[0].ID); err != nil {
		t.Fatal(err)
	}
	used := e.invite(t, a)
	if _, err := e.acc.AcceptInvite(ctx, used, "Bob", annaPassword); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, tok, want string
		code            int
	}{
		{"expired", expired, wantInviteExpired, http.StatusGone},
		{"cancelled", cancelled, wantInviteCancelled, http.StatusGone},
		{"used", used, wantInviteUsed, http.StatusGone},
		{"unknown", "x", wantInviteUnknown, http.StatusNotFound},
		{"made up", madeUpToken, wantInviteUnknown, http.StatusNotFound},
	} {
		for i, rec := range []*httptest.ResponseRecorder{
			e.serve(htmlReq("/invite/" + c.tok)),
			e.inviteFrom("192.0.2.7:1", c.tok, inviteForm("Carol", annaPassword), nil),
		} {
			what := c.name + []string{" GET", " POST"}[i]
			if rec.Code != c.code {
				t.Errorf("%s: %d, want %d", what, rec.Code, c.code)
			}
			checkInviteHeaders(t, what, rec)
			b := rec.Body.String()
			mustContain(t, b, c.want)
			mustNotContain(t, b, "<form", `name="password"`)
			if rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s sets a cookie", what)
			}
			// a made-up token only ever reads "not valid"
			for _, other := range []string{wantInviteExpired, wantInviteUsed, wantInviteCancelled, wantInviteUnknown} {
				if other != c.want && strings.Contains(b, html.EscapeString(other)) {
					t.Errorf("%s also says %q", what, other)
				}
			}
		}
	}
	if n := e.userCount(t); n != 2 {
		t.Errorf("users = %d", n)
	}
}

func TestInviteUnknownTokensAreThrottled(t *testing.T) {
	e := newEnv(t)
	a := e.accounts(t)
	tok := e.invite(t, a)
	const attacker = "192.0.2.66:1"
	// the token is looked at before the form: a weak password with an
	// unknown token reads "not valid" (nothing is hashed for it)
	for i := 0; i < 5; i++ {
		rec := e.inviteFrom(attacker, madeUpToken, inviteForm("Mallory", "short"), nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("guess %d: %d", i+1, rec.Code)
		}
		mustContain(t, rec.Body.String(), wantInviteUnknown)
	}
	for _, rec := range []*httptest.ResponseRecorder{
		e.inviteFrom(attacker, madeUpToken, inviteForm("Mallory", annaPassword), nil),
		e.inviteFrom(attacker, tok, inviteForm("Mallory", annaPassword), nil),
		func() *httptest.ResponseRecorder {
			r := htmlReq("/invite/" + tok)
			r.RemoteAddr = attacker
			return e.serve(r)
		}(),
	} {
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Errorf("throttled: %d %v", rec.Code, rec.Header())
		}
		checkInviteHeaders(t, "throttled", rec)
		mustContain(t, rec.Body.String(), "Too many attempts")
	}
	if n := e.userCount(t); n != 1 {
		t.Fatalf("users = %d", n)
	}
	// the login is the same limit
	if rec := e.loginFrom(attacker, url.Values{"username": {"Admin"}, "password": {testPassword}}); rec.Code != http.StatusTooManyRequests {
		t.Errorf("login from the throttled address: %d", rec.Code)
	}

	// typos never lock an address: a taken name, a refused name, a weak or
	// mismatched password
	if _, err := e.acc.CreateUser(context.Background(), "Anna", annaPassword); err != nil {
		t.Fatal(err)
	}
	const friend = "198.51.100.5:1"
	for i := 0; i < 3; i++ {
		for name, c := range map[string]struct {
			form url.Values
			want string
		}{
			"taken":    {inviteForm("ANNA", annaPassword), "That username is taken."},
			"rule":     {inviteForm("..", annaPassword), html.EscapeString(usernameRuleMsg)},
			"weak":     {inviteForm("bob", "short"), weakPasswordMsg},
			"mismatch": {url.Values{"username": {"bob"}, "password": {annaPassword}, "confirm": {annaPassword + "x"}}, "The two passwords are not the same."},
		} {
			rec := e.inviteFrom(friend, tok, c.form, nil)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("%s %d: %d", name, i, rec.Code)
			}
			b := rec.Body.String()
			mustContain(t, b, c.want, `action="/invite/`+tok+`"`)
			mustNotContain(t, b, annaPassword)
			if name == "taken" {
				mustContain(t, b, `value="ANNA"`)
			}
		}
	}
	if st, err := e.acc.InviteState(context.Background(), tok); err != nil || st != auth.InviteValid {
		t.Fatalf("state %v %v", st, err)
	}
	if rec := e.inviteFrom(friend, tok, inviteForm("Bob", annaPassword), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body.String())
	}
}

func TestInviteGetDoesNotConsume(t *testing.T) {
	e := newEnv(t)
	tok := e.invite(t, e.accounts(t))
	for i := 0; i < 3; i++ {
		if rec := e.serve(htmlReq("/invite/" + tok)); rec.Code != http.StatusOK {
			t.Fatalf("GET %d: %d", i, rec.Code)
		}
		r := httptest.NewRequest("HEAD", "/invite/"+tok, nil)
		if rec := e.serve(r); rec.Code != http.StatusOK {
			t.Fatalf("HEAD %d: %d", i, rec.Code)
		}
	}
	if rec := e.inviteFrom("192.0.2.1:1", tok, inviteForm("Anna", annaPassword), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body.String())
	}
}

func TestInvitePageOutsideAccountsMode(t *testing.T) {
	e := newEnv(t)
	check := func(mode string) {
		t.Helper()
		for i, rec := range []*httptest.ResponseRecorder{
			e.serve(htmlReq("/invite/x")),
			e.inviteFrom("192.0.2.1:1", "x", inviteForm("Anna", annaPassword), nil),
		} {
			if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" || rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s %d: %d %v", mode, i, rec.Code, rec.Header())
			}
			checkInviteHeaders(t, mode, rec)
			mustContain(t, rec.Body.String(), wantInviteUnknown)
		}
	}
	check("open")
	e.lock(t)
	check("password")
	if n := e.userCount(t); n != 1 {
		t.Errorf("users = %d", n)
	}
}

// TestInviteWithoutCalendarToken: an account made while its calendar token
// cannot be stored is still a success: the new user is logged in, and their
// Security page makes the token when it is shown.
func TestInviteWithoutCalendarToken(t *testing.T) {
	e := newEnv(t)
	tok := e.invite(t, e.accounts(t))
	if _, err := e.d.Exec(`CREATE TRIGGER no_cal BEFORE INSERT ON settings WHEN NEW.key = 'u.2.access.calendar_token'
		BEGIN SELECT RAISE(ABORT, 'no calendar token'); END`); err != nil {
		t.Fatal(err)
	}
	rec := e.inviteFrom("192.0.2.1:1", tok, inviteForm("Anna", annaPassword), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body.String())
	}
	c := sessionCookie(t, rec)
	if cal, err := e.acc.CalendarToken(context.Background(), 2); err != nil || cal != "" {
		t.Fatalf("calendar token %q %v", cal, err)
	}
	if _, err := e.d.Exec(`DROP TRIGGER no_cal`); err != nil {
		t.Fatal(err)
	}
	sec := e.secDo("GET", "/settings/security", nil, c)
	if sec.Code != http.StatusOK {
		t.Fatalf("security: %d", sec.Code)
	}
	cal, err := e.acc.CalendarToken(context.Background(), 2)
	if err != nil || cal == "" {
		t.Fatalf("calendar token after the page %q %v", cal, err)
	}
	mustContain(t, sec.Body.String(), "/calendar.ics?token="+cal)
	// shown again, the same token
	mustContain(t, e.secDo("GET", "/settings/security", nil, c).Body.String(), "/calendar.ics?token="+cal)
}

// TestInviteThrottleExpires: the wait ends with the window.
func TestInviteThrottleExpires(t *testing.T) {
	e := newEnv(t)
	tok := e.invite(t, e.accounts(t))
	for i := 0; i < 5; i++ {
		e.inviteFrom("192.0.2.66:1", "x", url.Values{}, nil)
	}
	if rec := e.inviteFrom("192.0.2.66:1", tok, inviteForm("Anna", annaPassword), nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled: %d", rec.Code)
	}
	*e.now = e.now.Add(loginWindow + time.Second)
	if rec := e.inviteFrom("192.0.2.66:1", tok, inviteForm("Anna", annaPassword), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("after the window: %d", rec.Code)
	}
}
