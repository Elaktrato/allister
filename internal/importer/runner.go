// Package importer runs imports generically for every plugin: Submit parses
// an uploaded file ONCE through a plugin importer and stores its rows, and a
// background job (KindRun) resolves each row through the importer's
// ResolveVia source (Lookup by external id, or for a ResolveByTitle importer
// an exact title and year Search; paced by the source's RequestsPerMinute)
// and saves it to the list through the library.
//
// Row outcomes: pending (not processed yet), imported (also for rows that
// were adjusted to pass validation; the adjustment is in the message),
// unmatched (not known to the source, saved as a manual item that keeps its
// external id), skipped (already in the list, or not importable) and failed.
// Every outcome is recorded at once, so an interrupted job continues with the
// unfinished rows. Each import belongs to a user (imports.user_id) and saves
// into that user's library; a user has one import active (pending or running)
// at a time.
package importer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/allister/allister/internal/ids"
	"github.com/allister/allister/internal/jobs"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
)

// KindRun is the job kind handled by Runner.Handler.
const KindRun = "import_run"

const (
	// maxRetries is how often one row is retried in-process after the source
	// answered rate limited or unavailable, before the job gives up for now.
	maxRetries = 5
	// rateLimitWait is the pause before such a retry (rate limit windows are
	// usually a minute).
	rateLimitWait = time.Minute
	// listCap bounds each list of rows in a Report.
	listCap = 200

	maxFilenameRunes = 200
	maxTitleRunes    = 300
	maxNoteRunes     = 500
	manualSource     = "manual"
	nowSQL           = `strftime('%Y-%m-%dT%H:%M:%SZ','now')`

	// legacyNote is the note of an import made by the single-plugin importer
	// of an older version (importer_id ''): its rows cannot be read any more.
	legacyNote = "created by an older version; upload the file again"
)

// Import states.
const (
	statePending   = "pending"
	stateRunning   = "running"
	stateDone      = "done"
	stateFailed    = "failed"
	stateCancelled = "cancelled"
)

// Row outcomes (import_rows.outcome).
const (
	outcomePending   = "pending"
	outcomeImported  = "imported"
	outcomeUnmatched = "unmatched"
	outcomeSkipped   = "skipped"
	outcomeFailed    = "failed"
	outcomeUpdated   = "updated"
)

var (
	// ErrBadFile is matched by *BadFileError: the importer said the file is
	// not in its format (plugin.ErrBadInput).
	ErrBadFile = errors.New("the file is not in the importer's format")
	// ErrNoRows is matched by *NoRowsError: the file holds nothing importable.
	ErrNoRows = errors.New("the file contains no importable rows")
	// ErrUnknownImporter: the plugin is not installed or not enabled, or it
	// does not declare the importer.
	ErrUnknownImporter = errors.New("unknown or disabled importer")
	// ErrSourceMissing matches ErrUnknownImporter too: the importer names a
	// ResolveVia source that its plugin does not provide.
	ErrSourceMissing = fmt.Errorf("%w: its source is not provided by the plugin", ErrUnknownImporter)
	// ErrNoLookup matches ErrUnknownImporter too: the importer's ResolveVia
	// source does not support lookup (plugin.Validate refuses such a
	// manifest; the runner checks again on its own).
	ErrNoLookup = fmt.Errorf("%w: its source cannot look up external ids", ErrUnknownImporter)
	// ErrEnqueue: a submitted import could not be queued; the runner has
	// already notified about it.
	ErrEnqueue = errors.New("could not queue the import job")
	// ErrActive is wrapped by *ActiveError: another import of the same user
	// is pending or running.
	ErrActive = errors.New("another import is still active")
	// errNoUser: an import was submitted without a user.
	errNoUser = errors.New("import without user")
	// ErrNothingToResume: the latest import is not failed or cancelled, has no
	// pending rows, or was made by an older version.
	ErrNothingToResume = errors.New("there is nothing to resume")

	// errStopped: the import was cancelled while it ran.
	errStopped = errors.New("import stopped")
)

// BadFileError is the importer's reason why a file is not in its format. It
// matches ErrBadFile and unwraps to the importer's error.
type BadFileError struct {
	// Reason is a single line of at most 300 characters taken from the
	// importer's error (without the "plugin: bad input" prefix); it is plugin
	// text and must be escaped when shown.
	Reason string
	Err    error
}

func (e *BadFileError) Error() string        { return e.Reason }
func (e *BadFileError) Unwrap() error        { return e.Err }
func (e *BadFileError) Is(target error) bool { return target == ErrBadFile }

// NoRowsError names what the file lacks ("books": the kind's plural
// label, lower-cased, or the plugin's name for a plugin with several kinds).
type NoRowsError struct{ What string }

func (e *NoRowsError) Error() string {
	return "the file contains no importable " + e.What + " rows"
}
func (e *NoRowsError) Is(target error) bool { return target == ErrNoRows }

// ActiveError carries the id of the import that blocks a new upload.
type ActiveError struct{ ID int64 }

func (e *ActiveError) Error() string { return fmt.Sprintf("import %d is still active", e.ID) }
func (e *ActiveError) Unwrap() error { return ErrActive }

// Payload is the payload of an import_run job. UserID and PluginID let the
// queue's plugin gate pause the job while the user has the plugin disabled
// (jobs.WithPluginGate). A payload without a user, or with another user than
// the import's owner, fails at once.
type Payload struct {
	UserID   int64  `json:"user_id"`
	ImportID int64  `json:"import_id"`
	PluginID string `json:"plugin_id"`
}

// Queue is the part of jobs.Queue the runner needs.
type Queue interface {
	Enqueue(ctx context.Context, kind string, payload any) error
}

// Deps are the runner's dependencies.
type Deps struct {
	DB *sql.DB
	// Library is the instance root; an import saves through its owner's view.
	Library  *library.Store
	Registry *plugin.Registry
	Queue    Queue
	// SyncJobs maps a plugin id to the sync job of a user's newly saved
	// item, like web.Deps.SyncJobs (cmd/allister builds one map for both). A
	// plugin without an entry gets no sync job.
	SyncJobs map[string]func(userID, itemID int64) (kind string, payload any)
	// Settings is the instance root; the import owner's settings give the
	// idle cutoff of a plugin with an IdlePause importer and the time zone
	// of "today". nil means the default cutoff in UTC.
	Settings *settings.Store
	// Now and Sleep replace time.Now and a context-aware sleep (tests); nil
	// gets the real ones.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
	// Logf logs problems that cannot be returned; nil gets log.Printf.
	Logf func(format string, args ...any)
	// Notify, when set, hears once of each import that ends, with the
	// import's owner: finished (with its counts) or failed (with the
	// reason). Cancelled or paused imports say nothing. It must not block.
	Notify func(userID int64, title, message string)
}

