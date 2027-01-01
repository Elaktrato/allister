package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // the distroless image has no zone database

	"github.com/allister/allister/internal/appearance"
	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/backup"
	"github.com/allister/allister/internal/config"
	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/importer"
	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/notify"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/plugins/anime"
	"github.com/allister/allister/internal/plugins/book"
	"github.com/allister/allister/internal/plugins/game"
	"github.com/allister/allister/internal/plugins/manga"
	"github.com/allister/allister/internal/plugins/movie"
	"github.com/allister/allister/internal/plugins/tv"
	"github.com/allister/allister/internal/settings"
	"github.com/allister/allister/internal/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg := config.Load()
	coversDir := filepath.Join(cfg.DataDir, "covers")
	if err := os.MkdirAll(coversDir, 0o755); err != nil { //nolint:gosec // G301: the data volume belongs to the container; 0755 matches the image's other directories
		return err
	}
	removeRestoreTemps(cfg.DataDir)
	database, err := db.Open(filepath.Join(cfg.DataDir, "allister.db"))
	if err != nil {
		return err
	}
	defer database.Close()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// The worker outlives the HTTP drain: an in-flight request may still
	// enqueue a job.
	workerCtx, stopWorker := context.WithCancel(context.Background())
	defer stopWorker()

	a, err := newApp(sigCtx, cfg, coversDir, database)
	if err != nil {
		return err
	}
	a.upgradeProgress(workerCtx)
	a.registerJobs(workerCtx)
	a.recoverJobs(workerCtx)
	a.newCheckers()
	wait := a.startWorkers(workerCtx)

	srv := a.newHTTPServer()
	log.Printf("listening on %s (data dir %s, backup dir %s)", srv.Addr, cfg.DataDir, cfg.BackupDir)
	err = serve(sigCtx, srv, 10*time.Second)
	// HTTP is drained (or failed to start): now stop the worker, then the DB closes.
	stopWorker()
	wait()
	// a pending sync digest is dropped (the jobs page shows the failures)
	a.syncDigest.Stop()
	return err
}

// app holds the parts of the running program. newApp builds the shared ones;
// registerJobs and newCheckers add those that build on them.
type app struct {
	cfg       config.Config
	coversDir string
	database  *sql.DB

	settings *settings.Store
	library  *library.Store
	registry *plugin.Registry
	queue    *jobs.Queue

	access      *auth.Store
	trusted     []netip.Prefix // the proxies of TRUSTED_PROXIES
	accessReset bool           // ALLISTER_RESET_ACCESS is set
	publicOnly  func(userID int64) bool
	credential  func(ctx context.Context, sourceID, field string) (string, error)

	notifier    *notify.Notifier
	appearances *appearance.Services
	backups     *autobackup.Runners
	// restoreLock is held by a restore and by the image sweep, so the two
	// never overlap
	restoreLock *sync.Mutex

	// set by registerJobs
	imports    *importer.Runner
	syncJobs   map[string]func(userID, itemID int64) (kind string, payload any)
	syncDigest *notify.SyncDigest

	// set by newCheckers
	releases *notify.ReleaseChecker
	sequels  *notify.SequelChecker
}

// newApp builds the stores and services over the open database. It fails on
// a malformed environment value.
func newApp(ctx context.Context, cfg config.Config, coversDir string, database *sql.DB) (*app, error) {
	a := &app{cfg: cfg, coversDir: coversDir, database: database, settings: settings.New(database), restoreLock: new(sync.Mutex)}
	if err := a.openAccess(ctx); err != nil {
		return nil, err
	}
	// Source credentials are each user's own: the stored value of the
	// calling user's named credential field wins; when that user saved none,
	// the environment supplies the instance default. The user is the one in
	// ctx (the web guard and the job queue put it there); a call without one
	// gets only the environment value. Resolved per call, so a key saved in
	// the settings takes effect without a restart. A lookup failure is
	// returned, never replaced by the environment value.
	a.credential = userCredential(a.settings, sourceKeyFallback(cfg))
	a.registry = newRegistry(a.settings, a.credential)
	// Notifications are delivered in their own goroutine from a small queue,
	// so a slow target never holds up imports, jobs or backups; each event
	// goes to its user's target, with that user's switches, read from the
	// settings at each delivery.
	a.notifier = notify.New(notify.FromSettings(func(userID int64) notify.SettingsStore { return a.settings.For(userID) }, nil, notify.PublicOnly(a.publicOnly)), log.Printf, time.Now)
	// One worker, at least 2s between jobs to respect the sources' rate limits.
	a.queue = newQueue(database, a.registry, 2*time.Second)
	// The library root: the web layer, the jobs and the checkers reach each
	// user's library through For.
	a.library = library.New(database, a.registry)
	// one cached appearance per user; uploaded fonts live in DATA_DIR/fonts
	// next to the covers
	a.appearances = appearance.NewServices(func(id int64) appearance.Store { return a.settings.For(id) },
		appearance.NewFontStore(database, filepath.Join(cfg.DataDir, "fonts")))
	// Automatic backups run beside the job queue (an upload must not hold up
	// syncs) and stop with it, after the HTTP drain: one runner per user,
	// each in their own folder (the admin's is BACKUP_DIR itself).
	a.backups = newBackupRunners(cfg.BackupDir, a.registry, a.library, a.settings, a.access, coversDir, a.appearances, a.notifyAs(notify.Backup), a.publicOnly)
	return a, nil
}

