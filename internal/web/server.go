// Package web contains the HTTP server, templates and static assets.
package web

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/backup"
	"github.com/allister/allister/internal/importer"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/notify"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
)

// app.css is built by the Tailwind stage in the Dockerfile and is not committed.
//
//go:embed static
var staticFS embed.FS

//go:embed templates
var templateFS embed.FS

// Deps holds server dependencies; it grows in later tasks.
type Deps struct {
	// Settings is the settings root; handlers reach the request user's
	// settings only through setFor (the instance keys through the root).
	Settings *settings.Store
	// Jobs enqueues background jobs (see package jobs).
	Jobs JobQueue
	// SyncJobs maps a plugin id to the sync job of a user's newly saved item
	// of that plugin (kind and payload for Jobs.Enqueue), so the web layer
	// never knows the job kinds of plugins. A plugin without an entry gets no
	// sync job. cmd/allister wires the generic sync job (jobs.SyncJobFor)
	// for every installed plugin.
	SyncJobs map[string]func(userID, itemID int64) (kind string, payload any)
	// CoverJobs maps a plugin id to its cover-only sync job (jobs.CoverJobFor),
	// like SyncJobs: taking a source's remote cover on "Update from source"
	// enqueues it so the cover is downloaded. A plugin without an entry gets
	// no job (the remote cover stays until a later sync).
	CoverJobs map[string]func(userID, itemID int64) (kind string, payload any)
	// ScheduleJobs maps a plugin id to its schedule refresh job, like
	// SyncJobs: the calendar feed enqueues refreshes without knowing the kind.
	ScheduleJobs map[string]func(userID, itemID int64) (kind string, payload any)
	// RefreshJobs returns the job of one item of a plugin's bulk "Update
	// from source" run (jobs.RefreshJobFor); nil means the plugin settings
	// offer no bulk update.
	RefreshJobs func(userID int64, pluginID string, runID int64) func(itemID int64) (kind string, payload any)
	// ScheduleImport returns the job that repeats a user's stored account
	// import of a plugin importer; nil means imports cannot be scheduled
	// (tests).
	ScheduleImport func(userID int64, pluginID, importerID string) (kind string, payload any)
	// CoversDir is DATA_DIR/covers; when empty /covers/ is not served.
	CoversDir string
	// HTTP downloads the cover URLs entered in forms into CoversDir; nil
	// gets covers.Download's default client.
	HTTP *http.Client
	// DataDir is DATA_DIR: a backup restore spools its upload to
	// DATA_DIR/tmp. When empty the restore form is not offered.
	DataDir string
	// SafetyBackup writes a backup of the user's library to their backup
	// folder before a replace restore changes anything and returns its file
	// name (cmd/allister: autobackup.Runners.SafetyBackup, the user's
	// runner's WriteLocal with the suffix "-before-replace"); when nil a
	// replace restore is refused.
	SafetyBackup func(ctx context.Context, userID int64) (string, error)
	// Backups gives each user's automatic backup runner (Settings > Backup:
	// schedule, "Back up now"); when nil the page says automatic backups
	// are not available and their routes answer 404.
	Backups BackupRunners
	// RestoreLock is shared with the image sweeper: a restore and a sweep never
	// overlap. When nil the server uses a lock of its own.
	RestoreLock *sync.Mutex
	// BackupTarget builds the remote target from the user's saved settings
	// for the test button (autobackup.Runners.ConfiguredTarget); when nil
	// the test route answers 404.
	BackupTarget func(ctx context.Context, userID int64) (autobackup.Target, error)
	// Imports runs the imports of every plugin's importers (/settings/import);
	// when nil the import pages answer 404.
	Imports *importer.Runner
	// Registry holds the installed plugins and their enabled flags. Required
	// in production (cmd/allister builds it and registers the plugins); when
	// nil NewServer uses an empty registry over Settings (no plugin pages).
	Registry *plugin.Registry
	// Library is the root of the generic library over the registry's
	// manifests. Required for every page that reads or writes items
	// (cmd/allister builds it over the database and Registry); handlers reach
	// the request user's library only through libFor.
	Library *library.Store
	// Appearance holds every user's appearance settings and renders
	// /appearance.css (one cached service per user); when nil NewServer uses
	// one over Settings without uploaded fonts.
	Appearance *appearance.Services
	// UserDeleting runs right before Settings > Users deletes a user (after
	// the confirmation), with a context that outlives the request
	// (cmd/allister: stops the user's backup runner, so no backup of theirs
	// is written while their rows go). Optional.
	UserDeleting func(ctx context.Context, userID int64)
	// UserDeleted runs after Settings > Users deleted a user (never for a
	// refused delete), with a context that outlives the request: it removes
	// what the database cascade cannot (cmd/allister: the cached appearance
	// and the font files no other user references). Optional.
	UserDeleted func(ctx context.Context, userID int64, username string)
	// SourceKey resolves the API key to use for a source id: the stored key
	// of the user in ctx, or one the environment supplies. When nil, the
	// request user's stored key answers.
	SourceKey func(ctx context.Context, sourceID string) (string, error)
	// SourceKeyField resolves one named credential field of a multi-field
	// source (settings key source.<id>.<field>): the stored value of the user
	// in ctx, or one the environment supplies. When nil, the request user's
	// stored value answers.
	SourceKeyField func(ctx context.Context, sourceID, field string) (string, error)
	// Notifier sends the test notification and reports the last delivery
	// (Settings > Notifications; notify.Notifier). When nil the page has no
	// test button and the test route answers 404.
	Notifier Notifier
	// SequelChecks runs and reports the sequel check (notify.SequelChecker).
	// When nil the page shows no status line or Check now button and the
	// route answers 404.
	SequelChecks SequelChecks
	// Access holds the access mode, the password and the sessions (the
	// optional password lock). When nil the server is always open (tests of
	// other features); cmd/allister always sets it.
	Access *auth.Store
	// Throttle limits failed logins per client address; when nil (tests) the
	// server builds the production one (5 per 15 minutes).
	Throttle *auth.Throttle
	// TrustedProxies are the proxies whose X-Forwarded-For and
	// X-Forwarded-Proto are believed (TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
	// AccessReset is true while ALLISTER_RESET_ACCESS is set: the instance
	// was reopened at start and must not be locked again (Settings >
	// Security).
	AccessReset bool
	// EntryCounts returns the number of entries per user (numbers only, no
	// titles), for the admin's list on Settings > Users
	// (library.Store.EntryCounts). When nil the Users page answers 404.
	EntryCounts func(ctx context.Context) (map[int64]int, error)
}

