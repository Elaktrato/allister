package web

// The optional password lock: the guard in front of every route, the login
// page and logout. In open mode (the default) the guard passes every request
// through untouched: no cookie, no redirect, no header.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/auth"
)

const (
	// sessionCookieName names the session cookie over plain http;
	// secureSessionCookieName over https, where the __Host- prefix makes the
	// browser refuse it from a sibling subdomain (Secure, Path=/, no Domain).
	sessionCookieName       = "allister_session"
	secureSessionCookieName = "__Host-allister_session"
	// loginMaxFailures failed logins per client address within loginWindow
	// make that address wait.
	loginMaxFailures = 5
	loginWindow      = 15 * time.Minute
	// maxLoginBody caps the login form (a password is at most 1024 bytes).
	maxLoginBody = 8 << 10
	// maxCookieLen bounds a session cookie worth looking up (a token is 43
	// characters).
	maxCookieLen = 128
)

// publicPatterns are the routes answered without a session in password mode:
// the health check, the icons and manifest (publicPaths), the static files
// (CSS, JS, fonts: no user data), the theme stylesheet the login page needs
// (colours and font names only; the icons already carry the colours) and the
// login page itself, the invite page (its own token decides, see
// invite.go) and the profile link pages (likewise, see profile.go: GET
// only, the overview, the read-only lists and the covers those show).
// POST /logout is public too: it only ends the session
// the request carries, so an expired one still lands on the login page.
// Everything else needs a session.
var publicPatterns = func() map[string]bool {
	m := map[string]bool{
		"GET /healthz": true, "GET /static/": true, "GET /appearance.css": true,
		"GET /login": true, "POST /login": true, "POST /logout": true,
		"GET /invite/{token}": true, "POST /invite/{token}": true,
		"GET /p/{token}": true, "GET /p/{token}/{plugin}": true, "GET /p/{token}/covers/{name}": true,
	}
	for _, p := range publicPaths {
		m["GET "+p] = true
	}
	return m
}()

// calendarPattern is the feed route; in password mode it needs the calendar
// token instead of a session (calendar apps keep no cookies).
const calendarPattern = "GET /calendar.ics"

var loginTemplate = template.Must(template.New("login.html").Funcs(templateFuncs).ParseFS(templateFS, "templates/login.html"))

func (s *server) mountAccess(mux *routeMux) {
	mux.HandleFunc("GET /login", s.getLogin)
	mux.HandleFunc("POST /login", s.postLogin)
	mux.HandleFunc("POST /logout", s.postLogout)
	mux.HandleFunc("POST /logout/all", s.postLogoutAll)
	s.mountInvite(mux)
}

// accessMode reports whether the instance is locked (Password or Accounts
// mode). The mode is
// read on every request (one settings read), so a switch takes effect at
// once. The read ignores the request's cancellation: a client that has gone
// away does not change what the instance is. An error (a failed read or an
// unknown value) is logged and returned.
func (s *server) accessMode(r *http.Request) (locked bool, err error) {
	if s.deps.Access == nil {
		return false, nil
	}
	mode, err := s.deps.Access.Mode(context.WithoutCancel(r.Context()))
	if err != nil {
		log.Printf("access: %s", logSafe(err))
		return true, err
	}
	return mode != auth.ModeOpen, nil
}

// locked is accessMode for the handlers behind the guard: an error counts as
// locked (the guard has already refused the request in that case).
func (s *server) locked(r *http.Request) bool {
	locked, _ := s.accessMode(r)
	return locked
}

// publicLocked is accessMode for the public handlers that depend on the mode
// (login, logout), which the guard passes without reading it: when the mode
// cannot be read it answers 503 and returns ok false.
func (s *server) publicLocked(w http.ResponseWriter, r *http.Request) (locked, ok bool) {
	locked, err := s.accessMode(r)
	if err != nil {
		accessUnavailable(w)
		return false, false
	}
	return locked, true
}

// accessUnavailable refuses a request while the access mode cannot be read.
func accessUnavailable(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "Allister can't read its access setting right now.", http.StatusServiceUnavailable)
}

