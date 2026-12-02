# Sequel alerts Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A weekly, paced re-check of the chain ends of completed entries that alerts once per sequel not in the library, through the existing notifications.

**Architecture:** AniList relations carry the sequel's status and start date in the relation summary's `Fields`; `internal/library` selects chain ends, lists missing sequels and records alerted ones (migration 00027); a job kind asks the source per chain end and fill-only appends relations; `internal/notify.SequelChecker` schedules weekly runs, detects completion and sends one message per run; Settings > Notifications gets the switch, "Check now" and the last-check line.

**Tech Stack:** Go standard library, existing `internal/jobs`, `internal/notify`, `internal/library`, htmx templates.

**Spec:** `docs/superpowers/specs/2026-12-01-sequel-alerts-design.md` (incl. "Builder-check answers").

## Global Constraints

- Relation kind compared is the normalised `sequel` only; no media words in core (`internal/guard`).
- One message per completed run; first completed run titled "N sequels you don't have yet", later runs "New sequel"; at most 20 listed, then "and N more".
- Every 7 days since the last completed run; first run 10 minutes after start when none recorded; switch off = no run, no requests.
- One request per chain end per run, paced by the existing queue; never faster than the source's pace.
- Fill-only: relations are appended, an existing relation only gains missing fields; nothing stored is changed or removed.
- Not alerted and not recorded: adult sequels while the plugin hides adult titles; sequels whose kind has no enabled plugin.
- Recorded when handed to the notifier; failed deliveries are not resent. The record is not in the backup.
- Migration `00027_notified_sequels.sql`; next becomes 00028 (AGENTS.md, handoff). No new dependencies. No inline scripts/styles; colour classes from `tailwind-map.json` only.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Agents commit, never push.

## Review Focus

1. A sequel reachable from two finished entries (e.g. a movie and season 1 both list season 2) alerts once (Task 2 `TestMissingSequelsDedupe`).
2. A chain whose sequel is already in the library as planned/paused/dropped is not asked again and never alerts (Task 2 `TestSequelChainEnds`).
3. A run interrupted by a restart completes after it (queued jobs survive) and sends exactly one message; if nothing was recorded as completed it is still the first run (Task 3 `TestSequelCheckerResumesAfterRestart`).
4. A sequel item that exists without an entry (entry removed earlier) counts as missing (Task 2 `TestMissingSequelsItemWithoutEntry`).
5. Switching "New sequel" off between run start and alert step sends nothing and records nothing (Task 3 `TestSequelCheckerSwitchedOffMidRun`).

---

### Task 1: AniList sequel data and fill-only relation fields

**Files:** `internal/plugins/anilist/client.go` (relations node query + struct), `internal/plugins/anime/mapping.go`, `internal/plugins/manga/mapping.go` (+ wherever manga/novel relations are filtered to `source`), `internal/library/fill.go` (relations), tests beside each.
**Interfaces (produces):** relation `Item.Fields` gains the plugin's own release-status field key and start-date field key (use the keys the kind's item fields already use for status and start date; a date with only year/month is stored as the field type allows) next to `type` and the adult flag; manga/novel items keep `sequel` and `prequel` relations; `fillMerged` for an existing relation (same kind, source, id) adds only keys missing from its stored `Fields`.

- [ ] Tests (RED first): `TestRelationCarriesStatusAndStart` (anime and manga mapping: node `status: NOT_YET_RELEASED`, `startDate {2027,4,0}` → mapped field values as the item fields would map them); `TestMangaKeepsSequels` (manga item with SEQUEL/PREQUEL/SIDE_STORY nodes → sequel, prequel kept; side story behaves as before); `TestFillRelationGainsMissingFields` (stored relation without status, incoming with status and changed title → status added, stored title unchanged, no relation removed); query golden/fixture updated if one exists.
- [ ] Implement; run package tests; commit `feat: sequel status and start date on relations`.

### Task 2: Library: chain ends, missing sequels, alerted record

**Files:** create `internal/db/migrations/00027_notified_sequels.sql`, `internal/library/sequels.go`, `internal/library/sequels_test.go`; update migration guard tests, AGENTS.md and `docs/handoff.md` next-number lines (00028).
**Interfaces (produces):**
- table `notified_sequels(source TEXT NOT NULL, source_id TEXT NOT NULL, notified_at TEXT NOT NULL, PRIMARY KEY (source, source_id))` (timestamp format as `notified_releases`).
- `type ChainEnd struct{ ItemID int64; PluginID string }`
- `func (l *Library) SequelChainEnds(ctx context.Context, pluginIDs []string) ([]ChainEnd, error)` — sourced items with an entry whose display run is Completed, in the given plugins, excluding items with a stored `sequel` relation whose target (source+id, or an alias/external id the way `ListedSourceIDs` resolves them) is an item with an entry.
- `type MissingSequel struct{ FromItemID int64; FromTitle string; PluginID, Kind, Source, SourceID string; Titles []plugin.Title; Fields map[string]plugin.FieldValue; Adult bool }`
- `func (l *Library) MissingSequels(ctx context.Context, pluginIDs []string) ([]MissingSequel, error)` — `sequel` relations of completed entries in those plugins whose target is not an item with an entry and not in `notified_sequels`; one row per target (first finished item by title wins); `PluginID` is the plugin that declares the target's kind and source (empty when none); `Adult` from the relation's adult flag.
- `func (l *Library) MarkSequelsNotified(ctx context.Context, keys [][2]string) error` (source, source_id pairs; idempotent).

