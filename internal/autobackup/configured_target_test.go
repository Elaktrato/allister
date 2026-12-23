package autobackup

import (
	"context"
	"errors"
	"testing"

	"github.com/allister/allister/internal/settings"
)

// TestConfiguredTargetBuildsTheChosenTarget: the uploader's own target
// builder (not a test double) turns a complete WebDAV or S3 configuration
// and its secret into that target, with the secret in it; an unchosen or
// incomplete target, or a missing secret, is errNotConfigured.
func TestConfiguredTargetBuildsTheChosenTarget(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	u := NewUploader(st, t.TempDir(), nil)

	if _, err := u.ConfiguredTarget(ctx); !errors.Is(err, errNotConfigured) {
		t.Fatalf("no target: %v", err)
	}

	cfg := settings.BackupConfig{Keep: 3, Target: settings.BackupTargetWebDAV, WebDAVURL: "https://dav.example/backups/", WebDAVUser: "me"}
	if err := st.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := u.ConfiguredTarget(ctx); !errors.Is(err, errNotConfigured) {
		t.Fatalf("WebDAV without a password: %v", err)
	}
	if err := st.SetBackupSecret(ctx, "webdav_password", "pw"); err != nil {
		t.Fatal(err)
	}
	tg, err := u.ConfiguredTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := tg.(*webDAV)
	if !ok || w.user != "me" || w.password != "pw" || w.base == nil || w.base.Host != "dav.example" {
		t.Fatalf("WebDAV target = %#v", tg)
	}

	cfg = settings.BackupConfig{Keep: 3, Target: settings.BackupTargetS3, S3Endpoint: "https://s3.example", S3Region: "eu",
		S3Bucket: "b", S3AccessKey: "AK", S3PathStyle: true}
	if err := st.SetBackupConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := u.ConfiguredTarget(ctx); !errors.Is(err, errNotConfigured) {
		t.Fatalf("S3 without a secret key: %v", err)
	}
	if err := st.SetBackupSecret(ctx, "s3_secret_key", "SK"); err != nil {
		t.Fatal(err)
	}
	tg, err = u.ConfiguredTarget(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := tg.(*s3Target)
	if !ok || s.access != "AK" || s.secret != "SK" || s.region != "eu" || s.basePath != "/b" {
		t.Fatalf("S3 target = %#v", tg)
	}

	// an S3 configuration without its bucket is incomplete, secret or not
	cfg.S3Bucket = ""
	if err := st.SetBackupConfig(ctx, cfg); err == nil {
		if _, err := u.ConfiguredTarget(ctx); !errors.Is(err, errNotConfigured) {
			t.Fatalf("S3 without a bucket: %v", err)
		}
	}
}

func TestRetentionErrorUnwraps(t *testing.T) {
	cause := errors.New("delete refused")
	err := error(&RetentionError{Err: cause})
	if !errors.Is(err, cause) || err.Error() != "remote retention: delete refused" {
		t.Errorf("RetentionError = %q, unwraps to cause: %v", err.Error(), errors.Is(err, cause))
	}
}
