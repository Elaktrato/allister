package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/settings"
)

const testPassword = "correct horse battery"

// lock switches the env to password mode.
func (e *env) lock(t *testing.T) {
	t.Helper()
	if err := e.acc.EnablePassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
}

// req builds a request with options applied before it is served.
func (e *env) serve(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	return rec
}

func formReq(method, target string, form url.Values) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func htmlReq(target string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	r.Header.Set("Accept", "text/html,application/xhtml+xml")
	return r
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName || c.Name == secureSessionCookieName {
			return c
		}
	}
	t.Fatalf("no session cookie: %v", rec.Header())
	return nil
}

// login logs in and returns the session cookie.
func (e *env) login(t *testing.T) *http.Cookie {
	t.Helper()
	rec := e.serve(formReq("POST", "/login", url.Values{"password": {testPassword}}))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d %s", rec.Code, rec.Body.String())
	}
	return sessionCookie(t, rec)
}

func withCookie(r *http.Request, c *http.Cookie) *http.Request {
	r.AddCookie(c)
	return r
}

// TestOpenModeUnchanged: in open mode the guard changes nothing: the same
// status, headers and body as the server without it, and no cookie.
func TestOpenModeUnchanged(t *testing.T) {
	e := newEnv(t)
	e.post(okForm(), false) // one entry, so the list and home pages have data
	// the server without the guard, acting for the owner as the guard does in
	// open mode (without a user the handlers see nothing: TestNoUserSeesNothing);
	// the security headers wrap both alike
	raw := securityHeaders(refuseCrossOrigin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.srv.mux.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), auth.OwnerID)))
	})))
	reqs := []func() *http.Request{
		func() *http.Request { return htmlReq("/") },
		func() *http.Request { return htmlReq("/anime") },
		func() *http.Request {
			r := htmlReq("/anime")
			r.Header.Set("HX-Request", "true")
			return r
		},
		func() *http.Request { return httptest.NewRequest(http.MethodGet, "/calendar.ics", nil) },
		func() *http.Request { return httptest.NewRequest(http.MethodGet, "/healthz", nil) },
		func() *http.Request { return htmlReq("/settings") },
		func() *http.Request { return htmlReq("/login") },
		func() *http.Request {
			return formReq("POST", "/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}})
		},
	}
	for _, mk := range reqs {
		want := httptest.NewRecorder()
		raw.ServeHTTP(want, mk())
		got := e.serve(mk())
		name := mk().Method + " " + mk().URL.String()
		if got.Code != want.Code {
			t.Errorf("%s: status %d, without guard %d", name, got.Code, want.Code)
		}
		if got.Body.String() != want.Body.String() {
			t.Errorf("%s: body differs from the server without guard", name)
		}
		if g, w := got.Header(), want.Header(); len(g) != len(w) {
			t.Errorf("%s: headers %v, without guard %v", name, g, w)
		} else {
			for k := range w {
				if strings.Join(g.Values(k), "|") != strings.Join(w.Values(k), "|") {
					t.Errorf("%s: header %s %q, without guard %q", name, k, g.Values(k), w.Values(k))
				}
			}
		}
		if got.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s: sets a cookie", name)
		}
	}
	// login and logout in open mode go home without a cookie
	for _, r := range []*http.Request{htmlReq("/login"), formReq("POST", "/login", url.Values{"password": {"x"}}), formReq("POST", "/logout", nil), formReq("POST", "/logout/all", nil)} {
		rec := e.serve(r)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s %s in open mode: %d %v", r.Method, r.URL, rec.Code, rec.Header())
		}
	}
}

// routePath turns a mux pattern into a request path.
func routePath(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.ReplaceAll(path, "{$}", "")
	path = regexp.MustCompile(`\{[^}]*\.\.\.\}`).ReplaceAllString(path, "x")
	path = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(path, "1")
	if strings.HasSuffix(path, "/") && path != "/" {
		path += "x"
	}
	return method, path
}

func isPublicPattern(pattern string) bool {
	switch pattern {
	case "GET /healthz", "GET /static/", "GET /login", "POST /login", "POST /logout", "GET /appearance.css",
		"GET /invite/{token}", "POST /invite/{token}",
		"GET /p/{token}", "GET /p/{token}/{plugin}", "GET /p/{token}/covers/{name}":
		return true
	}
	for _, p := range publicPaths {
		if pattern == "GET "+p {
			return true
		}
	}
	return false
}