// SequelChecks is what Settings > Notifications needs from the sequel
// checker; each call is for the user whose settings the page shows.
type SequelChecks interface {
	// CheckNow starts the user's run at once; notify.ErrSequelOff and
	// notify.ErrSequelRunning say why it did not.
	CheckNow(ctx context.Context, userID int64) error
	// Status is the user's last completed run and whether one is active.
	Status(ctx context.Context, userID int64) notify.SequelStatus
}

// Notifier is what Settings > Notifications needs from notify.Notifier;
// each call is for the user whose settings the page shows.
type Notifier interface {
	// SendTest sends one test message to the user's saved target at once.
	SendTest(ctx context.Context, userID int64) error
	// LastDelivery is when the user's last delivery ended and its error
	// ("" when it succeeded); zero before the first.
	LastDelivery(userID int64) (time.Time, string)
}

// JobQueue is the part of jobs.Queue the web layer needs.
type JobQueue interface {
	Enqueue(ctx context.Context, kind string, payload any) error
	// EnqueueAt stores a job that may run no earlier than at.
	EnqueueAt(ctx context.Context, kind string, payload any, at time.Time) error
}

type server struct {
	deps Deps
	// mux is the router with every registered pattern recorded (tests walk
	// them); throttle is Deps.Throttle or the default one.
	mux      *routeMux
	throttle *auth.Throttle
	// settingsThrottle counts wrong current passwords on Settings >
	// Security per client address, apart from the login page's count but
	// with the same limits.
	settingsThrottle *auth.Throttle
	// refusals logs a throttled address once per wait period.
	refusals refusalLog
	pages    map[string]*template.Template
	// publicPages are the pages of the public profile layout (renderPublic).
	publicPages map[string]*template.Template
	cache       *detailCache
	// recs caches recommendation results; recTimeout bounds one source
	// call (tests shorten it).
	recs       *recCache
	recTimeout time.Duration
	// pluginRoutes lists the full patterns mounted per plugin id, and
	// coreGuarded the entry routes behind the item's plugin guard (tests
	// walk them).
	pluginRoutes map[string][]string
	coreGuarded  []string
	// now is the server's clock (export file names, caches).
	now func() time.Time
	// pickCap bounds the entries one pick loads (a seam for tests)
	pickCap int
	// restoreMu allows one backup restore at a time; maxBackupBody caps its
	// upload; spoolHook (tests) sees the spooled temp file.
	restoreMu     *sync.Mutex
	maxBackupBody int64
	spoolHook     func(path string)
	// backupWrite produces the download (backup.Write; tests replace it).
	backupWrite func(ctx context.Context, w io.Writer, lib *library.Library, plugins []backup.PluginVersion, coversDir string, app *appearance.Service, general backup.Settings, now time.Time) error
	// listedLookup tells which source ids are in the list (the library's
	// ListedSourceIDs; tests replace it).
	listedLookup func(ctx context.Context, userID int64, pluginID, kind, source string, ids []string) (map[string]bool, error)
	// flashes hold the one-time notices of the automatic backup forms.
	flashes flashStore
	// backupSecret reads a stored backup secret (Settings.BackupSecret;
	// tests replace it).
	backupSecret func(ctx context.Context, field string) (string, error)
	// appearances is Deps.Appearance (or the default one); handlers reach a
	// user's service through appearanceFor or viewerAppearance.
	appearances *appearance.Services
	// rand returns a uniform number in [0, n) for n > 0 (the randomiser's
	// draw); tests replace it with a fixed one.
	rand func(n int) int
}

