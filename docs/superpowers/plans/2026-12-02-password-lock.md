# Optional password lock Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Settings > Security can switch Allister from Open (default, unchanged) to a single password with a login page, long sliding sessions, throttling, a calendar token and an env-var reset.

**Architecture:** A new core package `internal/auth` holds the pure parts (hashing, tokens, throttle, client address, next-path) and a DB-backed `Store` (users, sessions, access mode, calendar token; migration 00028). `internal/web` wraps the mux with a guard middleware (after the existing cross-origin check), serves `/login`, `/logout`, and a Settings > Security page. `cmd/allister/main.go` applies `ALLISTER_RESET_ACCESS` and parses `TRUSTED_PROXIES`.

**Tech Stack:** Go standard library (`crypto/pbkdf2`, `crypto/sha256`, `crypto/rand`, `crypto/subtle`, `net/netip`), htmx templates.

**Spec:** `docs/superpowers/specs/2026-12-02-password-lock-design.md` (incl. "Builder-check answers").

## Global Constraints

- Open mode is exactly today's behaviour: no cookie set, no redirect, no new header on any response.
- PBKDF2-SHA256, 600 000 iterations, 16-byte salt, encoded with its parameters (`pbkdf2-sha256$600000$<salt b64>$<hash b64>`); constant-time compare. Tokens: 32 bytes `crypto/rand`, base64url; stored as SHA-256 hex.
- Session cookie `allister_session`: `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` when `r.TLS != nil` or `X-Forwarded-Proto: https` from a trusted proxy; 90 days sliding (expiry renewed at most once per hour to limit writes).
- Throttle: 5 failures per client address per 15 minutes, in memory; a correct password during a wait is refused too.
- Public in Password mode: `/healthz`, `publicPaths`, `/static/*`, `GET/POST /login`. All else protected.
- Unauthenticated answers: `HX-Request: true` → 200 + `HX-Redirect: /login?next=…`; GET/HEAD with `Accept` containing `text/html` → 303 `/login?next=<path+query>`; otherwise 401 text.
- `next` accepted only if it starts with `/`, not `//` or `/\`, and is not `/login`; else `/`.
- Never log or render a password, hash or token; the calendar token appears only on Settings > Security and in the switch-on notice. No request URL logging of `token`.
- Migration `00028_users_sessions.sql`; next becomes 00029 (AGENTS.md, handoff). Users, sessions, `access.*` settings are not in the backup and a restore never touches them.
- No new dependencies; no inline scripts/styles; colour classes from `tailwind-map.json`; no media words in core.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Agents commit, never push.

## Review Focus

1. Every protected route is actually protected, including ones registered later in `mountLists/Goals/Plugins/Appearance` and `/covers/` (Task 3 `TestEveryRouteGuarded`: walk a list of real GET/POST paths from the router registrations and assert 303/401 without a session).
2. Open mode responses are unchanged (Task 3 `TestOpenModeUnchanged`: no `Set-Cookie`, same status and body for `/`, a list page, a POST, `/calendar.ics`).
3. A wrong `next` cannot redirect off-site (Task 1 `TestSafeNext` with `//evil`, `/\evil`, `https://evil`, `/login`, empty).
4. A session expired or deleted (log out everywhere, password change from another device) is refused on the very next request (Task 2 `TestSessionLifecycle`, Task 3 `TestLogoutEverywhere`).
5. The reset variable reopens the instance and blocks re-locking while set (Task 3 `TestResetAccessOnStart`, Task 4 `TestSecurityPageWhileReset`).

---

### Task 1: auth primitives

**Files:** create `internal/auth/password.go`, `token.go`, `throttle.go`, `client.go`, `next.go` with tests.
**Interfaces (produces):**
- `func HashPassword(pw string) (string, error)`; `func CheckPassword(encoded, pw string) bool`; `const MinPasswordLen = 8`.
- `func NewToken() (plain, hash string, err error)`; `func HashToken(plain string) string`.
- `type Throttle struct` with `func NewThrottle(max int, window time.Duration, now func() time.Time) *Throttle`; `Wait(addr string) time.Duration` (0 = may try); `Fail(addr string)`; `Reset(addr string)` (on success).
- `func ParseTrustedProxies(s string) ([]netip.Prefix, error)` (comma list of IPs or CIDRs; IPs become /32 or /128); `func ClientAddr(r *http.Request, trusted []netip.Prefix) string` (connection address; when the connection is a trusted proxy, the rightmost `X-Forwarded-For` address not in the trusted set); `func ForwardedUntrusted(r *http.Request, trusted []netip.Prefix) bool`.
- `func SafeNext(raw string) string`.
- [ ] Tests (RED first): `TestHashAndCheck` (round trip, wrong pw false, tampered encoding false, iterations 600000 in encoding), `TestTokens` (length, uniqueness, hash stable), `TestThrottle` (5 fails → wait ≈15 min, window passes → 0, success resets), `TestClientAddr` (untrusted XFF ignored, trusted proxy uses first hop, IPv6), `TestParseTrustedProxies` (bad input error), `TestSafeNext`.
- [ ] Implement; commit `feat: auth primitives`.

### Task 2: users, sessions, access store

