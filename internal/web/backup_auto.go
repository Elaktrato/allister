package web

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/settings"
)

// BackupRunner is what Settings > Backup needs from the automatic backup
// runner (autobackup.Runner).
type BackupRunner interface {
	// BackupNow writes a backup at once; autobackup.ErrRunning while one runs,
	// autobackup.ErrHeld while a replace restore holds the runner.
	BackupNow(ctx context.Context) error
	// Reschedule makes the runner read the schedule (and the time zone)
	// again.
	Reschedule()
	// Running reports whether a backup is being written.
	Running() bool
	// Hold takes the run lock for a replace restore (autobackup.ErrRunning
	// while a backup is being written, autobackup.ErrHeld while held);
	// until Release no backup starts.
	Hold() error
	// Release ends Hold.
	Release()
}

// BackupRunners gives each user's automatic backup runner
// (autobackup.Runners through an adapter in cmd/allister).
type BackupRunners interface {
	// For is the user's runner (an error for no user or a user without a
	// backup folder, such as one being deleted).
	For(ctx context.Context, userID int64) (BackupRunner, error)
}

const (
	// maxBackupSecret caps a backup secret (target password, S3 secret key,
	// backup password) in bytes.
	maxBackupSecret = 1024
	// maxBackupField caps a non-secret backup setting (as package settings).
	maxBackupField = 512
	// testTimeout bounds the test of the remote target.
	testTimeout = 30 * time.Second
	// backupTimeLayout shows the status times in the configured zone.
	backupTimeLayout = "2006-01-02 15:04 MST"
)

// autoBackupView is the automatic backup section of the backup page. Secrets
// are never part of it: only whether each one is set.
type autoBackupView struct {
	Available bool
	Running   bool
	// Folder is the user's folder below the backup folder ("" for the
	// admin, whose backups are in the backup folder itself)
	Folder string
	// schedule
	Enabled  bool
	Weekly   bool
	Weekday  int
	Time     string
	Keep     string
	Weekdays []weekdayOption
	// target (non-secret fields)
	Target, WebDAVURL, WebDAVUser                         string
	S3Endpoint, S3Region, S3Bucket, S3Prefix, S3AccessKey string
	S3PathStyle, AllowHTTP                                bool
	WebDAVPasswordSet, S3SecretSet, PasswordSet           bool
	CanTest                                               bool
	// status
	HasRun                                         bool
	LastRun, LastFile, LastSize, Upload, LastError string
	NextRun                                        string
}

type weekdayOption struct {
	Value int
	Name  string
}

// autoAvailable reports whether the automatic backups are wired for the
// request user: every user schedules their own, into their own folder.
func (s *server) autoAvailable(ctx context.Context) bool {
	return s.deps.Backups != nil && s.deps.Settings != nil && requestUser(ctx) > 0
}

// backupRunner is the request user's automatic backup runner. A runner
// stopped meanwhile (its user is being deleted) counts as none.
func (s *server) backupRunner(ctx context.Context) (BackupRunner, error) {
	if s.deps.Backups == nil {
		return nil, errNoRunner
	}
	uid := requestUser(ctx)
	if uid <= 0 {
		return nil, errNoRunner
	}
	return s.deps.Backups.For(ctx, uid)
}

var errNoRunner = errors.New("backup: no runner for the request user")

// reschedule makes the request user's runner read the schedule (and the
// time zone) again; without one there is nothing to do.
func (s *server) reschedule(ctx context.Context) {
	if s.deps.Backups == nil {
		return
	}
	r, err := s.backupRunner(ctx)
	if err != nil {
		log.Printf("backup: reschedule: %v", err)
		return
	}
	r.Reschedule()
}

