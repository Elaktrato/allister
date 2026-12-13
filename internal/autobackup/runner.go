// Package autobackup runs the automatic backups: on the configured schedule
// or on request it writes the universal backup to the local backup folder,
// applies retention there and hands the file to the upload target. It runs
// outside the job queue, one backup at a time, and keeps its state in the
// settings (settings.BackupState).
package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/settings"
)

// ErrRunning is returned by BackupNow while a local backup is being written.
var ErrRunning = errors.New("a backup is already running")

// retryDelay is how long the loop waits after it could not read the settings.
const retryDelay = time.Minute

// Uploader copies a finished local backup to the remote target under name.
type Uploader interface {
	Upload(ctx context.Context, localPath, name string) error
}

// enabler is an Uploader that can say no target is chosen: the backups then
// stay local and nothing is queued. An Uploader without it always uploads.
// An error means it cannot tell (the settings could not be read).
type enabler interface {
	Enabled(ctx context.Context) (bool, error)
}

// ErrHeld is returned by BackupNow and Hold while Hold holds the run lock
// (a replace restore runs).
var ErrHeld = errors.New("a restore is running")

// ErrStopped is returned by BackupNow, Hold and WriteLocal once the runner
// has been stopped for good (its user was deleted).
var ErrStopped = errors.New("the automatic backups of this user have stopped")

// Deps are the runner's collaborators.
type Deps struct {
	// UserID is the user whose library the runner backs up; Settings must
	// be that user's (New refuses anything else).
	UserID int64
	// Dir is the local backup folder: BACKUP_DIR for the admin, the user's
	// folder in it for everyone else (see UserDir).
	Dir string
	// Serial, when set, is held around writing each local file (rename
	// included), so the runners sharing it write one backup at a time.
	Serial   *sync.Mutex
	Settings *settings.User
	// Write writes one universal backup zip of the user's library to w,
	// stamped now.
	Write func(ctx context.Context, w io.Writer, now time.Time) error
	// Upload, when set, receives each new local backup after it is written.
	Upload Uploader
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// Location is the configured time zone of the schedule (the settings'
	// zone when nil).
	Location func(ctx context.Context) *time.Location
	// Logf logs (log.Printf when nil). Never given a secret.
	Logf func(string, ...any)
	// Notify, when set, hears of every failed run or upload with the error
	// as the state stores it (a remote retention note is not a failure).
	// It must not block.
	Notify func(title, message string)
}

// Runner runs the automatic backups. Create it with New and start Run once.
type Runner struct {
	d     Deps
	wake  chan struct{}
	after func(time.Duration) <-chan time.Time

	mu      sync.Mutex
	running bool            // a local backup is being written (the run lock)
	held    bool            // Hold holds the run lock (a replace restore)
	stopped bool            // stopped for good: nothing starts any more
	writes  int             // WriteLocal calls in progress
	idle    *sync.Cond      // on mu: signalled when running or writes drop
	life    context.Context // Run's context, for uploads that outlive a request
	lastRun time.Time       // the latest start, in case the state could not be stored
	parts   map[string]int  // .part files WriteLocal is writing now
	upBusy  bool            // an upload runs
	upNext  string          // the newest backup waiting for the upload
	upName  string          // the backup uploading now

	stateMu sync.Mutex // serialises read-modify-write of the stored state
	uploads sync.WaitGroup
}

// New returns a runner over d. A runner without a user or settings, or
// whose settings are another user's, is a wiring error and panics.
func New(d Deps) *Runner {
	if d.UserID <= 0 {
		panic("autobackup: a runner needs its user")
	}
	if d.Settings == nil {
		panic("autobackup: a runner needs its user's settings")
	}
	if d.Settings.UserID() != d.UserID {
		panic(fmt.Sprintf("autobackup: runner of user %d with the settings of user %d", d.UserID, d.Settings.UserID()))
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	r := &Runner{d: d, wake: make(chan struct{}, 1), after: time.After, parts: map[string]int{}}
	r.idle = sync.NewCond(&r.mu)
	return r
}

// stop stops the runner for good and returns once no local backup is being
// written any more: afterwards BackupNow, Hold and WriteLocal return
// ErrStopped and nothing new is written to its folder. It does not wait for
// an upload; the caller cancels Run's context and waits for that.
func (r *Runner) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for r.running || r.writes > 0 {
		r.idle.Wait()
	}
}

