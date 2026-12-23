package web

// The public invite page: /invite/{token} shows a form for one account
// (Accounts mode); its POST creates the account and logs the new user in.
// Both are public routes (publicPatterns): the visitor has no account yet.

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"log"
	"net/http"
	"time"

	"github.com/allister/allister/internal/auth"
)

var inviteTemplate = template.Must(template.New("invite.html").Funcs(templateFuncs).ParseFS(templateFS, "templates/invite.html"))

// The invite page's messages for a link that cannot be used.
const (
	inviteUnknownMsg   = "This invite link is not valid."
	inviteExpiredMsg   = "This invite link has expired. Ask for a new one."
	inviteUsedMsg      = "This invite link has already been used."
	inviteCancelledMsg = "This invite link was cancelled."
)

// inviteView is the data of the invite page.
type inviteView struct {
	// Token is the invite's plain token (the form posts back to it).
	Token string
	// Username is re-shown after a refusal (only a well-formed one).
	Username string
	Error    string
	// Gone, when set, is the whole answer: no form, only this message.
	Gone   string
	MinLen int
}

func (s *server) mountInvite(mux *routeMux) {
	mux.HandleFunc("GET /invite/{token}", s.getInvite)
	mux.HandleFunc("POST /invite/{token}", s.postInvite)
}