// backupFolder names the request user's backup folder below BACKUP_DIR:
// "" for the admin (the folder itself), else their username.
func (s *server) backupFolder(ctx context.Context) (string, error) {
	uid := requestUser(ctx)
	if uid == auth.OwnerID || s.deps.Access == nil {
		return "", nil
	}
	u, err := s.deps.Access.User(ctx, uid)
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// fillAuto loads the automatic backup section of p.
func (s *server) fillAuto(ctx context.Context, p *backupPage) error {
	v := &p.Auto
	if !s.autoAvailable(ctx) {
		return nil
	}
	runner, err := s.backupRunner(ctx)
	if err != nil {
		return err
	}
	folder, err := s.backupFolder(ctx)
	if err != nil {
		return err
	}
	set := s.setFor(ctx)
	cfg, err := set.BackupConfig(ctx)
	if err != nil {
		return err
	}
	st, err := set.BackupState(ctx)
	if err != nil {
		return err
	}
	*v = autoBackupView{
		Available: true, Running: runner.Running(), Folder: folder,
		Enabled: cfg.Enabled, Weekly: cfg.Weekly, Weekday: int(cfg.Weekday),
		Time: fmt.Sprintf("%02d:%02d", cfg.Hour, cfg.Minute), Keep: strconv.Itoa(cfg.Keep),
		Target: cfg.Target, WebDAVURL: cfg.WebDAVURL, WebDAVUser: cfg.WebDAVUser,
		S3Endpoint: cfg.S3Endpoint, S3Region: cfg.S3Region, S3Bucket: cfg.S3Bucket, S3Prefix: cfg.S3Prefix,
		S3AccessKey: cfg.S3AccessKey, S3PathStyle: cfg.S3PathStyle, AllowHTTP: cfg.AllowHTTP,
		CanTest: cfg.Target != "" && s.deps.BackupTarget != nil,
	}
	for d := time.Sunday; d <= time.Saturday; d++ {
		v.Weekdays = append(v.Weekdays, weekdayOption{Value: int(d), Name: d.String()})
	}
	for field, dst := range map[string]*bool{"webdav_password": &v.WebDAVPasswordSet, "s3_secret_key": &v.S3SecretSet, "password": &v.PasswordSet} {
		secret, err := set.BackupSecret(ctx, field)
		if err != nil {
			return err
		}
		*dst = secret != ""
	}
	loc := set.TimeLocation(ctx)
	if !st.LastRun.IsZero() {
		v.HasRun = true
		v.LastRun = st.LastRun.In(loc).Format(backupTimeLayout)
		v.LastFile, v.LastError = st.LastFile, st.LastError
		if st.LastFile != "" {
			v.LastSize = humanSize(st.LastSize)
		}
		v.Upload = uploadResult(st)
	}
	if at, ok := autobackup.NextRun(cfg, st.LastRun, s.now(), loc); ok {
		v.NextRun = at.In(loc).Format(backupTimeLayout)
	}
	if p.overlay != nil {
		p.overlay(v)
	}
	return nil
}

// uploadResult describes the upload of the last run in words.
func uploadResult(st settings.BackupState) string {
	switch st.Upload {
	case settings.BackupUploadOK:
		if st.UploadError != "" {
			return "Uploaded (" + st.UploadError + ")"
		}
		return "Uploaded"
	case settings.BackupUploadFailed:
		return "Failed: " + st.UploadError
	case settings.BackupUploadPending:
		return "Pending"
	}
	return "None"
}

// humanSize formats n bytes as bytes, KiB, MiB or GiB.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d bytes", n)
	}
	f := float64(n)
	for _, u := range []string{"KiB", "MiB", "GiB"} {
		f /= unit
		if f < unit || u == "GiB" {
			return fmt.Sprintf("%.1f %s", f, u)
		}
	}
	return "" // unreachable
}

// flash is a one-time notice or error shown after a redirect; link is a
// link shown once with the notice (a new invite link on Settings > Users).
type flash struct {
	notice, err, link string
	at                time.Time
	user              int64 // the user whose request made it
}

// flashStore keeps flashes for the page a POST redirects to, under a random
// token in the URL (so the shown text never comes from the URL). A flash is
// its user's: another user's token reads as absent and is not used up.
type flashStore struct {
	mu sync.Mutex
	m  map[string]flash
}

const (
	flashTTL = 10 * time.Minute
	flashMax = 32
)

func (f *flashStore) put(now time.Time, userID int64, fl flash) string {
	if userID <= 0 {
		return ""
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	tok := hex.EncodeToString(b[:])
	fl.at, fl.user = now, userID
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]flash{}
	}
	var oldest string
	for k, v := range f.m {
		if now.Sub(v.at) > flashTTL {
			delete(f.m, k)
		} else if oldest == "" || v.at.Before(f.m[oldest].at) {
			oldest = k
		}
	}
	if len(f.m) >= flashMax {
		delete(f.m, oldest)
	}
	f.m[tok] = fl
	return tok
}

