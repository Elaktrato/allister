package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// userScopeRoots are the 11 tables that carry user_id after 00029.
var userScopeRoots = []string{"items", "people", "item_aliases", "series", "lists", "user_tags", "goals", "imports", "source_refresh_runs", "notified_sequels", "fonts"}

// withoutUserID is the dumpTables drop list for the new column.
func withoutUserID() map[string][]string {
	m := map[string][]string{}
	for _, t := range userScopeRoots {
		m[t] = []string{"user_id"}
	}
	return m
}

// seededAt28 returns the path of a seeded version-28 database and its dump.
func seededAt28(t *testing.T) (string, map[string][]string) {
	t.Helper()
	p := tempPath(t)
	d := openAt(t, p, 28)
	seedV28(t, d)
	before := dumpTables(t, d, nil)
	d.Close()
	return p, before
}

// fkViolations lists the tables PRAGMA foreign_key_check reports.
func fkViolations(t *testing.T, q interface {
	Query(string, ...any) (*sql.Rows, error)
}) []string {
	t.Helper()
	rows, err := q.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var tbl, parent string
		var rowid, fk any
		if err := rows.Scan(&tbl, &rowid, &parent, &fk); err != nil {
			t.Fatal(err)
		}
		out = append(out, tbl+"->"+parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func compareDumps(t *testing.T, want, got map[string][]string) {
	t.Helper()
	for tbl, rows := range want {
		if !slices.Equal(rows, got[tbl]) {
			t.Errorf("%s changed:\n before %v\n after  %v", tbl, rows, got[tbl])
		}
	}
	for tbl := range got {
		if _, ok := want[tbl]; !ok {
			t.Errorf("new table %s", tbl)
		}
	}
}

func hasColumn(t *testing.T, d *sql.DB, table, col string) bool {
	t.Helper()
	return rowCount(t, d, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, col) == 1
}

func TestUserScopeMigrationKeepsEveryRow(t *testing.T) {
	p, before := seededAt28(t)
	d0 := openAt(t, p, 28)
	entryState := rowCount(t, d0, `SELECT count(*) FROM entry_state`)
	display := rowCount(t, d0, `SELECT count(*) FROM display_progress`)
	d0.Close()

	d := openAt(t, p, 29)
	defer d.Close()
	compareDumps(t, before, dumpTables(t, d, withoutUserID()))
	for _, tbl := range userScopeRoots {
		if !hasColumn(t, d, tbl, "user_id") {
			t.Errorf("%s has no user_id", tbl)
			continue
		}
		if n := rowCount(t, d, `SELECT count(*) FROM `+tbl+` WHERE user_id IS NOT 1`); n != 0 {
			t.Errorf("%s: %d rows not owned by user 1", tbl, n)
		}
		if rowCount(t, d, `SELECT count(*) FROM `+tbl) == 0 {
			t.Errorf("%s empty after the migration", tbl)
		}
	}
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}
	var integrity string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q, %v", integrity, err)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM entry_state`); n != entryState {
		t.Errorf("entry_state = %d, want %d", n, entryState)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM display_progress`); n != display {
		t.Errorf("display_progress = %d, want %d", n, display)
	}
	if v, err := goose.GetDBVersion(d); err != nil || v != 29 {
		t.Fatalf("version = %d, %v", v, err)
	}
}

// uniqueKeys lists the unique indexes (constraints and primary keys) of
// table as comma-joined column lists.
func uniqueKeys(t *testing.T, d *sql.DB, table string) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM pragma_index_list(?) WHERE "unique" = 1`, table)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	var out []string
	for _, n := range names {
		cr, err := d.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, n)
		if err != nil {
			t.Fatal(err)
		}
		var cols []string
		for cr.Next() {
			var c string
			if err := cr.Scan(&c); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c)
		}
		if err := cr.Err(); err != nil {
			t.Fatal(err)
		}
		cr.Close()
		out = append(out, strings.Join(cols, ","))
	}
	slices.Sort(out)
	return out
}

