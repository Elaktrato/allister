# Multi-user, phase 3 (every remaining setting per user) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every user, not only the admin, manages their own plugin switches, source API keys, appearance and fonts, automatic backups (schedule, target, secrets, folder) and replace restores. The phase 1–2 owner-only gates and read-only views go away, except for the access mode, users and invites (and the instance-wide image cleanup). A single-user install behaves exactly as before, because all its settings are already user 1's (`u.1.*`).

**Architecture:** The storage has been per user since phase 1. This phase changes who reads it. `plugin.Registry` loses its single store and gains per-user views (`Registry.For(userID) *Switches`), so the compiler forces every caller to name a user. Plugin callbacks still receive only `ctx`, so the source-credential resolver in `cmd/allister` reads the user from `ctx` (`auth.UserID`). The web guard already sets it, and the job queue now sets it from each payload's `user_id`. The plugin contract does not change. `appearance.Services` keeps one cached `Service` per user. Public routes (stylesheet, icons, manifest) serve the viewer's appearance: the session's user, else the admin's. `autobackup.Runners` runs one `Runner` per user, writing into `BACKUP_DIR/<username>/` (user 1 keeps the root), and a shared lock writes one backup at a time. The notifier gets a queue and a delivery goroutine per user. No migration is needed.

**Tech Stack:** Go (pure-Go SQLite `modernc.org/sqlite`), html/template + htmx, Tailwind theme tokens. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-02-multi-user-design.md`. Read all of it, including "Builder-check answers". Also read `AGENTS.md`, `docs/handoff.md` ("Multi-user phases 0 and 1", "Multi-user phase 2", their carry-overs and follow-ups) and the conventions of `docs/superpowers/plans/2026-12-03-multi-user-phase-2.md`.

## Global Constraints

- "**Every setting is per user** (owner): enabled plugins, API keys, title language, time zone, list paging, columns, appearance (theme and fonts), notification target and switches, automatic backup schedule and target, calendar token, own password and devices. Only the access mode, users and invites are instance-wide (admin)."
- "**Backups are per user:** a user's backup (manual or automatic) contains only their own data and restores into their own account (merge or replace, as today). The admin's automatic backup does not include other users (each user schedules their own)."
- "Automatic backup files go to `BACKUP_DIR/<username>/` (user 1 in Open/Password mode keeps the folder root as today)." (See Decisions for Accounts mode.)
- "Jobs carry the user id in their payload; the plugin gate becomes per user (a plugin disabled by one user pauses only that user's jobs)."
- "Release and sequel checks, automatic backups, scheduled imports and image cleanup run per user in sequence on the same loops." "Schedulers: one loop per checker, iterating users in sequence."
- "Covers and people images stay in one folder, stored by content hash so two users' identical covers are one file; cleanup counts references across all users." Fonts likewise: "fonts by `(user_id, file)`".
- "Global keys: `access.mode` only (plus users/invites tables)." Settings stay `u.<id>.<key>`; `settings.instanceKeys` is unchanged.
- "The time zone is wherever it lives today; if it is an environment value it stays the instance default and a per-user override key is added." (This is the precedent for environment API keys, see Decisions.)
- "Source pacing stays global per source host (users share the host's rate limit)".
- Anti-goal: "One user seeing, changing or exporting another user's data through any page, htmx fragment, export, backup, image, job, notification, calendar feed or search result." Anti-goal: "Any change for Open or Password mode users beyond what project 1 already does".
- "backup format stays 7; a backup contains the restoring user's data and their per-user settings (secrets never, as today)".
- "No media words in core; no inline scripts/styles; colour tokens only; no new dependencies." `user_id 0` owns nothing (fail closed). Every new cross-user SQL statement is a deliberate `crossUserSQL` entry; this plan adds none.
- AGENTS.md: failing test first with the real RED run; full suite, `vet` and `gofmt` before every commit; commit prefixes `feat:`/`fix:`/`test:`/`docs:`; agents never push. Commands: `CGO_ENABLED=0 go test ./... -count=1`, `CGO_ENABLED=0 go vet ./...`, `gofmt -l .` (empty). `scripts/go.sh` is the equivalent.

## Review Focus

1. **A source call made for user 2 that uses user 1's API key, or a cached credential.** Watch background jobs, imports, the IGDB OAuth token cache and a context that lost its user. A job of user 2 must use user 2's stored key (else the environment's), never user 1's. A call without a user must use only the environment's. Tests: `TestHandlerContextCarriesPayloadUser` (Task 2, jobs), `TestCredentialIsTheContextUsers` (Task 2, main), `TestIGDBTokenCachedPerCredential` (Task 2, game).
2. **One user switches a plugin off, and another user's nav, routes, jobs, imports and release or sequel alerts change.** The switch must affect only the user who flipped it: the routes 404 and the jobs wait for that user alone. Tests: `TestPluginSwitchesArePerUser` (Task 1, web), `TestPluginGateIsPerUser` (Task 1, main), `TestReleaseCheckFollowsEachUsersSwitches` (Task 1, notify).
3. **Two users share one browser, or a logged-out page loads the stylesheet** (`/appearance.css?v=`, icons, manifest after logout, an expired session, the login and invite pages). Each logged-in user must get their own colours. Anonymous pages get the admin's, and an immutable cached URL must never pin another user's theme. Tests: `TestAppearanceIsPerUser`, `TestLoginPageUsesTheAdminsTheme` (Task 3).
4. **Backup folders and replace restores between users.** This covers a username that is reused after a deletion, two users scheduled at the same minute, user 2 confirming user 1's pending replace token, and user 2's replace while user 1's backup runs. Each user's files land in their own folder. A deleted user's folder is set aside and never reused. A token works only for its uploader, and one user's hold never blocks another's. Tests: `TestUserDir`, `TestSetAside`, `TestRunnersWriteOneAtATime` (Task 5), `TestPendingReplaceIsTheUsers`, `TestReplaceRestoreIsPerUser` (Task 6).
5. **Deleting a user who has fonts, a backup runner, a cached appearance and queued notifications.** Their unreferenced font files go, a file another user shares stays, their runner stops, and nothing of theirs is delivered afterwards. Tests: `TestUserDeletedRemovesTheirFontFiles` (Task 4, main), `TestUserDeletedSetsAsideBackups` (Task 6, main), `TestDeletedUsersEventsAreNotSent` (Task 8).

## Decisions this plan makes where the spec is silent (controller: please check)

- **No migration in this phase.** Every setting already lives at `u.<id>.<key>`. An existing install keeps its plugin flags, keys, appearance, fonts and backup settings as user 1's.
- **The user travels in `ctx` for plugin source calls only.** This is a narrow exception to "explicit userID everywhere". Plugin callbacks (`Options.Credential`, `TMDBKey`, …) receive only `ctx`, and the contract stays unchanged and serialisable. The web guard already sets `auth.WithUser`. The job queue sets it from the payload's `user_id` (`jobs.WithUserContext(auth.WithUser)`). Only the resolver in `cmd/allister` reads it. With no user in ctx, no stored key is read (fail closed) and only the environment fallback applies.
- **Environment API keys are the instance default for every user.** A user's stored key wins, and the environment value applies when they have stored none. This follows the spec's rule for the environment time zone. A user never sees the value, only "A key is configured." The owner should confirm. The alternative is environment keys for the admin only.
- **Source answer caches stay shared** (`detailCache`, `recCache`, keyed by plugin/source/id). They hold public catalogue data, not user data, and errors are not cached. The IGDB OAuth token cache becomes keyed by (client id, secret hash), so one user's credentials never reach another user's call.
- **Public pages use the admin's appearance.** `/login`, `/invite/{token}`, and `/appearance.css`, the icons and the manifest when the request has no valid session use user 1's appearance. With a valid session they use the session user's. The admin is always user 1. Font files stay non-public, as today.
- **`/appearance.css?v=<hash>` stays `public, immutable`.** The version is a content hash, so the same URL always means the same CSS whichever user it came from. The unversioned (`no-cache`) answer gains `Vary: Cookie`.
- **The admin's automatic backups stay in the `BACKUP_DIR` root in every mode,** also in Accounts mode. Every other user writes to `BACKUP_DIR/<username>/`. This deviates from the spec's parenthetical, which would move the admin's backups into a subfolder when Accounts mode is switched on, leaving the old files in the root unpruned and breaking host scripts. The owner should confirm. Usernames cannot change, cannot start with a dot and contain no slash (`auth.ValidUsername`). The root's retention only matches `allister-backup-*.zip` files, so it never touches the subfolders.
- **A deleted user's backup folder is set aside, never deleted:** it is renamed to `BACKUP_DIR/.deleted-<id>-<username>`. User ids are never reused (migration 00033), so the name is unique, and a username that is reused later starts with an empty folder. Files on the host's backup volume are the host's to remove.
- **One `Runner` per user** (`autobackup.Runners`), each with its own schedule loop, run lock, `Hold` and state, all in one shared context. A shared mutex makes the local writes happen one at a time across users, which is the spec's "in sequence". A runner is started for every user at startup and lazily for a user created later. Deleting a user stops theirs.
- **The replace restore is every user's own.** Each user's safety backup goes into their own folder and only their own runner is held. A pending replace upload is `DATA_DIR/tmp/restore-replace-<uid>-<token>.zip`. A user drops and confirms only their own. The Settings > Backup and Users flashes are bound to the user who caused them.
- **Image cleanup is admin-only (instance maintenance).** The sweep removes files that no user references, which belong to nobody, so a per-user count would mean nothing. Its last result stays in user 1's settings (`u.1.covers.*`, as today). `POST /settings/backup/cleanup` becomes `adminOnly`, and other users see no section. The daily loop also sweeps unreferenced font files (`FontStore.SweepFiles`, through the existing pinned `fileReferenced`).
- **Plugin flags stay out of the backup** (format 7 unchanged, as today).
- **Notifier fairness:** each user has their own queue, capped at 100 (`queueSize`; a full queue drops that user's oldest), and their own delivery goroutine while events wait. A slow or failing target, retried for up to about ten minutes, then delays only its own user. The order of events within one user is kept.
- **Handoff follow-ups folded in:** `EnableAccounts` takes `modeMu` and cancels leftover pending invites. The `instanceTables` reasons are re-checked and pinned. `Throttle.AttemptAt`/`ForgiveAt` take back exactly the login's own attempt. The "Set the key in Settings > Plugins" hint is right for every user now, and a test pins it.
- **The `ownerOnly`, `managesShared`, `ownerSettings`, `ownerAppearance`, `backupsUser` and `replaceUser` helpers and every "Your admin manages these settings." note are deleted.** Only `adminOnly` remains: the access-mode switches, Settings > Users, invites and the image cleanup.

---

### Task 1: Per-user plugin switches (`Registry.For`) everywhere

**Files:**
- Modify: `internal/plugin/registry.go` (constructor, views; drop `Registry.IsEnabled`/`Enabled`/`SetEnabled`)
- Modify: `internal/library/{lists,goals,sequels}.go`, `internal/importer/{runner,submit}.go`, `internal/notify/{releases,sequels}.go`
- Modify: `internal/web/server.go` (`pluginsFor`), `plugins.go` (`emptyRegistry`, guards, nav, toggle), `home.go`, `stats.go`, `lists.go`, `calendar_page.go`, `people.go`, `import.go`, `plugin_settings.go`
- Modify: `cmd/allister/main.go` (`NewRegistry`, `pluginGate`)
- Test: `internal/plugin/registry_test.go`, `internal/web/plugins_test.go`, `internal/notify/user_test.go`, `internal/importer/runner_test.go`, `cmd/allister/main_test.go`, and a mechanical update of every `NewRegistry(x)` → `NewRegistry(plugin.OneStore(x))` and `reg.IsEnabled(id)` → `reg.For(1).IsEnabled(id)` in the tests (about 50 call sites)

**Interfaces:**
- Produces (`internal/plugin`):
  - `func NewRegistry(stores func(userID int64) EnabledStore) *Registry`. With nil `stores`, every user reads the manifest defaults and `SetEnabled` fails.
  - `func OneStore(st EnabledStore) func(userID int64) EnabledStore`: the same store for every user, for tests and tools only (doc comment says so).
  - `type Switches struct{ /* registry, userID, store */ }` and `func (r *Registry) For(userID int64) *Switches`
  - `func (v *Switches) UserID() int64`, `IsEnabled(id string) bool`, `Enabled() []Plugin`, `SetEnabled(ctx context.Context, id string, on bool) error`. For `userID <= 0`, `IsEnabled` is false and `SetEnabled` returns `errors.New("plugin: no user")`. An unknown id is not enabled. A store read error falls back to `DefaultEnabled`, as today.
- Produces (`internal/web`): `func (s *server) pluginsFor(ctx context.Context) *plugin.Switches`, which returns `s.deps.Registry.For(requestUser(ctx))` and is the only `Registry.For` call in the package.
- Produces (`internal/notify`): the `Plugins` interfaces of `ReleaseDeps` and `SequelDeps` become `{ Manifests() []plugin.Manifest; For(userID int64) *plugin.Switches }`. `SequelChecker.enabledPlugins(userID int64)` takes the user.
- `cmd/allister`: `registry := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return settingsRoot.For(id) })`. `pluginGate(reg *plugin.Registry) func(userID int64, pluginID string) bool` returns `reg.For(userID).IsEnabled(pluginID)` (the phase-2 interim owner gate is gone).

- [ ] **Step 1: Write the failing tests**

```go
// internal/plugin/registry_test.go
func TestSwitchesArePerUser(t *testing.T) {
    // stores: map[int64]*memStore; plugins "a" (DefaultEnabled true) and "b" (false)
    // For(1).SetEnabled(ctx,"a",false): For(1).IsEnabled("a") false, For(2).IsEnabled("a") true
    // For(2).SetEnabled(ctx,"b",true): For(2).Enabled() == [a b], For(1).Enabled() == [] ; For(1).IsEnabled("b") false
    // For(0).IsEnabled("a") false; For(0).SetEnabled(...) error; For(1).IsEnabled("nope") false
    // a store whose IsEnabled errors -> DefaultEnabled
}
// cmd/allister/main_test.go (replaces TestPluginGateFollowsOwner)
func TestPluginGateIsPerUser(t *testing.T) {
    // settings root on a fresh db; user 1 stores book off, user 2 stores a default-off plugin on
    // gate(1,"book") false, gate(2,"book") true; gate(2,<default-off>) true, gate(1,<default-off>) false; gate(2,"missing") false
}
// internal/web/plugins_test.go
func TestPluginSwitchesArePerUser(t *testing.T) {
    // e.lock; e.addUser(2); settings.For(1).SetEnabled("book", false) directly
    // user 2: nav has `data-plugin="book"`-style link, GET /book 200; user 1: nav lacks it, GET /book 404
}
// internal/notify/user_test.go
func TestReleaseCheckFollowsEachUsersSwitches(t *testing.T) {
    // both users have a due release of plugin "p"; user 1 switched "p" off: only user 2 is notified
}
func TestSequelPendingCountsTheUsersSwitches(t *testing.T) {
    // queued sequel jobs for user 1 and 2 of plugin "p", "p" off for user 1 only: pending(user 1) == 0, pending(user 2) == 1
}
// internal/importer/runner_test.go
func TestImportFollowsItsUsersSwitch(t *testing.T) {
    // "p" off for user 1: Submit(user 1) -> ErrUnknownImporter; Submit(user 2) succeeds and its job runs to done
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/plugin/ ./internal/notify/ ./internal/importer/ ./internal/web/ ./cmd/allister/ -count=1`
Expected: FAIL to compile (`For`, `OneStore` and `Switches` are undefined, and `NewRegistry` has the old parameter type).

- [ ] **Step 3: Implement** the interfaces. Replace every non-test `Registry.IsEnabled`/`Enabled`/`SetEnabled` call: in web with `s.pluginsFor(ctx)`, in library with `l.reg.For(l.userID)`, in importer with `r.d.Registry.For(uid)` / `For(userID)`, and in the notify checkers with `c.d.Plugins.For(c.userID)`. Make `emptyRegistry` build `NewRegistry(func(id int64) plugin.EnabledStore { … deps.Settings.For(id) … })` (it returns `defaultEnabled{}` when `deps.Settings == nil`, never a typed-nil store). The toggle route keeps `ownerOnly` until Task 2, but writes through `s.pluginsFor(ctx)`. Add `TestRegistryOnlyInPluginsFor` next to `TestRootsOnlyInHelpers` (`internal/web/user_scope_test.go`): an AST walk fails on any `deps.Registry.For(` outside `server.go:pluginsFor`. Then update the tests mechanically.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./... && test -z "$(gofmt -l .)"`
Expected: PASS.

- [ ] **Step 5: Commit** with `feat: plugin switches per user (registry views, routes, nav, jobs, imports and checkers)`.

---

### Task 2: Source credentials per user, the plugins page for everyone

**Files:**
- Modify: `internal/jobs/jobs.go` (option, context in `runOnce`)
- Modify: `cmd/allister/main.go` (`userCredential`, queue option)
- Modify: `internal/plugins/game/igdb.go` (token cache)
- Modify: `internal/web/server.go` (routes), `settings.go` (`storedSourceKeyField`, page data), `plugins.go` (toggle), `templates/settings_plugins_page.html`, `templates/settings_plugins.html`
- Test: `internal/jobs/user_test.go`, `cmd/allister/main_test.go`, `internal/plugins/game/igdb_test.go`, `internal/web/user_scope_test.go`, `internal/web/plugin_settings_test.go`

**Interfaces:**
- Consumes: `Switches` (Task 1).
- Produces:
  - `func WithUserContext(f func(ctx context.Context, userID int64) context.Context) Option` (`internal/jobs`). Before `q.call`, `runOnce` decodes the payload's `user_id`. When it is > 0 and `f` is set, the handler runs with `f(ctx, userID)`. Otherwise the ctx is unchanged.
  - `func userCredential(root *settings.Store, fallback map[string]map[string]string) func(ctx context.Context, sourceID, field string) (string, error)` (`cmd/allister`): `uid, ok := auth.UserID(ctx)`. With `ok && uid > 0`, it calls `resolveSourceKeyField(ctx, root.For(uid).SourceKeyField, fallback, …)`. Otherwise it returns `fallback[sourceID][field], nil`. `credential` in `run` becomes this. Wire the queue with `jobs.WithUserContext(auth.WithUser)`.
  - IGDB: the cache becomes `tokens map[string]igdbToken`, keyed by `clientID + "\x00" + hex(sha256(secret))`, at most 16 entries (expired ones first, then the oldest, are dropped). `dropToken(token)` removes the entry that holds it.
  - Web: `POST /settings/plugins/{id}` and `POST /settings/plugins/{source}/key` lose `ownerOnly`. `storedSourceKeyField` reads `s.setFor(ctx)`. The `ReadOnly` page field and its template branches are removed.

- [ ] **Step 1: Write the failing tests**

```go
func TestHandlerContextCarriesPayloadUser(t *testing.T) { // internal/jobs
    // queue WithUserContext(func(ctx, id) ctx { return context.WithValue(ctx, k{}, id) }); handler records ctx.Value(k{})
    // payload {"user_id":2,...} -> 2; payload {} and {"user_id":0} -> nil (f not called); malformed JSON -> nil, job fails as today
}
func TestCredentialIsTheContextUsers(t *testing.T) { // cmd/allister
    // u.1.source.tmdb.key = "one", u.2.source.tmdb.key = "two", fallback tmdb key = "env"
    // ctx user 1 -> "one"; ctx user 2 -> "two"; ctx user 3 (nothing stored) -> "env"; context.Background() -> "env" (no settings read)
    // a store read error for user 2 is returned, not "env"
}
func TestIGDBTokenCachedPerCredential(t *testing.T) { // internal/plugins/game
    // token server counts requests per client_id+secret; calls alternate (idA,secA),(idB,secB),(idA,secA),(idB,secB) -> 2 token fetches
    // (idA, wrongSecret) after (idA,secA) -> a new fetch, never secA's token in the Authorization header
}
func TestSourceKeysArePerUser(t *testing.T) { // internal/web, replaces TestSourceKeyStatusIsTheOwners
    fe, _, c1 := accountsEnv(t); e := fe.env; c2 := inviteUser(t, e, c1, "Second")
    // user 2 POST /settings/plugins/tvdata/key key=u2-key -> 303; settings row u.2.source.tvdata.key == "u2-key"
    // user 1's /settings/plugins shows no "A key is configured." for tvdata; user 2's shows it plus the remove form
    // user 2 POST /settings/plugins/book enabled=0 -> 303: pluginsFor(user 2) book off, user 1 book on; assertUserOneUnchanged
}
func TestMissingKeyHintLinksToOwnForm(t *testing.T) { // internal/web
    // user 2's plugin settings page of a keyed plugin without key contains `href="/settings/plugins#source-keys"`,
    // and user 2's /settings/plugins has a form whose target maps to "POST /settings/plugins/{source}/key"
}
```

Also drop the plugin-toggle and source-key entries from `ownerOnlyRoutes`, and drop `/settings/plugins` from the "Your admin manages these settings." loop in `TestNonAdminSeesNoOwnerForms` (`internal/web/user_scope_test.go`).

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/jobs/ ./internal/plugins/game/ ./internal/web/ ./cmd/allister/ -count=1`
Expected: FAIL. `WithUserContext` and `userCredential` are undefined. The IGDB test sees 4 fetches. User 2's key POST answers 404.

- [ ] **Step 3: Implement** the interfaces above, and update the comments in `main.go` that say the keys are the owner's.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`, as in Task 1.

- [ ] **Step 5: Commit** with `feat: source keys and plugin switches on every user's own plugins page`.

---

### Task 3: Appearance per user (service per user, viewer stylesheet, icons)

**Files:**
- Modify: `internal/appearance/service.go` (add `Services`)
- Modify: `internal/web/server.go` (`Deps.Appearance` type, default), `appearance.go`, `appicon.go`, `share.go`, `backup.go` (restore invalidation), `templates/settings_appearance.html`
- Modify: `cmd/allister/main.go`
- Test: `internal/appearance/service_test.go`, `internal/web/appearance_test.go`, `internal/web/env_test.go` (env builds `Services`)

**Interfaces:**
- Produces (`internal/appearance`):
  - `type Services struct{ /* stores, fonts root, mu, map[int64]*Service */ }`
  - `func NewServices(stores func(userID int64) Store, fonts *FontStore) *Services`. A nil `stores` or a nil `Store` means the defaults only.
  - `func (s *Services) For(userID int64) *Service`: cached per user, with `fonts.For(userID)` as the font view. `userID <= 0` gives an uncached service with no store and no fonts (defaults; it refuses changes).
  - `func (s *Services) Forget(userID int64)` and `func (s *Services) Fonts() *FontStore` (the root store, nil when uploads are off).
- Produces (`internal/web`):
  - `Deps.Appearance *appearance.Services`
  - `func (s *server) appearanceFor(ctx context.Context) *appearance.Service`: the request user's. A request without a user (the public pages) gets `auth.OwnerID`'s, the admin's.
  - `func (s *server) viewerAppearance(r *http.Request) *appearance.Service`, for the public routes the guard passes without a user. Without an access store, or in Open mode, it is the owner's. When locked, it is the user of a valid session cookie (`s.session(r)`), else the owner's.
  - `getAppearanceCSS`, the icon handlers and `getManifest` use `viewerAppearance`, and `appearanceLink` and `writeShareSVG` use `appearanceFor`. The unversioned CSS answer also sets `Vary: Cookie`.
  - The four appearance POSTs lose `ownerOnly`. `appearancePage.ReadOnly` and the template note are removed.
- `cmd/allister`: `appearances := appearance.NewServices(func(id int64) appearance.Store { return settingsRoot.For(id) }, appearance.NewFontStore(database, filepath.Join(cfg.DataDir, "fonts")))`. `backupWriter` takes `appearances.For(userID)`.

- [ ] **Step 1: Write the failing tests**

```go
func TestServicesArePerUser(t *testing.T) { // internal/appearance
    // For(1).SetPreset("sand"); For(1).Resolved().Preset == "sand", For(2).Resolved().Preset is the default
    // v2 := For(2) stylesheet version; For(1).SetPreset("light") -> For(2) version still v2 (separate caches)
    // For(1) == For(1) (same pointer); For(0).SetPreset(...) error, For(0) stylesheet is the defaults'
    // Forget(1) -> For(1) is a new *Service that still reads "light"
}
func TestAppearanceIsPerUser(t *testing.T) { // internal/web
    fe, _, c1 := accountsEnv(t); e := fe.env; c2 := inviteUser(t, e, c1, "Second")
    // user 2 POST /settings/appearance/preset preset=sand -> 303; u.1.appearance.* rows unchanged
    // v1, v2 := the ?v= of each user's page link; v1 != v2
    // GET /appearance.css?v=<v2> with c2 -> 200, "immutable", sand's bg colour; with c1 and ?v=<v1> -> user 1's colours
    // GET /appearance.css?v=<v2> with no cookie -> the admin's CSS, Cache-Control no-cache, Vary contains Cookie
    // GET /manifest.webmanifest with c2 -> theme_color == sand's bg
}
func TestLoginPageUsesTheAdminsTheme(t *testing.T) { // internal/web
    // admin sets preset "light"; anonymous GET /login: the link's ?v= == the admin's page version; also on GET /invite/<valid token>
}
```

Drop the four appearance POSTs from `ownerOnlyRoutes` and `/settings/appearance` from the admin-note loop.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/appearance/ ./internal/web/ -count=1`
Expected: FAIL. `NewServices` is undefined, and user 2's preset POST answers 404.

- [ ] **Step 3: Implement.** Do not hold `Services.mu` while a `Service` renders (look up or create under the lock, release it, then call the service).

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: appearance per user; logged-out pages use the admin's theme`.

---

### Task 4: Fonts per user, appearance in every user's backup, deletion clean-up

**Files:**
- Modify: `internal/appearance/fontstore.go` (`SweepFiles`)
- Modify: `internal/web/appearance_fonts.go` (routes, `getFont`), `backup.go` (drop `ownerAppearance`), `server.go` (`Deps.UserDeleted`), `users.go` (`postUserDelete`)
- Modify: `cmd/allister/main.go` (`userDeleted`, `sweepLoop`)
- Test: `internal/appearance/fontstore_test.go`, `internal/web/appearance_fonts_test.go`, `internal/web/user_scope_test.go`, `internal/web/users_test.go`, `cmd/allister/main_test.go`

**Interfaces:**
- Consumes: `Services`, `appearanceFor` (Task 3).
- Produces:
  - `func (s *FontStore) SweepFiles(ctx context.Context) (removed int, err error)`. Under `s.mu`, it removes every regular file in the fonts dir whose name `IsStoredFontName` and that `fileReferenced` (the existing pinned statement) reports unused. It leaves other names and directories alone. A missing dir gives `0, nil`.
  - `Deps.UserDeleted func(ctx context.Context, userID int64, username string)`. `postUserDelete` calls it after `DeleteUser` succeeds, with `context.WithoutCancel`, and not when the delete is refused.
  - `func userDeleted(appearances *appearance.Services, logf func(string, ...any)) func(ctx context.Context, userID int64, username string)` (`cmd/allister`): `appearances.Forget(userID)`, then `appearances.Fonts().SweepFiles(ctx)` (errors logged). Task 6 extends it.
  - `sweepLoop` also calls `fonts.SweepFiles` after the image sweep.
  - Web: the font POSTs lose `ownerOnly`, and `getFont` uses `s.appearanceFor(ctx).Fonts()`. The download and the restore pass `s.appearanceFor(ctx)`, and the restore invalidates it.

- [ ] **Step 1: Write the failing tests**

```go
func TestSweepFilesKeepsReferenced(t *testing.T) { // internal/appearance
    // user 1 and 2 add the same font (one file), user 3 another; delete user 3's row behind the store's back (SQL)
    // SweepFiles -> 1 removed (user 3's file); the shared file stays; a "notes.txt" and a subdir stay
}
func TestFontsArePerUser(t *testing.T) { // internal/web (accountsEnv + inviteUser)
    // user 2 uploads testWoff2 -> 303; fonts rows: one per user, one file on disk
    // user 2's /settings/appearance lists only "Theirs"; GET /fonts/<file> with c2 -> 200
    // user 2 POST /settings/appearance/fonts/<user 1's id>/delete -> 404 page, user 1's row stays
    // user 1 deletes their font -> the file stays (user 2 references it)
}
func TestBackupAppearanceIsTheUsers(t *testing.T) { // replaces TestBackupAppearanceIsTheOwners
    // user 1 preset sand + font "Mine"; user 2 preset light + no font
    // user 2's download: appearance member preset "light", no fonts/ member
    // user 2 merge-restores user 1's backup: u.2.appearance.preset == "sand", user 2 has font "Mine", assertUserOneUnchanged
}
func TestUserDeletedHookRuns(t *testing.T) { // internal/web
    // Deps.UserDeleted records calls; wrong typed confirmation -> no call; correct -> exactly (2, "Second")
}
func TestUserDeletedRemovesTheirFontFiles(t *testing.T) { // cmd/allister
    // user 2's only font file and a file shared with user 1; DeleteUser(2) then userDeleted(...)(ctx, 2, "second")
    // -> user 2's own file gone, the shared one kept; appearances.For(2) is a fresh service
}
```

Delete `TestFontRoutesAreTheOwners`, and drop the font routes from `ownerOnlyRoutes`.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/appearance/ ./internal/web/ ./cmd/allister/ -count=1`
Expected: FAIL. `SweepFiles`, `Deps.UserDeleted` and `userDeleted` are undefined, and user 2's upload answers 404.

- [ ] **Step 3: Implement** the interfaces above.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: uploaded fonts per user; each user's backup carries their own appearance`.

---

### Task 5: `autobackup.Runners`: one runner per user, folders per user

**Files:**
- Create: `internal/autobackup/runners.go`
- Modify: `internal/autobackup/runner.go` (`Deps.Serial`), `local.go` (`WriteLocal` takes `Serial`)
- Test: `internal/autobackup/runners_test.go`

**Interfaces:**
- Produces:
  - `Deps.Serial *sync.Mutex`. When it is set, `WriteLocal` holds it around writing the file (rename included). This is the one-at-a-time write across users.
  - `func UserDir(root, username string, userID int64) (string, error)`. User 1 gets `root`, whatever the username. Any other user gets `filepath.Join(root, username)` after `auth.ValidUsername(username) == nil` and `filepath.IsLocal(username)`; otherwise `ErrNoFolder = errors.New("autobackup: the user has no backup folder")`.
  - `func SetAside(root, username string, userID int64) error`. It renames `root/<username>` to `root/.deleted-<id>-<username>`. A missing folder is nil. User 1 or an invalid username is `ErrNoFolder` (the root is never moved).
  - `type RunnersDeps struct { Dir string; Users func(ctx context.Context) ([]int64, error); Username func(ctx context.Context, userID int64) (string, error); Runner func(userID int64, dir string) Deps }`. `Runner` fills `UserID`, `Settings`, `Write`, `Upload` and `Notify`; `Runners` sets `Dir` and `Serial`.
  - `func NewRunners(d RunnersDeps) *Runners`
  - `func (rs *Runners) For(ctx context.Context, userID int64) (*Runner, error)`: the user's runner, created on first use and started at once when `Run` is live. `userID <= 0` is `ErrNoFolder`.
  - `func (rs *Runners) Run(ctx context.Context)`: starts a runner for every user in `Users` (a failing user is logged and skipped), and returns when ctx ends and every runner's `Run` has returned.
  - `func (rs *Runners) Forget(userID int64)`: cancels that runner's context and removes it. A later `For` makes a new one.
  - `func (rs *Runners) ConfiguredTarget(ctx context.Context, userID int64) (Target, error)` and `func (rs *Runners) SafetyBackup(ctx context.Context, userID int64) (string, error)` (`For(...).WriteLocal(ctx, "-before-replace")`, returning the name).

- [ ] **Step 1: Write the failing tests**

```go
func TestUserDir(t *testing.T) {
    // ("/b","",1) and ("/b","Owner",1) -> "/b"; ("/b","anna",2) -> "/b/anna"
    // ("/b","",2), ("/b","..",2), ("/b",".x",2), ("/b","a/b",2), ("/b","an na",2) -> ErrNoFolder
}
func TestSetAside(t *testing.T) {
    // root/anna with a backup file -> root/.deleted-2-anna holds it, root/anna gone
    // missing folder -> nil; user 1 -> ErrNoFolder and root untouched
}
func TestRunnersStartEveryUser(t *testing.T) {
    // Users [1,2], Username 2 -> "anna"; Run in a goroutine; For(ctx,2) twice -> same *Runner
    // For(ctx,2).BackupNow -> one file in root/anna/, none in root; For(ctx,1).BackupNow -> file in root
    // a user 3 ("carol") created after Run started: For(ctx,3).BackupNow -> root/carol/
}
func TestRunnersWriteOneAtATime(t *testing.T) {
    // Write fakes block on a channel and record max concurrent calls; BackupNow for users 1 and 2 at once -> max 1, both files written
}
func TestForgetStopsTheRunner(t *testing.T) {
    // after Forget(2): that runner's Run has returned (cancel Run's ctx: Run returns without waiting on it); For(ctx,2) is a new *Runner
}
func TestRootRetentionIgnoresUserFolders(t *testing.T) {
    // root holds 3 backups of user 1 plus anna/ and .deleted-3-bob/ with backups; keep 2 -> only root files pruned, subfolders intact
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/autobackup/ -count=1`
Expected: FAIL to compile (`UserDir`, `SetAside`, `NewRunners` are undefined).

- [ ] **Step 3: Implement** in `runners.go`. `Runners` keeps `map[int64]*entry{r *Runner; cancel context.CancelFunc; done chan struct{}}` under a mutex, plus the live context `Run` stored. Uploader construction stays with the caller's `RunnersDeps.Runner`.

- [ ] **Step 4: Run**

Run: `CGO_ENABLED=0 go test ./internal/autobackup/ -count=1 && CGO_ENABLED=0 go vet ./...`
Expected: PASS.

- [ ] **Step 5: Commit** with `feat: automatic backup runners per user, each in its own folder`.

---

### Task 6: Automatic backups and replace restores for every user

**Files:**
- Modify: `internal/web/server.go` (Deps), `backup_auto.go`, `backup.go`, `users.go` (flash), `templates/backup.html` (folder line)
- Modify: `cmd/allister/main.go` (`Runners` wiring, adapter, `userDeleted`)
- Test: `internal/web/backup_auto_test.go`, `internal/web/backup_replace_test.go`, `internal/web/user_scope_test.go`, `cmd/allister/main_test.go`

**Interfaces:**
- Consumes: `Runners`, `UserDir`, `SetAside` (Task 5); `userDeleted` (Task 4).
- Produces (`internal/web`):
  - `type BackupRunners interface { For(ctx context.Context, userID int64) (BackupRunner, error) }`. `BackupRunner` loses `UserID()`.
  - `Deps.Backups BackupRunners`, `Deps.BackupTarget func(ctx context.Context, userID int64) (autobackup.Target, error)`, `Deps.SafetyBackup func(ctx context.Context, userID int64) (string, error)`
  - `autoAvailable(ctx)` is `s.deps.Backups != nil && s.deps.Settings != nil && requestUser(ctx) > 0`. Every handler gets its runner through `s.backupRunner(ctx) (BackupRunner, error)`. `backupsUser` and `replaceUser` are deleted, and `canReplace(ctx)` is `s.deps.SafetyBackup != nil && requestUser(ctx) > 0`.
  - Pending replace: `pendingReplace(userID int64, token string) string` gives `tmp/restore-replace-<uid>-<token>.zip`, and `dropPendingReplaces(userID int64)` removes only that user's. A confirmation opens only the request user's file.
  - `flashStore.put(now time.Time, userID int64, fl flash) string` / `take(now time.Time, userID int64, tok string) (flash, bool)`: another user's token reads as absent.
  - The page shows the user's folder: "Backups are written to the backup folder" for user 1, and "… in its folder `<username>`" for others.
- `cmd/allister`: `backups := autobackup.NewRunners(RunnersDeps{Dir: cfg.BackupDir, Users: libStore.UserIDs, Username: func(ctx, id) { u, err := access.User(ctx, id); return u.Username, err }, Runner: func(uid, dir) autobackup.Deps { … settingsRoot.For(uid), backupWriter(registry, libStore, settingsRoot, uid, coversDir, appearances.For(uid)), autobackup.NewUploader(settingsRoot.For(uid), dir, nil), notifyAs(notify.Backup) bound to uid … }})`. A `backupRunners{rs *autobackup.Runners}` adapter implements `web.BackupRunners`. `userDeleted` also runs `backups.Forget(uid)` and `autobackup.SetAside(cfg.BackupDir, username, uid)` (when `BACKUP_DIR` is set; errors logged). Without `BACKUP_DIR`, `Backups`, `BackupTarget` and `SafetyBackup` stay nil, as today.

- [ ] **Step 1: Write the failing tests**

```go
func TestAutomaticBackupsArePerUser(t *testing.T) { // internal/web; fake runners map[uid]*fakeRunner
    // accountsEnv + inviteUser: user 2's /settings/backup contains "Back up now" and "Second"
    // user 2 POST /settings/backup/schedule (daily 03:00) -> 303; u.2.backup.* written, no u.1.backup.* change; runner 2 reschedules 1, runner 1 0
    // user 2 POST /settings/backup/now -> runner 2 now == 1, runner 1 now == 0
    // user 2 merge restore -> runner 2 reschedules +1 only (replaces TestRestoreReschedulesOnlyTheRunnersUser)
}
func TestReplaceRestoreIsPerUser(t *testing.T) {
    // user 2 uploads mode=replace, confirms: SafetyBackup called once with uid 2; runner 2 Hold+Release, runner 1 untouched; userOneDump unchanged
    // runner 1 holding (Hold returns ErrRunning for 1 only) does not refuse user 2's replace
}
func TestPendingReplaceIsTheUsers(t *testing.T) {
    // user 1 uploads replace -> token T1 (file restore-replace-1-T1.zip); user 2 POST /settings/backup/restore/replace token=T1 -> the "no longer waiting" refusal, file still there
    // user 2 uploads its own replace -> user 1's pending file still there; user 1 confirms T1 -> 200
}
func TestFlashIsTheUsers(t *testing.T) {
    // user 1 POST /settings/backup/now -> redirect ?flash=<tok>; user 2 GET /settings/backup?flash=<tok> shows no notice; user 1 sees it
}
func TestBackupFoldersPerUser(t *testing.T) { // cmd/allister: the real wiring on a temp BACKUP_DIR
    // user 2 "anna" with one entry; For(2).BackupNow -> BACKUP_DIR/anna/allister-backup-*.zip whose library holds only user 2's entry; user 1's file in the root
}
func TestUserDeletedSetsAsideBackups(t *testing.T) { // cmd/allister
    // after a backup of user 2: DeleteUser + userDeleted -> BACKUP_DIR/.deleted-2-anna exists, BACKUP_DIR/anna gone; For(2) is a new runner
}
```

Delete `TestBackupRoutesAreTheRunnersUser`, and drop the backup routes and `POST /settings/backup/restore/replace` from `ownerOnlyRoutes`. The `POST /settings/backup/cleanup` entry stays there until Task 7.

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ ./cmd/allister/ -count=1`
Expected: FAIL to compile (`BackupRunners` is undefined, and `Deps.SafetyBackup` has the old signature).

- [ ] **Step 3: Implement** the interfaces above. Update the existing backup tests' fakes to the new interfaces.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: every user schedules their own automatic backups and replaces their own library`.

---

### Task 7: Image cleanup for the admin; the owner-only gates go

**Files:**
- Modify: `internal/web/cleanup.go`, `server.go` (delete `ownerOnly`, `managesShared`, `ownerSettings`; add `adminSettings`), `settings.go` (drop `ReadOnly`), `backup.go` (cleanup route with `adminOnly`)
- Modify: `cmd/allister/main.go` (rename `settingsStore` to `adminSettings`, comments)
- Test: `internal/web/cleanup_test.go`, `internal/web/user_scope_test.go`

**Interfaces:**
- Produces: `func (s *server) adminSettings() *settings.User` (`s.deps.Settings.For(auth.OwnerID)`; the admin is always user 1) holds the sweep state. `sweepAvailable(ctx)` is `CoversDir != "" && Library != nil && Settings != nil && s.isAdmin(ctx)`. The route becomes `s.adminOnly(s.postBackupCleanup)`. In `TestRootsOnlyInHelpers`, `server.go:ownerSettings` is replaced by `server.go:adminSettings`.

- [ ] **Step 1: Write the failing tests**

```go
func TestImageCleanupIsTheAdmins(t *testing.T) {
    // accountsEnv + inviteUser: user 2's /settings/backup lacks "data-cleanup-status"; POST /settings/backup/cleanup -> 404; no u.*.covers.* row written
    // admin: section present, POST -> 303 and u.1.covers.* written
}
func TestNoOwnerOnlyGateLeft(t *testing.T) {
    // AST walk of internal/web non-test files: no FuncDecl named ownerOnly, managesShared, ownerSettings or ownerAppearance,
    // and no template contains "Your admin manages these settings."
}
```

Move `POST /settings/backup/cleanup` into `adminRoutes`, and delete `ownerOnlyRoutes`. Rework `TestNonAdminSeesNoOwnerForms` into `TestNonAdminFormsAreReachable`: every form target on every GET page of user 2 maps to a pattern outside `adminRoutes`, and a POST to it as user 2 never answers 404 (403/422/303/200 are fine).

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'TestImageCleanupIsTheAdmins|TestNoOwnerOnlyGateLeft|TestNonAdminFormsAreReachable' -count=1`
Expected: FAIL (the helpers still exist).

- [ ] **Step 3: Implement**, and delete the dead helpers and branches.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: the image cleanup is the admin's; no owner-only settings are left`.

---

### Task 8: Notifier: a queue and a delivery goroutine per user

**Files:**
- Modify: `internal/notify/notify.go`
- Test: `internal/notify/notify_test.go`, `internal/notify/user_test.go`

**Interfaces:**
- Keeps: `New`, `Notify(Event)`, `Run(ctx)`, `LastDelivery`, `SendTest`.
- Changes: `queue []queued` becomes `queues map[int64][]queued` plus `active map[int64]bool`. `queueSize` (100) applies per user, and a full queue drops that user's oldest (logged as today). `Run` stores its context, starts a worker for each user with pending events, and returns after ctx ends and every worker has exited. `Notify` starts the user's worker when `Run` is live and none is active. A worker delivers that user's events in order and exits when the queue is empty (it clears `active` under the lock in the same step that sees the empty queue).
- Adds: `func (n *Notifier) Forget(userID int64)`, which drops that user's waiting events. `userDeleted` (Task 4, `cmd/allister`) calls it.

- [ ] **Step 1: Write the failing tests**

```go
func TestSlowTargetDelaysOnlyItsUser(t *testing.T) {
    // user 1's target blocks until released; user 2's target records; Notify(u1), Notify(u2)
    // user 2's event is delivered while user 1's send is still blocked
}
func TestQueueFullDropsOnlyThatUsersOldest(t *testing.T) {
    // before Run: 101 events of user 1, 1 of user 2 -> after Run drains: user 2's delivered; user 1's first event dropped, the other 100 in order
}
func TestEventsOfOneUserStayInOrder(t *testing.T) { /* titles 1..5 of one user arrive in order */ }
func TestDeletedUsersEventsAreNotSent(t *testing.T) { /* queue 3 events of user 2 before Run, Forget(2), Run -> none sent */ }
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/notify/ -count=1`
Expected: FAIL. User 2's event waits behind user 1's blocked send, user 2's event is dropped by the flood, and `Forget` is undefined.

- [ ] **Step 3: Implement**, and wire `notifier.Forget` into `userDeleted`.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `fix: one user's notifications never wait behind or crowd out another's`.

---

### Task 9: Auth follow-ups (EnableAccounts under modeMu, leftover invites, instance tables, ForgiveAt)

**Files:**
- Modify: `internal/auth/accounts.go`, `internal/auth/throttle.go`, `internal/web/access.go`, `internal/web/invite.go`
- Modify: `internal/db/accounts_migration_test.go` (`instanceTables` reasons)
- Test: `internal/auth/accounts_test.go`, `internal/auth/throttle_test.go`, `internal/db/accounts_migration_test.go`

**Interfaces:**
- `EnableAccounts` takes `s.modeMu` for its whole run, like `DisableAccounts`, and cancels every pending invite (`UPDATE invites SET cancelled_at = ? WHERE used_at IS NULL AND cancelled_at IS NULL`) in the same transaction as the username.
- `func (t *Throttle) AttemptAt(addr string) (wait time.Duration, at time.Time)` returns `Attempt`'s result plus the recorded timestamp (zero when it waited). `func (t *Throttle) ForgiveAt(addr string, at time.Time)` removes exactly that timestamp, or does nothing when it has been pruned. `Attempt` stays as a wrapper. `Forgive` is removed once its two web callers use `ForgiveAt`.
- `instanceTables`: re-read each reason against the schema and `PurgeUserTx`. `TestInstanceTablesAreReasoned` pins that each listed table exists in the latest schema and has no `user_id` column.

- [ ] **Step 1: Write the failing tests**

```go
func TestEnableAccountsWaitsForModeMu(t *testing.T) {
    // s.modeMu.Lock(); go EnableAccounts(...) -> done chan; not done after 100ms; Unlock -> done within 2s, mode accounts
}
func TestEnableAccountsCancelsLeftoverInvites(t *testing.T) {
    // insert a pending invite row directly (Open mode); EnableAccounts -> its cancelled_at set; AcceptInvite of it -> the cancelled answer
}
func TestForgiveAtRemovesOwnAttempt(t *testing.T) {
    // clock t0: AttemptAt -> at0; t1: AttemptAt -> at1; ForgiveAt(at0) -> the remaining list is [at1] (the next wait math shows one left)
    // ForgiveAt of a pruned stamp is a no-op
}
func TestInstanceTablesAreReasoned(t *testing.T) { /* as above */ }
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ ./internal/db/ -count=1`
Expected: FAIL. `EnableAccounts` returns while `modeMu` is held, the invite is still pending, and `AttemptAt` is undefined.

- [ ] **Step 3: Implement**, and switch `postLogin` and the invite handlers to `AttemptAt`/`ForgiveAt`.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `fix: enabling accounts waits for other mode switches and cancels leftover invites; login forgives its own attempt`.

---

### Task 10: Isolation through the real flow, docs

**Files:**
- Modify: `internal/web/user_scope_test.go`
- Modify: `docs/usage.md` (per-user settings, backup folders, environment keys as defaults, image cleanup for the admin), `docs/plugins.md` (credentials resolve per request or job user; plugins unchanged), `docs/handoff.md` (a "Multi-user phase 3" section; update "Still the owner's", "Open until phase 3" and the follow-ups), `CHANGELOG.md` (Unreleased), `README.md` only if a line about Accounts needs "own settings" (the 150-line cap)

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: Write the tests**

```go
func TestUserTwoOwnsTheirSettings(t *testing.T) {
    fe, _, c1 := accountsEnv(t); e := fe.env; c2 := inviteUser(t, e, c1, "Second")
    before := userOneDump(t, e.d)
    // as user 2: plugin book off, tvdata key, preset sand, font upload, backup schedule (fake runners), title language, list paging
    // assertUserOneUnchanged(t, e.d, before, "user 2's own settings")
    // user 1: nav has book, /settings/plugins tvdata not configured, page link version unchanged, no font listed
    // user 2: nav lacks book, GET /book 404, settings rows only under u.2.
}
func TestUserTwoWalksEveryRoute(t *testing.T) // existing: must stay green with user 2's POSTs now succeeding
```

`TestUserTwoOwnsTheirSettings` passes on arrival, so this task has no RED step. Mutation-check it instead: temporarily point `setFor` at `auth.OwnerID`, see the test fail, then revert.

- [ ] **Step 2: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./... && test -z "$(gofmt -l .)" && go test ./internal/guard/ ./internal/web/ -run 'Docs|Readme|Guard|Scope' -count=1`
Expected: PASS (README cap, media-word guard and scope guard included).

- [ ] **Step 3: Write the docs** listed above.

- [ ] **Step 4: Run** the full suite again.

- [ ] **Step 5: Commit** with `test: user 2 owns every setting through the real flow; docs for per-user settings and backups`.
