# Image cleanup (design, 2026-11-30, approved)

Part 1b of issue #37 ("Running it"). Small change.

## Intent

`DATA_DIR/covers/` holds every downloaded or uploaded image (item covers,
banners, trailer thumbnails, series covers, people's photos), named by
content hash and shared between rows. Changing or removing a cover in the
app already deletes the old file when nothing else uses it, but files left
by removed entries, re-matched items, merges, replace restores and
superseded downloads stay forever (a documented known limitation). Banners
make the folder grow faster. The owner wants it cleaned regularly.

## Goals

- A **daily automatic sweep** deletes files directly in `covers/` that no
  item (cover, banner, trailer thumbnail), series (cover) or person (photo)
  references (`library.ImageReferenced`).
- **Grace period: a file younger than 24 hours is never deleted** (a
  download or a restore writes the file before the row points at it).
- A **"Clean up unused images" button** in Settings > Backup runs a sweep at
  once and shows the result ("Removed 312 files (84 MB)."); the page also
  shows the last automatic sweep's result and time.
- The sweep **skips while a restore or replace runs** (it waits for the
  next day, or the button says "A restore is running. Try again when it has
  finished.").

## Non-goals

- Cleaning anything outside `covers/` (fonts, backups, tmp).
- Subfolders of `covers/` (none exist; ignored if any appear).
- A preview/dry-run list of the files to delete.

## Anti-goals

- Deleting a file any row references, or one written in the last 24 hours.
- Following symlinks or deleting non-regular files.
- A sweep that holds a database lock while deleting files.

## Approaches

- **Daily sweep plus a button (chosen):** catches every way a file gets
  orphaned, and the owner can run it on demand.
- Delete at each removal: misses re-matches, merges, restores and
  superseded downloads.
- Button only: the folder grows until the owner remembers.

## Decided parts

- Core function in `internal/covers` (no media words): it lists regular
  files directly in the folder, skips names that are not the hashed file
  pattern the store writes, skips files modified less than 24 h ago, asks
  the reference check per file (outside any transaction), and removes
  unreferenced ones, summing count and bytes. A reference-check error stops
  the sweep (nothing is deleted on doubt).
- Scheduling (Claude's call): a small background loop started in
  `cmd/allister/main.go` with the app's lifetime, first sweep 10 minutes
  after start, then every 24 hours; the last result (time, count, bytes,
  error) is stored in settings (`covers.sweep` JSON).
- The restore lock: the web server's restore mutex is shared with the
  sweeper (one lock object created in main), so a sweep and a restore never
  overlap.

## Left to the builder

- Exact names, the settings shape, wording within existing styles.
- Commits: core sweep with tests; scheduling, button, status; docs
  (usage.md known-limitations line becomes the new behaviour, CHANGELOG
  Unreleased, handoff: 1b done, next 1c notifications).
