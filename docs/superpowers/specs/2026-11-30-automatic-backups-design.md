# Automatic backups with off-site copies (design, 2026-11-30, approved)

Part 1a of issue #37 ("Running it"). The other parts (image cleanup,
notifications, home-screen app) follow as their own projects.

## Intent

Today a backup exists only when the owner clicks download in Settings >
Backup. The owner wants backups that keep the library safe from:

- a bad restore,
- a mistaken bulk change,
- a dying disk,
- the data volume being deleted.

The last two mean a copy must live off this machine: "shoving that data
somewhere else, Google Drive or some self-hosted alternative".

## Goals

- **Scheduled backups**, configured in Settings > Backup: off by default;
  daily or weekly (a weekday) at a time of day in the configured time zone;
  a "Back up now" button runs one at once.
- Each run writes the **existing universal backup** (today's format,
  currently 5, the same file as the download) to a **local backup folder**
  that is its own mount, `BACKUP_DIR` (default `/backups`), separate from
  `/data`. The owner can point it at a NAS share or a folder that a sync
  tool (Nextcloud, Syncthing, Google Drive's desktop app, rclone) copies
  elsewhere.
- **Built-in upload** (owner chose B) to one remote target, configured in
  Settings > Backup:
  - **WebDAV** (Nextcloud, ownCloud, Seafile, Synology, Hetzner Storage
    Box): URL of a folder, user name, password;
  - **S3-compatible** (Backblaze B2, Wasabi, MinIO, AWS): endpoint, region,
    bucket, optional prefix, access key ID, secret key.
  Each scheduled or manual run uploads its file after writing it locally.
- **Retention**: keep the newest N backups (default 7, 1 to 365), applied
  locally and on the remote separately, after a successful new backup, and
  only to files Allister named (never anything else in the folder or
  bucket).
- **Optional encryption of uploaded copies** (owner: fine): a backup
  password set in Settings; when set, the uploaded copy is encrypted with
  it; local copies stay plain zips. Off by default. Restore accepts an
  encrypted file and asks for the password.
- **Status** on Settings > Backup: the last run (time, local file and
  size, upload result), the next run, and the last error in plain words.
  A test button checks the remote target (writes and deletes a small
  file) and reports the result.
- Remote credentials and the backup password are stored like source
  credentials: never shown again after saving (only "set" / "replace"),
  never logged, never in a backup.
- **"Replace with this backup" restore mode** (owner decision after the
  builder check). Today's restore only adds (existing items are skipped),
  so a backup could not undo a mistaken bulk change or a bad restore. A
  second restore option, after a confirmation that names what goes,
  replaces the whole library with the backup's content: items, entries
  (runs, notes, own tags, events), series, custom lists, aliases,
  dismissed duplicates and the progress-upgrade record. Kept as they are:
  source credentials, plugin settings, appearance, the backup settings and
  secrets; the General settings the backup carries (time zone, list
  paging) take the backup's values (Claude's call: replace means "go back
  to that state"). **Before it changes anything it writes a safety
  backup** (`allister-backup-YYYYMMDD-HHMMSS-before-replace.zip`) to the
  backup folder; it is not uploaded and not counted by retention (Claude's
  call: the owner deletes it). Images that only the replaced library used
  stay on disk (the image cleanup, part 1b, removes them). The library
  data is replaced in one database transaction; if the backup cannot be
  read or validated, nothing is changed.

## Non-goals

- Google Drive built in (OAuth app, consent screen, expiring tokens).
  Google Drive is covered through the local folder and its desktop app or
  rclone on the host (owner chose B over C).
- Restoring directly from the remote target (download the file from the
  provider and use the existing restore).
- More than one remote target at a time; per-target schedules.
- Notifications about failed backups (part 1c will send them; this part
  records the failure for it).
- Encrypting local copies; changing the backup format.
- Restoring only part of a backup (one plugin, one list) in replace mode.

## Anti-goals

- A backup run that deletes old backups when the new one failed, or that
  deletes any file it did not name.
- A credential or the backup password in a page, a log line, an error
  message or a backup.
- A half-written file that looks like a good backup (local or remote).
- A run that blocks the app or the job queue for other work longer than
  writing the zip takes.

## Constraints

- No new Go dependencies: WebDAV (PUT, PROPFIND, DELETE, MKCOL where
  needed) and S3 (Signature Version 4 over net/http) are written with the
  standard library (Claude's call: the project pins everything and keeps
  dependencies minimal). Encryption uses the standard library too (see
  below).
- Settings keys `backup.*` (schedule, keep count, target type and its
  non-secret fields); secrets under the same rules as `source.<id>.<field>`
  (Claude's call: `backup.secret.<field>`, stored and masked exactly as
  source credentials are).
- Runs do **not** use the job queue (Claude's call after the builder
  check: the queue has one worker, and an upload of hundreds of MiB would
  hold up syncs and imports). A backup runner of its own (like the import
  runner) computes the next run from the settings, runs one backup at a
  time, and keeps its state (last result, a pending upload) in the
  database, so a restart resumes: an upload a restart interrupted is
  retried at the next start, and a run missed while the app was down runs
  once at the next start. "Back up now" starts at once unless a run is
  going.
- Text hygiene for every setting; https only for WebDAV and S3 endpoints,
  except an `http://` URL to a private address (a LAN NAS), which the
  owner must tick "allow plain http on my network" for (Claude's call).
- No media words in core; no inline scripts; colour tokens only.
- One migration only if needed (next number 00024), e.g. for the runner's
  state; settings need none.

## Approaches

- **A. A separate backup folder only.** Simplest, no credentials, works
  with any cloud through a sync tool on the host; the owner sets up the
  off-site part outside Allister.
- **B. A plus built-in WebDAV and S3 upload (chosen by the owner).**
  Covers nearly every self-hosted and paid storage without a tool on the
  host; the local folder still works with anything.
- **C. Built-in Google Drive.** OAuth app, consent screen and expiring
  refresh tokens for one provider: fragile; Drive is reachable through A.

## How it works (decided parts)

### Run

1. Write the backup to `BACKUP_DIR/allister-backup-YYYYMMDD-HHMMSS.zip.part`,
   then rename it to `.zip` (a crash leaves only a `.part`, which the next
   run removes).
2. If a target is set: upload (encrypted when a password is set) under the
   same name (`.zip`, or `.zip.enc` when encrypted), to a temporary name
   first where the protocol allows (WebDAV: upload then MOVE; S3: a single
   PUT is atomic).
3. Only after both steps succeeded for their side, apply retention on that
   side. A failed upload keeps the local file and the remote's old files.
4. Record the result for the status display (and later notifications).

A run never overlaps another; "Back up now" while one runs is refused with
a message.

### Encryption (Claude's call)

Standard library only: the key is derived from the password with
PBKDF2-HMAC-SHA256 (600,000 iterations, random 16-byte salt); the zip is
encrypted with AES-256-GCM in 64 KiB chunks (each chunk authenticated,
with its index and a final-chunk flag bound in, so truncation and
reordering are detected). A small header names the format and version.
`docs/usage.md` documents the layout so the file can be decrypted
without Allister. The restore form accepts `.zip.enc` and asks for the
password; a wrong password or a damaged file is refused before anything is
restored.

### Docker

`docker-compose.yml` gets a second volume for `/backups` with a comment
that it should point at another disk or a synced folder for off-site
safety. The container keeps running as it does today (root, distroless);
the image only ships an empty `/backups` directory (Claude's call: no
change of user, so existing volumes keep working).

## Left to the builder

- Exact settings form layout and wording within the existing styles.
- The S3 path style (path-style vs virtual-hosted) default and option.
- How the status is stored (settings keys or a small table).
- Timeouts and retry of uploads within a run (a failed upload is retried
  at the next run, not in a loop).
- Splitting into reviewable, green commits. Suggested order: backup
  runner with local scheduled backups and retention; replace-mode restore
  with the safety backup; encryption and encrypted restore; WebDAV; S3;
  status and test button; docs and CHANGELOG.