// pageNames lists every page template (templates/<name>.html). Add a page by
// dropping its file in templates/ and listing it here.
var pageNames = []string{"calendar", "stats", "settings", "settings_appearance", "settings_plugins_page", "settings_plugin", "search", "item", "list", "series", "person", "manual_form", "details_form", "import", "error", "recommendations", "backup", "home", "settings_tags", "lists", "list_page", "changes", "bulk_confirm", "duplicates", "attention", "merge_pick", "settings_notify", "settings_security", "settings_users", "settings_profile", "goals", "review", "profile", "profile_list"}

// pagePartials lists extra template files a page needs (also rendered alone
// for htmx requests).
var pagePartials = map[string][]string{
	"search":                {"templates/search_panel.html", "templates/search_results.html", "templates/search_added.html"},
	"settings_plugins_page": {"templates/settings_plugins.html"},
	"item":                  {"templates/search_added.html", "templates/sections.html", "templates/add_dialog.html", "templates/progress_inputs.html", "templates/match_dialog.html", "templates/run_history.html", "templates/timeline.html", "templates/list_picker.html"},
	"series":                {"templates/series_candidates.html", "templates/series_edit.html", "templates/item_inputs.html"},
	"list":                  {"templates/list_shared.html", "templates/list_row.html", "templates/list_cards.html", "templates/series_rows.html", "templates/filter_bar.html", "templates/entry_dialog.html", "templates/progress_inputs.html", "templates/bulk_bar.html", "templates/pick_result.html"},
	"manual_form":           {"templates/item_inputs.html", "templates/progress_inputs.html"},
	"details_form":          {"templates/item_inputs.html"},
	"stats":                 {"templates/filter_bar.html", "templates/goal_list.html"},
	"home":                  {"templates/list_cards.html", "templates/goal_list.html"},
	"goals":                 {"templates/goal_list.html"},
	"attention":             {"templates/item_inputs.html"},
	"list_page":             {"templates/list_cards.html"},
	"bulk_confirm":          {"templates/bulk_bar.html"},
	"profile":               {"templates/list_cards.html", "templates/profile_parts.html"},
	"profile_list":          {"templates/list_row.html", "templates/list_cards.html", "templates/list_shared.html", "templates/profile_parts.html"},
}

// parsePages builds one template set per page, each cloned from base.html plus
// the page file, so pages can all define "title" and "content" without colliding.
func parsePages() map[string]*template.Template {
	base := template.Must(template.New("base.html").Funcs(templateFuncs).ParseFS(templateFS, "templates/base.html"))
	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		t := template.Must(base.Clone())
		files := append([]string{"templates/" + name + ".html"}, pagePartials[name]...)
		pages[name] = template.Must(t.ParseFS(templateFS, files...))
	}
	return pages
}