// TestEveryRouteGuarded walks every route registered on the router and
// asserts that, in password mode and without a session, none of them
// answers: pages redirect to the login page, htmx gets HX-Redirect,
// everything else 401.
func TestEveryRouteGuarded(t *testing.T) {
	e := newEnv(t)
	e.post(okForm(), false)
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.covers, "x"), []byte("cover"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.lock(t)
	routes := e.srv.mux.patterns
	if len(routes) < 100 {
		t.Fatalf("only %d routes recorded", len(routes))
	}
	seen := map[string]bool{}
	for _, p := range routes {
		seen[p] = true
	}
	for _, must := range []string{"GET /covers/", "GET /people/{id}", "POST /list/{id}/edit", "GET /anime", "GET /lists/{id}", "POST /goals", "POST /settings/appearance/preset", "GET /fonts/", "GET /calendar.ics", "POST /logout", "POST /logout/all"} {
		if !seen[must] {
			t.Errorf("route %q not recorded", must)
		}
	}
	checked := 0
	for _, p := range routes {
		if isPublicPattern(p) {
			continue
		}
		method, path := routePath(p)
		if method != "GET" && method != "POST" {
			t.Errorf("%s: unexpected method", p)
			continue
		}
		checked++
		if p == "GET /calendar.ics" { // the feed's own rule: a token, else 401
			for _, r := range []*http.Request{htmlReq(path), httptest.NewRequest(http.MethodGet, path, nil)} {
				if rec := e.serve(r); rec.Code != http.StatusUnauthorized {
					t.Errorf("%s: %d", p, rec.Code)
				}
			}
			continue
		}
		if method == "GET" {
			rec := e.serve(htmlReq(path))
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
				t.Errorf("%s page: %d %q", p, rec.Code, rec.Header().Get("Location"))
			}
			rec = e.serve(httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s: %d", p, rec.Code)
			}
			rec = e.serve(httptest.NewRequest(http.MethodHead, path, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("HEAD %s: %d", p, rec.Code)
			}
		}
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("HX-Request", "true")
		rec := e.serve(r)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("HX-Redirect"), "/login") || rec.Body.Len() != 0 {
			t.Errorf("%s htmx: %d %q %q", p, rec.Code, rec.Header().Get("HX-Redirect"), rec.Body.String())
		}
		if method == "POST" {
			rec := e.serve(formReq("POST", path, url.Values{"x": {"1"}}))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s: %d", p, rec.Code)
			}
		}
	}
	if checked < 100 {
		t.Errorf("only %d protected routes checked", checked)
	}
	// a path the mux would clean must not slip through a public prefix
	for _, p := range []string{"/static/../settings", "/static/..%2fsettings", "/healthz/../settings"} {
		if rec := e.serve(htmlReq(p)); rec.Code == http.StatusOK {
			t.Errorf("%s answered 200", p)
		}
	}
}

// routeLiteral matches a route pattern written in the source.
var routeLiteral = regexp.MustCompile(`"(GET|POST|PUT|PATCH|DELETE|HEAD) (/[^"]*)"`)

// TestRoutesAllRecorded cross-checks the recorded routes against the route
// patterns written in the package's source, so a route registered some other
// way (and so missed by TestEveryRouteGuarded) fails here.
func TestRoutesAllRecorded(t *testing.T) {
	e := newEnv(t)
	recorded := e.srv.mux.patterns
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(src, []byte("http.NewServeMux()")) && f != "server.go" {
			t.Errorf("%s builds its own mux", f)
		}
		for _, m := range routeLiteral.FindAllStringSubmatch(string(src), -1) {
			found++
			ok := false
			for _, r := range recorded {
				method, path, _ := strings.Cut(r, " ")
				if method != m[1] {
					continue
				}
				// plugin routes are written relative to their prefix
				if path == m[2] || strings.HasSuffix(path, m[2]) || (m[2] == "/" && !strings.Contains(strings.TrimPrefix(path, "/"), "/")) {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s: route %s %s is not recorded", f, m[1], m[2])
			}
		}
	}
	if found < 100 {
		t.Errorf("only %d route literals found", found)
	}
	if n := strings.Count(mustRead(t, "server.go"), "http.NewServeMux()"); n != 1 {
		t.Errorf("server.go builds %d muxes", n)
	}
}