// openAccess sets up the password lock and who may reach the local network.
func (a *app) openAccess(ctx context.Context) error {
	var err error
	// The optional password lock: TRUSTED_PROXIES must parse, and
	// ALLISTER_RESET_ACCESS reopens a locked instance on every start while set.
	if a.trusted, err = trustedProxies(a.cfg.TrustedProxies); err != nil {
		return err
	}
	a.access = auth.NewStore(a.database, a.settings, func(id int64) auth.SettingsStore { return a.settings.For(id) }, time.Now)
	if a.accessReset, err = applyAccessReset(ctx, a.cfg.ResetAccess, a.access, log.Printf); err != nil {
		return err
	}
	// An open instance is everyone's: say so at each start (threat model T3).
	if mode, err := a.access.Mode(ctx); err == nil && mode == auth.ModeOpen {
		log.Printf("NOTE: Allister is open (no password): anyone who can reach port %s can use it and turn on Accounts as its admin. Set a password in Settings > Security, or publish the port only to localhost.", a.cfg.Port)
	}
	// Who may aim notifications and backup uploads at the local network:
	// by default the admin only (ALLISTER_PRIVATE_TARGETS).
	if a.publicOnly, err = privateTargets(a.cfg.PrivateTargets); err != nil {
		return err
	}
	return nil
}

// newRegistry registers the plugins. Each user's plugin switches live in
// their own settings; an existing install's switches are user 1's.
func newRegistry(root *settings.Store, credential func(ctx context.Context, sourceID, field string) (string, error)) *plugin.Registry {
	registry := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return root.For(id) })
	tmdbKey := func(ctx context.Context) (string, error) { return credential(ctx, "tmdb", "key") }
	if err := registry.Register(manga.New(manga.Options{Credential: credential})); err != nil {
		log.Printf("startup: %v", err)
	}
	if err := registry.Register(book.New(book.Options{GoogleBooksKey: func(ctx context.Context) (string, error) {
		return credential(ctx, "googlebooks", "key")
	}})); err != nil {
		log.Printf("startup: %v", err)
	}
	if err := registry.Register(tv.New(tv.Options{TMDBKey: tmdbKey})); err != nil {
		log.Printf("startup: %v", err)
	}
	if err := registry.Register(movie.New(movie.Options{TMDBKey: tmdbKey})); err != nil {
		log.Printf("startup: %v", err)
	}
	if err := registry.Register(game.New(game.Options{
		IGDBClientID:     func(ctx context.Context) (string, error) { return credential(ctx, "igdb", "client_id") },
		IGDBClientSecret: func(ctx context.Context) (string, error) { return credential(ctx, "igdb", "client_secret") },
		SteamKey:         func(ctx context.Context) (string, error) { return credential(ctx, "steam", "key") },
	})); err != nil {
		log.Printf("startup: %v", err)
	}
	if err := registry.Register(anime.New(anime.Options{})); err != nil {
		log.Printf("startup: %v", err)
	}
	return registry
}

// notifyAs returns a function that sends a user an event of the type.
func (a *app) notifyAs(typ string) func(userID int64, title, message string) {
	return func(userID int64, title, message string) {
		a.notifier.Notify(notify.Event{UserID: userID, Type: typ, Title: title, Message: message})
	}
}

// upgradeProgress switches existing items once to what plugins now track by
// default. A failed upgrade is logged and tried again at the next start.
func (a *app) upgradeProgress(ctx context.Context) {
	n, err := a.library.ApplyProgressUpgrades(ctx)
	if err != nil {
		log.Printf("startup: %v", err)
	}
	if n > 0 {
		log.Printf("startup: %d items track new progress keys", n)
	}
}

