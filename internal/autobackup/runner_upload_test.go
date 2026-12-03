package autobackup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/settings"
)

// memTarget is an in-memory Target.
type memTarget struct {
	mu        sync.Mutex
	files     map[string][]byte
	putErr    error
	deleteErr error
	puts      int
	deletes   []string
}

func newMemTarget(names ...string) *memTarget {
	m := &memTarget{files: map[string][]byte{}}
	for _, n := range names {
		m.files[n] = []byte("old " + n)
	}
	return m
}

func (m *memTarget) Put(_ context.Context, name string, r io.Reader, size int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.puts++
	if m.putErr != nil {
		return m.putErr
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if int64(len(b)) != size {
		return errors.New("size does not match the body")
	}
	m.files[name] = b
	return nil
}

func (m *memTarget) List(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for n := range m.files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memTarget) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletes = append(m.deletes, name)
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.files, name)
	return nil
}

func (m *memTarget) names() []string {
	n, _ := m.List(context.Background())
	return n
}

func (m *memTarget) get(name string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[name]
	return b, ok
}

// webdavConfig stores a complete WebDAV target with keep and returns the
// store.
func webdavConfig(t *testing.T, keep int) *settings.User {
	t.Helper()
	ctx := context.Background()
	store := newStore(t)
	cfg := settings.BackupConfig{Keep: keep, Target: settings.BackupTargetWebDAV, WebDAVURL: "https://dav.example.com/backups", WebDAVUser: "me"}
	if err := store.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBackupSecret(ctx, "webdav_password", "dav-secret"); err != nil {
		t.Fatal(err)
	}
	return store
}

// uploaderTo returns an uploader over store that hands every upload to mt.
func uploaderTo(store *settings.User, dir string, mt *memTarget) *TargetUploader {
	u := NewUploader(store, dir, nil)
	u.newTarget = func(settings.BackupConfig, string) Target { return mt }
	return u
}

var uploadStart = time.Date(2026, 11, 30, 3, 30, 0, 0, time.UTC)

const uploadName = "allister-backup-20261130-033000.zip"

func waitUpload(t *testing.T, store *settings.User, want string) settings.BackupState {
	t.Helper()
	waitFor(t, func() bool { st, _ := store.BackupState(context.Background()); return st.Upload == want })
	st, _ := store.BackupState(context.Background())
	return st
}

func TestUploadAfterRun(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 2)
	dir := t.TempDir()
	mt := newMemTarget(
		"allister-backup-20261127-033000.zip",
		"allister-backup-20261128-033000.zip.enc",
		"allister-backup-20261129-033000.zip",
		"allister-backup-20200101-000000-before-replace.zip",
		"allister-backup-20200101-000000.zip.part",
		"notes.txt",
	)
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st := waitUpload(t, store, settings.BackupUploadOK)
	if st.PendingUpload != "" || st.UploadError != "" {
		t.Fatalf("state = %+v", st)
	}
	local, err := os.ReadFile(filepath.Join(dir, uploadName))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := mt.get(uploadName); !ok || !bytes.Equal(got, local) {
		t.Fatalf("remote copy = %q, %v; want the local bytes", got, ok)
	}
	want := []string{
		"allister-backup-20200101-000000-before-replace.zip",
		"allister-backup-20200101-000000.zip.part",
		"allister-backup-20261129-033000.zip",
		uploadName,
		"notes.txt",
	}
	if got := mt.names(); !slices.Equal(got, want) {
		t.Fatalf("remote after retention = %v, want %v", got, want)
	}
}

func TestUploadEncryptedWhenPasswordSet(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 7)
	if err := store.SetBackupSecret(ctx, "password", "backup-pass"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mt := newMemTarget()
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	waitUpload(t, store, settings.BackupUploadOK)
	if got := mt.names(); !slices.Equal(got, []string{uploadName + ".enc"}) {
		t.Fatalf("remote = %v", got)
	}
	enc, _ := mt.get(uploadName + ".enc")
	var plain bytes.Buffer
	if err := Decrypt(&plain, bytes.NewReader(enc), "backup-pass"); err != nil {
		t.Fatal(err)
	}
	local, err := os.ReadFile(filepath.Join(dir, uploadName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain.Bytes(), local) {
		t.Fatal("decrypted upload differs from the local backup")
	}
	// the temporary encrypted file is gone; the local backup stays plain
	if got := names(t, dir); !slices.Equal(got, []string{uploadName}) {
		t.Fatalf("backup folder = %v", got)
	}
}

func TestUploadFailureKeepsRemote(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 1)
	dir := t.TempDir()
	old := []string{"allister-backup-20261128-033000.zip", "allister-backup-20261129-033000.zip"}
	mt := newMemTarget(old...)
	mt.putErr = errors.New("WebDAV PUT x: HTTP 507")
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st := waitUpload(t, store, settings.BackupUploadFailed)
	if !strings.Contains(st.UploadError, "HTTP 507") || st.PendingUpload != "" {
		t.Fatalf("state = %+v", st)
	}
	if got := mt.names(); !slices.Equal(got, old) || len(mt.deletes) != 0 {
		t.Fatalf("remote = %v, deletes %v", got, mt.deletes)
	}
}

