package autobackup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/allister/allister/internal/settings"
)

const (
	// encSuffix is added to the name of an encrypted upload.
	encSuffix = ".enc"
	// msgNotConfigured is recorded when the target lacks a required field.
	msgNotConfigured = "The backup target is not fully set up."
	// msgFileGone is recorded when a pending upload's local file is gone.
	msgFileGone = "The backup file to upload no longer exists."
)

// errNotConfigured: the target is chosen but a field or secret it needs is
// empty.
var errNotConfigured = errors.New(msgNotConfigured) //nolint:staticcheck // ST1005: recorded as is and shown to the owner as a sentence

// RetentionError is returned by an upload that stored the backup but could
// not prune the older remote backups: the upload counts as done and the
// message is shown.
type RetentionError struct{ Err error }

func (e *RetentionError) Error() string { return "remote retention: " + e.Err.Error() }

func (e *RetentionError) Unwrap() error { return e.Err }

// TargetUploader uploads backups to the target in the current settings,
// read again for each upload, encrypted when the backup password is set,
// and then applies the retention count to the remote backups.
type TargetUploader struct {
	store *settings.Store
	dir   string // the local backup folder, for the encrypted temporary file
	hc    *http.Client
	// newTarget builds the target from a complete configuration and its
	// secret (the WebDAV password or the S3 secret key).
	newTarget func(cfg settings.BackupConfig, secret string) Target
}

// NewUploader returns an uploader reading its target from store; dir is the
// local backup folder and hc the HTTP client (a default one when nil).
func NewUploader(store *settings.Store, dir string, hc *http.Client) *TargetUploader {
	u := &TargetUploader{store: store, dir: dir, hc: hc}
	u.newTarget = u.buildTarget
	return u
}

func (u *TargetUploader) buildTarget(cfg settings.BackupConfig, secret string) Target {
	if cfg.Target == settings.BackupTargetS3 {
		return NewS3(cfg.S3Endpoint, cfg.S3Region, cfg.S3Bucket, cfg.S3Prefix, cfg.S3AccessKey, secret, cfg.S3PathStyle, u.hc)
	}
	return NewWebDAV(cfg.WebDAVURL, cfg.WebDAVUser, secret, u.hc)
}

// Enabled reports whether a target is chosen (complete or not). Without one
// the backups stay local and nothing is uploaded. A settings read error is
// returned: the caller cannot tell.
func (u *TargetUploader) Enabled(ctx context.Context) (bool, error) {
	cfg, err := u.store.BackupConfig(ctx)
	if err != nil {
		return false, err
	}
	return cfg.Target != "", nil
}

// target returns the configured target and the retention count.
func (u *TargetUploader) target(ctx context.Context) (Target, int, error) {
	cfg, err := u.store.BackupConfig(ctx)
	if err != nil {
		return nil, 0, err
	}
	var field string
	var complete bool
	switch cfg.Target {
	case settings.BackupTargetWebDAV:
		field, complete = "webdav_password", cfg.WebDAVURL != ""
	case settings.BackupTargetS3:
		field, complete = "s3_secret_key", cfg.S3Endpoint != "" && cfg.S3Bucket != "" && cfg.S3AccessKey != ""
	default:
		return nil, 0, errNotConfigured
	}
	secret, err := u.store.BackupSecret(ctx, field)
	if err != nil {
		return nil, 0, err
	}
	if !complete || secret == "" {
		return nil, 0, errNotConfigured
	}
	return u.newTarget(cfg, secret), cfg.Keep, nil
}

// ConfiguredTarget returns the target in the current settings (for the test
// button). An unchosen or incomplete target is an error whose message says
// so in plain words.
func (u *TargetUploader) ConfiguredTarget(ctx context.Context) (Target, error) {
	t, _, err := u.target(ctx)
	return t, err
}

// Upload stores the local backup at localPath on the target under name
// (name + ".enc" when encrypted) and then deletes the oldest remote backups
// beyond the retention count. A failed upload leaves the remote files alone;
// a failed retention is a *RetentionError.
func (u *TargetUploader) Upload(ctx context.Context, localPath, name string) error {
	t, keep, err := u.target(ctx)
	if err != nil {
		return err
	}
	password, err := u.store.BackupSecret(ctx, "password")
	if err != nil {
		return err
	}
	src := localPath
	if password != "" {
		tmp := filepath.Join(u.dir, name+encSuffix+partSuffix)
		defer func() { _ = os.Remove(tmp) }()
		if err := encryptFile(ctx, tmp, localPath, password); err != nil {
			return err
		}
		src, name = tmp, name+encSuffix
	}
	if err := putFile(ctx, t, name, src); err != nil {
		return err
	}
	if err := pruneRemote(ctx, t, keep, name); err != nil {
		return &RetentionError{Err: err}
	}
	return nil
}

// encryptFile writes the encrypted form of src to dst.
func encryptFile(ctx context.Context, dst, src, password string) (err error) {
	in, err := os.Open(src) //nolint:gosec // G304: a backup in the configured backup folder
	if err != nil {
		return fmt.Errorf("backup file: %w", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: the configured backup folder and a name built here
	if err != nil {
		return fmt.Errorf("encrypted file: %w", err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("encrypted file: %w", cerr)
		}
	}()
	if err := Encrypt(out, ctxReader{ctx, in}, password); err != nil {
		return fmt.Errorf("encrypting the backup: %w", err)
	}
	return nil
}

// ctxReader stops reading once ctx is done.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// putFile uploads the file at path under name with its size.
func putFile(ctx context.Context, t Target, name, path string) error {
	f, err := os.Open(path) //nolint:gosec // G304: a file in the configured backup folder
	if err != nil {
		return fmt.Errorf("backup file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("backup file: %w", err)
	}
	return t.Put(ctx, name, f, info.Size())
}

// pruneRemote keeps the newest keep remote backups that retention may touch
// (see retained) and deletes the older ones; just, the backup uploaded now,
// is never deleted. Names sort by their UTC time stamp.
func pruneRemote(ctx context.Context, t Target, keep int, just string) error {
	if keep < 1 {
		return fmt.Errorf("keep %d", keep)
	}
	all, err := t.List(ctx)
	if err != nil {
		return err
	}
	var names []string
	for _, n := range all {
		if retained.MatchString(n) {
			names = append(names, n)
		}
	}
	if len(names) <= keep {
		return nil
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := strings.TrimSuffix(names[i], encSuffix), strings.TrimSuffix(names[j], encSuffix)
		if a != b {
			return a > b
		}
		return names[i] > names[j]
	})
	var errs []error
	for _, n := range names[keep:] {
		if n == just {
			continue
		}
		if err := t.Delete(ctx, n); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