// registerJobs registers every job kind at the queue.
func (a *app) registerJobs(ctx context.Context) {
	// the jobs work on the library of their payload's user
	syncDeps := jobs.SyncDeps{
		Library:   a.library,
		Registry:  a.registry,
		CoversDir: a.coversDir,
	}
	a.queue.Register(jobs.KindSyncItem, jobs.SyncItem(syncDeps))
	a.queue.Register(jobs.KindSeriesCover, jobs.SeriesCover(syncDeps))
	// the bulk "Update from source" run; images it fills in are downloaded
	// by the plugin's cover-only sync
	a.queue.Register(jobs.KindRefreshItem, jobs.RefreshItem(syncDeps, func(ctx context.Context, userID int64, pluginID string, itemID int64) error {
		kind, payload := jobs.CoverJobFor(pluginID)(userID, itemID)
		return a.queue.Enqueue(ctx, kind, payload)
	}))
	// the weekly sequel check asks each chain end once and only fills relations
	a.queue.Register(jobs.KindSequelCheck, jobs.SequelCheck(syncDeps))
	a.queue.Register(jobs.KindSchedule, jobs.Schedule(jobs.ScheduleDeps{Library: a.library, Registry: a.registry}))
	// the daily look for higher totals of ongoing items
	a.queue.Register(jobs.KindRefreshTotals, jobs.RefreshTotals(syncDeps))
	// the group counts of items saved before they were stored
	a.queue.Register(jobs.KindSyncGroups, jobs.SyncGroups(syncDeps))
	a.syncJobs = syncJobs(a.registry)
	// imports belong to a user and save into that user's library
	a.imports = importer.New(importer.Deps{
		DB: a.database, Library: a.library, Registry: a.registry, Queue: a.queue, SyncJobs: a.syncJobs, Settings: a.settings,
		// each import notifies its own user
		Notify: a.notifyAs(notify.Import),
	})
	a.queue.Register(importer.KindRun, a.imports.Handler())
	a.queue.Register(jobs.KindScheduledImport, jobs.ScheduledImport(jobs.ScheduledImportDeps{
		Imports: a.imports, Settings: a.settings, Queue: a.queue,
		// a round that could not start notifies (not one with nothing to import)
		Failed: a.imports.SubmitFailed,
	}))
	// Syncs that gave up after their retries are collected for an hour and
	// sent as one digest per user; an import whose job failed for good
	// (given up or permanent) is failed, and notified, at once.
	a.syncDigest = notify.NewSyncDigest(notify.SyncDigestDeps{
		Titles: notify.LibraryTitles{Library: a.library, Settings: a.settings, Plugins: a.registry},
		Out:    a.notifier,
	})
	a.queue.OnFailed(func(kind string, payload json.RawMessage, retried bool) {
		digestGiveUp(a.syncDigest.Failed, kind, payload, retried)
		if kind == importer.KindRun {
			if err := a.imports.Reconcile(ctx); err != nil {
				log.Printf("import: %v", err)
			}
		}
	})
}

// recoverJobs resets crashed jobs first, then re-queues items whose sync
// never finished (jobs that gave up, or were lost) so the "partially synced"
// state heals.
func (a *app) recoverJobs(ctx context.Context) {
	if err := a.queue.Recover(ctx); err != nil {
		log.Printf("startup: %v", err)
	} else if n, err := a.queue.SweepSync(ctx, a.library); err != nil {
		log.Printf("startup: %v", err)
	} else if n > 0 {
		log.Printf("startup: queued %d unfinished item syncs", n)
	}
}

// newCheckers builds the periodic checks for releases and sequels.
func (a *app) newCheckers() {
	// Releases of active entries are checked every 15 minutes (the first a
	// minute after start), each user in turn, and handed to the notifier.
	a.releases = notify.NewReleaseChecker(notify.ReleaseDeps{
		Library:  func(userID int64) notify.ReleaseLibrary { return a.library.For(userID) },
		Settings: func(userID int64) notify.ReleaseSettings { return a.settings.For(userID) },
		Users:    a.library.UserIDs,
		Plugins:  a.registry, Out: a.notifier, Logf: log.Printf,
	})
	// Finished entries' sequels are checked every 7 days per user (the first
	// run ten minutes after start) through the job queue's pace.
	a.sequels = notify.NewSequelChecker(notify.SequelDeps{
		Library:  func(userID int64) notify.SequelLibrary { return a.library.For(userID) },
		Settings: func(userID int64) notify.SequelSettings { return a.settings.For(userID) },
		Users:    a.library.UserIDs,
		Plugins:  a.registry, Out: a.notifier, Logf: log.Printf,
		EnqueueAt: a.queue.EnqueueAt,
		Queued: func(ctx context.Context) ([]jobs.SequelCheckPayload, error) {
			return jobs.QueuedSequelChecks(ctx, a.queue)
		},
	})
}

