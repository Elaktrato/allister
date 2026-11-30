# Automatic Backups Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Scheduled backups into a separate `/backups` folder with retention, optional upload to WebDAV or S3 (optionally encrypted), a "Replace with this backup" restore mode with a safety backup, and status in Settings > Backup.

**Architecture:** A new core package `internal/autobackup` holds the runner (schedule, local write, retention, upload, state), the encryption (`crypt.go`) and the two targets (`webdav.go`, `s3.go`), all on the standard library. It calls the existing `backup.Write`. Replace mode is a new `backup.Options.Replace` path plus a library wipe. The web layer adds settings forms, status and the restore option. `cmd/allister/main.go` wires the runner.

**Tech Stack:** Go 1.27.4 standard library only (net/http, crypto/aes, crypto/cipher, crypto/pbkdf2, crypto/hmac, crypto/sha256), SQLite, htmx templates.

**Spec:** `docs/superpowers/specs/2026-11-30-automatic-backups-design.md`

## Global Constraints

- No new Go dependencies (go.mod require list unchanged).
- No media words in core; no inline scripts or styles; colour classes only from `internal/appearance/tailwind-map.json`.
- Secrets (target passwords, S3 secret key, backup password) stored like source credentials, shown only as "set", never logged, never in a page, error or backup.
- Local file names `allister-backup-YYYYMMDD-HHMMSS.zip` (UTC), safety backup `allister-backup-YYYYMMDD-HHMMSS-before-replace.zip`; uploaded name `.zip`, or `.zip.enc` when encrypted. Retention touches only names matching `^allister-backup-\d{8}-\d{6}\.zip(\.enc)?$` (never `.part`, never `-before-replace`).
- Keep count default 7, allowed 1–365. Schedule off by default; daily, or weekly on a weekday, at HH:MM in the configured time zone.
- Retention runs per side only after that side's new backup succeeded.
- https only for targets, except `http://` to a private/loopback address with the "allow plain http on my network" box ticked.
- Encryption: PBKDF2-HMAC-SHA256, 600000 iterations, 16-byte random salt, AES-256-GCM in 64 KiB chunks with the chunk index and a final-chunk flag bound into each nonce/additional data; header names format and version.
- `BACKUP_DIR` env, default `/backups`. Container stays root; the image ships an empty `/backups`.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues.

## Review Focus

1. **A run that fails half-way** (disk full writing the zip, upload error) leaves the previous backups on both sides untouched and no `.zip` that is incomplete (Task 2 `TestRunFailureKeepsOldBackups`, Task 6 `TestUploadFailureKeepsRemote`).
2. **Replace with a damaged or wrong-format archive** changes nothing and still leaves the safety backup (Task 3 `TestReplaceRefusesBadArchiveUnchanged`).
3. **A wrong backup password or a truncated `.zip.enc`** is refused before anything is restored (Task 4 `TestDecryptWrongPasswordAndTruncation`, Task 7 `TestRestoreEncryptedWrongPassword`).
4. **A restart in the middle of an upload** retries that upload at the next start (Task 6 `TestPendingUploadRetriedOnStart`).
5. **A secret** never appears in the settings page HTML, an error shown to the user, or a log line, even when the target answers with an error that echoes the request (Task 7 `TestBackupSecretsNeverShown`).

---

### Task 1: Settings for automatic backups

**Files:** Modify `internal/settings/settings.go`; Test `internal/settings/settings_test.go`.

