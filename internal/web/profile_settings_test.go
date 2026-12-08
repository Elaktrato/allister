package web

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
)

var profileLinkRE = regexp.MustCompile(`/p/([A-Za-z0-9_-]{43})`)

// profileLinkOf is the path of the link shown on body ("" without one).
func profileLinkOf(body string) string {
	if m := profileLinkRE.FindString(body); m != "" {
		return m
	}
	return ""
}

func profilePage(t *testing.T, e *env, c *http.Cookie) string {
	t.Helper()
	rec := e.as(c, "GET", "/settings/profile", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings/profile: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", rec.Header().Get("Cache-Control"))
	}
	return rec.Body.String()
}

// profilePost posts one of the Profile forms and follows its redirect.
func profilePost(t *testing.T, e *env, c *http.Cookie, path string, form url.Values) string {
	t.Helper()
	rec := e.as(c, "POST", path, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST %s: %d %s", path, rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/settings/profile") || profileLinkRE.MatchString(loc) {
		t.Fatalf("POST %s redirects to %q", path, loc)
	}
	return e.as(c, "GET", loc, nil).Body.String()
}

func TestProfileSettingsPage(t *testing.T) {
	// Open mode: only the link switch, no preview before a link exists
	e := newEnv(t)
	body := profilePage(t, e, nil)
	mustContain(t, body, `action="/settings/profile/link"`, `aria-current="true"`, "Visible to anyone with the link")
	mustNotContain(t, body, "/settings/profile/accounts", "Visible to accounts", "/u/", "data-copy")
	if profileLinkOf(body) != "" {
		t.Fatal("a link before it was switched on")
	}
	body = profilePost(t, e, nil, "/settings/profile/link", url.Values{"on": {"1"}})
	link := profileLinkOf(body)
	if link == "" {
		t.Fatalf("no link after switching on:\n%s", body)
	}
	mustContain(t, body, `data-copy="profile-link"`, `action="/settings/profile/link/new"`, "http://example.com"+link, `href="`+link+`"`)
	mustNotContain(t, body, "/settings/profile/accounts")
	if rec := e.get(link); rec.Code != http.StatusOK {
		t.Fatalf("the link: %d", rec.Code)
	}

	// Accounts mode: both switches, the preview of the user's own profile
	e, c1, _ := profileEnv(t)
	body = profilePage(t, e, c1)
	mustContain(t, body, `action="/settings/profile/accounts"`, `action="/settings/profile/link"`, "Visible to accounts on this Allister", `href="/u/Owner"`)
	mustNotContain(t, body, "data-copy", "/settings/profile/link/new")
	// the tab is there for every user
	mustContain(t, e.as(c1, "GET", "/settings", nil).Body.String(), `href="/settings/profile"`)
}

func TestProfileSwitchesRevokeAtOnce(t *testing.T) {
	e, c1, c2 := profileEnv(t)
	if rec := e.as(c2, "GET", "/u/Owner", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("private profile: %d", rec.Code)
	}
	body := profilePost(t, e, c1, "/settings/profile/accounts", url.Values{"on": {"1"}})
	mustContain(t, body, `name="on" value="0"`)
	if rec := e.as(c2, "GET", "/u/Owner", nil); rec.Code != http.StatusOK {
		t.Fatalf("accounts on: %d", rec.Code)
	}
	profilePost(t, e, c1, "/settings/profile/accounts", url.Values{"on": {"0"}})
	if rec := e.as(c2, "GET", "/u/Owner", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("accounts off: %d", rec.Code)
	}
	if rec := e.as(c1, "GET", "/u/Owner", nil); rec.Code != http.StatusOK {
		t.Fatalf("the owner's preview: %d", rec.Code)
	}

	body = profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"1"}})
	l1 := profileLinkOf(body)
	if l1 == "" {
		t.Fatal("no link shown")
	}
	mustContain(t, body, `href="/u/Owner"`)
	if rec := e.as(nil, "GET", l1, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "U1Visible Show") {
		t.Fatalf("the link anonymously: %d", rec.Code)
	}
	body = profilePost(t, e, c1, "/settings/profile/link/new", url.Values{})
	l2 := profileLinkOf(body)
	if l2 == "" || l2 == l1 {
		t.Fatalf("new link %q old %q", l2, l1)
	}
	if rec := e.as(nil, "GET", l1, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("old link after New link: %d", rec.Code)
	}
	if rec := e.as(nil, "GET", l2, nil); rec.Code != http.StatusOK {
		t.Fatalf("new link: %d", rec.Code)
	}
	body = profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"0"}})
	if profileLinkOf(body) != "" {
		t.Fatal("a link shown while off")
	}
	for _, l := range []string{l1, l2} {
		if rec := e.as(nil, "GET", l, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s after off: %d", "link", rec.Code)
		}
	}
	p, _ := e.acc.Profile(context.Background(), 1)
	if p.Link != "" {
		t.Fatal("token kept after off")
	}
	body = profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"1"}})
	l3 := profileLinkOf(body)
	if l3 == "" || l3 == l1 || l3 == l2 {
		t.Fatalf("third link %q", l3)
	}
	for _, l := range []string{l1, l2} {
		if rec := e.as(nil, "GET", l, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("an earlier link after on again: %d", rec.Code)
		}
	}
	if rec := e.as(nil, "GET", l3, nil); rec.Code != http.StatusOK {
		t.Fatalf("third link: %d", rec.Code)
	}
}