func TestUserScopeSchema(t *testing.T) {
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	want := map[string][]string{
		"items":            {"user_id,plugin_id,kind,source,source_id"},
		"people":           {"user_id,plugin_id,source,source_id"},
		"item_aliases":     {"user_id,plugin_id,kind,source,source_id"},
		"series":           {"user_id,uid"},
		"lists":            {"user_id,name_key"},
		"user_tags":        {"user_id,name_key"},
		"fonts":            {"user_id,file"},
		"notified_sequels": {"user_id,kind,source,source_id"},
	}
	for tbl, keys := range want {
		if got := uniqueKeys(t, d, tbl); !slices.Equal(got, keys) {
			t.Errorf("%s unique keys = %v, want %v", tbl, got, keys)
		}
	}
	for _, tbl := range userScopeRoots {
		var ref, onDelete string
		err := d.QueryRow(`SELECT "table", on_delete FROM pragma_foreign_key_list(?) WHERE "from" = 'user_id'`, tbl).Scan(&ref, &onDelete)
		if err != nil || ref != "users" || onDelete != "CASCADE" {
			t.Errorf("%s user_id references %q on delete %q (%v)", tbl, ref, onDelete, err)
		}
		var notNull int
		var dflt sql.NullString
		if err := d.QueryRow(`SELECT "notnull", dflt_value FROM pragma_table_info(?) WHERE name = 'user_id'`, tbl).Scan(&notNull, &dflt); err != nil || notNull != 1 || dflt.String != "1" {
			t.Errorf("%s user_id notnull=%d default=%q (%v)", tbl, notNull, dflt.String, err)
		}
	}
	for idx, tbl := range map[string]string{
		"series_linked_item": "series", "series_parent": "series", "item_aliases_item": "item_aliases",
		"imports_user": "imports", "goals_user_year": "goals", "source_refresh_runs_user": "source_refresh_runs",
	} {
		if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ? AND tbl_name = ?`, idx, tbl); n != 1 {
			t.Errorf("index %s on %s missing", idx, tbl)
		}
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name = 'goals_year'`); n != 0 {
		t.Error("goals_year still exists")
	}
	// the foreign keys of the children still name the rebuilt tables
	for child, parent := range map[string]string{"credits": "people", "entries": "items", "series_parts": "series", "list_items": "lists", "entry_user_tags": "user_tags"} {
		if n := rowCount(t, d, `SELECT count(*) FROM pragma_foreign_key_list(?) WHERE "table" = ?`, child, parent); n == 0 {
			t.Errorf("%s lost its reference to %s", child, parent)
		}
	}
	// every trigger the migration promises exists
	var triggers []string
	for _, tbl := range userScopeRoots {
		triggers = append(triggers, tbl+"_user_fixed")
	}
	for _, tbl := range []string{"list_items", "entry_user_tags", "series_parts", "credits", "dismissed_duplicates", "import_rows", "series", "item_aliases"} {
		triggers = append(triggers, tbl+"_same_user_ins", tbl+"_same_user_upd")
	}
	for _, tr := range triggers {
		if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = ?`, tr); n != 1 {
			t.Errorf("trigger %s missing", tr)
		}
	}
}

// openWithUserTwo opens a fresh latest database that has a user 2.
func openWithUserTwo(t *testing.T) *sql.DB {
	t.Helper()
	d, err := Open(tempPath(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(2, 'two', 't')`)
	return d
}

