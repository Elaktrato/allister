package web

// Settings > Security: switch the password lock on and off, change the
// password, the calendar link and the sessions. Every route here sits behind
// the guard (a session in password mode); the cross-origin check covers the
// POSTs like all others. The password is never rendered; the calendar token
// shows on this page and in the notice of enabling or renewing it only.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/allister/allister/internal/auth"
)

const (
	securityPath = "/settings/security"
	// securityResetNote is shown, and given as the reason enabling is
	// refused, while the reset variable is set.
	securityResetNote = "The password lock was reset by ALLISTER_RESET_ACCESS. Remove that variable and restart Allister to lock again."
)

// securitySession is one row of the session list.
type securitySession struct {
	Hash, Label, Created, LastUsed string
	ThisDevice                     bool
}

// securityPage is the data of Settings > Security.
type securityPage struct {
	Error, Notice string
	Locked        bool
	// Reset is true while ALLISTER_RESET_ACCESS is set.
	Reset bool
	// ProxyWarning: the request carries proxy headers from an address that
	// is not a trusted proxy.
	ProxyWarning bool
	CalendarURL  string
	Sessions     []securitySession
	MinLen       int
}

func (s *server) mountSecurity(mux *routeMux) {
	mux.HandleFunc("GET "+securityPath, s.getSecurity)
	mux.HandleFunc("POST "+securityPath+"/enable", s.postSecurityEnable)
	mux.HandleFunc("POST "+securityPath+"/password", s.postSecurityPassword)
	mux.HandleFunc("POST "+securityPath+"/disable", s.postSecurityDisable)
	mux.HandleFunc("POST "+securityPath+"/calendar", s.postSecurityCalendar)
	mux.HandleFunc("POST "+securityPath+"/sessions/{hash}/logout", s.postSecuritySessionLogout)
}

// calendarURL is the feed link with the calendar token, for the host the
// request came to.
func (s *server) calendarURL(r *http.Request, token string) string {
	scheme := "http"
	if s.overTLS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/calendar.ics?token=" + token
}

// securityPageFor fills p from the store and the request.
func (s *server) securityPageFor(r *http.Request, p securityPage) (securityPage, error) {
	ctx := r.Context()
	mode, err := s.deps.Access.Mode(ctx)
	if err != nil {
		return p, err
	}
	p.Locked = mode == auth.ModePassword
	p.Reset = s.deps.AccessReset
	p.MinLen = auth.MinPasswordLen
	p.ProxyWarning = auth.ForwardedUntrusted(r, s.deps.TrustedProxies)
	if !p.Locked {
		return p, nil
	}
	tok, err := s.deps.Access.CalendarToken(ctx, requestUser(ctx))
	if err != nil {
		return p, err
	}
	if tok != "" {
		p.CalendarURL = s.calendarURL(r, tok)
	}
	uid, _ := auth.UserID(ctx)
	list, err := s.deps.Access.Sessions(ctx, uid)
	if err != nil {
		return p, err
	}
	loc := time.UTC
	if s.deps.Settings != nil {
		loc = s.setFor(ctx).TimeLocation(ctx)
	}
	mine := ""
	if c, err := r.Cookie(sessionCookieName); err == nil {
		mine = auth.HashToken(c.Value)
	}
	for _, si := range list {
		p.Sessions = append(p.Sessions, securitySession{
			Hash: si.Hash, Label: si.Label, ThisDevice: si.Hash == mine,
			Created:  si.CreatedAt.In(loc).Format(backupTimeLayout),
			LastUsed: si.LastSeen.In(loc).Format(backupTimeLayout),
		})
	}
	return p, nil
}

func (s *server) securityAvailable() bool { return s.deps.Access != nil }

// getSecurity renders the page, with the one-time notice of the POST that
// redirected here.
func (s *server) getSecurity(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	var p securityPage
	if tok := r.URL.Query().Get("done"); tok != "" {
		if fl, ok := s.flashes.take(s.now(), tok); ok {
			p.Notice, p.Error = fl.notice, fl.err
		}
	}
	s.renderSecurity(w, r, http.StatusOK, p)
}

func (s *server) renderSecurity(w http.ResponseWriter, r *http.Request, status int, p securityPage) {
	p, err := s.securityPageFor(r, p)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderStatus(w, r, status, "settings_security", p)
}

// refuseSecurity re-renders the page with a 422 and msg.
func (s *server) refuseSecurity(w http.ResponseWriter, r *http.Request, msg string) {
	s.renderSecurity(w, r, http.StatusUnprocessableEntity, securityPage{Error: msg})
}