func mustRead(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPublicPatternsPinned: the guard's public routes are exactly the
// reviewed list (isPublicPattern); a new public route is a deliberate change
// to both.
func TestPublicPatternsPinned(t *testing.T) {
	e := newEnv(t)
	want := []string{"GET /healthz", "GET /static/", "GET /appearance.css", "GET /login", "POST /login", "POST /logout",
		"GET /invite/{token}", "POST /invite/{token}",
		"GET /p/{token}", "GET /p/{token}/{plugin}", "GET /p/{token}/covers/{name}"}
	for _, p := range publicPaths {
		want = append(want, "GET "+p)
	}
	if len(publicPatterns) != len(want) {
		t.Errorf("%d public patterns, want %d: %v", len(publicPatterns), len(want), publicPatterns)
	}
	mounted := map[string]bool{}
	for _, p := range e.srv.mux.patterns {
		mounted[p] = true
	}
	for _, p := range want {
		if !publicPatterns[p] || !isPublicPattern(p) {
			t.Errorf("%q is not public", p)
		}
		if !mounted[p] && !strings.HasPrefix(p, "GET /static/") {
			t.Errorf("%q is not mounted", p)
		}
	}
	for p := range publicPatterns {
		if !isPublicPattern(p) {
			t.Errorf("unexpected public pattern %q", p)
		}
		// the guard answers every other path under /p/ with the link's 404
		// (linkRefused): exactly the three link routes are link paths
		_, path, _ := strings.Cut(p, " ")
		if isLinkPath(path) != strings.HasPrefix(path, "/p/{token}") {
			t.Errorf("%q: isLinkPath %v", p, isLinkPath(path))
		}
	}
	for path, want := range map[string]bool{
		"/p": true, "/p/": true, "/P/x": true, "//p/x": true, "/./p/x": true, "/x/../p/x": true, "/p/x/covers/y": true, "/p/x/../../y": true, "/P/x/../../y": true,
		"/": false, "/pp/x": false, "/u/x": false, "/x/p/y": false, "/covers/x": false, "/login": false,
	} {
		if isLinkPath(path) != want {
			t.Errorf("isLinkPath(%q) = %v, want %v", path, !want, want)
		}
	}
}

// TestPublicPathsStayOpen: in password mode the health check, the icons,
// the static files, the theme stylesheet and the login page answer without
// a session and set no cookie.
func TestPublicPathsStayOpen(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	rec := e.serve(httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("healthz: %d %q", rec.Code, rec.Body.String())
	}
	paths := append([]string{"/static/app.js", "/static/htmx.min.js", "/appearance.css", "/login"}, publicPaths...)
	for _, p := range paths {
		rec := e.serve(htmlReq(p))
		if rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
		if rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s sets a cookie", p)
		}
	}
	// the invite page answers without a session (here: not valid, as
	// outside Accounts mode every token is), never with the login redirect
	for _, r := range []*http.Request{htmlReq("/invite/x"), formReq("POST", "/invite/x", url.Values{})} {
		rec := e.serve(r)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("%s /invite/x: %d %v", r.Method, rec.Code, rec.Header())
		}
	}
	body := e.serve(htmlReq("/login")).Body.String()
	mustContain(t, body, `action="/login"`, `type="password"`, `name="password"`, "/static/app.css", "/appearance.css")
	// the login page shows no navigation (no list names, no plugin pages)
	mustNotContain(t, body, `href="/anime"`, `href="/lists"`, `href="/settings"`, "<script>", "style=")
}

