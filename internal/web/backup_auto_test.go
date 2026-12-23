package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugins/anime"
	"github.com/allister/allister/internal/settings"
)

// fakeBackups stands in for the automatic backup runner.
type fakeBackups struct {
	mu       sync.Mutex
	set      *settings.User
	now      int
	rescheds int
	running  bool
	err      error
	ctxErr   error // the context's error seen by BackupNow
	file     string
	holdErr  error // returned by Hold
	held     bool  // Hold holds the run lock
	holds    int   // successful Holds
	releases int
}

func (f *fakeBackups) Hold() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.holdErr != nil {
		return f.holdErr
	}
	f.held = true
	f.holds++
	return nil
}

func (f *fakeBackups) Release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = false
	f.releases++
}

func (f *fakeBackups) isHeld() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
}

func (f *fakeBackups) BackupNow(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now++
	f.ctxErr = ctx.Err()
	if f.err != nil {
		return f.err
	}
	return f.set.SetBackupState(ctx, settings.BackupState{LastRun: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), LastFile: f.file, LastSize: 2048})
}

// fakeRunners stands in for the automatic backup runners: one fake per
// user, made on first use over that user's settings (store nil: only the
// fakes given).
type fakeRunners struct {
	mu    sync.Mutex
	m     map[int64]*fakeBackups
	store *settings.Store
	asked []int64 // the users For was asked for
}

// runnersOf is the runners holding only fs (each for its settings' user).
func runnersOf(fs ...*fakeBackups) *fakeRunners {
	r := &fakeRunners{m: map[int64]*fakeBackups{}}
	for _, f := range fs {
		r.m[f.set.UserID()] = f
	}
	return r
}

func (r *fakeRunners) For(_ context.Context, userID int64) (BackupRunner, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, userID)
	if userID <= 0 {
		return nil, autobackup.ErrNoFolder
	}
	if f, ok := r.m[userID]; ok {
		return f, nil
	}
	if r.store == nil {
		return nil, fmt.Errorf("no runner for user %d", userID)
	}
	f := &fakeBackups{set: r.store.For(userID), file: "allister-backup-20260101-120000.zip"}
	r.m[userID] = f
	return f, nil
}

// get is user userID's fake (a zero one when none was made: nothing ran).
func (r *fakeRunners) get(userID int64) *fakeBackups {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.m[userID]; ok {
		return f
	}
	return &fakeBackups{}
}

func (f *fakeBackups) Reschedule() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rescheds++
}

func (f *fakeBackups) Running() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

func autoEnv(t *testing.T) (*env, *fakeBackups) {
	t.Helper()
	e := newEnv(t)
	f := &fakeBackups{set: e.set, file: "allister-backup-20260101-120000.zip"}
	e.srv.deps.Backups = runnersOf(f)
	dir := t.TempDir()
	e.srv.deps.BackupTarget = func(ctx context.Context, userID int64) (autobackup.Target, error) {
		return autobackup.NewUploader(e.setStore.For(userID), dir, nil).ConfiguredTarget(ctx)
	}
	return e, f
}

// follow posts form to target and, on a redirect, returns the page it leads to.
func (e *env) follow(t *testing.T, target string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.do("POST", target, form, false)
	if rec.Code != http.StatusSeeOther {
		return rec
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "/settings/backup") {
		t.Fatalf("redirect to %q", loc)
	}
	return e.getLoc(loc)
}

// getLoc follows a redirect Location (a browser never sends its fragment).
func (e *env) getLoc(loc string) *httptest.ResponseRecorder {
	loc, _, _ = strings.Cut(loc, "#")
	return e.get(loc)
}