func TestSameIdentityForTwoUsers(t *testing.T) {
	d := openWithUserTwo(t)
	mustExec(t, d, `INSERT INTO items(id, user_id, plugin_id, kind, source, source_id) VALUES(1, 1, 'p', 'k', 's', '1'), (2, 2, 'p', 'k', 's', '1')`)
	cases := []struct{ name, insert string }{
		{"items", `INSERT INTO items(user_id, plugin_id, kind, source, source_id) VALUES(?, 'p', 'k', 's', '9')`},
		{"people", `INSERT INTO people(user_id, plugin_id, source, source_id) VALUES(?, 'p', 's', '1')`},
		{"lists", `INSERT INTO lists(user_id, name, name_key, created_at, updated_at) VALUES(?, 'A', 'a', 't', 't')`},
		{"user_tags", `INSERT INTO user_tags(user_id, name, name_key, created_at) VALUES(?, 'A', 'a', 't')`},
		{"series", `INSERT INTO series(user_id, uid, plugin_id, kind, title, created_at, updated_at) VALUES(?, 'u1', 'p', 'k', 'T', 't', 't')`},
		{"fonts", `INSERT INTO fonts(user_id, name, file, format, size) VALUES(?, 'F', 'f.woff2', 'woff2', 1)`},
		{"notified_sequels", `INSERT INTO notified_sequels(user_id, kind, source, source_id, notified_at) VALUES(?, 'k', 's', '1', 't')`},
		{"item_aliases", `INSERT INTO item_aliases(user_id, item_id, plugin_id, kind, source, source_id) VALUES(?, ?, 'p', 'k', 's', 'old')`},
	}
	for _, c := range cases {
		args := func(u int) []any {
			if c.name == "item_aliases" {
				return []any{u, u} // item u is owned by user u
			}
			return []any{u}
		}
		for _, u := range []int{1, 2} {
			if _, err := d.Exec(c.insert, args(u)...); err != nil {
				t.Errorf("%s for user %d: %v", c.name, u, err)
			}
		}
		if _, err := d.Exec(c.insert, args(1)...); err == nil || !strings.Contains(err.Error(), "UNIQUE") {
			t.Errorf("%s: a second row for user 1: %v", c.name, err)
		}
	}
}

// expectCrossUser runs q and wants the cross-user refusal.
func expectCrossUser(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err == nil || !strings.Contains(err.Error(), "cross-user reference") {
		t.Errorf("%s %v: want cross-user reference, got %v", q, args, err)
	}
}