// startWorkers starts everything that runs beside the web server, until ctx
// ends. The returned function waits for all of it to stop.
func (a *app) startWorkers(ctx context.Context) (wait func()) {
	workers := []func(){
		func() { pruneSessionsLoop(ctx, a.access) },
		func() { finishedSchedulesLoop(ctx, a.queue, a.library, a.registry) },
		func() { ongoingTotalsLoop(ctx, a.queue, a.library) },
		func() { groupsLoop(ctx, a.queue, a.library, a.registry) },
		func() { a.sequels.Run(ctx) },
		func() { a.notifier.Run(ctx) },
		func() { a.releases.Run(ctx) },
		func() { a.queue.Run(ctx) },
		// Unused images are swept daily. The admin (always user 1) holds the
		// instance-wide sweep's state.
		func() {
			sweepLoop(ctx, a.restoreLock, a.library, a.settings.For(auth.OwnerID), a.coversDir, a.appearances.Fonts())
		},
	}
	if a.cfg.BackupDir != "" {
		workers = append(workers, func() { a.backups.Run(ctx) })
	}
	var wg sync.WaitGroup
	for _, run := range workers {
		wg.Go(run)
	}
	return wg.Wait
}

// newHTTPServer builds the web server over the app's parts.
func (a *app) newHTTPServer() *http.Server {
	// No Read/WriteTimeout: uploads and slow responses must not be cut off.
	return &http.Server{
		Addr:              ":" + a.cfg.Port,
		Handler:           web.NewServer(accessDeps(a.webDeps(), a.access, a.trusted, a.accessReset)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// webDeps are the web layer's dependencies, without the access ones
// (accessDeps).
func (a *app) webDeps() web.Deps {
	d := web.Deps{
		Settings: a.settings,
		Registry: a.registry,
		Jobs:     a.queue,
		SyncJobs: a.syncJobs,
		// "Update from source" downloads a taken cover through these
		CoverJobs: coverJobs(a.registry),
		// saving a series downloads a cover URL it still holds through this
		SeriesCoverJob: jobs.SeriesCoverJob,
		// the calendar feed enqueues schedule refreshes through these
		ScheduleJobs: scheduleJobs(a.registry),
		// the plugin settings' bulk "Update from source" enqueues these
		RefreshJobs: jobs.RefreshJobFor,
		// saving an import schedule starts its repeat chain
		ScheduleImport: func(userID int64, pluginID, importerID string) (string, any) {
			return jobs.KindScheduledImport, jobs.ScheduledImportPayload{UserID: userID, PluginID: pluginID, ImporterID: importerID}
		},
		CoversDir:   a.coversDir,
		DataDir:     a.cfg.DataDir,
		RestoreLock: a.restoreLock,
		Imports:     a.imports,
		Library:     a.library,
		// Settings > Users: the entries per user (numbers only)
		EntryCounts: a.library.EntryCounts,
		// the same resolver the plugins use: the request user's stored key, else the environment
		SourceKey: func(ctx context.Context, sourceID string) (string, error) {
			return a.credential(ctx, sourceID, "key")
		},
		// named credential fields (IGDB's Client ID/Secret) resolve the same way
		SourceKeyField: a.credential,
		Appearance:     a.appearances,
		// a user's backup runner stops before their rows go
		UserDeleting: userDeleting(a.backups),
		// a deleted user's cached appearance and unshared font files go,
		// their backup folder is set aside
		UserDeleted: userDeleted(a.appearances, a.backups, a.notifier, a.cfg.BackupDir, log.Printf),
		// Settings > Notifications: the test button and the last delivery
		Notifier:     a.notifier,
		SequelChecks: a.sequels,
	}
	// Settings > Backup: schedule, "Back up now", the target test and the
	// replace restore's safety backup; none without a backup folder
	if a.cfg.BackupDir != "" {
		d.Backups, d.BackupTarget, d.SafetyBackup = backupRunners{a.backups}, a.backups.ConfiguredTarget, a.backups.SafetyBackup
	}
	return d
}

// accessDeps sets the password lock's fields of d: the store (off by
// default), the trusted proxies and whether ALLISTER_RESET_ACCESS is active.
// The login throttle is the web layer's default (5 failures per address per
// 15 minutes).
func accessDeps(d web.Deps, st *auth.Store, trusted []netip.Prefix, reset bool) web.Deps {
	d.Access, d.TrustedProxies, d.AccessReset = st, trusted, reset
	return d
}

// trustedProxies parses TRUSTED_PROXIES; a bad value stops the start.
func trustedProxies(v string) ([]netip.Prefix, error) {
	p, err := auth.ParseTrustedProxies(v)
	if err != nil {
		return nil, fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	return p, nil
}

// applyAccessReset applies ALLISTER_RESET_ACCESS (value v): when set to a
// true value, the password lock is switched off (open mode, no password, no
// sessions, no calendar token, no profile link) and a warning is logged, on every start while
// it is set. It reports whether the reset is active; Settings > Security then
// refuses to lock again. A value that is not a boolean stops the start.
func applyAccessReset(ctx context.Context, v string, st *auth.Store, logf func(string, ...any)) (bool, error) {
	if v == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("ALLISTER_RESET_ACCESS: %q is not 1 or 0", v)
	}
	if !on {
		return false, nil
	}
	if err := st.ResetAccess(ctx); err != nil {
		return false, fmt.Errorf("ALLISTER_RESET_ACCESS: %w", err)
	}
	logf("WARNING: ALLISTER_RESET_ACCESS is set: the password lock is off and every session has ended. Remove the variable and restart to be able to lock Allister again.")
	return true, nil
}

// privateTargets parses ALLISTER_PRIVATE_TARGETS (value v) into the users
// whose notification and backup targets are kept to public addresses (threat
// model T9). "admin" (the default) lets only the admin (user 1) reach
// private, loopback and link-local addresses, such as a Gotify server or a
// NAS on the home network; "all" lets every user. A request without a user
// is always limited. Any other value stops the start.
func privateTargets(v string) (publicOnly func(userID int64) bool, err error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "admin":
		return func(userID int64) bool { return userID != auth.OwnerID }, nil
	case "all":
		return func(userID int64) bool { return userID <= 0 }, nil
	}
	return nil, fmt.Errorf("ALLISTER_PRIVATE_TARGETS: %q is not admin or all", v)
}

// sessionPruneEvery is how often expired sessions are deleted.
const sessionPruneEvery = time.Hour

// pruneSessionsLoop deletes expired sessions hourly until ctx ends (a lookup
// refuses them anyway; this only keeps the table small).
func pruneSessionsLoop(ctx context.Context, st *auth.Store) {
	t := time.NewTicker(sessionPruneEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := st.PruneExpired(ctx); err != nil && ctx.Err() == nil {
			log.Printf("sessions: prune: %v", err)
		}
	}
}

// Finished entries' schedules (a completed show that gets a new season) are
// refreshed weekly: a look every six hours (the first shortly after start)
// queues the ones older than a week, spaced so a large library does not
// flood its sources.
const (
	finishedFirst   = 15 * time.Minute
	finishedEvery   = 6 * time.Hour
	finishedMaxAge  = 7 * 24 * time.Hour
	finishedSpacing = 10 * time.Second
)

// finishedSchedulesLoop queues the stale schedules of finished entries
// (jobs.Queue.EnqueueFinishedSchedules) until ctx ends.
func finishedSchedulesLoop(ctx context.Context, queue *jobs.Queue, libStore *library.Store, reg *plugin.Registry) {
	supports := func(pluginID, source string) bool {
		m, ok := reg.Manifest(pluginID)
		if !ok {
			return false
		}
		for _, si := range m.Sources {
			if si.ID == source {
				return si.SupportsSchedule
			}
		}
		return false
	}
	wait := finishedFirst
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = finishedEvery
		now := time.Now()
		n, err := queue.EnqueueFinishedSchedules(ctx, libStore, supports, now.Add(-finishedMaxAge), now, finishedSpacing)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("finished schedules: %v", err)
		case n > 0:
			log.Printf("finished schedules: queued %d refreshes", n)
		}
	}
}

