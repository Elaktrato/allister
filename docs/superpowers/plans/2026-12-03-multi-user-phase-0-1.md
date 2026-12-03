# Multi-user, phases 0 and 1 (scope guard, per-user schema and core) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every per-user row and setting carries its owner and every core query reaches it only through an explicit user, while the single library (user 1) behaves exactly as today.

**Architecture:** Phase 0 adds a static scope guard (`internal/guard`) that fails on non-test SQL touching a `user_id` table without a `user_id` condition, plus a seeded, real-shaped version-28 database for migration tests. Phase 1 adds the `user_id` columns (one Go migration with foreign keys off on one pinned connection, plus two SQL migrations for settings keys and queued jobs), splits `library` and `settings` into an instance root and a per-user view (`library.New(db, reg).For(userID)`, `settings.New(db).For(userID)`), threads the user explicitly through jobs, importer, notify, autobackup, backup and covers, and makes the web layer take the request's user (user 1 in Open and Password modes). The guard starts with a per-package "not yet ported" list that each porting task shrinks and the last task removes.

**Tech Stack:** Go (pure-Go SQLite `modernc.org/sqlite`, goose v3.29.0 SQL and Go migrations), htmx templates (untouched), no new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-02-multi-user-design.md` (read it fully, including "Builder-check answers"). Also read `AGENTS.md` and `docs/handoff.md`.

## Global Constraints

- "One migration series starting at 00029: add `user_id` (NOT NULL, default 1, FK users) to every top-level per-user table and rebuild the tables whose UNIQUE constraints must include it". "Never edit applied migrations." 00008 stays unused.
- Tables carrying `user_id`: "`items`, `people_g`, `series`, `lists`, `user_tags`, `goals`, `imports`, `source_refresh_runs`, `notified_sequels`, `fonts`, `users`' sessions (already), and `jobs` (payload)". (`people_g` is named `people` since migration 00007.)
- UNIQUE constraints: "`items(user_id, plugin_id, kind, source, source_id)`, `people_g(user_id, plugin_id, source, source_id)`, `series(user_id, uid)`, `lists(user_id, name_key)`, `user_tags(user_id, name_key)`, fonts by `(user_id, file)`".
- "Rebuilds follow the pattern of migrations 00007/00018 (foreign keys off during the rebuild, checked after). All existing rows and queued jobs belong to user 1."
- "child tables keyed by an item or entry inherit the user through their parent."
- "the library gets a per-user view (`lib.For(userID)`) that is the only way to reach per-user queries; `internal/guard` gains a test that fails when non-test SQL touches a table carrying `user_id` without a `user_id` condition (allow-list for the few cross-user statements: cover reference sweep, user deletion, admin counts). This comes before any porting task."
- "Jobs: one shared queue; payloads carry `user_id`; the gate takes (user, plugin). Source pacing stays global per source host". "a running job whose user is gone ends with `ErrPermanent`."
- "Settings: explicit `userID` everywhere (settings and library alike; no context-borne user in core). Global keys: `access.mode` only (plus users/invites tables). Everything else, including today's `access.calendar_token`, moves to `u.<id>.<key>`". "Calendar tokens are unique and resolve to their user." "The time zone is wherever it lives today" (the `time_zone` setting, `TZ` stays the instance default).
- "Covers and people images stay in one folder, stored by content hash so two users' identical covers are one file; cleanup counts references across all users."
- "`internal/library`, `internal/stats`, `internal/jobs`, `internal/notify`, `internal/autobackup`, `internal/importer`, `internal/backup` and `internal/web` get the user explicitly (a `UserID` parameter or a per-user view object), never from a global".
- "Any change for Open or Password mode users beyond what project 1 already does" is an anti-goal; "Losing or reassigning existing data during the migration" is an anti-goal.
- "No media words in core; no inline scripts/styles; colour tokens only; no new dependencies."
- AGENTS.md: write the failing test first and show the real RED run; full suite, `vet` and `fmt` green before every commit; commit prefixes `feat:`/`fix:`/`test:`/`docs:`/`build:`; agents never push. Commands below use `CGO_ENABLED=0 go ...` (Go is on PATH here; `scripts/go.sh` is the equivalent).

## Review Focus

1. **An interrupted or repeated 00029** (crash after the commit but before goose records the version, or a failure midway): the database must stay intact, a rerun must be a no-op, and no pooled connection may be left with foreign keys off. Tests `TestUserScopeMigrationRerunIsNoop`, `TestUserScopeMigrationFailureRollsBack` and `TestUserScopeMigrationLeavesForeignKeysOn` go in Task 3.
2. **Jobs queued before the upgrade** (pending, failed or running sync, refresh, schedule, sequel, import and scheduled-import jobs, plus malformed payloads): they must carry on as user 1, and malformed rows must stay as they are. Test `TestMigrationAddsUserToQueuedJobs` goes in Task 8.
3. **Every settings key family** (plugin, source credential, backup and notify secrets, `covers.sweep`, the release watermark, `access.calendar_token`, `access.mode`): each must move to `u.1.` exactly once with its value byte-identical, `access.mode` must stay put, and no secret may end up readable under both names. Test `TestSettingsKeysMoveToUserOne` goes in Task 7.
4. **An id from another user in a URL or form** (an item, run, series, list, tag, goal or person id posted against the wrong account, or a cross-user link such as adding user 2's item to user 1's list): it must answer not-found and change nothing, and the database itself must refuse cross-user links. Tests `TestCrossUserLinksAreRefused` (Task 3), `TestUserTwoCannotTouchUserOnesRows` (Tasks 4–6) and `TestOtherUsersIDsAnswerNotFound` (Task 11) cover this.
5. **A request or job with no resolvable user** (guard bypassed, `Access` nil in tests, a payload without `user_id`): it must fail closed. Reads must see nothing, writes must fail, and jobs must end permanently instead of falling back to user 1. Tests `TestForZeroSeesNothing` (Task 2), `TestJobWithoutUserIsPermanent` (Task 8) and `TestGuardAlwaysSetsUser` (Task 11) cover this.

## Decisions this plan makes where the spec is silent (controller: please check)

- **Root/view naming.** `library.New(db, reg)` returns `*library.Store` (the instance root) and `(*Store).For(userID) *library.Library` is the per-user view. All 171 existing methods keep the `*Library` receiver. `settings.New(db)` returns the root `*settings.Store`, which only reads and writes instance keys, and `(*Store).For(userID) *settings.User` carries every per-user method.
- **Item aliases get a `user_id` column.** The spec lists `item_aliases` as inherited, but its PRIMARY KEY `(plugin_id, kind, source, source_id)` is global and must become per user, so the key needs the user. A trigger keeps the column equal to the owning item's user.
- **`progress_upgrades` stays instance-wide.** It records upgrades applied to "this installation's items". `ApplyProgressUpgrades` moves to the root and runs over all users. `WipeForReplace` stops deleting the table. That is behaviour-neutral, because `RecordRestoredUpgrades` re-records every installed upgrade after each replace.
- **The settings key rename is a SQL migration (00030), not a Go step.** One `UPDATE` in goose's transaction does the whole rename.
- **Covers sweep state (`covers.sweep`) moves to `u.1.`,** as the spec's "access.mode only" says. Phase 3 may want it as an instance key.
- **Cross-user links are refused by triggers in 00029** (`RAISE(ABORT, 'cross-user reference')`), and `user_id` of a root row is immutable (trigger). This is defence in depth below the library's ownership checks.
- **`user_id` has `ON DELETE CASCADE`.** Phase 2's user deletion then removes the rows. User 1 can never be deleted (phase 2 rule).
- **Imports: "one active import" becomes one per user.** Processing order stays the shared queue's.
- **Phase-3 carry-overs wired to user 1 in `cmd/allister`:** plugin enabled flags (`plugin.Registry`'s `EnabledStore`), source credentials (the plugin callbacks only get a `ctx`), the appearance service (and its CSS cache), the automatic backup runner, the notifier's "last delivery", and the image-sweep loop. The web refuses the backup runner's routes (404) for any user other than the runner's.
- **The `users` columns `is_admin`, `profile_accounts` and `profile_link_token`, and the `invites` table, are phase 2.** Phase 1 adds no user-facing schema.

---

### Task 1: Seeded real-shaped version-28 database (phase 0)

**Files:**
- Create: `internal/db/seed_v28_test.go` (package `db`)
- Modify: `internal/db/db_test.go` (only if a shared helper moves; keep `openAt`, `mustExec`, `rowCount`)

**Interfaces:**
- Consumes: `openAt(t, path, version)`, `mustExec`, `rowCount` from `internal/db/db_test.go`.
- Produces (test helpers used by Tasks 3, 7, 8):
  - `func seedV28(t *testing.T, d *sql.DB)`: fills a database migrated to exactly 28.
  - `func dumpTables(t *testing.T, d *sql.DB, drop map[string][]string) map[string][]string`: per table, its rows as sorted strings (columns in name order, the dropped columns removed). It skips `goose_db_version` and `sqlite_%`.
  - `func v28Tables(t *testing.T, d *sql.DB) []string`: every user table name.

The fixture is a Go builder, not a committed binary, so reviewers can read it. It must look like a real install. Use three plugin ids (`anime`, `book`, `tv`; this is test data, so the guard's media-word rule does not apply). Seed about 40 items, among them a manual item, items with local covers, banners and trailer thumbs, an item merged away (an `item_aliases` row), a dismissed duplicate pair, two people shared by credits with a counterpart, and relations, terms, external ids and links. Seed entries with 1–3 runs, run progress, unit notes, events of every origin (including `bulk`), two user tags, two lists (one manual order), two series (one a spin-off with a parent and a linked item, with `series_fields`), and goals of every metric including a NULL plugin. Seed item schedules, airings, notified releases, dismissed attention, notified sequels, two imports with rows (one with an `item_id`), two refresh runs, two fonts and `progress_upgrades`. Add one `settings` row per key family: `plugin.<id>.enabled/title_lang/columns.<kind>/home.view/home.statuses/idle_days/hide_adult/import.<imp>.mode|account|schedule`, `source.tmdb.key`, `source.igdb.client_id`/`client_secret`, `time_zone`, `list_paging`, `appearance.*`, `backup.config`, `backup.state`, `backup.secret.*`, `notify.config`, `notify.secret.*`, `notify.release_watermark`, `covers.sweep`, `access.mode=password`, and `access.calendar_token`. Seed jobs of kinds `sync_item`, `refresh_item`, `sync_schedule`, `sequel_check`, `import_run` and `scheduled_import` in the states pending, running, failed and done, plus one `not json` payload. Seed user 1 with a username, a password hash and two sessions. Read the real key names from `internal/settings/settings.go` and `internal/appearance/service.go` rather than guessing.

- [ ] **Step 1: Write the failing tests**

```go
func TestSeedV28IsRealShaped(t *testing.T) {
    d := openAt(t, tempPath(t), 28); seedV28(t, d)
    for _, tbl := range v28Tables(t, d) { if rowCount(t, d, "SELECT count(*) FROM "+tbl) == 0 { t.Errorf("%s empty", tbl) } }
    // every table of the v28 schema has rows (catches a table added later without seed data)
    // PRAGMA foreign_key_check returns no rows; PRAGMA integrity_check = "ok"
    // SELECT count(*) FROM entry_state equals the number of entries (views resolve)
}
func TestDumpTablesIsStable(t *testing.T) {
    // two dumps of the same seeded db are equal; dropping a column removes it from every row of that table only
}
```

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/db/ -run 'TestSeedV28|TestDumpTables' -count=1`
Expected: FAIL, build error `undefined: seedV28`.