// Runner stores uploaded files as imports and runs the import job.
type Runner struct {
	d     Deps
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	logf  func(format string, args ...any)

	mu   sync.Mutex
	last map[string]time.Time // per plugin/source: time of the last request, for pacing

	// opMu serialises Submit, Resume and reconcile: between committing an
	// import and enqueuing its job the import has no job, and reconcile must
	// not mistake that for a stalled import.
	opMu sync.Mutex
}

// New returns a Runner.
func New(d Deps) *Runner {
	r := &Runner{d: d, now: d.Now, sleep: d.Sleep, logf: d.Logf, last: map[string]time.Time{}}
	if r.now == nil {
		r.now = time.Now
	}
	if r.sleep == nil {
		r.sleep = sleepCtx
	}
	if r.logf == nil {
		r.logf = log.Printf
	}
	return r
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// sourceRef is one lookup source of an importer.
type sourceRef struct {
	source plugin.Source
	info   plugin.SourceInfo
}

// importerRef is a resolved importer of an installed plugin.
type importerRef struct {
	plugin   plugin.Plugin
	manifest plugin.Manifest
	info     plugin.ImporterInfo
	// source and srcInfo are the primary ResolveVia source; source is nil when
	// the importer resolves through none (or the plugin does not provide it).
	source   plugin.Source
	srcInfo  plugin.SourceInfo
	fallback []sourceRef
	// idle is the run's idle cutoff and loc the import owner's time zone
	// (Handler reads both once per run).
	idle idleRule
	loc  *time.Location
	// achievements is the importer's achievement capability with the source
	// that paces it, nil when it has none.
	achievements plugin.AchievementImporter
	achSource    plugin.SourceInfo
}

// resolve finds the importer of an installed plugin (enabled or not).
func (r *Runner) resolve(pluginID, importerID string) (*importerRef, bool) {
	m, ok := r.d.Registry.Manifest(pluginID)
	if !ok {
		return nil, false
	}
	p, ok := r.d.Registry.Get(pluginID)
	if !ok {
		return nil, false
	}
	ref := &importerRef{plugin: p, manifest: m}
	found := false
	for _, im := range m.Importers {
		if im.ID == importerID {
			ref.info, found = im, true
			break
		}
	}
	if !found {
		return nil, false
	}
	if ref.info.ResolveVia != "" {
		for _, s := range m.Sources {
			if s.ID == ref.info.ResolveVia {
				ref.srcInfo = s
				ref.source = p.Source(s.ID)
			}
		}
	}
	for _, id := range ref.info.ResolveViaFallback {
		for _, s := range m.Sources {
			if s.ID == id {
				ref.fallback = append(ref.fallback, sourceRef{source: p.Source(s.ID), info: s})
				break
			}
		}
	}
	for _, s := range m.Sources {
		if ref.info.AchievementSource != "" && s.ID == ref.info.AchievementSource {
			ref.achievements, _ = p.Importer(importerID).(plugin.AchievementImporter)
			ref.achSource = s
		}
	}
	return ref, true
}

// sourceRefs is the primary source followed by its fallbacks.
func (ref *importerRef) sourceRefs() []sourceRef {
	out := []sourceRef{{source: ref.source, info: ref.srcInfo}}
	return append(out, ref.fallback...)
}

// sourceNames names the resolution sources for an unmatched-row reason.
func (ref *importerRef) sourceNames() string {
	var names []string
	for _, sr := range ref.sourceRefs() {
		if sr.info.Name != "" {
			names = append(names, sr.info.Name)
		}
	}
	return strings.Join(names, " or ")
}

func (ref *importerRef) kind(key string) (plugin.KindDef, bool) {
	for _, k := range ref.manifest.Kinds {
		if k.Key == key {
			return k, true
		}
	}
	return plugin.KindDef{}, false
}

// usable reports why an importer that resolves through a source cannot run:
// ErrSourceMissing (the plugin does not provide the source) or ErrNoLookup
// (the source cannot look up, unless it is a title importer's source that
// does not list the id type and is only searched). nil for a usable or
// manual-only importer.
func (ref *importerRef) usable() error {
	if ref.info.ResolveVia == "" {
		return nil
	}
	for _, sr := range ref.sourceRefs() {
		if sr.source == nil {
			return ErrSourceMissing
		}
		// a title importer's source that does not list the id type is only
		// searched
		needsLookup := !ref.info.ResolveByTitle || slices.Contains(sr.info.ExternalIDTypes, ref.info.ExternalIDType)
		if needsLookup && !sr.info.SupportsLookup {
			return ErrNoLookup
		}
	}
	return nil
}

// idLabel names the importer's external id type (its label, else the type).
func (ref *importerRef) idLabel() string {
	if ref.info.ExternalIDLabel != "" {
		return ref.info.ExternalIDLabel
	}
	return ref.info.ExternalIDType
}

// noRowsWhat is the NoRowsError subject of the plugin.
func (ref *importerRef) noRowsWhat() string {
	if len(ref.manifest.Kinds) == 1 && ref.manifest.Kinds[0].LabelPlural != "" {
		return strings.ToLower(ref.manifest.Kinds[0].LabelPlural)
	}
	return strings.ToLower(ref.manifest.Name)
}

type queryer interface {
	execer
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// stoppedImport is an import reconcile failed.
type stoppedImport struct {
	id, userID     int64
	pluginID, note string
}

// reconcile marks pending or running imports of every user that have no
// live import_run job (pending or running, matched by payload import_id) as
// failed: the queue gave up on the job (or it is gone) and nothing else will
// ever finish the import. The job's last_error becomes the import's note.
// It returns the imports it failed, by id. Callers hold opMu.
func reconcile(ctx context.Context, x queryer) ([]stoppedImport, error) {
	rows, err := x.QueryContext(ctx, `UPDATE imports SET state=?, finished_at=`+nowSQL+`,
		note = 'Stopped: ' || COALESCE((SELECT NULLIF(j.last_error, '') FROM jobs j
			WHERE j.kind = ? AND CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.import_id') END = imports.id
			ORDER BY j.id DESC LIMIT 1), 'the import job is no longer queued')
		WHERE state IN ('pending','running') AND NOT EXISTS (SELECT 1 FROM jobs j
			WHERE j.kind = ? AND j.state IN ('pending','running')
			AND CASE WHEN json_valid(j.payload_json) THEN json_extract(j.payload_json, '$.import_id') END = imports.id)
		RETURNING id, user_id, plugin_id, COALESCE(note, '')`, stateFailed, KindRun, KindRun)
	if err != nil {
		return nil, fmt.Errorf("reconcile imports: %w", err)
	}
	defer rows.Close()
	var out []stoppedImport
	for rows.Next() {
		var st stoppedImport
		if err := rows.Scan(&st.id, &st.userID, &st.pluginID, &st.note); err != nil {
			return nil, fmt.Errorf("reconcile imports: %w", err)
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reconcile imports: %w", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out, nil
}

// Reconcile fails stalled imports (see reconcile) and notifies them; Latest
// does this itself.
func (r *Runner) Reconcile(ctx context.Context) error {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	stopped, err := reconcile(ctx, r.d.DB)
	if err != nil {
		return err
	}
	r.notifyStopped(stopped)
	return nil
}

// activeCheck reconciles (every user's imports), then returns *ActiveError
// when an import of the user is still pending or running. Callers hold opMu
// and pass their transaction; they notify the reconciled imports (stopped)
// once it commits.
func (r *Runner) activeCheck(ctx context.Context, tx queryer, userID int64) (stopped []stoppedImport, err error) {
	if stopped, err = reconcile(ctx, tx); err != nil {
		return nil, err
	}
	var activeID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM imports WHERE user_id = ? AND state IN ('pending','running') ORDER BY id DESC LIMIT 1`, userID).Scan(&activeID)
	if err == nil {
		return nil, &ActiveError{ID: activeID}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("import: %w", err)
	}
	return stopped, nil
}

// notify hands a notification for the user to the hook, when one is set.
func (r *Runner) notify(userID int64, title, message string) {
	if r.d.Notify != nil {
		r.d.Notify(userID, title, message)
	}
}

// pluginName is the plugin's display name, else its id.
func (r *Runner) pluginName(id string) string {
	if m, ok := r.d.Registry.Manifest(id); ok && m.Name != "" {
		return m.Name
	}
	return id
}

// notifyFailed reports a user's import of plugin pluginID that ended failed.
func (r *Runner) notifyFailed(userID int64, pluginID, reason string) {
	r.notify(userID, "Import failed", r.pluginName(pluginID)+": "+reason)
}

// notifyStopped reports the imports reconcile failed, each to its owner,
// with their notes.
func (r *Runner) notifyStopped(stopped []stoppedImport) {
	for _, st := range stopped {
		r.notifyFailed(st.userID, st.pluginID, st.note)
	}
}

// notifyDone reports a user's finished import with its counts, unless it
// imported, updated and failed nothing.
func (r *Runner) notifyDone(ctx context.Context, userID, id int64) {
	if r.d.Notify == nil {
		return
	}
	rep, err := r.Report(context.WithoutCancel(ctx), userID, id)
	if err != nil || rep == nil {
		r.logf("import %d: notify: %v", id, err)
		return
	}
	if rep.Imported+rep.Unmatched == 0 && rep.Updated == 0 && rep.Failed == 0 {
		return // nothing changed: every row was skipped
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Imported %d", rep.Imported+rep.Unmatched)
	if rep.Updated > 0 {
		fmt.Fprintf(&b, ", updated %d", rep.Updated)
	}
	fmt.Fprintf(&b, ", skipped %d, failed %d", rep.Skipped, rep.Failed)
	r.notify(userID, "Import finished", r.pluginName(rep.PluginID)+": "+b.String())
}

// SubmitFailed reports a user's scheduled account import that could not
// start (the account is unknown, the source is down) to that user. An
// account with nothing to import (ErrNoRows), a round skipped because
// another import is active and a failed enqueue (already notified by the
// submit) say nothing.
func (r *Runner) SubmitFailed(userID int64, pluginID string, err error) {
	var active *ActiveError
	if err == nil || errors.Is(err, ErrNoRows) || errors.Is(err, ErrEnqueue) || errors.As(err, &active) {
		return
	}
	r.notifyFailed(userID, pluginID, err.Error())
}

// Resume puts the user's latest import back to pending when it is failed or
// cancelled and still has pending rows, and enqueues a new job for it. It
// returns *ActiveError while another import of the user is active and
// ErrNothingToResume when there is nothing to continue (also for an import
// of an older version).
func (r *Runner) Resume(ctx context.Context, userID int64) (int64, error) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	tx, err := r.d.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("resume import: %w", err)
	}
	defer tx.Rollback()
	stopped, err := r.activeCheck(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	var id int64
	var state, pluginID, importerID string
	var pending int
	err = tx.QueryRowContext(ctx, `SELECT i.id, i.state, i.plugin_id, i.importer_id,
		(SELECT COUNT(*) FROM import_rows r WHERE r.import_id = i.id AND r.outcome = ?)
		FROM imports i WHERE i.user_id = ? ORDER BY i.id DESC LIMIT 1`, outcomePending, userID).Scan(&id, &state, &pluginID, &importerID, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNothingToResume
	}
	if err != nil {
		return 0, fmt.Errorf("resume import: %w", err)
	}
	if (state != stateFailed && state != stateCancelled) || pending == 0 || importerID == "" {
		return 0, ErrNothingToResume // rolled back: a later reconcile notifies
	}
	if _, err := tx.ExecContext(ctx, `UPDATE imports SET state=?, finished_at=NULL, note='' WHERE id=? AND user_id=?`, statePending, id, userID); err != nil {
		return 0, fmt.Errorf("resume import: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("resume import: %w", err)
	}
	r.notifyStopped(stopped)
	if err := r.d.Queue.Enqueue(ctx, KindRun, Payload{UserID: userID, ImportID: id, PluginID: pluginID}); err != nil {
		note := "Stopped: could not queue the job: " + err.Error()
		if _, uerr := r.d.DB.ExecContext(context.WithoutCancel(ctx),
			`UPDATE imports SET state=?, finished_at=`+nowSQL+`, note=? WHERE id=? AND user_id=?`, stateFailed, note, id, userID); uerr != nil {
			r.logf("import %d: mark failed: %v", id, uerr)
		}
		r.notifyFailed(userID, pluginID, note)
		return 0, fmt.Errorf("resume import: enqueue: %w", err)
	}
	return id, nil
}

// setNote sets (or with "" clears) the status line of a user's running
// import.
func (r *Runner) setNote(ctx context.Context, userID, id int64, note string) {
	if _, err := r.d.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE imports SET note=? WHERE id=? AND user_id=? AND state=?`, note, id, userID, stateRunning); err != nil {
		r.logf("import %d: set note: %v", id, err)
	}
}

// Cancel marks the user's active import cancelled; the job stops at the
// next row. It does nothing when the user has no active import.
func (r *Runner) Cancel(ctx context.Context, userID int64) error {
	_, err := r.d.DB.ExecContext(ctx, `UPDATE imports SET state=?, finished_at=`+nowSQL+`, note='' WHERE user_id=? AND state IN ('pending','running')`, stateCancelled, userID)
	if err != nil {
		return fmt.Errorf("cancel import: %w", err)
	}
	return nil
}

// fail ends a user's import of plugin pluginID that cannot run with a note
// and notifies it.
func (r *Runner) fail(ctx context.Context, userID, id int64, pluginID, note string) error {
	res, err := r.d.DB.ExecContext(context.WithoutCancel(ctx),
		`UPDATE imports SET state=?, finished_at=`+nowSQL+`, note=? WHERE id=? AND user_id=? AND state IN ('pending','running')`, stateFailed, note, id, userID)
	if err != nil {
		return fmt.Errorf("import %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		r.notifyFailed(userID, pluginID, note)
	}
	return nil
}

// importOwner returns the user an import belongs to (the imports row is the
// source of truth for a job's user), or sql.ErrNoRows when it is gone.
func (r *Runner) importOwner(ctx context.Context, importID int64) (int64, error) {
	var owner int64
	if err := r.d.DB.QueryRowContext(ctx, `SELECT user_id FROM imports WHERE id=?`, importID).Scan(&owner); err != nil {
		return 0, err
	}
	return owner, nil
}

// importJob is one run of an import: its owner and the owner's library.
type importJob struct {
	userID, importID int64
	lib              *library.Library
	mode             string
	account          string // what was imported: an account import's account, else the file name
}

// Handler is the import_run job handler. It processes the pending rows of
// the import in order, recording each outcome at once, so a re-run (after a
// crash, shutdown, ErrRetryLater or a pause) continues with the unfinished
// rows. On context cancellation it returns the context's error; when the
// source stays unavailable it returns an error wrapping jobs.ErrRetryLater;
// when its plugin is disabled while it runs it pauses with jobs.ErrPaused
// (before the next row; an import whose last row is done finishes instead).
// An import of an older version, or of an importer that is no longer
// installed, is failed with a note. The import's owner (its imports row) must
// be the payload's user, else the job fails permanently; rows are saved into
// the owner's library.
func (r *Runner) Handler() jobs.Handler {
	return func(ctx context.Context, raw json.RawMessage) error {
		var p Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("import: bad payload: %w: %w", err, jobs.ErrPermanent)
		}
		if p.UserID <= 0 {
			return fmt.Errorf("import %d: job without user: %w", p.ImportID, jobs.ErrPermanent)
		}
		ref, job, err := r.begin(ctx, p)
		if err != nil || ref == nil {
			return err
		}
		r.loadIdle(ctx, job.userID, ref)
		if err := r.processRows(ctx, ref, job); errors.Is(err, errStopped) {
			return nil // cancelled
		} else if err != nil {
			return err
		}
		return r.complete(ctx, job)
	}
}

// begin checks the payload's import and marks it running. ref is nil when
// there is nothing to run: the import is gone or finished already, or it was
// failed here because its importer can no longer run.
func (r *Runner) begin(ctx context.Context, p Payload) (*importerRef, importJob, error) {
	job := importJob{userID: p.UserID, importID: p.ImportID}
	owner, err := r.importOwner(ctx, p.ImportID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, job, nil // deleted
	}
	if err != nil {
		return nil, job, fmt.Errorf("import %d: %w", p.ImportID, err)
	}
	if owner != p.UserID {
		return nil, job, fmt.Errorf("import %d: job of user %d for an import of user %d: %w", p.ImportID, p.UserID, owner, jobs.ErrPermanent)
	}
	var state, pluginID, importerID string
	err = r.d.DB.QueryRowContext(ctx, `SELECT state, plugin_id, importer_id, mode, filename FROM imports WHERE id=? AND user_id=?`, p.ImportID, job.userID).
		Scan(&state, &pluginID, &importerID, &job.mode, &job.account)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, job, nil // deleted
	}
	if err != nil {
		return nil, job, fmt.Errorf("import %d: %w", p.ImportID, err)
	}
	if state == stateDone || state == stateFailed || state == stateCancelled {
		return nil, job, nil // already finished
	}
	ref, problem := r.runnable(pluginID, importerID)
	if problem != "" {
		return nil, job, r.fail(ctx, job.userID, p.ImportID, pluginID, problem)
	}
	if _, err := r.d.DB.ExecContext(ctx, `UPDATE imports SET state=?, note='' WHERE id=? AND user_id=? AND state=?`, stateRunning, p.ImportID, job.userID, statePending); err != nil {
		return nil, job, fmt.Errorf("import %d: %w", p.ImportID, err)
	}
	job.lib = r.d.Library.For(job.userID)
	return ref, job, nil
}

// runnable returns the importer of a stored import, or the note of an import
// that cannot run any more.
func (r *Runner) runnable(pluginID, importerID string) (ref *importerRef, problem string) {
	if importerID == "" {
		return nil, legacyNote
	}
	ref, ok := r.resolve(pluginID, importerID)
	if !ok {
		return nil, "Stopped: the importer is no longer installed"
	}
	switch err := ref.usable(); {
	case errors.Is(err, ErrSourceMissing):
		return nil, "Stopped: the importer's source is no longer provided by its plugin"
	case err != nil:
		return nil, "Stopped: the importer's source cannot look up external ids"
	}
	return ref, ""
}

// processRows processes the import's pending rows in order until none is
// left. It returns errStopped when the import was cancelled meanwhile.
func (r *Runner) processRows(ctx context.Context, ref *importerRef, job importJob) error {
	pluginID := ref.manifest.ID
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("import %d: %w", job.importID, err)
		}
		if state, err := r.state(ctx, job.userID, job.importID); err != nil {
			return err
		} else if state != stateRunning {
			return errStopped
		}
		row, ok, err := r.nextPending(ctx, job.importID)
		if err != nil {
			return err
		}
		if !ok {
			return nil // no rows left: finish even when the plugin is off
		}
		// Switched off mid-run with rows left: stop before the next row.
		// The queue keeps the job pending (its plugin gate holds it while
		// the plugin is off) and the import stays running, so enabling
		// the plugin resumes it with the unfinished rows.
		if !r.d.Registry.For(job.userID).IsEnabled(pluginID) {
			return fmt.Errorf("import %d: plugin %q is disabled, paused: %w", job.importID, pluginID, jobs.ErrPaused)
		}
		if err := r.process(ctx, ref, job, row); err != nil {
			return err
		}
	}
}