func TestProfileSettingsAreTheUsers(t *testing.T) {
	e, c1, c2 := profileEnv(t)
	ctx := context.Background()
	b1 := profilePost(t, e, c1, "/settings/profile/link", url.Values{"on": {"1"}})
	l1 := profileLinkOf(b1)
	before, _ := e.acc.Profile(ctx, 1)

	// user ids in the form are ignored: only the request user's row changes
	form := url.Values{"on": {"1"}, "user_id": {"1"}, "id": {"1"}}
	profilePost(t, e, c2, "/settings/profile/accounts", form)
	b2 := profilePost(t, e, c2, "/settings/profile/link", form)
	l2 := profileLinkOf(b2)
	if l2 == "" || l2 == l1 {
		t.Fatalf("user 2's link %q (user 1's %q)", l2, l1)
	}
	mustNotContain(t, b2, l1, "/u/Owner")
	mustContain(t, b2, `href="/u/Second"`)
	after, _ := e.acc.Profile(ctx, 1)
	if after != before {
		t.Fatalf("user 1's profile changed: %+v -> %+v", before, after)
	}
	p2, _ := e.acc.Profile(ctx, 2)
	if !p2.Accounts || "/p/"+p2.Link != l2 {
		t.Fatalf("user 2's profile %+v", p2)
	}
	// user 2's New link and off leave user 1's link working
	profilePost(t, e, c2, "/settings/profile/link/new", url.Values{"user_id": {"1"}})
	profilePost(t, e, c2, "/settings/profile/link", url.Values{"on": {"0"}, "user_id": {"1"}})
	if rec := e.as(nil, "GET", l1, nil); rec.Code != http.StatusOK {
		t.Fatalf("user 1's link after user 2's changes: %d", rec.Code)
	}
	mustNotContain(t, profilePage(t, e, c2), l1)
	mustContain(t, profilePage(t, e, c1), "http://example.com"+l1)
}

func TestProfileSettingsRefusals(t *testing.T) {
	e, c1, _ := profileEnv(t)
	for _, on := range []string{"yes", "", "2", "true"} {
		for _, path := range []string{"/settings/profile/accounts", "/settings/profile/link"} {
			if rec := e.as(c1, "POST", path, url.Values{"on": {on}}); rec.Code != http.StatusBadRequest {
				t.Errorf("%s on=%q: %d", path, on, rec.Code)
			}
		}
	}
	if rec := e.as(c1, "POST", "/settings/profile/link/new", url.Values{}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("New link while off: %d", rec.Code)
	}
	if p, _ := e.acc.Profile(context.Background(), 1); p.Link != "" || p.Accounts {
		t.Fatalf("a refusal changed the profile: %+v", p)
	}
	// cross-origin POSTs are refused and change nothing
	for _, path := range []string{"/settings/profile/accounts", "/settings/profile/link", "/settings/profile/link/new"} {
		r := formReq("POST", path, url.Values{"on": {"1"}})
		r.AddCookie(c1)
		r.Header.Set("Origin", "http://evil.example")
		if rec := e.serve(r); rec.Code != http.StatusForbidden {
			t.Errorf("cross-origin %s: %d", path, rec.Code)
		}
	}
	if p, _ := e.acc.Profile(context.Background(), 1); p.Link != "" || p.Accounts {
		t.Fatalf("a cross-origin POST changed the profile: %+v", p)
	}
	// GET on the POST routes is not served
	if rec := e.as(c1, "GET", "/settings/profile/link", nil); rec.Code == http.StatusOK {
		t.Fatalf("GET /settings/profile/link: %d", rec.Code)
	}
}

