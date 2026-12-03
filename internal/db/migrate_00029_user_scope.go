package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pressly/goose/v3"
)

// Migration 00029 gives every per-user root table a user_id (NOT NULL,
// default 1, references users ON DELETE CASCADE) and makes the unique keys
// per user. Every existing row belongs to user 1. Child tables inherit the
// user through their parent; triggers refuse a child that links two roots of
// different users, and a root row's user_id never changes.
//
// It is a Go migration because a table rebuild needs foreign keys off: goose
// runs SQL migrations in a transaction with foreign keys on, where DROP TABLE
// deletes every child row through ON DELETE CASCADE. PRAGMA foreign_keys is
// a no-op inside a transaction, so it is switched off on one pinned
// connection before BEGIN, checked with PRAGMA foreign_key_check before
// COMMIT and switched back on afterwards.
func init() {
	goose.AddNamedMigrationNoTxContext("00029_user_scope.go", upUserScope, downUserScope)
}

// userColumn is the column every root table gains.
const userColumn = `user_id INTEGER NOT NULL DEFAULT 1 REFERENCES users(id) ON DELETE CASCADE`

// userRoots are the tables that carry user_id after this migration.
var userRoots = []string{"items", "people", "item_aliases", "series", "lists", "user_tags", "goals", "imports", "source_refresh_runs", "notified_sequels", "fonts"}

// rebuild is one table rebuilt in both directions. cols are its columns at
// version 28 (copied by name); up and down create <name>_new.
type rebuild struct {
	name     string
	cols     string
	up, down string
	// userFrom is the user_id copied by the up direction ("1" unless set).
	userFrom string
	// upIdx and downIdx recreate the indexes after the rename.
	upIdx, downIdx []string
}