// complete marks the import done and notifies its owner, unless it was
// cancelled meanwhile. It is written even when shutdown has begun.
func (r *Runner) complete(ctx context.Context, job importJob) error {
	res, err := r.d.DB.ExecContext(context.WithoutCancel(ctx),
		`UPDATE imports SET state=?, finished_at=`+nowSQL+`, note='' WHERE id=? AND user_id=? AND state IN ('pending','running')`, stateDone, job.importID, job.userID)
	if err != nil {
		return fmt.Errorf("import %d: %w", job.importID, err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		r.notifyDone(ctx, job.userID, job.importID)
	}
	return nil
}

// state is the state of a user's import ("" when it is gone).
func (r *Runner) state(ctx context.Context, userID, id int64) (string, error) {
	var s string
	err := r.d.DB.QueryRowContext(ctx, `SELECT state FROM imports WHERE id=? AND user_id=?`, id, userID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("import %d: %w", id, err)
	}
	return s, nil
}

type pendingRow struct {
	seq  int
	data string
}

func (r *Runner) nextPending(ctx context.Context, id int64) (pendingRow, bool, error) {
	var p pendingRow
	err := r.d.DB.QueryRowContext(ctx, `SELECT seq, data FROM import_rows WHERE import_id=? AND outcome=? ORDER BY seq LIMIT 1`,
		id, outcomePending).Scan(&p.seq, &p.data)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, fmt.Errorf("import %d: %w", id, err)
	}
	return p, true, nil
}

