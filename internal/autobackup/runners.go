package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/allister/allister/internal/auth"
)

// ErrNoFolder is returned for a user who has no backup folder: no user, an
// invalid username, no backup folder at all, or (by SetAside) the admin,
// whose folder is the root.
var ErrNoFolder = errors.New("autobackup: the user has no backup folder")

// setAsidePrefix starts the name of a deleted user's folder. A username
// cannot start with a dot, so no user's folder ever has it.
const setAsidePrefix = ".deleted-"

// UserDir is the automatic backup folder of a user under root (BACKUP_DIR):
// root itself for the admin (user 1), whatever the username, and
// root/<username> for everyone else. A username that is not valid, or that
// would leave root, is ErrNoFolder.
func UserDir(root, username string, userID int64) (string, error) {
	if root == "" || userID <= 0 {
		return "", ErrNoFolder
	}
	root = filepath.Clean(root)
	if userID == auth.OwnerID {
		return root, nil
	}
	if auth.ValidUsername(username) != nil || !filepath.IsLocal(username) || filepath.Base(username) != username {
		return "", ErrNoFolder
	}
	dir := filepath.Join(root, username)
	if filepath.Dir(dir) != root {
		return "", ErrNoFolder
	}
	return dir, nil
}

// SetAside renames a deleted user's folder root/<username> to
// root/.deleted-<id>-<username>, so its backups stay for the host to keep
// or remove and a user who later gets the same name starts with an empty
// folder. A missing folder is nil; the admin or an invalid username is
// ErrNoFolder (the root is never moved). An existing set-aside folder is
// never replaced.
func SetAside(root, username string, userID int64) error {
	if userID == auth.OwnerID {
		return ErrNoFolder
	}
	dir, err := UserDir(root, username, userID)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("backup folder: %w", err)
	}
	to := filepath.Join(filepath.Dir(dir), fmt.Sprintf("%s%d-%s", setAsidePrefix, userID, username))
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("backup folder: %s exists already", filepath.Base(to))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("backup folder: %w", err)
	}
	if err := os.Rename(dir, to); err != nil {
		return fmt.Errorf("backup folder: %w", err)
	}
	syncDir(filepath.Dir(dir))
	return nil
}

// RunnersDeps are the collaborators of Runners.
type RunnersDeps struct {
	// Dir is the backup folder (BACKUP_DIR); each user's runner writes to
	// UserDir of it.
	Dir string
	// Users lists the users whose runners start with Run.
	Users func(ctx context.Context) ([]int64, error)
	// Username is a user's name (for their folder). It is not asked for the
	// admin, whose folder is the root.
	Username func(ctx context.Context, userID int64) (string, error)
	// Runner gives the runner deps of a user writing to dir: UserID,
	// Settings, Write, Upload and Notify, all of that user only (their own
	// target and secrets). Runners sets Dir and Serial.
	Runner func(userID int64, dir string) Deps
	// Logf logs (log.Printf when nil).
	Logf func(string, ...any)
}

// Runners keeps one Runner per user, each with its own schedule, run lock
// and state in its own folder; a shared lock writes one backup at a time.
type Runners struct {
	d      RunnersDeps
	serial sync.Mutex

	mu      sync.Mutex
	runners map[int64]*runnerEntry
	forgets map[int64]int   // Forget calls per user, so a For racing one adds nothing
	live    context.Context // Run's context while it runs
	wg      sync.WaitGroup  // the started runners' Run calls
}

type runnerEntry struct {
	r       *Runner
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
	done    chan struct{} // closed when the runner's Run returned
}

// NewRunners returns the runners over d. Start Run once.
func NewRunners(d RunnersDeps) *Runners {
	if d.Logf == nil {
		d.Logf = log.Printf
	}
	return &Runners{d: d, runners: map[int64]*runnerEntry{}, forgets: map[int64]int{}}
}

