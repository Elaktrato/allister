package web

// Settings > Profile: the request user's own profile switches and link. The
// page reads and writes only the request user's row (no route takes a user
// id). The link token shows on this page, to its owner, and nowhere else:
// not in a redirect URL, a flash notice or a log line.

import (
	"net/http"
)

const profileSettingsPath = "/settings/profile"

// profileSettingsView is the data of Settings > Profile.
type profileSettingsView struct {
	Error, Notice string
	// Accounts is the "visible to accounts" switch; AccountsMode is true
	// when the instance is in Accounts mode (the only mode it has effect in).
	Accounts, AccountsMode bool
	// LinkURL is the full profile link while the link is on, else "".
	LinkURL string
	// PreviewURL is the owner's own view: /u/<username> in Accounts mode,
	// else the link's path while it is on, else "".
	PreviewURL string
	Username   string
}

func (s *server) mountProfileSettings(mux *routeMux) {
	mux.HandleFunc("GET "+profileSettingsPath, s.getProfileSettings)
	mux.HandleFunc("POST "+profileSettingsPath+"/accounts", s.postProfileAccounts)
	mux.HandleFunc("POST "+profileSettingsPath+"/link", s.postProfileLink)
	mux.HandleFunc("POST "+profileSettingsPath+"/link/new", s.postProfileLinkNew)
}

// profileSettingsFor fills v from the request user's own profile row.
func (s *server) profileSettingsFor(r *http.Request, v profileSettingsView) (profileSettingsView, error) {
	ctx := r.Context()
	p, err := s.deps.Access.Profile(ctx, requestUser(ctx))
	if err != nil {
		return v, err
	}
	v.Accounts = p.Accounts
	v.AccountsMode = s.accountsMode(r)
	v.Username = p.Username
	if p.Link != "" {
		v.LinkURL = s.siteURL(r) + "/p/" + p.Link
	}
	switch {
	case v.AccountsMode && p.Username != "":
		v.PreviewURL = "/u/" + p.Username
	case p.Link != "":
		v.PreviewURL = "/p/" + p.Link
	}
	return v, nil
}

func (s *server) renderProfileSettings(w http.ResponseWriter, r *http.Request, status int, v profileSettingsView) {
	v, err := s.profileSettingsFor(r, v)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.renderStatus(w, r, status, "settings_profile", v)
}

func (s *server) getProfileSettings(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	var v profileSettingsView
	if tok := r.URL.Query().Get("done"); tok != "" {
		if fl, ok := s.flashes.take(s.now(), requestUser(r.Context()), tok); ok {
			v.Notice, v.Error = fl.notice, fl.err
		}
	}
	s.renderProfileSettings(w, r, http.StatusOK, v)
}

// redirectProfileSettings answers a POST with a redirect to the page showing
// notice once. The notice never holds the link.
func (s *server) redirectProfileSettings(w http.ResponseWriter, r *http.Request, notice string) {
	target := profileSettingsPath
	if tok := s.flashes.put(s.now(), requestUser(r.Context()), flash{notice: notice}); tok != "" {
		target += "?done=" + tok
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// profileSwitch reads the form's on=1|0; anything else is a 400.
func (s *server) profileSwitch(w http.ResponseWriter, r *http.Request) (on, ok bool) {
	if err := r.ParseForm(); err != nil {
		s.errorPage(w, r, http.StatusBadRequest, "Bad request", "The form could not be read.", "")
		return false, false
	}
	switch r.PostForm.Get("on") {
	case "1":
		return true, true
	case "0":
		return false, true
	}
	s.errorPage(w, r, http.StatusBadRequest, "Bad request", "The switch must be on or off.", "")
	return false, false
}

func (s *server) postProfileAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	on, ok := s.profileSwitch(w, r)
	if !ok {
		return
	}
	if err := s.deps.Access.SetProfileAccounts(r.Context(), requestUser(r.Context()), on); err != nil {
		s.internalError(w, r, err)
		return
	}
	if on {
		s.redirectProfileSettings(w, r, "Accounts on this Allister can now open your profile.")
		return
	}
	s.redirectProfileSettings(w, r, "Accounts on this Allister can no longer open your profile.")
}

func (s *server) postProfileLink(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	on, ok := s.profileSwitch(w, r)
	if !ok {
		return
	}
	uid := requestUser(r.Context())
	if !on {
		if err := s.deps.Access.DisableProfileLink(r.Context(), uid); err != nil {
			s.internalError(w, r, err)
			return
		}
		s.redirectProfileSettings(w, r, "The profile link is switched off. It stops working at once.")
		return
	}
	// switching on while a link exists keeps it (a double click must not
	// replace a link that was just shared)
	if p, err := s.deps.Access.Profile(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	} else if p.Link != "" {
		s.redirectProfileSettings(w, r, "The profile link is on.")
		return
	}
	if _, err := s.deps.Access.NewProfileLink(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectProfileSettings(w, r, "The profile link is switched on.")
}

func (s *server) postProfileLinkNew(w http.ResponseWriter, r *http.Request) {
	if !s.securityAvailable() {
		http.NotFound(w, r)
		return
	}
	uid := requestUser(r.Context())
	p, err := s.deps.Access.Profile(r.Context(), uid)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if p.Link == "" {
		s.renderProfileSettings(w, r, http.StatusUnprocessableEntity, profileSettingsView{Error: "Switch the link on first."})
		return
	}
	if _, err := s.deps.Access.NewProfileLink(r.Context(), uid); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectProfileSettings(w, r, "New profile link made. The old one no longer works.")
}
