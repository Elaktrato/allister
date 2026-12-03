package web

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/allister/allister/internal/auth"
	"github.com/allister/allister/internal/covers"
	"github.com/allister/allister/internal/settings"
)

// ErrSweepBusy means a restore holds the shared lock.
var ErrSweepBusy = errors.New("a restore is running")

// ImageRefs answers whether any user still references an image file name:
// the library root (*library.Store), or a per-user view, whose check spans
// all users too because the files are shared.
type ImageRefs interface {
	ImageReferenced(ctx context.Context, name string) (bool, error)
}

// SweepImages removes the unused images in coversDir (covers.Sweep with the
// library's cross-user reference check) and stores the result as the last
// sweep. It
// takes lock without waiting: ErrSweepBusy while a restore or another sweep
// holds it. A failed sweep is stored with its error too.
func SweepImages(ctx context.Context, lock *sync.Mutex, refs ImageRefs, st *settings.User, coversDir string, now time.Time) (covers.SweepResult, error) {
	if !lock.TryLock() {
		return covers.SweepResult{}, ErrSweepBusy
	}
	defer lock.Unlock()
	res, err := covers.Sweep(ctx, coversDir, refs.ImageReferenced, covers.SweepMinAge, now)
	if ctx.Err() != nil {
		// shutdown cut the sweep short: keep the previous result
		return res, err
	}
	state := settings.CoverSweepState{At: now, Removed: res.Removed, Bytes: res.Bytes}
	if err != nil {
		state.Error = err.Error()
	}
	if serr := st.SetCoverSweep(context.WithoutCancel(ctx), state); serr != nil {
		log.Printf("image sweep: store result: %v", serr)
	}
	return res, err
}

// sweepAvailable reports whether Settings > Backup can clean up images for
// the request user: the sweep and its state are the owner's (phase-1
// carry-over, see ownerOnly), so other users see no section and get 404.
func (s *server) sweepAvailable(ctx context.Context) bool {
	return s.deps.CoversDir != "" && s.deps.Library != nil && s.deps.Settings != nil && requestUser(ctx) == auth.OwnerID
}

// sweepSettings holds the image sweep's state. The sweep is instance-wide
// (it counts the references of every user, through the library root), and
// its state is the owner's like the sweep loop's (phase-1 carry-over).
func (s *server) sweepSettings() *settings.User {
	return s.deps.Settings.For(auth.OwnerID)
}

// cleanupView is the image cleanup section of the backup page.
type cleanupView struct {
	Available bool
	HasRun    bool
	LastRun   string
	Last      string
	LastError string
}

func (s *server) fillCleanup(ctx context.Context, p *backupPage) error {
	if !s.sweepAvailable(ctx) {
		return nil
	}
	p.Cleanup.Available = true
	set := s.sweepSettings()
	st, err := set.CoverSweep(ctx)
	if err != nil || st.At.IsZero() {
		return err
	}
	p.Cleanup.HasRun = true
	p.Cleanup.LastRun = st.At.In(set.TimeLocation(ctx)).Format(backupTimeLayout)
	p.Cleanup.Last = sweepSummary(covers.SweepResult{Removed: st.Removed, Bytes: st.Bytes})
	p.Cleanup.LastError = st.Error
	return nil
}

func sweepSummary(res covers.SweepResult) string {
	if res.Removed == 0 {
		return "No unused images."
	}
	noun := " files ("
	if res.Removed == 1 {
		noun = " file ("
	}
	return "Removed " + strconv.Itoa(res.Removed) + noun + humanSize(res.Bytes) + ")."
}

// postBackupCleanup removes the unused images at once (POST
// /settings/backup/cleanup).
func (s *server) postBackupCleanup(w http.ResponseWriter, r *http.Request) {
	if !s.sweepAvailable(r.Context()) {
		http.NotFound(w, r)
		return
	}
	res, err := SweepImages(context.WithoutCancel(r.Context()), s.restoreMu, s.deps.Library, s.sweepSettings(), s.deps.CoversDir, s.now())
	switch {
	case errors.Is(err, ErrSweepBusy):
		s.redirectBackup(w, r, "", "A restore is running. Try again when it has finished.")
	case err != nil:
		log.Printf("image cleanup: %v", err)
		s.redirectBackup(w, r, "", "The cleanup failed (see the log). Nothing was removed after the failure.")
	default:
		s.redirectBackup(w, r, sweepSummary(res), "")
	}
}