var userRebuilds = []rebuild{
	{
		name: "items",
		cols: "id, plugin_id, kind, source, source_id, cover_path, external_url, sync_state, progress_keys, created_at, updated_at, cover_source, banner_path, trailer_url, trailer_thumb",
		up: `CREATE TABLE items_new (
    id            INTEGER PRIMARY KEY,
    plugin_id     TEXT NOT NULL,
    kind          TEXT NOT NULL,
    source        TEXT NOT NULL,
    source_id     TEXT NOT NULL,
    cover_path    TEXT NOT NULL DEFAULT '',
    external_url  TEXT NOT NULL DEFAULT '',
    sync_state    TEXT NOT NULL DEFAULT 'pending',
    progress_keys TEXT NOT NULL DEFAULT '[]',
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    cover_source  TEXT NOT NULL DEFAULT '',
    banner_path   TEXT NOT NULL DEFAULT '',
    trailer_url   TEXT NOT NULL DEFAULT '',
    trailer_thumb TEXT NOT NULL DEFAULT '',
    ` + userColumn + `,
    UNIQUE (user_id, plugin_id, kind, source, source_id)
)`,
		down: `CREATE TABLE items_new (
    id            INTEGER PRIMARY KEY,
    plugin_id     TEXT NOT NULL,
    kind          TEXT NOT NULL,
    source        TEXT NOT NULL,
    source_id     TEXT NOT NULL,
    cover_path    TEXT NOT NULL DEFAULT '',
    external_url  TEXT NOT NULL DEFAULT '',
    sync_state    TEXT NOT NULL DEFAULT 'pending',
    progress_keys TEXT NOT NULL DEFAULT '[]',
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    cover_source  TEXT NOT NULL DEFAULT '',
    banner_path   TEXT NOT NULL DEFAULT '',
    trailer_url   TEXT NOT NULL DEFAULT '',
    trailer_thumb TEXT NOT NULL DEFAULT '',
    UNIQUE (plugin_id, kind, source, source_id)
)`,
	},
	{
		name: "people",
		cols: "id, plugin_id, source, source_id, name, image_path, external_url",
		up: `CREATE TABLE people_new (
    id           INTEGER PRIMARY KEY,
    plugin_id    TEXT NOT NULL,
    source       TEXT NOT NULL,
    source_id    TEXT NOT NULL,
    name         TEXT NOT NULL DEFAULT '',
    image_path   TEXT NOT NULL DEFAULT '',
    external_url TEXT NOT NULL DEFAULT '',
    ` + userColumn + `,
    UNIQUE (user_id, plugin_id, source, source_id)
)`,
		down: `CREATE TABLE people_new (
    id           INTEGER PRIMARY KEY,
    plugin_id    TEXT NOT NULL,
    source       TEXT NOT NULL,
    source_id    TEXT NOT NULL,
    name         TEXT NOT NULL DEFAULT '',
    image_path   TEXT NOT NULL DEFAULT '',
    external_url TEXT NOT NULL DEFAULT '',
    UNIQUE (plugin_id, source, source_id)
)`,
	},
	{
		name: "item_aliases",
		cols: "item_id, plugin_id, kind, source, source_id",
		up: `CREATE TABLE item_aliases_new (
    item_id   INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    plugin_id TEXT NOT NULL,
    kind      TEXT NOT NULL,
    source    TEXT NOT NULL,
    source_id TEXT NOT NULL,
    ` + userColumn + `,
    PRIMARY KEY (user_id, plugin_id, kind, source, source_id)
)`,
		down: `CREATE TABLE item_aliases_new (
    item_id   INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    plugin_id TEXT NOT NULL,
    kind      TEXT NOT NULL,
    source    TEXT NOT NULL,
    source_id TEXT NOT NULL,
    PRIMARY KEY (plugin_id, kind, source, source_id)
)`,
		// the alias belongs to its item's user (items is rebuilt first; a
		// dangling alias keeps 1 and fails the foreign key check)
		userFrom: "COALESCE((SELECT i.user_id FROM items i WHERE i.id = item_aliases.item_id), 1)",
		upIdx:    []string{`CREATE INDEX item_aliases_item ON item_aliases(item_id)`},
		downIdx:  []string{`CREATE INDEX item_aliases_item ON item_aliases(item_id)`},
	},
	{
		name: "series",
		cols: "id, uid, plugin_id, kind, title, created_at, updated_at, cover_path, description, started_on, ended_on, finished, parts_total, linked_item_id, parent_id",
		up: `CREATE TABLE series_new (
    id             INTEGER PRIMARY KEY,
    uid            TEXT NOT NULL,
    plugin_id      TEXT NOT NULL,
    kind           TEXT NOT NULL,
    title          TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    cover_path     TEXT,
    description    TEXT,
    started_on     TEXT,
    ended_on       TEXT,
    finished       INTEGER NOT NULL DEFAULT 0,
    parts_total    INTEGER,
    linked_item_id INTEGER REFERENCES items(id) ON DELETE SET NULL,
    parent_id      INTEGER REFERENCES series(id) ON DELETE SET NULL,
    ` + userColumn + `,
    UNIQUE (user_id, uid)
)`,
		down: `CREATE TABLE series_new (
    id             INTEGER PRIMARY KEY,
    uid            TEXT NOT NULL UNIQUE,
    plugin_id      TEXT NOT NULL,
    kind           TEXT NOT NULL,
    title          TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    updated_at     TEXT NOT NULL,
    cover_path     TEXT,
    description    TEXT,
    started_on     TEXT,
    ended_on       TEXT,
    finished       INTEGER NOT NULL DEFAULT 0,
    parts_total    INTEGER,
    linked_item_id INTEGER REFERENCES items(id) ON DELETE SET NULL,
    parent_id      INTEGER REFERENCES series(id) ON DELETE SET NULL
)`,
		upIdx: []string{
			`CREATE INDEX series_linked_item ON series(linked_item_id)`,
			`CREATE INDEX series_parent ON series(parent_id)`,
		},
		downIdx: []string{
			`CREATE INDEX series_linked_item ON series(linked_item_id)`,
			`CREATE INDEX series_parent ON series(parent_id)`,
		},
	},
	{
		name: "lists",
		cols: "id, name, name_key, manual_order, created_at, updated_at",
		up: `CREATE TABLE lists_new (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL,
    name_key     TEXT NOT NULL,
    manual_order INTEGER NOT NULL DEFAULT 0 CHECK (manual_order IN (0, 1)),
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    ` + userColumn + `,
    UNIQUE (user_id, name_key)
)`,
		down: `CREATE TABLE lists_new (
    id           INTEGER PRIMARY KEY,
    name         TEXT NOT NULL,
    name_key     TEXT NOT NULL UNIQUE,
    manual_order INTEGER NOT NULL DEFAULT 0 CHECK (manual_order IN (0, 1)),
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
)`,
	},
	{
		name: "user_tags",
		cols: "id, name, name_key, created_at",
		up: `CREATE TABLE user_tags_new (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    name_key   TEXT NOT NULL,
    created_at TEXT NOT NULL,
    ` + userColumn + `,
    UNIQUE (user_id, name_key)
)`,
		down: `CREATE TABLE user_tags_new (
    id         INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    name_key   TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
)`,
	},
	{
		name: "fonts",
		cols: "id, name, file, format, size, created_at",
		up: `CREATE TABLE fonts_new (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL,
    file        TEXT    NOT NULL,
    format      TEXT    NOT NULL CHECK (format IN ('woff2', 'woff', 'truetype', 'opentype')),
    size        INTEGER NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    ` + userColumn + `,
    UNIQUE (user_id, file)
)`,
		down: `CREATE TABLE fonts_new (
    id          INTEGER PRIMARY KEY,
    name        TEXT    NOT NULL,
    file        TEXT    NOT NULL UNIQUE,
    format      TEXT    NOT NULL CHECK (format IN ('woff2', 'woff', 'truetype', 'opentype')),
    size        INTEGER NOT NULL,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
)`,
	},
	{
		name: "notified_sequels",
		cols: "kind, source, source_id, notified_at",
		up: `CREATE TABLE notified_sequels_new (
    kind        TEXT NOT NULL,
    source      TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    notified_at TEXT NOT NULL,
    ` + userColumn + `,
    PRIMARY KEY (user_id, kind, source, source_id)
)`,
		down: `CREATE TABLE notified_sequels_new (
    kind        TEXT NOT NULL,
    source      TEXT NOT NULL,
    source_id   TEXT NOT NULL,
    notified_at TEXT NOT NULL,
    PRIMARY KEY (kind, source, source_id)
)`,
	},
}

