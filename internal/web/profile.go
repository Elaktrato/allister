package web

// Profiles: another person's lists seen read-only. /u/{username} answers in
// Accounts mode to the profile's owner (a preview) and, while the owner's
// "visible to accounts" switch is on, to any logged-in user; /p/{token} is
// the owner's capability link, public in every mode while the link is on.
// Every other request gets the same 404, so a username cannot be told from
// a private profile. Only GET routes exist under /u/ and /p/.
//
// profileOf is the one place that reaches another user's data: the owner's
// library and display settings behind read-only interfaces, and the
// owner's enabled plugins (TestRootsOnlyInHelpers, TestRegistryOnlyInPluginsFor
// and TestProfileOnlyReadsThroughProfileOf pin it).

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
)

// profileGoneMsg is the whole answer to a profile link that is not valid
// (unknown, old, switched off or malformed: all alike).
const profileGoneMsg = "This profile link is not valid."

// profileLibrary is the part of the owner's library a profile reads. It
// has no method that writes (TestProfileLibraryIsReadOnly).
type profileLibrary interface {
	Counts(ctx context.Context, q library.Query) (map[library.Status]int, error)
	List(ctx context.Context, q library.Query, lang string) (library.Page, error)
	Rows(ctx context.Context, q library.Query, lang string, limit, offset int) ([]library.Row, error)
	CoverShown(ctx context.Context, q library.Query, name string) (bool, error)
}

// profilePrefs is the part of the owner's settings a profile reads: the
// display preferences.
type profilePrefs interface {
	TitleLang(ctx context.Context, id string) string
	HideAdult(ctx context.Context, id string) bool
}

// noPrefs are the display preferences without a settings store.
type noPrefs struct{}

func (noPrefs) TitleLang(context.Context, string) string { return "" }
func (noPrefs) HideAdult(context.Context, string) bool   { return false }

// profileSubject is one profile as one request sees it.
type profileSubject struct {
	// owner is the owner's profile without the link token (Link is
	// always ""): another user's /u/ page must never reach that secret.
	owner auth.Profile
	// linkOn: the owner's link is on.
	linkOn bool
	lib    profileLibrary
	prefs  profilePrefs
	// plugins are the owner's enabled manifests, in registry order.
	plugins []plugin.Manifest
	// viewer is the logged-in viewer on /u/ (0 on /p/: a public page never
	// depends on who else is logged in in that browser).
	viewer int64
	// base is "/u/<username>" or "/p/<token>": every profile URL starts
	// with it.
	base string
	// own: the owner views their own /u/ page (the preview).
	own bool
	// public: a /p/ page.
	public bool
}

// profileOf builds the subject of owner's profile seen by viewer (0 for the
// public link) under base. It is the only code that reads another user's
// library, settings and plugin switches, and it hands them on only behind
// the read-only interfaces above.
func (s *server) profileOf(ctx context.Context, owner auth.Profile, viewer int64, base string) *profileSubject {
	sub := &profileSubject{owner: owner, linkOn: owner.Link != "", viewer: viewer, base: base, prefs: noPrefs{},
		lib: s.deps.Library.For(owner.UserID)}
	sub.owner.Link = ""
	if s.deps.Settings != nil {
		sub.prefs = s.deps.Settings.For(owner.UserID)
	}
	for _, p := range s.deps.Registry.For(owner.UserID).Enabled() {
		sub.plugins = append(sub.plugins, p.Manifest())
	}
	return sub
}

// titleLang is the title language of m on this profile: the viewer's on
// /u/, else the owner's, else m's default.
func (sub *profileSubject) titleLang(ctx context.Context, s *server, m plugin.Manifest) string {
	if sub.viewer > 0 {
		return s.titleLang(ctx, m)
	}
	if v := sub.prefs.TitleLang(ctx, m.ID); v != "" {
		return v
	}
	return defaultTitleLang(m)
}