func TestCrossUserLinksAreRefused(t *testing.T) {
	d := openWithUserTwo(t)
	// items 1, 2 (user 1) and 3, 4 (user 2), each with an entry
	mustExec(t, d, `INSERT INTO items(id, user_id, plugin_id, kind, source, source_id) VALUES
		(1, 1, 'p', 'k', 's', '1'), (2, 1, 'p', 'k', 's', '2'), (3, 2, 'p', 'k', 's', '1'), (4, 2, 'p', 'k', 's', '2')`)
	mustExec(t, d, `INSERT INTO entries(item_id, added_at, updated_at) VALUES (1,'t','t'), (2,'t','t'), (3,'t','t'), (4,'t','t')`)
	mustExec(t, d, `INSERT INTO lists(id, user_id, name, name_key, created_at, updated_at) VALUES (1, 1, 'L', 'l', 't', 't'), (2, 2, 'L', 'l', 't', 't')`)
	mustExec(t, d, `INSERT INTO user_tags(id, user_id, name, name_key, created_at) VALUES (1, 1, 'T', 't', 't'), (2, 2, 'T', 't', 't')`)
	mustExec(t, d, `INSERT INTO series(id, user_id, uid, plugin_id, kind, title, created_at, updated_at) VALUES (1, 1, 'a', 'p', 'k', 'S', 't', 't'), (2, 2, 'a', 'p', 'k', 'S', 't', 't')`)
	mustExec(t, d, `INSERT INTO people(id, user_id, plugin_id, source, source_id) VALUES (1, 1, 'p', 's', 'x'), (2, 2, 'p', 's', 'x')`)
	mustExec(t, d, `INSERT INTO imports(id, user_id) VALUES (1, 1), (2, 2)`)

	// list_items
	expectCrossUser(t, d, `INSERT INTO list_items(list_id, item_id, position, added_at) VALUES (1, 3, 1, 't')`)
	mustExec(t, d, `INSERT INTO list_items(list_id, item_id, position, added_at) VALUES (1, 1, 1, 't')`)
	expectCrossUser(t, d, `UPDATE list_items SET item_id = 3 WHERE list_id = 1 AND item_id = 1`)
	expectCrossUser(t, d, `UPDATE list_items SET list_id = 2 WHERE list_id = 1 AND item_id = 1`)
	// entry_user_tags
	expectCrossUser(t, d, `INSERT INTO entry_user_tags(item_id, tag_id) VALUES (3, 1)`)
	mustExec(t, d, `INSERT INTO entry_user_tags(item_id, tag_id) VALUES (1, 1)`)
	expectCrossUser(t, d, `UPDATE entry_user_tags SET tag_id = 2 WHERE item_id = 1`)
	// series_parts
	expectCrossUser(t, d, `INSERT INTO series_parts(series_id, item_id, position) VALUES (1, 3, 1)`)
	mustExec(t, d, `INSERT INTO series_parts(series_id, item_id, position) VALUES (1, 1, 1)`)
	expectCrossUser(t, d, `UPDATE series_parts SET item_id = 3 WHERE series_id = 1`)
	// credits: person and counterpart
	expectCrossUser(t, d, `INSERT INTO credits(item_id, seq, person_id) VALUES (1, 0, 2)`)
	expectCrossUser(t, d, `INSERT INTO credits(item_id, seq, person_id, counterpart_person_id) VALUES (1, 0, 1, 2)`)
	mustExec(t, d, `INSERT INTO credits(item_id, seq, person_id, counterpart_person_id) VALUES (1, 0, 1, 1)`)
	mustExec(t, d, `INSERT INTO credits(item_id, seq, person_id) VALUES (1, 1, 1)`)
	expectCrossUser(t, d, `UPDATE credits SET person_id = 2 WHERE item_id = 1 AND seq = 0`)
	expectCrossUser(t, d, `UPDATE credits SET counterpart_person_id = 2 WHERE item_id = 1 AND seq = 1`)
	// dismissed_duplicates
	expectCrossUser(t, d, `INSERT INTO dismissed_duplicates(item_a, item_b, dismissed_at) VALUES (1, 3, 't')`)
	mustExec(t, d, `INSERT INTO dismissed_duplicates(item_a, item_b, dismissed_at) VALUES (1, 2, 't')`)
	expectCrossUser(t, d, `UPDATE dismissed_duplicates SET item_b = 3 WHERE item_a = 1`)
	// import_rows (an unlinked row is fine)
	expectCrossUser(t, d, `INSERT INTO import_rows(import_id, seq, item_id) VALUES (1, 1, 3)`)
	mustExec(t, d, `INSERT INTO import_rows(import_id, seq, item_id) VALUES (1, 1, 1), (2, 1, NULL)`)
	expectCrossUser(t, d, `UPDATE import_rows SET item_id = 3 WHERE import_id = 1`)
	expectCrossUser(t, d, `UPDATE import_rows SET item_id = 1 WHERE import_id = 2`)
	// series.linked_item_id and series.parent_id
	expectCrossUser(t, d, `INSERT INTO series(user_id, uid, plugin_id, kind, title, created_at, updated_at, linked_item_id) VALUES (1, 'b', 'p', 'k', 'S', 't', 't', 3)`)
	expectCrossUser(t, d, `INSERT INTO series(user_id, uid, plugin_id, kind, title, created_at, updated_at, parent_id) VALUES (1, 'c', 'p', 'k', 'S', 't', 't', 2)`)
	mustExec(t, d, `INSERT INTO series(id, user_id, uid, plugin_id, kind, title, created_at, updated_at, linked_item_id, parent_id) VALUES (3, 1, 'd', 'p', 'k', 'S', 't', 't', 2, 1)`)
	expectCrossUser(t, d, `UPDATE series SET linked_item_id = 3 WHERE id = 3`)
	expectCrossUser(t, d, `UPDATE series SET parent_id = 2 WHERE id = 3`)
	// item_aliases: the alias belongs to its item's user
	expectCrossUser(t, d, `INSERT INTO item_aliases(user_id, item_id, plugin_id, kind, source, source_id) VALUES (1, 3, 'p', 'k', 's', 'z')`)
	expectCrossUser(t, d, `INSERT INTO item_aliases(item_id, plugin_id, kind, source, source_id) VALUES (3, 'p', 'k', 's', 'z')`) // default user 1
	mustExec(t, d, `INSERT INTO item_aliases(user_id, item_id, plugin_id, kind, source, source_id) VALUES (2, 3, 'p', 'k', 's', 'z'), (1, 1, 'p', 'k', 's', 'z')`)
	expectCrossUser(t, d, `UPDATE item_aliases SET item_id = 2 WHERE user_id = 2`)
	mustExec(t, d, `UPDATE item_aliases SET item_id = 2 WHERE user_id = 1`)

	// deleting a parent still works (ON DELETE SET NULL / CASCADE fire the
	// update triggers with NULL)
	mustExec(t, d, `DELETE FROM items WHERE id = 2`)
	if n := rowCount(t, d, `SELECT count(*) FROM series WHERE id = 3 AND linked_item_id IS NULL`); n != 1 {
		t.Error("linked item not cleared")
	}

	// user_id of a root row never changes (every root has a row by now)
	mustExec(t, d, `INSERT INTO goals(user_id, year, metric, target, created_at) VALUES (1, 2026, 'finished', 1, 't')`)
	mustExec(t, d, `INSERT INTO source_refresh_runs(user_id, plugin_id, started_at, total) VALUES (1, 'p', 't', 1)`)
	mustExec(t, d, `INSERT INTO fonts(user_id, name, file, format, size) VALUES (1, 'F', 'f', 'woff2', 1)`)
	mustExec(t, d, `INSERT INTO notified_sequels(user_id, kind, source, source_id, notified_at) VALUES (1, 'k', 's', '1', 't')`)
	for _, tbl := range userScopeRoots {
		if rowCount(t, d, `SELECT count(*) FROM `+tbl) == 0 {
			t.Fatalf("%s has no row to update", tbl)
		}
		mustExec(t, d, `UPDATE `+tbl+` SET user_id = user_id`) // a no-op update is fine
		if _, err := d.Exec(`UPDATE ` + tbl + ` SET user_id = 3 - user_id`); err == nil || !strings.Contains(err.Error(), "user_id cannot change") {
			t.Errorf("%s: UPDATE user_id: %v", tbl, err)
		}
	}
	if n := rowCount(t, d, `SELECT count(*) FROM items WHERE user_id = 2`); n != 2 {
		t.Errorf("user 2 owns %d items, want 2", n)
	}
}