**Interfaces:**
- Produces: `type BackupConfig struct { Enabled bool; Weekly bool; Weekday time.Weekday; Hour, Minute int; Keep int; Target string /* "", "webdav", "s3" */; WebDAVURL, WebDAVUser string; S3Endpoint, S3Region, S3Bucket, S3Prefix, S3AccessKey string; S3PathStyle bool; AllowHTTP bool }`; `func (s *Store) BackupConfig(ctx) (BackupConfig, error)` (defaults: Keep 7); `func (s *Store) SetBackupConfig(ctx, BackupConfig) error` (validates: Keep 1–365, Hour 0–23, Minute 0–59, Target known, URLs https or http+AllowHTTP, single-line text); secrets: `func (s *Store) BackupSecret(ctx, field string) (string, error)`, `SetBackupSecret(ctx, field, value string) error`, `ClearBackupSecret(ctx, field string) error` with fields `"webdav_password"`, `"s3_secret_key"`, `"password"` (keys `backup.secret.<field>`); state: `func (s *Store) BackupState(ctx) (BackupState, error)`, `SetBackupState(ctx, BackupState) error`, `type BackupState struct { LastRun time.Time; LastFile string; LastSize int64; LastError string; Upload string /* "", "ok", "failed", "pending" */; UploadError string; PendingUpload string }` (stored as JSON under `backup.state`). Keys `backup.config` (JSON) — Ruling: no migration needed.

- [ ] Step 1: Failing tests `TestBackupConfigDefaultsAndValidation` (defaults Keep 7, Enabled false; Keep 0 and 366 refused; Target "ftp" refused; `http://` URL refused unless AllowHTTP; round trip), `TestBackupSecrets` (set, read, clear; unknown field refused), `TestBackupStateRoundTrip`.
- [ ] Step 2: Run `CGO_ENABLED=0 go test ./internal/settings/ -run Backup -count=1`; FAIL.
- [ ] Step 3: Implement following the source-credential helpers' patterns (text hygiene, error types).
- [ ] Step 4: PASS; full suite.
- [ ] Step 5: Commit `feat: settings for automatic backups`; push.

### Task 2: Backup runner with local backups and retention

**Files:** Create `internal/autobackup/runner.go`, `internal/autobackup/schedule.go`, `internal/autobackup/local.go`; Tests alongside; Modify `cmd/allister/main.go` (wire, `BACKUP_DIR`).

**Interfaces:**
- Consumes: Task 1 config/state; `backup.Write(ctx, w, lib, plugins, coversDir, app, general, now)`.
- Produces: `func NextRun(cfg settings.BackupConfig, last, now time.Time, loc *time.Location) (time.Time, bool)` (false when disabled; a missed run whose slot passed after `last` returns `now`); `type Deps struct { Dir string; Settings *settings.Store; Write func(ctx context.Context, w io.Writer, now time.Time) error; Upload Uploader /* nil until Task 6 */; Now func() time.Time; Location func(ctx context.Context) *time.Location; Logf func(string, ...any) }`; `func New(d Deps) *Runner`; `func (r *Runner) Run(ctx context.Context)` (loop until ctx done; waits until NextRun, re-reads settings when `Reschedule()` is called); `func (r *Runner) BackupNow(ctx context.Context) error` (returns `ErrRunning` while one runs; otherwise runs synchronously in a goroutine-safe way and returns when the local file is written — upload continues in the background); `func (r *Runner) Reschedule()`; `func (r *Runner) Running() bool`; `func (r *Runner) WriteLocal(ctx context.Context, suffix string) (name string, size int64, err error)` (used by Task 3 with suffix `-before-replace`); `func pruneLocal(dir string, keep int) error`; `var ErrRunning`.