func (r *Runner) record(ctx context.Context, importID int64, seq int, outcome string, itemID int64, msg string) error {
	var iid any
	if itemID != 0 {
		iid = itemID
	}
	_, err := r.d.DB.ExecContext(context.WithoutCancel(ctx),
		`UPDATE import_rows SET outcome=?, item_id=?, message=? WHERE import_id=? AND seq=?`, outcome, iid, msg, importID, seq)
	if err != nil {
		return fmt.Errorf("import %d: record row %d: %w", importID, seq, err)
	}
	return nil
}

// pace blocks until the next request to the source may be sent. The first
// request to a source does not wait.
func (r *Runner) pace(ctx context.Context, ref *importerRef, si plugin.SourceInfo) error {
	key := ref.manifest.ID + "/" + si.ID
	interval := time.Minute / time.Duration(max(si.RequestsPerMinute, 1))
	r.mu.Lock()
	last := r.last[key]
	r.mu.Unlock()
	if !last.IsZero() {
		if wait := interval - r.now().Sub(last); wait > 0 {
			if err := r.sleep(ctx, wait); err != nil {
				return err
			}
		}
	}
	r.mu.Lock()
	r.last[key] = r.now()
	r.mu.Unlock()
	return nil
}

// rowCtx is one row being processed.
type rowCtx struct {
	ref *importerRef
	// lib is the import owner's library (userID); every row is saved there.
	lib      *library.Library
	userID   int64
	importID int64
	seq      int
	mode     string // how an existing entry is treated (Mode*)
	entry    plugin.ParsedEntry
	kind     plugin.KindDef
	idType   string
	value    string
	// generatedTitle: the title is Submit's "<id label> #<id>", not the file's
	generatedTitle bool
	idle           idleState
	ach            achState
}