// setLife sets the context uploads run in before Run does (a runner that
// is used before its Run starts).
func (r *Runner) setLife(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.life = ctx
}

func (r *Runner) now() time.Time { return r.d.Now() }

// UserID is the user the runner backs up.
func (r *Runner) UserID() int64 { return r.d.UserID }

// failed reports a failed run or upload with its stored error.
func (r *Runner) failed(msg string) {
	if r.d.Notify != nil {
		r.d.Notify("Backup failed", msg)
	}
}

func (r *Runner) location(ctx context.Context) *time.Location {
	if r.d.Location != nil {
		if loc := r.d.Location(ctx); loc != nil {
			return loc
		}
	}
	return r.d.Settings.TimeLocation(ctx)
}

// Reschedule makes Run read the settings again (after they were saved).
func (r *Runner) Reschedule() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Running reports whether a local backup is being written (uploads run
// behind it and do not count).
func (r *Runner) Running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}

// Run waits for each scheduled backup and runs it, until ctx is done. A run
// missed while the app was down runs once at the start; a slot always makes
// its local backup, even while an upload runs. It returns after a running
// upload has stopped.
func (r *Runner) Run(ctx context.Context) {
	r.mu.Lock()
	r.life = ctx
	r.mu.Unlock()
	defer r.uploads.Wait()
	r.resumeUpload(ctx)
	// held: a slot came due while Hold held the run lock; it waits for
	// Release (a wake) instead of a timer
	held := false
	var heldSet, heldAt time.Time
	for {
		var at time.Time
		var err error
		var timer <-chan time.Time
		set := r.now() // when the wait was computed
		if held {
			set, at = heldSet, heldAt
		} else {
			var ok bool
			at, ok, err = r.next(ctx, set)
			switch {
			case err != nil && ctx.Err() != nil:
				// stopping: the select below returns
			case err != nil:
				r.d.Logf("backup: %v", err)
				timer = r.after(retryDelay)
			case ok:
				timer = r.after(max(at.Sub(r.now()), 0))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			if !held {
				continue
			}
		case <-timer:
			if err != nil || r.now().Before(at) {
				continue // retry the settings, or the timer fired early
			}
		}
		held = false
		// the settings or the time zone may have changed during the wait
		// without a Reschedule: the slot runs only when the current ones
		// still give it; otherwise the loop waits for the recomputed time
		again, ok, err := r.next(ctx, set)
		if err != nil || !ok || !again.Equal(at) {
			continue
		}
		switch err := r.start(); {
		case errors.Is(err, ErrHeld):
			held, heldSet, heldAt = true, set, at
			continue
		case err != nil:
			// a manual run is going; it covers this slot
			r.mu.Lock()
			r.lastRun = r.now()
			r.mu.Unlock()
			continue
		}
		_ = r.run(ctx) // recorded in the state and logged
	}
}

// next is when the next scheduled run is due as seen at now (false: none
// scheduled).
func (r *Runner) next(ctx context.Context, now time.Time) (time.Time, bool, error) {
	cfg, err := r.d.Settings.BackupConfig(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	st, err := r.d.Settings.BackupState(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	r.mu.Lock()
	last := r.lastRun
	r.mu.Unlock()
	if st.LastRun.After(last) {
		last = st.LastRun
	}
	at, ok := NextRun(cfg, last, now, r.location(ctx))
	return at, ok, nil
}

// BackupNow runs a backup at once. It returns ErrRunning while a local
// backup is being written and ErrHeld while Hold holds the run lock, and
// otherwise returns when the local file is written (or failed); the upload
// continues in the background, after any upload still running.
func (r *Runner) BackupNow(ctx context.Context) error {
	if err := r.start(); err != nil {
		return err
	}
	return r.run(ctx)
}

// start takes the run lock: ErrRunning while a backup is being written,
// ErrHeld while Hold holds it.
func (r *Runner) start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped:
		return ErrStopped
	case r.running:
		return ErrRunning
	case r.held:
		return ErrHeld
	}
	r.running = true
	return nil
}

// Hold takes the run lock for work no backup may overlap (a replace
// restore): ErrRunning while a backup is being written, ErrHeld while the
// lock is held already. Until Release, BackupNow returns ErrHeld and a
// scheduled slot waits.
func (r *Runner) Hold() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.stopped:
		return ErrStopped
	case r.running:
		return ErrRunning
	case r.held:
		return ErrHeld
	}
	r.held = true
	return nil
}

