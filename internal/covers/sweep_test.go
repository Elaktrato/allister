package covers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var sweepNow = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// sweepName is a file name of the shape the store writes.
func sweepName(c string) string { return strings.Repeat(c, 64) + ".jpg" }

func sweepFile(t *testing.T, dir, name string, size int, age time.Duration) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	at := sweepNow.Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func exists(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil
}

func never(context.Context, string) (bool, error) { return false, nil }

func TestSweepRemovesUnreferencedOldFiles(t *testing.T) {
	dir := t.TempDir()
	a, b := sweepName("a"), sweepName("b")
	sweepFile(t, dir, a, 100, 48*time.Hour)
	sweepFile(t, dir, b, 50, 30*time.Hour)
	res, err := Sweep(context.Background(), dir, never, SweepMinAge, sweepNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 2 || res.Bytes != 150 {
		t.Fatalf("result %+v", res)
	}
	if exists(dir, a) || exists(dir, b) {
		t.Fatal("files remain")
	}
}

func TestSweepKeepsReferencedFiles(t *testing.T) {
	dir := t.TempDir()
	keep, drop := sweepName("a"), sweepName("b")
	sweepFile(t, dir, keep, 10, 48*time.Hour)
	sweepFile(t, dir, drop, 10, 48*time.Hour)
	ref := func(_ context.Context, name string) (bool, error) { return name == keep, nil }
	res, err := Sweep(context.Background(), dir, ref, SweepMinAge, sweepNow)
	if err != nil || res.Removed != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if !exists(dir, keep) || exists(dir, drop) {
		t.Fatal("wrong file removed")
	}
}

func TestSweepSkipsYoungAndForeign(t *testing.T) {
	dir := t.TempDir()
	young, old := sweepName("a"), sweepName("b")
	sweepFile(t, dir, young, 10, 23*time.Hour)
	sweepFile(t, dir, old, 10, 48*time.Hour)
	sweepFile(t, dir, "notes.txt", 10, 48*time.Hour)
	if err := os.Symlink(filepath.Join(dir, old), filepath.Join(dir, sweepName("c"))); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, sweepName("d"))
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	sweepFile(t, sub, sweepName("e"), 10, 48*time.Hour)
	// the symlink target is a real old file; only that one may go
	res, err := Sweep(context.Background(), dir, never, SweepMinAge, sweepNow)
	if err != nil {
		t.Fatal(err)
	}
	if res.Removed != 1 || exists(dir, old) {
		t.Fatalf("result %+v", res)
	}
	for _, p := range []string{young, "notes.txt", sweepName("c"), sweepName("d") + "/" + sweepName("e")} {
		if !exists(dir, p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestSweepStopsOnCheckError(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []string{"a", "b", "c"} {
		sweepFile(t, dir, sweepName(c), 10, 48*time.Hour)
	}
	boom := errors.New("boom")
	calls := 0
	ref := func(context.Context, string) (bool, error) {
		calls++
		if calls == 2 {
			return false, boom
		}
		return false, nil
	}
	res, err := Sweep(context.Background(), dir, ref, SweepMinAge, sweepNow)
	if !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
	if res.Removed != 1 || exists(dir, sweepName("a")) || !exists(dir, sweepName("b")) || !exists(dir, sweepName("c")) {
		t.Fatalf("result %+v", res)
	}
}

func TestSweepMissingDir(t *testing.T) {
	res, err := Sweep(context.Background(), filepath.Join(t.TempDir(), "none"), never, SweepMinAge, sweepNow)
	if err != nil || res != (SweepResult{}) {
		t.Fatalf("%+v %v", res, err)
	}
}

// A file whose mtime is refreshed between the listing and the removal (a
// download writing the same name) is kept.
func TestSweepKeepsFileTouchedDuringSweep(t *testing.T) {
	dir := t.TempDir()
	a := sweepName("a")
	sweepFile(t, dir, a, 10, 48*time.Hour)
	ref := func(context.Context, string) (bool, error) {
		at := sweepNow.Add(-time.Minute)
		return false, os.Chtimes(filepath.Join(dir, a), at, at)
	}
	res, err := Sweep(context.Background(), dir, ref, SweepMinAge, sweepNow)
	if err != nil || res.Removed != 0 || !exists(dir, a) {
		t.Fatalf("%+v %v", res, err)
	}
}