func (rc *rowCtx) pluginID() string { return rc.ref.manifest.ID }

// process handles one row. It returns an error only when the job must stop:
// context cancellation, the source staying unavailable, or a database failure.
func (r *Runner) process(ctx context.Context, ref *importerRef, job importJob, pr pendingRow) error {
	importID := job.importID
	rc := &rowCtx{ref: ref, lib: job.lib, userID: job.userID, importID: importID, seq: pr.seq, idType: ref.info.ExternalIDType, mode: normalizeMode(job.mode)}
	var se storedEntry
	if err := json.Unmarshal([]byte(pr.data), &se); err != nil {
		return r.record(ctx, importID, pr.seq, outcomeFailed, 0, "stored row is unreadable: "+err.Error())
	}
	rc.entry, rc.generatedTitle = se.ParsedEntry, se.GeneratedTitle
	kind, ok := ref.kind(rc.entry.Kind)
	if !ok {
		return r.record(ctx, importID, pr.seq, outcomeSkipped, 0, fmt.Sprintf("unknown kind %q", plugin.SingleLine(rc.entry.Kind, 40)))
	}
	rc.kind = kind
	r.applyIdle(rc)
	if err := r.fetchAchievements(ctx, rc, job.account); err != nil {
		return err
	}
	if rc.idType != "" {
		rc.value = plugin.SingleLine(rc.entry.ExternalIDs[rc.idType], maxTitleRunes)
	}
	if saved, err := rc.savedItem(ctx); err != nil {
		return err
	} else if saved != nil {
		return r.handleSaved(ctx, rc, saved)
	}
	if ref.info.ResolveByTitle && !rc.lookupable() {
		if ref.source == nil {
			return r.saveUnmatched(context.WithoutCancel(ctx), rc, "saved as a manual entry")
		}
		return r.resolveTitle(ctx, rc)
	}
	if rc.value == "" { // no declared id: a manual-only row, or an older stored row
		if ref.info.ManualRows && rc.entry.Title != "" {
			return r.saveManualRow(context.WithoutCancel(ctx), rc, "saved as a manual entry (no "+ref.idLabel()+")")
		}
		return r.record(ctx, importID, pr.seq, outcomeSkipped, 0, noIDMessage(ref))
	}
	if ref.source == nil {
		return r.saveUnmatched(context.WithoutCancel(ctx), rc, "saved as a manual entry")
	}

	data, answer, stop := r.lookup(ctx, rc)
	if stop != nil {
		return stop
	}
	if answer != nil && !isMiss(answer) {
		return r.record(ctx, importID, pr.seq, outcomeFailed, 0, answer.Error())
	}
	// The lookup is paid for: save and record even when shutdown has begun.
	dctx := context.WithoutCancel(ctx)
	r.setNote(dctx, rc.userID, importID, "")
	if data == nil {
		return r.saveUnmatched(dctx, rc, missReason(answer, ref.sourceNames()))
	}
	return r.saveFound(dctx, rc, *data)
}