func TestLoginFlow(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	// a page asks for login and comes back after it
	rec := e.serve(htmlReq("/anime?sort=title"))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login?next=%2Fanime%3Fsort%3Dtitle" {
		t.Fatalf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Error("redirect sets a cookie")
	}
	page := e.serve(htmlReq("/login?next=%2Fanime%3Fsort%3Dtitle")).Body.String()
	mustContain(t, page, `name="next" value="/anime?sort=title"`)
	// htmx: the page it came from, not the fragment
	r := httptest.NewRequest(http.MethodGet, "/anime/search?q=x", nil)
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Current-URL", "http://example.org/lists/3?x=1")
	rec = e.serve(r)
	if rec.Code != 200 || rec.Header().Get("HX-Redirect") != "/login?next=%2Flists%2F3%3Fx%3D1" {
		t.Errorf("htmx: %d %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	// wrong password
	rec = e.serve(formReq("POST", "/login", url.Values{"password": {"nope nope"}, "next": {"/anime"}}))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("wrong password: %d %v", rec.Code, rec.Header())
	}
	mustContain(t, rec.Body.String(), "Wrong password", `name="next" value="/anime"`)
	// right password
	rec = e.serve(formReq("POST", "/login", url.Values{"password": {testPassword}, "next": {"/anime?sort=title"}}))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/anime?sort=title" {
		t.Fatalf("login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookie(t, rec)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Secure || c.MaxAge < 80*24*3600 {
		t.Errorf("cookie flags %+v", c)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), c)); got.Code != 200 {
		t.Errorf("with session: %d", got.Code)
	}
	// already logged in: the login page goes on
	if got := e.serve(withCookie(htmlReq("/login?next=/lists"), c)); got.Code != http.StatusSeeOther || got.Header().Get("Location") != "/lists" {
		t.Errorf("login while logged in: %d %q", got.Code, got.Header().Get("Location"))
	}
	// an off-site next goes home
	for _, next := range []string{"//evil.example", `/\evil.example`, "https://evil.example", "/login"} {
		rec := e.serve(formReq("POST", "/login", url.Values{"password": {testPassword}, "next": {next}}))
		if rec.Header().Get("Location") != "/" {
			t.Errorf("next %q: %q", next, rec.Header().Get("Location"))
		}
	}
	// Secure: TLS, or https said by a trusted proxy only
	secure := func(mod func(r *http.Request)) bool {
		r := formReq("POST", "/login", url.Values{"password": {testPassword}})
		mod(r)
		return sessionCookie(t, e.serve(r)).Secure
	}
	if !secure(func(r *http.Request) { r.TLS = &tls.ConnectionState{} }) {
		t.Error("TLS: cookie not Secure")
	}
	if secure(func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }) {
		t.Error("untrusted proxy header made the cookie Secure")
	}
	if !secure(func(r *http.Request) {
		r.RemoteAddr = "10.0.0.2:4000"
		r.Header.Set("X-Forwarded-Proto", "https")
	}) {
		t.Error("trusted proxy https: cookie not Secure")
	}
	// the session label comes from the user agent
	r = formReq("POST", "/login", url.Values{"password": {testPassword}})
	r.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1\x01")
	e.serve(r)
	ss, err := e.acc.Sessions(context.Background(), auth.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]bool{}
	for _, s := range ss {
		labels[s.Label] = true
	}
	if !labels["Safari on iPhone"] {
		t.Errorf("labels %v", labels)
	}
	// a cookie for a session that does not exist is refused
	if got := e.serve(withCookie(htmlReq("/anime"), &http.Cookie{Name: sessionCookieName, Value: "forged"})); got.Code != http.StatusSeeOther {
		t.Errorf("forged cookie: %d", got.Code)
	}
	// a huge login body is refused
	big := formReq("POST", "/login", url.Values{"password": {strings.Repeat("a", 64<<10)}})
	if got := e.serve(big); got.Code != http.StatusRequestEntityTooLarge && got.Code != http.StatusBadRequest {
		t.Errorf("huge body: %d", got.Code)
	}
}

// TestGuardSetsUser: a request with a session carries the user id.
func TestGuardSetsUser(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	c := e.login(t)
	var got int64
	var ok bool
	h := e.srv.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok = auth.UserID(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), withCookie(htmlReq("/anime"), c))
	if !ok || got != auth.OwnerID {
		t.Errorf("user %d %v", got, ok)
	}
	// the nav offers Log out only with a session
	body := e.serve(withCookie(htmlReq("/settings"), c)).Body.String()
	mustContain(t, body, `action="/logout"`)
}

