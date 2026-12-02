# Optional password lock (design, 2026-12-02)

Issue #33, project 1 of 2. Project 2 (several users with their own lists
that can see each other's, login screen with usernames, optional
registration and invite links) follows right after with its own design;
this project lays its foundation.

## Intent

The owner may share Allister with friends later, but only if that comes
about. Until then Allister must stay as it is: open, no login. The admin
can choose to lock a single-user instance with just a password (owner),
for example before exposing it beyond the home network. Usernames and
passwords only, never emails (owner).

## Goals

- **Access mode** in Settings > Security: **Open** (default; exactly
  today's behaviour, no login page, no cookie) or **Password**. Switching
  to Password asks for the new password twice; while Password is active,
  changing the password or switching back to Open asks for the current
  password.
- **Login page** in Allister's own look: one password field, "Log in";
  after login the user returns to the page they asked for (a same-site
  path only). Every other request without a valid session gets a redirect
  to the login page (a page), or 401 (htmx requests get `HX-Redirect` to
  the login page; non-page endpoints such as JSON/exports 401).
- **Sessions:** a random token in an `HttpOnly`, `SameSite=Lax` cookie
  (`Secure` when the request came over https, including via a proxy that
  says so), stored hashed in the database with the user id it belongs to;
  90 days, renewed on use (sliding), so the home-screen app stays logged
  in. **Log out** (this device) and **Log out everywhere** (all sessions).
  Changing the password ends every other session.
- **Always open:** `/healthz` (still exactly `ok`), the icons and manifest
  (`publicPaths`), static assets, the login page itself.
- **Calendar feed:** in Password mode `/calendar.ics` needs a secret token
  in the URL (`/calendar.ics?token=…`); Settings shows the subscription
  link with Copy and "New link" (the old one stops working). In Open mode
  the plain URL keeps working.
- **Guessing protection:** after 5 failed logins from one client address
  within 15 minutes, further attempts from it wait (answered "Too many
  attempts, try again in N minutes") until the window passes; every failed
  login is logged with the address (never the password). A correct
  password does not bypass an active wait.
- **Lockout recovery:** starting Allister with `ALLISTER_RESET_ACCESS=1`
  switches back to Open and ends all sessions (logged loudly); documented.
- **Foundation for project 2:** a `users` table exists with the admin as
  user 1 (no username needed in this mode); sessions and calendar tokens
  belong to a user id; the login page and middleware are written so a
  username field and more users slot in.

## Non-goals

- Several users, usernames, registration, invites, per-user data (project
  2).
- Trusting a reverse proxy's user header (possible later extra).
- Two-factor login, passkeys, email of any kind.
- A read-only mode for visitors.

## Anti-goals

- Any change for an Open instance (no new page, cookie, redirect or
  header behaviour) — the default stays exactly as today.
- A password, password hash or session token in a log line, page, error,
  backup or export.
- Locking out the phone app: a session that silently expires while used
  daily.
- Breaking `/healthz`, the icons/manifest, or the calendar subscription
  without a clear way to get the new link.

## Constraints

- Standard library only: password hash with `crypto/pbkdf2` (SHA-256,
  600 000 iterations, 16-byte random salt, stored with its parameters so
  they can be raised later), constant-time compare; tokens from
  `crypto/rand` (32 bytes), stored as SHA-256.
- The existing cross-origin protection stays and also covers the login
  and logout forms.
- One migration (next 00028): `users` (id, username nullable unique,
  password hash, created_at), `sessions` (token hash, user id FK cascade,
  created_at, last_seen_at, expires_at, user agent label), and the access
  mode/calendar token in settings or a small table (builder's call).
- The backup does not contain users, sessions or the access mode:
  restoring a backup never changes who can log in (Claude's call).
- No inline scripts/styles; colour tokens only; no media words in core.

## Approaches

- **A. Allister's own login page and sessions (chosen by the owner).**
  Works with the installed phone app, real logout, reused by project 2.
- B. HTTP Basic auth: tiny, but poor with the installed app, no real
  logout, nothing reusable for project 2.
- C. Trust a reverse proxy's user header: only helps with an auth proxy;
  could be added later alongside A.

## Claude's calls (for the owner to check)

- Session length 90 days sliding; "last used" shown per session in
  Settings > Security with a device label from the user agent, each with
  "Log out".
- Throttle: 5 failures per client address per 15 minutes; the address is
  the connection's, or, when the request comes from a configured trusted
  proxy (`TRUSTED_PROXIES`, empty by default), the rightmost
  `X-Forwarded-For` address that is not itself a trusted proxy (the
  leftmost entries are client-controlled behind appending proxies).
  IPv6 clients are throttled per /64.
- Minimum password length 8, no other rules.
- Notifications, background jobs and scheduled backups keep running while
  locked (they are not requests).

## Builder-check answers (Claude's calls)

- **Where the password lives.** The migration creates user 1 (username
  NULL, password hash NULL). The access mode is a setting
  (`access.mode` = `open` | `password`). Switching to Password stores the
  hash on user 1. Switching back to Open (with the current password) or
  the reset variable clears the hash and ends all sessions; a later switch
  to Password asks for a new password.
- **Switching on.** The person who switches to Password gets a session at
  once (no trip to the login page) and stays on Settings > Security.
- **Password change / log out everywhere.** A password change keeps the
  current session and ends all others. "Log out everywhere" ends all
  sessions including the current one and lands on the login page.
- **Calendar token.** One token per user, created when Password mode is
  switched on and shown in a notice right then ("Calendar apps need the
  new link: …") and on Settings > Security; "New link" replaces it.
  Switching to Open deletes it and the plain URL works again. The token
  travels only in the query string; Allister logs no request URLs (check;
  if any log line includes a query, redact `token`). Existing
  subscriptions break at the moment of switching on, which the notice
  says.
- **Client address and throttle.** `TRUSTED_PROXIES` is a comma-separated
  list of IPs or CIDRs. Without it, the connection's address counts; when
  a request carries `X-Forwarded-For` from an untrusted address, Settings
  > Security shows a warning that the login throttle sees every visitor
  as the proxy and how to set `TRUSTED_PROXIES`. The throttle is in
  memory, per address only (a restart clears it; acceptable for a
  single-user lock); no global limit.
- **Page vs non-page.** One rule: htmx requests (`HX-Request: true`) get
  200 with `HX-Redirect` to the login page; any other GET or HEAD whose
  `Accept` includes `text/html` gets a 303 to the login page with
  `?next=` (the path and query, same-site check: must start with `/`,
  not `//` or `/\`); everything else (POSTs, downloads, JSON, exports,
  images, the calendar feed without a valid token) gets 401 with a short
  text body. A POST never resumes after login.
- **Login POST and cross-origin.** The existing cross-origin check applies
  unchanged to the login and logout POSTs (no session needed for it; it
  checks origin, as for every POST). Reuse an existing same-site path
  helper if one exists (the mark-watched `return` field has one).
- **Public vs protected.** Public: `/healthz`, `publicPaths`, `/static/*`
  (CSS, JS, fonts — no user data), `/login`. Protected: everything else,
  including covers, people images and all other stored images (user
  data), stats, exports and backups. There are no inbound routes for
  other services (notifications only send).
- **Reset variable.** `ALLISTER_RESET_ACCESS=1` acts on every start while
  set (sets Open, clears the hash, sessions and calendar token, logs a
  warning each time); the docs say to remove it after use, and Settings >
  Security says "reset by ALLISTER_RESET_ACCESS; remove it to lock again"
  while it is set, and refuses to switch to Password.
- **Restore.** A restore never touches users, sessions, the access mode or
  the calendar token; a fresh instance restored from a backup is Open.

## Left to the builder

- Where the middleware sits in `internal/web` (wrapping the mux next to
  the cross-origin check), the settings page layout, the login page copy,
  storage of the access mode and calendar token, how expired sessions are
  pruned, tests (open mode unchanged byte for byte on a sample of pages,
  every protected route redirects/401s, public paths stay open, throttle,
  reset variable, password change ends other sessions, calendar token,
  cookie flags, no secret in logs).
