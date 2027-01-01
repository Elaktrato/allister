# Writing an Allister plugin

This guide describes the plugin contract as it is implemented today (contract version 1, package `internal/plugin`). It is written for someone adding a media type next to the built-in anime, manga, books, TV, movies and games plugins.

## What a plugin is

A plugin is **data plus four request/response operations**. It declares what its media type looks like (a `Manifest`) and answers plain-data calls: search a source, fetch details, parse an import file, write an export file. The core owns everything else: storage, pages and templates, forms, the list with its search and filters, the job queue, image downloads, imports, exports, the universal backup, and cross-origin protection.

A plugin never ships HTML, CSS or JavaScript, never registers HTTP routes and never touches the database. The core draws every page from a fixed set of building blocks (see [Sections](#sections)). Every type that crosses the contract round-trips through `encoding/json` unchanged (`contract_json_test.go`). A later runtime loader (a sandboxed module or a separate process) could sit behind the same shapes, but that loader does not exist yet (see [Marketplace bundles](#future-marketplace-bundles-not-implemented)).

Today plugins are compiled in: a Go package that implements `plugin.Plugin` and is registered in `cmd/allister/main.go`:

```go
// each user keeps their own plugin switches in their settings
registry := plugin.NewRegistry(func(id int64) plugin.EnabledStore { return settingsRoot.For(id) })
if err := registry.Register(anime.New(anime.Options{})); err != nil {
	log.Printf("startup: %v", err)
}
```

The reference implementations are `internal/plugins/anime`, `internal/plugins/book` (three sources, two kinds), `internal/plugins/tv` (two sources, a schedule), `internal/plugins/movie` (one source that needs an API key) and `internal/plugins/game` (a two-field IGDB credential, a single-key Steam source and two importers). TV and Movies share the TMDB HTTP client in `internal/plugins/tmdb`. The Steam store search and metadata endpoints used by the games plugin are unofficial: they need no key, but the Steam source itself is gated by the Steam Web API key, and an unexpected response shape is `ErrBadResponse`. The test-only fixtures `plugintest.BookPlugin()` and `plugintest.TVPlugin()` in `internal/plugin/plugintest` show a book-like kind (pages or percent progress, authors as people) and a TV-like kind (season, episode and position tracks). `internal/web/contract_proof_test.go` runs both through the real server next to anime.

## The Go interface

```go
type Plugin interface {
	Manifest() Manifest
	Source(id string) Source      // nil for ids the manifest does not declare
	Importer(id string) Importer  // nil likewise
	Exporter(id string) Exporter  // nil likewise
}

type Source interface {
	Search(ctx context.Context, kind, q string) ([]ItemSummary, error)
	Details(ctx context.Context, kind, id string) (ItemData, error)
	People(ctx context.Context, kind, id string) ([]Credit, error)
	Recommendations(ctx context.Context, kind, id string) ([]ItemSummary, error)
	Lookup(ctx context.Context, kind, idType, value string) (ItemData, error)
}

type Importer interface {
	Parse(ctx context.Context, r io.Reader) (ParseResult, error)
}

type Exporter interface {
	Export(ctx context.Context, entries []ExportEntry, w io.Writer) error
}
```

`Register` calls `Manifest()` exactly once, deep-copies the result through its JSON form, validates the copy (`plugin.Validate`) and keeps only that snapshot. Changing what `Manifest()` returns later has no effect. A nil or panicking plugin, an invalid manifest, a reserved id or an id that is already registered is refused. The reason is listed under "Refused plugins" in Settings > Plugins, and the other plugins still load.

## Manifest

| Field | Meaning |
|---|---|
| `ID` | Stable slug: lower-case letters, digits and `-`, 1 to 32 characters, starting with a letter. It is the URL prefix (`/{id}/...`) and the namespace of all the plugin's data. Never change it once users have data. |
| `Name` | Display name (Settings, the import page). Required. |
| `Version` | The plugin's own version string, shown in Settings as `v<Version>`. Not checked by the core. |
| `ContractVersion` | Must equal `plugin.ContractVersion` (1). Any other value is refused with "plugin speaks contract N, core speaks 1". |
| `DefaultEnabled` | Whether the plugin is on before the user has chosen. The user's choice is stored as the setting `plugin.<id>.enabled` (`1` or `0`). |
| `Icon` | Optional. The name of a [Material Symbols](https://fonts.google.com/icons) icon shown next to the plugin's entry in the sidebar, for example `live_tv` (the anime plugin) or `menu_book`. Plain data: lower-case letters, digits and `_`, 1 to 40 characters (`^[a-z0-9_]{1,40}$`); anything else is refused. Empty means the core's default icon (`category`). JSON `icon`, omitted when empty. The core ships the whole icon font (see `PINS.md`), so every icon name works; a name the font does not have shows a clipped letter instead of an icon. A test checks every compiled-in manifest icon against the font's name list (`internal/web/testdata/material-symbols-outlined.codepoints`), so a typo fails the build's tests. |
| `Kinds` | One or more media kinds (below). At least one is required. |
| `Sources`, `Importers`, `Exporters` | Optional declarations (below). |

**Reserved ids.** Plugin ids `list`, `people`, `settings`, `covers`, `static`, `healthz`, `api`, `version`, `lists`, `goals`, `review`, `stats`, `calendar` and `fonts` belong to the core's first URL segment. Source ids `manual`, `export`, `search` and `series` would be hidden by the core's own routes under `/{plugin}/` and are refused too. Kind, source, importer and exporter ids use the slug rule above. Field and progress keys use `^[a-z][a-z0-9_]{0,31}$`.

### Kinds

A `KindDef` describes one media kind:

- `Key`, `Label`, `LabelPlural`: id and display names, all three required. The list page heading uses `LabelPlural`.
- `TitleLanguages`: the language tags the plugin's titles use (at least one, no duplicates or empty values). Every item has titles per language, so a source must tag each title it sends (a title without a language is dropped by the shipped plugins' mappings; IGDB and Steam send `en`). The user picks the display language **per plugin** on the plugin's settings page (`/settings/plugins/{id}`) from these tags (the union over the plugin's kinds, in order) plus tags found in the plugin's stored titles. Before the user chooses, the first declared tag is used.
- `TitleFallback`: optional, the order of languages the core tries when an item has no title in the chosen language, for example `["ja", "ja-latn", "en"]` (the anime plugin). Every entry must be one of `TitleLanguages`, listed once. After it (or without it) the item's first stored title is shown. JSON `title_fallback`, omitted when empty. There is no fallback order in the core any more.
- `Columns`: optional, the columns of the kind's list table (see [Table columns](#table-columns)).
- `Fields`: the item schema (below).
- `Genres`, `Tags`: `TermDef{Enabled, Label, Editable, Filterable}`. When enabled, items carry genres (names) and tags (a name, an optional rank from 0 to 100 and a spoiler flag) as dedicated, indexed rows. `Label` is required when enabled. `Editable` puts a text area in Edit details and the manual form (one term per line; tags as `Name:80!`, where `:80` is the rank and a trailing `!` marks a spoiler). `Filterable` adds a multi-select with counts from the user's own library and an any/all switch to the list. The core trims terms, removes case-insensitive duplicates and allows at most 60 characters per term, 50 genres and 100 tags per item.
- `Statuses`: labels for the five fixed core status classes `planned`, `active`, `paused`, `completed` and `dropped` ("Plan to watch", "Watching", ...). All five labels are required. A plugin cannot add a status.
- `Repeat`: optional `RepeatDef{Action, Marker}`, the kind's wording for repeat runs: `Action` labels the button that starts the entry again ("Rewatch", "Reread", "Replay"), `Marker` the badge on an active repeat run ("Rewatching"). Both are required when `Repeat` is set, single line, at most 40 characters. Without it the core says "Start again" and "Again". JSON `repeat`, omitted when unset. Every shipped plugin declares it.
- `Length`: optional list of `LengthDef{Key, Label, Field, UnitsField, PerUnitField}`, the measures of how long an entry is. `Key` is a slug, unique within the kind, and `Label` is required. Valid shapes: `Field` alone (a number field in minutes); `UnitsField` with `PerUnitField` (units times minutes per unit); `UnitsField` alone (a plain unit count, not minutes). Every named field must be a **number** field of the kind. `InMinutes()` is true for the first two shapes. JSON `length`, omitted when empty; adding it needs no contract version bump. (v0.5.0 accepted a `group_key` without a `primary_key`; it is refused from the next release on, which no bundled manifest relied on.)
- `AltTitles`: optional, JSON `alt_titles`. The kind stores alternative titles (synonyms) under the reserved title language `alt` (`plugin.AltTitleLang`). The text search matches them and the Titles section lists them, but they are never a display language, never part of the fallback order and never the displayed title, not even as the first stored title. `alt` must not appear in `TitleLanguages` or `TitleFallback`.
- `Banner`: optional, JSON `banner`. Items of the kind can carry a banner image (`ItemData.BannerURL`), shown wide at the top of the item page and downloaded into the local image store.
- `Trailer`: optional, JSON `trailer`. Items can carry a trailer (`ItemData.Trailer`): the item page shows its locally stored thumbnail with a play button that links out; there is no embedded player.
- `AdultField`: optional, JSON `adult_field`. The key of an enum field of the same kind that offers the value `yes`; an item with that value is adult. It gives the plugin's settings page a "Hide adult items" option (`plugin.<id>.hide_adult`). Validation refuses an unknown field, a field that is not an enum and an enum without `yes`.
- `Ongoing`: optional `OngoingDef{Field, Values}`, JSON `ongoing`. It tells the core that more units of an item can still be released: `Field` is an enum field of the same kind and `Values` lists the values that mean so (the TV plugin declares `air_status` with `running` and `upcoming`). An active entry at the known total of such an item is caught up and left out of Up next. The core also calls the source's `Details` once a day for each active entry of such an item. It stores a higher total of a progress track (`TotalField`) and the new value of `Field`, also over a value the owner edited, and nothing else. Validation refuses an unknown field, a field that is not an enum, an empty list, a value that the field does not offer and a value listed twice.
- Field `SourceRefresh`: optional, JSON `source_refresh` on a field. Marks a value the source keeps current (a statistic such as a community score): the bulk update from source replaces it with the source's current value even when one is stored, where every other set value is kept. Only a field that is not `Editable` may set it (validation refuses it otherwise), so it never overwrites an owner's edit.
- `Progress`: see [Progress](#progress).
- `Sections`: see [Sections](#sections).
- `Stats`: optional, how the kind's time and units count on the Statistics page (see [Statistics](#statistics)). JSON `stats`, omitted when unset.
- `SeriesHint`: optional `SeriesHintDef{TitleField, PositionField, ReleaseField}` naming fields of the same kind: a text field that already holds a series title (`TitleField`, optional), a number field with the position in it (`PositionField`, optional) and a date field used for derived series dates (`ReleaseField`, optional). A hint names at least one field; without `TitleField` the core skips the title prefill of "Make this a series" and the "same series first" ordering. Unknown or mistyped fields are refused. JSON `series_hint`, omitted when unset.
- `SeriesFields`: optional extra fields of this kind's series groups, validated like `Fields`. Keys must not be one of the core's own series keys (`cover`, `description`, `started_on`, `ended_on`, `finished`, `parts_total`). Each must be `Editable: true` and not `Required` (the series dialog offers every series field and stores none as required); a key that the `SeriesLink` kind also has must have the same type there, since it takes that field's value. JSON `series_fields`, omitted when empty.
- `SeriesLink`: optional `SeriesLinkDef{Kind, DescriptionField, StartField, EndField, PartsField}`: the kind of the same plugin whose entries a series can be linked to, and which of its fields fill the series' description (text), start and end date (date) and expected number of parts (number); each field is optional. The kind must exist in the manifest and the fields must exist on it with those types. JSON `series_link`, omitted when unset.

### Table columns

```go
type ColumnDef struct {
	Key     string // a field key of the kind, or a core column
	Label   string // optional heading, <= 40 characters, single line
	Default bool   // shown before the user chooses
	Hide    string // "", "sm", "md" or "lg"
}
```

The list table always has the cover, the title (which sorts) and the actions. Everything else is a column the kind offers in `KindDef.Columns`, in the order given. `Key` names a field of the kind (its value is shown as on the overview, with the unit) or one of the **core columns** `progress`, `rating` (heading "Score"), `status` and `updated` (`plugin.CoreColumns()`; a closed set). A kind may also offer `achievements` (`plugin.ColumnAchievements`, "23 / 50"; never part of the derived table, never sorts). `Label` replaces the field's label or the core heading. `Hide` is the screen width the column needs: empty means always, `sm`, `md` and `lg` show it from 640, 768 and 1024 px on. JSON `columns` (each `key`, `label`, `default`, `hide`, the last three omitted when unset), omitted when empty.

`Validate` refuses a column whose key is neither a field nor a core column, a field key that is also a core column name, `title` (always shown), a key listed twice, a label that is blank (only spaces; leave it empty for the default heading), over 40 characters after trimming or with control characters, and any other `Hide`.

The `Default` columns, in declaration order, are the table until the user chooses. The user's choice (Settings > Plugins > Settings, one form per kind) is stored as the setting `plugin.<id>.columns.<kind>`, a JSON list of column keys; posted keys the kind does not offer are refused, and stored keys it no longer offers (after a plugin update removed a column) are dropped when read. A column heading sorts when its key is a sort key: a sortable field (see `Sortable`), `progress` (with a +1 track), `rating` and `updated`; `status` never sorts. The compact Sort by control of the filter panel always offers every sort key, also of columns that are not shown.

Without `Columns` the core derives the table as before: the type column (the first `Show` enum field, else the first `Show` text field; from `sm`), every sortable field (from `md`), Progress, Score, Status and Updated (from `lg`), all shown by default. The anime plugin declares Type, Year, Progress, Score, Status and Updated as defaults (exactly its earlier table) and offers Episodes, Studio, Source, Started and Ended.

**Upgrade note.** `TitleFallback` and `Columns` are optional and omitted from JSON when unset, so the contract version stays 1 and an existing manifest keeps working: without `TitleFallback` a missing language shows the first stored title (the core no longer tries `ja`, `ja-latn`, `en` for every plugin), and without `Columns` the table is derived as above. The old global title language setting (`title_lang`) is moved to `plugin.anime.title_lang` by migration 00011.

### Fields

```go
type FieldDef struct {
	Key, Label string
	Type       FieldType // text, number, date, enum, list, url
	EnumValues []string  // enum only, at least one
	Min, Max   *float64  // finite bounds, Min <= Max
	Show, Editable, Filterable, Sortable, Required bool
	Unit       string    // number fields only
}
```

`Key` (unique within the kind) and `Label` are required, and `Type` must be one of the six field types.

| Flag | Effect in the core |
|---|---|
| `Show` | The field appears in the overview's info section, and in search results unless it is a URL field or the text of a text section. Without declared `Columns`, the kind's first `Show` enum field (else its first `Show` text field) is the list's type column. |
| `Editable` | The field is in Edit details and in the manual-entry form. Fields that are not editable keep their stored value on every edit. |
| `Filterable` | The field gets a filter in the list's filter bar and a URL parameter `f.<key>`. Enum: a select, which matches exactly (several values match any of them). Number and date: a from/to range (`f.<key>.from`, `f.<key>.to`, canonical `f.<key>=a..b`). List: matches any of the given values. Text and URL: case-insensitive "contains" (ASCII case folding). |
| `Sortable` | The field is offered as a sort (`sort=<key>`) for number, date, text, enum and URL fields, and its column heading sorts while the column is shown. On a list field the flag is accepted but has no effect: no sort is offered. |
| `Required` | A manual entry must have a value. In Edit details the field is required only when the item already has a value stored, so a source that lacks the field never blocks other edits. A backup restore refuses a manual item that is missing one. Items saved from a source may lack it. |
| `Unit` | A short label (at most 20 characters, single line, no control characters) shown after a number ("37 eps"). Number fields only. The unit `min` marks a length: whole minutes are shown as days, hours and minutes ("2h 16m", "1d 2h"), while forms keep the plain number of minutes. |

Stored values are typed (a number column, a date column, text, list rows), so ranges and sorts compare correctly. Text values are limited to 20,000 characters, titles to 300, and list fields to 1,000 values. A field's type must not change between versions of a plugin, because existing rows keep their stored type.

**Release status and extras.** Fields for a title's own status are plain enum fields (`release_status`), and a list field (the anime `studio`) matches whole values like genres, so a text field that becomes a list keeps its key and a stored text value reads as a one-element list. Banner, trailer and links are not fields: they are `ItemData.BannerURL`, `ItemData.Trailer` (`{url, thumbnail_url}`) and `ItemData.Links` (`[{label, url}]`), each sanitised by the source (`plugin.HTTPSURL` for every URL, `plugin.SingleLine` for labels). Only an https URL is kept. The bulk "Update from source" of the plugin settings page fills these like any other value (empty only, lists additive).

**Convention:** the related-items section shows a related item's field `type` (text) next to its title when the summary carries one.

### Progress

Progress types are a **closed core enum**: `count`, `pages`, `percent` and `duration`. A plugin cannot invent one. Adding a type is a core change and a contract version bump.

- `count` and `pages`: whole numbers, at least 0.
- `percent`: a whole number from 0 to 100. It has no total.
- `duration`: whole seconds. The user types `h:mm:ss`, `m:ss` or a number of seconds, and the core shows `h:mm:ss`.

```go
type ProgressDef struct {
	Key         string       // unique within the kind
	Type        ProgressType
	Label       string       // "Episode", "Page", "Position"
	LabelPlural string       // optional plural: "Episodes"
	ShortLabel  string       // optional abbreviation for the cards: "Ep"
	TotalField  string       // optional: a number field holding the total
}
type ProgressSpec struct {
	Eligible     []ProgressDef
	Defaults     []string   // the active keys of a new item
	Combinations [][]string // every allowed set of active keys
	PrimaryKey   string     // the "+1" track; "" hides +1
	GroupKey     string     // optional: a count track grouping the primary track's units
	Upgrades     []ProgressUpgrade // optional: switch existing items to a larger combination once
}
type ProgressUpgrade struct {
	ID   string   // a key, unique within the kind; records that the upgrade ran
	From []string // an allowed combination
	To   []string // an allowed combination containing From plus at least one key
}
```

Rules enforced by `Validate`:

- Each eligible key is unique, has a label and a known type. The same type may appear more than once under different keys (a TV kind: `count` Season, `count` Episode, `duration` Position).
- `TotalField` must name a **number** field of the kind, and is not allowed on `percent`.
- When anything is eligible, `Defaults` and at least one combination are required. Every key in them must be eligible and listed once, no combination may be empty, and `Defaults` must equal one of the combinations (as a set).
- `PrimaryKey`, when set, must be an eligible `count` or `pages` track.
- `GroupKey`, when set, needs a `PrimaryKey` and must be an eligible `count` track other than it. It marks the track that groups the primary track's units (a TV release's season maps to it). Optional, JSON `group_key`, omitted when empty; adding it needs no contract version bump.
- `Upgrades` (JSON `upgrades`, omitted when empty; adding it needs no contract version bump) lets a plugin that now tracks more by default move the items saved under an older default. Each upgrade has an `ID` (a key such as `chapter_volume`, unique within the kind), and `From` and `To` must both be allowed combinations, with `To` containing every key of `From` and at least one more. At startup the core applies every upgrade of every installed plugin (enabled or not) that has not run on this database yet: each item of the kind whose active keys equal `From` (as a set) gets `To`. Stored values stay, so a key that was inactive shows the value it kept; nothing is written to the event log and no `updated_at` moves. The core records the run (table `progress_upgrades`, migration 00022), so an upgrade never runs twice: an item the user switches back to `From` afterwards keeps that choice. Backups list the applied upgrades (`progress_upgrades`, before `items`); a restore applies every installed upgrade the backup does not list to the items it creates, so an older backup restored into any install is upgraded, while a deliberate choice recorded after the upgrade survives a backup and restore. Never rename or reuse an upgrade's `ID`; a new change needs a new upgrade. The manga kind uses one: `{"chapter"}` to `{"chapter", "volume"}`.
- `ResetOnPrimary` is for a track that belongs to the release the +1 advances: the TV position is cleared when the episode increments. It is not set on the primary track.

`LabelPlural` is optional data (JSON `label_plural`, not validated): the run timeline uses it for ranges ("Episodes 5-7"); without it the core adds an "s" to `Label`. `ShortLabel` (JSON `short_label`, not validated, no contract version bump) is what a card shows in front of the value when the item uses several tracks; without it the card shows `Label`. Screen readers always get `Label`.

Behaviour: an item starts with the default combination. The **entry dialog** (Edit on a list row or on the overview, route `/list/{id}/edit`) offers the allowed combinations when there is more than one, for example a book switching from pages to percent. Values of tracks that become inactive are kept and come back when the user switches again. Edit details does not change the combination. A bounded track cannot exceed its total. "Finished" means every active bounded track is at its total (percent at 100), "not started" means every active track is 0, and anything else is "in progress". The list's progress filter (`progress=not_started|in_progress|finished`) uses these rules. Completing an entry (Edit, Add, the manual form or a bulk edit) sets every active track with a known total to it: percent to 100, a bounded track to its total, and the duration track named by the kind's `Stats.Time.DurationKey` to its `CompletedField` (minutes). In the dialogs a progress value the user changes in the same save wins. A track without a total, such as a playtime, stays. "+1" raises the primary track by one, capped at its total. It is hidden when there is no primary key or the primary track is not active.

### Sections

Sections choose which of the core's fixed building blocks appear on an item's overview, and in which order:

| Type | Shows |
|---|---|
| `info` | Every `Show` field with a value (default heading "Information"). It also carries the source link unless a `links` section exists. |
| `text` | The text field named by `Field`, in paragraphs (heading: the field's label). |
| `titles` | All titles, the displayed one first. |
| `genres`, `tags` | Chips. Spoiler tags stay hidden behind "Show spoiler tags". Only allowed when the term type is enabled. |
| `related` | Relations. An item of a kind and source this plugin declares links to its overview. Anything else links to its https `URL` when it has one. A relation's `Fields` may carry the target's `release_status`, `year` and `started_on`; the sequel alert reads relations of kind `sequel` and shows those fields in its message. Only kinds that declare this section are asked for sequels. |
| `people` | Credits. `Roles` limits the section to those credit roles (empty means all). A credit's counterpart (`With`, labelled `WithRole`) is shown with it, as in "character, voiced by X". |
| `achievements` | The item's achievements as an importer stored them (see `AchievementSource`): a progress bar, and, folded away, the unlocked ones with their day (newest first) and the locked ones. Nothing for an item without any. |
| `groups` | How many units each group of the item has (`ItemData.Groups`, a list of `number` and `units`, both 1 or more), such as the episodes of each season. The heading defaults to "<units> per <group>" from the labels of the primary track and the `GroupKey` track. More than 13 groups are folded after the first 12. Only allowed with a `GroupKey`. Nothing for an item whose source gives no counts. |
| `recommendations` | A placeholder that loads the source's recommendations after the page has rendered (4 s timeout, cached for 10 minutes). It never appears for manual items. |
| `links` | The "View on ..." link (`SourceInfo.LinkLabel`, else "View on <source name>") to `ItemData.ExternalURL`, https only. |

`Label` overrides a section's heading. `Field` must name a field of the kind.

### Statistics

`StatsDef` is optional. It tells the Statistics page (`/stats`) how a kind's **time** and **units** count. It has a `Time`, a `Units` or both, and at least one is required. The core reads it as data; it never names a media kind. A kind without it still counts its entries and statuses on the page, but adds no time or units.

```go
type StatsDef struct {
	Time  *StatsTimeDef  // optional
	Units *StatsUnitsDef // optional
}

type StatsTimeDef struct {
	Label          string // the time's name on the page, e.g. "Playtime"
	DurationKey    string // an eligible duration progress key
	CompletedField string // a number field: total minutes of a completed entry
	UnitsKey       string // a count or pages progress key (with PerUnitField)
	PerUnitField   string // a number field: minutes per unit (with UnitsKey)
}

type StatsUnitsDef struct {
	Key         string // a count or pages progress key of the kind
	LabelPlural string // e.g. "Chapters"
}
```

`Validate` refuses:

- a `StatsDef` with neither `Time` nor `Units`;
- a time `Label` or units `LabelPlural` that is blank, over 40 characters, or has control characters (single line);
- a time with none of `DurationKey`, `CompletedField` or the `UnitsKey` and `PerUnitField` pair; `UnitsKey` without `PerUnitField`, or the reverse;
- a `DurationKey` that is not an eligible `duration` progress, or a `UnitsKey` that is not an eligible `count` or `pages` progress;
- a `CompletedField` or `PerUnitField` that is not a number field of the kind;
- units without `Key`, or with a `Key` that is not a `count` or `pages` progress.

**Time order.** Each entry resolves its time with the first rule that applies. "Active" means the key is one of the item's active progress keys; values of retired keys never count.

1. A completed entry whose `CompletedField` is above zero: that field, in minutes.
2. The active `DurationKey`, in seconds. When `CompletedField` is set and above zero, the value is capped at that many minutes.
3. The active `UnitsKey` times `PerUnitField` (in minutes) when the per-unit value is above zero. A completed entry at zero units uses the track's `TotalField`.
4. Otherwise the time is unknown. The page counts such entries and asks the user to update them from their source.

A resolved zero is a known time: it adds nothing to the total but does not count as missing. Units are the value of the active units track on the same rules (a completed entry at zero falls back to `TotalField`). The core never adds units of different kinds together.

**Example** (a generic kind of recordings, the fields and progress tracks it refers to declared as usual):

```go
Fields: []plugin.FieldDef{
	{Key: "length", Label: "Length", Type: plugin.FieldNumber, Unit: "min"},
	{Key: "chapters", Label: "Chapters", Type: plugin.FieldNumber},
},
Progress: plugin.ProgressSpec{
	Eligible: []plugin.ProgressDef{
		{Key: "listened", Type: plugin.Duration, Label: "Listened"},
		{Key: "chapter", Type: plugin.Count, Label: "Chapter", TotalField: "chapters"},
	},
	// Defaults, Combinations and PrimaryKey as for any kind
},
Stats: &plugin.StatsDef{
	Time:  &plugin.StatsTimeDef{Label: "Listening", DurationKey: "listened", CompletedField: "length"},
	Units: &plugin.StatsUnitsDef{Key: "chapter", LabelPlural: "Chapters"},
},
```

A completed recording counts its `length`; an unfinished one counts what was listened to, never more than its length. The chapters count as units. Entries count by their finished date (see [Statistics](usage.md#statistics)).

## Sources

```go
type SourceInfo struct {
	ID, Name          string
	RequestsPerMinute int      // > 0
	ExternalIDTypes   []string // id types Lookup understands, e.g. "mal"
	SupportsLookup    bool
	SupportsSchedule  bool     // the source implements ScheduleSource
	LinkLabel         string   // "View on AniList"
	URLPatterns       []string // "anilist.co/anime/{id}"
	Kinds             []string // kinds this source serves; empty = all
	KeyLabel          string   // "API key" (single key) or the group label of KeyFields
	KeyHelp           string   // "Get one at example.test."
	KeyFields         []KeyField // named credential fields; empty = one key named by KeyLabel
	KeyOptional       bool     // the key is optional: the source works without it, never "needs key"
}

// KeyField is one named credential field of a source ("client_id").
type KeyField struct {
	Name   string // stable settings field, lower-case slug of 1 to 32 characters
	Label  string // input label, one line of at most 40 characters
	Secret bool   // render the input as a password field
}
```

- Items from a source live at `/{plugin}/{source}/{id}`. Saved items keep their data locally. A source refresh never overwrites user edits, because there is none.
- `Search` returns `ItemSummary` values. `Details` and `Lookup` return `ItemData` (summary plus external URL, external ids, relations, genres, tags and the unit counts of the groups). `People` returns credits. `Recommendations` returns summaries. The operations are separate so the core can load them independently. An overview that is not saved makes one `Details` call when it renders and one `Recommendations` call afterwards. Both answers are cached for 10 minutes. Adding an item enqueues one background job that fetches `People` and downloads the cover and the people's images (at most 2 MiB per image).
- `RequestsPerMinute` paces the import runner's lookups through this source. Background jobs run one at a time, with at least 2 seconds between them. Interactive requests (search, overview, recommendations) are not paced. Overview details and recommendations are cached, searches are not.
- `SupportsLookup` and `ExternalIDTypes` say which external ids `Lookup` resolves. Importers use them, and the "Match to <source>" dialog offers its search through the first source that supports lookups.
- `Kinds` restricts a source to some of the plugin's kinds. The search page and match dialog then offer it only for those kinds; empty means every kind. A plugin with several sources can therefore put Open Library and Google Books on books and AniList on light-novel series without dead combinations.
- `KeyLabel`, when set, marks the source as needing a credential. The core shows an **API keys** card on Settings > Plugins for every distinct keyed source of the installed manifests (enabled or not), with the label and the optional one-sentence `KeyHelp`. The credential itself is **not** part of the manifest: the host stores it as a setting, shows it never (only whether it is configured), saves or removes it through `POST /settings/plugins/{source}/key`, and provides the effective value to the plugin (usually as a per-request resolver passed when the plugin is constructed); the plugin reads it on every call. A keyed source without `KeyFields` uses one key: the field name `key`, the setting `source.<source-id>.key`, and the card's one password input (`name="key"`); `SourceKey`/`SetSourceKey` and every existing installation keep working unchanged. A multi-field source sets `KeyFields` (at most 4) and uses `KeyLabel` as the group label (IGDB: "Twitch app credentials", fields `client_id` and `client_secret`): each field is stored as `source.<source-id>.<field>` (`source.igdb.client_id`), the card posts `field.<name>` for each one, saving requires every field and stores them all in one settings transaction (`SetSourceKeyFields`), and Remove clears every field of that source, `key` included (`ClearSourceKeys`; the single-key `ClearSourceKey` deletes only `key`). A source id identifies the credentials, so two plugins that declare the same id (TV and Movies both declare `tmdb`) share them. The stored value wins; `cmd/allister` may fall back to an environment variable per field (`TMDB_API_KEY`, `IGDB_CLIENT_ID`/`IGDB_CLIENT_SECRET`, `STEAM_API_KEY`). Credentials are **per user**: the resolver in `cmd/allister` reads the user from the call's `ctx` (`auth.UserID`; the web guard sets it for a request, the job queue for a job from its payload's `user_id`) and returns that user's stored value, else the environment's. A call whose `ctx` carries no user gets only the environment's value (fail closed). A plugin therefore must pass the `ctx` it was given to the resolver on every call and must not cache a resolved credential, or anything derived from one (a token), across calls unless it is keyed by that credential (the IGDB OAuth token cache is keyed by client id and a hash of the secret). The contract is unchanged: plugins still receive only `ctx`. `KeyLabel` is one line of at most 40 characters without control characters, `KeyHelp` at most 200, and `KeyHelp` without `KeyLabel` is refused. `KeyFields` holds 1 to 4 entries when set and requires `KeyLabel`; every `Name` is a unique lower-case slug (letters, digits and `_`, 1 to 32 characters, starting with a letter; an invalid name is reported as invalid, not also as a duplicate) and every `Label` is required (an empty one is refused, there is no fallback to the name) and one line of at most 40 characters. Both `KeyLabel`/`KeyHelp` and `KeyFields` are optional and omitted from JSON when empty, so the contract version stays 1. `KeyOptional` marks the credential as optional (the source works without it, for example with lower limits): the core never shows "needs key" for it, and it requires `KeyLabel` or `KeyFields` (`key_optional needs a key`). It is omitted from JSON when false. A source without `KeyLabel` needs no credential.
- `SupportsSchedule` declares the optional `ScheduleSource` capability: `Schedule(ctx, kind, id) ([]Airing, error)`, where an `Airing` is a season (0 for none), a release number and its air time. The core keeps such schedules of watching entries and lists their upcoming releases in the calendar feed (`/calendar.ics`); it refreshes them through the job queue (at most daily through the feed, and once when an entry is added or synced). For a kind whose progress has a `GroupKey` track with a `TotalField` (a season count), the schedules of completed entries are refreshed weekly too, and releases in a group after the finished one (the display run's group value, else the item's stored total; at most 3 groups past it) are treated as a new season: listed in the calendar from 30 days back and announced once as a release notification when the group begins within those 30 days and after releases were switched on. Sources without the capability simply have no calendar events. Errors follow the same rules as the other source calls. The calendar labels a season-aware airing as `Season 2, Episode 5`; season 0 keeps the old `Episode 12` form.
- `URLPatterns` let the core turn a pasted URL into an id, so no plugin code parses URLs. A pattern is `host/segment/.../{id}[/...]` with exactly one `{id}`. A leading `www.` is ignored, and the URL may end with one slug segment, a trailing slash, a query or a fragment. `{id}` (and a bare id typed into the match dialog) is 1 to 12 ASCII digits with leading zeros removed and not zero, or — for sources with non-numeric ids — 1 to 64 bytes of ASCII letters, digits, `_` and `-` that starts and ends with an alphanumeric.

### Errors

Source calls return errors wrapping these sentinels:

| Sentinel | Meaning | What the core does |
|---|---|---|
| `plugin.ErrNotFound` | The source does not know the item. | 404 page. A search shows no results. An import keeps the row as a manual entry (see below). The sync job stores no credits. |
| `plugin.ErrRateLimited` | The source throttled the request. | 503 page with a retry link; the search page says the source is rate limiting. Imports wait and retry the row, then pause the import and try again later. Sync jobs retry later. |
| `plugin.ErrUnavailable` | Network error, server error, timeout, unreadable response. | Same as `ErrRateLimited`, except that the search page says search is unavailable. |
| `plugin.ErrBadResponse` | The source answered with data the core cannot use, and a retry would get the same answer. | 502 page. An import records the row as failed and moves on, without retrying it. |
| `plugin.ErrNotConfigured` | The credential a keyed source needs is missing or was refused. Not retryable. | Search, live overview, add and match answer 503 with "needs a valid <key label>. Add or replace it in Settings > Plugins." (a multi-field source says "needs valid <group label>. Add or replace them in Settings > Plugins."); the htmx search partial swaps in the same message with a 200. The recommendations fragment shows the message instead of failing. Imports treat it like `ErrNotFound` (try the next source, then keep a manual row when the importer allows); a sync keeps the stored credits and finishes. |
| `plugin.ErrBadInput` | (Importers only) the file is not in the format. | The upload is refused with the error's text. |

Any other error from a source gives a 500 on the overview, an "unavailable" message on the search page, and a failed row in imports. `jobs.ErrRetryLater` and `jobs.ErrPermanent` belong to the core's job queue. Plugins never return them: the core's sync job and import runner wrap plugin errors with them (rate limits and outages become "retry later"; a bad answer from People and a job whose plugin id contradicts the stored item fail permanently).

### Sanitising source text

The library **rejects** control characters, NUL, invalid UTF-8, over-long values and non-http(s) URLs, because user input must never be silently rewritten. A plugin must therefore clean every string it takes from an external source, so that one stray character never makes an item unsaveable:

- `plugin.SingleLine(s, max)`: titles, names, genres, tags, single-line fields. Runs of whitespace and control characters become one space, and the result is trimmed and cut to `max` runes.
- `plugin.MultiLine(s, max)`: synopses and other multi-line text. Controls are removed except newline and tab, CRLF and CR become LF, and the result is trimmed and cut.
- `plugin.HTTPSURL(s)`: image and page URLs. The result is an absolute http(s) URL or `""`. `//host/x` becomes `https://host/x`, userinfo is removed, the scheme and host are lower-cased, and URLs longer than 2,048 characters are dropped.

Other limits the library enforces: at most 500 credits per item, a credit `Detail` of at most 100 characters, and 200 relations.

## Importers

```go
type ImporterInfo struct {
	ID, Name          string
	FileHint          string   // shown on the import page
	Accept            []string // file input accept list, e.g. ".csv"
	ExternalIDType    string   // the id each row is matched and de-duplicated by
	ExternalIDLabel   string   // human name of that id, <= 40 characters
	ResolveVia        string   // a declared source id; "" = manual-only
	ResolveViaFallback []string // further sources tried on ErrNotFound
	ResolveByTitle    bool     // rows without the id are resolved by an exact title + year search on ResolveVia
	ManualRows        bool     // keep rows without the external id as manual entries
	FallbackTitleLang string   // title language of an unmatched row's manual item
	UnmatchedNote     string   // <= 200 characters; "{id}", "{title}" and "{year}" are filled in
	AccountLabel      string   // non-empty: the importer takes an account name, not a file
	IdlePause         bool     // rows carry LastActive; the core's idle rule applies (needs AccountLabel)
	AchievementSource string   // non-empty: the importer fetches achievements, paced as this source (needs AccountLabel)
}
```

An importer may also implement the optional `AccountImporter` capability (`ImportAccount(ctx, account string) (ParseResult, error)`) and declare it with `AccountLabel` (for example "Username"): the plugin settings page then offers a name field instead of the file picker, and the generic import page leaves it out. The rows are the same `ParsedEntry` values; a row may carry `UpdatedAt` (the entry's source-side modification time) so the user can choose to update existing entries only when the source is newer.

A row may also carry `LastActive` (`last_active`, an instant: the user's last activity on the item at the source). An account importer that always sends it can set `IdlePause` (JSON `idle_pause`; `Validate` refuses it without `AccountLabel`: `idle_pause: requires account_label`). The plugin's settings page then offers an idle cutoff in days (setting `plugin.<id>.idle_days`, 0 to 3650, default 30, 0 = off), and with a cutoff above 0 the core applies a generic rule to the importer's rows: a row whose status is `Active` and whose `LastActive` lies more than that many calendar days before today (in the configured time zone) is imported as `Paused`, for new and updated entries. For an existing entry the import keeps a shown `Completed` or `Dropped` status (score and progress still apply as usual), keeps `Paused` unless the row's `LastActive` is known and within the cutoff, and under every mode except Skip pauses an entry shown as `Active` whose row is idle even when the row is not newer (only the status changes then), provided the entry's own last change is older than the cutoff too (a status the user set since then stays). The cutoff and time zone are read once per import run. The changes are logged with the `import` origin, so they never count as activity, and an import still never starts a run. A row without `LastActive` is never paused.

An account importer may implement the optional `AchievementImporter` capability (`Achievements(ctx, account string, e ParsedEntry) ([]Achievement, error)`) and declare it with `AchievementSource` (JSON `achievement_source`), the id of the plugin's source whose request limit paces the calls. The core calls it once for each row with `HasAchievements` and stores the result with the item, whatever the import mode; an empty list means the item has none and leaves stored ones alone, and an error costs the row only a note. When every achievement is unlocked, a new entry is saved as `Completed` and an existing one is moved there under every mode except Skip, with the day of the last unlock as its finish date when it has none; this happens once per number of achievements, so an entry the user reopens stays open, and never during a repeat run. Such an importer's rows never take an entry out of `Completed`.

`Parse` receives the uploaded file (at most 20 MiB) and returns `ParseResult{Entries, Skipped, Ignored}`. Each `ParsedEntry` holds the kind, title, external ids, status class, rating (0 to 10), progress per track key, calendar-day dates (UTC midnight, see `plugin.DateOnly`), comment, optional cover URL, item fields (`Fields`) and notes. `Fields` supplies item data for a manual row and fills only the fields a source left empty. `Skipped` lists rows the user should hear about. `Ignored` only counts rows meant for another media type. Return `ErrBadInput` (wrapped, with a readable reason) when the file is not in your format.

The core then does the rest, as a resumable job on the import page:

- A row without a value for `ExternalIDType`, or with an unknown kind, is stored as skipped with the reason. An importer therefore needs an `ExternalIDType` to import anything, unless it sets `ManualRows`: then a titled row without that id becomes a normal imported manual entry. When no row is importable, the upload is refused.
- A row whose external id is already saved is matched to that item instead of creating a duplicate: it is skipped when the item already has a list entry, and otherwise the entry is created from the row. All external ids on the row are checked, not only the declared one, so an additional id (for example a Goodreads book id) makes re-importing idempotent. A source match also copies the row's extra ids and fills missing item fields from `Fields`; source values win.
- With `ResolveVia`, the core looks the id up through that source, paced by its `RequestsPerMinute`, then through each `ResolveViaFallback` source only on `ErrNotFound`. A hit is saved as a normal source item. If every source misses, the row stays a **manual item** titled in `FallbackTitleLang` that carries the external id. Such an item counts as "unmatched": it gets a badge, the `unmatched=1` list filter and the `UnmatchedNote`, and the user can match it later. `ErrBadResponse` fails the row. Rate limits and outages retry/pause the same source and never fall through. Updating an existing entry writes only progress tracks that the entry has active; inactive tracks are skipped with a note.
- With `ResolveByTitle` (needs `ResolveVia`), a row without a value for `ExternalIDType` is searched by title on the `ResolveVia` source only (the fallbacks are not searched): the normalised title (lower case, every rune that is not a letter, a combining mark or a number dropped, "&" read as "and") of one candidate must equal the row's and the candidate's year must equal the row's `year` field; exactly one match resolves, anything else leaves an unmatched manual entry. A row without a year is never searched. The source needs neither `SupportsLookup` nor to list `ExternalIDType` when it is only searched (the id is then only kept on the entry); if it does list the type, rows with an id are looked up and `SupportsLookup` is required.
- Without `ResolveVia`, every row becomes a manual item.

`Validate` refuses an importer whose `ResolveVia` or fallback names an undeclared source, a source without `SupportsLookup`, or a source whose `ExternalIDTypes` does not contain the importer's `ExternalIDType`, which is also required when `ResolveVia` is set. With `ResolveByTitle` only the source must exist: when the importer has no `ExternalIDType`, or one the source does not list, lookup support is not checked (the source is only searched); a listed `ExternalIDType` still needs `SupportsLookup`, and `ResolveByTitle` without `ResolveVia` is refused (`resolve_by_title needs resolve_via`). Fallbacks need a primary and may not repeat it. When the upload arrives, the core also refuses an importer whose resolution sources are missing from the plugin (`Source(id)` returns nil). Imports of a disabled plugin pause, and the import page says so.

## Exporters

```go
type ExporterInfo struct{ ID, Name, Extension, MIME string } // all required
```

`Export` receives every list entry of the plugin (`ExportEntry`: titles, external ids, the shown run's status, rating, every stored progress value and dates, the entry's notes, its `Runs` (`ExportRun`: number, status, rating, review, progress, dates), own tags (`UserTags`), the names of its custom lists (`Lists`) and its series) and writes the file. The core serves it at `/{plugin}/export/{exporter}` as `<plugin>-<exporter>-<date><extension>`, linked from the list page and the plugin's row in Settings > Plugins. The whole list is built in memory, which is fine for a few thousand entries. **Contract change:** `ExportEntry`'s `comment` is now `notes`, and it gained `runs`, `user_tags` and `lists`; its top-level status, rating, progress and dates are those of the run the list shows. `ContractVersion` was not bumped, so an exporter written against the old shape must be updated by hand.

An export is the plugin's own interchange format. The **universal backup** (Settings > Backup) is separate and owned by the core. It covers every item of every installed plugin, including disabled ones, so a plugin needs no code for backups.

## Storage and enabling

The user's per-plugin choices live in the core's settings table, keyed by plugin id: `plugin.<id>.enabled`, `plugin.<id>.title_lang` and `plugin.<id>.columns.<kind>`, stored per user (`u.<user id>.plugin.<id>.enabled`). The registry holds the manifests once; whether a plugin is on is asked per user (`Registry.For(userID).IsEnabled(id)`; user 0 has nothing on), so one user switching a plugin off hides it and pauses its jobs for that user only. Source credentials live there too, per user as well, keyed by source id: `source.<source-id>.<field>`, where a single-key source uses the field name `key` (`source.tmdb.key`) and a multi-field source uses its declared field names (`source.igdb.client_id`), shared by every plugin that declares that source id. A plugin never stores the credential in its manifest, and the core never renders it. Plugin data lives in generic, plugin-namespaced tables (items, typed fields, titles, terms, people, credits, relations, external ids, list entries, progress values), so a plugin never brings migrations. People are namespaced per plugin and never shared across plugins. Disabling a plugin in Settings hides its navigation, routes (404), person pages, import choices and export links, and pauses its background jobs. All its rows stay. Enabling it brings everything back.

## Versioning

- `ContractVersion` is a major version: the core refuses any other value and does not negotiate.
- Additive, optional changes keep the version when the new member is omitted from JSON while unset (`omitempty`), as `ParseResult.Ignored`, `SourceInfo.KeyLabel`/`KeyHelp` and `SourceInfo.KeyFields` were added. Removing or changing the meaning of a member, or adding a progress type, bumps the contract.
- `Manifest.Version` is the plugin's own version. The core shows it but does not compare it. Keep ids, kind keys, field keys, field types and progress keys stable across plugin versions, because stored data refers to them.

## Future: marketplace bundles (not implemented)

Nothing loads plugins at runtime today. There is no marketplace, no signing and no sandbox, and every plugin is compiled in. The contract was kept to plain data so that a later bundle could map onto it without changing plugins:

- The **manifest** is already a JSON document (`Manifest` round-trips through JSON, `Register` keeps only a validated JSON copy). A bundle could ship it as a file and go through the same `Validate` and `Register` refusals.
- **Sources, importers and exporters** are request/response calls with JSON-shaped inputs and outputs. A loader could implement `plugin.Plugin` by forwarding each call to a sandboxed module or a separate process. Network access and pacing would stay with the core, as declared by `RequestsPerMinute`.
- **No HTML, JavaScript, routes or database access** is part of the contract, so a bundle has nothing to inject into pages.

Signing, trust, installation, updates, and how a loader would sandbox code are all open questions for that future work.
