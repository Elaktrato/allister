package autobackup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/settings"
)

// clock is a settable fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func newStore(t *testing.T) *settings.User {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return settings.New(d).For(1)
}

func writeBytes(_ context.Context, w io.Writer, now time.Time) error {
	_, err := io.WriteString(w, "backup "+now.UTC().Format(time.RFC3339))
	return err
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func touch(t *testing.T, path string, mod time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func TestRunWritesLocalBackupAndPrunes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Keep: 7}); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 11, 1, 3, 30, 0, 0, time.UTC)
	clk := &clock{t: start}
	touch(t, filepath.Join(dir, "allister-backup-20200101-000000-before-replace.zip"), start.AddDate(-6, 0, 0))
	touch(t, filepath.Join(dir, "allister-backup-20200101-000000.zip.part"), start.AddDate(-6, 0, 0))
	touch(t, filepath.Join(dir, "notes.txt"), start.AddDate(-6, 0, 0))
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Now: clk.Now})
	for i := range 9 {
		clk.Set(start.AddDate(0, 0, i))
		if err := r.BackupNow(ctx); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	want := []string{"allister-backup-20200101-000000-before-replace.zip"}
	for i := 2; i < 9; i++ {
		want = append(want, "allister-backup-"+start.AddDate(0, 0, i).Format("20060102-150405")+".zip")
	}
	want = append(want, "notes.txt")
	if got := names(t, dir); !slices.Equal(got, want) {
		t.Fatalf("files = %v\nwant %v", got, want)
	}
	st, err := store.BackupState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	last := start.AddDate(0, 0, 8)
	body := "backup " + last.Format(time.RFC3339)
	if !st.LastRun.Equal(last) || st.LastFile != "allister-backup-20261109-033000.zip" || st.LastSize != int64(len(body)) || st.LastError != "" {
		t.Fatalf("state = %+v", st)
	}
	b, err := os.ReadFile(filepath.Join(dir, st.LastFile))
	if err != nil || string(b) != body {
		t.Fatalf("file = %q, %v", b, err)
	}
	if r.Running() {
		t.Fatal("still running after the runs")
	}
}

func TestRunFailureKeepsOldBackups(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Keep: 1}); err != nil {
		t.Fatal(err)
	}
	old := []string{
		"allister-backup-20261101-033000.zip",
		"allister-backup-20261102-033000.zip",
		"allister-backup-20261103-033000.zip",
	}
	for _, n := range old {
		touch(t, filepath.Join(dir, n), time.Now())
	}
	now := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	boom := errors.New("disk on fire")
	failing := func(_ context.Context, w io.Writer, _ time.Time) error {
		if _, err := io.WriteString(w, "half a zip"); err != nil {
			return err
		}
		return boom
	}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: failing, Now: func() time.Time { return now }, Logf: t.Logf})
	if err := r.BackupNow(ctx); !errors.Is(err, boom) {
		t.Fatalf("BackupNow = %v, want %v", err, boom)
	}
	if got := names(t, dir); !slices.Equal(got, old) {
		t.Fatalf("files = %v, want %v", got, old)
	}
	st, err := store.BackupState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.LastRun.Equal(now) || st.LastError == "" || st.LastFile != "" || st.LastSize != 0 {
		t.Fatalf("state = %+v", st)
	}
}

