# Notifications Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Push notifications to one target (Gotify, ntfy or webhook) for four switchable types: new releases, imports, failed syncs, failed backups.

**Architecture:** Core package `internal/notify` (Notifier with a bounded async queue, three senders, retry), settings in `internal/settings`, a release checker goroutine, hooks in the import runner, job queue and backup runner, a settings section in `internal/web`, wiring in `cmd/allister/main.go`.

**Tech Stack:** Go standard library only.

**Spec:** `docs/superpowers/specs/2026-12-01-notifications-design.md` (incl. its "Builder-check answers").

## Global Constraints

- No new Go dependencies; no media words in core (release text uses the kind's progress labels); no inline scripts; colour tokens only.
- Secrets (gotify token, ntfy token, webhook secret) like source credentials: shown only as "set", never logged/paged/in errors or backups; host change needs re-entry; each target type keeps its own fields and secret.
- https only, except http to a private/loopback address with "allow plain http on my network" (reuse `settings.ValidBackupURL` rules).
- Webhook: `POST`, `Content-Type: application/json`, body `{"event": "release"|"import"|"sync"|"backup"|"test", "title", "message", "time" (RFC 3339)}`, optional `X-Allister-Secret` header.
- Delivery: 3 attempts over about 10 minutes, then dropped with a log line and the "last delivery failed" note; queue bound 100, overflow drops the oldest.
- Migration `00024_notified_releases.sql` (next free number; check `internal/db/migrations`).
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Agents commit, never push.

## Review Focus

1. Turning release notifications on, or saving the first target, sends no old releases (Task 3 `TestReleaseCheckNoFloodOnEnable`).
2. A restart or a re-synced schedule never sends the same release twice (Task 3 `TestReleaseCheckOnce`).
3. A dead target never blocks a caller (import, job, backup) (Task 1 `TestNotifierNeverBlocks`).
4. A secret never appears in a page, log or error, even when the server echoes headers (Task 1 `TestSendersHideSecrets`, Task 2 `TestNotifySettingsSecretsNeverShown`).
5. A failed sync burst gives one digest per hour (Task 4 `TestSyncDigestOncePerHour`).

---

### Task 1: notify core and senders

**Files:** Create `internal/notify/notify.go`, `senders.go`, tests.
**Interfaces (produces):** `type Event struct{ Type, Title, Message string }` with `Type` one of `notify.Release, Import, Sync, Backup, Test` (string constants "release", "import", "sync", "backup", "test"); `type Target interface{ Send(ctx context.Context, e Event, at time.Time) error }`; `func NewGotify(url, token string, priority int, hc *http.Client) Target` (POST `/message` with `X-Gotify-Key`, JSON title/message/priority); `func NewNtfy(url, topic, token string, priority int, hc *http.Client) Target` (POST `<url>/<topic>`, `Title`, `Priority`, optional `Authorization: Bearer`); `func NewWebhook(url, secret string, hc *http.Client) Target` (contract above); `type Config interface{ Target(ctx) (Target, error); Enabled(ctx, typ string) bool }`; `func New(cfg Config, logf func(string, ...any), now func() time.Time) *Notifier`; `func (n *Notifier) Notify(e Event)` (non-blocking); `func (n *Notifier) Run(ctx)`; `func (n *Notifier) SendTest(ctx) error` (synchronous, ignores switches); `func (n *Notifier) LastDelivery() (time.Time, string)`. Error text scrubbing like `internal/autobackup` targets (reuse its approach).
- [ ] Tests: each sender's request shape against httptest; `TestNotifierNeverBlocks` (blocked target, 1000 Notify calls return at once, oldest dropped beyond 100); retry 3 attempts with injected sleep then drop + LastDelivery error; disabled type and no target → nothing sent; `TestSendersHideSecrets`. RED → implement → GREEN; commit `feat: notification core with Gotify, ntfy and webhook`.

### Task 2: settings and the settings section

**Files:** `internal/settings/settings.go`, `internal/web/notify_settings.go` (+ template section on the Settings page), `internal/web/server.go` routes, `cmd/allister/main.go` (construct Notifier, Run with app ctx).
**Interfaces:** settings `NotifyConfig{Target string /* "", "gotify","ntfy","webhook" */; GotifyURL string; GotifyPriority int; NtfyURL, NtfyTopic string; NtfyPriority int; WebhookURL string; AllowHTTP bool; Release, Import, Sync, Backup bool; ReleaseSince time.Time}`, secrets `notify.secret.{gotify_token,ntfy_token,webhook_secret}`, atomic `SetNotifyTarget`. Routes `POST /settings/notify/target`, `/settings/notify/types`, `/settings/notify/test`, `/settings/notify/clear`. Saving the first target or switching Release on sets `ReleaseSince = now`. Switches default on once a target is first saved.
- [ ] Tests: form validation and atomic save; host change needs the secret again; `TestNotifySettingsSecretsNeverShown`; test button result inline. Commit `feat: notification settings`.

### Task 3: release checks

**Files:** `internal/notify/releases.go` (or `internal/library` query + core checker), migration `00024_notified_releases.sql` (item_id FK cascade, season, number, notified_at; PK (item_id, season, number)), main wiring.
**Interfaces:** library `ReleasedBetween(ctx, from, to time.Time) ([]ScheduledEntry, error)` (active entries, airs_at in (from, to]); `MarkNotified(ctx, keys)`/`NotNotified(...)`, prune rows older than 90 days. Checker every 15 min, first tick 1 min after start; watermark `notify.release_watermark`; while the type is off the watermark still advances. Text: "<title>: <primary progress label> <n> is out" (season prefix when the schedule has seasons), several in one event.
- [ ] Tests: `TestReleaseCheckNoFloodOnEnable`, `TestReleaseCheckOnce` (restart + re-synced schedule), off period not replayed, grouping. Commit `feat: release notifications`.

### Task 4: hooks for imports, failed syncs, backups

**Files:** `internal/importer/runner.go` (on finished/failed), `internal/jobs/jobs.go` (on give-up after max attempts or partial give-up; not ErrPermanent), `internal/autobackup/runner.go` (run or upload failure), small interfaces so core packages do not import each other; main wiring.
**Interfaces:** each package gets an optional `Notify func(notify.Event)` (or an interface) in its deps; the sync digest lives in `internal/notify` (`func (n *Notifier) SyncFailed(itemTitle string)`: first call starts a 1 h timer, then one digest).
- [ ] Tests: import done/failed events with counts/reason, no event for an empty scheduled import; job give-up → digest; `TestSyncDigestOncePerHour`; ErrPermanent → no event; backup failure → event, retention note → none. Commit `feat: notifications for imports, syncs and backups`.

### Task 5: docs

`docs/usage.md` (Settings > Notifications, routes, webhook contract), `CHANGELOG.md` Unreleased, `docs/handoff.md` (1c done; next 1d PWA, then #36), README one line (≤150). Full suite; commit `docs: notifications`.