// guard wraps the router. A public route passes at once, before the mode is
// read, so a failing settings read never takes down the health check, the
// static files or the icons (the login and logout handlers read the mode
// themselves). Whether a route is public is decided by the pattern the
// router itself would pick for the request, so a path that the router cleans
// or redirects cannot slip through a public prefix. Every other request
// gets its user in the context (auth.WithUser, read by requestUser): in open
// mode (and without an access store) the owner, in password mode the
// session's user, or on the calendar feed the user of its token; without a
// session or token nothing is served. When the mode cannot be read nothing
// protected is served (503). Protected responses in password mode are
// marked private and vary by cookie (privateWriter).
func (s *server) guard(next http.Handler) http.Handler {
	// asOwner serves r as the owner: no access store (tests of other
	// features) and open mode act for user 1, as before there were users.
	asOwner := func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), auth.OwnerID)))
	}
	if s.deps.Access == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, pattern := s.mux.Handler(r); s.linkRefused(w, r, pattern) {
				return
			}
			asOwner(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := s.mux.Handler(r)
		if s.linkRefused(w, r, pattern) {
			return
		}
		if publicPatterns[pattern] {
			next.ServeHTTP(w, r)
			return
		}
		locked, err := s.accessMode(r)
		if err != nil {
			accessUnavailable(w)
			return
		}
		if !locked {
			asOwner(w, r)
			return
		}
		if pattern == calendarPattern {
			// the token travels in the query; it is never logged. The feed
			// is the token's user's.
			uid, ok := s.deps.Access.CheckCalendarToken(r.Context(), r.URL.Query().Get("token"))
			if !ok || uid <= 0 {
				w.Header().Set("Cache-Control", "no-store")
				http.Error(w, "calendar link required", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(&privateWriter{ResponseWriter: w}, r.WithContext(auth.WithUser(r.Context(), uid)))
			return
		}
		uid, token, ok := s.session(r)
		if !ok || uid <= 0 {
			s.unauthenticated(w, r)
			return
		}
		if wantsPage(r) && r.Header.Get("HX-Request") != "true" {
			// the cookie slides with the session: every page renews it
			http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionLifetime/time.Second)))
		}
		ctx := context.WithValue(auth.WithUser(r.Context(), uid), sessionCtxKey{}, true)
		next.ServeHTTP(&privateWriter{ResponseWriter: w}, r.WithContext(ctx))
	})
}

// linkRefused answers a request under /p/ that is not exactly one of the
// profile link's routes with the link's 404 (and its headers), before the
// mode or a session is looked at: a mangled link (a trailing slash, an extra
// or empty segment, dot segments, doubled slashes, /P/ in another case, any
// method but GET and HEAD) is never redirected, neither to the login page
// with the token in next nor to the cleaned path. It reports whether it
// answered.
func (s *server) linkRefused(w http.ResponseWriter, r *http.Request, pattern string) bool {
	p := r.URL.Path
	if !isLinkPath(p) {
		return false
	}
	if publicPatterns[pattern] && p == path.Clean(p) {
		return false
	}
	linkHeaders(w)
	s.profileGone(w, r)
	return true
}

// isLinkPath reports whether the (decoded) path p is under the profile
// link's prefix: its first segment is "p" in any case, as written or once
// cleaned. Both count: /p/<token>/../../x cleans to /x but still carries
// the token, and /x/../p/<token> cleans to a link path.
func isLinkPath(p string) bool {
	raw, _, _ := strings.Cut(strings.TrimLeft(p, "/"), "/")
	cleaned, _, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+p), "/"), "/")
	return strings.EqualFold(raw, "p") || strings.EqualFold(cleaned, "p")
}

// sessionCtxKey marks a request the guard let through on a session cookie
// (password mode): only such a request can log out.
type sessionCtxKey struct{}

// hasSession reports whether r came in on a session (password mode).
func hasSession(r *http.Request) bool {
	v, _ := r.Context().Value(sessionCtxKey{}).(bool)
	return v
}

