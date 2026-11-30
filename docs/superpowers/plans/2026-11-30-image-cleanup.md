# Image Cleanup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A daily sweep (and a button) deletes images in `covers/` that nothing references and that are at least 24 hours old.

**Architecture:** `covers.Sweep` (pure file logic with an injected reference check and clock); a small loop in `cmd/allister/main.go`; the web restore mutex becomes a shared lock passed in `web.Deps`; status in settings.

**Tech Stack:** Go standard library, SQLite settings.

**Spec:** `docs/superpowers/specs/2026-11-30-image-cleanup-design.md`

## Global Constraints

- Only regular files directly in `covers/` whose names match the store's hashed pattern (`^[0-9a-f]{64}\.(jpg|png|webp|gif|avif)$` — check the extensions `internal/covers` actually writes and use exactly those); never follow symlinks; never touch subfolders.
- Grace period 24 hours by modification time. A reference-check error stops the sweep.
- No database transaction held while deleting.
- No media words in core; no inline scripts; colour tokens only.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Commits end with the session's attribution lines; agents do not push.

## Review Focus

1. A file referenced only by a person photo or a series cover survives (Task 1 `TestSweepKeepsReferencedFiles`).
2. A file younger than 24 h, a symlink, a non-matching name and a subfolder survive (Task 1 `TestSweepSkipsYoungAndForeign`).
3. A reference-check error deletes nothing after it (Task 1 `TestSweepStopsOnCheckError`).
4. A sweep never runs during a restore, and a restore never starts during a sweep (Task 2 `TestSweepAndRestoreShareTheLock`).
5. The button shows the result and the page shows the last automatic run (Task 2 `TestCleanupButtonAndStatus`).

---

### Task 1: Core sweep

**Files:** Create `internal/covers/sweep.go`, `internal/covers/sweep_test.go`.

**Interfaces:** Produces `type SweepResult struct { Removed int; Bytes int64 }`; `func Sweep(ctx context.Context, dir string, referenced func(ctx context.Context, name string) (bool, error), minAge time.Duration, now time.Time) (SweepResult, error)`; `const SweepMinAge = 24 * time.Hour`.

- [ ] Step 1: Failing tests `TestSweepRemovesUnreferencedOldFiles` (two old unreferenced files → removed, result counts files and bytes), `TestSweepKeepsReferencedFiles`, `TestSweepSkipsYoungAndForeign` (file 23 h old; symlink to an old unreferenced file; `notes.txt`; a subfolder with a matching name inside), `TestSweepStopsOnCheckError` (check fails on the 2nd file → error, files after it kept), `TestSweepMissingDir` (no folder → zero result, nil error).
- [ ] Step 2: RED; Step 3: implement; Step 4: GREEN + full suite; Step 5: commit `feat: sweep for unused images`.

### Task 2: Schedule, shared restore lock, button, status, docs

**Files:** Modify `cmd/allister/main.go`, `internal/web/server.go` (Deps), `internal/web/backup.go` (use the shared lock), `internal/web/backup_auto.go` or a new `internal/web/cleanup.go`, `internal/web/templates/backup.html`, `internal/settings/settings.go` (`CoverSweep` state get/set, key `covers.sweep`: time, removed, bytes, error), docs (`docs/usage.md`: the known-limitations line replaced by the new behaviour, route row; `CHANGELOG.md` Unreleased Added; `docs/handoff.md`: 1b done, next 1c notifications).

**Interfaces:** Consumes Task 1. Produces `web.Deps.RestoreLock *sync.Mutex` (shared; nil → the server's own mutex, as today), route `POST /settings/backup/cleanup` (TryLock the shared lock; busy → "A restore is running. Try again when it has finished."; else Sweep with `library.ImageReferenced`, store the result, redirect with "Removed N files (X MB)." or "No unused images."), the loop in main: first sweep 10 minutes after start, then every 24 h; TryLock — busy → skip this round; stops with the app context.

- [ ] Step 1: Failing tests `TestCleanupButtonAndStatus` (old unreferenced file removed, notice shown, last run on the page), `TestSweepAndRestoreShareTheLock` (lock held → button refused and nothing removed), a settings round-trip test.
- [ ] Step 2: RED; Step 3: implement; Step 4: GREEN + full suite, vet, gofmt, lint; Step 5: commits `feat: daily cleanup of unused images` and `docs: image cleanup`.
