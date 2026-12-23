package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/settings"
)

func TestUserDir(t *testing.T) {
	root := filepath.FromSlash("/b")
	for _, c := range []struct {
		name string
		id   int64
		want string
	}{
		{"", 1, root},
		{"Owner", 1, root},
		{"..", 1, root},
		{"anna", 2, filepath.Join(root, "anna")},
		{"carol.b-2_x", 7, filepath.Join(root, "carol.b-2_x")},
	} {
		got, err := UserDir(root, c.name, c.id)
		if err != nil || got != c.want {
			t.Errorf("UserDir(%q, %q, %d) = %q, %v; want %q", root, c.name, c.id, got, err, c.want)
		}
	}
	for _, c := range []struct {
		root, name string
		id         int64
	}{
		{root, "", 2}, {root, "..", 2}, {root, ".x", 2}, {root, ".deleted-2-anna", 2},
		{root, "a/b", 2}, {root, `a\b`, 2}, {root, "an na", 2}, {root, "../anna", 2},
		{root, "anna", 0}, {root, "anna", -1}, {"", "anna", 2}, {"", "", 1},
	} {
		if got, err := UserDir(c.root, c.name, c.id); !errors.Is(err, ErrNoFolder) {
			t.Errorf("UserDir(%q, %q, %d) = %q, %v; want ErrNoFolder", c.root, c.name, c.id, got, err)
		}
	}
}