// hiddenField is the field whose value "yes" hides an item of kind k of m
// on this profile: k's AdultField while the owner hides adult items, or on
// /u/ while the viewer does (whichever hides).
func (sub *profileSubject) hiddenField(ctx context.Context, s *server, m plugin.Manifest, k plugin.KindDef) string {
	if k.AdultField == "" {
		return ""
	}
	if sub.prefs.HideAdult(ctx, m.ID) || sub.viewer > 0 && s.hideAdult(ctx, m) {
		return k.AdultField
	}
	return ""
}

// cover is the URL of a stored cover path on this profile: on /u/ the
// covers route (any logged-in user may read it), on /p/ the link's own
// cover route; a remote URL stays as it is.
func (sub *profileSubject) cover(path string) string {
	if !sub.public || path == "" || strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return covers.Src(path)
	}
	return sub.base + "/covers/" + url.PathEscape(path)
}

// query is the base query of kind k of m on this profile: the plugin, the
// kind and the hidden field, nothing else.
func (sub *profileSubject) query(ctx context.Context, s *server, m plugin.Manifest, k plugin.KindDef) library.Query {
	return library.Query{PluginID: m.ID, Kind: k.Key, HideField: sub.hiddenField(ctx, s, m, k)}
}

// mountProfiles mounts the profile pages (GET only).
func (s *server) mountProfiles(mux *routeMux) {
	mux.HandleFunc("GET /u/{username}", s.getUserProfile)
	mux.HandleFunc("GET /u/{username}/{plugin}", s.getUserProfileList)
	mux.HandleFunc("GET /p/{token}", s.getLinkProfile)
	mux.HandleFunc("GET /p/{token}/{plugin}", s.getLinkProfileList)
	mux.HandleFunc("GET /p/{token}/covers/{name}", s.getProfileCover)
}

// coverShown reports whether a row this profile lists, of any of the
// owner's enabled plugins and kinds and in any status, has the cover file
// name.
func (sub *profileSubject) coverShown(ctx context.Context, s *server, name string) (bool, error) {
	for _, m := range sub.plugins {
		for _, k := range m.Kinds {
			ok, err := sub.lib.CoverShown(ctx, sub.query(ctx, s, m, k), name)
			if err != nil || ok {
				return ok, err
			}
		}
	}
	return false, nil
}

// getProfileCover serves a stored cover file through the profile link, and
// only one a row the profile shows uses: any other name (another user's
// cover, a series cover, a person image, a banner, a hidden row's cover, a
// file that is missing, a name that is not a stored one) gets the link's
// 404. The file is written whole (no ranges, no conditional answers), so
// no error answer of http.ServeContent can drop the link's headers.
func (s *server) getProfileCover(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.linkProfile(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	ctype, ok := covers.StoredType(name)
	if !ok || s.deps.CoversDir == "" {
		s.profileGone(w, r)
		return
	}
	shown, err := sub.coverShown(r.Context(), s, name)
	if err != nil {
		profileFailed(w, err)
		return
	}
	if !shown {
		s.profileGone(w, r)
		return
	}
	f, size, ok := openCoverFile(s.deps.CoversDir, name)
	if !ok {
		s.profileGone(w, r)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.Copy(w, f) //nolint:errcheck // the answer has started; a failed copy only cuts it short
	}
}

// profileNotFound is the one answer to a /u/ page the request may not see,
// whatever the reason: the same as an unknown page.
func (s *server) profileNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Not found", "This page does not exist.", "")
}

// userProfile resolves /u/{username}: only in Accounts mode, to the owner
// and, while the owner's accounts switch is on, to any logged-in user.
// Everything else is the 404 page (ok false).
func (s *server) userProfile(w http.ResponseWriter, r *http.Request) (*profileSubject, bool) {
	ctx := r.Context()
	viewer := requestUser(ctx)
	if s.deps.Access == nil || s.deps.Library == nil || viewer <= 0 || !s.accountsMode(r) {
		s.profileNotFound(w, r)
		return nil, false
	}
	owner, err := s.deps.Access.ProfileByUsername(ctx, r.PathValue("username"))
	if err != nil && !errors.Is(err, auth.ErrNoUser) {
		log.Printf("profile: %s", logSafe(err))
	}
	if err != nil || owner.Username == "" || (owner.UserID != viewer && !owner.Accounts) {
		s.profileNotFound(w, r)
		return nil, false
	}
	sub := s.profileOf(ctx, owner, viewer, "/u/"+url.PathEscape(owner.Username))
	sub.own = owner.UserID == viewer
	return sub, true
}

