package web

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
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

// TestImageCleanupIsTheAdmins: in Accounts mode only the admin sees and
// reaches the image cleanup; another user gets no section and a 404, and no
// sweep state of theirs is written.
func TestImageCleanupIsTheAdmins(t *testing.T) {
	fe, _, c1 := accountsEnv(t)
	e := fe.env
	c2 := inviteUser(t, e, c1, "Second")
	p := e.oldImage(t, "c", 64)
	mustNotContain(t, e.as(c2, "GET", "/settings/backup", nil).Body.String(), "data-cleanup-status")
	if rec := e.as(c2, "POST", "/settings/backup/cleanup", url.Values{}); rec.Code != http.StatusNotFound {
		t.Fatalf("user 2's cleanup: %d, want 404", rec.Code)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("user 2's cleanup removed an image: %v", err)
	}
	covers := func(like string) int {
		var n int
		if err := e.d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE ?`, like).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := covers("u.%.covers.%"); n != 0 {
		t.Fatalf("%d sweep rows written by a refused request", n)
	}
	mustContain(t, e.as(c1, "GET", "/settings/backup", nil).Body.String(), "data-cleanup-status")
	if rec := e.as(c1, "POST", "/settings/backup/cleanup", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("the admin's cleanup: %d", rec.Code)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("the admin's cleanup left the image: %v", err)
	}
	if n, m := covers("u.1.covers.%"), covers("u.2.covers.%"); n == 0 || m != 0 {
		t.Fatalf("sweep rows: user 1 %d (want some), user 2 %d (want 0)", n, m)
	}
}

// TestNoOwnerOnlyGateLeft: the phase-1 owner-only helpers and the read-only
// note are gone.
func TestNoOwnerOnlyGateLeft(t *testing.T) {
	gone := map[string]bool{"ownerOnly": true, "managesShared": true, "ownerSettings": true, "ownerAppearance": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && gone[fn.Name.Name] {
				t.Errorf("%s still declares %s", name, fn.Name.Name)
			}
		}
	}
	tpls, err := filepath.Glob("templates/*.html")
	if err != nil || len(tpls) == 0 {
		t.Fatalf("templates: %v %v", tpls, err)
	}
	for _, name := range tpls {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "Your admin manages these settings.") {
			t.Errorf("%s still has the read-only note", name)
		}
	}
}