func TestBackupScheduleForm(t *testing.T) {
	e, f := autoEnv(t)
	rec := e.do("POST", "/settings/backup/schedule", url.Values{
		"enabled": {"1"}, "frequency": {"weekly"}, "weekday": {"3"}, "time": {" 04:30 "}, "keep": {"14"},
	}, false)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	cfg, err := e.set.BackupConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || !cfg.Weekly || cfg.Weekday != time.Wednesday || cfg.Hour != 4 || cfg.Minute != 30 || cfg.Keep != 14 {
		t.Fatalf("config = %+v", cfg)
	}
	if f.rescheds != 1 {
		t.Fatalf("rescheduled %d times", f.rescheds)
	}
	page := e.getLoc(rec.Header().Get("Location")).Body.String()
	mustContain(t, page, "The schedule was saved.", `value="04:30"`, `name="keep" value="14"`)

	for _, c := range []struct {
		form url.Values
		msg  string
	}{
		{url.Values{"frequency": {"daily"}, "time": {"25:00"}, "keep": {"7"}}, "Please enter the time as HH:MM"},
		{url.Values{"frequency": {"daily"}, "time": {"4:30pm"}, "keep": {"7"}}, "Please enter the time as HH:MM"},
		{url.Values{"frequency": {"daily"}, "time": {"04:30"}, "keep": {"0"}}, "Keep must be a number from 1 to 365."},
		{url.Values{"frequency": {"daily"}, "time": {"04:30"}, "keep": {"366"}}, "Keep must be a number from 1 to 365."},
		{url.Values{"frequency": {"hourly"}, "time": {"04:30"}, "keep": {"7"}}, "Please choose daily or weekly."},
		{url.Values{"frequency": {"weekly"}, "weekday": {"7"}, "time": {"04:30"}, "keep": {"7"}}, "Please choose a weekday."},
	} {
		rec := e.do("POST", "/settings/backup/schedule", c.form, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%v: status %d", c.form, rec.Code)
		}
		mustContain(t, rec.Body.String(), c.msg)
	}
	if got, _ := e.set.BackupConfig(context.Background()); got != cfg {
		t.Fatalf("a refused form changed the config: %+v", got)
	}
	if f.rescheds != 1 {
		t.Fatalf("a refused form rescheduled")
	}
}

func TestBackupAutoUnavailable(t *testing.T) {
	e := newEnv(t)
	mustContain(t, e.get("/settings/backup").Body.String(), "Automatic backups are not available")
	for _, p := range []string{"schedule", "target", "password", "now", "test"} {
		if rec := e.do("POST", "/settings/backup/"+p, url.Values{}, false); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", p, rec.Code)
		}
	}
}

func TestBackupPageStatus(t *testing.T) {
	e, f := autoEnv(t)
	ctx := context.Background()
	if err := e.set.SetTimeZone(ctx, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	if err := e.set.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 15, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	st := settings.BackupState{LastRun: time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC), LastFile: "allister-backup-20260101-110000.zip",
		LastSize: 3 << 20, LastError: "retention: boom", Upload: settings.BackupUploadFailed, UploadError: "WebDAV PUT: 507 full"}
	if err := e.set.SetBackupState(ctx, st); err != nil {
		t.Fatal(err)
	}
	page := e.get("/settings/backup").Body.String()
	// 11:00 UTC is 12:00 in Berlin; the next run is 03:15 Berlin the day after
	mustContain(t, page, "2026-01-01 12:00 CET", "allister-backup-20260101-110000.zip", "3.0 MiB",
		"Failed: WebDAV PUT: 507 full", "2026-01-02 03:15 CET", "retention: boom")
	f.running = true
	mustContain(t, e.get("/settings/backup").Body.String(), "A backup is running now.")
}

func TestBackupNow(t *testing.T) {
	e, f := autoEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "/settings/backup/now", nil)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || f.now != 1 || f.ctxErr != nil {
		t.Fatalf("status %d, runs %d, ctx err %v", rec.Code, f.now, f.ctxErr)
	}
	mustContain(t, e.getLoc(rec.Header().Get("Location")).Body.String(), "Backup written: allister-backup-20260101-120000.zip")

	f.err = autobackup.ErrRunning
	mustContain(t, e.follow(t, "/settings/backup/now", nil).Body.String(), "A backup is already running.")
	f.err = autobackup.ErrHeld
	page := e.follow(t, "/settings/backup/now", nil).Body.String()
	mustContain(t, page, "A restore is running. Try again when it has finished.")
	mustNotContain(t, page, "A backup is already running.")
	f.err = errors.New("disk full")
	mustContain(t, e.follow(t, "/settings/backup/now", nil).Body.String(), "disk full")
	// a notice is shown once
	rec = e.do("POST", "/settings/backup/now", nil, false)
	loc := rec.Header().Get("Location")
	mustContain(t, e.getLoc(loc).Body.String(), "disk full")
	mustNotContain(t, e.getLoc(loc).Body.String(), "disk full")
}

