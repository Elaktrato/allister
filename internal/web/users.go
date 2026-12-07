package web

// Settings > Users: the admin's page in Accounts mode. It lists every user
// with numbers only (created, last activity, entry count; never a title of
// another user's library), creates users, resets a user's password (which
// ends that user's sessions), deletes a user with all their data after the
// username is typed exactly, and creates and cancels invite links. Every
// route is admin-only and answers 404 outside Accounts mode, even to the
// admin; the cross-origin check covers the POSTs like all others. The admin
// changes their own password on Settings > Security, never here (a reset
// would end the admin's own sessions). A new invite link is shown once, in
// the flash of the redirect after its creation (only its hash is stored),
// and never logged.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/allister/allister/internal/auth"
)

const usersPath = "/settings/users"

// The messages of Settings > Users.
const (
	deleteConfirmMsg = "Type the username exactly to delete this user."
	inviteNoticeMsg  = "Invite link (works once, for 7 days):"
)

// usersPage is the data of Settings > Users.
type usersPage struct {
	Error, Notice string
	// Link is a new invite link, shown once with its notice.
	Link string
	// Username is the create form's refused (but well-formed) username.
	Username string
	Users    []userRow
	Invites  []inviteRow
	MinLen   int
}

// userRow is one user in the list: numbers and dates only.
type userRow struct {
	ID                            int64
	Username, Created, LastActive string
	Entries                       int
	Admin                         bool
}

// inviteRow is one pending invite (never its token).
type inviteRow struct {
	ID               int64
	Created, Expires string
}

func (s *server) mountUsers(mux *routeMux) {
	gate := func(h http.HandlerFunc) http.HandlerFunc { return s.adminOnly(s.usersOnly(h)) }
	mux.HandleFunc("GET "+usersPath, gate(s.getUsers))
	mux.HandleFunc("POST "+usersPath, gate(s.postUserCreate))
	mux.HandleFunc("POST "+usersPath+"/{id}/password", gate(s.postUserPassword))
	mux.HandleFunc("POST "+usersPath+"/{id}/delete", gate(s.postUserDelete))
	mux.HandleFunc("POST "+usersPath+"/invites", gate(s.postInviteCreate))
	mux.HandleFunc("POST "+usersPath+"/invites/{id}/cancel", gate(s.postInviteCancel))
}

// usersAvailable reports whether Settings > Users exists: in Accounts mode
// with the stores it needs.
func (s *server) usersAvailable(r *http.Request) bool {
	return s.deps.Access != nil && s.deps.EntryCounts != nil && s.accountsMode(r)
}

// usersNotFound is the 404 page every refusal of a route here gives.
func (s *server) usersNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Not found", "This page does not exist.", "")
}

// usersOnly answers 404 unless usersAvailable.
func (s *server) usersOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.usersAvailable(r) {
			s.usersNotFound(w, r)
			return
		}
		h(w, r)
	}
}

// usersPageFor fills p from the stores.
func (s *server) usersPageFor(r *http.Request, p usersPage) (usersPage, error) {
	ctx := r.Context()
	p.MinLen = auth.MinPasswordLen
	users, err := s.deps.Access.Users(ctx)
	if err != nil {
		return p, err
	}
	counts, err := s.deps.EntryCounts(ctx)
	if err != nil {
		return p, err
	}
	invites, err := s.deps.Access.Invites(ctx)
	if err != nil {
		return p, err
	}
	loc := time.UTC
	if s.deps.Settings != nil {
		loc = s.setFor(ctx).TimeLocation(ctx)
	}
	shown := func(t time.Time) string {
		if t.IsZero() {
			return "Never"
		}
		return t.In(loc).Format(backupTimeLayout)
	}
	for _, u := range users {
		p.Users = append(p.Users, userRow{
			ID: u.ID, Username: u.Username, Admin: u.IsAdmin, Entries: counts[u.ID],
			Created: shown(u.CreatedAt), LastActive: shown(u.LastActive),
		})
	}
	for _, inv := range invites {
		p.Invites = append(p.Invites, inviteRow{ID: inv.ID, Created: shown(inv.CreatedAt), Expires: shown(inv.ExpiresAt)})
	}
	return p, nil
}