// savedItem returns the owner's stored item with any of the row's external
// ids (tried in the order of their types), or nil.
func (rc *rowCtx) savedItem(ctx context.Context) (*library.Item, error) {
	for _, typ := range slices.Sorted(maps.Keys(rc.entry.ExternalIDs)) {
		value := plugin.SingleLine(rc.entry.ExternalIDs[typ], maxTitleRunes)
		if value == "" {
			continue
		}
		saved, err := rc.lib.ItemByExternalID(ctx, rc.pluginID(), rc.kind.Key, typ, value)
		if err != nil {
			return nil, fmt.Errorf("import %d: %w", rc.importID, err)
		}
		if saved != nil {
			return saved, nil
		}
	}
	return nil, nil
}

// lookup asks the importer's sources in turn for the row's external id until
// one knows it. data is nil when none does; answer is then the error that
// ended the lookup: the last source's miss (see isMiss), or an error that
// fails the row. stop is set when the job must stop (see ask).
func (r *Runner) lookup(ctx context.Context, rc *rowCtx) (data *plugin.ItemData, answer, stop error) {
	for _, sr := range rc.ref.sourceRefs() {
		if rc.ref.info.ResolveByTitle && !listsIDType(sr.info, rc.idType) {
			continue // a title importer's fallback that is only searched
		}
		answer, stop = r.ask(ctx, rc, sr, rc.idType+" "+rc.value, func() error {
			d, err := sr.source.Lookup(ctx, rc.kind.Key, rc.idType, rc.value)
			if err == nil {
				data = &d
			}
			return err
		})
		if stop != nil || answer == nil || !isMiss(answer) {
			return data, answer, stop
		}
	}
	return nil, answer, nil
}

// lookupable reports whether the row has an id the primary source can look
// up.
func (rc *rowCtx) lookupable() bool {
	return rc.value != "" && listsIDType(rc.ref.srcInfo, rc.idType)
}

// listsIDType reports whether the source can look up ids of the type.
func listsIDType(si plugin.SourceInfo, idType string) bool {
	return idType != "" && si.SupportsLookup && slices.Contains(si.ExternalIDTypes, idType)
}

// isMiss reports a source's answer that keeps the row as an unmatched manual
// item: the source does not know it, or its credential is not configured.
func isMiss(err error) bool {
	return errors.Is(err, plugin.ErrNotFound) || errors.Is(err, plugin.ErrNotConfigured)
}

// missReason is the unmatched reason for the last miss of the named sources.
func missReason(miss error, names string) string {
	if errors.Is(miss, plugin.ErrNotConfigured) {
		return "not configured: " + names
	}
	return "not found on " + names
}

// ask sends one request (call) to a source, paced by its requests per
// minute, and retries it while the source is rate limiting or unavailable.
// answer is the source's final error, nil on success; stop is set when the
// job must stop (cancelled, shutting down, or the source still not answering
// after maxRetries: then ErrRetryLater). what names the request in that error.
func (r *Runner) ask(ctx context.Context, rc *rowCtx, sr sourceRef, what string, call func() error) (answer, stop error) {
	name := sr.info.Name
	for attempt := 0; ; attempt++ {
		if attempt > 0 { // a Cancel during the wait must stop the retries
			if state, err := r.state(ctx, rc.userID, rc.importID); err != nil {
				return nil, err
			} else if state != stateRunning {
				return nil, errStopped
			}
		}
		if err := r.pace(ctx, rc.ref, sr.info); err != nil {
			return nil, fmt.Errorf("import %d: %w", rc.importID, err)
		}
		err := call()
		if err == nil {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("import %d: %w", rc.importID, ctx.Err())
		}
		if errors.Is(err, plugin.ErrBadResponse) || isMiss(err) { // a retry would get the same answer
			return err, nil
		}
		if !errors.Is(err, plugin.ErrRateLimited) && !errors.Is(err, plugin.ErrUnavailable) {
			return err, nil
		}
		if attempt >= maxRetries {
			r.setNote(ctx, rc.userID, rc.importID, name+" is not answering, the import will be retried later")
			return nil, fmt.Errorf("import %d: %s: %s is not answering: %w: %w", rc.importID, what, name, jobs.ErrRetryLater, err)
		}
		r.setNote(ctx, rc.userID, rc.importID, fmt.Sprintf("Waiting for %s (retry %d/%d)", name, attempt+1, maxRetries))
		if err := r.sleep(ctx, rateLimitWait); err != nil {
			return nil, fmt.Errorf("import %d: %w", rc.importID, err)
		}
	}
}

// resolveTitle resolves a row without a lookup-able id by an exact title and
// year search on the primary source: exactly one candidate of that source
// and the row's kind whose normalised title and year equal the row's is fetched and saved (or,
// when its item is already stored, handled as an existing entry). A row
// without a year or a title of its own is not searched; no match, several matches or a missing
// credential keep the row as an unmatched manual item.
func (r *Runner) resolveTitle(ctx context.Context, rc *rowCtx) error {
	dctx := context.WithoutCancel(ctx)
	year, ok := rowYear(rc.entry)
	switch {
	case rc.entry.Title == "" || rc.generatedTitle:
		return r.saveUnmatched(dctx, rc, joinNotes("no title in the row, not searched", titleUnmatchedNote(rc)))
	case !ok:
		return r.saveUnmatched(dctx, rc, joinNotes("no year in the row, not searched", titleUnmatchedNote(rc)))
	}
	sr := sourceRef{source: rc.ref.source, info: rc.ref.srcInfo}
	var cands []plugin.ItemSummary
	answer, stop := r.ask(ctx, rc, sr, "title search", func() error {
		c, err := sr.source.Search(ctx, rc.kind.Key, rc.entry.Title)
		cands = c
		return err
	})
	if stop != nil {
		return stop
	}
	r.setNote(dctx, rc.userID, rc.importID, "")
	if answer != nil {
		return r.titleMissed(dctx, rc, answer, sr.info.Name)
	}
	match, ok := matchTitle(cands, sr.info.ID, rc.kind.Key, rc.entry.Title, year)
	if !ok {
		return r.saveUnmatched(dctx, rc, joinNotes("no unique match on "+sr.info.Name, titleUnmatchedNote(rc)))
	}
	source := match.Source
	if source == "" {
		source = sr.info.ID
	}
	saved, err := rc.lib.ItemBySource(dctx, rc.pluginID(), rc.kind.Key, source, match.ID)
	if err != nil {
		return fmt.Errorf("import %d: %w", rc.importID, err)
	}
	if saved != nil {
		return r.handleSaved(dctx, rc, saved)
	}
	var data plugin.ItemData
	answer, stop = r.ask(ctx, rc, sr, "details "+match.ID, func() error {
		d, err := sr.source.Details(ctx, rc.kind.Key, match.ID)
		if err == nil {
			data = d
		}
		return err
	})
	if stop != nil {
		return stop
	}
	r.setNote(dctx, rc.userID, rc.importID, "")
	if answer != nil {
		return r.titleMissed(dctx, rc, answer, sr.info.Name)
	}
	return r.saveFound(dctx, rc, data)
}