// session resolves the session cookie of r.
func (s *server) session(r *http.Request) (userID int64, token string, ok bool) {
	c, err := s.sessionCookieOf(r)
	if err != nil || c.Value == "" || len(c.Value) > maxCookieLen {
		return 0, "", false
	}
	userID, ok, err = s.deps.Access.Session(r.Context(), c.Value)
	if err != nil {
		log.Printf("access: session lookup: %s", logSafe(err))
		return 0, "", false
	}
	return userID, c.Value, ok
}

// wantsPage reports whether r is a GET or HEAD for an HTML page.
func wantsPage(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.Contains(r.Header.Get("Accept"), "text/html")
}

// loginURL is the login page that continues at next.
func loginURL(next string) string {
	if next == "/" {
		return "/login"
	}
	return "/login?next=" + url.QueryEscape(next)
}

// unauthenticated answers a request without a session: htmx gets
// HX-Redirect to the login page (continuing at the page it came from), a page
// request a 303 to it, anything else 401. A POST never resumes after login.
func (s *server) unauthenticated(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("HX-Request") == "true" {
		next := "/"
		if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && u.Path != "" {
			next = auth.SafeNext(u.RequestURI())
		}
		w.Header().Set("HX-Redirect", loginURL(next))
		w.WriteHeader(http.StatusOK)
		return
	}
	if wantsPage(r) {
		w.Header().Set("Location", loginURL(auth.SafeNext(r.URL.RequestURI())))
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	http.Error(w, "login required", http.StatusUnauthorized)
}

// privateWriter keeps shared caches from storing a protected response for
// anyone else: a response without Cache-Control gets "private", a "public"
// one (covers, fonts) becomes "private", one that only sets a lifetime (the
// calendar feed's max-age) gets "private" in front, and every one varies by
// Cookie.
type privateWriter struct {
	http.ResponseWriter
	wrote bool
}

func (p *privateWriter) WriteHeader(code int) {
	if !p.wrote {
		p.wrote = true
		h := p.Header()
		switch cc := h.Get("Cache-Control"); {
		case cc == "":
			h.Set("Cache-Control", "private")
		case strings.Contains(cc, "public"):
			h.Set("Cache-Control", strings.ReplaceAll(cc, "public", "private"))
		case !strings.Contains(cc, "private") && !strings.Contains(cc, "no-store"):
			h.Set("Cache-Control", "private, "+cc)
		}
		h.Add("Vary", "Cookie")
	}
	p.ResponseWriter.WriteHeader(code)
}

func (p *privateWriter) Write(b []byte) (int, error) {
	if !p.wrote {
		p.WriteHeader(http.StatusOK)
	}
	return p.ResponseWriter.Write(b)
}

func (p *privateWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

// sessionCookie builds the session cookie; maxAge < 0 deletes it. It is
// Secure when the request came over TLS, or a trusted proxy says it did.
func (s *server) sessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // G124: Secure is set whenever the request came over https (TLS or a trusted proxy); plain-http LAN use needs it off
		Name: s.sessionCookieName(r), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.overTLS(r),
	}
}

// sessionCookieName is the session cookie's name for r: the __Host- name
// over https, the plain one otherwise. Only that name is read, so over https
// a plain-named cookie planted by a sibling subdomain is never a session.
func (s *server) sessionCookieName(r *http.Request) string {
	if s.overTLS(r) {
		return secureSessionCookieName
	}
	return sessionCookieName
}

// sessionCookieOf is r's session cookie (under the name for r).
func (s *server) sessionCookieOf(r *http.Request) (*http.Cookie, error) {
	return r.Cookie(s.sessionCookieName(r))
}

func (s *server) overTLS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	// with the header present, ForwardedUntrusted is false only for a
	// connection from a trusted proxy
	return strings.EqualFold(strings.TrimSpace(proto), "https") && !auth.ForwardedUntrusted(r, s.deps.TrustedProxies)
}