func TestUserScopeMigrationRerunIsNoop(t *testing.T) {
	p, _ := seededAt28(t)
	d := openAt(t, p, 29)
	defer d.Close()
	before := dumpTables(t, d, nil)
	// 00030 renames the settings keys and 00031 adds the user to queued
	// job payloads (each proven by its own test): compare the rest
	keys := map[string][]string{"settings": {"key"}, "jobs": {"payload_json"}}
	beforeValues := dumpTables(t, d, keys)
	schema := func() string {
		rows, err := d.Query(`SELECT type || ' ' || name || ' ' || coalesce(sql, '') FROM sqlite_master ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			b.WriteString(s + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	s := schema()
	for i := range 2 {
		if err := upUserScope(context.Background(), d); err != nil {
			t.Fatalf("rerun %d: %v", i, err)
		}
	}
	compareDumps(t, before, dumpTables(t, d, nil))
	if schema() != s {
		t.Error("a rerun changed the schema")
	}
	// the crash case: the work committed but goose did not record 29
	mustExec(t, d, `DELETE FROM goose_db_version WHERE version_id = 29`)
	d.Close()
	d2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	// Open goes on to the latest version (see keys above)
	if v, err := goose.GetDBVersion(d2); err != nil || v != latestVersion {
		t.Fatalf("version = %d, %v", v, err)
	}
	// 00032 adds users columns and the invites table, 00033 the user_ids
	// table; nothing else changes
	got := dumpTables(t, d2, keys)
	delete(got, "invites")
	delete(got, "user_ids")
	delete(got, "notified_returns") // 00036, empty
	delete(got, "achievements")     // 00037, empty
	delete(got, "achievement_sets") // 00037, empty
	delete(got, "item_groups")      // 00039, empty
	delete(got, "item_group_syncs") // 00039, empty
	got["users"] = dumpTables(t, d2, map[string][]string{"users": {"is_admin", "last_active_at", "profile_accounts", "profile_link_hash", "profile_link_token"}})["users"]
	compareDumps(t, beforeValues, got)
}

// plantDanglingCredit inserts a credit of a missing item with foreign keys
// off on one connection.
func plantDanglingCredit(t *testing.T, d *sql.DB) {
	t.Helper()
	plantDanglingCredits(t, d, 1)
}

// plantDanglingCredits inserts n credits of missing items (9001, 9002, ...)
// with foreign keys off on one connection.
func plantDanglingCredits(t *testing.T, d *sql.DB, n int) {
	t.Helper()
	ctx := context.Background()
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	qs := []string{`PRAGMA foreign_keys=OFF`}
	for i := 1; i <= n; i++ {
		qs = append(qs, fmt.Sprintf(`INSERT INTO credits(item_id, seq, person_id) VALUES (%d, 0, (SELECT min(id) FROM people))`, 9000+i))
	}
	qs = append(qs, `PRAGMA foreign_keys=ON`)
	for _, q := range qs {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// danglingRowids are the rowids of the credits of missing items, in order.
func danglingRowids(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT rowid FROM credits WHERE item_id > 9000 ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(id))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUserScopeMigrationReportsPreexistingBrokenRefs(t *testing.T) {
	p := tempPath(t)
	d := openAt(t, p, 28)
	defer d.Close()
	seedV28(t, d)
	plantDanglingCredits(t, d, 12)
	ids := danglingRowids(t, d)
	before := dumpTables(t, d, nil)
	err := goose.Up(d, "migrations")
	if err == nil {
		t.Fatal("Up succeeded over broken references")
	}
	msg := err.Error()
	for _, want := range []string{
		"pre-existing broken references (not caused by this upgrade; nothing was changed)",
		"credits -> items: 12 rows (rowids " + strings.Join(ids[:10], ", ") + ", ...)",
		"find them with: sqlite3 " + p + " 'PRAGMA foreign_key_check;'",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, ids[10]+",") || strings.Contains(msg, ids[11]+")") {
		t.Errorf("more than 10 rowids listed: %s", msg)
	}
	if hasColumn(t, d, "items", "user_id") {
		t.Error("items has user_id")
	}
	compareDumps(t, before, dumpTables(t, d, nil))
}

func TestForeignKeyCheckListsCountsAndRowids(t *testing.T) {
	p := tempPath(t)
	d := openAt(t, p, 28)
	defer d.Close()
	seedV28(t, d)
	plantDanglingCredits(t, d, 2)
	ids := danglingRowids(t, d)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = foreignKeyCheck(context.Background(), tx)
	want := "user scope: dangling references in credits -> items: 2 rows (rowids " + strings.Join(ids, ", ") +
		"); find them with: sqlite3 " + p + " 'PRAGMA foreign_key_check;'; nothing was changed"
	if err == nil || err.Error() != want {
		t.Fatalf("foreignKeyCheck = %v\nwant %s", err, want)
	}
	if err := preexistingRefs(context.Background(), tx); err == nil || !strings.Contains(err.Error(), "pre-existing broken references") {
		t.Fatalf("preexistingRefs = %v", err)
	}
}

func TestUserScopeMigrationFailureRollsBack(t *testing.T) {
	p := tempPath(t)
	d := openAt(t, p, 28)
	defer d.Close()
	seedV28(t, d)
	plantDanglingCredit(t, d)
	before := dumpTables(t, d, nil)
	err := goose.Up(d, "migrations")
	if err == nil || !strings.Contains(err.Error(), "credits") {
		t.Fatalf("Up = %v, want a failure naming credits", err)
	}
	if hasColumn(t, d, "items", "user_id") {
		t.Error("items has user_id after a failed migration")
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE name LIKE '%\_new' ESCAPE '\' OR type = 'trigger'`); n != 0 {
		t.Errorf("%d leftovers of the failed migration", n)
	}
	if v, err := goose.GetDBVersion(d); err != nil || v != 28 {
		t.Fatalf("version = %d, %v", v, err)
	}
	compareDumps(t, before, dumpTables(t, d, nil))
}

// fkOn reads PRAGMA foreign_keys of the pool's (only) connection.
func fkOn(t *testing.T, d *sql.DB) int {
	t.Helper()
	return rowCount(t, d, `PRAGMA foreign_keys`)
}

func TestUserScopeMigrationLeavesForeignKeysOn(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			d, err := open(tempPath(t))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.SetMaxOpenConns(1)
			if err := setupGoose(); err != nil {
				t.Fatal(err)
			}
			if err := goose.UpTo(d, "migrations", 28); err != nil {
				t.Fatal(err)
			}
			seedV28(t, d)
			if fail {
				plantDanglingCredit(t, d)
			}
			err = goose.Up(d, "migrations")
			if (err != nil) != fail {
				t.Fatalf("Up = %v", err)
			}
			if fkOn(t, d) != 1 {
				t.Fatal("foreign keys are off after the migration")
			}
			// and a rerun on the same pool keeps them on as well
			if err := upUserScope(context.Background(), d); (err != nil) != fail {
				t.Fatalf("rerun = %v", err)
			}
			if fkOn(t, d) != 1 {
				t.Fatal("foreign keys are off after the rerun")
			}
		})
	}
}