// titleMissed records a title row whose search or details request ended
// without data: a miss keeps it as an unmatched manual item, any other
// answer fails the row.
func (r *Runner) titleMissed(ctx context.Context, rc *rowCtx, answer error, name string) error {
	if !isMiss(answer) {
		return r.record(ctx, rc.importID, rc.seq, outcomeFailed, 0, answer.Error())
	}
	return r.saveUnmatched(ctx, rc, joinNotes(missReason(answer, name), titleUnmatchedNote(rc)))
}

// saveFound saves a row the source resolved to data: the row's external ids
// and fields fill what the source left out, and an item that turns out to be
// stored already is handled as an existing entry.
func (r *Runner) saveFound(dctx context.Context, rc *rowCtx, data plugin.ItemData) error {
	kind := rc.kind
	if data.Kind == "" {
		data.Kind = kind.Key
	}
	if data.ExternalIDs == nil {
		data.ExternalIDs = map[string]string{}
	}
	for typ, value := range rc.entry.ExternalIDs {
		if data.ExternalIDs[typ] == "" {
			data.ExternalIDs[typ] = value
		}
	}
	if rc.value != "" && data.ExternalIDs[rc.idType] == "" {
		data.ExternalIDs[rc.idType] = rc.value
	}
	if len(rc.entry.Fields) > 0 {
		if data.Fields == nil {
			data.Fields = map[string]plugin.FieldValue{}
		}
		for key, value := range rc.entry.Fields {
			if _, ok := data.Fields[key]; !ok {
				data.Fields[key] = value
			}
		}
	}
	entry, notes := rc.build(&library.Item{ProgressKeys: kind.Progress.Defaults, Fields: data.Fields})
	id, err := rc.lib.AddToList(dctx, rc.pluginID(), kind.Key, data, entry)
	var exists *library.AlreadySavedError
	switch {
	case errors.As(err, &exists):
		saved, ferr := rc.lib.Item(dctx, exists.ExistingID)
		if ferr != nil {
			return fmt.Errorf("import %d: %w", rc.importID, ferr)
		}
		if saved == nil {
			return r.record(dctx, rc.importID, rc.seq, outcomeSkipped, 0, "already in your list")
		}
		return r.handleSaved(dctx, rc, saved)
	case errors.Is(err, library.ErrAlreadySaved):
		return r.record(dctx, rc.importID, rc.seq, outcomeSkipped, 0, "already in your list")
	case err != nil:
		return r.record(dctx, rc.importID, rc.seq, outcomeFailed, 0, err.Error())
	}
	return r.finishSaved(dctx, rc, id, outcomeImported, joinNotes(notes...))
}

// noIDMessage is the reason of a row without the importer's external id.
func noIDMessage(ref *importerRef) string {
	if label := ref.idLabel(); label != "" {
		return "no " + label + " id in the row, it cannot be matched"
	}
	return "no external id in the row, it cannot be matched"
}

// syncJob enqueues the sync job of an item the row's import saved for its
// owner; it returns a note when that failed.
func (r *Runner) syncJob(ctx context.Context, rc *rowCtx, itemID int64) string {
	mk := r.d.SyncJobs[rc.pluginID()]
	if mk == nil {
		return ""
	}
	kind, payload := mk(rc.userID, itemID)
	if err := r.d.Queue.Enqueue(ctx, kind, payload); err != nil {
		return "sync not queued: " + err.Error()
	}
	return ""
}

// handleSaved deals with a row whose item is already stored. With an import
// mode other than skip, an existing entry is updated from the row (only when
// the row is newer for ModeNewer); otherwise a stored entry is skipped. When
// the item has no entry (removed, or never created) the entry is created from
// the row. Either way an item whose sync never started (state pending, e.g. a
// crash before its job was enqueued) gets a sync job.
func (r *Runner) handleSaved(ctx context.Context, rc *rowCtx, saved *library.Item) error {
	dctx := context.WithoutCancel(ctx)
	le, err := rc.lib.Entry(dctx, saved.ID)
	if err != nil {
		return fmt.Errorf("import %d: %w", rc.importID, err)
	}
	syncNote := ""
	if saved.SyncState == "pending" {
		syncNote = r.syncJob(dctx, rc, saved.ID)
	}
	if le != nil {
		return r.updateSaved(dctx, rc, saved, le, joinNotes(syncNote, r.saveAchievements(dctx, rc, saved.ID)))
	}
	entry, notes := rc.build(saved)
	entry.ItemID = saved.ID
	err = rc.lib.CreateEntry(dctx, entry)
	switch {
	case errors.Is(err, library.ErrEntryExists):
		return r.record(dctx, rc.importID, rc.seq, outcomeSkipped, saved.ID, joinNotes("already in your list", syncNote))
	case err != nil:
		return r.record(dctx, rc.importID, rc.seq, outcomeFailed, saved.ID, err.Error())
	}
	label := strings.ToLower(rc.kind.Label)
	return r.record(dctx, rc.importID, rc.seq, outcomeImported, saved.ID,
		joinNotes(append([]string{"added to your list (" + label + " was already saved)"}, append(notes, syncNote, r.saveNewAchievements(dctx, rc, saved.ID))...)...))
}