- [ ] **Step 3: Implement `seedV28`, `dumpTables` and `v28Tables`** in `internal/db/seed_v28_test.go`, inserting with explicit ids.

- [ ] **Step 4: Run them and watch them pass**

Run the same command. Expected: PASS. Then `CGO_ENABLED=0 go test ./... && go vet ./... && gofmt -l .` must come back clean.

- [ ] **Step 5: Commit**

```bash
git add internal/db/seed_v28_test.go
git commit -m "test: seeded real-shaped version 28 database for migration tests"
```

---

### Task 2: Scope guard and the per-user library view (phase 0 plus the first phase-1 seam)

The guard ships first, and is meaningful from day one: every current offender sits in a per-package "not yet ported" list that must shrink. In the same task `library.New` returns the root, and every consumer gets the user-1 view from `cmd/allister`. This is a pure refactor with no behaviour change, and the guard's later steps build on the type split.

**Files:**
- Create: `internal/guard/scope_test.go`
- Modify: `internal/library/library.go` (types `Store` and `Library`, `New`, `For`, `UserID`), `internal/library/wipe.go` (`InTransaction` keeps the user), `internal/library/helpers_test.go` and the other `library` tests that call `New(` (`export_test.go`, `hygiene_test.go`, `items_test.go`, `query_test.go`): `New(d, reg).For(1)`
- Modify: `cmd/allister/main.go` (`libStore := library.New(database, registry)`; `lib := libStore.For(auth.OwnerID)` passed where `lib` went before)
- Modify tests that call `library.New(`: `internal/autobackup/*_test.go`, `internal/backup/backup_test.go`, `internal/backup/upgrades_test.go`, `internal/importer/*_test.go`, `internal/jobs/sync_item_test.go`, `internal/notify/*_test.go`, `internal/plugins/*/..._test.go` (those with `library.New`) and `internal/web/env_test.go` (`e.lib = library.New(d, e.reg).For(1)`)

**Interfaces:**
- Produces:
  - `type Store struct{ db *sql.DB; reg *plugin.Registry }`
  - `func New(db *sql.DB, reg *plugin.Registry) *Store`
  - `func (s *Store) For(userID int64) *Library`: never nil. A `userID <= 0` view is valid but owns nothing (fail-closed).
  - `type Library struct{ db *sql.DB; reg *plugin.Registry; userID int64 }` (the constructor is unexported, so `For` is the only way to get one)
  - `func (l *Library) UserID() int64`
  - `func (l *Library) InTransaction(ctx, fn func(tx *Library) error) error`: the transaction view keeps `l.userID`
  - Guard (test-only, `internal/guard`): `var scopedTables = []string{"items","people","item_aliases","series","lists","user_tags","goals","imports","source_refresh_runs","notified_sequels","fonts"}`; `var pendingScope = map[string]string{"internal/library": "Tasks 4-6", "internal/settings": "Task 7", "internal/appearance": "Task 7", "internal/importer": "Task 9"}`; `var crossUserSQL = map[string]string{}` (key `"<file>:<Func>"` or `"<file>"`, value = reason); `func scopeOffences(fset *token.FileSet, files []*ast.File, consts map[string]string) []offence` with `type offence struct{ File, Func, Table, SQL string }`

**Guard rules** (all in `scope_test.go`):
- Scan the production `.go` files of `coreDirsIn(root)`, the same walk `productionFilesIn` uses, `.go` only. Parse them with `go/parser`.
- A unit is a top-level `FuncDecl` (named `Recv.Method` or `Func`) or a top-level `const`/`var` spec (named `const:Name`). Fold each maximal string expression into one text: string `BasicLit`s, `+` chains, and identifiers naming same-package string constants, so `tablePeople`, `tableRuns` and the like fold. Any other operand becomes a single space.
- A folded string is SQL if it contains an upper-case `SELECT|INSERT|UPDATE|DELETE|WHERE|JOIN|FROM` word. In SQL text a reference is `(?i)\b(FROM|JOIN|INTO|UPDATE)\s+(<scopedTables>)\b`. A scope mention is `\buser_id\s*(=|\bIN\b|\bIS\b)` or `=\s*(\w+\.)?user_id\b`, and an `INSERT INTO <scoped>(…user_id…)` column list counts as one mention.
- **Offence:** a folded SQL string whose number of mentions is lower than its number of references. A `SELECT user_id …` select list does not count. A `UNION` with one scoped side fails.
- Offences in a `pendingScope` package are tolerated. Offences elsewhere fail unless `crossUserSQL` lists the unit.

- [ ] **Step 1: Write the failing tests**

```go
func TestScopeScannerFlagsPlantedSQL(t *testing.T) // parses in-memory sources; table of cases:
//  "SELECT id FROM items WHERE id = ?"                                   -> 1 offence (items)
//  "SELECT id FROM items WHERE user_id = ? AND id = ?"                   -> none
//  "SELECT 1 FROM items WHERE user_id = ?1 UNION SELECT item_id FROM item_aliases WHERE plugin_id = ?" -> 1
//  `"DELETE FROM "+tablePeople+" WHERE id = ?"` with const tablePeople = "people" -> 1 (people)
//  "INSERT INTO items(user_id, plugin_id) VALUES (?, ?)"                 -> none
//  "INSERT INTO items(plugin_id) VALUES (?)"                             -> 1
//  "SELECT user_id FROM imports WHERE id = ?"                            -> 1
//  "could not remove from items list"                                    -> none (not SQL)
//  "SELECT * FROM entries WHERE item_id = ?"                             -> none (not a root table)
//  "FROM series s JOIN items i ON i.id = s.linked_item_id WHERE s.user_id = ?1 AND i.user_id = ?1" -> none
//  const identityWhere = `id = (SELECT id FROM items WHERE plugin_id = ?)` -> 1, Func "const:identityWhere"
func TestSQLTouchingUserTablesIsScoped(t *testing.T)   // real tree: no offence outside pendingScope/crossUserSQL
func TestScopeAllowListsAreNotStale(t *testing.T)      // each pendingScope package still has >=1 offence; each crossUserSQL key matches >=1 offence
func TestScopedTablesCarryUserID(t *testing.T)         // db.Open(temp): every table with a user_id column, except sessions, is in scopedTables (reverse direction added in Task 3)
```

