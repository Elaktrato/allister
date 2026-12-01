# Notifications (design, 2026-12-01, approved)

Part 1c of issue #37 ("Running it"). Builds on automatic backups (1a) and
image cleanup (1b). Sequel alerts (#38) will reuse this delivery later.

## Intent

The owner wants Allister to push notifications to the phone instead of
having to open the app: new releases of what they are watching, and
anything that went wrong in the background. Gotify is what the owner uses;
ntfy and a plain webhook are alternatives. Email is out.

## Goals

- **Four notification types, each with its own on/off switch** (owner):
  1. **New release**: an airing (episode) of an entry whose display run is
     active (the same airings the calendar and the home page's Coming up
     show) whose time has passed: "<Title>: episode 12 is out" (season
     shown when the schedule has seasons). Releases found in one check
     are combined into one notification (Claude's call).
  2. **Import finished or failed**: the import's counts ("Imported 120,
     skipped 3, failed 1") or the reason it failed, for uploaded and
     account imports, scheduled ones included.
  3. **Sync failed for good**: a background job that gave up after its
     retries (sync of an item, schedule sync, refresh-from-source item).
     At most one notification per hour, listing the items (Claude's call:
     an outage does not flood the phone).
  4. **Backup or upload failed**: the plain-language error the Backup page
     shows (local write failure, upload failure, remote retention note is
     not a failure).
- **One delivery target at a time** (owner chose A): Gotify (server URL +
  application token, optional priority), ntfy (server URL + topic, optional
  access token, optional priority), or a webhook (URL; Allister POSTs JSON
  `{"event","title","message","time"}`; optional shared secret sent as a
  header). Configured in Settings, with a "Send test notification" button.
- Secrets (Gotify token, ntfy token, webhook secret) stored like source
  credentials: shown only as "set", never logged, never in a page, an
  error or a backup; changing the target's host requires re-entering the
  secret (as for backup targets).
- Delivery failures are retried a few times (Claude's call: 3 attempts
  over about 10 minutes) and then dropped with a log line and a "last
  delivery failed: …" note on the settings page; no backlog builds up.

## Non-goals

- Several targets at once or per-target type choices (option B; possible
  later without rework).
- Email, Apprise or other relays (option C).
- Notifications for planned, paused or completed entries, for movies'
  release dates, books, or sequels (#38 later).
- In-app notification inbox.

## Anti-goals

- The same release notified twice (restarts, re-synced schedules), or a
  flood of old releases when the feature is first switched on (only
  releases after the moment the type was enabled count).
- A secret in a page, log line, error or backup.
- A slow or dead notification server holding up imports, syncs, backups
  or the job queue.

## Constraints

- Standard library only (net/http, encoding/json); no new dependencies.
- No media words in core: the release text comes from the kind's progress
  labels ("episode" comes from plugin data, e.g. the primary progress
  label), never hard-coded.
- https only, except http to a private/loopback address with "allow plain
  http on my network" ticked (same rule as backup targets).
- One migration if needed (next 00024), e.g. for the "already notified"
  record of releases.
- No inline scripts; colour tokens only.

## Approaches

- **A. One target at a time (chosen by the owner).** Simple settings, like
  the backup target; covers Gotify directly; B can be added later.
- **B. Several targets with per-target types.** More flexible, about twice
  the work.
- **C. An outside relay (Apprise).** Many services, but another container
  and a dependency for the Gotify case.

## Decided parts

- A core package (`internal/notify`, no media words) with a `Notifier`
  that takes events `{Type, Title, Message}`, drops them when their type is
  off or no target is set, and delivers in its own goroutine with a small
  bounded queue (Claude's call: 100; overflow drops the oldest with a log
  line), so callers never block.
- Releases: a check every 15 minutes (Claude's call) over airings with
  `airs_at` between the last check and now for active entries; the last
  check time and the enable time are stored in settings; a release is
  notified once (record keyed by item, season, number).
- Hooks: the import runner on finish/fail; the job queue when a job of the
  listed kinds gives up; the backup runner when a run or upload fails.
- Settings page: a "Notifications" section in Settings (General or its own
  page — builder's choice within the existing layout) with the target,
  the four switches (all on by default once a target is set — Claude's
  call), the test button and the last delivery result.

## Builder-check answers (Claude's calls)

- **Release baseline.** One watermark: the time of the last release check.
  Turning the release type on, or saving a target for the first time, sets
  the watermark to now (no old releases). While the type is off, checks
  still advance the watermark without sending, so turning it back on never
  replays the off period. Releases whose delivery failed after its retries
  are not resent.
- **Release identity.** Notified once per (item id, season, number) in a
  small table (migration 00024) that keeps rows for 90 days. A re-synced
  schedule that moves an airing forward past the watermark is notified
  again only if its key was never notified. Deleting an item cascades its
  rows away; a run restart does not matter (the key has no run).
- **Missed time.** The check runs in its own goroutine (like the backup
  runner), every 15 minutes, first tick 1 minute after start. After a
  restart it covers the whole gap since the watermark, so releases that
  aired while Allister was down arrive late, once.
- **Sync give-ups.** Only jobs that exhausted their retries count (attempts
  ≥ the queue's maximum); immediate `ErrPermanent` failures (bad payloads,
  plugin mismatch) do not. The hour window is a delayed digest held in
  memory: the first give-up starts a 1-hour timer, the digest then lists
  the items by title (looked up when sent; "item <id>" if it is gone). A
  restart drops a pending digest (the jobs page still shows the failures).
- **Imports.** One notification when an import ends: finished (with the
  counts) or failed (with the reason). Paused or cancelled imports and
  per-row failures do not notify separately (the counts include them). A
  scheduled import with no rows at all does not notify.
- **Backups.** Every failed run or upload notifies, also when it repeats
  daily (a broken backup should not go quiet).
- **Target secrets.** Each target type keeps its own fields and secret;
  switching the type keeps the other type's stored values. Changing the
  host (scheme, host or port) of the selected type's URL needs the secret
  again, as for backup targets.
- **Test button.** Sends one message synchronously to the saved target,
  ignores the type switches, shows the result inline and does not change
  the "last delivery" note.
- **Webhook contract (fixed).** `POST` with `Content-Type:
  application/json`, body `{"event": "release" | "import" | "sync" |
  "backup" | "test", "title": "…", "message": "…", "time": "RFC 3339"}`;
  the optional secret is sent as `X-Allister-Secret: <secret>`.

## Left to the builder

- Exact payload formats for Gotify (`POST /message?token=` or header) and
  ntfy (`POST /<topic>` with `Title`/`Priority` headers), timeouts.
- The release check's storage shape; wording; layout.
- Splitting into reviewable commits. Suggested order: notify core and the
  three targets with tests; settings and the test button; release checks;
  hooks for imports, jobs and backups; docs and CHANGELOG.