func TestOpenModeNavHasNoLogout(t *testing.T) {
	e := newEnv(t)
	mustNotContain(t, e.serve(htmlReq("/settings")).Body.String(), `action="/logout"`)
}

// TestUnknownModeFailsClosed: a broken access.mode setting serves nothing.
func TestUnknownModeFailsClosed(t *testing.T) {
	e := newEnv(t)
	if err := settings.New(e.d).Set(context.Background(), "access.mode", "bogus"); err != nil {
		t.Fatal(err)
	}
	if rec := e.serve(htmlReq("/anime")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unknown mode: %d", rec.Code)
	}
}

// TestAccountsModeIsLocked: the Accounts mode is a locked mode for the
// guard (fail closed): nothing protected is served without a session or a
// calendar token; a session is served as its user.
func TestAccountsModeIsLocked(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := settings.New(e.d).Set(ctx, "access.mode", auth.ModeAccounts); err != nil {
		t.Fatal(err)
	}
	if rec := e.serve(htmlReq("/anime")); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
		t.Errorf("no session: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("calendar without token: %d", rec.Code)
	}
	tok, err := e.acc.CreateSession(ctx, auth.OwnerID, "test")
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.serve(withCookie(htmlReq("/anime"), &http.Cookie{Name: sessionCookieName, Value: tok})); rec.Code != http.StatusOK {
		t.Errorf("with session: %d", rec.Code)
	}
}

func TestLoginThrottle(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	from := func(addr, pw string) *httptest.ResponseRecorder {
		r := formReq("POST", "/login", url.Values{"password": {pw}})
		r.RemoteAddr = addr
		return e.serve(r)
	}
	for i := range 5 {
		if rec := from("192.0.2.7:1", "wrong one!"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	rec := from("192.0.2.7:1", testPassword)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("throttled: %d %v", rec.Code, rec.Header())
	}
	mustContain(t, rec.Body.String(), "Too many attempts, try again in 15 minutes")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// another address is not affected
	if rec := from("192.0.2.8:1", testPassword); rec.Code != http.StatusSeeOther {
		t.Errorf("other address: %d", rec.Code)
	}
	// behind a trusted proxy the forwarded address counts
	for range 5 {
		r := formReq("POST", "/login", url.Values{"password": {"wrong one!"}})
		r.RemoteAddr = "10.0.0.2:1"
		r.Header.Set("X-Forwarded-For", "198.51.100.9")
		e.serve(r)
	}
	r := formReq("POST", "/login", url.Values{"password": {testPassword}})
	r.RemoteAddr = "10.0.0.2:1"
	r.Header.Set("X-Forwarded-For", "198.51.100.10")
	if rec := e.serve(r); rec.Code != http.StatusSeeOther {
		t.Errorf("other forwarded client: %d", rec.Code)
	}
	// once the window has passed the address may log in, and success resets
	*e.now = e.now.Add(15*time.Minute + time.Second)
	if rec := from("192.0.2.7:1", testPassword); rec.Code != http.StatusSeeOther {
		t.Errorf("after the window: %d", rec.Code)
	}
}

func TestLogoutEverywhere(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	a, b := e.login(t), e.login(t)
	rec := e.serve(withCookie(formReq("POST", "/logout", nil), a))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if c := sessionCookie(t, rec); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("cookie not cleared: %+v", c)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), a)); got.Code != http.StatusSeeOther {
		t.Errorf("ended session still works: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), b)); got.Code != 200 {
		t.Errorf("other session ended too: %d", got.Code)
	}
	c := e.login(t)
	rec = e.serve(withCookie(formReq("POST", "/logout/all", nil), c))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout all: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, s := range []*http.Cookie{b, c} {
		if got := e.serve(withCookie(htmlReq("/anime"), s)); got.Code != http.StatusSeeOther {
			t.Errorf("session survived log out everywhere: %d", got.Code)
		}
	}
	// without a session logout is refused (it is a protected route)
	if got := e.serve(formReq("POST", "/logout/all", nil)); got.Code != http.StatusUnauthorized {
		t.Errorf("anonymous logout all: %d", got.Code)
	}
}