func (f *flashStore) take(now time.Time, userID int64, tok string) (flash, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.m[tok]
	if !ok || userID <= 0 || fl.user != userID {
		return flash{}, false
	}
	delete(f.m, tok)
	if now.Sub(fl.at) > flashTTL {
		return flash{}, false
	}
	return fl, true
}

// redirectBackup answers a POST of the automatic backup section with a
// redirect to the page showing notice (or errMsg) once.
func (s *server) redirectBackup(w http.ResponseWriter, r *http.Request, notice, errMsg string) {
	target := "/settings/backup"
	if tok := s.flashes.put(s.now(), requestUser(r.Context()), flash{notice: notice, err: errMsg}); tok != "" {
		target += "?done=" + tok
	}
	http.Redirect(w, r, target+"#automatic", http.StatusSeeOther)
}

// refuseAuto re-renders the page with a 422 and msg; overlay shows the posted
// (non-secret) values.
func (s *server) refuseAuto(w http.ResponseWriter, r *http.Request, msg string, overlay func(*autoBackupView)) {
	s.renderStatus(w, r, http.StatusUnprocessableEntity, "backup", s.backupPage(r.Context(), backupPage{Error: msg, overlay: overlay}))
}

// shownText makes a posted value safe to show again in a form: no control
// characters, at most maxBackupField runes.
func shownText(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, v)
	if utf8.RuneCountInString(v) > maxBackupField {
		v = string([]rune(v)[:maxBackupField])
	}
	return v
}

var backupClock = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

// postBackupSchedule saves the schedule and retention count
// (POST /settings/backup/schedule) and makes the runner read them again.
func (s *server) postBackupSchedule(w http.ResponseWriter, r *http.Request) {
	if !s.autoAvailable(r.Context()) {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	cfg, err := s.setFor(ctx).BackupConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	f := r.PostForm
	enabled := f.Get("enabled") == "1"
	freq := strings.TrimSpace(f.Get("frequency"))
	day := strings.TrimSpace(f.Get("weekday"))
	clock := strings.TrimSpace(f.Get("time"))
	keepText := strings.TrimSpace(f.Get("keep"))
	overlay := func(v *autoBackupView) {
		v.Enabled, v.Weekly = enabled, freq == "weekly"
		if d, err := strconv.Atoi(day); err == nil {
			v.Weekday = d
		}
		v.Time, v.Keep = shownText(clock), shownText(keepText)
	}
	refuse := func(msg string) { s.refuseAuto(w, r, msg, overlay) }
	cfg.Enabled = enabled
	switch freq {
	case "daily":
		cfg.Weekly = false
	case "weekly":
		cfg.Weekly = true
	default:
		refuse("Please choose daily or weekly.")
		return
	}
	d, err := strconv.Atoi(day)
	switch {
	case err == nil && d >= int(time.Sunday) && d <= int(time.Saturday):
		cfg.Weekday = time.Weekday(d)
	case cfg.Weekly:
		refuse("Please choose a weekday.")
		return
	}
	m := backupClock.FindStringSubmatch(clock)
	if m == nil {
		refuse("Please enter the time as HH:MM (24-hour clock), for example 03:30.")
		return
	}
	cfg.Hour, _ = strconv.Atoi(m[1])
	cfg.Minute, _ = strconv.Atoi(m[2])
	keep, err := strconv.Atoi(keepText)
	if err != nil || keep < 1 || keep > settings.MaxBackupKeep {
		refuse(fmt.Sprintf("Keep must be a number from 1 to %d.", settings.MaxBackupKeep))
		return
	}
	cfg.Keep = keep
	if err := s.setFor(ctx).SetBackupConfig(ctx, cfg); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.reschedule(ctx)
	s.redirectBackup(w, r, "The schedule was saved.", "")
}

// secretNames names the target secrets the target form may clear.
var secretNames = map[string]string{"webdav_password": "The WebDAV password", "s3_secret_key": "The S3 secret key"} //nolint:gosec // G101: field names and labels, no credentials

// targetSecret describes the secret of an upload target.
type targetSecret struct {
	field, label, noun string
	// address is the server the secret is sent to
	address func(settings.BackupConfig) string
}

// targetSecrets are the secrets of the upload targets, by target.
var targetSecrets = map[string]targetSecret{
	settings.BackupTargetWebDAV: {"webdav_password", "WebDAV password", "password", func(c settings.BackupConfig) string { return c.WebDAVURL }},
	settings.BackupTargetS3:     {"s3_secret_key", "secret key", "secret key", func(c settings.BackupConfig) string { return c.S3Endpoint }},
}

// sameServer reports whether the URLs a and b have the same scheme, host and
// port (a missing port is the scheme's default).
func sameServer(a, b string) bool {
	ua, err := url.Parse(a)
	if err != nil || ua.Hostname() == "" {
		return false
	}
	ub, err := url.Parse(b)
	if err != nil || ub.Hostname() == "" {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "http") {
			return "80"
		}
		return "443"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Hostname(), ub.Hostname()) && port(ua) == port(ub)
}

