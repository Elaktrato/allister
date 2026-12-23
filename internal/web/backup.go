package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/backup"
)

// maxBackupBody caps a backup restore upload (512 MiB).
const maxBackupBody = 512 << 20

// backupPage is the data of the backup page. Report is set only in the
// response to a restore.
type backupPage struct {
	Error      string
	CanRestore bool
	// CanReplace offers the replace restore (a safety backup can be written).
	CanReplace bool
	// Confirm is the token of an uploaded backup waiting for the replace
	// confirmation; Notice is shown above a restore summary.
	Confirm string
	Notice  string
	Report  *backup.Report
	Lists   []backupList
	// Auto is the automatic backup section; overlay (a refused form) shows
	// the posted values in it.
	Auto    autoBackupView
	Cleanup cleanupView
	overlay func(*autoBackupView)
}

// backupList is one capped row list of a restore report.
type backupList struct {
	Heading, Note string
	Count, More   int
	Rows          []backupLine
}

// backupLine is one listed backup item; every text comes from the uploaded
// file (cleaned by package backup) and is escaped by the template.
type backupLine struct {
	Title, Identity, Message string
}

func backupLines(rows []backup.Row) []backupLine {
	out := make([]backupLine, 0, len(rows))
	for _, r := range rows {
		l := backupLine{Title: r.Title, Message: r.Reason}
		if l.Title == "" {
			l.Title = fmt.Sprintf("Item %d", r.Index)
		}
		if r.PluginID != "" || r.SourceID != "" {
			l.Identity = fmt.Sprintf("%s / %s / %s %s", r.PluginID, r.Kind, r.Source, r.SourceID)
		}
		out = append(out, l)
	}
	return out
}

func (s *server) backupPage(ctx context.Context, p backupPage) backupPage {
	if err := s.fillAuto(ctx, &p); err != nil {
		log.Printf("backup page: %v", err)
		if p.Error == "" {
			p.Error = "The automatic backup settings could not be read (see the log)."
		}
	}
	if err := s.fillCleanup(ctx, &p); err != nil {
		log.Printf("backup page: %v", err)
	}
	p.CanRestore = s.deps.DataDir != "" && s.deps.Library != nil
	p.CanReplace = p.CanRestore && s.canReplace(ctx)
	if rep := p.Report; rep != nil {
		add := func(l backupList) {
			if len(l.Rows) > 0 {
				p.Lists = append(p.Lists, l)
			}
		}
		add(backupList{Heading: "Failed", Count: rep.Failed, More: rep.MoreFailed, Rows: backupLines(rep.FailedRows),
			Note: "These items were not restored because their data is not valid."})
		add(backupList{Heading: "Unknown plugin", Count: rep.UnknownPlugin, More: rep.MoreUnknown, Rows: backupLines(rep.UnknownRows),
			Note: "These items belong to plugins that are not installed and were not restored."})
		add(backupList{Heading: "Restored with notes", Count: len(rep.Notes) + rep.MoreNotes, More: rep.MoreNotes, Rows: backupLines(rep.Notes)})
		add(backupList{Heading: "Skipped", Count: rep.Skipped, More: rep.MoreSkipped, Rows: backupLines(rep.SkippedRows),
			Note: "These items already exist and were left unchanged."})
	}
	return p
}

func (s *server) getBackup(w http.ResponseWriter, r *http.Request) {
	var p backupPage
	if tok := r.URL.Query().Get("done"); tok != "" {
		if fl, ok := s.flashes.take(s.now(), requestUser(r.Context()), tok); ok {
			p.Notice, p.Error = fl.notice, fl.err
		}
	}
	s.render(w, r, "backup", s.backupPage(r.Context(), p))
}

