package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

// backupNotes records the runner's notifications as "title | message".
type backupNotes struct {
	mu  sync.Mutex
	got []string
}

func (n *backupNotes) notify(title, message string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.got = append(n.got, title+" | "+message)
}

func (n *backupNotes) list() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.got...)
}

// A failed local backup notifies with the error stored in the state, on
// every run.
func TestBackupFailureNotifies(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	failing := func(context.Context, io.Writer, time.Time) error { return errors.New("disk on fire") }
	n := &backupNotes{}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: failing, Now: (&clock{t: uploadStart}).Now,
		Logf: t.Logf, Notify: n.notify})
	for range 2 {
		if err := r.BackupNow(ctx); err == nil {
			t.Fatal("BackupNow succeeded")
		}
	}
	st, _ := store.BackupState(ctx)
	want := "Backup failed | " + st.LastError
	if got := n.list(); fmt.Sprint(got) != fmt.Sprint([]string{want, want}) || st.LastError == "" {
		t.Fatalf("notes %q, want twice %q", got, want)
	}
}

func TestUploadFailureNotifies(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 1)
	dir := t.TempDir()
	mt := newMemTarget()
	mt.putErr = errors.New("WebDAV PUT x: HTTP 507")
	n := &backupNotes{}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt),
		Now: (&clock{t: uploadStart}).Now, Notify: n.notify})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	r.uploads.Wait()
	st, _ := store.BackupState(ctx)
	if got := n.list(); fmt.Sprint(got) != fmt.Sprint([]string{"Backup failed | " + st.UploadError}) {
		t.Fatalf("notes %q (state %+v)", got, st)
	}
}

func TestPendingUploadGoneNotifies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := webdavConfig(t, 7)
	dir := t.TempDir()
	if err := store.SetBackupState(ctx, settings.BackupState{LastFile: uploadName, Upload: settings.BackupUploadPending, PendingUpload: uploadName}); err != nil {
		t.Fatal(err)
	}
	n := &backupNotes{}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, newMemTarget()),
		Now: (&clock{t: uploadStart}).Now, Notify: n.notify})
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	waitUpload(t, store, settings.BackupUploadFailed)
	waitFor(t, func() bool { return len(n.list()) > 0 })
	cancel()
	<-runDone
	if got := n.list(); fmt.Sprint(got) != fmt.Sprint([]string{"Backup failed | " + msgFileGone}) {
		t.Fatalf("notes %q", got)
	}
}

// Success and a remote retention note say nothing.
func TestBackupSuccessAndRetentionNoteDoNotNotify(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 1)
	dir := t.TempDir()
	mt := newMemTarget("allister-backup-20261129-033000.zip")
	mt.deleteErr = errors.New("WebDAV DELETE x: HTTP 403: access denied")
	n := &backupNotes{}
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt),
		Now: (&clock{t: uploadStart}).Now, Notify: n.notify})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	r.uploads.Wait()
	st, _ := store.BackupState(ctx)
	if st.Upload != settings.BackupUploadOK || st.UploadError == "" {
		t.Fatalf("no retention note: %+v", st)
	}
	if got := n.list(); len(got) != 0 {
		t.Fatalf("notified %q", got)
	}
}

// A local retention failure (the backup is written, old files stay) is a
// failure worth a notification, with the note stored in the state.
func TestLocalRetentionFailureNotifies(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	if err := store.Set(ctx, "backup.config", `{"Keep":0}`); err != nil { // unreachable through SetBackupConfig
		t.Fatal(err)
	}
	n := &backupNotes{}
	r := New(Deps{UserID: 1, Dir: t.TempDir(), Settings: store, Write: writeBytes, Now: (&clock{t: uploadStart}).Now,
		Logf: t.Logf, Notify: n.notify})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := store.BackupState(ctx)
	if st.LastFile == "" || !strings.HasPrefix(st.LastError, "retention: ") {
		t.Fatalf("state %+v, want a written backup with a retention note", st)
	}
	if got := n.list(); fmt.Sprint(got) != fmt.Sprint([]string{"Backup failed | " + st.LastError}) {
		t.Fatalf("notes %q", got)
	}
}
