package autobackup

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

// fakeTimers hands each wait of Run to the test.
type fakeTimers struct {
	waits chan fakeWait
}

type fakeWait struct {
	d  time.Duration
	ch chan time.Time
}

func (f *fakeTimers) after(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	f.waits <- fakeWait{d, ch}
	return ch
}

func TestRunRecomputesTheSlotWhenTheZoneChanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}
	var zmu sync.Mutex
	zone := time.UTC
	wrote := make(chan time.Time, 4)
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		wrote <- now
		return writeBytes(ctx, w, now)
	}
	tm := &fakeTimers{waits: make(chan fakeWait)}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: write, Now: clk.Now, Logf: t.Logf,
		Location: func(context.Context) *time.Location { zmu.Lock(); defer zmu.Unlock(); return zone }})
	r.after = tm.after
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()

	w := <-tm.waits
	if w.d != 210*time.Minute {
		t.Fatalf("first wait = %v, want 3h30m (03:30 UTC)", w.d)
	}
	// the zone changes to UTC+2 without a Reschedule: 03:30 there is 01:30 UTC
	zmu.Lock()
	zone = time.FixedZone("UTC+2", 2*60*60)
	zmu.Unlock()
	old := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	clk.Set(old)
	w.ch <- old
	w = <-tm.waits
	select {
	case at := <-wrote:
		t.Fatalf("backup at the old instant %v", at)
	default:
	}
	if w.d != 22*time.Hour {
		t.Fatalf("wait after the old instant = %v, want 22h (01:30 UTC tomorrow)", w.d)
	}
	slot := time.Date(2026, 12, 1, 1, 30, 0, 0, time.UTC)
	clk.Set(slot)
	w.ch <- slot
	if got := <-wrote; !got.Equal(slot) {
		t.Fatalf("backup at %v, want %v", got, slot)
	}
	cancel()
	go func() {
		for range tm.waits {
		}
	}()
	<-runDone
}

func TestResumeUploadKeepsThePendingUploadOnAConfigReadError(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	dir := t.TempDir()
	name := "allister-backup-20261130-033000.zip"
	touch(t, filepath.Join(dir, name), time.Now())
	pending := settings.BackupState{LastFile: name, Upload: settings.BackupUploadPending, PendingUpload: name}
	if err := store.SetBackupState(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "backup.config", "{not json"); err != nil {
		t.Fatal(err)
	}
	var logged []string
	var lmu sync.Mutex
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: NewUploader(store, dir, nil),
		Logf: func(f string, a ...any) { lmu.Lock(); defer lmu.Unlock(); logged = append(logged, f) }})
	r.resumeUpload(ctx)
	r.uploads.Wait()
	st, err := store.BackupState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st != pending {
		t.Fatalf("state = %+v, want the pending upload kept", st)
	}
	if len(logged) == 0 {
		t.Fatal("the read error was not logged")
	}
}

func TestRunCutOffByShutdownIsNotRecorded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	dir := t.TempDir()
	write := func(ctx context.Context, w io.Writer, _ time.Time) error {
		if _, err := io.WriteString(w, "half"); err != nil {
			return err
		}
		cancel() // shutdown during the write
		return ctx.Err()
	}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Logf: t.Logf,
		Now: func() time.Time { return time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC) }})
	if err := r.BackupNow(ctx); err == nil {
		t.Fatal("BackupNow = nil")
	}
	st, err := store.BackupState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !st.LastRun.IsZero() || st.LastError != "" {
		t.Fatalf("state = %+v, want nothing recorded", st)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Fatalf("files = %v", got)
	}
}

func TestHoldBlocksBackupsUntilReleased(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	clk := &clock{t: time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)}
	wrote := make(chan time.Time, 4)
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		wrote <- now
		return writeBytes(ctx, w, now)
	}
	waits := make(chan time.Duration, 64)
	fire := make(chan time.Time, 1)
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: write, Now: clk.Now, Logf: t.Logf,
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
	if err := r.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := r.Hold(); err != ErrHeld {
		t.Fatalf("second Hold = %v, want ErrHeld", err)
	}
	if err := r.BackupNow(ctx); err != ErrHeld {
		t.Fatalf("BackupNow while held = %v, want ErrHeld", err)
	}
	if r.Running() {
		t.Fatal("Running() = true while only held")
	}
	// the slot passes while held: it waits, without spinning
	slot := time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)
	clk.Set(slot)
	fire <- slot
	time.Sleep(50 * time.Millisecond)
	select {
	case at := <-wrote:
		t.Fatalf("backup at %v while held", at)
	default:
	}
	if n := len(waits); n != 0 {
		t.Fatalf("%d waits while held, want none", n)
	}
	// released: the held slot runs at once (later than planned), although
	// the backups never ran before
	clk.Set(slot.Add(10 * time.Minute))
	r.Release()
	if got := <-wrote; !got.Equal(slot.Add(10 * time.Minute)) {
		t.Fatalf("backup at %v", got)
	}
	waitFor(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "allister-backup-20261130-034000.zip"))
		return err == nil && !r.Running()
	})
	if err := r.Hold(); err != nil {
		t.Fatalf("Hold after the run = %v", err)
	}
	r.Release()
	cancel()
	<-runDone
}

// A zone change followed by Reschedule (what saving the time zone and a
// replace restore do) moves the slot even when an earlier run is stored:
// nothing runs at the old instant.
func TestRunZoneChangeWithAStoredLastRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Enabled: true, Hour: 3, Minute: 30, Keep: 7}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBackupState(ctx, settings.BackupState{LastRun: time.Date(2026, 11, 29, 3, 30, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}
	var zmu sync.Mutex
	zone := time.UTC
	wrote := make(chan time.Time, 4)
	write := func(ctx context.Context, w io.Writer, now time.Time) error {
		wrote <- now
		return writeBytes(ctx, w, now)
	}
	tm := &fakeTimers{waits: make(chan fakeWait)}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: write, Now: clk.Now, Logf: t.Logf,
		Location: func(context.Context) *time.Location { zmu.Lock(); defer zmu.Unlock(); return zone }})
	r.after = tm.after
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	if w := <-tm.waits; w.d != 210*time.Minute {
		t.Fatalf("first wait = %v, want 3h30m", w.d)
	}
	zmu.Lock()
	zone = time.FixedZone("UTC+2", 2*60*60)
	zmu.Unlock()
	clk.Set(time.Date(2026, 11, 30, 0, 5, 0, 0, time.UTC))
	r.Reschedule()
	w := <-tm.waits
	if w.d != 85*time.Minute {
		t.Fatalf("wait after the zone change = %v, want 1h25m (01:30 UTC)", w.d)
	}
	slot := time.Date(2026, 11, 30, 1, 30, 0, 0, time.UTC)
	clk.Set(slot)
	w.ch <- slot
	if got := <-wrote; !got.Equal(slot) {
		t.Fatalf("backup at %v, want %v", got, slot)
	}
	cancel()
	go func() {
		for range tm.waits {
		}
	}()
	<-runDone
}