In `internal/library/scope_test.go`:

```go
func TestForKeepsTheUser(t *testing.T)    // New(d, reg).For(7).UserID() == 7; InTransaction's tx view: UserID() == 7
func TestForZeroSeesNothing(t *testing.T) // placeholder assertion now: For(0) is non-nil; tightened in Task 4 (Item -> ErrNoEntry, SaveItem fails)
```

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/guard/ ./internal/library/ -run 'Scope|ScopedTables|ForKeeps|ForZero' -count=1`
Expected: FAIL, `undefined: scopeOffences` and `undefined: Store`.

- [ ] **Step 3: Implement** the guard, the `Store`/`For` split and the `cmd/allister` wiring. Fill `pendingScope` with exactly the four packages. Then run `TestScopeAllowListsAreNotStale` to confirm each one really has an offence today. `crossUserSQL` starts empty.

- [ ] **Step 4: Run the tests and the full suite**

Run the tests from Step 2, then `CGO_ENABLED=0 go test ./... -count=1 && go vet ./... && gofmt -l .`. Expected: all PASS, and `gofmt` prints nothing.

- [ ] **Step 5: Commit**

```bash
git add internal/guard/scope_test.go internal/library cmd/allister internal/autobackup internal/backup internal/importer internal/jobs internal/notify internal/plugins internal/web/env_test.go
git commit -m "test: scope guard for user tables; library root with per-user view"
```

---

### Task 3: Migration 00029, user_id on the root tables

**Files:**
- Create: `internal/db/migrate_00029_user_scope.go` (`func init()` registers `goose.AddNamedMigrationNoTxContext("00029_user_scope.go", upUserScope, nil)`)
- Create: `internal/db/user_scope_migration_test.go`
- Modify: `internal/db/db.go` (`func GoMigrationNames() []string` returns `[]string{"00029_user_scope.go"}`), `internal/db/sync_jobs_test.go` (`latestVersion = 29`), `internal/guard/guard_test.go` (`TestMigrationsAreStrictlyIncreasing` adds `db.GoMigrationNames()` to the `.sql` names)
- Modify: `internal/guard/scope_test.go` (`crossUserSQL["internal/db/migrate_00029_user_scope.go"] = "migration copies whole tables"`, plus the reverse check in `TestScopedTablesCarryUserID`)
- Modify the `ON CONFLICT` targets that must match the new unique keys, writing `l.userID`: `internal/library/credits.go` (people upsert, `ON CONFLICT(user_id, plugin_id, source, source_id)`), `internal/library/backup.go` (people insert around line 1435, user tags around line 1375), `internal/library/bulk.go` (user tags around line 265), `internal/library/usertags.go` (around line 93). Each of these `INSERT`s names `user_id` in its column list.

**Interfaces:**
- Consumes: `seedV28`, `dumpTables`, `v28Tables` (Task 1); `(*Library).UserID()` (Task 2).
- Produces: the schema below. Every later task relies on these columns, keys and triggers.

**How `upUserScope(ctx, db *sql.DB) error` works:**
1. `conn := db.Conn(ctx)`.
2. If `items` already has `user_id` (`pragma_table_info`), return nil. This makes a rerun a no-op.
3. `PRAGMA foreign_keys=OFF` on `conn`, then `tx := conn.BeginTx` (BEGIN IMMEDIATE through `_txlock`). Do every statement below, then `PRAGMA foreign_key_check` must return no rows (otherwise roll back and return an error that names the tables), then commit.
4. Always run `PRAGMA foreign_keys=ON` on the same `conn` afterwards, with a `context.WithoutCancel` context. If that fails, discard the connection: `conn.Raw` returns `driver.ErrBadConn`.

Why this is not a goose SQL migration: goose runs SQL migrations in a transaction with foreign keys on, so `DROP TABLE items` would cascade-delete every child row. Each rebuild is the documented 12-step pattern: create `<t>_new`, copy with explicit ids, `DROP <t>`, `ALTER TABLE <t>_new RENAME TO <t>`, recreate the indexes. The column is always `user_id INTEGER NOT NULL DEFAULT 1 REFERENCES users(id) ON DELETE CASCADE`, appended last. Every existing row gets 1.

**Rebuilt tables** (columns as they stand at version 28, plus `user_id`; CHECKs and defaults kept verbatim):

| Table | Columns kept | New key | Indexes recreated or added |
|---|---|---|---|
| `items` | id, plugin_id, kind, source, source_id, cover_path, external_url, sync_state, progress_keys, created_at, updated_at, cover_source, banner_path, trailer_url, trailer_thumb | `UNIQUE (user_id, plugin_id, kind, source, source_id)` | (the unique index leads with user_id) |
| `people` | id, plugin_id, source, source_id, name, image_path, external_url | `UNIQUE (user_id, plugin_id, source, source_id)` | none |
| `item_aliases` | item_id, plugin_id, kind, source, source_id; `user_id` copied from `items.user_id` | `PRIMARY KEY (user_id, plugin_id, kind, source, source_id)` | `item_aliases_item(item_id)` |
| `series` | id, uid, plugin_id, kind, title, created_at, updated_at, cover_path, description, started_on, ended_on, finished, parts_total, linked_item_id (→ items ON DELETE SET NULL), parent_id (→ series ON DELETE SET NULL) | `UNIQUE (user_id, uid)` | `series_linked_item`, `series_parent` |
| `lists` | id, name, name_key, manual_order (CHECK 0/1), created_at, updated_at | `UNIQUE (user_id, name_key)` | none |
| `user_tags` | id, name, name_key, created_at | `UNIQUE (user_id, name_key)` | none |
| `fonts` | id, name, file, format (CHECK), size, created_at (default) | `UNIQUE (user_id, file)` | none |
| `notified_sequels` | kind, source, source_id, notified_at | `PRIMARY KEY (user_id, kind, source, source_id)` | none |

**Columns added in place** (`ALTER TABLE … ADD COLUMN`, allowed only because foreign keys are off): `imports`, `goals`, `source_refresh_runs`. New indexes: `imports_user(user_id, id)`, `goals_user_year(user_id, year)` (replaces `goals_year`, which is dropped), `source_refresh_runs_user(user_id, plugin_id)`.

**Inherited tables stay correct.** Children have no `user_id` and point at their parent. `entries`, `entry_runs`, `run_progress`, `unit_notes`, `entry_events`, `item_titles`, `item_fields`, `item_terms`, `item_links`, `external_ids`, `relations`, `item_schedules`, `airings`, `notified_releases`, `dismissed_attention` and `series_fields` hang off exactly one root, so they cannot mix users. Child tables that join two roots get `BEFORE INSERT` and `BEFORE UPDATE` triggers that `RAISE(ABORT, 'cross-user reference')` when the two parents' `user_id` differ:

- `list_items` (list vs item)
- `entry_user_tags` (tag vs item)
- `series_parts` (series vs item)
- `credits` (item vs `person_id`, and vs `counterpart_person_id` when not NULL)
- `dismissed_duplicates` (item_a vs item_b)
- `import_rows` (import vs item, when `item_id` is not NULL)
- `series.linked_item_id` and `series.parent_id` (vs the series' own user)
- `item_aliases.user_id` (vs its item)

`BEFORE UPDATE OF user_id` triggers on all 11 root tables refuse any change, so data never moves between accounts. Name the triggers `<table>_same_user_ins`, `<table>_same_user_upd` and `<table>_user_fixed`. The views `entry_state` and `display_progress` reference no rebuilt table and stay valid. The migration test asserts this.

- [ ] **Step 1: Write the failing tests** (in `internal/db/user_scope_migration_test.go`)

```go
func TestUserScopeMigrationKeepsEveryRow(t *testing.T) {
    d := openAt(t, p, 28); seedV28(t, d); before := dumpTables(t, d, nil); d.Close()
    d = openAt(t, p, 29); after := dumpTables(t, d, map[string][]string{ /* each of the 11 tables */ "items": {"user_id"}, ... })
    // after == before for every table (the goals_year index aside, the data is identical)
    // SELECT count(*) FROM <t> WHERE user_id <> 1 == 0 for all 11 tables
    // PRAGMA foreign_key_check: no rows; count(*) FROM entry_state unchanged
}
func TestUserScopeSchema(t *testing.T) {
    // pragma_index_list/pragma_index_info: the unique keys exactly as in the table above
    // pragma_foreign_key_list(<t>) has users(id) ON DELETE CASCADE on the 11 tables
    // indexes series_linked_item, series_parent, item_aliases_item, imports_user, goals_user_year, source_refresh_runs_user exist
}
func TestSameIdentityForTwoUsers(t *testing.T)            // insert user 2; items with the same (plugin, kind, source, source_id) for users 1 and 2 both succeed; a second one for user 1 fails UNIQUE; same for people/lists/user_tags/series uid/fonts file/notified_sequels
func TestCrossUserLinksAreRefused(t *testing.T)           // for each trigger: a direct INSERT linking user 1's and user 2's rows fails with "cross-user reference"; same-user rows succeed; UPDATE items SET user_id = 2 fails
func TestUserScopeMigrationRerunIsNoop(t *testing.T)      // run upUserScope again on a migrated db: nil error, dump unchanged
func TestUserScopeMigrationFailureRollsBack(t *testing.T) // plant a dangling child row at v28 (FKs off while planting) -> Up fails naming the table; items has no user_id; dump equals the pre-migration dump
func TestUserScopeMigrationLeavesForeignKeysOn(t *testing.T) // open() with SetMaxOpenConns(1), goose.Up; PRAGMA foreign_keys == 1 on that single conn
```

In `internal/library`, extend `TestSaveItemTwoUsers`: user 2 `SaveItem` with user 1's identity returns a new id, not `ErrAlreadySaved`. Since reads are not scoped yet, assert only on what was stored (`SELECT user_id FROM items WHERE id = ?` is 2).

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/db/ ./internal/guard/ ./internal/library/ -run 'UserScope|SameIdentity|CrossUser|TwoUsers|Migrations|ScopedTables' -count=1`
Expected: FAIL. `goose: no migration 29`, or `no such column: user_id`.