// renderInvite writes the invite page, a page of its own like the login
// page (no navigation). The token is in the page and its URL, so nothing
// may store it (no-store) or pass it on as a referrer (no-referrer).
func (s *server) renderInvite(w http.ResponseWriter, r *http.Request, status int, v inviteView) {
	v.MinLen = auth.MinPasswordLen
	var buf bytes.Buffer
	if err := inviteTemplate.Execute(&buf, v); err != nil {
		inviteFailed(w, err)
		return
	}
	out := bytes.Replace(buf.Bytes(), []byte(appearanceMarker), s.appearanceLink(r.Context()), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(out)
}

// inviteHeaders marks every invite answer: never stored, never a referrer.
func inviteHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// inviteFailed answers an internal error without the path in the log (the
// path holds the token).
func inviteFailed(w http.ResponseWriter, err error) {
	log.Printf("invite: %s", logSafe(err))
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// inviteGone is the message and status for an invite that cannot be used.
func inviteGone(st auth.InviteStatus) (string, int) {
	switch st {
	case auth.InviteExpired:
		return inviteExpiredMsg, http.StatusGone
	case auth.InviteUsed:
		return inviteUsedMsg, http.StatusGone
	case auth.InviteCancelled:
		return inviteCancelledMsg, http.StatusGone
	default:
		// any other state gets the not-valid page below
	}
	return inviteUnknownMsg, http.StatusNotFound
}

// inviteCheck counts the request on the login throttle and reads the
// invite's state, before anything slow: a waiting address gets 429, an
// unknown token keeps its count (a failed attempt, so tokens cannot be
// guessed faster than passwords) and the not-valid page, an expired, used
// or cancelled one its own page; then ok is false. A usable invite takes its
// count back. The count is taken before the read (Throttle.AttemptAt), so
// parallel guesses cannot exceed the limit.
func (s *server) inviteCheck(w http.ResponseWriter, r *http.Request, token string) (ok bool) {
	addr := auth.ClientAddr(r, s.deps.TrustedProxies)
	wait, attemptAt := s.throttle.AttemptAt(addr)
	if wait > 0 {
		if s.refusals.first(addr, s.now(), wait) {
			log.Printf("invite: refused from %s: too many failed attempts", logSafe(addr))
		}
		w.Header().Set("Retry-After", retryAfter(wait))
		s.renderInvite(w, r, http.StatusTooManyRequests, inviteView{Gone: tooManyAttempts(wait)})
		return false
	}
	st, err := s.inviteState(r.Context(), token)
	if err != nil {
		s.throttle.ForgiveAt(addr, attemptAt)
		inviteFailed(w, err)
		return false
	}
	if st == auth.InviteUnknown {
		log.Printf("invite: unknown invite link from %s", logSafe(addr))
	} else {
		s.throttle.ForgiveAt(addr, attemptAt)
	}
	if st != auth.InviteValid {
		msg, code := inviteGone(st)
		s.renderInvite(w, r, code, inviteView{Gone: msg})
		return false
	}
	return true
}

// inviteState is InviteState, unknown without an access store.
func (s *server) inviteState(ctx context.Context, token string) (auth.InviteStatus, error) {
	if s.deps.Access == nil {
		return auth.InviteUnknown, nil
	}
	return s.deps.Access.InviteState(context.WithoutCancel(ctx), token)
}

// getInvite shows the form for a usable invite. It never uses the invite
// up (link previews open it too).
func (s *server) getInvite(w http.ResponseWriter, r *http.Request) {
	inviteHeaders(w)
	token := r.PathValue("token")
	if !s.inviteCheck(w, r, token) {
		return
	}
	s.renderInvite(w, r, http.StatusOK, inviteView{Token: token})
}

// postInvite creates the account of the invite and logs the new user in.
// The throttle and the invite's state come first, so an unknown token costs
// no password hash; then the form is checked (nothing is written for a
// refused one, and a typo never counts on the throttle); then AcceptInvite
// makes the account in one transaction. The session the browser presented
// ends, as with a login.
func (s *server) postInvite(w http.ResponseWriter, r *http.Request) {
	inviteHeaders(w)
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
	token := r.PathValue("token")
	if !s.inviteCheck(w, r, token) {
		return
	}
	username, pw := r.PostFormValue("username"), r.PostFormValue("password")
	v := inviteView{Token: token}
	if auth.ValidUsername(username) == nil {
		v.Username = username
	}
	refuse := func(msg string) {
		v.Error = msg
		s.renderInvite(w, r, http.StatusUnprocessableEntity, v)
	}
	switch {
	case v.Username == "":
		refuse(usernameRuleMsg)
		return
	case pw != r.PostFormValue("confirm"):
		refuse("The two passwords are not the same.")
		return
	case auth.CheckNewPassword(pw) != nil:
		refuse(weakPasswordMsg)
		return
	}
	id, err := s.deps.Access.AcceptInvite(r.Context(), token, username, pw)
	var ie *auth.InviteError
	switch {
	case errors.Is(err, auth.ErrNoCalendarToken) && id > 0:
		// the account stands; its calendar token is made when its
		// Security page is shown
		log.Printf("invite: account %d made without a calendar token: %s", id, logSafe(err))
	case errors.Is(err, auth.ErrUsernameTaken):
		refuse("That username is taken.")
		return
	case errors.Is(err, auth.ErrBadUsername):
		refuse(usernameRuleMsg)
		return
	case errors.Is(err, auth.ErrWeakPassword):
		refuse(weakPasswordMsg)
		return
	case errors.As(err, &ie):
		// used, cancelled or expired since the check above
		msg, code := inviteGone(ie.Status)
		s.renderInvite(w, r, code, inviteView{Gone: msg})
		return
	case err != nil:
		inviteFailed(w, err)
		return
	}
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" && len(c.Value) <= maxCookieLen {
		if err := s.deps.Access.DeleteSession(r.Context(), c.Value); err != nil {
			inviteFailed(w, err)
			return
		}
	}
	session, err := s.deps.Access.CreateSession(r.Context(), id, sessionLabel(r.UserAgent()))
	if err != nil {
		// the account stands: the new user logs in on the login page
		log.Printf("invite: session for account %d: %s", id, logSafe(err))
		redirect(w, "/login")
		return
	}
	http.SetCookie(w, s.sessionCookie(r, session, int(auth.SessionLifetime/time.Second)))
	redirect(w, "/")
}
