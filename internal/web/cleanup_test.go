package web

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/library"
	"github.com/allister/allister/internal/plugin"
	"github.com/allister/allister/internal/settings"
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
	mustContain(t, page, "Removed 1 file (2.0 KiB).", "Clean up unused images", "Last cleanup")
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

func TestCleanupSummaryPlural(t *testing.T) {
	if got := sweepSummary(covers.SweepResult{Removed: 3, Bytes: 10}); got != "Removed 3 files (10 bytes)." {
		t.Fatal(got)
	}
	if got := sweepSummary(covers.SweepResult{Removed: 1, Bytes: 10}); got != "Removed 1 file (10 bytes)." {
		t.Fatal(got)
	}
}

// A restore refused while a sweep holds the lock says so.
func TestRestoreRefusedDuringCleanup(t *testing.T) {
	e := backupEnv(t)
	e.srv.restoreMu.Lock()
	rec := e.restoreUpload(t, []byte("x"))
	e.srv.restoreMu.Unlock()
	mustContain(t, rec.Body.String(), "A restore or an image cleanup is running. Try again when it has finished.")
}

// A server built with its own Deps.RestoreLock uses exactly that lock.
func TestCleanupUsesDepsRestoreLock(t *testing.T) {
	e := newEnv(t)
	lock := new(sync.Mutex)
	deps := e.srv.deps
	deps.RestoreLock = lock
	_, h := newServer(deps, func() time.Time { return *e.now })
	e.h = h
	p := e.oldImage(t, "c", 10)
	lock.Lock()
	loc := e.cleanup(t)
	lock.Unlock()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("removed under the shared lock: %v", err)
	}
	mustContain(t, e.getLoc(loc).Body.String(), "A restore is running.")
	e.getLoc(e.cleanup(t))
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("not removed once the lock is free")
	}
}

// A sweep cut short by shutdown keeps the previous stored result.
func TestSweepCancelKeepsPreviousResult(t *testing.T) {
	e := backupEnv(t)
	e.oldImage(t, "d", 10)
	want := settings.CoverSweepState{At: e.now.Add(-time.Hour), Removed: 7, Bytes: 9}
	if err := e.set.SetCoverSweep(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := SweepImages(ctx, new(sync.Mutex), e.lib, e.set, e.covers, *e.now)
	if err == nil {
		t.Fatal("no error")
	}
	got, _ := e.set.CoverSweep(context.Background())
	if got.Removed != 7 || got.Error != "" || !got.At.Equal(want.At) {
		t.Fatalf("overwritten: %+v", got)
	}
}

// The sweep counts the references of every user: a file only user 2's item
// uses survives, and the result is stored in the sweeping user's settings.
func TestSweepKeepsFilesOfEveryUser(t *testing.T) {
	e := backupEnv(t)
	ctx := context.Background()
	if _, err := e.d.Exec(`INSERT INTO users(id, created_at) VALUES(2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	kept := e.oldImage(t, "e", 10)
	gone := e.oldImage(t, "f", 10)
	two := library.New(e.d, e.reg).For(2)
	d := plugin.ItemData{ItemSummary: plugin.ItemSummary{Source: "books", ID: "b-1", Kind: "book",
		Titles: []plugin.Title{{Lang: "en", Text: "Two's"}}}}
	id, err := two.AddToList(ctx, "book", "book", d, library.Entry{Status: library.Active})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Exec(`UPDATE items SET cover_path = ? WHERE id = ?`, filepath.Base(kept), id); err != nil {
		t.Fatal(err)
	}
	res, err := SweepImages(ctx, new(sync.Mutex), library.New(e.d, e.reg), e.set, e.covers, *e.now)
	if err != nil || res.Removed != 1 {
		t.Fatalf("sweep %+v, %v", res, err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("user 2's cover removed: %v", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("unused file kept: %v", err)
	}
	if st, _ := settings.New(e.d).For(2).CoverSweep(ctx); !st.At.IsZero() {
		t.Fatalf("stored in user 2's settings: %+v", st)
	}
	if st, _ := e.set.CoverSweep(ctx); st.Removed != 1 {
		t.Fatalf("user 1's result %+v", st)
	}
}