func TestCalendarTokenGuard(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	tok, err := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	if err != nil || tok == "" {
		t.Fatalf("token %q %v", tok, err)
	}
	// another user's token opens that user's feed (TestCalendarFeedIsTheTokensUser)
	for _, target := range []string{"/calendar.ics", "/calendar.ics?token=", "/calendar.ics?token=wrong"} {
		if rec := e.serve(httptest.NewRequest(http.MethodGet, target, nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", target, rec.Code)
		}
	}
	c := e.login(t)
	if rec := e.serve(withCookie(httptest.NewRequest(http.MethodGet, "/calendar.ics", nil), c)); rec.Code != http.StatusUnauthorized {
		t.Errorf("session without token: %d", rec.Code)
	}
	rec := e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics?token="+url.QueryEscape(tok), nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "BEGIN:VCALENDAR") {
		t.Errorf("with token: %d", rec.Code)
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Error("calendar sets a cookie")
	}
	// the feed under the token is the owner's: never kept by a shared cache
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
}

// TestNoSecretsInLogs: login attempts, the calendar feed and logout log no
// password, session token or calendar token; a failed attempt logs the
// address.
func TestNoSecretsInLogs(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	e.lock(t)
	tok, _ := e.acc.CalendarToken(context.Background(), auth.OwnerID)
	r := formReq("POST", "/login", url.Values{"password": {"wrong-secret-1"}})
	r.RemoteAddr = "203.0.113.5:999"
	e.serve(r)
	for range 6 {
		r := formReq("POST", "/login", url.Values{"password": {"wrong-secret-2"}})
		r.RemoteAddr = "203.0.113.6:999"
		e.serve(r)
	}
	c := e.login(t)
	e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics?token="+tok, nil))
	e.serve(httptest.NewRequest(http.MethodGet, "/calendar.ics?token=wrong-cal-token", nil))
	e.serve(withCookie(htmlReq("/anime/nope/1"), c))
	e.serve(withCookie(formReq("POST", "/logout", nil), c))
	out := buf.String()
	for _, secret := range []string{testPassword, "wrong-secret-1", "wrong-secret-2", tok, "wrong-cal-token", c.Value, "pbkdf2"} {
		if strings.Contains(out, secret) {
			t.Errorf("log carries %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "203.0.113.5") || !strings.Contains(out, "203.0.113.6") {
		t.Errorf("failed attempts not logged with the address:\n%s", out)
	}
}

func TestSessionLabel(t *testing.T) {
	for ua, want := range map[string]string{
		"":           "Unknown device",
		"curl/8.4.0": "Unknown device",
		"Mozilla/5.0 (X11; Linux x86_64; rv:120.0) Gecko/20100101 Firefox/120.0":                                                        "Firefox on Linux",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0": "Edge on Windows",
		"Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36":                      "Chrome on Android",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 14_1) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1 Safari/605.1.15":            "Safari on macOS",
	} {
		if got := sessionLabel(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

// TestProtectedCachesArePrivate: in password mode a cacheable protected file
// (a cover) is marked private, so a shared cache never hands it to someone
// without a session.
func TestProtectedCachesArePrivate(t *testing.T) {
	e := newEnv(t)
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.covers, "c.jpg"), []byte("cover"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cc := e.get("/covers/c.jpg").Header().Get("Cache-Control"); !strings.Contains(cc, "public") {
		t.Fatalf("open mode cover: %q", cc)
	}
	open := e.serve(htmlReq("/anime"))
	if open.Header().Get("Cache-Control") != "" || strings.Contains(open.Header().Get("Vary"), "Cookie") {
		t.Fatalf("open mode page: %v", open.Header())
	}
	e.lock(t)
	c := e.login(t)
	private := func(what string, rec *httptest.ResponseRecorder, code int) {
		t.Helper()
		cc := rec.Header().Get("Cache-Control")
		if rec.Code != code || strings.Contains(cc, "public") || !strings.Contains(cc, "private") {
			t.Errorf("%s: %d %q", what, rec.Code, cc)
		}
		if !strings.Contains(strings.Join(rec.Header().Values("Vary"), ","), "Cookie") {
			t.Errorf("%s: Vary %q", what, rec.Header().Values("Vary"))
		}
	}
	private("cover", e.serve(withCookie(httptest.NewRequest(http.MethodGet, "/covers/c.jpg", nil), c)), 200)
	private("page", e.serve(withCookie(htmlReq("/anime"), c)), 200)
	private("404 page", e.serve(withCookie(htmlReq("/lists/999.css"), c)), 404)
	private("redirect", e.serve(withCookie(formReq("POST", "/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}), c)), http.StatusSeeOther)
	// answers without a session and the login page are never stored
	noStore := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: %d Cache-Control %q", what, rec.Code, cc)
		}
	}
	noStore("303", e.serve(htmlReq("/anime")))
	noStore("401", e.serve(httptest.NewRequest(http.MethodGet, "/anime", nil)))
	hx := httptest.NewRequest(http.MethodGet, "/anime", nil)
	hx.Header.Set("HX-Request", "true")
	noStore("htmx", e.serve(hx))
	noStore("login page", e.serve(htmlReq("/login")))
	noStore("wrong password", e.serve(formReq("POST", "/login", url.Values{"password": {"nope nope"}})))
	noStore("login redirect", e.serve(formReq("POST", "/login", url.Values{"password": {testPassword}})))
	noStore("logged in login page", e.serve(withCookie(htmlReq("/login"), c)))
}

// TestLoginReplacesPresentedSession: logging in with a session cookie ends
// that session before the new one starts.
func TestLoginReplacesPresentedSession(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	old := e.login(t)
	rec := e.serve(withCookie(formReq("POST", "/login", url.Values{"password": {testPassword}}), old))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: %d", rec.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), old)); got.Code != http.StatusSeeOther {
		t.Errorf("presented session survived the login: %d", got.Code)
	}
	if got := e.serve(withCookie(htmlReq("/anime"), sessionCookie(t, rec))); got.Code != 200 {
		t.Errorf("new session: %d", got.Code)
	}
	ss, _ := e.acc.Sessions(context.Background(), auth.OwnerID)
	if len(ss) != 1 {
		t.Errorf("%d sessions, want 1", len(ss))
	}
}

// TestThrottledAddressLoggedOncePerWait: a throttled address is logged once
// per wait period, not once per refused attempt.
func TestThrottledAddressLoggedOncePerWait(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	e := newEnv(t)
	e.lock(t)
	try := func(n int) {
		for range n {
			r := formReq("POST", "/login", url.Values{"password": {"wrong one!"}})
			r.RemoteAddr = "192.0.2.9:1"
			e.serve(r)
		}
	}
	try(9)
	if n := strings.Count(buf.String(), "refused from 192.0.2.9"); n != 1 {
		t.Errorf("%d refusal lines, want 1:\n%s", n, buf.String())
	}
	*e.now = e.now.Add(15*time.Minute + time.Second)
	try(9)
	if n := strings.Count(buf.String(), "refused from 192.0.2.9"); n != 2 {
		t.Errorf("%d refusal lines after the next wait, want 2", n)
	}
}

// TestModeReadErrorIs503: when the access mode cannot be read nothing is
// served: 503, never stored.
func TestModeReadErrorIs503(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	e.d.Close()
	for _, r := range []*http.Request{htmlReq("/anime"), httptest.NewRequest(http.MethodGet, "/calendar.ics", nil), formReq("POST", "/login", url.Values{"password": {testPassword}})} {
		rec := e.serve(r)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(rec.Body.String(), "Allister can't read its access setting right now") {
			t.Errorf("%s %s: %d %v %q", r.Method, r.URL, rec.Code, rec.Header(), rec.Body.String())
		}
	}
}

// TestModeReadErrorKeepsPublicRoutes: the guard decides public routes before
// it reads the access mode, so a failing read never takes down the health
// check, the static files or the icons; protected pages are refused (503).
func TestModeReadErrorKeepsPublicRoutes(t *testing.T) {
	e := newEnv(t)
	e.lock(t)
	e.d.Close()
	rec := e.serve(httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("healthz: %d %q", rec.Code, rec.Body.String())
	}
	for _, p := range append([]string{"/static/app.js"}, publicPaths...) {
		if rec := e.serve(httptest.NewRequest(http.MethodGet, p, nil)); rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if rec := e.serve(htmlReq("/settings")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("protected page: %d", rec.Code)
	}
}