func NewServer(deps Deps) http.Handler {
	_, h := newServer(deps, time.Now)
	return h
}

// newServer is NewServer with an injectable clock (used by the overview cache).
func newServer(deps Deps, now func() time.Time) (*server, http.Handler) {
	if deps.Registry == nil {
		deps.Registry = emptyRegistry(deps)
	}
	if deps.Appearance == nil {
		var stores func(int64) appearance.Store
		if deps.Settings != nil {
			root := deps.Settings
			stores = func(id int64) appearance.Store { return root.For(id) }
		}
		deps.Appearance = appearance.NewServices(stores, nil)
	}
	s := &server{deps: deps, pages: parsePages(), publicPages: parsePublicPages(), cache: newDetailCache(now, cacheMaxEntries, cacheTTL),
		recs: newRecCache(now, recCacheMaxEntries, cacheTTL), recTimeout: recTimeout, now: now, pickCap: defaultPickCap, rand: rand.IntN, maxBackupBody: maxBackupBody, backupWrite: backup.Write, restoreMu: deps.RestoreLock,
		appearances: deps.Appearance}
	if deps.Library != nil {
		s.listedLookup = func(ctx context.Context, userID int64, pluginID, kind, source string, ids []string) (map[string]bool, error) {
			return deps.Library.For(userID).ListedSourceIDs(ctx, pluginID, kind, source, ids)
		}
	}
	if s.restoreMu == nil {
		s.restoreMu = new(sync.Mutex)
	}
	s.throttle = deps.Throttle
	if s.throttle == nil {
		s.throttle = auth.NewThrottle(loginMaxFailures, loginWindow, nil)
	}
	s.settingsThrottle = auth.NewThrottle(loginMaxFailures, loginWindow, now)
	mux := &routeMux{ServeMux: http.NewServeMux()}
	s.mux = mux
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /calendar.ics", s.getCalendar)
	mux.HandleFunc("GET /calendar", s.getCalendarPage)
	mux.HandleFunc("GET /stats", s.getStats)
	mux.HandleFunc("GET /review/{year}", s.getReview)
	mux.HandleFunc("GET /review/{year}/share/{name}", s.getReviewShare)
	mux.HandleFunc("GET /version", getVersion)
	mux.Handle("GET /static/", staticHandler())
	if deps.CoversDir != "" {
		mux.Handle("GET /covers/", coversHandler(deps.CoversDir))
	}
	mux.HandleFunc("GET /{$}", s.getHome)
	mux.HandleFunc("GET /settings", s.getSettings)
	mux.HandleFunc("POST /settings/time-zone", s.postTimeZone)
	mux.HandleFunc("POST /settings/list-paging", s.postListPaging)
	mux.HandleFunc("GET /settings/import", s.getImport)
	mux.HandleFunc("POST /settings/import", s.postImport)
	mux.HandleFunc("POST /settings/import/cancel", s.postImportCancel)
	mux.HandleFunc("POST /settings/import/resume", s.postImportResume)
	mux.HandleFunc("GET /settings/plugins", s.getPlugins)
	mux.HandleFunc("POST /settings/plugins/{id}", s.postPlugin)
	mux.HandleFunc("POST /settings/plugins/{source}/key", s.postSourceKey)
	mux.HandleFunc("GET /settings/plugins/{id}", s.getPluginSettings)
	mux.HandleFunc("POST /settings/plugins/{id}/title-language", s.postTitleLanguage)
	mux.HandleFunc("POST /settings/plugins/{id}/home", s.postHomeSettings)
	mux.HandleFunc("POST /settings/plugins/{id}/import/{importer}", s.postPluginImport)
	mux.HandleFunc("POST /settings/plugins/{id}/columns", s.postColumns)
	mux.HandleFunc("POST /settings/plugins/{id}/idle", s.postIdleDays)
	mux.HandleFunc("POST /settings/plugins/{id}/adult", s.postHideAdult)
	mux.HandleFunc("GET /settings/plugins/{id}/refresh", s.getPluginRefresh)
	mux.HandleFunc("POST /settings/plugins/{id}/refresh", s.postPluginRefresh)
	mux.HandleFunc("GET /settings/tags", s.getTags)
	mux.HandleFunc("POST /settings/tags/{id}", s.postRenameTag)
	mux.HandleFunc("POST /settings/tags/{id}/delete", s.postDeleteTag)
	mux.HandleFunc("GET /settings/backup", s.getBackup)
	mux.HandleFunc("GET /settings/backup/download", s.getBackupDownload)
	mux.HandleFunc("POST /settings/backup/restore", s.postBackupRestore)
	mux.HandleFunc("POST /settings/backup/restore/replace", s.postBackupReplace)
	mux.HandleFunc("POST /settings/backup/schedule", s.postBackupSchedule)
	mux.HandleFunc("POST /settings/backup/target", s.postBackupTarget)
	mux.HandleFunc("POST /settings/backup/password", s.postBackupPassword)
	mux.HandleFunc("POST /settings/backup/now", s.postBackupNow)
	mux.HandleFunc("POST /settings/backup/cleanup", s.adminOnly(s.postBackupCleanup))
	mux.HandleFunc("POST /settings/backup/test", s.postBackupTest)
	mux.HandleFunc("GET /settings/notify", s.getNotify)
	mux.HandleFunc("POST /settings/notify/target", s.postNotifyTarget)
	mux.HandleFunc("POST /settings/notify/types", s.postNotifyTypes)
	mux.HandleFunc("POST /settings/notify/sequels/check", s.postNotifySequelCheck)
	mux.HandleFunc("POST /settings/notify/test", s.postNotifyTest)
	mux.HandleFunc("POST /settings/notify/clear", s.postNotifyClear)
	s.mountLists(mux)
	s.mountGoals(mux)
	s.mountPlugins(mux)
	s.mountAppearance(mux)
	s.mountAccess(mux)
	s.mountSecurity(mux)
	s.mountUsers(mux)
	s.mountProfileSettings(mux)
	s.mountProfiles(mux)
	return s, bodyDeadline(securityHeaders(refuseCrossOrigin(s.guard(s.diskGuard(mux)))))
}

