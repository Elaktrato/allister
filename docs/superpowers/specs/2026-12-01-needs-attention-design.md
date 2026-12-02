# Needs attention (design, 2026-12-01, approved)

## Intent

The owner wants Allister to point out list entries with missing or
inconsistent data and to fix them in one sitting, row by row, without
opening each item's page. Checks against the source ("could be updated
from source") are out (owner): they cost an hour of paced requests on a
large library.

## Goals

- A **"Needs attention" page per plugin** (`/{plugin}/attention`), linked
  from the plugin's list header with a count (like "Possible duplicates",
  shown only when the count is above 0).
- Problems grouped by type, each row with its cover, title, what is wrong
  and the fix inline (owner approved the sketch):
  1. **Completed without a rating**: a rating select and Save.
  2. **Completed, but progress does not match the total**: the display run
     is Completed and its primary progress is below the known total:
     "Set to N of N" (progress = total), "Set total to M" (total field =
     progress, when the total field is editable), "Not completed" (status
     back to Active, as a correction of the display run).
  3. **Missing length**: an entry whose kind's stats time or units cannot
     be computed (the same condition the statistics page notes): inputs
     for the empty fields the kind's `Length`/`StatsDef` needs, and Save.
  4. **Missing total**: the primary progress track has a `TotalField` that
     is empty: an input and Save. (Merged with 3 when it is the same
     field; listed once.)
  5. **Missing cover**: no cover at all.
  6. **Missing year**: the kind has a year field and it is empty.
  Rows of 3–6 also offer **"Fill from source"** for sourced items: asks
  the item's source once (Details, plus People when the kind shows
  credits) and applies the existing fill-only rule (`FillFromSource`), then
  re-checks the row. Missing cover also offers the existing upload.
- Each fix **saves in place with htmx**; a fixed row disappears and the
  counters update (out-of-band swap of the counts only). A row whose fix
  did not resolve it (e.g. the source had nothing) stays with a short
  note.
- **"It's fine"** hides one problem of one entry for good (stored); a
  dismissed problem does not count anywhere. A Settings-free way to undo:
  a "Show hidden" toggle on the page lists dismissed rows with "Show
  again".
- Only entries in the owner's lists count (items without an entry are
  ignored). Disabled plugins have no page.

## Non-goals

- Checks against the source; descriptions, genres, tags, people as
  "missing data"; cross-plugin page (per plugin only, like duplicates);
  bulk "fix all" buttons.

## Anti-goals

- A fix that changes anything other than what its button says.
- Media words in core (problem labels come from field and progress labels
  of the kind); inline scripts; colours outside theme tokens.
- A page that is slow on a library of a few thousand entries (one pass
  over the list rows; no per-row source calls except on "Fill from
  source").

## Constraints

- Migration `00026_dismissed_attention.sql`: `(item_id FK items ON DELETE
  CASCADE, problem TEXT, dismissed_at)`, PK (item_id, problem). Backups
  carry it (format 7, older refuse; 1–6 restore) — Claude's call: same
  rule as dismissed duplicates.
- Writes go through the existing library calls (rating, progress, status
  correction of the display run, field save, cover) with their
  validation and event origins (`manual`).
- htmx rules from AGENTS.md (no focused-input swaps; out-of-band only for
  counts and links).

## Approaches

- **A. Computed on view, fixes as htmx row swaps, dismissals stored
  (chosen — the one sensible way).** Always current, no background work.
- B. A background scan storing a problems table: stale between scans and
  more moving parts.
- C. Extra filter presets on the existing list (e.g. "completed,
  unrated"): no per-problem fix controls, so it would not let the owner
  fix rows in place.

## Builder-check answers (Claude's calls)

- **Dismissal key** is the problem type: `rating`, `progress`, `length`
  (checks 3 and 4 merged), `cover`, `year`. A dismissal stays until "Show
  again"; it does not reset when the data changes.
- **Which run:** rating and progress checks and their fixes use the entry's
  display run (rating lives on runs; Save writes the display run's rating;
  "Not completed" corrects the display run's status). Cover and year are
  item data.
- **Kinds:** each row follows its own kind. A kind without a stats time or
  units definition is never flagged for length, a kind without a year
  field never for year; a kind with units but no time (or the reverse)
  is flagged only for the part it can compute.
- **Backup:** dismissals go into the backup and the format becomes 7
  (older Allister refuses; 1–6 restore), the same rule used for dismissed
  duplicates in format 3.
- **Fill from source** uses `FillFromSource` (fields incl. year, cover,
  lists; fill-only). It runs within the request with a 30 s timeout; a
  remote cover it stores counts as a cover (the image downloads in the
  background through the existing sync). `ErrRateLimited`/`ErrUnavailable`
  → note "The source is busy, try again later"; `ErrNotConfigured` → note
  with a link to the plugin's API keys; nothing new → note "The source
  has nothing to add".
- **Header count:** computed with the same pass on each list render (one
  query over the plugin's rows plus the dismissals); fine for a few
  thousand entries.

## Left to the builder

- Exact grouping order, wording, layout; how counts reach the list header
  cheaply (the same query as the page, cached per request).
- Splitting into commits: detection in the library (pure checks with
  tests); page and fixes; dismissals + migration + backup; docs.