- [ ] **Step 3: Implement** the migration, `GoMigrationNames`, the guard updates and the five `ON CONFLICT` statements. A `SaveItem` insert must write `l.userID` (`INSERT INTO items(user_id, …)`). That is required for `TestSaveItemTwoUsers`, and its unit leaves the guard's offence list.

- [ ] **Step 4: Run the tests and the full suite**

Expected: PASS. Run the full suite, `vet` and `gofmt -l .`; output must be clean.

- [ ] **Step 5: Commit**

```bash
git add internal/db internal/guard internal/library
git commit -m "feat: user_id on every per-user root table (migration 00029)"
```

---

### Task 4: Library port 1, item-keyed operations

**Files:**
- Modify: `internal/library/library.go`, `items.go`, `details.go`, `credits.go`, `terms.go`, `entries.go`, `progress.go`, `runs.go`, `notes.go`, `changes.go`, `convert.go`, `fill.go`, `merge.go`, `duplicates.go`, `attention.go`
- Create or extend: `internal/library/scope_test.go`

**Interfaces:**
- Consumes: `Store`, `For` and `UserID` (Task 2); the schema (Task 3).
- Produces (unexported helpers, reused by Tasks 5 and 6):
  - `func ownedItem(ctx context.Context, q queryer, userID, itemID int64) error`: `ErrNoEntry` unless `items.id = ? AND user_id = ?`
  - `func ownedRun(ctx context.Context, q queryer, userID, runID int64) (itemID int64, err error)`: through `entry_runs → items`
  - `func ownedPerson(ctx context.Context, q queryer, userID, personID int64) error`
  - `identityWhere` and `identityOwner(ctx, q, userID, pluginID, kind, source, sourceID)` take the user. Both subqueries carry `user_id = ?`.
  - Every method in these files keeps its signature. An id that belongs to another user answers `ErrNoEntry` and changes nothing. Ids that are not owned are rejected before any child-table statement runs.

**Rules for child-only statements** (the guard cannot see these): a statement on an inherited table is keyed by an id that has passed an `owned*` check in the same transaction, or it joins its scoped root (`… JOIN items i ON i.id = x.item_id AND i.user_id = ?`).

- [ ] **Step 1: Write the failing tests** (`internal/library/scope_test.go`)

```go
func twoUsers(t *testing.T) (e *env, u1, u2 *Library) // inserts users row 2; u1 = Store.For(1), u2 = Store.For(2)
func TestUserTwoCannotTouchUserOnesRows(t *testing.T) {
    // u1 saves an item with an entry, 2 runs, progress, a unit note, credits (2 people), terms, aliases (via MergeItems), a dismissed pair
    // before := dump of every table (helper over sqlite_master)
    // cases map[string]func() error, one per exported method of the files of this task that takes an item/run/person id:
    //   "Item", "Entry", "UpsertEntry", "CreateEntry", "RemoveEntry", "DeleteItem", "SetCoverPath", "SetSyncState", "SetPersonImagePath",
    //   "UpdateDetails", "SetCoverPathIf", "SetBannerPath", "SetTrailerThumb", "SetPersonImagePathIf", "SaveCredits", "Credits", "Person",
    //   "ItemPeople", "SetTerms", "Increment", "SetActiveProgress", "ClearProgress", "UpdateEntry", "ItemPluginID", "StoredProgress",
    //   "MarkReleaseWatched", "Runs", "StartRun", "UpdateRun", "DeleteRun", "SetUnitNote", "UnitNotes", "ItemChanges", "ApplyChanges",
    //   "ConvertToSource", "FillFromSource", "MergeItems", "MergeChanges", "DismissDuplicate", "DismissAttention", "UndismissAttention",
    //   "AttentionOf", "SetItemFields", "ApplyImport", "AddToList"
    // each called on u2 with u1's ids: errors.Is(err, ErrNoEntry) (or a nil/empty result for readers); dump unchanged afterwards
}
func TestUserTwoSeesNoneOfUserOnesItems(t *testing.T) // u2: ItemBySource/ItemByPluginSource/ItemByExternalID of u1's identity -> nil/empty; ItemsToSync/NeedsSync/Duplicates/Attention/AttentionRows/AttentionHidden -> empty
func TestScopeTableCoversEveryIDMethod(t *testing.T)  // go/ast over scopeFiles (this task's 15 files): every exported *Library method with a parameter named id, itemID, runID, personID, a, b, keepID or dropID appears as a key in the cases map above
func TestForZeroSeesNothing(t *testing.T)             // tightened: For(0).Item(ctx, id) -> ErrNoEntry; For(0).SaveItem -> error (FOREIGN KEY constraint failed)
```

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/library/ -run 'UserTwo|ScopeTable|ForZero' -count=1`
Expected: FAIL, because user 2 reads and changes user 1's rows.

- [ ] **Step 3: Implement** the scoping across the 15 files. `SaveItem`'s `AlreadySavedError` is computed within the user.

- [ ] **Step 4: Run the tests and the full suite**

Expected: PASS. The existing library tests pass unchanged, which shows single-user behaviour is the same. Run `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: scope item-keyed library operations to the view's user`.

---

### Task 5: Library port 2, query engine and aggregate reads

**Files:**
- Modify: `internal/library/query.go` (`List`, `Rows`, `StatsRows`, `Row`, `Counts`, `Terms`, `FlaggedSources`, `FlaggedItems`, `ListedSourceIDs`), `events.go` (`ActivityDays`, `FirstActivityDay`), `years.go` (`FinishedYears`), `timeline.go`, `appearances.go`, `export.go` (`ExportEntries`), `schedule.go` (`SaveSchedule`, `ScheduleEntries`, `ScheduleBetween`, `AiredCounts`, `StaleSchedules`), `releases.go` (`ReleasedBetween`, `NotNotified`, `MarkNotified`, `PruneNotified`), `sequels.go` (`SequelChainEnds`, `MissingSequels`, `MarkSequelsNotified`; `notified_sequels` keyed with `user_id`), `refresh_runs.go` (`RefreshCandidates`, `StartRefreshRun`, `RecordRefresh`, `StopRefreshRun`, `RefreshRunByID`, `LatestRefreshRun`; "one open run per plugin" becomes per user and plugin), `statstime.go`
- Extend: `internal/library/scope_test.go` (`scopeFiles` gains these 11 files)

