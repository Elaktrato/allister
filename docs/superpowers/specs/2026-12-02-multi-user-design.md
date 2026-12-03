# Multi-user accounts (design, 2026-12-02, approved)

Issue #33, project 2 of 2. Builds on project 1 (optional password lock:
`internal/auth`, user 1, sessions, Settings > Security). Decisions so far
are in `2026-12-02-multi-user-notes.md`; this document replaces it.

## Intent

The owner may share Allister with friends. Each friend gets their own
account with their own, initially empty lists; nobody sees anyone else's
lists unless the owner of those lists shares their profile link. Open
(default) and the single-password lock stay exactly as they are; accounts
are a third access mode the admin switches on only if friends come.
Usernames and passwords only, never emails (owner).

## Goals

- **Access mode "Accounts"** (Settings > Security, admin only) next to Open
  and Password. Switching on asks the admin for a username (and a
  password when coming from Open; the existing one is kept when coming
  from Password). Today's library becomes the admin's (user 1).
- **Login page** with username and password in Accounts mode (same page,
  same throttle, sessions, cookies and rules as project 1).
- **Accounts are created by the admin only** (owner): Settings > Users
  lists users; the admin creates a user (username + initial password) or an
  **invite link** (single use, expires after 7 days, cancellable). Opening
  an invite link shows a form for username and password, creates the
  account and logs the new user in. No public sign-up.
