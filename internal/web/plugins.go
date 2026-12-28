package web

import (
	"context"
	"errors"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/netguard"
	"github.com/allister/allister/internal/plugin"
)

// routeRegistrar is what a routeSet registers its handlers with. Patterns are
// "METHOD /path" with the path relative to the plugin's prefix: "/" is the
// prefix itself ("/book"), "/search" is "/book/search".
type routeRegistrar interface {
	Handle(pattern string, h http.HandlerFunc)
}

// routeSet registers one plugin's page handlers. The server mounts it under
// the literal prefix "/{plugin-id}" and wraps every handler in the plugin's
// enabled guard, so a route cannot be added without being guarded.
type routeSet func(reg routeRegistrar)

// entryRoutes registers the list entry routes. They are core routes outside
// every plugin prefix; the server mounts them behind itemPluginGuard, so the
// plugin of the item {id} decides whether they answer.
func (s *server) entryRoutes(reg routeRegistrar) {
	reg.Handle("POST /list/{id}/increment", s.postIncrement)
	reg.Handle("POST /list/{id}/watched", s.postWatched)
	reg.Handle("GET /list/{id}/edit", s.getEdit)
	reg.Handle("POST /list/{id}/edit", s.postEdit)
	reg.Handle("POST /list/{id}/remove", s.postRemove)
	reg.Handle("POST /list/{id}/start", s.postStart)
	reg.Handle("POST /list/{id}/runs", s.postStartRun)
	reg.Handle("GET /list/{id}/runs/{run}/edit", s.getRunEdit)
	reg.Handle("POST /list/{id}/runs/{run}/edit", s.postRunEdit)
	reg.Handle("POST /list/{id}/runs/{run}/delete", s.postRunDelete)
	reg.Handle("GET /list/{id}/runs/{run}/timeline", s.getTimeline)
	reg.Handle("GET /list/{id}/runs/{run}/notes/{key}/{unit}", s.getUnitNote)
	reg.Handle("POST /list/{id}/runs/{run}/notes/{key}/{unit}", s.postUnitNote)
	reg.Handle("POST /list/{id}/lists", s.postItemLists)
}

// muxRegistrar mounts relative patterns on a mux behind a guard.
type muxRegistrar struct {
	mux    *routeMux
	prefix string // "" for core routes
	guard  func(http.HandlerFunc) http.Handler
	routes *[]string // full patterns, recorded for tests and diagnostics
}

func (m muxRegistrar) Handle(pattern string, h http.HandlerFunc) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || !strings.HasPrefix(path, "/") {
		panic("web: bad route pattern " + pattern)
	}
	if m.prefix != "" {
		if path == "/" {
			path = ""
		}
		path = m.prefix + path
	}
	full := method + " " + path
	*m.routes = append(*m.routes, full)
	m.mux.Handle(full, m.guard(h))
}

// pluginGuard wraps handlers so that they answer the 404 page unless plugin id
// is enabled for the request's user at request time. It runs before the
// handler for every method, so a disabled plugin's POST mutates nothing. The
// user's switches are read once per request (one settings read); nothing is
// cached.
func (s *server) pluginGuard(id string) func(http.HandlerFunc) http.Handler {
	return func(h http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.pluginsFor(r.Context()).IsEnabled(id) {
				s.errorPage(w, r, http.StatusNotFound, "Not found", "This page does not exist or its plugin is disabled.", "")
				return
			}
			h(w, r)
		})
	}
}

// entryCtxKey keys the entryRef that itemPluginGuard stores in the request
// context.
type entryCtxKey struct{}

// entryRef is the item of an entry route as resolved by itemPluginGuard.
type entryRef struct {
	ID       int64
	PluginID string
}

// itemPluginGuard wraps an entry route (/list/{id}/...): it parses {id}
// (ASCII digits only), looks up the plugin of that item and answers the 404
// page unless the item exists and its plugin is installed and enabled. It
// runs before the handler reads the body or mutates anything; the handler
// finds the resolved item with entryOf.
func (s *server) itemPluginGuard(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.PathValue("id")
		var id int64
		var err error
		if isASCIIDigits(raw, maxIDDigits) {
			id, err = strconv.ParseInt(raw, 10, 64)
		}
		if id <= 0 || err != nil {
			s.entryNotFound(w, r)
			return
		}
		pluginID, err := s.libFor(r.Context()).ItemPluginID(r.Context(), id)
		if errors.Is(err, library.ErrNoEntry) {
			s.entryNotFound(w, r)
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if _, ok := s.deps.Registry.Manifest(pluginID); !ok || !s.pluginsFor(r.Context()).IsEnabled(pluginID) {
			s.entryNotFound(w, r)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), entryCtxKey{}, entryRef{ID: id, PluginID: pluginID})))
	})
}

