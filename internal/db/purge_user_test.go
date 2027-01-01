package db

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/allister/allister/internal/auth"
)

// purge runs auth.PurgeUserTx for userID in its own transaction.
func purge(t *testing.T, d *sql.DB, userID int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := auth.PurgeUserTx(ctx, tx, userID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// openSeeded returns the seeded fixture migrated to the latest version (every
// table has rows, all of them user 1's) and its dump.
func openSeeded(t *testing.T) (*sql.DB, map[string][]string) {
	t.Helper()
	p, _ := seededAt28(t)
	d, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, dumpTables(t, d, nil)
}

// TestPurgeUserLeavesNothing: purging the user who owns every row of the
// seeded fixture leaves no row of theirs in any table; another user's row,
// setting and job, the instance mode, the instance bookkeeping and a
// malformed job stay.
func TestPurgeUserLeavesNothing(t *testing.T) {
	d, before := openSeeded(t)
	mustExec(t, d, `INSERT INTO users(id, username, created_at) VALUES(2, 'second', 't')`)
	mustExec(t, d, `INSERT INTO settings(key, value) VALUES('u.2.time_zone', 'UTC')`)
	mustExec(t, d, `INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES('h1', 1, 't', '2099-01-01T00:00:00Z')`)
	mustExec(t, d, `INSERT INTO jobs(kind, payload_json, state, run_after) VALUES('sync_item', '{"user_id":2,"item_id":1}', 'pending', 't')`)
	// user 1's own keys look like other users' keys only by prefix
	mustExec(t, d, `INSERT INTO settings(key, value) VALUES('u.10.time_zone', 'UTC'), ('u.1x', 'v')`)
	if n := rowCount(t, d, `SELECT count(*) FROM settings WHERE key GLOB 'u.1.*'`); n < 10 {
		t.Fatalf("the fixture has only %d settings of user 1", n)
	}

	purge(t, d, 1)

	after := dumpTables(t, d, nil)
	for tbl, rows := range after {
		switch tbl {
		case "users":
			if got := queryStrings(t, d, `SELECT id FROM users`); !slices.Equal(got, []string{"2"}) {
				t.Errorf("users = %v", got)
			}
		case "settings":
			got := queryStrings(t, d, `SELECT key FROM settings ORDER BY key`)
			if want := []string{"access.mode", "u.10.time_zone", "u.1x", "u.2.time_zone"}; !slices.Equal(got, want) {
				t.Errorf("settings = %v, want %v", got, want)
			}
		case "jobs":
			// left: user 2's job, the malformed row and the finished jobs
			// 00031 left without a user (they belong to no one)
			got := queryStrings(t, d, `SELECT payload_json FROM jobs
				WHERE NOT (state = 'done' AND json_valid(payload_json) AND json_type(payload_json, '$.user_id') IS NULL) ORDER BY id`)
			if want := []string{"not json", `{"user_id":2,"item_id":1}`}; !slices.Equal(got, want) {
				t.Errorf("jobs = %v, want %v", got, want)
			}
			if n := rowCount(t, d, `SELECT count(*) FROM jobs WHERE state = 'done'`); n != 6 {
				t.Errorf("%d finished jobs without a user, want the fixture's 6", n)
			}
		case "progress_upgrades", "user_ids":
			if !slices.Equal(rows, before[tbl]) {
				t.Errorf("%s changed: %v", tbl, rows)
			}
		default:
			if len(rows) != 0 {
				t.Errorf("%s keeps %d rows: %v", tbl, len(rows), rows)
			}
		}
	}
	if _, ok := after["invites"]; !ok {
		t.Error("the dump misses invites")
	}
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM goose_db_version`); n == 0 {
		t.Error("goose_db_version emptied")
	}
}

// seedSecondUser gives user 2 rows in every table that belongs to a user
// (through user_id, a parent, sessions, invites, settings and jobs).
func seedSecondUser(t *testing.T, d *sql.DB) {
	t.Helper()
	x := func(q string, args ...any) { mustExec(t, d, q, args...) }
	const ts = seedStamp
	x(`INSERT INTO users(id, username, password_hash, created_at) VALUES(2, 'second', 'pbkdf2-sha256$x', ?)`, ts)
	x(`INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at) VALUES('hash-2', 2, ?1, ?1, '2099-01-01T00:00:00Z')`, ts)
	x(`INSERT INTO invites(token_hash, created_by, created_at, expires_at) VALUES('inv-2', 2, ?1, '2099-01-01T00:00:00Z')`, ts)
	x(`INSERT INTO settings(key, value) VALUES('u.2.time_zone', 'UTC'), ('u.2.plugin.anime.enabled', '1'), ('u.2.access.calendar_token', 'cal-2')`)
	x(`INSERT INTO jobs(kind, payload_json, state, run_after) VALUES('sync_item', '{"user_id":2,"item_id":1001,"plugin_id":"anime"}', 'running', ?1),
		('import_run', '{"user_id":2,"import_id":1001}', 'failed', ?1)`, ts)

	// the same source identity as user 1's item 3, owned by user 2
	for _, id := range []int{1001, 1002} {
		x(`INSERT INTO items(id, user_id, plugin_id, kind, source, source_id, cover_path, sync_state) VALUES(?, 2, 'anime', 'anime', 'anilist', ?, 'covers/03.jpg', 'synced')`,
			id, map[int]string{1001: "s3", 1002: "s6"}[id])
		x(`INSERT INTO item_titles(item_id, lang, text) VALUES(?, 'en', 'Title 3')`, id)
		x(`INSERT INTO item_fields(item_id, key, vtype, num) VALUES(?, 'year', 'num', 2003)`, id)
		x(`INSERT INTO external_ids(item_id, type, value) VALUES(?, 'sample', 'ext-3')`, id)
		x(`INSERT INTO item_terms(item_id, kind, term, term_key) VALUES(?, 'genre', 'Drama', 'drama')`, id)
		x(`INSERT INTO item_links(item_id, seq, label, url) VALUES(?, 0, 'Official', 'https://example.test/official')`, id)
		x(`INSERT INTO entries(item_id, added_at, updated_at) VALUES(?, ?2, ?2)`, id, ts)
	}
	x(`INSERT INTO item_aliases(user_id, item_id, plugin_id, kind, source, source_id) VALUES(2, 1001, 'book', 'book', 'openlib', 'gone-1')`)
	x(`INSERT INTO dismissed_duplicates(item_a, item_b, dismissed_at) VALUES(1001, 1002, ?)`, ts)
	x(`INSERT INTO relations(item_id, seq, kind) VALUES(1001, 0, 'sequel')`)
	x(`INSERT INTO people(id, user_id, plugin_id, source, source_id, name, image_path) VALUES(1001, 2, 'anime', 'anilist', 'p1', 'Aoi Voice', 'covers/p1.jpg')`)
	x(`INSERT INTO credits(item_id, seq, role, person_id) VALUES(1001, 0, 'Voice', 1001)`)
	x(`INSERT INTO entry_runs(id, item_id, number, status, created_at, updated_at) VALUES(10011, 1001, 1, 'completed', ?1, ?1)`, ts)
	x(`UPDATE entries SET display_run_id = 10011 WHERE item_id = 1001`)
	x(`INSERT INTO run_progress(run_id, key, value) VALUES(10011, 'count', 3)`)
	x(`INSERT INTO unit_notes(run_id, progress_key, unit, body, created_at, updated_at) VALUES(10011, 'count', 1, 'mine', ?1, ?1)`, ts)
	x(`INSERT INTO entry_events(item_id, occurred_at, event_type, progress_key, new_num, origin, run_id) VALUES(1001, ?, 'progress', 'count', 3, 'manual', 10011)`, ts)
	x(`INSERT INTO user_tags(id, user_id, name, name_key, created_at) VALUES(1001, 2, 'Favourite', 'favourite', ?)`, ts)
	x(`INSERT INTO entry_user_tags(item_id, tag_id) VALUES(1001, 1001)`)
	x(`INSERT INTO lists(id, user_id, name, name_key, created_at, updated_at) VALUES(1001, 2, 'Weekend', 'weekend', ?1, ?1)`, ts)
	x(`INSERT INTO list_items(list_id, item_id, position, added_at) VALUES(1001, 1001, 1, ?)`, ts)
	x(`INSERT INTO series(id, user_id, uid, plugin_id, kind, title, created_at, updated_at, linked_item_id) VALUES(1001, 2, 'uid-main', 'anime', 'anime', 'Main Saga', ?1, ?1, 1002)`, ts)
	x(`INSERT INTO series_parts(series_id, item_id, position) VALUES(1001, 1001, 1)`)
	x(`INSERT INTO series_fields(series_id, key, vtype, text) VALUES(1001, 'publisher', 'text', 'Acme')`)
	x(`INSERT INTO goals(id, user_id, year, metric, target, created_at) VALUES(1001, 2, 2026, 'finished', 5, ?)`, ts)
	x(`INSERT INTO item_schedules(item_id, synced_at) VALUES(1001, ?)`, ts)
	x(`INSERT INTO airings(item_id, season, number, airs_at) VALUES(1001, 0, 1, '2026-03-02T09:00:00Z')`)
	x(`INSERT INTO notified_releases(item_id, season, number, notified_at) VALUES(1001, 0, 1, ?)`, ts)
	x(`INSERT INTO notified_returns(item_id, season, notified_at) VALUES(1001, 2, ?)`, ts)
	x(`INSERT INTO achievements(item_id, key, seq, name, unlocked, unlocked_at) VALUES(1001, 'a', 0, 'First', 1, ?)`, ts)
	x(`INSERT INTO achievement_sets(item_id, completed_total) VALUES(1001, 1)`)
	x(`INSERT INTO item_groups(item_id, number, units) VALUES(1001, 1, 12)`)
	x(`INSERT INTO item_group_syncs(item_id, synced_at) VALUES(1001, ?)`, ts)
	x(`INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(1001, 'cover', ?)`, ts)
	x(`INSERT INTO notified_sequels(user_id, kind, source, source_id, notified_at) VALUES(2, 'anime', 'anilist', 'seq-1', ?)`, ts)
	x(`INSERT INTO imports(id, user_id, filename, state, plugin_id, importer_id) VALUES(1001, 2, 'list.xml', 'running', 'anime', 'xml')`)
	x(`INSERT INTO import_rows(import_id, seq, title, item_id) VALUES(1001, 0, 'Title 3', 1001)`)
	x(`INSERT INTO source_refresh_runs(id, user_id, plugin_id, started_at, total) VALUES(1001, 2, 'anime', ?, 2)`, ts)
	x(`INSERT INTO fonts(id, user_id, name, file, format, size) VALUES(1001, 2, 'Alpha', 'alpha.woff2', 'woff2', 1234)`)
}

// TestPurgeSecondUserKeepsTheFirst: purging user 2, who has rows in every
// table a user owns (some sharing names, files and source identities with
// user 1's), returns the database to exactly the seeded dump of user 1: no
// row of user 2 is left anywhere and no row of user 1 changed.
func TestPurgeSecondUserKeepsTheFirst(t *testing.T) {
	d, before := openSeeded(t)
	seedSecondUser(t, d)
	with := dumpTables(t, d, nil)
	for tbl, rows := range with {
		if _, instance := map[string]bool{"progress_upgrades": true, "user_ids": true}[tbl]; instance {
			continue
		}
		if len(rows) <= len(before[tbl]) {
			t.Errorf("seedSecondUser adds no row to %s", tbl)
		}
	}
	if v := fkViolations(t, d); len(v) != 0 {
		t.Fatalf("foreign key violations after seeding: %v", v)
	}

	purge(t, d, 2)

	after := dumpTables(t, d, nil)
	compareDumps(t, before, after)
	for tbl := range before {
		if _, ok := after[tbl]; !ok {
			t.Errorf("%s missing after the purge", tbl)
		}
	}
	for _, tbl := range v28Tables(t, d) {
		for _, col := range queryStrings(t, d, `SELECT name FROM pragma_table_info(?) WHERE name IN ('user_id', 'created_by', 'used_by')`, tbl) {
			if n := rowCount(t, d, `SELECT count(*) FROM "`+tbl+`" WHERE `+col+` = 2`); n != 0 {
				t.Errorf("%s.%s = 2 in %d rows", tbl, col, n)
			}
		}
	}
	if n := rowCount(t, d, `SELECT count(*) FROM settings WHERE key LIKE 'u.2.%'`); n != 0 {
		t.Errorf("%d settings of user 2 left", n)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM jobs WHERE payload_json LIKE '%"user_id":2%'`); n != 0 {
		t.Errorf("%d jobs of user 2 left", n)
	}
	if v := fkViolations(t, d); len(v) != 0 {
		t.Errorf("foreign key violations: %v", v)
	}
	if !strings.Contains(strings.Join(after["users"], "\n"), "id=1") {
		t.Error("user 1 is gone")
	}
}