// getBackupDownload streams the backup zip. It is read-only.
//
// Failure handling: headers and the first bytes go out while the archive is
// still being produced. When producing it fails before anything was written
// the answer is a plain 500. After bytes were sent a status can no longer be
// changed, and returning normally would let net/http end the response
// cleanly, so the browser would save the truncated zip as a finished
// download. Instead the handler panics with http.ErrAbortHandler, the
// standard way to make net/http abort the response (the connection is reset
// and the download is marked failed) without logging a stack trace. A client
// that went away needs neither.
func (s *server) getBackupDownload(w http.ResponseWriter, r *http.Request) {
	if s.deps.Library == nil {
		http.NotFound(w, r)
		return
	}
	var plugins []backup.PluginVersion
	for _, m := range s.deps.Registry.Manifests() {
		plugins = append(plugins, backup.PluginVersion{ID: m.ID, Version: m.Version})
	}
	now := s.now()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="allister-backup-`+now.UTC().Format("2006-01-02")+`.zip"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	cw := &countingWriter{w: w}
	var general backup.Settings
	if s.deps.Settings != nil {
		general.TimeZone, _ = s.setFor(r.Context()).StoredTimeZone(r.Context())
		general.ListPaging, _ = s.setFor(r.Context()).StoredListPaging(r.Context())
	}
	err := s.backupWrite(r.Context(), cw, s.libFor(r.Context()), plugins, s.deps.CoversDir, s.appearanceFor(r.Context()), general, now)
	if err == nil {
		return
	}
	log.Printf("backup download: %v", err)
	switch {
	case r.Context().Err() != nil:
		return // the client is gone
	case cw.n == 0:
		h.Del("Content-Disposition")
		http.Error(w, "The backup could not be created (see the log).", http.StatusInternalServerError)
	default:
		panic(http.ErrAbortHandler)
	}
}

// countingWriter counts the bytes written through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// postBackupRestore restores an uploaded backup (multipart field "file") by
// merging it into the library. One restore runs at a time (409 otherwise);
// the upload is capped (413) and spooled to a temp file in DATA_DIR/tmp that
// is removed on every path.
func (s *server) postBackupRestore(w http.ResponseWriter, r *http.Request) {
	if s.deps.DataDir == "" || s.deps.Library == nil {
		http.NotFound(w, r)
		return
	}
	if !s.restoreMu.TryLock() {
		s.refuseRestore(w, r, http.StatusConflict, restoreRunning)
		return
	}
	defer s.restoreMu.Unlock()
	upload, ok := s.receiveBackup(w, r)
	defer upload.remove()
	if !ok {
		return
	}
	switch upload.mode {
	case "", "merge":
		s.mergeBackup(w, r, upload.path)
	case "replace":
		s.askReplace(w, r, upload.path)
	default:
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "Please choose how to restore: add to your library or replace it.")
	}
}

// restoreRunning refuses a restore while restoreMu is held.
const restoreRunning = "A restore or an image cleanup is running. Try again when it has finished."

// refuseRestore renders the backup page with the reason a restore is refused.
func (s *server) refuseRestore(w http.ResponseWriter, r *http.Request, status int, msg string) {
	s.renderStatus(w, r, status, "backup", s.backupPage(r.Context(), backupPage{Error: msg}))
}

// backupUpload is an uploaded backup in DATA_DIR/tmp.
type backupUpload struct {
	path string // the plain archive
	mode string
	temp []string // the files to remove
}

// remove deletes the upload's temp files.
func (u *backupUpload) remove() {
	for _, path := range u.temp {
		_ = os.Remove(path)
	}
}

// receiveBackup spools the posted backup and decrypts an encrypted one; when
// ok is false the response is written. The caller removes the upload in
// both cases.
func (s *server) receiveBackup(w http.ResponseWriter, r *http.Request) (upload backupUpload, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBackupBody)
	path, fields, err := s.spoolBackup(r)
	upload.mode = fields.mode
	if path != "" {
		upload.temp = append(upload.temp, path)
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		s.refuseRestore(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("The file is larger than %d MiB.", s.maxBackupBody>>20))
		return upload, false
	case errors.Is(err, errNoBackupFile):
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "Please choose the backup file (.zip or .zip.enc) to restore.")
		return upload, false
	case err != nil && r.Context().Err() != nil:
		log.Printf("backup restore: upload aborted: %v", err)
		return upload, false
	case err != nil:
		s.internalError(w, r, err)
		return upload, false
	}
	if s.spoolHook != nil {
		s.spoolHook(path)
	}
	upload.path, err = s.decryptUpload(path, strings.TrimSpace(fields.password))
	if upload.path != "" && upload.path != path {
		upload.temp = append(upload.temp, upload.path)
	}
	switch {
	case errors.Is(err, errNeedPassword):
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "This backup is encrypted. Please enter its password.")
	case errors.Is(err, autobackup.ErrWrongPassword):
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "The password does not match this backup.")
	case errors.Is(err, autobackup.ErrDamaged):
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "The backup file is damaged.")
	case err != nil:
		s.internalError(w, r, err)
	}
	return upload, err == nil
}

// restoreOptions are the options shared by the merge and the replace restore
// of the request user.
func (s *server) restoreOptions(ctx context.Context) backup.Options {
	opts := backup.Options{
		Library: s.libFor(ctx), CoversDir: s.deps.CoversDir,
		// disabled plugins' jobs wait at the queue's gate
		Enqueue: func(ctx context.Context, itemID int64, pluginID string) { s.enqueueSync(ctx, pluginID, itemID) },
	}
	if s.deps.Settings != nil {
		opts.TimeZone = s.setFor(ctx)
		opts.ListPaging = s.setFor(ctx)
	}
	return opts
}