func TestBackupNowRefusedWhileRunning(t *testing.T) {
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})
	blocking := func(ctx context.Context, w io.Writer, now time.Time) error {
		close(entered)
		<-release
		return writeBytes(ctx, w, now)
	}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: newStore(t), Write: blocking,
		Now: func() time.Time { return time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC) }})
	done := make(chan error, 1)
	go func() { done <- r.BackupNow(ctx) }()
	<-entered
	if !r.Running() {
		t.Fatal("Running() = false during a run")
	}
	if err := r.BackupNow(ctx); !errors.Is(err, ErrRunning) {
		t.Fatalf("second BackupNow = %v, want ErrRunning", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if r.Running() {
		t.Fatal("Running() = true after the run")
	}
}

// fakeUploader blocks every upload until release is closed.
type fakeUploader struct {
	release chan struct{}
	mu      sync.Mutex
	got     []string
}

func (u *fakeUploader) Upload(ctx context.Context, localPath, name string) error {
	select {
	case <-u.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if _, err := os.Stat(localPath); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.got = append(u.got, name)
	return nil
}

func TestBackupNowReturnsBeforeTheUpload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	up := &fakeUploader{release: make(chan struct{})}
	clk := &clock{t: time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: writeBytes, Upload: up, Now: clk.Now})
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := store.BackupState(ctx)
	if st.Upload != settings.BackupUploadPending || st.PendingUpload != "allister-backup-20261130-033000.zip" {
		t.Fatalf("state during upload = %+v", st)
	}
	// the run lock covers the local write only
	if r.Running() {
		t.Fatal("Running() = true during the upload")
	}
	close(up.release)
	waitFor(t, func() bool { st, _ := store.BackupState(ctx); return st.Upload == settings.BackupUploadOK })
	st, _ = store.BackupState(ctx)
	if st.Upload != settings.BackupUploadOK || st.PendingUpload != "" || st.UploadError != "" {
		t.Fatalf("state after upload = %+v", st)
	}
	if !slices.Equal(up.got, []string{"allister-backup-20261130-033000.zip"}) {
		t.Fatalf("uploaded %v", up.got)
	}
	cancel()
	<-runDone
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunFollowsTheScheduleAndReschedule(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	cfg := settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}
	if err := store.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clk := &clock{t: time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)}
	wrote := make(chan time.Time, 4)
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		wrote <- now
		return writeBytes(ctx, w, now)
	}
	type wait struct {
		d  time.Duration
		ch chan time.Time
	}
	waits := make(chan wait)
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Now: clk.Now,
		Location: func(context.Context) *time.Location { return time.UTC }})
	r.after = func(d time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		waits <- wait{d, ch}
		return ch
	}
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()

	w := <-waits
	if w.d != 150*time.Minute {
		t.Fatalf("first wait = %v, want 2h30m", w.d)
	}
	// a timer that fires early does not run a backup
	w.ch <- time.Time{}
	w = <-waits
	if w.d != 150*time.Minute {
		t.Fatalf("wait after an early fire = %v, want 2h30m", w.d)
	}
	slot := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	clk.Set(slot)
	w.ch <- slot
	if got := <-wrote; !got.Equal(slot) {
		t.Fatalf("backup at %v, want %v", got, slot)
	}
	w = <-waits
	if w.d != 24*time.Hour {
		t.Fatalf("wait after the run = %v, want 24h", w.d)
	}
	if got := names(t, dir); !slices.Equal(got, []string{"allister-backup-20261130-033000.zip"}) {
		t.Fatalf("files = %v", got)
	}
	// a new time of day takes effect at Reschedule
	cfg.Hour = 5
	if err := store.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	r.Reschedule()
	w = <-waits
	if w.d != 2*time.Hour {
		t.Fatalf("wait after Reschedule = %v, want 2h (05:30)", w.d)
	}
	// switched off: no timer, only Reschedule or the end wakes the loop
	cfg.Enabled = false
	if err := store.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	r.Reschedule()
	select {
	case w := <-waits:
		t.Fatalf("waiting %v while switched off", w.d)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	<-runDone
}

func TestScheduledSlotDuringAManualRunIsCovered(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)}
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls int
	var mu sync.Mutex
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		mu.Lock()
		calls++
		mu.Unlock()
		close(entered)
		<-release
		return writeBytes(ctx, w, now)
	}
	waits := make(chan time.Duration, 16)
	fire := make(chan time.Time)
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: write, Now: clk.Now,
		Location: func(context.Context) *time.Location { return time.UTC }})
	r.after = func(d time.Duration) <-chan time.Time {
		waits <- d
		return fire
	}
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	if d := <-waits; d != 30*time.Minute {
		t.Fatalf("first wait = %v", d)
	}
	manual := make(chan error, 1)
	go func() { manual <- r.BackupNow(ctx) }()
	<-entered
	slot := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	clk.Set(slot)
	fire <- slot
	// the manual run covers the slot: the loop waits for tomorrow, not now
	if d := <-waits; d != 24*time.Hour {
		t.Fatalf("wait after a slot during a manual run = %v, want 24h", d)
	}
	close(release)
	if err := <-manual; err != nil {
		t.Fatal(err)
	}
	cancel()
	<-runDone
	if calls != 1 {
		t.Fatalf("%d backups written, want 1", calls)
	}
}

// okUploader records every upload and succeeds.
type okUploader struct {
	mu  sync.Mutex
	got []string
}

func (u *okUploader) Upload(_ context.Context, _, name string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.got = append(u.got, name)
	return nil
}

func TestRunStoresStateWhenTheCallerCancelsAfterTheWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(context.Background(), settings.BackupConfig{Keep: 1}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	old := "allister-backup-20261101-033000.zip"
	touch(t, filepath.Join(dir, old), time.Now())
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		err := writeBytes(ctx, w, now)
		cancel() // the client goes away once the file is written
		return err
	}
	up := &okUploader{}
	now := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Upload: up,
		Now: func() time.Time { return now }, Logf: t.Logf})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	name := "allister-backup-20261130-033000.zip"
	if got := names(t, dir); !slices.Equal(got, []string{name}) {
		t.Fatalf("files = %v, want retention applied", got)
	}
	bg := context.Background()
	waitFor(t, func() bool { st, _ := store.BackupState(bg); return st.Upload == settings.BackupUploadOK })
	st, err := store.BackupState(bg)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastFile != name || st.LastSize == 0 || st.LastError != "" || st.PendingUpload != "" {
		t.Fatalf("state = %+v", st)
	}
}

