package web

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/allister/allister/internal/autobackup"
	"github.com/allister/allister/internal/library"
)

// safetyFake stands in for the automatic backups' safety backup: it writes
// a file into dir and records how many items the library had then.
type safetyFake struct {
	dir   string
	calls int
	items []int // the library's item count at each call
	err   error
	users []int64 // the user of each call
}

const safetyName = "allister-backup-20261130-120000-before-replace.zip"

func (f *safetyFake) install(t *testing.T, e *env) {
	t.Helper()
	f.dir = t.TempDir()
	e.srv.deps.SafetyBackup = func(ctx context.Context, userID int64) (string, error) {
		f.calls++
		f.users = append(f.users, userID)
		n := 0
		if err := e.lib.BackupItems(ctx, 200, func(library.BackupItem) error { n++; return nil }); err != nil {
			return "", err
		}
		f.items = append(f.items, n)
		if f.err != nil {
			return "", f.err
		}
		return safetyName, os.WriteFile(filepath.Join(f.dir, safetyName), []byte("zip"), 0o600)
	}
}

func (e *env) replaceUpload(t *testing.T, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := multipartBody(t, url.Values{"mode": {"replace"}}, &upload{field: "file", filename: "b.zip", ctype: "application/zip", data: data})
	req := httptest.NewRequest(http.MethodPost, "/settings/backup/restore", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

var tokenInput = regexp.MustCompile(`name="token" value="([0-9a-f]+)"`)

func confirmToken(t *testing.T, body string) string {
	t.Helper()
	m := tokenInput.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no token in the confirm page:\n%s", body)
	}
	return m[1]
}

func (e *env) sourceIDs(t *testing.T) []string {
	t.Helper()
	var ids []string
	if err := e.lib.BackupItems(context.Background(), 200, func(bi library.BackupItem) error {
		ids = append(ids, bi.SourceID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

// replaceFixture is a backup with book 1, and a library (books 2 and 3, a
// source key) that a replace overwrites.
func replaceFixture(t *testing.T) (*env, []byte) {
	t.Helper()
	a := backupEnv(t)
	a.addFixture(t, "book", "book", bookItem("1", "Earthsea"), library.Entry{Status: library.Active})
	data := a.download(t)
	b := backupEnv(t)
	b.addFixture(t, "book", "book", bookItem("2", "Tehanu"), library.Entry{Status: library.Planned})
	b.addFixture(t, "book", "book", bookItem("3", "Tales"), library.Entry{Status: library.Planned})
	if err := b.set.Set(context.Background(), "source.books.key", "secret"); err != nil {
		t.Fatal(err)
	}
	return b, data
}

func TestRestoreReplaceNeedsConfirm(t *testing.T) {
	e, data := replaceFixture(t)
	var safety safetyFake
	safety.install(t, e)

	// the first POST only asks
	rec := e.replaceUpload(t, data)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	mustContain(t, body, "Replace your library?", `action="/settings/backup/restore/replace"`, "safety backup",
		"before-replace.zip", "Replaced", "Kept", "source credentials", "plugin settings", "appearance", "time zone", "yearly goals")
	mustNotContain(t, body, "Restore summary")
	token := confirmToken(t, body)
	if safety.calls != 0 || strings.Join(e.sourceIDs(t), ",") != "2,3" {
		t.Fatalf("changed before the confirm: safety %d, items %v", safety.calls, e.sourceIDs(t))
	}

	// the confirm writes the safety backup first, then replaces
	rec = e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != 200 {
		t.Fatalf("confirm status %d: %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if safety.calls != 1 || safety.items[0] != 2 || safety.users[0] != 1 {
		t.Fatalf("safety backup calls %d, items then %v, users %v", safety.calls, safety.items, safety.users)
	}
	if got := strings.Join(e.sourceIDs(t), ","); got != "1" {
		t.Fatalf("items = %s", got)
	}
	mustContain(t, body, "Restore summary", `data-count="created">1<`, safetyName, "replaced")
	if v, _, _ := e.set.Get(context.Background(), "source.books.key"); v != "secret" {
		t.Errorf("source key = %q", v)
	}
	if len(e.jobs.got) != 1 {
		t.Errorf("jobs = %+v", e.jobs.got)
	}
	if left := e.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	// the token was used up
	rec = e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != http.StatusUnprocessableEntity || safety.calls != 1 {
		t.Fatalf("reused token: %d, safety calls %d", rec.Code, safety.calls)
	}
}

func TestRestoreReplaceBadArchiveChangesNothing(t *testing.T) {
	e, _ := replaceFixture(t)
	var safety safetyFake
	safety.install(t, e)
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("backup.json")
	w.Write([]byte(`{"format":"allister.backup","format_version":10,"items":[]}`))
	zw.Close()
	token := confirmToken(t, e.replaceUpload(t, b.Bytes()).Body.String())
	rec := e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rec.Code)
	}
	mustContain(t, rec.Body.String(), "format version 10", "Nothing was changed", safetyName)
	if got := strings.Join(e.sourceIDs(t), ","); got != "2,3" {
		t.Fatalf("items = %s", got)
	}
	if _, err := os.Stat(filepath.Join(safety.dir, safetyName)); err != nil {
		t.Fatalf("safety backup: %v", err)
	}
	if left := e.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestRestoreReplaceRefusedWithoutSafetyBackup(t *testing.T) {
	// no backup folder: replace is not offered and refused
	e, data := replaceFixture(t)
	mustNotContain(t, e.get("/settings/backup").Body.String(), `value="replace"`)
	rec := e.replaceUpload(t, data)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "backup folder") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if left := e.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}

	// the safety backup fails: nothing changes
	var safety safetyFake
	safety.install(t, e)
	safety.err = errors.New("disk full")
	mustContain(t, e.get("/settings/backup").Body.String(), `value="replace"`, "Add to my library", "Replace my library with this backup")
	token := confirmToken(t, e.replaceUpload(t, data).Body.String())
	rec = e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "safety backup could not be written") ||
		!strings.Contains(rec.Body.String(), "Nothing was changed") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	mustNotContain(t, rec.Body.String(), "disk full")
	if got := strings.Join(e.sourceIDs(t), ","); got != "2,3" {
		t.Fatalf("items = %s", got)
	}
	if left := e.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestRestoreReplaceTokenIsChecked(t *testing.T) {
	e, data := replaceFixture(t)
	var safety safetyFake
	safety.install(t, e)
	first := confirmToken(t, e.replaceUpload(t, data).Body.String())
	// a newer upload drops the older pending one
	second := confirmToken(t, e.replaceUpload(t, data).Body.String())
	if left := e.tmpFiles(t); len(left) != 1 {
		t.Fatalf("pending files: %v", left)
	}
	for _, tok := range []string{"", "../../etc/passwd", "zz", first, strings.Repeat("a", 32)} {
		rec := e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {tok}}, false)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("token %q: status %d", tok, rec.Code)
		}
	}
	if safety.calls != 0 || strings.Join(e.sourceIDs(t), ",") != "2,3" {
		t.Fatalf("changed: safety %d", safety.calls)
	}
	if rec := e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {second}}, false); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestRestoreReplaceHoldsTheBackups(t *testing.T) {
	e, data := replaceFixture(t)
	f := &fakeBackups{set: e.set}
	e.srv.deps.Backups = runnersOf(f)
	var safety safetyFake
	safety.install(t, e)
	heldDuringSafety := false
	inner := e.srv.deps.SafetyBackup
	e.srv.deps.SafetyBackup = func(ctx context.Context, userID int64) (string, error) {
		heldDuringSafety = f.isHeld()
		return inner(ctx, userID)
	}
	token := confirmToken(t, e.replaceUpload(t, data).Body.String())

	// a backup is being written: refused, the confirmation stays
	f.holdErr = autobackup.ErrRunning
	rec := e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	mustContain(t, rec.Body.String(), "A backup is being written", "Nothing was changed")
	if got := confirmToken(t, rec.Body.String()); got != token {
		t.Fatalf("token %q, want %q", got, token)
	}
	if f.rescheds != 0 {
		t.Fatalf("a refused replace rescheduled")
	}
	if safety.calls != 0 || strings.Join(e.sourceIDs(t), ",") != "2,3" || len(e.tmpFiles(t)) != 1 {
		t.Fatalf("changed while a backup runs: safety %d, items %v, tmp %v", safety.calls, e.sourceIDs(t), e.tmpFiles(t))
	}

	// otherwise the replace holds the backups until it is done
	f.holdErr = nil
	rec = e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if f.holds != 1 || f.releases != 1 || f.isHeld() || !heldDuringSafety {
		t.Fatalf("holds %d, releases %d, held %v, held during the safety backup %v", f.holds, f.releases, f.isHeld(), heldDuringSafety)
	}
	if got := strings.Join(e.sourceIDs(t), ","); got != "1" {
		t.Fatalf("items = %s", got)
	}
	// the backup's time zone may have replaced ours: the schedule is read again
	if f.rescheds != 1 {
		t.Fatalf("rescheduled %d times after the replace, want 1", f.rescheds)
	}
}

