# Year in review and goals (design, 2026-12-01, approved)

Issue #36. Builds on the statistics engine (`internal/stats`, runs: a
rewatch counts in the year it finished).

## Intent

The owner wants "a bit of both": something to look back on per plugin,
Spotify-Wrapped style (which genres they watched most, how the year went),
plus goals reached or missed, with a wide variety of graphics; and at the
end a share layout per plugin to show tastes and accomplishments, and one
that compares all plugins. The mockup the owner liked:
shared in the conversation (not kept in the repo; its shape is described below).

## Goals

### Year in review page (`/review/{year}`, linked from Statistics)

Per enabled plugin with activity in the year, a row of cards the owner
swipes or scrolls through (owner liked this order; order and graphics may
be tuned):

1. **Total**: time spent (the kind's time measure), entries finished,
   units (episodes, pages… from the kind's stats data), with a friendly
   equivalent ("17 full days").
2. **Top genres**: the five genres with the most finished entries (or time
   when the kind measures time), as bars with percentages, and the biggest
   climber against the previous year ("Mystery jumped from #9 to #4") when
   that year has data.
3. **When**: a month-by-month chart of time (or finished entries), busiest
   month highlighted.
4. **Top entries**: the highest-rated finished entries of the year with
   covers (ties broken by finish date, newest first), up to 5.
5. **Ratings**: the rating distribution, the average and how many were
   rated.
6. **Rewatches**: the count of repeat runs finished in the year and the
   most repeated title.
7. **Goals**: each goal of that plugin for the year as reached ✅ or short
   ⏳ with its progress bar.

Then the **comparison** across all plugins: where the time went (bar per
plugin), most finished, top genre everywhere, goals reached overall.

A card is left out when it has no data (no genres, no ratings, no
rewatches); a plugin with no activity in the year gets no row.

### Share cards (owner chose A)

- One share card per plugin (time, finished count, top 3 genres as chips,
  favourite entry with its rating, up to 3 covers, goals reached "1 of 2",
  "made with Allister") and one for everything (time per plugin bars,
  where most time went, most finished plugin, top genre everywhere, goals
  overall).
- The card is drawn on the server as **SVG** (the same card shows on the
  page); a **Download as image** button converts it to **PNG** in the
  browser (canvas, code in `app.js`, no inline scripts) at 1080×1350
  (portrait, social-friendly — Claude's call). Covers are embedded as data
  URIs from the local covers store so the PNG export is not blocked by
  cross-origin rules (Claude's call; remote-only covers are left out).
- No public link (Allister has no login yet, #33).

### Goals

- A goal: **year**, **scope** (one plugin, or everything), **metric** and
  **target number**. Metrics: finished entries; time in hours; units (the
  plugin's units, only for a single plugin with units); finished from the
  backlog (entries whose display run was Planned on 1 January of that
  year, finished during the year). Optional label (e.g. "Read 30 books").
- Created, edited and deleted on a Goals page (`/goals`, linked from
  Statistics and the home page).
- Progress is computed with the same rules as the statistics page (finish
  dates in the year, repeat runs count in the year they finished, time and
  units from the kind's stats data). Nothing is stored except the goal
  itself (computed on view).
- The home page shows the current year's goals as progress bars; the
  statistics page shows the selected year's goals.
- No streaks, no pace (owner).

## Non-goals

- A public or shareable link; animations or a full-screen "story" player
  (cards scroll horizontally on wide screens and swipe on phones with
  CSS scroll-snap).
- Goals for other periods (months, all-time) or for genres/tags.
- Reminders or notifications about goals (could use 1c later).

## Anti-goals

- Numbers on the review page that differ from the statistics page for the
  same year and plugin.
- Media words in core code or templates (labels come from plugin data).
- Inline scripts or styles; colours outside the theme tokens (the cards'
  gradients need new theme tokens if the existing ones do not suffice).

## Constraints

- `internal/stats` stays pure; new aggregations (top genres with ranks per
  year, top entries, rewatch counts, backlog membership on 1 January) are
  added there with golden tests.
- Backlog on 1 January needs the entry's status history: the
  `entry_events` table records status changes; the builder decides how to
  reconstruct "Planned on 1 January" from it (no new history table).
- One migration: `goals` (id, year, plugin_id or NULL for all, metric,
  target, label, created_at). Next number is 00024 unless notifications
  (1c) takes it first; then 00025.
- Backups carry goals (a new member; the format number goes up by one,
  older Allister refuses it, older formats still restore).
- Charts follow `internal/web/stats_chart.go`: pure geometry builders, SVG
  attributes, `currentColor` under theme classes.

## Approaches

- **A. Server-drawn SVG cards, browser converts to PNG (chosen).** No
  dependencies, the image matches the page, CSP kept.
- **B. Server-side PNG in Go.** Needs a font rendering library (new
  dependency).
- **C. SVG download only.** Many apps reject SVG.

## Builder-check answers (Claude's calls)

- **Backlog without history reconstruction.** "Finished from the backlog"
  counts entries finished in the year whose entry was added before
  1 January of that year and whose run that finished was not started
  before 1 January (no `entry_events` replay: history before migration
  00017, imports and restores have none). Days are calendar days in the
  configured time zone, as everywhere.
- **Missing data per kind.** Genres come from the kind's genre terms (the
  stats page's Genres dimension); a kind without genres has no genre card.
  "Time" uses the kind's stats time measure; a kind without one has no
  time on its cards, the review counts finished entries instead, and the
  goal form does not offer "hours" for it (refused if posted).
- **Ratings.** Ratings are compared within a plugin only (each kind's own
  scale as stored). Unrated entries are left out of top entries and the
  distribution; an explicit 0 is a real rating and counts. The everything
  share card shows each plugin's favourite only on the plugin cards, not
  a cross-plugin favourite.
- **Goals.** Several goals with the same year, scope and metric are
  allowed. Target is a whole number ≥ 1; reached means progress ≥ target.
  For the "everything" scope the metrics are finished entries, hours
  (summed over kinds that measure time) and backlog; units only for a
  single plugin. A goal of a disabled or removed plugin is kept but hidden
  from every view (it shows again when the plugin is back); no foreign key.
- **Which rows and years.** Only enabled plugins get a row. The Statistics
  page links the years that have finished entries; `/review/{year}` for a
  past or current year without data shows "Nothing finished in {year}"
  (200); a future year is 404. The home page uses the current year in the
  configured time zone.
- **Restore.** Goals restore by merge, skipping one whose year, scope,
  metric, target and label already exist; goals of plugins that are not
  installed are restored (hidden until the plugin exists).
- **Fonts in the PNG.** The downloadable SVG embeds the bundled Inter font
  (regular and bold) as data URIs so the PNG matches the page; the SVG
  shown on the page uses the page's fonts.

## Left to the builder

- Exact card layout, wording, colour token choices within the theme.
- Friendly equivalents ("17 full days").
- Splitting into reviewable commits. Suggested order: stats aggregations;
  goals (migration, library, page, progress on home and stats); review
  page cards; share cards and PNG export; backup; docs and CHANGELOG.
