package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// oldImage writes a store-shaped image file last modified a week before the
// test clock.
func (e *env) oldImage(t *testing.T, c string, size int) string {
	t.Helper()
	if err := os.MkdirAll(e.covers, 0o755); err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat(c, 64) + ".jpg"
	p := filepath.Join(e.covers, name)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	at := e.now.Add(-7 * 24 * time.Hour)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *env) cleanup(t *testing.T) string {
	t.Helper()
	rec := e.do("POST", "/settings/backup/cleanup", url.Values{}, false)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Header().Get("Location")
}

func TestCleanupButtonAndStatus(t *testing.T) {
	e := backupEnv(t)
	p := e.oldImage(t, "a", 2048)
	loc := e.cleanup(t)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("file remains: %v", err)
	}
	page := e.getLoc(loc).Body.String()
	mustContain(t, page, "Removed 1 files (2.0 KiB).", "Clean up unused images", "Last cleanup")
	// nothing left: another run says so, and the page shows the last result
	page = e.getLoc(e.cleanup(t)).Body.String()
	mustContain(t, page, "No unused images.")
}

func TestSweepAndRestoreShareTheLock(t *testing.T) {
	e := backupEnv(t)
	p := e.oldImage(t, "b", 10)
	e.srv.restoreMu.Lock()
	loc := e.cleanup(t)
	e.srv.restoreMu.Unlock()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("file was removed while the lock was held: %v", err)
	}
	mustContain(t, e.getLoc(loc).Body.String(), "A restore is running. Try again when it has finished.")
}