// textProblem says why a setting is refused, "" when it is acceptable.
func textProblem(label, v string, limit int) string {
	if !utf8.ValidString(v) {
		return label + " is not valid text."
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return label + " contains a control character."
		}
	}
	if len(v) > limit {
		return fmt.Sprintf("%s is longer than %d characters.", label, limit)
	}
	return ""
}

// urlProblem says why a target URL is refused, "" when it is acceptable.
func urlProblem(label, v string, allowHTTP bool) string {
	if v == "" {
		return ""
	}
	u, err := url.Parse(v)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return label + " is not a valid address. Enter it as https://host/path, without a user name or password in it."
	}
	if !settings.ValidBackupURL(v, allowHTTP) {
		return label + ` must start with https:// (http:// only to an address on your own network, with "Allow plain http on my network" ticked).`
	}
	return ""
}

// labelled is a posted setting and the label its refusals start with.
type labelled struct{ label, value string }

// textProblems is the first textProblem of the fields.
func textProblems(limit int, fields []labelled) string {
	for _, f := range fields {
		if p := textProblem(f.label, f.value, limit); p != "" {
			return p
		}
	}
	return ""
}

// urlProblems is the first urlProblem of the fields.
func urlProblems(allowHTTP bool, fields []labelled) string {
	for _, f := range fields {
		if p := urlProblem(f.label, f.value, allowHTTP); p != "" {
			return p
		}
	}
	return ""
}

// readBackupSecret reads the stored backup secret field.
func (s *server) readBackupSecret(ctx context.Context, field string) (string, error) {
	if s.backupSecret != nil {
		return s.backupSecret(ctx, field)
	}
	return s.setFor(ctx).BackupSecret(ctx, field)
}