- [ ] Step 1: Failing tests: `TestNextRun` (table: disabled; daily 03:30 Europe/Berlin before/after the slot; weekly Sunday; DST change day keeps local 03:30; missed slot since last → now), `TestRunWritesLocalBackupAndPrunes` (fake Write; 9 runs with Keep 7 → 7 newest `.zip` remain; a `-before-replace` file, a `.part` older than this run's start is removed, and an unrelated `notes.txt` survive), `TestRunFailureKeepsOldBackups` (Write fails after writing bytes → no new `.zip`, `.part` removed, old files kept, state LastError set), `TestBackupNowRefusedWhileRunning`.
- [ ] Step 2: Run `CGO_ENABLED=0 go test ./internal/autobackup/ -count=1`; FAIL.
- [ ] Step 3: Implement (write `.part`, fsync, rename; prune only after success); wire in main.go with the web Deps (Task 7 adds the page).
- [ ] Step 4: PASS; full suite (guard: no media words).
- [ ] Step 5: Commit `feat: scheduled local backups with retention`; push.

### Task 3: "Replace with this backup" restore mode

**Files:** Modify `internal/backup/backup.go` (Options.Replace), `internal/library` (new `wipe.go`: `func (l *Library) WipeForReplace(ctx context.Context, tx *sql.Tx) error` or an equivalent that clears items, entries, runs, notes, own tags, events, series, lists, aliases, dismissed duplicates and the progress-upgrade record, but no settings), `internal/web/backup.go` + `templates/backup.html`; Tests in `internal/backup`, `internal/library`, `internal/web`.

**Interfaces:**
- Consumes: Task 2 `Runner.WriteLocal(ctx, "-before-replace")`.
- Produces: `backup.Options.Replace bool` — the archive is fully read and validated before the wipe; wipe and restore of library data run so that a refused or failing archive leaves the library unchanged (one transaction, or validate-all-then-wipe-and-restore inside one transaction); General settings the backup carries are applied (overwrite) in replace mode. Web: the restore form has a choice "Add to my library (default)" / "Replace my library with this backup"; replace needs a second confirm step naming what goes and keeps; before restoring it calls the safety backup (failure → refuse, nothing changed).

- [ ] Step 1: Failing tests: `TestReplaceRestoresExactly` (library with items A,B, entries, a list, a series; backup with C only → afterwards only C, lists/series from the backup; source credentials and plugin settings unchanged; time zone takes the backup's), `TestReplaceRefusesBadArchiveUnchanged` (corrupt zip / format 6 → error, library identical, safety backup file exists), web `TestRestoreReplaceNeedsConfirm` (first POST shows the confirm page; confirm POST writes the safety backup then replaces).
- [ ] Step 2: Run them; FAIL.
- [ ] Step 3: Implement.
- [ ] Step 4: PASS; full suite.
- [ ] Step 5: Commit `feat: replace-mode restore with a safety backup`; push.

### Task 4: Encryption of uploaded copies

**Files:** Create `internal/autobackup/crypt.go`; Test `crypt_test.go`.

**Interfaces:**
- Produces: `func Encrypt(dst io.Writer, src io.Reader, password string) error`; `func Decrypt(dst io.Writer, src io.Reader, password string) error`; `var ErrWrongPassword, ErrDamaged`; `func IsEncrypted(head []byte) bool` (magic `ALLISTER-ENC\x00` + version byte 1). Layout documented in the file comment (magic, version, salt 16, iteration count uint32, then chunks: 4-byte length + ciphertext; nonce = 4 random bytes from the header ‖ 8-byte chunk index; additional data = chunk index ‖ final flag).

- [ ] Step 1: Failing tests: `TestEncryptRoundTrip` (0 bytes, 1 byte, exactly 64 KiB, 200 KiB), `TestDecryptWrongPasswordAndTruncation` (wrong password → ErrWrongPassword; drop last chunk → ErrDamaged; swap two chunks → ErrDamaged; flipped byte → ErrDamaged), `TestEncryptedOutputHasNoPlaintext`.
- [ ] Step 2–4: RED, implement, GREEN.
- [ ] Step 5: Commit `feat: encryption for uploaded backups`; push.

### Task 5: WebDAV and S3 targets

**Files:** Create `internal/autobackup/target.go`, `webdav.go`, `s3.go`; Tests with `httptest` servers.

**Interfaces:**
- Produces: `type Target interface { Put(ctx context.Context, name string, r io.Reader, size int64) error; List(ctx context.Context) ([]string, error); Delete(ctx context.Context, name string) error }`; `func NewWebDAV(url, user, password string, hc *http.Client) Target` (PUT to `name.part` then MOVE with `Overwrite: T`; PROPFIND Depth 1 lists; DELETE); `func NewS3(endpoint, region, bucket, prefix, accessKey, secretKey string, pathStyle bool, hc *http.Client) Target` (SigV4 signing; single PUT with `x-amz-content-sha256: UNSIGNED-PAYLOAD`; ListObjectsV2 with prefix; DELETE); `func TestTarget(ctx context.Context, t Target) error` (put, list, delete `allister-test-<random>.txt`). Errors never include credentials or Authorization headers; HTTP error bodies are cut to 200 chars and stripped of control characters.

- [ ] Step 1: Failing tests: `TestSigV4KnownVector` (the AWS documented GET example signature), `TestWebDAVPutListDelete`, `TestS3PutListDelete` (path style and virtual-hosted), `TestTargetErrorsHideSecrets` (server echoes headers in a 403 body → error text has no password/secret/Authorization).
- [ ] Step 2–4: RED, implement, GREEN.
- [ ] Step 5: Commit `feat: WebDAV and S3 backup targets`; push.

### Task 6: Upload after each run, remote retention, resume

**Files:** Modify `internal/autobackup/runner.go`; Test `runner_upload_test.go`.

**Interfaces:**
- Consumes: Tasks 1, 2, 4, 5.
- Produces: after a successful local write, if a target is configured: state `PendingUpload = name`, Upload `"pending"`; upload (encrypted to `name.enc` when the backup password is set); on success prune remote by keep count (only matching names) and set Upload `"ok"`; on failure Upload `"failed"` with `UploadError` (no secrets) and keep remote files. `Run` retries a `PendingUpload` whose local file still exists once at start.

- [ ] Step 1: Failing tests: `TestUploadAfterRun` (fake target gets the file; remote pruned to Keep), `TestUploadEncryptedWhenPasswordSet` (name ends `.zip.enc`, Decrypt yields the local bytes), `TestUploadFailureKeepsRemote`, `TestPendingUploadRetriedOnStart`.
- [ ] Step 2–4: RED, implement, GREEN.
- [ ] Step 5: Commit `feat: upload backups to the remote target`; push.

### Task 7: Settings > Backup page: schedule, target, password, status, test, encrypted restore

**Files:** Modify `internal/web/backup.go`, `internal/web/server.go` (routes), `internal/web/templates/backup.html`, `internal/web/static/app.js` only if needed; Tests `internal/web/backup_auto_test.go`.

**Interfaces:**
- Consumes: Tasks 1–6 (`Runner.BackupNow`, `Reschedule`, `Running`, `TestTarget`, `Decrypt`, `IsEncrypted`).
- Produces routes: `POST /settings/backup/schedule`, `POST /settings/backup/target`, `POST /settings/backup/password` (set/clear), `POST /settings/backup/now`, `POST /settings/backup/test`; the page shows last run (time in the configured zone, file, size, upload result, error), next run, and "Back up now" (refused message while running). The restore form accepts `.zip.enc`: a password field; wrong password → 422 "The password does not match this backup." before anything is restored.

- [ ] Step 1: Failing tests: `TestBackupScheduleForm` (save → config stored, runner rescheduled; invalid → 422 with message), `TestBackupTargetFormAndTest` (httptest WebDAV; test button reports success; failure message), `TestBackupSecretsNeverShown` (after saving secrets, the page and the error of a failing test contain none of them), `TestBackupNow`, `TestRestoreEncryptedWrongPassword` and a successful encrypted restore.
- [ ] Step 2–4: RED, implement, GREEN.
- [ ] Step 5: Commit `feat: automatic backup settings and status`; push.

### Task 8: Docker, docs, changelog

**Files:** `Dockerfile` (empty `/backups` in the runtime image, `VOLUME /backups`), `docker-compose.yml` (volume `allister-backups:/backups` with the off-site comment), `docs/usage.md` (Settings > Backup, routes, encryption layout, replace mode), `README.md` (one or two lines, ≤150 total), `CHANGELOG.md` Unreleased (Added: automatic backups, uploads, encryption, replace restore), `docs/handoff.md` (1a done).

- [ ] Step 1: Write; `scripts/ci.sh hadolint`-relevant rules kept (pinned base images unchanged).
- [ ] Step 2: Full suite (docs tests), vet, gofmt, lint.
- [ ] Step 3: Commit `docs: automatic backups`; push.