// userAdded are the tables that gain the column in place on the way up (no
// unique key changes) and are rebuilt on the way down, because SQLite cannot
// drop a column that carries a foreign key.
var userAdded = []rebuild{
	{
		name:  "imports",
		cols:  "id, filename, state, total, ignored, created_at, finished_at, note, plugin_id, importer_id, mode",
		upIdx: []string{`CREATE INDEX imports_user ON imports(user_id, id)`},
		down: `CREATE TABLE imports_new (
    id          INTEGER PRIMARY KEY,
    filename    TEXT    NOT NULL DEFAULT '',
    state       TEXT    NOT NULL DEFAULT 'pending',
    total       INTEGER NOT NULL DEFAULT 0,
    ignored     INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    finished_at TEXT,
    note        TEXT,
    plugin_id   TEXT NOT NULL DEFAULT '',
    importer_id TEXT NOT NULL DEFAULT '',
    mode        TEXT NOT NULL DEFAULT 'skip'
)`,
	},
	{
		name: "goals",
		cols: "id, year, plugin_id, metric, target, label, created_at",
		upIdx: []string{
			`DROP INDEX goals_year`,
			`CREATE INDEX goals_user_year ON goals(user_id, year)`,
		},
		down: `CREATE TABLE goals_new (
    id         INTEGER PRIMARY KEY,
    year       INTEGER NOT NULL CHECK (year BETWEEN 1 AND 9999),
    plugin_id  TEXT CHECK (plugin_id IS NULL OR plugin_id <> ''),
    metric     TEXT NOT NULL CHECK (metric IN ('finished', 'hours', 'units', 'backlog')),
    target     INTEGER NOT NULL CHECK (target >= 1),
    label      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL
)`,
		downIdx: []string{`CREATE INDEX goals_year ON goals(year)`},
	},
	{
		name:  "source_refresh_runs",
		cols:  "id, plugin_id, started_at, finished_at, total, updated, unchanged, failed, failed_titles, stopped",
		upIdx: []string{`CREATE INDEX source_refresh_runs_user ON source_refresh_runs(user_id, plugin_id)`},
		down: `CREATE TABLE source_refresh_runs_new (
    id            INTEGER PRIMARY KEY,
    plugin_id     TEXT NOT NULL,
    started_at    TEXT NOT NULL,
    finished_at   TEXT,
    total         INTEGER NOT NULL,
    updated       INTEGER NOT NULL DEFAULT 0,
    unchanged     INTEGER NOT NULL DEFAULT 0,
    failed        INTEGER NOT NULL DEFAULT 0,
    failed_titles TEXT NOT NULL DEFAULT '[]',
    stopped       TEXT NOT NULL DEFAULT ''
)`,
	},
}