// linkHeaders marks every /p/ answer: never stored, never passed on as a
// referrer (the URL is the secret), never indexed.
func linkHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}

// linkProfile resolves /p/{token} while the owner's link is on, in every
// mode; any other token gets the same standalone 404 page (ok false). The
// viewer is always 0: the guard passes the route without reading a
// session.
func (s *server) linkProfile(w http.ResponseWriter, r *http.Request) (*profileSubject, bool) {
	linkHeaders(w)
	if s.deps.Access == nil || s.deps.Library == nil {
		s.profileGone(w, r)
		return nil, false
	}
	tok := r.PathValue("token")
	// like the guard's access-mode read, the lookup ignores the request's
	// cancellation: whether a token is valid is the instance's state, not
	// the client's, and a cancelled read would only turn a valid link into
	// the "not valid" page
	owner, ok := s.deps.Access.ProfileByLink(context.WithoutCancel(r.Context()), tok)
	if !ok {
		s.profileGone(w, r)
		return nil, false
	}
	sub := s.profileOf(r.Context(), owner, 0, "/p/"+url.PathEscape(tok))
	sub.public = true
	return sub, true
}

// profileFailed answers an internal error of a profile page without the
// path in the log (a /p/ path holds the token).
func profileFailed(w http.ResponseWriter, err error) {
	log.Printf("profile: %s", logSafe(err))
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// publicProfileView is the data of the public pages' layout: Username for
// the header ("" on the not-valid page), Message for that page.
type publicProfileView struct {
	Username, Message string
}

// profileGone is the standalone 404 page of a profile link that is not
// valid.
func (s *server) profileGone(w http.ResponseWriter, r *http.Request) {
	s.renderPublic(w, r, http.StatusNotFound, "profile_gone", publicProfileView{Message: profileGoneMsg})
}

// publicPageNames are the pages rendered in the public profile layout
// (templates/profile_public.html), without the sidebar.
var publicPageNames = []string{"profile", "profile_list", "profile_gone"}

// parsePublicPages builds one template set per public page, like
// parsePages over the public layout.
func parsePublicPages() map[string]*template.Template {
	base := template.Must(template.New("profile_public.html").Funcs(templateFuncs).ParseFS(templateFS, "templates/profile_public.html"))
	pages := make(map[string]*template.Template, len(publicPageNames))
	for _, name := range publicPageNames {
		t := template.Must(base.Clone())
		files := append([]string{"templates/" + name + ".html"}, pagePartials[name]...)
		pages[name] = template.Must(t.ParseFS(templateFS, files...))
	}
	return pages
}

// renderPublic writes a page in the public profile layout, with the
// stylesheet the login and invite pages link. Errors are logged without
// the path.
func (s *server) renderPublic(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	t, ok := s.publicPages[page]
	if !ok {
		profileFailed(w, errors.New("unknown public page "+page))
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "profile_public.html", data); err != nil {
		profileFailed(w, err)
		return
	}
	out := bytes.Replace(buf.Bytes(), []byte(appearanceMarker), s.appearanceLink(r.Context()), 1)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(out)
}

// getUserProfile is the overview at /u/{username}, in the normal layout
// with the viewer's sidebar.
func (s *server) getUserProfile(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.userProfile(w, r)
	if !ok {
		return
	}
	v, err := s.buildProfileOverview(r.Context(), sub)
	if err != nil {
		profileFailed(w, err)
		return
	}
	s.render(w, r, "profile", v)
}

// getLinkProfile is the overview at /p/{token}, in the public layout.
func (s *server) getLinkProfile(w http.ResponseWriter, r *http.Request) {
	sub, ok := s.linkProfile(w, r)
	if !ok {
		return
	}
	v, err := s.buildProfileOverview(r.Context(), sub)
	if err != nil {
		profileFailed(w, err)
		return
	}
	s.renderPublic(w, r, http.StatusOK, "profile", v)
}