// mergeBackup merges the archive at path into the library and shows the
// summary.
func (s *server) mergeBackup(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path) //nolint:gosec // G304: path is the spool file this handler created in DATA_DIR/tmp
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ctx := r.Context()
	opts := s.restoreOptions(ctx)
	opts.Appearance = s.appearanceFor(ctx)
	rep, err := backup.Restore(ctx, f, fi.Size(), opts)
	// the restore may have added the user's fonts and settings: their
	// stylesheet is built again on the next request
	opts.Appearance.Invalidate()
	// the restore may have set the time zone the user's backup schedule is
	// in
	s.reschedule(ctx)
	var rej *backup.RejectError
	switch {
	case errors.As(err, &rej):
		log.Printf("backup restore: refused: %s", rej.Msg)
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, rej.Msg)
		return
	case err != nil:
		logRestore(rep, err)
		if ctx.Err() != nil {
			return // the client is gone
		}
		s.renderStatus(w, r, http.StatusInternalServerError, "backup", s.backupPage(ctx, backupPage{Report: rep,
			Error: "The restore stopped because of an internal error (see the log). The items counted as created were restored."}))
		return
	}
	logRestore(rep, nil)
	status := http.StatusOK
	if rep.Aborted != "" {
		status = http.StatusUnprocessableEntity
	}
	s.renderStatus(w, r, status, "backup", s.backupPage(ctx, backupPage{Report: rep, Error: rep.Aborted}))
}

var errNoBackupFile = errors.New("no backup file in the upload")

// maxFormField caps a non-file field of the restore upload.
const maxFormField = 1 << 10

// spooledFields are the non-file fields of a restore upload.
type spooledFields struct {
	mode     string
	password string // of an encrypted backup
}

// spoolBackup copies the multipart field "file" to a new temp file (0600) in
// DATA_DIR/tmp and returns its path and the fields "mode" and "password"
// (read before or after the file). On error it returns "" (and removes the
// partial file) unless the path is set, in which case the caller removes it.
func (s *server) spoolBackup(r *http.Request) (path string, fields spooledFields, err error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", fields, errNoBackupFile
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			if path == "" {
				return "", fields, errNoBackupFile
			}
			return path, fields, nil
		}
		if err != nil {
			return path, spooledFields{}, err
		}
		if part.FormName() != "file" || part.FileName() == "" || path != "" {
			var b strings.Builder
			if _, err := io.Copy(&b, io.LimitReader(part, maxFormField)); err != nil {
				return path, spooledFields{}, err
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				return path, spooledFields{}, err
			}
			switch part.FormName() {
			case "mode":
				fields.mode = b.String()
			case "password":
				fields.password = b.String()
			}
			continue
		}
		f, err := s.restoreTemp()
		if err != nil {
			return "", spooledFields{}, err
		}
		_, err = io.Copy(f, part)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(f.Name())
			return "", spooledFields{}, err
		}
		path = f.Name()
	}
}

// restoreTemp creates a new temp file (0600) in DATA_DIR/tmp named like the
// restore uploads the startup clean-up removes.
func (s *server) restoreTemp() (*os.File, error) {
	dir := filepath.Join(s.deps.DataDir, "tmp")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "restore-*.zip")
}

// errNeedPassword: the upload is encrypted and no password was given.
var errNeedPassword = errors.New("encrypted backup without a password")

