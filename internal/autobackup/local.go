package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	filePrefix = "allister-backup-"
	partSuffix = ".part"
	// nameTime is the UTC time stamp in a backup file name.
	nameTime = "20060102-150405"
)

// retained matches the names retention may delete: the scheduled and manual
// backups only, never a .part, a safety backup or anything else.
var retained = regexp.MustCompile(`^allister-backup-\d{8}-\d{6}\.zip(\.enc)?$`)

// fileName is the local file name of a backup started at now (UTC) with the
// optional suffix (e.g. "-before-replace").
func fileName(now time.Time, suffix string) string {
	return filePrefix + now.UTC().Format(nameTime) + suffix + ".zip"
}

// WriteLocal writes a backup to the backup folder: first to a .part file,
// synced to disk, then renamed to its final name, so a crash never leaves a
// file that looks like a good backup. It does not take the run lock and does
// not apply retention; a suffix other than "" keeps the file out of retention.
// With Deps.Serial it writes only while no runner sharing it does; once the
// runner is stopped it returns ErrStopped and writes nothing.
func (r *Runner) WriteLocal(ctx context.Context, suffix string) (name string, size int64, err error) {
	if err := r.enter(); err != nil {
		return "", 0, err
	}
	defer r.leave()
	if r.d.Serial != nil {
		r.d.Serial.Lock()
		defer r.d.Serial.Unlock()
	}
	now := r.now()
	name = fileName(now, suffix)
	if err := os.MkdirAll(r.d.Dir, 0o750); err != nil {
		return "", 0, fmt.Errorf("backup folder: %w", err)
	}
	final := filepath.Join(r.d.Dir, name)
	if _, err := os.Lstat(final); err == nil {
		return "", 0, fmt.Errorf("backup %s already exists", name)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", 0, fmt.Errorf("backup folder: %w", err)
	}
	part := final + partSuffix
	r.track(name+partSuffix, 1)
	defer r.track(name+partSuffix, -1)
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the path is the configured backup folder and a name built here
	if err != nil {
		return "", 0, fmt.Errorf("backup folder: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(part)
		}
	}()
	if err := r.d.Write(ctx, f, now); err != nil {
		return "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, fmt.Errorf("backup file: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("backup file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", 0, fmt.Errorf("backup file: %w", err)
	}
	if err := os.Rename(part, final); err != nil {
		return "", 0, fmt.Errorf("backup file: %w", err)
	}
	ok = true
	syncDir(r.d.Dir)
	return name, st.Size(), nil
}

// enter counts a WriteLocal call in progress, unless the runner is stopped.
func (r *Runner) enter() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return ErrStopped
	}
	r.writes++
	return nil
}

// leave ends a WriteLocal call counted by enter.
func (r *Runner) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes--
	r.idle.Broadcast()
}

// track counts a .part file WriteLocal is writing (delta 1) or has finished
// with (delta -1), so a run's cleanup leaves it alone.
func (r *Runner) track(part string, delta int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.parts[part] += delta; r.parts[part] <= 0 {
		delete(r.parts, part)
	}
}

// writing reports whether WriteLocal is writing the .part file named part.
func (r *Runner) writing(part string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.parts[part] > 0
}

// syncDir makes a rename in dir durable where the platform allows it.
func syncDir(dir string) {
	d, err := os.Open(dir) //nolint:gosec // G304: the configured backup folder
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

// removeStaleParts deletes the .part files of backups that a crash or a
// failed run left behind: those Allister named, last changed before start
// and not being written right now (busy reports those, by name).
func removeStaleParts(dir string, start time.Time, busy func(string) bool) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	var errs []error
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(n, filePrefix) || !strings.HasSuffix(n, partSuffix) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(start) || busy(n) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// pruneLocal keeps the newest keep backups in dir that retention may touch
// (see retained) and deletes the older ones. Names sort by their UTC time
// stamp. Every other file is left alone.
func pruneLocal(dir string, keep int) error {
	if keep < 1 {
		return fmt.Errorf("retention: keep %d", keep)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range ents {
		if e.Type().IsRegular() && retained.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return nil
	}
	// newest first; a plain and an encrypted copy of the same run sort together
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	var errs []error
	for _, n := range names[keep:] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