// entryOf returns the item resolved by itemPluginGuard.
func entryOf(r *http.Request) entryRef {
	ref, _ := r.Context().Value(entryCtxKey{}).(entryRef)
	return ref
}

func (s *server) entryNotFound(w http.ResponseWriter, r *http.Request) {
	s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such entry in your list.", "")
}

// internalError logs err and answers 500.
func (s *server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("%s %q: %s", logSafe(r.Method), r.URL.Path, logSafe(err))
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// mountPlugins registers the routes of every installed plugin (coreRoutes)
// under the literal prefix /{plugin-id} (never a wildcard
// first segment: the mux would panic on overlap with the core routes), the
// entry routes behind the item's plugin guard and the person page. The
// registry has already refused ids that collide with core first segments.
//
// The person page is guarded inside its handler by the PERSON's plugin (the
// plugin is only known after the lookup): see getPerson.
func (s *server) mountPlugins(mux *routeMux) {
	s.pluginRoutes = map[string][]string{}
	for _, m := range s.deps.Registry.Manifests() {
		routes := []string{}
		s.coreRoutes(m.ID)(muxRegistrar{mux: mux, prefix: "/" + m.ID, guard: s.pluginGuard(m.ID), routes: &routes})
		s.pluginRoutes[m.ID] = routes
	}
	s.coreGuarded = []string{}
	s.entryRoutes(muxRegistrar{mux: mux, guard: s.itemPluginGuard, routes: &s.coreGuarded})
	mux.HandleFunc("GET /people/{id}", s.getPerson)
}

// emptyRegistry is the registry used when Deps.Registry is nil: no plugin,
// each user's enabled flags in their settings (when there is a store).
func emptyRegistry(deps Deps) *plugin.Registry {
	return plugin.NewRegistry(func(id int64) plugin.EnabledStore {
		if deps.Settings == nil {
			return defaultEnabled{} // never a typed-nil store
		}
		return deps.Settings.For(id)
	})
}

// defaultEnabled keeps nothing and answers with the manifest default.
type defaultEnabled struct{}

func (defaultEnabled) IsEnabled(_ context.Context, _ string, def bool) (bool, error) {
	return def, nil
}
func (defaultEnabled) SetEnabled(context.Context, string, bool) error { return nil }

// navItem is one row of the sidebar navigation.
type navItem struct {
	Label  string
	Href   string
	Icon   string // the manifest's icon name ("" = the template's default)
	Active bool
	Sub    bool // indented under the row before it (a custom list)
}

// navView is the sidebar: one row per enabled plugin, the Lists group (the
// overview, each custom list and "New list"), Statistics, Goals, Calendar and
// Settings at the bottom.
type navView struct {
	Home     navItem // the home page; Label "" while no plugin is enabled
	Items    []navItem
	Lists    navItem
	MyLists  []navItem
	NewList  navItem
	Stats    navItem
	Goals    navItem
	Calendar navItem
	Settings navItem
	// LogOut offers the Log out button: password mode with a session.
	LogOut bool
	// OpenWarning: the instance is open and this request did not come from
	// loopback or the local network (see openExposed).
	OpenWarning bool
}

// Current is the label of the active row ("" when none is): the compact
// top bar of a small screen names the section next to the logo.
func (v navView) Current() string {
	rows := append([]navItem{v.Home}, v.Items...)
	rows = append(rows, v.Lists)
	rows = append(rows, v.MyLists...)
	rows = append(rows, v.Stats, v.Goals, v.Calendar, v.Settings)
	for _, r := range rows {
		if r.Active {
			return r.Label
		}
	}
	return ""
}

// navCtxKey keys the plugin id a page belongs to when its path is outside
// the plugin's prefix (a person page, a list entry route): see withNavPlugin.
type navCtxKey struct{}

// withNavPlugin marks r as a page of plugin id, so the sidebar highlights it.
func withNavPlugin(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), navCtxKey{}, id))
}

