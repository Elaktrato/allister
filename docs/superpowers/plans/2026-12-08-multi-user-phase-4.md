# Multi-user, phase 4 (profiles) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every user has a profile: an overview at `/u/{username}` (per enabled media type: counts per status and up to 12 covers of what they are currently on) with read-only list views. Two switches on the user's own Settings > Profile, both off by default: **Visible to accounts on this Allister** (logged-in users of Accounts mode may open `/u/{username}`) and **Visible to anyone with the link** (`/p/{token}` works without an account; "New link" replaces the token). A profile shows only title, cover, status, progress, score, and start and finish dates. It never shows notes, reviews, the owner's tags, custom lists, series, people or settings, and nothing on it can change anything.

**Architecture:** The switches and the link live on the `users` row (migration 00034): `profile_accounts`, and for the link the SHA-256 hash (lookup) plus the plain token (shown on the owner's Settings > Profile only, like the calendar token). `internal/auth` resolves a profile by username or by link token. `internal/web` gets one new sanctioned entry to another user's data: `profileOf` builds a `profileSubject` holding the owner's library view behind a **read-only interface** (counts, rows, cover check), the owner's display settings behind a read-only interface, and the owner's enabled manifests. It is added, as a deliberate change, to the two AST allow-lists (`TestRootsOnlyInHelpers`, `TestRegistryOnlyInPluginsFor`). Rows are projected by an allow-list (`profileRow`) into the existing `rowView` with every URL empty. The list templates render each edit control only when its URL is set, so the owner's own lists are byte-for-byte unchanged and a profile row has no control to render. `/u/` pages use the normal layout with the viewer's sidebar; `/p/` pages use a standalone public layout (no sidebar), are public routes in the guard, and serve covers only through `/p/{token}/covers/{name}` after checking that a row the profile shows references that file. No POST route exists under `/u/` or `/p/`.

**Tech Stack:** Go (pure-Go SQLite `modernc.org/sqlite`), goose migrations, html/template (no htmx on profile pages), Tailwind theme tokens. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-02-multi-user-design.md`. Read all of it, including "Builder-check answers" ("Profile display"). Also read `AGENTS.md`, `docs/handoff.md` ("Multi-user phases 0 and 1", "phase 2", "phase 3" and their follow-ups) and the conventions of `docs/superpowers/plans/2026-12-07-multi-user-phase-3.md`.

## Global Constraints

- "**Profile** per user at `/u/{username}`: a small overview of their lists — per enabled media type a block with counts per status and a row of covers of what they are currently on, each linking to a read-only view of that list (filters and sorting work, nothing can be changed; no notes, no settings, no private data). Two switches on the user's own Settings > Profile, both off by default (owner chose C): 1. **Visible to accounts on this Allister** — logged-in users can open `/u/{username}`. 2. **Visible to anyone with the link** — `/p/{token}` works without an account; "New link" replaces the token. With both off the profile is visible only to its owner."
- "**Profile display:** data from the profile owner, display preferences (time zone, title language) from the viewer when logged in, otherwise the owner's; the owner's adult-content hiding always applies. 'Currently on' = entries whose display run status is the kind's active status. The profile link token is shown on the Profile settings page while valid (stored like the calendar token). **Visible fields (owner approved):** title, cover, status, progress, score, start and finish dates; hidden: notes, the owner's tags, custom lists and settings (tag and list filters are not offered on profile views)."
- "The profile's 'currently on' row shows up to 12 covers of entries whose display run is active, newest activity first."
- "Read-only list views reuse the list templates with every edit control removed server-side (not just hidden), and every POST under `/u/` and `/p/` refused."
- "`/covers/*` is served to any logged-in user and, for `/p/{token}` viewers, only the files referenced by that profile's visible rows (names are unguessable hashes)."
- "`users` gains … `profile_accounts`, `profile_link_token` (hash)". Never edit an applied migration; the next number is **00034** (00008 stays unused).
- Anti-goal: "A profile link that leaks more than the overview and read-only lists." Anti-goal: "One user seeing, changing or exporting another user's data through any page, htmx fragment, export, backup, image, job, notification, calendar feed or search result." Anti-goal: "Any change for Open or Password mode users beyond what project 1 already does".
- Scope guard stays strict: the owner's rows are read only through `library.Store.For(ownerID)` (`user_id = ?` bound); this plan adds **no** `crossUserSQL` entry. `user_id 0` owns nothing.
- "No media words in core; no inline scripts/styles; colour tokens only; no new dependencies." Templates use only classes from `internal/appearance/tailwind-map.json`; accent backgrounds carry `bg-indigo-600 hover:bg-indigo-500`.
- AGENTS.md: failing test first with the real RED run; full suite, `vet` and `gofmt` before every commit; commit prefixes `feat:`/`fix:`/`test:`/`docs:`; agents never push. Commands: `CGO_ENABLED=0 go test ./... -count=1`, `CGO_ENABLED=0 go vet ./...`, `gofmt -l .` (empty). `scripts/go.sh` is the equivalent. README stays at most 150 lines (it is at 150 now).

## Review Focus

1. **A hidden field reaches a profile page.** Notes, reviews, the owner's tags, custom lists, series, people, plugin fields, the unmatched/partial-sync flags, item links, settings and the owner's other plugins must never be rendered, on the overview, on any list page (cards and table, every status tab, every page), on `/u/` and on `/p/`. Tests: `TestProfileRowIsAnAllowList` (Task 2, reflection over `rowView`), `TestProfileOverviewShowsOnlyVisibleFields` (Task 3), `TestProfileListShowsOnlyVisibleFields` (Task 4), `TestProfileHidesFieldsThroughTheRealFlow` (Task 7).
2. **Something on a profile can write.** An edit, remove, +1, note, bulk, list-picker or dialog control rendered on a profile; a POST, PUT or htmx write under `/u/` or `/p/` that is accepted; a mounted non-GET pattern under those prefixes. Tests: `TestRowControlsFollowTheirURLs`, `TestOwnerListKeepsItsControls` (Task 2), `TestProfileRoutesAreGetOnly` (Task 3), `TestProfilePagesHaveNoControls` (Task 4), `TestProfileWritesAreRefused` (Task 7).
3. **Access that outlives its switch or token.** Switching a switch off, "New link", the reset variable, deleting the user and leaving Accounts mode must take effect on the next request; the token is stored hashed for lookup and compared in constant time; a wrong, empty, overlong or old token is a 404 that says nothing more. Tests: `TestProfileLinkLifecycle`, `TestProfileByLinkIsConstantTimeAndHashed`, `TestResetClearsProfileLinks` (Task 1), `TestProfileAccessByMode` (Task 3), `TestProfileSwitchesRevokeAtOnce` (Task 6).
4. **`/p/` covers serve a file the profile does not show.** Only a cover file referenced by a row the profile lists (owner's enabled plugins, owner's adult hiding, any status) is served; another user's cover, a series cover, a person image, a banner, an adult-hidden item's cover, a disabled plugin's cover and any name after the link is off answer 404. Tests: `TestCoverShown` (Task 5, library), `TestProfileCoversOnlyForVisibleRows` (Task 5, web).
5. **A profile reads beyond its owner's allowed rows, or mixes in the viewer's.** The owner's library is reached only through `profileOf` (read-only interface), profile code never calls `libFor`/`pluginsFor`, the viewer's own data never appears on someone else's profile, `/u/` follows the mode rules, adult hiding applies, and there are no item, series or person pages under `/u/` or `/p/`. Tests: `TestProfileOnlyReadsThroughProfileOf`, `TestProfileLibraryIsReadOnly`, `TestProfileAccessByMode`, `TestProfileHidesAdultItems` (Task 3), `TestProfileIsTheOwnersNotTheViewers` (Task 7).

## Decisions this plan makes where the spec is silent (controller: please check)

- **Storage of the link token: hash for lookup, plain for display.** The spec says both "`profile_link_token` (hash)" and "shown on the Profile settings page while valid (stored like the calendar token)". This plan does both on the same row: `profile_link_hash` (SHA-256 hex, unique partial index) is what a request is looked up by, so the lookup never compares the secret itself and takes the same time whichever row matches; the stored plain value is then compared with `subtle.ConstantTimeCompare` as a second check, and it is shown on the owner's Settings > Profile. One `UPDATE` always writes or clears both. Holding the plain value costs nothing extra: whoever reads the database already has the profile's data and more (the calendar token's reasoning). Alternative for the owner: hash only, with the link shown once after "New link" (like invite links).
- **The link switch and the token are one state.** Switching the link on makes a new token, switching it off deletes the token, "New link" replaces it. So an old shared link never comes back after off and on again. There is no separate boolean.
- **`/u/{username}` answers only in Accounts mode**, to the owner (always, as a preview) and to any logged-in user while the owner's accounts switch is on. Everyone else, an unknown username, a deleted user and every request in Open and Password mode get the same 404. The admin has no override. Usernames match case-insensitively (the `NOCASE` index); links use the stored spelling.
- **`/p/{token}` works in every mode while the owner's link is on.** It is a capability URL and the owner's choice, like the calendar feed. In Open and Password mode only user 1 can have a link (other users cannot exist outside Accounts mode except after `ALLISTER_RESET_ACCESS`, which clears every link, and they cannot log in to make a new one).
- **Outside Accounts mode, Settings > Profile shows only the link switch;** the stored accounts switch is kept but has no effect there. The owner's preview is `/u/{own username}` in Accounts mode and the link itself otherwise.
- **`ALLISTER_RESET_ACCESS` clears every profile link** (with the sessions and calendar links), never the accounts switch, which is harmless outside Accounts mode.
- **No item, series, person, stats, review, calendar or search pages under `/u/` or `/p/`.** Only the overview and one read-only list page per (plugin, kind). Rows and covers link nowhere; the only links are the kind tabs, status tabs, sort heads, view switch, pager and the overview's status counts.
- **Fixed profile columns:** Status, Progress, Score, Started, Finished (table view; cards show cover, title, progress, score and the status corner as today). The owner's column choice is not used, because their plugin fields (year, format, author, genres, …) are not in the approved visible fields. The Updated day is not shown.
- **Filters and sorting on profile lists are limited to visible fields:** status tab, title search (`q`), progress state, score (min, max, unrated, zero), sort by title, score, progress or recent activity (the default, newest first, as on the owner's lists), the view (`cards` default, `table`) and the page. Every other parameter (plugin fields, genres, source tags, own tags `ut`, lists, unmatched, partial, length, `tab=series`) is ignored and named in the usual "Ignored … parameters" notice. No Series tab and no series badges.
- **No htmx on profile pages:** plain GET links and one plain GET filter form; the pager is used (no infinite scroll), 100 rows per page. This removes every `hx-` attribute from profile content, which a test pins.
- **Display preferences:** on `/u/` the viewer's title language (they are logged in), on `/p/` always the owner's (the guard does not read cookies on public routes, so a `/p/` answer never depends on who else is logged in in that browser). **Time zone is unused:** profile pages show only calendar days (start, finish), which do not shift with a zone.
- **Adult hiding:** the owner's hiding always applies; on `/u/` the viewer's own hiding applies too (whichever hides). The `/p/` cover check uses the owner's.
- **Blocks follow the owner's enabled plugins** (owner's `Registry.For`), one block per kind with at least one visible entry, in manifest order; a profile with none says "Nothing to show yet."
- **`/p/` answers** carry `Cache-Control: no-store`, `Referrer-Policy: no-referrer` and `X-Robots-Tag: noindex, nofollow`, and the public layout has `<meta name="referrer" content="no-referrer">` (remote cover URLs must not receive the token). An unknown or switched-off token gets a small standalone 404 page. Errors are logged without the path (it holds the token), like the invite page. No throttle (256-bit tokens); documented.
- **Public layout and theme:** `/p/` pages render in a standalone layout without the sidebar, with the stylesheet the guard already serves publicly (`/appearance.css`: the session's user, else the admin's), like the login and invite pages. `/u/` pages use the normal layout with the viewer's sidebar and theme.
- **Reserved plugin ids `u` and `p`** (first URL segments of core routes; `TestCoreRoutesAreReservedPluginIDs` demands it).
- **Settings > Profile tab** shows whenever there is an access store (every mode), like Security.

---

### Task 1: Profile switches and link token in the users table

**Files:**
- Create: `internal/db/migrations/00034_profiles.sql`
- Create: `internal/auth/profile.go`
- Modify: `internal/auth/store.go` (`Reset` clears links; doc comment)
- Test: `internal/auth/profile_test.go`, `internal/db/profiles_migration_test.go`; update the version pins in `internal/db/user_ids_migration_test.go` (`latestVersion != 33`) and the `users` column list in `internal/db/user_scope_migration_test.go` / `accounts_migration_test.go` dumps where they name the users columns

**Interfaces:**
- Migration 00034 (Up): `ALTER TABLE users ADD COLUMN profile_accounts INTEGER NOT NULL DEFAULT 0 CHECK (profile_accounts IN (0, 1))`; `ADD COLUMN profile_link_hash TEXT`; `ADD COLUMN profile_link_token TEXT`; `CREATE UNIQUE INDEX users_profile_link ON users(profile_link_hash) WHERE profile_link_hash IS NOT NULL`. Down drops the index and the three columns. A header comment says why both link columns exist and that the users table is not part of backups. No cross-column CHECK (SQLite's `ADD COLUMN` cannot add a table constraint); the pairing is kept by the store and tested.
- Produces (`internal/auth`):
  - `type Profile struct { UserID int64; Username string; Accounts bool; Link string }` (`Link` is the plain token, "" while the link is off).
  - `func (s *Store) Profile(ctx context.Context, userID int64) (Profile, error)`: `ErrNoUser` for `userID <= 0` or a missing row.
  - `func (s *Store) ProfileByUsername(ctx context.Context, name string) (Profile, error)`: case-insensitive; an invalid name (`ValidUsername`) is `ErrNoUser` without a query; a user without a username never matches.
  - `func (s *Store) ProfileByLink(ctx context.Context, plain string) (Profile, bool)`: false for "" or a length other than the token length (43) without a query; looks up `WHERE profile_link_hash = ?` with `HashToken(plain)`, then `subtle.ConstantTimeCompare` of the stored plain with `plain`; a read error is false (logged by the caller, not here).
  - `func (s *Store) SetProfileAccounts(ctx context.Context, userID int64, on bool) error`: `ErrNoUser` when no row changed.
  - `func (s *Store) NewProfileLink(ctx context.Context, userID int64) (string, error)`: `NewToken()`, one `UPDATE users SET profile_link_hash = ?, profile_link_token = ? WHERE id = ?`; `ErrNoUser` when no row changed. Used for switching on and for "New link".
  - `func (s *Store) DisableProfileLink(ctx context.Context, userID int64) error`: sets both to NULL.
  - `Reset` additionally runs `UPDATE users SET profile_link_hash = NULL, profile_link_token = NULL` inside its transaction.

- [ ] **Step 1: Write the failing tests**

```go
// internal/db/profiles_migration_test.go
func TestProfilesMigration(t *testing.T) {
    // seededAt28 -> openAt(33) with users 1 ('Owner') and 5; dump; Open (latest == 34)
    // every existing row: profile_accounts 0, link columns NULL; nothing else changed (compareDumps minus the new columns)
    // profile_accounts = 2 refused (CHECK); two rows with the same profile_link_hash refused; two NULL hashes fine
    // Down: the columns and the index are gone; Up again works
}
// internal/auth/profile_test.go
func TestProfileDefaultsOff(t *testing.T) {
    // a new user (CreateUser) and user 1: Accounts false, Link ""
}
func TestProfileLinkLifecycle(t *testing.T) {
    // tok1 := NewProfileLink(2): ProfileByLink(tok1) -> user 2, ok; Profile(2).Link == tok1
    // stored row: profile_link_hash == HashToken(tok1) and profile_link_token == tok1
    // tok2 := NewProfileLink(2): tok1 -> not ok, tok2 -> ok
    // DisableProfileLink(2): tok2 -> not ok; both columns NULL
    // NewProfileLink(2) again: a third token, tok1 and tok2 still not ok
    // DeleteUser(2): the last token -> not ok
}
func TestProfileByLinkIsConstantTimeAndHashed(t *testing.T) {
    // ProfileByLink("") and of a 42- and 44-character string: false (no query: a closed db still answers false without panicking)
    // a token differing only in its last character: false
    // a row whose hash matches but whose plain differs (planted directly): false (the second, constant-time check)
    // the source of ProfileByLink uses subtle.ConstantTimeCompare (read profile.go, as TestCheckCalendarToken does for its function if it does; else assert by AST)
}
func TestProfileByUsername(t *testing.T) {
    // "owner", "OWNER" -> user 1 (stored spelling "Owner" in Username); "nobody" -> ErrNoUser; "../x", "" -> ErrNoUser
    // user 1 without a username (Open mode) never matches ""
}
func TestSetProfileAccounts(t *testing.T) {
    // on -> Profile(2).Accounts true; off -> false; userID 0 and 99 -> ErrNoUser
}
func TestResetClearsProfileLinks(t *testing.T) {
    // users 1 and 2 with links and accounts on; Reset: both links gone (ProfileByLink false), Accounts unchanged
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/auth/ ./internal/db/ -count=1`
Expected: FAIL (compile: `Profile`, `ProfileByLink`, … undefined; the migration test sees version 33).

- [ ] **Step 3: Implement** the migration and the store functions above; bump the version pins in the existing db tests.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: profile switches and link tokens on the users table (migration 00034)`.

---

### Task 2: Read-only rows: controls follow their URLs, the profile row allow-list

**Files:**
- Create: `internal/web/templates/list_shared.html` (moved, unchanged: `view_toggle`, `list_tabs`, `status_tab`, `list_pager`, `cell_hide`)
- Modify: `internal/web/templates/list.html` (the moved defines removed), `list_row.html`, `list_cards.html`, `internal/web/server.go` (`pagePartials`: `list_shared.html` for `list` and the profile pages; `home` and `list_page` if they need `cell_hide`)
- Create: `internal/web/profile_rows.go`
- Modify: `internal/web/list.go` (`rowView` gains `Started, Finished string`), `internal/plugin/validate.go` (`reservedIDs` gains `"u"`, `"p"`)
- Test: `internal/web/profile_rows_test.go`, `internal/web/list_test.go` (or the file holding the list rendering tests), `internal/plugin/validate_test.go`

**Interfaces:**
- Templates: in `list_row` and `list_card`, the title is `<a href>` only `{{if .Href}}`, else a `<span>` with the same text classes; the series badge is a link only with `SeriesHref`, else omitted when `Series` is ""; the +1 form needs `CanIncrement` **and** `IncrementURL`; the edit link only `{{with .EditURL}}`; the remove form only `{{with .RemoveURL}}`; the actions cell stays (empty) so the table keeps its columns. New core cells in `list_row`: `started` and `finished` (`<time datetime>` of `$.Started`/`$.Finished`, "–" when empty).
- Produces (`internal/web`):
  - `const profileColStarted, profileColFinished = "started", "finished"` and `func profileColumns() []listColumn` (Status, Progress, Score, Started, Finished; fixed, no phone hiding beyond what the core columns already use).
  - `func profileRow(m plugin.Manifest, row library.Row, cover func(path string) string) rowView`: sets only `Title` ("(untitled)" for ""), `Cover` (`cover(row.Item.CoverPath)`), `Status`, `StatusKey`, `Cells` (from `profileColumns`), `Progress`, `ShowLabels`, `BarPct`, `Score`, `ScoreAttr`, `Rated`, `Started`, `Finished` (calendar days `2006-01-02`), `RepeatMarker`, `Repeats`, `RepeatsTitle`. It shares the progress and score helpers with `rowView` (extract the progress/score part of `rowView` into `rowProgress(k, row) (cells []progressCell, barPct int)` so both call it; `rowView`'s output is unchanged).

- [ ] **Step 1: Write the failing tests**

```go
// internal/web/profile_rows_test.go
func TestProfileRowIsAnAllowList(t *testing.T) {
    // a library.Row with EVERYTHING set: notes, review, user tags, past runs, flags (unmatched, partial), fields with a marker,
    // external ids, genres, tags, cover, entry dates, rating 0, progress, run 2, repeats 3
    // v := profileRow(m, row, covers.Src)
    // reflect over rowView: every field NOT in the allow-list (Title, Cover, Status, StatusKey, Cells, Progress, ShowLabels, BarPct,
    // Score, ScoreAttr, Rated, Started, Finished, RepeatMarker, Repeats, RepeatsTitle) is its zero value
    // (so a field added to rowView later is hidden on profiles until someone allows it here)
    // Cells: exactly the five profile columns; no cell text contains the field marker or a user tag
}
func TestRowControlsFollowTheirURLs(t *testing.T) {
    // render list_row and list_card of profileRow(...) (CanIncrement forced true to prove the URL gate):
    // no "<form", "hx-", "href=\"/" (no link at all), "data-bulk", "edit", "delete" icons
}
// internal/web/list_test.go
func TestOwnerListKeepsItsControls(t *testing.T) {
    // GET /book?view=table and ?view=cards for the owner: the title link, +1 form, edit link, remove form, series badge link and bulk
    // checkbox are still there; and the response body equals the body rendered before the change (golden captured in the test
    // from a fixed fixture: compare against strings that pin each control's exact attributes)
}
// internal/plugin/validate_test.go
func TestProfilePrefixesAreReserved(t *testing.T) { /* a manifest with id "u" or "p" is refused */ }
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ ./internal/plugin/ -run 'ProfileRow|RowControls|OwnerList|ProfilePrefixes' -count=1`
Expected: FAIL (compile: `profileRow` undefined; then the edit link renders with an empty href).

- [ ] **Step 3: Implement** the template changes, the shared partial file, `profileRow`, `profileColumns` and the reserved ids. Keep every owner page's output unchanged (the existing list, home and custom-list tests must stay green without edits).

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt` (the themed-colours template test included).

