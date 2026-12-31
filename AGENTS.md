# AGENTS.md

Self-hosted, single-user media tracker (Go + htmx + Tailwind, SQLite, Docker). The core is a generic, media-agnostic engine; media types are **data-only plugins** (anime is the first and default one). Read `docs/handoff.md` for the current state and open follow-ups, `README.md` for users, `docs/plugins.md` for the plugin contract, `docs/usage.md` for routes and URL parameters and `docs/ci.md` for CI and releases.

## Commands

Go is **not installed on the host**. Everything goes through the pinned Docker image:

```
scripts/go.sh test ./...          # full suite (add -count=1 to bypass the cache)
scripts/go.sh test ./internal/web/
scripts/go.sh vet ./...
scripts/go.sh fmt ./...
```

- `-race` is unavailable (CGO is off, pure-Go SQLite via `modernc.org/sqlite`).
- Run the app: `PORT=18081 docker compose -p <your-own-project> up -d --build`, tear down with `docker compose -p <project> down -v`.
- **Never use broad docker commands** (`docker kill`, `prune`, `rm $(docker ps -aq)`): the machine runs unrelated containers. Always use your own compose project name and a private port. Ports 18080 (old preview), 18081 and 18082 belong to the owner.

## Architecture rules (enforced by tests)

- `internal/plugin` is the contract (manifest, kinds, fields, progress types, sections, sources, importers/exporters). A source's credentials are declared as data only (`KeyLabel` for a single key, `KeyFields` for named fields such as IGDB's Client ID and Secret). Plugins declare data only: **no plugin HTML or JS**.
- Only `cmd/allister/main.go` may import `internal/plugins/*`. `internal/guard` fails the build if core Go/HTML files contain media-specific words (anime, episode, `manga`, word-bounded `mal`, ...) or import plugins. Test files and `internal/plugin/plugintest` fixtures are exempt. Media words belong in plugins and docs only.
- A future marketplace (loading plugins without a rebuild) must stay possible: contract types stay serialisable data (JSON round trip tested), no compile-time coupling beyond `cmd/allister`.
- Progress types come from a closed core enum (count, pages, percent, duration); each plugin declares which are allowed, the defaults and the primary key.
- Libraries: `internal/library` (generic items, entries, terms, people, query engine), `internal/jobs` (queue with plugin gate), `internal/importer` (paced, resumable import runner), `internal/backup` (zip backup, merge restore), `internal/covers`, `internal/settings` (per-plugin settings keys `plugin.<id>.*` and source credentials `source.<id>.<field>`, where a single-key source uses the field `key`), `internal/web` (handlers, templates, htmx).
- Per-user data (multi-user phase 0-1): the library and settings are reached only through views, `library.Store.For(userID)` and `settings.Store.For(userID)`; web handlers use `s.libFor(ctx)` / `s.setFor(ctx)` (the roots are read only in those helpers, a test enforces it). `user_id 0` owns nothing (fail-closed). Every settings key, including `plugin.<id>.*` and `source.<id>.<field>`, is stored per user as `u.<id>.<key>`; the only instance key is `access.mode` (`settings.instanceKeys`), the root store refuses any other.
- Scope guard (`internal/guard/scope_test.go`): every SQL statement on a table with `user_id` (`scopedTables`) needs a bound user condition (`user_id = ?`, not a join equality, SET or `IS NOT NULL`). The only exceptions are the exactly pinned, reasoned `crossUserSQL` entries (cover reference sweep, progress upgrades, font file references, import/job reconcile, the admin's entry counts, the 00029 migration); adding one is a deliberate change to that test. Children of a scoped table inherit the user through their parent and are reached via the parent.
- Statistics: `/stats` reads each kind's `StatsDef` as data and aggregates in `internal/stats` (pure, no media names). The `entry_events` table (migration 00017, append-only, written in each entry change's transaction; origin `manual`, `import` or `restore`) feeds the activity heatmap, which counts only manual activity. Changes to it need the same care as the list queries.

## Conventions