// The totals of ongoing items (a running show that gets a new unit) are
// refreshed daily: a look every hour (the first shortly after start) queues
// the active entries not asked for a day, spaced like the schedules.
const (
	totalsFirst   = 5 * time.Minute
	totalsEvery   = time.Hour
	totalsMaxAge  = 24 * time.Hour
	totalsSpacing = 10 * time.Second
)

// ongoingTotalsLoop queues the due refreshes of ongoing items
// (jobs.Queue.EnqueueOngoingTotals) until ctx ends.
func ongoingTotalsLoop(ctx context.Context, queue *jobs.Queue, libStore *library.Store) {
	wait := totalsFirst
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = totalsEvery
		now := time.Now()
		n, err := queue.EnqueueOngoingTotals(ctx, libStore, now.Add(-totalsMaxAge), now, totalsSpacing)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("ongoing totals: %v", err)
		case n > 0:
			log.Printf("ongoing totals: queued %d refreshes", n)
		}
	}
}

// Items saved before the group counts were stored (how many units each group
// has) are asked for them once: the first look comes soon after the start, so
// a library fills up right after the update. Later looks find items that had
// no usable credential or came from an older backup.
const (
	groupsFirst   = 2 * time.Minute
	groupsEvery   = 6 * time.Hour
	groupsSpacing = 10 * time.Second
)

