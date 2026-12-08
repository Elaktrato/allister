# Multi-user, phase 2 (Accounts mode, users, invites, login by username) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The admin can switch on a third access mode, Accounts, create users directly or through single-use invite links, reset and delete users, and every user logs in by username and password, changes their own password and manages their own devices. Each new user starts with an empty library and default settings.

**Architecture:** Migration 00032 adds `users.is_admin` (user 1 is the admin), `users.last_active_at`, a case-insensitive unique username index and an `invites` table (token hash, creator, expiry, used/cancelled stamps). `internal/auth` gains `ModeAccounts`, username rules, per-user password checks, `Login` (with a dummy hash compare for unknown users), the mode switches, user administration (create, reset, delete with an explicit purge of jobs, settings and the `users` row, whose FK cascades remove everything else) and the invite store. `internal/web` gains login by username, an admin gate (`adminOnly`), Accounts switches on Settings > Security, Settings > Users, and a public `/invite/{token}` page. The scope tests are re-based on a real second user made through the invite flow. Owner-only phase-1 routes stay owner-only (the admin is always user 1).

**Tech Stack:** Go (pure-Go SQLite `modernc.org/sqlite`, goose SQL migrations), html/template + htmx (no new JS beyond the existing `data-copy`), Tailwind theme tokens. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-02-multi-user-design.md`. Read all of it, including "Builder-check answers". Also read `AGENTS.md`, `docs/handoff.md` ("Multi-user phases 0 and 1") and the conventions of `docs/superpowers/plans/2026-12-03-multi-user-phase-0-1.md`.

## Global Constraints

- "**Access mode "Accounts"** (Settings > Security, admin only) next to Open and Password. Switching on asks the admin for a username (and a password when coming from Open; the existing one is kept when coming from Password). Today's library becomes the admin's (user 1)."
- "**Login page** with username and password in Accounts mode (same page, same throttle, sessions, cookies and rules as project 1)."
- "**Accounts are created by the admin only** (owner): Settings > Users lists users; the admin creates a user (username + initial password) or an **invite link** (single use, expires after 7 days, cancellable). Opening an invite link shows a form for username and password, creates the account and logs the new user in. No public sign-up."
- "**Admin powers:** create/delete users (deleting removes all their data after a typed confirmation), reset a user's password (ends their sessions), create/cancel invites. The admin cannot see a user's lists unless that user shares their profile".
- "Switching Accounts mode off (to Password or Open) is allowed only when the admin is the only user (delete the others first)".
- "Usernames: 3 to 32 characters, letters, digits, `-`, `_`, `.`; case-insensitive unique; shown as typed. A username cannot be changed in this version."
- "A deleted user's username can be reused; their sessions, invites they created and profile token go with them."
- "The admin sees, per user, the username, created date, last activity and number of entries (counts only, no titles)."
- "Throttle as in project 1, keyed by address (not by username) so trying many usernames from one address is limited too."
- "switching to Accounts keeps the current session and ends the others; switching off requires the admin to be the only user and cancels pending invites. User 1 is admin from the migration on; a username is required when Accounts mode is switched on. Login answers the same "Wrong username or password" for unknown users (with a dummy hash compare) and is throttled by address."
- "Deleting a user deletes their jobs; a running job whose user is gone ends with `ErrPermanent`."
- "Global keys: `access.mode` only (plus users/invites tables)." Settings of a user are `u.<id>.<key>`.
- "`users` gains `is_admin`, `profile_accounts`, `profile_link_token` (hash) and `created_at`; new `invites` table. Never edit applied migrations." The next migration number is 00032; 00008 stays unused.
- "Roles beyond admin/user; several admins" are a non-goal. "Public sign-up, email of any kind, password recovery by email" are non-goals.
- Anti-goal: "Any change for Open or Password mode users beyond what project 1 already does". Anti-goal: "One user seeing, changing or exporting another user's data through any page, htmx fragment, export, backup, image, job, notification, calendar feed or search result."
- "(2) Accounts mode, users, invites, login by username, the route-walking isolation test"; "a test that walks every route as user 2 against user 1's data and asserts nothing of user 1 appears or changes is required".
- "No media words in core; no inline scripts/styles; colour tokens only; no new dependencies."
- AGENTS.md: failing test first with the real RED run; full suite, `vet` and `fmt` before every commit; commit prefixes `feat:`/`fix:`/`test:`/`docs:`; agents never push. Commands use `CGO_ENABLED=0 go ...` (Go is on PATH here; `scripts/go.sh` is the equivalent).

## Review Focus

1. **One user changing their password ends other users' sessions.** Today `auth.Store.ChangePassword` runs `DELETE FROM sessions WHERE token_hash != ?` across all users. The expected behaviour: only the changer's other devices log out. Test `TestChangePasswordEndsOnlyOwnSessions` goes in Task 2.
2. **Usernames that collide or break paths** (`Anna` vs `anna`, `.`, `..`, `.hidden`, a leading or trailing space, non-ASCII look-alikes, 2 or 33 characters): each must be refused or treated as taken, with the same answer from the database index as from Go. Tests `TestValidUsername` (Task 2) and `TestUsernameUniqueIgnoresCase` (Task 1, at the database level) cover this.
3. **An invite used twice, at once or one after the other, or after cancel or expiry** (exactly at `expires_at`, two browsers submitting together, a cancel racing an accept): exactly one account may come of it. Every later attempt must get the matching clear message, and a username refused as taken must leave the invite usable. Tests `TestAcceptInviteOnlyOnce`, `TestInviteStates` and `TestTakenUsernameKeepsInvite` go in Task 5.
4. **Deleting a user while their data, jobs, settings, sessions and invites exist, or while one of their jobs is running.** Nothing of theirs may remain, nothing of another user's may change, and a job already taken cannot write rows back. Tests `TestPurgeUserLeavesNothing` (seeded fixture), `TestDeleteUserKeepsOthers` and `TestJobOfDeletedUserCannotWrite` go in Task 4.
5. **Mode transitions in every direction, including through `ALLISTER_RESET_ACCESS`.** Enabling the password lock while in Accounts mode, or while other users exist after a reset, must be refused. Switching off with other users must be refused. A reset in Accounts mode must reopen the instance for the admin without deleting anyone. Tests `TestModeTransitions` and `TestResetInAccountsMode` go in Task 3.

## Decisions this plan makes where the spec is silent (controller: please check)

- **Profile columns wait for phase 4.** 00032 adds `is_admin` and `last_active_at` only. `profile_accounts` and `profile_link_token` come with the profiles. (`created_at` exists since 00028.)
- **"Letters" means ASCII letters.** A username matches `^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`: it must start with a letter or digit, so `.`, `..` and dot-files never become `/u/{username}` paths in phase 4. Case-insensitive uniqueness is `UNIQUE INDEX ... (username COLLATE NOCASE)`, which is exact for ASCII.
- **Admin = user 1, always.** `is_admin` is stored (CHECK 0/1, set for user 1 by the migration), but no route changes it, and user 1 can never be deleted. So `ownerOnly` (user 1) and `adminOnly` (`is_admin`) admit the same user. A test pins that they agree.
- **Owner-only phase-1 routes stay owner-only.** Appearance and fonts POSTs, the plugin toggle, source keys, image cleanup, the automatic-backup routes and replace restore keep answering 404 to every other user in Accounts mode, until phase 3 makes them per user. `GET /settings/appearance` still shows the owner's palette to everyone (a phase-1 carry-over).
- **The job plugin gate follows the owner's switches until phase 3.** Today `pluginGate` in `cmd/allister/main.go` reads each user's own switch, while the web and the registry read the owner's. With real second users, a job for a default-off plugin the owner enabled would stay pending forever. Task 7 points the gate at `auth.OwnerID` (a handoff follow-up made urgent by this phase).
- **Last activity** is a new `users.last_active_at`, set when a session is created and whenever `Session` renews one (at most hourly, the same write). Sessions are deleted on logout, so they cannot carry it. The column is shown as "Never" while it is NULL.
- **Password mode stays single-user.** Enabling the password lock is refused while the instance is in Accounts mode (`ErrAlreadyEnabled`) and while any user other than 1 exists (`ErrOtherUsers`). That state is reachable only through a reset.
- **`ALLISTER_RESET_ACCESS` in Accounts mode** switches to Open, ends every session, clears every calendar token and the admin's password, and cancels pending invites. Other users keep their accounts, data and passwords, which work again once the admin switches Accounts back on (allowed from Open while they exist). Their data is unreachable in Open mode, because every request acts as user 1.
- **Password → Accounts asks for the current password** as well as the username, like every other instance switch on the page. It counts on the settings throttle.
- **Accounts → off** offers a choice, "to the password lock" (the admin's password is kept) or "to open" (password, sessions and calendar tokens are cleared as by `Disable`), after the current password. Both cancel pending invites. The username stays stored, and is shown fixed when Accounts is switched on again.
- **Invites keep their row after use, cancel or expiry,** so `/invite/{token}` can say which of the three happened. Only pending invites (not used, not cancelled, `expires_at` in the future) are listed. An unknown token reads "This invite link is not valid." There is no pruning in this phase (the table is admin-written and tiny).
- **Invite pages are public routes** (`GET`/`POST /invite/{token}`), `no-store` and `Referrer-Policy: no-referrer`. An unknown token counts as a failed attempt on the login throttle (`Throttle.Fail` after a `Wait` check). A username taken or a weak password does not count, so a typo never locks the address. A GET never consumes an invite (link previews).
- **The invite link is shown once,** on the Users page right after creation (the flash gains a `link` field rendered with the existing `data-copy` button). Only its hash is stored.
- **New users get a calendar token at creation,** whether made by the admin or through an invite, so the Security page shows their link at once.
- **Users routes exist only in Accounts mode.** In Open and Password mode the Users tab is hidden and `/settings/users*` answers 404 (also for the admin). After a reset with users left over, the admin switches Accounts on again to manage them.
- **Typed confirmation** for deletion means typing the username exactly as shown (case-sensitive).
- **Font files of a deleted user** need no handling in phase 2, because non-admin users cannot upload fonts (owner-only route) and their restores leave fonts out. Their cover files are removed by the existing image sweep, which counts references across users. Per-user backup folders are phase 3.

---

### Task 1: Migration 00032 (admin flag, last activity, case-insensitive usernames, invites) and the cascade map

**Files:**
- Create: `internal/db/migrations/00032_accounts.sql`
- Create: `internal/db/accounts_migration_test.go`

**Interfaces:**
- Consumes: `openAt`, `mustExec`, `rowCount`, `tempPath` (`internal/db/db_test.go`); `seedV28`, `seededAt28`, `dumpTables`, `compareDumps`, `hasColumn` (existing test helpers).
- Produces the schema that Tasks 2–5 rely on:
  - `users.is_admin INTEGER NOT NULL DEFAULT 0 CHECK (is_admin IN (0, 1))`, set to 1 for `id = 1`.
  - `users.last_active_at TEXT` (NULL = never).
  - `CREATE UNIQUE INDEX users_username_nocase ON users(username COLLATE NOCASE)` (NULL usernames do not collide).
  - `invites(id INTEGER PRIMARY KEY, token_hash TEXT NOT NULL UNIQUE, created_by INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, created_at TEXT NOT NULL, expires_at TEXT NOT NULL, used_at TEXT, used_by INTEGER REFERENCES users(id) ON DELETE SET NULL, cancelled_at TEXT)`, plus `CREATE INDEX invites_pending ON invites(expires_at) WHERE used_at IS NULL AND cancelled_at IS NULL`.
  - The column is `created_by`, not `user_id`: invites are instance-wide admin data, outside `scopedTables` (`TestScopedTablesCarryUserID` only checks columns named `user_id`).
  - Down: drop the index and `invites`, then `ALTER TABLE users DROP COLUMN last_active_at` and `DROP COLUMN is_admin`.

- [ ] **Step 1: Write the failing tests**

```go
func TestAccountsMigration(t *testing.T) {
    p, before := seededAt28(t)            // then migrate to the latest version
    // users: is_admin = 1 for id 1 only; last_active_at NULL; every other table's dump equals before (compareDumps on the latest schema minus the new columns)
    // INSERT a user with is_admin = 2 fails (CHECK)
    // goose down to 31 then up again: same users dump; invites gone and back
}
func TestUsernameUniqueIgnoresCase(t *testing.T) {
    // INSERT users (2,'Anna'), then (3,'anna') fails with UNIQUE; (4, NULL) and (5, NULL) both succeed
}
func TestEveryTableReachesUsers(t *testing.T) {
    // on a fresh latest db: build the FK graph from pragma_foreign_key_list; every table except
    // instanceTables = {"users","settings","jobs","progress_upgrades","goose_db_version","sqlite_sequence"}
    // must reach users through ON DELETE CASCADE edges only (SET NULL edges do not count as reach)
    // a table that does not reach users and is not in instanceTables fails with its name
}
```

`TestEveryTableReachesUsers` is the static half of "verify every per-user root table cascades". A future table that does not reach `users` must be added to the purge in Task 4 or to `instanceTables` with a reason.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/db/ -run 'TestAccountsMigration|TestUsernameUniqueIgnoresCase|TestEveryTableReachesUsers' -count=1`
Expected: FAIL. `is_admin` is a missing column and the case-variant insert succeeds. `TestEveryTableReachesUsers` fails on its assertion that `invites` exists and reaches `users`; today's other tables already pass.

