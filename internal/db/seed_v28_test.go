package db

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The fixture below is a Go builder rather than a committed binary so a
// reviewer can read it. It fills a database migrated to exactly version 28
// with data shaped like a real install: three plugins, a manual item, local
// covers, a merged-away item, shared people, runs and events of every origin,
// series, goals, imports, settings of every key family and queued jobs in
// every state. Later migration tests seed it, migrate and compare.

const seedStamp = "2026-03-01T10:00:00Z"

// v28Tables returns every user table name of the database, sorted.
func v28Tables(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name <> 'goose_db_version' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// dumpTables returns, per table, its rows as sorted strings. The columns of a
// row are in name order and the columns listed in drop (table -> columns) are
// left out. NULL, text and numbers print distinguishably.
func dumpTables(t *testing.T, d *sql.DB, drop map[string][]string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, tbl := range v28Tables(t, d) {
		rows, err := d.Query(`SELECT * FROM "` + tbl + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var keep []int
		for i, c := range cols {
			if !slices.Contains(drop[tbl], c) {
				keep = append(keep, i)
			}
		}
		slices.SortFunc(keep, func(a, b int) int { return strings.Compare(cols[a], cols[b]) })
		lines := []string{}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, 0, len(keep))
			for _, i := range keep {
				switch v := vals[i].(type) {
				case nil:
					parts = append(parts, cols[i]+"=NULL")
				case []byte:
					parts = append(parts, fmt.Sprintf("%s=b%q", cols[i], v))
				case string:
					parts = append(parts, fmt.Sprintf("%s=%q", cols[i], v))
				default:
					parts = append(parts, fmt.Sprintf("%s=%v", cols[i], v))
				}
			}
			lines = append(lines, strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		slices.Sort(lines)
		out[tbl] = lines
	}
	return out
}

// seedV28 fills a database migrated to exactly version 28.
func seedV28(t *testing.T, d *sql.DB) {
	t.Helper()
	x := func(q string, args ...any) { mustExec(t, d, q, args...) }
	const ts = seedStamp

	// user 1 (created by 00028) gets a name, a password and two sessions
	x(`UPDATE users SET username = 'owner', password_hash = '$argon2id$v=19$seed' WHERE id = 1`)
	x(`INSERT INTO sessions(token_hash, user_id, created_at, last_seen_at, expires_at, label) VALUES
		('hash-a', 1, ?1, ?1, '2026-04-01T00:00:00Z', 'laptop'),
		('hash-b', 1, ?1, ?1, '2026-04-02T00:00:00Z', 'phone')`, ts)

	// items: 40, three plugins; item 1 is manual
	plugins := []struct{ id, kind, source string }{{"anime", "anime", "anilist"}, {"book", "book", "openlib"}, {"tv", "series", "tmdb"}}
	for i := 1; i <= 40; i++ {
		p := plugins[i%3]
		source, sid := p.source, fmt.Sprintf("s%d", i)
		cover, banner, thumb, trailer, csrc := "", "", "", "", ""
		state := "synced"
		if i == 1 {
			source, sid, state = "manual", "m1", "manual"
		}
		if i%4 == 0 {
			cover, csrc = fmt.Sprintf("covers/%02d.jpg", i), "https://img.example/c.jpg"
		}
		if i%8 == 0 {
			banner = fmt.Sprintf("covers/b%02d.jpg", i)
			thumb = fmt.Sprintf("covers/t%02d.jpg", i)
			trailer = "https://video.example/t"
		}
		if i == 39 {
			state = "pending"
		}
		x(`INSERT INTO items(id, plugin_id, kind, source, source_id, cover_path, external_url, sync_state, progress_keys, created_at, updated_at, cover_source, banner_path, trailer_url, trailer_thumb)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			i, p.id, p.kind, source, sid, cover, "https://example.test/"+sid, state, `["count"]`, ts, ts, csrc, banner, trailer, thumb)
		x(`INSERT INTO item_titles(item_id, lang, text) VALUES(?, 'en', ?), (?, 'orig', ?)`, i, fmt.Sprintf("Title %d", i), i, fmt.Sprintf("Original %d", i))
		x(`INSERT INTO item_fields(item_id, key, vtype, text, num, date, seq) VALUES
			(?, 'year', 'num', NULL, ?, NULL, 0), (?, 'status', 'text', 'finished', NULL, NULL, 0), (?, 'start', 'date', NULL, NULL, '2020-01-01', 0)`,
			i, 2000+i, i, i)
		x(`INSERT INTO external_ids(item_id, type, value) VALUES(?, 'sample', ?)`, i, fmt.Sprintf("ext-%d", i))
		x(`INSERT INTO item_terms(item_id, kind, term, term_key, rank, spoiler, seq) VALUES(?, 'genre', 'Drama', 'drama', NULL, 0, 0), (?, 'tag', 'Twist', 'twist', 80, 1, 1)`, i, i)
		x(`INSERT INTO item_links(item_id, seq, label, url) VALUES(?, 0, 'Official', 'https://example.test/official')`, i)
	}
	// a merged-away item: its identity survives as an alias of item 2
	x(`INSERT INTO item_aliases(item_id, plugin_id, kind, source, source_id) VALUES(2, 'book', 'book', 'openlib', 'gone-1')`)
	x(`INSERT INTO dismissed_duplicates(item_a, item_b, dismissed_at) VALUES(3, 6, ?)`, ts)
	x(`INSERT INTO relations(item_id, seq, kind, source, source_id, kind_item, cover_url, url, titles_json, fields_json) VALUES
		(3, 0, 'sequel', 'anilist', 's6', 'anime', 'https://img.example/r.jpg', 'https://example.test/r', '["Title 6"]', '{"year":2006}'),
		(6, 0, 'prequel', 'anilist', 's3', 'anime', '', '', '[]', '{}')`)

	// people shared by credits, one with a counterpart
	x(`INSERT INTO people(id, plugin_id, source, source_id, name, image_path, external_url) VALUES
		(1, 'anime', 'anilist', 'p1', 'Aoi Voice', 'covers/p1.jpg', 'https://example.test/p1'),
		(2, 'anime', 'anilist', 'p2', 'Kenji Director', '', ''),
		(3, 'book', 'openlib', 'p3', 'Mara Author', 'covers/p3.jpg', '')`)
	x(`INSERT INTO credits(item_id, seq, role, person_id, counterpart_person_id, counterpart_role, detail) VALUES
		(3, 0, 'Voice', 1, 2, 'Character', 'main'),
		(6, 0, 'Voice', 1, 2, 'Character', ''),
		(6, 1, 'Director', 2, NULL, '', ''),
		(2, 0, 'Author', 3, NULL, '', '')`)

	// entries: items 1..30 are on the list; 31..40 are cached only
	for i := 1; i <= 30; i++ {
		x(`INSERT INTO entries(item_id, notes, added_at, updated_at) VALUES(?, ?, ?, ?)`, i, fmt.Sprintf("note %d", i), ts, ts)
		runs := 1 + i%3
		for n := 1; n <= runs; n++ {
			status := []string{"planned", "active", "paused", "completed", "dropped"}[(i+n)%5]
			var rating any
			if i%2 == 0 {
				rating = i % 11
			}
			started, finished := any(nil), any(nil)
			if status == "completed" {
				started, finished = "2026-01-01", "2026-01-20"
			}
			id := i*10 + n
			x(`INSERT INTO entry_runs(id, item_id, number, status, rating, review, started_on, finished_on, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
				id, i, n, status, rating, "review", started, finished, ts, ts)
			x(`INSERT INTO run_progress(run_id, key, value) VALUES(?, 'count', ?)`, id, n*3)
			if n == 1 {
				x(`UPDATE entries SET display_run_id = ? WHERE item_id = ?`, id, i)
			}
		}
	}
	x(`INSERT INTO unit_notes(run_id, progress_key, unit, body, created_at, updated_at) VALUES(11, 'count', 2, 'good one', ?1, ?1), (11, 'count', 3, 'better', ?1, ?1)`, ts)
	for k, origin := range []string{"manual", "import", "restore", "bulk"} {
		x(`INSERT INTO entry_events(item_id, occurred_at, event_type, progress_key, old_num, new_num, old_text, new_text, origin, run_id) VALUES
			(?, ?, 'progress', 'count', 1, 2, '', '', ?, ?), (?, ?, 'status', '', NULL, NULL, 'planned', 'active', ?, NULL), (?, ?, 'rating', '', NULL, 8, '', '', ?, ?)`,
			k+1, ts, origin, (k+1)*10+1, k+1, ts, origin, k+1, ts, origin, (k+1)*10+1)
	}

	// tags and lists
	x(`INSERT INTO user_tags(id, name, name_key, created_at) VALUES(1, 'Favourite', 'favourite', ?1), (2, 'Rewatch', 'rewatch', ?1)`, ts)
	x(`INSERT INTO entry_user_tags(item_id, tag_id) VALUES(1, 1), (2, 1), (3, 2)`)
	x(`INSERT INTO lists(id, name, name_key, manual_order, created_at, updated_at) VALUES(1, 'Weekend', 'weekend', 0, ?1, ?1), (2, 'Queue', 'queue', 1, ?1, ?1)`, ts)
	x(`INSERT INTO list_items(list_id, item_id, position, added_at) VALUES(1, 1, 1, ?1), (1, 2, 2, ?1), (2, 3, 1, ?1), (2, 2, 2, ?1)`, ts)

	// series: a main one and a spin-off child with a linked item and data
	x(`INSERT INTO series(id, uid, plugin_id, kind, title, created_at, updated_at, cover_path, description, started_on, ended_on, finished, parts_total, linked_item_id, parent_id) VALUES
		(1, 'uid-main', 'anime', 'anime', 'Main Saga', ?1, ?1, NULL, 'The saga', '2020-01-01', NULL, 0, 6, NULL, NULL),
		(2, 'uid-side', 'anime', 'anime', 'Side Story', ?1, ?1, 'covers/s2.jpg', NULL, NULL, NULL, 1, 2, 6, 1)`, ts)
	x(`INSERT INTO series_parts(series_id, item_id, position, spin_off) VALUES(1, 3, 1, 0), (1, 9, 2, 0), (2, 6, 1, 1)`)
	x(`INSERT INTO series_fields(series_id, key, vtype, text, num, date, seq) VALUES(1, 'publisher', 'text', 'Acme', NULL, NULL, 0), (2, 'year', 'num', NULL, 2011, NULL, 0)`)

	// goals of every metric, one without a plugin
	x(`INSERT INTO goals(id, year, plugin_id, metric, target, label, created_at) VALUES
		(1, 2026, NULL, 'finished', 50, '', ?1), (2, 2026, 'anime', 'hours', 100, 'Hours', ?1),
		(3, 2026, 'book', 'units', 4000, '', ?1), (4, 2026, 'tv', 'backlog', 10, 'Clear it', ?1)`, ts)

	// schedules, airings, notified releases, dismissed attention, notified sequels
	x(`INSERT INTO item_schedules(item_id, synced_at) VALUES(3, ?1), (6, ?1)`, ts)
	x(`INSERT INTO airings(item_id, season, number, airs_at) VALUES(3, 0, 1, '2026-03-02T09:00:00Z'), (3, 0, 2, '2026-03-09T09:00:00Z'), (6, 1, 1, '2026-03-05T09:00:00Z')`)
	x(`INSERT INTO notified_releases(item_id, season, number, notified_at) VALUES(3, 0, 1, ?1)`, ts)
	x(`INSERT INTO dismissed_attention(item_id, problem, dismissed_at) VALUES(4, 'cover', ?1), (5, 'rating', ?1)`, ts)
	x(`INSERT INTO notified_sequels(kind, source, source_id, notified_at) VALUES('anime', 'anilist', 'seq-1', ?1), ('book', 'openlib', 'seq-2', ?1)`, ts)

	// imports (one row linked to an item) and refresh runs
	x(`INSERT INTO imports(id, filename, state, total, ignored, created_at, finished_at, note, plugin_id, importer_id, mode) VALUES
		(1, 'list.xml', 'done', 2, 0, ?1, ?1, 'ok', 'anime', 'xml', 'skip'),
		(2, '', 'running', 1, 0, ?1, NULL, NULL, 'book', 'account', 'merge')`, ts)
	x(`INSERT INTO import_rows(import_id, seq, external_id, title, outcome, item_id, message, data, external_id_type) VALUES
		(1, 0, 'e1', 'Title 3', 'imported', 3, '', '{"status":"completed"}', 'sample'),
		(1, 1, 'e2', 'Unknown', 'failed', NULL, 'not found', '{}', 'sample'),
		(2, 0, 'e3', 'Title 2', 'pending', NULL, '', '{}', 'sample')`)
	x(`INSERT INTO source_refresh_runs(id, plugin_id, started_at, finished_at, total, updated, unchanged, failed, failed_titles, stopped) VALUES
		(1, 'anime', ?1, ?1, 30, 20, 8, 2, '["Title 3","Title 6"]', ''), (2, 'book', ?1, NULL, 10, 3, 0, 0, '[]', 'rate limited')`, ts)
	x(`INSERT INTO fonts(id, name, file, format, size, created_at) VALUES(1, 'Alpha', 'alpha.woff2', 'woff2', 1234, ?1), (2, 'Beta', 'beta.ttf', 'truetype', 5678, ?1)`, ts)
	x(`INSERT INTO progress_upgrades(plugin_id, kind, upgrade_id, items, applied_at) VALUES('anime', 'anime', 'u1', 12, ?1), ('book', 'book', 'u2', 3, ?1)`, ts)

	// settings: one row per key family
	set := map[string]string{
		"time_zone": "Europe/Berlin", "list_paging": "pages",
		"appearance.preset": "midnight", "appearance.palette": `{"accent":"#4f46e5"}`, "appearance.font": "alpha", "appearance.font_scale": "110",
		"backup.config": `{"enabled":true,"every":"daily"}`, "backup.state": `{"last":"2026-02-28"}`,
		"backup.secret.password": "s3cret-backup", "backup.secret.token": "tok-backup",
		"notify.config": `{"channel":"webhook"}`, "notify.secret.url": "https://hooks.example/x", "notify.secret.token": "tok-notify",
		"notify.release_watermark": ts, "covers.sweep": `{"after":42}`,
		"notify.sequel.run_started": ts, "notify.sequel.last_run": ts,
		"source.tmdb.key": "tmdb-key", "source.igdb.client_id": "igdb-id", "source.igdb.client_secret": "igdb-secret",
		"access.mode": "password", "access.calendar_token": "cal-token-0123456789",
	}
	for _, id := range []string{"anime", "book", "tv"} {
		set["plugin."+id+".enabled"] = "1"
		set["plugin."+id+".title_lang"] = "orig"
		set["plugin."+id+".columns."+id] = `["title","rating"]`
		set["plugin."+id+".home.view"] = "cards"
		set["plugin."+id+".home.statuses"] = "active,planned"
		set["plugin."+id+".idle_days"] = "30"
		set["plugin."+id+".hide_adult"] = "1"
		set["plugin."+id+".import.xml.mode"] = "merge"
		set["plugin."+id+".import.xml.account"] = "someone"
		set["plugin."+id+".import.xml.schedule"] = "weekly"
	}
	for k, v := range set {
		x(`INSERT INTO settings(key, value) VALUES(?, ?)`, k, v)
	}

	// jobs of every kind in every state, plus one malformed payload
	kinds := []struct{ kind, payload string }{
		{"sync_item", `{"item_id":3,"plugin_id":"anime"}`},
		{"refresh_item", `{"run_id":1,"item_id":3,"plugin_id":"anime"}`},
		{"sync_schedule", `{"item_id":6,"plugin_id":"anime"}`},
		{"sequel_check", `{"item_id":2,"plugin_id":"book"}`},
		{"import_run", `{"import_id":2,"plugin_id":"book"}`},
		{"scheduled_import", `{"plugin_id":"anime","importer_id":"xml"}`},
	}
	for _, k := range kinds {
		for _, st := range []string{"pending", "running", "failed", "done"} {
			fin := any(nil)
			if st == "done" || st == "failed" {
				fin = ts
			}
			x(`INSERT INTO jobs(kind, payload_json, state, attempts, run_after, last_error, partials, finished_at) VALUES(?,?,?,?,?,?,?,?)`,
				k.kind, k.payload, st, len(st)%3, ts, map[bool]string{true: "boom", false: ""}[st == "failed"], 0, fin)
		}
	}
	x(`INSERT INTO jobs(kind, payload_json, state, attempts, run_after) VALUES('sync_item', 'not json', 'pending', 0, ?)`, ts)
}

func TestSeedV28IsRealShaped(t *testing.T) {
	d := openAt(t, tempPath(t), 28)
	defer d.Close()
	seedV28(t, d)
	tables := v28Tables(t, d)
	if len(tables) < 30 {
		t.Fatalf("only %d tables: %v", len(tables), tables)
	}
	// every table of the v28 schema has rows (catches a table added later
	// without seed data)
	for _, tbl := range tables {
		if rowCount(t, d, "SELECT count(*) FROM "+tbl) == 0 {
			t.Errorf("%s empty", tbl)
		}
	}
	rows, err := d.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var tbl, parent string
		var rowid, fk any
		_ = rows.Scan(&tbl, &rowid, &parent, &fk)
		t.Errorf("foreign key violation in %s (parent %s)", tbl, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	var integrity string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q, %v", integrity, err)
	}
	// the views resolve
	if want, got := rowCount(t, d, `SELECT count(*) FROM entries`), rowCount(t, d, `SELECT count(*) FROM entry_state`); want != got || want != 30 {
		t.Fatalf("entries=%d entry_state=%d", want, got)
	}
	if rowCount(t, d, `SELECT count(*) FROM display_progress`) == 0 {
		t.Fatal("display_progress empty")
	}
	// every origin and every job state is present
	if n := rowCount(t, d, `SELECT count(DISTINCT origin) FROM entry_events`); n != 4 {
		t.Fatalf("origins = %d", n)
	}
	if n := rowCount(t, d, `SELECT count(DISTINCT state) FROM jobs`); n != 4 {
		t.Fatalf("job states = %d", n)
	}
	if n := rowCount(t, d, `SELECT count(*) FROM items`); n != 40 {
		t.Fatalf("items = %d", n)
	}
}

func TestDumpTablesIsStable(t *testing.T) {
	d := openAt(t, tempPath(t), 28)
	defer d.Close()
	seedV28(t, d)
	a := dumpTables(t, d, nil)
	b := dumpTables(t, d, nil)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatal("two dumps of the same database differ")
	}
	if len(a["items"]) != 40 || !strings.Contains(a["items"][0], "plugin_id=") {
		t.Fatalf("items dump: %d rows, first %q", len(a["items"]), a["items"][0])
	}
	c := dumpTables(t, d, map[string][]string{"items": {"plugin_id"}})
	for _, line := range c["items"] {
		if strings.Contains(line, "plugin_id=") {
			t.Fatalf("plugin_id not dropped: %s", line)
		}
	}
	if !strings.Contains(c["items"][0], "kind=") {
		t.Fatal("other items columns lost")
	}
	if fmt.Sprint(a["people"]) != fmt.Sprint(c["people"]) || fmt.Sprint(a["jobs"]) != fmt.Sprint(c["jobs"]) {
		t.Fatal("dropping an items column changed other tables")
	}
}
