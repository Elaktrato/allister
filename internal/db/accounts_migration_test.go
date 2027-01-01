package db

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestAccountsMigration: 00032 makes user 1 the admin and changes nothing
// else; the new constraints hold, and Down then Up round-trips.
func TestAccountsMigration(t *testing.T) {
	p, _ := seededAt28(t)
	d31 := openAt(t, p, 31)
	before := dumpTables(t, d31, nil)
	d31.Close()

	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, err := goose.GetDBVersion(d); err != nil || v != latestVersion {
		t.Fatalf("version = %d, %v", v, err)
	}
	after := dumpTables(t, d, map[string][]string{"users": {"is_admin", "last_active_at", "profile_accounts", "profile_link_hash", "profile_link_token"}})
	if n := len(after["invites"]); n != 0 {
		t.Errorf("invites has %d rows after the migration", n)
	}
	delete(after, "invites")
	delete(after, "user_ids")         // 00033, TestUserIDsMigration
	delete(after, "notified_returns") // 00036, empty
	delete(after, "achievements")     // 00037, empty
	delete(after, "achievement_sets") // 00037, empty
	delete(after, "item_groups")      // 00039, empty
	delete(after, "item_group_syncs") // 00039, empty
	compareDumps(t, before, after)
	if n := rowCount(t, d, `SELECT count(*) FROM users WHERE id = 1 AND is_admin = 1 AND last_active_at IS NULL AND username = 'owner'`); n != 1 {
		t.Error("user 1 is not the admin with its name kept")
	}
	if n := rowCount(t, d, `SELECT count(*) FROM users WHERE id != 1 AND is_admin != 0`); n != 0 {
		t.Error("another user is admin")
	}
	if _, err := d.Exec(`INSERT INTO users(id, username, created_at, is_admin) VALUES(9, 'bad', 't', 2)`); err == nil {
		t.Error("is_admin = 2 accepted")
	}
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(2, 'second', 't')`)
	if n := rowCount(t, d, `SELECT is_admin FROM users WHERE id = 2`); n != 0 {
		t.Error("a new user is admin by default")
	}
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}
	mustExec(t, d, `DELETE FROM users WHERE id = 2`)

	usersBefore := dumpTables(t, d, nil)["users"]
	if err := goose.DownTo(d, "migrations", 31); err != nil {
		t.Fatal(err)
	}
	if hasColumn(t, d, "users", "is_admin") || hasColumn(t, d, "users", "last_active_at") {
		t.Error("Down left the new columns")
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name IN ('invites', 'users_username_nocase', 'invites_pending')`); n != 0 {
		t.Error("Down left the invites table or an index")
	}
	if err := goose.Up(d, "migrations"); err != nil {
		t.Fatal(err)
	}
	if got := dumpTables(t, d, nil)["users"]; !slices.Equal(got, usersBefore) {
		t.Errorf("users after Down and Up = %v, want %v", got, usersBefore)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'invites'`); n != 1 {
		t.Error("invites missing after Up")
	}
}

// TestUsernameUniqueIgnoresCase: the index refuses a case variant, while
// users without a name never collide.
func TestUsernameUniqueIgnoresCase(t *testing.T) {
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(2, 'Anna', 't')`)
	_, err = d.Exec(`INSERT INTO users(id, username, created_at) VALUES(3, 'anna', 't')`)
	if err == nil || !strings.Contains(err.Error(), "UNIQUE") {
		t.Fatalf("case variant: err = %v, want UNIQUE", err)
	}
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(4, NULL, 't')`)
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(5, NULL, 't')`)
}

// instanceTables hold instance-wide data that does not belong to a user (or
// is purged explicitly when a user is deleted), each with its reason.
var instanceTables = map[string]string{
	"users":             "the root",
	"settings":          "user keys are u.<id>.<key> and PurgeUserTx deletes them by prefix; the only instance key is access.mode",
	"jobs":              "the user is in the payload, not a column; PurgeUserTx deletes the user's jobs by payload user_id",
	"progress_upgrades": "records which plugin progress upgrades ran on this database, for every user; a deleted user leaves it unchanged",
	"user_ids":          "the highest user id ever given out; it must outlive deleted users",
	"goose_db_version":  "migration bookkeeping",
	"sqlite_sequence":   "SQLite internals",
}

// TestEveryTableReachesUsers: deleting a users row must cascade to every
// table through ON DELETE CASCADE edges, except the listed instance tables.
func TestEveryTableReachesUsers(t *testing.T) {
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tables := queryStrings(t, d, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	parents := map[string][]string{} // table -> parents through CASCADE
	for _, tbl := range tables {
		parents[tbl] = queryStrings(t, d, `SELECT "table" FROM pragma_foreign_key_list(?) WHERE on_delete = 'CASCADE'`, tbl)
	}
	reaches := func(tbl string) bool {
		seen := map[string]bool{}
		var walk func(string) bool
		walk = func(x string) bool {
			if x == "users" {
				return true
			}
			if seen[x] {
				return false
			}
			seen[x] = true
			for _, p := range parents[x] {
				if walk(p) {
					return true
				}
			}
			return false
		}
		return walk(tbl)
	}
	for _, tbl := range tables {
		if _, ok := instanceTables[tbl]; ok {
			continue
		}
		if !reaches(tbl) {
			t.Errorf("table %s does not reach users through ON DELETE CASCADE: purge it in auth or list it in instanceTables with a reason", tbl)
		}
	}
	if !reaches("invites") {
		t.Error("invites does not reach users")
	}
}

func queryStrings(t *testing.T, d *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestInstanceTablesAreReasoned: every listed instance table exists in the
// latest schema, has no user_id column and carries a reason.
func TestInstanceTablesAreReasoned(t *testing.T) {
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	existing := map[string]bool{}
	for _, n := range queryStrings(t, d, `SELECT name FROM sqlite_master WHERE type = 'table'`) {
		existing[n] = true
	}
	for tbl, reason := range instanceTables {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("instance table %s has no reason", tbl)
		}
		if !existing[tbl] {
			t.Errorf("instance table %s is not in the latest schema: remove it from instanceTables", tbl)
			continue
		}
		if cols := queryStrings(t, d, `SELECT name FROM pragma_table_info(?) WHERE name = 'user_id'`, tbl); len(cols) > 0 {
			t.Errorf("instance table %s has a user_id column: it is scoped, not instance-wide", tbl)
		}
	}
}