// sameUser is one child table that links two roots: cond is true when the
// new row's parents belong to different users, of lists the columns whose
// update is checked.
type sameUser struct{ table, of, cond string }

var sameUserChecks = []sameUser{
	{"list_items", "list_id, item_id",
		`(SELECT user_id FROM lists WHERE id = NEW.list_id) <> (SELECT user_id FROM items WHERE id = NEW.item_id)`},
	{"entry_user_tags", "item_id, tag_id",
		`(SELECT user_id FROM user_tags WHERE id = NEW.tag_id) <> (SELECT user_id FROM items WHERE id = NEW.item_id)`},
	{"series_parts", "series_id, item_id",
		`(SELECT user_id FROM series WHERE id = NEW.series_id) <> (SELECT user_id FROM items WHERE id = NEW.item_id)`},
	{"credits", "item_id, person_id, counterpart_person_id",
		`(SELECT user_id FROM items WHERE id = NEW.item_id) <> (SELECT user_id FROM people WHERE id = NEW.person_id)
     OR (NEW.counterpart_person_id IS NOT NULL
         AND (SELECT user_id FROM items WHERE id = NEW.item_id) <> (SELECT user_id FROM people WHERE id = NEW.counterpart_person_id))`},
	{"dismissed_duplicates", "item_a, item_b",
		`(SELECT user_id FROM items WHERE id = NEW.item_a) <> (SELECT user_id FROM items WHERE id = NEW.item_b)`},
	{"import_rows", "import_id, item_id",
		`NEW.item_id IS NOT NULL
     AND (SELECT user_id FROM imports WHERE id = NEW.import_id) <> (SELECT user_id FROM items WHERE id = NEW.item_id)`},
	{"series", "linked_item_id, parent_id",
		`(NEW.linked_item_id IS NOT NULL AND NEW.user_id <> (SELECT user_id FROM items WHERE id = NEW.linked_item_id))
     OR (NEW.parent_id IS NOT NULL AND NEW.user_id <> (SELECT user_id FROM series WHERE id = NEW.parent_id))`},
	{"item_aliases", "item_id",
		`NEW.user_id <> (SELECT user_id FROM items WHERE id = NEW.item_id)`},
}

// userTriggers are the CREATE TRIGGER statements of the migration. A missing
// parent makes a comparison NULL, so the foreign key reports it instead.
func userTriggers() []string {
	var out []string
	for _, c := range sameUserChecks {
		out = append(out,
			fmt.Sprintf("CREATE TRIGGER %[1]s_same_user_ins BEFORE INSERT ON %[1]s\nWHEN %[2]s\nBEGIN SELECT RAISE(ABORT, 'cross-user reference'); END", c.table, c.cond),
			fmt.Sprintf("CREATE TRIGGER %[1]s_same_user_upd BEFORE UPDATE OF %[3]s ON %[1]s\nWHEN %[2]s\nBEGIN SELECT RAISE(ABORT, 'cross-user reference'); END", c.table, c.cond, c.of))
	}
	for _, t := range userRoots {
		out = append(out, fmt.Sprintf("CREATE TRIGGER %[1]s_user_fixed BEFORE UPDATE OF user_id ON %[1]s\nWHEN NEW.user_id IS NOT OLD.user_id\nBEGIN SELECT RAISE(ABORT, 'user_id cannot change'); END", t))
	}
	return out
}