// gateUploader blocks every upload until release is closed and records the
// order and the most uploads running at once.
type gateUploader struct {
	release chan struct{}
	mu      sync.Mutex
	started []string
	done    []string
	active  int
	most    int
}

func (u *gateUploader) Upload(ctx context.Context, _, name string) error {
	u.mu.Lock()
	u.started = append(u.started, name)
	u.active++
	u.most = max(u.most, u.active)
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.active--
		u.done = append(u.done, name)
		u.mu.Unlock()
	}()
	select {
	case <-u.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (u *gateUploader) snapshot() (started, done []string, most int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.started), slices.Clone(u.done), u.most
}

func TestScheduledSlotDuringABlockedUploadWritesItsBackup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clk := &clock{t: time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)}
	up := &gateUploader{release: make(chan struct{})}
	wrote := make(chan time.Time, 4)
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		wrote <- now
		return writeBytes(ctx, w, now)
	}
	waits := make(chan time.Duration, 16)
	fire := make(chan time.Time)
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Upload: up, Now: clk.Now,
		Location: func(context.Context) *time.Location { return time.UTC }, Logf: t.Logf})
	r.after = func(d time.Duration) <-chan time.Time {
		waits <- d
		return fire
	}
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	<-waits

	// a manual backup whose upload hangs
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	<-wrote
	first := "allister-backup-20261130-030000.zip"
	waitFor(t, func() bool { s, _, _ := up.snapshot(); return len(s) == 1 })
	if r.Running() {
		t.Fatal("Running() = true while only the upload runs")
	}

	// the scheduled slot still makes its local backup
	slot := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	clk.Set(slot)
	fire <- slot
	if got := <-wrote; !got.Equal(slot) {
		t.Fatalf("scheduled backup at %v", got)
	}
	second := "allister-backup-20261130-033000.zip"
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(dir, second)); return err == nil && !r.Running() })

	// a third backup supersedes the second, which has not started uploading
	clk.Set(slot.Add(time.Hour))
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	<-wrote
	third := "allister-backup-20261130-043000.zip"
	if s, _, _ := up.snapshot(); !slices.Equal(s, []string{first}) {
		t.Fatalf("uploads started while the first hangs: %v", s)
	}
	close(up.release)
	waitFor(t, func() bool { _, d, _ := up.snapshot(); return len(d) == 2 })
	started, _, most := up.snapshot()
	if !slices.Equal(started, []string{first, third}) || most != 1 {
		t.Fatalf("uploads %v, most at once %d; want [%s %s] one at a time", started, most, first, third)
	}
	waitFor(t, func() bool { st, _ := store.BackupState(ctx); return st.Upload == settings.BackupUploadOK })
	if st, _ := store.BackupState(ctx); st.PendingUpload != "" || st.LastFile != third {
		t.Fatalf("state = %+v", st)
	}
	cancel()
	<-runDone
}

func TestRunKeepsPartFilesBeingWritten(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := newStore(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		if now.Hour() == 1 { // the safety backup blocks
			close(entered)
			<-release
		}
		return writeBytes(ctx, w, now)
	}
	// a clock far ahead of the files' real modification times
	clk := &clock{t: time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Now: clk.Now, Logf: t.Logf})
	type result struct {
		name string
		err  error
	}
	safety := make(chan result, 1)
	go func() {
		n, _, err := r.WriteLocal(ctx, "-before-replace")
		safety <- result{n, err}
	}()
	<-entered
	part := filepath.Join(dir, "allister-backup-20300101-010000-before-replace.zip.part")
	stale := filepath.Join(dir, "allister-backup-20200101-000000.zip.part")
	touch(t, stale, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	clk.Set(time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("the .part being written was removed: %v", err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale .part kept: %v", err)
	}
	close(release)
	res := <-safety
	if res.err != nil || res.name != "allister-backup-20300101-010000-before-replace.zip" {
		t.Fatalf("WriteLocal = %q, %v", res.name, res.err)
	}
}

// Run's resumeUpload may see the pending upload of a backup BackupNow has
// already queued: the same file must not upload twice.
func TestResumeUploadAfterBackupNowDoesNotUploadTwice(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	up := &fakeUploader{release: make(chan struct{})}
	clk := &clock{t: time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: writeBytes, Upload: up, Now: clk.Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	r.resumeUpload(ctx) // the state still names the file as pending
	r.queueUpload(ctx, "allister-backup-20261130-033000.zip")
	close(up.release)
	waitFor(t, func() bool { st, _ := store.BackupState(ctx); return st.Upload == settings.BackupUploadOK })
	r.uploads.Wait()
	up.mu.Lock()
	defer up.mu.Unlock()
	if !slices.Equal(up.got, []string{"allister-backup-20261130-033000.zip"}) {
		t.Fatalf("uploaded %v", up.got)
	}
}