func TestUploadRemoteRetentionFailureStillOK(t *testing.T) {
	ctx := context.Background()
	store := webdavConfig(t, 1)
	dir := t.TempDir()
	mt := newMemTarget("allister-backup-20261129-033000.zip")
	mt.deleteErr = errors.New("WebDAV DELETE x: HTTP 403: access denied")
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st := waitUpload(t, store, settings.BackupUploadOK)
	if !strings.Contains(st.UploadError, "access denied") || st.PendingUpload != "" {
		t.Fatalf("state = %+v", st)
	}
	if _, ok := mt.get(uploadName); !ok {
		t.Fatal("the new backup is missing remotely")
	}
}

func TestUploadNotConfigured(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		cfg    settings.BackupConfig
		secret map[string]string
	}{
		{"webdav without URL", settings.BackupConfig{Keep: 7, Target: settings.BackupTargetWebDAV}, map[string]string{"webdav_password": "p"}},
		{"webdav without password", settings.BackupConfig{Keep: 7, Target: settings.BackupTargetWebDAV, WebDAVURL: "https://dav.example.com/"}, nil},
		{"s3 without bucket", settings.BackupConfig{Keep: 7, Target: settings.BackupTargetS3, S3Endpoint: "https://s3.example.com", S3AccessKey: "AK"}, map[string]string{"s3_secret_key": "sk"}},
		{"s3 without access key", settings.BackupConfig{Keep: 7, Target: settings.BackupTargetS3, S3Endpoint: "https://s3.example.com", S3Bucket: "b"}, map[string]string{"s3_secret_key": "sk"}},
		{"s3 without secret key", settings.BackupConfig{Keep: 7, Target: settings.BackupTargetS3, S3Endpoint: "https://s3.example.com", S3Bucket: "b", S3AccessKey: "AK"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			if err := store.SetBackupConfig(ctx, tc.cfg); err != nil {
				t.Fatal(err)
			}
			for k, v := range tc.secret {
				if err := store.SetBackupSecret(ctx, k, v); err != nil {
					t.Fatal(err)
				}
			}
			dir := t.TempDir()
			u := NewUploader(store, dir, nil)
			called := false
			u.newTarget = func(settings.BackupConfig, string) Target { called = true; return newMemTarget() }
			r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: u, Now: (&clock{t: uploadStart}).Now})
			if err := r.BackupNow(ctx); err != nil {
				t.Fatal(err)
			}
			st := waitUpload(t, store, settings.BackupUploadFailed)
			if st.UploadError != "The backup target is not fully set up." || called {
				t.Fatalf("state = %+v, target built %v", st, called)
			}
		})
	}
}

func TestNoUploadWithoutTarget(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	dir := t.TempDir()
	mt := newMemTarget()
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := store.BackupState(ctx)
	if st.Upload != "" || st.PendingUpload != "" || st.LastFile != uploadName {
		t.Fatalf("state = %+v", st)
	}
	time.Sleep(20 * time.Millisecond)
	if mt.puts != 0 {
		t.Fatal("uploaded without a target")
	}
}

func TestPendingUploadRetriedOnStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := webdavConfig(t, 7)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, uploadName), []byte("left over"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBackupState(ctx, settings.BackupState{LastFile: uploadName, Upload: settings.BackupUploadPending, PendingUpload: uploadName}); err != nil {
		t.Fatal(err)
	}
	mt := newMemTarget()
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	st := waitUpload(t, store, settings.BackupUploadOK)
	if st.PendingUpload != "" {
		t.Fatalf("state = %+v", st)
	}
	if got, _ := mt.get(uploadName); string(got) != "left over" {
		t.Fatalf("remote = %q", got)
	}
	cancel()
	<-runDone
	if mt.puts != 1 {
		t.Fatalf("puts = %d, want 1", mt.puts)
	}
}

func TestPendingUploadGoneOnStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := webdavConfig(t, 7)
	dir := t.TempDir()
	if err := store.SetBackupState(ctx, settings.BackupState{LastFile: uploadName, Upload: settings.BackupUploadPending, PendingUpload: uploadName}); err != nil {
		t.Fatal(err)
	}
	mt := newMemTarget()
	r := New(Deps{UserID: 1, Dir: dir, Settings: store, Write: writeBytes, Upload: uploaderTo(store, dir, mt), Now: (&clock{t: uploadStart}).Now})
	runDone := make(chan struct{})
	go func() { r.Run(ctx); close(runDone) }()
	st := waitUpload(t, store, settings.BackupUploadFailed)
	if st.PendingUpload != "" || st.UploadError != "The backup file to upload no longer exists." {
		t.Fatalf("state = %+v", st)
	}
	cancel()
	<-runDone
	if mt.puts != 0 {
		t.Fatalf("puts = %d", mt.puts)
	}
}