// columnShape is the schema of table without SQL formatting: its columns,
// foreign keys and indexes.
func columnShape(t *testing.T, d *sql.DB, table string) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT name || ' ' || type || ' ' || "notnull" || ' ' || coalesce(dflt_value, 'NULL') || ' ' || pk FROM pragma_table_info(?) ORDER BY cid`,
		`SELECT "from" || '>' || "table" || '.' || coalesce("to", '') || ' ' || on_delete FROM pragma_foreign_key_list(?) ORDER BY "from"`,
		`SELECT "unique" || ' ' || origin || ' ' || (SELECT group_concat(name) FROM pragma_index_info(l.name)) FROM pragma_index_list(?) l ORDER BY 1`,
		`SELECT name FROM sqlite_master WHERE type = 'index' AND sql IS NOT NULL AND tbl_name = ? ORDER BY name`,
	} {
		rows, err := d.Query(q, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			b.WriteString(s + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return b.String()
}

func TestUserScopeMigrationDown(t *testing.T) {
	ref := openAt(t, tempPath(t), 28)
	defer ref.Close()
	p, before := seededAt28(t)
	d := openAt(t, p, 29)
	defer d.Close()
	if err := goose.DownTo(d, "migrations", 28); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range userScopeRoots {
		if got, want := columnShape(t, d, tbl), columnShape(t, ref, tbl); got != want {
			t.Errorf("%s after down:\n%s\nwant:\n%s", tbl, got, want)
		}
	}
	if n := rowCount(t, d, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger'`); n != 0 {
		t.Errorf("%d triggers left", n)
	}
	compareDumps(t, before, dumpTables(t, d, nil))
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}
	if fkOn(t, d) != 1 {
		t.Error("foreign keys off after down")
	}
	// up again: identical to the first upgrade
	if err := goose.UpTo(d, "migrations", 29); err != nil {
		t.Fatal(err)
	}
	compareDumps(t, before, dumpTables(t, d, withoutUserID()))
}

