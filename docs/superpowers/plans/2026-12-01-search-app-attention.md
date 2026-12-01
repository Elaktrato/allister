# Search add in place, home-screen app, needs attention — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Three approved changes built in order: adding from search without leaving it; installable home-screen app with logo A and a favicon; a per-plugin "Needs attention" page with inline fixes.

**Architecture:** Web-layer changes reusing the add dialog and htmx patterns; a core icon/manifest package for the app; detection of problems in `internal/library` (pure checks), a page in `internal/web`, dismissals in migration 00026 and backup format 7.

**Tech Stack:** Go standard library (image, image/png, image/draw for icons), htmx, Tailwind theme tokens.

**Specs:** `docs/superpowers/specs/2026-12-01-search-add-in-place-design.md`, `2026-12-01-home-screen-app-design.md` (+ `2026-12-01-icon-options.html`, option A), `2026-12-01-needs-attention-design.md` (incl. "Builder-check answers").

## Global Constraints

- No media words in core; no inline scripts or styles; colour classes only from `internal/appearance/tailwind-map.json`; computed colours (icons) come from appearance tokens.
- htmx rules from AGENTS.md: out-of-band swaps only for counts and links, never focused inputs.
- No new Go dependencies. Migration `00026_dismissed_attention.sql`. Backup format 7; formats 1–6 restore.
- Commands: `CGO_ENABLED=0 go test ./... -count=1`, `go vet ./...`, `gofmt -l .` empty, `/tmp/claude-0/gl/golangci-lint run ./...` 0 issues. Agents commit, never push.

## Review Focus

1. Adding the same result twice from search does not create a duplicate (Task 1 `TestSearchAddTwiceRefused`).
2. A dialog error keeps the search results intact (Task 1 `TestSearchAddErrorStaysInDialog`).
3. The manifest and icons work with every appearance preset, including a custom palette (Task 2 `TestManifestFollowsAppearance`).
4. A fix changes only what its button says (Task 4 `TestAttentionFixesChangeOnlyTheirField`).
5. A dismissed problem never counts, and "Show again" brings it back (Task 5 `TestAttentionDismissal`).

---

### Task 1: Adding from search in place

**Files:** `internal/web/add.go`, `internal/web/search.go`, `templates/search_results.html`, `templates/search*.html` (a `#dialog-slot`), tests.
**Interfaces:** the search result's Add becomes `<a href=item page hx-get=addURL+"&from=search" hx-target="#dialog-slot">`; `from=search` carried in the dialog form; on success with `from=search` the response is 200 with an empty dialog slot plus an out-of-band swap of that result's button (`id="result-<plugin>-<source>-<id>"`) to "In your list ✓" (link to the item); otherwise unchanged (HX-Redirect). Results already in the list render "In your list" (existing library lookup by source id, one query for the page).
- [ ] Tests: `TestSearchAddOpensDialog`, `TestSearchAddSuccessStaysOnSearch`, `TestSearchAddErrorStaysInDialog`, `TestSearchAddTwiceRefused`, non-htmx link unchanged. RED → GREEN; commit `feat: add from search without leaving it`.

### Task 2: Logo, favicon and manifest

**Files:** create `internal/web/appicon.go` (pure geometry of logo A: rounded square in the accent token, ribbon with an "A" cut-out; simplified ribbon below 48 px), routes `/icon.svg`, `/icon-{size}.png` (180, 192, 512, maskable 512), `/favicon.ico` (PNG-in-ICO with 16 and 32), `/manifest.webmanifest`; `templates/base.html` links (`rel=icon` svg + ico, `apple-touch-icon`, `manifest`, `theme-color` with light/dark variants for the system preset); tests.
**Interfaces:** colours from `appearance` Resolved tokens; caching with ETag on the appearance version.
- [ ] Tests: `TestManifestFollowsAppearance` (JSON fields, display standalone, icons listed, theme/background colours from preset and custom palette), PNG sizes and decodability, ICO header with two images, favicon links on every page, CSP-safe markup. Commit `feat: logo, favicon and installable app manifest`.

### Task 3: Phone layout for a quick +1

**Files:** list/cards templates, `input.css` only via existing token classes, tests.
**Interfaces:** below the `sm` breakpoint rows/cards show the +1 control as a large target (min 44×44 px) and hide secondary columns; standalone safe-area padding via Tailwind classes (`pb-[env(safe-area-inset-bottom)]`-style arbitrary values allowed by the build).
- [ ] Tests: rendered markup has the large +1 control with the narrow-screen classes; colour-class test passes. Commit `feat: phone layout with a large +1`.

### Task 4: Needs attention — detection, page and fixes

**Files:** `internal/library/attention.go` (pure checks over list rows + kind defs), `internal/web/attention.go`, `templates/attention.html`, list header link, tests.
**Interfaces:** `type Problem struct{ ItemID int64; Type string /* rating|progress|length|cover|year */; Fields []string }`; `func (l *Library) Attention(ctx, pluginID string) ([]Problem, error)` (excludes dismissed); routes `GET /{plugin}/attention`, `POST /{plugin}/attention/{item}/{type}` with action values (`rate`, `progress_to_total`, `total_to_progress`, `not_completed`, `fields`, `fill`); htmx row swap + out-of-band counts; "Fill from source" via `FillFromSource` with a 30 s timeout and notes per the spec answers.
- [ ] Tests: each check positive/negative per kind shape; `TestAttentionFixesChangeOnlyTheirField`; fill notes for busy/not configured/nothing new; header count shown only when > 0. Commit `feat: needs attention page with inline fixes`.

### Task 5: Dismissals, migration, backup

**Files:** `internal/db/migrations/00026_dismissed_attention.sql`, library dismiss/undismiss, "It's fine" and "Show hidden"/"Show again" in the page, backup format 7 member `dismissed_attention` (merge restore skips existing; replace wipe clears), tests.
- [ ] Tests: `TestAttentionDismissal`; backup round trip; formats 1–6 restore, 8 refused; replace clears. Commit `feat!: dismiss attention problems; backup format 7`.

### Task 6: Docs

`docs/usage.md` (search add in place, app install and icons, needs attention, routes, backup format 7), `CHANGELOG.md` Unreleased, `docs/handoff.md` (1d and needs attention done; next #38, #33; next migration 00027), README one line (≤150). Commit `docs: search add, home-screen app, needs attention`.
