package covers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// SweepMinAge is the grace period of a sweep: a download or a restore writes
// a file before the row that names it is saved, so a younger file is left.
const SweepMinAge = 24 * time.Hour

// SweepResult is what a sweep removed.
type SweepResult struct {
	Removed int
	Bytes   int64
}

// storedName is the shape of the files the store writes: the sha256 of the
// content in hex plus a known image extension.
var storedName = regexp.MustCompile(`^[0-9a-f]{64}\.(jpg|png|webp|gif|avif)$`)

// Sweep removes the files directly in dir that referenced says nothing uses
// and that were last modified at least minAge before now. Only regular files
// with a stored name are considered: subfolders, symbolic links and other
// files are left alone. A failing reference check stops the sweep (nothing is
// removed on doubt); files removed before it stay removed and are counted. A
// missing dir is an empty sweep.
func Sweep(ctx context.Context, dir string, referenced func(ctx context.Context, name string) (bool, error), minAge time.Duration, now time.Time) (SweepResult, error) {
	var res SweepResult
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("sweep images: %w", err)
	}
	for _, e := range ents {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if !e.Type().IsRegular() || !storedName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < minAge {
			continue
		}
		used, err := referenced(ctx, e.Name())
		if err != nil {
			return res, fmt.Errorf("sweep images: check %s: %w", e.Name(), err)
		}
		if used {
			continue
		}
		// Look again right before removing: a download that writes the same
		// name refreshes the file. A tiny window remains between this check
		// and the removal; the grace period covers the rest.
		if cur, err := os.Lstat(filepath.Join(dir, e.Name())); err != nil || !cur.Mode().IsRegular() || now.Sub(cur.ModTime()) < minAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return res, fmt.Errorf("sweep images: %w", err)
		}
		res.Removed++
		res.Bytes += info.Size()
	}
	return res, nil
}
