package web

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
)

var calendarLinkRE = regexp.MustCompile(`/calendar\.ics\?token=([A-Za-z0-9_-]+)`)

// secDo serves a request with an optional session cookie.
func (e *env) secDo(method, target string, form url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	var r *http.Request
	if form != nil {
		r = formReq(method, target, form)
	} else {
		r = htmlReq(target)
		r.Method = method
	}
	if c != nil {
		r.AddCookie(c)
	}
	return e.serve(r)
}

// secFollow follows the redirect of rec (to the security page) with c.
func (e *env) secFollow(t *testing.T, rec *httptest.ResponseRecorder, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("want a redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/settings/security") {
		t.Fatalf("redirect to %q", loc)
	}
	return e.secDo("GET", loc, nil, c)
}

func (e *env) mode(t *testing.T) string {
	t.Helper()
	m, err := e.acc.Mode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSecurityEnable(t *testing.T) {
	e := newEnv(t)
	rec := e.get("/settings/security")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/settings/security/enable") {
		t.Fatalf("open page: %d", rec.Code)
	}
	if calendarLinkRE.MatchString(rec.Body.String()) {
		t.Error("open page shows a calendar token")
	}
	for name, form := range map[string]url.Values{
		"mismatch": {"password": {"long enough pw"}, "confirm": {"long enough px"}},
		"weak":     {"password": {"short"}, "confirm": {"short"}},
		"empty":    {},
	} {
		if got := e.secDo("POST", "/settings/security/enable", form, nil); got.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, got.Code)
		}
		if e.mode(t) != auth.ModeOpen {
			t.Fatalf("%s: locked", name)
		}
	}
	rec = e.secDo("POST", "/settings/security/enable", url.Values{"password": {testPassword}, "confirm": {testPassword}}, nil)
	if e.mode(t) != auth.ModePassword {
		t.Fatal("not locked")
	}
	c := sessionCookie(t, rec) // the switcher is logged in at once
	if !c.HttpOnly || c.Value == "" {
		t.Errorf("cookie %+v", c)
	}
	page := e.secFollow(t, rec, c)
	body := page.Body.String()
	if page.Code != 200 {
		t.Fatalf("page: %d", page.Code)
	}
	if !strings.Contains(body, "data-notice") || !strings.Contains(body, "Calendar apps need the new link") {
		t.Error("no calendar notice")
	}
	if strings.Contains(body, testPassword) {
		t.Error("password rendered")
	}
	m := calendarLinkRE.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no calendar link")
	}
	if tok, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID); tok != m[1] {
		t.Error("link carries the wrong token")
	}
	// enabling again is refused
	if got := e.secDo("POST", "/settings/security/enable", url.Values{"password": {"another password"}, "confirm": {"another password"}}, c); got.Code != http.StatusUnprocessableEntity {
		t.Errorf("enable twice: %d", got.Code)
	}
	if !e.acc.Check(context.Background(), testPassword) {
		t.Error("password replaced by a second enable")
	}
}