// userTriggerNames are the names of userTriggers, for the way down.
func userTriggerNames() []string {
	var out []string
	for _, c := range sameUserChecks {
		out = append(out, c.table+"_same_user_ins", c.table+"_same_user_upd")
	}
	for _, t := range userRoots {
		out = append(out, t+"_user_fixed")
	}
	return out
}

// copyTable replaces table with <table>_new: copy every row by column name,
// drop the old table, rename the new one. Foreign keys must be off.
func copyTable(ctx context.Context, tx *sql.Tx, table, ddl, cols, extraCol, extraVal string, idx []string) error {
	stmts := []string{ddl}
	if extraCol != "" {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO %[1]s_new (%[2]s, %[3]s) SELECT %[2]s, %[4]s FROM %[1]s", table, cols, extraCol, extraVal))
	} else {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO %[1]s_new (%[2]s) SELECT %[2]s FROM %[1]s", table, cols))
	}
	stmts = append(stmts,
		fmt.Sprintf("DROP TABLE %s", table),
		fmt.Sprintf("ALTER TABLE %[1]s_new RENAME TO %[1]s", table))
	stmts = append(stmts, idx...)
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("rebuild %s: %w", table, err)
		}
	}
	return nil
}

// hasUserColumn reports whether items carries user_id, i.e. whether the
// migration's work is already committed.
func hasUserColumn(ctx context.Context, tx *sql.Tx) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('items') WHERE name = 'user_id'`).Scan(&n)
	return n == 1, err
}

func upUserScope(ctx context.Context, db *sql.DB) error {
	return withForeignKeysOff(ctx, db, func(tx *sql.Tx) error {
		done, err := hasUserColumn(ctx, tx)
		if err != nil || done {
			return err // a rerun after a committed run is a no-op
		}
		if err := preexistingRefs(ctx, tx); err != nil {
			return err
		}
		for _, r := range userRebuilds {
			from := r.userFrom
			if from == "" {
				from = "1"
			}
			if err := copyTable(ctx, tx, r.name, r.up, r.cols, "user_id", from, r.upIdx); err != nil {
				return err
			}
		}
		for _, r := range userAdded {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+r.name+" ADD COLUMN "+userColumn); err != nil {
				return fmt.Errorf("add user_id to %s: %w", r.name, err)
			}
			for _, s := range r.upIdx {
				if _, err := tx.ExecContext(ctx, s); err != nil {
					return fmt.Errorf("index %s: %w", r.name, err)
				}
			}
		}
		for _, s := range userTriggers() {
			if _, err := tx.ExecContext(ctx, s); err != nil {
				return fmt.Errorf("trigger: %w", err)
			}
		}
		return nil
	})
}

// downUserScope restores the version-28 tables. It refuses while any row
// belongs to a user other than 1: those rows would collide with user 1's
// keys or lose their owner.
func downUserScope(ctx context.Context, db *sql.DB) error {
	return withForeignKeysOff(ctx, db, func(tx *sql.Tx) error {
		done, err := hasUserColumn(ctx, tx)
		if err != nil || !done {
			return err
		}
		if err := preexistingRefs(ctx, tx); err != nil {
			return err
		}
		var owned []string
		for _, t := range userRoots {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+t+" WHERE user_id <> 1").Scan(&n); err != nil {
				return fmt.Errorf("count %s: %w", t, err)
			}
			if n > 0 {
				owned = append(owned, t)
			}
		}
		if len(owned) > 0 {
			return fmt.Errorf("rows of other users than 1 in %s: refusing to drop user_id", strings.Join(owned, ", "))
		}
		for _, name := range userTriggerNames() {
			if _, err := tx.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+name); err != nil {
				return fmt.Errorf("drop trigger %s: %w", name, err)
			}
		}
		for _, r := range slices.Concat(userRebuilds, userAdded) {
			if err := copyTable(ctx, tx, r.name, r.down, r.cols, "", "", r.downIdx); err != nil {
				return err
			}
		}
		return nil
	})
}

// withForeignKeysOff runs fn in one transaction on one pinned connection
// with foreign keys off, commits only when PRAGMA foreign_key_check finds
// nothing and always switches foreign keys back on. A connection that
// cannot be switched back on is discarded, never returned to the pool.
func withForeignKeysOff(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("user scope: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return fmt.Errorf("user scope: foreign keys off: %w", err)
	}
	defer func() {
		if onErr := foreignKeysOn(context.WithoutCancel(ctx), conn); onErr != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, onErr)
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("user scope: %w", err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := foreignKeyCheck(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("user scope: commit: %w", err)
	}
	return nil
}

// foreignKeysOn switches foreign keys back on and confirms it.
func foreignKeysOn(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		return fmt.Errorf("user scope: foreign keys on: %w", err)
	}
	var on int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err != nil {
		return fmt.Errorf("user scope: foreign keys on: %w", err)
	}
	if on != 1 {
		return errors.New("user scope: foreign keys stayed off")
	}
	return nil
}

// brokenRefs summarises PRAGMA foreign_key_check: per table -> parent the
// number of rows and their first 10 rowids, plus a hint where to look. It
// is "" when the check finds nothing.
func brokenRefs(ctx context.Context, tx *sql.Tx) (string, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return "", fmt.Errorf("foreign key check: %w", err)
	}
	defer rows.Close()
	type group struct {
		n      int
		rowids []string
	}
	var order []string
	groups := map[string]*group{}
	for rows.Next() {
		var tbl, parent string
		var rowid sql.NullInt64
		var fk any
		if err := rows.Scan(&tbl, &rowid, &parent, &fk); err != nil {
			return "", fmt.Errorf("foreign key check: %w", err)
		}
		k := tbl + " -> " + parent
		g, ok := groups[k]
		if !ok {
			g = &group{}
			groups[k] = g
			order = append(order, k)
		}
		g.n++
		if len(g.rowids) < 10 {
			id := "?"
			if rowid.Valid {
				id = fmt.Sprint(rowid.Int64)
			}
			g.rowids = append(g.rowids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("foreign key check: %w", err)
	}
	if len(order) == 0 {
		return "", nil
	}
	parts := make([]string, len(order))
	for i, k := range order {
		g := groups[k]
		more := ""
		if g.n > len(g.rowids) {
			more = ", ..."
		}
		parts[i] = fmt.Sprintf("%s: %d rows (rowids %s%s)", k, g.n, strings.Join(g.rowids, ", "), more)
	}
	path := "<db>"
	var seq int
	var name, file string
	if err := tx.QueryRowContext(ctx, `SELECT seq, name, file FROM pragma_database_list WHERE name = 'main'`).Scan(&seq, &name, &file); err == nil && file != "" {
		path = file
	}
	return fmt.Sprintf("%s; find them with: sqlite3 %s 'PRAGMA foreign_key_check;'", strings.Join(parts, "; "), path), nil
}

// preexistingRefs fails when the database already has dangling references
// before anything is rebuilt, so the owner knows the upgrade did not cause
// them.
func preexistingRefs(ctx context.Context, tx *sql.Tx) error {
	report, err := brokenRefs(ctx, tx)
	if err != nil {
		return fmt.Errorf("user scope: %w", err)
	}
	if report != "" {
		return fmt.Errorf("user scope: pre-existing broken references (not caused by this upgrade; nothing was changed): %s", report)
	}
	return nil
}

// foreignKeyCheck fails naming every table with a dangling reference after
// the rebuild.
func foreignKeyCheck(ctx context.Context, tx *sql.Tx) error {
	report, err := brokenRefs(ctx, tx)
	if err != nil {
		return fmt.Errorf("user scope: %w", err)
	}
	if report != "" {
		return fmt.Errorf("user scope: dangling references in %s; nothing was changed", report)
	}
	return nil
}