// groupsLoop queues the missing group counts
// (jobs.Queue.EnqueueMissingGroups) until ctx ends.
func groupsLoop(ctx context.Context, queue *jobs.Queue, libStore *library.Store, reg *plugin.Registry) {
	provided := func(pluginID, source string) bool {
		p, ok := reg.Get(pluginID)
		return ok && p.Source(source) != nil
	}
	wait := groupsFirst
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = groupsEvery
		n, err := queue.EnqueueMissingGroups(ctx, libStore, provided, time.Now(), groupsSpacing)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("group counts: %v", err)
		case n > 0:
			log.Printf("group counts: queued %d items", n)
		}
	}
}

// Image sweep schedule: the first sweep shortly after start, then daily.
const (
	sweepFirst = 10 * time.Minute
	sweepEvery = 24 * time.Hour
)

// sweepLoop removes the unused images of coversDir and the font files no
// user references until ctx ends. An image round that finds a restore
// running is skipped.
func sweepLoop(ctx context.Context, lock *sync.Mutex, libStore *library.Store, st *settings.User, coversDir string, fonts *appearance.FontStore) {
	wait := sweepFirst
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = sweepEvery
		res, err := web.SweepImages(ctx, lock, libStore, st, coversDir, time.Now())
		switch {
		case errors.Is(err, web.ErrSweepBusy):
			log.Printf("image sweep: skipped, a restore is running")
		case err != nil:
			log.Printf("image sweep: %v", err)
		case res.Removed > 0:
			log.Printf("image sweep: removed %d files (%d bytes)", res.Removed, res.Bytes)
		}
		sweepFonts(ctx, fonts, log.Printf)
	}
}

// sweepFonts removes the font files no user references (nil fonts: uploads
// are off) and logs what it did.
func sweepFonts(ctx context.Context, fonts *appearance.FontStore, logf func(string, ...any)) {
	if fonts == nil {
		return
	}
	switch n, err := fonts.SweepFiles(ctx); {
	case err != nil:
		logf("font sweep: %v", err)
	case n > 0:
		logf("font sweep: removed %d unused font files", n)
	}
}

// userDeleting runs before a user is deleted (web.Deps.UserDeleting): their
// backup runner stops for good, after a backup of theirs being written has
// finished, so nothing writes into their folder while their rows go.
func userDeleting(backups *autobackup.Runners) func(ctx context.Context, userID int64) {
	return func(_ context.Context, userID int64) {
		backups.Forget(userID)
	}
}

// userDeleted is the clean-up after a user was deleted (web.Deps.UserDeleted):
// the database cascade removed their rows, so their cached appearance is
// dropped, the font files no other user references are removed (a file
// another user shares stays), a backup runner made since userDeleting is
// stopped (a later one cannot be made: their name is gone), their waiting
// notifications are dropped (notifier may be nil) and their backup
// folder is set aside, never deleted (backups may be nil and backupDir
// empty: no automatic backups).
func userDeleted(appearances *appearance.Services, backups *autobackup.Runners, notifier *notify.Notifier, backupDir string, logf func(string, ...any)) func(ctx context.Context, userID int64, username string) {
	return func(ctx context.Context, userID int64, username string) {
		appearances.Forget(userID)
		notifier.Forget(userID) // their waiting notifications are dropped, their delivery stopped
		sweepFonts(ctx, appearances.Fonts(), logf)
		if backups != nil {
			backups.Forget(userID)
		}
		if backupDir != "" {
			if err := autobackup.SetAside(backupDir, username, userID); err != nil {
				logf("backup: set aside the folder of user %d: %v", userID, err)
			}
		}
	}
}