// getUsers renders the page, with the one-time notice (and invite link) of
// the POST that redirected here.
func (s *server) getUsers(w http.ResponseWriter, r *http.Request) {
	var p usersPage
	if tok := r.URL.Query().Get("done"); tok != "" {
		if fl, ok := s.flashes.take(s.now(), requestUser(r.Context()), tok); ok {
			p.Notice, p.Error, p.Link = fl.notice, fl.err, fl.link
		}
	}
	s.renderUsers(w, r, http.StatusOK, p)
}

func (s *server) renderUsers(w http.ResponseWriter, r *http.Request, status int, p usersPage) {
	p, err := s.usersPageFor(r, p)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderStatus(w, r, status, "settings_users", p)
}

// refuseUsers re-renders the page with a 422 and p (its Error, and the
// typed username to fill in again).
func (s *server) refuseUsers(w http.ResponseWriter, r *http.Request, p usersPage) {
	s.renderUsers(w, r, http.StatusUnprocessableEntity, p)
}

// redirectUsers answers a POST with a redirect to the page showing fl once.
func (s *server) redirectUsers(w http.ResponseWriter, r *http.Request, fl flash) {
	target := usersPath
	if fl != (flash{}) {
		if tok := s.flashes.put(s.now(), requestUser(r.Context()), fl); tok != "" {
			target += "?done=" + tok
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// pathUser is the user the path's {id} names, never the admin: false (and
// the 404 page answered) for the admin, an unknown id or garbage.
func (s *server) pathUser(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || id == auth.OwnerID {
		s.usersNotFound(w, r)
		return auth.User{}, false
	}
	u, err := s.deps.Access.User(r.Context(), id)
	switch {
	case errors.Is(err, auth.ErrNoUser):
		s.usersNotFound(w, r)
		return auth.User{}, false
	case err != nil:
		s.internalError(w, r, err)
		return auth.User{}, false
	case u.IsAdmin:
		s.usersNotFound(w, r)
		return auth.User{}, false
	}
	return u, true
}

// newPasswordRefusal checks a new password and its repetition ("" when
// fine).
func newPasswordRefusal(pw, confirm string) string {
	if pw != confirm {
		return "The two passwords are not the same."
	}
	if auth.CheckNewPassword(pw) != nil {
		return weakPasswordMsg
	}
	return ""
}

// postUserCreate makes a user with a username and an initial password.
func (s *server) postUserCreate(w http.ResponseWriter, r *http.Request) {
	if !s.securityForm(w, r) {
		return
	}
	username, pw := r.PostFormValue("username"), r.PostFormValue("password")
	if auth.ValidUsername(username) != nil {
		s.refuseUsers(w, r, usersPage{Error: usernameRuleMsg})
		return
	}
	if msg := newPasswordRefusal(pw, r.PostFormValue("confirm")); msg != "" {
		s.refuseUsers(w, r, usersPage{Error: msg, Username: username})
		return
	}
	id, err := s.deps.Access.CreateUser(r.Context(), username, pw)
	switch {
	case errors.Is(err, auth.ErrNoCalendarToken) && id > 0:
		// the account stands; its calendar token is made when its
		// Security page is shown
		log.Printf("users: account %d made without a calendar token: %s", id, logSafe(err))
		s.redirectUsers(w, r, flash{notice: username + " can log in now."})
	case errors.Is(err, auth.ErrUsernameTaken):
		s.refuseUsers(w, r, usersPage{Error: "That username is taken.", Username: username})
	case errors.Is(err, auth.ErrBadUsername):
		s.refuseUsers(w, r, usersPage{Error: usernameRuleMsg})
	case errors.Is(err, auth.ErrWeakPassword):
		s.refuseUsers(w, r, usersPage{Error: weakPasswordMsg, Username: username})
	case errors.Is(err, auth.ErrNotAccounts):
		s.usersNotFound(w, r) // switched off meanwhile
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.redirectUsers(w, r, flash{notice: username + " can log in now."})
	}
}

// postUserPassword is the admin's reset of another user's password; that
// user's sessions end. The admin's own id is not found here (the admin
// changes their own password on Settings > Security).
func (s *server) postUserPassword(w http.ResponseWriter, r *http.Request) {
	if !s.securityForm(w, r) {
		return
	}
	u, ok := s.pathUser(w, r)
	if !ok {
		return
	}
	pw := r.PostFormValue("password")
	if msg := newPasswordRefusal(pw, r.PostFormValue("confirm")); msg != "" {
		s.refuseUsers(w, r, usersPage{Error: msg})
		return
	}
	err := s.deps.Access.SetUserPassword(r.Context(), u.ID, pw)
	switch {
	case errors.Is(err, auth.ErrNoUser):
		s.usersNotFound(w, r) // deleted meanwhile
	case errors.Is(err, auth.ErrWeakPassword):
		s.refuseUsers(w, r, usersPage{Error: weakPasswordMsg})
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.redirectUsers(w, r, flash{notice: "Password changed. " + u.Username + " was logged out everywhere."})
	}
}

// postUserDelete deletes a user and all their data once the form's confirm
// is the username exactly as stored (case-sensitive). The admin is not
// found here.
func (s *server) postUserDelete(w http.ResponseWriter, r *http.Request) {
	if !s.securityForm(w, r) {
		return
	}
	u, ok := s.pathUser(w, r)
	if !ok {
		return
	}
	if r.PostFormValue("confirm") != u.Username {
		s.refuseUsers(w, r, usersPage{Error: deleteConfirmMsg})
		return
	}
	if s.deps.UserDeleting != nil {
		// the user's background work (their backup runner) stops before
		// their rows go
		s.deps.UserDeleting(context.WithoutCancel(r.Context()), u.ID)
	}
	err := s.deps.Access.DeleteUser(r.Context(), u.ID)
	if err != nil && s.deps.UserDeleting != nil {
		// the user stays, but their runner is stopped already
		log.Printf("users: deleting user %d failed after their backup runner stopped: %v", u.ID, err)
	}
	switch {
	case errors.Is(err, auth.ErrNoUser), errors.Is(err, auth.ErrAdminUser):
		s.usersNotFound(w, r)
	case err != nil:
		s.internalError(w, r, err)
	default:
		s.dropPendingReplaces(u.ID)
		if s.deps.UserDeleted != nil {
			// the clean-up outside the database finishes even if the
			// admin's browser goes away
			s.deps.UserDeleted(context.WithoutCancel(r.Context()), u.ID, u.Username)
		}
		s.redirectUsers(w, r, flash{notice: u.Username + " and all their data were deleted."})
	}
}

// postInviteCreate makes an invite and shows its link once, in the flash of
// the redirect (the URL carries only the flash's own token).
func (s *server) postInviteCreate(w http.ResponseWriter, r *http.Request) {
	plain, _, err := s.deps.Access.CreateInvite(r.Context(), requestUser(r.Context()))
	switch {
	case errors.Is(err, auth.ErrNotAccounts):
		s.usersNotFound(w, r) // switched off meanwhile
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.redirectUsers(w, r, flash{notice: inviteNoticeMsg, link: s.siteURL(r) + "/invite/" + plain})
}

// postInviteCancel cancels a pending invite; one that is no longer pending
// (used, cancelled or expired meanwhile) leaves the page as it is.
func (s *server) postInviteCancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.usersNotFound(w, r)
		return
	}
	invites, err := s.deps.Access.Invites(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	for _, inv := range invites {
		if inv.ID != id {
			continue
		}
		if err := s.deps.Access.CancelInvite(r.Context(), id); err != nil {
			s.internalError(w, r, err)
			return
		}
		s.redirectUsers(w, r, flash{notice: "The invite link was cancelled."})
		return
	}
	s.redirectUsers(w, r, flash{})
}