- [ ] **Step 5: Commit** with `feat: list rows render each control only with its URL; the profile row allow-list`.

---

### Task 3: The profile subject, access rules and the overview page

**Files:**
- Create: `internal/web/profile.go` (routes, `profileOf`, subject resolution, access rules, headers, the public renderer)
- Create: `internal/web/profile_overview.go`
- Create: `internal/web/templates/profile.html`, `profile_parts.html` (`profile_overview`, `profile_banner`), `profile_public.html` (standalone layout: `<!doctype html>`, charset, viewport, `<meta name="referrer" content="no-referrer">`, `{{appearanceMarker}}`, `/static/app.css`, no scripts needed, a header with the username, `{{template "content" .}}`)
- Modify: `internal/web/server.go` (`pageNames` gains `profile`, `profile_list` (Task 4); a second page set for the public layout; `newServer` calls `s.mountProfiles(mux)`), `internal/web/access.go` (`publicPatterns` gains `GET /p/{token}`, `GET /p/{token}/{plugin}`, `GET /p/{token}/covers/{name}` and the comment)
- Modify: `internal/web/user_scope_test.go` (`TestRootsOnlyInHelpers` and `TestRegistryOnlyInPluginsFor` allow `profile.go:profileOf`; `routeTarget` maps `{username}` to user 1's username, `{token}` stays `"x"`), `internal/web/access_test.go` (`isPublicPattern`, `TestPublicPatternsPinned`)
- Test: `internal/web/profile_test.go`

**Interfaces:**
- Produces (`internal/web`):
  - `type profileLibrary interface { Counts(ctx context.Context, q library.Query) (map[library.Status]int, error); List(ctx context.Context, q library.Query, lang string) (library.Page, error); Rows(ctx context.Context, q library.Query, lang string, limit, offset int) ([]library.Row, error); CoverShown(ctx context.Context, q library.Query, name string) (bool, error) }` (`CoverShown` comes in Task 5; add it to the interface there).
  - `type profilePrefs interface { TitleLang(ctx context.Context, id string) string; HideAdult(ctx context.Context, id string) bool }`
  - `type profileSubject struct { owner auth.Profile; lib profileLibrary; prefs profilePrefs; plugins []plugin.Manifest; viewer int64; base string; own bool; public bool }`, where `base` is `"/u/" + owner.Username` or `"/p/" + token`.
  - `func (s *server) profileOf(ctx context.Context, owner auth.Profile, viewer int64, base string) *profileSubject`: the ONLY place that calls `s.deps.Library.For(owner.UserID)`, `s.deps.Settings.For(owner.UserID)` and `s.deps.Registry.For(owner.UserID)`; the owner's enabled manifests in registry order.
  - `func (sub *profileSubject) titleLang(ctx context.Context, s *server, m plugin.Manifest) string` (viewer's via `s.titleLang(ctx, m)` when `viewer > 0`, else the owner's, else `defaultTitleLang(m)`), `func (sub *profileSubject) hiddenField(ctx context.Context, s *server, m plugin.Manifest, k plugin.KindDef) string` (the AdultField when the owner hides, or the viewer hides on `/u/`), `func (sub *profileSubject) cover(path string) string` (`/u/`: `covers.Src`; `/p/`: remote URLs as they are, a stored name `base + "/covers/" + url.PathEscape(name)`), `func (sub *profileSubject) query(ctx, s, m, k) library.Query` (plugin, kind, hidden field; nothing else).
  - `func (s *server) userProfile(w http.ResponseWriter, r *http.Request) (*profileSubject, bool)`: 404 (the normal error page) unless Accounts mode and `ProfileByUsername` succeeds and (viewer is the owner, or `Accounts` is on). `viewer = requestUser(ctx)`.
  - `func (s *server) linkProfile(w http.ResponseWriter, r *http.Request) (*profileSubject, bool)`: sets the `/p/` headers first, then `ProfileByLink`; otherwise `profileGone(w, r)` (a standalone 404 page, "This profile link is not valid.").
  - `func profileFailed(w http.ResponseWriter, err error)`: logs without the path; every `/p/` handler uses it instead of `internalError`.
  - Routes (all GET): `GET /u/{username}`, `GET /p/{token}` (Task 4 adds `GET /u/{username}/{plugin}`, `GET /p/{token}/{plugin}`; Task 5 `GET /p/{token}/covers/{name}`).
  - `type profileOverview struct { Username, Base string; Own, Public bool; Accounts, Link bool /* for the preview banner */; Blocks []profileBlock }`, `type profileBlock struct { Icon, Label, ListURL string; Total int; Counts []tabView; Current []profileCover }`, `type profileCover struct { Title, Cover string }`.
  - `func (s *server) buildProfileOverview(ctx context.Context, sub *profileSubject) (profileOverview, error)`: per manifest, per kind: `Counts(query)`; skipped when the total is 0; `Counts` lists the five statuses in `listTabOrder` with `statusLabel(k, st)` and links to the profile list with that status; `Current` = `Rows(query with Status Active, lang, 12, 0)` (default sort: newest activity first), projected to title and cover only.
- Page rendering: `/u/` through `s.render(w, r, "profile", v)` (viewer's sidebar); `/p/` through `s.renderPublic(w, r, "profile", v)` (the public page set, `appearanceMarker` replaced like `renderInvite`).

- [ ] **Step 1: Write the failing tests**

```go
// internal/web/profile_test.go
func TestProfileAccessByMode(t *testing.T) {
    // Accounts mode (accountsEnv + inviteUser "Second"):
    //   owner GET /u/Owner 200 (switches off: preview banner); user 2 GET /u/Owner 404; anonymous -> login redirect (guard)
    //   owner switches accounts on (auth store): user 2 200; /u/owner (case) 200; /u/Nobody 404 (same body as the off answer)
    //   admin on user 2's profile with user 2's switch off: 404 (no override)
    // Open mode and Password mode (newFixtureEnv, lock): GET /u/<anything> 404 even for user 1
    // link: GET /p/<tok> 200 anonymous in Open, Password and Accounts mode while on; /p/x, /p/<old>, /p/"" -> 404 standalone page
    // every /p/ answer: Cache-Control no-store, Referrer-Policy no-referrer, X-Robots-Tag noindex; no Set-Cookie
}
func TestProfileRoutesAreGetOnly(t *testing.T) {
    // every e.srv.mux.patterns entry with a "/u/" or "/p/" path is "GET ..."; publicPatterns holds exactly the three /p/ GETs
}
func TestProfileOverviewShowsOnlyVisibleFields(t *testing.T) {
    // seed user 1 (accountsEnv): visible titles "U1Visible ..." plus marks "u1private" in a note, a review, an own tag, a custom
    // list, a series, a goal, a person, a plugin text field and an import filename; a book (completed, rating, dates) and a tv show (active)
    // owner's link on; GET /p/<tok> and (user 2, accounts on) GET /u/Owner:
    //   contains "U1Visible Show" (currently on) and the status counts; never "u1private" (case-insensitive);
    //   no href to "/book/", "/tv/", "/list/", "/lists/", "/series/", "/people/"; no "hx-" inside <main>
}
func TestProfileCurrentlyOn(t *testing.T) {
    // 14 active entries of one kind with increasing updated_at, 2 paused: 12 covers, newest first, none paused
}
func TestProfileHidesAdultItems(t *testing.T) {
    // accountsEnv(t, flaggedTV): an adult show "U1Adult Show"; owner hides adult for tv: absent from overview counts and covers
    // owner does not hide, user 2 (viewer) hides: absent on /u/ for user 2, present on /p/ (owner's prefs)
}
func TestProfileOnlyReadsThroughProfileOf(t *testing.T) {
    // AST over profile*.go: no call to libFor, pluginsFor or appearanceFor; setFor only inside titleLang/hiddenField's viewer branch
}
func TestProfileLibraryIsReadOnly(t *testing.T) {
    // reflect.TypeOf((*profileLibrary)(nil)).Elem() has exactly the methods Counts, List, Rows (CoverShown after Task 5)
    // and (*profilePrefs) exactly TitleLang, HideAdult: adding a method is a deliberate change to this test
}
func TestProfileOverviewOfAnEmptyLibrary(t *testing.T) { /* user 2's /p/: "Nothing to show yet.", 200 */ }
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'Profile|PublicPatterns|RootsOnly|RegistryOnly' -count=1`
Expected: FAIL (compile: `profileLibrary` undefined; then 404s for the new routes).

- [ ] **Step 3: Implement** the interfaces above. The overview template has no forms and no `hx-` attributes; covers are `<img alt="">` with the title as visible text below; the preview banner (owner only) states which switches are on and links to `/settings/profile`.

- [ ] **Step 4: Run** the full suite (the route walks now include `/u/{username}` aimed at user 1 with the switch off: 404, and `/p/x`: 404), `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: profile overview at /u/{username} and /p/{token}`.

---

### Task 4: Read-only list pages

**Files:**
- Create: `internal/web/profile_list.go`
- Create: `internal/web/templates/profile_list.html` (and `profile_th`, `profile_filter`, `profile_rows` defines in `profile_parts.html`)
- Modify: `internal/web/profile.go` (mount `GET /u/{username}/{plugin}`, `GET /p/{token}/{plugin}`), `internal/web/server.go` (`pagePartials["profile_list"]`: `list_row.html`, `list_cards.html`, `list_shared.html`, `profile_parts.html`)
- Test: `internal/web/profile_list_test.go`

**Interfaces:**
- Produces (`internal/web`):
  - `func parseProfileQuery(m plugin.Manifest, q url.Values) listQuery`: `parseListQuery` with `View` defaulting to `"cards"`, then `profileFilters` keeps only `Q`, `Progress`, `RatingMin`, `RatingMax`, `Unrated`, `Zero`, `Sort` in {"", title, rating, progress, updated} and `Dir`; every dropped part's parameter key, `tab` and the length keys go to `Rejected` (sorted, as the list does). `Tab` is always "".
  - `func profileListURL(sub *profileSubject, m plugin.Manifest, kind, status, view string, page int, f listFilters) string` = `sub.base + filteredListURL(m, kind, status, view, page, f)` (the filters are already the profile's).
  - `type profileListView struct { listView; Username, Base string; Own, Public bool }` (the embedded `listView` feeds the shared partials; its edit-related fields stay zero).
  - `func (s *server) buildProfileList(ctx context.Context, sub *profileSubject, m plugin.Manifest, lq listQuery) (profileListView, error)`: the plugin must be one of `sub.plugins` (else 404 by the caller); `q := sub.query(...)` plus status, filters and page (`listPageSize`); `Counts`, `List(q, sub.titleLang)`; rows via `profileRow(m, row, sub.cover)`; head: Title, Score and Progress sortable (plain links via `profileListURL`), Status, Started and Finished plain; status tabs and kind tabs (no Series tab) with profile URLs; pager; the view switch; the notice. It never calls `Terms`, `UserTagTerms`, `HasUserTags`, `HasSeries`, `bulkBar`, `markSeries`, `exportLinks`, `duplicateCount` or `attentionCount`.
- Template: `profile_list.html` content = heading ("<Username> · <Kind plural>", a link back to the overview), kind tabs, `list_tabs`, `profile_filter` (a `<form method="get">` with `q`, progress state, score min/max, unrated, sort, direction, hidden `kind`/`status`/`view`; a submit button with `bg-indigo-600 hover:bg-indigo-500`; a Clear link), then the rows: cards via `list_cards`, table via a `<table>` with `profile_th` head cells and `list_row`; `list_pager`; empty states "Nothing here." / "No entries match these filters." No `hx-` attribute anywhere.

- [ ] **Step 1: Write the failing tests**

```go
// internal/web/profile_list_test.go
func TestProfileListShowsOnlyVisibleFields(t *testing.T) {
    // the Task 3 seed; for base in {/p/<tok>, /u/Owner as user 2}; for each plugin, kind, status in {"", all five}, view in {cards, table}, page 1:
    //   200; never "u1private"; titles of that status present; table shows the started/finished day of the book ("2026-01-01") and score "8"
}
func TestProfilePagesHaveNoControls(t *testing.T) {
    // the same pages and the overview: inside <main> no "hx-", no method="post", no `type="checkbox" name="ids"`, no "dialog-slot",
    // no href starting "/list/", "/lists/", "/series/", "/people/", "/book/", "/tv/", "/settings/" (except the owner's banner link on /u/ for the owner)
    // the only <form> inside <main> is the GET filter form
}
func TestProfileListFilters(t *testing.T) {
    // q=Visible narrows; progress=finished; rating_min=8; sort=title&dir=asc orders; status=completed tab current
    // genre=x, ut=u1private-tag, list=1, unmatched=1, tab=series, f.<field>=x, len=1: rows unchanged, each key named in the notice,
    // and none of them appears in any link on the page
    // a plugin the owner switched off: 404; an unknown plugin: 404; kind=unknown: first kind + notice
}
func TestProfileListLinksStayOnTheProfile(t *testing.T) {
    // every href in <main> on /p/<tok>/book starts with "/p/<tok>" or is a remote cover; on /u/Owner/book with "/u/Owner" (or "/settings/profile" for the owner's banner)
}
func TestProfileListPaging(t *testing.T) {
    // 105 entries: page 1 has 100 rows and Next (profile URL), page 2 has 5 and Previous; page=999 clamps to 2
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'ProfileList|ProfilePages' -count=1`
Expected: FAIL (404 for the list routes).

- [ ] **Step 3: Implement** the interfaces above.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: read-only list views on profiles`.

---

### Task 5: Covers through `/p/` for visible rows only

**Files:**
- Modify: `internal/library/query.go` (`CoverShown`)
- Modify: `internal/web/profile.go` (mount `GET /p/{token}/covers/{name}`; `profileLibrary` gains `CoverShown`), `internal/web/server.go` (share the file serving of `coversHandler`: a `serveCoverFile(w, r, dir, name)` helper used by both)
- Test: `internal/library/query_test.go` (or a new `cover_shown_test.go`), `internal/web/profile_covers_test.go`; `TestProfileLibraryIsReadOnly` gains `CoverShown`

**Interfaces:**
- Produces (`internal/library`): `func (l *Library) CoverShown(ctx context.Context, q Query, name string) (bool, error)`: whether a row q would list (any page, the sort ignored) has `items.cover_path = name`. It compiles q exactly like `Counts` (so `PluginID`, `Kind`, `HideField`, `Status` and filters apply; `user_id = ?` is bound by the compiler) and adds the cover condition; "" is false without a query. No `crossUserSQL` entry (the scope guard must stay green unchanged).
- Produces (`internal/web`): `func (s *server) getProfileCover(w http.ResponseWriter, r *http.Request)`: `linkProfile`; the name must be non-empty, without `/` and not a remote URL; true when `CoverShown(sub.query(ctx, s, m, k), name)` for any (owner-enabled plugin, kind); then `serveCoverFile` with `X-Content-Type-Options: nosniff` and `Cache-Control: no-store` (overriding the immutable header); else `profileGone`. 404 also when `CoversDir` is empty.

- [ ] **Step 1: Write the failing tests**

```go
// internal/library: cover_shown_test.go
func TestCoverShown(t *testing.T) {
    // user 1: item A cover "a.jpg" (entry planned), item B cover "b.jpg" adult-flagged; user 2: item C cover "c.jpg"; series cover "s.jpg";
    // person image "p.jpg"; A's banner "ban.jpg"
    // For(1).CoverShown(q{plugin,kind}, "a.jpg") true; "b.jpg" true, but false with HideField; "c.jpg" false; "s.jpg", "p.jpg", "ban.jpg" false
    // another kind's query: false; "" false
}
// internal/web/profile_covers_test.go
func TestProfileCoversOnlyForVisibleRows(t *testing.T) {
    // files in CoversDir for each name above; owner's link on
    // GET /p/<tok>/covers/a.jpg 200 with the file bytes, nosniff, no-store
    // b.jpg 404 while the owner hides adult; c.jpg (user 2's) 404; s.jpg, p.jpg, ban.jpg 404; a cover of a plugin the owner switched off 404;
    // missing.jpg 404; "..%2fx", "%2e%2e" 404; the link switched off: a.jpg 404; with the old token after New link: 404
    // the overview's and list's <img src> on /p/ are "/p/<tok>/covers/a.jpg" (never "/covers/"); a remote cover URL stays as it is
    // the anonymous GET /covers/a.jpg in Accounts mode stays refused (unchanged guard)
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/library/ ./internal/web/ -run 'CoverShown|ProfileCovers' -count=1`
Expected: FAIL (compile: `CoverShown` undefined).

- [ ] **Step 3: Implement** the interfaces above.

- [ ] **Step 4: Run** the full suite (the scope guard in `internal/guard` included), `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: profile link covers only for the rows the profile shows`.

---

### Task 6: Settings > Profile

**Files:**
- Create: `internal/web/profile_settings.go`, `internal/web/templates/settings_profile.html`
- Modify: `internal/web/settings.go` (`settingsTabsView.Profile`, `settingsSection`), `internal/web/templates/settings_tabs.html` (a Profile tab, icon `person`), `internal/web/server.go` (`pageNames` gains `settings_profile`; mount)
- Test: `internal/web/profile_settings_test.go`; `TestNonAdminFormsAreReachable` (user_scope_test.go) gains the Profile forms

**Interfaces:**
- Routes (behind the guard, the request user's own only): `GET /settings/profile`, `POST /settings/profile/accounts` (`on` = `1` or `0`), `POST /settings/profile/link` (`on` = `1` makes a link when there is none, `0` deletes it), `POST /settings/profile/link/new` (replaces the link; 422 while the link is off). Each POST answers 303 to `/settings/profile`; a bad `on` is 400; no access store: the routes 404 and there is no tab. The page and its answers are `Cache-Control: no-store` (the page shows the token).
- `type profileSettingsView struct { Accounts, AccountsMode bool; LinkURL string; PreviewURL string; Username string }`: `LinkURL = s.siteURL(r) + "/p/" + token` while on; `PreviewURL` is `/u/<username>` in Accounts mode, else `/p/<token>` while the link is on, else "". The accounts switch is rendered only in Accounts mode. The copy lists the visible fields and the hidden ones in plain words.

- [ ] **Step 1: Write the failing tests**

```go
// internal/web/profile_settings_test.go
func TestProfileSettingsPage(t *testing.T) {
    // Open mode: only the link switch; Accounts mode: both, and the preview /u/Owner; no-store
}
func TestProfileSwitchesRevokeAtOnce(t *testing.T) {
    // Accounts mode, user 2 viewer; owner POSTs accounts on: user 2 GET /u/Owner 200; accounts off: 404 on the very next request
    // link on: the page shows the URL, anonymous GET of it 200; New link: old URL 404, new 200; link off: new 404, the page shows no URL
    // link on again: a third token (neither earlier one works)
}
func TestProfileSettingsAreTheUsers(t *testing.T) {
    // user 2 POSTs accounts on and link on: user 1's row unchanged (auth.Profile(1)), user 2's set; user 2's page never shows user 1's token
    // no route takes a user id: the forms carry none, and a user_id/id form value is ignored
}
func TestProfileSettingsRefusals(t *testing.T) {
    // on=yes -> 400; New link while off -> 422; cross-origin POST -> 403 (refuseCrossOrigin, unchanged)
}
```

- [ ] **Step 2: Run to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/web/ -run 'ProfileSettings|ProfileSwitches|NonAdminForms' -count=1`
Expected: FAIL (404 for `/settings/profile`).

- [ ] **Step 3: Implement** the routes, page and tab.

- [ ] **Step 4: Run** the full suite, `vet` and `gofmt`.

- [ ] **Step 5: Commit** with `feat: Settings > Profile with the accounts switch and the profile link`.

---

### Task 7: Isolation and refusal through the real flow

**Files:**
- Modify: `internal/web/user_scope_test.go` (new tests; `walkRoutes` keeps user 1's switches off so its `secretMark` check stays meaningful), `internal/web/profile_test.go` (log check)
- Modify (only if a test finds a gap): the profile files above

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: Write the tests**

```go
func TestProfileHidesFieldsThroughTheRealFlow(t *testing.T) {
    // accountsEnv + inviteUser "Second"; user 1 (through the real forms) adds a note, a review, an own tag, a custom list, a series,
    // a goal, a notification target URL and a source API key, each carrying "u1private"; switches both profile switches on via
    // /settings/profile; then user 2 and an anonymous browser fetch the overview and every list page (all plugins, kinds, statuses,
    // both views, page 1 and 2, with and without filters) and every <img src> on them: no body contains "u1private", the
    // API key or the target URL; userOneDump unchanged by all of it
}
func TestProfileWritesAreRefused(t *testing.T) {
    // for every method in POST, PUT, PATCH, DELETE and every target in /u/Owner, /u/Owner/book, /p/<tok>, /p/<tok>/book,
    // /p/<tok>/covers/a.jpg, /u/Owner/x/edit, /p/<tok>/list/1/increment, with and without HX-Request, as anonymous, user 2 and the owner:
    // status >= 400 (401, 403, 404 or 405) and userOneDump and user 2's rows unchanged
}
func TestProfileIsTheOwnersNotTheViewers(t *testing.T) {
    // user 2 has "U2Own Book" and a different title language; on /u/Owner: user 1's titles in user 2's language, no "U2Own";
    // on /p/<tok> with user 2's cookie: user 1's language (anonymous rendering), no "U2Own"
}
func TestProfileErrorsDoNotLogTheToken(t *testing.T) {
    // capture log output; close the library db so the /p/ overview fails: 500, the log does not contain the token
}
func TestUserTwoWalksEveryRoute(t *testing.T) // existing: now walks /u/Owner (404 while off) and /p/x (404)
func TestNoUserWalksEveryRoute(t *testing.T)  // existing: /p/ routes run with no user and show nothing
```

`TestProfileHidesFieldsThroughTheRealFlow` and `TestProfileIsTheOwnersNotTheViewers` pass on arrival. Mutation-check them instead: temporarily make `profileRow` call `rowView` (links and user tags come back), then make `profileOf` use `requestUser(ctx)` instead of the owner; see each fail, then revert. Mutation-check `TestProfileWritesAreRefused` by temporarily mounting `POST /p/{token}` as public with a handler that writes; see it fail, revert.

- [ ] **Step 2: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./... && test -z "$(gofmt -l .)" && CGO_ENABLED=0 go test ./internal/guard/ -count=1`
Expected: PASS (the media-word guard and the scope guard unchanged).

- [ ] **Step 3: Commit** with `test: profiles show only visible fields, refuse every write and stay the owner's through the real flow`.

---

### Task 8: Docs

**Files:**
- Modify: `docs/usage.md` (a "Profiles" section under Accounts mode: what is shown and hidden, the two switches, link behaviour in every mode, New link, reset, the `/p/` headers and the absence of a throttle; the "What stays public" paragraph gains `/p/{token}` and its covers; the URLs table gains `GET /u/{username}`, `GET /u/{username}/{plugin}`, `GET /p/{token}`, `GET /p/{token}/{plugin}`, `GET /p/{token}/covers/{name}`, `GET /settings/profile` and its three POSTs, with the profile list parameters), `docs/handoff.md` (a "Multi-user phase 4" section: what exists, isolation tests, decisions, follow-ups; migration 00034 noted and "the next migration is 00035" everywhere it says 00034), `AGENTS.md` (the next migration number: 00035), `CHANGELOG.md` (Unreleased: profiles), `README.md` (only by replacing an existing line, the 150-line cap)

- [ ] **Step 1: Write the docs** listed above.

- [ ] **Step 2: Run**

Run: `CGO_ENABLED=0 go test ./... -count=1 && CGO_ENABLED=0 go vet ./... && test -z "$(gofmt -l .)"`
Expected: PASS (the README cap and the docs tests included).

- [ ] **Step 3: Commit** with `docs: profiles (overview, read-only lists, Settings > Profile, link)`.

---

## Self-review against the spec

- Overview at `/u/{username}` with per-media-type counts and up to 12 "currently on" covers, newest activity first: Task 3.
- Read-only list views with working filters and sorting, edit controls removed server-side: Tasks 2 and 4.
- Two switches, both off by default, on the user's own Settings > Profile; "New link" replaces the token: Tasks 1 and 6.
- Visible fields only; tags and lists neither shown nor filterable: Tasks 2, 3, 4 and 7.
- Viewer's display preferences when logged in, otherwise the owner's; the owner's adult hiding always: Task 3 (decisions on time zone and `/p/`).
- Every POST under `/u/` and `/p/` refused: Tasks 3 and 7.
- `/covers` for `/p/` viewers only for files of visible rows: Task 5.
- Scope guard unchanged, no media words, no inline scripts, theme tokens: Global Constraints, Tasks 3 to 7.