// newBackupRunners is the automatic backups of every user over dir
// (BACKUP_DIR): each user's runner reads that user's settings, writes that
// user's backup (their library, General settings and appearance) into their
// folder, uploads to their own target with their own secrets and notifies
// them.
func newBackupRunners(dir string, reg *plugin.Registry, libStore *library.Store, root *settings.Store, access *auth.Store, coversDir string,
	appearances *appearance.Services, notify func(userID int64, title, message string), publicOnly func(userID int64) bool) *autobackup.Runners {
	return autobackup.NewRunners(autobackup.RunnersDeps{
		Dir:   dir,
		Users: libStore.UserIDs,
		Username: func(ctx context.Context, userID int64) (string, error) {
			u, err := access.User(ctx, userID)
			return u.Username, err
		},
		Runner: func(userID int64, userDir string) autobackup.Deps {
			set := root.For(userID)
			// a user limited to public targets uploads through a client
			// that refuses private addresses
			var hc *http.Client
			if publicOnly(userID) {
				hc = autobackup.PublicOnlyClient()
			}
			return autobackup.Deps{
				UserID:   userID,
				Settings: set,
				Write:    backupWriter(reg, libStore, root, userID, coversDir, appearances.For(userID)),
				// each new backup goes to the user's target in their
				// settings at upload time
				Upload: autobackup.NewUploader(set, userDir, hc),
				// every failed run or upload notifies the runner's user
				Notify: func(title, message string) { notify(userID, title, message) },
			}
		},
	})
}

// backupRunners adapts autobackup.Runners to web.BackupRunners.
type backupRunners struct{ rs *autobackup.Runners }

func (b backupRunners) For(ctx context.Context, userID int64) (web.BackupRunner, error) {
	r, err := b.rs.For(ctx, userID)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// digestGiveUp hands a sync job that gave up after its retries to failed
// (SyncDigest.Failed) with its payload's user; a job without a user is left
// out (it is nobody's to be told about).
func digestGiveUp(failed func(userID, itemID int64), kind string, payload json.RawMessage, retried bool) {
	if userID, id, ok := jobs.SyncGiveUpItem(kind, payload); ok && retried {
		failed(userID, id)
	}
}

// backupWriter adapts backup.Write for the automatic backups of user userID:
// the same file as that user's download in Settings > Backup (installed
// plugins, the user's library and stored General settings, read at each
// run).
func backupWriter(reg *plugin.Registry, libStore *library.Store, root *settings.Store, userID int64, coversDir string, app *appearance.Service) func(context.Context, io.Writer, time.Time) error {
	lib, st := libStore.For(userID), root.For(userID)
	return func(ctx context.Context, w io.Writer, now time.Time) error {
		var plugins []backup.PluginVersion
		for _, m := range reg.Manifests() {
			plugins = append(plugins, backup.PluginVersion{ID: m.ID, Version: m.Version})
		}
		var general backup.Settings
		var err error
		if general.TimeZone, err = st.StoredTimeZone(ctx); err != nil {
			return err
		}
		if general.ListPaging, err = st.StoredListPaging(ctx); err != nil {
			return err
		}
		return backup.Write(ctx, w, lib, plugins, coversDir, app, general, now)
	}
}

// sourceKeyFallback maps source id and credential field to the environment
// value used when nothing is stored in the settings.
func sourceKeyFallback(cfg config.Config) map[string]map[string]string {
	return map[string]map[string]string{
		"tmdb":        {"key": cfg.TMDBKey},
		"igdb":        {"client_id": cfg.IGDBClientID, "client_secret": cfg.IGDBClientSecret},
		"steam":       {"key": cfg.SteamAPIKey},
		"googlebooks": {"key": cfg.GoogleBooksKey},
		"anilist":     {"mal_client_id": cfg.MALClientID},
	}
}

// newQueue is the job queue as run: at most one job start per minInterval;
// a user's jobs of a plugin that user disabled stay pending until they enable
// it again (other users' jobs are not affected); and each handler runs with
// its payload's user in ctx, so the source calls it makes use that user's
// credentials (a job without a user gets only the environment's).
func newQueue(database *sql.DB, registry *plugin.Registry, minInterval time.Duration) *jobs.Queue {
	return jobs.NewQueue(database, jobs.WithMinInterval(minInterval),
		jobs.WithPluginGate(pluginGate(registry)),
		jobs.WithUserContext(auth.WithUser))
}

// userCredential resolves a source credential field for the user in ctx:
// their stored value, else fallback[sourceID][field] (the environment's
// instance default). Without a positive user in ctx no settings are read
// and only the fallback applies (fail closed: never another user's key).
func userCredential(root *settings.Store, fallback map[string]map[string]string) func(ctx context.Context, sourceID, field string) (string, error) {
	return func(ctx context.Context, sourceID, field string) (string, error) {
		if uid, ok := auth.UserID(ctx); ok && uid > 0 {
			return resolveSourceKeyField(ctx, root.For(uid).SourceKeyField, fallback, sourceID, field)
		}
		return fallback[sourceID][field], nil
	}
}

// resolveSourceKeyField returns the stored value of one named credential field
// of sourceID, or fallback[sourceID][field] when none is saved (a single-key
// source uses the field "key"). An unknown source or field resolves to "",
// and a lookup failure is returned instead of falling back, so a broken
// settings store stays visible.
func resolveSourceKeyField(ctx context.Context, stored func(context.Context, string, string) (string, error), fallback map[string]map[string]string, sourceID, field string) (string, error) {
	value, err := stored(ctx, sourceID, field)
	if err != nil || value != "" {
		return value, err
	}
	return fallback[sourceID][field], nil
}

// serve listens on srv.Addr and runs srv until ctx is cancelled, then shuts it
// down gracefully and returns only after Shutdown has finished. A normal
// shutdown returns nil; a listen/serve failure is returned.
func serve(ctx context.Context, srv *http.Server, shutdownTimeout time.Duration) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", srv.Addr)
	if err != nil {
		return err
	}
	return serveListener(ctx, srv, ln, shutdownTimeout)
}