// requestUser is the user the request acts for (auth.UserID, which the
// guard always sets), or 0 when there is none: a view of user 0 owns
// nothing, so a request that bypassed the guard reads nothing and cannot
// write (fail closed, never user 1 by default).
func requestUser(ctx context.Context) int64 {
	if id, ok := auth.UserID(ctx); ok && id > 0 {
		return id
	}
	return 0
}

// libFor is the request user's library. Handlers and helpers reach the
// library only through it (never through Deps.Library) and keep the view no
// longer than the request.
func (s *server) libFor(ctx context.Context) *library.Library {
	return s.deps.Library.For(requestUser(ctx))
}

// setFor is the request user's settings, the only way handlers reach
// per-user settings.
func (s *server) setFor(ctx context.Context) *settings.User {
	return s.deps.Settings.For(requestUser(ctx))
}

// pluginsFor is the request user's plugin switches, the only way handlers
// ask whether a plugin is switched on (a test pins it).
func (s *server) pluginsFor(ctx context.Context) *plugin.Switches {
	return s.deps.Registry.For(requestUser(ctx))
}

// adminSettings is the admin's settings (the admin is always user 1): they
// hold the instance-wide image sweep's state (see sweepAvailable).
func (s *server) adminSettings() *settings.User {
	return s.deps.Settings.For(auth.OwnerID)
}

// appearanceFor is the request user's appearance. A request without a user
// gets the defaults, which refuse every change and have no fonts (fail
// closed): never the admin's. Public pages read the admin's through
// pageAppearance only.
func (s *server) appearanceFor(ctx context.Context) *appearance.Service {
	return s.appearances.For(requestUser(ctx))
}

// pageAppearance is the appearance a rendered page links: the request
// user's, and on a page without a user (the login and invite pages, which
// the guard passes as public) the admin's. It is only read.
func (s *server) pageAppearance(ctx context.Context) *appearance.Service {
	if uid := requestUser(ctx); uid > 0 {
		return s.appearances.For(uid)
	}
	return s.appearances.For(auth.OwnerID)
}