// navItems prepares the sidebar for r: one row per enabled plugin in
// registry order (its first kind's plural label and its manifest icon,
// linking to /{plugin-id}) and Settings. The active row has a path under its
// prefix, or is the plugin r was marked with (withNavPlugin, or the item of
// an entry route). Labels and icons come from plugin manifests and are
// escaped by the template.
func (s *server) navItems(r *http.Request) navView {
	var v navView
	marked, _ := r.Context().Value(navCtxKey{}).(string)
	if marked == "" {
		marked = entryOf(r).PluginID
	}
	on := s.pluginsFor(r.Context())
	for _, m := range s.deps.Registry.Manifests() {
		if !on.IsEnabled(m.ID) {
			continue
		}
		label := m.Name
		if len(m.Kinds) > 0 && m.Kinds[0].LabelPlural != "" {
			label = m.Kinds[0].LabelPlural
		}
		href := "/" + m.ID
		v.Items = append(v.Items, navItem{Label: label, Href: href, Icon: m.Icon, Active: underPrefix(r.URL.Path, href) || marked == m.ID})
	}
	if len(v.Items) > 0 {
		v.Home = navItem{Label: "Home", Href: "/", Icon: "home", Active: r.URL.Path == "/"}
	}
	v.Lists = navItem{Label: "Lists", Href: "/lists", Icon: "list_alt", Active: r.URL.Path == "/lists"}
	v.NewList = navItem{Label: "New list", Href: "/lists#new-list", Icon: "playlist_add", Sub: true}
	lists, err := s.libFor(r.Context()).Lists(r.Context())
	if err != nil { // the sidebar is drawn without the lists
		log.Printf("nav lists: %s", logSafe(err))
	}
	for _, ls := range lists {
		href := customListURL(ls.ID)
		v.MyLists = append(v.MyLists, navItem{Label: ls.Name, Href: href, Icon: "list", Active: underPrefix(r.URL.Path, href), Sub: true})
	}
	v.Stats = navItem{Label: "Statistics", Href: "/stats", Icon: "bar_chart", Active: underPrefix(r.URL.Path, "/stats")}
	v.Goals = navItem{Label: "Goals", Href: "/goals", Icon: "flag", Active: underPrefix(r.URL.Path, "/goals")}
	v.Calendar = navItem{Label: "Calendar", Href: "/calendar", Active: underPrefix(r.URL.Path, "/calendar")}
	v.Settings = navItem{Label: "Settings", Href: "/settings", Active: underPrefix(r.URL.Path, "/settings")}
	v.LogOut = hasSession(r)
	v.OpenWarning = s.openExposed(r)
	return v
}

// openExposed reports whether r reached an open instance (no password, no
// accounts) from outside the local network: its connection comes from a
// public address (netguard.Public), or it carries proxy headers (a reverse proxy usually means
// Allister is published). Then anyone who can reach the page can use
// Allister, including turning on Accounts as its admin (threat model T3), and
// the sidebar says so. Without an access store there is no lock to offer.
func (s *server) openExposed(r *http.Request) bool {
	if s.deps.Access == nil || s.locked(r) {
		return false
	}
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" {
		return true
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return netguard.Public(a.WithZone(""))
}

func underPrefix(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// navMarker is emitted by base.html where the navigation goes. execute swaps
// it for the nav rendered from per-request data. html/template drops comments
// from template text, so the marker is produced by a template function.
const navMarker = "<!--allister-nav-->"

var navTemplate = template.Must(template.New("nav.html").ParseFS(templateFS, "templates/nav.html"))

// pluginRow is one installed plugin on the settings page.
type pluginRow struct {
	ID, Name, Version                    string
	Kinds, Sources, Importers, Exporters []string
	Enabled                              bool
	ListURL                              string // set only while enabled
	SettingsURL                          string // the plugin's own settings page
	// ExportLinks links the plugin's exporters, only while it is enabled.
	ExportLinks []exportLink
}

func (s *server) pluginRows(ctx context.Context) []pluginRow {
	var rows []pluginRow
	on := s.pluginsFor(ctx)
	for _, m := range s.deps.Registry.Manifests() {
		row := pluginRow{ID: m.ID, Name: m.Name, Version: m.Version, Enabled: on.IsEnabled(m.ID), SettingsURL: pluginSettingsURL(m.ID)}
		for _, k := range m.Kinds {
			row.Kinds = append(row.Kinds, k.Label)
		}
		for _, x := range m.Sources {
			row.Sources = append(row.Sources, x.Name)
		}
		for _, x := range m.Importers {
			row.Importers = append(row.Importers, x.Name)
		}
		for _, x := range m.Exporters {
			row.Exporters = append(row.Exporters, x.Name)
		}
		if row.Enabled {
			row.ListURL = "/" + m.ID
			row.ExportLinks = s.exportLinks(m)
		}
		rows = append(rows, row)
	}
	return rows
}

// postPlugin switches a plugin on or off (POST /settings/plugins/{id}, field
// enabled=1|0). Unknown ids answer 404; the id is only matched against the
// registry, never echoed.
func (s *server) postPlugin(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.deps.Registry.Manifest(id); !ok {
		s.errorPage(w, r, http.StatusNotFound, "Not found", "There is no such plugin.", "")
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var on bool
	switch r.PostForm.Get("enabled") {
	case "1":
		on = true
	case "0":
	default:
		http.Error(w, "enabled must be 1 or 0", http.StatusBadRequest)
		return
	}
	if err := s.pluginsFor(r.Context()).SetEnabled(r.Context(), id, on); err != nil {
		log.Printf("plugins: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/settings/plugins", http.StatusSeeOther)
}