// decryptUpload returns path when the spooled upload is not encrypted
// (detected by its content, whatever its name). An encrypted one is
// decrypted with password into a new temp file in DATA_DIR/tmp, whose path is
// returned; the encrypted file is removed then. A wrong password
// (autobackup.ErrWrongPassword) or damaged file (autobackup.ErrDamaged)
// leaves nothing behind but path.
func (s *server) decryptUpload(path, password string) (string, error) {
	in, err := os.Open(path) //nolint:gosec // G304: path is the spool file this handler created in DATA_DIR/tmp
	if err != nil {
		return "", err
	}
	defer in.Close()
	head := make([]byte, 64)
	n, err := io.ReadFull(in, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	if !autobackup.IsEncrypted(head[:n]) {
		return path, nil
	}
	if password == "" {
		return "", errNeedPassword
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	out, err := s.restoreTemp()
	if err != nil {
		return "", err
	}
	err = autobackup.Decrypt(out, in, password)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(out.Name())
		return "", err
	}
	// the plain copy replaces the encrypted one (disk space)
	if err := os.Remove(path); err != nil {
		log.Printf("backup restore: %v", err)
	}
	return out.Name(), nil
}

// pendingPrefix names an uploaded backup waiting for the replace
// confirmation (DATA_DIR/tmp/restore-replace-<uid>-<token>.zip; the
// startup clean-up of restore-*.zip removes one left behind).
const pendingPrefix = "restore-replace-"

var replaceToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// pendingReplace is the file of user userID's upload waiting under token:
// the name carries the user, so a token opens only its uploader's file.
func (s *server) pendingReplace(userID int64, token string) string {
	return filepath.Join(s.deps.DataDir, "tmp", s.pendingReplacePrefix(userID)+token+".zip")
}

// pendingReplacePrefix starts the names of user userID's pending uploads.
func (s *server) pendingReplacePrefix(userID int64) string {
	return pendingPrefix + strconv.FormatInt(userID, 10) + "-"
}

// canReplace reports whether a replace restore can write the request
// user's safety backup (into their own backup folder).
func (s *server) canReplace(ctx context.Context) bool {
	return s.deps.SafetyBackup != nil && requestUser(ctx) > 0
}

// noSafetyBackup refuses a replace when no safety backup can be written.
const noSafetyBackup = "Replacing the library needs the backup folder (BACKUP_DIR): a safety backup of your library is written there first. Nothing was changed."

// askReplace keeps the spooled upload as the one pending replace (an older
// pending one is dropped) and shows the confirmation naming what is
// replaced and what is kept.
func (s *server) askReplace(w http.ResponseWriter, r *http.Request, path string) {
	refuse := func(status int, msg string) {
		s.renderStatus(w, r, status, "backup", s.backupPage(r.Context(), backupPage{Error: msg}))
	}
	if !s.canReplace(r.Context()) {
		refuse(http.StatusUnprocessableEntity, noSafetyBackup)
		return
	}
	uid := requestUser(r.Context())
	s.dropPendingReplaces(uid)
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		s.internalError(w, r, err)
		return
	}
	token := hex.EncodeToString(b[:])
	if err := os.Rename(path, s.pendingReplace(uid, token)); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.render(w, r, "backup", s.backupPage(r.Context(), backupPage{Confirm: token}))
}

// dropPendingReplaces removes user userID's uploads waiting for a replace
// confirmation (never another user's).
func (s *server) dropPendingReplaces(userID int64) {
	prefix := s.pendingReplacePrefix(userID)
	dir := filepath.Join(s.deps.DataDir, "tmp")
	ents, err := os.ReadDir(dir) // not Glob: DATA_DIR may contain pattern characters
	if err != nil {
		return
	}
	for _, e := range ents {
		if n := e.Name(); e.Type().IsRegular() && strings.HasPrefix(n, prefix) && replaceToken.MatchString(strings.TrimSuffix(strings.TrimPrefix(n, prefix), ".zip")) && strings.HasSuffix(n, ".zip") {
			if err := os.Remove(filepath.Join(dir, n)); err != nil {
				log.Printf("backup replace: %v", err)
			}
		}
	}
}

// maxConfirmBody caps the replace confirmation form.
const maxConfirmBody = 4 << 10

// postBackupReplace runs the confirmed replace of the pending upload named
// by the form field "token": it holds the automatic backups (refusing while
// one is being written, the confirmation kept), writes the safety backup
// first (refusing when that fails), then replaces the library with the
// backup in one transaction (backup.Options.Replace). Once started it runs to its end
// even when the client goes away. Once the backups are held, the pending
// upload is removed on every path.
func (s *server) postBackupReplace(w http.ResponseWriter, r *http.Request) {
	uid := requestUser(r.Context())
	if s.deps.DataDir == "" || s.deps.Library == nil || uid <= 0 {
		http.NotFound(w, r)
		return
	}
	if !s.restoreMu.TryLock() {
		s.refuseRestore(w, r, http.StatusConflict, restoreRunning)
		return
	}
	defer s.restoreMu.Unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxConfirmBody)
	token := ""
	if err := r.ParseForm(); err == nil {
		token = r.PostForm.Get("token")
	}
	f, err := s.openPendingReplace(uid, token)
	if err != nil {
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, "This replace is no longer waiting for its confirmation (it ran already, a newer upload took its place, or Allister restarted). Nothing was changed: upload the backup again.")
		return
	}
	defer f.Close()
	release, ok := s.holdBackups(w, r, f.Name(), token)
	if !ok {
		return
	}
	defer release()
	defer os.Remove(f.Name())
	s.replaceLibrary(w, r, uid, f)
}

