# Threat model

Written 2026-12-14 against `main` at v0.8.0 (commit `662a472`), after Accounts mode shipped; statuses updated 2026-12-23. It covers the running app (`cmd/allister`, `internal/*`), not the CI pipeline (see `docs/ci.md` and `SECURITY.md`). Re-read it when a change adds a route that fetches a URL, accepts an upload, adds a table with user data or adds a public route.

Findings are numbered **T1** and up, with a rough severity: **High** (another user's data or the host is at risk without unusual setup), **Medium** (needs a specific deployment or a logged-in user), **Low** (defence in depth, hardening). The prioritised fix list is at the end.

## What Allister is, for this model

A self-hosted Go web app (htmx pages, no JSON API) with one SQLite file, a covers folder, a fonts folder and a backup folder under `DATA_DIR` / `BACKUP_DIR`. It runs as a single process in a distroless container, usually on a home server or NAS, sometimes behind a reverse proxy and sometimes reachable from the internet. It calls out to public metadata APIs (AniList, MyAnimeList, TMDB, TVmaze, Open Library, Google Books, Audible, IGDB/Twitch, Steam), downloads cover images, and pushes to user-chosen notification and backup targets.

There are three access modes (`docs/usage.md`, Settings > Security):

| Mode | Who can do what |
|---|---|
| **Open** (default) | Anyone who can reach the port is the owner (user 1) and the admin. |
| **Password** | One password; a session makes you user 1. |
| **Accounts** | Usernames and passwords. User 1 is the admin; other users have their own library and settings. |

## Assets

| Asset | Where | Why it matters |
|---|---|---|
| Each user's library (entries, notes, reviews, tags, lists, history, goals) | SQLite, `user_id`-scoped tables | Personal data; the core promise of Accounts mode is that users can't see each other's. |
| Credentials: password hashes, session token hashes, invite token hashes | `users`, `sessions`, `invites` | Account takeover. |
| Calendar tokens and profile link tokens | settings (plain), `users` | Read access to one user's schedule or profile without a login. |
| Third-party secrets: source API keys, notification tokens, WebDAV/S3 secrets, backup encryption password | settings `u.<id>.*`, plain text | Abuse of the user's accounts elsewhere. |
| The host's network position | the container | A server on a home LAN can reach the router, NAS admin pages and other services that trust the LAN. |
| Availability: CPU, memory, disk (`DATA_DIR`, `BACKUP_DIR`) | the host | One user or visitor filling the disk takes down everyone. |
| Backups | `BACKUP_DIR`, remote targets | A full copy of a user's library. |

## Actors

1. **Anonymous network visitor.** Can reach the port (LAN, or the internet if exposed). Has no session.
2. **Logged-in non-admin user** (Accounts mode). Semi-trusted: a friend or family member, but should not be able to read other users' data, act as the admin, or use the server as a stepping stone.
3. **Admin** (user 1). Fully trusted for the instance; can create, reset and delete users. Out of scope as an attacker.
4. **Holder of a leaked link** (calendar `?token=`, profile `/p/<token>`, invite `/invite/<token>`).
5. **Malicious or compromised upstream** (a metadata API, a CDN serving covers, a notification or backup server). Returns crafted responses.
6. **Malicious file author.** Crafts a CSV/XML/ZIP export or a backup archive and gets a user to import it.
7. **Another site in the user's browser** (CSRF, clickjacking), including a sibling app on the same parent domain (`*.home.example`).
8. **Someone with host or proxy access** (reads logs, the volume). Mostly out of scope; noted where cheap to mitigate.

## Trust boundaries and entry points

```
 browser ──(1)──▶ [reverse proxy?] ──▶ refuseCrossOrigin ▶ guard ▶ mux ▶ handlers ──▶ library.For(uid) / settings.For(uid) ──▶ SQLite
                                                                         │
                                                                         ├─(2) uploads: imports, backup restore, covers, fonts
                                                                         ├─(3) outbound: metadata APIs (fixed hosts), cover downloads
                                                                         └─(4) outbound: user-chosen URLs (notify, WebDAV, S3)
 calendar app ──(5)──▶ /calendar.ics?token=
 anyone with a link ──(6)──▶ /p/<token>, /invite/<token>
```

Request pipeline (`internal/web/server.go`, `access.go`, `csrf.go`): `refuseCrossOrigin` → `guard` (public pattern? mode? session or calendar token? sets the request user) → `routeMux` → handler, which reaches data only through `s.libFor(ctx)` / `s.setFor(ctx)` (`internal/guard` tests pin this).

## Area 1: Authorization and data isolation between users

**Controls in place (verified by reading the code):**

- Every handler gets data through `library.Store.For(userID)` / `settings.Store.For(userID)`; the roots are read only in the helpers (test-enforced). `requestUser` returns 0 (owns nothing) if the guard didn't set a user: fail closed.
- `internal/guard/scope_test.go` checks that every SQL statement on a `user_id` table binds a user condition; the deliberate cross-user statements are pinned with reasons (cover sweep, upgrades, font refs, import reconcile, admin counts, migration 00029).
- Child tables (entries, runs, notes, series parts, dismissed attention, list entries) are reached through an ownership check on the parent first. Spot-checked `DismissAttention`/`UndismissAttention`, series and merge paths: each checks `items.user_id` before touching the child.
- Admin-only routes use `adminOnly` and answer 404 to others (`/settings/users/*`, security mode switches, backup cleanup).
- Profiles (`/u/`, `/p/`) render a fixed, minimal field set and serve only covers that a shown row uses (`coverShown`).
- Shared cover files are content-addressed (`<sha256>.<ext>`), so names can't be guessed.

**Gaps:**

- **T1 (Low). The scope test covers top-level tables only.** A new statement on a child table keyed by its own id (for example `DELETE FROM unit_notes WHERE id = ?`) passes the guard even if the caller forgot the parent check. Today the pattern is followed; nothing enforces it. Fix: a table-driven integration test that, for each mutating `Library` method taking an id, creates the object as user A and calls it as user B, expecting "not found" and no change. Cheaper than extending the regex guard to parent joins. **Status:** already covered: `TestScopeTableCoversEveryIDMethod` in `internal/library/scope_test.go` parses every `(*Library)` method that takes a row id and fails unless it has a cross-user case in `allScopeCases`, which runs it as user 2 on user 1's rows and checks the database is unchanged. The first read of the code missed it.
- **T2 (Low). `/covers/<hash>` is open to every logged-in user.** Any user can fetch any stored cover if they know its hash. Uploaded covers have unguessable hashes, so this only confirms "someone here has this exact public image". Accept, but note it in `docs/usage.md` under Accounts mode. **Status:** accepted, documented under Known limitations in `docs/usage.md`.

## Area 2: Sessions, login, setup and mode switches

**Controls in place:**

- Passwords: PBKDF2-SHA256, 600k iterations, 16-byte salt, constant-time compare, max 1024 bytes (bounds the hashing work). Unknown usernames hash against a dummy (no timing oracle).
- Session tokens: 32 random bytes, only the SHA-256 is stored; cookie `HttpOnly`, `SameSite=Lax`, `Secure` when the request came over TLS or a trusted proxy says so. Login replaces the presented session (no fixation). Password change ends other sessions.
- Throttling: 5 failures per 15 minutes per client address (IPv6 per /64), counted atomically before the slow hash; separate per-user throttle for "current password" checks. `TRUSTED_PROXIES` is required before `X-Forwarded-For` is believed; `0.0.0.0/0` is refused.
- `SafeNext` blocks open redirects after login (`//`, `/\`, encoded variants, control characters).
- CSRF: every non-GET needs `Sec-Fetch-Site: same-origin|none`, or a matching `Origin`. `same-site` is refused, so a sibling subdomain can't post.
- Mode switches that could lock the admin out undo themselves if the new session can't be created. `ALLISTER_RESET_ACCESS` is the documented recovery.
- Invites: 256-bit, single use, expiring, stored hashed, checked before any password hashing; unknown invite tokens count on the login throttle.

**Gaps:**

- **T3 (Medium, deployment). Open mode is the default and is admin to anyone who reaches it.** Compose publishes `${PORT}` on all interfaces. A fresh instance on a LAN, or one exposed by a port forward, lets the first visitor turn on Accounts and become the admin, or read and wipe the library. This is documented, but nothing at runtime warns. Fixes: (a) log a startup warning in Open mode when the listener is not loopback-only; (b) show a banner in Open mode when the request did not come from a private/loopback address (or came through a proxy), "Anyone who can reach this page can use Allister; set a password in Settings > Security"; (c) document `127.0.0.1:${PORT}:${PORT}` in Compose for proxy setups. **Status:** fixed: a sidebar note on pages of an open instance opened from a public address (`netguard.Public`) or through a proxy, and a log note at each start in Open mode.
- **T4 (Low). No absolute session lifetime.** Sessions slide for 90 days on every use, so a stolen cookie that keeps being used never expires. Add an absolute cap (for example 1 year from creation, or re-login after 30 days for admin sessions) and show "created" in the device list (already shown). **Status:** fixed: `auth.SessionMaxAge` (365 days from creation) caps renewals and refuses older sessions.
- **T5 (Low). Cookie without the `__Host-` prefix.** With `Secure` set over TLS, renaming the cookie to `__Host-allister_session` stops a sibling subdomain from planting or overwriting it. Only possible when served over https, so it needs a fallback name for plain-http LAN use. **Status:** fixed: over https the cookie is `__Host-allister_session` and only that name is read there; plain http keeps `allister_session`.
- **T6 (Low). PBKDF2 cost across many addresses.** The throttle is per address, so a botnet can still make the server hash passwords at about 5 attempts per address per 15 minutes. Acceptable for a home server; a global concurrency limit on password checks (a semaphore of, say, 4) would cap CPU use cheaply. **Status:** fixed: `hashSlots` in `internal/auth/password.go` (half the CPUs, 1 to 4) bounds concurrent PBKDF2 runs.

## Area 3: Uploaded files (imports, backup restore, covers, fonts)

**Controls in place:**

- Body caps on every upload: imports 20 MiB (`maxImportBody`), restore 512 MiB, item forms 12 MiB, fonts at `MaxFontBytes`, login/forms 8 KiB.
- CSV parsers (Yamtrack, Goodreads, IMDb, Letterboxd) cap rows, fields per record and member size; Letterboxd caps each ZIP member's uncompressed bytes (`letterboxdMaxMember`) and line length (`lineCapReader`). XML (MyAnimeList) uses `encoding/xml`, which has no external entities or entity expansion.
- Backup restore checks the ZIP's central directory before allocating, caps `backup.json` (`MaxJSONBytes`) and the total uncompressed bytes (`MaxTotalBytes`), and saves cover members by content sniffing into hashed names, so archive paths never reach the filesystem (no zip-slip).
- Covers: uploads are sniffed (`http.DetectContentType`); SVG is excluded; files are served with `X-Content-Type-Options: nosniff`, and profile covers with `CSP: default-src 'none'; sandbox`. Fonts are stored by hash with a strict name regex and served as `font/woff2` with `nosniff`.
- Text input is cleaned (`plugin.SingleLine/MultiLine/HTTPSURL`); the notes renderer escapes everything and allows only `https` links with a fixed `rel`.

**Gaps:**

- **T7 (Medium, Accounts mode). No per-user disk quota.** Any user can restore 512 MiB archives, upload covers and fonts, and schedule automatic backups into `BACKUP_DIR`, all on the shared disk. Repeated restores with unique cover files grow `covers/` until the daily sweep (which only removes unreferenced files). Fix: a per-user cap on restore size and on stored cover/font bytes (admin-configurable), and a smaller default restore cap for non-admin users. **Status:** partly fixed: `diskGuard` refuses (507) a POST body over 1 MiB that would leave less than 512 MiB free on the data disk, so no user can fill it. Per-user quotas are not added; one user can still use more than their share of the free space.
- **T8 (Low). Downloaded covers trust the remote `Content-Type`.** `covers.Download` picks the extension from the response header and doesn't sniff. A hostile CDN could store HTML as `x.png`; it is served as `image/png` with `nosniff`, so browsers won't render it, but sniffing the first 512 bytes (as `Save` does) would make it fail closed. **Status:** fixed separately in PR #77 (downloads are sniffed like uploads).

## Area 4: Outbound requests and SSRF

Two kinds of outbound traffic: **fixed hosts** (plugin sources) and **user-chosen URLs** (notifications, WebDAV, S3, series cover URLs).

**Controls in place:**

- Plugin sources call fixed base URLs; ids from imports are validated before they go into a path (for example `checkID` on MyAnimeList ids, numeric TMDB/Steam ids, `url.PathEscape` elsewhere).
- Cover downloads (`covers.Download`, used for source images and for series cover URLs typed by a user) use a dialer `Control` hook that refuses non-public addresses after DNS resolution and on every redirect, no proxy, http(s) only, at most 5 redirects, 20 s timeout and a size cap. `cmd/allister` passes no custom client, so this default is always used.
- Notification targets never follow redirects; secrets are redacted from errors; userinfo is stripped from URLs.

**Gaps:**

- **T9 (High in Accounts mode, otherwise n/a). User-chosen targets reach the host's private network.** Notification targets (Gotify, ntfy, webhook) and backup upload targets (WebDAV, S3) accept any `https://` host, including `https://127.0.0.1`, `https://192.168.1.1` and internal names, and accept `http://` to private, loopback and link-local addresses (including `169.254.169.254`) when the user ticks "Allow plain http on my network". These settings are per user, so in Accounts mode **any non-admin user** can make the server send POST (notify), PUT/PROPFIND/DELETE (WebDAV) or signed S3 requests into the LAN, and the **Test** buttons show the result: the HTTP status and up to `maxDetail` characters of the response body, or the transport error (connection refused vs timeout, which is enough to port-scan). That is a working SSRF with partial read-back. The feature is deliberate for the owner (Gotify on the LAN is the common case), so the fix has to keep that:
  - **Status:** fixed as below, with `ALLISTER_PRIVATE_TARGETS` (`admin`, the default, or `all`) as the switch. Response bodies are still shown: with private addresses refused, they can only come from public servers.
  - Default: for users other than the admin, dial user-chosen targets through the same public-only `Control` hook as covers (so private, loopback, link-local and CGNAT addresses are refused after DNS, which also stops DNS rebinding).
  - Admin switch (instance setting or env var such as `ALLISTER_PRIVATE_TARGETS=all|admin`) to let every user target the LAN when the admin trusts them.
  - Don't echo the response body to non-admin users; keep the status code and a fixed message.
  - Also apply the dial check to the admin when the URL is a name that resolves privately but was typed as https, if we want consistency; optional.
- **T10 (Low). `publicIP` misses a few special ranges.** It treats as public: NAT64 `64:ff9b::/96` (which maps to IPv4 and can reach a private v4 address on NAT64 networks), 6to4 `2002::/16` with an embedded private address, `192.0.0.0/24`, `198.18.0.0/15` (benchmarking), `240.0.0.0/4` (reserved) and `0.0.0.0/8` other than `0.0.0.0` itself. Extend the deny list and its table test; reuse it for T9. **Status:** fixed; the check now lives in `internal/netguard` and serves covers, notifications and backup uploads.

## Area 5: Browser-side protections

**Controls in place:** `html/template` escaping everywhere (the only `template.HTML` values are constant markers and the escaping notes renderer); no inline scripts or `hx-on` (test-enforced) so a strict CSP is possible; `privateWriter` marks protected responses `private` and `Vary: Cookie`; profile and invite pages set `Referrer-Policy: no-referrer`; share cards and profile covers carry their own CSP.

**Gaps:**

- **T11 (Medium in Open mode, Low otherwise). No framing protection or CSP on normal pages.** Pages send no `X-Frame-Options` or `frame-ancestors`. In Open mode any site can frame Allister and trick the user into clicks on one-button actions (such as "Clear", "Log out everywhere" or a bulk action); POSTs from inside the frame are same-origin, so the CSRF check passes. In locked modes the `Lax` cookie isn't sent to cross-site frames, but a same-site sibling app can still frame it. Fix: send `Content-Security-Policy: frame-ancestors 'none'` and `X-Frame-Options: DENY` on every response, plus `X-Content-Type-Options: nosniff` and `Referrer-Policy: same-origin`. A full `default-src 'self'` CSP is the next step once the htmx and appearance CSS paths are checked with it. **Status:** fixed: `securityHeaders` in `internal/web/headers.go`.
- **T12 (Low). Tokens in URLs.** The calendar token is a query parameter and the profile/invite tokens are path segments, so they land in reverse-proxy access logs and browser history. Calendar apps need this form; document "treat proxy logs as secret" and make "New link" prominent. Pages that link out already use `no-referrer`. **Status:** accepted, documented under Known limitations in `docs/usage.md`.

## Area 6: Secrets at rest and backups

- **T13 (Low). Third-party secrets and calendar tokens are stored in plain text** in the settings table (they must be usable without the user present). Anyone with the volume has them. They are excluded from backups and never rendered. Accept; document in `SECURITY.md` that the data volume holds secrets. Optionally hash calendar tokens (the Security page would then show the link only once, like invites). **Status:** accepted, documented under Known limitations in `docs/usage.md`.
- **T14 (Low). Local automatic backups are unencrypted.** Only remote uploads use the backup password. `BACKUP_DIR` is often a synced or NAS folder. Offer "encrypt local copies too" with the same password. **Status:** accepted for now, documented: encrypting local copies would touch retention, the safety backup before a replace and the local listing; use disk encryption or an encrypted upload target meanwhile.

## Area 7: Availability

- **T15 (Low). No `ReadTimeout`/per-request body deadline.** `ReadHeaderTimeout` (10 s) and `IdleTimeout` are set, but a slow client can hold a connection open for a long upload body. Large restores need a generous limit, so set a deadline per route (for example with `http.ResponseController.SetReadDeadline` in the upload handlers) rather than globally. **Status:** fixed: `bodyDeadline` sets a read deadline on requests with a body (5 minutes, an hour under `/settings/backup/restore`).
- Jobs, imports and notifications are queued per user with caps (notification queue of 100, paced imports), so one user's work doesn't starve others' delivery. No change needed.

## What's out of scope

The admin as an attacker; a compromised host or container runtime; supply chain and CI (covered by pinning, Dependabot, govulncheck, CodeQL, Trivy, gitleaks; see `docs/ci.md`); physical access to devices with a live session.

## Prioritised fixes

| # | Fix | Findings | Status |
|---|---|---|---|
| 1 | Restrict user-chosen outbound targets (notify, WebDAV, S3) for non-admin users to public addresses with the dial-time check, with `ALLISTER_PRIVATE_TARGETS=all` as the admin's switch | T9, T10 | Done (PR #72, `internal/netguard`) |
| 2 | Send `frame-ancestors 'none'`, `X-Frame-Options: DENY`, `nosniff` and `Referrer-Policy` on every response | T11 | Done |
| 3 | Warn about Open mode when reachable beyond localhost (startup log and an in-page banner); document a loopback-only Compose binding for proxy setups | T3 | Done |
| 4 | Cross-user IDOR integration test over every id-taking `Library` method | T1 | Already covered (`TestScopeTableCoversEveryIDMethod`) |
| 5 | Per-user storage caps (restore size, covers and fonts bytes), admin-configurable | T7 | Partly done (free-space guard; no per-user quotas) |
| 6 | Extend `publicIP` with NAT64, 6to4, benchmarking and reserved ranges | T10 | Done (PR #72, `netguard.Public`) |
| 7 | Absolute session lifetime; `__Host-` cookie name over https | T4, T5 | Done |
| 8 | Sniff downloaded covers instead of trusting `Content-Type` | T8 | Done in PR #77 |
| 9 | Concurrency cap on password hashing | T6 | Done |
| 10 | Per-route read deadlines on upload handlers | T15 | Done |
| 11 | Optional local backup encryption; hashed calendar tokens; document that the volume holds secrets and that proxy logs hold link tokens | T12, T13, T14 | Docs done; local backup encryption and hashed calendar tokens not done |

## Targets for the dynamic scan (OWASP ZAP)

- **Unauthenticated surface** in Password/Accounts mode: `GET/POST /login` (with `next=`), `POST /logout`, `GET/POST /invite/{token}`, `GET /p/{token}`, `/p/{token}/{plugin}`, `/p/{token}/covers/{name}`, `GET /calendar.ics?token=`, `/appearance.css`, `/static/`, `/healthz`, the manifest and icons. Everything else should answer 303 to `/login` or 401.
- **Authenticated** (cookie `allister_session` from `POST /login`, as a non-admin user in Accounts mode): `/settings/notify/target` + `/settings/notify/test` and `/settings/backup/target` + `/settings/backup/test` (T9), the import uploads (`/settings/import`, `/settings/plugins/{id}/import/{importer}`), `/settings/backup/restore`, font and cover uploads, and list routes with query filters (`/{plugin}?q=...&f.<field>=...`).
- **Admin routes as a non-admin** should all be 404: `/settings/users*`, `/settings/security/{enable,disable,accounts,accounts/off}`, `/settings/backup/cleanup`.
- **Expected alerts:** missing anti-CSRF tokens (by design: Fetch Metadata and Origin checks), and until fix 2 lands, missing framing and content-type headers.