// viewerAppearance is the appearance of whoever views a public route the
// guard passes without a user (the stylesheet, the icons, the manifest):
// without an access store or in Open mode the owner's; when locked, the
// user of a valid session cookie, else the admin's (auth.OwnerID). A mode
// that cannot be read counts as locked (a session still decides).
func (s *server) viewerAppearance(r *http.Request) *appearance.Service {
	if uid := requestUser(r.Context()); uid > 0 {
		return s.appearances.For(uid)
	}
	if s.deps.Access == nil || !s.locked(r) {
		return s.appearances.For(auth.OwnerID)
	}
	if uid, _, ok := s.session(r); ok && uid > 0 {
		return s.appearances.For(uid)
	}
	return s.appearances.For(auth.OwnerID)
}

// isAdmin reports whether the request user is the admin: the owner without
// an access store, else the user's stored admin flag (user 1 is the admin
// from migration 00032 on). A read error counts as not the admin.
func (s *server) isAdmin(ctx context.Context) bool {
	uid := requestUser(ctx)
	if s.deps.Access == nil {
		return uid == auth.OwnerID
	}
	ok, err := s.deps.Access.IsAdmin(ctx, uid)
	if err != nil {
		log.Printf("access: admin flag: %s", logSafe(err))
		return false
	}
	return ok
}

// adminOnly wraps a route that changes the instance for everyone (the
// access mode and its switches): anyone but the admin gets the 404 page.
func (s *server) adminOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAdmin(r.Context()) {
			s.errorPage(w, r, http.StatusNotFound, "Not found", "This page does not exist.", "")
			return
		}
		h(w, r)
	}
}

// accountsMode reports whether the instance is in Accounts mode (a read
// error counts as not).
func (s *server) accountsMode(r *http.Request) bool {
	if s.deps.Access == nil {
		return false
	}
	mode, err := s.deps.Access.Mode(r.Context())
	return err == nil && mode == auth.ModeAccounts
}

// routeMux is the server's router. It records every pattern registered on it,
// so the tests can prove that each one sits behind the access guard.
type routeMux struct {
	*http.ServeMux
	patterns []string
}

func (m *routeMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	if !publicPatterns[pattern] {
		h = requireUser(h)
	}
	m.ServeMux.Handle(pattern, h)
}