// updateSaved updates the item's existing entry le from the row as the import
// mode allows; an entry left as it is records the row skipped.
func (r *Runner) updateSaved(ctx context.Context, rc *rowCtx, saved *library.Item, le *library.Entry, syncNote string) error {
	complete, err := r.completesEntry(ctx, rc, saved.ID, le)
	if err != nil {
		return err
	}
	apply := func(e library.Entry, newerThan *time.Time, note string) (done bool, err error) {
		updated, uerr := rc.lib.ApplyImport(ctx, saved.ID, e, newerThan)
		switch {
		case uerr != nil:
			return true, r.record(ctx, rc.importID, rc.seq, outcomeFailed, saved.ID, uerr.Error())
		case updated:
			if complete {
				if err := rc.lib.SetAchievementsCompleted(ctx, saved.ID, len(rc.ach.list)); err != nil {
					return true, fmt.Errorf("import %d: %w", rc.importID, err)
				}
			}
			return true, r.record(ctx, rc.importID, rc.seq, outcomeUpdated, saved.ID, joinNotes(note, syncNote))
		}
		return false, nil
	}
	// a "newer" row without a source timestamp cannot prove it is newer
	if rc.mode == ModeAlways || (rc.mode == ModeNewer && rc.entry.UpdatedAt != nil) {
		newerThan := rc.entry.UpdatedAt
		if rc.mode == ModeAlways {
			newerThan = nil
		}
		status := rc.idleStatus(le.Status)
		note := "updated from the source"
		if inactive := inactiveProgress(saved.ProgressKeys, rc.entry.Progress); len(inactive) > 0 {
			note += "; progress not active: " + strings.Join(inactive, ", ")
		}
		if status == library.Paused && le.Status != library.Paused {
			note = joinNotes(note, rc.idleNote())
		}
		upd := library.Entry{Status: status, Rating: rc.entry.Rating, Progress: rc.entry.Progress}
		if complete {
			upd.Status, upd.FinishedOn = library.Completed, rc.lastUnlockDay()
			note = "updated from the source; " + rc.completeNote()
		}
		if done, err := apply(upd, newerThan, note); done {
			return err
		}
	}
	// having every achievement completes the entry also without a newer row
	if complete {
		if done, err := apply(library.Entry{Status: library.Completed, FinishedOn: rc.lastUnlockDay()}, nil, rc.completeNote()); done {
			return err
		}
	}
	// the idle pause of an Active entry needs no newer row: only the
	// status changes, and only when the entry's own last change is past
	// the cutoff too (a status set by hand since then stays)
	if rc.mode != ModeSkip && rc.idle.paused && le.Status == library.Active && rc.ref.idle.idleSince(le.UpdatedAt, r.now()) {
		if done, err := apply(library.Entry{Status: library.Paused}, nil, rc.idleNote()); done {
			return err
		}
	}
	return r.record(ctx, rc.importID, rc.seq, outcomeSkipped, saved.ID, joinNotes("already in your list", syncNote))
}

// build is buildEntry for the row, with the note of an idle pause.
func (rc *rowCtx) build(item *library.Item) (library.Entry, []string) {
	entry, notes := buildEntry(rc.kind, item, rc.entry)
	if rc.allUnlocked() {
		entry.Status = library.Completed
		if day := rc.lastUnlockDay(); entry.FinishedOn == nil && day != nil && (entry.StartedOn == nil || !day.Before(*entry.StartedOn)) {
			entry.FinishedOn = day
		}
		return entry, append(notes, rc.completeNote())
	}
	if n := rc.idleNote(); n != "" {
		notes = append(notes, n)
	}
	return entry, notes
}

// inactiveProgress lists the row's progress keys the entry does not track.
func inactiveProgress(active []string, row map[string]float64) []string {
	var out []string
	for key := range row {
		found := false
		for _, k := range active {
			if k == key {
				found = true
				break
			}
		}
		if !found {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, "; ")
}

// saveUnmatched keeps a row the source does not know as a manual item.
func (r *Runner) saveUnmatched(ctx context.Context, rc *rowCtx, reason string) error {
	return r.saveManual(ctx, rc, reason, outcomeUnmatched)
}

// saveManualRow keeps a row that has no source id as a normal imported
// manual item.
func (r *Runner) saveManualRow(ctx context.Context, rc *rowCtx, reason string) error {
	return r.saveManual(ctx, rc, reason, outcomeImported)
}

// saveManual stores a manual item with the row's title, all external ids and
// the row fields (which also supply progress totals), then records the row.
func (r *Runner) saveManual(ctx context.Context, rc *rowCtx, reason, outcome string) error {
	title := rc.entry.Title
	if title == "" && rc.value != "" {
		title = rc.ref.idLabel() + " #" + rc.value
	}
	if title == "" {
		return r.record(ctx, rc.importID, rc.seq, outcomeSkipped, 0, "row has no title")
	}
	manualID, err := ids.NewManualID()
	if err != nil {
		return r.record(ctx, rc.importID, rc.seq, outcomeFailed, 0, err.Error())
	}
	lang := rc.ref.info.FallbackTitleLang
	if lang == "" && len(rc.kind.TitleLanguages) > 0 {
		lang = rc.kind.TitleLanguages[0]
	}
	d := plugin.ItemData{
		ItemSummary: plugin.ItemSummary{Source: manualSource, ID: manualID, Kind: rc.kind.Key,
			Titles: []plugin.Title{{Lang: lang, Text: title}}},
	}
	if len(rc.entry.ExternalIDs) > 0 {
		d.ExternalIDs = make(map[string]string, len(rc.entry.ExternalIDs))
		for k, v := range rc.entry.ExternalIDs {
			d.ExternalIDs[k] = v
		}
	}
	if len(rc.entry.Fields) > 0 {
		d.Fields = make(map[string]plugin.FieldValue, len(rc.entry.Fields))
		for k, v := range rc.entry.Fields {
			d.Fields[k] = v
		}
	}
	if u := plugin.HTTPSURL(rc.entry.CoverURL); u != "" {
		d.CoverURL = u
	}
	entry, notes := rc.build(&library.Item{ProgressKeys: rc.kind.Progress.Defaults, Fields: d.Fields})
	id, err := rc.lib.AddToList(ctx, rc.pluginID(), rc.kind.Key, d, entry, library.WithSyncState("pending"))
	switch {
	case errors.Is(err, library.ErrAlreadySaved):
		return r.record(ctx, rc.importID, rc.seq, outcomeSkipped, 0, "already in your list")
	case err != nil:
		return r.record(ctx, rc.importID, rc.seq, outcomeFailed, 0, err.Error())
	}
	return r.finishSaved(ctx, rc, id, outcome, joinNotes(append([]string{reason}, notes...)...))
}

// finishSaved enqueues the sync job (cover, credits) for a saved item and
// records the row.
func (r *Runner) finishSaved(ctx context.Context, rc *rowCtx, itemID int64, outcome, msg string) error {
	return r.record(ctx, rc.importID, rc.seq, outcome, itemID, joinNotes(msg, r.saveNewAchievements(ctx, rc, itemID), r.syncJob(ctx, rc, itemID)))
}