**Interfaces:**
- Consumes: `ownedItem` and `ownedRun` (Task 4).
- Produces: unchanged signatures. Each query's base `FROM items i` literal carries `i.user_id = ?`, built into the same literal the guard checks. `PruneNotified` deletes only rows whose item belongs to the user. `MarkSequelsNotified` writes `user_id`.

- [ ] **Step 1: Write the failing tests**

```go
func TestUserTwoReadsNothingOfUserOne(t *testing.T) {
    // u1 has entries in 2 plugins with events, schedules/airings, a finished year, a notified release, a notified sequel, a refresh run
    // u2 (empty): List/Rows/StatsRows/Counts/Terms/FlaggedItems/ListedSourceIDs/ActivityDays/FirstActivityDay/FinishedYears/Timeline(u1 item)->ErrNoEntry,
    //   Appearances/ExportEntries/ScheduleEntries/ScheduleBetween/AiredCounts/StaleSchedules/ReleasedBetween/SequelChainEnds/MissingSequels/
    //   RefreshCandidates/LatestRefreshRun/RefreshRunByID(u1 run) -> empty, zero or ErrNoEntry
}
func TestNotifiedIsPerUser(t *testing.T)    // u1 MarkSequelsNotified(k); u2 MissingSequels still offers k (both own the chain end); u1 does not. PruneNotified on u2 leaves u1's notified_releases
func TestRefreshRunPerUser(t *testing.T)    // u1 StartRefreshRun("book") open; u2 StartRefreshRun("book") also starts; RecordRefresh(u2, u1run) -> ErrNoEntry
func TestTwoUsersSameListShape(t *testing.T) // u1 and u2 save the same source item with the same entry: Rows for each returns exactly one row with its own item id
```

Also add the scope cases for `Timeline`, `SaveSchedule`, `RecordRefresh`, `StopRefreshRun` and `RefreshRunByID` to `TestUserTwoCannotTouchUserOnesRows`.

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/library/ -run 'UserTwoReads|NotifiedIsPerUser|RefreshRunPerUser|SameListShape|UserTwoCannot|ScopeTable' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the tests and the full suite.** Expected: PASS, including the `internal/stats` golden tests, unchanged. Stats is pure over the inputs the library returns, so this shows "stats per user" without touching the package.

- [ ] **Step 5: Commit** with `feat: scope library queries and aggregates to the view's user`.

---

### Task 6: Library port 3, user-rooted collections, backup, wipe and the instance root

**Files:**
- Modify: `internal/library/series.go`, `series_resolve.go`, `lists.go` (including `ListRows`, `SearchLibrary`, `MergeCandidates`), `usertags.go`, `goals.go`, `bulk.go`, `backup.go` (all `Backup*`/`Restore*`), `wipe.go`, `upgrades.go`, `library.go`
- Modify: `internal/backup/backup.go` and `replace.go` only if a signature they call moved (`Write` and `Options.Library` already take the per-user `*library.Library`)
- Modify: `cmd/allister/main.go` (`libStore.ApplyProgressUpgrades(workerCtx)`), `internal/web/cleanup.go` (`SweepImages(ctx, lock, libStore *library.Store, st *settings.Store, …)` uses `libStore.ImageReferenced`; it stays on the root `settings.Store` until Task 7)
- Modify: `internal/guard/scope_test.go`: delete `pendingScope["internal/library"]`; add `crossUserSQL` entries `internal/library/library.go:Store.ImageReferenced` ("cover reference sweep across users", spec) and `internal/library/upgrades.go:Store.ApplyProgressUpgrades` plus its helper (`Store.applyProgressUpgrade`) ("instance progress upgrades over every user's items")
- Extend: `internal/library/scope_test.go` (`scopeFiles` = every non-test file of the package)

**Interfaces:**
- Consumes: Tasks 2–5.
- Produces:
  - `func (s *Store) UserIDs(ctx context.Context) ([]int64, error)`: `SELECT id FROM users ORDER BY id`
  - `func (s *Store) ImageReferenced(ctx context.Context, name string) (bool, error)` (moved from `*Library`; across all users)
  - `func (s *Store) ApplyProgressUpgrades(ctx context.Context) (int, error)` (moved from `*Library`)
  - `func (l *Library) WipeForReplace(ctx context.Context) error`: deletes only the view's user's rows (`DELETE FROM items WHERE user_id = ?` and so on for each root table; children follow by cascade and explicit deletes keyed through owned roots). It no longer touches `progress_upgrades`.
  - Helpers `ownedSeries`, `ownedList`, `ownedTag` and `ownedGoal` (same shape as `ownedItem`). `bulk.go`'s list, tag and series targets are checked with them.

- [ ] **Step 1: Write the failing tests**

```go
// scope_test.go: cases for every exported method of series.go, lists.go, usertags.go, goals.go, bulk.go, backup.go Restore* with an id param
// (CreateSeries.. AddPart(u1 series, u2 item) etc.) -> ErrNoEntry, dump unchanged; TestScopeTableCoversEveryIDMethod now over all files
func TestCollectionsArePerUser(t *testing.T)       // u1 and u2 each CreateList("Favourites"), user tag "re-read", series of the same uid via RestoreSeries: both succeed; u2 Lists/UserTags/ListSeries/Goals show only u2's
func TestBulkRefusesForeignTargets(t *testing.T)    // u2 BulkAddToList(u2 items, u1 list) -> ErrNoEntry; u2 BulkTags on u1 items -> ErrNoEntry/0 changed
func TestBackupHoldsOnlyOwnRows(t *testing.T)      // u1 and u2 with data; u2 BackupItems/BackupSeries/BackupLists/BackupAliases/BackupDismissedPairs/BackupAttentionDismissals/BackupGoals contain none of u1's
func TestReplaceRestoreWipesOnlyOwnUser(t *testing.T) // u2 WipeForReplace: u1's dump unchanged; progress_upgrades unchanged; u2 has no rows
func TestImageReferencedAcrossUsers(t *testing.T)  // the same cover file name set on u1 and u2 items; libStore.ImageReferenced true; after u1 deletes its item still true; after u2 too, false
```