// redirectSecurity answers a POST with a redirect to the page showing notice
// once.
func (s *server) redirectSecurity(w http.ResponseWriter, r *http.Request, notice string) {
	target := securityPath
	if tok := s.flashes.put(s.now(), flash{notice: notice}); tok != "" {
		target += "?done=" + tok
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// securityForm parses a small form (a password is at most 1024 bytes).
func (s *server) securityForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// weakPasswordMsg refuses a new password outside the allowed length.
var weakPasswordMsg = fmt.Sprintf("Use a password of %d to %d characters.", auth.MinPasswordLen, auth.MaxPasswordLen)

// checkCurrent counts an attempt at the current password against the
// settings throttle (its own count per client address, the same limits and
// /64 grouping as the login page's); it answers the request and returns
// false when the address has to wait. The attempt is checked and counted in
// one step (Throttle.Attempt) before the (slow) check; the caller reports the
// outcome with currentChecked. A throttled address is logged once per wait.
func (s *server) checkCurrent(w http.ResponseWriter, r *http.Request) bool {
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	if wait := s.settingsThrottle.Attempt(addr); wait > 0 {
		if s.refusals.first("settings "+addr, s.now(), wait) {
			log.Printf("security: refused from %s: too many failed attempts", logSafe(addr))
		}
		w.Header().Set("Retry-After", retryAfter(wait))
		s.renderSecurity(w, r, http.StatusTooManyRequests, securityPage{Error: tooManyAttempts(wait)})
		return false
	}
	return true
}

// currentChecked finishes a checkCurrent attempt: a wrong password is logged
// with the address (never the password), a right one clears the count.
func (s *server) currentChecked(r *http.Request, err error) {
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		log.Printf("security: wrong current password from %s", logSafe(addr))
	case err == nil:
		s.settingsThrottle.Reset(addr)
	}
}

func (s *server) postSecurityEnable(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.securityForm(w, r) {
		return
	}
	if s.deps.AccessReset {
		s.refuseSecurity(w, r, securityResetNote)
		return
	}
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("confirm") {
		s.refuseSecurity(w, r, "The two passwords are not the same.")
		return
	}
	if auth.CheckNewPassword(pw) != nil {
		s.refuseSecurity(w, r, weakPasswordMsg)
		return
	}
	if err := s.deps.Access.EnablePassword(r.Context(), pw); err != nil {
		switch {
		case errors.Is(err, auth.ErrWeakPassword):
			s.refuseSecurity(w, r, weakPasswordMsg)
		case errors.Is(err, auth.ErrAlreadyEnabled):
			s.refuseSecurity(w, r, "The password lock is already on. Use Change password.")
		default:
			s.internalError(w, r, err)
		}
		return
	}
	// the switcher stays logged in; without a session the lock is switched
	// off again, so the switch can never lock its owner out
	token, err := s.deps.Access.CreateSession(r.Context(), auth.OwnerID, sessionLabel(r.UserAgent()))
	if err != nil {
		log.Printf("security: enable: session: %s", logSafe(err))
		if rerr := s.deps.Access.Reset(context.WithoutCancel(r.Context())); rerr != nil {
			s.internalError(w, r, fmt.Errorf("undo the lock after a failed session: %w", rerr))
			return
		}
		s.renderSecurity(w, r, http.StatusInternalServerError, securityPage{Error: "Allister could not log you in on this device. The password lock stays off; try again."})
		return
	}
	http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionLifetime/time.Second)))
	cal, err := s.deps.Access.CalendarToken(r.Context(), requestUser(r.Context()))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectSecurity(w, r, "The password lock is on. Calendar apps need the new link: "+s.calendarURL(r, cal)+" (the old calendar link no longer works).")
}

// currentToken is the plain session token of the request.
func currentToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil {
		return c.Value
	}
	return ""
}

// requireLocked refuses (422) the actions that only make sense while the
// lock is on.
func (s *server) requireLocked(w http.ResponseWriter, r *http.Request) bool {
	mode, err := s.deps.Access.Mode(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return false
	}
	if mode != auth.ModePassword {
		s.refuseSecurity(w, r, "The password lock is off.")
		return false
	}
	return true
}

func (s *server) postSecurityPassword(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.securityForm(w, r) || !s.requireLocked(w, r) {
		return
	}
	next := r.PostFormValue("new")
	// the new password is checked first: a typo in it is no guess at the
	// current one
	if next != r.PostFormValue("confirm") {
		s.refuseSecurity(w, r, "The two new passwords are not the same.")
		return
	}
	if auth.CheckNewPassword(next) != nil {
		s.refuseSecurity(w, r, weakPasswordMsg)
		return
	}
	if !s.checkCurrent(w, r) {
		return
	}
	err := s.deps.Access.ChangePassword(r.Context(), requestUser(r.Context()), r.PostFormValue("current"), next, currentToken(r))
	s.currentChecked(r, err)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		s.refuseSecurity(w, r, "The current password is wrong.")
	case errors.Is(err, auth.ErrWeakPassword):
		s.refuseSecurity(w, r, weakPasswordMsg)
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.redirectSecurity(w, r, "Password changed. Every other device was logged out.")
	}
}

func (s *server) postSecurityDisable(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.securityForm(w, r) || !s.requireLocked(w, r) || !s.checkCurrent(w, r) {
		return
	}
	err := s.deps.Access.Disable(r.Context(), r.PostFormValue("current"))
	s.currentChecked(r, err)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		s.refuseSecurity(w, r, "The current password is wrong.")
	case err != nil:
		s.internalError(w, r, err)
	default:
		http.SetCookie(w, s.sessionCookie(r, "", -1))
		s.redirectSecurity(w, r, "The password lock is off. Everyone who can reach Allister can use it again, and the plain calendar link works.")
	}
}

func (s *server) postSecurityCalendar(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.requireLocked(w, r) {
		return
	}
	tok, err := s.deps.Access.NewCalendarToken(r.Context(), requestUser(r.Context()))
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectSecurity(w, r, "New calendar link: "+s.calendarURL(r, tok)+" (the old one no longer works; update your calendar apps).")
}

// postSecuritySessionLogout ends one session of the user. Ending this
// device's own lands on the login page.
func (s *server) postSecuritySessionLogout(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.requireLocked(w, r) {
		return
	}
	uid, _ := auth.UserID(r.Context())
	list, err := s.deps.Access.Sessions(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	hash := strings.ToLower(r.PathValue("hash"))
	mine := auth.HashToken(currentToken(r))
	for _, si := range list {
		if si.Hash != hash {
			continue
		}
		if err := s.deps.Access.DeleteSessionByHash(r.Context(), hash); err != nil {
			s.internalError(w, r, err)
			return
		}
		if hash == mine {
			http.SetCookie(w, s.sessionCookie(r, "", -1))
			redirect(w, "/login")
			return
		}
		s.redirectSecurity(w, r, "That device was logged out.")
		return
	}
	s.redirectSecurity(w, r, "")
}
