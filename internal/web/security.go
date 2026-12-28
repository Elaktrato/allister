package web

// Settings > Security: the access mode and its switches (the password lock
// and Accounts, admin only), and for every user their own password,
// calendar link and sessions. Every route here sits behind the guard (a
// session in Password and Accounts mode); the cross-origin check covers the
// POSTs like all others. The password is never rendered; the calendar token
// shows on this page, in the notice of enabling or renewing it and on the
// calendar page only.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"strconv"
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
	// Mode is the access mode; Locked is true in Password and Accounts mode
	// (the user's own password, calendar link and devices are shown).
	Mode   string
	Locked bool
	// Admin: the request user may switch the mode.
	Admin bool
	// Username is the request user's (Accounts mode); StoredUsername user
	// 1's, shown fixed when Accounts are switched on again.
	Username, StoredUsername string
	// OtherUsers: a user other than the admin exists.
	OtherUsers bool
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
	mux.HandleFunc("POST "+securityPath+"/enable", s.adminOnly(s.postSecurityEnable))
	mux.HandleFunc("POST "+securityPath+"/password", s.postSecurityPassword)
	mux.HandleFunc("POST "+securityPath+"/disable", s.adminOnly(s.postSecurityDisable))
	mux.HandleFunc("POST "+securityPath+"/accounts", s.adminOnly(s.postSecurityAccounts))
	mux.HandleFunc("POST "+securityPath+"/accounts/off", s.adminOnly(s.postSecurityAccountsOff))
	mux.HandleFunc("POST "+securityPath+"/calendar", s.postSecurityCalendar)
	mux.HandleFunc("POST "+securityPath+"/sessions/{hash}/logout", s.postSecuritySessionLogout)
}

// calendarURL is the feed link with the calendar token, for the host the
// request came to.
func (s *server) calendarURL(r *http.Request, token string) string {
	return s.siteURL(r) + "/calendar.ics?token=" + token
}

// feedURL is the feed link of the request's user and whether it is private:
// the plain address in Open mode, else the one with the user's token.
func (s *server) feedURL(r *http.Request) (link string, private bool, err error) {
	if s.deps.Access != nil {
		mode, err := s.deps.Access.Mode(r.Context())
		if err != nil {
			return "", false, err
		}
		if mode != auth.ModeOpen {
			tok, err := s.userCalendarToken(r.Context())
			if err != nil {
				return "", false, err
			}
			return s.calendarURL(r, tok), true, nil
		}
	}
	return s.siteURL(r) + "/calendar.ics", false, nil
}

// userCalendarToken is the calendar token of the request's user. A locked
// instance gives every user one; a token that could not be stored when the
// account was made is made now.
func (s *server) userCalendarToken(ctx context.Context) (string, error) {
	tok, err := s.deps.Access.CalendarToken(ctx, requestUser(ctx))
	if err != nil || tok != "" {
		return tok, err
	}
	return s.deps.Access.NewCalendarToken(ctx, requestUser(ctx))
}