- Migrations (`internal/db/migrations`, goose, embedded) must be strictly increasing. **00008 is intentionally unused** (a guard test asserts it); the next number is 00038. Go migrations (00029) live in `internal/db/migrate_*.go` and must be listed in `db.GoMigrationNames` (a test checks it). Never edit an applied migration's SQL.
- Text hygiene: user input is rejected when invalid (control characters etc.); plugins sanitise source input with `plugin.SingleLine/MultiLine/HTTPSURL`.
- Errors from sources: `plugin.ErrNotFound`, `ErrRateLimited`, `ErrUnavailable` (retryable), `ErrBadResponse` (answered with unusable data: web shows a 502 page, the import records the row failed without retry), `ErrNotConfigured` (missing or refused source credential: actionable 503, never retried; keyless imports fall back to manual rows), `jobs.ErrRetryLater`, `ErrPaused` (an unbounded hold, not counted), `ErrPermanent` for jobs.
- htmx: `hx-history="false"` on `#list-rows` (restore returns the full page), `Vary: HX-Request, HX-Target, HX-History-Restore-Request` on the list, out-of-band swaps update only option lists and links, never focused inputs. No inline scripts: page handlers live in `internal/web/static/app.js` (a strict CSP must stay possible).
- Colours are theme tokens (Settings > Appearance): templates may only use colour classes listed in `internal/appearance/tailwind-map.json` (each maps a class colour such as `slate-800` to a token; `TestTemplatesUseOnlyThemedColours` fails on any other, and Tailwind generates nothing for it). For a new shade map it to an existing token (or add a token with values in every preset), never hard-code a colour in a template or `input.css`, and use no inline `style`. An accent background must carry the plain class `bg-indigo-600` (with `hover:bg-indigo-500`): `input.css` re-points `text-white` to the accent text colour on exactly those classes. The css build stage runs `internal/appearance/css-smoke.sh` on the built CSS.
- Buttons take their size from exactly one of `btn` (36px), `btn-sm` (32px) or `btn-icon` (32px square) in `input.css`, the same at every screen width; a template adds colours and layout only, never padding, height or text size (`TestButtonsUseTheSharedSizes`). Adjacent `btn-icon`s keep `gap-2`: on touch screens their tap area is 40 x 44px.
- Dates are calendar days; progress total <= 0 means unbounded; unrated score (NULL) and explicit 0 are different.
- Everything is pinned: Docker images by digest, Tailwind per-arch sha256, htmx, the Material Symbols font and the bundled app fonts (Inter, Source Serif 4, JetBrains Mono) by sha256 (licences in `LICENSES/`, copied into the image), Go version in `go.mod` and `scripts/go.sh`. `PINS.md` lists them; `scripts/update-pins.sh` shows the diff (`--write` applies). Tests in `internal/guard` and `internal/web` check them.
- The README has a hard cap of 150 lines (docs test); long reference material goes to `docs/usage.md` / `docs/plugins.md`.
- Commit style: `feat: ...`, `fix: ...`, `docs: ...`, `test: ...`, `build: ...`, `ci: ...` (release notes group commits by this prefix; `!` before the colon marks a breaking change). Work on a branch and keep each commit green. On GitHub (`origin`), `main` and `dev` are protected by a ruleset: changes land through a pull request with the CI checks green and linear history (squash or rebase merge, no merge commits). Agents never push; the owner pushes branches and merges the pull requests.

## CI and releases

- `docs/ci.md` describes every workflow. Each workflow step calls `scripts/ci.sh <check>`; run `scripts/ci.sh all` (fmt, tidy, vet, golangci-lint, tests, govulncheck, hadolint, actionlint, shellcheck, gitleaks) before committing CI-relevant changes. New checks go into `scripts/ci.sh`, not inline `docker run` in a workflow (a guard test enforces it).
- golangci-lint (`.golangci.yml`) must stay at 0 issues: fix findings; for a real false positive use a narrow `//nolint:<linter> // <reason>`, never a broad exclusion without a reason.
- Workflows: actions pinned by full commit SHA with `# vX.Y.Z` and a row in `PINS.md`; least-privilege `permissions:`; `timeout-minutes` on every job; `persist-credentials: false` on checkouts (all enforced by `internal/guard`). Lint them with `scripts/ci.sh actionlint`. Tool images live in `scripts/ci.sh` (pinned by digest, refreshed by `scripts/update-pins.sh`); govulncheck and gremlins in `tools/go.mod`.
- Mutation testing (gremlins) runs on `main`/`dev` pushes only; per-package thresholds in `scripts/ci.sh` (`MUTATION_PACKAGES`) are a ratchet: raise, never lower.
- Branches: work happens on a feature branch and lands on `main` through a pull request (rebase merge); releases are tagged on `main`. A `dev` branch from the early days still exists on GitHub but is stale and unused: do not target it (see the end of `docs/ci.md`). Releases: semantic version tags `vX.Y.Z` / `vX.Y.Z-rc.N` on `main`. Cut one with `scripts/release-check.sh vX.Y.Z` (dry run, never pushes), then the owner runs the commands it prints, `git tag -a vX.Y.Z -m "Allister vX.Y.Z" <commit>` and `git push origin vX.Y.Z`. Never create or push tags yourself. Update `CHANGELOG.md` (Unreleased) with user-visible changes.
- The version is linked in via `-ldflags -X` (`internal/version`, Docker build args `VERSION`/`COMMIT`/`DATE`); `/healthz` must keep answering exactly `ok`.

## Working agreement with the owner

- Interface language of conversation is whatever the owner writes (German or English); code, commits and docs are English.
- Prefer small, verified steps: write the failing test first, show the real RED run, then implement; run the full suite, `vet` and `fmt` before committing; output must be pristine.
- Confirm before anything outward-facing or destructive (pushing, deleting volumes, touching the owner's containers).