// Release ends Hold and makes Run read the settings again (as Reschedule); a
// slot that came due meanwhile runs at once.
func (r *Runner) Release() {
	r.mu.Lock()
	r.held = false
	r.mu.Unlock()
	r.Reschedule()
}

func (r *Runner) finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running = false
	r.idle.Broadcast()
}

// run does one backup under the run lock taken by start and releases the
// lock once the local file is written (or failed). The upload is queued
// behind any running one. Once the file exists, the state, retention and the
// upload no longer depend on ctx: a caller that goes away must not leave a
// written backup unrecorded.
func (r *Runner) run(ctx context.Context) error {
	defer r.finish()
	start := r.now()
	r.mu.Lock()
	r.lastRun = start
	r.mu.Unlock()
	if err := removeStaleParts(r.d.Dir, start, r.writing); err != nil {
		r.d.Logf("backup: remove unfinished files: %v", err)
	}
	name, size, err := r.WriteLocal(ctx, "")
	if errors.Is(err, ErrStopped) {
		// stopped for good (the user was deleted): nothing to record
		return err
	}
	if err != nil && ctx.Err() != nil {
		// cut off by shutdown: not recorded, so the slot runs at the next start
		r.d.Logf("backup: interrupted: %v", err)
		return err
	}
	if err != nil {
		r.d.Logf("backup: %v", err)
		r.updateState(ctx, func(st *settings.BackupState) {
			st.LastRun, st.LastFile, st.LastSize, st.LastError = start, "", 0, err.Error()
		})
		r.failed(err.Error())
		return err
	}
	sctx := context.WithoutCancel(ctx)
	lastError := ""
	// retention only after the new backup is safely on disk
	cfg, err := r.d.Settings.BackupConfig(sctx)
	if err == nil {
		err = pruneLocal(r.d.Dir, cfg.Keep)
	}
	if err != nil {
		r.d.Logf("backup: retention: %v", err)
		lastError = "retention: " + err.Error()
		r.failed(lastError)
	}
	upload, err := r.uploadEnabled(sctx)
	if err != nil {
		// the upload reads the settings again and records what fails
		r.d.Logf("backup: %v", err)
		upload = true
	}
	r.updateState(sctx, func(st *settings.BackupState) {
		st.LastRun, st.LastFile, st.LastSize, st.LastError = start, name, size, lastError
		if upload {
			st.Upload, st.UploadError, st.PendingUpload = settings.BackupUploadPending, "", name
		}
	})
	if upload {
		r.queueUpload(r.uploadContext(ctx), name)
	}
	return nil
}

// uploadEnabled reports whether new backups are uploaded; an error means it
// cannot tell.
func (r *Runner) uploadEnabled(ctx context.Context) (bool, error) {
	if r.d.Upload == nil {
		return false, nil
	}
	if e, ok := r.d.Upload.(enabler); ok {
		return e.Enabled(ctx)
	}
	return true, nil
}