// postBackupTarget saves the upload target (POST /settings/backup/target).
// A secret field left empty keeps the stored secret while the target type
// and its server (scheme, host, port) stay the same, and is refused for
// another server; clear=<field> removes one secret and changes nothing else. Secrets are never shown again.
func (s *server) postBackupTarget(w http.ResponseWriter, r *http.Request) {
	if !s.autoAvailable(r.Context()) {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	if field := r.PostForm.Get("clear"); field != "" {
		s.clearBackupSecret(w, r, field)
		return
	}
	ctx := r.Context()
	saved, err := s.setFor(ctx).BackupConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	cfg, entered := readBackupTarget(saved, r.PostForm)
	refuse := func(msg string) {
		s.refuseAuto(w, r, msg, func(v *autoBackupView) { v.showTarget(cfg) })
	}
	problem := backupTargetProblem(cfg, entered)
	if problem == "" {
		if problem, err = s.backupSecretProblem(ctx, saved, cfg, entered); err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	if problem != "" {
		refuse(problem)
		return
	}
	// one transaction: a failed write never leaves a new server with the old
	// secret
	if err := s.setFor(ctx).SetBackupTarget(ctx, cfg, entered); err != nil {
		log.Printf("backup settings: %s", logSafe(err))
		refuse("These settings could not be saved (see the log).")
		return
	}
	s.redirectBackup(w, r, "The backup target was saved.", "")
}

// clearBackupSecret removes one stored secret of the upload targets.
func (s *server) clearBackupSecret(w http.ResponseWriter, r *http.Request, field string) {
	name, ok := secretNames[field]
	if !ok {
		s.refuseAuto(w, r, "There is no such secret.", nil)
		return
	}
	ctx := r.Context()
	cfg, err := s.setFor(ctx).BackupConfig(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if err := s.setFor(ctx).ClearBackupSecret(ctx, field); err != nil {
		s.internalError(w, r, err)
		return
	}
	notice := name + " was removed."
	if t, ok := targetSecrets[cfg.Target]; ok && t.field == field {
		notice += " Uploads stop until a new " + t.noun + " is saved."
	}
	s.redirectBackup(w, r, notice, "")
}

// readBackupTarget reads the target form over the saved settings; entered
// holds the typed secrets by field.
func readBackupTarget(saved settings.BackupConfig, form url.Values) (cfg settings.BackupConfig, entered map[string]string) {
	get := func(k string) string { return strings.TrimSpace(form.Get(k)) }
	cfg = saved
	cfg.Target = postedTarget(form)
	cfg.WebDAVURL, cfg.WebDAVUser = get("webdav_url"), get("webdav_user")
	cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket = get("s3_endpoint"), get("s3_region"), get("s3_bucket")
	cfg.S3Prefix, cfg.S3AccessKey = get("s3_prefix"), get("s3_access_key")
	cfg.S3PathStyle, cfg.AllowHTTP = form.Get("s3_path_style") == "1", form.Get("allow_http") == "1"
	return cfg, map[string]string{"webdav_password": get("webdav_password"), "s3_secret_key": get("s3_secret_key")}
}

// postedTarget reads the field "target" of a target form: "" is none.
func postedTarget(form url.Values) string {
	target := strings.TrimSpace(form.Get("target"))
	if target == "none" {
		return ""
	}
	return target
}

// showTarget shows the posted target settings of a refused form.
func (v *autoBackupView) showTarget(cfg settings.BackupConfig) {
	v.Target = shownText(cfg.Target)
	v.WebDAVURL, v.WebDAVUser = shownText(cfg.WebDAVURL), shownText(cfg.WebDAVUser)
	v.S3Endpoint, v.S3Region, v.S3Bucket = shownText(cfg.S3Endpoint), shownText(cfg.S3Region), shownText(cfg.S3Bucket)
	v.S3Prefix, v.S3AccessKey = shownText(cfg.S3Prefix), shownText(cfg.S3AccessKey)
	v.S3PathStyle, v.AllowHTTP = cfg.S3PathStyle, cfg.AllowHTTP
}

// backupTargetProblem says why the posted target settings are refused, ""
// when they are acceptable. The secret the target needs is
// backupSecretProblem's.
func backupTargetProblem(cfg settings.BackupConfig, entered map[string]string) string {
	switch cfg.Target {
	case "", settings.BackupTargetWebDAV, settings.BackupTargetS3:
	default:
		return "Please choose a backup target."
	}
	if p := cmp.Or(
		textProblems(maxBackupField, []labelled{
			{"The WebDAV folder URL", cfg.WebDAVURL}, {"The user name", cfg.WebDAVUser},
			{"The S3 endpoint", cfg.S3Endpoint}, {"The region", cfg.S3Region}, {"The bucket", cfg.S3Bucket},
			{"The prefix", cfg.S3Prefix}, {"The access key ID", cfg.S3AccessKey},
		}),
		textProblems(maxBackupSecret, []labelled{
			{"The WebDAV password", entered["webdav_password"]}, {"The S3 secret key", entered["s3_secret_key"]},
		}),
		urlProblems(cfg.AllowHTTP, []labelled{{"The WebDAV folder URL", cfg.WebDAVURL}, {"The S3 endpoint", cfg.S3Endpoint}}),
	); p != "" {
		return p
	}
	switch {
	case cfg.Target == settings.BackupTargetWebDAV && cfg.WebDAVURL == "":
		return "Please enter the WebDAV folder URL."
	case cfg.Target == settings.BackupTargetS3 && cfg.S3Endpoint == "":
		return "Please enter the S3 endpoint."
	case cfg.Target == settings.BackupTargetS3 && cfg.S3Bucket == "":
		return "Please enter the bucket."
	case cfg.Target == settings.BackupTargetS3 && cfg.S3AccessKey == "":
		return "Please enter the access key ID."
	}
	return ""
}

// backupSecretProblem says why the secret of the chosen target is needed,
// "" when one was entered or the stored one still fits: an empty field keeps
// the stored secret, but only for the server it was entered for.
func (s *server) backupSecretProblem(ctx context.Context, saved, cfg settings.BackupConfig, entered map[string]string) (string, error) {
	t, ok := targetSecrets[cfg.Target]
	if !ok || entered[t.field] != "" {
		return "", nil
	}
	stored, err := s.readBackupSecret(ctx, t.field)
	switch {
	case err != nil:
		return "", err
	case stored == "":
		return "Please enter the " + t.label + ".", nil
	case saved.Target != cfg.Target || !sameServer(t.address(saved), t.address(cfg)):
		return "Please enter the " + t.noun + " again for the new server.", nil
	}
	return "", nil
}

// postBackupPassword sets (password, password_confirm) or, with
// action=clear, removes the password that encrypts uploaded backups
// (POST /settings/backup/password).
func (s *server) postBackupPassword(w http.ResponseWriter, r *http.Request) {
	if !s.autoAvailable(r.Context()) {
		http.NotFound(w, r)
		return
	}
	if !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	if r.PostForm.Get("action") == "clear" {
		if err := s.setFor(ctx).ClearBackupSecret(ctx, "password"); err != nil {
			s.internalError(w, r, err)
			return
		}
		s.redirectBackup(w, r, "The backup password was removed. New uploads are not encrypted.", "")
		return
	}
	pass := strings.TrimSpace(r.PostForm.Get("password"))
	confirm := strings.TrimSpace(r.PostForm.Get("password_confirm"))
	if pass == "" {
		s.refuseAuto(w, r, "Please enter a backup password.", nil)
		return
	}
	if p := textProblem("The backup password", pass, maxBackupSecret); p != "" {
		s.refuseAuto(w, r, p, nil)
		return
	}
	if pass != confirm {
		s.refuseAuto(w, r, "The two passwords do not match.", nil)
		return
	}
	if err := s.setFor(ctx).SetBackupSecret(ctx, "password", pass); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.redirectBackup(w, r, "The backup password was saved. Uploaded backups are encrypted with it from now on: keep it somewhere safe, an encrypted backup cannot be restored without it.", "")
}

// postBackupNow writes a backup at once (POST /settings/backup/now). It
// returns once the local file is written; the upload continues behind it.
func (s *server) postBackupNow(w http.ResponseWriter, r *http.Request) {
	if !s.autoAvailable(r.Context()) {
		http.NotFound(w, r)
		return
	}
	// a closed tab must not stop the backup half way
	ctx := context.WithoutCancel(r.Context())
	runner, err := s.backupRunner(ctx)
	if err == nil {
		err = runner.BackupNow(ctx)
	}
	switch {
	case errors.Is(err, autobackup.ErrRunning):
		s.redirectBackup(w, r, "", "A backup is already running.")
	case errors.Is(err, autobackup.ErrHeld):
		s.redirectBackup(w, r, "", "A restore is running. Try again when it has finished.")
	case errors.Is(err, autobackup.ErrStopped):
		s.redirectBackup(w, r, "", "Automatic backups are not available for this account.")
	case err != nil:
		s.redirectBackup(w, r, "", "The backup failed: "+err.Error())
	default:
		st, err := s.setFor(ctx).BackupState(ctx)
		if err != nil || st.LastFile == "" {
			s.redirectBackup(w, r, "The backup was written.", "")
			return
		}
		s.redirectBackup(w, r, "Backup written: "+st.LastFile, "")
	}
}

// postBackupTest checks the saved remote target: it writes, lists and
// deletes a small file (POST /settings/backup/test). Target errors carry no
// secrets or URLs.
func (s *server) postBackupTest(w http.ResponseWriter, r *http.Request) {
	if !s.autoAvailable(r.Context()) || s.deps.BackupTarget == nil {
		http.NotFound(w, r)
		return
	}
	cfg, err := s.setFor(r.Context()).BackupConfig(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if cfg.Target == "" {
		s.redirectBackup(w, r, "", "Choose a backup target and save it first.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), testTimeout)
	defer cancel()
	t, err := s.deps.BackupTarget(ctx, requestUser(ctx))
	if err == nil {
		err = autobackup.TestTarget(ctx, t)
	}
	if err != nil {
		s.redirectBackup(w, r, "", "The test failed: "+err.Error())
		return
	}
	s.redirectBackup(w, r, "The test succeeded: a test file was written to the target, found in its folder and deleted again.", "")
}