func serveListener(ctx context.Context, srv *http.Server, ln net.Listener, shutdownTimeout time.Duration) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("http shutdown: %v", err)
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// syncJobs maps every installed plugin to the generic sync job of a newly
// saved item (web.Deps.SyncJobs). All plugins get one, with or without a
// source: the job downloads a remote cover of any item and fetches credits
// only when the item's source exists.
func syncJobs(reg *plugin.Registry) map[string]func(userID, itemID int64) (kind string, payload any) {
	out := map[string]func(int64, int64) (string, any){}
	for _, m := range reg.Manifests() {
		out[m.ID] = jobs.SyncJobFor(m.ID)
	}
	return out
}

// coverJobs maps every installed plugin to its cover-only sync job
// (web.Deps.CoverJobs).
func coverJobs(reg *plugin.Registry) map[string]func(userID, itemID int64) (kind string, payload any) {
	out := map[string]func(int64, int64) (string, any){}
	for _, m := range reg.Manifests() {
		out[m.ID] = jobs.CoverJobFor(m.ID)
	}
	return out
}

// scheduleJobs wires the schedule refresh job of every installed plugin for
// the calendar feed.
func scheduleJobs(reg *plugin.Registry) map[string]func(userID, itemID int64) (kind string, payload any) {
	out := map[string]func(int64, int64) (string, any){}
	for _, m := range reg.Manifests() {
		out[m.ID] = jobs.ScheduleJobFor(m.ID)
	}
	return out
}

// pluginGate is the job queue's gate: whether the job's user has the
// plugin enabled (their own switch, else the manifest's default; a failed
// read falls back to the default). One user's switch never holds or runs
// another user's jobs, and a plugin that is not installed is never enabled.
func pluginGate(reg *plugin.Registry) func(userID int64, pluginID string) bool {
	return func(userID int64, pluginID string) bool {
		return reg.For(userID).IsEnabled(pluginID)
	}
}

// removeRestoreTemps deletes upload spools a backup restore left in
// DATA_DIR/tmp when the process died mid-restore (a normal restore removes
// its own file on every path).
func removeRestoreTemps(dataDir string) {
	// ReadDir, not Glob: DATA_DIR may contain pattern characters
	dir := filepath.Join(dataDir, "tmp")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return // no tmp dir yet
	}
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(n, "restore-") || !strings.HasSuffix(n, ".zip") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			log.Printf("startup: %v", err)
		}
	}
}