- [ ] **Step 3: Write `00032_accounts.sql`** with the statements above (goose `-- +goose Up` / `-- +goose Down`, a header comment like 00028's).

- [ ] **Step 4: Run the package and the guard**

Run: `CGO_ENABLED=0 go test ./internal/db/ ./internal/guard/ -count=1`
Expected: PASS, including `TestScopedTablesCarryUserID` and the migration-numbering guard tests.

- [ ] **Step 5: Commit** with `feat: migration 00032 adds the admin flag, last activity, case-insensitive usernames and invites`.

---

### Task 2: auth: usernames, users, per-user passwords and login by username

**Files:**
- Create: `internal/auth/users.go`
- Modify: `internal/auth/store.go` (`ChangePassword`, `Check`, `CreateSession`, `Session`)
- Test: `internal/auth/users_test.go`, `internal/auth/store_test.go`

**Interfaces:**
- Consumes: the 00032 schema (Task 1).
- Produces:
  - `const MinUsernameLen = 3; const MaxUsernameLen = 32`
  - `var ErrBadUsername = errors.New("auth: a username is 3 to 32 letters, digits, '-', '_' or '.', starting with a letter or digit")`, `ErrUsernameTaken`, `ErrWrongLogin = errors.New("auth: wrong username or password")`, `ErrNoUser`
  - `func ValidUsername(name string) error`: regexp `^[A-Za-z0-9][A-Za-z0-9._-]{2,31}$`; no trimming (a space is refused, never silently removed).
  - `type User struct { ID int64; Username string; IsAdmin bool; HasPassword bool; CreatedAt, LastActive time.Time }` (zero `LastActive` = never)
  - `func (s *Store) User(ctx context.Context, id int64) (User, error)` (`ErrNoUser`)
  - `func (s *Store) Users(ctx context.Context) ([]User, error)` (by id)
  - `func (s *Store) UserCount(ctx context.Context) (int, error)`
  - `func (s *Store) IsAdmin(ctx context.Context, id int64) (bool, error)` (false for 0 or unknown)
  - `func (s *Store) CheckUser(ctx context.Context, userID int64, pw string) bool`; `Check(ctx, pw)` stays as `CheckUser(ctx, OwnerID, pw)`
  - `func (s *Store) ChangePassword(ctx context.Context, userID int64, current, next, keepToken string) error`. The signature gains `userID`, and the session delete becomes `WHERE user_id = ? AND token_hash != ?`. Update the one caller in `internal/web/security.go` to pass `requestUser(ctx)`.
  - `func (s *Store) Login(ctx context.Context, username, pw string) (userID int64, err error)`: looks up `WHERE username = ? COLLATE NOCASE`. For an unknown user, a user without a password or an invalid-looking username it runs `CheckPassword(dummyHash(), pw)` and returns `ErrWrongLogin`, and it returns `ErrWrongLogin` for a wrong password too.
  - `func dummyHash() string`: one `HashPassword` of a random value, made once (`sync.Once`), so every refusal costs one PBKDF2 run.
  - `CreateSession` and a renewing `Session` also run `UPDATE users SET last_active_at = ? WHERE id = ?` (same stamp format).

- [ ] **Step 1: Write the failing tests**

```go
func TestValidUsername(t *testing.T) {
    ok := []string{"ann", "Anna.B", "a_b-c", "007", strings.Repeat("a", 32)}
    bad := []string{"", "ab", strings.Repeat("a", 33), ".", "..", ".ann", "-ann", "_ann", " ann", "ann ", "an n", "änna", "аnna" /* Cyrillic a */, "ann/x", "ann\x00"}
    // ok -> nil; bad -> ErrBadUsername
}
func TestChangePasswordEndsOnlyOwnSessions(t *testing.T) {
    // user 1 (password lock on) and user 2 (inserted with a hash) each with two sessions;
    // ChangePassword(ctx, 2, cur, next, tokA2): user 2 keeps tokA2 only; both of user 1's sessions still resolve;
    // user 1's hash unchanged (CheckUser(ctx,1,old) true); CheckUser(ctx,2,next) true
}
func TestLoginByUsername(t *testing.T) {
    // user 2 "Anna" with a password: Login("anna", pw) == 2; Login("ANNA", pw) == 2;
    // Login("Anna", wrong), Login("nobody", pw), Login("ab", pw), login of a user with NULL hash -> ErrWrongLogin (errors.Is), never ErrNoUser
}
func TestLoginUnknownUserComparesDummy(t *testing.T) {
    // swap the package var checkPassword (a test seam over CheckPassword) for a counter:
    // Login of an unknown user and of a user with NULL hash each call it exactly once
}
func TestUsersListsAdminAndActivity(t *testing.T) {
    // fresh db: Users() == [{ID:1, IsAdmin:true, HasPassword:false, LastActive: zero}]
    // CreateSession(1) at clock T -> User(1).LastActive == T; renewal after SessionRenewEvery moves it; within the hour does not
    // IsAdmin(1) true, IsAdmin(2) false (unknown), IsAdmin(0) false; UserCount == 1
}
```

Add the seam `var checkPassword = CheckPassword` in `users.go`. `Login` calls it.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ -count=1`
Expected: FAIL to compile (`ValidUsername`, `Login`, `Users` and the others are undefined, and `ChangePassword` has the old arity).

- [ ] **Step 3: Implement** the interfaces above in `internal/auth/users.go` and `store.go`, and fix the `ChangePassword` call in `internal/web/security.go`.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./internal/auth/ ./internal/web/ -count=1 && CGO_ENABLED=0 go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit** with `feat: usernames, per-user passwords and login by username in auth`.

---

### Task 3: auth: the Accounts mode and its switches

**Files:**
- Create: `internal/auth/accounts.go`
- Modify: `internal/auth/store.go` (`Mode`, `EnablePassword`, `Disable`, `Reset`)
- Test: `internal/auth/accounts_test.go`

**Interfaces:**
- Consumes: `ValidUsername`, `CheckUser`, `UserCount`, `ErrBadUsername`, `ErrUsernameTaken` (Task 2).
- Produces:
  - `const ModeAccounts = "accounts"`. `Mode` accepts it. An older binary reading it fails closed (503), which is fine.
  - `var ErrOtherUsers = errors.New("auth: other users exist")`, `ErrNotAccounts = errors.New("auth: accounts mode is off")`
  - `func (s *Store) EnableAccounts(ctx context.Context, username, password, keepToken string) error`. From **Open**: `password` is the new admin password (`CheckNewPassword`). It sets the hash, deletes every session and makes a new calendar token for user 1. From **Password**: `password` must be the current one (`ErrWrongPassword`); the hash is kept and every session except `keepToken` ends; the calendar token stays. In both cases: `ValidUsername`. If user 1 already has a username, the given one must equal it case-insensitively, or `ErrBadUsername`; otherwise it is stored as typed (a clash gives `ErrUsernameTaken`). Then `access.mode = accounts`. Hash, username and session changes go in one transaction, and the mode is written last. In Accounts mode it returns `ErrAlreadyEnabled`.
  - `func (s *Store) DisableAccounts(ctx context.Context, current, to, keepToken string) error`, where `to` is `ModePassword` or `ModeOpen`. It requires Accounts mode (`ErrNotAccounts`), `CheckUser(ctx, OwnerID, current)` (`ErrWrongPassword`) and `UserCount == 1` (`ErrOtherUsers`). It cancels pending invites (`UPDATE invites SET cancelled_at = ? WHERE used_at IS NULL AND cancelled_at IS NULL`). To Password, it keeps the hash and `keepToken`'s session and ends the rest. To Open, it runs `Reset`.
  - `EnablePassword` additionally returns `ErrAlreadyEnabled` in Accounts mode and `ErrOtherUsers` while `UserCount > 1`.
  - `Disable` (Password → Open) is unchanged.
  - `Reset` clears only user 1's password (`UPDATE users SET password_hash = NULL WHERE id = ?`). It still deletes every session and every calendar token, and it also cancels pending invites. Other users keep their passwords (see Decisions).

- [ ] **Step 1: Write the failing tests**

```go
func TestModeTransitions(t *testing.T) {
    // table over (from mode, extra users, action) -> (error, resulting mode):
    // open  + EnableAccounts("Admin", "new-password", "")              -> nil, accounts; user 1 username "Admin", CheckUser(1,"new-password"), calendar token != ""
    // pass  + EnableAccounts("Admin", wrongCurrent, keep)              -> ErrWrongPassword, password
    // pass  + EnableAccounts("Admin", current, keep)                   -> nil, accounts; only keep's session left; calendar token unchanged; hash unchanged
    // accounts + EnableAccounts / EnablePassword                       -> ErrAlreadyEnabled, accounts
    // accounts + user 2 + DisableAccounts(current, "open", keep)       -> ErrOtherUsers, accounts
    // accounts + DisableAccounts(current, "password", keep)            -> nil, password; keep's session alive; Check(current) true
    // accounts + DisableAccounts(current, "open", keep)                -> nil, open; no sessions; no password; calendar tokens ""
    // open + user 2 (left over) + EnablePassword                       -> ErrOtherUsers, open
    // open + user 2 + EnableAccounts("Admin", pw, "")                  -> nil, accounts (switching on with users left over is allowed)
    // EnableAccounts("..", ...) -> ErrBadUsername; with stored username "Admin", EnableAccounts("admin", ...) ok, ("Other", ...) -> ErrBadUsername
}
func TestDisableAccountsCancelsInvites(t *testing.T) {
    // insert a pending, a used and an expired invite row; DisableAccounts to password:
    // the pending one has cancelled_at set, the used one's used_at untouched, no row deleted
}
func TestResetInAccountsMode(t *testing.T) {
    // accounts, user 2 with password and sessions, a pending invite: Reset ->
    // mode open; no sessions at all; user 1 hash NULL; CheckUser(2, pw2) still true; user 2's rows untouched; invite cancelled
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ -run 'TestModeTransitions|TestDisableAccounts|TestResetInAccountsMode' -count=1`
Expected: FAIL to compile (`ModeAccounts`, `EnableAccounts` and `DisableAccounts` are undefined).

- [ ] **Step 3: Implement** in `accounts.go` and `store.go`.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./internal/auth/ ./internal/web/ ./cmd/allister/ -count=1`
Expected: PASS. The web package still treats any mode other than Open as locked (`accessMode`), so nothing there changes yet. `applyAccessReset` in `cmd/allister` picks up the new `Reset`.

- [ ] **Step 5: Commit** with `feat: accounts access mode with its switches in auth`.

---

### Task 4: auth: user administration, deletion purge and entry counts

**Files:**
- Modify: `internal/auth/users.go`
- Create: `internal/library/admin.go` (`EntryCounts`)
- Modify: `internal/guard/scope_test.go` (one `crossUserSQL` entry)
- Test: `internal/auth/users_test.go`, `internal/db/purge_user_test.go` (package `db`), `internal/library/admin_test.go`, `internal/jobs/deleted_user_test.go`

**Interfaces:**
- Consumes: Task 2's user API; `NewCalendarToken`.
- Produces:
  - `func (s *Store) CreateUser(ctx context.Context, username, password string) (int64, error)`: `ValidUsername`, `CheckNewPassword`, inserts `(username, password_hash, created_at, is_admin = 0)`, maps the unique-index violation to `ErrUsernameTaken`, then `NewCalendarToken(ctx, id)`.
  - `func (s *Store) SetUserPassword(ctx context.Context, userID int64, password string) error`: the admin's reset. It sets the hash and runs `DELETE FROM sessions WHERE user_id = ?` in one transaction. `ErrNoUser` for an unknown id.
  - `var ErrAdminUser = errors.New("auth: the admin cannot be deleted")`
  - `func (s *Store) DeleteUser(ctx context.Context, userID int64) error`: refuses `OwnerID` (`ErrAdminUser`) and unknown ids (`ErrNoUser`), else runs `PurgeUserTx` in one transaction.
  - `func PurgeUserTx(ctx context.Context, tx *sql.Tx, userID int64) error` (exported for the seeded test in `internal/db`). It runs, in order:
    1. `DELETE FROM jobs WHERE CASE WHEN json_valid(payload_json) THEN json_extract(payload_json, '$.user_id') END = ?` (every state).
    2. `DELETE FROM settings WHERE key GLOB ?` with `"u." + strconv.FormatInt(userID, 10) + ".*"`.
    3. `DELETE FROM users WHERE id = ?`.

    Step 3 cascades to sessions, invites they created, and every root table and its children (the cascade map is proven by Task 1). It does not refuse user 1 itself; `DeleteUser` does.
  - `func (s *Store) EntryCounts(ctx context.Context) (map[int64]int, error)` in package `library` (the instance root): `SELECT i.user_id, COUNT(*) FROM entries e JOIN items i ON i.id = e.item_id GROUP BY i.user_id`. Add the `crossUserSQL` entry `"internal/library/admin.go:Store.EntryCounts": "admin counts: entries per user (numbers only)"`.

- [ ] **Step 1: Write the failing tests**

```go
// internal/db/purge_user_test.go
func TestPurgeUserLeavesNothing(t *testing.T) {
    p, _ := seededAt28(t); d := open latest at p            // every table has rows, all user 1's
    mustExec user 2 + a u.2.time_zone setting + an invite created_by 1 + a job {"user_id":2}
    tx: auth.PurgeUserTx(ctx, tx, 1); commit
    // every table from v28Tables plus invites: zero rows, except
    //   users == [2], settings keys == {"access.mode", "u.2.time_zone"}, jobs == [user 2's job, the "not json" row],
    //   progress_upgrades unchanged, goose_db_version unchanged
    // PRAGMA foreign_key_check returns nothing
}
// internal/auth/users_test.go
func TestCreateUser(t *testing.T) {
    // CreateUser("Anna", pw) -> 2, IsAdmin false, username shown as typed ("Anna"), CalendarToken(2) != ""
    // CreateUser("anna", pw) -> ErrUsernameTaken; ("..", pw) -> ErrBadUsername; ("Bob", "short") -> ErrWeakPassword
    // DeleteUser(2) then CreateUser("anna", pw) succeeds (a deleted name is reusable)
}
func TestSetUserPasswordEndsTheirSessions(t *testing.T) {
    // users 1 and 2 with sessions; SetUserPassword(2, new): user 2 has no session, Login("Anna", new) == 2; user 1's sessions live
}
func TestDeleteUserKeepsOthers(t *testing.T) {
    // DeleteUser(1) -> ErrAdminUser; DeleteUser(99) -> ErrNoUser
    // user 2 with a session, a calendar token, a u.2.* setting, a pending invite it created, a job; user 1 likewise:
    // after DeleteUser(2): Session(user 2's token) not ok; CheckCalendarToken(user 2's) not ok; user 1's session, token, settings, jobs intact
}
// internal/jobs/deleted_user_test.go
func TestJobOfDeletedUserCannotWrite(t *testing.T) {
    // enqueue a sync job for user 2 with an item of user 2; the handler blocks until the test deletes user 2 (DeleteUser),
    // then calls the real library write (For(2).SetSyncState / an item insert): the error wraps ErrPermanent or the
    // library's not-found; the job row is gone and is not re-created; items has no user_id = 2 row; FK check clean
}
// internal/library/admin_test.go
func TestEntryCounts(t *testing.T) { /* user 1 with 3 entries, user 2 with 1, user 3 none: map{1:3, 2:1} */ }
```

If `TestJobOfDeletedUserCannotWrite` shows a handler retrying instead of failing, make the not-found path of that handler permanent. That covers the spec's "a running job whose user is gone ends with `ErrPermanent`" (see `checkUser` in `internal/jobs/jobs.go`; an `ErrNoUser`-style check by `users` lookup is acceptable there).

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ ./internal/db/ ./internal/library/ ./internal/jobs/ -count=1`
Expected: FAIL to compile (the new functions are undefined).

- [ ] **Step 3: Implement** the interfaces above and add the `crossUserSQL` entry.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./...`
Expected: PASS, including `TestSQLTouchingUserTablesIsScoped` and `TestScopeAllowListsAreNotStale`.

- [ ] **Step 5: Commit** with `feat: create, reset and delete users; per-user entry counts`.

---

### Task 5: auth: invites

**Files:**
- Create: `internal/auth/invites.go`
- Test: `internal/auth/invites_test.go`

**Interfaces:**
- Consumes: `CreateUser` internals (validation, insert and calendar token; factor the insert into `insertUserTx(ctx, tx, username, hash string) (int64, error)` so that `AcceptInvite` can use one transaction).
- Produces:
  - `const InviteLifetime = 7 * 24 * time.Hour`
  - `type InviteStatus int` with `InviteValid, InviteUnknown, InviteExpired, InviteUsed, InviteCancelled`
  - `type Invite struct { ID int64; CreatedAt, ExpiresAt time.Time }`
  - `func (s *Store) CreateInvite(ctx context.Context, createdBy int64) (plain string, inv Invite, err error)`: `NewToken`, stores `HashToken(plain)`, `expires_at = now + InviteLifetime`. Requires Accounts mode (`ErrNotAccounts`).
  - `func (s *Store) Invites(ctx context.Context) ([]Invite, error)`: pending only (unused, uncancelled, `expires_at > now`), newest first.
  - `func (s *Store) CancelInvite(ctx context.Context, id int64) error`: sets `cancelled_at` on a pending one. Anything else is a no-op, nil.
  - `func (s *Store) InviteState(ctx context.Context, plain string) (InviteStatus, error)`: precedence cancelled > used > expired (`now >= expires_at`) > valid. An unknown or empty token, or a mode other than Accounts, is `InviteUnknown`.
  - `var ErrInviteInvalid = errors.New("auth: invite not usable")` (wraps the status: `type InviteError struct{ Status InviteStatus }` with `Is(ErrInviteInvalid)`).
  - `func (s *Store) AcceptInvite(ctx context.Context, plain, username, password string) (userID int64, err error)`. Validation (`ErrBadUsername`, `ErrWeakPassword`) runs before any write. Then one transaction does: `UPDATE invites SET used_at = ? WHERE token_hash = ? AND used_at IS NULL AND cancelled_at IS NULL AND expires_at > ?` (exactly one row, or roll back and return the `InviteError` from a re-read status), then `insertUserTx`, then `UPDATE invites SET used_by = ?`, then commit. A taken username rolls back the whole transaction, so the invite stays pending, and returns `ErrUsernameTaken`. After the commit, a calendar token is made for the new user.

- [ ] **Step 1: Write the failing tests**

```go
func TestInviteStates(t *testing.T) {
    // accounts mode, clock T: CreateInvite(1) -> plain; InviteState == InviteValid; Invites() has it, ExpiresAt == T+7d
    // clock T+7d-1s: valid; clock T+7d exactly: InviteExpired and not listed
    // another: CancelInvite -> InviteCancelled, AcceptInvite -> errors.Is(err, ErrInviteInvalid) with Status InviteCancelled
    // "nope" and "" -> InviteUnknown; a valid token after DisableAccounts -> InviteCancelled; in open mode -> InviteUnknown
    // only HashToken(plain) is stored: SELECT count(*) FROM invites WHERE token_hash = plain == 0
}
func TestAcceptInviteOnlyOnce(t *testing.T) {
    // 8 goroutines AcceptInvite(plain, "user<i>", pw): exactly one returns an id; the rest ErrInviteInvalid (Status InviteUsed)
    // users count == 2; the invite's used_by == the new id; a later AcceptInvite -> InviteUsed
}
func TestTakenUsernameKeepsInvite(t *testing.T) {
    // CreateUser("Anna"); AcceptInvite(plain, "ANNA", pw) -> ErrUsernameTaken; InviteState still InviteValid;
    // AcceptInvite(plain, "..", pw) -> ErrBadUsername, still valid; AcceptInvite(plain, "Bob", pw) -> new id, Login("bob", pw) ok, CalendarToken != ""
}
func TestInviteGoesWithItsCreator(t *testing.T) {
    // an invite created by user 2 (not admin, inserted directly): DeleteUser(2) removes the row (cascade) -> InviteUnknown
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ -run Invite -count=1`
Expected: FAIL to compile.

- [ ] **Step 3: Implement** `invites.go`.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./internal/auth/ -count=1`
Expected: PASS.

- [ ] **Step 5: Commit** with `feat: single-use invite links in auth`.

---

### Task 6: web: login by username, the per-user Security page and the admin gate

**Files:**
- Modify: `internal/web/access.go` (`postLogin`, `loginView`, `renderLogin`), `internal/web/security.go`, `internal/web/server.go` (`adminOnly`, `isAdmin`), `internal/web/settings.go` (`settingsTabsView`)
- Modify: `internal/web/templates/login.html`, `internal/web/templates/settings_security.html`
- Test: `internal/web/accounts_test.go` (new), `internal/web/security_test.go`, `internal/web/user_scope_test.go` (`walkSkipped`)

**Interfaces:**
- Consumes: `auth.ModeAccounts`, `Login`, `ErrWrongLogin`, `EnableAccounts`, `DisableAccounts`, `ErrOtherUsers`, `ErrNotAccounts`, `ChangePassword(ctx, userID, ...)`, `IsAdmin`, `User` (Tasks 2–3).
- Produces:
  - `func (s *server) isAdmin(ctx context.Context) bool`: `requestUser(ctx) == auth.OwnerID` when `Deps.Access` is nil, else `Access.IsAdmin`; an error is false.
  - `func (s *server) adminOnly(h http.HandlerFunc) http.HandlerFunc`: the same 404 page as `ownerOnly` for anyone else.
  - `func (s *server) accountsMode(r *http.Request) bool` (mode read; an error is false).
  - Routes: `POST /settings/security/accounts` (on) and `POST /settings/security/accounts/off`, both `adminOnly`. `POST /settings/security/enable` and `/disable` are now wrapped in `adminOnly` (this closes the phase-1 carry-over). `/password`, `/calendar` and `/sessions/{hash}/logout` stay for every user, on their own account.
  - `requireLocked` now accepts any mode other than Open (Password or Accounts). `postSecurityDisable` uses a new `requirePasswordMode` (Password only).
  - `securityPage` gains `Mode string`, `Admin bool`, `Username string` (the request user's), `StoredUsername string` (user 1's, for the fixed field), `OtherUsers bool`.
  - `loginView` gains `Accounts bool`. The page adds a `username` field (`autocomplete="username"`, `autocapitalize="none"`, `maxlength="32"`) above the password in Accounts mode.
  - `settingsTabsView` gains `Users bool` (admin and Accounts mode); `settings_tabs.html` adds the tab `/settings/users` "Users" icon `group` after Security; `settingsSections` gains `/settings/users`.
- Copy (exact): login refusal "Wrong username or password." (Accounts mode; Password mode keeps "Wrong password."). Accounts-off refusal with others: "Delete the other users first: Accounts can be switched off only while you are the only user." Enabling the lock in Accounts mode: "Accounts are on. Switch them off first." Lock with leftover users: "Other users exist. Switch Accounts on to manage them."

- [ ] **Step 1: Write the failing tests**

```go
func TestAccountsLoginByUsername(t *testing.T) {
    // open env; owner POSTs /settings/security/accounts {username:"Admin", password, confirm} -> 303, Set-Cookie session (kept logged in)
    // GET /login without cookie shows name="username" and name="password"
    // POST /login {username:"admin", password} -> 303 + cookie; session resolves to user 1
    // POST /login {username:"nobody", password} and {username:"Admin", password:"wrong"} -> 401 with the same body text "Wrong username or password." (byte-equal pages)
    // 5 failures from one address with 5 different usernames -> the 6th (even correct) is 429 (throttle by address)
    // Password mode login page has no username field (TestPublicPathsStayOpen unchanged)
}
func TestAccountsSwitchFromPassword(t *testing.T) {
    // e.lock; two owner sessions A, B; POST /settings/security/accounts as A {username:"Admin", current: testPassword} -> 303;
    // A still works, B redirected to /login; calendar link unchanged
    // wrong current -> 422 "The current password is wrong." and counted on the settings throttle
}
func TestAccountsSwitchOff(t *testing.T) {
    // accounts + user 2 (CreateUser) -> POST .../accounts/off {to:"password", current} -> 422 with the "Delete the other users first" copy; mode unchanged
    // after DeleteUser(2): to "password" -> 303, mode password, session kept; to "open" path tested separately -> no cookie, mode open
}
func TestInstanceSwitchesAreAdminOnly(t *testing.T) {
    // accounts; user 2 (CreateUser + session): POST enable, disable, accounts, accounts/off -> 404; mode unchanged
    // GET /settings/security as user 2: shows "Change password", the calendar link and "Logged-in devices"; has no
    // action="/settings/security/accounts/off", "/enable", "/disable"; shows "Logged in as" + user 2's username
    // user 2 POST /settings/security/password {current, new, confirm} -> 303; Login(user2, new) ok; user 1's sessions still valid
}
func TestAdminOnlyMatchesOwnerOnly(t *testing.T) {
    // for users 1 and 2 in accounts mode: isAdmin(ctx) == (requestUser(ctx) == auth.OwnerID)
}
func TestEnablePasswordRefusedInAccountsMode(t *testing.T) { /* POST enable as admin in accounts -> 422 "Accounts are on. Switch them off first." */ }
```

In `user_scope_test.go`, shrink `walkSkipped` to the login and logout routes. The instance switches are now `adminOnly`, and the existing user-2 walk must get 404 from them. Keep `POST /settings/security/password` walked (its form refuses).

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'Accounts|AdminOnly|EnablePasswordRefused|WalksEveryRoute' -count=1`
Expected: FAIL (`/settings/security/accounts` is 404 and the login page has no username field). The user-2 walk now reaches enable/disable and fails (they are not gated yet).

- [ ] **Step 3: Implement** the handlers, the gate, the template sections (layout from the Decisions: Open shows both "Password lock" and "Accounts" forms to the admin; Password shows lock off, "Switch to accounts", change password, calendar, devices; Accounts shows the admin "Accounts: on" with the off form, or for everyone "Logged in as {{.Username}}", change password, calendar, devices) and the tab. Use only colour classes already present in `settings_security.html` and `login.html`.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./internal/web/ -count=1 && CGO_ENABLED=0 go vet ./... && gofmt -l internal`
Expected: PASS, and `gofmt` prints nothing. `TestOpenModeUnchanged`, `TestLoginFlow` and the other password-mode tests pass unchanged.

- [ ] **Step 5: Commit** with `feat: accounts mode on Settings > Security and login by username`.

---

### Task 7: web: Settings > Users (list, create, reset, delete, invites) and the owner-flag gate

**Files:**
- Create: `internal/web/users.go`, `internal/web/templates/settings_users.html`
- Modify: `internal/web/server.go` (`pageNames` += `"settings_users"`, `s.mountUsers(mux)`), `internal/web/backup_auto.go` (`flash.link`), `cmd/allister/main.go` (`pluginGate`)
- Test: `internal/web/users_test.go`, `cmd/allister/main_test.go`

**Interfaces:**
- Consumes: `Users`, `CreateUser`, `SetUserPassword`, `DeleteUser`, `ErrAdminUser`, `ErrNoUser`, `CreateInvite`, `Invites`, `CancelInvite` (Tasks 2, 4, 5); `library.Store.EntryCounts` (Task 4), reached through a new `Deps` field `EntryCounts func(ctx context.Context) (map[int64]int, error)`. `cmd/allister` wires `libStore.EntryCounts`, which keeps `TestRootsOnlyInHelpers`' root list unchanged.
- Produces routes, each `adminOnly`, and each answering 404 unless in Accounts mode (`usersAvailable(r) bool`):
  - `GET /settings/users`
  - `POST /settings/users`: `username`, `password`, `confirm`.
  - `POST /settings/users/{id}/password`: `password`, `confirm`. Refused (404) for the admin's own id, who uses Security.
  - `POST /settings/users/{id}/delete`: `confirm` must equal the username exactly. A mismatch is 422 "Type the username exactly to delete this user." Id 1 is 404.
  - `POST /settings/users/invites`: the redirect's flash carries `link = scheme://host/invite/<plain>` (built like `calendarURL`).
  - `POST /settings/users/invites/{id}/cancel`
  - `type usersPage struct { Error, Notice, Link string; Users []userRow; Invites []inviteRow; MinLen int }`; `type userRow struct { ID int64; Username, Created, LastActive string; Entries int; Admin bool }` (times in the viewer's zone, `backupTimeLayout`, "Never" for zero); `type inviteRow struct { ID int64; Created, Expires string }`.
  - `flash` gains `link string`, rendered on the Users page in a readonly input with the existing `data-copy` button.
  - `pluginGate(reg, st)` reads `st.For(auth.OwnerID)` for every user (until phase 3; comment says so).
- Copy (exact): delete notice "{{username}} and all their data were deleted."; reset notice "Password changed. {{username}} was logged out everywhere."; create notice "{{username}} can log in now."; invite notice "Invite link (works once, for 7 days):".

- [ ] **Step 1: Write the failing tests**

```go
func TestUsersPageCountsOnly(t *testing.T) {
    // accounts; user 2 "Anna" made by POST /settings/users; user 2's library gets an item titled "u2secret Book" (For(2).AddToList)
    // GET /settings/users as admin: rows "Admin" and "Anna" (as typed), Anna's entries "1", created date, "Never" before Anna logs in;
    // body never contains "u2secret"; after Anna logs in, her LastActive is the clock's date
}
func TestCreateUserForm(t *testing.T) {
    // POST {username:"anna"} again -> 422 "That username is taken."; {username:".."} -> 422 with the username rule text;
    // password mismatch -> 422; weak -> 422 (weakPasswordMsg)
}
func TestResetUserPassword(t *testing.T) {
    // Anna with a session; admin POST /settings/users/2/password -> 303; Anna's cookie lands on /login; Login("anna", new) ok
    // POST /settings/users/1/password -> 404
}
func TestDeleteUserNeedsTypedName(t *testing.T) {
    // confirm "anna" (wrong case) -> 422 and Anna still exists; confirm "Anna" -> 303 notice; Users() has only 1;
    // settings GLOB 'u.2.*' empty; Anna's cookie -> /login; POST /settings/users/1/delete -> 404; admin's data unchanged (userOneDump)
}
func TestInviteCreateAndCancel(t *testing.T) {
    // POST /settings/users/invites -> 303 ?done=; GET shows a readonly input whose value matches ^http://example.com/invite/[A-Za-z0-9_-]{43}$ and "data-copy";
    // a second GET of the same done token shows no link (shown once); the pending list has one row; cancel -> list empty, InviteState == InviteCancelled
}
func TestUsersRoutesAdminAndAccountsOnly(t *testing.T) {
    // password mode as owner: GET /settings/users -> 404, no "Users" tab; accounts as user 2: every /settings/users* route -> 404
}
// cmd/allister/main_test.go
func TestPluginGateFollowsOwner(t *testing.T) {
    // a default-off plugin enabled by user 1 only: pluginGate(reg, st)(2, id) == true; disabled by user 1: false for user 2
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ ./cmd/allister/ -run 'Users|DeleteUserNeedsTypedName|ResetUserPassword|InviteCreate|CreateUserForm|PluginGateFollowsOwner' -count=1`
Expected: FAIL (`/settings/users` is 404, and the gate returns false for user 2).

- [ ] **Step 3: Implement** `users.go`, the template (structure as `settings_security.html`: an error and notice block, a users list with a per-row reset form and delete form (`<details>` holding the typed-name input), a create-user form, an invites section) and the `pluginGate` change.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./...`
Expected: PASS, including `TestTemplatesUseOnlyThemedColours`, `TestEveryRouteGuarded` and `TestRoutesAllRecorded`.

- [ ] **Step 5: Commit** with `feat: Settings > Users with invites; the job gate follows the owner's plugin switches`.

---

### Task 8: web: the public invite page

**Files:**
- Create: `internal/web/invite.go`, `internal/web/templates/invite.html` (a page of its own like `login.html`: no navigation)
- Modify: `internal/web/access.go` (`publicPatterns` += `"GET /invite/{token}"`, `"POST /invite/{token}"`; `mountAccess` mounts them), `internal/plugin/validate.go` (`reservedIDs` += `"invite"`)
- Test: `internal/web/invite_test.go`, `internal/web/access_test.go` (`TestPublicPathsStayOpen` list)

**Interfaces:**
- Consumes: `InviteState`, `AcceptInvite`, `ErrInviteInvalid`/`InviteError`, `ErrUsernameTaken`, `ErrBadUsername`, `ErrWeakPassword` (Task 5); `s.throttle`, `sessionCookie`, `sessionLabel`, `publicLocked`.
- Produces:
  - `var inviteTemplate = template.Must(...ParseFS(templateFS, "templates/invite.html"))`
  - `type inviteView struct { Token, Username, Error, Gone string; MinLen int }` (`Gone` set: no form, only the message)
  - `func (s *server) getInvite(w, r)`, `func (s *server) postInvite(w, r)`, `func (s *server) renderInvite(w, r, status int, v inviteView)`. Every response sets `Cache-Control: no-store` and `Referrer-Policy: no-referrer`, and never writes the token to logs.
  - Messages (exact): unknown "This invite link is not valid."; expired "This invite link has expired. Ask for a new one."; used "This invite link has already been used."; cancelled "This invite link was cancelled." Status 404 for unknown, 410 for the other three.
  - POST: `s.throttle.Wait(addr) > 0` gives 429 with `Retry-After`. An unknown token gives `s.throttle.Fail(addr)` plus the not-valid page. Success replaces the browser's presented session (as `postLogin`), creates a session for the new user, sets the cookie and redirects 303 to `/`. A taken username gives 422 "That username is taken." with the username kept in the field. The username rule and the password errors give 422. A password mismatch is checked before anything is written.

- [ ] **Step 1: Write the failing tests**

```go
func TestInviteFlow(t *testing.T) {
    // accounts; admin creates an invite through POST /settings/users/invites and reads the link from the page
    // GET /invite/<tok> without a cookie: 200, no-store, Referrer-Policy no-referrer, form with name="username", name="password", name="confirm"; no nav links (no href="/settings")
    // POST {username:"Anna", password, confirm} -> 303 Location "/", Set-Cookie session; GET / with it -> 200 as user 2 (requestUser 2 via a page that shows "Anna")
    // GET /invite/<tok> again -> 410 "This invite link has already been used."
}
func TestInviteGoneMessages(t *testing.T) { /* expired (advance clock 7d), cancelled, unknown ("x") -> 410/410/404 with the exact copy and no form */ }
func TestInviteUnknownTokensAreThrottled(t *testing.T) { /* 5 POSTs with unknown tokens from one address -> 6th 429; a taken username 5 times -> not throttled */ }
func TestInviteGetDoesNotConsume(t *testing.T) { /* 3 GETs, then POST succeeds */ }
func TestInvitePageOutsideAccountsMode(t *testing.T) { /* open mode: GET /invite/x -> 404 not-valid page, no cookie, guard did not redirect */ }
```

Also extend `TestPublicPathsStayOpen` with `/invite/x` (answered without a session, no cookie). `TestCoreRoutesAreReservedPluginIDs` (`internal/web/reserved_test.go`) fails until `"invite"` is reserved.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'Invite|PublicPaths|CoreRoutesAreReserved' -count=1`
Expected: FAIL (`/invite/x` redirects to `/login`).

- [ ] **Step 3: Implement** `invite.go`, the template and the public patterns.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./...`
Expected: PASS (`TestEveryRouteGuarded` skips public patterns, and the CSP and inline-script tests cover the new template).

- [ ] **Step 5: Commit** with `feat: invite links open a sign-up form for one account`.

---

### Task 9: Isolation through the real flow, owner-only routes pinned, docs

**Files:**
- Modify: `internal/web/user_scope_test.go` (`userTwoEnv`, `TestOwnerOnlyRoutes`, a new admin-direction test)
- Modify: `docs/usage.md` (Settings > Security: Accounts; a new "Settings > Users" section; the route table), `CHANGELOG.md` (Unreleased), `docs/handoff.md` (multi-user section: phase 2 done, carry-overs), `README.md` (at most one line; 150-line cap)

**Interfaces:**
- Consumes: everything above; existing `seedUserOne`, `walkRoutes`, `userOneDump`, `assertUserOneUnchanged`, `routeTarget`.
- Produces:
  - `func accountsEnv(t *testing.T) (e *env, c1 *http.Cookie)`: Open → `POST /settings/security/accounts` as the owner (username `Owner`, `testPassword`), returning the owner's cookie.
  - `func inviteUser(t *testing.T, e *env, admin *http.Cookie, username string) *http.Cookie`: `POST /settings/users/invites` → read the link from the redirected page → anonymous `POST /invite/{token}` → the new user's cookie.
  - `userTwoEnv` becomes `seedUserOne` + `accountsEnv` + `inviteUser(t, e, c1, "Second")`. It asserts that the new user's id is 2, through `auth.UserID` on a probe request or `e.acc.Users`. It no longer uses `addUser` or `sessionOf(t, 2)`. Tests that need the old direct-insert shape (`TestBackupRoutesAreTheRunnersUser`) keep `addUser`.
  - `routeTarget` maps `{id}` after `users` to `"1"` and `{token}` to `"x"`. The walk therefore sends user 2 at the admin's own user and invite routes.

- [ ] **Step 1: Write the failing tests**

```go
// user_scope_test.go
func TestUserTwoWalksEveryRoute(t *testing.T) // unchanged body, now on the invite-made user; walkSkipped = login + logouts only
func TestOwnerOnlyRoutes(t *testing.T) {
    // on accountsEnv + inviteUser: every ownerOnly POST (appearance preset/palette/reset/font, font upload/delete,
    // plugin toggle, source key) plus /settings/backup/cleanup, /settings/backup/now and the users routes -> 404 for user 2;
    // the admin's settings unchanged (userOneDump); the admin can still toggle (rec < 400)
}
func TestAdminSeesCountsOnly(t *testing.T) {
    // user 2 (invite) adds an item "u2secret Show" and a list "u2secret List" through the UI (POST routes as c2);
    // the admin GETs every GET route (walk-style over e.srv.mux.patterns with user 2's ids): no body contains "u2secret";
    // /settings/users shows user 2's entry count "1"
}
func TestNewUserStartsEmpty(t *testing.T) {
    // the invite-made user: GET / , /settings, /settings/plugins/book: 200; settings GLOB 'u.2.*' holds only access.calendar_token;
    // For(2) has no items, lists, tags, goals; the time zone page shows the instance default
}
func TestDeletedUserWalkIsLoggedOut(t *testing.T) {
    // user 2 with data and a session; admin deletes via the UI; every GET with user 2's old cookie redirects to /login;
    // the admin's userOneDump unchanged; no row with user_id = 2 in any scopedTable
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'UserTwo|OwnerOnlyRoutes|AdminSeesCountsOnly|NewUserStartsEmpty|DeletedUserWalk' -count=1`
Expected: FAIL first on the missing helpers. Once the helpers are in place, any isolation gap shows up here; fix it in the owning handler, not in the test.

- [ ] **Step 3: Implement** the helpers and the docs. In `docs/handoff.md`, mark phase 2 done. Remove the carry-over "Security routes ... need admin gating in phase 2" and the job-gate follow-up (fixed in Task 7). Add the new decisions (Reset in Accounts mode, Password mode is single-user, owner-only routes until phase 3, last activity, invites kept, no invite pruning).

- [ ] **Step 4: Full check**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./... && gofmt -l . && scripts/ci.sh all`
Expected: tests and vet PASS, `gofmt` prints nothing, `ci.sh all` green (golangci-lint 0 issues). Where Docker is unavailable, say so in the hand-off instead of claiming the run.

- [ ] **Step 5: Commit** with `test: route walk with an invited user; docs for accounts, users and invites`.

---

## Self-review notes

- **Spec coverage.** Accounts mode and its switches: Tasks 3 and 6. `is_admin` and invites schema: Task 1. Username rules: Tasks 1 and 2. Login by username with the same throttle and the dummy compare: Tasks 2 and 6. Settings > Users (list with counts, create, reset, typed-confirmation delete): Tasks 4 and 7. Invites (single use, 7 days, cancellable, public page with clear messages, log in after): Tasks 5, 7 and 8. Per-user Security, with the instance switches admin-only: Task 6. Deletion removes jobs, settings, sessions, invites and all data, proven by the FK map and a seeded purge: Tasks 1 and 4. New users start empty: Task 9. The route walk with a UI-made user: Task 9. Owner-only routes pinned for non-admins: Task 9. Per-user settings pages, per-user backups and profiles stay out (phases 3–4).
- **Sequencing.** Tasks 1–5 add only to `internal/auth`, `internal/library` and the schema; the web keeps treating every non-Open mode as locked. `ChangePassword`'s new arity is fixed at its one caller in Task 2. Task 6 gates the instance switches and shrinks `walkSkipped` in the same commit, so the walk proves the gate.
- **Names used across tasks:** `auth.ModeAccounts`, `ValidUsername`, `User`, `Users`, `UserCount`, `IsAdmin`, `CheckUser`, `ChangePassword(ctx, userID, current, next, keepToken)`, `Login`, `ErrWrongLogin`, `EnableAccounts`, `DisableAccounts`, `ErrOtherUsers`, `ErrNotAccounts`, `CreateUser`, `SetUserPassword`, `DeleteUser`, `PurgeUserTx`, `ErrAdminUser`, `ErrNoUser`, `InviteLifetime`, `CreateInvite`, `Invites`, `CancelInvite`, `InviteState`, `AcceptInvite`, `InviteStatus`/`InviteError`/`ErrInviteInvalid`; `library.Store.EntryCounts`; `web.Deps.EntryCounts`; `server.isAdmin`, `adminOnly`, `accountsMode`, `usersAvailable`; the test helpers `accountsEnv` and `inviteUser`. They match between the Produces and Consumes blocks.
