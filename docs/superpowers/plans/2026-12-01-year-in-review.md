# Year in Review and Goals Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A yearly "wrapped" review per plugin plus a comparison, share cards exportable as PNG, and yearly goals with progress on home, stats and the review.

**Architecture:** New pure aggregations in `internal/stats` (year review data per kind); goals in `internal/library` (migration 00025) with progress computed through `internal/stats`; web pages `/review/{year}` and `/goals` with SVG chart builders like `internal/web/stats_chart.go`; share cards rendered as SVG and converted to PNG in `internal/web/static/app.js`; backup format 6 carries goals.

**Tech Stack:** Go standard library, html/template, SVG, plain JS in app.js (canvas).

**Spec:** `docs/superpowers/specs/2026-12-01-year-in-review-design.md` (incl. "Builder-check answers").

## Global Constraints

- No media words in core Go/HTML (labels from plugin data); no inline scripts or styles; colour classes only from `internal/appearance/tailwind-map.json` (add tokens with values in every preset if gradients need them).
- `internal/stats` stays pure; review numbers equal the statistics page's for the same year and plugin.
- Days are calendar days in the configured time zone.
- No new Go dependencies. Migration `00025_goals.sql` (next free; check). Backup format 6; formats 1–5 still restore.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Agents commit, never push.

## Review Focus

1. Review totals equal the statistics page's totals for the same year and plugin (Task 1 `TestYearReviewMatchesStats`).
2. A rewatch counts in the year it finished, not the year the entry started (Task 1 `TestYearReviewRepeatRuns`).
3. Backlog counts only entries added before 1 January and whose finishing run started on or after it (Task 2 `TestGoalBacklog`).
4. A goal of a disabled plugin is hidden but kept, and shows again when enabled (Task 2 `TestGoalHiddenForDisabledPlugin`).
5. The downloadable SVG loads no external resource (fonts and covers embedded or omitted) so the canvas export is not tainted (Task 4 `TestShareSVGSelfContained`).

---

### Task 1: Year review aggregations (internal/stats)

**Files:** `internal/stats/review.go`, `review_test.go` (+ golden data under `testdata/`).
**Interfaces (produces):** `func YearReview(inputs []Input, prev []Input, year int, loc *time.Location) Review` where `Review{Kinds []KindYear; All AllYear}`; `KindYear{PluginID, Kind string; Totals Totals /* same as stats */; TopGenres []RankedTerm /* ≤5: Name, Count, Share, Rank, PrevRank (0 = none) */; Climber *RankedTerm; Months [12]float64 /* time, or finished count when no time measure */; MonthsUnit string /* "time"|"entries" */; TopEntries []TopEntry /* ≤5: ItemID, Title, Rating, FinishedOn, Cover */; Ratings []int /* histogram over the kind's rating scale */; RatingAvg float64; Rated, Finished int; Rewatches int; MostRepeated *TopEntry; MostRepeatedTimes int}`; `AllYear{TimeByPlugin []PluginTime; MostFinishedPlugin string; TopGenre string}`. Uses the same row/run rules as `Build`.
- [ ] Tests: `TestYearReviewMatchesStats`, `TestYearReviewRepeatRuns`, top genres ranking and climber vs previous year, top entries tie-break (rating, then finish date newest), unrated excluded, rating 0 counts, kind without genres → no genres, kind without time → months in entries. RED → GREEN; commit `feat: year review aggregations`.

### Task 2: Goals (migration, library, pages, progress)

**Files:** `internal/db/migrations/00025_goals.sql` (id, year, plugin_id NULL=all, metric TEXT CHECK in ('finished','hours','units','backlog'), target INTEGER CHECK ≥1, label TEXT, created_at), `internal/library/goals.go`, `internal/stats/goals.go` (pure progress), `internal/web/goals.go` + template, home and stats templates.
**Interfaces:** library `Goal{ID int64; Year int; PluginID string; Metric string; Target int; Label string}`; `Goals(ctx, year) ([]Goal, error)`, `SaveGoal`, `DeleteGoal`; stats `func GoalProgress(g Goal-like, inputs []Input, year int, loc) (progress float64, reached bool)`; routes `GET/POST /goals`, `POST /goals/{id}/delete`; home "Goals {year}" section; stats page goals for the selected year. Validation per spec answers (units only single plugin; hours only when the kind(s) measure time; target ≥ 1).
- [ ] Tests: CRUD + validation; `TestGoalBacklog`; `TestGoalHiddenForDisabledPlugin`; progress equals stats counts; home/stats render. Commit `feat: yearly goals`.

### Task 3: Review page (cards and comparison)

**Files:** `internal/web/review.go`, `review_chart.go` (pure geometry builders like stats_chart.go), `templates/review.html`, a Statistics link to years with finished entries, CSS scroll-snap via Tailwind classes.
**Interfaces:** `GET /review/{year}` (future year 404; no data → "Nothing finished in {year}"); per enabled plugin with activity a card row in the spec's order (total, top genres, when, top entries, ratings, rewatches, goals), cards without data left out; comparison section.
- [ ] Tests: page renders per plugin with the right cards; empty and future year; colour classes test passes. Commit `feat: year in review page`.

### Task 4: Share cards and PNG export

**Files:** `internal/web/share.go` (SVG builders), templates, `internal/web/static/app.js` (download as PNG: draw the SVG into a canvas at 1080×1350, `toBlob`, download), route `GET /review/{year}/share/{plugin|all}.svg`.
**Interfaces:** the downloadable SVG embeds the bundled Inter regular+bold as data URIs and local covers as data URIs (remote-only covers omitted); the page shows the same card inline.
- [ ] Tests: `TestShareSVGSelfContained` (no `http`/`https` hrefs or `url(` to external hosts in the downloadable SVG), content per spec (time, finished, 3 genre chips, favourite with rating, ≤3 covers, goals "x of y", "made with Allister"); everything card; app.js has no inline handlers (CSP guard tests pass). Commit `feat: share cards with PNG download`.

### Task 5: Backup format 6

**Files:** `internal/backup/backup.go`, `internal/library/backup.go`.
**Interfaces:** top-level `goals` member; restore merges, skipping a goal whose year, plugin, metric, target and label exist; goals of uninstalled plugins restored; format 6, 1–5 still restore, 7 refused; format comment updated.
- [ ] Tests: round trip; dedupe; older formats; newer refused. Commit `feat!: backup format 6 for goals`.

### Task 6: Docs

`docs/usage.md` (review page, share cards, goals, routes, backup format 6), `CHANGELOG.md` Unreleased (Added; Changed: backup format 6, older Allister refuses), `docs/handoff.md` (#36 done; next 1d home-screen app; next migration 00026), README one line (≤150). Full suite; commit `docs: year in review and goals`.