// openPendingReplace opens user uid's upload waiting under token.
func (s *server) openPendingReplace(uid int64, token string) (*os.File, error) {
	if !replaceToken.MatchString(token) {
		return nil, os.ErrNotExist
	}
	return os.Open(s.pendingReplace(uid, token))
}

// holdBackups keeps automatic backups of the user from running during the
// replace (its safety backup is written by the replace itself); a running
// one keeps the confirmation of the upload at path for a retry. Only the
// user's own runner is held. When ok is false the response is written.
func (s *server) holdBackups(w http.ResponseWriter, r *http.Request, path, token string) (release func(), ok bool) {
	if s.deps.Backups == nil {
		return func() {}, true
	}
	b, err := s.backupRunner(r.Context())
	if err != nil {
		// no runner (stopped: the user is being deleted)
		log.Printf("backup replace: %v", err)
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, noSafetyBackup)
		return nil, false
	}
	err = b.Hold()
	switch {
	case errors.Is(err, autobackup.ErrStopped):
		// the user is being deleted: nothing will confirm this upload
		_ = os.Remove(path) //nolint:gosec // G703: the name is built from a checked hex token in DATA_DIR/tmp
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, noSafetyBackup)
		return nil, false
	case err != nil:
		s.renderStatus(w, r, http.StatusConflict, "backup", s.backupPage(r.Context(), backupPage{
			Error: "A backup is being written. Nothing was changed: wait for it to finish, then confirm again.", Confirm: token}))
		return nil, false
	}
	return b.Release, true
}

// replaceLibrary writes the safety backup and replaces user uid's library
// with the archive f.
func (s *server) replaceLibrary(w http.ResponseWriter, r *http.Request, uid int64, f *os.File) {
	fi, err := f.Stat()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !s.canReplace(r.Context()) {
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, noSafetyBackup)
		return
	}
	// a closed tab must not stop the replace half way
	ctx := context.WithoutCancel(r.Context())
	name, err := s.deps.SafetyBackup(ctx, uid)
	if err != nil {
		log.Printf("backup replace: safety backup: %v", err)
		s.refuseRestore(w, r, http.StatusInternalServerError, "The safety backup could not be written (see the log), so the library was not replaced. Nothing was changed.")
		return
	}
	safety := "The safety backup of your library as it was is in the backup folder: " + name + "."
	opts := s.restoreOptions(ctx)
	opts.Replace = true
	rep, err := backup.Restore(ctx, f, fi.Size(), opts)
	var rej *backup.RejectError
	switch {
	case errors.As(err, &rej):
		log.Printf("backup replace: refused: %s", rej.Msg)
		s.refuseRestore(w, r, http.StatusUnprocessableEntity, rej.Msg+" "+safety)
		return
	case err != nil:
		logRestore(rep, err)
		s.refuseRestore(w, r, http.StatusInternalServerError, "The replace failed and was rolled back (see the log). Nothing was changed. "+safety)
		return
	}
	// the backup's time zone may have replaced ours: the backup schedule
	// is a local time in it
	s.reschedule(ctx)
	log.Printf("backup replace: the library was replaced (safety backup %s)", name)
	logRestore(rep, nil)
	s.render(w, r, "backup", s.backupPage(r.Context(), backupPage{Report: rep, Notice: "Your library was replaced with the backup. " + safety}))
}

// logRestore writes the restore result to the log (texts from the file are
// already cleaned of control characters by package backup).
func logRestore(rep *backup.Report, err error) {
	if rep == nil {
		rep = &backup.Report{}
	}
	log.Printf("backup restore: created %d, skipped %d, failed %d, unknown plugin %d, ignored archive entries %d",
		rep.Created, rep.Skipped, rep.Failed, rep.UnknownPlugin, rep.Ignored)
	for _, row := range rep.FailedRows {
		log.Printf("backup restore: item %d failed (%q %q %q %q): %s", row.Index, row.PluginID, row.Kind, row.Source, row.SourceID, row.Reason)
	}
	for _, n := range rep.Appearance {
		log.Printf("backup restore: appearance: %s", n)
	}
	if rep.Aborted != "" {
		log.Printf("backup restore: %s", rep.Aborted)
	}
	if err != nil {
		log.Printf("backup restore: %v", err)
	}
}

// mountBackup registers the routes of Settings > Backup.
func (s *server) mountBackup(mux *routeMux) {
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
}