func TestSecurityChange(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a, b := e.login(t), e.login(t)
	post := func(form url.Values) *httptest.ResponseRecorder {
		return e.secDo("POST", "/settings/security/password", form, a)
	}
	next := "a brand new password"
	for name, form := range map[string]url.Values{
		"wrong current": {"current": {"nope nope nope"}, "new": {next}, "confirm": {next}},
		"mismatch":      {"current": {testPassword}, "new": {next}, "confirm": {next + "x"}},
		"weak":          {"current": {testPassword}, "new": {"short"}, "confirm": {"short"}},
	} {
		rec := post(form)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), next) || strings.Contains(rec.Body.String(), testPassword) {
			t.Errorf("%s: password echoed", name)
		}
		if !e.acc.Check(context.Background(), testPassword) {
			t.Fatalf("%s: password changed", name)
		}
	}
	rec := post(url.Values{"current": {testPassword}, "new": {next}, "confirm": {next}})
	if page := e.secFollow(t, rec, a); page.Code != 200 || !strings.Contains(page.Body.String(), "data-notice") {
		t.Fatalf("after change: %d", page.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != 200 {
		t.Errorf("this session ended: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), b)); got.Code != http.StatusSeeOther {
		t.Errorf("other session survived: %d", got.Code)
	}
	if !e.acc.Check(context.Background(), next) || e.acc.Check(context.Background(), testPassword) {
		t.Error("password not replaced")
	}
}

func TestSecurityDisable(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a := e.login(t)
	if rec := e.secDo("POST", "/settings/security/disable", url.Values{"current": {"wrong wrong"}}, a); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("wrong current: %d", rec.Code)
	}
	if e.mode(t) != auth.ModePassword {
		t.Fatal("unlocked by a wrong password")
	}
	rec := e.secDo("POST", "/settings/security/disable", url.Values{"current": {testPassword}}, a)
	if e.mode(t) != auth.ModeOpen {
		t.Fatal("still locked")
	}
	if c := sessionCookie(t, rec); c.MaxAge >= 0 {
		t.Errorf("cookie not cleared: %+v", c)
	}
	if page := e.secFollow(t, rec, nil); page.Code != 200 || !strings.Contains(page.Body.String(), "/settings/security/enable") {
		t.Errorf("open page after disable: %d", page.Code)
	}
	if got := e.get("/calendar.ics"); got.Code != 200 {
		t.Errorf("plain calendar url: %d", got.Code)
	}
}

func TestSecurityCalendarLink(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a := e.login(t)
	old, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	page := e.secDo("GET", "/settings/security", nil, a).Body.String()
	m := calendarLinkRE.FindStringSubmatch(page)
	if m == nil || m[1] != old {
		t.Fatal("page lacks the calendar link")
	}
	if !strings.Contains(page, "data-copy") {
		t.Error("no copy button")
	}
	rec := e.secDo("POST", "/settings/security/calendar", url.Values{}, a)
	body := e.secFollow(t, rec, a).Body.String()
	m = calendarLinkRE.FindStringSubmatch(body)
	if m == nil || m[1] == old {
		t.Fatal("link not replaced")
	}
	if !strings.Contains(body, "data-notice") {
		t.Error("no notice")
	}
	if got := e.get("/calendar.ics?token=" + old); got.Code != http.StatusUnauthorized {
		t.Errorf("old link: %d", got.Code)
	}
	if got := e.get("/calendar.ics?token=" + m[1]); got.Code != 200 {
		t.Errorf("new link: %d", got.Code)
	}
	// the token appears on no other settings page
	for _, p := range []string{"/settings", "/settings/notify", "/settings/appearance", "/settings/backup"} {
		if got := e.secDo("GET", p, nil, a).Body.String(); strings.Contains(got, m[1]) {
			t.Errorf("%s shows the calendar token", p)
		}
	}
}

func TestSecuritySessions(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a, b := e.login(t), e.login(t)
	page := e.secDo("GET", "/settings/security", nil, a).Body.String()
	if n := strings.Count(page, "This device"); n != 1 {
		t.Errorf("This device appears %d times", n)
	}
	hashes := regexp.MustCompile(`/settings/security/sessions/([0-9a-f]+)/logout`).FindAllStringSubmatch(page, -1)
	if len(hashes) != 2 {
		t.Fatalf("session rows: %d", len(hashes))
	}
	if strings.Contains(page, a.Value) || strings.Contains(page, b.Value) {
		t.Error("a session token is rendered")
	}
	// end the other one
	other := auth.HashToken(b.Value)
	rec := e.secDo("POST", "/settings/security/sessions/"+other+"/logout", url.Values{}, a)
	if got := e.secFollow(t, rec, a); got.Code != 200 {
		t.Fatalf("page: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), b)); got.Code != http.StatusSeeOther {
		t.Errorf("session not ended: %d", got.Code)
	}
	// an unknown hash is a no-op
	if rec := e.secDo("POST", "/settings/security/sessions/deadbeef/logout", url.Values{}, a); rec.Code != http.StatusSeeOther {
		t.Errorf("unknown hash: %d", rec.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != 200 {
		t.Error("own session ended by an unknown hash")
	}
	// ending this device lands on the login page
	rec = e.secDo("POST", "/settings/security/sessions/"+auth.HashToken(a.Value)+"/logout", url.Values{}, a)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Errorf("own logout: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c := sessionCookie(t, rec); c.MaxAge >= 0 {
		t.Error("cookie not cleared")
	}
	// the page offers log out everywhere
	c := e.login(t)
	if p := e.secDo("GET", "/settings/security", nil, c).Body.String(); !strings.Contains(p, `action="/logout/all"`) {
		t.Error("no log out everywhere")
	}
}

func TestSecurityPageWhileReset(t *testing.T) {
	e := newEnv(t)
	e.srv.deps.AccessReset = true
	rec := e.get("/settings/security")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "ALLISTER_RESET_ACCESS") {
		t.Fatalf("reset note missing: %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "/settings/security/enable") {
		t.Error("enable form offered while reset is set")
	}
	got := e.secDo("POST", "/settings/security/enable", url.Values{"password": {testPassword}, "confirm": {testPassword}}, nil)
	if got.Code != http.StatusUnprocessableEntity || !strings.Contains(got.Body.String(), "ALLISTER_RESET_ACCESS") {
		t.Errorf("enable while reset: %d", got.Code)
	}
	if e.mode(t) != auth.ModeOpen {
		t.Error("locked while reset is set")
	}
}

func TestSecurityProxyWarning(t *testing.T) {
	e := newEnv(t)
	const warn = "TRUSTED_PROXIES"
	req := func(remote, xff string) string {
		r := htmlReq("/settings/security")
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		return e.serve(r).Body.String()
	}
	if strings.Contains(req("192.0.2.1:1", ""), warn) {
		t.Error("warning without proxy headers")
	}
	if !strings.Contains(req("192.0.2.1:1", "203.0.113.5"), warn) {
		t.Error("no warning for forwarded headers from an untrusted address")
	}
	if strings.Contains(req("10.1.2.3:1", "203.0.113.5"), warn) {
		t.Error("warning for a trusted proxy")
	}
}

func TestSecurityTab(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/settings", "/settings/security"} {
		if body := e.get(p).Body.String(); !strings.Contains(body, `href="/settings/security"`) {
			t.Errorf("%s: no Security tab", p)
		}
	}
	if body := e.get("/settings/security").Body.String(); !strings.Contains(body, `aria-current="true"`) {
		t.Error("Security tab not current")
	}
}

func TestSecurityNeedsSession(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	if got := e.serve(htmlReq("/settings/security")); got.Code != http.StatusSeeOther {
		t.Errorf("anonymous page: %d", got.Code)
	}
	for _, p := range []string{"enable", "password", "disable", "calendar", "sessions/abc/logout"} {
		if got := e.serve(formReq("POST", "/settings/security/"+p, url.Values{})); got.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: %d", p, got.Code)
		}
	}
}

func TestSecurityWrongPasswordIsThrottled(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a := e.login(t)
	for i := 0; i < loginMaxFailures; i++ {
		e.secDo("POST", "/settings/security/disable", url.Values{"current": {"wrong wrong"}}, a)
	}
	got := e.secDo("POST", "/settings/security/disable", url.Values{"current": {testPassword}}, a)
	if got.Code != http.StatusTooManyRequests || e.mode(t) != auth.ModePassword {
		t.Errorf("right password during the wait: %d", got.Code)
	}
}

// TestLogoutWithoutSession: logging out needs no valid session (an expired
// one must still land on the login page); it ends only the session it was
// given. Logging out everywhere still needs one.
func TestLogoutWithoutSession(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	b := e.login(t)
	rec := e.serve(formReq("POST", "/logout", url.Values{}))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous logout: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c := sessionCookie(t, rec); c.MaxAge >= 0 {
		t.Error("cookie not cleared")
	}
	// a stale cookie
	stale := &http.Cookie{Name: sessionCookieName, Value: "not-a-session"}
	if rec := e.serve(withCookie(formReq("POST", "/logout", url.Values{}), stale)); rec.Code != http.StatusSeeOther {
		t.Errorf("stale logout: %d", rec.Code)
	}
	// it did not end anybody else's session
	if got := e.serve(withCookie(htmlReq("/anime"), b)); got.Code != 200 {
		t.Errorf("other session ended: %d", got.Code)
	}
	if got := e.serve(formReq("POST", "/logout/all", url.Values{})); got.Code != http.StatusUnauthorized {
		t.Errorf("anonymous logout all: %d", got.Code)
	}
}

// TestSecurityThrottleGroupsIPv6: wrong current passwords count per client
// address like failed logins, IPv6 clients per /64: six addresses of one /64
// share one count, so the sixth attempt waits (Retry-After rounded up like
// the login's). Each failure is logged with the address.
func TestSecurityThrottleGroupsIPv6(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	e.lock(t)
	a := e.login(t)
	from := func(i int, pw string) *httptest.ResponseRecorder {
		r := formReq("POST", "/settings/security/disable", url.Values{"current": {pw}})
		r.RemoteAddr = fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1)
		return e.serve(withCookie(r, a))
	}
	for i := 0; i < loginMaxFailures; i++ {
		if rec := from(i, "wrong wrong"); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	rec := from(loginMaxFailures, testPassword)
	if rec.Code != http.StatusTooManyRequests || e.mode(t) != auth.ModePassword {
		t.Fatalf("sixth address of the /64: %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "900" {
		t.Errorf("Retry-After %q, want 900", got)
	}
	if n := strings.Count(buf.String(), "security: wrong current password from 2001:db8:1:2::"); n != loginMaxFailures {
		t.Errorf("%d failure lines, want %d:\n%s", n, loginMaxFailures, buf.String())
	}
	if n := strings.Count(buf.String(), "security: refused from"); n != 1 {
		t.Errorf("%d refusal lines, want 1", n)
	}
	mustNotContain(t, buf.String(), "wrong wrong")
	// the login page keeps its own count: the address may still log in
	r := formReq("POST", "/login", url.Values{"password": {testPassword}})
	r.RemoteAddr = "[2001:db8:1:2::99]:1"
	if rec := e.serve(r); rec.Code != http.StatusSeeOther {
		t.Errorf("login from the /64: %d", rec.Code)
	}
}

// TestLoginThrottleGroupsIPv6 pins the login side: six addresses of one /64
// share one count.
func TestLoginThrottleGroupsIPv6(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	from := func(i int, pw string) *httptest.ResponseRecorder {
		r := formReq("POST", "/login", url.Values{"password": {pw}})
		r.RemoteAddr = fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1)
		return e.serve(r)
	}
	for i := 0; i < loginMaxFailures; i++ {
		if rec := from(i, "wrong one!"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	if rec := from(loginMaxFailures, testPassword); rec.Code != http.StatusTooManyRequests {
		t.Errorf("sixth address of the /64: %d", rec.Code)
	}
}

// TestSecurityNewPasswordCheckedFirst: a mismatched or badly sized new
// password is refused before the current password is looked at, so it does
// not count as a guess.
func TestSecurityNewPasswordCheckedFirst(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a := e.login(t)
	long := strings.Repeat("x", auth.MaxPasswordLen+1)
	for i := 0; i < loginMaxFailures+2; i++ {
		for name, form := range map[string]url.Values{
			"mismatch": {"current": {"wrong wrong"}, "new": {"a brand new one"}, "confirm": {"a brand new two"}},
			"short":    {"current": {"wrong wrong"}, "new": {"short"}, "confirm": {"short"}},
			"long":     {"current": {"wrong wrong"}, "new": {long}, "confirm": {long}},
		} {
			if rec := e.secDo("POST", "/settings/security/password", form, a); rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("%s %d: %d", name, i, rec.Code)
			}
		}
	}
	next := "a brand new password"
	rec := e.secDo("POST", "/settings/security/password", url.Values{"current": {testPassword}, "new": {next}, "confirm": {next}}, a)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("change after typos: %d", rec.Code)
	}
}

// TestSecurityPasswordLength: too short and too long new passwords get a 422
// with the allowed range, when enabling and when changing.
func TestSecurityPasswordLength(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("y", auth.MaxPasswordLen+1)
	for _, pw := range []string{"short", long} {
		rec := e.secDo("POST", "/settings/security/enable", url.Values{"password": {pw}, "confirm": {pw}}, nil)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("enable %d bytes: %d", len(pw), rec.Code)
		}
		mustContain(t, rec.Body.String(), "8 to 1024 characters")
	}
	e.lock(t)
	a := e.login(t)
	for _, pw := range []string{"short", long} {
		rec := e.secDo("POST", "/settings/security/password", url.Values{"current": {testPassword}, "new": {pw}, "confirm": {pw}}, a)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("change %d bytes: %d", len(pw), rec.Code)
		}
		mustContain(t, rec.Body.String(), "8 to 1024 characters")
	}
}