In `internal/backup`, add `TestRoundTripPerUser`. Write user 2's backup (`backup.Write` with `Store.For(2)`), restore it in merge mode into a fresh database's user 1, then compare with today's single-user round-trip fixture. The existing `internal/backup` tests (v2 testdata, format 7) must pass unchanged.

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/library/ ./internal/backup/ ./internal/guard/ -count=1`
Expected: FAIL. The new tests fail, and the guard reports `internal/library` offences once it leaves `pendingScope`.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the tests and the full suite.** Expected: PASS. `TestScopeAllowListsAreNotStale` passes, and no `internal/library` offence remains.

- [ ] **Step 5: Commit** with `feat: per-user collections, backup and wipe; instance-wide sweep and upgrades on the library root`.

---

### Task 7: Per-user settings, the u.1 key rename (migration 00030), per-user fonts and calendar token

**Files:**
- Create: `internal/db/migrations/00030_settings_per_user.sql`. Up: `UPDATE settings SET key = 'u.1.' || key WHERE key <> 'access.mode';`. Down: the reverse for `key GLOB 'u.1.*'`.
- Modify: `internal/settings/settings.go` (root/user split, `KnownLanguages` scoped), `internal/settings/settings_test.go`
- Modify: `internal/auth/store.go` (constructor, calendar token per user, `Reset`), `internal/auth/*_test.go`
- Modify: `internal/appearance/fontstore.go` (`For`, scoped SQL, file deletion only when no user references the file), `internal/appearance/fontstore_test.go`
- Modify: `internal/db/sync_jobs_test.go` (`latestVersion = 30`)
- Modify consumers so they keep compiling: everything that took `*settings.Store` for per-user values now takes `*settings.User`. That covers `internal/importer/runner.go` (`Deps.Settings`), `internal/jobs/scheduled_import.go`, `internal/autobackup/runner.go`, `internal/autobackup/upload.go` (`NewUploader(store *settings.User, …)`) and `internal/web/server.go` (`Deps.Settings *settings.User` until Task 11), plus their tests. `internal/web/cleanup.go` and `cmd/allister/main.go` pass `st.For(auth.OwnerID)`, and so do `plugin.NewRegistry`, `appearance.NewService`, `notify.FromSettings` and the `credential` closure.
- Modify: `internal/web/access.go` (`CheckCalendarToken` now returns the user; Task 11 uses it), `internal/web/security.go` (`CalendarToken(ctx, auth.OwnerID)` until Task 11)
- Modify: `internal/guard/scope_test.go` (delete `pendingScope["internal/settings"]` and `pendingScope["internal/appearance"]`; add `crossUserSQL["internal/appearance/fontstore.go:FontStore.fileReferenced"] = "a shared font file is removed only when no user references it"`)

**Interfaces:**
- Consumes: the schema (Task 3).
- Produces:
  - `func (s *Store) For(userID int64) *User`
  - `type User struct{ db *sql.DB; userID int64 }`; `func (u *User) UserID() int64`
  - `func UserKey(userID int64, key string) string` returns `"u.<id>.<key>"`
  - `func (s *Store) Get(ctx, key string) (string, bool, error)` and `func (s *Store) Set(ctx, key, value string) error` accept only the instance keys (`var instanceKeys = map[string]bool{"access.mode": true}`). Any other key returns an error matching `ErrNotInstanceKey`.
  - Every former `*Store` method other than `Get`/`Set` moves to `*User` with the same name and parameters (`TitleLang`, `SetTitleLang`, `KnownLanguages`, `ImportMode` … `SetCoverSweep`, `NotifyConfig`, `ReleaseWatermark` and the rest). `(*User).Get`/`Set` read and write `UserKey(u.userID, key)`. Every raw statement (`ResetColumns`, `ClearSourceKeys` prefix match, `ClearSourceKey`, `SetTimeZone("")`, `setWithSecrets`, `remove`) uses the prefixed key.
  - auth: `func NewStore(db *sql.DB, st SettingsStore, perUser func(userID int64) SettingsStore, now func() time.Time) *Store`; `CalendarToken(ctx, userID int64) (string, error)`; `NewCalendarToken(ctx, userID int64) (string, error)`; `CheckCalendarToken(ctx, plain string) (userID int64, ok bool)`, which compares in constant time against every stored `u.<id>.access.calendar_token` (`key GLOB 'u.*.access.calendar_token'`, `<id>` parsed from the key). `Reset` blanks every user's calendar token.
  - appearance: `func (s *FontStore) For(userID int64) *FontStore`. `List`, `ByFile`, `Add` and `Delete` are scoped. `Delete` removes the file from disk only when `fileReferenced` (across users) is false.

- [ ] **Step 1: Write the failing tests**

```go
// internal/db/settings_keys_test.go
func TestSettingsKeysMoveToUserOne(t *testing.T) {
    // seedV28 at 29, then up to 30: every key of the v28 dump except access.mode is now "u.1."+key with the same value (byte-equal);
    // access.mode untouched; count(*) unchanged; no key both with and without the prefix
}
// internal/settings/settings_test.go
func TestUserSettingsAreSeparate(t *testing.T)   // For(1).SetTitleLang("x","ja"); For(2).TitleLang("x") is the default; raw row key == "u.1.plugin.x.title_lang"
func TestClearSourceKeysStaysInUser(t *testing.T) // u1 and u2 set source.igdb.*; u1.ClearSourceKeys("igdb") leaves u2's
func TestRootRefusesUserKeys(t *testing.T)       // st.Set(ctx, "time_zone", "UTC") -> ErrNotInstanceKey; st.Set("access.mode", "open") ok
func TestKnownLanguagesPerUser(t *testing.T)     // titles of u1's items do not appear for u2
// internal/auth
func TestCalendarTokenResolvesItsUser(t *testing.T) // users 1 and 2 each NewCalendarToken; CheckCalendarToken(t1) == (1, true), (t2) == (2, true), ("") and (junk) == (0, false); Reset blanks both
// internal/appearance
func TestFontsPerUser(t *testing.T)              // the same file uploaded by u1 and u2 -> one file on disk, two rows; u1 Delete keeps the file; u2 Delete removes it; u2 List never shows u1's
```

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/db/ ./internal/settings/ ./internal/auth/ ./internal/appearance/ -count=1`
Expected: FAIL, `undefined: User` and `no migration 30`.

- [ ] **Step 3: Implement**, then fix the consumers and tests that no longer compile. Tests build settings with `settings.New(d).For(1)`.

- [ ] **Step 4: Run the full suite, `vet` and `gofmt`.** Expected: PASS. The web settings and security tests pass unchanged, which shows single-user behaviour is the same.

- [ ] **Step 5: Commit** with `feat: per-user settings (keys move to u.1., migration 00030), fonts and calendar tokens`.

---

### Task 8: Jobs carry the user (migration 00031) and the gate takes (user, plugin)

**Files:**
- Create: `internal/db/migrations/00031_jobs_user.sql`. Up: `UPDATE jobs SET payload_json = json_set(payload_json, '$.user_id', 1) WHERE state IN ('pending','running','failed') AND CASE WHEN json_valid(payload_json) THEN json_type(payload_json) = 'object' AND json_type(payload_json, '$.user_id') IS NULL ELSE 0 END;`. Down: `json_remove` for the same states.
- Modify: `internal/jobs/jobs.go` (gate, claim SQL, `SyncGiveUpItem`), `sync_item.go`, `refresh_item.go`, `sequel_check.go`, `sync_schedule.go`, `scheduled_import.go`, `sweep.go`, and their tests
- Modify: `internal/importer/runner.go` (`Payload.UserID`; the handler only reads it in this task, and Task 9 scopes the importer), `cmd/allister/main.go` (gate wiring, job maps), `internal/web/server.go` (`Deps.SyncJobs`, `CoverJobs` and `ScheduleJobs` become `map[string]func(userID, itemID int64) (string, any)`; `RefreshJobs func(userID int64, pluginID string, runID int64) func(itemID int64) (string, any)`; `ScheduleImport func(userID int64, pluginID, importerID string) (string, any)`), web call sites pass `auth.OwnerID` until Task 11, and `internal/web/env_test.go` (`testSyncJobs`, `testCoverJobs`)
- Modify: `internal/db/sync_jobs_test.go` (`latestVersion = 31`)

**Interfaces:**
- Consumes: `*library.Store`, `For` and `UserIDs` (Tasks 2 and 6); `*settings.Store.For` (Task 7).
- Produces:
  - `func WithPluginGate(allow func(userID int64, pluginID string) bool) Option`. The claim excludes `(user, plugin)` pairs with SQLite row values: `AND (COALESCE(userIDSQL, 0), COALESCE(pluginIDSQL, '')) NOT IN (VALUES (?,?),…)`, where `userIDSQL` is like `pluginIDSQL` for `'$.user_id'`. A job without a `user_id` is never gated; its handler ends it.
  - Payloads gain `UserID int64 \`json:"user_id"\`` in `SyncPayload`, `RefreshPayload`, `SchedulePayload`, `SequelCheckPayload`, `ScheduledImportPayload` and `importer.Payload`.
  - `func SyncJobFor(pluginID string) func(userID, itemID int64) (string, any)`, the same for `CoverJobFor` and `ScheduleJobFor`; `func RefreshJobFor(userID int64, pluginID string, runID int64) func(itemID int64) (string, any)`
  - `SyncDeps.Library` and `ScheduleDeps.Library` become `*library.Store`. Handlers call `deps.Library.For(p.UserID)`. `p.UserID <= 0` returns a wrapped `ErrPermanent` (`"job without user"`). A user that no longer exists shows up as a missing item, handled as today: a deleted item is a success, and an item that is not owned is `ErrNoEntry`.
  - `ScheduledImportDeps.Settings` becomes `*settings.Store` (root) and reads `Settings.For(p.UserID)`.
  - `func (q *Queue) SweepSync(ctx context.Context, lib *library.Store) (int, error)` loops `lib.UserIDs` and calls `For(uid).NeedsSync`. It enqueues payloads with `UserID`.
  - `func SyncGiveUpItem(kind string, payload json.RawMessage) (userID, itemID int64, ok bool)`
  - `cmd/allister`: `func pluginGate(reg *plugin.Registry, st *settings.Store) func(userID int64, pluginID string) bool` returns `st.For(userID).IsEnabled(ctx, id, manifest.DefaultEnabled)`. An unknown plugin is false.

- [ ] **Step 1: Write the failing tests**

```go
// internal/db/jobs_user_test.go
func TestMigrationAddsUserToQueuedJobs(t *testing.T) // seedV28 -> 31: pending/running/failed object payloads gain "user_id":1 with every other field equal (json_extract compare); done rows, "not json" and non-object payloads byte-identical
// internal/jobs
func TestGateIsPerUserAndPlugin(t *testing.T)  // jobs for (1,"book") and (2,"book"); gate refuses (2,"book") -> (1,"book") runs, (2,"book") stays pending
func TestJobWithoutUserIsPermanent(t *testing.T) // sync_item {"item_id":5,"plugin_id":"book"} -> handler returns ErrPermanent; the queue marks it failed without retry
func TestSyncUsesPayloadUser(t *testing.T)      // u2's item synced with UserID 2 updates it; the same item id with UserID 1 -> treated as missing (no write to u2's row)
func TestSweepSyncCoversEveryUser(t *testing.T) // pending items for users 1 and 2 -> two jobs, each payload with its user
func TestSyncGiveUpItemReturnsUser(t *testing.T)
// cmd/allister/main_test.go
func TestPluginGateReadsTheUsersFlag(t *testing.T) // u2 disables "book" -> gate(2,"book") false, gate(1,"book") true; unknown plugin false
```

- [ ] **Step 2: Run them and watch them fail**

Run: `CGO_ENABLED=0 go test ./internal/db/ ./internal/jobs/ ./cmd/allister/ -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement.** The `notify.SyncDigest` call site in `main.go` passes `(userID, itemID)` once Task 10 lands. Until then it uses `itemID` and ignores the user.

- [ ] **Step 4: Run the full suite, `vet` and `gofmt`.** Expected: PASS.

- [ ] **Step 5: Commit** with `feat: jobs carry their user; plugin gate per user and plugin (migration 00031)`.

---

### Task 9: Importer per user

**Files:**
- Modify: `internal/importer/runner.go`, `submit.go`, `report.go`, `idle.go`, and their tests
- Modify: `internal/jobs/scheduled_import.go` (`SubmitAccount(ctx, p.UserID, …)`), `internal/web/import.go` and `internal/web/plugin_settings.go` (pass `auth.OwnerID` until Task 11), `cmd/allister/main.go`
- Modify: `internal/guard/scope_test.go` (delete `pendingScope["internal/importer"]`; add `crossUserSQL` entries `internal/importer/runner.go:reconcile` ("matches imports with their jobs across users") and `internal/importer/runner.go:Runner.importOwner` ("an import_run job learns its import's owner"))

**Interfaces:**
- Consumes: `*library.Store` (Task 2), `*settings.Store.For` (Task 7), `importer.Payload.UserID` (Task 8).
- Produces:
  - `Deps.Library *library.Store`, `Deps.Settings *settings.Store` (root), `Deps.SyncJobs map[string]func(userID, itemID int64) (string, any)`
  - `Submit(ctx, userID int64, pluginID, importerID, filename string, in io.Reader) (int64, error)`, and `SubmitMode` and `SubmitAccount` with `userID` as the second parameter
  - `Latest(ctx, userID int64)`, `Report(ctx, userID, id int64)`, `Resume(ctx, userID int64)`, `Cancel(ctx, userID int64)`, `SubmitFailed(userID int64, pluginID string, err error)`
  - `func (r *Runner) importOwner(ctx context.Context, importID int64) (int64, error)`. The handler takes the owner from the `imports` row (the source of truth). It ends with `ErrPermanent` when that differs from `Payload.UserID` or the row is gone. Rows are saved through `Library.For(owner)`.
  - "Active import" checks (`activeCheck`, Submit's refusal, Resume, Cancel) are per user. `INSERT INTO imports` names `user_id`.

- [ ] **Step 1: Write the failing tests**

```go
func TestImportsArePerUser(t *testing.T)        // u1 has an active import; u2 Submit succeeds; u2 Latest shows only u2's; u2 Cancel leaves u1's running; Report(u2, u1import) -> not found
func TestImportSavesIntoItsOwner(t *testing.T)  // u2's import of a row whose item u1 already has -> a new u2 item, u1 untouched
func TestImportJobOwnerMismatchIsPermanent(t *testing.T) // payload user 1 for u2's import -> ErrPermanent, nothing saved
func TestReconcileAcrossUsers(t *testing.T)     // stalled imports of u1 and u2 without jobs -> both failed with the usual note
```

- [ ] **Step 2: Run them and watch them fail** with `CGO_ENABLED=0 go test ./internal/importer/ ./internal/guard/ -count=1`. Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the full suite, `vet` and `gofmt`.** Expected: PASS. `pendingScope` is now empty. Task 12 deletes the map and its stale check together.

- [ ] **Step 5: Commit** with `feat: imports belong to a user`.

---

### Task 10: Notify, automatic backup and covers take the user explicitly

**Files:**
- Modify: `internal/notify/notify.go` (`Event.UserID`), `config.go`, `releases.go`, `sequels.go`, `syncs.go`, and their tests
- Modify: `internal/autobackup/runner.go`, `upload.go`, and their tests
- Modify: `internal/web/cleanup.go` (the sweep state moves to `st.For(auth.OwnerID)`; references come from the root), `internal/web/server.go` interfaces `SequelChecks` and `Notifier` (`CheckNow(ctx, userID)`, `Status(ctx, userID)`, `SendTest(ctx, userID)`)
- Modify: `cmd/allister/main.go` (`notifyAs` carries the user; checkers get `Users: libStore.UserIDs`; one backup runner for `auth.OwnerID`)

**Interfaces:**
- Consumes: `*library.Store.For` and `UserIDs` (Tasks 2 and 6); `*settings.Store.For` (Task 7); `jobs.SequelCheckPayload.UserID` and `SyncGiveUpItem` (Task 8).
- Produces:
  - notify:
    - `Event{UserID int64; Type, Title, Message string}`. `Notifier.Notify` drops an event with `UserID <= 0` (logged).
    - `Config.Enabled(ctx, userID int64, typ string) bool`, `Config.Target(ctx, userID int64) (Target, error)`, `FromSettings(st func(userID int64) SettingsStore, hc *http.Client) Config`, `SendTest(ctx, userID int64) error`
    - `ReleaseDeps{Library func(userID int64) ReleaseLibrary; Settings func(userID int64) ReleaseSettings; Users func(ctx context.Context) ([]int64, error); …}`. `Check(ctx, userID int64) error`. `Run` checks every user in sequence, each with its own watermark.
    - `SequelDeps` has the same `Library`/`Settings`/`Users` function fields. `Tick(ctx)` loops users. `CheckNow(ctx, userID)`, `Status(ctx, userID) SequelStatus`, and jobs enqueued with `UserID`.
    - `SyncDigest.Failed(userID, itemID int64)` sends one digest per user. `ItemTitles.ItemTitle(ctx, userID, id int64)`. `LibraryTitles{Library *library.Store; Settings *settings.Store; Plugins TitlePlugins}`.
  - autobackup: `Deps{UserID int64; Settings *settings.User; Write func(ctx, w io.Writer, now time.Time) error; …}`, plus `func (r *Runner) UserID() int64` and `NewUploader(store *settings.User, dir string, hc *http.Client)`. Phase 1 builds one runner, for user 1. Per-user runners and `BACKUP_DIR/<username>/` are phase 3.
  - `cmd/allister`: `backupWriter(reg, libStore *library.Store, st *settings.Store, userID int64, coversDir, app)` writes `backup.Write(ctx, w, libStore.For(userID), …)` with that user's General settings.
  - covers: `covers.Sweep` is unchanged. `web.SweepImages(ctx, lock, libStore *library.Store, st *settings.User, coversDir, now)` passes `libStore.ImageReferenced`.

- [ ] **Step 1: Write the failing tests**

```go
// notify
func TestReleaseCheckPerUser(t *testing.T)   // users 1 and 2, each with an active entry releasing now and notifications on: two events, UserID 1 and 2, each naming only its own titles; watermarks stored under u.1. and u.2.
func TestEventWithoutUserIsDropped(t *testing.T)
func TestTargetIsTheUsers(t *testing.T)      // u1 ntfy target, u2 none -> u2's event not sent, u1's sent to u1's target
func TestSequelJobsCarryUser(t *testing.T)   // Tick enqueues sequel_check payloads with UserID of the chain end's owner
func TestSyncDigestPerUser(t *testing.T)     // Failed(1,a), Failed(2,b) -> two digests, each with its own title
// autobackup
func TestRunnerBacksUpItsUser(t *testing.T)  // Deps.UserID 1: Write receives a writer; settings state stored under u.1.backup.state
// web/cleanup_test.go
func TestSweepKeepsFilesOfEveryUser(t *testing.T) // a file referenced only by user 2's item survives SweepImages
```

- [ ] **Step 2: Run them and watch them fail** with `CGO_ENABLED=0 go test ./internal/notify/ ./internal/autobackup/ ./internal/web/ -run 'PerUser|WithoutUser|IsTheUsers|CarryUser|BacksUpItsUser|EveryUser' -count=1`. Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run the full suite, `vet` and `gofmt`.** Expected: PASS. The existing single-user notify and autobackup tests pass after wiring user 1.

- [ ] **Step 5: Commit** with `feat: notifications, automatic backups and image sweep take the user explicitly`.

---

### Task 11: Web handlers use the request's user

**Files:**
- Modify: `internal/web/access.go` (`guard`), `internal/web/server.go` (`Deps.Library *library.Store`, `Deps.Settings *settings.Store`, helpers, `listedLookup`, `backupWrite`), and every handler file that uses `s.deps.Library` (204 uses) or `s.deps.Settings` (83 uses), including `import.go`, `plugin_settings.go`, `security.go`, `backup.go`, `backup_auto.go`, `calendar.go`, `notify_settings.go`, `stats.go`, `review.go`, `goals.go`, `home.go`, `list.go` and `item.go`
- Modify: `internal/web/env_test.go` (`Deps.Library: library.New(d, reg)`, `Deps.Settings: settings.New(d)`; the env keeps `e.lib = e.libStore.For(1)` for assertions), `cmd/allister/main.go` (pass the roots)
- Create: `internal/web/user_scope_test.go`

**Interfaces:**
- Consumes: everything from Tasks 2–10.
- Produces:
  - `func requestUser(ctx context.Context) int64`: `auth.UserID(ctx)`, or 0 when absent (fail-closed: `For(0)` owns nothing).
  - `func (s *server) libFor(ctx context.Context) *library.Library` and `func (s *server) setFor(ctx context.Context) *settings.User`. Every handler and helper reaches the library and per-user settings only through these, and the root fields are read in exactly these two helpers plus `cleanup.go`.
  - `guard` always puts a user in the request context. With `Access == nil` (tests) and in Open mode it is `auth.OwnerID`. In Password mode it is the session's user. On the calendar route it is the user `CheckCalendarToken` returns. When unlocked, the calendar feed is user 1's, as today.
  - `listedLookup func(ctx context.Context, userID int64, pluginID, kind, source string, ids []string) (map[string]bool, error)`
  - The `backupWrite` field signature takes `lib *library.Library` (the request user's view), as it does now.
  - Job maps are called with `requestUser(ctx)`, and so are the importer, sequel, notifier and calendar-token calls.
  - The automatic backup routes answer 404 when `requestUser(ctx) != s.deps.Backups.UserID()` (phase-1 carry-over, see Decisions).

- [ ] **Step 1: Write the failing tests** (`internal/web/user_scope_test.go`)

```go
func TestGuardAlwaysSetsUser(t *testing.T)           // a probe route registered in the test: Access nil -> 1; Open -> 1; Password + session of user 1 -> 1; calendar with user 2's token -> 2
func TestUserTwoSessionSeesNothingOfUserOne(t *testing.T) {
    // Password mode; user 1's library seeded (2 plugins, entries, a list, a tag, a series, a goal, an import);
    // user 2 inserted with a session cookie (auth.Store.CreateSession(ctx, 2, "t"));
    // GET /, /list/<plugin>, /stats, /review/<year>, /calendar, /settings/tags, /lists, /goals, /settings/import as user 2:
    // 200 and none of user 1's titles, list/tag/series names in the body
}
func TestOtherUsersIDsAnswerNotFound(t *testing.T)   // as user 2: GET /item/<u1 id> -> 404; POST the entry dialog, +1, notes, delete, add-to-list with u1 ids -> 404; user 1's dump unchanged
func TestNoUserSeesNothing(t *testing.T)             // a handler invoked with a ctx lacking a user (direct ServeHTTP on the mux, guard bypassed) renders an empty list, and a POST that writes fails (4xx/5xx) without touching user 1
func TestCalendarFeedIsTheTokensUser(t *testing.T)   // Password mode: user 2's token serves user 2's (empty) feed, not user 1's releases
```

These are previews of phase 2's route-walking test, limited to the routes named here.

- [ ] **Step 2: Run them and watch them fail** with `CGO_ENABLED=0 go test ./internal/web/ -run 'GuardAlwaysSetsUser|UserTwoSession|OtherUsersIDs|NoUserSeesNothing|CalendarFeedIsTheTokensUser' -count=1`. Expected: FAIL.

- [ ] **Step 3: Implement** with a mechanical replacement: `s.deps.Library.` becomes `s.libFor(ctx).` and `s.deps.Settings.` becomes `s.setFor(ctx).`, using the request's `ctx`/`r.Context()`. Helpers without a context get one passed in. Do not cache a `*library.Library` beyond one request.

- [ ] **Step 4: Run the full suite, `vet` and `gofmt`.** Expected: PASS. Every existing web test passes unchanged, including `TestOpenModeUnchanged`, the CSP tests, `e2e_test.go` and the golden pages. That is the "exactly as today" proof.

- [ ] **Step 5: Commit** with `feat: web handlers act for the request's user`.

---

### Task 12: Strict guard, docs and the final phase-1 check

**Files:**
- Modify: `internal/guard/scope_test.go` (remove `pendingScope` and its stale check; pin the final `crossUserSQL`)
- Modify: `AGENTS.md` (the next migration number is 00032; a line under "Architecture rules": per-user data is reached only through `library.Store.For` and `settings.Store.For`, and `internal/guard` scope test with its allow-list), `docs/handoff.md` (multi-user phase 0/1 state, the phase-3 carry-overs listed in Decisions, next migration 00032), `CHANGELOG.md` (Unreleased: "Upgrading stores all data as the first account's (no visible change); the upgrade cannot be undone, so take a backup first")
- Modify: `docs/plugins.md` only if it mentions `library.New` or settings key names (check with grep)

**Interfaces:**
- Consumes: everything.
- Produces: the final guard state for phase 2 to build on.

- [ ] **Step 1: Write the failing test**

```go
func TestCrossUserAllowListIsExactlyTheInstanceStatements(t *testing.T) {
    want := []string{
        "internal/db/migrate_00029_user_scope.go",
        "internal/library/library.go:Store.ImageReferenced",
        "internal/library/upgrades.go:Store.ApplyProgressUpgrades",
        "internal/library/upgrades.go:Store.applyProgressUpgrade",
        "internal/appearance/fontstore.go:FontStore.fileReferenced",
        "internal/importer/runner.go:reconcile",
        "internal/importer/runner.go:Runner.importOwner",
    }
    // sorted keys of crossUserSQL == want, and each value (reason) is non-empty
}
```

Also check that `pendingScope` no longer exists. `TestSQLTouchingUserTablesIsScoped` then has no tolerance left.

- [ ] **Step 2: Run it and watch it fail**: `CGO_ENABLED=0 go test ./internal/guard/ -count=1`. Expected: FAIL on the remaining `pendingScope` symbol or an unexpected allow-list key.

- [ ] **Step 3: Remove the transitional list and update the docs.**

- [ ] **Step 4: Full verification**

Run: `CGO_ENABLED=0 go test ./... -count=1 && go vet ./... && gofmt -l . && scripts/ci.sh all`. Expected: all green, and the golangci-lint issue count is 0.

Manual smoke: `PORT=18093 docker compose -p allister-mu01 up -d --build`. Open `/`, a list, `/stats` and Settings, add an item, +1 it, and run a backup download. Then `docker compose -p allister-mu01 down -v`. Optionally, upgrade a copy of a real database volume and confirm the lists match. Only do that with the owner's go-ahead, and never touch the owner's containers or ports 18080–18082.

- [ ] **Step 5: Commit** with `test: strict user scope guard; docs for multi-user phase 1`.

---

## Self-review notes

- **Spec coverage.** The phase-0 guard is Task 2, before any port, and the seeded fixture is Task 1. Phase-1 schema and UNIQUE keys are Task 3; settings `u.<id>.` and the calendar token are Task 7; the jobs payload and gate are Task 8. The library view is Tasks 2 and 4–6, stats goes through the library in Task 5, and backup is Task 6. Importer is Task 9; notify, autobackup and covers are Task 10; web is Task 11. Phases 2–4 (Accounts mode, users and invites, `users` columns, per-user settings pages, profiles, the route-walking test) are out of scope by request.
- **Sequencing.** Each commit keeps the suite green. Consumers get the user-1 view first (Tasks 2 and 7), and each package then switches to the root plus an explicit user. The guard tolerates only the packages listed as pending, and that list shrinks in Tasks 6, 7 and 9 and disappears in Task 12.
- **Names used across tasks:** `library.Store`/`For`/`UserID`/`UserIDs`/`ImageReferenced`/`ApplyProgressUpgrades`; `settings.Store.For`/`settings.User`/`UserKey`/`ErrNotInstanceKey`; `auth.CheckCalendarToken(ctx, plain) (int64, bool)`; `jobs.WithPluginGate(func(int64, string) bool)`; `SyncJobFor(pluginID) func(userID, itemID int64)`; `web.requestUser`/`libFor`/`setFor`. These match between the Produces and Consumes blocks.