// siteURL is the scheme and host the request came to, for links shown to
// be copied (the calendar link, an invite link) and the calendar feed's
// event links.
func (s *server) siteURL(r *http.Request) string {
	scheme := "http"
	if s.overTLS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// securityPageFor fills p from the store and the request.
func (s *server) securityPageFor(r *http.Request, p securityPage) (securityPage, error) {
	ctx := r.Context()
	mode, err := s.deps.Access.Mode(ctx)
	if err != nil {
		return p, err
	}
	p.Mode = mode
	p.Locked = mode != auth.ModeOpen
	p.Admin = s.isAdmin(ctx)
	p.Reset = s.deps.AccessReset
	p.MinLen = auth.MinPasswordLen
	p.ProxyWarning = auth.ForwardedUntrusted(r, s.deps.TrustedProxies)
	if p.Admin {
		n, err := s.deps.Access.UserCount(ctx)
		if err != nil {
			return p, err
		}
		p.OtherUsers = n > 1
		if mode != auth.ModeAccounts {
			admin, err := s.deps.Access.User(ctx, auth.OwnerID)
			if err != nil {
				return p, err
			}
			p.StoredUsername = admin.Username
		}
	}
	if !p.Locked {
		return p, nil
	}
	if mode == auth.ModeAccounts {
		u, err := s.deps.Access.User(ctx, requestUser(ctx))
		if err != nil {
			return p, err
		}
		p.Username = u.Username
	}
	tok, err := s.userCalendarToken(ctx)
	if err != nil {
		return p, err
	}
	p.CalendarURL = s.calendarURL(r, tok)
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
	if c, err := s.sessionCookieOf(r); err == nil {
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
		if fl, ok := s.flashes.take(s.now(), requestUser(r.Context()), tok); ok {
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
	if tok := s.flashes.put(s.now(), requestUser(r.Context()), flash{notice: notice}); tok != "" {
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
// settings throttle (its own count per client address and user, apart from
// the login page's, with the same limits and /64 grouping): it answers the
// request and returns false when that count has to wait. Keyed by user too,
// so another user behind the same address cannot lock the admin out of
// their own switches. The attempt is checked and counted in one step
// (Throttle.Attempt) before the (slow) check; the caller reports the outcome
// with currentChecked. A throttled count is logged once per wait.
func (s *server) checkCurrent(w http.ResponseWriter, r *http.Request) bool {
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	k := settingsKey(addr, requestUser(r.Context()))
	if wait := s.settingsThrottle.Attempt(k); wait > 0 {
		if s.refusals.first("settings "+k, s.now(), wait) {
			log.Printf("security: refused from %s: too many failed attempts", logSafe(addr))
		}
		w.Header().Set("Retry-After", retryAfter(wait))
		s.renderSecurity(w, r, http.StatusTooManyRequests, securityPage{Error: tooManyAttempts(wait)})
		return false
	}
	return true
}

// currentChecked finishes a checkCurrent attempt: a wrong password is logged
// with the address (never the password), a right one clears the user's
// count.
func (s *server) currentChecked(r *http.Request, err error) {
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		log.Printf("security: wrong current password from %s", logSafe(addr))
	case err == nil:
		s.settingsThrottle.Reset(settingsKey(addr, requestUser(r.Context())))
	}
}

// settingsKey is the settings throttle's key for a client address and user:
// the address grouped as the throttle groups it (an IPv6 client per /64,
// which the throttle cannot do for a key that is not an address), then the
// user id.
func settingsKey(addr string, userID int64) string {
	if a, err := netip.ParseAddr(addr); err == nil {
		a = a.WithZone("").Unmap()
		if a.Is6() {
			addr = netip.PrefixFrom(a, 64).Masked().String()
		} else {
			addr = a.String()
		}
	}
	return addr + " user " + strconv.FormatInt(userID, 10)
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
	if mode, err := s.deps.Access.Mode(r.Context()); err != nil {
		s.internalError(w, r, err)
		return
	} else if mode == auth.ModeAccounts {
		s.refuseSecurity(w, r, accountsOnMsg)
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
		case errors.Is(err, auth.ErrOtherUsers):
			s.refuseSecurity(w, r, "Other users exist. Switch Accounts on to manage them.")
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
func (s *server) currentToken(r *http.Request) string {
	if c, err := s.sessionCookieOf(r); err == nil {
		return c.Value
	}
	return ""
}

// requireLocked refuses (422) the actions that only make sense with a
// password (Password or Accounts mode): the user's own password, calendar
// link and sessions.
func (s *server) requireLocked(w http.ResponseWriter, r *http.Request) bool {
	mode, err := s.deps.Access.Mode(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return false
	}
	if mode == auth.ModeOpen {
		s.refuseSecurity(w, r, "The password lock is off.")
		return false
	}
	return true
}

// requirePasswordMode refuses (422) switching the password lock off in any
// mode but Password (Accounts mode has its own switch).
func (s *server) requirePasswordMode(w http.ResponseWriter, r *http.Request) bool {
	mode, err := s.deps.Access.Mode(r.Context())
	switch {
	case err != nil:
		s.internalError(w, r, err)
		return false
	case mode == auth.ModeAccounts:
		s.refuseSecurity(w, r, "Accounts are on. Switch them off instead.")
		return false
	case mode != auth.ModePassword:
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
	err := s.deps.Access.ChangePassword(r.Context(), requestUser(r.Context()), r.PostFormValue("current"), next, s.currentToken(r))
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
	if !s.securityForm(w, r) || !s.requirePasswordMode(w, r) || !s.checkCurrent(w, r) {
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
	mine := auth.HashToken(s.currentToken(r))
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

// usernameRuleMsg refuses a username outside the rules.
var usernameRuleMsg = fmt.Sprintf("Use a username of %d to %d letters, digits, '-', '_' or '.', starting with a letter or digit.", auth.MinUsernameLen, auth.MaxUsernameLen)

// The messages of the Accounts switches.
const (
	accountsOnMsg    = "Accounts are on. Switch them off first."
	otherUsersOffMsg = "Delete the other users first: Accounts can be switched off only while you are the only user."
)

// usernameRefusal words a refused username ("" for any other error). A
// username stored before is fixed (ErrBadUsername when another is given).
func usernameRefusal(err error) string {
	switch {
	case errors.Is(err, auth.ErrBadUsername):
		return usernameRuleMsg + " A username set before stays as it is."
	case errors.Is(err, auth.ErrUsernameTaken):
		return "That username is taken."
	}
	return ""
}

// postSecurityAccounts switches Accounts mode on, with the admin (user 1)
// named by the form's username. From Open the form sets the admin's
// password (password, confirm): every session ends, so the switcher gets a
// new one at once, and when that fails the switch is undone (as for the
// password lock), so the admin is never locked out by their own switch. From
// Password it asks for the current password (counted on the settings
// throttle): the password, this session and the calendar link stay, every
// other session ends.
func (s *server) postSecurityAccounts(w http.ResponseWriter, r *http.Request) {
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
	mode, err := s.deps.Access.Mode(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	username := r.PostFormValue("username")
	// the username is checked first: a typo in it is no guess at a password
	if auth.ValidUsername(username) != nil {
		s.refuseSecurity(w, r, usernameRuleMsg)
		return
	}
	switch mode {
	case auth.ModeAccounts:
		s.refuseSecurity(w, r, "Accounts are already on.")
	case auth.ModeOpen:
		s.accountsFromOpen(w, r, username)
	default:
		s.accountsFromPassword(w, r, username)
	}
}

func (s *server) accountsFromOpen(w http.ResponseWriter, r *http.Request, username string) {
	pw := r.PostFormValue("password")
	if pw != r.PostFormValue("confirm") {
		s.refuseSecurity(w, r, "The two passwords are not the same.")
		return
	}
	if auth.CheckNewPassword(pw) != nil {
		s.refuseSecurity(w, r, weakPasswordMsg)
		return
	}
	if err := s.deps.Access.EnableAccounts(r.Context(), username, pw, ""); err != nil {
		switch {
		case usernameRefusal(err) != "":
			s.refuseSecurity(w, r, usernameRefusal(err))
		case errors.Is(err, auth.ErrWeakPassword):
			s.refuseSecurity(w, r, weakPasswordMsg)
		case errors.Is(err, auth.ErrAlreadyEnabled):
			s.refuseSecurity(w, r, "Accounts are already on.")
		default:
			s.internalError(w, r, err)
		}
		return
	}
	// every session ended with the switch: the switcher logs in here, or
	// the switch is undone
	token, err := s.deps.Access.CreateSession(r.Context(), auth.OwnerID, sessionLabel(r.UserAgent()))
	if err != nil {
		log.Printf("security: accounts: session: %s", logSafe(err))
		if rerr := s.deps.Access.Reset(context.WithoutCancel(r.Context())); rerr != nil {
			s.internalError(w, r, fmt.Errorf("undo accounts after a failed session: %w", rerr))
			return
		}
		s.renderSecurity(w, r, http.StatusInternalServerError, securityPage{Error: "Allister could not log you in on this device. Accounts stay off; try again."})
		return
	}
	http.SetCookie(w, s.sessionCookie(r, token, int(auth.SessionLifetime/time.Second)))
	cal, err := s.deps.Access.CalendarToken(r.Context(), auth.OwnerID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectSecurity(w, r, "Accounts are on. Calendar apps need the new link: "+s.calendarURL(r, cal)+" (the old calendar link no longer works).")
}

func (s *server) accountsFromPassword(w http.ResponseWriter, r *http.Request, username string) {
	if !s.checkCurrent(w, r) {
		return
	}
	err := s.deps.Access.EnableAccounts(r.Context(), username, r.PostFormValue("current"), s.currentToken(r))
	s.currentChecked(r, err)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		s.refuseSecurity(w, r, "The current password is wrong.")
	case usernameRefusal(err) != "":
		s.refuseSecurity(w, r, usernameRefusal(err))
	case errors.Is(err, auth.ErrAlreadyEnabled):
		s.refuseSecurity(w, r, "Accounts are already on.")
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.redirectSecurity(w, r, "Accounts are on. Every other device was logged out.")
	}
}

// postSecurityAccountsOff switches Accounts mode off, to the password lock
// (the admin's password and this session stay) or to open (as switching the
// lock off), after the current password. It is refused while other users
// exist; pending invites are cancelled.
func (s *server) postSecurityAccountsOff(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	if !s.securityForm(w, r) {
		return
	}
	if !s.accountsMode(r) {
		s.refuseSecurity(w, r, "Accounts are off.")
		return
	}
	to := r.PostFormValue("to")
	if to != auth.ModePassword && to != auth.ModeOpen {
		s.refuseSecurity(w, r, "Choose the password lock or open.")
		return
	}
	if !s.checkCurrent(w, r) {
		return
	}
	err := s.deps.Access.DisableAccounts(r.Context(), r.PostFormValue("current"), to, s.currentToken(r))
	s.currentChecked(r, err)
	switch {
	case errors.Is(err, auth.ErrWrongPassword):
		s.refuseSecurity(w, r, "The current password is wrong.")
	case errors.Is(err, auth.ErrOtherUsers):
		s.refuseSecurity(w, r, otherUsersOffMsg)
	case errors.Is(err, auth.ErrNotAccounts):
		s.refuseSecurity(w, r, "Accounts are off.")
	case err != nil:
		s.internalError(w, r, err)
	case to == auth.ModeOpen:
		http.SetCookie(w, s.sessionCookie(r, "", -1))
		s.redirectSecurity(w, r, "Accounts are off. Everyone who can reach Allister can use it again, and the plain calendar link works.")
	default:
		s.redirectSecurity(w, r, "Accounts are off. The password lock stays on with your password; every other device was logged out.")
	}
}