// requireUser answers 401 to a request without a user (requestUser 0)
// before h runs. The guard always sets one, so this only catches a request
// that bypassed it: no handler behind a non-public route ever runs without
// a user (the per-user views would fail closed anyway; this keeps such a
// request from reaching a write at all).
func requireUser(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestUser(r.Context()) == 0 {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (m *routeMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(h))
}

// isPartialRequest reports whether r is an htmx request that wants only a
// fragment. htmx also sends HX-Request on a history cache miss (together with
// HX-History-Restore-Request) and then swaps the response into the body, so
// that case needs the full page.
func isPartialRequest(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true" &&
		r.Header.Get("HX-History-Restore-Request") != "true"
}

// render executes the page into a buffer first so a template error yields a
// clean 500 instead of a half-written response.
func (s *server) render(w http.ResponseWriter, r *http.Request, page string, data any) {
	s.executeFor(w, r, http.StatusOK, page, "base.html", data)
}

// renderStatus is render with an explicit success-path status code.
func (s *server) renderStatus(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	s.executeFor(w, r, status, page, "base.html", data)
}

// renderPartial executes a named template of a page's set without the base layout.
func (s *server) renderPartial(w http.ResponseWriter, page, name string, data any) {
	s.execute(w, http.StatusOK, page, name, data)
}

// renderPartialStatus is renderPartial with an explicit status code.
func (s *server) renderPartialStatus(w http.ResponseWriter, status int, page, name string, data any) {
	s.execute(w, status, page, name, data)
}

// execute buffers the named template of a page's set. Responses vary by
// HX-Request because the same URL can answer as a partial or a full page.
func (s *server) execute(w http.ResponseWriter, status int, page, name string, data any) {
	s.executeFor(w, nil, status, page, name, data)
}

// executeFor is execute for a request: a full page (base.html) gets the
// navigation prepared for r. A nil r renders without navigation.
func (s *server) executeFor(w http.ResponseWriter, r *http.Request, status int, page, name string, data any) {
	if w.Header().Get("Vary") == "" { // a handler may have set a wider one
		w.Header().Set("Vary", "HX-Request")
	}
	t, ok := s.pages[page]
	if !ok {
		log.Printf("render: unknown page %q", page)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("render %s/%s: %v", page, name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	out := buf.Bytes()
	if r != nil && name == "base.html" {
		var err error
		if out, err = s.fillMarkers(r, out); err != nil {
			log.Printf("render nav: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(out)
}

// fillMarkers replaces the markers of a full page with what is prepared per
// request: the appearance stylesheet link (appearanceMarker), the sidebar
// (navMarker) and, on a settings page, the settings section tabs
// (settingsTabsMarker).
func (s *server) fillMarkers(r *http.Request, out []byte) ([]byte, error) {
	out = bytes.Replace(out, []byte(appearanceMarker), s.appearanceLink(r.Context()), 1)
	var nav bytes.Buffer
	if err := navTemplate.ExecuteTemplate(&nav, "nav.html", s.navItems(r)); err != nil {
		return nil, err
	}
	out = bytes.Replace(out, []byte(navMarker), nav.Bytes(), 1)
	if bytes.Contains(out, []byte(settingsTabsMarker)) {
		var tabs bytes.Buffer
		if err := settingsTabsTemplate.ExecuteTemplate(&tabs, "settings_tabs.html", s.settingsTabs(r)); err != nil {
			return nil, err
		}
		out = bytes.Replace(out, []byte(settingsTabsMarker), tabs.Bytes(), 1)
	}
	return out, nil
}

// staticHandler serves the embedded static files. A font gets its MIME type
// set explicitly (the runtime image has no mime.types) and, because its file
// name carries its version, a year-long immutable cache and nosniff. Other
// files (app.css, htmx.min.js) keep their names across versions and are
// served without a cache header.
func staticHandler() http.Handler {
	// files only: a directory answers 404, never a listing or a redirect
	fs := http.FileServer(noDirFS{http.FS(staticFS)})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			w = &fontWriter{ResponseWriter: w}
		}
		fs.ServeHTTP(w, r)
	})
}

// fontWriter sets the font headers on successful responses only (a 404 stays
// uncached).
type fontWriter struct {
	http.ResponseWriter
	wrote bool
}

func (f *fontWriter) WriteHeader(code int) {
	if !f.wrote {
		f.wrote = true
		if code == http.StatusOK || code == http.StatusPartialContent || code == http.StatusNotModified {
			f.Header().Set("Content-Type", "font/woff2")
			f.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			f.Header().Set("X-Content-Type-Options", "nosniff")
		}
	}
	f.ResponseWriter.WriteHeader(code)
}

func (f *fontWriter) Write(b []byte) (int, error) {
	if !f.wrote {
		f.WriteHeader(http.StatusOK)
	}
	return f.ResponseWriter.Write(b)
}

// coversHandler serves files (never directory listings) from dir. Names are
// content hashes, so responses are cacheable forever. http.Dir rejects ".."
// path elements, and the mux cleans paths before routing.
func coversHandler(dir string) http.Handler {
	fs := http.StripPrefix("/covers/", http.FileServer(noDirFS{http.Dir(dir)}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := strings.TrimPrefix(r.URL.Path, "/covers/"); name == "" || strings.HasSuffix(name, "/") {
			http.NotFound(w, r)
			return
		}
		fs.ServeHTTP(&coverWriter{ResponseWriter: w}, r)
	})
}

// coverWriter adds X-Content-Type-Options: nosniff to every response and the
// immutable cache header to successful ones only.
type coverWriter struct {
	http.ResponseWriter
	wrote bool
}

func (c *coverWriter) WriteHeader(code int) {
	if !c.wrote {
		c.wrote = true
		c.Header().Set("X-Content-Type-Options", "nosniff")
		if code == http.StatusOK || code == http.StatusNotModified {
			c.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *coverWriter) Write(b []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	return c.ResponseWriter.Write(b)
}

// openCoverFile opens the regular file name directly in dir, for an answer
// that writes it whole (the profile link's covers). name is a stored cover
// name (no path); os.OpenInRoot keeps even a symbolic link inside dir. A
// missing file, a directory or anything else is ok false.
func openCoverFile(dir, name string) (f *os.File, size int64, ok bool) {
	f, err := os.OpenInRoot(dir, name)
	if err != nil {
		return nil, 0, false
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, false
	}
	return f, fi.Size(), true
}

// noDirFS hides directories, so neither listings nor redirects to them occur.
type noDirFS struct{ fs http.FileSystem }

func (n noDirFS) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || fi.IsDir() {
		f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}