// A runner stopped between the confirmation and the replace (the user is
// being deleted) leaves no pending upload on disk.
func TestRestoreReplaceStoppedRunnerRemovesThePendingUpload(t *testing.T) {
	e, data := replaceFixture(t)
	f := &fakeBackups{set: e.set, holdErr: autobackup.ErrStopped}
	e.srv.deps.Backups = runnersOf(f)
	var safety safetyFake
	safety.install(t, e)
	token := confirmToken(t, e.replaceUpload(t, data).Body.String())
	rec := e.do("POST", "/settings/backup/restore/replace", url.Values{"token": {token}}, false)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if left := e.tmpFiles(t); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	if safety.calls != 0 {
		t.Fatalf("safety backup written %d times", safety.calls)
	}
}

// dropPendingReplaces of user 1 never matches user 11's files.
func TestDropPendingReplacesKeepsOtherUsersFiles(t *testing.T) {
	e := newEnv(t)
	tok := strings.Repeat("a", 32)
	tmp := filepath.Join(e.srv.deps.DataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 11} {
		if err := os.WriteFile(e.srv.pendingReplace(id, tok), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e.srv.dropPendingReplaces(1)
	left := e.tmpFiles(t)
	if want := filepath.Base(e.srv.pendingReplace(11, tok)); len(left) != 1 || left[0] != want {
		t.Fatalf("left %v, want only %s", left, want)
	}
}