// TestSecurityEnableRollsBackWithoutSession: when the switcher's session
// cannot be created the lock is switched off again (password, sessions and
// calendar token gone) and the page says so, so the owner is never locked
// out by their own switch.
func TestSecurityEnableRollsBackWithoutSession(t *testing.T) {
	e := newEnv(t)
	if _, err := e.d.Exec(`CREATE TRIGGER fail_sessions BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	rec := e.secDo("POST", "/settings/security/enable", url.Values{"password": {testPassword}, "confirm": {testPassword}}, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("enable: %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The password lock stays off")
	if rec.Header().Get("Set-Cookie") != "" {
		t.Error("a cookie was set")
	}
	if e.mode(t) != auth.ModeOpen {
		t.Fatal("left locked")
	}
	if e.acc.Check(context.Background(), testPassword) {
		t.Error("password kept")
	}
	if tok, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID); tok != "" {
		t.Error("calendar token kept")
	}
}

// TestCopyButtonKeepsItsLabel: the copy handler reads the button's label
// once (data-label), so a second click while "Copied" shows cannot make
// that the label. (Behaviour checked by hand in a DOM stub; this pins it.)
func TestCopyButtonKeepsItsLabel(t *testing.T) {
	js, err := staticFS.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(js), `btn.setAttribute("data-label", btn.textContent)`)
	mustContain(t, string(js), `var label = btn.getAttribute("data-label");`)
}