// loginView is the data of the login page.
type loginView struct {
	Next  string
	Error string
	// Accounts: the page asks for a username as well (Accounts mode).
	Accounts bool
}

// renderLogin writes the login page. It is a page of its own (not
// base.html): someone who is not logged in sees no navigation, so no list or
// plugin names.
func (s *server) renderLogin(w http.ResponseWriter, r *http.Request, status int, v loginView) {
	var buf bytes.Buffer
	if err := loginTemplate.Execute(&buf, v); err != nil {
		log.Printf("render login: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out := bytes.Replace(buf.Bytes(), []byte(appearanceMarker), s.appearanceLink(r.Context()), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(out)
}

func redirect(w http.ResponseWriter, to string) {
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusSeeOther)
}

// getLogin shows the login page (open mode: home; logged in: next).
func (s *server) getLogin(w http.ResponseWriter, r *http.Request) {
	if locked, ok := s.publicLocked(w, r); !ok {
		return
	} else if !locked {
		redirect(w, "/")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	next := auth.SafeNext(r.URL.Query().Get("next"))
	if _, _, ok := s.session(r); ok {
		redirect(w, next)
		return
	}
	s.renderLogin(w, r, http.StatusOK, loginView{Next: next, Accounts: s.accountsMode(r)})
}

// postLogin checks the password (Password mode) or the username and
// password (Accounts mode: every refusal reads the same, whether the
// username exists or not). The client address may try loginMaxFailures
// times per loginWindow; while it waits even the right password is refused.
// Each attempt is checked and counted in one step (Throttle.AttemptAt) before
// the slow check, so parallel guesses cannot exceed the limit; a success
// clears the count and replaces the session the browser presented. A failed
// attempt is logged with the address, never with the password; a throttled
// address once per wait. The throttle counts by address only, so trying
// many usernames from one address is limited too; in Accounts mode a
// success takes back only its own attempt (Throttle.ForgiveAt).
func (s *server) postLogin(w http.ResponseWriter, r *http.Request) {
	if locked, ok := s.publicLocked(w, r); !ok {
		return
	} else if !locked {
		redirect(w, "/")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	next := auth.SafeNext(r.PostFormValue("next"))
	mode, err := s.deps.Access.Mode(context.WithoutCancel(r.Context()))
	if err != nil {
		log.Printf("access: %s", logSafe(err))
		accessUnavailable(w)
		return
	}
	accounts := mode == auth.ModeAccounts
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	wait, attemptAt := s.throttle.AttemptAt(addr)
	if wait > 0 {
		if s.refusals.first(addr, s.now(), wait) {
			log.Printf("login: refused from %s: too many failed attempts", logSafe(addr))
		}
		w.Header().Set("Retry-After", retryAfter(wait))
		s.renderLogin(w, r, http.StatusTooManyRequests, loginView{Next: next, Error: tooManyAttempts(wait), Accounts: accounts})
		return
	}
	uid := auth.OwnerID
	if accounts {
		id, err := s.deps.Access.Login(r.Context(), r.PostFormValue("username"), r.PostFormValue("password"))
		switch {
		case errors.Is(err, auth.ErrWrongLogin):
			// the username is not logged either: it may be a password typed
			// into the wrong field
			log.Printf("login: wrong username or password from %s", logSafe(addr))
			s.renderLogin(w, r, http.StatusUnauthorized, loginView{Next: next, Error: "Wrong username or password.", Accounts: true})
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		}
		uid = id
	} else if !s.deps.Access.Check(r.Context(), r.PostFormValue("password")) {
		log.Printf("login: wrong password from %s", logSafe(addr))
		s.renderLogin(w, r, http.StatusUnauthorized, loginView{Next: next, Error: "Wrong password."})
		return
	}
	if accounts {
		// a login proves one account's password only: it takes back its
		// own attempt, while earlier failures stay counted (a user could
		// otherwise guess at another account, log in as themselves and
		// start over)
		s.throttle.ForgiveAt(addr, attemptAt)
	} else {
		// the one password is the owner's: knowing it ends the wait
		s.throttle.Reset(addr)
	}
	// the session this browser presented (if any) ends: one login, one session
	if c, err := s.sessionCookieOf(r); err == nil && c.Value != "" && len(c.Value) <= maxCookieLen {
		if err := s.deps.Access.DeleteSession(r.Context(), c.Value); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	token, err := s.deps.Access.CreateSession(r.Context(), uid, sessionLabel(r.UserAgent()))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionLifetime/time.Second)))
	redirect(w, next)
}

// retryAfter is a throttle wait as a Retry-After value (whole seconds,
// rounded up).
func retryAfter(wait time.Duration) string {
	return strconv.Itoa(int(math.Ceil(wait.Seconds())))
}

// tooManyAttempts words a throttle wait for a page.
func tooManyAttempts(wait time.Duration) string {
	mins := int(math.Ceil(wait.Minutes()))
	if mins <= 1 {
		return "Too many attempts, try again in 1 minute."
	}
	return fmt.Sprintf("Too many attempts, try again in %d minutes.", mins)
}

// refusalLog remembers until when a throttled key has been logged, so a
// refused key is logged once per wait period rather than once per attempt.
type refusalLog struct {
	mu    sync.Mutex
	until map[string]time.Time
}

// maxRefusalKeys bounds the remembered keys; past it expired ones are dropped
// (and, if all are live, the memory starts over: at worst a line repeats).
const maxRefusalKeys = 10000

// first reports whether key's refusal should be logged now; it then stays
// quiet for wait.
func (l *refusalLog) first(key string, now time.Time, wait time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Before(l.until[key]) {
		return false
	}
	if l.until == nil || len(l.until) >= maxRefusalKeys {
		for k, u := range l.until {
			if !now.Before(u) {
				delete(l.until, k)
			}
		}
		if l.until == nil || len(l.until) >= maxRefusalKeys {
			l.until = map[string]time.Time{}
		}
	}
	l.until[key] = now.Add(wait)
	return true
}

// postLogout ends the session of the request. It is public (see
// publicPatterns): without a valid session it only clears the cookie.
func (s *server) postLogout(w http.ResponseWriter, r *http.Request) {
	if locked, ok := s.publicLocked(w, r); !ok {
		return
	} else if !locked {
		redirect(w, "/")
		return
	}
	if c, err := s.sessionCookieOf(r); err == nil && c.Value != "" {
		if err := s.deps.Access.DeleteSession(r.Context(), c.Value); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	http.SetCookie(w, s.sessionCookie(r, "", -1))
	redirect(w, "/login")
}

// postLogoutAll ends every session of the user, this one included.
func (s *server) postLogoutAll(w http.ResponseWriter, r *http.Request) {
	if !s.locked(r) {
		redirect(w, "/")
		return
	}
	uid, ok := auth.UserID(r.Context())
	if !ok { // the guard lets no request without a session reach this
		http.Error(w, "login required", http.StatusUnauthorized)
		return
	}
	if err := s.deps.Access.DeleteAll(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	}
	http.SetCookie(w, s.sessionCookie(r, "", -1))
	redirect(w, "/login")
}

// sessionLabel names a session's device for Settings > Security from its
// user agent: "Firefox on Linux". Only fixed words are taken, so nothing of
// the header itself is stored.
func sessionLabel(ua string) string {
	browser := ""
	for _, b := range []struct{ token, name string }{
		{"Edg/", "Edge"}, {"EdgiOS/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"},
		{"CriOS/", "Chrome"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	} {
		if strings.Contains(ua, b.token) {
			browser = b.name
			break
		}
	}
	system := ""
	for _, o := range []struct{ token, name string }{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"},
		{"CrOS", "ChromeOS"}, {"Mac OS X", "macOS"}, {"Macintosh", "macOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, o.token) {
			system = o.name
			break
		}
	}
	switch {
	case browser != "" && system != "":
		return browser + " on " + system
	case browser != "":
		return browser
	case system != "":
		return system
	}
	return "Unknown device"
}
