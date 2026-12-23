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

	settingsRoot := settings.New(database)
	// The admin (always user 1) holds the instance-wide image sweep's state.
	adminSettings := settingsRoot.For(auth.OwnerID)
	// The optional password lock: TRUSTED_PROXIES must parse, and
	// ALLISTER_RESET_ACCESS reopens a locked instance on every start while set.
	trusted, err := trustedProxies(cfg.TrustedProxies)
	if err != nil {
		return err
	}
	access := auth.NewStore(database, settingsRoot, func(id int64) auth.SettingsStore { return settingsRoot.For(id) }, time.Now)
	accessReset, err := applyAccessReset(sigCtx, cfg.ResetAccess, access, log.Printf)
	if err != nil {
		return err
	}
	// An open instance is everyone's: say so at each start (threat model T3).
	if mode, err := access.Mode(sigCtx); err == nil && mode == auth.ModeOpen {
		log.Printf("NOTE: Allister is open (no password): anyone who can reach port %s can use it and turn on Accounts as its admin. Set a password in Settings > Security, or publish the port only to localhost.", cfg.Port)
	}
	// Who may aim notifications and backup uploads at the local network:
	// by default the admin only (ALLISTER_PRIVATE_TARGETS).
	publicOnly, err := privateTargets(cfg.PrivateTargets)
	if err != nil {
		return err
	}
	// Source credentials are each user's own: the stored value of the
	// calling user's named credential field wins; when that user saved none,
	// the environment supplies the instance default. The user is the one in
	// ctx (the web guard and the job queue put it there); a call without one
	// gets only the environment value. Resolved per call, so a key saved in
	// the settings takes effect without a restart. A lookup failure is
	// returned, never replaced by the environment value.
	credential := userCredential(settingsRoot, sourceKeyFallback(cfg))
	// Single-key sources keep the older resolver shape (web.Deps.SourceKey)
	// over the same per-field resolution of the "key" field, so the two
	// cannot drift.
	sourceKey := func(ctx context.Context, sourceID string) (string, error) {
		return credential(ctx, sourceID, "key")
	}
	tmdbKey := func(ctx context.Context) (string, error) { return credential(ctx, "tmdb", "key") }
	// Each user's plugin switches live in their own settings; an existing
	// install's switches are user 1's.
	registry := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return settingsRoot.For(id) })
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

	// Notifications are delivered in their own goroutine from a small queue,
	// so a slow target never holds up imports, jobs or backups; each event
	// goes to its user's target, with that user's switches, read from the
	// settings at each delivery.
	notifier := notify.New(notify.FromSettings(func(userID int64) notify.SettingsStore { return settingsRoot.For(userID) }, nil, notify.PublicOnly(publicOnly)), log.Printf, time.Now)
	notifyAs := func(typ string) func(userID int64, title, message string) {
		return func(userID int64, title, message string) {
			notifier.Notify(notify.Event{UserID: userID, Type: typ, Title: title, Message: message})
		}
	}

	// One worker, at least 2s between jobs to respect the sources' rate limits.
	queue := newQueue(database, registry, 2*time.Second)
	// The library root: the web layer, the jobs and the checkers reach each
	// user's library through libStore.For.
	libStore := library.New(database, registry)
	// Plugins that now track more by default switch existing items once.
	// A failed upgrade is logged and tried again at the next start.
	n, err := libStore.ApplyProgressUpgrades(workerCtx)
	if err != nil {
		log.Printf("startup: %v", err)
	}
	if n > 0 {
		log.Printf("startup: %d items track new progress keys", n)
	}
	// the jobs work on the library of their payload's user
	syncDeps := jobs.SyncDeps{
		Library:   libStore,
		Registry:  registry,
		CoversDir: coversDir,
	}
	queue.Register(jobs.KindSyncItem, jobs.SyncItem(syncDeps))
	// the bulk "Update from source" run; images it fills in are downloaded
	// by the plugin's cover-only sync
	queue.Register(jobs.KindRefreshItem, jobs.RefreshItem(syncDeps, func(ctx context.Context, userID int64, pluginID string, itemID int64) error {
		kind, payload := jobs.CoverJobFor(pluginID)(userID, itemID)
		return queue.Enqueue(ctx, kind, payload)
	}))
	// the weekly sequel check asks each chain end once and only fills relations
	queue.Register(jobs.KindSequelCheck, jobs.SequelCheck(syncDeps))
	queue.Register(jobs.KindSchedule, jobs.Schedule(jobs.ScheduleDeps{Library: libStore, Registry: registry}))
	syncJobsByPlugin := syncJobs(registry)
	// imports belong to a user and save into that user's library
	imports := importer.New(importer.Deps{
		DB: database, Library: libStore, Registry: registry, Queue: queue, SyncJobs: syncJobsByPlugin, Settings: settingsRoot,
		// each import notifies its own user
		Notify: notifyAs(notify.Import),
	})
	queue.Register(importer.KindRun, imports.Handler())
	queue.Register(jobs.KindScheduledImport, jobs.ScheduledImport(jobs.ScheduledImportDeps{
		Imports: imports, Settings: settingsRoot, Queue: queue,
		// a round that could not start notifies (not one with nothing to import)
		Failed: imports.SubmitFailed,
	}))
	// Syncs that gave up after their retries are collected for an hour and
	// sent as one digest per user; an import whose job failed for good
	// (given up or permanent) is failed, and notified, at once.
	syncDigest := notify.NewSyncDigest(notify.SyncDigestDeps{
		Titles: notify.LibraryTitles{Library: libStore, Settings: settingsRoot, Plugins: registry},
		Out:    notifier,
	})
	queue.OnFailed(func(kind string, payload json.RawMessage, retried bool) {
		digestGiveUp(syncDigest.Failed, kind, payload, retried)
		if kind == importer.KindRun {
			if err := imports.Reconcile(workerCtx); err != nil {
				log.Printf("import: %v", err)
			}
		}
	})
	// Reset crashed jobs first, then re-queue items whose sync never finished
	// (jobs that gave up, or were lost) so the "partially synced" state heals.
	if err := queue.Recover(workerCtx); err != nil {
		log.Printf("startup: %v", err)
	} else if n, err := queue.SweepSync(workerCtx, libStore); err != nil {
		log.Printf("startup: %v", err)
	} else if n > 0 {
		log.Printf("startup: queued %d unfinished item syncs", n)
	}
	// one cached appearance per user; uploaded fonts live in DATA_DIR/fonts
	// next to the covers
	appearances := appearance.NewServices(func(id int64) appearance.Store { return settingsRoot.For(id) },
		appearance.NewFontStore(database, filepath.Join(cfg.DataDir, "fonts")))
	// Automatic backups run beside the job queue (an upload must not hold up
	// syncs) and stop with it, after the HTTP drain: one runner per user,
	// each in their own folder (the admin's is BACKUP_DIR itself).
	backups := newBackupRunners(cfg.BackupDir, registry, libStore, settingsRoot, access, coversDir, appearances, notifyAs(notify.Backup), publicOnly)
	// Settings > Backup: schedule, "Back up now", the target test and the
	// replace restore's safety backup; none without a backup folder
	var backupRunner web.BackupRunners
	var backupTarget func(context.Context, int64) (autobackup.Target, error)
	var safetyBackup func(context.Context, int64) (string, error)
	if cfg.BackupDir != "" {
		backupRunner, backupTarget, safetyBackup = backupRunners{backups}, backups.ConfiguredTarget, backups.SafetyBackup
	}
	// Releases of active entries are checked every 15 minutes (the first a
	// minute after start), each user in turn, and handed to the notifier.
	releases := notify.NewReleaseChecker(notify.ReleaseDeps{
		Library:  func(userID int64) notify.ReleaseLibrary { return libStore.For(userID) },
		Settings: func(userID int64) notify.ReleaseSettings { return settingsRoot.For(userID) },
		Users:    libStore.UserIDs,
		Plugins:  registry, Out: notifier, Logf: log.Printf,
	})
	// Finished entries' sequels are checked every 7 days per user (the first
	// run ten minutes after start) through the job queue's pace.
	sequels := notify.NewSequelChecker(notify.SequelDeps{
		Library:  func(userID int64) notify.SequelLibrary { return libStore.For(userID) },
		Settings: func(userID int64) notify.SequelSettings { return settingsRoot.For(userID) },
		Users:    libStore.UserIDs,
		Plugins:  registry, Out: notifier, Logf: log.Printf,
		EnqueueAt: queue.EnqueueAt,
		Queued: func(ctx context.Context) ([]jobs.SequelCheckPayload, error) {
			return jobs.QueuedSequelChecks(ctx, queue)
		},
	})
	var wg sync.WaitGroup
	wg.Add(8)
	go func() {
		defer wg.Done()
		pruneSessionsLoop(workerCtx, access)
	}()
	go func() {
		defer wg.Done()
		finishedSchedulesLoop(workerCtx, queue, libStore, registry)
	}()
	go func() {
		defer wg.Done()
		sequels.Run(workerCtx)
	}()
	go func() {
		defer wg.Done()
		notifier.Run(workerCtx)
	}()
	go func() {
		defer wg.Done()
		releases.Run(workerCtx)
	}()
	go func() {
		defer wg.Done()
		queue.Run(workerCtx)
	}()
	go func() {
		defer wg.Done()
		if cfg.BackupDir != "" {
			backups.Run(workerCtx)
		}
	}()
	// Unused images are swept daily; a restore holds the same lock, so the two
	// never overlap.
	restoreLock := new(sync.Mutex)
	go func() {
		defer wg.Done()
		sweepLoop(workerCtx, restoreLock, libStore, adminSettings, coversDir, appearances.Fonts())
	}()

	// No Read/WriteTimeout: uploads and slow responses must not be cut off.
	srv := &http.Server{
		Addr: ":" + cfg.Port,
		Handler: web.NewServer(accessDeps(web.Deps{
			Settings: settingsRoot,
			Registry: registry,
			Jobs:     queue,
			SyncJobs: syncJobsByPlugin,
			// "Update from source" downloads a taken cover through these
			CoverJobs: coverJobs(registry),
			// the calendar feed enqueues schedule refreshes through these
			ScheduleJobs: scheduleJobs(registry),
			// the plugin settings' bulk "Update from source" enqueues these
			RefreshJobs: jobs.RefreshJobFor,
			// saving an import schedule starts its repeat chain
			ScheduleImport: func(userID int64, pluginID, importerID string) (string, any) {
				return jobs.KindScheduledImport, jobs.ScheduledImportPayload{UserID: userID, PluginID: pluginID, ImporterID: importerID}
			},
			CoversDir:    coversDir,
			DataDir:      cfg.DataDir,
			SafetyBackup: safetyBackup,
			RestoreLock:  restoreLock,
			Backups:      backupRunner,
			BackupTarget: backupTarget,
			Imports:      imports,
			Library:      libStore,
			// Settings > Users: the entries per user (numbers only)
			EntryCounts: libStore.EntryCounts,
			// the same resolver the plugins use: the request user's stored key, else the environment
			SourceKey: sourceKey,
			// named credential fields (IGDB's Client ID/Secret) resolve the same way
			SourceKeyField: credential,
			Appearance:     appearances,
			// a user's backup runner stops before their rows go
			UserDeleting: userDeleting(backups),
			// a deleted user's cached appearance and unshared font files go,
			// their backup folder is set aside
			UserDeleted: userDeleted(appearances, backups, notifier, cfg.BackupDir, log.Printf),
			// Settings > Notifications: the test button and the last delivery
			Notifier:     notifier,
			SequelChecks: sequels,
		}, access, trusted, accessReset)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	log.Printf("listening on %s (data dir %s, backup dir %s)", srv.Addr, cfg.DataDir, cfg.BackupDir)
	err = serve(sigCtx, srv, 10*time.Second)
	// HTTP is drained (or failed to start): now stop the worker, then the DB closes.
	stopWorker()
	wg.Wait()
	// a pending sync digest is dropped (the jobs page shows the failures)
	syncDigest.Stop()
	return err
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
	ln, err := net.Listen("tcp", srv.Addr)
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