func TestUserScopeMigrationDownRefusesOtherUsersRows(t *testing.T) {
	d := openWithUserTwo(t)
	mustExec(t, d, `INSERT INTO lists(user_id, name, name_key, created_at, updated_at) VALUES (2, 'L', 'l', 't', 't')`)
	err := goose.DownTo(d, "migrations", 28)
	if err == nil || !strings.Contains(err.Error(), "lists") {
		t.Fatalf("DownTo = %v, want a refusal naming lists", err)
	}
	if !hasColumn(t, d, "lists", "user_id") || rowCount(t, d, `SELECT count(*) FROM lists WHERE user_id = 2`) != 1 {
		t.Fatal("the refused down changed the data")
	}
	if v, err := goose.GetDBVersion(d); err != nil || v != 29 {
		t.Fatalf("version = %d, %v", v, err)
	}
}

// TestGoMigrationFilesAreListed: every Go migration file (migrate_NNNNN_name.go)
// is listed in GoMigrationNames as NNNNN_name.go, and every listed name has
// its file, so the guard's migration order check sees all of them.
func TestGoMigrationFilesAreListed(t *testing.T) {
	files, err := filepath.Glob("migrate_*.go")
	if err != nil {
		t.Fatal(err)
	}
	listed := GoMigrationNames()
	var found []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		name := strings.TrimPrefix(f, "migrate_")
		found = append(found, name)
		if !slices.Contains(listed, name) {
			t.Errorf("%s is not listed in GoMigrationNames as %s", f, name)
		}
	}
	for _, n := range listed {
		if !slices.Contains(found, n) {
			t.Errorf("GoMigrationNames lists %s but migrate_%s does not exist", n, n)
		}
	}
	if len(found) == 0 {
		t.Fatal("no Go migration files found")
	}
}