**Files:** `internal/db/migrations/00028_users_sessions.sql`, `internal/auth/store.go` + test; update migration version tests, AGENTS.md and `docs/handoff.md` next number (00029).
**Interfaces:**
- Tables: `users(id INTEGER PRIMARY KEY, username TEXT UNIQUE, password_hash TEXT, created_at TEXT NOT NULL)` with user 1 inserted; `sessions(token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, created_at, last_seen_at, expires_at TEXT NOT NULL, label TEXT NOT NULL DEFAULT '')`; index on `expires_at`.
- `type Store struct`; `func NewStore(db *sql.DB, st SettingsStore, now func() time.Time) *Store` (`SettingsStore` = the `Get/Set` subset of `internal/settings`).
- `Mode(ctx) (string, error)` (`"open"`|`"password"`, setting `access.mode`, default open); `EnablePassword(ctx, pw string) error` (hash on user 1, mode password, new calendar token); `ChangePassword(ctx, current, next, keepToken string) error` (ends all other sessions); `Disable(ctx, current string) error` (mode open, clear hash, all sessions, calendar token); `Reset(ctx) error` (same as Disable without check); `Check(ctx, pw string) bool`.
- `CreateSession(ctx, userID int64, label string) (plain string, err error)`; `Session(ctx, plain string) (userID int64, ok bool, err error)` (expired → false and deleted; sliding renewal at most hourly); `DeleteSession(ctx, plain)`; `DeleteSessionByHash`; `DeleteAll(ctx, userID)`; `Sessions(ctx, userID) ([]SessionInfo{Hash, Label, CreatedAt, LastSeen}, error)`; `PruneExpired(ctx)`.
- `CalendarToken(ctx) (plain string, err error)` stored as setting `access.calendar_token` (plain, needed for display; documented as the one stored secret, excluded from backups like other settings? check backup includes settings — if it does, exclude `access.*`); `NewCalendarToken(ctx)`; `CheckCalendarToken(ctx, plain) bool` (constant time).
- [ ] Tests (RED first): `TestUsersMigration`; `TestEnableChangeDisable`; `TestSessionLifecycle` (create, lookup, sliding renewal hourly, expiry, delete, DeleteAll); `TestCalendarToken`; `TestBackupExcludesAccess` (backup of a password-mode instance has no `access.*` and restore keeps the target's mode).
- [ ] Implement; commit `feat: users, sessions and access mode store`.

### Task 3: guard middleware, login and logout

**Files:** `internal/web/access.go` (+ test), `templates/login.html`, `server.go` (wrap: `refuseCrossOrigin(guard(mux))`), `calendar.go` (token), `cmd/allister/main.go` (`ALLISTER_RESET_ACCESS`, `TRUSTED_PROXIES`, pass Store/Throttle/trusted in Deps; hourly `PruneExpired` in an existing loop or small goroutine).
**Interfaces:** `GET /login` (form: password, hidden `next`; in Open mode 303 to `/`), `POST /login` (throttle → 429 page "Too many attempts, try again in N minutes"; wrong → 401 page "Wrong password"; right → cookie, 303 to SafeNext), `POST /logout` (ends this session, 303 `/login`), `POST /logout/all` (ends all, 303 `/login`). Calendar: in Password mode `/calendar.ics` needs `?token=` matching; else 401. Request context carries the user id for later projects (`auth.UserID(ctx)`). Base layout shows "Log out" in the sidebar only in Password mode with a session.
- [ ] Tests (RED first): `TestOpenModeUnchanged`; `TestEveryRouteGuarded`; `TestPublicPathsStayOpen` (`/healthz` exactly `ok`, icons, static, login); `TestLoginFlow` (next honoured, cookie flags incl. Secure via trusted proxy only); `TestLoginThrottle`; `TestLogoutEverywhere`; `TestCalendarTokenGuard`; `TestResetAccessOnStart` (main's reset function); `TestNoSecretsInLogs` (capture log output during login/fail/change).
- [ ] Implement; commit `feat: optional password lock with login page`.

### Task 4: Settings > Security

**Files:** `internal/web/security.go` (+ test), `templates/settings_security.html`, settings nav entry.
**Interfaces:** `GET /settings/security`; `POST /settings/security/enable` (password, confirm; ≥8 chars; logs the switcher in; notice with the calendar link), `POST /settings/security/password` (current, new, confirm), `POST /settings/security/disable` (current), `POST /settings/security/calendar` (new link), `POST /settings/security/sessions/{hash}/logout`. Page shows mode, the calendar link with Copy (app.js handler, no inline script), sessions list (label, created, last used, "This device"), "Log out everywhere", the untrusted-proxy warning (`auth.ForwardedUntrusted`), and while `ALLISTER_RESET_ACCESS` is set the reset note with enabling refused.
- [ ] Tests (RED first): enable/change/disable flows with wrong current password and mismatched confirm; `TestSecurityPageWhileReset`; proxy warning; sessions list and per-session logout; colour-class/CSP/guard tests pass.
- [ ] Implement; commit `feat: security settings`.

### Task 5: Docs

`docs/usage.md` (Security section: modes, login, sessions, throttle, `TRUSTED_PROXIES`, calendar link, reset variable, what stays public; routes table), README security paragraph (replace "no accounts by design" line; ≤150 lines), `CHANGELOG.md` Unreleased, `docs/handoff.md` (#33 project 1 done; project 2 next; next migration 00029). Commit `docs: optional password lock`.
