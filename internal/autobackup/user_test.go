package autobackup

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/allister/allister/internal/db"
	"github.com/allister/allister/internal/settings"
)

func TestRunnerBacksUpItsUser(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Exec(`INSERT INTO users(id, created_at) VALUES (2, '2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	root := settings.New(d)
	now := time.Date(2026, 12, 3, 3, 30, 0, 0, time.UTC)
	wrote := 0
	write := func(ctx context.Context, w io.Writer, at time.Time) error {
		wrote++
		return writeBytes(ctx, w, at)
	}
	r := New(Deps{UserID: 2, Dir: t.TempDir(), Settings: root.For(2), Now: func() time.Time { return now }, Write: write})
	if r.UserID() != 2 {
		t.Fatalf("UserID() = %d", r.UserID())
	}
	if err := r.BackupNow(ctx); err != nil {
		t.Fatal(err)
	}
	if wrote != 1 {
		t.Fatalf("Write called %d times", wrote)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'u.2.backup.state'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("u.2.backup.state rows %d, %v", n, err)
	}
	if st, err := root.For(1).BackupState(ctx); err != nil || !st.LastRun.IsZero() {
		t.Fatalf("user 1's state %+v, %v", st, err)
	}
	// a runner whose user is not its settings' (or no user at all, or no
	// settings at all) is a wiring error
	for _, d := range []Deps{{UserID: 1, Settings: root.For(2)}, {Settings: root.For(1)}, {}, {UserID: 1}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New(%d, settings of %v) did not panic", d.UserID, d.Settings)
				}
			}()
			New(d)
		}()
	}
}
