package db

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// newUsersCols are the users columns 00034 added, for dumps that compare
// against an older version.
var newUsersCols = map[string][]string{"users": {"profile_accounts", "profile_link_hash", "profile_link_token"}}

// TestProfilesMigration: 00034 adds the profile switch and the two link
// columns to users and changes nothing else; the constraints hold and Down
// then Up round-trips.
func TestProfilesMigration(t *testing.T) {
	p, _ := seededAt28(t)
	d33 := openAt(t, p, 33)
	mustExec(t, d33, `INSERT INTO users(id, username, created_at) VALUES(5, 'fifth', 't')`)
	before := dumpTables(t, d33, nil)
	d33.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, err := goose.GetDBVersion(d); err != nil || v != latestVersion || latestVersion != 39 {
		t.Fatalf("version = %d, %v", v, err)
	}
	added := map[string][]string{"users": {"profile_accounts", "profile_link_hash", "profile_link_token"}}
	after := dumpTables(t, d, added)
	delete(after, "notified_returns") // 00036, empty
	delete(after, "achievements")     // 00037, empty
	delete(after, "achievement_sets") // 00037, empty
	delete(after, "item_groups")      // 00039, empty
	delete(after, "item_group_syncs") // 00039, empty
	compareDumps(t, before, after)
	if n := rowCount(t, d, `SELECT count(*) FROM users`); n < 2 {
		t.Fatalf("only %d users in the seeded database", n)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM users WHERE profile_accounts = 0 AND profile_link_hash IS NULL AND profile_link_token IS NULL`); n != rowCount(t, d, `SELECT count(*) FROM users`) {
		t.Error("an existing user is not private (accounts off, no link) after the upgrade")
	}

	if _, err := d.Exec(`UPDATE users SET profile_accounts = 2 WHERE id = 5`); err == nil {
		t.Error("profile_accounts = 2 accepted")
	}
	mustExec(t, d, `UPDATE users SET profile_link_hash = 'h' WHERE id = 1`)
	if _, err := d.Exec(`UPDATE users SET profile_link_hash = 'h' WHERE id = 5`); err == nil {
		t.Error("two users with the same link hash accepted")
	}
	mustExec(t, d, `UPDATE users SET profile_link_hash = NULL WHERE id = 1`)
	mustExec(t, d, `UPDATE users SET profile_link_hash = NULL, profile_link_token = NULL WHERE id = 5`)
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(6, 'sixth', 't')`) // two NULL hashes are fine
	mustExec(t, d, `DELETE FROM users WHERE id = 6`)
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}

	usersBefore := dumpTables(t, d, added)["users"]
	if err := goose.DownTo(d, "migrations", 33); err != nil {
		t.Fatal(err)
	}
	for _, c := range added["users"] {
		if hasColumn(t, d, "users", c) {
			t.Errorf("Down left column %s", c)
		}
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'users_profile_link'`); n != 0 {
		t.Error("Down left the index")
	}
	if err := goose.Up(d, "migrations"); err != nil {
		t.Fatal(err)
	}
	if got := dumpTables(t, d, added)["users"]; len(got) != len(usersBefore) {
		t.Errorf("users after Down and Up = %v, want %v", got, usersBefore)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'users_profile_link'`); n != 1 {
		t.Error("index missing after Up")
	}
}