// For is the user's runner, made on first use and started at once while
// Run runs. A user without a folder (no user, an invalid name) is
// ErrNoFolder; a failing name lookup is its error.
func (rs *Runners) For(ctx context.Context, userID int64) (*Runner, error) {
	if userID <= 0 {
		return nil, ErrNoFolder
	}
	rs.mu.Lock()
	if e, ok := rs.runners[userID]; ok {
		rs.mu.Unlock()
		return e.r, nil
	}
	forgets := rs.forgets[userID]
	rs.mu.Unlock()
	// the name is looked up without the lock (it reads the database)
	username := ""
	if userID != auth.OwnerID {
		n, err := rs.d.Username(ctx, userID)
		if err != nil {
			return nil, err
		}
		username = n
	}
	dir, err := UserDir(rs.d.Dir, username, userID)
	if err != nil {
		return nil, err
	}
	d := rs.d.Runner(userID, dir)
	if d.UserID != userID {
		return nil, fmt.Errorf("autobackup: the runner deps of user %d are user %d's", userID, d.UserID)
	}
	d.Dir, d.Serial = dir, &rs.serial
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if e, ok := rs.runners[userID]; ok {
		return e.r, nil // made meanwhile
	}
	if rs.forgets[userID] != forgets {
		return nil, ErrStopped // forgotten meanwhile (the user is being deleted)
	}
	ectx, cancel := context.WithCancel(context.Background())
	e := &runnerEntry{r: New(d), ctx: ectx, cancel: cancel, done: make(chan struct{})}
	e.r.setLife(ectx)
	rs.runners[userID] = e
	if rs.live != nil {
		rs.startLocked(e)
	}
	return e.r, nil
}

// startLocked runs e's runner until its own context or Run's ends. rs.mu is
// held and Run is live.
func (rs *Runners) startLocked(e *runnerEntry) {
	e.started = true
	live := rs.live
	rs.wg.Add(1)
	go func() {
		defer rs.wg.Done()
		defer close(e.done)
		stop := context.AfterFunc(live, e.cancel)
		defer stop()
		e.r.Run(e.ctx)
	}()
}

// Run starts the runner of every user in Users (a user whose runner cannot
// be made is logged and skipped) and of every user For made before, and
// returns when ctx ends and every runner's Run has returned. Runners made
// by For meanwhile start at once.
func (rs *Runners) Run(ctx context.Context) {
	rs.mu.Lock()
	rs.live = ctx
	for _, e := range rs.runners {
		if !e.started {
			rs.startLocked(e)
		}
	}
	rs.mu.Unlock()
	ids, err := rs.d.Users(ctx)
	if err != nil {
		rs.d.Logf("backup: list users: %v", err)
	}
	for _, id := range ids {
		if _, err := rs.For(ctx, id); err != nil {
			rs.d.Logf("backup: runner of user %d: %v", id, err)
		}
	}
	<-ctx.Done()
	rs.mu.Lock()
	rs.live = nil // no runner starts any more: the wait group only falls
	rs.mu.Unlock()
	rs.wg.Wait()
}

// Forget stops the user's runner for good and drops it: it returns once no
// backup of theirs is being written and their runner's Run (and upload)
// has returned, so their folder can be set aside. A later For makes a new
// runner.
func (rs *Runners) Forget(userID int64) {
	rs.mu.Lock()
	e, ok := rs.runners[userID]
	delete(rs.runners, userID)
	rs.forgets[userID]++
	started := ok && e.started
	rs.mu.Unlock()
	if !ok {
		return
	}
	e.cancel()
	e.r.stop()
	e.r.uploads.Wait()
	if started {
		<-e.done
	} else {
		close(e.done) // never started, and out of the map: never will be
	}
}

// targetConfigurer is an Uploader that can name its configured target.
type targetConfigurer interface {
	ConfiguredTarget(ctx context.Context) (Target, error)
}

// ConfiguredTarget is the target in the user's settings (for the test
// button), read through their own runner's uploader.
func (rs *Runners) ConfiguredTarget(ctx context.Context, userID int64) (Target, error) {
	r, err := rs.For(ctx, userID)
	if err != nil {
		return nil, err
	}
	tc, ok := r.d.Upload.(targetConfigurer)
	if !ok {
		return nil, errNotConfigured
	}
	return tc.ConfiguredTarget(ctx)
}

// SafetyBackup writes a backup of the user's library to their folder before
// a replace restore and returns its name (outside retention).
func (rs *Runners) SafetyBackup(ctx context.Context, userID int64) (string, error) {
	r, err := rs.For(ctx, userID)
	if err != nil {
		return "", err
	}
	name, _, err := r.WriteLocal(ctx, "-before-replace")
	return name, err
}
