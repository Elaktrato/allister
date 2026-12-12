package db

import (
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestItemsCoverIndexMigration: 00035 adds only the items_user_cover index
// (no table changes); Down drops it and Up adds it again.
func TestItemsCoverIndexMigration(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	const q = `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'items_user_cover' AND tbl_name = 'items'`
	if n := rowCount(t, d, q); n != 1 {
		t.Fatal("index missing after Up")
	}
	if err := goose.DownTo(d, "migrations", 34); err != nil {
		t.Fatal(err)
	}
	if n := rowCount(t, d, q); n != 0 {
		t.Fatal("Down left the index")
	}
	if err := goose.Up(d, "migrations"); err != nil {
		t.Fatal(err)
	}
	if n := rowCount(t, d, q); n != 1 {
		t.Fatal("index missing after Down and Up")
	}
}