// davFake is a minimal WebDAV folder at /dav/ with basic auth; fail makes
// every request answer 500 with a body that repeats the password.
type davFake struct {
	mu    sync.Mutex
	user  string
	pass  string
	fail  bool
	files map[string][]byte
}

func (d *davFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fail {
		http.Error(w, "internal trouble for password "+d.pass, http.StatusInternalServerError)
		return
	}
	if u, p, ok := r.BasicAuth(); !ok || u != d.user || p != d.pass {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodPut:
		b, _ := io.ReadAll(r.Body)
		d.files[r.URL.Path] = b
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		dst, _ := url.Parse(r.Header.Get("Destination"))
		d.files[dst.Path] = d.files[r.URL.Path]
		delete(d.files, r.URL.Path)
		w.WriteHeader(http.StatusCreated)
	case http.MethodDelete:
		delete(d.files, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	case "PROPFIND":
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">`)
		names := make([]string, 0, len(d.files))
		for k := range d.files {
			names = append(names, k)
		}
		sort.Strings(names)
		fmt.Fprintf(&b, `<d:response><d:href>/dav/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>`)
		for _, k := range names {
			if path.Dir(k) == "/dav" {
				fmt.Fprintf(&b, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:resourcetype/></d:prop></d:propstat></d:response>`, k)
			}
		}
		b.WriteString(`</d:multistatus>`)
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, b.String())
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func davTargetForm(srvURL, pass string) url.Values {
	return url.Values{"target": {"webdav"}, "webdav_url": {" " + srvURL + "/dav/ "}, "webdav_user": {" alice "},
		"webdav_password": {pass}, "allow_http": {"1"}}
}

func TestBackupTargetFormAndTest(t *testing.T) {
	e, _ := autoEnv(t)
	dav := &davFake{user: "alice", pass: "dav-secret-1", files: map[string][]byte{}}
	ts := httptest.NewServer(dav)
	defer ts.Close()

	// the test button before a target is saved
	mustContain(t, e.follow(t, "/settings/backup/test", nil).Body.String(), "Choose a backup target and save it first.")

	page := e.follow(t, "/settings/backup/target", davTargetForm(ts.URL, "dav-secret-1")).Body.String()
	mustContain(t, page, "The backup target was saved.")
	cfg, _ := e.set.BackupConfig(context.Background())
	if cfg.Target != settings.BackupTargetWebDAV || cfg.WebDAVURL != ts.URL+"/dav/" || cfg.WebDAVUser != "alice" || !cfg.AllowHTTP {
		t.Fatalf("config = %+v", cfg)
	}
	if got, _ := e.set.BackupSecret(context.Background(), "webdav_password"); got != "dav-secret-1" {
		t.Fatalf("password = %q", got)
	}

	mustContain(t, e.follow(t, "/settings/backup/test", nil).Body.String(), "The test succeeded")
	if len(dav.files) != 0 {
		t.Fatalf("test file left: %v", dav.files)
	}

	// an empty replace field keeps the stored password
	form := davTargetForm(ts.URL, "")
	form.Set("webdav_user", "alice")
	mustContain(t, e.follow(t, "/settings/backup/target", form).Body.String(), "The backup target was saved.")
	if got, _ := e.set.BackupSecret(context.Background(), "webdav_password"); got != "dav-secret-1" {
		t.Fatalf("password = %q", got)
	}

	dav.fail = true
	page = e.follow(t, "/settings/backup/test", nil).Body.String()
	mustContain(t, page, "The test failed", "500")

	// refused forms: nothing changes
	for _, c := range []struct {
		form url.Values
		msg  string
	}{
		{url.Values{"target": {"ftp"}}, "Please choose a backup target."},
		{url.Values{"target": {"webdav"}, "webdav_url": {"http://example.com/dav/"}, "webdav_user": {"a"}}, "must start with https://"},
		{url.Values{"target": {"webdav"}, "webdav_url": {"https://u:p@example.com/dav/"}}, "not a valid address"},
		{url.Values{"target": {"webdav"}, "webdav_url": {""}}, "Please enter the WebDAV folder URL."},
		{url.Values{"target": {"webdav"}, "webdav_url": {"https://example.com/"}, "webdav_user": {"a\x01b"}}, "control character"},
		{url.Values{"target": {"webdav"}, "webdav_url": {"https://example.com/"}, "webdav_password": {"a\x7fb"}}, "control character"},
		{url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_bucket": {"b"}}, "Please enter the access key ID."},
		{url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_bucket": {"b"}, "s3_access_key": {"k"}}, "Please enter the secret key."},
	} {
		rec := e.do("POST", "/settings/backup/target", c.form, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%v: status %d", c.form, rec.Code)
		}
		mustContain(t, rec.Body.String(), c.msg)
	}
	if got, _ := e.set.BackupConfig(context.Background()); got != cfg {
		t.Fatalf("a refused form changed the config: %+v", got)
	}

	// S3 saved and cleared secrets
	s3 := url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_region": {"eu-central-1"}, "s3_bucket": {"bkt"},
		"s3_prefix": {"allister"}, "s3_access_key": {"AKID"}, "s3_secret_key": {"s3-secret-2"}, "s3_path_style": {"1"}}
	mustContain(t, e.follow(t, "/settings/backup/target", s3).Body.String(), "The backup target was saved.")
	cfg, _ = e.set.BackupConfig(context.Background())
	if cfg.Target != settings.BackupTargetS3 || cfg.S3Bucket != "bkt" || !cfg.S3PathStyle || cfg.S3Region != "eu-central-1" {
		t.Fatalf("config = %+v", cfg)
	}
	mustContain(t, e.follow(t, "/settings/backup/target", url.Values{"clear": {"webdav_password"}}).Body.String(), "The WebDAV password was removed.")
	if got, _ := e.set.BackupSecret(context.Background(), "webdav_password"); got != "" {
		t.Fatalf("password = %q", got)
	}
	if got, _ := e.set.BackupSecret(context.Background(), "s3_secret_key"); got != "s3-secret-2" {
		t.Fatalf("secret key = %q", got)
	}
	if rec := e.do("POST", "/settings/backup/target", url.Values{"clear": {"password"}}, false); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("clearing the backup password through the target form: %d", rec.Code)
	}
}

func TestBackupPasswordForm(t *testing.T) {
	e, _ := autoEnv(t)
	for _, c := range []struct {
		form url.Values
		msg  string
	}{
		{url.Values{"password": {"  "}, "password_confirm": {"  "}}, "Please enter a backup password."},
		{url.Values{"password": {"abc"}, "password_confirm": {"abd"}}, "The two passwords do not match."},
		{url.Values{"password": {"a\nb"}, "password_confirm": {"a\nb"}}, "control character"},
	} {
		rec := e.do("POST", "/settings/backup/password", c.form, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%v: status %d", c.form, rec.Code)
		}
		mustContain(t, rec.Body.String(), c.msg)
	}
	page := e.follow(t, "/settings/backup/password", url.Values{"password": {"correct horse"}, "password_confirm": {"correct horse"}}).Body.String()
	mustContain(t, page, "The backup password was saved.")
	if got, _ := e.set.BackupSecret(context.Background(), "password"); got != "correct horse" {
		t.Fatalf("password = %q", got)
	}
	mustContain(t, e.follow(t, "/settings/backup/password", url.Values{"action": {"clear"}}).Body.String(), "The backup password was removed.")
	if got, _ := e.set.BackupSecret(context.Background(), "password"); got != "" {
		t.Fatalf("password = %q", got)
	}
}

func TestBackupSecretsNeverShown(t *testing.T) {
	e, _ := autoEnv(t)
	dav := &davFake{user: "alice", pass: "dav-secret-1", files: map[string][]byte{}, fail: true}
	ts := httptest.NewServer(dav)
	defer ts.Close()
	secrets := []string{"dav-secret-1", "s3-secret-2", "backup-pass-3"}
	e.follow(t, "/settings/backup/target", url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_bucket": {"b"},
		"s3_access_key": {"AKID"}, "s3_secret_key": {"s3-secret-2"}})
	e.follow(t, "/settings/backup/password", url.Values{"password": {"backup-pass-3"}, "password_confirm": {"backup-pass-3"}})
	page := e.follow(t, "/settings/backup/target", davTargetForm(ts.URL, "dav-secret-1")).Body.String()
	mustContain(t, page, "The backup target was saved.", "data-secret-set=\"webdav_password\"", "data-secret-set=\"s3_secret_key\"", "data-secret-set=\"password\"")
	mustNotContain(t, page, secrets...)
	page = e.follow(t, "/settings/backup/test", nil).Body.String()
	mustContain(t, page, "The test failed")
	mustNotContain(t, page, secrets...)
	// a refused form does not echo the secrets it was given either
	form := davTargetForm(ts.URL, "dav-secret-1")
	form.Set("webdav_url", "ftp://x")
	rec := e.do("POST", "/settings/backup/target", form, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustNotContain(t, rec.Body.String(), secrets...)
	rec = e.do("POST", "/settings/backup/password", url.Values{"password": {"backup-pass-3"}, "password_confirm": {"other"}}, false)
	mustNotContain(t, rec.Body.String(), secrets...)
}

func encrypt(t *testing.T, data []byte, password string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := autobackup.Encrypt(&buf, bytes.NewReader(data), password); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (e *env) restoreEncrypted(t *testing.T, data []byte, name, password, mode string) *httptest.ResponseRecorder {
	t.Helper()
	v := url.Values{"password": {password}}
	if mode != "" {
		v.Set("mode", mode)
	}
	body, ct := multipartBody(t, v, &upload{field: "file", filename: name, ctype: "application/octet-stream", data: data})
	req := httptest.NewRequest(http.MethodPost, "/settings/backup/restore", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// animeBackup returns a backup of a library holding one entry.
func animeBackup(t *testing.T) []byte {
	t.Helper()
	a := newEnv(t)
	if _, err := a.lib.AddToList(context.Background(), "anime", "anime", anime.ItemData(a.fp.anime), library.Entry{Status: library.Active}); err != nil {
		t.Fatal(err)
	}
	return a.download(t)
}

func TestRestoreEncryptedWrongPassword(t *testing.T) {
	enc := encrypt(t, animeBackup(t), "right")
	b := newEnv(t)
	rec := b.restoreEncrypted(t, enc, "b.zip.enc", "wrong", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The password does not match this backup.")
	if ids := b.sourceIDs(t); len(ids) != 0 {
		t.Fatalf("restored %v", ids)
	}
	rec = b.restoreEncrypted(t, enc, "b.zip.enc", "", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "This backup is encrypted. Please enter its password.")
	// damaged: cut off in the middle
	rec = b.restoreEncrypted(t, enc[:len(enc)-20], "b.zip.enc", "right", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "The backup file is damaged.")
	if ids := b.sourceIDs(t); len(ids) != 0 {
		t.Fatalf("restored %v", ids)
	}
	if left := b.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestRestoreEncrypted(t *testing.T) {
	enc := encrypt(t, animeBackup(t), "right")
	b := newEnv(t)
	// detected by content, whatever the name
	rec := b.restoreEncrypted(t, enc, "renamed.zip", " right ", "merge")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	mustContain(t, rec.Body.String(), `data-count="created">1<`)
	if left := b.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}

	// replace: the decrypted backup waits for the confirmation
	c := newEnv(t)
	sf := &safetyFake{}
	sf.install(t, c)
	rec = c.restoreEncrypted(t, enc, "b.zip.enc", "right", "replace")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	tok := confirmToken(t, rec.Body.String())
	rec = c.do("POST", "/settings/backup/restore/replace", url.Values{"token": {tok}}, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ids := c.sourceIDs(t); len(ids) != 1 {
		t.Fatalf("library = %v", ids)
	}
	if left := c.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// countingServer counts the requests it receives and answers 401.
func countingServer(t *testing.T) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(ts.Close)
	return ts, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func TestBackupTargetSecretDoesNotFollowANewServer(t *testing.T) {
	e, _ := autoEnv(t)
	ctx := context.Background()
	dav := &davFake{user: "alice", pass: "dav-secret-1", files: map[string][]byte{}}
	old := httptest.NewServer(dav)
	defer old.Close()
	other, hits := countingServer(t)

	mustContain(t, e.follow(t, "/settings/backup/target", davTargetForm(old.URL, "dav-secret-1")).Body.String(), "The backup target was saved.")
	saved, _ := e.set.BackupConfig(ctx)

	// another host with the password left empty: refused, nothing stored
	rec := e.do("POST", "/settings/backup/target", davTargetForm(other.URL, ""), false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("new host without a password: status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Please enter the password again for the new server.")
	if got, _ := e.set.BackupConfig(ctx); got != saved {
		t.Fatalf("a refused form changed the config: %+v", got)
	}
	// the saved target is still the old server: the test never reaches the new one
	mustContain(t, e.follow(t, "/settings/backup/test", nil).Body.String(), "The test succeeded")
	if n := hits(); n != 0 {
		t.Fatalf("%d requests reached the new host", n)
	}
	// another scheme or port is another server too
	u, _ := url.Parse(old.URL)
	for _, addr := range []string{"https://" + u.Host, "http://" + u.Hostname() + ":1"} {
		rec := e.do("POST", "/settings/backup/target", davTargetForm(addr, ""), false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s without a password: status %d", addr, rec.Code)
		}
		mustContain(t, rec.Body.String(), "Please enter the password again for the new server.")
	}

	// the same server under another path keeps the password
	form := davTargetForm(old.URL, "")
	form.Set("webdav_url", old.URL+"/dav/sub/")
	mustContain(t, e.follow(t, "/settings/backup/target", form).Body.String(), "The backup target was saved.")
	if got, _ := e.set.BackupSecret(ctx, "webdav_password"); got != "dav-secret-1" {
		t.Fatalf("password = %q", got)
	}
	// a new password for the new host is accepted
	mustContain(t, e.follow(t, "/settings/backup/target", davTargetForm(other.URL, "dav-secret-9")).Body.String(), "The backup target was saved.")
	if got, _ := e.set.BackupSecret(ctx, "webdav_password"); got != "dav-secret-9" {
		t.Fatalf("password = %q", got)
	}

	// S3: another endpoint host or port needs the secret key again
	s3 := url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_bucket": {"b"}, "s3_access_key": {"AKID"}, "s3_secret_key": {"s3-secret-2"}}
	mustContain(t, e.follow(t, "/settings/backup/target", s3).Body.String(), "The backup target was saved.")
	saved, _ = e.set.BackupConfig(ctx)
	for _, ep := range []string{"https://s3.other.example.com", "https://s3.example.com:9000"} {
		f := url.Values{"target": {"s3"}, "s3_endpoint": {ep}, "s3_bucket": {"b"}, "s3_access_key": {"AKID"}}
		rec := e.do("POST", "/settings/backup/target", f, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s without a secret key: status %d", ep, rec.Code)
		}
		mustContain(t, rec.Body.String(), "Please enter the secret key again for the new server.")
	}
	if got, _ := e.set.BackupConfig(ctx); got != saved {
		t.Fatalf("a refused form changed the config: %+v", got)
	}
	// the same endpoint keeps the secret key
	keep := url.Values{"target": {"s3"}, "s3_endpoint": {"https://S3.example.com:443/"}, "s3_bucket": {"b2"}, "s3_access_key": {"AKID"}}
	mustContain(t, e.follow(t, "/settings/backup/target", keep).Body.String(), "The backup target was saved.")
	if got, _ := e.set.BackupSecret(ctx, "s3_secret_key"); got != "s3-secret-2" {
		t.Fatalf("secret key = %q", got)
	}

	// switching the target type back to WebDAV asks for its password again,
	// even for the server its stored password belongs to
	rec = e.do("POST", "/settings/backup/target", davTargetForm(other.URL, ""), false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("target type change without a password: status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "Please enter the password again for the new server.")
	if n := hits(); n != 0 {
		t.Fatalf("%d requests reached the new host", n)
	}
}

func TestBackupTargetSecretReadErrorIs500(t *testing.T) {
	e, _ := autoEnv(t)
	if err := e.set.SetBackupConfig(context.Background(), settings.BackupConfig{Keep: 7, Target: settings.BackupTargetS3,
		S3Endpoint: "https://s3.example.com", S3Bucket: "b", S3AccessKey: "AKID"}); err != nil {
		t.Fatal(err)
	}
	e.srv.backupSecret = func(context.Context, string) (string, error) { return "", errors.New("disk gone") }
	rec := e.do("POST", "/settings/backup/target", url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"},
		"s3_bucket": {"b"}, "s3_access_key": {"AKID"}}, false)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	mustNotContain(t, rec.Body.String(), "Please enter")
}

func TestBackupClearSelectedTargetSecretSaysUploadsStop(t *testing.T) {
	e, _ := autoEnv(t)
	dav := &davFake{user: "alice", pass: "p", files: map[string][]byte{}}
	ts := httptest.NewServer(dav)
	defer ts.Close()
	e.follow(t, "/settings/backup/target", davTargetForm(ts.URL, "p"))
	e.follow(t, "/settings/backup/target", url.Values{"target": {"s3"}, "s3_endpoint": {"https://s3.example.com"}, "s3_bucket": {"b"},
		"s3_access_key": {"AKID"}, "s3_secret_key": {"k"}})
	// not the selected target: no warning
	page := e.follow(t, "/settings/backup/target", url.Values{"clear": {"webdav_password"}}).Body.String()
	mustContain(t, page, "The WebDAV password was removed.")
	mustNotContain(t, page, "Uploads stop")
	page = e.follow(t, "/settings/backup/target", url.Values{"clear": {"s3_secret_key"}}).Body.String()
	mustContain(t, page, "The S3 secret key was removed. Uploads stop until a new secret key is saved.")
	e.follow(t, "/settings/backup/target", davTargetForm(ts.URL, "p"))
	page = e.follow(t, "/settings/backup/target", url.Values{"clear": {"webdav_password"}}).Body.String()
	mustContain(t, page, "The WebDAV password was removed. Uploads stop until a new password is saved.")
}

func TestTimeZoneSaveReschedulesBackups(t *testing.T) {
	e, f := autoEnv(t)
	if rec := e.do("POST", "/settings/time-zone", url.Values{"time_zone": {"Nowhere/Atlantis"}}, false); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	if f.rescheds != 0 {
		t.Fatalf("a refused zone rescheduled")
	}
	if rec := e.do("POST", "/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}, false); rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d", rec.Code)
	}
	if f.rescheds != 1 {
		t.Fatalf("rescheduled %d times after saving the zone, want 1", f.rescheds)
	}
}

func TestMergeRestoreReschedulesBackups(t *testing.T) {
	a := backupEnv(t)
	a.do("POST", "/settings/time-zone", url.Values{"time_zone": {"Europe/Berlin"}}, false)
	data := a.download(t)
	b := backupEnv(t)
	f := &fakeBackups{set: b.set}
	b.srv.deps.Backups = runnersOf(f)
	if rec := b.restoreUpload(t, data); rec.Code != 200 {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body.String())
	}
	if b.setting(t, "time_zone") != "Europe/Berlin" {
		t.Fatalf("zone after restore: %q", b.setting(t, "time_zone"))
	}
	// the restored zone moves the backup schedule
	if f.rescheds != 1 {
		t.Fatalf("rescheduled %d times after the restore, want 1", f.rescheds)
	}
}