// TestProfileSettingsKeepTheTokenOutOfLogsAndURLs: the token appears only in
// the page body of its owner: not in a redirect, a flash notice or the log.
func TestProfileSettingsKeepTheTokenOutOfLogsAndURLs(t *testing.T) {
	e, c1, _ := profileEnv(t)
	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(orig) })
	rec := e.as(c1, "POST", "/settings/profile/link", url.Values{"on": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("%d", rec.Code)
	}
	p, _ := e.acc.Profile(context.Background(), 1)
	if p.Link == "" {
		t.Fatal("no link")
	}
	loc := rec.Header().Get("Location")
	if strings.Contains(loc, p.Link) {
		t.Fatalf("token in the redirect %q", loc)
	}
	// the flash (shown once) is bound to the user and carries no link
	if rec := e.as(nil, "GET", loc, nil); strings.Contains(rec.Body.String(), "switched on") {
		t.Fatal("another session read the flash")
	}
	page := e.as(c1, "GET", loc, nil).Body.String()
	mustContain(t, page, "data-notice")
	if strings.Contains(buf.String(), p.Link) {
		t.Fatalf("token in the log: %s", buf.String())
	}
}

// TestProfileLinkSurvivesAccessSwitches: a shared link keeps working, with
// the same token, through every ordinary access-mode switch made with the
// real Settings > Security forms (docs/usage.md: the link works in every
// mode); only ALLISTER_RESET_ACCESS revokes it.
func TestProfileLinkSurvivesAccessSwitches(t *testing.T) {
	fe := newFixtureEnv(t)
	e := fe.env
	seedProfile(t, e)
	link := profileLinkOf(profilePost(t, e, nil, "/settings/profile/link", url.Values{"on": {"1"}}))
	if link == "" {
		t.Fatal("no link shown in Open mode")
	}
	check := func(step string, c *http.Cookie) {
		t.Helper()
		if rec := e.as(nil, "GET", link, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "U1Visible Show") {
			t.Fatalf("%s: shared link answers %d", step, rec.Code)
		}
		if got := profileLinkOf(profilePage(t, e, c)); got != link {
			t.Fatalf("%s: Settings > Profile shows %q, want the shared link", step, got)
		}
	}
	switchTo := func(step, path string, form url.Values, c *http.Cookie, mode string) *httptest.ResponseRecorder {
		t.Helper()
		rec := e.secDo("POST", path, form, c)
		if rec.Code != http.StatusSeeOther || e.mode(t) != mode {
			t.Fatalf("%s: %d, mode %q: %s", step, rec.Code, e.mode(t), rec.Body.String())
		}
		return rec
	}
	pw := url.Values{"password": {testPassword}, "confirm": {testPassword}}
	c := sessionCookie(t, switchTo("Open to Password", "/settings/security/enable", pw, nil, auth.ModePassword))
	check("Open to Password", c)
	switchTo("Password to Open", "/settings/security/disable", url.Values{"current": {testPassword}}, c, auth.ModeOpen)
	check("Password to Open", nil)
	c = sessionCookie(t, switchTo("Open to Accounts", "/settings/security/accounts",
		url.Values{"username": {"Owner"}, "password": {testPassword}, "confirm": {testPassword}}, nil, auth.ModeAccounts))
	check("Open to Accounts", c)
	switchTo("Accounts to Password", "/settings/security/accounts/off", url.Values{"to": {"password"}, "current": {testPassword}}, c, auth.ModePassword)
	check("Accounts to Password", c)
	rec := switchTo("Password to Accounts", "/settings/security/accounts", url.Values{"username": {"Owner"}, "current": {testPassword}}, c, auth.ModeAccounts)
	if nc := rec.Result().Cookies(); len(nc) > 0 {
		c = sessionCookie(t, rec)
	}
	check("Password to Accounts", c)
	switchTo("Accounts to Open", "/settings/security/accounts/off", url.Values{"to": {"open"}, "current": {testPassword}}, c, auth.ModeOpen)
	check("Accounts to Open", nil)
}
