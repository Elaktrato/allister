package db

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// TestUserIDsMigration: 00033 adds the one-row high-water mark of user ids,
// seeded with the highest id, and changes nothing else; Down then Up
// round-trips.
func TestUserIDsMigration(t *testing.T) {
	p, _ := seededAt28(t)
	d32 := openAt(t, p, 32)
	mustExec(t, d32, `INSERT INTO users(id, username, created_at) VALUES(5, 'fifth', 't')`)
	before := dumpTables(t, d32, nil)
	d32.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, err := goose.GetDBVersion(d); err != nil || v != latestVersion || latestVersion != 39 {
		t.Fatalf("version = %d, %v", v, err)
	}
	after := dumpTables(t, d, newUsersCols)
	if got := queryStrings(t, d, `SELECT high FROM user_ids`); len(got) != 1 || got[0] != "5" {
		t.Errorf("user_ids = %v, want [5]", got)
	}
	delete(after, "user_ids")
	delete(after, "notified_returns") // 00036, empty
	delete(after, "achievements")     // 00037, empty
	delete(after, "achievement_sets") // 00037, empty
	delete(after, "item_groups")      // 00039, empty
	delete(after, "item_group_syncs") // 00039, empty
	compareDumps(t, before, after)
	if _, err := d.Exec(`INSERT INTO user_ids(high) VALUES(NULL)`); err == nil {
		t.Error("a NULL high accepted")
	}

	if err := goose.DownTo(d, "migrations", 32); err != nil {
		t.Fatal(err)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'user_ids'`); n != 0 {
		t.Error("Down left user_ids")
	}
	mustExec(t, d, `DELETE FROM users WHERE id = 5`)
	if err := goose.Up(d, "migrations"); err != nil {
		t.Fatal(err)
	}
	if got := queryStrings(t, d, `SELECT high FROM user_ids`); len(got) != 1 || got[0] != "1" {
		t.Errorf("user_ids after Down and Up = %v, want [1]", got)
	}
}

// TestUserIDsMigrationFresh: a new database starts at 1 (user 1).
func TestUserIDsMigrationFresh(t *testing.T) {
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := queryStrings(t, d, `SELECT high FROM user_ids`); len(got) != 1 || got[0] != "1" {
		t.Errorf("user_ids = %v, want [1]", got)
	}
}