func TestSetAside(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "anna"), 0o750); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(root, "anna", "allister-backup-20261201-000000.zip"), time.Now())
	touch(t, filepath.Join(root, "allister-backup-20261201-000000.zip"), time.Now())
	if err := SetAside(root, "anna", 2); err != nil {
		t.Fatal(err)
	}
	if got := names(t, root); !slices.Equal(got, []string{".deleted-2-anna", "allister-backup-20261201-000000.zip"}) {
		t.Fatalf("root = %v", got)
	}
	if got := names(t, filepath.Join(root, ".deleted-2-anna")); !slices.Equal(got, []string{"allister-backup-20261201-000000.zip"}) {
		t.Fatalf("set aside = %v", got)
	}
	// a missing folder is nothing to set aside
	if err := SetAside(root, "bob", 3); err != nil {
		t.Fatalf("missing folder: %v", err)
	}
	// the root and an invalid name are never moved
	for _, c := range []struct {
		name string
		id   int64
	}{{"Owner", 1}, {"", 1}, {"..", 2}, {".deleted-2-anna", 4}, {"anna", 0}} {
		if err := SetAside(root, c.name, c.id); !errors.Is(err, ErrNoFolder) {
			t.Errorf("SetAside(%q, %d) = %v; want ErrNoFolder", c.name, c.id, err)
		}
	}
	if got := names(t, root); !slices.Equal(got, []string{".deleted-2-anna", "allister-backup-20261201-000000.zip"}) {
		t.Fatalf("root after refusals = %v", got)
	}
	// an existing set-aside folder is never overwritten
	if err := os.Mkdir(filepath.Join(root, "anna"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := SetAside(root, "anna", 2); err == nil {
		t.Fatal("SetAside over an existing set-aside folder succeeded")
	}
	if got := names(t, filepath.Join(root, ".deleted-2-anna")); !slices.Equal(got, []string{"allister-backup-20261201-000000.zip"}) {
		t.Fatalf("set aside after refusal = %v", got)
	}
}

// runnersEnv is a Runners over a temp BACKUP_DIR with users 1 ("Owner"),
// 2 ("anna") and 3 ("carol"); Users lists 1 and 2 only (3 is created later).
type runnersEnv struct {
	root  string
	rs    *Runners
	store *settings.Store
	mu    sync.Mutex
	users []int64
	write func(userID int64) func(context.Context, io.Writer, time.Time) error
}

func newRunnersEnv(t *testing.T) *runnersEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, id := range []int64{2, 3} {
		if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (?, '2026-12-07T00:00:00Z')`, id); err != nil {
			t.Fatal(err)
		}
	}
	e := &runnersEnv{root: t.TempDir(), store: settings.New(d), users: []int64{1, 2}}
	e.write = func(int64) func(context.Context, io.Writer, time.Time) error { return writeBytes }
	usernames := map[int64]string{1: "Owner", 2: "anna", 3: "carol"}
	e.rs = NewRunners(RunnersDeps{
		Dir: e.root,
		Users: func(context.Context) ([]int64, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return slices.Clone(e.users), nil
		},
		Username: func(_ context.Context, id int64) (string, error) {
			if n, ok := usernames[id]; ok {
				return n, nil
			}
			return "", fmt.Errorf("no user %d", id)
		},
		Runner: func(uid int64, dir string) Deps {
			return Deps{UserID: uid, Settings: e.store.For(uid), Write: e.write(uid), Upload: &dirUploader{dir: dir, user: uid}, Logf: t.Logf}
		},
		Logf: t.Logf,
	})
	return e
}

// dirUploader is an Uploader that names its folder and user as its target
// and records nothing (its runners have no target enabled).
type dirUploader struct { //nolint:errname // a fake Uploader that names its target through the error it returns
	dir  string
	user int64
}

func (u *dirUploader) Enabled(context.Context) (bool, error)            { return false, nil }
func (u *dirUploader) Upload(context.Context, string, string) error     { return nil }
func (u *dirUploader) ConfiguredTarget(context.Context) (Target, error) { return nil, u }
func (u *dirUploader) Error() string                                    { return fmt.Sprintf("user %d in %s", u.user, u.dir) }

// start runs e.rs.Run until the test ends and returns a stop that cancels
// it and waits for it.
func (e *runnersEnv) start(t *testing.T) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.rs.Run(ctx); close(done) }()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return")
		}
	}
	t.Cleanup(stop)
	return ctx, stop
}

func zips(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".zip") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestRunnersStartEveryUser(t *testing.T) {
	e := newRunnersEnv(t)
	ctx, _ := e.start(t)
	r2, err := e.rs.For(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := e.rs.For(ctx, 2); err != nil || again != r2 {
		t.Fatalf("For(2) again = %p, %v; want %p", again, err, r2)
	}
	if r2.UserID() != 2 {
		t.Fatalf("For(2).UserID() = %d", r2.UserID())
	}
	if err := r2.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := zips(t, filepath.Join(e.root, "anna")); len(got) != 1 {
		t.Fatalf("anna's folder = %v", got)
	}
	if got := zips(t, e.root); len(got) != 0 {
		t.Fatalf("root after anna's backup = %v", got)
	}
	r1, err := e.rs.For(ctx, 1)
	if err != nil || r1 == r2 {
		t.Fatalf("For(1) = %p, %v", r1, err)
	}
	if err := r1.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := zips(t, e.root); len(got) != 1 {
		t.Fatalf("root after the admin's backup = %v", got)
	}
	// a user created after Run started gets a runner on first use
	r3, err := e.rs.For(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := r3.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	if got := zips(t, filepath.Join(e.root, "carol")); len(got) != 1 {
		t.Fatalf("carol's folder = %v", got)
	}
	if got := zips(t, filepath.Join(e.root, "anna")); len(got) != 1 {
		t.Fatalf("anna's folder after carol's backup = %v", got)
	}
	// no user, an unknown user: no runner, no folder
	for _, id := range []int64{0, -1} {
		if _, err := e.rs.For(ctx, id); !errors.Is(err, ErrNoFolder) {
			t.Errorf("For(%d) = %v; want ErrNoFolder", id, err)
		}
	}
	if _, err := e.rs.For(ctx, 9); err == nil {
		t.Error("For(9) of an unknown user succeeded")
	}
	// the safety backup goes to the user's folder, outside retention
	name, err := e.rs.SafetyBackup(ctx, 2)
	if err != nil || !strings.HasSuffix(name, "-before-replace.zip") {
		t.Fatalf("SafetyBackup(2) = %q, %v", name, err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "anna", name)); err != nil {
		t.Fatalf("safety backup: %v", err)
	}
	// each user's target is their own runner's
	for _, id := range []int64{1, 2} {
		dir := e.root
		if id == 2 {
			dir = filepath.Join(e.root, "anna")
		}
		if _, err := e.rs.ConfiguredTarget(ctx, id); err == nil || err.Error() != fmt.Sprintf("user %d in %s", id, dir) {
			t.Errorf("ConfiguredTarget(%d) = %v", id, err)
		}
	}
}

func TestRunnersWriteOneAtATime(t *testing.T) {
	e := newRunnersEnv(t)
	entered := make(chan int64, 2)
	release := make(chan struct{})
	var mu sync.Mutex
	cur, peak := 0, 0
	e.write = func(uid int64) func(context.Context, io.Writer, time.Time) error {
		return func(ctx context.Context, w io.Writer, now time.Time) error {
			mu.Lock()
			cur++
			peak = max(peak, cur)
			mu.Unlock()
			entered <- uid
			<-release
			mu.Lock()
			cur--
			mu.Unlock()
			return writeBytes(ctx, w, now)
		}
	}
	ctx, _ := e.start(t)
	errs := make(chan error, 2)
	for _, id := range []int64{1, 2} {
		r, err := e.rs.For(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		go func() { errs <- r.BackupNow(ctx) }()
	}
	<-entered
	select {
	case id := <-entered:
		t.Errorf("user %d's backup was written while another one was", id)
	case <-time.After(100 * time.Millisecond):
	}
	release <- struct{}{}
	release <- struct{}{}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if peak != 1 {
		t.Fatalf("%d backups written at once", peak)
	}
	if got := zips(t, e.root); len(got) != 1 {
		t.Fatalf("root = %v", got)
	}
	if got := zips(t, filepath.Join(e.root, "anna")); len(got) != 1 {
		t.Fatalf("anna's folder = %v", got)
	}
}

func TestForgetStopsTheRunner(t *testing.T) {
	e := newRunnersEnv(t)
	ctx, stop := e.start(t)
	old, err := e.rs.For(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	e.rs.mu.Lock()
	ent := e.rs.runners[2]
	e.rs.mu.Unlock()
	e.rs.Forget(2)
	select {
	case <-ent.done:
	default:
		t.Fatal("the forgotten runner's Run has not returned")
	}
	if err := old.BackupNow(ctx); !errors.Is(err, ErrStopped) {
		t.Fatalf("BackupNow on the forgotten runner = %v; want ErrStopped", err)
	}
	if _, _, err := old.WriteLocal(ctx, "-before-replace"); !errors.Is(err, ErrStopped) {
		t.Fatalf("WriteLocal on the forgotten runner = %v; want ErrStopped", err)
	}
	if _, err := os.Stat(filepath.Join(e.root, "anna")); !os.IsNotExist(err) {
		t.Fatalf("the forgotten runner made a folder: %v", err)
	}
	fresh, err := e.rs.For(ctx, 2)
	if err != nil || fresh == old {
		t.Fatalf("For(2) after Forget = %p, %v (old %p)", fresh, err, old)
	}
	e.rs.Forget(42) // nothing to forget
	stop()          // Run returns: the forgotten runner is no longer waited on
}

func TestForgetWaitsForTheRunningBackup(t *testing.T) {
	e := newRunnersEnv(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	e.write = func(uid int64) func(context.Context, io.Writer, time.Time) error {
		return func(ctx context.Context, w io.Writer, now time.Time) error {
			close(entered)
			<-release
			return writeBytes(ctx, w, now)
		}
	}
	ctx, _ := e.start(t)
	r, err := e.rs.For(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- r.BackupNow(ctx) }()
	<-entered
	forgot := make(chan struct{})
	go func() { e.rs.Forget(2); close(forgot) }()
	select {
	case <-forgot:
		t.Fatal("Forget returned while the backup was being written")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-forgot:
	case <-time.After(5 * time.Second):
		t.Fatal("Forget did not return after the backup")
	}
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	// once Forget returned, the folder can be set aside: nothing writes there
	if err := SetAside(e.root, "anna", 2); err != nil {
		t.Fatal(err)
	}
	if got := zips(t, filepath.Join(e.root, ".deleted-2-anna")); len(got) != 1 {
		t.Fatalf("set aside = %v", got)
	}
	if _, err := os.Stat(filepath.Join(e.root, "anna")); !os.IsNotExist(err) {
		t.Fatalf("anna's folder after SetAside: %v", err)
	}
}

func TestRootRetentionIgnoresUserFolders(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store := newStore(t)
	if err := store.SetBackupConfig(ctx, settings.BackupConfig{Keep: 2}); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sub := []string{"anna", ".deleted-3-bob"}
	for _, d := range sub {
		if err := os.Mkdir(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			touch(t, filepath.Join(root, d, fileName(old.AddDate(0, 0, i), "")), old)
			touch(t, filepath.Join(root, d, fileName(old.AddDate(0, 0, i), "")+partSuffix), old)
		}
	}
	for i := range 3 {
		touch(t, filepath.Join(root, fileName(old.AddDate(0, 0, i), "")), old)
	}
	clk := &clock{t: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)}
	r := New(Deps{UserID: 1, Dir: root, Settings: store, Write: writeBytes, Now: clk.Now})
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{fileName(old.AddDate(0, 0, 2), ""), fileName(clk.Now(), "")}
	if got := zips(t, root); !slices.Equal(got, want) {
		t.Fatalf("root = %v; want %v", got, want)
	}
	for _, d := range sub {
		if got := names(t, filepath.Join(root, d)); len(got) != 6 {
			t.Errorf("%s = %v; want its 3 backups and 3 .part files", d, got)
		}
	}
}