// resumeUpload queues, once at start, the upload a shutdown or crash left
// pending, when its local file still exists. Without the file the upload is
// recorded failed; without a target it is dropped. When the settings cannot
// be read it stays pending for the next start.
func (r *Runner) resumeUpload(ctx context.Context) {
	if r.d.Upload == nil {
		return
	}
	st, err := r.d.Settings.BackupState(ctx)
	if err != nil {
		if ctx.Err() == nil { // stopping is no error
			r.d.Logf("backup: %v", err)
		}
		return
	}
	name := st.PendingUpload
	if name == "" {
		return
	}
	drop := func(upload, msg string) {
		dropped := false
		r.updateState(ctx, func(st *settings.BackupState) {
			if st.PendingUpload == name {
				st.PendingUpload, st.Upload, st.UploadError = "", upload, msg
				dropped = true
			}
		})
		if dropped && upload == settings.BackupUploadFailed {
			r.failed(msg)
		}
	}
	enabled, err := r.uploadEnabled(ctx)
	if err != nil {
		r.d.Logf("backup: pending upload %s kept for the next start: %v", name, err)
		return
	}
	if !enabled {
		drop("", "")
		return
	}
	// the name comes from the stored state: only a backup in the folder
	if !retained.MatchString(name) || strings.HasSuffix(name, encSuffix) {
		drop(settings.BackupUploadFailed, msgFileGone)
		return
	}
	if info, err := os.Lstat(filepath.Join(r.d.Dir, name)); err != nil || !info.Mode().IsRegular() {
		r.d.Logf("backup: the pending upload %s no longer exists", name)
		drop(settings.BackupUploadFailed, msgFileGone)
		return
	}
	r.queueUpload(ctx, name)
}

// uploadContext is Run's context, so an upload outlives the request that
// started it but stops at shutdown.
func (r *Runner) uploadContext(ctx context.Context) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.life != nil {
		return r.life
	}
	return context.WithoutCancel(ctx)
}

// queueUpload uploads name, one upload at a time: while one runs, name waits
// and replaces an older backup that is still waiting (only the newest
// matters). A name that is uploading now or already waiting is ignored.
func (r *Runner) queueUpload(ctx context.Context, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == r.upName || name == r.upNext {
		return
	}
	if r.upBusy {
		r.upNext = name
		return
	}
	r.upBusy = true
	r.upName = name
	r.uploads.Add(1)
	go r.uploadLoop(ctx, name)
}

// uploadLoop uploads name and then each newest waiting backup. At shutdown
// a waiting backup is left; the state still names it as pending.
func (r *Runner) uploadLoop(ctx context.Context, name string) {
	defer r.uploads.Done()
	for {
		r.upload(ctx, name)
		r.mu.Lock()
		next := r.upNext
		r.upNext = ""
		if next == "" || ctx.Err() != nil {
			r.upBusy = false
			r.upName = ""
			r.mu.Unlock()
			return
		}
		r.upName = next
		r.mu.Unlock()
		name = next
	}
}

// upload hands the local file to the uploader and records the result unless
// a newer backup is pending by now. An upload stopped by shutdown stays
// pending.
func (r *Runner) upload(ctx context.Context, name string) {
	// an encrypted upload's temporary file is not a stale one
	r.track(name+encSuffix+partSuffix, 1)
	err := r.d.Upload.Upload(ctx, filepath.Join(r.d.Dir, name), name)
	r.track(name+encSuffix+partSuffix, -1)
	if err != nil && ctx.Err() != nil {
		r.d.Logf("backup: upload of %s interrupted", name)
		return
	}
	if err != nil {
		r.d.Logf("backup: upload of %s: %v", name, err)
	}
	failed := ""
	r.updateState(ctx, func(st *settings.BackupState) {
		if st.PendingUpload != name {
			return // a newer backup waits; its upload decides the result
		}
		st.PendingUpload = ""
		var re *RetentionError
		switch {
		case errors.As(err, &re):
			st.Upload, st.UploadError = settings.BackupUploadOK, err.Error()
		case err != nil:
			st.Upload, st.UploadError = settings.BackupUploadFailed, err.Error()
			failed = st.UploadError
		default:
			st.Upload, st.UploadError = settings.BackupUploadOK, ""
		}
	})
	if failed != "" {
		r.failed(failed)
	}
}

// updateState changes the stored state with f. Runs and uploads change it
// one at a time, and the write does not depend on ctx being alive.
func (r *Runner) updateState(ctx context.Context, f func(*settings.BackupState)) {
	ctx = context.WithoutCancel(ctx)
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	st, err := r.d.Settings.BackupState(ctx)
	if err != nil {
		r.d.Logf("backup: %v", err)
	}
	f(&st)
	if err := r.d.Settings.SetBackupState(ctx, st); err != nil {
		r.d.Logf("backup: store state: %v", err)
	}
}