- **Admin powers:** create/delete users (deleting removes all their data
  after a typed confirmation), reset a user's password (ends their
  sessions), create/cancel invites. The admin cannot see a user's lists
  unless that user shares their profile (owner's call via notes).
- **Everything is per user, items included (owner chose A):** every user
  has a complete, separate library: items (with their own edits, manual
  items, covers, people), entries, runs, progress, events, lists, series,
  goals, tags, dismissals, imports, refresh runs, alert records. All
  existing features (stats, year in review, needs attention, duplicates,
  sequel alerts, release alerts, calendar, search add, imports, exports)
  work per user with no change in behaviour.
- **Every setting is per user** (owner): enabled plugins, API keys, title
  language, time zone, list paging, columns, appearance (theme and fonts),
  notification target and switches, automatic backup schedule and target,
  calendar token, own password and devices. Only the access mode, users
  and invites are instance-wide (admin).
- **Profile** per user at `/u/{username}`: a small overview of their lists
  — per enabled media type a block with counts per status and a row of
  covers of what they are currently on, each linking to a read-only view of
  that list (filters and sorting work, nothing can be changed; no notes,
  no settings, no private data). Two switches on the user's own Settings >
  Profile, both off by default (owner chose C):
  1. **Visible to accounts on this Allister** — logged-in users can open
     `/u/{username}`.
  2. **Visible to anyone with the link** — `/p/{token}` works without an
     account; "New link" replaces the token.
  With both off the profile is visible only to its owner.
- **Backups are per user:** a user's backup (manual or automatic) contains
  only their own data and restores into their own account (merge or
  replace, as today). The admin's automatic backup does not include other
  users (each user schedules their own).

## Non-goals

- Shared items or a shared catalogue between users; following, comments,
  likes, activity feeds; comparing libraries.
- Public sign-up, email of any kind, password recovery by email.
- Roles beyond admin/user; several admins.
- Moving data between accounts.
- A whole-instance backup in the app (the SQLite file and data folder are
  the host's backup).

## Anti-goals

- One user seeing, changing or exporting another user's data through any
  page, htmx fragment, export, backup, image, job, notification, calendar
  feed or search result. Every query is scoped; a missed scope is the
  failure this design must prevent.
- Any change for Open or Password mode users beyond what project 1 already
  does (their single library keeps working exactly as before).
- Losing or reassigning existing data during the migration.
- A profile link that leaks more than the overview and read-only lists.

## Constraints

- One migration series starting at 00029: add `user_id` (NOT NULL, default
  1, FK users) to every top-level per-user table and rebuild the tables
  whose UNIQUE constraints must include it (items' identity, lists,
  series, goals, user tags, people, notified records, imports and the
  like); child tables keyed by an item or entry inherit the user through
  their parent. `users` gains `is_admin`, `profile_accounts`,
  `profile_link_token` (hash) and `created_at`; new `invites` table.
  Never edit applied migrations.
- Settings keys become per user: a stored key `u.<id>.<key>` for every
  per-user key; instance keys (`access.*`) stay global. The settings store
  API takes the user from the context so callers do not build keys.
- Covers and people images stay in one folder, stored by content hash so
  two users' identical covers are one file; cleanup counts references
  across all users.
- `internal/library`, `internal/stats`, `internal/jobs`, `internal/notify`,
  `internal/autobackup`, `internal/importer`, `internal/backup` and
  `internal/web` get the user explicitly (a `UserID` parameter or a
  per-user view object), never from a global; background schedulers loop
  over users.
- No media words in core; no inline scripts/styles; colour tokens only;
  no new dependencies.

## Approaches

- **A. Everything per user, items included (chosen by the owner).**
  Every feature keeps its semantics per user; cost: duplicate source
  fetches and rows when two users track the same title.
- B. Shared items with per-user overrides: less duplication, much riskier
  (edits, series, merges and manual items would need sharing rules).
- C. One database per user: clean isolation, awkward for jobs, schedules
  and profile views.

## Claude's calls (for the owner to check)

- Switching Accounts mode off (to Password or Open) is allowed only when
  the admin is the only user (delete the others first): otherwise their
  data would become reachable by whoever uses the single library.
- Usernames: 3 to 32 characters, letters, digits, `-`, `_`, `.`;
  case-insensitive unique; shown as typed. A username cannot be changed in
  this version.
- A deleted user's username can be reused; their sessions, invites they
  created and profile token go with them.
- The admin sees, per user, the username, created date, last activity and
  number of entries (counts only, no titles).
- Throttle as in project 1, keyed by address (not by username) so trying
  many usernames from one address is limited too.
- The profile's "currently on" row shows up to 12 covers of entries whose
  display run is active, newest activity first.
- Read-only list views reuse the list templates with every edit control
  removed server-side (not just hidden), and every POST under `/u/` and
  `/p/` refused.
- Jobs carry the user id in their payload; the plugin gate becomes per
  user (a plugin disabled by one user pauses only that user's jobs).
- Release and sequel checks, automatic backups, scheduled imports and
  image cleanup run per user in sequence on the same loops.

## Builder-check answers (Claude's calls unless marked)

- **Which tables carry `user_id`:** the roots that have their own identity
  or user decisions: `items`, `people_g`, `series`, `lists`, `user_tags`,
  `goals`, `imports`, `source_refresh_runs`, `notified_sequels`, `fonts`,
  `users`' sessions (already), and `jobs` (payload). Everything keyed by
  an item, entry, run, series, list, tag or import (`entries`, runs,
  progress, events, item_* tables, `external_ids`, `relations_g`,
  `item_aliases`, airings, schedules, `dismissed_*`, `notified_releases`,
  `series_parts`, `list_items`, `import_rows`, credits) inherits through
  its parent. UNIQUE constraints that become per user:
  `items(user_id, plugin_id, kind, source, source_id)`,
  `people_g(user_id, plugin_id, source, source_id)`, `series(user_id, uid)`,
  `lists(user_id, name_key)`, `user_tags(user_id, name_key)`, fonts by
  `(user_id, file)`. Rebuilds follow the pattern of migrations 00007/00018
  (foreign keys off during the rebuild, checked after). All existing rows
  and queued jobs belong to user 1.
- **Scoped by construction plus a guard:** the library gets a per-user
  view (`lib.For(userID)`) that is the only way to reach per-user queries;
  `internal/guard` gains a test that fails when non-test SQL touches a
  table carrying `user_id` without a `user_id` condition (allow-list for
  the few cross-user statements: cover reference sweep, user deletion,
  admin counts). This comes before any porting task.
- **Jobs:** one shared queue; payloads carry `user_id`; the gate takes
  (user, plugin). Source pacing stays global per source host (users share
  the host's rate limit), and jobs are taken in order — a large import of
  one user slows the others' background work; acceptable for a handful of
  friends. Deleting a user deletes their jobs; a running job whose user is
  gone ends with `ErrPermanent`.
- **Settings:** explicit `userID` everywhere (settings and library alike;
  no context-borne user in core). Global keys: `access.mode` only (plus
  users/invites tables). Everything else, including today's
  `access.calendar_token`, moves to `u.<id>.<key>`; a Go migration step
  renames existing keys to `u.1.`. The time zone is wherever it lives
  today; if it is an environment value it stays the instance default and a
  per-user override key is added. Calendar tokens are unique and resolve
  to their user.
- **Covers:** files are already stored by content hash; the change is the
  reference sweep across users. `/covers/*` is served to any logged-in
  user and, for `/p/{token}` viewers, only the files referenced by that
  profile's visible rows (names are unguessable hashes). No quotas.
- **Backups:** format stays 7; a backup contains the restoring user's data
  and their per-user settings (secrets never, as today); restoring writes
  into the current user's account only; replace wipes only that user's
  rows. Automatic backup files go to `BACKUP_DIR/<username>/` (user 1 in
  Open/Password mode keeps the folder root as today).
- **Mode switching:** switching to Accounts keeps the current session and
  ends the others; switching off requires the admin to be the only user
  and cancels pending invites. User 1 is admin from the migration on; a
  username is required when Accounts mode is switched on. Login answers
  the same "Wrong username or password" for unknown users (with a dummy
  hash compare) and is throttled by address.
- **Schedulers:** one loop per checker, iterating users in sequence.
- **Profile display:** data from the profile owner, display preferences
  (time zone, title language) from the viewer when logged in, otherwise
  the owner's; the owner's adult-content hiding always applies. "Currently
  on" = entries whose display run status is the kind's active status.
  The profile link token is shown on the Profile settings page while
  valid (stored like the calendar token). **Visible fields (owner
  approved):** title, cover, status, progress, score, start and finish
  dates; hidden: notes, the owner's tags, custom lists and settings (tag
  and list filters are not offered on profile views).
- **Phasing:** shipped in phases that each leave working software:
  (0) scope guard and a seeded real-shaped database fixture; (1) schema
  and per-user library/settings/jobs, still single-user in behaviour;
  (2) Accounts mode, users, invites, login by username, the route-walking
  isolation test; (3) per-user settings pages, backups, notifications,
  calendar, schedulers, cover sweep; (4) profiles. Each phase gets its own
  plan and final review.

## Left to the builder

- Exact migration split and table rebuild order (one migration per group
  of tables is fine), the library's per-user API shape (parameter vs view
  object), how the guard maps a request to a user (session user; user 1 in
  Open and Password modes), Settings > Users and Profile layouts, the
  invite page copy, the scoping test strategy (a test that walks every
  route as user 2 against user 1's data and asserts nothing of user 1
  appears or changes is required), migration tests on a copy of a real
  shaped database.