- [ ] Tests (RED first): `TestSequelChainEnds` (completed S1 with S2 in library as planned → S1 excluded; completed S2 without S3 → included; active entry excluded; manual item excluded; alias match excludes); `TestMissingSequelsDedupe` (two completed items list the same sequel → one row); `TestMissingSequelsItemWithoutEntry`; `TestMissingSequelsIgnoresOtherKinds` (prequel/other/source never listed); `TestMarkSequelsNotified` (marked target no longer listed; idempotent); migration test (table exists, PK).
- [ ] Implement; full suite; commit `feat: find sequels missing from the library`.

### Task 3: Sequel check job and weekly checker

**Files:** create `internal/jobs/sequel_check.go` (+ test), `internal/notify/sequels.go` (+ test); modify `internal/notify/notify.go` (type `Sequel = "sequel"`), `internal/notify/config.go` (switch default on like the others), `cmd/allister/main.go` (register job, start checker).
**Interfaces:**
- Consumes Task 2's library calls; existing `jobs.SyncDeps`/source lookup as used by `RefreshItem`.
- `const KindSequelCheck = "sequel_check"`; payload `SequelCheckPayload{ItemID int64; PluginID string}`; handler asks the item's source `Details` once and calls `FillFromSource(ctx, itemID, plugin.ItemData{Relations: d.Relations}, nil, false)`; `ErrNotFound`/`ErrNotConfigured` → `ErrPermanent`; not in `SyncGiveUpItem` (no sync digest).
- `type SequelDeps struct{ Library sequelLibrary; Enqueue func(ctx, kind string, payload any) error; Pending func(ctx context.Context) (int, error) /* queued+running jobs of KindSequelCheck */; Settings; Notifier interface{ Notify(Event) }; Enabled func(ctx) bool; Plugins func(ctx) (enabled []string, hideAdult func(id string) bool); Now func() time.Time; Logf }`
- `func NewSequelChecker(d SequelDeps) *SequelChecker`; `Run(ctx)` (tick every minute); `CheckNow(ctx) error` (starts a run unless one is active); `Status(ctx) SequelStatus{LastRun time.Time; Asked, Found int; Running bool}`.
- Settings keys: `notify.sequel.run_started`, `notify.sequel.last_run`, `notify.sequel.last_asked`, `notify.sequel.last_found`.
- Run: when enabled and (no `last_run` and ≥10 min since process start, or `last_run`+7 days ≤ now) and none active → store `run_started`, enqueue one job per `SequelChainEnds(enabled plugins)`. Completion: `run_started` set and `Pending()==0` → alert step: `MissingSequels(enabled)`, drop adult-hidden and empty-`PluginID` rows, if switch still on and rows exist: one `Event{Type: Sequel}` (title "N sequels you don't have yet" when `last_run` empty, else "New sequel"; message lines "<from>: sequel <title> — <field label/value pairs of the target kind's defs present in Fields>", ≤20 then "and N more"), then `MarkSequelsNotified`; set `last_run`, counts, clear `run_started`.
- [ ] Tests (RED first): `TestSequelCheckJobAppendsRelationsOnly` (no other field changes); `TestSequelCheckerFirstRunDigest`; `TestSequelCheckerWeekly` (no run before 7 days, run after); `TestSequelCheckerOffMeansNoRequests`; `TestSequelCheckerSwitchedOffMidRun`; `TestSequelCheckerResumesAfterRestart`; `TestSequelCheckerHidesAdultAndDisabled` (not alerted, not recorded); `TestSequelCheckerNothingFoundSendsNothing`; message cap at 20.
- [ ] Implement; full suite; commit `feat: weekly sequel check with notifications`.

### Task 4: Settings: switch, Check now, last check

**Files:** `internal/web` notify settings handler + template, tests.
**Interfaces:** consumes `SequelChecker.CheckNow`/`Status`; the types form gains `sequel` (`1` when on); `POST /settings/notify/sequels/check` (same-origin; answers 303 back to `/settings/notify`, or the refreshed section for htmx; 409 note when a run is active or the switch is off); line "Last sequel check: <date> · asked N · found N" or "Running…" or "Not run yet".
- [ ] Tests (RED first): switch saved and shown; Check now starts a run (fake checker called) and is refused while running/off; status line variants; colour-class and CSP tests pass.
- [ ] Implement; commit `feat: sequel alert settings`.

### Task 5: Docs

`docs/usage.md` (Notifications: the fifth type, what counts, weekly cadence and cost, first-run digest, adult/disabled rules, webhook `event` `sequel`, the new route), `CHANGELOG.md` Unreleased, `docs/handoff.md` (#38 done; next #33 optional login; next migration 00028; deferred follow-ups), `docs/plugins.md` (relation `Fields` may carry the target's status and start date). README ≤150 lines. Commit `docs: sequel alerts`.
